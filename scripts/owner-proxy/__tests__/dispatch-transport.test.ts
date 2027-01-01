import { expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { readAsDispatchOwner } from "../../../skills/owner-proxy/scripts/kinds/dispatch/transport.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";

const dispatch = new URL("../../../packages/envoy-client/bin/dispatch.ts", import.meta.url).pathname;
const fixtureBearer = "fixture-owner-bearer";

const broker = `#!/bin/sh
[ "$1" = READER=DISPATCH_TOKEN ] || exit 91
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done
[ "$1" = -- ] && [ "$2" = dispatch ] || exit 92
shift 2
unset AGENT_SECRETS_MACHINE_IDENTITY
cd "\${0%/*}" || exit 93
DISPATCH_TOKEN="$FIXTURE_RELEASED_BEARER" exec "$FIXTURE_BUN" "$FIXTURE_DISPATCH" "$@"
`;

async function verifyOwnerRead(fileSelectors: boolean) {
  const directory = mkdtempSync(join(tmpdir(), "owner-proxy-dispatch-"));
  const verified: string[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      if (request.headers.get("Authorization") !== `Bearer ${fixtureBearer}`) {
        return new Response(null, { status: 401 });
      }
      const path = new URL(request.url).pathname;
      verified.push(path);
      return path === "/auth/whoami"
        ? Response.json({ kind: "user", login: "owner@example.com", event_head: "42" })
        : new Response(null, { status: 404 });
    },
  });
  const env = {
    PATH: `${directory}:${process.env.PATH}`,
    XDG_CONFIG_HOME: join(directory, "config"),
    FIXTURE_RELEASED_BEARER: fixtureBearer,
    DISPATCH_URL: server.url.href,
    DISPATCH_TOKEN_BROKER: "1",
    DISPATCH_TOKEN_BROKER_READ: fileSelectors ? "1" : undefined,
    DISPATCH_TOKEN_BROKER_AS_OF: fileSelectors ? "2000-01-01T00:00:00Z" : undefined,
    DISPATCH_TOKEN_FILE: fileSelectors ? join(directory, "unread-token") : undefined,
    DISPATCH_BROKER_TOKEN_FILE: fileSelectors ? join(directory, "unread-broker-token") : undefined,
    DISPATCH_BROKER_DPOP_KEY_FILE: fileSelectors ? join(directory, "unread-broker-key") : undefined,
    AGENT_SECRETS_MACHINE_IDENTITY: "fixture-machine",
    FIXTURE_BUN: process.execPath,
    FIXTURE_DISPATCH: dispatch,
  };
  const previous = Object.keys(env).map((key) => [key, process.env[key]] as const);
  try {
    for (const [key, value] of Object.entries(env)) {
      if (value === undefined) delete process.env[key];
      else process.env[key] = value;
    }
    writeFileSync(join(directory, "agent-secrets"), broker, { mode: 0o700 });
    const config = {
      owner: { email: "owner@example.com", github: "example-owner" },
      credentials: { dispatch: { read: "READER" }, grant_ttl: 60000 },
    } as ProxyConfig;
    const value = await readAsDispatchOwner(config, "/auth/whoami");
    expect(value).toEqual({ kind: "user", login: "owner@example.com", event_head: "42" });
    expect(process.env.DISPATCH_TOKEN_BROKER).toBe("1");
    expect(verified).toEqual(["/auth/whoami"]);
  } finally {
    for (const [key, value] of previous) {
      if (value === undefined) delete process.env[key];
      else process.env[key] = value;
    }
    server.stop(true);
    rmSync(directory, { recursive: true });
  }
}

test(
  "the released owner bearer works when the parent forces broker routing",
  () => verifyOwnerRead(false)
);

test(
  "inherited token files cannot override the released owner bearer",
  () => verifyOwnerRead(true)
);
