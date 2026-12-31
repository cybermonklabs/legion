import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { captureCommand } from "../../../skills/owner-proxy/scripts/lib/commands.ts";

const topic = "notifications.role.owner-proxy-example-owner";
const session = "12345678-1234-4321-8765-123456789abc";
const parent = "87654321-4321-1234-5678-abcdef123456";
const body = "Owner proxy reported source_unreadable.\n\nFixture source returned 503.";

async function fixture() {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-envoy-"));
  const path = join(directory, "envoy");
  const requests: { path: string; authorization: string | null; body: unknown }[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      requests.push({
        path: new URL(request.url).pathname,
        authorization: request.headers.get("authorization"),
        body: await request.json(),
      });
      return new Response("fixture receipt");
    },
  });
  await writeFile(
    path,
    `#!${process.execPath}\n` +
      `const target = Bun.argv.at(-1);\n` +
      `const route = target.startsWith('notifications.') ? 'publish' : 'send';\n` +
      `const response = await fetch(new URL('/v1/messages/' + route, process.env.ENVOY_URL), {\n` +
      `  method: 'POST', headers: {authorization: 'Bearer ' + process.env.ENVOY_TOKEN},\n` +
      `  body: JSON.stringify({target, message: await Bun.stdin.text()}),\n` +
      `});\n` +
      `console.log(await response.text());\n` +
      `if (!response.ok) process.exit(1);\n`,
    { mode: 0o700 }
  );
  const env = {
    ENVOY_URL: server.url.origin,
    ENVOY_TOKEN: "inherited-fixture-token",
    OMP_SESSION_ID: session,
    XDG_STATE_HOME: directory,
  };
  return {
    requests,
    send(target: string, override: Record<string, string> = {}) {
      return captureCommand([path, "send", "--message-file", "-", target], {
        timeoutMs: 10_000,
        stdin: body,
        env: { ...env, ...override },
      });
    },
    async close() {
      server.stop(true);
      await rm(directory, { recursive: true, force: true });
    },
  };
}

test("an owner-proxy test cannot publish to its inherited Envoy hub", async () => {
  const hub = await fixture();
  try {
    const result = await hub.send(topic);
    expect(hub.requests).toEqual([]);
    expect(result).toMatchObject({ code: 0, envoyStubbed: true });
  } finally {
    await hub.close();
  }
});

test("an inherited Envoy hub cannot receive a direct parent message from a test", async () => {
  const hub = await fixture();
  try {
    const result = await hub.send(parent);
    expect(hub.requests).toEqual([]);
    expect(result).toMatchObject({ code: 0, envoyStubbed: true });
  } finally {
    await hub.close();
  }
});
