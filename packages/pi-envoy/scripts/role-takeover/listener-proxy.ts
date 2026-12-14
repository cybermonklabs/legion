#!/usr/bin/env bun
/**
 * listener-proxy.ts — one client instance's HTTP path to the Envoy listener, for
 * `scripts/smoke-role-takeover.sh` only.
 *
 * Every client process in that smoke reaches the listener through a proxy of its own, so the
 * smoke reads what each client sent and what the listener answered it without instrumenting any
 * client code: the Oh My Pi extension and the Claude Code channel server run exactly as they
 * ship. Each request and its answer is appended to `--log` as one JSON line:
 *
 *   {"seq":1,"label":"omp-a","at":1761,"method":"POST","path":"/v1/roles/set","status":409,
 *    "request":{...},"response":{...},"ms":3}
 *
 * It listens on a port of 127.0.0.1 the kernel chooses and prints
 * `listener-proxy <label> ready on <port>` once it does, which is how the smoke learns the port:
 * a port the smoke picked and handed in would be any other process's to take first.
 *
 * `--hold <path>` holds each request for that path at the proxy, printing
 * `listener-proxy <label> held <method> <path>` as it arrives, until `POST /__smoke/release`
 * (answered by the proxy itself, `{"released":<count>}`) lets them on to the listener one at a
 * time in the order they came. Later requests for that path are not held, but still go one at a
 * time behind them, so the listener sees them in the order they came. A Claude Code channel
 * server claims its role as it starts, so the smoke holds that claim until the process the claim
 * is weighed against has answered for its own, and the process's start is no part of the live
 * window the claim must land in. A held request is logged when the listener was asked (`at`),
 * with the time it waited (`held_ms`). A client that gives up on a held request asks again on its
 * next heartbeat; the proxy still forwards the one it gave up on.
 *
 * Usage: bun listener-proxy.ts --upstream <url> --log <file> --label <name> [--hold <path>]
 */
import { appendFileSync } from "node:fs";

interface Options {
  readonly upstream: string;
  readonly log: string;
  readonly label: string;
  readonly hold: string | undefined;
}

function parseOptions(argv: readonly string[]): Options {
  const values = new Map<string, string>();
  for (let index = 0; index < argv.length; index += 2) {
    const name = argv[index];
    const value = argv[index + 1];
    if (name === undefined || !name.startsWith("--") || value === undefined) {
      throw new Error(`listener-proxy: expected --name value pairs, got ${argv.join(" ")}`);
    }
    values.set(name.slice(2), value);
  }
  const upstream = values.get("upstream");
  const log = values.get("log");
  const label = values.get("label");
  if (upstream === undefined) throw new Error("listener-proxy: --upstream is required");
  if (log === undefined) throw new Error("listener-proxy: --log is required");
  if (label === undefined) throw new Error("listener-proxy: --label is required");
  return { upstream: upstream.replace(/\/$/, ""), log, label, hold: values.get("hold") };
}

const options = parseOptions(process.argv.slice(2));

let seq = 0;

/** The body as the log should carry it: parsed JSON where it is JSON, else the text, else null. */
function logBody(text: string): unknown {
  if (text === "") return null;
  try {
    return JSON.parse(text) as unknown;
  } catch {
    return text;
  }
}

function record(entry: Record<string, unknown>): void {
  appendFileSync(options.log, `${JSON.stringify(entry)}\n`);
}

/** The path this proxy answers itself, never the listener: it lets the held requests on. */
const RELEASE_PATH = "/__smoke/release";

const release = Promise.withResolvers<void>();
let released = false;
let held = 0;
// The held path's requests reach the listener one at a time, in the order they came, so the
// listener weighs them in that order once they are let on.
let turn: Promise<unknown> = release.promise;

/** Sends one request on to the listener and logs it with the answer. `heldSince` is when a request
 *  the proxy held arrived. */
async function forward(
  request: Request,
  url: URL,
  body: string,
  heldSince?: number
): Promise<Response> {
  const headers = new Headers(request.headers);
  headers.delete("host");
  headers.delete("content-length");
  const started = Date.now();
  seq += 1;
  const entry = {
    seq,
    label: options.label,
    // The wall clock the smoke orders one client's requests against another's by.
    at: started,
    method: request.method,
    path: url.pathname,
    query: url.search,
    request: logBody(body),
    ...(heldSince === undefined ? {} : { held_ms: started - heldSince }),
  };
  let answer: Response;
  try {
    answer = await fetch(`${options.upstream}${url.pathname}${url.search}`, {
      method: request.method,
      headers,
      ...(body === "" ? {} : { body }),
    });
  } catch (error) {
    record({ ...entry, status: 0, response: String(error), ms: Date.now() - started });
    return Response.json({ error: "the listener did not answer the proxy" }, { status: 502 });
  }
  const text = await answer.text();
  record({ ...entry, status: answer.status, response: logBody(text), ms: Date.now() - started });
  const answerHeaders = new Headers(answer.headers);
  answerHeaders.delete("content-encoding");
  answerHeaders.delete("content-length");
  return new Response(text === "" ? null : text, {
    status: answer.status,
    headers: answerHeaders,
  });
}

const server = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  idleTimeout: 0,
  async fetch(request: Request): Promise<Response> {
    const url = new URL(request.url);
    if (url.pathname === RELEASE_PATH) {
      if (options.hold === undefined) {
        return Response.json({ error: "this proxy holds no path" }, { status: 404 });
      }
      const count = released ? 0 : held;
      released = true;
      release.resolve();
      return Response.json({ released: count });
    }
    const body = request.method === "GET" || request.method === "HEAD" ? "" : await request.text();
    if (url.pathname !== options.hold) return forward(request, url, body);
    const heldSince = released ? undefined : Date.now();
    if (!released) {
      held += 1;
      process.stdout.write(
        `listener-proxy ${options.label} held ${request.method} ${url.pathname}\n`
      );
    }
    const answer = turn.then(() => forward(request, url, body, heldSince));
    turn = answer.catch(() => undefined);
    return answer;
  },
});

process.stdout.write(`listener-proxy ${options.label} ready on ${server.port}\n`);
