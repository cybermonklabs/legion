import { expect, test } from "bun:test";
import { chmod, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

const modulePath = new URL(
  "../../../skills/owner-proxy/scripts/kinds/follow/identity.ts",
  import.meta.url
).pathname;

test("a follow worker can prove its Dispatch session but cannot accept the owner or another session", async () => {
  const directory = await mkdtemp(join(tmpdir(), "follow-dispatch-identity-"));
  try {
    const shim = join(directory, "dispatch");
    await writeFile(
      shim,
      `#!/bin/sh
[ "$*" = 'api --path /auth/whoami' ] || exit 34
printf '%s\\n' "$FOLLOW_IDENTITY_FIXTURE"
`
    );
    await chmod(shim, 0o700);
    const run = async (actor: Record<string, unknown>) => {
      const child = Bun.spawn(
        [
          process.execPath,
          "-e",
          `import { requireDispatchSession } from ${JSON.stringify(modulePath)};
        await requireDispatchSession("session-fixture");`,
        ],
        {
          env: {
            ...process.env,
            PATH: `${directory}:${process.env.PATH ?? ""}`,
            FOLLOW_IDENTITY_FIXTURE: JSON.stringify(actor),
          },
          stdout: "ignore",
          stderr: "pipe",
        }
      );
      return { code: await child.exited, stderr: await new Response(child.stderr).text() };
    };
    for (const actor of [
      { kind: "user", login: "owner@example.test", scopes: ["approve"] },
      { kind: "agent", session: "another-session", scopes: [] },
      { kind: "agent", session: "session-fixture", scopes: ["approve"] },
    ]) {
      const rejected = await run(actor);
      expect(rejected.code).toBe(1);
      expect(rejected.stderr).toContain("the proxy's own Dispatch session credential");
    }
    expect(await run({ kind: "agent", session: "session-fixture", scopes: ["write"] })).toEqual({
      code: 0,
      stderr: "",
    });
  } finally {
    await rm(directory, { force: true, recursive: true });
  }
});
