import { expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { checkProcessCommand } from "../../../skills/owner-proxy/scripts/lib/dispatch-visible-write.ts";

const transport = new URL(
  "../../../skills/owner-proxy/scripts/kinds/dispatch/transport.ts",
  import.meta.url
).pathname;
const requiredRead = new URL(
  "../../../skills/owner-proxy/scripts/lib/judge-read-failures.ts",
  import.meta.url
).pathname;
const dispatch = new URL("../../../packages/envoy-client/bin/dispatch.ts", import.meta.url)
  .pathname;
const fixtureBearer = "fixture-owner-bearer";

const broker = `#!/bin/sh
[ "$1" = READER=DISPATCH_TOKEN ] || exit 91
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done
[ "$1" = -- ] && [ "$2" = dispatch ] || exit 92
shift 2
unset AGENT_SECRETS_MACHINE_IDENTITY
if [ -n "$FIXTURE_CLI_WARNING" ]; then printf '%s\\n' "$FIXTURE_CLI_WARNING" >&2; fi
DISPATCH_TOKEN="$FIXTURE_RELEASED_BEARER" exec "$FIXTURE_BUN" "$FIXTURE_DISPATCH" "$@"
`;

async function verifyOwnerRead(fileSelectors: boolean, unavailable?: number, warning?: string) {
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
        : new Response(null, { status: unavailable ?? 404 });
    },
  });
  try {
    const driver = join(directory, "read.ts");
    writeFileSync(join(directory, "agent-secrets"), broker, { mode: 0o700 });
    writeFileSync(
      driver,
      `import { readAsDispatchOwner } from ${JSON.stringify(transport)};
import { UnreadableJudgeFact } from ${JSON.stringify(requiredRead)};
const config = {
  owner: { email: "owner@example.com", github: "example-owner" },
  credentials: { dispatch: { read: "READER" }, grant_ttl: 60000 },
};
try {
  const value = await readAsDispatchOwner(config, ${JSON.stringify(unavailable ? "/api/v1/whoami" : "/auth/whoami")});
  console.log(JSON.stringify({ value, parentBroker: process.env.DISPATCH_TOKEN_BROKER }));
} catch (error) {
  console.log(JSON.stringify({ answeredWithoutFact: error instanceof UnreadableJudgeFact }));
}
`
    );
    const child = Bun.spawn([process.execPath, driver], {
      cwd: directory,
      env: {
        PATH: `${directory}:${process.env.PATH}`,
        XDG_CONFIG_HOME: join(directory, "config"),
        FIXTURE_RELEASED_BEARER: fixtureBearer,
        DISPATCH_URL: server.url.href,
        DISPATCH_TOKEN_BROKER: "1",
        ...(warning && { FIXTURE_CLI_WARNING: warning }),
        ...(fileSelectors && {
          DISPATCH_TOKEN_BROKER_READ: "1",
          DISPATCH_TOKEN_BROKER_AS_OF: "2000-01-01T00:00:00Z",
          DISPATCH_TOKEN_FILE: join(directory, "unread-token"),
          DISPATCH_BROKER_TOKEN_FILE: join(directory, "unread-broker-token"),
          DISPATCH_BROKER_DPOP_KEY_FILE: join(directory, "unread-broker-key"),
        }),
        AGENT_SECRETS_MACHINE_IDENTITY: "fixture-machine",
        FIXTURE_BUN: process.execPath,
        FIXTURE_DISPATCH: dispatch,
      },
      stdout: "pipe",
      stderr: "pipe",
    });
    const [code, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    expect(code, stderr || stdout).toBe(0);
    if (unavailable) {
      expect(verified).toContain("/api/v1/whoami");
      expect(JSON.parse(stdout)).toEqual({
        answeredWithoutFact: unavailable === 404 || unavailable === 410,
      });
    } else {
      expect(JSON.parse(stdout)).toEqual({
        value: { kind: "user", login: "owner@example.com", event_head: "42" },
        parentBroker: "1",
      });
      expect(verified).toEqual(["/auth/whoami"]);
    }
  } finally {
    server.stop(true);
    rmSync(directory, { recursive: true });
  }
}

test(
  "the released owner bearer works when the parent forces broker routing",
  () => verifyOwnerRead(false),
  25_000
);

test(
  "inherited token files cannot override the released owner bearer",
  () => verifyOwnerRead(true),
  25_000
);

test.each([{ status: 404 }, { status: 410 }, { status: 503 }])(
  "the attested owner read preserves the outcome of HTTP $status",
  ({ status }) => verifyOwnerRead(false, status),
  25_000
);

test(
  "the attested owner read preserves HTTP 410 after a CLI warning",
  () => verifyOwnerRead(false, 410, "dispatch: warning: synthetic credential is near expiry"),
  25_000
);

test("the daily learning worker uses the existing lock and its exact event-store query shape", () => {
  const worker = new URL(
    "../../../skills/owner-proxy/scripts/lib/learning-daily-command.ts",
    import.meta.url
  ).pathname;
  const command = [
    "flock",
    "-n",
    "-E",
    "73",
    "-F",
    "/fixture/learning.lock",
    process.execPath,
    worker,
    "/fixture/config.yaml",
  ];
  const query = [
    "tq",
    "sql",
    "--format",
    "JSONEachRow",
    "--param",
    "owner=owner@example.test",
    "--param",
    "from=2026-01-01 00:00:00.000",
    "--param",
    "to=2026-01-02 00:00:00.000",
    "--param",
    "after=0",
    "--param",
    "head=42",
    "-",
  ];
  expect(() => checkProcessCommand(command.with(7, `${worker}.other`))).toThrow();
  expect(() => checkProcessCommand(query.with(1, "run"))).toThrow();
  expect(() => checkProcessCommand(query.with(14, "/fixture/query.sql"))).toThrow();
  expect(() => checkProcessCommand(command)).not.toThrow();
  expect(() => checkProcessCommand(query)).not.toThrow();
});
