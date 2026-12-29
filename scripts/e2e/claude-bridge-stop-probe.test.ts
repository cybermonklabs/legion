import { expect, onTestFinished, test } from "bun:test";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

const tap = join(import.meta.dir, "claude-bridge-stop-probe.ts");
const fixtureKey = "tap-test-key";

async function runTap(ending: string) {
  const scratch = await mkdtemp(join(tmpdir(), "claude-tap-"));
  onTestFinished(() => rm(scratch, { recursive: true }));
  const key = join(scratch, "key");
  const child = join(scratch, "launcher");
  const trace = join(scratch, "trace.jsonl");
  await writeFile(key, `${fixtureKey}\n`);
  await writeFile(
    child,
    `#!/bin/sh
IFS= read -r command || exit 13
if IFS= read -r extra; then exit 14; fi
printf 'answer for %s\nlast answer: %s' "$command" "$ANTHROPIC_API_KEY"
printf 'last diagnostic: %s' "$ANTHROPIC_API_KEY" >&2
${ending}
`,
    { mode: 0o755 }
  );
  const started = Bun.spawn([process.execPath, tap, "tap", trace, key, child, "fixture"], {
    stdin: new Blob(["fixture command\n"]),
    stdout: "pipe",
    stderr: "pipe",
    timeout: 4_000,
  });
  const [exit, stdout, stderr] = await Promise.all([
    started.exited,
    new Response(started.stdout).text(),
    new Response(started.stderr).text(),
  ]);
  const recorded = await readFile(trace, "utf8");
  expect(started.signalCode ?? null).toBeNull();
  expect(stdout).toStartWith("answer for fixture command\nlast answer: ");
  expect(stderr).toStartWith("last diagnostic: ");
  expect(recorded).toContain("answer for fixture command");
  for (const text of [stdout, stderr, recorded]) expect(text).not.toContain(fixtureKey);
  return exit;
}

test("tap relays both streams and keeps an ordinary child exit status", async () => {
  expect(await runTap("exit 0")).toBe(0);
  expect(await runTap("exit 7")).toBe(7);
});

test.if(process.platform === "linux").each([["TERM"], ["36"], ["64"]])(
  "tap refuses a launcher ended by signal %s",
  async (signal) => {
    expect(await runTap(`kill -${signal} $$`)).not.toBe(0);
  }
);
