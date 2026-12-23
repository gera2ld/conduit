import { decodeBase64 } from "./response";

interface FormFile {
  data: Uint8Array<ArrayBuffer>;
  filename: string;
  contentType: string;
}

/** Any object with a `base64` key is meant as a file; other objects have no form encoding. */
function toField(key: string, value: unknown): string | FormFile {
  if (value == null) return "";
  if (typeof value !== "object") return String(value);
  if (Array.isArray(value) || !("base64" in value)) {
    throw new Error(`form field "${key}" must be a scalar, a file, or an array of them`);
  }
  const {
    base64,
    filename = "file",
    content_type = "application/octet-stream",
    ...rest
  } = value as Record<string, unknown>;
  const [unknown] = Object.keys(rest).sort();
  if (unknown !== undefined) {
    throw new Error(`form file "${key}" has an unknown key "${unknown}"`);
  }
  if (typeof filename !== "string") {
    throw new Error(`form file "${key}": filename must be a string`);
  }
  if (typeof content_type !== "string" || /[\r\n]/.test(content_type)) {
    throw new Error(`form file "${key}": content_type must be a string on one line`);
  }
  const data = decodeBase64(base64, `form file "${key}": base64 must be a base64 string`);
  return { data, filename, contentType: content_type };
}

/** Escape a name the way browsers do. */
function quote(name: string): string {
  const escaped = name.replace(/\r/g, "%0D").replace(/\n/g, "%0A").replace(/"/g, "%22");
  return `"${escaped}"`;
}

/**
 * Encode an object as a form: URL-encoded, or multipart if any value is a file. Fields are
 * sorted by name, so that every implementation sends them in the same order.
 */
export function encodeForm(form: object): { body: string | Blob; contentType: string } {
  const fields: [string, string | FormFile][] = [];
  for (const [key, value] of Object.entries(form)) {
    if (Array.isArray(value)) {
      const name = key.endsWith("[]") ? key : `${key}[]`;
      for (const item of value) fields.push([name, toField(key, item)]);
    } else {
      fields.push([key, toField(key, value)]);
    }
  }
  fields.sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));

  if (fields.every((field): field is [string, string] => typeof field[1] === "string")) {
    return {
      body: new URLSearchParams(fields).toString(),
      contentType: "application/x-www-form-urlencoded",
    };
  }

  // Not FormData: it rewrites line breaks in text values, and runtimes differ on that.
  const boundary = `conduit-${crypto.randomUUID()}`;
  const parts: (string | Uint8Array<ArrayBuffer>)[] = [];
  for (const [name, value] of fields) {
    parts.push(`--${boundary}\r\nContent-Disposition: form-data; name=${quote(name)}`);
    if (typeof value === "string") {
      parts.push("\r\n\r\n", value);
    } else {
      parts.push(
        `; filename=${quote(value.filename)}\r\nContent-Type: ${value.contentType}\r\n\r\n`,
      );
      parts.push(value.data);
    }
    parts.push("\r\n");
  }
  parts.push(`--${boundary}--\r\n`);
  return { body: new Blob(parts), contentType: `multipart/form-data; boundary=${boundary}` };
}
