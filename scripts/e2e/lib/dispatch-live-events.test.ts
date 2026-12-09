import { afterEach, expect, setDefaultTimeout, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard";
import type { Server } from "bun";
import { fixtureSecret } from "../../../packages/test-fixtures/src/fixture-secret";

// The rows wait on files, processes or local servers, which a loaded machine slows. Their bound
// is a hang guard, not a verdict, for every row of this file that states none of its own.
setDefaultTimeout(HANG_GUARD_MS);

const probe = join(import.meta.dir, "dispatch-live-events.ts");
const servers: Server<undefined>[] = [];
const scratchDirectories: string[] = [];

afterEach(() => {
  for (const server of servers.splice(0)) server.stop(true);
  for (const directory of scratchDirectories.splice(0))
    rmSync(directory, { force: true, recursive: true });
});

function scratch(): string {
  const directory = mkdtempSync(join(tmpdir(), "dispatch-live-events-"));
  scratchDirectories.push(directory);
  return directory;
}

async function run(
  ...args: string[]
): Promise<{ code: number; stderr: string; stdout: unknown[] }> {
  const child = Bun.spawn([process.execPath, probe, ...args], {
    stderr: "pipe",
    stdout: "pipe",
  });
  const [code, stderr, stdout] = await Promise.all([
    child.exited,
    new Response(child.stderr).text(),
    new Response(child.stdout).text(),
  ]);
  return {
    code,
    stderr,
    stdout: stdout
      .split("\n")
      .filter((line) => line !== "")
      .map((line) => JSON.parse(line)),
  };
}

// A whoami refusal can echo the cookie back, so the probe must redact it and
// name the refusal in one line rather than quote the whole body.
test("--from-whoami names a refusal that echoes the cookie in one line, the cookie redacted", async () => {
  const directory = scratch();
  const cookieFile = join(directory, "cookie");
  const cookie = `dispatch_session=${fixtureSecret("cookie")}`;
  writeFileSync(cookieFile, `${cookie}\n`, { mode: 0o600 });
  const server = Bun.serve({
    fetch(request) {
      if (new URL(request.url).pathname !== "/auth/whoami") {
        return new Response("not found", { status: 404 });
      }
      return Response.json(
        {
          error: "not signed in",
          you_sent: request.headers.get("cookie"),
          detail: "x".repeat(400),
        },
        { status: 401 }
      );
    },
    hostname: "127.0.0.1",
    port: 0,
  });
  servers.push(server);

  const result = await run(
    "--url",
    `http://127.0.0.1:${server.port}`,
    "--cookie-file",
    cookieFile,
    "--from-whoami"
  );

  expect(result.code).toBe(1);
  expect(result.stderr).toStartWith(
    "dispatch-live-events: GET /auth/whoami answered 401 with a body that is not a sign-in answer " +
      'naming its event_head ("{\\"error\\":\\"not signed in\\",\\"you_sent\\":\\"[redacted]\\"'
  );
  expect(result.stderr).not.toContain(cookie.slice("dispatch_session=".length));
  expect(result.stderr).not.toContain("dispatch_session=");
  expect(result.stderr.trimEnd()).not.toContain("\n");
  expect(result.stderr.length).toBeLessThan(400);
  expect(result.stdout).toEqual([]);
});
