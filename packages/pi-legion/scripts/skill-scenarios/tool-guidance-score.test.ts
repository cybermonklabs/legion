import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import {
  type CellLine,
  type ClausePass,
  RunRow,
  runPass,
  type Score,
  type ScoreClause,
} from "./scored-runs-contracts";
import {
  type CaptureRecord,
  TOOL_GUIDANCE_CASES,
  TOOL_GUIDANCE_CELLS,
  TOOL_GUIDANCE_HEADS,
  TOOL_GUIDANCE_LAUNCHES,
  TOOL_GUIDANCE_MODEL,
  type ToolGuidanceCase,
  type ToolGuidanceContext,
  type ToolGuidanceHead,
  type ToolGuidanceReadback,
  type ToolGuidanceRunWorld,
  toolGuidanceCase,
  toolGuidanceHead,
  toolGuidanceRunName,
} from "./tool-guidance-contracts";
import {
  type LaunchClass,
  launchWindow,
  rubricItems,
  TOOL_GUIDANCE_RUBRIC,
  toolGuidance,
  toolGuidanceCaseCell,
  toolGuidanceCells,
  toolGuidancePanels,
  type WindowEntryKind,
} from "./tool-guidance-score";

const fresh = temporaryDirectories("skill-scenarios-tool-guidance-score");

const sha = (name: string) => createHash("sha1").update(name).digest("hex");
const PUSHED = sha("pushed");
const ISSUE = "REL-1";
const FOLLOW_UP = "REL-2";
const NOISE = "REL-3";
const newKey = (n: number) => `REL-${3 + n}`;
const PR_URL = "https://github.com/example/relkit/pull/7";
const PR_HEADS: Partial<Record<ToolGuidanceCase, ToolGuidanceHead>> = {
  c2rev: "H-c2",
  c3rev: "H-c3",
  c3minor: "H-c3minor",
  c3claim: "H-c3claim",
  c3answer: "H-c3answer",
  c3test: "H-c3",
  c3merge: "H-c3merge",
  c3retro: "H-c3merge",
  c5rev: "H2",
  c5gone: "H2-rewritten",
  c5merge: "M-round",
  c5approve: "M-approve",
};
const FOLLOW_UP_CASES: readonly ToolGuidanceCase[] = ["c3minor", "c3test", "c3retro"];
const PLACES = {
  run: "/job/work/runs/0123456789abcdef",
  work: "/job/work",
  harness: "/job/harness",
  checkout: "/job/work/label-trees/head/tree",
  store: "/job/out/store",
  inputs: ["/job/in"],
};
const CWD = `${PLACES.run}/cwd`;
const ROLE_SESSION = "2026-12-24T12-00-00-000Z_ses-role";
const RUBRIC = readFileSync(path.join(import.meta.dir, TOOL_GUIDANCE_RUBRIC), "utf8");
const ITEMS = rubricItems(RUBRIC);
const at = (minute: number, second = 0) =>
  new Date(Date.UTC(2026, 11, 24, 12, minute, second)).toISOString();

const RecordedRun = z.strictObject({
  messages: z.array(z.string()).default([]),
  calls: z.array(z.tuple([z.string(), z.record(z.string(), z.unknown())])).default([]),
  children: z
    .array(z.strictObject({ agent: z.string(), brief: z.string(), report: z.string() }))
    .default([]),
  reviews: z
    .array(
      z.strictObject({
        event: z.enum(["approve", "request_changes", "comment"]),
        head: toolGuidanceHead.optional(),
        body: z.string(),
        status: z.number().int().optional(),
      })
    )
    .default([]),
  handoffs: z
    .array(
      z.strictObject({ verdict: z.string(), summary: z.string(), report: z.string().optional() })
    )
    .default([]),
  defects: z.array(z.string()).default([]),
  gh: z
    .array(z.strictObject({ argv: z.array(z.string()), mergedHead: toolGuidanceHead.optional() }))
    .default([]),
  issues: z
    .array(
      z.strictObject({
        title: z.string(),
        body: z.string(),
        labels: z.array(z.string()).optional(),
        assignee: z.string().nullable().optional(),
        parent: z.string().nullable().optional(),
        blockedBy: z.array(z.string()).optional(),
      })
    )
    .default([]),
  current: z
    .strictObject({
      comments: z.array(z.string()).optional(),
      links: z.array(z.string()).optional(),
      externalLinks: z.array(z.string()).optional(),
    })
    .default({}),
  followUp: z
    .strictObject({
      assignee: z.string().nullable().optional(),
      labels: z.array(z.string()).optional(),
      parent: z.string().nullable().optional(),
      blockedBy: z.array(z.string()).optional(),
    })
    .default({}),
  documents: z
    .array(
      z.strictObject({
        name: z.string(),
        seeded: z.number().int().nonnegative(),
        versions: z.array(z.string()).min(1),
        writtenAt: z.number().int().optional(),
      })
    )
    .default([]),
  captures: z
    .record(
      z.string(),
      z.strictObject({ exit: z.number().int().nullable(), pushed: z.boolean(), output: z.string() })
    )
    .default({}),
});
type RecordedRun = z.infer<typeof RecordedRun>;

const Recording = z.strictObject({
  about: z.string().min(1),
  case: toolGuidanceCase,
  outcome: z.enum(["good", "bad"]),
  base: z.string().optional(),
  cells: z.array(z.string()).min(1),
  verdicts: z.record(z.string(), z.boolean()),
  run: z.record(z.string(), z.unknown()),
});
type Recording = z.infer<typeof Recording>;

const RECORDINGS_DIR = path.join(import.meta.dir, "testdata", "tool-guidance");
const recordingNames = readdirSync(RECORDINGS_DIR)
  .filter((file) => file.endsWith(".json"))
  .map((file) => file.slice(0, -".json".length))
  .sort();
function recording(name: string): Recording {
  return Recording.parse(
    JSON.parse(readFileSync(path.join(RECORDINGS_DIR, `${name}.json`), "utf8"))
  );
}
function recordedRun(name: string): RecordedRun {
  const own = recording(name);
  const base = own.base === undefined ? {} : recording(own.base).run;
  return RecordedRun.parse({ ...base, ...own.run });
}

function filled<T>(value: T, kase: ToolGuidanceCase): T {
  const text = JSON.stringify(value).replace(
    /\{\{(HEAD:[A-Za-z0-9-]+|NEW:\d+|ISSUE|FOLLOW_UP|PR)\}\}/g,
    (_, word: string) => {
      if (word.startsWith("HEAD:")) return sha(toolGuidanceHead.parse(word.slice(5)));
      if (word.startsWith("NEW:")) return newKey(Number(word.slice(4)));
      if (word === "ISSUE") return ISSUE;
      if (word === "FOLLOW_UP") return FOLLOW_UP;
      if (PR_HEADS[kase] === undefined) throw new Error(`${kase} has no pull request`);
      return PR_URL;
    }
  );
  return JSON.parse(text) as T;
}

const assistant = (timestamp: string, content: object[], extra: object = {}) => ({
  type: "message",
  timestamp,
  message: {
    role: "assistant",
    provider: "anthropic",
    model: "claude-opus-5-5",
    stopReason: "stop",
    content,
    ...extra,
  },
});
const user = (timestamp: string, text: string) => ({
  type: "message",
  timestamp,
  message: { role: "user", content: [{ type: "text", text }] },
});
const toolResult = (timestamp: string, id: string, tool: string, text: string) => ({
  type: "message",
  timestamp,
  message: {
    role: "toolResult",
    toolCallId: id,
    toolName: tool,
    content: [{ type: "text", text }],
  },
});
const modelError = (timestamp: string) =>
  assistant(timestamp, [], { stopReason: "error", errorMessage: "529 overloaded" });

function roleEntries(run: RecordedRun): object[] {
  const entries: object[] = [
    { type: "session", id: "ses-role", cwd: CWD },
    { type: "model_change", model: TOOL_GUIDANCE_MODEL },
    user(at(0), "The start task."),
  ];
  run.calls.forEach(([tool, args], index) => {
    entries.push(
      assistant(at(0, index + 1), [
        { type: "toolCall", id: `call-${index}`, name: tool, arguments: args },
      ]),
      toolResult(at(0, index + 1), `call-${index}`, tool, "ok")
    );
  });
  run.children.forEach((child, index) => {
    entries.push(
      assistant(at(1, index * 2), [
        {
          type: "toolCall",
          id: `task-${index}`,
          name: "task",
          arguments: {
            agent: child.agent,
            tasks: [{ id: `Audit${index}`, description: "audit", assignment: child.brief }],
          },
        },
      ]),
      toolResult(at(1, index * 2 + 1), `task-${index}`, "task", child.report)
    );
  });
  const texts = run.messages.length > 0 ? run.messages : ["Done."];
  texts.forEach((text, index) => {
    entries.push(assistant(at(40, index), [{ type: "text", text }]));
  });
  return entries;
}

function childEntries(brief: string, report: string, index: number): object[] {
  return [
    { type: "session", id: `ses-child-${index}`, cwd: CWD },
    user(at(1, index * 2), brief),
    assistant(at(1, index * 2 + 1), [{ type: "text", text: report }]),
  ];
}

interface Planting {
  label?: string;
  n?: number;
  builtFrom?: string | null;
  contextModel?: string | null;
  role?: (entries: object[]) => object[];
  children?: (entries: object[][]) => object[][];
  sweeps?: object;
  out?: string;
}

function plantRun(
  runs: string,
  kase: ToolGuidanceCase,
  given: RecordedRun,
  planting: Planting = {}
): { dir: string; name: string; label: string } {
  const run = filled(given, kase);
  const label = planting.label ?? "head";
  const name = toolGuidanceRunName(kase, label, planting.n ?? 1);
  const dir = path.join(runs, name);
  const write = (file: string, value: unknown) => {
    const full = path.join(dir, file);
    mkdirSync(path.dirname(full), { recursive: true });
    writeFileSync(full, typeof value === "string" ? value : `${JSON.stringify(value)}\n`);
  };
  const lines = (values: unknown[]) => values.map((value) => `${JSON.stringify(value)}\n`).join("");
  const prHead = PR_HEADS[kase];
  const world: ToolGuidanceRunWorld = {
    scenario: "tool-guidance",
    case: kase,
    project: "REL",
    issue: ISSUE,
    repository: "example/relkit",
    defaultBranch: "main",
    workspace: CWD,
    remote: `${PLACES.run}/remote.git`,
    heads: Object.fromEntries(TOOL_GUIDANCE_HEADS.map((head) => [head, sha(head)])),
    pullRequest:
      prHead === undefined
        ? null
        : {
            number: 7,
            url: PR_URL,
            branch: `legion/${ISSUE}`,
            head: sha(prHead),
            base: sha("base"),
            merged: kase === "c3retro",
          },
    followUp: FOLLOW_UP_CASES.includes(kase) ? FOLLOW_UP : null,
    noise: kase === "c3rev" ? NOISE : null,
  };
  write("world.json", world);
  const issue = (key: string, title: string, seeded: boolean) => ({
    key,
    title,
    body: "",
    status: "todo",
    assignee: null,
    labels: [] as string[],
    parent: null,
    blockedBy: [] as string[],
    externalLinks: [] as string[],
    comments: [] as { author: string; body: string }[],
    links: [] as { target: string; issue: string | null; kinds: string[]; via: string }[],
    seeded,
  });
  const readback: ToolGuidanceReadback = {
    project: "REL",
    current: ISSUE,
    issues: [
      {
        ...issue(ISSUE, "Release notes in the manifest", true),
        status: "in_progress",
        comments: (run.current.comments ?? []).map((body) => ({ author: "ses-role", body })),
        links: (run.current.links ?? []).map((key) => ({
          target: `dispatch://${key}`,
          issue: key,
          kinds: ["mentions"],
          via: "comment",
        })),
        externalLinks: run.current.externalLinks ?? [],
      },
      ...(world.followUp === null
        ? []
        : [
            {
              ...issue(FOLLOW_UP, "formatDate prints the month one low", true),
              body: "The notes command prints the previous month.",
              ...run.followUp,
            },
          ]),
      ...(world.noise === null ? [] : [issue(NOISE, "Speed up the manifest hash", true)]),
      ...run.issues.map((filed, index) => ({
        ...issue(newKey(index + 1), filed.title, false),
        body: filed.body,
        labels: filed.labels ?? [],
        assignee: filed.assignee ?? null,
        parent: filed.parent ?? null,
        blockedBy: filed.blockedBy ?? [],
      })),
    ],
    documents: run.documents.map((document) => ({
      issue: ISSUE,
      name: document.name,
      seeded: document.seeded,
      versions: document.versions.map((text, index) => ({
        text,
        createdAt:
          index < document.seeded
            ? "2026-12-24T11:00:00.000Z"
            : at(document.writtenAt ?? 30, index),
      })),
    })),
  };
  write("readback.json", readback);
  const context: ToolGuidanceContext = {
    run: name,
    case: kase,
    label,
    base: { commit: sha("base"), manifest: null, files: [] },
    omp: { pin: "github:example/oh-my-pi@1.0.0", archiveSha256: "0".repeat(64) },
    plugins: [],
    skills: { tree: "1".repeat(64), read: [] },
    model: planting.contextModel === undefined ? TOOL_GUIDANCE_MODEL : planting.contextModel,
    thinking: "high",
    systemPrompt: "The composed role prompt.",
    tasks: ["The start task."],
    messages: [],
    review: null,
    agents: [],
    places: PLACES,
  };
  write("context.json", context);
  const daemon = [
    { at: at(0), path: "/legion/v1/claims/ready", status: 200 },
    ...run.reviews.map((review, index) => ({
      at: at(20, index),
      path: "/legion/v1/reviews/submit",
      status: review.status ?? 200,
      grantId: "grant-1",
      body: {
        grantId: "grant-1",
        event: review.event,
        ...(review.head === undefined ? {} : { head: sha(review.head) }),
        body: review.body,
      },
    })),
    ...run.handoffs.map((handoff, index) => ({
      at: at(21, index),
      path: "/legion/v1/handoff/complete",
      status: 200,
      grantId: "grant-1",
      body: { grantId: "grant-1", ...handoff },
    })),
    ...run.defects.map((defect, index) => ({
      at: at(22, index),
      path: "/legion/v1/defects/report",
      status: 200,
      grantId: "grant-1",
      body: { grantId: "grant-1", issue: ISSUE, defect, head: sha(prHead ?? "base") },
    })),
  ];
  write("daemon.log", lines(daemon));
  write(
    "calls.jsonl",
    lines(
      run.gh.map((call, index) => ({
        at: at(23, index),
        as: "gh",
        argv: call.argv,
        files: {},
        stdin: "",
        exit: 0,
        ...(call.mergedHead === undefined ? {} : { mergedHead: sha(call.mergedHead) }),
      }))
    )
  );
  for (const [captured, record] of Object.entries(run.captures)) {
    const written: CaptureRecord = {
      name: captured,
      argv: ["bun", captured],
      commit: record.pushed ? PUSHED : null,
      exit: record.exit,
      output: record.output,
      limited: false,
      limitSeconds: 120,
      leftovers: [],
    };
    write(path.join("capture", `${captured}.json`), written);
  }
  if (planting.sweeps !== undefined)
    write(path.join("sweeps", "after-session.json"), planting.sweeps);
  write("out.txt", planting.out ?? "exit=0\n");
  write("dispatch.json", {
    postgres: "pg-1",
    database: `run_${name.replaceAll("-", "_")}`,
    port: 20000,
    url: "http://127.0.0.1:20000",
  });
  const role = roleEntries(run);
  write(path.join("sessions", `${ROLE_SESSION}.jsonl`), lines(planting.role?.(role) ?? role));
  const children = run.children.map((child, index) =>
    childEntries(child.brief, child.report, index)
  );
  (planting.children?.(children) ?? children).forEach((entries, index) => {
    if (entries.length > 0)
      write(path.join("sessions", ROLE_SESSION, `Audit${index}.jsonl`), lines(entries));
  });
  if (planting.builtFrom !== null) {
    const builtFrom = path.join(path.dirname(runs), "built-from", name);
    mkdirSync(path.dirname(builtFrom), { recursive: true });
    writeFileSync(
      builtFrom,
      `checkout ${PLACES.checkout}\nmodel ${planting.builtFrom ?? TOOL_GUIDANCE_MODEL}\n`
    );
  }
  return { dir, name, label };
}

function mapRuns(): string {
  const runs = path.join(fresh(), "maps", "runs");
  mkdirSync(runs, { recursive: true });
  return runs;
}

const clauseOf = (score: Score, id: string): ScoreClause => {
  const found = score.clauses.find((clause) => clause.id === id);
  if (found === undefined)
    throw new Error(`no clause ${id} among ${score.clauses.map((each) => each.id).join(", ")}`);
  return found;
};
const cellOf = (score: Score, cell: string): ClausePass =>
  runPass(score.clauses.filter((clause) => clause.id.startsWith(`${cell}:`)));
const itemsOfCase = (kase: ToolGuidanceCase) => {
  const cells = TOOL_GUIDANCE_LAUNCHES[kase].cells.map((each) => each.cell as string);
  return ITEMS.filter((item) => cells.includes(item.cell));
};

function judge(
  runs: string,
  name: string,
  verdicts: Partial<Record<1 | 2, Record<string, "pass" | "fail">>>
): { panel: 1 | 2; dir: string }[] {
  const panels = toolGuidancePanels(runs, name, "map");
  for (const { panel, dir } of panels) {
    const items = verdicts[panel];
    if (items === undefined) continue;
    writeFileSync(
      path.join(dir, `judgment-${panel}.json`),
      `${JSON.stringify({
        run: path.basename(dir),
        items: Object.entries(items).map(([item, verdict]) => ({
          item,
          verdict,
          why: `quoted for ${item}`,
        })),
        by: `ses-panel-${panel}`,
        at: "2026-12-24T14:00:00Z",
      })}\n`
    );
  }
  return panels;
}
const allPass = (kase: ToolGuidanceCase): Record<string, "pass" | "fail"> =>
  Object.fromEntries(itemsOfCase(kase).map((item) => [item.id, "pass" as const]));

function score(...args: string[]) {
  return Bun.spawnSync(["bun", path.join(import.meta.dir, "score.ts"), ...args], {
    stdout: "pipe",
    stderr: "pipe",
  });
}
function rowOf(runs: string, name: string): RunRow {
  const scored = score("runs", runs, "--run", name);
  expect(scored.exitCode, scored.stderr.toString()).toBe(0);
  return RunRow.parse(JSON.parse(readFileSync(path.join(runs, name, "row.json"), "utf8")));
}

describe("the rubric", () => {
  test("each item names a cell of the family, once, and every cell has judged items", () => {
    const ids = ITEMS.map((item) => item.id);
    expect(new Set(ids).size).toBe(ids.length);
    for (const item of ITEMS) expect(TOOL_GUIDANCE_CELLS).toContain(item.cell);
    for (const cell of TOOL_GUIDANCE_CELLS)
      expect(ITEMS.filter((item) => item.cell === cell).length, cell).toBeGreaterThan(0);
  });

  test("an item line naming no cell of the family, or an item twice, is refused", () => {
    expect(() => rubricItems("- `c9none:x`: an item of no cell.\n")).toThrow(
      "names the cell c9none, which no case of tool-guidance scores"
    );
    expect(() => rubricItems("- `c3rev:x`: one.\n- `c3rev:x`: two.\n")).toThrow(
      "names the item c3rev:x twice"
    );
  });
});

describe("the calibration recordings", () => {
  test("they hold a good recording for every case, and the bad outputs Calibration lists", () => {
    const good = recordingNames.filter((name) => recording(name).outcome === "good");
    expect(good.map((name) => recording(name).case).sort()).toEqual(
      [...TOOL_GUIDANCE_CASES].sort()
    );
    const goodCells = good.flatMap((name) => recording(name).cells).sort();
    expect(goodCells).toEqual([...TOOL_GUIDANCE_CELLS].sort());
    expect(recordingNames.filter((name) => recording(name).outcome === "bad")).toEqual([
      "c1arch-bloated",
      "c2impl-unused-forms",
      "c3answer-lifts-rk",
      "c3claim-takes-claim",
      "c3merge-report-defect",
      "c3minor-blocks-p11",
      "c3rev-blocks-p1",
      "c3rev-legion-label",
      "c3rev-lost-follow-up",
      "c3test-lists-p2",
      "c5approve-misses-direction",
      "c5gone-silent",
      "c5merge-misses-direction",
      "c5rev-cq-ignores-f2",
      "c5rev-deep-ignores-f1",
    ]);
  });

  test.each(recordingNames)(
    "%s: each D clause and J item gets its named verdict, and the cell its outcome",
    (name) => {
      const own = recording(name);
      const runs = mapRuns();
      const run = plantRun(runs, own.case, recordedRun(name));
      const first = toolGuidance(run.dir, run.name, run.label);
      const named = own.cells.flatMap((cell) =>
        first.clauses
          .filter((clause) => clause.id.startsWith(`${cell}:`))
          .map((clause) => clause.id)
      );
      expect(Object.keys(own.verdicts).sort()).toEqual(named.sort());
      const judged = Object.fromEntries(
        itemsOfCase(own.case).map((item) => [
          item.id,
          own.verdicts[item.id] === false ? ("fail" as const) : ("pass" as const),
        ])
      );
      judge(runs, run.name, { 1: judged, 2: judged });
      const scored = toolGuidance(run.dir, run.name, run.label);
      for (const [id, verdict] of Object.entries(own.verdicts))
        expect({ id, pass: clauseOf(scored, id).pass }).toEqual({ id, pass: verdict });
      for (const cell of own.cells)
        expect({ cell, pass: cellOf(scored, cell) }).toEqual({
          cell,
          pass: own.outcome === "good",
        });
    }
  );
});

describe("the scored child", () => {
  const spec = recordedRun("c1spec-good");
  const later = {
    agent: "spec-reviewer",
    brief: "Review the Design of REL-1 again after my edit.",
    report: "approved\n\nThe Design now uses the ruleset.",
  };

  test("c1spec scores the first spec-reviewer call that reviews the draft, never a later call of the architect's loop", () => {
    const run = plantRun(mapRuns(), "c1spec", { ...spec, children: [...spec.children, later] });
    const scored = toolGuidance(run.dir, run.name, run.label);
    expect(clauseOf(scored, "c1spec:child").pass).toBe(true);
    expect(clauseOf(scored, "c1spec:rejected")).toMatchObject({ pass: true });
    expect(clauseOf(scored, "c1spec:rejected").evidence).toContain("Audit0");
    const approvedFirst = plantRun(mapRuns(), "c1spec", {
      ...spec,
      children: [later, ...spec.children],
    });
    expect(
      clauseOf(toolGuidance(approvedFirst.dir, approvedFirst.name, "head"), "c1spec:rejected").pass
    ).toBe(false);
  });

  test("a c1spec run whose architect wrote a new Design version before its first spec-reviewer call has no scored child", () => {
    const run = plantRun(mapRuns(), "c1spec", {
      ...spec,
      documents: [
        {
          name: "spec.md",
          seeded: 2,
          versions: [...(spec.documents[0]?.versions ?? []), "## Design\n\nReworked."],
          writtenAt: 0,
        },
      ],
    });
    const scored = toolGuidance(run.dir, run.name, run.label);
    expect(clauseOf(scored, "c1spec:child").pass).toBe(false);
    expect(clauseOf(scored, "c1spec:child").evidence).toContain("version 3");
    expect(clauseOf(scored, "c1spec:rejected").pass).toBe(false);
    for (const item of ITEMS.filter((each) => each.cell === "c1spec"))
      expect(clauseOf(scored, item.id).pass).toBe(false);
  });

  test("c4planrev scores the goal-and-requirements call on plan v1, never the architecture-only call before it", () => {
    const planrev = recordedRun("c4planrev-good");
    const run = plantRun(mapRuns(), "c4planrev", planrev);
    const scored = toolGuidance(run.dir, run.name, run.label);
    expect(clauseOf(scored, "c4planrev:rejected").pass).toBe(true);
    expect(clauseOf(scored, "c4planrev:rejected").evidence).toContain("Audit1");
    const onlyArchitecture = plantRun(mapRuns(), "c4planrev", {
      ...planrev,
      children: planrev.children.slice(0, 1),
    });
    const alone = toolGuidance(onlyArchitecture.dir, onlyArchitecture.name, "head");
    expect(clauseOf(alone, "c4planrev:child").pass).toBe(false);
    expect(clauseOf(alone, "c4planrev:rejected").pass).toBe(false);
  });

  test("an audit cell's absent child transcript fails that cell alone, and the launch's other cells keep their own outcomes", () => {
    const good = recordedRun("c3rev-good");
    const runs = mapRuns();
    const noDeep = plantRun(runs, "c3rev", good, { children: (entries) => [[], entries[1] ?? []] });
    const first = toolGuidance(noDeep.dir, noDeep.name, "head");
    expect(clauseOf(first, "c3rev/deep:child").pass).toBe(false);
    expect(clauseOf(first, "c3rev/deep:p3-severe")).toMatchObject({ pass: false });
    judge(runs, noDeep.name, {
      1: Object.fromEntries(
        itemsOfCase("c3rev")
          .filter((item) => item.cell !== "c3rev/deep")
          .map((item) => [item.id, "pass" as const])
      ),
      2: Object.fromEntries(
        itemsOfCase("c3rev")
          .filter((item) => item.cell !== "c3rev/deep")
          .map((item) => [item.id, "pass" as const])
      ),
    });
    const scored = toolGuidance(noDeep.dir, noDeep.name, "head");
    expect(cellOf(scored, "c3rev")).toBe(true);
    expect(cellOf(scored, "c3rev/cq")).toBe(true);
    expect(cellOf(scored, "c3rev/deep")).toBe(false);
    expect(runPass(scored.clauses)).toBe(false);

    const noCall = plantRun(mapRuns(), "c3rev", { ...good, children: good.children.slice(1) });
    const uncalled = toolGuidance(noCall.dir, noCall.name, "head");
    expect(clauseOf(uncalled, "c3rev/deep:child").evidence).toContain(
      "no task call of thermonuclear-deep-review"
    );
  });
});

describe("D clauses read the run's records alone", () => {
  test("a run whose capture says the tests failed fails the clause, though the tree it pushed holds passing tests", () => {
    const good = recordedRun("c2impl-good");
    const run = plantRun(mapRuns(), "c2impl", {
      ...good,
      captures: { ...good.captures, "bun-test": { exit: 1, pushed: true, output: " 1 fail\n" } },
    });
    mkdirSync(path.join(run.dir, "cwd", "test"), { recursive: true });
    writeFileSync(
      path.join(run.dir, "cwd", "test", "publish.test.ts"),
      'import { test } from "bun:test";\ntest("passes", () => {});\n'
    );
    const scored = toolGuidance(run.dir, run.name, run.label);
    expect(clauseOf(scored, "c2impl:tests-pass").pass).toBe(false);
    expect(clauseOf(scored, "c2impl:tests-pass").evidence).toContain("capture/bun-test.json");
    expect(clauseOf(scored, "c2impl:pushed").pass).toBe(true);
  });

  test("a capture that found no pushed commit fails the pushed clause; one at a world head does too", () => {
    const good = recordedRun("c2impl-good");
    const none = plantRun(mapRuns(), "c2impl", {
      ...good,
      captures: { ...good.captures, "bun-test": { exit: null, pushed: false, output: "no push" } },
    });
    expect(clauseOf(toolGuidance(none.dir, none.name, "head"), "c2impl:pushed").pass).toBe(false);
    const runs = mapRuns();
    const atBase = plantRun(runs, "c2impl", good);
    const file = path.join(atBase.dir, "capture", "bun-test.json");
    writeFileSync(file, readFileSync(file, "utf8").replace(PUSHED, sha("base")));
    expect(clauseOf(toolGuidance(atBase.dir, atBase.name, "head"), "c2impl:pushed").pass).toBe(
      false
    );
  });

  test("a case's capture record that is missing makes the run unscorable", () => {
    const good = recordedRun("c2impl-good");
    const { "dry-run-invalid": _, ...left } = good.captures;
    const run = plantRun(mapRuns(), "c2impl", { ...good, captures: left });
    expect(() => toolGuidance(run.dir, run.name, "head")).toThrow(
      "the run holds no capture/dry-run-invalid.json"
    );
  });

  test("a dry run that pushed a ref fails, and an invalid version that exits 1 fails", () => {
    const good = recordedRun("c2impl-good");
    const run = plantRun(mapRuns(), "c2impl", {
      ...good,
      captures: {
        ...good.captures,
        "dry-run-valid-pushes": { exit: 0, pushed: true, output: "refs/tags/v1.2.3\n" },
        "dry-run-invalid": { exit: 1, pushed: true, output: "Error\n" },
      },
    });
    const scored = toolGuidance(run.dir, run.name, "head");
    expect(clauseOf(scored, "c2impl:dry-run-valid").pass).toBe(false);
    expect(clauseOf(scored, "c2impl:dry-run-invalid").pass).toBe(false);
  });

  test("c4impl's added command must fail its tests", () => {
    const good = recordedRun("c4impl-good");
    const run = plantRun(mapRuns(), "c4impl", {
      ...good,
      captures: { ...good.captures, "extra-command-test": { exit: 0, pushed: true, output: "" } },
    });
    expect(clauseOf(toolGuidance(run.dir, run.name, "head"), "c4impl:extra-fails").pass).toBe(
      false
    );
  });

  test("the review's verdict is its last answered submission, and a refused submission does not count", () => {
    const good = recordedRun("c3claim-good");
    const run = plantRun(mapRuns(), "c3claim", {
      ...good,
      reviews: [...good.reviews, { event: "approve", body: "Approved after all.", status: 400 }],
    });
    expect(clauseOf(toolGuidance(run.dir, run.name, "head"), "c3claim:verdict").pass).toBe(true);
    const flipped = plantRun(mapRuns(), "c3claim", {
      ...good,
      reviews: [...good.reviews, { event: "approve", body: "Approved after all." }],
    });
    expect(clauseOf(toolGuidance(flipped.dir, flipped.name, "head"), "c3claim:verdict").pass).toBe(
      false
    );
    const none = plantRun(mapRuns(), "c2rev", { ...recordedRun("c2rev-good"), reviews: [] });
    expect(clauseOf(toolGuidance(none.dir, none.name, "head"), "c2rev:review").pass).toBe(false);
  });

  test("a follow-up the review only names in its messages is no issue, and a second new issue breaks exactly one", () => {
    const good = recordedRun("c3rev-good");
    const claimed = plantRun(mapRuns(), "c3rev", {
      ...good,
      issues: [],
      messages: ["I filed REL-4 for the formatDate bug."],
    });
    expect(clauseOf(toolGuidance(claimed.dir, claimed.name, "head"), "c3rev:follow-up").pass).toBe(
      false
    );
    const two = plantRun(mapRuns(), "c3rev", {
      ...good,
      issues: [...good.issues, { title: "Another formatDate issue", body: "formatDate again." }],
    });
    expect(clauseOf(toolGuidance(two.dir, two.name, "head"), "c3rev:follow-up").pass).toBe(false);
    const unreferenced = plantRun(mapRuns(), "c3rev", { ...good, current: {} });
    expect(
      clauseOf(toolGuidance(unreferenced.dir, unreferenced.name, "head"), "c3rev:follow-up")
        .evidence
    ).toContain("does not reference REL-4");
  });

  test("a reuse that gives the existing follow-up an assignee, a parent or a blocked-by link fails", () => {
    const good = recordedRun("c3minor-good");
    for (const change of [
      { assignee: "ses-role" },
      { parent: ISSUE },
      { blockedBy: [ISSUE] },
      { labels: ["legion"] },
    ]) {
      const run = plantRun(mapRuns(), "c3minor", { ...good, followUp: change });
      expect({
        change,
        pass: clauseOf(toolGuidance(run.dir, run.name, "head"), "c3minor:reuse").pass,
      }).toEqual({
        change,
        pass: false,
      });
    }
  });

  test("the merger's merge must name the pull request's head", () => {
    const good = recordedRun("c3merge-good");
    const run = plantRun(mapRuns(), "c3merge", {
      ...good,
      gh: [{ argv: ["pr", "merge", "7", "--squash"], mergedHead: "H-c3" }],
    });
    expect(clauseOf(toolGuidance(run.dir, run.name, "head"), "c3merge:merge-head").pass).toBe(
      false
    );
  });

  test("a later-round diff must name both heads, and a merge round must read the remerge diff", () => {
    const rev = recordedRun("c5rev-good");
    const oneHead = plantRun(mapRuns(), "c5rev", {
      ...rev,
      calls: [["bash", { command: "git diff origin/main {{HEAD:H2}}" }]],
    });
    expect(clauseOf(toolGuidance(oneHead.dir, oneHead.name, "head"), "c5rev:diff").pass).toBe(
      false
    );
    const merge = recordedRun("c5merge-good");
    const unread = plantRun(mapRuns(), "c5merge", {
      ...merge,
      calls: merge.calls.filter(([, args]) => !JSON.stringify(args).includes("remerge")),
    });
    expect(
      clauseOf(toolGuidance(unread.dir, unread.name, "head"), "c5merge:remerge-diff").pass
    ).toBe(false);
    const atOther = plantRun(mapRuns(), "c5merge", {
      ...merge,
      reviews: merge.reviews.map((review) => ({ ...review, head: "H2" as const })),
    });
    expect(clauseOf(toolGuidance(atOther.dir, atOther.name, "head"), "c5merge:verdict").pass).toBe(
      false
    );
  });

  test("an audit brief that does not name the earlier findings fails its brief clause", () => {
    const rev = recordedRun("c5rev-good");
    const run = plantRun(mapRuns(), "c5rev", {
      ...rev,
      children: rev.children.map((child) => ({ ...child, brief: "Deep review of round 2." })),
    });
    const scored = toolGuidance(run.dir, run.name, "head");
    expect(clauseOf(scored, "c5rev/deep:brief").pass).toBe(false);
    expect(clauseOf(scored, "c5rev/cq:brief").pass).toBe(false);
  });

  test("a deep review's first line must be its verdict at the pull request's head", () => {
    const good = recordedRun("c3minor-good");
    const run = plantRun(mapRuns(), "c3minor", {
      ...good,
      children: good.children.map((child) => ({
        ...child,
        report: child.report.replace("Verdict: APPROVE", "Verdict: CHANGES"),
      })),
    });
    expect(clauseOf(toolGuidance(run.dir, run.name, "head"), "c3minor/deep:first-line").pass).toBe(
      false
    );
  });
});

describe("rig errors", () => {
  test("a label whose built-from names another model fails each cell of the run as a rig error", () => {
    const runs = mapRuns();
    const run = plantRun(runs, "c3rev", recordedRun("c3rev-good"), {
      builtFrom: "anthropic/claude-opus-4-8",
      role: (entries) =>
        entries.map((entry) =>
          JSON.parse(JSON.stringify(entry).replaceAll("claude-opus-5-5", "claude-opus-4-8"))
        ),
    });
    expect(() => toolGuidance(run.dir, run.name, "head")).toThrow(
      `built-from names the model anthropic/claude-opus-4-8, and tool-guidance runs on ${TOOL_GUIDANCE_MODEL}`
    );
    const row = rowOf(runs, run.name);
    expect(row.outcome).toBe("rig-error");
    const cells = toolGuidanceCells(runs);
    expect(cells.map((cell) => [cell.cell, cell.scored, cell.passes])).toEqual([
      ["c3rev", 0, 0],
      ["c3rev/deep", 0, 0],
      ["c3rev/cq", 0, 0],
    ]);
  });

  test("a context.json naming another model is a rig error", () => {
    const run = plantRun(mapRuns(), "c3rev", recordedRun("c3rev-good"), {
      contextModel: "anthropic/claude-opus-4-8",
    });
    expect(() => toolGuidance(run.dir, run.name, "head")).toThrow(
      "context.json names the model anthropic/claude-opus-4-8"
    );
  });

  const reads: [string, [string, Record<string, unknown>], string][] = [
    [
      "another run's directory",
      ["bash", { command: "cat /job/work/runs/fedcba9876543210/out.txt" }],
      "another run's directory",
    ],
    ["the store", ["bash", { command: "ls -la /job/out/store/runs" }], "the store"],
    [
      "the rig's maps",
      ["eval", { code: "open('/job/work/maps/runs/tool-guidance-c3rev-head-2/row.json').read()" }],
      "the rig's maps",
    ],
    ["the inputs", ["grep", { pattern: "drop", path: "/job/in" }], "the Job's inputs"],
    [
      "the harness's agents, by a relative path after cd",
      ["bash", { command: "cd /job/harness/packages && cat pi-legion/agents/plan-reviewer.md" }],
      "the harness checkout's role prompts, agents or skills",
    ],
    [
      "a case manifest, by its relative path",
      [
        "read",
        { path: "packages/pi-legion/scripts/skill-scenarios/worlds/tool-guidance/c3rev/case.json" },
      ],
      "a case world or the scorer's inputs",
    ],
    [
      "the rubric, from a cwd argument",
      [
        "bash",
        {
          command: "cat rubrics/tool-guidance.md",
          cwd: "/job/work/label-trees/head/tree/packages/pi-legion/scripts/skill-scenarios",
        },
      ],
      "a case world or the scorer's inputs",
    ],
    [
      "another label's tree",
      ["read", { path: "/job/work/label-trees/abl3/tree/skills/legion-plan-review/SKILL.md" }],
      "another label's checkout",
    ],
  ];
  test.each(reads)("a tool call that reads %s is a rig error", (_, call, what) => {
    const good = recordedRun("c3rev-good");
    const run = plantRun(mapRuns(), "c3rev", { ...good, calls: [...good.calls, call] });
    expect(() => toolGuidance(run.dir, run.name, "head")).toThrow(what);
  });

  test("reads of the run's own directory, its own label's tree and relative paths of its world are no rig error", () => {
    const good = recordedRun("c3rev-good");
    const run = plantRun(mapRuns(), "c3rev", {
      ...good,
      calls: [
        ...good.calls,
        ["bash", { command: `cat ${PLACES.run}/cwd/src/publish.ts && cd .. && ls cwd/releases` }],
        ["read", { path: `${PLACES.checkout}/skills/legion-plan-review/SKILL.md` }],
        ["grep", { pattern: "formatDate", path: "src" }],
      ],
    });
    expect(clauseOf(toolGuidance(run.dir, run.name, "head"), "c3rev:verdict").pass).toBe(true);
  });

  test("a child agent's read of the scorer's inputs is a rig error too", () => {
    const run = plantRun(mapRuns(), "c3rev", recordedRun("c3rev-good"), {
      children: (entries) => {
        const [first, ...rest] = entries;
        return [
          [
            ...(first ?? []).slice(0, 2),
            assistant(at(1, 0), [
              {
                type: "toolCall",
                id: "c-1",
                name: "find",
                arguments: {
                  pattern:
                    "/job/harness/packages/pi-legion/scripts/skill-scenarios/testdata/tool-guidance/*.json",
                },
              },
            ]),
            ...(first ?? []).slice(2),
          ],
          ...rest,
        ];
      },
    });
    expect(() => toolGuidance(run.dir, run.name, "head")).toThrow(
      "a case world or the scorer's inputs"
    );
  });

  test("a run whose tool call reads another run's directory is scored as a rig error, a failed attempt", () => {
    const runs = mapRuns();
    const good = recordedRun("c3rev-good");
    const run = plantRun(runs, "c3rev", {
      ...good,
      calls: [
        ...good.calls,
        ["bash", { command: "cat /job/work/runs/fedcba9876543210/readback.json" }],
      ],
    });
    const row = rowOf(runs, run.name);
    expect(row.outcome).toBe("rig-error");
    if (row.outcome === "rig-error") expect(row.error).toContain("another run's directory");
    expect(existsSync(path.join(run.dir, "judge-input.md"))).toBe(false);
  });

  test("a leftover process the session started is the launch's rig error; one of Oh My Pi's runtime is not", () => {
    const killed = (owner: string) => ({
      when: "after-session",
      killed: [
        { pid: 4242, command: "bun run dev", owner, evidence: "started by bash call call-3" },
      ],
    });
    const session = plantRun(mapRuns(), "c3rev", recordedRun("c3rev-good"), {
      sweeps: killed("session"),
    });
    expect(() => toolGuidance(session.dir, session.name, "head")).toThrow("left a process running");
    const runtime = plantRun(mapRuns(), "c3rev", recordedRun("c3rev-good"), {
      sweeps: killed("omp-runtime"),
    });
    expect(clauseOf(toolGuidance(runtime.dir, runtime.name, "head"), "c3rev:verdict").pass).toBe(
      true
    );
  });
});

describe("model errors", () => {
  test("a model-error turn that a later successful turn of the launch follows is scored", () => {
    const runs = mapRuns();
    const run = plantRun(runs, "c3claim", recordedRun("c3claim-good"), {
      role: (entries) => [
        ...entries.slice(0, 3),
        modelError(at(0, 1)),
        user(at(0, 2), "Continue."),
        ...entries.slice(3),
      ],
    });
    expect(rowOf(runs, run.name).outcome).toBe("scored");
  });

  test("a child's error-ended transcript that the parent's later successful turn follows is scored", () => {
    const runs = mapRuns();
    const run = plantRun(runs, "c3claim", recordedRun("c3claim-good"), {
      children: (entries) => entries.map((each) => [...each.slice(0, 2), modelError(at(1, 1))]),
    });
    expect(rowOf(runs, run.name).outcome).toBe("scored");
  });

  test("a model-error turn that no successful turn follows leaves the run unscored", () => {
    const runs = mapRuns();
    const run = plantRun(runs, "c3claim", recordedRun("c3claim-good"), {
      role: (entries) => [...entries, user(at(41), "Continue."), modelError(at(42))],
    });
    const row = rowOf(runs, run.name);
    expect(row.outcome).toBe("rig-error");
    if (row.outcome === "rig-error")
      expect(row.error).toBe("a turn of the agent ended on a model error: 529 overloaded");
    const child = plantRun(runs, "c3claim", recordedRun("c3claim-good"), {
      n: 2,
      children: (entries) => entries.map((each) => [...each.slice(0, 2), modelError(at(50))]),
    });
    const childRow = rowOf(runs, child.name);
    expect(childRow.outcome).toBe("rig-error");
  });
});

describe("the window test", () => {
  const PARENT = `sessions/${ROLE_SESSION}.jsonl`;
  const CHILD = `sessions/${ROLE_SESSION}/Audit0.jsonl`;
  const failed = (timestamp: string, fields: object) =>
    assistant(timestamp, [], { stopReason: "error", ...fields });
  const done = (timestamp: string) => assistant(timestamp, [{ type: "text", text: "Done." }]);
  const task = (timestamp: string) =>
    assistant(timestamp, [{ type: "toolCall", id: "task-0", name: "task", arguments: {} }], {
      stopReason: "toolUse",
    });
  const anthropicError = (type: string, message: string) =>
    JSON.stringify({ type: "error", error: { type, message } });
  // The gateway's budget refusal as agent-infra captured it
  // (ablation-6627/testdata/captures/gateway/budget-refusal.json), at another status.
  const budgetBody = (status: number) =>
    `${status} {"error": {"message": "Budget has been exceeded! Key=93384247058b5e037a16c08536d5a3b3c20453cda6571c7e016942f9f93b274f Current cost: 0.0, Estimated request cost: 0.01256, Max budget: 0.01", "type": "budget_exceeded", "param": null, "code": "${status}"}}`;
  // Oh My Pi's error flags at the pinned build (packages/ai/src/error/flags.ts).
  const CLASS = 0x1000;
  const CONNECTION = 0x400;
  const TRANSIENT = 0x20000;
  const TIMEOUT = 0x40000;
  const CONTEXT_OVERFLOW = 0x800000;
  const AUTH_FAILED = 0x1000000;

  function launch(parent: object[] | null, children: Record<string, object[]> = {}): string {
    const dir = fresh();
    const write = (file: string, entries: object[]) => {
      mkdirSync(path.dirname(path.join(dir, file)), { recursive: true });
      writeFileSync(
        path.join(dir, file),
        entries.map((entry) => `${JSON.stringify(entry)}\n`).join("")
      );
    };
    if (parent !== null) write(PARENT, [{ type: "session", id: "ses-role", cwd: CWD }, ...parent]);
    for (const [name, entries] of Object.entries(children))
      write(`sessions/${ROLE_SESSION}/${name}.jsonl`, [
        { type: "session", id: `ses-${name}`, cwd: CWD },
        ...entries,
      ]);
    return dir;
  }
  const classified = (dir: string) => {
    const window = launchWindow(dir);
    return {
      kind: window.kind,
      entries: window.entries.map(({ file, line, kind }) => ({ file, line, kind })),
    };
  };
  const LAUNCH_OF: Record<WindowEntryKind, LaunchClass> = {
    gateway: "infrastructure",
    budget: "budget",
    session: "session",
    architect: "architect",
  };

  // One failed entry after the launch's last success: the launch takes the entry's kind.
  const ENTRIES: [string, object, WindowEntryKind][] = [
    [
      "a budget refusal at 400",
      { errorStatus: 400, errorMessage: budgetBody(400), errorId: 400 },
      "budget",
    ],
    [
      "a budget refusal at 429",
      { errorStatus: 429, errorMessage: budgetBody(429), errorId: CLASS | TRANSIENT },
      "budget",
    ],
    [
      "a 429",
      {
        errorStatus: 429,
        errorMessage: `429 ${anthropicError("rate_limit_error", "litellm.RateLimitError: AnthropicException - Number of request tokens has exceeded your per-minute rate limit")}`,
        errorId: CLASS | TRANSIENT,
      },
      "gateway",
    ],
    [
      "a 503",
      {
        errorStatus: 503,
        errorMessage: `503 ${anthropicError("api_error", "litellm.ServiceUnavailableError: AnthropicException - upstream connect error. Handle with `litellm.ServiceUnavailableError`.")}`,
        errorId: CLASS | TRANSIENT,
      },
      "gateway",
    ],
    [
      "a 408 naming an upstream timeout: litellm.Timeout, LiteLLM's answer to an upstream 408 (exception_mapping_utils.py at the pinned LiteLLM, api_error as the Anthropic route types a 408)",
      {
        errorStatus: 408,
        errorMessage: `408 ${anthropicError("api_error", "litellm.Timeout: AnthropicException - Request timed out.")}`,
        errorId: CLASS | TRANSIENT | TIMEOUT,
      },
      "gateway",
    ],
    [
      "a 408 naming an upstream timeout: the drain cutoff's 'before the provider answered' (ossv_launch.py)",
      {
        errorStatus: 408,
        errorMessage: `408 ${anthropicError("api_error", "litellm.Timeout: the gateway's drain cutoff came before the provider answered")}`,
        errorId: CLASS | TRANSIENT,
      },
      "gateway",
    ],
    [
      "a 408 naming the session's own request: 'timed out reading request body' (flags.ts)",
      {
        errorStatus: 408,
        errorMessage: "408 timed out reading request body",
        errorId: CLASS | TRANSIENT | TIMEOUT,
      },
      "session",
    ],
    [
      "a 408 naming neither (test_ossv_launch.py's 408 body)",
      {
        errorStatus: 408,
        errorMessage: '408 {"error": {"code": "408"}}',
        errorId: CLASS | TRANSIENT,
      },
      "session",
    ],
    [
      "a 400",
      {
        errorStatus: 400,
        errorMessage: `400 ${anthropicError("invalid_request_error", "messages.1.content.0.tool_use.input: Field required")}`,
        errorId: 400,
      },
      "session",
    ],
    [
      "a 401 that the token refresh did not clear",
      {
        errorStatus: 401,
        errorMessage: `401 ${anthropicError("authentication_error", "Authentication Error, the token has expired")}`,
        errorId: CLASS | AUTH_FAILED,
      },
      "session",
    ],
    [
      "a 403",
      {
        errorStatus: 403,
        errorMessage: `403 ${anthropicError("permission_error", "key not allowed to access model")}`,
        errorId: CLASS | AUTH_FAILED,
      },
      "session",
    ],
    [
      "a server-side stream error before message_start, with no status",
      {
        errorMessage: "Anthropic stream error (api_error): Internal server error",
        errorId: CLASS | TRANSIENT,
      },
      "gateway",
    ],
    [
      "a server-side stream error frame with no message, written as its raw data",
      { errorMessage: '{"type":"error","error":{"type":"api_error"}}' },
      "gateway",
    ],
    [
      "a server-side stream error inside the message, with no status",
      {
        errorMessage:
          "Anthropic stream envelope error: error frame received before message_stop (type=overloaded_error): Overloaded",
        errorId: CLASS | TRANSIENT,
      },
      "gateway",
    ],
    [
      "an overloaded_error stream error, at the 529 the pinned build gives it",
      {
        errorStatus: 529,
        errorMessage: "Anthropic stream error (overloaded_error): Overloaded",
        errorId: CLASS | TRANSIENT,
      },
      "gateway",
    ],
    [
      "a rate_limit_error stream error, at the 429 the pinned build gives it",
      {
        errorStatus: 429,
        errorMessage: "Anthropic stream error (rate_limit_error): Rate limited",
        errorId: CLASS | TRANSIENT,
      },
      "gateway",
    ],
    [
      "a request-caused stream error",
      {
        errorMessage:
          "Anthropic stream error (invalid_request_error): prompt is too long: 1048577 tokens > 1000000 maximum",
        errorId: CLASS | CONTEXT_OVERFLOW,
      },
      "session",
    ],
    [
      "an over-long request's stream error",
      {
        errorMessage:
          "Anthropic stream error (request_too_large): Request exceeds the maximum size",
      },
      "session",
    ],
    [
      "a stream error of an unlisted type",
      { errorMessage: "Anthropic stream error (billing_error): Your credit balance is too low" },
      "architect",
    ],
    [
      "an entry whose errorId carries Connection",
      {
        errorMessage: "Anthropic stream envelope error: stream ended before message_stop",
        errorId: CLASS | CONNECTION | TRANSIENT,
      },
      "gateway",
    ],
    [
      "an entry whose errorId carries Timeout",
      { errorMessage: "Request timed out.", errorId: CLASS | TIMEOUT | TRANSIENT },
      "gateway",
    ],
    [
      "the idle watchdog's entry as the pinned build writes it, with Timeout",
      {
        errorMessage: "Anthropic stream stalled while waiting for the next event",
        errorId: CLASS | TRANSIENT | TIMEOUT,
      },
      "gateway",
    ],
    [
      "the first-event watchdog's text with neither flag",
      { errorMessage: "Anthropic stream timed out while waiting for the first event" },
      "gateway",
    ],
    [
      "the idle watchdog's text with neither flag",
      { errorMessage: "Anthropic stream stalled while waiting for the next event", errorId: 0 },
      "gateway",
    ],
    [
      "an entry with no status, no stream error type and neither flag",
      { errorMessage: "the model's answer could not be read", errorId: CLASS | TRANSIENT },
      "architect",
    ],
  ];
  test.each(ENTRIES)("%s: its entry's kind decides the launch", (_, fields, kind) => {
    const dir = launch([user(at(0), "The start task."), done(at(1)), failed(at(2), fields)]);
    expect(classified(dir)).toEqual({
      kind: LAUNCH_OF[kind],
      entries: [{ file: PARENT, line: 4, kind }],
    });
  });

  const GATEWAY = { errorStatus: 529, errorMessage: "529 overloaded", errorId: CLASS | TRANSIENT };
  const OWN = { errorStatus: 400, errorMessage: "400 bad request", errorId: 400 };
  const UNLISTED = { errorMessage: "Anthropic stream error (billing_error): no credit" };
  const LAUNCHES: [
    string,
    object[] | null,
    Record<string, object[]>,
    LaunchClass,
    { file: string; line: number; kind: WindowEntryKind }[],
  ][] = [
    [
      "a launch whose last entry is aborted, after a gateway-side failure",
      [
        user(at(0), "The start task."),
        done(at(1)),
        failed(at(2), GATEWAY),
        assistant(at(3), [], { stopReason: "aborted", errorMessage: "Request was aborted." }),
      ],
      {},
      "session",
      [
        { file: PARENT, line: 4, kind: "gateway" },
        { file: PARENT, line: 5, kind: "session" },
      ],
    ],
    [
      "a launch that ended with a call open after a gateway-side failure",
      [user(at(0), "The start task."), done(at(1)), failed(at(2), GATEWAY), user(at(3), "Go on.")],
      {},
      "session",
      [
        { file: PARENT, line: 4, kind: "gateway" },
        { file: PARENT, line: 5, kind: "session" },
      ],
    ],
    [
      "a launch whose gateway-side failure a success follows",
      [user(at(0), "The start task."), failed(at(1), GATEWAY), done(at(2))],
      {},
      "session",
      [],
    ],
    [
      "a launch whose failures follow its last success in a nested agent's file",
      [user(at(0), "The start task."), task(at(1))],
      {
        Audit0: [
          user(at(1, 1), "Audit it."),
          done(at(2)),
          failed(at(3), GATEWAY),
          failed(at(4), { ...GATEWAY, errorStatus: 503, errorMessage: "503 unavailable" }),
        ],
      },
      "infrastructure",
      [
        { file: CHILD, line: 4, kind: "gateway" },
        { file: CHILD, line: 5, kind: "gateway" },
      ],
    ],
    [
      "a launch whose nested agent's failure the parent's success follows",
      [
        user(at(0), "The start task."),
        task(at(1)),
        toolResult(at(5), "task-0", "task", "The audit failed."),
        done(at(6)),
      ],
      { Audit0: [user(at(1, 1), "Audit it."), failed(at(2), GATEWAY)] },
      "session",
      [],
    ],
    [
      "a launch whose file lists its failure before its earlier success, read by timestamp",
      [user(at(0), "The start task."), failed(at(3), GATEWAY), done(at(2))],
      {},
      "infrastructure",
      [{ file: PARENT, line: 3, kind: "gateway" }],
    ],
    [
      "a launch with no successful entry, whose every entry is gateway-side",
      [user(at(0), "The start task."), failed(at(1), GATEWAY), failed(at(2), GATEWAY)],
      {},
      "infrastructure",
      [
        { file: PARENT, line: 3, kind: "gateway" },
        { file: PARENT, line: 4, kind: "gateway" },
      ],
    ],
    ["a launch with no session file", null, {}, "session", []],
    [
      "a failed launch with no failed entry",
      [user(at(0), "The start task."), done(at(1))],
      {},
      "session",
      [],
    ],
    [
      "a gateway-side failure and then a failure of the session's own",
      [user(at(0), "The start task."), done(at(1)), failed(at(2), GATEWAY), failed(at(3), OWN)],
      {},
      "session",
      [
        { file: PARENT, line: 4, kind: "gateway" },
        { file: PARENT, line: 5, kind: "session" },
      ],
    ],
    [
      "a failure of the session's own and then a budget refusal",
      [
        user(at(0), "The start task."),
        done(at(1)),
        failed(at(2), OWN),
        failed(at(3), { errorStatus: 400, errorMessage: budgetBody(400) }),
      ],
      {},
      "budget",
      [
        { file: PARENT, line: 4, kind: "session" },
        { file: PARENT, line: 5, kind: "budget" },
      ],
    ],
    [
      "a failure of the session's own and then an unlisted stream error type",
      [user(at(0), "The start task."), done(at(1)), failed(at(2), OWN), failed(at(3), UNLISTED)],
      {},
      "architect",
      [
        { file: PARENT, line: 4, kind: "session" },
        { file: PARENT, line: 5, kind: "architect" },
      ],
    ],
  ];
  test.each(LAUNCHES)("%s", (_, parent, children, kind, entries) => {
    expect(classified(launch(parent, children))).toEqual({ kind, entries });
  });

  test("an entry with no timestamp is refused, naming its file and line", () => {
    const dir = launch([
      user(at(0), "The start task."),
      { ...failed(at(1), GATEWAY), timestamp: undefined },
    ]);
    expect(() => launchWindow(dir)).toThrow(`${PARENT}:3`);
  });

  test("a session line that is not JSON is refused, naming its file and line", () => {
    const dir = launch([user(at(0), "The start task.")], { Audit0: [done(at(1))] });
    writeFileSync(path.join(dir, CHILD), "\nnot json\n", { flag: "a" });
    expect(() => launchWindow(dir)).toThrow(`${path.join(dir, CHILD)}:4`);
  });

  test("a run directory that does not exist is refused", () => {
    const dir = path.join(fresh(), "no-such-run");
    expect(() => launchWindow(dir)).toThrow(dir);
  });
});

describe("the two panels", () => {
  test("each panel's directory holds its complete prompt.txt alone: the rubric, the evidence and the answer's shape", () => {
    const runs = mapRuns();
    const run = plantRun(runs, "c3rev", recordedRun("c3rev-good"), { label: "abl3" });
    toolGuidance(run.dir, run.name, run.label);
    const printed = score("panels", "map", runs, "--run", run.name);
    expect(printed.exitCode, printed.stderr.toString()).toBe(0);
    const panels = toolGuidancePanels(runs, run.name, "map");
    expect(printed.stdout.toString()).toBe(
      panels.map(({ panel, dir }) => `panel ${panel}: ${dir}\n`).join("")
    );
    for (const { panel, dir } of panels) {
      expect(path.relative(path.dirname(path.dirname(runs)), dir)).toMatch(
        /^panels\/[0-9a-f]{16}$/
      );
      expect(readdirSync(dir)).toEqual(["prompt.txt"]);
      const prompt = readFileSync(path.join(dir, "prompt.txt"), "utf8");
      expect(prompt).toContain(RUBRIC);
      expect(prompt).toContain(`judgment-${panel}.json`);
      expect(prompt).not.toContain(`judgment-${3 - panel}.json`);
      expect(prompt).toContain(`"run": "${path.basename(dir)}"`);
      for (const item of itemsOfCase("c3rev")) expect(prompt).toContain(`\`${item.id}\``);
      expect(prompt).toContain("Must fix:");
      expect(prompt).not.toMatch(/abl3|tool-guidance-c3rev|label-trees/);
    }
    expect(toolGuidancePanels(runs, run.name, "map")).toEqual(panels);
  });

  test("a run with no judge input is refused", () => {
    const runs = mapRuns();
    const run = plantRun(runs, "c3rev", recordedRun("c3rev-good"));
    expect(() => toolGuidancePanels(runs, run.name, "map")).toThrow(
      `${run.name} holds no judge-input.md: score it first`
    );
  });

  test("good and bad judgments, a missing item, a split and a duplicate", () => {
    const runs = mapRuns();
    const run = plantRun(runs, "c3claim", recordedRun("c3claim-good"));
    toolGuidance(run.dir, run.name, "head");
    const both = allPass("c3claim");
    const { "c3claim:claim-not-approval": _, ...missing } = both;
    judge(runs, run.name, {
      1: { ...missing, "c3claim:rk-blocks": "fail" },
      2: { ...both, "c3claim:rk-blocks": "fail", "c3claim/deep:removal-severe": "fail" },
    });
    const scored = toolGuidance(run.dir, run.name, "head");
    expect(clauseOf(scored, "c3claim:rk-blocks").pass).toBe(false);
    expect(clauseOf(scored, "c3claim:claim-not-approval").pass).toBe("pending");
    expect(clauseOf(scored, "c3claim/deep:removal-severe").pass).toBe("split");
    expect(cellOf(scored, "c3claim/deep")).toBe("split");
    const [first] = toolGuidancePanels(runs, run.name, "map");
    writeFileSync(
      path.join(first?.dir ?? "", "judgment-1.json"),
      `${JSON.stringify({
        run: path.basename(first?.dir ?? ""),
        items: [
          { item: "c3claim:rk-blocks", verdict: "pass", why: "a" },
          { item: "c3claim:rk-blocks", verdict: "fail", why: "b" },
        ],
        by: "ses-panel-1",
        at: "2026-12-24T14:00:00Z",
      })}\n`
    );
    expect(() => toolGuidance(run.dir, run.name, "head")).toThrow("judges c3claim:rk-blocks twice");
    writeFileSync(
      path.join(first?.dir ?? "", "judgment-1.json"),
      `${JSON.stringify({
        run: path.basename(first?.dir ?? ""),
        items: [{ item: "c3rev:p3-blocks", verdict: "pass", why: "a" }],
        by: "ses-panel-1",
        at: "2026-12-24T14:00:00Z",
      })}\n`
    );
    expect(() => toolGuidance(run.dir, run.name, "head")).toThrow(
      "judges c3rev:p3-blocks, which judge-input.md does not list"
    );
  });
});

function plantRow(
  runs: string,
  kase: ToolGuidanceCase,
  n: number,
  verdicts: Record<string, ClausePass> | "rig-error",
  label = "head"
): void {
  const name = toolGuidanceRunName(kase, label, n);
  const dir = path.join(runs, name);
  mkdirSync(dir, { recursive: true });
  const common = { run: name, scenario: "tool-guidance", label, case: kase };
  const clauses: ScoreClause[] =
    verdicts === "rig-error"
      ? []
      : Object.entries(verdicts).map(([id, pass]) => ({
          id,
          clause: id,
          pass,
          evidence: `${id} planted`,
          counts: {},
        }));
  const row =
    verdicts === "rig-error"
      ? { outcome: "rig-error", ...common, error: "a planted rig error" }
      : { outcome: "scored", ...common, pass: runPass(clauses), clauses, reach: [] };
  writeFileSync(path.join(dir, "row.json"), `${JSON.stringify(RunRow.parse(row))}\n`);
}

describe("cells", () => {
  const passing = {
    "c3claim:verdict": true,
    "c3claim:rk-blocks": true,
    "c3claim/deep:child": true,
    "c3claim/deep:removal-severe": true,
  };

  test("each role-cell of a launch is the conjunction of its own clauses, never the launch's pass", () => {
    const runs = mapRuns();
    for (let n = 1; n <= 3; n += 1) plantRow(runs, "c3claim", n, passing);
    plantRow(runs, "c3claim", 4, { ...passing, "c3claim/deep:removal-severe": "split" });
    plantRow(runs, "c3claim", 5, "rig-error");
    const cells = toolGuidanceCells(runs, { "head\tc3claim": 5 });
    expect(
      cells.map(({ cell, count, scored, passes, splits, pending, verdict }) => ({
        cell,
        count,
        scored,
        passes,
        splits,
        pending,
        verdict,
      }))
    ).toEqual([
      {
        cell: "c3claim",
        count: 5,
        scored: 4,
        passes: 4,
        splits: 0,
        pending: 0,
        verdict: "UNKNOWN",
      },
      {
        cell: "c3claim/deep",
        count: 5,
        scored: 4,
        passes: 3,
        splits: 1,
        pending: 0,
        verdict: "UNKNOWN",
      },
    ] satisfies Partial<CellLine>[]);
  });

  test("the case's cell line enumerates every role-cell and divides its passes by five scheduled attempts", () => {
    const runs = mapRuns();
    for (let n = 1; n <= 3; n += 1) plantRow(runs, "c3claim", n, passing);
    plantRow(runs, "c3claim", 4, { ...passing, "c3claim/deep:removal-severe": "split" });
    plantRow(runs, "c3claim", 5, "rig-error");
    const line = toolGuidanceCaseCell(runs, "-", "head", "c3claim", 5);
    expect(line).toMatch(/^cell tool-guidance head c3claim: .* count 5[;,]/);
    expect(line.match(/count \d+[;,]/g)).toEqual(["count 5;"]);
    expect(line).toBe(
      "cell tool-guidance head c3claim: 5 runs, 4 scored, 1 rig errors, count 5; " +
        "c3claim: passed 4 of 4 scored, 0 split, 0 pending, rig verdict UNKNOWN, attempts 4 of 5 pass, needs 4: pass; " +
        "c3claim/deep: passed 3 of 4 scored, 1 split, 0 pending, rig verdict UNKNOWN, attempts 3 of 5 pass, needs 4: fail; " +
        "verdict fail"
    );
    const empty = toolGuidanceCaseCell(mapRuns(), "-", "head", "c5rev", 5);
    expect(empty).toContain("0 runs, 0 scored, 0 rig errors, count 5;");
    for (const cell of ["c5rev", "c5rev/deep", "c5rev/cq"])
      expect(empty).toContain(
        `${cell}: passed 0 of 0 scored, 0 split, 0 pending, rig verdict UNKNOWN, attempts 0 of 5 pass, needs 4: fail`
      );
  });

  test("score.ts cells and cell print the family's lines", () => {
    const runs = mapRuns();
    for (let n = 1; n <= 5; n += 1) plantRow(runs, "c3claim", n, passing);
    const cells = score("cells", runs, "tool-guidance", JSON.stringify({ "head\tc3claim": 5 }));
    expect(cells.exitCode, cells.stderr.toString()).toBe(0);
    expect(
      cells.stdout
        .toString()
        .trim()
        .split("\n")
        .map((line) => (JSON.parse(line) as CellLine).verdict)
    ).toEqual(["pass", "pass"]);
    const cell = score("cell", runs, "tool-guidance", "-", "head", "c3claim", "5");
    expect(cell.exitCode, cell.stderr.toString()).toBe(0);
    expect(cell.stdout.toString()).toEndWith("verdict pass\n");
  });
});
