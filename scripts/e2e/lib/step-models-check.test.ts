import { beforeAll, describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import type { IssueSteps, StepRecord } from "@legion/contracts";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { bearerCredential } from "../../../packages/envoy-client/src/bearer";
import { executeDispatchTool } from "../../../packages/envoy-client/src/dispatch-execute";
import { fakeDispatchFetch } from "../../../packages/envoy-client/test/fake-dispatch";
import { fakeDispatchRead } from "./fake-dispatch-command";

// step-models-check.sh against the fake `dispatch` of lib/fake-dispatch-command.ts, first on PATH.
// The fake answers `dispatch steps --issue <KEY>` with that issue's records, lines of
// testdata/step-models/printed-steps-16.txt. The daemon's log and the transcript are the other
// files of testdata/step-models. Its README says how each file was made.
const script = join(import.meta.dir, "..", "step-models-check.sh");
const data = join(import.meta.dir, "testdata", "step-models");
const dir = temporaryDirectory("step-models-check-test");

const lines = (name: string) => readFileSync(join(data, name), "utf8").trimEnd().split("\n");
const sixteen = lines("printed-steps-16.txt");
const A1 = sixteen[1];
const A0 = sixteen[12];

const A = "LEGION-3550";
const B = "LEGION-3551";
const implementer = "legion-legion-legion-3550-implementer";
const omp = "gateway-openai/openai/gpt-6.1-sol";
const fallback = "gateway/openai/gpt-6.1-sol";
const sonnet = "anthropic/claude-sonnet-4-5";
// The line that A1 passes with. A taken step's line names its harness.
const A1Passes = `PASS: c-real: harness omp: ${A} default 2 step attempt 1: ${omp}=4,${fallback}=2`;

function answer(issue: string, lines: string[]): string {
  return `${[`${issue}: ${lines.length} steps in 1 tasks`, ...lines].join("\n")}\n`;
}

// An agents file of one claim, written beside the run. It names its transcript by its full path.
const agentsFile = (name: string) => join(dir, `agents-${name}.json`);
const daemonLog = join(data, "daemon-log-reads.jsonl");
beforeAll(() => {
  const one = (claim: string, harness: string, transcript: string, setModel: string) =>
    JSON.stringify({ [claim]: { harness, transcript: join(data, transcript), setModel } });
  writeFileSync(
    agentsFile("implementer"),
    one(implementer, "omp", "omp-session-fallback.jsonl", omp)
  );
});

const readOf = fakeDispatchRead(script, dir, []);
// The run needs bun on its PATH beside the fake, for lib/step-models-check.ts.
const path = `${dir}:${dirname(process.execPath)}:/usr/bin:/bin`;

function check(records: Readonly<Record<string, string[]>>, agents: string) {
  const issues = Object.keys(records);
  const run = readOf(
    Object.fromEntries(
      issues.map((issue) => [`steps_${issue.replaceAll("-", "_")}`, answer(issue, records[issue])])
    ),
    [
      ...issues.flatMap((issue) => ["--issue", issue]),
      "--daemon-log",
      daemonLog,
      "--agents",
      agents,
    ],
    0,
    path
  );
  return { ...run, verdicts: run.stdout.trimEnd().split("\n").slice(-2) };
}

describe("step-models-check.sh", () => {
  test("a run's line that ends with its profile, its pull request, its commits and the check a fix fixes is a run: the comparison passes", () => {
    for (const tail of [
      " at a1b2c3d4e5..b2c3d4e5f6",
      " at a1b2c3d4e5..-",
      " fix of k-ci",
      ' at a1b2c3d4e5..b2c3d4e5f6 fix of "ci / go test (1.27)"',
      " profile legacy",
      " profile rebuilt",
      " profile rebuilt at a1b2c3d4e5..-",
      " profile legacy at a1b2c3d4e5..b2c3d4e5f6 fix of k-ci",
      " pr acme/widgets#12",
      " pr Acme-Org/widgets.js#1 at a1b2c3d4e5..-",
      " profile rebuilt pr acme/widgets#12 at a1b2c3d4e5..b2c3d4e5f6 fix of k-ci",
    ]) {
      const run = check({ [A]: [`${A1}${tail}`, A0] }, agentsFile("implementer"));
      expect(run.stdout, tail).toContain(A1Passes);
      expect(run.stdout, tail).not.toContain("UNKNOWN: a line");
      expect(run.verdicts, tail).toEqual(["c-real: PASS", "live-at-both-reads: UNKNOWN"]);
      expect(run.code, tail).toBe(0);
    }
  });

  test("the printer renders printed-steps-16.txt from its records", async () => {
    const run = (
      issue: string,
      fields: Pick<
        StepRecord,
        | "step"
        | "kind"
        | "role"
        | "type"
        | "attempt"
        | "agent"
        | "model"
        | "started_at"
        | "ended_at"
        | "result"
        | "set_model"
        | "answers"
      >
    ): StepRecord => ({
      id: `${issue}-${fields.kind}-${fields.step}-${fields.attempt}`,
      issue,
      task: "default",
      session: "",
      profile: null,
      generation: 1,
      returned_to: null,
      report: null,
      rating: null,
      rating_reason: null,
      experiment: null,
      variant: null,
      start_commit: null,
      end_commit: null,
      fix_check: null,
      repo: null,
      pull_request: null,
      ...fields,
    });
    const implementation = (
      attempt: number,
      model: string,
      started_at: string,
      ended_at: string,
      result: StepRecord["result"],
      set_model: string,
      answers: StepRecord["answers"]
    ) =>
      run(A, {
        step: 2,
        kind: "step",
        role: "implementer",
        type: "implementation",
        attempt,
        agent: implementer,
        model,
        started_at,
        ended_at,
        result,
        set_model,
        answers,
      });
    const testing = (
      issue: string,
      attempt: number,
      started_at: string,
      ended_at: string,
      result: StepRecord["result"],
      calls: number
    ) =>
      run(issue, {
        step: 3,
        kind: "step",
        role: "tester",
        type: "testing",
        attempt,
        agent: `legion-legion-legion-${issue.split("-")[1]}-tester`,
        model: sonnet,
        started_at,
        ended_at,
        result,
        set_model: sonnet,
        answers: [{ model: sonnet, calls }],
      });
    const day = "2026-11-20T00:";
    const records: StepRecord[] = [
      implementation(1, fallback, `${day}00:30.083117Z`, `${day}07:30.104223871Z`, "passed", omp, [
        { model: omp, calls: 4 },
        { model: fallback, calls: 2 },
      ]),
      implementation(2, omp, `${day}01:25.081226Z`, `${day}06:50.087410333Z`, "passed", omp, []),
      implementation(3, fallback, `${day}00:58.074402Z`, `${day}07:02.581066718Z`, "passed", omp, [
        { model: omp, calls: 2 },
        { model: fallback, calls: 1 },
      ]),
      implementation(4, fallback, `${day}00:57.069812Z`, `${day}07:02.466190251Z`, "passed", omp, [
        { model: "anthropic/claude-opus-5-5", calls: 3 },
      ]),
      implementation(5, fallback, `${day}00:29.071183Z`, `${day}07:31.207554105Z`, "passed", omp, [
        { model: omp, calls: 4 },
        { model: fallback, calls: 2 },
      ]),
      implementation(6, omp, `${day}00:40.071183Z`, `${day}01:10.095552013Z`, "stopped", omp, [
        { model: omp, calls: 2 },
      ]),
      implementation(
        7,
        fallback,
        `${day}07:40.011111Z`,
        `${day}07:50.022222222Z`,
        "passed",
        "anthropic/claude-opus-5-5",
        null
      ),
      implementation(
        8,
        "anthropic/claude-opus-4-8",
        `${day}07:55.033333Z`,
        `${day}07:59.044444444Z`,
        "passed",
        "",
        null
      ),
      testing(A, 1, "2026-10-30T09:01:20.079934Z", "2026-10-30T09:02:00.093118446Z", "passed", 3),
      testing(A, 2, "2026-11-04T17:04:30.081115Z", "2026-11-04T17:04:45.09557019Z", "passed", 1),
      testing(A, 3, "2026-10-30T09:01:40.081234Z", "2026-10-30T09:02:05.097531246Z", "stopped", 1),
      run(A, {
        step: 0,
        kind: "merge",
        role: "merger",
        type: "",
        attempt: 1,
        agent: "legion-legion-legion-3550-merger",
        model: "",
        started_at: `${day}08:00.012345Z`,
        ended_at: `${day}09:10.078660636Z`,
        result: "passed",
        set_model: "",
        answers: null,
      }),
    ];
    const recordsB: StepRecord[] = [
      testing(B, 1, "2026-10-30T09:01:20.079934Z", "2026-10-30T09:01:45.093118446Z", "passed", 2),
      testing(B, 2, "2026-10-30T09:01:46.081234Z", "2026-10-30T09:02:05.097531246Z", "stopped", 1),
    ];
    const rendered = async (read: IssueSteps) => {
      const result = await executeDispatchTool({
        tool: "dispatch_steps",
        args: { issue: read.issue },
        cwd: dir,
        host: "omp",
        sessionId: "session-1",
        config: { url: "http://dispatch.test", credential: bearerCredential("secret") },
        env: {},
        exec: async (file, argv) => {
          throw new Error(`unexpected command: ${file} ${argv.join(" ")}`);
        },
        fetchImpl: fakeDispatchFetch({ routes: { [`/api/v1/issues/${read.issue}/steps`]: read } })
          .fetchImpl,
      });
      return `${result.text}\n`;
    };
    expect(
      await rendered({ issue: A, tasks: [{ task: "default", needs: null, steps: records }] })
    ).toBe(readFileSync(join(data, "printed-steps-16.txt"), "utf8"));
    expect(
      await rendered({ issue: B, tasks: [{ task: "default", needs: null, steps: recordsB }] })
    ).toBe(readFileSync(join(data, "printed-steps-16-b.txt"), "utf8"));
  });
});
