import { afterEach, describe, expect, test } from "bun:test";
import path from "node:path";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import type { Subprocess } from "bun";

const CHILD = path.join(import.meta.dir, "..", "test", "host-stop-pane.ts");
const SCRATCH = temporaryDirectory("host-stop-pane");

const ROW_TIMEOUT_MS = 30_000;

const children = new Set<Subprocess>();

afterEach(async () => {
  for (const child of children) {
    child.kill("SIGKILL");
    await child.exited;
  }
  children.clear();
});

type Kind = "pane" | "controller";

function startClaim(kind: Kind, ready: "at-stop" | "now") {
  const child = Bun.spawn([process.execPath, CHILD], {
    cwd: SCRATCH,
    env: {
      PATH: process.env.PATH ?? "",
      HOME: SCRATCH,
      TMPDIR: SCRATCH,
      XDG_STATE_HOME: path.join(SCRATCH, "state"),
      XDG_DATA_HOME: path.join(SCRATCH, "data"),
      XDG_CACHE_HOME: path.join(SCRATCH, "cache"),
      LEGION_BOOT_TOKEN: fixtureSecret("boot"),
      LEGION_STATE_DIR: SCRATCH,
      LEGION_PROJECT: "legion",
      LEGION_SLACK_CHANNELS: "",
      LEGION_DAEMON_URL: "http://daemon.test",
      ...(kind === "controller" ? { LEGION_CONTROLLER: "1" } : {}),
      HOST_STOP_PANE_KIND: kind,
      HOST_STOP_PANE_READY: ready,
    },
    stdin: "ignore",
    stdout: "pipe",
    stderr: "ignore",
  });
  children.add(child);
  const first = Promise.withResolvers<void>();
  const lines = (async () => {
    const decoder = new TextDecoder();
    let text = "";
    for await (const chunk of child.stdout) {
      text += decoder.decode(chunk, { stream: true });
      if (text.includes("\n")) first.resolve();
    }
    first.resolve();
    return text.split("\n").filter((line) => line !== "");
  })();
  return { child, ready: first.promise, lines };
}

async function ended(child: Subprocess): Promise<number> {
  const status = await child.exited;
  children.delete(child);
  return status;
}

describe("a claim the daemon refuses while Oh My Pi's stop runs", () => {
  test.each(["pane", "controller"] as const)(
    "a %s exits only after pi-envoy's stop has sent its DELETE",
    async (kind) => {
      useRowGuard(ROW_TIMEOUT_MS);
      const claim = startClaim(kind, "at-stop");
      await settled("the claim process's first line", claim.ready);
      claim.child.kill("SIGTERM");
      const status = await ended(claim.child);

      expect(await claim.lines).toEqual(["ready", "release", "delete"]);
      expect(status).toBe(143);
    },
    ROW_TIMEOUT_MS
  );

  test.each(["pane", "controller"] as const)(
    "a %s with no stop begun exits at once, with status 1",
    async (kind) => {
      const claim = startClaim(kind, "now");
      const status = await ended(claim.child);

      expect(await claim.lines).toEqual(["ready", "exit 1", "release"]);
      expect(status).toBe(1);
    },
    ROW_TIMEOUT_MS
  );
});
