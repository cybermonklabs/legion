import { expect, test } from "bun:test";
import { chmod, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

const modulePath = new URL(
  "../../../skills/owner-proxy/scripts/kinds/follow/identity.ts",
  import.meta.url
).pathname;

test("round four B3 a Dispatch follow identity proves the exact credential and session", async () => {
  const directory = await mkdtemp(join(tmpdir(), "follow-dispatch-identity-"));
  try {
    const shim = join(directory, "dispatch");
    await writeFile(
      shim,
      `#!/bin/sh
case "$*" in
  'api --path /auth/whoami') printf '%s\\n' '{"kind":"user","login":"owner@example.test","scopes":[]}' ;;
  'api --path /api/v1/whoami') printf '%s\\n' "$FOLLOW_IDENTITY_FIXTURE" ;;
  *) exit 34 ;;
esac
`
    );
    await chmod(shim, 0o700);
    const run = async (actor: Record<string, unknown>) => {
      const child = Bun.spawn(
        [
          process.execPath,
          "-e",
          `import { requireDispatchSession } from ${JSON.stringify(modulePath)};
        console.log(JSON.stringify(await requireDispatchSession("session-fixture")));`,
        ],
        {
          env: {
            ...process.env,
            PATH: `${directory}:${process.env.PATH ?? ""}`,
            FOLLOW_IDENTITY_FIXTURE: JSON.stringify(actor),
          },
          stdout: "pipe",
          stderr: "pipe",
        }
      );
      const [code, stdout, stderr] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      return { code, stdout, stderr };
    };
    for (const actor of [
      { kind: "agent", session: "session-fixture", scopes: [] },
      { kind: "user", login: "owner@example.test", scopes: ["approve"] },
      { kind: "agent", session: "another-session", scopes: [] },
      { kind: "agent", session: "session-fixture", scopes: ["approve"] },
      { kind: "agent", session: "session-fixture", scopes: ["read"] },
      { kind: "agent", session: "session-fixture", scopes: [], sign_in_required: true },
    ]) {
      const rejected = await run(actor);
      expect(rejected.code).toBe(1);
    }
    expect(
      await run({
        kind: "agent",
        owner: "owner@example.test",
        session: "session-fixture",
        token_id: "token-fixture",
        scopes: [],
        project: null,
        service: null,
        sign_in_required: false,
      })
    ).toEqual({
      code: 0,
      stdout: '{"judge_session":"session-fixture","token_id":"token-fixture"}\n',
      stderr: "",
    });
  } finally {
    await rm(directory, { force: true, recursive: true });
  }
});
