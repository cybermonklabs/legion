import { beforeAll, describe, expect, test } from "bun:test";
import { join } from "node:path";
import type { FinishedIssue, PlanRecord, ProjectPlans, SetModelSteps } from "@legion/contracts";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { bearerCredential } from "../../../packages/envoy-client/src/bearer";
import { executeDispatchTool } from "../../../packages/envoy-client/src/dispatch-execute";
import { fakeDispatchFetch } from "../../../packages/envoy-client/test/fake-dispatch";
import { fakeDispatchRead } from "./fake-dispatch-command";

// plan-ratings-read.sh (the read of a deployed issue's plan and ratings after the merge) against
// the fake `dispatch` of lib/fake-dispatch-command.ts, first on PATH. The whole answer below is
// what `dispatch plans --since 1970-01-01T00:00:00Z` (packages/envoy-client/src/dispatch-commands/plans.ts),
// the read the script runs, prints of typed finished issues, rendered by that command itself, so a
// line the command prints and the script cannot read fails here: a header, then one finished issue
// per line, newest close first, the line of an issue in an experiment's group ending with
// ` variant <experiment>/<variant>`. Bun
// drops the answer's types when it runs this file, so the typecheck of scripts/e2e/lib, whose
// tsconfig.json includes it, holds the answer to the contract's types.
const script = join(import.meta.dir, "..", "plan-ratings-read.sh");
const dir = temporaryDirectory("plan-ratings-read-test");

const project = "INFRA";
const key = "INFRA-42";
const defaultSteps = ["planner", "implementer", "tester", "reviewer", "acceptance:owner"];
const plan = `plan default (1 tasks: ${defaultSteps.join(" ")})`;

/**
 * The id of a thing of issue in the form Dispatch takes for a plan, a plan's document and a step
 * record, a uuid (here of version 5): the issue's number and which thing it is (1 the plan, 2 its
 * document, 10 and up its retros) in the last group, so no two things of the answer share one.
 */
function uuidOf(issue: string, which: number): string {
  const number = Number(issue.split("-")[1]);
  return `00000000-0000-5000-8000-${String(number * 100 + which).padStart(12, "0")}`;
}

/** The plan of issue's first run: its owner's, of these tasks' steps, or the default one. Each task
 *  needs none and no step attests it, as this release's daemon writes a plan of one task whose
 *  run takes no task attestations. */
function planOf(issue: string, tasks?: string[][]): PlanRecord {
  const id = uuidOf(issue, 1);
  return tasks === undefined
    ? {
        id,
        issue,
        generation: 1,
        source: "default",
        artifact_id: null,
        version: null,
        tasks: [{ id: "default", needs: [], attesters: [], steps: defaultSteps }],
      }
    : {
        id,
        issue,
        generation: 1,
        source: "owner",
        artifact_id: uuidOf(issue, 2),
        version: 2,
        tasks: tasks.map((steps, place) => ({
          id: `task-${place + 1}`,
          needs: [],
          attesters: [],
          steps,
        })),
      };
}

/**
 * A finished issue as Dispatch lists it: what the script reads of it, and the rest an answer
 * Dispatch can give. Its records end a minute before its close and start seconds before that
 * (duration_seconds is the whole seconds from started_at to ended_at, as Dispatch reckons it), and
 * each retro ends inside that span, a minute after the one before. An issue of unknown time
 * (seconds null) has no start and no end. counts are its records counted against their set model.
 */
function finished(
  issue: string,
  closed: string,
  plan: PlanRecord | null,
  ratings: [number, string][],
  seconds: number | null,
  failed: number,
  counts: SetModelSteps
): FinishedIssue {
  const end = Date.parse(closed) - 60_000;
  const start = seconds === null ? null : end - seconds * 1000;
  const at = (moment: number) => new Date(moment).toISOString();
  return {
    issue,
    title: `The work of ${issue}`,
    closed_at: closed,
    plan,
    ratings: ratings.map(([rating, reason], place) => ({
      rating,
      reason,
      step_id: uuidOf(issue, 10 + place),
      ended_at: start === null ? null : at(start + (place + 1) * 60_000),
    })),
    started_at: start === null ? null : at(start),
    ended_at: start === null ? null : at(end),
    duration_seconds: seconds,
    failed_steps: failed,
    set_model_steps: counts,
    fixes: 0,
    experiment: null,
    variant: null,
  };
}

// A whole answer: an issue its owner planned in two tasks, rated once; an issue rated twice whose
// second reason holds a quotation mark and a line break; the issue rated once, whose CI checks
// two fixes fixed; an issue its owner planned in one task, unrated; and an issue Legion never ran,
// or ran before the release that records each step, which lists no plan, no rating and no time.
const answer: ProjectPlans = {
  project,
  issues: [
    finished(
      "INFRA-44",
      "2026-11-20T13:00:00Z",
      planOf("INFRA-44", [["implementer", "reviewer"], ["implementer:docs"]]),
      [[3, "Two tasks were one too many."]],
      3720,
      0,
      { on: 5, off: 0, unknown: 1 }
    ),
    finished(
      "INFRA-43",
      "2026-11-20T12:00:00Z",
      planOf("INFRA-43"),
      [
        [2, "The plan had no test step."],
        [5, 'It said "ship it"\nand it shipped.'],
      ],
      3300,
      0,
      { on: 6, off: 1, unknown: 0 }
    ),
    {
      ...finished(
        key,
        "2026-11-20T11:20:00.123456Z",
        planOf(key),
        [[4, "The plan fit the work; the review sent it back once."]],
        8400,
        1,
        { on: 7, off: 1, unknown: 2 }
      ),
      fixes: 2,
    },
    finished(
      "INFRA-30",
      "2026-11-19T10:00:00Z",
      planOf("INFRA-30", [["implementer"]]),
      [],
      300,
      0,
      { on: 3, off: 0, unknown: 0 }
    ),
    finished("INFRA-7", "2026-11-01T08:00:00Z", null, [], null, 0, { on: 0, off: 0, unknown: 0 }),
  ],
};

// The same answer with the issue judged and INFRA-44 drawn into the experiment planning's group,
// at its variants b and a, so `dispatch plans` ends the line of each with
// ` variant planning/<variant>`; the other three are in no experiment's group.
const drawn = new Map([
  [key, "b"],
  ["INFRA-44", "a"],
]);
const groupedAnswer: ProjectPlans = {
  project,
  issues: (answer.issues ?? []).map((issue) => {
    const variant = drawn.get(issue.issue);
    return variant === undefined ? issue : { ...issue, experiment: "planning", variant };
  }),
};

// The answers of older Dispatch servers, which the contract's type does not admit, so each is cast
// to it, as plans.ts reads such an answer: a Dispatch before the count of fixes sends no `fixes`,
// and one before the counts against the set model sends no `set_model_steps` either.
function beforeFixes(plans: ProjectPlans): ProjectPlans {
  return {
    ...plans,
    issues: (plans.issues ?? []).map(({ fixes: _fixes, ...sent }) => sent as FinishedIssue),
  };
}
function beforeCounts(plans: ProjectPlans): ProjectPlans {
  return {
    ...plans,
    issues: (plans.issues ?? []).map(
      ({ fixes: _fixes, set_model_steps: _counts, ...sent }) => sent as FinishedIssue
    ),
  };
}

let whole: string[] = [];
let line42 = "";
let grouped: string[] = [];
let noFixes: string[] = [];
let noFixesGrouped: string[] = [];
let noCounts: string[] = [];
const read = fakeDispatchRead(script, dir, [project, key]);
/** `dispatch plans` of `plans`, as the fake's plans route answers it. The fake holds a route's
 *  answer to the /api/v1 document, which declares what this tree's Dispatch answers, so an
 *  `older` Dispatch's answer goes through the fake's handler, which holds no answer to it. */
async function render(plans: ProjectPlans, older = false): Promise<string[]> {
  const rendered = await executeDispatchTool({
    tool: "dispatch_plans",
    args: { project, since: "1970-01-01T00:00:00Z" },
    cwd: dir,
    host: "omp",
    sessionId: "session-1",
    config: { url: "http://dispatch.test", credential: bearerCredential("secret") },
    env: {},
    exec: async (file, argv) => {
      throw new Error(`unexpected command: ${file} ${argv.join(" ")}`);
    },
    fetchImpl: fakeDispatchFetch(
      older
        ? { handler: () => Response.json(plans) }
        : { routes: { [`/api/v1/projects/${project}/plans`]: plans } }
    ).fetchImpl,
  });
  return rendered.text.split("\n");
}
beforeAll(async () => {
  [whole, grouped, noFixes, noFixesGrouped, noCounts] = await Promise.all([
    render(answer),
    render(groupedAnswer),
    render(beforeFixes(answer), true),
    render(beforeFixes(groupedAnswer), true),
    render(beforeCounts(answer), true),
  ]);
  line42 = whole.find((line) => line.startsWith(`${key} `)) ?? "";
});

function printed(lines: string[] = whole): string {
  return `${lines.join("\n")}\n`;
}

describe("plan-ratings-read.sh", () => {
  test("a whole answer passes, exit 0, read once with dispatch plans --project and the whole window, naming the rating and its reason", () => {
    const { code, stdout, calls } = read(printed());
    expect(calls).toBe(`plans --project ${project} --since 1970-01-01T00:00:00Z\n`);
    expect(stdout).toContain(whole[0]);
    expect(line42).toEndWith(" time 2h20m failed steps 1 on set model 7 off 1 unknown 2 fixes 2");
    expect(stdout).toContain(
      `PASS: ${key}: ${plan}, ratings 4/5 "The plan fit the work; the review sent it back once.", time 2h20m, failed steps 1`
    );
    expect(code).toBe(0);
  });

  test("a line with no count from a Dispatch before the counts passes, exit 0", () => {
    const { code, stdout } = read(printed(noCounts));
    expect(stdout).toContain(" failed steps 1 on set model - off - unknown -\n");
    expect(stdout).toContain(`PASS: ${key}: ${plan}, ratings 4/5`);
    expect(code).toBe(0);
  });

  test("a line with no count of fixes from a Dispatch before that count passes, exit 0, naming its variant where it has one", () => {
    const plain = read(printed(noFixes));
    expect(plain.stdout).toContain(" failed steps 1 on set model 7 off 1 unknown 2\n");
    expect(plain.stdout).toContain(
      `PASS: ${key}: ${plan}, ratings 4/5 "The plan fit the work; the review sent it back once.", time 2h20m, failed steps 1\n`
    );
    expect(plain.code).toBe(0);
    const drawnLine = read(printed(noFixesGrouped));
    expect(drawnLine.stdout).toContain(
      " failed steps 1 on set model 7 off 1 unknown 2 variant planning/b\n"
    );
    expect(drawnLine.stdout).toContain(
      `PASS: ${key}: ${plan}, ratings 4/5 "The plan fit the work; the review sent it back once.", time 2h20m, failed steps 1, variant planning/b\n`
    );
    expect(drawnLine.code).toBe(0);
  });

  test("an issue drawn into an experiment's group passes, exit 0, naming its variant, and the issues of no group still read", () => {
    expect(grouped.find((line) => line.startsWith(`${key} `))).toEndWith(
      " failed steps 1 on set model 7 off 1 unknown 2 fixes 2 variant planning/b"
    );
    const judged = read(printed(grouped));
    expect(judged.stdout).toContain(
      `PASS: ${key}: ${plan}, ratings 4/5 "The plan fit the work; the review sent it back once.", time 2h20m, failed steps 1, variant planning/b`
    );
    expect(judged.code).toBe(0);
    const other = read(printed(grouped), [project, "INFRA-43"]);
    expect(other.stdout).toContain(
      `PASS: INFRA-43: ${plan}, ratings 2/5 "The plan had no test step.", 5/5 "It said \\"ship it\\"\\nand it shipped.", time 0h55m, failed steps 0\n`
    );
    expect(other.code).toBe(0);
  });
});
