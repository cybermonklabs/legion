const [listener, evidence] = process.argv.slice(2);
if (!listener || !evidence) throw new Error("expected listener URL and evidence directory");

const pending = new Map<string, { headers: Headers; body: string }>();
const released = new Set<string>();
const forward = (headers: Headers, body: string) =>
  fetch(`${listener}/webhook/github`, {
    method: "POST",
    headers,
    body,
    signal: AbortSignal.timeout(15_000),
  });

const server = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  async fetch(request) {
    if (request.method !== "POST") return new Response(null, { status: 405 });
    const path = new URL(request.url).pathname;
    if (path === "/webhook/github") {
      const body = await request.text();
      const headers = new Headers(request.headers);
      headers.delete("host");
      const kind = headers.get("X-GitHub-Event");
      if (kind === "check_run") {
        const payload = JSON.parse(body);
        const run = payload.check_run;
        if (
          payload.action === "completed" &&
          ["gate", "fixture-flaky-once"].includes(run.name) &&
          run.conclusion === "failure"
        ) {
          const id = String(run.id);
          if (!/^\d+$/.test(id) || pending.has(id) || released.has(id))
            return new Response("invalid or duplicate check run", { status: 409 });
          pending.set(id, { headers, body });
          await Bun.write(`${evidence}/held-${id}.json`, JSON.stringify(run));
          return new Response("held by the fixture, not yet delivered", { status: 202 });
        }
      }
      return forward(headers, body);
    }
    const id = /^\/release\/(\d+)$/.exec(path)?.[1];
    const event = id && pending.get(id);
    if (!id || !event) return new Response(null, { status: 404 });
    const response = await forward(event.headers, event.body);
    if (response.ok) {
      released.add(id);
      pending.delete(id);
      await Bun.write(
        `${evidence}/released-${id}.json`,
        JSON.stringify({
          check_run: Number(id),
          delivery: event.headers.get("X-GitHub-Delivery"),
          status: response.status,
        })
      );
    }
    return response;
  },
});
console.log(`A2 webhook hold on 127.0.0.1:${server.port}`);
