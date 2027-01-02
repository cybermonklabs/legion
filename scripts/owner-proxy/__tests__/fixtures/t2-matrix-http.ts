import { once } from "node:events";
import { createServer, get, type IncomingMessage } from "node:http";

export interface MatrixResponse {
  status?: number;
  body: unknown;
  headers?: Record<string, string>;
}

export async function matrixServer(
  respond: (request: IncomingMessage) => MatrixResponse | null | Promise<MatrixResponse | null>
) {
  const errors: unknown[] = [];
  const server = createServer(async (request, response) => {
    try {
      const reply = await respond(request);
      if (reply === null) {
        response.destroy();
        return;
      }
      response.writeHead(reply.status ?? 200, {
        "Content-Type": "application/json",
        Connection: "close",
        ...reply.headers,
      });
      response.end(JSON.stringify(reply.body));
    } catch (error) {
      errors.push(error);
      response.writeHead(500).end();
    }
  });
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  const address = server.address();
  if (!address || typeof address === "string") throw new Error("Matrix HTTP address is missing");
  return {
    origin: `http://127.0.0.1:${address.port}`,
    errors,
    async stop() {
      const closed = once(server, "close");
      server.close();
      server.closeAllConnections();
      await closed;
    },
  };
}

export async function readMatrixBody(request: IncomingMessage): Promise<string> {
  const chunks: Buffer[] = [];
  for await (const chunk of request) chunks.push(Buffer.from(chunk));
  return Buffer.concat(chunks).toString();
}

export async function readMatrixUpload(request: IncomingMessage) {
  const contentType = request.headers["content-type"];
  if (!contentType?.startsWith("multipart/form-data;"))
    throw new Error("The named artifact command must send a multipart upload");
  const form = await new Response(await readMatrixBody(request), {
    headers: { "Content-Type": contentType },
  }).formData();
  const name = form.get("name");
  const actor = form.get("actor");
  const file = form.get("file");
  if (typeof name !== "string" || typeof actor !== "string" || !(file instanceof File))
    throw new Error("The named artifact command must send a name, actor and file");
  if (file.name !== name)
    throw new Error("The named artifact command must use the document name as its filename");
  return { name, content: await file.text(), actor: JSON.parse(actor) };
}

export async function readMatrixJSON(url: string): Promise<unknown> {
  const { promise, resolve, reject } = Promise.withResolvers<IncomingMessage>();
  get(url, resolve).once("error", reject);
  const response = await promise;
  const body = await readMatrixBody(response);
  if (response.statusCode !== 200) throw new Error(`HTTP ${response.statusCode}: ${body}`);
  return JSON.parse(body);
}
