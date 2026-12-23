import { expect, test } from "bun:test";
import { responseDecoders } from "./response";

test("decodes only when called, and only once", () => {
  let reads = 0;
  const response = {
    headers: { a: "b" },
    get body() {
      reads += 1;
      return new Uint8Array([1, 2, 3]);
    },
  };
  const { conduit_base64: base64, conduit_headers: headers } = responseDecoders();
  expect(headers("s", response)).toEqual({ a: "b" });
  expect(reads).toBe(0);
  expect(base64("s", response)).toBe("AQID");
  expect(base64("s", response)).toBe("AQID");
  expect(reads).toBe(1);
});
