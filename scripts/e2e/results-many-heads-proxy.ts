// The capturing proxy results-many-heads.sh puts between the `dispatch` command and envoy-dispatch
// (scripts/e2e/docs/results-many-heads.md). It forwards each request unchanged, streams each
// answer back as it arrives, and records the exchange in <dir>/<n>.json beside the answer's bytes
// in <dir>/<n>.body:
//
//   {"n","method","path","request_headers","t0","t_headers","t_end","status","response_headers",
//    "bytes","complete","client_aborted","upstream_error"}
//
// The server logs `status=200` for an answer whose client gave up and wrote only part of it, so
// `complete` is true only when the upstream body ended and every byte reached the client. The
// Authorization, Cookie, Set-Cookie and DPoP headers are recorded as "<redacted>", so no credential
// reaches a file. t0 is when the request reached the proxy, t_headers when the upstream's status
// line arrived, t_end when the body ended or was cut, each in milliseconds since the epoch. A
// record with no t_end is an exchange still open.
//
//   RESULTS_MANY_HEADS_PROXY_PORT=<port> RESULTS_MANY_HEADS_PROXY_UPSTREAM=<envoy-dispatch url> \
//     RESULTS_MANY_HEADS_PROXY_DIR=<dir> bun results-many-heads-proxy.ts
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const port = Number(process.env.RESULTS_MANY_HEADS_PROXY_PORT ?? "");
const upstream = process.env.RESULTS_MANY_HEADS_PROXY_UPSTREAM ?? "";
const dir = process.env.RESULTS_MANY_HEADS_PROXY_DIR ?? "";
if (!Number.isInteger(port) || port <= 0 || upstream === "" || dir === "") {
  process.stderr.write(
    "usage: RESULTS_MANY_HEADS_PROXY_PORT=<port> RESULTS_MANY_HEADS_PROXY_UPSTREAM=<url> RESULTS_MANY_HEADS_PROXY_DIR=<dir> bun results-many-heads-proxy.ts\n"
  );
  process.exit(2);
}
mkdirSync(dir, { recursive: true });

const secretHeaders: Readonly<Record<string, true>> = {
  authorization: true,
  cookie: true,
  dpop: true,
  "set-cookie": true,
};

function recordedHeaders(headers: Headers): Record<string, string> {
  const out: Record<string, string> = {};
  headers.forEach((value, name) => {
    out[name] = secretHeaders[name.toLowerCase()] ? "<redacted>" : value;
  });
  return out;
}

const now = () => performance.timeOrigin + performance.now();
let seq = 0;

/** Serves `options`, waiting for the port while the cell before this one still holds it: its
 *  proxy has exited by the time this one starts, but the kernel can hold its listening socket a
 *  moment longer, and every cell of a run uses the one port. */
function serveWhenTheCellBeforeLetsGo(options: Bun.ServeOptions): Bun.Server {
  const until = Date.now() + 30_000;
  for (;;) {
    try {
      return Bun.serve(options);
    } catch (error) {
      const held =
        typeof error === "object" &&
        error !== null &&
        "code" in error &&
        error.code === "EADDRINUSE";
      if (!held || Date.now() >= until) throw error;
      Bun.sleepSync(200);
    }
  }
}

const server = serveWhenTheCellBeforeLetsGo({
  hostname: "127.0.0.1",
  idleTimeout: 0,
  port,
  async fetch(request) {
    server.timeout(request, 0);
    const n = ++seq;
    const url = new URL(request.url);
    const record: Record<string, unknown> = {
      method: request.method,
      n,
      path: `${url.pathname}${url.search}`,
      request_headers: recordedHeaders(request.headers),
      t0: now(),
    };
    const chunks: Uint8Array[] = [];
    const write = () => {
      const bytes = Buffer.concat(chunks);
      record.bytes = bytes.byteLength;
      writeFileSync(join(dir, `${n}.body`), bytes);
      writeFileSync(join(dir, `${n}.json`), `${JSON.stringify(record, null, 2)}\n`);
    };
    // A provisional record, with no t_end, marks the exchange open until it ends.
    write();
    const headers = new Headers(request.headers);
    headers.delete("host");
    let answer: Response;
    try {
      answer = await fetch(new URL(String(record.path), upstream), {
        body:
          request.method === "GET" || request.method === "HEAD"
            ? undefined
            : await request.arrayBuffer(),
        headers,
        method: request.method,
        redirect: "manual",
        signal: request.signal,
      });
    } catch (error) {
      record.t_end = now();
      record.client_aborted = request.signal.aborted;
      record.upstream_error = String(error);
      record.complete = false;
      write();
      return new Response(null, { status: 502 });
    }
    record.t_headers = now();
    record.status = answer.status;
    record.response_headers = recordedHeaders(answer.headers);
    const out = new Headers(answer.headers);
    out.delete("content-encoding");
    out.delete("content-length");
    const reader = answer.body?.getReader();
    if (reader === undefined) {
      record.t_end = now();
      record.complete = true;
      write();
      return new Response(null, { headers: out, status: answer.status });
    }
    const stream = new ReadableStream<Uint8Array>({
      cancel(reason) {
        record.t_end = now();
        record.complete = false;
        record.client_aborted = true;
        record.upstream_error = `client cancelled: ${String(reason)}`;
        write();
        void reader.cancel(reason);
      },
      async pull(controller) {
        try {
          const { done, value } = await reader.read();
          if (done) {
            record.t_end = now();
            record.complete = true;
            write();
            controller.close();
            return;
          }
          chunks.push(value);
          controller.enqueue(value);
        } catch (error) {
          record.t_end = now();
          record.complete = false;
          record.client_aborted = request.signal.aborted;
          record.upstream_error = String(error);
          write();
          controller.error(error);
        }
      },
    });
    return new Response(stream, { headers: out, status: answer.status });
  },
});

console.log(
  `results-many-heads proxy on 127.0.0.1:${server.port} -> ${upstream}, exchanges in ${dir}`
);
