import { createHash } from "node:crypto";
import { appendFileSync } from "node:fs";

const logicalRead = process.env.RESULTS_MANY_HEADS_LOGICAL_READ ?? "";
const receiptFile = process.env.RESULTS_MANY_HEADS_CONSUMED_FILE ?? "";
if (logicalRead === "" || receiptFile === "") {
  throw new Error("the results observer requires a logical read and a receipt file");
}

const originalFetch = globalThis.fetch;
globalThis.fetch = Object.assign(
  async (input: Parameters<typeof fetch>[0], init?: RequestInit): Promise<Response> => {
    const headers = new Headers(
      init?.headers ?? (input instanceof Request ? input.headers : undefined)
    );
    headers.set("x-results-logical-read", logicalRead);
    return originalFetch(input, { ...init, headers });
  },
  { preconnect: originalFetch.preconnect }
);

function record(response: Response, bytes: Uint8Array): void {
  const exchange = response.headers.get("x-results-exchange");
  if (exchange === null) return;
  appendFileSync(
    receiptFile,
    `${JSON.stringify({
      bytes: bytes.byteLength,
      exchange: Number(exchange),
      logical_read: logicalRead,
      sha256: createHash("sha256").update(bytes).digest("hex"),
      status: response.status,
    })}\n`
  );
}

const originalArrayBuffer = Response.prototype.arrayBuffer;
const originalText = Response.prototype.text;
Response.prototype.text = async function (this: Response) {
  const text = await originalText.call(this);
  record(this, Buffer.from(text));
  return text;
};

const originalJson = Response.prototype.json;
Response.prototype.json = async function (this: Response) {
  if (!this.headers.has("x-results-exchange")) return originalJson.call(this);
  const copy = this.clone();
  const [value, bytes] = await Promise.all([
    originalJson.call(this),
    originalArrayBuffer.call(copy),
  ]);
  record(this, new Uint8Array(bytes));
  return value;
};

Response.prototype.arrayBuffer = async function (this: Response) {
  const bytes = await originalArrayBuffer.call(this);
  record(this, new Uint8Array(bytes));
  return bytes;
};
