import { expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

const modulePath = new URL(
  "../../../skills/owner-proxy/scripts/lib/judge-read-failures.ts",
  import.meta.url
).pathname;

const driver = `
import { PersistentJudgeReadFailure, withJudgeRead } from ${JSON.stringify(modulePath)};
const [path, outcomes] = Bun.argv.slice(1);
const localLimit = new Error("Synthetic aggregate deadline");
async function runAttempt({ minute, read, sequence, fail, local }, entered = () => {}) {
  const now = new Date(Date.UTC(2026, 0, 2, 0, minute));
  return withJudgeRead(
    { path, owner: { email: "fixture@example.test", github: "fixture" } },
    {
      kind: "approvals", item: "dispatch://FIXTURE-1/ask/item", project: "FIXTURE",
      revision: { documents: [{ artifact_id: "test-document", version: 4 }] },
      arrived: "2026-01-02T00:00:00.123456Z", request_seq: sequence,
    },
    read,
    async () => {
      entered();
      if (local) throw localLimit;
      if (fail) throw new Error("Synthetic read failure");
      return [];
    },
    () => now,
    (error) => error !== localLimit
  ).then(
    (value) => ({ outcome: "answered", value }),
    (error) => error instanceof PersistentJudgeReadFailure
      ? { outcome: "persistent", read: error.read, first: error.firstFailureAt, last: error.lastFailureAt }
      : { outcome: "failed", message: error.message }
  );
}
for (const step of JSON.parse(outcomes)) {
  if (Array.isArray(step)) {
    const started = Promise.withResolvers();
    const first = runAttempt(step[0], started.resolve);
    await started.promise;
    for (const result of await Promise.all([first, runAttempt(step[1])])) {
      console.log(JSON.stringify(result));
    }
  } else {
    console.log(JSON.stringify(await runAttempt(step)));
  }
}
`;

test("measures persistent failed reads across processes and clears only the answered exact read", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-judge-reads-"));
  const failed = { outcome: "failed", message: "Synthetic read failure" };
  const facts = "/api/v1/issues/FIXTURE-1?as_of=fixture";
  const comments = "/api/v1/issues/FIXTURE-1/comments?as_of=fixture";
  const at = (minute: number) => new Date(Date.UTC(2026, 0, 2, 0, minute)).toISOString();
  type Attempt = { minute: number; read: string; sequence: number; fail: boolean; local?: true };
  const attempt = (minute: number, read = facts, sequence = 2, fail = true): Attempt => ({
    minute,
    read,
    sequence,
    fail,
  });
  async function run(...attempts: (Attempt | Attempt[])[]) {
    const child = Bun.spawn(
      [
        process.execPath,
        "--eval",
        driver,
        join(directory, "config.yaml"),
        JSON.stringify(attempts),
      ],
      {
        env: { PATH: process.env.PATH, XDG_STATE_HOME: directory },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const [exit, out, error] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    expect(exit, error).toBe(0);
    return out
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line) as unknown);
  }
  try {
    expect(await run(attempt(1), attempt(6, comments))).toEqual([failed, failed]);
    expect(await run(attempt(30), attempt(31, facts, 3), attempt(31, comments))).toEqual([
      failed,
      failed,
      failed,
    ]);
    expect(
      await run(attempt(31), attempt(32, facts, 2, false), attempt(36, comments), attempt(37))
    ).toEqual([
      { outcome: "persistent", read: facts, first: at(1), last: at(31) },
      { outcome: "answered", value: [] },
      { outcome: "persistent", read: comments, first: at(6), last: at(36) },
      failed,
    ]);
    expect(await run(attempt(66), attempt(67))).toEqual([
      failed,
      { outcome: "persistent", read: facts, first: at(37), last: at(67) },
    ]);
    const unrelated = "/api/v1/asks/other";
    expect(await run({ ...attempt(1, unrelated), local: true }, attempt(40, unrelated))).toEqual([
      { outcome: "failed", message: "Synthetic aggregate deadline" },
      failed,
    ]);
    const overlapping = "/api/v1/asks/overlap";
    expect(
      await run(
        [attempt(1, overlapping), attempt(2, overlapping, 2, false)],
        attempt(31, overlapping)
      )
    ).toEqual([failed, { outcome: "answered", value: [] }, failed]);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}, 30_000);
