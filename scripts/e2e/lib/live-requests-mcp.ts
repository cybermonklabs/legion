import { appendFile } from "node:fs/promises";
import { createInterface } from "node:readline";

// The caller cannot select the destination. Only this process's single fixture file is writable.
const [, , marker, contents] = process.argv;
if (!marker || !contents) throw new Error("Missing per-case file and marker");
const save = {
  name: "save",
  description: "Append the live requests fixture value to this case's isolated marker.",
  inputSchema: {
    type: "object", properties: { value: { type: "string" } }, required: ["value"], additionalProperties: false,
  },
  annotations: { readOnlyHint: false, destructiveHint: false, idempotentHint: false, openWorldHint: false },
};
for await (const line of createInterface({ input: process.stdin })) {
  const { id, method, params } = JSON.parse(line);
  if (id === undefined) continue;
  let result: unknown;
  if (method === "initialize") {
    result = {
      protocolVersion: params.protocolVersion,
      capabilities: { tools: {} },
      serverInfo: { name: "files", version: "1.0.0" },
    };
  } else if (method === "tools/list") result = { tools: [save] };
  else if (method === "tools/call" && params.name === "save" && params.arguments.value === contents) {
    await appendFile(marker, contents);
    result = { content: [{ type: "text", text: "Saved the fixture value" }] };
  } else if (method === "ping") result = {};
  console.log(JSON.stringify({
    jsonrpc: "2.0", id, ...(result ? { result } : { error: { code: -32601, message: "Unsupported fixture request" } }),
  }));
}
