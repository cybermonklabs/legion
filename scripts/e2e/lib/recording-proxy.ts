/**
 * The proxy scripts/e2e/dispatch-subscriber-reads.sh puts between Dispatch and the Envoy listener
 * (scripts/e2e/docs/dispatch-subscriber-reads.md): Dispatch's ENVOY_URL names it, and it forwards
 * every request to the listener and answers with the listener's answer. While its recording is
 * on, it appends each request it forwards to the record file as one line, `METHOD PATH?QUERY`.
 * Recording is switched on and off because Dispatch reads the whole session list by design for
 * other routes (the issue reads' route roster), which a run must not count as a subscriber read.
 *
 * Its own routes, which it never forwards: `POST /__record/on` and `POST /__record/off` switch the
 * recording, and `GET /__record/in-flight` answers how many forwarded requests the listener has not
 * answered yet, so a run turns recording on only once no earlier request is still on its way. It
 * listens on a port the kernel picks on 127.0.0.1 and prints it on its first line.
 *
 *   bun scripts/e2e/lib/recording-proxy.ts <listener origin> <record file>
 */
import { appendFileSync } from "node:fs";

const [upstream, recordFile] = process.argv.slice(2);
if (upstream === undefined || recordFile === undefined) {
  console.error("usage: bun scripts/e2e/lib/recording-proxy.ts <listener origin> <record file>");
  process.exit(2);
}

let recording = false;
let inFlight = 0;

function control(method: string, path: string): Response {
  if (method === "POST" && (path === "/__record/on" || path === "/__record/off")) {
    recording = path === "/__record/on";
    return Response.json({ recording });
  }
  if (method === "GET" && path === "/__record/in-flight") {
    return Response.json({ in_flight: inFlight });
  }
  return Response.json(
    { error: `the recording proxy serves no ${method} ${path}` },
    { status: 404 }
  );
}

const server = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  async fetch(request) {
    const url = new URL(request.url);
    if (url.pathname.startsWith("/__record/")) return control(request.method, url.pathname);
    if (recording) appendFileSync(recordFile, `${request.method} ${url.pathname}${url.search}\n`);
    inFlight++;
    try {
      const headers = new Headers(request.headers);
      headers.delete("host");
      // fetch decodes a compressed answer, so the listener is asked for none: the answer passed on
      // is then the listener's bytes under the listener's headers.
      headers.delete("accept-encoding");
      const answer = await fetch(`${upstream}${url.pathname}${url.search}`, {
        body: ["GET", "HEAD"].includes(request.method) ? undefined : await request.arrayBuffer(),
        headers,
        method: request.method,
        redirect: "manual",
      });
      const body = [204, 304].includes(answer.status) ? null : await answer.arrayBuffer();
      const answered = new Headers(answer.headers);
      answered.delete("content-length");
      return new Response(body, { headers: answered, status: answer.status });
    } catch (error) {
      return Response.json(
        { error: `the recording proxy reached no listener at ${upstream}: ${String(error)}` },
        { status: 502 }
      );
    } finally {
      inFlight--;
    }
  },
});

console.log(`recording proxy on 127.0.0.1:${server.port}, forwarding to ${upstream}`);
