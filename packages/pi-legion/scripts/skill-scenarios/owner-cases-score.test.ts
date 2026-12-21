import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdirSync, readdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { DeploymentRole } from "./deployment-roles";
import { capturedAnswer, plansPath, repositoryParser, storedTextFor } from "./dispatch-fixtures";
import { LabelFeatures } from "./label-features-contracts";
import { ARMS, ownerCasesCaseName, QUESTION, runCasesOf, runPlans } from "./owner-cases";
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
  RUN_FEATURES_FIXTURE,
  UNLAUNCHED_ROLES_FEATURES_FIXTURE,
} from "./owner-cases-fixture";
import { itemsOf } from "./owner-cases-items";
import { ownerCasesPanels } from "./owner-cases-panels";
import { ownerCases, ownerCasesArmLines } from "./owner-cases-score";
import type { PlanTask } from "./plan-tasks";
import type { PartEnd } from "./run-files";
import { OWNER_CASES } from "./run-names";
import { clauseOf, planOf } from "./scored-run-fixtures";
import {
  type ApprovalPath,
  type BrokenPointer,
  type CellLine,
  type ClausePass,
  type DispatchCodeRefusal,
  type DispatchCodeRefusedWrite,
  type Judgment,
  type ParserBuilt,
  type PlanAnswer,
  type RefusedPlan,
  type RefusedWrite,
  RunRow,
  runPass,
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
  /** The record of a source head that holds sub-owners and whose label launches them. */
  const launched = LabelFeatures.parse(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE);
  /** The owner's plan, whose one task names a sub-owner and holds no steps. */
  const OWNED =
    '# Plan\n\n:::plan_task{#build owner="architect"}\nThe sub-owner plans the build.\n:::\n';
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

describe("the two panels", () => {
  const plan = planOf("implementer reviewer", "On Claude.");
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

describe("B3", () => {
  /** The tests' list of B3 (owner-cases-fixture.ts), which each process below reads in place of
   * the tests' default list: one case of the twelve, then the five cases of B3. */
  const B3_LIST = OwnerCases.parse(JSON.parse(readFileSync(OWNER_CASES_B3_FIXTURE, "utf8")));
  /** score.ts on the tests' list of B3 (scoreOn). */
  const { score, cellsOf } = scoreOn(OWNER_CASES_B3_FIXTURE);
  /** The cases of B3_LIST that `sets` holds, in its order. */
  const casesIn = (...sets: string[]) => B3_LIST.filter((each) => sets.includes(each.set));
  const roleCase = B3_LIST.find((each) => each.case === "infra1476b3");
  if (roleCase === undefined) throw new Error("the tests' list of B3 holds no infra1476b3");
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
});
