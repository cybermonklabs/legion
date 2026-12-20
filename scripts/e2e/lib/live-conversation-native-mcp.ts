import { writeFile } from "node:fs/promises";
import { createInterface } from "node:readline";

const [, , uri, text, listed] = process.argv;
if (!uri || !text || !listed) {
  throw new Error("Usage: live-conversation-native-mcp.ts RESOURCE_URI RESOURCE_TEXT LISTED_FILE");
}
const mimeType = "text/plain";
const resource = {
  uri,
  name: "readme",
  description: "A synthetic Claude conversation resource",
  mimeType,
};

type Request = {
  id?: string | number;
  method: string;
  params?: { protocolVersion?: string; uri?: string };
};

function response({ method, params }: Request) {
  switch (method) {
    case "initialize":
      return {
        result: {
          protocolVersion: params?.protocolVersion,
          capabilities: { resources: {} },
          serverInfo: { name: "native-fixture", version: "1.0.0" },
        },
      };
    case "resources/list":
      return { result: { resources: [resource] } };
    case "resources/templates/list":
      return { result: { resourceTemplates: [] } };
    case "resources/read":
      return params?.uri === uri
        ? { result: { contents: [{ uri, mimeType, text }] } }
        : { error: { code: -32002, message: "Resource not found" } };
    case "tools/list":
      return { result: { tools: [] } };
    case "prompts/list":
      return { result: { prompts: [] } };
    case "ping":
      return { result: {} };
    default:
      return { error: { code: -32601, message: "Method not found" } };
  }
}

for await (const line of createInterface({ input: process.stdin })) {
  const request = JSON.parse(line) as Request;
  if (request.id === undefined) continue;
  const reply = JSON.stringify({ jsonrpc: "2.0", id: request.id, ...response(request) });
  const written = Promise.withResolvers<void>();
  process.stdout.write(`${reply}\n`, (error) => {
    if (error) written.reject(error);
    else written.resolve();
  });
  await written.promise;
  // Mark readiness only after the real stdio response has been written.
  if (request.method === "resources/list") await writeFile(listed, "", { mode: 0o600 });
}
