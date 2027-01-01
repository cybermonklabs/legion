import { expect, test } from "bun:test";
import { chmod, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { sourceAttribution } from "../../../skills/owner-proxy/scripts/kinds/follow/identity.ts";

const modulePath = new URL(
  "../../../skills/owner-proxy/scripts/kinds/follow/identity.ts",
  import.meta.url
).pathname;

const native = {
  kind: "agent",
  owner: "owner@example.test",
  session: "session-fixture",
  scopes: [],
  project: null,
  service: null,
  sign_in_required: false,
};

test.each([
  ["the native broker response", native, 0],
  ["a matching session on a personal token", { ...native, token_id: "token-fixture" }, 1],
  ["a person", { kind: "user", login: "owner@example.test", scopes: ["approve"] }, 1],
  ["another session", { ...native, session: "another-session" }, 1],
  ["approval scope", { ...native, scopes: ["approve"] }, 1],
  ["read scope", { ...native, scopes: ["read"] }, 1],
  ["a session awaiting sign-in", { ...native, sign_in_required: true }, 1],
] as const)(
  "B3 own-name identity accepts only the native broker session (%s)",
  async (_case, actor, code) => {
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
      const result = await run(actor);
      expect(result.code, result.stderr).toBe(code);
      if (code === 0) {
        expect(result.stdout).toBe('{"judge_session":"session-fixture","token_id":""}\n');
        expect(result.stderr).toBe("");
      }
    } finally {
      await rm(directory, { force: true, recursive: true });
    }
  }
);

const recordedSession = { kind: "session", id: "session-fixture", proven: true };
const recordedAct = { session: "session-fixture", session_proven: true };

test.each([
  ["ownerless broker", recordedSession, true],
  ["owned broker", { ...recordedSession, act: recordedAct }, true],
  [
    "explicit empty personal token",
    { ...recordedSession, act: { ...recordedAct, token_id: "" } },
    true,
  ],
  [
    "personal token",
    { ...recordedSession, act: { ...recordedAct, token_id: "token-fixture" } },
    false,
  ],
  ["detached session assertion", { ...recordedSession, proven: false, act: recordedAct }, false],
  [
    "conflicting session proof",
    { ...recordedSession, act: { ...recordedAct, session: "someone-else" } },
    false,
  ],
] as const)(
  "B3 own-name receipt uses the server-recorded session proof (%s)",
  (_case, actor, confirmed) => {
    expect(sourceAttribution(actor)).toEqual(
      confirmed ? { judge_session: "session-fixture", token_id: "" } : undefined
    );
  }
);
