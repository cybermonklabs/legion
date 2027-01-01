import assert from "node:assert/strict";
import { appendFileSync, existsSync, readFileSync } from "node:fs";

const metadata =
  "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token";
const publish =
  "https://us-central1-pubsub.googleapis.com/v1/projects/theorem-agent-infra/topics/owner-proxy-downtime:publish";
const token = "fixture-monitoring-token";

export function installMonitoringPublishFixture(nonce?: string) {
  const fetch = globalThis.fetch;
  const fixture: typeof fetch = Object.assign(
    (url: Parameters<typeof fetch>[0], init?: Parameters<typeof fetch>[1]) => {
      const headers = new Headers(init?.headers);
      if (url === metadata) {
        assert.equal(headers.get("Metadata-Flavor"), "Google");
        return Promise.resolve(Response.json({ access_token: token }));
      }
      if (url === publish) {
        assert.equal(headers.get("Authorization"), `Bearer ${token}`);
        const { messages } = JSON.parse(String(init?.body));
        assert.equal(messages.length, 1);
        const { owner, nonce: requested } = JSON.parse(
          Buffer.from(messages[0].data, "base64").toString()
        );
        assert.equal(owner, messages[0].orderingKey);
        if (nonce !== undefined) assert.equal(requested, nonce);
        return Promise.resolve(Response.json({ messageIds: ["fixture-monitoring-publish"] }));
      }
      return fetch(url, init);
    },
    { preconnect: fetch.preconnect }
  );
  globalThis.fetch = fixture;
}

interface SpawnOptions {
  cmd: string[];
  env?: NodeJS.ProcessEnv;
  stdin?: Blob | string;
}

export function installMonitoringStartFixture(issue: string, markerFile: string) {
  installMonitoringPublishFixture();
  const path = `/api/v1/issues/${issue}`;
  const rows = () =>
    existsSync(markerFile)
      ? readFileSync(markerFile, "utf8")
          .split("\n")
          .filter(Boolean)
          .map((row) => JSON.parse(row))
      : [];
  Bun.spawn = new Proxy(Bun.spawn, {
    apply(spawn, receiver, args: [SpawnOptions | string[], SpawnOptions?]) {
      const first = args[0];
      const [command, ...argv] = Array.isArray(first) ? first : first.cmd;
      const options = Array.isArray(first) ? args[1] : first;
      const [verb, pathFlag, request, methodFlag, method] = argv;
      const result = async () => {
        if (command === "agent-secrets" && verb === "DATADOG_HOST_INTAKE=DD_API_KEY") return "";
        if (command !== "dispatch" || verb !== "api" || pathFlag !== "--path") return;
        if (request?.startsWith(`${path}/events?`)) {
          return JSON.stringify(
            rows()
              .map((row, index) => ({
                type: "comment.created",
                issue_key: issue,
                id: index + 1,
                seq: index + 1,
                actor: row.author,
                payload: row,
              }))
              .reverse()
          );
        }
        if (request !== `${path}/comments` || methodFlag !== "--method" || method !== "POST")
          return;
        assert.equal(argv[5], "--idempotency-key");
        assert.ok(argv[6]);
        assert.equal(argv[7], "--keyed-outcome");
        const stdin = options?.stdin;
        const { body } = JSON.parse(stdin instanceof Blob ? await stdin.text() : String(stdin));
        const receipt = {
          id: `marker-${rows().length + 1}`,
          body,
          author: { kind: "session", id: options?.env?.OMP_SESSION_ID, proven: true },
        };
        appendFileSync(markerFile, `${JSON.stringify(receipt)}\n`);
        return JSON.stringify({ status: "created", receipt });
      };
      const intake = command === "agent-secrets" && verb === "DATADOG_HOST_INTAKE=DD_API_KEY";
      const marker = command === "dispatch" && request?.startsWith(`${path}/`);
      if (!intake && !marker) return Reflect.apply(spawn, receiver, args);
      const reply = result();
      return {
        exited: reply.then((value) => (value === undefined ? 2 : 0)),
        stdout: new ReadableStream({
          async start(controller) {
            const text = await reply;
            if (text) controller.enqueue(Buffer.from(text));
            controller.close();
          },
        }),
        stderr: new Blob().stream(),
        kill() {},
      };
    },
  });
}
