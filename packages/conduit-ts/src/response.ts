import { b64decode, b64encode, decodeText } from "@gera2ld/common";

/** Decode a base64 string, or throw an error with this message. */
export function decodeBase64(value: unknown, message: string): Uint8Array<ArrayBuffer> {
  // b64decode tolerates padding in the middle and would return garbage for it.
  if (typeof value === "string" && !/=[^=]/.test(value)) {
    try {
      return b64decode(value);
    } catch {
      // Reported below.
    }
  }
  throw new Error(message);
}

/** A response as received, before any decoding. */
export interface RawResponse {
  /** Lowercase names; repeated headers are joined with ", ". */
  headers: Record<string, string>;
  body: Uint8Array<ArrayBuffer>;
}

/** Remember results by step id, so a large body is decoded at most once per run. */
function perStep<T>(
  decode: (id: string, response: RawResponse) => T,
): (id: string, response: RawResponse) => T {
  const results = new Map<string, T>();
  return (id, response) => {
    if (!results.has(id)) results.set(id, decode(id, response));
    return results.get(id)!;
  };
}

/** Decode responses on demand; see `perStep`. */
export function responseDecoders() {
  const text = perStep((_id, response) => decodeText(response.body));
  return {
    conduit_text: text,
    conduit_json: perStep((id, response): unknown => {
      try {
        return JSON.parse(text(id, response));
      } catch {
        throw new Error(`response from step "${id}" is not valid JSON`);
      }
    }),
    conduit_base64: perStep((_id, response) => b64encode(response.body)),
    conduit_headers: (_id: string, response: RawResponse) => response.headers,
  };
}

/**
 * Functions injected into an expression. Each takes a step id, and
 * waits for that step's response before decoding it.
 */
export function expressionFunctions(
  decoders: ReturnType<typeof responseDecoders>,
  wait: (id: string) => Promise<RawResponse>,
): Record<string, unknown> {
  const functions: Record<string, unknown> = {};
  for (const [name, decode] of Object.entries(decoders)) {
    functions[name] = async (id: unknown) => decode(String(id), await wait(String(id)));
  }
  return functions;
}
