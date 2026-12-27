import { appendFileSync, writeFileSync } from "node:fs";
import { createServer, type IncomingMessage, type ServerResponse } from "node:http";
import type { AddressInfo } from "node:net";

/** A JSON object. */
export type Json = Record<string, unknown>;

/** The current time as an ISO 8601 string. */
export const now = (): string => new Date().toISOString();

/** Appends one value to a file as a line of JSON, stamped with the time of the write. */
export function appendLine(file: string, value: Json): void {
  appendFileSync(file, `${JSON.stringify({ at: now(), ...value })}\n`);
}

/** Reads a whole request body as text. */
export async function readBody(request: IncomingMessage): Promise<string> {
  const chunks: Buffer[] = [];
  for await (const chunk of request) chunks.push(chunk as Buffer);
  return Buffer.concat(chunks).toString("utf8");
}

/** A JSON answer: its HTTP status and its value. */
export interface Answer {
  readonly status: number;
  readonly body: unknown;
}

/** One JSON request that a handler of {@link serveJson} answers. */
export interface JsonRequest {
  readonly method: string;
  readonly path: readonly string[];
  readonly query: URLSearchParams;
  readonly body: Json;
}

/** Writes a JSON answer. */
export function answerJson(response: ServerResponse, answer: Answer): void {
  response.writeHead(answer.status, { "content-type": "application/json" });
  response.end(JSON.stringify(answer.body));
}

/**
 * Listens on `--host` and `--port` (0 is a free port), and records the port in `--port-file`.
 * The first part of each request's path must be `--key`: these servers run programs and spend on a model.
 */
export function listen(
  handler: (request: IncomingMessage, response: ServerResponse, url: URL, path: string[]) => void
): void {
  const key = argument("key");
  const portFile = argument("port-file");
  const server = createServer((request, response) => {
    const url = new URL(request.url ?? "/", "http://trial");
    const [given, ...path] = url.pathname.split("/").filter((part) => part !== "");
    if (given === key) handler(request, response, url, path.map(decodeURIComponent));
    else answerJson(response, { status: 404, body: { error: "no such path" } });
  });
  server.requestTimeout = 0;
  server.headersTimeout = 0;
  server.keepAliveTimeout = 3_600_000;
  server.listen(Number(argument("port")), argument("host"), () => {
    writeFileSync(portFile, String((server.address() as AddressInfo).port));
  });
}

/** Serves JSON over HTTP; an error in the handler becomes a 500 with its message. */
export function serveJson(handler: (request: JsonRequest) => Promise<Answer>): void {
  listen((request, response, url, path) => {
    void (async () => {
      const text = await readBody(request);
      return handler({
        method: request.method ?? "GET",
        path,
        query: url.searchParams,
        body: text === "" ? {} : (JSON.parse(text) as Json),
      });
    })()
      .catch((error: unknown) => ({ status: 500, body: { error: String(error) } }))
      .then((answer) => {
        if (!response.destroyed) answerJson(response, answer);
      });
  });
}

/** Posts JSON and reads a JSON answer, where an empty one is `{}`; an answer other than 2xx is an error. */
export async function post(url: string, body: Json, signal?: AbortSignal): Promise<Json> {
  const response = await fetch(url, {
    ...(signal === undefined ? {} : { signal }),
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify(body),
  });
  const text = await response.text();
  if (!response.ok)
    throw new Error(`POST ${url.replace(/\/\/[^/]+\/[^/]+/, "")}: ${response.status} ${text}`);
  return text === "" ? {} : (JSON.parse(text) as Json);
}

/** Gets a JSON answer, where an empty one is `{}`; an answer other than 2xx is an error. */
export async function get(url: string, signal?: AbortSignal): Promise<Json> {
  const response = await fetch(url, signal === undefined ? {} : { signal });
  const text = await response.text();
  if (!response.ok)
    throw new Error(`GET ${url.replace(/\/\/[^/]+\/[^/]+/, "")}: ${response.status} ${text}`);
  return text === "" ? {} : (JSON.parse(text) as Json);
}

/** Reads the value of a required `--name value` argument. */
export function argument(name: string): string {
  const value = optionalArgument(name);
  if (value === undefined) throw new Error(`--${name} is required`);
  return value;
}

/** Reads an optional `--name value` argument. */
export function optionalArgument(name: string): string | undefined {
  const index = process.argv.indexOf(`--${name}`);
  return index < 0 ? undefined : process.argv[index + 1];
}
