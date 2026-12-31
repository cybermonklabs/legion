import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const portSetting = process.env.RESULTS_MANY_HEADS_PROXY_PORT ?? "";
const port = portSetting === "" ? 0 : Number(portSetting);
const upstream = process.env.RESULTS_MANY_HEADS_PROXY_UPSTREAM ?? "";
const dir = process.env.RESULTS_MANY_HEADS_PROXY_DIR ?? "";
if (
  !Number.isInteger(port) ||
  port < 0 ||
  port > 65535 ||
  (portSetting !== "" && port === 0) ||
  upstream === "" ||
  dir === ""
) {
  process.stderr.write(
    "usage: [RESULTS_MANY_HEADS_PROXY_PORT=<port>] RESULTS_MANY_HEADS_PROXY_UPSTREAM=<url> RESULTS_MANY_HEADS_PROXY_DIR=<dir> bun results-many-heads-proxy.ts\n"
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

const server = Bun.serve({
  hostname: "127.0.0.1",
  idleTimeout: 0,
  port,
  async fetch(request) {
    server.timeout(request, 0);
    const n = ++seq;
    const url = new URL(request.url);
    const logicalRead = request.headers.get("x-results-logical-read");
    const record: Record<string, unknown> = {
      method: request.method,
      logical_read: logicalRead,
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
    write();
    const headers = new Headers(request.headers);
    headers.delete("host");
    headers.delete("x-results-logical-read");
    headers.set("user-agent", `${headers.get("user-agent") ?? ""} results-exchange/${n}`.trim());
    record.upstream_headers = recordedHeaders(headers);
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
    if (/^\/api\/v[12]\/issues\/[^/]+\/(results|checks)(\?|$)/.test(String(record.path))) {
      out.set("x-results-exchange", String(n));
    }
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
