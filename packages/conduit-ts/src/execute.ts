import { buildSearchParams, decodeText, encodeText, SimpleRequestError } from "@gera2ld/common";
import { evalExpr } from "./jsonata";
import { decodeBase64, expressionFunctions, responseDecoders, type RawResponse } from "./response";
import { encodeForm } from "./form";
import { schedule } from "./schedule";
import type { Conduit, ConduitBodyType, ConduitStep } from "./types";
import { makeValidator, type Validator } from "./validate";

/**
 * Merge the header layers into what goes on the wire, lowest precedence first: the
 * caller's headers, then the step's own.
 *
 * Names are lowercased on the way in. A header name is case-insensitive, so
 * merging `Authorization` with a caller's `authorization` as distinct keys would
 * send both — and in Go, whose map has no order, which one the server kept would
 * not be predictable.
 */
function resolveHeaders(
  run: Record<string, string> | undefined,
  step: Record<string, string>,
): Record<string, string> {
  const resolved = new Map<string, string>();
  for (const layer of [run, step]) {
    for (const [name, value] of Object.entries(layer ?? {})) {
      resolved.set(name.toLowerCase(), value);
    }
  }
  return Object.fromEntries(resolved);
}

export interface ConduitContext {
  input: unknown;
  /** @deprecated Expressions should read responses with `$conduit_json` and friends. */
  steps: Record<string, unknown>;
  env: Record<string, string | undefined>;
}

export interface CacheEntry {
  /** Epoch millis after which the entry is stale. */
  expires: number;
  data: unknown;
  /** The undecoded response. Rebuilt from `data` when a caller seeds an entry without it. */
  response?: RawResponse;
}

export type ConduitCache = Map<string, CacheEntry>;

export interface ExecuteOptions {
  env?: Record<string, string | undefined>;
  /** Shared GET response cache. A throwaway Map is used when omitted. */
  cache?: ConduitCache;
  /** Sent on every request. A step's own `headers` win over these. */
  headers?: Record<string, string>;
}

export function topoSort(steps: readonly ConduitStep[]): ConduitStep[] {
  const byId = new Map(steps.map((step) => [step.id, step]));
  const state = new Map<string, "visiting" | "done">();
  const order: ConduitStep[] = [];
  const visit = (step: ConduitStep) => {
    const status = state.get(step.id);
    if (status === "done") return;
    if (status === "visiting") {
      throw new Error(`Cycle detected in conduit steps involving "${step.id}"`);
    }
    state.set(step.id, "visiting");
    for (const dep of step.needs ?? []) {
      const parent = byId.get(dep);
      if (parent) visit(parent);
    }
    state.set(step.id, "done");
    order.push(step);
  };
  for (const step of steps) visit(step);
  return order;
}

/** For each step, the steps its `needs` name, directly or through another step. */
function resolveNeeds(steps: readonly ConduitStep[]): Map<string, Set<string>> {
  const resolved = new Map<string, Set<string>>();
  for (const { id, needs = [] } of topoSort(steps)) {
    resolved.set(id, new Set(needs.flatMap((dep) => [dep, ...resolved.get(dep)!])));
  }
  return resolved;
}

function wrapValidation(label: string, validate?: Validator) {
  return (value: unknown) => {
    try {
      validate?.(value);
    } catch (err) {
      throw new Error(`${label}: ${err instanceof Error ? err.message : err}`);
    }
  };
}

function buildCacheKey(method: string, url: string, query?: Record<string, unknown>): string {
  if (!query || Object.keys(query).length === 0) return `${method} ${url}`;
  const params = buildSearchParams(query as Record<string, any>);
  params.sort();
  return `${method} ${url}?${params.toString()}`;
}

interface EncodedBody {
  body: string | Uint8Array<ArrayBuffer> | Blob;
  /** Sent unless the headers already carry a content-type; multipart always is. */
  contentType: string;
}

/** Encode a body. Throws when the value does not fit the body type. */
function encodeBody(type: ConduitBodyType, value: unknown): EncodedBody {
  if (type === "json") {
    return { body: JSON.stringify(value), contentType: "application/json" };
  }
  if (type === "form") {
    if (typeof value !== "object" || value === null || Array.isArray(value)) {
      throw new Error('body.transform must evaluate to an object when body.type is "form"');
    }
    return encodeForm(value);
  }
  if (type === "binary_from_base64") {
    return {
      body: decodeBase64(
        value,
        'body.transform must evaluate to a base64 string when body.type is "binary_from_base64"',
      ),
      contentType: "application/octet-stream",
    };
  }
  if (typeof value !== "string") {
    throw new Error('body.transform must evaluate to a string when body.type is "text"');
  }
  return { body: value, contentType: "text/plain; charset=utf-8" };
}

interface StepResult {
  /** The auto-decoded body: JSON when it parses, text otherwise. */
  data: unknown;
  response: RawResponse;
}

function rebuildResponse(data: unknown): RawResponse {
  const text = typeof data === "string" ? data : (JSON.stringify(data) ?? "");
  return { headers: {}, body: encodeText(text) };
}

/** In seconds, for steps that set no `timeout`. */
const DEFAULT_TIMEOUT = 10;

const MAX_ERROR_TEXT = 500;

/**
 * A step's request that failed. The message is for whoever called the conduit, who knows
 * nothing of its steps; the rest is for whoever wrote it, and is logged too.
 */
export class RequestError extends Error {
  override name = "RequestError";

  constructor(
    readonly step: string,
    readonly method: string,
    readonly url: string,
    cause: unknown,
  ) {
    super(cause instanceof Error ? cause.message : String(cause), { cause });
  }
}

/**
 * What a failed response says about itself. Only JSON and plain text are written for
 * whoever reads an error, and a page of HTML isn't.
 */
function errorText(contentType: string | null, text: string): string {
  const type = (contentType ?? "").split(";")[0].trim().toLowerCase();
  const readable =
    type === "application/json" ||
    type.endsWith("+json") ||
    (type.startsWith("text/") && type !== "text/html");
  if (!readable) return "";
  const chars = [...text.trim()];
  return chars.length > MAX_ERROR_TEXT
    ? `${chars.slice(0, MAX_ERROR_TEXT).join("")}…`
    : chars.join("");
}

async function request(
  url: string,
  query: Record<string, unknown> | undefined,
  init: { method: string; headers: Record<string, string>; body?: EncodedBody["body"] },
  timeout = DEFAULT_TIMEOUT,
): Promise<StepResult> {
  if (!URL.canParse(url)) throw new Error("Invalid URL");
  const target = new URL(url);
  if (query) target.search = buildSearchParams(query).toString();
  const info = { url: target.toString(), method: init.method };
  let res: Response | undefined;
  let body: Uint8Array<ArrayBuffer>;
  try {
    res = await fetch(target, { ...init, signal: AbortSignal.timeout(timeout * 1000) });
    body = new Uint8Array(await res.arrayBuffer());
  } catch (err) {
    // The original can name the host, so it is only the cause.
    const timedOut = (err as Error)?.name === "TimeoutError";
    const message = timedOut
      ? `Timed out after ${timeout} ${timeout === 1 ? "second" : "seconds"}`
      : "Could not reach the server";
    throw new SimpleRequestError(message, info, res, err);
  }
  const text = decodeText(body);
  if (!res.ok) {
    const reason = errorText(res.headers.get("content-type"), text);
    throw new SimpleRequestError(reason || res.statusText || `HTTP ${res.status}`, info, res, text);
  }

  const headers: Record<string, string> = {};
  res.headers.forEach((value, name) => {
    headers[name] = name in headers ? `${headers[name]}, ${value}` : value;
  });
  let data: unknown = text;
  try {
    data = JSON.parse(text);
  } catch {
    // Not JSON: keep the text.
  }
  return { data, response: { headers, body } };
}

// In-flight GETs are tracked per cache, so runs sharing a caller-owned cache also
// share requests that have not settled yet (as the Go `Cache` does).
const inflightByCache = new WeakMap<ConduitCache, Map<string, Promise<StepResult>>>();

function inflightFor(cache: ConduitCache): Map<string, Promise<StepResult>> {
  let inflight = inflightByCache.get(cache);
  if (!inflight) {
    inflight = new Map();
    inflightByCache.set(cache, inflight);
  }
  return inflight;
}

type Evaluate = <T = unknown>(src: string) => Promise<T>;

async function runStep(
  step: ConduitStep,
  evaluate: Evaluate,
  validateOutput: (value: unknown) => void,
  cache: ConduitCache,
  inflight: Map<string, Promise<StepResult>>,
  opts: ExecuteOptions,
  assertActive: () => void,
): Promise<StepResult> {
  const url = await evaluate<string>(step.url);
  if (typeof url !== "string" || !url) {
    throw new Error(`Step "${step.id}": url must evaluate to a non-empty string`);
  }
  const method = step.method;

  let query: Record<string, unknown> | undefined;
  if (step.query_transform != null) {
    const result = await evaluate(step.query_transform);
    if (result != null && (typeof result !== "object" || Array.isArray(result))) {
      throw new Error(`Step "${step.id}": query_transform must evaluate to an object`);
    }
    query = (result ?? undefined) as Record<string, unknown> | undefined;
  }

  // GET-only opt-in cache. `cache_ttl: 0` (or omitted) disables caching.
  const ttl = step.method === "GET" ? (step.cache_ttl ?? 0) : 0;
  const key = ttl > 0 ? buildCacheKey(method, url, query) : undefined;
  const reuse = (): StepResult | Promise<StepResult> | undefined => {
    if (key === undefined) return undefined;
    let found: StepResult | Promise<StepResult> | undefined = inflight.get(key);
    const hit = cache.get(key);
    if (hit && Date.now() < hit.expires) {
      found = { data: hit.data, response: hit.response ?? rebuildResponse(hit.data) };
    } else if (hit) {
      cache.delete(key);
    }
    if (found) console.error("[conduit] Step %s %s %s -> cached", step.id, method, url);
    return found;
  };
  // Each step checks its own schema, since steps sharing a response may expect different
  // things of it.
  const validated = async (pending: StepResult | Promise<StepResult>): Promise<StepResult> => {
    const result = await pending;
    validateOutput(result.data);
    return result;
  };
  const reused = reuse();
  if (reused) return validated(reused);

  // Every expression is evaluated before the request is shared through `inflight`. One
  // that waits for a step wanting this same request would otherwise never finish.
  const stepHeaders: Record<string, string> = {};
  for (const [name, src] of Object.entries(step.headers ?? {})) {
    stepHeaders[name] = String(await evaluate(src));
  }
  const headers = resolveHeaders(opts.headers, stepHeaders);

  let body: EncodedBody["body"] | undefined;
  const bodyTransform = step.body?.transform ?? step.body_transform;
  if (method !== "GET" && bodyTransform != null) {
    const bodyType = step.body?.type ?? "json";
    const value = await evaluate(bodyTransform);
    if (value != null) {
      try {
        const encoded = encodeBody(bodyType, value);
        body = encoded.body;
        // Only the generated multipart header names the boundary, so it has to win.
        if (encoded.contentType.startsWith("multipart/")) delete headers["content-type"];
        headers["content-type"] ??= encoded.contentType;
      } catch (err) {
        throw new Error(`Step "${step.id}": ${(err as Error).message}`, { cause: err });
      }
    }
  }

  assertActive();
  const reusedSince = reuse();
  if (reusedSince) return validated(reusedSince);

  const doFetch = async (): Promise<StepResult> => {
    let result: StepResult;
    const startedAt = Date.now();
    try {
      result = await request(
        url,
        query,
        { method, headers, ...(body !== undefined ? { body } : {}) },
        step.timeout,
      );
    } catch (err) {
      const error = new RequestError(step.id, method, url, err);
      console.error("[conduit] Step %s %s %s failed: %s", step.id, method, url, error.message);
      throw error;
    }
    // Progress/diagnostic output goes to stderr so piped stdout stays pure data.
    console.error("[conduit] Step %s %s %s -> %dms", step.id, method, url, Date.now() - startedAt);
    return result;
  };

  if (key === undefined) return validated(doFetch());
  const pending = doFetch();
  inflight.set(key, pending);
  try {
    // Validated first, so that a response this step rejects is not cached.
    const result = await validated(pending);
    cache.set(key, { expires: Date.now() + ttl * 1000, ...result });
    return result;
  } finally {
    inflight.delete(key);
  }
}

/** Turn what the output transform produced into what the caller gets. */
function encodeOutput(def: Conduit, output: unknown): unknown {
  const type = def.output?.type ?? "json";
  if (type === "json") return output;
  try {
    if (type === "binary_from_base64")
      return decodeBase64(
        output,
        'output.transform must evaluate to a base64 string when output.type is "binary_from_base64"',
      );
    if (typeof output === "string") return output;
    throw new Error('output.transform must evaluate to a string when output.type is "text"');
  } catch (err) {
    throw new Error(`Conduit "${def.name}": ${(err as Error).message}`, { cause: err });
  }
}

/** Resolves with JSON data, a string or a `Uint8Array`, depending on `output.type`. */
export async function executeConduit(
  def: Conduit,
  input: unknown,
  opts: ExecuteOptions = {},
): Promise<unknown> {
  const env = opts.env ?? process.env;
  const validateInput = wrapValidation(
    `Conduit "${def.name}" input`,
    makeValidator(def.input_schema),
  );
  const validateFinal = wrapValidation(
    `Conduit "${def.name}" output`,
    makeValidator(def.output_schema),
  );

  validateInput(input);

  const cache: ConduitCache = opts.cache ?? new Map();
  const inflight = inflightFor(cache);
  const visible = resolveNeeds(def.steps);
  const decoders = responseDecoders();
  const steps = new Map(def.steps.map((step) => [step.id, step]));
  const results = new Map<string, StepResult>();
  let failed = false;

  /** `stepId` is the step whose expressions these are; the output has none. */
  const makeEvaluate = (stepId?: string): Evaluate => {
    const functions = expressionFunctions(
      decoders,
      async (id) => (await run.wait(stepId, id)).response,
    );
    const ids = stepId === undefined ? steps.keys() : visible.get(stepId)!;
    const context: ConduitContext = {
      input,
      steps: Object.fromEntries([...ids].map((id) => [id, results.get(id)!.data])),
      env,
    };
    return (src) => evalExpr(src, context, functions);
  };

  const run = schedule<StepResult>([...steps.keys()], async (id) => {
    const step = steps.get(id)!;
    try {
      for (const dep of step.needs ?? []) await run.wait(id, dep);
      const result = await runStep(
        step,
        makeEvaluate(id),
        wrapValidation(`Step "${id}" output validation failed`, makeValidator(step.output_schema)),
        cache,
        inflight,
        opts,
        () => {
          if (failed) throw new Error(`Step "${id}" not sent: another step failed`);
        },
      );
      results.set(id, result);
      return result;
    } catch (err) {
      failed = true;
      throw err;
    }
  });
  await run.all;

  let output: unknown;
  try {
    output = await makeEvaluate()((def.output?.transform ?? def.output_transform)!);
  } catch (err) {
    throw new Error(`Conduit "${def.name}" output transform failed: ${err}`, { cause: err });
  }
  validateFinal(output);
  return encodeOutput(def, output);
}
