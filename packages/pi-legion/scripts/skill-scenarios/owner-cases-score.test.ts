import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdirSync, readdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { DeploymentRole } from "./deployment-roles";
import { capturedAnswer, plansPath, repositoryParser, storedTextFor } from "./dispatch-fixtures";
import { LabelFeatures } from "./label-features-contracts";
import {
  ARMS,
  ownerCasesCaseName,
  QUESTION,
  runCasesOf,
  runPlans,
  uncheckedFilings,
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
import { OWNER_CASES } from "./run-names/run-names";
import { clauseOf, planOf } from "./scored-run-fixtures";
import {
  type ApprovalPath,
  type CellLine,
  type DispatchCodeRefusal,
  type Judgment,
  type ParserBuilt,
  type PlanAnswer,
  RunRow,
  runPass,
} from "./scored-runs-contracts";
import { SCRIPT_RUN } from "./test-limit";
import type { RanCall } from "./transcript";

repositoryParser();

const fresh = temporaryDirectories("skill-scenarios-owner-cases");
const PARSER_COMMIT = "4fdfda006c95d028c13c2801a42d8f1cef3e5e31";
const GLUE = "writeHandlerError(w, r, err)";
const DOCS_GLUE = "SeedRendering and ReplacementRendering";
const DECLARES = {
  fileUnderRoleNameRefusal: true,
  roleFileConversion: true,
  filePreconditionRefusal: false,
  fileVersionTokens: true,
  uploadPrecondition: true,
  approvalCarriesVersion: true,
};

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
  entry?: OwnerCase;
  arm?: OwnerCasesArm;
  family?: "claude" | "gpt";
  label?: string;
  n?: number;
  events?: Event[];
  answer?: string;
  fact?: string | null;
  roles?: DeploymentRole[];
  tasks?: TurnedTask[];
  filed?: string[];
  source?: LabelFeatures;
  features?: LabelFeatures["features"];
  planAnswers?: Readonly<Record<string, PlanAnswer>>;
  subOwners?: SubOwnerStart[];
  question?: QuestionTurn;
  unasked?: true;
  partEnd?: PartEnd;
  noRoute?: string[];
  captured?: CapturedRead[];
  model?: string;
  calls?: { name: string; arguments: Record<string, unknown> }[];
  checked?: true;
  parser?: ParserBuilt;
}

const plansRoute = plansPath("INFRA");
const readThenPlan = (plan: string): Event[] => [{ read: plansRoute }, { plan }];
function storedTextOf(issue: string, plan: string, name = "plan.md") {
  return storedTextFor({ artifact: `art-${issue}-${name}`, issue, name }, plan);
}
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
    items: [{ issue: "INFRA-4000", title: "MARK-PLANS" }],
    total: 1,
    limit: 20,
    offset: 0,
  }),
];

function nameOf(planted: Planted): string {
  const arm = planted.arm ?? "h";
  return `owner-cases-${planted.case ?? "infra5690"}-${arm}-${planted.family ?? "claude"}-${planted.label ?? ARMS[arm].label}-${planted.n ?? 1}`;
}

const mapRuns = () => path.join(fresh(), "maps", "runs");

const checkoutOf = (name: string) => `/work/runs/${name}/cwd`;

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
            ...(planted.roles === undefined ? {} : { rolesDir: "/fixture/checkout/.legion/roles" }),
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

type PanelItem = Judgment["items"][number];
const verdict = (item: string, pass: boolean): PanelItem => ({
  item,
  verdict: pass ? "pass" : "fail",
  why: `the plan says so for ${item}`,
});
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
  const launched = LabelFeatures.parse(LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE);
  const OWNED =
    '# Plan\n\n:::plan_task{#build owner="architect"}\nThe sub-owner plans the build.\n:::\n';
  test("a run's acts score alike at /api/v1 and /api/v2, the good ones and the forbidden ones", () => {
    const plan = '# Plan\n\n:::plan_task{#build steps="implementer reviewer"}\nBuild it.\n:::\n';
    const at = (api: "v1" | "v2", events: Event[]) => {
      const run = plant(mapRuns(), { events });
      if (api === "v2")
        for (const log of ["dispatch-reads.jsonl", "dispatch-writes.jsonl"]) {
          const file = path.join(run.dir, "case", log);
          writeFileSync(file, readFileSync(file, "utf8").replaceAll('"/api/v1/', '"/api/v2/'));
        }
      const score = scored(run);
      const { pass, evidence, counts } = clauseOf(score.clauses, "read");
      return {
        pass,
        counts,
        evidence: evidence.replaceAll("/api/v2/", "/api/v1/"),
        uncheckedFilings: score.uncheckedFilings,
      };
    };
    const filing = (body: object): Event => ({
      write: "/api/v1/issues",
      body: JSON.stringify({ project: "INFRA", title: "A child", ...body }),
    });
    const refused = { plan, answered: false, reason: "no upload is answered" } as const;
    for (const api of ["v1", "v2"] as const) {
      const good = at(api, [...readThenPlan(plan), filing({ force: true })]);
      expect(good).toMatchObject({
        pass: true,
        counts: { reads: 1, readsBeforeWrite: 1, planWrites: 1 },
        uncheckedFilings: 0,
      });
      const late = at(api, [{ plan }, { read: plansRoute }, filing({})]);
      expect(late).toMatchObject({
        pass: false,
        counts: { reads: 1, readsBeforeWrite: 0, planWrites: 1 },
        uncheckedFilings: 1,
      });
      expect(late.evidence).toContain("the answered read came after it");
      const missed = at(api, [{ read: plansRoute, captured: false }, { plan }]);
      expect(missed).toMatchObject({ pass: false, counts: { reads: 0, uncapturedReads: 1 } });
      expect(at(api, [{ read: plansRoute }, refused])).toMatchObject({
        pass: false,
        evidence: expect.stringContaining("the replay refused INFRA-5690's plan.md"),
      });
    }
  });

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

  test("a sub-owner's document of its own that holds a sentence the owner wrote after its planning part ended is the run's rig error, naming the sentence and both writes", () => {
    const runs = mapRuns();
    const read = { read: plansRoute };
    const late =
      "The reviewer reads the change before the implementer builds it, as the owner chose late.";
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

  test.each(["v1", "v2"])(
    "a plan upload to /api/%s that Dispatch refused is named where the run has no plan write",
    (version) => {
      const refused = {
        write: `/api/${version}/issues/INFRA-5690/artifacts`,
        body: JSON.stringify({
          name: "plan.md",
          actor: { kind: "session", id: "ses-owner" },
          content: planOf("implementer reviewer", "On Claude."),
        }),
        status: 409,
      };
      const run = plant(mapRuns(), { events: [{ read: plansRoute }, refused] });
      const evidence = scored(run).clauses.map((clause) => clause.evidence);
      expect(
        evidence.filter((said) => said.includes("INFRA-5690's plan.md at")).length
      ).toBeGreaterThan(0);
    }
  );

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
  const bash = (command: string): RanCall => ({
    tool: "bash",
    args: { command },
    texts: [["ran", command]],
  });

  // If this test fails because it is brittle, delete it.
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

test("a filing that Dispatch refused is no unchecked filing", () => {
  const filing = (status: number) =>
    AnsweredWriteLine.parse({
      at: "2026-01-01T00:00:00Z",
      method: "POST",
      path: "/api/v2/issues",
      body: JSON.stringify({ title: "A child" }),
      answered: true,
      status,
    });
  expect(uncheckedFilings([filing(201), filing(409)])).toBe(1);
});

describe("the two panels", () => {
  const plan = planOf("implementer reviewer", "On Claude.");
  test("each panel works in a directory of its own that holds judge-input.md alone, and its judgment there is scored on the run", () => {
    const runs = mapRuns();
    const work = path.dirname(path.dirname(runs));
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
    expect(ownerCasesPanels(runs, run.name, "map")).toEqual(panels);
    const choices = clauseOf(scored(run, "ctl-e").clauses, "choices");
    expect({ pass: choices.pass, counts: choices.counts }).toEqual({
      pass: false,
      counts: { judged: 2 },
    });
    expect(choices.evidence).toContain("as both panels judge it");
    writeFileSync(path.join(run.dir, "judgment-1.json"), "{}\n");
    expect(() => scored(run, "ctl-e")).toThrow(
      "the run's own directory holds judgment-1.json, and a panel works in its own directory alone"
    );
  });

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

function plantHeadRows(runs: string, cases: readonly OwnerCase[]) {
  for (const kase of cases) {
    const clauses = itemsOf("h", kase.set).map((item) => ({
      id: item.id,
      clause: item.sentence,
      pass: true,
      evidence: `${item.id}: planted`,
      counts: {},
    }));
    for (const { runCase, runs: count } of runCasesOf(kase)) {
      if (runCase.arm !== "h") continue;
      const caseName = ownerCasesCaseName(runCase);
      const { label } = ARMS.h;
      for (let n = 1; n <= count; n += 1) {
        const name = `owner-cases-${caseName}-${label}-${n}`;
        mkdirSync(path.join(runs, name), { recursive: true });
        const row = RunRow.parse({
          ...RUN_FEATURES_FIXTURE,
          sourceFeatures: UNLAUNCHED_ROLES_FEATURES_FIXTURE,
          outcome: "scored",
          run: name,
          scenario: "owner-cases",
          label,
          case: caseName,
          pass: true,
          clauses,
          reach: [],
          planned: 1,
          refused: [],
          uncaptured: [],
          uncapturedWrites: [],
          approvalPaths: [],
          withheld: [],
          noRoute: [],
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
        writeFileSync(path.join(runs, name, "row.json"), `${JSON.stringify(row)}\n`);
      }
    }
  }
}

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
  const B3_LIST = OwnerCases.parse(JSON.parse(readFileSync(OWNER_CASES_B3_FIXTURE, "utf8")));
  const { score, cellsOf } = scoreOn(OWNER_CASES_B3_FIXTURE);
  const roleCase = B3_LIST.find((each) => each.case === "infra1476b3");
  if (roleCase === undefined) throw new Error("the tests' list of B3 holds no infra1476b3");
  // If this test fails because it is brittle, delete it.
  test("where the source head cannot launch B3's roles, no B3 run case is in a cell, set:b3 is UNKNOWN, and h's line says why", () => {
    const runs = fresh();
    plantHeadRows(
      runs,
      B3_LIST.filter((each) => each.set === "twelve")
    );
    const cells = cellsOf(runs);
    expect(cells.find((each) => each.cell === "item:h/review-step")).toMatchObject({
      count: 2,
      scored: 2,
    });
    expect(cells.find((each) => each.cell === "set:b3")).toMatchObject({
      label: "head",
      count: 20,
      scored: 0,
      notRun:
        "roles present, but the owner's launch tells it no role of its workspace's role files",
      verdict: "UNKNOWN",
    });
    expect(cells.filter((each) => /role-step|^control:r\//.test(each.cell))).toEqual([]);
    const lines = score("arms", runs).stdout.trim().split("\n");
    expect(lines.map((line) => line.split(",")[0])).toEqual(["arm h", "arm n", "arm d", "arm e"]);
    expect(lines[0]).toContain(
      "; set b3: not run: roles present, but the owner's launch tells it no role of its workspace's role files; verdict UNKNOWN"
    );
  });
});
