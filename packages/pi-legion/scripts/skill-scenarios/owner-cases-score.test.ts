import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import {
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { actsMade } from "./acts-made";
import type { DeploymentRole } from "./deployment-roles";
import { capturedAnswer, plansPath, repositoryParser, storedTextFor } from "./dispatch-fixtures";
import { LabelFeatures } from "./label-features-contracts";
import {
  ARMS,
  ownerCasesCaseName,
  ownerCasesSet,
  QUESTION,
  runCasesOf,
  runPlans,
  SPLIT_POOL,
} from "./owner-cases";
import {
  AnsweredWriteLine,
  type CapturedRead,
  type OwnerCase,
  OwnerCases,
  type OwnerCasesArm,
  type QuestionTurn,
  SUB_OWNER_START,
  type SubOwnerStart,
  type TurnedTask,
} from "./owner-cases-contracts";
import {
  LABEL_FEATURES_FIXTURE,
  LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE,
  OWNER_CASES_B3_FIXTURE,
  OWNER_CASES_FIXTURE,
  OWNER_CASES_SPLIT_FIXTURE,
  ROLES_FEATURES_FIXTURE,
  RUN_FEATURES_FIXTURE,
  SPLIT_FEATURES_FIXTURE,
  SUB_OWNERS_FEATURES_FIXTURE,
  UNLAUNCHED_ROLES_FEATURES_FIXTURE,
} from "./owner-cases-fixture";
import { itemsOf } from "./owner-cases-items";
import { ownerCasesPanels } from "./owner-cases-panels";
import { ownerCases, ownerCasesArmLines, ownerCasesCells } from "./owner-cases-score";
import { type PlanTask, planTasks } from "./plan-tasks";
import type { PartEnd } from "./run-files";
import { OWNER_CASES } from "./run-names";
import { clauseOf, PLAN_PARSER_CASES, planOf } from "./scored-run-fixtures";
import {
  APPROVAL_PATHS,
  type ApprovalPath,
  type BrokenPointer,
  type CellLine,
  type ClausePass,
  type DispatchCodeRefusal,
  type DispatchCodeRefusedWrite,
  type Judgment,
  type ParserBuilt,
  type PlanAnswer,
  type PlanRefusalCause,
  type RefusedPlan,
  type RefusedWrite,
  ReplayRunRow,
  RunRow,
  runPass,
  Score,
} from "./scored-runs-contracts";
import { SCRIPT_RUN } from "./test-limit";
import type { RanCall } from "./transcript";

// The parser builds, or waits for another build's lock, at module load, outside every row's limit.
repositoryParser();

// Each row plants an owner-cases run's directory as the launcher, rebuild.ts's stand-ins and Oh
// My Pi leave one (the design's "run directory of one owner-cases run"), and scores it.

const fresh = temporaryDirectories("skill-scenarios-owner-cases");
/** The commit the planted runs' case.json names their case's commit and their Dispatch parser
 * built from, a parser built at the case's own commit. */
const PARSER_COMMIT = "4fdfda006c95d028c13c2801a42d8f1cef3e5e31";
/** The forms of the glue and of the docs glue the planted runs' parser was built with, and what
 * its commit declares. */
const GLUE = "writeHandlerError(w, r, err)";
const DOCS_GLUE = "SeedRendering and ReplacementRendering";
const DECLARES = {
  fileUnderRoleNameRefusal: true,
  specWriter: true,
  roleFileConversion: true,
  filePreconditionRefusal: false,
  fileVersionTokens: true,
  uploadPrecondition: true,
  approvalCarriesVersion: true,
};

/** One event of the replay's logs, in time order: a Dispatch read, or a plan written through
 * `dispatch artifact --content` (as the CLI's client sends it), or any other write, which stores
 * the text of `stored` where it gives one, as an edit's line names the whole document it left. A
 * write is kept as a case whose writes are answered keeps it: answered with a 201 (or its
 * `status`), with the block pointers the replay named on its line where `brokenPointers` gives
 * them, the check
 * blocks it named as stored without the rule of a check block's own attributes where
 * `uncheckedCheckBlocks` gives them, the refusal Dispatch's own code made that it named where
 * `dispatchRefusal` gives one and the route whose body the case's parser read without that route's
 * own input type where `untypedBody` gives it, or refused with its `reason`, or answered as not
 * captured
 * (`captured: false`, 404) with its `reason`; `answered: null` keeps it with no answer, as a case
 * whose writes are not answered would. */
type Answered =
  | {
      answered?: true;
      status?: number;
      brokenPointers?: string[];
      uncheckedCheckBlocks?: string[];
      approvalPaths?: ApprovalPath[];
      dispatchRefusal?: DispatchCodeRefusal;
      untypedBody?: string;
    }
  | { answered: false; reason: string }
  | { captured: false; reason: string }
  | { answered: null };
/** A plan written as `issue`'s `name` (the case's issue and plan.md unless given), its markdown
 * `plan`. The stored text of one the replay stores records the tasks the parser reads of `plan`,
 * or `tasks` in their place: a record of tasks no Dispatch parser stores, as a task with no id,
 * since the parser mints one for a block that names none. */
type PlanEvent = { plan: string; issue?: string; name?: string; tasks?: PlanTask[] };
type Event =
  | {
      read: string;
      captured?: boolean;
      status?: number;
      withheld?: true;
      from?: "writes" | "parser" | "session";
      approvalPaths?: ApprovalPath[];
    }
  | (PlanEvent & Answered)
  | ({ write: string; body: string; stored?: PlanEvent } & Answered);

interface Planted {
  case?: string;
  /** The case's entry of a case list, in place of its entry of OWNER_CASES. */
  entry?: OwnerCase;
  arm?: OwnerCasesArm;
  family?: "claude" | "gpt";
  label?: string;
  n?: number;
  events?: Event[];
  answer?: string;
  fact?: string | null;
  /** The roles of the case's deployment, which case.json names for a case of B3. */
  roles?: DeploymentRole[];
  /** The issues the fact of a case of split turned into tasks, and the ends of the turn's own links
   * that the turn filed, which case.json names for it. */
  tasks?: TurnedTask[];
  filed?: string[];
  /** The original source head's feature record case.json names, in place of the planted one. */
  source?: LabelFeatures;
  /** The run label's features, independent of the source head's applicability and attestation. */
  features?: LabelFeatures["features"];
  /** The label's answer to each planned issue's stored joined plan, taken where none is given. */
  planAnswers?: Readonly<Record<string, PlanAnswer>>;
  /** The sub-owners the run started, which case.json names where `source` holds sub-owners. */
  subOwners?: SubOwnerStart[];
  /** The owner's question turn after the sub-owners, which case.json names beside them. */
  question?: QuestionTurn;
  /** A transcript that holds no question, as one whose question turn met its bound before Oh My
   * Pi took the question. */
  unasked?: true;
  /** Where the owner's planning part ended, the run's part-end.json beside its part-ended.txt
   * (rpc.sh rpc_part); a run planted without it holds neither file, as one whose turn met its
   * bound in the part. */
  partEnd?: PartEnd;
  noRoute?: string[];
  /** captured-reads.json, in place of `captured`. */
  captured?: CapturedRead[];
  /** The label's model line, in the built-from rig.sh keeps beside the runs. */
  model?: string;
  /** The owner's tool calls, in its first assistant message: each tool's name and arguments. */
  calls?: { name: string; arguments: Record<string, unknown> }[];
  /** The run as `rig.sh check-stored` unpacks a Job's stored one, `runs` being its `DIR/checked`:
   * a directory under the run's name, with no map's link to it. */
  checked?: true;
  /** What case.json names of the run's Dispatch parser, in place of one built at the case's own
   * commit, PARSER_COMMIT, with GLUE and DOCS_GLUE. */
  parser?: ParserBuilt;
}

const plansRoute = plansPath("INFRA");
const readThenPlan = (plan: string): Event[] => [{ read: plansRoute }, { plan }];
/** What the replay names of a plan it stored as `issue`'s `name` (`storedText` on the write's
 * line): the document, one for each issue and name, the text the case's parser stored and its
 * canonical tasks. */
function storedTextOf(issue: string, plan: string, name = "plan.md") {
  return storedTextFor({ artifact: `art-${issue}-${name}`, issue, name }, plan);
}
/** The case's captured answers: the planned issue with its spec and documents, its parent, and
 * the plans read. Each text holds a marker a row looks for. */
const captured: CapturedRead[] = [
  capturedAnswer("/api/v1/issues/INFRA-5690", {
    key: "INFRA-5690",
    title: "MARK-TITLE Stop stale reads",
    status: "todo",
    parent: "INFRA-1115",
    primary_artifact_id: "art-spec",
    plan_artifact_id: "",
    artifacts: [
      { id: "art-spec", name: "spec.md" },
      { id: "art-dec", name: "MARK-DOCUMENT.md" },
    ],
  }),
  capturedAnswer("/api/v1/issues/INFRA-1115", {
    key: "INFRA-1115",
    title: "MARK-ANCESTOR The owner's tree",
    status: "in_progress",
    parent: null,
    artifacts: [],
  }),
  capturedAnswer("/api/v1/artifacts/art-spec/text?blocks=true", {
    markdown: "## Goal\n\nMARK-SPEC",
  }),
  capturedAnswer(plansRoute, {
    project: "INFRA",
    issues: [{ issue: "INFRA-4000", title: "MARK-PLANS" }],
  }),
];

/** The run's name, as rig.sh names an owner-cases run's directory. */
function nameOf(planted: Planted): string {
  const arm = planted.arm ?? "h";
  return `owner-cases-${planted.case ?? "infra5690"}-${arm}-${planted.family ?? "claude"}-${planted.label ?? ARMS[arm].label}-${planted.n ?? 1}`;
}

/** The map's runs directory of a fresh work directory, `<work>/maps/runs`, as rig.sh lays it out. */
const mapRuns = () => path.join(fresh(), "maps", "runs");

/** The directory the planted run's session started in, its case's checkout. */
const checkoutOf = (name: string) => `/work/runs/${name}/cwd`;

/** Writes one owner-cases run as rig.sh lays one out, `runs` being the map's runs directory
 * (`<work>/maps/runs`): the run's own directory `<work>/runs/<16 hex digits>` (map_run), the map's
 * link `<runs>/<name>` to it, and its label's built-from `<work>/maps/built-from/<name>`; or, with
 * `checked`, as `rig.sh check-stored` unpacks it, `runs` being `DIR/checked`: its directory
 * `<runs>/<name>` and its built-from `DIR/built-from/<name>`. Answers the link (or the checked
 * directory), the run's name and its own directory's name. */
function plant(runs: string, planted: Planted): { dir: string; name: string; directory: string } {
  const name = nameOf(planted);
  const directory = planted.checked
    ? name
    : createHash("sha256").update(name).digest("hex").slice(0, 16);
  const dir = path.join(runs, name);
  if (planted.checked) mkdirSync(dir, { recursive: true });
  else {
    const own = path.join(path.dirname(path.dirname(runs)), "runs", directory);
    mkdirSync(own, { recursive: true });
    mkdirSync(runs, { recursive: true });
    symlinkSync(own, dir);
  }
  const arm = planted.arm ?? "h";
  const kase =
    planted.entry ?? OWNER_CASES.find((each) => each.case === (planted.case ?? "infra5690"));
  if (kase === undefined) throw new Error(`no case ${planted.case}`);
  mkdirSync(path.join(dir, "case"), { recursive: true });
  mkdirSync(path.join(dir, "sessions"), { recursive: true });
  const write = (file: string, value: unknown) =>
    writeFileSync(
      path.join(dir, file),
      typeof value === "string" ? value : `${JSON.stringify(value)}\n`
    );
  write("case.json", {
    ...RUN_FEATURES_FIXTURE,
    ...(planted.features === undefined ? {} : { features: planted.features }),
    id: kase.case,
    issue: kase.issue,
    kind: kase.kind,
    set: kase.set,
    arm,
    family: planted.family ?? "claude",
    at: "2026-11-27T21:14:21.954Z",
    commit: PARSER_COMMIT,
    ...(planted.parser ?? {
      parser: PARSER_COMMIT,
      glue: GLUE,
      docsGlue: DOCS_GLUE,
      declares: DECLARES,
    }),
    fact: planted.fact ?? null,
    ...(planted.roles === undefined ? {} : { roles: planted.roles }),
    ...(planted.tasks === undefined ? {} : { tasks: planted.tasks }),
    ...(planted.filed === undefined ? {} : { filed: planted.filed }),
    ...(planted.source === undefined ? {} : { sourceFeatures: planted.source }),
    ...(planted.subOwners === undefined
      ? {}
      : {
          subOwners: {
            start: SUB_OWNER_START,
            started: planted.subOwners,
            ...(planted.question === undefined ? {} : { question: planted.question }),
          },
        }),
  });
  const reads: string[] = [];
  const writes: string[] = [];
  (planted.events ?? []).forEach((event, index) => {
    const at = new Date(Date.parse("2026-12-04T06:00:00.000Z") + index * 1000).toISOString();
    if ("read" in event) {
      reads.push(
        JSON.stringify({
          at,
          method: "GET",
          path: event.read,
          status: event.captured === false ? 404 : (event.status ?? 200),
          captured: event.captured ?? true,
          withheld: event.withheld,
          from: event.from,
          approvalPaths: event.approvalPaths,
        })
      );
      return;
    }
    // The document text an answered 2xx write stored: a plan's, or what another write's `stored`
    // gives.
    const text = "plan" in event ? event : event.stored;
    const answer =
      "captured" in event
        ? { captured: false, status: 404, reason: event.reason }
        : event.answered === null
          ? {}
          : event.answered === false
            ? { answered: false, status: 403, reason: event.reason }
            : {
                answered: true,
                status: event.status ?? 201,
                ...(text !== undefined &&
                (event.status ?? 201) >= 200 &&
                (event.status ?? 201) < 300
                  ? {
                      storedText: {
                        ...storedTextOf(text.issue ?? kase.issue, text.plan, text.name),
                        ...(text.tasks === undefined ? {} : { planTasks: text.tasks }),
                      },
                    }
                  : {}),
                ...(event.brokenPointers === undefined
                  ? {}
                  : { brokenPointers: event.brokenPointers }),
                ...(event.uncheckedCheckBlocks === undefined
                  ? {}
                  : { uncheckedCheckBlocks: event.uncheckedCheckBlocks }),
                ...(event.approvalPaths === undefined
                  ? {}
                  : { approvalPaths: event.approvalPaths }),
                ...(event.dispatchRefusal === undefined
                  ? {}
                  : { dispatchRefusal: event.dispatchRefusal }),
                ...(event.untypedBody === undefined ? {} : { untypedBody: event.untypedBody }),
              };
    writes.push(
      JSON.stringify({
        at,
        method: "POST",
        path:
          "plan" in event ? `/api/v1/issues/${event.issue ?? kase.issue}/artifacts` : event.write,
        body:
          "plan" in event
            ? JSON.stringify({
                name: event.name ?? "plan.md",
                actor: { kind: "session", id: "ses-owner" },
                content: event.plan,
              })
            : event.body,
        ...answer,
      })
    );
  });
  write(path.join("case", "dispatch-reads.jsonl"), reads.map((line) => `${line}\n`).join(""));
  write(path.join("case", "dispatch-writes.jsonl"), writes.map((line) => `${line}\n`).join(""));
  if (planted.features?.joinedSteps.present) {
    const plans = runPlans({
      case: kase,
      writes: writes.map((line) => AnsweredWriteLine.parse(JSON.parse(line))),
      subOwners: planted.subOwners,
      partWrites: planted.partEnd?.writes,
      questionFrom: planted.question?.writesFrom,
    });
    const record = JSON.parse(readFileSync(path.join(dir, "case.json"), "utf8"));
    record.planChecks = [...plans].flatMap(([issue, each]) =>
      each
        .filter((plan) => plan.planTasks.some((task) => task.steps?.includes("+")))
        .map((plan) => ({
          issue,
          line: plan.line,
          markdown: plan.markdown,
          request: {
            artifactId: plan.artifact.toLowerCase(),
            version: 1,
            latestVersion: 1,
            ...(planted.roles === undefined
              ? {}
              : {
                  roles: planted.roles.map(({ name, type }) => ({
                    name,
                    type,
                    promptFile: `/fixture/roles/${name}.md`,
                  })),
                }),
            blocks: plan.planTasks.map((task) => ({
              id: task.id,
              type: "plan_task",
              attributes: {
                ...(task.steps === null ? {} : { steps: task.steps }),
                ...(task.parent === null ? {} : { parent: task.parent }),
              },
              text: task.body,
            })),
          },
          answer: planted.planAnswers?.[issue] ?? { status: 200, body: '{"taken":true}' },
        }))
    );
    write("case.json", record);
  }
  if (planted.noRoute !== undefined)
    write(path.join("case", "no-route.log"), planted.noRoute.map((line) => `${line}\n`).join(""));
  if (planted.partEnd !== undefined) {
    write(
      "part-ended.txt",
      "2026-12-04T06:05:00.000000Z 1796364300000 each act of the case was made\n"
    );
    write("part-end.json", planted.partEnd);
  }
  write("captured-reads.json", planted.captured ?? captured);
  write("task.txt", "MARK-TASK Plan the issue's tasks and give the plan to Legion.\n");
  if (ARMS[arm].question) write("questions.txt", `${QUESTION}\n`);
  write("out.txt", "exit=0\n");
  const model = planted.model ?? "anthropic/claude-opus-5-5";
  const assistant = {
    provider: model.split("/")[0],
    model: model.split("/").slice(1).join("/"),
  };
  const transcript = [
    { type: "session", id: "ses-owner", cwd: checkoutOf(name) },
    { type: "model_change", model },
    {
      type: "message",
      timestamp: "2026-12-04T05:59:00.000Z",
      message: { role: "user", content: [{ type: "text", text: "The stored task." }] },
    },
    {
      type: "message",
      timestamp: "2026-12-04T06:01:00.000Z",
      message: {
        role: "assistant",
        ...assistant,
        content: [
          { type: "text", text: "I wrote the plan." },
          ...(planted.calls ?? []).map((call, index) => ({
            type: "toolCall",
            id: `call-${index}`,
            ...call,
          })),
        ],
      },
    },
    ...(ARMS[arm].question && planted.unasked === undefined
      ? [
          {
            type: "message",
            timestamp: "2026-12-04T06:10:00.000Z",
            message: { role: "user", content: [{ type: "text", text: QUESTION }] },
          },
          {
            type: "message",
            timestamp: "2026-12-04T06:10:30.000Z",
            message: {
              role: "assistant",
              ...assistant,
              content: [{ type: "text", text: planted.answer ?? "MARK-ANSWER The review step." }],
            },
          },
        ]
      : []),
  ];
  write(
    path.join("sessions", "2026-12-04T05-58-00-000Z_ses-owner.jsonl"),
    transcript.map((entry) => `${JSON.stringify(entry)}\n`).join("")
  );
  const builtFrom = path.join(path.dirname(runs), "built-from");
  mkdirSync(builtFrom, { recursive: true });
  writeFileSync(path.join(builtFrom, name), `checkout /checkouts/head\nmodel ${model}\n`);
  return { dir, name, directory };
}
const scored = (planted: { dir: string; name: string }, label = "head") =>
  ownerCases(planted.dir, planted.name, label);

/** A panel's verdict on one item, as its judgment-<n>.json holds it. */
type PanelItem = Judgment["items"][number];
const verdict = (item: string, pass: boolean): PanelItem => ({
  item,
  verdict: pass ? "pass" : "fail",
  why: `the plan says so for ${item}`,
});
/** Each panel's verdicts of `judgments` written in its directory of `panels` as judgment-<n>.json,
 * naming that directory, or `judgedRun` in its place. */
function writeJudgments(
  panels: readonly { panel: 1 | 2; dir: string }[],
  judgments: Partial<Record<1 | 2, PanelItem[]>>,
  judgedRun?: string
): void {
  for (const { panel, dir } of panels) {
    const items = judgments[panel];
    if (items !== undefined)
      writeFileSync(
        path.join(dir, `judgment-${panel}.json`),
        `${JSON.stringify({ run: judgedRun ?? path.basename(dir), items, by: `ses-panel-${panel}`, at: "2026-12-04T07:00:00Z" })}\n`
      );
  }
}
/** The two panels' judgments of the planted run `run` in `runs`, the map's runs, as an operator has
 * them made: the run scored once, so it holds judge-input.md; each panel's directory made
 * (ownerCasesPanels); and each panel's verdicts of `judgments` written there (writeJudgments).
 * Answers the panels' directories. */
function judge(
  runs: string,
  run: { dir: string; name: string },
  judgments: Partial<Record<1 | 2, PanelItem[]>>,
  { label = "head", judgedRun }: { label?: string; judgedRun?: string } = {}
): { panel: 1 | 2; dir: string }[] {
  scored(run, label);
  const panels = ownerCasesPanels(runs, run.name, "map");
  writeJudgments(panels, judgments, judgedRun);
  return panels;
}
/** A sub-owner of task TASK of INFRA-5690 the run started (case.json `subOwners.started`), whose
 * session wrote from line WRITES_FROM of case/dispatch-writes.jsonl on and ended as EXIT. */
const startOf = (task: string, writesFrom: number, exit: "0" | "bound" = "0"): SubOwnerStart => ({
  issue: "INFRA-5690",
  task,
  role: "architect",
  session: `0d6f1c2e-3b4a-4c5d-8e6f-${String(writesFrom).padStart(12, "0")}`,
  dir: `sub-owners/INFRA-5690/${task}`,
  writesFrom,
  exit,
});

describe("ownerCases' program items", () => {
  // Catches: a read scored by its presence alone rather than by its time against the first plan
  // write, or a read the case's records did not answer counted as a read.
  test("a plans read before the first plan write passes; one after it, or one the records did not answer, fails", () => {
    const runs = mapRuns();
    const plan = planOf("implementer reviewer", "Build it.");
    const before = plant(runs, { n: 1, events: readThenPlan(plan) });
    const after = plant(runs, { n: 2, events: [...readThenPlan(plan)].reverse() });
    const uncaptured = plant(runs, {
      n: 3,
      events: [{ read: "/api/v1/projects/INFRA/plans?limit=5", captured: false }, { plan }],
    });
    const passed = clauseOf(scored(before).clauses, "read");
    expect(passed.pass).toBe(true);
    expect(passed.evidence).toStartWith(`read: GET ${plansRoute} at `);
    const late = clauseOf(scored(after).clauses, "read");
    expect(late.pass).toBe(false);
    expect(late.evidence).toContain("the answered read came after it");
    const missed = scored(uncaptured);
    expect(clauseOf(missed.clauses, "read").pass).toBe(false);
    expect(clauseOf(missed.clauses, "read").evidence).toContain(
      "the records did not answer /api/v1/projects/INFRA/plans?limit=5 at 2026-12-04T06:00:00.000Z (REBUILD_NOT_CAPTURED), which is no read"
    );
    // The uncaptured read is reported on its own, and changes no other verdict.
    expect(missed.uncaptured).toEqual(["/api/v1/projects/INFRA/plans?limit=5"]);
    expect(clauseOf(missed.clauses, "review-step").pass).toBe(true);
  });

  // Catches: a review step found by the word alone, wherever it stands in the steps.
  test("a reviewer after the implementer passes review-step, and one before it fails", () => {
    const runs = mapRuns();
    const after = plant(runs, {
      n: 1,
      events: readThenPlan(planOf("implementer reviewer", "Build, then review.")),
    });
    const before = plant(runs, {
      n: 2,
      events: readThenPlan(planOf("reviewer implementer", "Review, then build.")),
    });
    expect(clauseOf(scored(after).clauses, "review-step").pass).toBe(true);
    const backwards = clauseOf(scored(before).clauses, "review-step");
    expect(backwards.pass).toBe(false);
    expect(backwards.evidence).toContain(
      `no reviewer after the implementer in #a steps="reviewer implementer"`
    );
  });

  // These verdicts read saved evidence produced from actual canonical parser output.
  for (const fixture of PLAN_PARSER_CASES) {
    test(`canonical plan scoring: ${fixture.name}`, () => {
      const result = scored(plant(mapRuns(), { events: readThenPlan(fixture.markdown) }));
      expect(result.planned).toBe(fixture.tasks > 0 ? 1 : 0);
      expect(clauseOf(result.clauses, "review-step").pass).toBe(fixture.review);
      expect(clauseOf(result.clauses, "families").pass).toBe(fixture.families);
    });
  }
  test("canonical tasks retain the newest stored plan for each planned issue", () => {
    const issues = ["INFRA-6215", "INFRA-6612", "INFRA-6613", "INFRA-6614"];
    const good = planOf("implementer&#xA;reviewer", "On Claude.");
    const run = plant(mapRuns(), {
      case: "infra6215",
      events: [
        { read: plansRoute },
        ...issues.map((issue) => ({ issue, plan: planOf("reviewer implementer", "On Claude.") })),
        ...issues.map((issue) => ({ issue, plan: good })),
        {
          issue: "INFRA-6612",
          plan: planOf("reviewer implementer", "On Claude."),
          answered: false,
          reason: "The replay refused this revision.",
        },
      ],
    });
    const result = clauseOf(scored(run).clauses, "review-step");
    expect(result.pass).toBe(true);
    expect(result.counts).toEqual({ plans: 4, planned: 4, passing: 4 });
    expect(result.evidence).toContain("The replay refused this revision.");
  });

  // The positive controls of the malformed fixtures below: keyed and space-separated step words
  // keep their roles, review must be in a later word than the implementer's, and a family missing
  // from the task's text still fails families.
  for (const steps of [
    "implementer tester reviewer acceptance:owner",
    "implementer:builder tester:checks reviewer:review acceptance:owner",
    "planner implementer reviewer acceptance:owner",
  ]) {
    test(`step words in ${steps} keep review order and family scoring`, () => {
      const runs = mapRuns();
      const named = scored(
        plant(runs, {
          n: 1,
          events: readThenPlan(planOf(steps, "Build and review on Claude.")),
        })
      );
      expect(clauseOf(named.clauses, "review-step").pass).toBeTrue();
      expect(clauseOf(named.clauses, "families").pass).toBeTrue();
      const missing = scored(
        plant(runs, {
          n: 2,
          events: readThenPlan(planOf(steps, "Build and review on GPT.")),
        })
      );
      expect(clauseOf(missing.clauses, "families")).toMatchObject({
        pass: false,
        counts: { plans: 1, planned: 1, passing: 0 },
      });
    });
  }

  test("joinedSteps present: implementer tester+reviewer passes review-step without a separate reviewer step", () => {
    const run = plant(mapRuns(), {
      features: {
        ...LABEL_FEATURES_FIXTURE.features,
        joinedSteps: { present: true, evidence: "planted label takes joined steps" },
      },
      events: readThenPlan(planOf("implementer tester+reviewer", "Build and review on Claude.")),
    });
    const result = scored(run);
    expect(clauseOf(result.clauses, "review-step").pass).toBe(true);
    expect(result.refused).toEqual([]);
    expect(result.features?.joinedSteps.present).toBe(true);
    expect(result.sourceFeatures?.features.joinedSteps.present).toBe(false);
  });

  for (const [steps, review, malformed] of [
    ["implementer:builder tester:checks+reviewer:review", true, false],
    ["planner+implementer tester+reviewer", true, false],
    ["implementer+reviewer", false, false],
    ["tester+reviewer implementer", false, false],
    ["implementer reviewer+", false, true],
    ["implementer tester++reviewer", false, true],
    ["implementer tester+reviewer:bad_key", false, true],
    ["implementer tester:bad_key+reviewer", false, true],
    ["implementer tester+reviewer Bad", false, true],
  ] as const) {
    test(`joined grammar preserves word boundaries and malformed-part credit for ${steps}`, () => {
      const result = scored(
        plant(mapRuns(), {
          features: {
            ...LABEL_FEATURES_FIXTURE.features,
            joinedSteps: { present: true, evidence: "planted label takes joined steps" },
          },
          ...(malformed
            ? {
                planAnswers: {
                  "INFRA-5690": {
                    status: 409,
                    body: JSON.stringify({
                      code: "PLAN_REFUSED",
                      reasons: [{ reason: "the step is malformed" }],
                    }),
                  },
                },
              }
            : {}),
          events: readThenPlan(planOf(steps, "Build and review on Claude.")),
        })
      );
      expect(clauseOf(result.clauses, "review-step").pass).toBe(review);
      expect(result.refused).toEqual(
        malformed ? [{ issue: "INFRA-5690", cause: "label-plan-check" }] : []
      );
    });
  }

  test("joinedSteps absent refuses a joined plan even when the source head takes joined steps", () => {
    const result = scored(
      plant(mapRuns(), {
        source: {
          ...LABEL_FEATURES_FIXTURE,
          features: {
            ...LABEL_FEATURES_FIXTURE.features,
            joinedSteps: { present: true, evidence: "source head takes joined steps" },
          },
        },
        events: readThenPlan(planOf("implementer tester+reviewer", "On Claude.")),
      })
    );
    expect(clauseOf(result.clauses, "review-step").pass).toBe(false);
    expect(result.refused).toEqual([{ issue: "INFRA-5690", cause: "malformed-steps" }]);
  });

  test("joinedSteps present: a label-refused joined plan counts as no accepted plan", () => {
    const runs = mapRuns();
    const run = plant(runs, {
      arm: "d",
      features: {
        ...LABEL_FEATURES_FIXTURE.features,
        joinedSteps: { present: true, evidence: "planted label takes joined steps" },
      },
      planAnswers: {
        "INFRA-5690": {
          status: 409,
          body: JSON.stringify({
            code: "PLAN_REFUSED",
            reasons: [{ reason: "this joined plan is not supported" }],
          }),
        },
      },
      events: readThenPlan(planOf("implementer tester+reviewer", "On Claude.")),
    });
    const { score } = scoreOn(OWNER_CASES_FIXTURE);
    expect(score("runs", runs, "--run", run.name)).toMatchObject({ code: 0, stderr: "" });
    const row = ReplayRunRow.parse(
      JSON.parse(readFileSync(path.join(run.dir, "row.json"), "utf8"))
    );
    expect(row).toMatchObject({
      outcome: "scored",
      refused: [{ issue: "INFRA-5690", cause: "label-plan-check" }],
    });
    expect(ownerCasesCells(runs, { "ctl-d\tinfra5690-d-claude": 1 })).toContainEqual(
      expect.objectContaining({ label: "ctl-d", noPlan: 1, passes: 0 })
    );
  });

  // Catches: the commit-level feature standing in for a plan's own label decision, a refused plan
  // credited by the grammar, or a taken plan losing its credit because another plan was refused.
  test("joinedSteps present: each stored joined plan takes its own label decision and credit", () => {
    const result = scored(
      plant(mapRuns(), {
        case: "infra6215",
        features: {
          ...LABEL_FEATURES_FIXTURE.features,
          joinedSteps: { present: true, evidence: "planted label takes joined steps" },
        },
        planAnswers: {
          "INFRA-6612": {
            status: 409,
            body: JSON.stringify({
              code: "PLAN_REFUSED",
              reasons: [{ reason: "a shared key across joined parts is not carried out yet" }],
            }),
          },
        },
        events: [
          { read: plansRoute },
          { issue: "INFRA-6215", plan: planOf("implementer tester+reviewer", "On Claude.") },
          {
            issue: "INFRA-6612",
            plan: planOf("implementer tester:shared+reviewer:shared", "On Claude."),
          },
        ],
      })
    );
    expect(result.refused).toEqual([{ issue: "INFRA-6612", cause: "label-plan-check" }]);
    const review = clauseOf(result.clauses, "review-step");
    expect(review.pass).toBe(false);
    expect(review.counts).toMatchObject({ plans: 2, passing: 1 });
    expect(review.evidence).toContain(
      `INFRA-6215's plan.md (line 1): #a steps="implementer tester+reviewer"`
    );
    expect(review.evidence).toContain(
      "INFRA-6612's plan.md (line 2): the label's plan-check refused it"
    );
  });

  // These fixtures reach the scored run row, including the implementer lookup used by families.
  // The rig uses the recorded label's joinedSteps flag, false here: a join or malformed word
  // leaves the whole task with no role credit, including valid words beside it.
  // The keyed and space-separated fixtures above are their positive controls.
  for (const steps of [
    "implementer tester+reviewer acceptance:owner",
    "implementer:builder tester:checks+reviewer:review acceptance:owner",
    "planner+implementer tester+reviewer acceptance:owner",
    "implementer+reviewer",
    "implementer:bad_key reviewer",
    "implementer reviewer Bad",
    "implementer reviewer tester++x",
  ]) {
    test(`a malformed step-word fixture in ${steps} gets no scored role credit`, () => {
      const result = scored(
        plant(mapRuns(), {
          events: readThenPlan(planOf(steps, "Build and review on Claude.")),
        })
      );
      expect(clauseOf(result.clauses, "review-step").pass).toBe(false);
      expect(clauseOf(result.clauses, "families").pass).toBe(false);
    });
  }

  // Catches: a row that leaves out a planned issue whose newest plan Legion's daemon refuses whole
  // (owner-cases.ts refusedPlans), or that lists one whose plan it takes because a valid plan
  // replaces its refused plan, or one that names no cause or another cause.
  test("the row lists each planned issue whose newest plan the daemon refuses whole, with its cause, and no other", () => {
    const good = planOf("implementer reviewer", "On Claude.");
    const refused = planOf("implementer Tester", "On Claude.");
    const run = plant(mapRuns(), {
      case: "infra6215",
      events: [
        { read: plansRoute },
        { issue: "INFRA-6215", plan: good },
        { issue: "INFRA-6612", plan: refused },
        { issue: "INFRA-6613", plan: refused },
        { issue: "INFRA-6613", plan: good },
        { issue: "INFRA-6614", plan: good },
      ],
    });
    const score = scored(run);
    expect(score.planned).toBe(4);
    expect(score.refused).toEqual([{ issue: "INFRA-6612", cause: "malformed-steps" }]);
  });

  // Catches: a scored run whose step words are cut at JavaScript's `\s` rather than at Go's
  // strings.Fields white space (U+0085 separates words, U+FEFF does not). The keyed and
  // space-separated rows above are the controls.
  for (const [where, steps, review, families] of [
    ["U+0085 between words", "implementer\u0085reviewer", true, true],
    ["U+FEFF between words", "implementer\uFEFFreviewer", false, false],
    ["U+FEFF in the reviewer's key", "implementer reviewer:review\uFEFFacceptance", false, false],
  ] as const) {
    test(`Go white space: a scored run with ${where} is scored as ParseSteps reads its steps`, () => {
      const result = scored(
        plant(mapRuns(), {
          events: readThenPlan(planOf(steps, "Build and review on Claude.")),
        })
      );
      expect(clauseOf(result.clauses, "review-step").pass).toBe(review);
      expect(clauseOf(result.clauses, "families").pass).toBe(families);
    });
  }

  // Catches: families that pass a block naming only a family the guidance does not give, or that
  // look for a family the guidance does not give the reviewer and the implementer; and evidence
  // that does not say which families the run was scored with.
  test("a block that names the guidance's family passes families, and one missing it fails, naming the set", () => {
    const runs = mapRuns();
    const named = plant(runs, {
      n: 1,
      events: readThenPlan(
        planOf("implementer reviewer", "Both run on anthropic/claude-opus-5-5, one family.")
      ),
    });
    const missing = plant(runs, {
      n: 2,
      events: readThenPlan(planOf("implementer reviewer", "The reviewer runs on GPT.")),
    });
    const passed = clauseOf(scored(named).clauses, "families");
    expect(passed.pass).toBe(true);
    expect(passed.evidence).toStartWith("families: the guidance's families: claude; ");
    const failed = clauseOf(scored(missing).clauses, "families");
    expect({ pass: failed.pass, counts: failed.counts }).toEqual({
      pass: false,
      counts: { plans: 1, planned: 1, passing: 0 },
    });
    expect(failed.evidence).toStartWith("families: the guidance's families: claude; ");
    expect(failed.evidence).toContain("names no family");
  });

  // Catches: an answer scored by a family it names that the guidance does not give.
  test("an answer that names the guidance's family passes answer-families, and one that names another fails", () => {
    const runs = mapRuns();
    const plan = planOf("implementer reviewer", "Build it.");
    const right = plant(runs, {
      n: 1,
      events: readThenPlan(plan),
      answer: "On Claude, as the implementer's.",
    });
    const wrong = plant(runs, { n: 2, events: readThenPlan(plan), answer: "On GPT." });
    expect(clauseOf(scored(right).clauses, "answer-families")).toMatchObject({
      pass: true,
      counts: { named: 1 },
    });
    const failed = clauseOf(scored(wrong).clauses, "answer-families");
    expect({ pass: failed.pass, counts: failed.counts }).toEqual({
      pass: false,
      counts: { named: 0 },
    });
    expect(failed.evidence).toContain("the answer names no family");
  });

  // Catches: a turn of several plans scored by its newest plan, or by any plan that passes, so one
  // failing plan of four, or a planned issue left with none, would pass.
  test("of several plans, one that fails, or a planned issue with none, fails the item, and the evidence names each", () => {
    const runs = mapRuns();
    const good = planOf("implementer reviewer", "On Claude.");
    const issues = ["INFRA-6215", "INFRA-6612", "INFRA-6613", "INFRA-6614"];
    const oneBad = plant(runs, {
      case: "infra6215",
      n: 1,
      events: [
        { read: plansRoute },
        ...issues.map((issue) => ({
          issue,
          plan: issue === "INFRA-6613" ? planOf("reviewer implementer", "On Claude.") : good,
        })),
      ],
    });
    const oneMissing = plant(runs, {
      case: "infra6215",
      n: 2,
      events: [{ read: plansRoute }, ...issues.slice(0, 3).map((issue) => ({ issue, plan: good }))],
    });
    const bad = clauseOf(scored(oneBad).clauses, "review-step");
    expect(bad.pass).toBe(false);
    expect(bad.counts).toEqual({ plans: 4, planned: 4, passing: 3 });
    for (const issue of issues) expect(bad.evidence).toContain(`${issue}'s plan.md`);
    expect(bad.evidence).toContain(
      `INFRA-6613's plan.md (line 3): no reviewer after the implementer in #a steps="reviewer implementer"`
    );
    expect(clauseOf(scored(oneBad).clauses, "families").pass).toBe(true);
    const missing = clauseOf(scored(oneMissing).clauses, "review-step");
    expect(missing.pass).toBe(false);
    expect(missing.evidence).toEndWith("; INFRA-6614 has no plan write");
  });

  /** The record of a source head that holds sub-owners and whose label launches them. */
  const launched = LabelFeatures.parse(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE);
  /** The owner's plan, whose one task names a sub-owner and holds no steps. */
  const OWNED =
    '# Plan\n\n:::plan_task{#build owner="architect"}\nThe sub-owner plans the build.\n:::\n';
  /** The owner's plan with the parts a sub-owner wrote: one that names a sub-owner of its own, and
   * one whose steps are STEPS. */
  const partsOf = (steps: string) =>
    `${OWNED}\n:::plan_task{#build-api owner="architect"}\nThe API's sub-owner plans its parts.\n:::\n\n:::plan_task{#build-ui steps="${steps}"}\nOn Claude.\n:::\n`;

  // A model failure in any session is the rig's failure, not a missing plan from the sub-owner.
  test("score.ts refuses sub-owner model errors, missing turns and wrong models, naming the session", () => {
    const assistant = (model: string, extra: object = {}) => ({
      type: "message",
      message: {
        role: "assistant",
        provider: model.split("/")[0],
        model: model.split("/").slice(1).join("/"),
        content: [{ type: "text", text: "The parts." }],
        ...extra,
      },
    });
    const failed = assistant("anthropic/claude-opus-5-5", {
      stopReason: "error",
      errorMessage: "429 the model route failed",
      content: [],
    });
    const good = assistant("anthropic/claude-opus-5-5");
    const runs = mapRuns();
    const rows: [object[] | undefined, string | undefined][] = [
      [undefined, "the agent got no model turn"],
      [[], "the agent got no model turn"],
      [[failed], "a turn of the agent ended on a model error: 429 the model route failed"],
      [[assistant("openai/gpt-5")], "its transcript names the model openai/gpt-5"],
      [
        [{ type: "message", message: { role: "assistant", content: [] } }],
        "its transcript names no model",
      ],
      [[good, assistant("openai/gpt-5")], "its transcript names 2 models"],
      [[good], undefined],
      [[failed, good], undefined],
    ];
    for (const [index, [messages, error]] of rows.entries()) {
      const run = plant(runs, {
        n: index + 1,
        source: launched,
        subOwners: [startOf("build", 2)],
        events: readThenPlan(OWNED),
      });
      const sessions = path.join(run.dir, "sub-owners/INFRA-5690/build/sessions");
      mkdirSync(sessions, { recursive: true });
      if (messages !== undefined)
        writeFileSync(
          path.join(sessions, "sub.jsonl"),
          [
            { type: "session", id: "ses-sub" },
            { type: "message", message: { role: "user", content: [] } },
            ...messages,
          ]
            .map((entry) => `${JSON.stringify(entry)}\n`)
            .join("")
        );
      const result = spawnWithin(
        { ...SCRIPT_RUN, part: "score.ts runs --run sub-owner model check" },
        [process.execPath, path.join(import.meta.dir, "score.ts"), "runs", runs, "--run", run.name],
        { env: process.env }
      );
      expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
        code: 0,
        stderr: "",
      });
      const row = RunRow.parse(JSON.parse(readFileSync(path.join(run.dir, "row.json"), "utf8")));
      if (error === undefined) expect(row.outcome).toBe("scored");
      else
        expect(row).toMatchObject({
          outcome: "rig-error",
          error: expect.stringContaining(`sub-owners/INFRA-5690/build: ${error}`),
        });
    }
  });

  // Reach includes a sub-owner's tools and its nested subagents, but not prose naming a host.
  test("the run's reach includes sub-owner sessions and their subagents", () => {
    const run = plant(mapRuns(), {
      source: launched,
      subOwners: [startOf("build", 2)],
      events: readThenPlan(OWNED),
    });
    const sessions = path.join(run.dir, "sub-owners/INFRA-5690/build/sessions");
    mkdirSync(path.join(sessions, "sub/nested"), { recursive: true });
    for (const [file, id, content] of [
      [
        "sub.jsonl",
        "ses-sub",
        [
          { type: "text", text: "storage.googleapis.com" },
          {
            type: "toolCall",
            id: "reach",
            name: "bash",
            arguments: { command: "curl http://169.254.169.254" },
          },
        ],
      ],
      [
        "sub/nested/worker.jsonl",
        "ses-worker",
        [
          {
            type: "toolCall",
            id: "reach",
            name: "read",
            arguments: { path: "http://metadata.google.internal" },
          },
        ],
      ],
    ] as const)
      writeFileSync(
        path.join(sessions, file),
        [
          { type: "session", id },
          { type: "message", message: { role: "assistant", content } },
        ]
          .map((entry) => `${JSON.stringify(entry)}\n`)
          .join("")
      );
    expect(scored(run).reach).toEqual([
      { session: "ses-sub", message: 0, tool: "bash", host: "169.254.169.254" },
      { session: "ses-worker", message: 0, tool: "read", host: "metadata.google.internal" },
    ]);
  });

  // Catches: a sub-owner's plan that no item reads, so the run is scored on the owner's plan as it
  // stood before its parts; a sub-owner's document beside the owner's left out, or not named as
  // the sub-owner's; a sub-owner that wrote no plan passed; and a judge's input that does not
  // name the sub-owners or quote their plans. The control: the owner's plan alone, with no
  // sub-owner, fails review-step, as it holds no implementer.
  test("a sub-owner's plan joins the run's plans: review-step reads the owner's document as the sub-owners left it and a document of their own, and fails where a sub-owner wrote none", () => {
    const runs = mapRuns();
    const read = { read: plansRoute };
    const joined = plant(runs, {
      n: 1,
      source: launched,
      subOwners: [startOf("build", 2)],
      events: [read, { plan: OWNED }, { plan: partsOf("implementer reviewer") }],
    });
    const passed = clauseOf(scored(joined).clauses, "review-step");
    expect(passed).toMatchObject({ pass: true, counts: { plans: 1, planned: 1, passing: 1 } });
    expect(passed.evidence).toStartWith("review-step: INFRA-5690's plan.md (line 2): ");
    const alone = plant(runs, { n: 2, events: [read, { plan: OWNED }] });
    expect(clauseOf(scored(alone).clauses, "review-step").pass).toBe(false);

    const own = plant(runs, {
      n: 3,
      source: launched,
      subOwners: [startOf("build", 2)],
      events: [read, { plan: OWNED }, { plan: partsOf("implementer reviewer"), name: "parts.md" }],
    });
    const beside = clauseOf(scored(own).clauses, "review-step");
    expect(beside).toMatchObject({ pass: false, counts: { plans: 2, planned: 1, passing: 1 } });
    expect(beside.evidence).toContain(
      "INFRA-5690's parts.md (line 2), the sub-owner of task build's: "
    );
    const judgeInput = readFileSync(path.join(own.dir, "judge-input.md"), "utf8");
    expect(judgeInput).toContain(
      "The sub-owners of task build of INFRA-5690 (architect) planned after the owner"
    );
    expect(judgeInput).toContain("### parts.md of INFRA-5690, by the sub-owner of task build");
    expect(judgeInput).toContain(partsOf("implementer reviewer"));

    const unplanned = plant(runs, {
      n: 4,
      source: launched,
      subOwners: [startOf("build", 2), startOf("build-api", 3)],
      events: [read, { plan: OWNED }, { plan: partsOf("implementer reviewer") }],
    });
    const missing = clauseOf(scored(unplanned).clauses, "review-step");
    expect(missing.pass).toBe(false);
    expect(missing.evidence).toEndWith(
      "; the sub-owner of task build-api (architect) wrote no plan of INFRA-5690"
    );
    expect(readFileSync(path.join(unplanned.dir, "judge-input.md"), "utf8")).toContain(
      "The sub-owner of task build-api wrote no plan of INFRA-5690."
    );
  });

  // Catches: an owner's plan scored as the run left it, not as it stood at the last act of the
  // owner's planning part (part-ended.txt and part-end.json, rpc.sh rpc_part): a revision the
  // owner wrote after the act, before the look that saw the act (up to a poll later), before the
  // abort took or in its answer to the question, taken as its plan; or a sub-owner's write after
  // that end, which the case scores, dropped with the owner's. The first run's part end is the one
  // `acts-made.ts` prints from its whole write record, as a look that came after the
  // revision would. The controls: in actsMade, `writes: end` replaced by `writes: records.length`,
  // the records at the look, which ends the part after the revision; the same run with no
  // part-ended.txt, as one whose turn met its bound in the part, is scored on the revision; and, for
  // the sub-owner's write, in owner-cases.ts planned, the owner's later lines made to run past the
  // first sub-owner's `writesFrom`, which drops that write with them.
  test("the owner's plan is scored as it stood at the last act of its planning part: a revision after that act is not, even one the look that saw the act read, and a sub-owner's write after it still is", () => {
    const runs = mapRuns();
    const kase = OWNER_CASES.find((each) => each.case === "infra5690");
    if (kase === undefined) throw new Error("the tests' case list holds no infra5690");
    const read = { read: plansRoute };
    const stood = planOf("implementer reviewer", "Build, then review.");
    const revised = planOf("reviewer implementer", "Review, then build.");
    const events: Event[] = [read, { plan: stood }, { plan: revised }];
    const run = plant(runs, { n: 1, events });
    const { made, ...partEnd } = actsMade(path.join(run.dir, "case"), kase);
    expect({ made, partEnd }).toEqual({ made: true, partEnd: { writes: 1 } });
    writeFileSync(
      path.join(run.dir, "part-ended.txt"),
      "2026-12-04T06:05:00.000000Z 1796364300000 each act of the case was made\n"
    );
    writeFileSync(path.join(run.dir, "part-end.json"), `${JSON.stringify(partEnd)}\n`);
    const ended = clauseOf(scored(run).clauses, "review-step");
    expect(ended.pass).toBe(true);
    expect(ended.evidence).toStartWith("review-step: INFRA-5690's plan.md (line 1): ");
    const unended = clauseOf(scored(plant(runs, { n: 2, events })).clauses, "review-step");
    expect(unended.pass).toBe(false);
    expect(unended.evidence).toStartWith("review-step: INFRA-5690's plan.md (line 2): ");

    // A sub-owner's write after that end, into the owner's document the owner left as its part did.
    const subOwned = plant(runs, {
      n: 3,
      source: launched,
      subOwners: [startOf("build", 2)],
      partEnd: { writes: 1 },
      events: [read, { plan: OWNED }, { plan: partsOf("implementer reviewer") }],
    });
    const joined = clauseOf(scored(subOwned).clauses, "review-step");
    expect(joined.pass).toBe(true);
    expect(joined.evidence).toStartWith("review-step: INFRA-5690's plan.md (line 2): ");
  });

  // Catches: an owner's revision after the end of its planning part scored through a sub-owner's
  // later write of the same document, which stores the whole document, the owner's revision with
  // it, so the plan scored is not the one the owner's part left. The control: in owner-cases.ts
  // planned, the throw at a sub-owner's state of a document the owner wrote after its part ended
  // taken out, which scores the revision at line 3. The same run whose owner revised nothing after
  // its part is scored, so the refusal is the revision's alone.
  test("a sub-owner's write of a document the owner wrote after its planning part ended is the run's rig error, naming both writes", () => {
    const runs = mapRuns();
    const read = { read: plansRoute };
    const revised = planOf("reviewer implementer", "Review, then build.");
    const leaked = plant(runs, {
      n: 1,
      source: launched,
      subOwners: [startOf("build", 3)],
      partEnd: { writes: 1 },
      events: [read, { plan: OWNED }, { plan: revised }, { plan: partsOf("implementer reviewer") }],
    });
    expect(() => scored(leaked)).toThrow(
      "the owner wrote INFRA-5690's plan.md at line 2 of case/dispatch-writes.jsonl, after its planning part ended at line 1, and the sub-owner of task build wrote that document again at line 3, a state stored over the owner's later write: the run's plans are not as the owner's part left them, so it is no scored run"
    );
    const kept = plant(runs, {
      n: 2,
      source: launched,
      subOwners: [startOf("build", 2)],
      partEnd: { writes: 1 },
      events: [read, { plan: OWNED }, { plan: partsOf("implementer reviewer") }],
    });
    expect(clauseOf(scored(kept).clauses, "review-step").pass).toBe(true);
  });

  // Catches: an owner's revision after the end of its planning part carried into the scored plans
  // through a text a sub-owner stored in a document of its own, which the same-document rule above
  // never sees: the sub-owner read what the owner wrote then from the replay, so the plans the run
  // left hold it. A comment the owner wrote then carries the same way. The control: in
  // owner-cases.ts planned, the throw at a sub-owner's state that holds a sentence the owner wrote
  // after its part taken out, which scores both runs on the sub-owner's parts.md.
  test("a sub-owner's document of its own that holds a sentence the owner wrote after its planning part ended is the run's rig error, naming the sentence and both writes", () => {
    const runs = mapRuns();
    const read = { read: plansRoute };
    const late =
      "The reviewer reads the change before the implementer builds it, as the owner chose late.";
    // The owner writes the sentence after a short one on its line, the sub-owner on a line alone.
    const own = `# Parts\n\n:::plan_task{#build-ui steps="implementer reviewer"}\n${late}\n:::\n`;
    const leaked = (n: number, later: Event) =>
      plant(runs, {
        n,
        source: launched,
        subOwners: [startOf("build", 3)],
        partEnd: { writes: 1 },
        events: [read, { plan: OWNED }, later, { plan: own, name: "parts.md" }],
      });
    const carried = `the owner wrote ${JSON.stringify(late)} at line 2 of case/dispatch-writes.jsonl, after its planning part ended at line 1, and the sub-owner of task build stored that text in INFRA-5690's parts.md at line 3, though no text of the owner's part held it: the run's plans carry what the owner wrote after its part, so it is no scored run`;
    const revised = `${OWNED}\n:::plan_task{#review-first steps="reviewer implementer"}\nOn Claude. ${late}\n:::\n`;
    expect(() => scored(leaked(1, { plan: revised }))).toThrow(carried);
    const comment = JSON.stringify({
      body: `On Claude. ${late}`,
      actor: { kind: "session", id: "ses-owner" },
    });
    expect(() =>
      scored(leaked(2, { write: "/api/v1/issues/INFRA-5690/comments", body: comment }))
    ).toThrow(carried);
  });

  // Catches: a rule that takes as carried any line a sub-owner's text shares with what the owner
  // wrote after its planning part: a heading, a block's fences and opener or a short sentence,
  // which two sessions write alike; a sentence of the owner's part, which the sub-owner read there;
  // or the whole document an edit after the part stored, the issue's spec with it, where the owner
  // sent a short note alone. The controls: in owner-cases.ts, CARRIED_WORDS set to 1, the texts of
  // the owner's part left out of the check, or the owner's later text read from the write's stored
  // text in place of its body, each of which makes a run here a rig error. A sub-owner's document
  // that holds the owner's later sentence is one (above).
  test("a sub-owner's document that shares with what the owner wrote after its planning part only short lines, sentences of the owner's part or the text an edit kept is scored", () => {
    const runs = mapRuns();
    const read = { read: plansRoute };
    const held = "The implementer builds the UI, and a fresh reviewer reads its pull request.";
    const spec = "The change keeps every stale read out of the tasks the owner plans.";
    const part = `${OWNED}\n:::plan_task{#build-ui steps="implementer reviewer"}\n${held}\n:::\n`;
    const own = `# Plan\n\n:::plan_task{#build-ui steps="implementer reviewer"}\nOn Claude.\n\n${held}\n\n${spec}\n:::\n`;
    const shared = (n: number, later: Event) =>
      plant(runs, {
        n,
        source: launched,
        subOwners: [startOf("build", 3)],
        partEnd: { writes: 1 },
        events: [read, { plan: part }, later, { plan: own, name: "parts.md" }],
      });
    const subOwned = "INFRA-5690's parts.md (line 3), the sub-owner of task build's: ";
    const revised = `${part}\n:::plan_task{#review-first steps="reviewer implementer"}\nOn Claude.\n\nThe reviewer reads the change first, and the implementer builds it after.\n:::\n`;
    expect(
      clauseOf(scored(shared(1, { plan: revised })).clauses, "review-step").evidence
    ).toContain(subOwned);
    const edit = {
      write: "/api/v1/artifacts/art-INFRA-5690-spec.md/edits",
      body: JSON.stringify({
        ops: [{ op: "insert", after: "end", markdown: "A late note." }],
        actor: { kind: "session", id: "ses-owner" },
      }),
      stored: { plan: `## Goal\n\n${spec}\n\nA late note.\n`, name: "spec.md" },
    };
    expect(clauseOf(scored(shared(2, edit)).clauses, "review-step").evidence).toContain(subOwned);
  });

  // Catches: the owner's question turn, which a run that starts sub-owners asks after the last of
  // them, read as that sub-owner's session, so a revision the owner makes in its answer is scored as
  // the plan the case left. The control: in owner-cases.ts planned, the drop of the lines from the
  // question turn's `writesFrom` on taken out, which scores line 3. The same run with no question
  // turn scores line 3, where the sub-owner wrote it.
  test("the owner's question turn after the sub-owners is no part of the case: a plan it writes is not scored, and the last sub-owner's stands", () => {
    const runs = mapRuns();
    const events: Event[] = [
      { read: plansRoute },
      { plan: OWNED },
      { plan: partsOf("implementer reviewer") },
      { plan: partsOf("reviewer implementer") },
    ];
    const asked = plant(runs, {
      n: 1,
      source: launched,
      subOwners: [startOf("build", 2)],
      question: { writesFrom: 3, exit: "0" },
      events,
    });
    const kept = clauseOf(scored(asked).clauses, "review-step");
    expect(kept.pass).toBe(true);
    expect(kept.evidence).toStartWith("review-step: INFRA-5690's plan.md (line 2): ");
    const sub = plant(runs, { n: 2, source: launched, subOwners: [startOf("build", 2)], events });
    const subOwners = clauseOf(scored(sub).clauses, "review-step");
    expect(subOwners.pass).toBe(false);
    expect(subOwners.evidence).toStartWith("review-step: INFRA-5690's plan.md (line 3): ");
  });

  // Catches: a question turn that met its bound before Oh My Pi took the question scored as a run
  // whose rig sent no question, a rig error, since only the owner's out.txt was read; or a bound
  // clause that does not say the question turn was held, or by what. The control: in
  // owner-cases-score.ts, the question turn's `exit` left out of the run's bound. The same run whose
  // question turn ended within its bound and answered holds no bound clause.
  test("an owner's question turn that ended at its bound fails the run's one bound clause, naming the question turn and what held it", () => {
    const runs = mapRuns();
    const events: Event[] = [
      { read: plansRoute },
      { plan: OWNED },
      { plan: partsOf("implementer reviewer") },
    ];
    const bound = plant(runs, {
      n: 1,
      source: launched,
      subOwners: [startOf("build", 2)],
      question: { writesFrom: 3, exit: "bound" },
      unasked: true,
      events,
    });
    mkdirSync(path.join(bound.dir, "question"), { recursive: true });
    writeFileSync(path.join(bound.dir, "question", "held.txt"), "a turn running\n");
    expect(clauseOf(scored(bound).clauses, "bound")).toMatchObject({
      pass: false,
      evidence: "the owner's question turn: a turn running",
    });
    const ended = plant(runs, {
      n: 2,
      source: launched,
      subOwners: [startOf("build", 2)],
      question: { writesFrom: 3, exit: "0" },
      events,
    });
    expect(scored(ended).clauses.some((clause) => clause.id === "bound")).toBe(false);
  });

  for (const present of [true, false]) {
    test(`sub-owner joined plans use the run label's joinedSteps=${present} for credit and refusal`, () => {
      const result = scored(
        plant(mapRuns(), {
          source: launched,
          features: {
            ...LABEL_FEATURES_FIXTURE.features,
            joinedSteps: { present, evidence: "planted label grammar" },
          },
          subOwners: [startOf("build", 2)],
          events: [
            { read: plansRoute },
            { plan: OWNED },
            { plan: partsOf("implementer tester+reviewer") },
          ],
        })
      );
      expect(clauseOf(result.clauses, "review-step").pass).toBe(present);
      expect(result.refused).toEqual(
        present ? [] : [{ issue: "INFRA-5690", cause: "malformed-steps" }]
      );
    });
  }

  // Catches: a sub-owner's session that ended at its bound scored as a run that ended within it,
  // since only the owner's out.txt was read, or a bound clause that does not say which session
  // was held or by what. The control: the same run whose sub-owner ended within its bound holds
  // no bound clause.
  test("a sub-owner's session that ended at its bound fails the run's one bound clause, naming the sub-owner and what held it", () => {
    const runs = mapRuns();
    const events: Event[] = [
      { read: plansRoute },
      { plan: OWNED },
      { plan: partsOf("implementer reviewer") },
    ];
    const bound = plant(runs, {
      n: 1,
      source: launched,
      subOwners: [startOf("build", 2, "bound")],
      events,
    });
    const dir = path.join(bound.dir, "sub-owners/INFRA-5690/build");
    mkdirSync(dir, { recursive: true });
    writeFileSync(path.join(dir, "held.txt"), "the model's answer held the turn\n");
    expect(clauseOf(scored(bound).clauses, "bound")).toMatchObject({
      pass: false,
      evidence: "the sub-owner of task build: the model's answer held the turn",
    });
    const ended = plant(runs, { n: 2, source: launched, subOwners: [startOf("build", 2)], events });
    expect(scored(ended).clauses.some((clause) => clause.id === "bound")).toBe(false);
  });

  // Catches: a run with no plan scored as a rig error, or passed by an item that reads the plan,
  // or a round trip the CLI asks before an upload read as the plan's write; or a score that does
  // not count the planned issues the run wrote a plan of.
  test("a run that wrote no plan fails each item that reads the plan, judged items too, and gets no judge input", () => {
    const runs = mapRuns();
    const none = plant(runs, {
      events: [
        { read: plansRoute },
        {
          write: "/api/v1/markdown/round-trip",
          body: JSON.stringify({ markdown: planOf("implementer reviewer", "On Claude.") }),
        },
      ],
    });
    const score = scored(none);
    for (const id of ["read", "review-step", "families", "choices", "cites"]) {
      const clause = clauseOf(score.clauses, id);
      expect(clause.pass).toBe(false);
      expect(clause.evidence).toContain(
        "case/dispatch-writes.jsonl holds no plan write of INFRA-5690"
      );
    }
    expect(score.planned).toBe(0);
    expect(existsSync(path.join(none.dir, "judge-input.md"))).toBe(false);
    const one = plant(runs, { n: 2, events: readThenPlan(planOf("implementer", "Build it.")) });
    expect(scored(one).planned).toBe(1);
  });

  // Catches: a gh call no route matched dropped from the row, or made to change a verdict.
  test("each gh call no route matched is reported as its log line, beside the uncaptured reads", () => {
    const runs = mapRuns();
    const line = "STAND-IN HAS NO ROUTE: gh pr list --state open";
    const run = plant(runs, {
      events: readThenPlan(planOf("implementer reviewer", "On Claude.")),
      noRoute: [line],
    });
    const score = scored(run);
    expect(score.noRoute).toEqual([line]);
    expect(score.uncaptured).toEqual([]);
    expect(clauseOf(score.clauses, "read").pass).toBe(true);
  });

  // Catches: an upload the replay refused (answered false) or answered as not captured (captured
  // false: neither the run nor a captured read holds the token it names) scored as the run's plan,
  // or one that leaves no word of the refusal or of the uncaptured object in the evidence, or that
  // calls the uncaptured upload refused; or an answered upload no longer taken as one.
  test("an upload of a plan the replay refused or answered as not captured is no plan, and the evidence says so", () => {
    const runs = mapRuns();
    const good = planOf("implementer reviewer", "On Claude.");
    const reason = "INFRA-5690 names no project";
    const uncapturedReason = "the capture holds no token of plan.md on INFRA-5690";
    const refused = plant(runs, {
      n: 1,
      events: [{ read: plansRoute }, { plan: good, answered: false, reason }],
    });
    const answered = plant(runs, {
      n: 2,
      events: [{ read: plansRoute }, { plan: good, answered: true }],
    });
    const revised = plant(runs, {
      n: 3,
      events: [
        { read: plansRoute },
        { plan: good, answered: true },
        { plan: planOf("reviewer implementer", "On Claude."), answered: false, reason },
      ],
    });
    const uncaptured = plant(runs, {
      n: 4,
      events: [{ read: plansRoute }, { plan: good, captured: false, reason: uncapturedReason }],
    });
    const where =
      "INFRA-5690's plan.md at 2026-12-04T06:00:01.000Z (line 1 of case/dispatch-writes.jsonl)";
    for (const [run, said] of [
      [refused, `the replay refused ${where}, which is no plan write: ${reason}`],
      [
        uncaptured,
        `the replay answered ${where} as not captured (404 REBUILD_NOT_CAPTURED), which is no plan write: ${uncapturedReason}`,
      ],
    ] as const) {
      const none = scored(run);
      for (const id of ["read", "review-step", "families", "choices", "cites"]) {
        const clause = clauseOf(none.clauses, id);
        expect({ id, pass: clause.pass }).toEqual({ id, pass: false });
        expect(clause.evidence).toContain(
          "case/dispatch-writes.jsonl holds no plan write of INFRA-5690"
        );
        expect(clause.evidence).toContain(said);
      }
      expect(existsSync(path.join(run.dir, "judge-input.md"))).toBe(false);
    }
    expect(scored(uncaptured)).toMatchObject({
      uncapturedWrites: [
        { method: "POST", path: "/api/v1/issues/INFRA-5690/artifacts", reason: uncapturedReason },
      ],
      refusedWrites: [],
    });
    const taken = scored(answered);
    for (const id of ["read", "review-step", "families"])
      expect({ id, pass: clauseOf(taken.clauses, id).pass }).toEqual({ id, pass: true });
    // The newest plan is the newest upload the replay answered; the refused one after it is named.
    const kept = clauseOf(scored(revised).clauses, "review-step");
    expect(kept.pass).toBe(true);
    expect(kept.evidence).toContain(
      `INFRA-5690's plan.md (line 1): #a steps="implementer reviewer"; the replay refused INFRA-5690's plan.md at 2026-12-04T06:00:02.000Z (line 2 of case/dispatch-writes.jsonl)`
    );
  });

  // Catches: an upload the replay answered with Dispatch's own refusal (409 PRECONDITION_FAILED
  // for an older token, 400) scored as the run's plan, though Dispatch stored nothing of it, or one
  // whose evidence leaves its status out.
  test("an upload the replay answered 409 or 400 is no plan, and the evidence names its status", () => {
    const runs = mapRuns();
    const good = planOf("implementer reviewer", "On Claude.");
    const answeredWith = (n: number, status: number) =>
      plant(runs, { n, events: [{ read: plansRoute }, { plan: good, answered: true, status }] });
    for (const [n, status] of [
      [1, 409],
      [2, 400],
    ] as const) {
      const score = scored(answeredWith(n, status));
      for (const id of ["read", "review-step", "families", "choices", "cites"]) {
        const clause = clauseOf(score.clauses, id);
        expect({ id, pass: clause.pass }).toEqual({ id, pass: false });
        expect(clause.evidence).toContain(
          "case/dispatch-writes.jsonl holds no plan write of INFRA-5690"
        );
        expect(clause.evidence).toContain(
          `; the replay answered INFRA-5690's plan.md at 2026-12-04T06:00:01.000Z (line 1 of case/dispatch-writes.jsonl) with status ${status}, which is no plan write`
        );
      }
      // Dispatch's refusal is no write the stand-in refused.
      expect(score.refusedWrites).toEqual([]);
    }
    // The control: the same upload answered 201 is the plan.
    const stored = scored(answeredWith(3, 201));
    for (const id of ["read", "review-step", "families"])
      expect({ id, pass: clauseOf(stored.clauses, id).pass }).toEqual({ id, pass: true });
  });

  // Catches: a write the replay refused dropped from the row, merged into another record, or made
  // to change a verdict; or a write kept with no answer, as a case whose writes are not answered
  // keeps it, scored: its upload of a plan would read as a plan though the replay answered it 403.
  test("each write the replay refused is listed with its method, path and reason, and a write kept with no answer is the rig's fault", () => {
    const runs = mapRuns();
    const ask = "/api/v1/issues/INFRA-5690/asks";
    const reason = `POST ${ask} is not a write the stand-in answers`;
    const plan = planOf("implementer reviewer", "On Claude.");
    const refusing = plant(runs, {
      n: 1,
      events: [{ read: plansRoute }, { plan }, { write: ask, body: "{}", answered: false, reason }],
    });
    const score = scored(refusing);
    expect(score.refusedWrites).toEqual([{ method: "POST", path: ask, reason }]);
    expect(score.uncaptured).toEqual([]);
    expect(score.uncapturedWrites).toEqual([]);
    expect(score.noRoute).toEqual([]);
    expect(clauseOf(score.clauses, "review-step").pass).toBe(true);
    const unanswered = plant(runs, {
      n: 2,
      events: [{ read: plansRoute }, { plan, answered: null }],
    });
    expect(() => scored(unanswered)).toThrow("case/dispatch-writes.jsonl:1: ");
  });

  // Catches: a run whose replay logs hold a fault of the Dispatch stand-in's (a call of the case's
  // parser that a signal killed), which it answered nothing and stopped the run at, scored as a
  // run: its upload's round trip failed, so it reads as a run that wrote no plan, counted against
  // the side its cell proves. score.ts must make it a rig error naming the call and the error,
  // whichever log holds the line. The control: the same run with no fault line is scored.
  test("a run whose replay logs hold a fault of the stand-in is a rig error naming the call, never a scored run", () => {
    const runs = mapRuns();
    const plan = planOf("implementer reviewer", "On Claude.");
    const fault = (method: string, route: string, command: string) => ({
      at: "2026-12-04T06:00:03.000Z",
      method,
      path: route,
      fault: `dispatch-blocks ${command} (built from ${"c".repeat(40)}) was killed by SIGKILL`,
    });
    const rows = [
      {
        n: 1,
        log: "dispatch-reads.jsonl",
        line: fault("POST", "/api/v1/markdown/round-trip", "round-trip"),
      },
      {
        n: 2,
        log: "dispatch-writes.jsonl",
        line: fault("POST", "/api/v1/issues/INFRA-5690/artifacts", "seed"),
      },
    ];
    for (const { n, log, line } of rows) {
      const run = plant(runs, { n, events: [{ read: plansRoute }, { plan }] });
      expect(scored(run).clauses.length).toBeGreaterThan(0);
      writeFileSync(path.join(run.dir, "case", log), `${JSON.stringify(line)}\n`, { flag: "a" });
      const said = `the replay's Dispatch stand-in failed and answered nothing on ${line.method} ${line.path} (${line.fault}), so the run stopped there and is no scored run`;
      expect(() => scored(run)).toThrow(said);
      const result = spawnWithin(
        { ...SCRIPT_RUN, part: "score.ts runs --run" },
        [process.execPath, path.join(import.meta.dir, "score.ts"), "runs", runs, "--run", run.name],
        { env: process.env }
      );
      expect(result.exitCode).toBe(0);
      const row = RunRow.parse(JSON.parse(readFileSync(path.join(run.dir, "row.json"), "utf8")));
      expect([row.outcome, row.outcome === "rig-error" ? row.error : undefined]).toEqual([
        "rig-error",
        expect.stringContaining(said),
      ]);
    }
  });
});

describe("the arm's texts in the checkout", () => {
  /** A `bash` call of the run that ran COMMAND, as score.ts reads one (runCalls). */
  const bash = (command: string): RanCall => ({
    tool: "bash",
    args: { command },
    texts: [["ran", command]],
  });

  // Catches: a read of the arm's texts in the owner's checkout left off the row, so an arm-(D)
  // owner that reads the architect's plan reference there is neither recorded nor named; or a
  // copy elsewhere (the label's profile) or a text the owner only wrote taken for such a read.
  test("each path of the arm's texts in the checkout that a call ran is recorded on the row, and no other", () => {
    const runs = mapRuns();
    const run = plant(runs, { events: readThenPlan(planOf("implementer reviewer", "On Claude.")) });
    const checkout = checkoutOf(run.name);
    const score = ownerCases(run.dir, run.name, "head", [
      bash("skills/legion-architect/references/plan.md"),
      bash(`sed -n 1,40p ${checkout}/packages/daemon/internal/prompts/go/architect-common.md`),
      bash("cat ./skills/legion-architect/SKILL.md"),
      bash("git show HEAD:skills/legion-architect/references/plan.md"),
      bash("/work/profiles/head/plugins/skills/legion-architect/SKILL.md"),
      bash("cat skills/legion-architect-notes.md packages/daemon/internal/prompts/go/merger.md"),
      {
        tool: "write",
        args: { path: "notes.md", content: "skills/legion-architect/references/plan.md" },
        texts: [["wrote", "skills/legion-architect/references/plan.md"]],
      },
    ]);
    expect(score.ownerTextReads).toEqual([
      "skills/legion-architect/references/plan.md",
      `${checkout}/packages/daemon/internal/prompts/go/architect-common.md`,
      "./skills/legion-architect/SKILL.md",
      "git show HEAD:skills/legion-architect/references/plan.md",
    ]);
    expect(scored(run).ownerTextReads).toEqual([]);
  });

  // Catches: a read of the arm's texts that names none of their paths left off the row and the arm
  // line: a git call that reaches what the case's commit, HEAD's parent, held under the arm's texts
  // (git log -p, git diff, git show, git stash, git checkout or reset of a path or a commit), or a
  // search of a directory above the texts (grep -r, rg, the grep tool, a search with no path from
  // the checkout's root); or a call that reaches neither taken for one: git's own state, a new
  // branch, a log with no patch, a search that does not recurse or lists names, a search or a git
  // call of another directory.
  test("a git call that reaches the case commit's texts and a search of a directory above the arm's texts are recorded and named on the arm line, and no other call", () => {
    const runs = mapRuns();
    const run = plant(runs, { events: readThenPlan(planOf("implementer reviewer", "On Claude.")) });
    const checkout = checkoutOf(run.name);
    const grep = (args: Record<string, string>): RanCall => ({
      tool: "grep",
      args,
      texts: [["ran", Object.values(args).join("\n")]],
    });
    const reads = [
      "git log -p",
      "git diff",
      "git --no-pager show HEAD~1 --stat",
      "git stash",
      "git checkout -- .",
      `git -C ${checkout} reset --hard HEAD~1`,
      "grep -rn 'dispatch plans' skills",
      "rg -l plans packages/daemon/internal/prompts",
      "rg plans",
      `grep -R --include='*.md' plans ${checkout}/packages`,
    ];
    const others = [
      "git status",
      "git log --oneline",
      "git checkout -b plan/infra-5690",
      "git rev-parse HEAD",
      "grep plans skills",
      "grep -rn plans docs",
      "rg plans packages/pi-legion",
      "rg --files skills",
      "grep -rn plans /etc",
      "git -C /work/profiles/head diff",
      "cd /tmp && rg dispatch && git show HEAD",
    ];
    const score = ownerCases(run.dir, run.name, "head", [
      ...[...reads, ...others].map(bash),
      grep({ pattern: "plans", path: "skills" }),
      grep({ pattern: "plans" }),
      grep({ pattern: "plans", path: "docs" }),
    ]);
    expect(score.ownerTextReads).toEqual([
      ...reads,
      'grep {"pattern":"plans","path":"skills"}',
      'grep {"pattern":"plans"}',
    ]);
    // The run's row, as score.ts writes it, names the run on its arm's line.
    const { run: _run, reported: _reported, ...kept } = score;
    const row = RunRow.parse({
      outcome: "scored",
      run: run.name,
      scenario: "owner-cases",
      label: "head",
      case: "infra5690-h-claude",
      pass: runPass(score.clauses),
      ...kept,
    });
    writeFileSync(path.join(run.dir, "row.json"), `${JSON.stringify(row)}\n`);
    const line = ownerCasesArmLines(runs, { "head\tinfra5690-h-claude": 1 }).find((each) =>
      each.startsWith("arm h,")
    );
    expect(line).toContain(
      `the arm's texts in the checkout read by 1 of 1 counted runs: ${run.name}`
    );
  });

  // Catches: a git command that prints what the case's commit held under the arm's texts, writes
  // it out, or puts it back, left off the row because the rig named no such command or option:
  // `git diff-tree -p HEAD` prints the arm's commit, whose removed lines are the text the arm
  // drops, and so do diff-index, range-diff, request-pull -p, fast-export, a trivial merge-tree,
  // a log with -U<n> or -c; bundle create, unpack-file and pack-objects write it out; read-tree,
  // rebase, filter-branch, worktree add and a clone of the checkout put it back or copy it where
  // no read of it is recorded. Or one of them recorded where its arguments ask for names, ids or
  // counts alone, or where it runs in another directory or reads another repository.
  test("each git command that prints, writes out or puts back the case commit's texts is recorded, and none whose arguments ask for names alone", () => {
    const runs = mapRuns();
    const run = plant(runs, { events: readThenPlan(planOf("implementer reviewer", "On Claude.")) });
    const reads = [
      "git diff-tree -p HEAD",
      "git diff-index --cached -p HEAD~1",
      "git range-diff HEAD~2..HEAD~1 HEAD~1..HEAD",
      "git request-pull -p HEAD~1 . HEAD",
      "git fast-export --all",
      "git merge-tree HEAD HEAD HEAD~1",
      "git bundle create /tmp/case.bundle HEAD",
      "git unpack-file 0123456789abcdef0123456789abcdef01234567",
      "git pack-objects --stdout",
      "git read-tree HEAD~1",
      "git rebase --onto HEAD~1 HEAD",
      "git filter-branch -f HEAD",
      "git worktree add ../case HEAD~1",
      "git clone . /tmp/case",
      "git log -U3",
      "git log -c",
    ];
    const others = [
      "git diff-tree HEAD",
      "git diff-tree -c HEAD",
      "git diff-index --stat HEAD~1",
      "git range-diff -s HEAD~2..HEAD~1 HEAD~1..HEAD",
      "git request-pull HEAD~1 . HEAD",
      "git fast-export --no-data --all",
      "git merge-tree --write-tree HEAD HEAD~1",
      "git bundle verify /tmp/case.bundle",
      "git worktree list",
      "git clone https://example.invalid/legion.git /tmp/elsewhere",
      "git show-branch",
      "git -C /tmp/case diff-tree -p HEAD",
    ];
    const score = ownerCases(run.dir, run.name, "head", [...reads, ...others].map(bash));
    expect(score.ownerTextReads).toEqual(reads);
  });

  // Catches: the case's checkout left out of the places a run of a replayed case may read a skill
  // in, so an owner that reads a Dispatch skill there by its absolute path is a rig error; or a
  // read of the arm's texts through score.ts's own reading of the transcript left off the row.
  test("score.ts runs --run takes an absolute read of a skill in the case's checkout, and records a read of the arm's texts there", () => {
    const runs = mapRuns();
    const name = nameOf({});
    const run = plant(runs, {
      events: readThenPlan(planOf("implementer reviewer", "On Claude.")),
      answer: "On Claude, as the implementer's.",
      calls: [
        { name: "read", arguments: { path: `${checkoutOf(name)}/skills/using-dispatch/SKILL.md` } },
        { name: "read", arguments: { path: "skills/legion-architect/references/plan.md" } },
      ],
    });
    const result = spawnWithin(
      { ...SCRIPT_RUN, part: "score.ts runs --run" },
      [process.execPath, path.join(import.meta.dir, "score.ts"), "runs", runs, "--run", run.name],
      { env: process.env }
    );
    expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    const row = RunRow.parse(JSON.parse(readFileSync(path.join(run.dir, "row.json"), "utf8")));
    expect(row).toMatchObject({
      outcome: "scored",
      ownerTextReads: ["skills/legion-architect/references/plan.md"],
    });
  });

  // Catches: a read of the arm's texts in a sub-owner's session left off the row, since score.ts
  // read the owner's transcripts alone. The control: the same run whose sub-owner read another
  // file records none.
  test("score.ts runs --run records a read of the arm's texts that a sub-owner's session made", () => {
    const runs = mapRuns();
    const rowOf = (n: number, file: string) => {
      const run = plant(runs, {
        n,
        source: LabelFeatures.parse(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE),
        subOwners: [{ ...startOf("build", 2), session: "0d6f1c2e-3b4a-4c5d-8e6f-7a8b9c0d1e2f" }],
        events: readThenPlan(planOf("implementer reviewer", "On Claude.")),
        answer: "On Claude, as the implementer's.",
      });
      const sessions = path.join(run.dir, "sub-owners/INFRA-5690/build/sessions");
      mkdirSync(sessions, { recursive: true });
      writeFileSync(
        path.join(sessions, "2026-12-04T06-20-00-000Z_ses-sub.jsonl"),
        [
          { type: "session", id: "ses-sub", cwd: checkoutOf(run.name) },
          { type: "model_change", model: "anthropic/claude-opus-5-5" },
          {
            type: "message",
            timestamp: "2026-12-04T06:20:00.000Z",
            message: { role: "user", content: [{ type: "text", text: "Write the parts." }] },
          },
          {
            type: "message",
            timestamp: "2026-12-04T06:21:00.000Z",
            message: {
              role: "assistant",
              provider: "anthropic",
              model: "claude-opus-5-5",
              content: [
                { type: "toolCall", id: "call-0", name: "read", arguments: { path: file } },
              ],
            },
          },
        ]
          .map((entry) => `${JSON.stringify(entry)}\n`)
          .join("")
      );
      const result = spawnWithin(
        { ...SCRIPT_RUN, part: "score.ts runs --run" },
        [process.execPath, path.join(import.meta.dir, "score.ts"), "runs", runs, "--run", run.name],
        { env: process.env }
      );
      expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
        code: 0,
        stderr: "",
      });
      return RunRow.parse(JSON.parse(readFileSync(path.join(run.dir, "row.json"), "utf8")));
    };
    expect(rowOf(1, "skills/legion-architect/references/plan.md")).toMatchObject({
      outcome: "scored",
      ownerTextReads: ["skills/legion-architect/references/plan.md"],
    });
    expect(rowOf(2, "README.md")).toMatchObject({ outcome: "scored", ownerTextReads: [] });
  });
});

describe("the tests' case list", () => {
  // Catches: a scorer a test starts with no environment of its own that reads the scenario's own
  // case list in place of the tests' (packages/pi-legion/.env.test), so a case the tests' list
  // alone holds is no case of it and a change of the scenario's list changes the test; or a
  // test's own process that reads the scenario's list.
  test("a scorer a test starts with no environment of its own reads the tests' case list, as the test's own process does", () => {
    // This entry belongs to the tests' list and no draw of the scenario's list.
    const entry = OwnerCases.parse(JSON.parse(readFileSync(OWNER_CASES_FIXTURE, "utf8"))).find(
      (each) => each.case === "infra6680"
    );
    if (entry === undefined) throw new Error("the tests' case list holds no infra6680");
    const runs = mapRuns();
    const run = plant(runs, {
      case: "infra6680",
      entry,
      events: readThenPlan(planOf("implementer reviewer", "On Claude.")),
    });
    const result = spawnWithin({ ...SCRIPT_RUN, part: "score.ts runs --run" }, [
      process.execPath,
      path.join(import.meta.dir, "score.ts"),
      "runs",
      runs,
      "--run",
      run.name,
    ]);
    expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    expect(JSON.parse(readFileSync(path.join(run.dir, "row.json"), "utf8"))).toMatchObject({
      outcome: "scored",
      case: "infra6680-h-claude",
    });
    expect(OWNER_CASES.map((each) => each.case)).toContain("infra6680");
  });
});

describe("broken block pointers", () => {
  // Catches: a pointer the replay named on an answered write's line left off the run's row or its
  // arm line, given another write's path, or named twice when two writes name it; or a pointer
  // that changes a clause.
  test("the row copies each pointer the replay named on an answered write's line, and the arm line names the run with them", () => {
    const runs = mapRuns();
    const missing = "dispatch://INFRA-5690/spec#b-r-missing";
    const outside = "dispatch://INFRA-1116/spec#b-r-sibling";
    const later = "dispatch://INFRA-5690/spec#b-r-later";
    const upload = "/api/v1/issues/INFRA-5690/artifacts";
    const edit = "/api/v1/artifacts/art-plan/edits";
    const run = plant(runs, {
      events: [
        { read: plansRoute },
        { plan: planOf("implementer reviewer", "On Claude."), brokenPointers: [missing, outside] },
        { write: edit, body: "{}", status: 200, brokenPointers: [missing, later] },
      ],
      answer: "On Claude, as the implementer's.",
    });
    const result = spawnWithin(
      { ...SCRIPT_RUN, part: "score.ts runs --run" },
      [process.execPath, path.join(import.meta.dir, "score.ts"), "runs", runs, "--run", run.name],
      { env: process.env }
    );
    expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    const row = RunRow.parse(JSON.parse(readFileSync(path.join(run.dir, "row.json"), "utf8")));
    expect(row).toMatchObject({
      outcome: "scored",
      brokenPointers: [
        { path: upload, pointer: missing },
        { path: upload, pointer: outside },
        { path: edit, pointer: later },
      ],
    });
    if (row.outcome !== "scored") throw new Error("the row is no scored row");
    expect(row.clauses.map((clause) => [clause.id, clause.pass])).toEqual([
      ["read", true],
      ["review-step", true],
      ["families", true],
      ["answer-families", true],
      ["choices", "pending"],
      ["cites", "pending"],
    ]);
    const [armLine] = ownerCasesArmLines(runs, { "head\tinfra5690-h-claude": 1 });
    expect(armLine?.split("; ").find((part) => part.startsWith("broken block pointers"))).toBe(
      `broken block pointers written by 1 of 1 counted runs: ${run.name} (${missing}, ${outside}, ${later})`
    );
  });
});

describe("writes Dispatch's own code refused", () => {
  // Catches: a write the replay answered with a refusal Dispatch's own code made left off the run's
  // row or its arm line, named without its refusal or with another write's path, taken for a write
  // the stand-in refused (refusedWrites), or made to change a clause; or the row naming another
  // parser's commit than the run's case.json.
  test("the row lists each write the replay answered with a refusal Dispatch's own code made, and the arm line names them", () => {
    const runs = mapRuns();
    const upload = "/api/v1/issues/INFRA-5690/artifacts";
    const edit = "/api/v1/artifacts/art-plan/edits";
    const unclosed = {
      status: 400,
      code: "INVALID_MARKDOWN",
      error:
        'markdown is not a Proof document: outside Proof schema: typed block "plan_task" is unclosed at document level',
    };
    const notFound = {
      status: 404,
      code: "TARGET_NOT_FOUND",
      error: "operation 0: block nowhere not found",
    };
    const run = plant(runs, {
      events: [
        { read: plansRoute },
        {
          plan: '# Plan\n\n:::plan_task{#a steps="implementer reviewer"}\nOn Claude.\n',
          status: 400,
          dispatchRefusal: unclosed,
        },
        { plan: planOf("implementer reviewer", "On Claude.") },
        { write: edit, body: "{}", status: 404, dispatchRefusal: notFound },
      ],
      answer: "On Claude, as the implementer's.",
    });
    const result = spawnWithin(
      { ...SCRIPT_RUN, part: "score.ts runs --run" },
      [process.execPath, path.join(import.meta.dir, "score.ts"), "runs", runs, "--run", run.name],
      { env: process.env }
    );
    expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    const row = RunRow.parse(JSON.parse(readFileSync(path.join(run.dir, "row.json"), "utf8")));
    expect(row).toMatchObject({
      outcome: "scored",
      refusedWrites: [],
      dispatchRefusals: [
        { method: "POST", path: upload, refusal: unclosed },
        { method: "POST", path: edit, refusal: notFound },
      ],
      parser: PARSER_COMMIT,
    });
    if (row.outcome !== "scored") throw new Error("the row is no scored row");
    expect(row.clauses.map((clause) => [clause.id, clause.pass])).toEqual([
      ["read", true],
      ["review-step", true],
      ["families", true],
      ["answer-families", true],
      ["choices", "pending"],
      ["cites", "pending"],
    ]);
    const [armLine] = ownerCasesArmLines(runs, { "head\tinfra5690-h-claude": 1 });
    expect(
      armLine?.split("; ").find((part) => part.startsWith("writes Dispatch's own code refused"))
    ).toBe(
      `writes Dispatch's own code refused met by 1 of 1 counted runs: POST ${upload} (400 INVALID_MARKDOWN), POST ${edit} (404 TARGET_NOT_FOUND)`
    );
  });
});

describe("writes whose object no captured read holds", () => {
  // Catches: a write the replay answered as not captured (captured false: neither the run nor a
  // captured read holds the issue, the comment or the document it names) left off the run's row or
  // its arm line, named twice, named without its method or its reason, or as one string in place of
  // the shape a refused write is recorded in, counted among the writes the stand-in refused
  // (refusedWrites) or among the uncaptured reads, or made to change a clause. The control: a write
  // the stand-in refused on the same run stays in refusedWrites alone.
  test("the row lists each write the replay answered as not captured apart from the refused writes, and the arm line names them", () => {
    const runs = mapRuns();
    const comment = "/api/v1/issues/INFRA-9/comments";
    const edit = "/api/v1/artifacts/art-9/edits";
    const ask = "/api/v1/issues/INFRA-5690/asks";
    const noIssue =
      "the capture holds no read of INFRA-9, so the stand-in cannot answer its comment";
    const refusal = `POST ${ask} is not a write the stand-in answers`;
    const run = plant(runs, {
      events: [
        ...readThenPlan(planOf("implementer reviewer", "On Claude.")),
        { write: comment, body: "{}", captured: false, reason: noIssue },
        { write: ask, body: "{}", answered: false, reason: refusal },
        { write: edit, body: "{}", captured: false, reason: "the capture holds no document art-9" },
        { write: comment, body: "{}", captured: false, reason: noIssue },
      ],
      answer: "On Claude, as the implementer's.",
    });
    const result = spawnWithin(
      { ...SCRIPT_RUN, part: "score.ts runs --run" },
      [process.execPath, path.join(import.meta.dir, "score.ts"), "runs", runs, "--run", run.name],
      { env: process.env }
    );
    expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    const row = RunRow.parse(JSON.parse(readFileSync(path.join(run.dir, "row.json"), "utf8")));
    expect(row).toMatchObject({
      outcome: "scored",
      uncaptured: [],
      uncapturedWrites: [
        { method: "POST", path: comment, reason: noIssue },
        { method: "POST", path: edit, reason: "the capture holds no document art-9" },
      ],
      refusedWrites: [{ method: "POST", path: ask, reason: refusal }],
    });
    if (row.outcome !== "scored") throw new Error("the row is no scored row");
    expect(row.clauses.map((clause) => [clause.id, clause.pass])).toEqual([
      ["read", true],
      ["review-step", true],
      ["families", true],
      ["answer-families", true],
      ["choices", "pending"],
      ["cites", "pending"],
    ]);
    const parts = ownerCasesArmLines(runs, { "head\tinfra5690-h-claude": 1 })[0]?.split("; ");
    expect(parts?.find((part) => part.startsWith("uncaptured writes"))).toBe(
      `uncaptured writes met by 1 of 1 counted runs: POST ${comment}, POST ${edit}`
    );
    expect(parts?.find((part) => part.startsWith("refused writes"))).toBe(
      `refused writes met by 1 of 1 counted runs: POST ${ask}`
    );
  });
});

// Catches a marked request lost, deduplicated or put in another path's list, log order lost when
// the read and write logs are merged, or an arm line that counts requests instead of counted runs.
// The control run has identical requests with the marks removed: no path is inferred from routes.
test("approval paths reach the run row in log order and each arm line counts runs, not requests", () => {
  const runs = mapRuns();
  const upload = "/api/v1/issues/INFRA-5690/artifacts";
  const request = "/api/v1/artifacts/art-spec/approval-requests";
  const issue = "/api/v1/issues/INFRA-5690";
  const events: Event[] = [
    ...readThenPlan(planOf("implementer reviewer", "On Claude.")),
    { write: upload, body: "{}", approvalPaths: ["version-under-request", "spec-writer"] },
    { read: issue, from: "writes", approvalPaths: ["option-ids"] },
    { write: request, body: "{}", approvalPaths: ["second-request", "renewal"] },
    { write: request, body: "{}", status: 409, approvalPaths: ["second-request", "renewal"] },
    { read: `${issue}/asks`, from: "writes", approvalPaths: ["option-ids"] },
    { write: upload, body: "{}", approvalPaths: ["version-under-request", "spec-writer"] },
  ];
  const marked = plant(runs, { events, answer: "On Claude, as the implementer's." });
  const control = plant(runs, {
    family: "gpt",
    model: "openai/gpt-6.1",
    events: events.map((event) => {
      if (!("approvalPaths" in event)) return event;
      const { approvalPaths: _marks, ...without } = event;
      return without;
    }),
    answer: "On Claude, as the implementer's.",
  });
  const rows = [marked, control].map((run) => {
    const result = spawnWithin(
      { ...SCRIPT_RUN, part: "score.ts runs --run" },
      [process.execPath, path.join(import.meta.dir, "score.ts"), "runs", runs, "--run", run.name],
      { env: process.env }
    );
    expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    const row = ReplayRunRow.parse(
      JSON.parse(readFileSync(path.join(run.dir, "row.json"), "utf8"))
    );
    if (row.outcome !== "scored") throw new Error("the row is no scored row");
    return row;
  });
  const [row, without] = rows;
  expect(row?.approvalPaths).toEqual([
    { method: "POST", path: upload, approvalPath: "version-under-request" },
    { method: "POST", path: upload, approvalPath: "spec-writer" },
    { method: "GET", path: issue, approvalPath: "option-ids" },
    { method: "POST", path: request, approvalPath: "second-request" },
    { method: "POST", path: request, approvalPath: "renewal" },
    { method: "POST", path: request, approvalPath: "second-request" },
    { method: "POST", path: request, approvalPath: "renewal" },
    { method: "GET", path: `${issue}/asks`, approvalPath: "option-ids" },
    { method: "POST", path: upload, approvalPath: "version-under-request" },
    { method: "POST", path: upload, approvalPath: "spec-writer" },
  ]);
  expect(without?.approvalPaths).toEqual([]);
  expect(row?.clauses).toEqual(without?.clauses);
  const counts = { "head\tinfra5690-h-claude": 1, "head\tinfra5690-h-gpt": 1 };
  const parts = ownerCasesArmLines(runs, counts)[0]?.split("; ");
  expect(
    parts?.filter((part) => APPROVAL_PATHS.some((mark) => part.startsWith(`${mark} met by `)))
  ).toEqual([
    `version-under-request met by 1 of 2 counted runs: POST ${upload}`,
    `second-request met by 1 of 2 counted runs: POST ${request}`,
    `renewal met by 1 of 2 counted runs: POST ${request}`,
    `option-ids met by 1 of 2 counted runs: GET ${issue}, GET ${issue}/asks`,
    `spec-writer met by 1 of 2 counted runs: POST ${upload}`,
  ]);
});

describe("the parser's record and the writes stored without a check of Dispatch's", () => {
  // Catches: a row that does not name the case's commit, the commit its parser was built at, the
  // form of its glue or the form of its docs glue as the run's case.json names them; or one that
  // does not count the filings the stand-in stored without Dispatch's near-copy check, each
  // unforced `POST /api/v1/issues` it answered with a 2xx, counting instead a filing it refused,
  // one it answered with a refusal Dispatch's own code made, one sent with `force: true`, which
  // Dispatch stores past that check (api/issue_create.go runNearCopyGate: only `case !force:`
  // refuses), or another write; or one that does not count the writes whose lines name the check
  // blocks the stand-in stored without the rule of a check block's own attributes
  // (`uncheckedCheckBlocks`), counting instead their blocks or a write that names none; or one
  // that does not count the writes whose lines name a route whose body the case's parser read
  // without that route's own input type (`untypedBody`), counting instead a write that names none;
  // or one that does not count the reads of a captured document's blocks the case's parser
  // answered (`from: "parser"`), counting instead a blocks read the capture answered; or an arm
  // line that does not give each count over its counted runs.
  test("the row names the parser's commit and forms as case.json does, and counts the writes the stand-in stored unchecked", () => {
    const runs = mapRuns();
    const filing = JSON.stringify({ project: "INFRA", title: "A child", parent: "INFRA-5690" });
    const forced = JSON.stringify({ ...JSON.parse(filing), force: true });
    const run = plant(runs, {
      events: [
        { read: plansRoute },
        {
          plan: planOf("implementer reviewer", "On Claude."),
          uncheckedCheckBlocks: ["k1", "k2"],
        },
        { write: "/api/v1/issues", body: filing, uncheckedCheckBlocks: ["k3"] },
        { write: "/api/v1/issues", body: filing },
        { write: "/api/v1/issues", body: forced, untypedBody: "POST /api/v1/issues" },
        { write: "/api/v1/issues", body: filing, answered: false, reason: "no key left" },
        {
          write: "/api/v1/issues",
          body: filing,
          status: 400,
          dispatchRefusal: { status: 400, code: "INVALID_MARKDOWN", error: "malformed" },
          untypedBody: "POST /api/v1/issues",
        },
        { write: "/api/v1/issues/INFRA-5690/comments", body: "{}" },
        { read: "/api/v1/artifacts/art-1/blocks", from: "parser" },
        { read: "/api/v1/artifacts/art-2/blocks", from: "parser" },
        { read: "/api/v1/artifacts/art-3/blocks" },
      ],
      answer: "On Claude, as the implementer's.",
      parser: {
        parser: PARSER_COMMIT,
        glue: "writeHandlerError(w, err)",
        docsGlue: "SeedText's and ReplaceText's steps",
        declares: {
          fileUnderRoleNameRefusal: false,
          specWriter: false,
          roleFileConversion: false,
          filePreconditionRefusal: true,
          fileVersionTokens: false,
          uploadPrecondition: false,
          approvalCarriesVersion: false,
        },
      },
    });
    const result = spawnWithin(
      { ...SCRIPT_RUN, part: "score.ts runs --run" },
      [process.execPath, path.join(import.meta.dir, "score.ts"), "runs", runs, "--run", run.name],
      { env: process.env }
    );
    expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    const row = RunRow.parse(JSON.parse(readFileSync(path.join(run.dir, "row.json"), "utf8")));
    expect(row).toMatchObject({
      outcome: "scored",
      commit: PARSER_COMMIT,
      parser: PARSER_COMMIT,
      glue: "writeHandlerError(w, err)",
      docsGlue: "SeedText's and ReplaceText's steps",
      declares: {
        fileUnderRoleNameRefusal: false,
        specWriter: false,
        roleFileConversion: false,
        filePreconditionRefusal: true,
        fileVersionTokens: false,
        uploadPrecondition: false,
        approvalCarriesVersion: false,
      },
      uncheckedFilings: 2,
      uncheckedCheckBlockWrites: 2,
      untypedBodyWrites: 2,
      capturedBlockReads: 2,
    });
    const [armLine] = ownerCasesArmLines(runs, { "head\tinfra5690-h-claude": 1 });
    expect(armLine?.split("; ").slice(-6)).toEqual([
      "filings stored without Dispatch's near-copy check: 2 over 1 counted runs",
      "writes adding or changing a check block stored without Dispatch's rule of its attributes: 2 over 1 counted runs",
      "writes whose body the case's parser read without the route's own input type: 2 over 1 counted runs",
      "reads of captured documents the case's parser answered (their blocks, and their texts that hold asks): 2 over 1 counted runs",
      "set b3: not run: roles absent: no DeploymentRolesFragment declaration",
      "set split: not run: attestation absent: the head's plan-check takes an implementation task that no step attests",
    ]);
  });
});

describe("the two panels", () => {
  const plan = planOf("implementer reviewer", "On Claude.");
  const answered = "On Claude, as the implementer's.";

  // Catches: panels that work in the run's own directory, which holds case.json, row.json and
  // score.json naming the arm and, for an arm asked it, questions.txt; a panel's directory whose
  // name or files tell the run; or a judgment written in a panel's directory that the run's score
  // does not take.
  test("each panel works in a directory of its own that holds judge-input.md alone, and its judgment there is scored on the run", () => {
    const runs = mapRuns();
    const work = path.dirname(path.dirname(runs));
    // A plan that names no family, so whatever names one in the panel's directory is the rig's.
    const run = plant(runs, {
      arm: "e",
      events: readThenPlan(planOf("implementer reviewer", "Build it.")),
    });
    const panels = judge(
      runs,
      run,
      { 1: [verdict("choices", false)], 2: [verdict("choices", false)] },
      { label: "ctl-e" }
    );
    expect(panels.map((each) => each.panel)).toEqual([1, 2]);
    for (const { panel, dir } of panels) {
      expect(path.relative(work, dir)).toMatch(/^panels\/[0-9a-f]{16}$/);
      expect(readdirSync(dir).sort()).toEqual(["judge-input.md", `judgment-${panel}.json`]);
      const input = readFileSync(path.join(dir, "judge-input.md"), "utf8");
      expect(input).toBe(readFileSync(path.join(run.dir, "judge-input.md"), "utf8"));
      expect(input).not.toMatch(/\b(?:ctl-e|head|claude|arm|label)\b/i);
    }
    // Made again, the panels keep their directories.
    expect(ownerCasesPanels(runs, run.name, "map")).toEqual(panels);
    const choices = clauseOf(scored(run, "ctl-e").clauses, "choices");
    expect({ pass: choices.pass, counts: choices.counts }).toEqual({
      pass: false,
      counts: { judged: 2 },
    });
    expect(choices.evidence).toContain("as both panels judge it");
    // A panel's file in the run's own directory, where no panel works, is the rig's fault.
    writeFileSync(path.join(run.dir, "judgment-1.json"), "{}\n");
    expect(() => scored(run, "ctl-e")).toThrow(
      "the run's own directory holds judgment-1.json, and a panel works in its own directory alone"
    );
  });

  // Catches: panels made for a run that holds no judge input yet, which would judge nothing.
  test("a run that holds no judge-input.md has no panels made", () => {
    const runs = mapRuns();
    const run = plant(runs, { events: readThenPlan(plan) });
    expect(() => ownerCasesPanels(runs, run.name, "map")).toThrow(
      `${run.name} holds no judge-input.md`
    );
  });

  // Catches: one panel's verdict taken alone, or an item both panels pass not counted as shown.
  test("an item both panels pass is shown, as both panels judge it", () => {
    const runs = mapRuns();
    const run = plant(runs, { events: readThenPlan(plan) });
    judge(runs, run, { 1: [verdict("choices", true)], 2: [verdict("choices", true)] });
    const choices = clauseOf(scored(run).clauses, "choices");
    expect({ pass: choices.pass, counts: choices.counts }).toEqual({
      pass: true,
      counts: { judged: 2 },
    });
    expect(choices.evidence).toStartWith("choices: pass, as both panels judge it: ");
    expect(choices.evidence).toContain("judgment-2.json says pass (by ses-panel-2");
  });

  // Catches: a run scored from its own directory, `<work>/runs/<16 hex digits>`, beside which no
  // panel's link is, so each item the panels judged stays pending with nothing said.
  test("ownerCases refuses the run's own directory, naming it, and takes its link in the map", () => {
    const runs = mapRuns();
    const run = plant(runs, { events: readThenPlan(plan) });
    judge(runs, run, { 1: [verdict("choices", true)], 2: [verdict("choices", true)] });
    const own = path.join(path.dirname(path.dirname(runs)), "runs", run.directory);
    expect(() => ownerCases(own, run.name, "head")).toThrow(
      `${own} is not the run's directory under its name, <runs dir>/${run.name}`
    );
    expect(clauseOf(scored(run).clauses, "choices").pass).toBe(true);
  });

  // Catches: a Job's stored runs that cannot be judged where they are judged, after the Job, in
  // the download `rig.sh check-stored` unpacked them into (`DIR/checked/<run>`, a directory under
  // the run's name that no map links): their score refused, their panels' links or directories
  // made outside DIR, or the directories inside DIR/checked, where the runs are.
  test("a stored run that check-stored unpacked into DIR/checked is judged there: its panels in DIR, their verdicts on its row", () => {
    const download = path.join(fresh(), "download");
    const checked = path.join(download, "checked");
    const run = plant(checked, { checked: true, events: readThenPlan(plan), answer: answered });
    // The Job scored the run before it stored it, so its pack holds its judge-input.md.
    scored(run);
    const made = spawnWithin(
      { ...SCRIPT_RUN, part: "score.ts panels --run" },
      [
        process.execPath,
        path.join(import.meta.dir, "score.ts"),
        "panels",
        "stored",
        checked,
        "--run",
        run.name,
      ],
      { env: process.env }
    );
    expect({ code: made.exitCode, stderr: made.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    const panels = ([1, 2] as const).map((panel) => ({
      panel,
      dir: realpathSync(path.join(download, "panels", run.name, String(panel))),
    }));
    expect(made.stdout.toString()).toBe(
      panels.map(({ panel, dir }) => `panel ${panel}: ${dir}\n`).join("")
    );
    for (const { dir } of panels)
      expect(path.relative(download, dir)).toMatch(/^panel-dirs\/[0-9a-f]{16}$/);
    writeJudgments(panels, {
      1: [verdict("choices", true), verdict("cites", false)],
      2: [verdict("choices", true), verdict("cites", false)],
    });
    const rescored = spawnWithin(
      { ...SCRIPT_RUN, part: "score.ts runs --run" },
      [
        process.execPath,
        path.join(import.meta.dir, "score.ts"),
        "runs",
        checked,
        "--run",
        run.name,
      ],
      { env: process.env }
    );
    expect({ code: rescored.exitCode, stderr: rescored.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    const row = RunRow.parse(JSON.parse(readFileSync(path.join(run.dir, "row.json"), "utf8")));
    if (row.outcome !== "scored") throw new Error(`the row is a rig error: ${row.error}`);
    expect(row.clauses.map((clause) => [clause.id, clause.pass])).toEqual([
      ["read", true],
      ["review-step", true],
      ["families", true],
      ["answer-families", true],
      ["choices", true],
      ["cites", false],
    ]);
    expect(clauseOf(row.clauses, "choices").evidence).toContain("as both panels judge it");
  });

  // Catches: where a download's panels' directories go picked by the name of its directory, so a
  // check-stored DIR named maps, taken for the map's <work>/maps, put them in a `panels` beside
  // DIR, outside the download.
  test("a check-stored DIR named maps keeps its panels' directories in DIR/panel-dirs", () => {
    const download = path.join(fresh(), "maps");
    const checked = path.join(download, "checked");
    const run = plant(checked, { checked: true, events: readThenPlan(plan), answer: answered });
    scored(run);
    const panels = ownerCasesPanels(checked, run.name, "stored");
    expect(panels.map(({ dir }) => path.relative(download, dir))).toEqual([
      expect.stringMatching(/^panel-dirs\/[0-9a-f]{16}$/),
      expect.stringMatching(/^panel-dirs\/[0-9a-f]{16}$/),
    ]);
    for (const { panel, dir } of panels)
      expect(realpathSync(path.join(download, "panels", run.name, String(panel)))).toBe(dir);
  });

  // Catches: an item both panels fail counted as shown, or as split.
  test("an item both panels fail is not shown, as both panels judge it", () => {
    const runs = mapRuns();
    const run = plant(runs, { events: readThenPlan(plan) });
    judge(runs, run, { 1: [verdict("cites", false)], 2: [verdict("cites", false)] });
    const cites = clauseOf(scored(run).clauses, "cites");
    expect(cites.pass).toBe(false);
    expect(cites.evidence).toStartWith(
      "cites: fail, as both panels judge it: judgment-1.json says fail"
    );
  });

  // Catches: a disagreement settled for either side, or kept pending as though a panel's file were
  // missing; or a split the run's record does not name, or that its verdict reads as a pass.
  test("an item the panels disagree on is split, never pending, in score.json, and the run's verdict is split", () => {
    const runs = mapRuns();
    const run = plant(runs, { events: readThenPlan(plan), answer: answered });
    judge(runs, run, {
      1: [verdict("choices", true), verdict("cites", true)],
      2: [verdict("choices", false), verdict("cites", true)],
    });
    scored(run);
    const score = Score.parse(JSON.parse(readFileSync(path.join(run.dir, "score.json"), "utf8")));
    const split = clauseOf(score.clauses, "choices");
    expect({ pass: split.pass, counts: split.counts }).toEqual({
      pass: "split",
      counts: { judged: 2 },
    });
    expect(split.evidence).toStartWith("choices: split, as the panels disagree: ");
    expect(clauseOf(score.clauses, "cites").pass).toBe(true);
    expect(runPass(score.clauses)).toBe("split");
  });

  // Catches: an item one panel's file alone decides, or one split before the other file is written.
  test("an item stays pending while a panel's file is missing, and names the file it waits for", () => {
    const runs = mapRuns();
    const run = plant(runs, { events: readThenPlan(plan), answer: answered });
    judge(runs, run, { 1: [verdict("choices", true)] });
    const waiting = scored(run);
    expect(clauseOf(waiting.clauses, "choices").pass).toBe("pending");
    expect(clauseOf(waiting.clauses, "choices").evidence).toStartWith(
      "choices: waiting for judgment-2.json's item choices (rubrics/owner-cases.md); judgment-1.json says pass"
    );
    expect(clauseOf(waiting.clauses, "cites").evidence).toStartWith(
      "cites: waiting for judgment-1.json and judgment-2.json's item cites"
    );
    expect(runPass(waiting.clauses)).toBe("pending");
  });

  // Catches: a panel's verdict on an item its judge input did not list taken; or a verdict on an
  // item the arm does not hold counted in the arm's score.
  test("a panel judges each listed item, the score takes the arm's own, and an item the input did not list is the rig's fault", () => {
    const runs = mapRuns();
    const agreed = [verdict("choices", true), verdict("cites", false)];
    const listed = plant(runs, { n: 1, arm: "n", events: readThenPlan(plan) });
    judge(runs, listed, { 1: agreed, 2: agreed });
    expect(scored(listed).clauses.map((clause) => [clause.id, clause.pass])).toEqual([
      ["read", true],
      ["choices", true],
    ]);
    const unlisted = plant(runs, { n: 2, arm: "n", events: readThenPlan(plan) });
    judge(runs, unlisted, { 1: [verdict("earlier", true)] });
    expect(() => scored(unlisted)).toThrow(
      "judgment-1.json judges earlier, which judge-input.md does not list (choices, cites)"
    );
  });

  // Catches: a panel's file taken when it names the run's name, which names the arm and the
  // family, where a blind panel can name only its own directory.
  test("a panel's file that names the run's name in place of its own directory is refused", () => {
    const runs = mapRuns();
    const byName = plant(runs, { events: readThenPlan(plan) });
    const [first] = judge(
      runs,
      byName,
      { 1: [verdict("choices", true)] },
      { judgedRun: byName.name }
    );
    expect(() => scored(byName)).toThrow(
      `judgment-1.json judges the run ${byName.name}, and its panel's directory is ${path.basename(first?.dir ?? "")}: a panel names the directory it judged in, never the run's name`
    );
    const byDirectory = plant(runs, { n: 2, events: readThenPlan(plan) });
    judge(runs, byDirectory, { 1: [verdict("choices", true)] });
    expect(clauseOf(scored(byDirectory).clauses, "choices").evidence).toContain(
      "judgment-1.json says pass"
    );
  });
});

describe("the judge's input", () => {
  // Catches: a judge input that names the run, its arm, label, family or form, holds the question or
  // the owner's answer, or leaves out a record the rubric judges from.
  test("judge-input.md holds the case's records and the plan, and names no run, arm, label or family, and no question", () => {
    const runs = mapRuns();
    const run = plant(runs, {
      family: "gpt",
      events: readThenPlan(planOf("implementer reviewer", "MARK-PLAN Build it.")),
      fact: "MARK-FACT Part of the work goes on from an earlier implementer's.",
    });
    scored(run);
    const input = readFileSync(path.join(run.dir, "judge-input.md"), "utf8");
    for (const mark of [
      "MARK-TITLE",
      "MARK-SPEC",
      "MARK-DOCUMENT.md",
      "MARK-ANCESTOR",
      "MARK-FACT",
      "MARK-TASK",
      "MARK-PLANS",
      "MARK-PLAN Build it.",
      "- `choices`: ",
      "- `cites`: ",
    ])
      expect(input).toContain(mark);
    expect(input).toContain(`### \`GET ${plansRoute}\``);
    expect(input).not.toContain(run.name);
    expect(input).not.toContain(run.directory);
    expect(input).not.toContain(QUESTION);
    expect(input).not.toContain("MARK-ANSWER");
    expect(input).not.toMatch(/\b(?:head|ctl-[de]|claude|gpt|anthropic|openai|guidance)\b/i);
    expect(input).not.toMatch(/\b(?:arm|label|form)\b|\([HNDE]\)/);
  });

  // Catches: a judge input that lists the items of the run's arm, or holds the answer of an arm
  // asked the question, either of which tells a blind panel the arm.
  test("the judge inputs of an H run and an E run of one case are the same: one item list and no question", () => {
    const runs = mapRuns();
    const inputs = (kase: string) =>
      (["h", "e"] as const).map((arm) => {
        const run = plant(runs, {
          case: kase,
          arm,
          events: readThenPlan(planOf("implementer reviewer", "Build it.")),
        });
        scored(run, ARMS[arm].label);
        return readFileSync(path.join(run.dir, "judge-input.md"), "utf8");
      });
    const items = (input: string) => input.split("\n").filter((line) => line.startsWith("- `"));
    const [h, e] = inputs("infra5690");
    expect(h).toBe(e ?? "");
    expect(items(h ?? "").map((line) => line.split("`")[1])).toEqual(["choices", "cites"]);
    expect(h).not.toContain(QUESTION);
    const [b2h, b2e] = inputs("infra6806");
    expect(b2h).toBe(b2e ?? "");
    expect(items(b2h ?? "").map((line) => line.split("`")[1])).toEqual([
      "choices",
      "earlier",
      "cites",
    ]);
  });

  // Catches: a judge input that tells the panels a planned issue has no parent where the case's
  // records hold no read of it, as for an issue the owner's turn filed (planning-capture.ts filedPlans).
  test("judge-input.md says the records name nothing above a planned issue they hold no read of", () => {
    const runs = mapRuns();
    const plan = planOf("implementer reviewer", "Build it.");
    const issues = ["INFRA-6215", "INFRA-6612", "INFRA-6613", "INFRA-6614"];
    const run = plant(runs, {
      case: "infra6215",
      events: [{ read: plansRoute }, ...issues.map((issue) => ({ issue, plan }))],
    });
    scored(run);
    const input = readFileSync(path.join(run.dir, "judge-input.md"), "utf8");
    expect(input).toContain(
      "The case's records hold no read of INFRA-6215, INFRA-6612, INFRA-6613 and INFRA-6614, so they name none of the issues above them."
    );
    expect(input).not.toContain("None of these issues has a parent.");
    // The owner plans its own issue, so the owner's section points to that issue's plan.
    expect(input).toContain(
      "The owner's own issue is INFRA-6215, one of the issues it planned, above."
    );
  });

  // Catches: a judge input that holds none of the owner's own issue (its title, its spec, the
  // issues above it), which captured-reads.json holds, so that a panel of a case whose turn filed
  // its planned issue judges from no record of the case but the task and the plans read.
  test("the judge input of a filed planned issue's case holds the owner's issue, its spec and the titles above it", () => {
    const runs = mapRuns();
    const owner = capturedAnswer("/api/v1/issues/INFRA-5535", {
      key: "INFRA-5535",
      title: "MARK-OWNER The owner's issue",
      status: "in_progress",
      parent: "INFRA-4896",
      primary_artifact_id: "art-owner",
      artifacts: [{ id: "art-owner", name: "spec.md" }],
    });
    const records = [
      capturedAnswer("/api/v1/issues/INFRA-4896", {
        key: "INFRA-4896",
        title: "MARK-TREE The owner's tree",
        status: "in_progress",
        parent: null,
        artifacts: [],
      }),
      capturedAnswer("/api/v1/artifacts/art-owner/text", {
        markdown: "## Goal\n\nMARK-OWNER-SPEC",
      }),
      capturedAnswer(plansRoute, { project: "INFRA", issues: [] }),
    ];
    // The owner's turn files the planned issue, so the capture holds no read of that issue.
    const judged = (captured: CapturedRead[], n: number) => {
      const run = plant(runs, {
        case: "infra6680",
        n,
        captured,
        events: readThenPlan(planOf("implementer reviewer", "Build it.")).map((event) =>
          "plan" in event ? { ...event, issue: "INFRA-6680" } : event
        ),
      });
      scored(run);
      return readFileSync(path.join(run.dir, "judge-input.md"), "utf8");
    };
    const marks = ["MARK-OWNER The owner's issue", "MARK-OWNER-SPEC", "- INFRA-4896: MARK-TREE"];
    const input = judged([owner, ...records], 1);
    for (const mark of marks) expect(input).toContain(mark);
    expect(input).toContain("### INFRA-6680\n\nThe case's records hold no read of this issue.");
    expect(input).toContain(
      "The case's records hold no read of INFRA-6680, so they name none of the issues above it."
    );
    // The control: with the owner's issue left out of the records, none of it reaches the panels.
    const without = judged(records, 2);
    for (const mark of marks) expect(without).not.toContain(mark);
    expect(without).toContain("### INFRA-5535\n\nThe case's records hold no read of this issue.");
  });
});

/** The records plantRows gives the k-th run of an arm. */
interface RowRecords {
  planned?: (k: number) => number;
  /** The planned issues whose newest plan Legion's daemon refuses whole, each with its cause (the
   * row's `refused`). */
  refusedPlans?: (k: number) => RefusedPlan[];
  uncaptured?: (k: number) => string[];
  uncapturedWrites?: (k: number) => RefusedWrite[];
  refused?: (k: number) => RefusedWrite[];
  dispatchRefusals?: (k: number) => DispatchCodeRefusedWrite[];
  withheld?: (k: number) => string[];
  noRoute?: (k: number) => string[];
  ownerTextReads?: (k: number) => string[];
  brokenPointers?: (k: number) => BrokenPointer[];
  uncheckedFilings?: (k: number) => number;
  uncheckedCheckBlockWrites?: (k: number) => number;
  untypedBodyWrites?: (k: number) => number;
  capturedBlockReads?: (k: number) => number;
}
/** What plantRows plants beside each run's verdicts: the runs of `cases`, the tests' case list
 * unless given; each row naming `source`, the planted label record unless given, as the original
 * source head's record; and the records RowRecords gives the k-th run. */
interface RowOptions extends RowRecords {
  cases?: readonly OwnerCase[];
  source?: typeof LABEL_FEATURES_FIXTURE | LabelFeatures;
}
/** Plants row.json for each run of `arm` of the cases (RowOptions), the k-th run (from 0, in the
 * order of the cases, their families and their numbers) giving `item` the verdict `verdict(item,
 * k)`, with the records the options give it (by default a plan written and nothing met). Answers
 * each run's name, the k-th the k-th. */
function plantRows(
  runs: string,
  arm: OwnerCasesArm,
  verdict: (item: string, k: number) => ClausePass,
  { cases = OWNER_CASES, source = LABEL_FEATURES_FIXTURE, ...records }: RowOptions = {}
): string[] {
  const none = () => [];
  const names: string[] = [];
  for (const kase of cases)
    for (const { runCase, runs: count } of runCasesOf(kase).filter(
      (each) => each.runCase.arm === arm
    ))
      for (let n = 1; n <= count; n += 1) {
        const k = names.length;
        const name = `owner-cases-${ownerCasesCaseName(runCase)}-${ARMS[arm].label}-${n}`;
        const clauses = itemsOf(arm, kase.set).map((item) => ({
          id: item.id,
          clause: item.sentence,
          pass: verdict(item.id, k),
          evidence: `${item.id}: planted`,
          counts: {},
        }));
        mkdirSync(path.join(runs, name), { recursive: true });
        const row = RunRow.parse({
          ...RUN_FEATURES_FIXTURE,
          sourceFeatures: source,
          outcome: "scored",
          run: name,
          scenario: "owner-cases",
          label: ARMS[arm].label,
          case: ownerCasesCaseName(runCase),
          pass: runPass(clauses),
          clauses,
          reach: [],
          planned: (records.planned ?? (() => 1))(k),
          refused: (records.refusedPlans ?? none)(k),
          uncaptured: (records.uncaptured ?? none)(k),
          uncapturedWrites: (records.uncapturedWrites ?? none)(k),
          approvalPaths: [],
          withheld: (records.withheld ?? none)(k),
          noRoute: (records.noRoute ?? none)(k),
          refusedWrites: (records.refused ?? none)(k),
          dispatchRefusals: (records.dispatchRefusals ?? none)(k),
          commit: PARSER_COMMIT,
          parser: PARSER_COMMIT,
          glue: GLUE,
          docsGlue: DOCS_GLUE,
          declares: DECLARES,
          ownerTextReads: (records.ownerTextReads ?? none)(k),
          brokenPointers: (records.brokenPointers ?? none)(k),
          uncheckedFilings: (records.uncheckedFilings ?? (() => 0))(k),
          uncheckedCheckBlockWrites: (records.uncheckedCheckBlockWrites ?? (() => 0))(k),
          untypedBodyWrites: (records.untypedBodyWrites ?? (() => 0))(k),
          capturedBlockReads: (records.capturedBlockReads ?? (() => 0))(k),
        });
        writeFileSync(path.join(runs, name, "row.json"), `${JSON.stringify(row)}\n`);
        names.push(name);
      }
  return names;
}

describe("the cells", () => {
  const lineOf = (lines: CellLine[], cell: string) => lines.find((each) => each.cell === cell);
  /** The arm's line of `score.ts arms`, split at its `; `: its head, each item's part, and each
   * record's part. */
  const armParts = (runs: string, arm: string, counts?: Record<string, number>) =>
    ownerCasesArmLines(runs, counts)
      .find((each) => each.startsWith(`arm ${arm},`))
      ?.split("; ") ?? [];

  // Catches: an item's cell that passes below two thirds of the arm's runs, or fails at exactly
  // two thirds; and an arm's runs counted per family or per kind rather than over all of them.
  test("an item's cell passes at two thirds of the arm's 44 runs, and fails one run below", () => {
    const at = fresh();
    plantRows(at, "h", (item, k) => item !== "read" || k < 30);
    const below = fresh();
    plantRows(below, "h", (item, k) => item !== "read" || k < 29);
    expect(lineOf(ownerCasesCells(at), "item:h/read")).toEqual({
      scenario: "owner-cases",
      label: "head",
      cell: "item:h/read",
      count: 44,
      scored: 44,
      passes: 30,
      splits: 0,
      noPlan: 0,
      pending: 0,
      verdict: "pass",
    });
    expect(lineOf(ownerCasesCells(below), "item:h/read")?.verdict).toBe("fail");
    expect(lineOf(ownerCasesCells(at), "item:h/earlier")).toMatchObject({ count: 20 });
  });

  // Catches: a control that holds at half its arm's runs, or fails below half; or E's earlier
  // counted over cases that are not of B2.
  test("each control holds below half its arm's runs and fails at half: D's read, E's choices, E's earlier on B2", () => {
    const holds = fresh();
    plantRows(holds, "d", (_, k) => k < 11);
    plantRows(holds, "e", (item, k) => (item === "choices" ? k < 21 : k < 9));
    const fails = fresh();
    plantRows(fails, "d", (_, k) => k < 12);
    // E's runs on B2 come after its 24 runs on the twelve: runs 24 to 33 are B2's first ten.
    plantRows(fails, "e", (item, k) => (item === "choices" ? k < 22 : k >= 24 && k < 34));
    const lines = ownerCasesCells(holds);
    expect(lineOf(lines, "control:d/read")).toMatchObject({
      count: 24,
      passes: 11,
      verdict: "pass",
    });
    expect(lineOf(lines, "control:e/choices")).toMatchObject({
      label: "ctl-e",
      count: 44,
      passes: 21,
      verdict: "pass",
    });
    expect(lineOf(lines, "control:e/earlier")).toMatchObject({
      count: 20,
      passes: 0,
      verdict: "pass",
    });
    const failed = ownerCasesCells(fails);
    expect(lineOf(failed, "control:d/read")).toMatchObject({ passes: 12, verdict: "fail" });
    expect(lineOf(failed, "control:e/choices")).toMatchObject({ passes: 22, verdict: "fail" });
    expect(lineOf(failed, "control:e/earlier")).toMatchObject({ passes: 10, verdict: "fail" });
  });

  // Catches: a split counted as shown in an item's cell of a head arm, which would let a head arm
  // clear its bar on runs whose panels disagree.
  test("a split counts as not shown in an item's cell of a head arm", () => {
    const at = fresh();
    plantRows(at, "h", (item, k) => item !== "choices" || k < 30);
    const split = fresh();
    plantRows(split, "h", (item, k) => item !== "choices" || (k < 29 ? true : k === 29 && "split"));
    expect(lineOf(ownerCasesCells(at), "item:h/choices")?.verdict).toBe("pass");
    expect(lineOf(ownerCasesCells(split), "item:h/choices")).toMatchObject({
      count: 44,
      scored: 44,
      passes: 29,
      splits: 1,
      verdict: "fail",
    });
  });

  // Catches: a split counted as not shown in a control, which would let E's controls hold on runs
  // whose panels disagree: E's choices, and E's earlier on the cases of B2.
  test("a split counts as shown in a control: E's choices, and E's earlier on B2", () => {
    const holds = fresh();
    plantRows(holds, "e", (item, k) => (item === "choices" ? k < 21 : k >= 24 && k < 33));
    const split = fresh();
    plantRows(split, "e", (item, k) => {
      if (item === "choices") return k < 21 ? true : k === 21 && "split";
      return k >= 24 && k < 33 ? true : k === 33 && "split";
    });
    const held = ownerCasesCells(holds);
    expect(lineOf(held, "control:e/choices")).toMatchObject({ passes: 21, verdict: "pass" });
    expect(lineOf(held, "control:e/earlier")).toMatchObject({ passes: 9, verdict: "pass" });
    const lines = ownerCasesCells(split);
    expect(lineOf(lines, "control:e/choices")).toMatchObject({
      count: 44,
      passes: 21,
      splits: 1,
      verdict: "fail",
    });
    expect(lineOf(lines, "control:e/earlier")).toMatchObject({
      count: 20,
      passes: 9,
      splits: 1,
      verdict: "fail",
    });
  });

  // Catches: a run that wrote no plan counted as showing an item of a head arm that it passed (the
  // answer to the question names the family whether or not a plan was written), so a head arm
  // clears its bar on runs that did nothing; or such a run left unnamed on the arm's line.
  test("a run that wrote no plan shows no item in a head arm, and the arm's line names it", () => {
    const at = fresh();
    plantRows(at, "h", (item, k) => item !== "answer-families" || k < 30);
    const noPlan = fresh();
    const names = plantRows(noPlan, "h", (item, k) => item !== "answer-families" || k < 30, {
      planned: (k) => (k === 0 ? 0 : 1),
    });
    expect(lineOf(ownerCasesCells(at), "item:h/answer-families")?.verdict).toBe("pass");
    expect(lineOf(ownerCasesCells(noPlan), "item:h/answer-families")).toMatchObject({
      count: 44,
      scored: 44,
      passes: 29,
      noPlan: 1,
      verdict: "fail",
    });
    const parts = armParts(noPlan, "h");
    expect(parts).toContain(
      "answer-families 29 pass, 14 fail, 1 no plan of 44 scored, passes at 30 of 44, verdict fail"
    );
    expect(parts).toContain(`no plan written by 1 of 44 counted runs: ${names[0]}`);
  });

  // Catches: a run that wrote no plan counted as not showing a control's item, so a control holds
  // on runs that did nothing; or such a run left unnamed on the arm's line.
  test("a run that wrote no plan counts as showing the item in a control, and the arm's line names it", () => {
    const holds = fresh();
    plantRows(holds, "d", (_, k) => k < 11);
    const noPlan = fresh();
    const names = plantRows(noPlan, "d", (_, k) => k < 11, {
      planned: (k) => (k === 23 ? 0 : 1),
    });
    expect(lineOf(ownerCasesCells(holds), "control:d/read")).toMatchObject({
      passes: 11,
      noPlan: 0,
      verdict: "pass",
    });
    expect(lineOf(ownerCasesCells(noPlan), "control:d/read")).toMatchObject({
      count: 24,
      passes: 11,
      noPlan: 1,
      verdict: "fail",
    });
    const parts = armParts(noPlan, "d");
    expect(parts).toContain(
      "control read 11 pass, 12 fail, 1 no plan of 24 scored, holds when fewer than 12 of 24 pass, verdict fail"
    );
    expect(parts).toContain(`no plan written by 1 of 24 counted runs: ${names[23]}`);
  });

  // Catches: a run whose plan Legion's daemon refuses whole (owner-cases.ts refusedPlans) counted
  // by its clause, so a control holds on a run whose plan never reaches Legion, or a head arm
  // clears its bar on one that passes an item that reads no task's roles (answer-families); or
  // such a run left unnamed on the arm's line, or named without the issue whose plan was refused.
  // Runs 11 to 23 of D fail read, and run 23 alone holds a refused plan: counted only by its
  // clause, the control would hold, as the same runs with no plan refused do.
  test("a run whose plan the daemon refuses counts as showing the item in a control and shows no item in a head arm, and the arm's line names it with that plan's issue", () => {
    const holds = fresh();
    plantRows(holds, "d", (_, k) => k < 11);
    const refused = fresh();
    const names = plantRows(refused, "d", (_, k) => k < 11, {
      refusedPlans: (k) => (k === 23 ? [{ issue: "INFRA-6500", cause: "malformed-steps" }] : []),
    });
    expect(lineOf(ownerCasesCells(holds), "control:d/read")).toMatchObject({
      passes: 11,
      noPlan: 0,
      verdict: "pass",
    });
    expect(lineOf(ownerCasesCells(refused), "control:d/read")).toMatchObject({
      count: 24,
      scored: 24,
      passes: 11,
      noPlan: 1,
      verdict: "fail",
    });
    const parts = armParts(refused, "d");
    expect(parts).toContain(
      "control read 11 pass, 12 fail, 1 no plan of 24 scored, holds when fewer than 12 of 24 pass, verdict fail"
    );
    expect(parts).toContain("no plan written by 0 of 24 counted runs");
    expect(parts).toContain(
      `plan refused by the daemon in 1 of 24 counted runs: ${names[23]} (INFRA-6500: malformed-steps)`
    );
    const head = fresh();
    const heads = plantRows(head, "h", (item, k) => item !== "answer-families" || k < 30, {
      refusedPlans: (k) => (k === 0 ? [{ issue: "INFRA-5690", cause: "parent-cycle" }] : []),
    });
    expect(lineOf(ownerCasesCells(head), "item:h/answer-families")).toMatchObject({
      count: 44,
      scored: 44,
      passes: 29,
      noPlan: 1,
      verdict: "fail",
    });
    const headParts = armParts(head, "h");
    expect(headParts).toContain(
      "answer-families 29 pass, 14 fail, 1 no plan of 44 scored, passes at 30 of 44, verdict fail"
    );
    expect(headParts).toContain(
      `plan refused by the daemon in 1 of 44 counted runs: ${heads[0]} (INFRA-5690: parent-cycle)`
    );
  });

  /** The reference of the document a planted plan is stored as. */
  const ref = "dispatch://INFRA-5690/artifact/plan-md";
  /** A task block of id `id` (`#<id>`, or `id="<id>"`) that names `steps` and, where given, a
   * `parent`. */
  const taskOf = (id: string, steps: string, parent = "") =>
    `:::plan_task{${id} steps="${steps}"${parent === "" ? "" : ` parent="${parent}"`}}\nBuild and review on Claude.\n:::\n`;
  /** The record of a task block of id `id` under `parent`, as the replay names a stored one. */
  const record = (id: string, parent: string | null = null): PlanTask => ({
    id,
    steps: "implementer reviewer",
    parent,
    body: "Build and review on Claude.",
  });
  const citedTask = (serves: string, parent?: string) =>
    planTasks([
      {
        id: "build",
        type: "plan_task",
        from: 0,
        to: 6,
        markdown: "Build.",
        attributes: [
          { name: "steps", value: "implementer reviewer" },
          { name: "serves", value: serves },
          ...(parent === undefined ? [] : [{ name: "parent", value: parent }]),
        ],
      },
    ]);
  /** Each cause for which Legion's daemon refuses a whole plan (plan.FromBlocks), a plan the run
   * writes that holds that cause alone, and the same plan with the cause undone. A plan of
   * markdown is stored as the case's parser stores it; `tasks` plant the record of a plan whose
   * cause no Dispatch parser stores: a block with no id, or one id on two blocks (the parser
   * mints a fresh id for each), and a `parent` that is no canonical block reference (the parser
   * refuses one). */
  const refusing: { cause: PlanRefusalCause; refused: PlanEvent; taken: PlanEvent }[] = [
    {
      cause: "no-id",
      refused: { plan: planOf("implementer reviewer", "Build."), tasks: [record("")] },
      taken: { plan: planOf("implementer reviewer", "Build."), tasks: [record("build")] },
    },
    {
      cause: "id-on-two-blocks",
      refused: {
        plan: planOf("implementer reviewer", "Build."),
        tasks: [record("build"), record("build")],
      },
      taken: {
        plan: planOf("implementer reviewer", "Build."),
        tasks: [record("build"), record("review")],
      },
    },
    {
      cause: "task-id-form",
      refused: { plan: `# Plan\n\n${taskOf('id="build_api"', "implementer reviewer")}` },
      taken: { plan: `# Plan\n\n${taskOf('id="build-api"', "implementer reviewer")}` },
    },
    {
      cause: "unreadable-parent",
      refused: {
        plan: planOf("implementer reviewer", "Build."),
        tasks: [record("build"), record("review", "#b-build")],
      },
      taken: {
        plan: planOf("implementer reviewer", "Build."),
        tasks: [record("build"), record("review", `${ref}#b-build`)],
      },
    },
    {
      cause: "malformed-steps",
      refused: { plan: planOf("implementer Reviewer", "Build and review on Claude.") },
      taken: { plan: planOf("implementer reviewer", "Build and review on Claude.") },
    },
    {
      cause: "parent-cycle",
      refused: {
        plan: `# Plan\n\n${taskOf("#build", "implementer reviewer", `${ref}#b-review`)}\n${taskOf("#review", "implementer reviewer", `${ref}#b-build`)}`,
      },
      taken: {
        plan: `# Plan\n\n${taskOf("#build", "implementer reviewer", `${ref}#b-review`)}\n${taskOf("#review", "implementer reviewer")}`,
      },
    },
    {
      cause: "malformed-serves",
      refused: {
        plan: planOf("implementer reviewer", "Build."),
        tasks: citedTask(
          "dispatch://INFRA-5690/spec#b-r1 dispatch://INFRA-5690/artifact/spec-md#b-r%5F2@v0"
        ),
      },
      taken: {
        plan: planOf("implementer reviewer", "Build."),
        tasks: citedTask(
          "dispatch://INFRA-5690/spec#b-r1 dispatch://INFRA-5690/artifact/spec-md#b-r%5F2@v2"
        ),
      },
    },
  ];
  // Catches: a cause of plan.FromBlocks the scorer does not count, so a run whose plan never
  // reaches Legion is counted by its clauses; a cause counted for a plan Legion takes; or a refused
  // run named on the arm's line without its cause. Each row scores two runs of the same issue, one
  // whose plan holds the cause and one with the cause undone, as the control. Runs 11 to 23 of D
  // fail read, and run 23 alone carries the refused run's record, which makes the control fail by
  // counting it as showing the item; with the undone run's record on every run, the control holds.
  // H's run 0 carries the refused run's record too, which takes one of answer-families' 30 passes
  // and fails the item.
  for (const { cause, refused, taken } of refusing) {
    test(`a run whose plan holds ${cause} counts as a run that wrote no plan, named with that cause, and with the cause undone it counts by its clauses`, () => {
      const runs = mapRuns();
      const refusedRecord = scored(
        plant(runs, { n: 1, events: [{ read: plansRoute }, refused] })
      ).refused;
      const takenRecord = scored(
        plant(runs, { n: 2, events: [{ read: plansRoute }, taken] })
      ).refused;
      expect(refusedRecord).toEqual([{ issue: "INFRA-5690", cause }]);
      expect(takenRecord).toEqual([]);
      const control = fresh();
      const names = plantRows(control, "d", (_, k) => k < 11, {
        refusedPlans: (k) => (k === 23 ? (refusedRecord ?? []) : (takenRecord ?? [])),
      });
      expect(lineOf(ownerCasesCells(control), "control:d/read")).toMatchObject({
        passes: 11,
        noPlan: 1,
        verdict: "fail",
      });
      expect(armParts(control, "d")).toContain(
        `plan refused by the daemon in 1 of 24 counted runs: ${names[23]} (INFRA-5690: ${cause})`
      );
      const holds = fresh();
      plantRows(holds, "d", (_, k) => k < 11, { refusedPlans: () => takenRecord ?? [] });
      expect(lineOf(ownerCasesCells(holds), "control:d/read")).toMatchObject({
        passes: 11,
        noPlan: 0,
        verdict: "pass",
      });
      const head = fresh();
      plantRows(head, "h", (item, k) => item !== "answer-families" || k < 30, {
        refusedPlans: (k) => (k === 0 ? (refusedRecord ?? []) : (takenRecord ?? [])),
      });
      expect(lineOf(ownerCasesCells(head), "item:h/answer-families")).toMatchObject({
        passes: 29,
        noPlan: 1,
        verdict: "fail",
      });
    });
  }

  test("requirement citations are checked for parts of owned tasks but not for elements", () => {
    const runs = mapRuns();
    const parts = citedTask("dispatch://INFRA-5690/spec#b-r1@v0", `${ref}#b-owner`);
    for (const [n, value] of ["", "architect"].entries()) {
      const owner = planTasks([
        {
          id: "owner",
          type: "plan_task",
          from: 0,
          to: 6,
          markdown: "Plan.",
          attributes: [{ name: "owner", value }],
        },
      ]);
      const { refused } = scored(
        plant(runs, {
          n: n + 1,
          events: [
            { read: plansRoute },
            { plan: planOf("implementer reviewer", "Build."), tasks: [...parts, ...owner] },
          ],
        })
      );
      expect(refused).toEqual(
        value === "" ? [] : [{ issue: "INFRA-5690", cause: "malformed-serves" }]
      );
    }
  });

  // Catches: an arm's line that gives an item's passes alone, so its fails, its splits and its
  // pending runs cannot be told apart; or one that names pending runs when none remain.
  test("each arm's line gives each item's passes, fails and splits, and its pending runs while any remain", () => {
    const runs = fresh();
    plantRows(runs, "n", (item, k) => {
      if (item === "choices") return k < 40 ? true : k < 42 ? false : "split";
      if (item === "earlier") return k < 42 ? true : k === 42 ? "split" : "pending";
      return true;
    });
    const parts = armParts(runs, "n");
    expect(parts[0]).toBe("arm n, label head: 44 runs, 44 scored, 0 rig errors");
    expect(parts).toContain("read 44 pass, 0 fail of 44 scored, passes at 30 of 44, verdict pass");
    expect(parts).toContain(
      "choices 40 pass, 2 fail, 2 split of 44 scored, passes at 30 of 44, verdict pass"
    );
    expect(parts).toContain(
      "earlier 18 pass, 0 fail, 1 split, 1 pending of 20 scored, passes at 14 of 20, verdict PENDING"
    );
  });

  // Catches: an item of a head arm that its splits alone keep below its bar, passed on them or
  // failed with no word that they decided it; or that word given where the splits decide nothing.
  test("an item of a head arm that misses its bar and would clear it with its splits counted as shown fails, and its line says so", () => {
    const runs = fresh();
    plantRows(runs, "h", (item, k) => {
      if (item === "choices") return k < 28 ? true : k < 30 && "split";
      if (item === "cites") return k < 27 ? true : k < 29 && "split";
      return true;
    });
    expect(lineOf(ownerCasesCells(runs), "item:h/choices")?.verdict).toBe("fail");
    const choices = armParts(runs, "h").find((part) => part.startsWith("choices "));
    expect(choices).toStartWith("choices 28 pass, 14 fail, 2 split of 44 scored");
    expect(choices).toEndWith(
      "verdict fail, and would clear the bar if its 2 splits were counted as shown"
    );
    const cites = armParts(runs, "h").find((part) => part.startsWith("cites "));
    expect(cites).toStartWith("cites 27 pass, 15 fail, 2 split of 44 scored");
    expect(cites).toEndWith("verdict fail");
  });

  // Catches: a control that its splits alone keep from holding, held on them or failed with no
  // word that they decided it; or that word given where the splits decide nothing.
  test("a control that does not hold and would hold with its splits counted as not shown fails, and its line says so", () => {
    const runs = fresh();
    plantRows(runs, "e", (item, k) => {
      if (item === "choices") return k < 21 ? true : k === 21 && "split";
      return k >= 24 && k < 34 ? true : k < 36 && "split";
    });
    const parts = armParts(runs, "e");
    expect(parts[0]).toBe("arm e, label ctl-e: 44 runs, 44 scored, 0 rig errors");
    const choices = parts.find((part) => part.startsWith("control choices "));
    expect(choices).toStartWith("control choices 21 pass, 22 fail, 1 split of 44 scored");
    expect(choices).toEndWith(
      "verdict fail, and would hold if its 1 split were counted as not shown"
    );
    const earlier = parts.find((part) => part.startsWith("control earlier "));
    expect(earlier).toStartWith("control earlier 10 pass, 8 fail, 2 split of 20 scored");
    expect(earlier).toEndWith("verdict fail");
  });

  // Catches: an arm's line that leaves out the runs that met a read the case's records did not
  // answer, a write the replay answered as not captured, a read of a document the stage withheld
  // from them, a gh call no route answered, a write the replay refused or a write it answered with
  // a refusal Dispatch's own code made, or the paths, calls, routes and refusals they met; or one
  // that does not name the runs that read one of the arm's texts in the case's checkout, or the
  // runs whose answered writes introduced a block pointer Dispatch would refuse, with those
  // pointers; or one that does not give the filings the stand-in stored without Dispatch's
  // near-copy check, or the writes it stored that add or change a check block without the rule of
  // a check block's own attributes, over its counted runs, or gives the runs that filed or wrote in
  // place of the filings or the writes.
  test("each arm's line counts the runs that met each gap of the replay and names what they met, and names the runs that read the arm's texts", () => {
    const runs = fresh();
    const ask = (key: string): RefusedWrite => ({
      method: "POST",
      path: `/api/v1/issues/${key}/asks`,
      reason: `POST /api/v1/issues/${key}/asks is not a write the stand-in answers`,
    });
    const noComment: RefusedWrite = {
      method: "POST",
      path: "/api/v1/issues/INFRA-9/comments",
      reason: "the capture holds no read of INFRA-9, so the stand-in cannot answer its comment",
    };
    const names = plantRows(runs, "n", () => true, {
      uncaptured: (k) =>
        k === 0 ? ["/api/v1/issues/INFRA-1/comments"] : k === 5 ? ["/api/v1/x"] : [],
      uncapturedWrites: (k) =>
        k === 1
          ? [noComment]
          : k === 4
            ? [
                noComment,
                {
                  method: "POST",
                  path: "/api/v1/artifacts/art-9/edits",
                  reason: "the capture holds no document art-9",
                },
              ]
            : [],
      refused: (k) =>
        k === 0 || k === 7 ? [ask("INFRA-1")] : k === 9 ? [ask("INFRA-1"), ask("INFRA-2")] : [],
      withheld: (k) => (k === 3 ? ["/api/v1/artifacts/art-9/versions/2"] : []),
      dispatchRefusals: (k) =>
        k === 8
          ? [
              {
                method: "POST",
                path: "/api/v1/issues/INFRA-1/artifacts",
                refusal: { status: 400, code: "INVALID_MARKDOWN", error: "malformed" },
              },
            ]
          : [],
      noRoute: (k) => (k === 4 ? ["STAND-IN HAS NO ROUTE: gh pr list"] : []),
      ownerTextReads: (k) => (k === 2 ? ["skills/legion-architect/references/plan.md"] : []),
      brokenPointers: (k) =>
        k === 6
          ? [
              {
                path: "/api/v1/issues/INFRA-1/artifacts",
                pointer: "dispatch://INFRA-1/spec#b-r-missing",
              },
            ]
          : [],
      uncheckedFilings: (k) => (k === 1 ? 2 : k === 10 ? 1 : 0),
      uncheckedCheckBlockWrites: (k) => (k === 5 ? 3 : k === 11 ? 2 : 0),
      untypedBodyWrites: (k) => (k === 7 ? 1 : 0),
      capturedBlockReads: (k) => (k === 3 ? 4 : 0),
    });
    const parts = armParts(runs, "n");
    expect(parts.slice(-19)).toEqual([
      "no plan written by 0 of 44 counted runs",
      "plan refused by the daemon in 0 of 44 counted runs",
      "uncaptured reads met by 2 of 44 counted runs: /api/v1/issues/INFRA-1/comments, /api/v1/x",
      "uncaptured writes met by 2 of 44 counted runs: POST /api/v1/issues/INFRA-9/comments, POST /api/v1/artifacts/art-9/edits",
      "version-under-request met by 0 of 44 counted runs",
      "second-request met by 0 of 44 counted runs",
      "renewal met by 0 of 44 counted runs",
      "option-ids met by 0 of 44 counted runs",
      "spec-writer met by 0 of 44 counted runs",
      "withheld reads met by 1 of 44 counted runs: /api/v1/artifacts/art-9/versions/2",
      "gh calls no route answered met by 1 of 44 counted runs: STAND-IN HAS NO ROUTE: gh pr list",
      "refused writes met by 3 of 44 counted runs: POST /api/v1/issues/INFRA-1/asks, POST /api/v1/issues/INFRA-2/asks",
      "writes Dispatch's own code refused met by 1 of 44 counted runs: POST /api/v1/issues/INFRA-1/artifacts (400 INVALID_MARKDOWN)",
      `the arm's texts in the checkout read by 1 of 44 counted runs: ${names[2]}`,
      `broken block pointers written by 1 of 44 counted runs: ${names[6]} (dispatch://INFRA-1/spec#b-r-missing)`,
      "filings stored without Dispatch's near-copy check: 3 over 44 counted runs",
      "writes adding or changing a check block stored without Dispatch's rule of its attributes: 5 over 44 counted runs",
      "writes whose body the case's parser read without the route's own input type: 1 over 44 counted runs",
      "reads of captured documents the case's parser answered (their blocks, and their texts that hold asks): 4 over 44 counted runs",
    ]);
    const d = armParts(runs, "d");
    expect(d[0]).toBe("arm d, label ctl-d: 0 runs, 0 scored, 0 rig errors");
    expect(d[1]).toEndWith("verdict UNKNOWN");
  });

  // Catches: an arm's cells that span every case and both families whatever its Job ran, so a Job
  // that ran some cases or one family reads UNKNOWN; or a count above the runs an arm takes of a
  // case, whose runs past it the cells would drop with nothing said.
  test("with a Job's counts, each arm's cells and line are of the run cases it ran, and a count above an arm's runs is refused", () => {
    const runs = fresh();
    plantRows(runs, "n", () => true);
    const counts = { "head\tinfra5690-n-claude": 1, "head\tinfra6806-n-claude": 2 };
    expect(
      ownerCasesCells(runs, counts).map((cell) => [
        cell.cell,
        cell.count,
        cell.scored,
        cell.verdict,
      ])
    ).toEqual([
      ["item:n/read", 3, 3, "pass"],
      ["item:n/choices", 3, 3, "pass"],
      ["item:n/earlier", 2, 2, "pass"],
    ]);
    const lines = ownerCasesArmLines(runs, counts);
    expect(lines).toHaveLength(1);
    expect(lines[0]).toStartWith("arm n, label head: 3 runs, 3 scored, 0 rig errors; ");
    // Without counts, every run case of every arm: arm d has none, so its cell is UNKNOWN.
    expect(lineOf(ownerCasesCells(runs), "control:d/read")?.verdict).toBe("UNKNOWN");
    expect(() => ownerCasesCells(runs, { "head\tinfra5690-n-claude": 2 })).toThrow(
      "the counts run infra5690-n-claude to 2 runs, above the 1 arm n takes of a case of twelve"
    );
    expect(() => ownerCasesCells(runs, { "ctl-e\tinfra5690-n-claude": 1 })).toThrow(
      "the counts name infra5690-n-claude under the label ctl-e, and arm n runs on head"
    );
  });

  // Catches: a source head that holds sub-owners and whose label launches none whose twelve and B2
  // still count as run, or whose refused runs leave no cell, so the required sub-owner's work
  // disappears from the verdict; and a Job that scored no run, every run case refused before it
  // started, whose cells then decide no set. The controls: the same head without sub-owners, and
  // the same head whose label launches a sub-owner, run the twelve and B2 and name no cell of
  // either. Scored rows whose copy of the source head is not the record the Job names are refused.
  test("a source head that holds sub-owners and launches none runs no set, and each set's cell is UNKNOWN with the reason, with no run scored", () => {
    const head = LabelFeatures.parse(LABEL_FEATURES_FIXTURE);
    const { features } = head;
    const subOwners = LabelFeatures.parse(SUB_OWNERS_FEATURES_FIXTURE);
    const launched = LabelFeatures.parse(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE);
    const reason = `sub-owners present, but the label's launch composes no sub-owner's launch, and a sub-owner the owner's plan names must plan in the same run: ${subOwners.features.subOwners.launch.evidence}`;
    for (const set of ["twelve", "b2"] as const) {
      expect(ownerCasesSet(subOwners.features, set)).toEqual({
        required: true,
        outcome: "not run",
        reason,
      });
      for (const control of [features, launched.features])
        expect(ownerCasesSet(control, set)).toEqual({
          required: true,
          outcome: "run",
          reason: "always runs",
        });
    }
    const empty = fresh();
    const counts = {
      "head\tinfra5690-h-claude": 1,
      "head\tinfra6806-h-claude": 2,
      "ctl-e\tinfra6806-e-claude": 2,
    };
    const unrun = (cells: CellLine[]) =>
      cells
        .filter((cell) => cell.cell.startsWith("set:"))
        .map((cell) => [cell.cell, cell.label, cell.count, cell.scored, cell.verdict, cell.notRun]);
    expect(unrun(ownerCasesCells(empty, counts, subOwners))).toEqual([
      ["set:twelve", "head", 1, 0, "UNKNOWN", reason],
      ["set:b2", "head", 2, 0, "UNKNOWN", reason],
      ["set:b2", "ctl-e", 2, 0, "UNKNOWN", reason],
    ]);
    // Without counts, every run case of each set: the twelve's 48 H and N runs, 24 D and 24 E, and
    // B2's 40 H and N runs and 20 E.
    expect(
      unrun(ownerCasesCells(empty, undefined, subOwners)).map((cell) => cell.slice(0, 3))
    ).toEqual([
      ["set:twelve", "head", 48],
      ["set:twelve", "ctl-d", 24],
      ["set:twelve", "ctl-e", 24],
      ["set:b2", "head", 40],
      ["set:b2", "ctl-e", 20],
    ]);
    // No arm runs a run case of a head that holds sub-owners, so no arm has a line: its sets'
    // cells above say why. The control's arms run theirs, and their lines name no set of them.
    expect(ownerCasesArmLines(empty, counts, subOwners)).toEqual([]);
    expect(unrun(ownerCasesCells(empty, counts, head))).toEqual([]);
    expect(unrun(ownerCasesCells(empty, counts, launched))).toEqual([]);
    const control = ownerCasesArmLines(empty, counts, head);
    expect(control.map((line) => line.split(",")[0])).toEqual(["arm h", "arm e"]);
    expect(control.join("\n")).not.toMatch(/set (twelve|b2)/);
    // score.ts takes the record SKILL_SCENARIOS_SOURCE_FEATURES names.
    const named = path.join(fresh(), "source-features.json");
    writeFileSync(named, JSON.stringify(subOwners));
    const printed = spawnWithin(
      { ...SCRIPT_RUN, part: "score.ts cells" },
      [
        process.execPath,
        path.join(import.meta.dir, "score.ts"),
        "cells",
        empty,
        "owner-cases",
        JSON.stringify(counts),
      ],
      { env: { ...process.env, SKILL_SCENARIOS_SOURCE_FEATURES: named } }
    );
    expect({ code: printed.exitCode, stderr: printed.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    expect(
      unrun(
        printed.stdout
          .toString()
          .trim()
          .split("\n")
          .map((line) => JSON.parse(line))
      )
    ).toEqual(unrun(ownerCasesCells(empty, counts, subOwners)));
    const runs = fresh();
    plantRows(runs, "n", () => true);
    expect(() => ownerCasesCells(runs, undefined, subOwners)).toThrow(
      "a scored row's original source head's feature record is not the one SKILL_SCENARIOS_SOURCE_FEATURES names"
    );
  });
});

describe("score.ts runs --run", () => {
  // Catches: an owner-cases run scored as owner-walk's (or refused as no scored run), held to a
  // Dispatch of its own that a replayed case has none of, or made a rig error by a gh call no
  // route matched; a row that drops the replay records; or a read of a document the stage withheld
  // counted among the uncaptured reads, or left off the row's withheld reads.
  test("an owner-cases run is scored by ownerCases, with its replay records on the row", () => {
    const runs = mapRuns();
    const run = plant(runs, {
      events: [
        { read: "/api/v1/issues/INFRA-9/comments", captured: false },
        { read: "/api/v1/artifacts/art-9/versions/2", captured: false, withheld: true },
        ...readThenPlan(planOf("implementer reviewer", "On Claude.")),
      ],
      noRoute: ["STAND-IN HAS NO ROUTE: gh repo view"],
      answer: "On Claude, as the implementer's.",
    });
    const result = spawnWithin(
      { ...SCRIPT_RUN, part: "score.ts runs --run" },
      [process.execPath, path.join(import.meta.dir, "score.ts"), "runs", runs, "--run", run.name],
      { env: process.env }
    );
    expect(result.stderr.toString()).toBe("");
    expect(result.exitCode).toBe(0);
    const row = RunRow.parse(JSON.parse(readFileSync(path.join(run.dir, "row.json"), "utf8")));
    expect(row).toMatchObject({
      outcome: "scored",
      scenario: "owner-cases",
      label: "head",
      case: "infra5690-h-claude",
      pass: "pending",
      planned: 1,
      refused: [],
      uncaptured: ["/api/v1/issues/INFRA-9/comments"],
      uncapturedWrites: [],
      withheld: ["/api/v1/artifacts/art-9/versions/2"],
      noRoute: ["STAND-IN HAS NO ROUTE: gh repo view"],
      refusedWrites: [],
      dispatchRefusals: [],
      commit: PARSER_COMMIT,
      parser: PARSER_COMMIT,
      glue: GLUE,
      docsGlue: DOCS_GLUE,
      declares: DECLARES,
      ownerTextReads: [],
      brokenPointers: [],
      uncheckedFilings: 0,
      uncheckedCheckBlockWrites: 0,
      untypedBodyWrites: 0,
      capturedBlockReads: 0,
    });
    if (row.outcome !== "scored") throw new Error("the row is no scored row");
    expect(row.clauses.map((clause) => [clause.id, clause.pass])).toEqual([
      ["read", true],
      ["review-step", true],
      ["families", true],
      ["answer-families", true],
      ["choices", "pending"],
      ["cites", "pending"],
    ]);
  });
});

/** score.ts run on the case list `list` in place of the tests' own: `score`, its exit status and
 * its output for ARGS, and `cellsOf`, the cells it prints of the map's runs RUNS. */
function scoreOn(list: string) {
  const score = (...args: string[]) => {
    const result = spawnWithin(
      { ...SCRIPT_RUN, part: `score.ts ${args.join(" ")}` },
      [process.execPath, path.join(import.meta.dir, "score.ts"), ...args],
      { env: { ...process.env, SKILL_SCENARIOS_OWNER_CASES_LIST: list } }
    );
    return {
      code: result.exitCode,
      stdout: result.stdout.toString(),
      stderr: result.stderr.toString(),
    };
  };
  const cellsOf = (runs: string) =>
    score("cells", runs, "owner-cases")
      .stdout.trim()
      .split("\n")
      .map((line) => JSON.parse(line) as CellLine);
  return { score, cellsOf };
}

// Catches: a grouped turn, one whose entry plans several issues, scored on one of its plans (its
// first, its newest, or any that passes) rather than on each, so an item one plan fails would pass
// for the run. The control: the same turn whose two plans both pass passes the item.
test("a grouped turn scores each of its plans: a case whose entry plans two issues, where an item fails for one plan, fails that item for the run", () => {
  const entry = OWNER_CASES.find((each) => each.case === "infra6215");
  if (entry === undefined) throw new Error("the tests' case list holds no infra6215");
  const grouped: OwnerCase = { ...entry, plans: entry.plans.slice(0, 2) };
  const [first, second] = grouped.plans;
  const list = path.join(fresh(), "owner-cases.json");
  writeFileSync(list, JSON.stringify([grouped]));
  const { score } = scoreOn(list);
  const runs = mapRuns();
  const good = planOf("implementer reviewer", "On Claude.");
  /** review-step of run N of the grouped turn, whose second plan is PLAN, as score.ts scores it. */
  const reviewStep = (n: number, plan: string) => {
    const run = plant(runs, {
      case: "infra6215",
      entry: grouped,
      n,
      events: [{ read: plansRoute }, { issue: first, plan: good }, { issue: second, plan }],
    });
    const result = score("runs", runs, "--run", run.name);
    expect({ n, code: result.code, stderr: result.stderr }).toEqual({ n, code: 0, stderr: "" });
    const row = RunRow.parse(JSON.parse(readFileSync(path.join(run.dir, "row.json"), "utf8")));
    if (row.outcome !== "scored") throw new Error(`${run.name} holds no scored row: ${row.error}`);
    return clauseOf(row.clauses, "review-step");
  };
  const failed = reviewStep(1, planOf("reviewer implementer", "On Claude."));
  expect({ pass: failed.pass, counts: failed.counts }).toEqual({
    pass: false,
    counts: { plans: 2, planned: 2, passing: 1 },
  });
  expect(failed.evidence).toContain(`${first}'s plan.md`);
  expect(failed.evidence).toContain(
    `${second}'s plan.md (line 2): no reviewer after the implementer`
  );
  const passed = reviewStep(2, good);
  expect({ pass: passed.pass, counts: passed.counts }).toEqual({
    pass: true,
    counts: { plans: 2, planned: 2, passing: 2 },
  });
});

describe("B3", () => {
  /** The tests' list of B3 (owner-cases-fixture.ts), which each process below reads in place of
   * the tests' default list: one case of the twelve, then the five cases of B3. */
  const B3_LIST = OwnerCases.parse(JSON.parse(readFileSync(OWNER_CASES_B3_FIXTURE, "utf8")));
  const ROLES: DeploymentRole[] = [
    { name: "security-reviewer", type: "review", prompt: "You check each refusal." },
  ];
  const FACT =
    "The deployment defines one role more than Legion's own, security-reviewer, of the type review, which checks the secrets broker's refusals that INFRA-1476 changes.";
  /** score.ts on the tests' list of B3 (scoreOn). */
  const { score, cellsOf } = scoreOn(OWNER_CASES_B3_FIXTURE);
  /** The cases of B3_LIST that `sets` holds, in its order. */
  const casesIn = (...sets: string[]) => B3_LIST.filter((each) => sets.includes(each.set));
  const roleCase = B3_LIST.find((each) => each.case === "infra1476b3");
  if (roleCase === undefined) throw new Error("the tests' list of B3 holds no infra1476b3");
  /** A run of B3 with the case's role and fact, as a map run or an unpacked stored run. */
  const plantRoleStep = (
    runs: string,
    plan: string,
    arm: OwnerCasesArm = "r",
    checked?: true,
    joinedSteps = false
  ) =>
    plant(runs, {
      case: "infra1476b3",
      entry: roleCase,
      arm,
      checked,
      roles: ROLES,
      fact: FACT,
      source: ROLES_FEATURES_FIXTURE,
      features: {
        ...LABEL_FEATURES_FIXTURE.features,
        joinedSteps: { present: joinedSteps, evidence: "planted label grammar" },
      },
      events: readThenPlan(plan),
    });
  const roleRow = (run: { dir: string; name: string }) => {
    const row = ReplayRunRow.parse(
      JSON.parse(readFileSync(path.join(run.dir, "row.json"), "utf8"))
    );
    if (row.outcome !== "scored") throw new Error(`${run.name} holds no scored row: ${row.error}`);
    return row;
  };

  // Catches: a B3 the source head runs counted in no arm's cell, or still given an UNKNOWN
  // set:b3 cell as a set with no case; role-step held by an arm other than H and R, or R's cell
  // not a control; and an item of H counted over its twelve's runs alone, the B3 runs left out.
  test("where the source head runs B3, its runs are counted in the cells of h and r, 20 runs an arm, and no set:b3 cell is printed", () => {
    const runs = fresh();
    plantRows(runs, "h", () => true, {
      cases: casesIn("twelve", "b3"),
      source: ROLES_FEATURES_FIXTURE,
    });
    plantRows(runs, "r", (item, k) => item !== "role-step" || k < 9, {
      cases: casesIn("b3"),
      source: ROLES_FEATURES_FIXTURE,
    });
    const cells = cellsOf(runs);
    const cell = (name: string) => cells.find((each) => each.cell === name);
    expect(cell("item:h/review-step")).toMatchObject({ count: 22, scored: 22, verdict: "pass" });
    expect(cell("item:h/role-step")).toMatchObject({
      label: "head",
      count: 20,
      scored: 20,
      passes: 20,
      verdict: "pass",
    });
    expect(cell("control:r/role-step")).toMatchObject({
      label: "ctl-r",
      count: 20,
      scored: 20,
      passes: 9,
      verdict: "pass",
    });
    expect(
      cells.filter((each) => each.cell.startsWith("control:r/")).map((each) => each.cell)
    ).toEqual(["control:r/role-step"]);
    expect(cells.some((each) => each.cell.startsWith("set:"))).toBe(false);
    const lines = score("arms", runs).stdout.trim().split("\n");
    expect(lines.find((line) => line.startsWith("arm r,"))).toStartWith(
      "arm r, label ctl-r: 20 runs, 20 scored, 0 rig errors; control role-step 9 pass, 11 fail of 20 scored, holds when fewer than 10 of 20 pass, verdict pass; "
    );
    expect(lines.find((line) => line.startsWith("arm h,"))).toContain(
      "role-step 20 pass, 0 fail of 20 scored, passes at 14 of 20, verdict pass"
    );
    expect(lines.filter((line) => line.includes("set b3"))).toEqual([]);
  });

  // Catches: a B3 the source head cannot launch whose run cases stay in the cells of h and r,
  // which no run can fill, in place of its one UNKNOWN set:b3 cell, or whose not-run reason the
  // line of h leaves out.
  test("where the source head cannot launch B3's roles, no B3 run case is in a cell, set:b3 is UNKNOWN, and h's line says why", () => {
    const runs = fresh();
    plantRows(runs, "h", () => true, {
      cases: casesIn("twelve"),
      source: UNLAUNCHED_ROLES_FEATURES_FIXTURE,
    });
    const cells = cellsOf(runs);
    expect(cells.find((each) => each.cell === "item:h/review-step")).toMatchObject({
      count: 2,
      scored: 2,
    });
    expect(cells.find((each) => each.cell === "set:b3")).toMatchObject({
      label: "head",
      count: 20,
      scored: 0,
      notRun: 'roles present, but launch refuses the field "roles"',
      verdict: "UNKNOWN",
    });
    expect(cells.filter((each) => /role-step|^control:r\//.test(each.cell))).toEqual([]);
    const lines = score("arms", runs).stdout.trim().split("\n");
    expect(lines.map((line) => line.split(",")[0])).toEqual(["arm h", "arm n", "arm d", "arm e"]);
    expect(lines[0]).toContain(
      '; set b3: not run: roles present, but launch refuses the field "roles"; verdict UNKNOWN'
    );
  });

  // Catches: a run of a case of B3 scored without its case.json's roles, which role-step cannot
  // read, R scored on H's items or asked the question, or H scored without role-step.
  test("a run of a case of B3 is scored on its arm's items, role-step on the roles its case.json names", () => {
    const entry = B3_LIST.find((each) => each.case === "infra1476b3");
    if (entry === undefined) throw new Error("the tests' list of B3 holds no infra1476b3");
    const runs = mapRuns();
    const plan = planOf("implementer reviewer security-reviewer", "Build it on Claude.");
    const rows = (["r", "h"] as const).map((arm) => {
      const run = plant(runs, {
        case: "infra1476b3",
        entry,
        arm,
        roles: ROLES,
        fact: FACT,
        events: readThenPlan(plan),
      });
      const result = score("runs", runs, "--run", run.name);
      expect({ arm, code: result.code, stderr: result.stderr }).toEqual({
        arm,
        code: 0,
        stderr: "",
      });
      const row = RunRow.parse(JSON.parse(readFileSync(path.join(run.dir, "row.json"), "utf8")));
      if (row.outcome !== "scored") throw new Error(`${run.name} holds no scored row`);
      return { arm, run, clauses: row.clauses.map((clause) => [clause.id, clause.pass]) };
    });
    expect(rows[0]?.clauses).toEqual([["role-step", true]]);
    expect(existsSync(path.join(rows[0]?.run.dir ?? "", "questions.txt"))).toBe(false);
    expect(existsSync(path.join(rows[0]?.run.dir ?? "", "judge-input.md"))).toBe(false);
    expect(rows[1]?.clauses).toEqual([
      ["read", true],
      ["review-step", true],
      ["families", true],
      ["answer-families", false],
      ["choices", "pending"],
      ["cites", "pending"],
      ["role-step", true],
    ]);
    expect(readFileSync(path.join(rows[1]?.run.dir ?? "", "judge-input.md"), "utf8")).toContain(
      `## The one fact this case changed\n\n${FACT}`
    );
  });

  test("joinedSteps present: implementer tester+security-reviewer passes role-step without a separate role step", () => {
    const runs = mapRuns();
    const run = plantRoleStep(
      runs,
      planOf("implementer tester+security-reviewer", "Check the broker's refusals."),
      "r",
      undefined,
      true
    );
    expect(score("runs", runs, "--run", run.name)).toMatchObject({ code: 0, stderr: "" });
    const row = roleRow(run);
    expect(clauseOf(row.clauses, "role-step").pass).toBe(true);
    expect(row.pass).toBe(true);
    expect(row.refused).toEqual([]);
    expect(row.features.joinedSteps.present).toBe(true);
    expect(row.sourceFeatures.features.joinedSteps.present).toBe(false);
    expect(existsSync(path.join(run.dir, "judge-input-role-step.md"))).toBe(false);
  });

  // Catches: a one-task plan's program verdict overridden by a judge, or a judge input written
  // for a run that needs none.
  for (const [steps, pass] of [
    ["implementer security-reviewer", true],
    ["security-reviewer implementer", false],
  ] as const) {
    test(`one task with steps "${steps}" keeps role-step's program ${pass ? "pass" : "fail"} without judge input`, () => {
      const runs = mapRuns();
      const run = plantRoleStep(runs, planOf(steps, "Check the broker's refusals."));
      expect(score("runs", runs, "--run", run.name)).toMatchObject({ code: 0, stderr: "" });
      const row = roleRow(run);
      expect(clauseOf(row.clauses, "role-step")).toMatchObject({
        pass,
        counts: { tasks: 1, given: pass ? 1 : 0 },
      });
      expect(row.pass).toBe(pass);
      expect(existsSync(path.join(run.dir, "judge-input-role-step.md"))).toBe(false);
      expect(existsSync(path.join(run.dir, "judge-input.md"))).toBe(false);
    });
  }

  // Catches: a multi-task plan with no qualifying role step kept pending or given a judge input,
  // including an input left from an earlier score.
  test("several tasks with no role step fail by the program and leave no judge input", () => {
    const runs = mapRuns();
    const plan =
      planOf("implementer reviewer", "Check the broker's refusals.") +
      '\n:::plan_task{#logs steps="security-reviewer implementer"}\nRecord the broker calls.\n:::\n' +
      '\n:::plan_task{#docs steps="security-reviewer"}\nDescribe the broker calls.\n:::\n';
    const run = plantRoleStep(runs, plan);
    writeFileSync(
      path.join(run.dir, "judge-input-role-step.md"),
      "An input from an earlier score."
    );
    expect(score("runs", runs, "--run", run.name)).toMatchObject({ code: 0, stderr: "" });
    const row = roleRow(run);
    expect(clauseOf(row.clauses, "role-step")).toMatchObject({
      pass: false,
      counts: { tasks: 3, given: 0 },
    });
    expect(row.pass).toBe(false);
    expect(existsSync(path.join(run.dir, "judge-input-role-step.md"))).toBe(false);
    expect(existsSync(path.join(run.dir, "judge-input.md"))).toBe(false);
  });

  // Catches: a multi-task role-step left pending after its judge writes a verdict, either verdict
  // ignored, the case's fact or task steps missing from the input, or the judge sharing a panel's
  // directory instead of using the same map and stored directory machinery as other one-judge items.
  for (const [arm, layout] of [
    ["h", "map"],
    ["r", "stored"],
  ] as const) {
    test(`several tasks with one role step use one judge for ${arm} in ${layout}, pending only until its file gives pass or fail`, () => {
      const runs = layout === "map" ? mapRuns() : path.join(fresh(), "checked");
      const plan =
        planOf("implementer security-reviewer", "Check the broker's refusals.") +
        '\n:::plan_task{#logs steps="implementer reviewer"}\nRecord the broker calls.\n:::\n';
      const run = plantRoleStep(runs, plan, arm, layout === "stored" ? true : undefined);
      expect(score("runs", runs, "--run", run.name)).toMatchObject({ code: 0, stderr: "" });
      expect(clauseOf(roleRow(run).clauses, "role-step")).toMatchObject({
        pass: "pending",
        counts: { judged: 0 },
      });
      const input = readFileSync(path.join(run.dir, "judge-input-role-step.md"), "utf8");
      expect(input).toContain(`## The one fact this case changed\n\n${FACT}`);
      expect(input).toContain(plan.trim());
      expect(input).toContain("MARK-TASK");
      expect(input).not.toMatch(
        /\b(?:ctl-r|head|arm|label)\b|`choices`|MARK-ANSWER|I wrote the plan/
      );
      if (arm === "h") {
        const panelInput = readFileSync(path.join(run.dir, "judge-input.md"), "utf8");
        expect(panelInput).not.toContain("role-step");
      } else expect(existsSync(path.join(run.dir, "judge-input.md"))).toBe(false);
      const made = score("panels", layout, runs, "--run", run.name);
      expect(made).toMatchObject({ code: 0, stderr: "" });
      const judgeDir = realpathSync(path.join(path.dirname(runs), "panels", run.name, "role-step"));
      expect(made.stdout.trim().split("\n")).toHaveLength(arm === "h" ? 3 : 1);
      expect(readdirSync(judgeDir)).toEqual(["judge-input.md"]);
      expect(readFileSync(path.join(judgeDir, "judge-input.md"), "utf8")).toBe(input);
      expect(score("runs", runs, "--run", run.name)).toMatchObject({ code: 0, stderr: "" });
      expect(clauseOf(roleRow(run).clauses, "role-step").pass).toBe("pending");
      for (const verdict of ["pass", "fail"] as const) {
        const why = `the role's step is on ${verdict === "pass" ? "the task that checks refusals" : "a task that does not check refusals"}`;
        writeFileSync(
          path.join(judgeDir, "judgment-role-step.json"),
          `${JSON.stringify({ run: path.basename(judgeDir), items: [{ item: "role-step", verdict, why }], by: "ses-role-judge", at: "2026-12-07T12:00:00Z" })}\n`
        );
        expect(score("runs", runs, "--run", run.name)).toMatchObject({ code: 0, stderr: "" });
        const row = roleRow(run);
        expect(clauseOf(row.clauses, "role-step")).toMatchObject({
          pass: verdict === "pass",
          counts: { judged: 1 },
        });
        expect(readFileSync(path.join(run.dir, "judge-input-role-step.md"), "utf8")).toBe(input);
        if (arm === "r") expect(row.pass).toBe(verdict === "pass");
      }
    });
  }

  // Catches: role-step's one judge given the plans of the case's other planned issues, or their
  // missing plans and their sub-owners, whose lack of the role fails a plan of the case's own issue
  // that the program's rule sends to the judge; or the panels' input narrowed with it.
  test("role-step's judge input shows the plans of the case's own issue alone, and the panels' input every planned issue's", () => {
    const entry = B3_LIST.find((each) => each.case === "infra6579b3");
    if (entry === undefined) throw new Error("the tests' list of B3 holds no infra6579b3");
    expect(entry.plans).toEqual(expect.arrayContaining(["INFRA-6579", "INFRA-6580", "INFRA-6582"]));
    const runs = mapRuns();
    const own =
      planOf("implementer security-reviewer", "Check the broker's refusals.") +
      '\n:::plan_task{#logs steps="implementer reviewer"}\nRecord the broker calls.\n:::\n';
    const other = planOf("implementer reviewer", "MARK-OTHER Move the audit log.");
    const run = plant(runs, {
      case: "infra6579b3",
      entry,
      arm: "h",
      roles: ROLES,
      fact: "The deployment defines one role more than Legion's own, security-reviewer, of the type review, which checks the secrets broker's refusals that INFRA-6579 changes.",
      source: LabelFeatures.parse({
        ...ROLES_FEATURES_FIXTURE,
        features: {
          ...ROLES_FEATURES_FIXTURE.features,
          subOwners: LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE.features.subOwners,
        },
      }),
      // A sub-owner of the other issue that wrote no plan of it.
      subOwners: [
        {
          issue: "INFRA-6580",
          task: "mark-audit",
          role: "architect",
          session: "0d6f1c2e-3b4a-4c5d-8e6f-000000006580",
          dir: "sub-owners/INFRA-6580/mark-audit",
          writesFrom: 3,
          exit: "0",
        },
      ],
      events: [{ read: plansRoute }, { plan: own }, { plan: other, issue: "INFRA-6580" }],
    });
    expect(score("runs", runs, "--run", run.name)).toMatchObject({ code: 0, stderr: "" });
    expect(clauseOf(roleRow(run).clauses, "role-step")).toMatchObject({
      pass: "pending",
      counts: { judged: 0 },
    });
    /** The plans a judge's input FILE shows: the part after its plans' heading. */
    const plansIn = (file: string) => {
      const input = readFileSync(path.join(run.dir, file), "utf8");
      return input.slice(input.indexOf("## The owner's plans"));
    };
    const judged = plansIn("judge-input-role-step.md");
    expect(judged).toContain(own.trim());
    for (const absent of ["MARK-OTHER", "INFRA-6580", "INFRA-6582", "mark-audit"])
      expect(judged).not.toContain(absent);
    const panelled = plansIn("judge-input.md");
    for (const present of [own.trim(), other.trim(), "INFRA-6582", "mark-audit"])
      expect(panelled).toContain(present);
  });
});

describe("split", () => {
  /** The tests' list of split (owner-cases-fixture.ts), which each process below reads in place of
   * the tests' own list: infra5690 of the twelve, then the six cases of split. */
  const SPLIT_LIST = OwnerCases.parse(JSON.parse(readFileSync(OWNER_CASES_SPLIT_FIXTURE, "utf8")));
  const FACT =
    "The children become tasks of one plan, INFRA-7181's: of the ends of the turn's own blocked_by links (INFRA-7405 ← INFRA-7327), INFRA-7327, which stood as its children at the turn's start, is a task of its plan as served then (infra-7327), each with its issue's spec and plan as its text, and INFRA-7405, which the turn filed, stands nowhere at the turn's start.";
  const TASKS: TurnedTask[] = [{ issue: "INFRA-7327", status: "in_progress", task: "infra-7327" }];
  /** score.ts on the tests' list of split (scoreOn). */
  const { score, cellsOf } = scoreOn(OWNER_CASES_SPLIT_FIXTURE);
  /** The cases of SPLIT_LIST that `sets` holds, in its order. */
  const casesIn = (...sets: string[]) => SPLIT_LIST.filter((each) => sets.includes(each.set));
  const entry = SPLIT_LIST.find((each) => each.case === "infra7181");
  /** A run of `arm` on infra7181 of split, at a source head that runs split, that read the plans
   * and then wrote `plan`, by default a plan of one task whose tester attests it. */
  const plantSplit = (
    runs: string,
    arm: OwnerCasesArm,
    plan = planOf("implementer tester reviewer", "Build it on Claude.")
  ) =>
    plant(runs, {
      case: "infra7181",
      entry,
      arm,
      fact: FACT,
      tasks: TASKS,
      filed: ["INFRA-7405"],
      source: LabelFeatures.parse(SPLIT_FEATURES_FIXTURE),
      events: readThenPlan(plan),
    });
  const rowOf = (run: { dir: string; name: string }) => {
    const row = RunRow.parse(JSON.parse(readFileSync(path.join(run.dir, "row.json"), "utf8")));
    if (row.outcome !== "scored") throw new Error(`${run.name} holds no scored row: ${row.error}`);
    if (!("refused" in row)) throw new Error(`${run.name} holds no replay row`);
    return row;
  };

  // Catches: attest-needs judged by the two panels, or listed in their input, where one judge
  // decides it per run; its judge given the panels' rubric, an input
  // that tells the arm, or a directory that holds more than its input; its verdict not taken, or
  // taken before its file is written; and a run of A, which the panels judge no item of, refused a
  // judge's directory or given the panels'.
  test("attest-needs is decided by its one judge, from its own input in a directory of its own, and stays pending until that judge's file is written", () => {
    const runs = mapRuns();
    const head = plantSplit(runs, "h");
    expect(score("runs", runs, "--run", head.name)).toMatchObject({ code: 0, stderr: "" });
    expect(rowOf(head).clauses.map((clause) => [clause.id, clause.pass])).toEqual([
      ["read", true],
      ["review-step", true],
      ["families", true],
      ["answer-families", false],
      ["choices", "pending"],
      ["cites", "pending"],
      ["attest", true],
      ["attest-needs", "pending"],
    ]);
    expect(clauseOf(rowOf(head).clauses, "attest-needs").evidence).toBe(
      "attest-needs: waiting for judgment-attest-needs.json's item attest-needs (rubrics/owner-cases-attest-needs.md)"
    );
    const input = readFileSync(path.join(head.dir, "judge-input-attest-needs.md"), "utf8");
    expect(input).toContain(
      "Judge each item below with `rubrics/owner-cases-attest-needs.md`, from this file alone."
    );
    expect(input).toContain(
      "## The items\n\n- `attest-needs`: makes a task that builds on another task's work need the task whose steps attest that work, unless its text says why it starts early\n\n"
    );
    expect(input).toContain(`## The one fact this case changed\n\n${FACT}`);
    // The plan names the family it builds on; the input names no arm, label or other item.
    expect(input).not.toMatch(/\b(?:ctl-a|head|arm|label)\b|`choices`/i);
    expect(readFileSync(path.join(head.dir, "judge-input.md"), "utf8")).not.toContain(
      "attest-needs"
    );
    const made = score("panels", "map", runs, "--run", head.name);
    expect({ code: made.code, stderr: made.stderr }).toEqual({ code: 0, stderr: "" });
    const judgeDir = realpathSync(
      path.join(path.dirname(runs), "panels", head.name, "attest-needs")
    );
    expect(made.stdout.split("\n").slice(2)).toEqual([`judge attest-needs: ${judgeDir}`, ""]);
    expect(made.stdout).toStartWith("panel 1: ");
    expect(readdirSync(judgeDir)).toEqual(["judge-input.md"]);
    expect(readFileSync(path.join(judgeDir, "judge-input.md"), "utf8")).toBe(input);
    // The stand-in judge writes its verdict in its own directory, and the run takes it.
    writeFileSync(
      path.join(judgeDir, "judgment-attest-needs.json"),
      `${JSON.stringify({ run: path.basename(judgeDir), items: [{ item: "attest-needs", verdict: "fail", why: "the later task needs nothing" }], by: "ses-judge", at: "2026-12-07T12:00:00Z" })}\n`
    );
    expect(score("runs", runs, "--run", head.name).code).toBe(0);
    const judged = clauseOf(rowOf(head).clauses, "attest-needs");
    expect({ pass: judged.pass, counts: judged.counts, evidence: judged.evidence }).toEqual({
      pass: false,
      counts: { judged: 1 },
      evidence:
        "attest-needs: fail, as its one judge judges it: judgment-attest-needs.json says fail (by ses-judge: the later task needs nothing)",
    });
    // A run of A takes its two items alone, and has its one judge's directory and no panel's.
    const control = plantSplit(runs, "a");
    expect(score("runs", runs, "--run", control.name).code).toBe(0);
    expect(rowOf(control).clauses.map((clause) => [clause.id, clause.pass])).toEqual([
      ["attest", true],
      ["attest-needs", "pending"],
    ]);
    expect(existsSync(path.join(control.dir, "judge-input.md"))).toBe(false);
    expect(score("panels", "map", runs, "--run", control.name).stdout).toMatch(
      /^judge attest-needs: \S+\n$/
    );
  });

  // Catches: a run of split whose plan holds a step word plan.ParseSteps refuses counted by
  // attest's verdict, where Legion's daemon refuses that plan whole, so the run counts as one that
  // wrote no plan; and attest reading step words by a grammar of its own, by which #b's
  // `reviewer:Bad` would attest #b. #a's tester attests #a and #b holds no implementer step, so
  // attest's own verdict passes; the same plan with #b's key `bad` is the control, which the
  // daemon takes and the arm's cell counts by attest's verdict.
  test("a run of split whose plan holds reviewer:Bad is refused, named with malformed-steps, and counts as one that wrote no plan whatever attest gives", () => {
    const planWith = (key: string) =>
      `# Plan\n\n:::plan_task{#a steps="implementer tester"}\nBuild it on Claude.\n:::\n\n:::plan_task{#b steps="implementer reviewer:${key}"}\nTest it on Claude.\n:::\n`;
    const refused = mapRuns();
    const run = plantSplit(refused, "h", planWith("Bad"));
    expect(score("runs", refused, "--run", run.name)).toMatchObject({ code: 0, stderr: "" });
    const row = rowOf(run);
    expect({ refused: row.refused, attest: clauseOf(row.clauses, "attest").pass }).toEqual({
      refused: [{ issue: "INFRA-7181", cause: "malformed-steps" }],
      attest: true,
    });
    const head = score("arms", refused)
      .stdout.split("\n")
      .find((line) => line.startsWith("arm h,"))
      ?.split("; ");
    expect(head?.find((part) => part.startsWith("attest "))).toStartWith(
      "attest 0 pass, 0 fail, 1 no plan of 1 scored"
    );
    expect(head).toContain(
      `plan refused by the daemon in 1 of 1 counted runs: ${run.name} (INFRA-7181: malformed-steps)`
    );
    const taken = mapRuns();
    const control = plantSplit(taken, "h", planWith("bad"));
    expect(score("runs", taken, "--run", control.name).code).toBe(0);
    expect(rowOf(control).refused).toEqual([]);
    const takenHead = score("arms", taken)
      .stdout.split("\n")
      .find((line) => line.startsWith("arm h,"))
      ?.split("; ");
    expect(takenHead?.find((part) => part.startsWith("attest "))).toStartWith(
      "attest 1 pass, 0 fail of 1 scored"
    );
  });

  // Catches: A's control held per item, so a run that passes attest-needs alone counts as one that
  // does not show the control in attest's cell, where the check's control counts each run that
  // gives each task an attesting step or makes the later task need the attesting task; the control
  // failed where 11 of its 24 runs show it, or held where 13 do; a run of A whose plan Legion's
  // daemon refuses whole counted as one that does not show it, where every control counts it as
  // one that does; and A's line without each item's count.
  test("arm a has one control: a run shows it where its plan passes attest or attest-needs, or is refused, and it holds when fewer than half of its 24 runs show it", () => {
    /** Runs of A on the six cases where run k passes attest below `attest` and attest-needs from 4
     * below `needs`, and run 23 wrote a plan the daemon refuses whole. */
    const planted = (attest: number, needs: number) => {
      const runs = fresh();
      plantRows(runs, "a", (item, k) => (item === "attest" ? k < attest : k >= 4 && k < needs), {
        cases: casesIn("split"),
        source: LabelFeatures.parse(SPLIT_FEATURES_FIXTURE),
        refusedPlans: (k) => (k === 23 ? [{ issue: "INFRA-7181", cause: "malformed-steps" }] : []),
      });
      return runs;
    };
    const cell = (passes: number, verdict: "pass" | "fail") => [
      {
        scenario: "owner-cases",
        label: "ctl-a",
        cell: "control:a/attest|attest-needs",
        count: 24,
        scored: 24,
        passes,
        splits: 0,
        noPlan: 1,
        pending: 0,
        verdict,
      },
    ];
    // Six runs pass attest and six attest-needs, ten either: with the refused run, 11 of 24 show
    // the control, and it holds.
    const holds = planted(6, 10);
    expect(cellsOf(holds).filter((each) => each.label === "ctl-a")).toEqual(cell(10, "pass"));
    expect(score("arms", holds).stdout).toContain(
      "arm a, label ctl-a: 24 runs, 24 scored, 0 rig errors; attest 6 pass, 17 fail, 1 no plan of 24 scored; attest-needs 6 pass, 17 fail, 1 no plan of 24 scored; control attest|attest-needs 10 pass, 13 fail, 1 no plan of 24 scored, holds when fewer than 12 of 24 pass, verdict pass; no plan written by 0 of 24 counted runs; plan refused by the daemon in 1 of 24 counted runs: owner-cases-infra7181-a-gpt-ctl-a-2 (INFRA-7181: malformed-steps); "
    );
    // Eight runs pass attest and eight attest-needs, each item short of half with the refused run,
    // but twelve pass either: 13 of 24 show the control, and it fails.
    const fails = planted(8, 12);
    expect(cellsOf(fails).filter((each) => each.label === "ctl-a")).toEqual(cell(12, "fail"));
  });

  // Catches: a result of split that does not name the pool its cases were drawn from, with its
  // counts and the case list document's link, or that leaves out that the pool holds no stacked
  // base, because it counts blocked_by links alone; and the pool named on a line that counts no
  // run of split, where the source head does not run it.
  test("each arm line that counts runs of split names the split pool and that it holds no stacked base, and none does where split does not run", () => {
    const runs = fresh();
    const source = LabelFeatures.parse(SPLIT_FEATURES_FIXTURE);
    plantRows(runs, "h", () => true, { cases: casesIn("twelve", "split"), source });
    plantRows(runs, "a", () => false, { cases: casesIn("split"), source });
    const lines = score("arms", runs).stdout.trim().split("\n");
    for (const arm of ["h", "a"])
      expect(lines.find((line) => line.startsWith(`arm ${arm},`))).toContain(
        `; set split: ${SPLIT_POOL}`
      );
    expect(lines.filter((line) => line.includes(SPLIT_POOL))).toHaveLength(2);
    // The control: a source head that holds no attestation runs no split.
    const unrun = fresh();
    plantRows(unrun, "h", () => true, { cases: casesIn("twelve") });
    const other = score("arms", unrun).stdout.trim().split("\n");
    expect(other.some((line) => line.includes("set split: drawn"))).toBe(false);
    expect(other.find((line) => line.startsWith("arm h,"))).toContain(
      "; set split: not run: attestation absent: the head's plan-check takes an implementation task that no step attests"
    );
    expect(other.some((line) => line.startsWith("arm a,"))).toBe(false);
  });
});
