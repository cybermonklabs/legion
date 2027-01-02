import { expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import {
  JudgeReadHttpFailure,
  requireDispatchReadAnswer,
} from "../../../skills/owner-proxy/scripts/lib/judge-read-failures.ts";
import { runInPrivateJudgeWorker } from "./fixtures/private-judge-environment.ts";

test("exposes the HTTP status before a required read reaches its retry limit", () => {
  const body = {
    id: "01222222-1111-4222-8333-444444444440",
    issue_key: "FIXTURE-1",
    kind: "question",
  };
  const path = `/api/v2/asks/${body.id}`;
  for (const status of [400, 409, 422]) {
    const read = () => requireDispatchReadAnswer(path, { status, body: {} });
    expect(read).toThrow(JudgeReadHttpFailure);
    try {
      read();
    } catch (error) {
      expect(error).toMatchObject({ status });
    }
  }
  expect(requireDispatchReadAnswer(path, { status: 200, body })).toEqual(body);
});

const modulePath = new URL(
  "../../../skills/owner-proxy/scripts/lib/judge-read-failures.ts",
  import.meta.url
).pathname;

const driver = `
import {
  JudgeReadHttpAnswer,
  PersistentJudgeReadFailure,
  requireDispatchReadAnswer,
  UnreadableJudgeFact,
  withJudgeRead,
} from ${JSON.stringify(modulePath)};
const localLimit = new Error("Synthetic aggregate deadline");
async function runAttempt(path, { minute, read, sequence, fail, local, status, missing }, entered = () => {}) {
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
      if (status) requireDispatchReadAnswer(read, { status, body: {} });
      if (missing) throw new UnreadableJudgeFact("Synthetic answered read without a fact");
      if (fail) throw new Error("Synthetic read failure");
      return [];
    },
    () => now,
    (error) => error !== localLimit
  ).then(
    (value) => ({ outcome: "answered", value }),
    (error) => error instanceof PersistentJudgeReadFailure
      ? {
          outcome: "persistent", read: error.read, first: error.firstFailureAt, last: error.lastFailureAt,
          ...(error.status === undefined ? {} : { status: error.status, message: error.message }),
        }
      : {
          outcome: error instanceof UnreadableJudgeFact ? "missing" : "failed",
          message: error.message,
          ...(error instanceof JudgeReadHttpAnswer && { read: error.read, status: error.status }),
        }
  );
}
async function runAttempts({ path, attempts }) {
  const results = [];
  for (const step of attempts) {
    if (Array.isArray(step)) {
      const started = Promise.withResolvers();
      const first = runAttempt(path, step[0], started.resolve);
      await Promise.race([started.promise, first]);
      results.push(...await Promise.all([first, runAttempt(path, step[1])]));
    } else {
      results.push(await runAttempt(path, step));
    }
  }
  return results;
}
`;

test("measures persistent failed reads across processes and clears only the answered exact read", async () => {
  const directory = await mkdtemp(join(memoryRoot(), "owner-proxy-judge-reads-"));
  const failed = { outcome: "failed", message: "Synthetic read failure" };
  const facts = "/api/v1/issues/FIXTURE-1?as_of=fixture";
  const comments = "/api/v1/issues/FIXTURE-1/comments?as_of=fixture";
  const at = (minute: number) => new Date(Date.UTC(2026, 0, 2, 0, minute)).toISOString();
  type Attempt = {
    minute: number;
    read: string;
    sequence: number;
    fail: boolean;
    local?: true;
    status?: number;
    missing?: true;
  };
  const attempt = (minute: number, read = facts, sequence = 2, fail = true): Attempt => ({
    minute,
    read,
    sequence,
    fail,
  });
  const path = join(directory, "config.yaml");
  const env = { ...bunCacheOff, PATH: process.env.PATH, XDG_STATE_HOME: directory };
  function run(...attempts: (Attempt | Attempt[])[]) {
    return runInPrivateJudgeWorker<unknown[]>(
      `${driver}\nparentPort.postMessage(await runAttempts(workerData));`,
      env,
      { path, attempts }
    );
  }
  async function seed(...attempts: Attempt[]) {
    const child = Bun.spawn(
      [
        process.execPath,
        "--no-env-file",
        "--eval",
        `${driver}\nconsole.log(JSON.stringify(await runAttempts(JSON.parse(Bun.argv[1]))));`,
        JSON.stringify({ path, attempts }),
      ],
      { env, stdout: "pipe", stderr: "pipe" }
    );
    const [exit, out, error] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    expect(exit, error).toBe(0);
    return JSON.parse(out) as unknown[];
  }
  try {
    expect(await seed(attempt(1), attempt(6, comments))).toEqual([failed, failed]);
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
    const unrelated = "/api/v2/asks/01222222-1111-4222-8333-444444444441";
    const overlapping = "/api/v2/asks/01222222-1111-4222-8333-444444444442";
    const unavailable = "/api/v2/asks/01222222-1111-4222-8333-444444444443";
    const answeredWithoutFact = "/api/v2/asks/01222222-1111-4222-8333-444444444444";
    const denied = "/api/v2/asks/01222222-1111-4222-8333-444444444445";
    const deniedStatuses = [400, 401, 403, 408, 409, 422, 429, 502];
    const results = await Promise.allSettled([
      run({ ...attempt(1, unrelated), local: true }, attempt(40, unrelated)),
      run([attempt(1, overlapping), attempt(2, overlapping, 2, false)], attempt(31, overlapping)),
      run(
        attempt(1, unavailable),
        { ...attempt(31, unavailable), status: 404 },
        { ...attempt(32, unavailable), status: 410 },
        attempt(33, unavailable),
        attempt(1, answeredWithoutFact),
        { ...attempt(31, answeredWithoutFact), status: 200, missing: true },
        attempt(32, answeredWithoutFact)
      ),
      run(...deniedStatuses.map((status, index) => ({ ...attempt(1 + index, denied), status })), {
        ...attempt(31, denied),
        status: 422,
      }),
    ]);
    const [localResult, overlapResult, unavailableResult, deniedResult] = results.map((result) => {
      if (result.status === "rejected") throw result.reason;
      return result.value;
    });
    expect(localResult).toEqual([
      { outcome: "failed", message: "Synthetic aggregate deadline" },
      failed,
    ]);
    expect(overlapResult).toEqual([failed, { outcome: "answered", value: [] }, failed]);
    expect(unavailableResult).toEqual([
      failed,
      {
        outcome: "missing",
        read: unavailable,
        status: 404,
        message: `Dispatch answered 404 for ${unavailable}`,
      },
      {
        outcome: "missing",
        read: unavailable,
        status: 410,
        message: `Dispatch answered 410 for ${unavailable}`,
      },
      failed,
      failed,
      { outcome: "missing", message: "Synthetic answered read without a fact" },
      failed,
    ]);
    const rejected = (status: number) => ({
      outcome: "failed",
      message: `Dispatch answered ${status} for ${denied}`,
    });
    expect(deniedResult).toEqual([
      ...deniedStatuses.map(rejected),
      {
        outcome: "persistent",
        read: denied,
        first: at(1),
        last: at(31),
        status: 422,
        message: `The required read ${denied} has failed since ${at(1)}, most recently at ${at(31)}. Dispatch answered 422.`,
      },
    ]);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});
