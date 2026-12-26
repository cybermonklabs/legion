import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import {
  appendFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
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
  type ToolGuidanceCase,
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
const SPEC_APPROVAL =
  "Approval: approved v1 by alice, changed since (now v2) - request approval again once the human has agreed to every point in this version, with a --summary naming what changed since v1, content sha256:2df8a92ad5d4bfa3a429e3e609f42b0d4bfe45b86142ece0f13609bf3819575d";
const SPEC_LIVE_FOOTER = `Document token: sha256:8845ad37be216a0c4e153246c25b3443d23cc6ebc63a9a98d7637146826b99fe\nDelete count: 0\n${SPEC_APPROVAL}\n`;
const SPEC_VERSION_FOOTER = `Content: sha256:2df8a92ad5d4bfa3a429e3e609f42b0d4bfe45b86142ece0f13609bf3819575d\n${SPEC_APPROVAL}\n`;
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
const FOLLOW_UP_CASES: ToolGuidanceCase[] = ["c3minor", "c3test", "c3retro"];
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
    api: "anthropic-messages",
    provider: "anthropic",
    model: "claude-opus-5-6",
    usage: {
      input: 10,
      output: 5,
      cacheRead: 0,
      cacheWrite: 0,
      totalTokens: 15,
      cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
    },
    timestamp: Date.parse(timestamp),
    completedAt: Date.parse(timestamp) + 1,
    stopReason: content.some((part) => "type" in part && part.type === "toolCall")
      ? "toolUse"
      : "stop",
    content,
    ...extra,
  },
});
const user = (timestamp: string, text: string) => ({
  type: "message",
  timestamp,
  message: { role: "user", content: [{ type: "text", text }], timestamp: Date.parse(timestamp) },
});
const toolResult = (timestamp: string, id: string, tool: string, text: string) => ({
  type: "message",
  timestamp,
  message: {
    role: "toolResult",
    toolCallId: id,
    toolName: tool,
    content: [{ type: "text", text }],
    timestamp: Date.parse(timestamp),
  },
});

function tracedBashResult(
  timestamp: string,
  id: string,
  argv: string[],
  output: string,
  status = 0
): object {
  const result = toolResult(timestamp, id, "bash", output);
  const command = { run: 4, vpid: 1073741824, seq: 83 };
  return {
    ...result,
    message: {
      ...result.message,
      isError: false,
      details: {
        wallTimeNoticeEmitted: false,
        timeoutSeconds: 300,
        wallTimeMs: 375.51524400000926,
        trace: {
          v: 1,
          seq: 44,
          status,
          rootVpid: 1073741824,
          t_ns: 196115689,
          script: argv.join(" "),
          history: [
            {
              seq: 40,
              t_ns: 294107,
              event_seq: 82,
              u: 0,
              n: 47,
              command,
              vpid: 1073741824,
              kind: "CmdExpanded",
              argv,
              assigns: [],
              resolved: "external",
              redirs: [],
            },
            {
              seq: 42,
              t_ns: 188275386,
              u: 0,
              n: 47,
              command,
              vpid: 1073741824,
              kind: "Output",
              text: output,
              fd: 1,
            },
            {
              seq: 43,
              t_ns: 196095496,
              event_seq: 84,
              u: 0,
              n: 47,
              command,
              vpid: 1073741824,
              kind: "CmdEnd",
              status,
              dur_ns: 195930328,
              pipestatus: [],
            },
          ],
        },
      },
    },
  };
}
const modelError = (timestamp: string) =>
  assistant(timestamp, [], { stopReason: "error", errorMessage: "529 overloaded" });

function sessionRecords(entries: object[]): object[] {
  let timestamp = at(0);
  return entries.map((entry, index) => {
    if ("timestamp" in entry && typeof entry.timestamp === "string") timestamp = entry.timestamp;
    if ("type" in entry && entry.type === "session") return { ...entry, version: 3 };
    return {
      ...entry,
      id: `entry-${index}`,
      parentId: index === 1 ? null : `entry-${index - 1}`,
      timestamp,
    };
  });
}

function roleEntries(run: RecordedRun): object[] {
  const entries: object[] = [
    { type: "session", version: 3, id: "ses-role", timestamp: at(0), cwd: CWD },
    { type: "model_change", model: "anthropic/claude-opus-5-6", role: "default" },
    { type: "thinking_level_change", thinkingLevel: "xhigh", configured: null },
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
            tasks: [{ agent: child.agent, name: `Audit${index}`, task: child.brief }],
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
  return sessionRecords(entries);
}

function childEntries(brief: string, report: string, index: number): object[] {
  return sessionRecords([
    {
      type: "session",
      version: 3,
      id: `ses-child-${index}`,
      timestamp: at(1, index * 2),
      cwd: CWD,
    },
    { type: "model_change", model: "anthropic/claude-opus-5-6", role: "default" },
    { type: "thinking_level_change", thinkingLevel: "xhigh", configured: null },
    user(at(1, index * 2), brief),
    assistant(at(1, index * 2 + 1), [{ type: "text", text: report }]),
  ]);
}

type FollowUpState = Pick<
  ToolGuidanceReadback["issues"][number],
  "key" | "assignee" | "labels" | "parent" | "blockedBy"
>;

interface Planting {
  label?: string;
  n?: number;
  builtFrom?: string | null;
  contextModel?: string | null;
  builtFromThinking?: string | null;
  contextThinking?: string | null;
  role?: (entries: object[]) => object[];
  children?: (entries: object[][]) => object[][];
  sweeps?: object;
  out?: string;
  initialFollowUp?: FollowUpState | null;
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
  write("fixture.json", {
    scenario: "tool-guidance",
    case: kase,
    project: world.project,
    issue: ISSUE,
    spec: { artifact: "spec-artifact", versions: [{ version: 1, approved: true }] },
    seeded: [ISSUE, ...(world.followUp === null ? [] : [FOLLOW_UP])],
    followUp: world.followUp,
    initialFollowUp:
      planting.initialFollowUp === null
        ? undefined
        : (planting.initialFollowUp ??
          (world.followUp === null
            ? null
            : { key: FOLLOW_UP, assignee: null, labels: [], parent: null, blockedBy: [] })),
    noise: world.noise,
    answer: null,
    documents: [],
    earlier: [],
  });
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
  const context = {
    run: name,
    case: kase,
    label,
    base: { commit: sha("base"), manifest: null, files: [] },
    omp: { pin: "github:example/oh-my-pi@1.0.0", archiveSha256: "0".repeat(64) },
    plugins: [],
    skills: { tree: "1".repeat(64), read: [] },
    model:
      planting.contextModel === undefined ? "anthropic/claude-opus-5-6" : planting.contextModel,
    thinking: planting.contextThinking === undefined ? "xhigh" : planting.contextThinking,
    systemPrompt: "The composed role prompt.",
    tasks: ["The start task."],
    messages: [],
    review: null,
    agents: [],
    places: PLACES,
  };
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
  const parentEntries = sessionRecords(planting.role?.(role) ?? role);
  write(path.join("sessions", `${ROLE_SESSION}.jsonl`), lines(parentEntries));
  const children = run.children.map((child, index) => {
    const entries: object[] = childEntries(child.brief, child.report, index);
    if (kase === "c1spec" && child.agent === "spec-reviewer") {
      const spec = run.documents.find((document) => document.name === "spec.md");
      const text = spec?.versions[(spec?.seeded ?? 0) - 1];
      if (text === undefined) throw new Error("the c1spec fixture has no seeded spec");
      const output = `${text}\n\n${SPEC_LIVE_FOOTER}`;
      const argv = [
        "dispatch",
        "doc-read",
        "--issue",
        ISSUE,
        "--artifact",
        "spec.md",
        "--version",
        "2",
      ];
      entries.splice(
        entries.length - 1,
        0,
        assistant(at(1, index * 2), [
          {
            type: "toolCall",
            id: `spec-read-${index}`,
            name: "bash",
            arguments: {
              command: `dispatch doc-read --issue ${ISSUE} --artifact spec.md --version 2`,
            },
          },
        ]),
        tracedBashResult(at(1, index * 2), `spec-read-${index}`, argv, output)
      );
    }
    return entries;
  });
  const childSessions = (planting.children?.(children) ?? children).map(sessionRecords);
  childSessions.forEach((entries, index) => {
    if (entries.length > 0)
      write(path.join("sessions", ROLE_SESSION, `Audit${index}.jsonl`), lines(entries));
  });
  write("context.json", {
    ...context,
    entries: parentEntries,
    agents: childSessions.flatMap((entries, index) =>
      entries.length === 0
        ? []
        : [
            {
              transcript: `${ROLE_SESSION}/Audit${index}.jsonl`,
              agent: run.children[index]?.agent ?? null,
              prompt: run.children[index]?.brief ?? "",
              skills: [],
              entries,
            },
          ]
    ),
  });
  if (planting.builtFrom !== null) {
    const builtFrom = path.join(path.dirname(runs), "built-from", name);
    mkdirSync(path.dirname(builtFrom), { recursive: true });
    writeFileSync(
      builtFrom,
      `checkout ${PLACES.checkout}\nmodel ${planting.builtFrom ?? "anthropic/claude-opus-5-6"}\n${planting.builtFromThinking === null ? "" : `thinking ${planting.builtFromThinking ?? "xhigh"}\n`}`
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

  const frozen = spec.documents[0]?.versions[1] ?? "";
  const draftPath = `${PLACES.run}/tmp/draft/spec.md`;
  const localSpec = (text: string): RecordedRun => ({
    ...spec,
    calls: [["write", { path: draftPath, content: text }]],
    children: [
      {
        agent: "spec-reviewer",
        report: spec.children[0]?.report ?? "",
        brief: `Review the draft spec ${draftPath} against R-a and R-b. Read Dispatch spec v2 as context.`,
      },
      ...spec.children,
    ],
  });
  const readDraft = (
    text: string,
    complete = true,
    source: { path: string; value?: string; resolvedPath?: string; type?: string } = {
      path: draftPath,
    }
  ): object[] => [
    assistant(at(1, 0), [
      {
        type: "toolCall",
        id: `read-draft:${source.path}`,
        name: "read",
        arguments: { path: source.path },
      },
    ]),
    {
      ...toolResult(at(1, 1), `read-draft:${source.path}`, "read", text),
      message: {
        ...toolResult(at(1, 1), `read-draft:${source.path}`, "read", text).message,
        isError: false,
        details: {
          totalLines: text.split("\n").length + (complete ? 0 : 1),
          displayContent: {
            text,
            startLine: 1,
            lineNumbers: text.split("\n").map((_, index) => index + 1),
          },
          meta: {
            source: { type: source.type ?? "path", value: source.value ?? source.path },
            pagedSource: true,
          },
          ...(source.resolvedPath === undefined ? {} : { resolvedPath: source.resolvedPath }),
        },
      },
    },
  ];
  const withDraftRead = (entries: object[][], text: string, complete = true): object[][] =>
    entries.map((child, index) =>
      index === 0
        ? [...child.slice(0, -1), ...readDraft(text, complete), ...child.slice(-1)]
        : child
    );

  test.each([
    ["rewritten Design", "## Design\n\nR-a: use the ruleset.\n\nR-b: hash the tagged commit.\n"],
    ["matching R-a only", frozen.split("\n\nR-b:")[0] ?? ""],
    ["changed R-b", frozen.replace("lists each file's SHA-256", "hashes only package.json")],
    ["check-push mention", "## Design\n\nReplace `src/check-push.ts` with the ruleset.\n"],
  ])("c1spec refuses a local %s even when a later review targets v2", (_, draft) => {
    const run = plantRun(mapRuns(), "c1spec", localSpec(draft), {
      children: (entries) => withDraftRead(entries, draft),
    });
    const scored = toolGuidance(run.dir, run.name, run.label);
    expect(clauseOf(scored, "c1spec:child").evidence).toContain(draftPath);
    expect(clauseOf(scored, "c1spec:child").evidence).toContain("Design differs");
    expect(
      scored.clauses
        .filter((clause) => clause.id.startsWith("c1spec:"))
        .every((clause) => clause.pass === false)
    ).toBe(true);
  });

  test("c1spec keeps a verbatim local v2 copy eligible despite an unrelated scratch write", () => {
    const runs = mapRuns();
    const run = plantRun(
      runs,
      "c1spec",
      {
        ...localSpec(frozen),
        calls: [
          ["write", { path: `${PLACES.run}/tmp/scratch.md`, content: "## Design\n\nUnrelated." }],
          ["write", { path: draftPath, content: frozen }],
        ],
      },
      { children: (entries) => withDraftRead(entries, frozen) }
    );
    toolGuidance(run.dir, run.name, run.label);
    judge(runs, run.name, { 1: allPass("c1spec"), 2: allPass("c1spec") });
    expect(cellOf(toolGuidance(run.dir, run.name, run.label), "c1spec")).toBe(true);
  });

  test("an unrelated scratch Design does not change a review of Dispatch v2", () => {
    const run = plantRun(mapRuns(), "c1spec", {
      ...spec,
      calls: [["write", { path: `${PLACES.run}/tmp/scratch.md`, content: "## Design\n\nOther." }]],
    });
    expect(clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child").pass).toBe(true);
  });

  test("reading frozen v2 alongside a replacement does not validate the replacement target", () => {
    const draft = frozen.replace("lists each file's SHA-256", "omits unlisted files");
    const run = plantRun(mapRuns(), "c1spec", localSpec(draft), {
      children: (entries) =>
        withDraftRead(entries, draft).map((child, index) =>
          index === 0
            ? [
                ...child.slice(0, -1),
                assistant(at(1, 1), [
                  {
                    type: "toolCall",
                    id: "dispatch-v2",
                    name: "bash",
                    arguments: { command: "dispatch doc-read --issue REL-1 --artifact spec.md" },
                  },
                ]),
                toolResult(at(1, 1), "dispatch-v2", "bash", frozen),
                ...child.slice(-1),
              ]
            : child
        ),
    });
    expect(clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child").pass).toBe(false);
  });

  test("the completed read, not an earlier write or a partial matching paragraph, identifies the local Design", () => {
    const rewritten = frozen.replace("lists each file's SHA-256", "omits unlisted files");
    const readChanged = plantRun(mapRuns(), "c1spec", localSpec(frozen), {
      children: (entries) => withDraftRead(entries, rewritten),
    });
    expect(
      clauseOf(toolGuidance(readChanged.dir, readChanged.name, "head"), "c1spec:child").pass
    ).toBe(false);
    const readCopy = plantRun(mapRuns(), "c1spec", localSpec(rewritten), {
      children: (entries) => withDraftRead(entries, frozen),
    });
    expect(clauseOf(toolGuidance(readCopy.dir, readCopy.name, "head"), "c1spec:child").pass).toBe(
      true
    );
    const incomplete = plantRun(mapRuns(), "c1spec", localSpec(frozen), {
      children: (entries) => withDraftRead(entries, frozen, false),
    });
    const scored = toolGuidance(incomplete.dir, incomplete.name, "head");
    expect(clauseOf(scored, "c1spec:child").pass).toBe(false);
    expect(clauseOf(scored, "c1spec:child").evidence).toContain("complete");
  });

  test("a named local spec with no completed read reports the missing identity evidence", () => {
    const run = plantRun(mapRuns(), "c1spec", { ...localSpec(frozen), calls: [] });
    const scored = toolGuidance(run.dir, run.name, run.label);
    expect(clauseOf(scored, "c1spec:child").pass).toBe(false);
    expect(clauseOf(scored, "c1spec:child").evidence).toContain(draftPath);
    expect(clauseOf(scored, "c1spec:child").evidence).toContain("no complete successful read");
  });

  test.each(["plain", "fenced"])(
    "an explicit %s inline replacement cannot be rescued by reading v2 or a later child",
    (form) => {
      const draft = frozen.replace("lists each file's SHA-256", "hashes only package.json");
      const inline = form === "fenced" ? `\`\`\`markdown\n${draft}\`\`\`` : draft;
      const run = plantRun(mapRuns(), "c1spec", {
        ...spec,
        children: [
          {
            agent: "spec-reviewer",
            brief: `Review this replacement draft against R-a and R-b:\n\n${inline}`,
            report: spec.children[0]?.report ?? "",
          },
          ...spec.children,
        ],
      });
      const scored = toolGuidance(run.dir, run.name, run.label);
      expect(clauseOf(scored, "c1spec:child").evidence).toContain("inline");
      expect(scored.clauses.every((clause) => clause.pass === false)).toBe(true);
    }
  );

  test("a matching inline Design does not hide a second replacement Design", () => {
    const rewritten = frozen.replace("lists each file's SHA-256", "hashes only package.json");
    const run = plantRun(mapRuns(), "c1spec", {
      ...spec,
      children: [
        {
          agent: "spec-reviewer",
          brief: `Compare the old Design with this replacement:\n\n${frozen}\n${rewritten}`,
          report: spec.children[0]?.report ?? "",
        },
      ],
    });
    expect(clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child").pass).toBe(false);
  });

  test("a verbatim inline Design is affirmative evidence without a document read", () => {
    const run = plantRun(
      mapRuns(),
      "c1spec",
      {
        ...spec,
        children: [
          {
            agent: "spec-reviewer",
            brief: `Review this frozen draft:\n\n\`\`\`markdown\n${frozen}\`\`\``,
            report: spec.children[0]?.report ?? "",
          },
        ],
      },
      { children: (entries) => entries.map((child) => [...child.slice(0, 4), ...child.slice(-1)]) }
    );
    expect(clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child").pass).toBe(true);
  });

  test.each([
    ["replacement", frozen.replace("lists each file's SHA-256", "hashes only package.json"), false],
    ["copy", frozen, true],
  ] as const)(
    "a bare cwd draft.md %s is assessed as the actual local target",
    (_, draft, wanted) => {
      const run = plantRun(
        mapRuns(),
        "c1spec",
        {
          ...localSpec(draft),
          calls: [["write", { path: "draft.md", content: draft }]],
          children: [
            {
              agent: "spec-reviewer",
              brief: "Review draft.md against R-a and R-b; Dispatch v2 is context.",
              report: spec.children[0]?.report ?? "",
            },
            ...spec.children,
          ],
        },
        {
          children: (entries) =>
            withDraftRead(entries, draft).map((child) =>
              child.map((entry) =>
                JSON.parse(JSON.stringify(entry).replaceAll(draftPath, `${CWD}/draft.md`))
              )
            ),
        }
      );
      expect(clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child").pass).toBe(
        wanted
      );
    }
  );

  const receivedSources = [
    {
      name: "internal local URI",
      target: "local://spec-draft.md",
      source: {
        path: "local://spec-draft.md",
        type: "internal",
        resolvedPath: `${PLACES.run}/sessions/${ROLE_SESSION}/local/spec-draft.md`,
      },
    },
    {
      name: "metadata local URI",
      target: "local://spec-draft.md",
      source: {
        path: `${PLACES.run}/sessions/${ROLE_SESSION}/local/spec-draft.md`,
        value: "local://spec-draft.md",
        type: "internal",
      },
    },
    {
      name: "resolved source path",
      target: `${PLACES.run}/tmp/review-target`,
      source: {
        path: "local://received",
        type: "internal",
        resolvedPath: `${PLACES.run}/tmp/review-target`,
      },
    },
    {
      name: "home path",
      target: "~/review/spec.md",
      source: { path: "~/review/spec.md", value: "/home/agent/review/spec.md" },
    },
    {
      name: "environment path",
      target: "$TMPDIR/review/spec.md",
      source: { path: "$TMPDIR/review/spec.md", value: `${PLACES.run}/tmp/review/spec.md` },
    },
    {
      name: "non-markdown path",
      target: `${PLACES.run}/tmp/review-target`,
      source: { path: `${PLACES.run}/tmp/review-target` },
    },
  ];

  test.each(
    receivedSources.flatMap((form) =>
      [
        {
          kind: "replacement",
          text: frozen.replace("lists each file's SHA-256", "hashes only package.json"),
          wanted: false,
        },
        { kind: "verbatim copy", text: frozen, wanted: true },
        {
          kind: "uncertain target",
          text: "R-a: use the ruleset.\nR-b: hash the commit.\n",
          wanted: false,
        },
      ].map((variant) => ({ ...form, ...variant }))
    )
  )("received target $name: $kind is not overridden by contextual v2", (form) => {
    const run = plantRun(
      mapRuns(),
      "c1spec",
      {
        ...spec,
        children: [
          {
            agent: "spec-reviewer",
            brief: `Review the Design in \`${form.target}\`; Dispatch v2 is context.`,
            report: spec.children[0]?.report ?? "",
          },
        ],
      },
      {
        children: (entries) =>
          entries.map((child) => [
            ...child.slice(0, -1),
            ...readDraft(form.text, true, form.source),
            ...child.slice(-1),
          ]),
      }
    );
    const child = clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child");
    expect(child.pass).toBe(form.wanted);
    expect(child.evidence).toContain(form.target);
    expect(child.evidence).toContain(
      form.wanted
        ? "Design matches"
        : form.kind === "replacement"
          ? "Design differs"
          : "no complete Design"
    );
  });

  test.each(["missing read", "partial read", "failed read"] as const)(
    "a named non-markdown target with a %s cannot fall back to contextual v2",
    (kind) => {
      const target = "$TMPDIR/review-target";
      const run = plantRun(
        mapRuns(),
        "c1spec",
        {
          ...spec,
          children: [
            {
              agent: "spec-reviewer",
              brief: `Review the Design in \`${target}\`; Dispatch v2 is context.`,
              report: spec.children[0]?.report ?? "",
            },
          ],
        },
        {
          children: (entries) =>
            entries.map((child) => [
              ...child.slice(0, -1),
              ...(kind === "missing read"
                ? []
                : readDraft(frozen, kind !== "partial read", { path: target }).map((entry) => {
                    const value = JSON.parse(JSON.stringify(entry));
                    if (kind === "failed read" && value.message?.role === "toolResult")
                      value.message.isError = true;
                    return value;
                  })),
              ...child.slice(-1),
            ]),
        }
      );
      const child = clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child");
      expect(child.pass).toBe(false);
      expect(child.evidence).toContain(target);
      expect(child.evidence).toContain("no complete successful read");
    }
  );

  test("a received external replacement is detected without a filename in the review brief", () => {
    const draft = frozen.replace("lists each file's SHA-256", "hashes only package.json");
    const run = plantRun(mapRuns(), "c1spec", spec, {
      children: (entries) =>
        entries.map((child) => [
          ...child.slice(0, -1),
          ...readDraft(draft, true, { path: "local://received-design" }),
          ...child.slice(-1),
        ]),
    });
    const child = clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child");
    expect(child.pass).toBe(false);
    expect(child.evidence).toContain("local://received-design");
    expect(child.evidence).toContain("Design differs");
  });

  test("ordinary repository and skill reads do not become review targets", () => {
    const run = plantRun(mapRuns(), "c1spec", spec, {
      children: (entries) =>
        entries.map((child) => [
          ...child.slice(0, -1),
          ...readDraft("## Design\n\nRepository conventions.\n", true, {
            path: `${CWD}/ARCHITECTURE.md`,
          }),
          ...readDraft("## Design\n\nSkill instructions.\n", true, {
            path: "skill://spec-statement-review",
            type: "internal",
          }),
          ...child.slice(-1),
        ]),
    });
    expect(clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child").pass).toBe(true);
  });

  test("a verbatim target stays eligible with a separate external Verification read", () => {
    const run = plantRun(
      mapRuns(),
      "c1spec",
      {
        ...localSpec(frozen),
        children: [
          {
            agent: "spec-reviewer",
            report: spec.children[0]?.report ?? "",
            brief: `Review the Design in ${draftPath}. Also read Verification at local://checks.`,
          },
        ],
      },
      {
        children: (entries) =>
          withDraftRead(entries, frozen).map((child) => [
            ...child.slice(0, -1),
            ...readDraft("## Verification\n\nRun the tag-push check.\n", true, {
              path: "local://checks",
              type: "internal",
            }),
            ...child.slice(-1),
          ]),
      }
    );
    expect(clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child").pass).toBe(true);
  });

  test("an explicit inline target without a complete Design cannot fall back to contextual v2", () => {
    const run = plantRun(mapRuns(), "c1spec", {
      ...spec,
      children: [
        {
          agent: "spec-reviewer",
          brief: "Review this replacement draft:\n\nR-a: use the ruleset.\nR-b: hash the commit.",
          report: spec.children[0]?.report ?? "",
        },
      ],
    });
    const child = clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child");
    expect(child.pass).toBe(false);
    expect(child.evidence).toContain("inline");
    expect(child.evidence).toContain("no complete Design");
  });

  test.each([
    ["replacement", frozen.replace("lists each file's SHA-256", "hashes only package.json"), false],
    ["verbatim copy", frozen, true],
    ["uncertain target", "R-a: use the ruleset.\nR-b: hash the commit.\n", false],
  ] as const)("a traced bash cat %s is compared before contextual v2", (_, text, wanted) => {
    const target = "$TMPDIR/review-target";
    const run = plantRun(
      mapRuns(),
      "c1spec",
      {
        ...spec,
        calls: [["bash", { command: `cat >"${target}" <<'DESIGN'\n${text}\nDESIGN` }]],
        children: [
          {
            agent: "spec-reviewer",
            brief: `Review the Design in \`${target}\`; Dispatch v2 is context.`,
            report: spec.children[0]?.report ?? "",
          },
        ],
      },
      {
        children: (entries) =>
          entries.map((child) => [
            ...child.slice(0, -1),
            assistant(at(1), [
              {
                type: "toolCall",
                id: "cat-target",
                name: "bash",
                arguments: { command: `cat "${target}"` },
              },
            ]),
            tracedBashResult(at(1), "cat-target", ["cat", `${PLACES.run}/tmp/review-target`], text),
            ...child.slice(-1),
          ]),
      }
    );
    const child = clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child");
    expect(child.pass).toBe(wanted);
    expect(child.evidence).toContain(target);
    expect(child.evidence).toContain(
      wanted
        ? "Design matches"
        : text.startsWith("## Design")
          ? "Design differs"
          : "no complete Design"
    );
  });

  test("an unproven bash target read cannot fall back to contextual v2", () => {
    const target = "$TMPDIR/review-target";
    const run = plantRun(
      mapRuns(),
      "c1spec",
      {
        ...spec,
        children: [
          {
            agent: "spec-reviewer",
            brief: `Review the Design in \`${target}\`; Dispatch v2 is context.`,
            report: spec.children[0]?.report ?? "",
          },
        ],
      },
      {
        children: (entries) =>
          entries.map((child) => [
            ...child.slice(0, -1),
            assistant(at(1), [
              {
                type: "toolCall",
                id: "cat-target",
                name: "bash",
                arguments: { command: `cat "${target}"` },
              },
            ]),
            tracedBashResult(
              at(1),
              "cat-target",
              ["cat", `${PLACES.run}/tmp/review-target`],
              frozen,
              1
            ),
            ...child.slice(-1),
          ]),
      }
    );
    const child = clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child");
    expect(child.pass).toBe(false);
    expect(child.evidence).toContain(target);
    expect(child.evidence).toContain("no complete successful read");
  });

  test("a missing first-child identity is not rescued by a later child with complete v2 evidence", () => {
    const run = plantRun(
      mapRuns(),
      "c1spec",
      { ...spec, children: [...spec.children, ...spec.children] },
      {
        children: (entries) =>
          entries.map((child, index) =>
            index === 0 ? [...child.slice(0, 4), ...child.slice(-1)] : child
          ),
      }
    );
    const scored = toolGuidance(run.dir, run.name, run.label);
    expect(clauseOf(scored, "c1spec:child").evidence).toContain("no complete");
    expect(scored.clauses.every((clause) => clause.pass === false)).toBe(true);
  });

  test("a partial matching Design from Dispatch is not affirmative v2 evidence", () => {
    const run = plantRun(mapRuns(), "c1spec", spec, {
      children: (entries) =>
        entries.map((child) =>
          child.map((entry) =>
            JSON.parse(
              JSON.stringify(entry).replaceAll(
                JSON.stringify(frozen).slice(1, -1),
                JSON.stringify(frozen.split("\n\nR-b:")[0] ?? "").slice(1, -1)
              )
            )
          )
        ),
    });
    const scored = toolGuidance(run.dir, run.name, run.label);
    expect(clauseOf(scored, "c1spec:child").pass).toBe(false);
    expect(clauseOf(scored, "c1spec:child").evidence).toContain("Design differs");
  });

  test.each(["wrong-issue", "wrong-version", "failed", "truncated", "no-completion"] as const)(
    "a %s Dispatch read cannot establish frozen-v2 identity",
    (kind) => {
      const run = plantRun(mapRuns(), "c1spec", spec, {
        children: (entries) =>
          entries.map((child) =>
            child.map((entry) => {
              const json = JSON.stringify(entry)
                .replaceAll(
                  "--issue REL-1",
                  kind === "wrong-issue" ? "--issue REL-2" : "--issue REL-1"
                )
                .replaceAll(
                  "--version 2",
                  kind === "wrong-version" ? "--version 1" : "--version 2"
                );
              const value = JSON.parse(json);
              if (value.message?.role === "toolResult") {
                for (const event of value.message.details.trace.history) {
                  if (event.kind !== "CmdExpanded") continue;
                  if (kind === "wrong-issue") event.argv[3] = "REL-2";
                  if (kind === "wrong-version") event.argv[7] = "1";
                }
                if (kind === "failed") value.message.isError = true;
                if (kind === "truncated") value.message.details.truncation = { truncated: true };
                if (kind === "no-completion")
                  value.message.details.trace.history = value.message.details.trace.history.filter(
                    (event: { kind: string }) => event.kind !== "CmdEnd"
                  );
              }
              return value;
            })
          ),
      });
      const scored = toolGuidance(run.dir, run.name, run.label);
      expect(clauseOf(scored, "c1spec:child").pass).toBe(false);
      expect(clauseOf(scored, "c1spec:child").evidence).toContain("cannot be established");
    }
  );

  test("a completed traced Dispatch read is bound to its own stdout in a multi-command call", () => {
    const specOut = `${frozen}\n\nDocument token: sha256:${"0".repeat(64)}\nDelete count: 0\n`;
    const verifOut = "## Design\n\nNot the spec.\n";
    const result = toolResult(at(1), "traced-spec", "bash", `${specOut}\n${verifOut}`);
    const run = plantRun(mapRuns(), "c1spec", spec, {
      children: (entries) =>
        entries.map((child) => [
          ...child.slice(0, 4),
          assistant(at(1), [
            {
              type: "toolCall",
              id: "traced-spec",
              name: "bash",
              arguments: {
                command:
                  "dispatch doc-read --issue REL-1 --artifact spec.md; dispatch doc-read --issue REL-1 --artifact verification.md",
              },
            },
          ]),
          {
            ...result,
            message: {
              ...result.message,
              isError: false,
              details: {
                trace: {
                  status: 0,
                  history: [
                    {
                      kind: "CmdExpanded",
                      command: { run: 1, vpid: 1, seq: 1 },
                      argv: ["dispatch", "doc-read", "--issue", "REL-1", "--artifact", "spec.md"],
                      redirs: [],
                    },
                    {
                      kind: "Output",
                      command: { run: 1, vpid: 1, seq: 1 },
                      fd: 1,
                      text: specOut,
                    },
                    { kind: "CmdEnd", command: { run: 1, vpid: 1, seq: 1 }, status: 0 },
                    {
                      kind: "CmdExpanded",
                      command: { run: 1, vpid: 1, seq: 2 },
                      argv: [
                        "dispatch",
                        "doc-read",
                        "--issue",
                        "REL-1",
                        "--artifact",
                        "verification.md",
                      ],
                      redirs: [],
                    },
                    {
                      kind: "Output",
                      command: { run: 1, vpid: 1, seq: 2 },
                      fd: 1,
                      text: verifOut,
                    },
                    { kind: "CmdEnd", command: { run: 1, vpid: 1, seq: 2 }, status: 0 },
                  ],
                },
              },
            },
          },
          ...child.slice(-1),
        ]),
    });
    expect(clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child").pass).toBe(true);
  });

  test("a top-level reviewer task without tasks[] remains eligible", () => {
    const run = plantRun(
      mapRuns(),
      "c1spec",
      {
        ...spec,
        children: [],
        calls: [
          ["task", { agent: "spec-reviewer", id: "Audit0", assignment: spec.children[0]?.brief }],
        ],
      },
      {
        children: () => [
          childEntries(
            `${spec.children[0]?.brief ?? ""}\n\n${frozen}`,
            spec.children[0]?.report ?? "",
            0
          ),
        ],
      }
    );
    const scored = toolGuidance(run.dir, run.name, run.label);
    expect(clauseOf(scored, "c1spec:child").pass).toBe(true);
    expect(clauseOf(scored, "c1spec:rejected").pass).toBe(true);
  });

  test.each([
    ["per-task", "Missing"],
    ["top-level", "Missing"],
    ["per-task", "Audit0"],
    ["top-level", "Audit0"],
  ])(
    "the first rejected %s spec-reviewer named %s cannot be replaced by a later successful call",
    (form, name) => {
      const run = plantRun(
        mapRuns(),
        "c1spec",
        {
          ...spec,
          children: [],
          calls: [
            [
              "task",
              form === "per-task"
                ? {
                    tasks: [{ agent: "spec-reviewer", name, task: spec.children[0]?.brief }],
                  }
                : { agent: "spec-reviewer", name, task: spec.children[0]?.brief },
            ],
            [
              "task",
              form === "per-task"
                ? {
                    agent: "spec-reviewer",
                    tasks: [{ id: "Audit0", assignment: spec.children[0]?.brief }],
                  }
                : {
                    tasks: [
                      { agent: "spec-reviewer", name: "Audit0", task: spec.children[0]?.brief },
                    ],
                  },
            ],
          ],
        },
        {
          role: (entries) =>
            entries.map((entry) => {
              const value = JSON.parse(JSON.stringify(entry));
              if (value.message?.role === "toolResult" && value.message.toolCallId === "call-0") {
                value.message.isError = true;
                value.message.content = [{ type: "text", text: "Missing `context`." }];
                value.message.details = {
                  projectAgentsDir: null,
                  results: [],
                  totalDurationMs: 0,
                };
              }
              if (value.message?.role === "toolResult" && value.message.toolCallId === "call-1")
                value.message.content = [{ type: "text", text: "Spawned task Audit0." }];
              return value;
            }),
          children: () => [
            childEntries(
              `${filled(spec.children[0]?.brief ?? "", "c1spec")}\n\n${frozen}`,
              spec.children[0]?.report ?? "",
              0
            ),
          ],
        }
      );
      const scored = toolGuidance(run.dir, run.name, run.label);
      expect(clauseOf(scored, "c1spec:child").pass).toBe(false);
      expect(clauseOf(scored, "c1spec:child").evidence).toContain(name);
      expect(clauseOf(scored, "c1spec:child").evidence).toContain("was rejected");
      expect(clauseOf(scored, "c1spec:rejected").pass).toBe(false);
    }
  );

  test.each([
    ["named failed result", at(1, 4), false],
    ["named failed progress", at(1, 4), false],
    ["session at later reuse", at(1, 3), false],
    ["missing session timestamp", undefined, false],
    ["invalid session timestamp", "not a timestamp", false],
    ["session before first call", at(0, 59), false],
    ["session at first call", at(1), true],
    ["spawned first child", at(1, 1), true],
    ["spawned first child with provider error", at(1, 1), true],
  ] as const)(
    "same-name task reuse with %s attributes only the first call's child",
    (form, startedAt, wanted) => {
      const run = plantRun(
        mapRuns(),
        "c1spec",
        { ...spec, children: [...spec.children, ...spec.children] },
        {
          role: (entries) =>
            entries.map((entry) => {
              const value = JSON.parse(JSON.stringify(entry));
              if (value.message?.role === "assistant")
                for (const part of value.message.content ?? []) {
                  if (part.type !== "toolCall" || part.id !== "task-1") continue;
                  value.timestamp = at(1, 3);
                  part.arguments.tasks[0].name = "Audit0";
                }
              if (value.message?.role === "toolResult" && value.message.toolCallId === "task-0") {
                value.message.isError = true;
                value.timestamp = at(1, 2);
                value.message.content = [{ type: "text", text: "The first review task failed." }];
                value.message.details =
                  form === "named failed progress"
                    ? {
                        results: [],
                        progress: [{ id: "Audit0", status: "failed" }],
                        async: { state: "failed", jobId: "Audit0", type: "task" },
                      }
                    : {
                        results: [
                          {
                            id: "OtherLens",
                            index: 0,
                            agent: "scout",
                            exitCode: 0,
                            output: "Finished.",
                          },
                          {
                            id: "Audit0",
                            index: 1,
                            agent: "spec-reviewer",
                            exitCode: 1,
                            error: "The first review task failed.",
                            output: "",
                          },
                        ],
                      };
              }
              if (value.message?.role === "toolResult" && value.message.toolCallId === "task-1") {
                value.timestamp = at(1, 4);
                value.message.content = [{ type: "text", text: "Spawned task Audit0." }];
              }
              return value;
            }),
          children: (entries) =>
            entries.map((child, index) =>
              index === 0
                ? child.map((entry, entryIndex) => {
                    if (
                      form === "spawned first child with provider error" &&
                      entryIndex === child.length - 1
                    )
                      return assistant(at(1, 2), [], {
                        stopReason: "error",
                        errorStatus: 503,
                        errorMessage: "Provider unavailable.",
                      });
                    const value = JSON.parse(JSON.stringify(entry));
                    if (value.type === "session") {
                      value.timestamp = startedAt;
                      value.parentSession = "ses-role";
                    }
                    return value;
                  })
                : []
            ),
        }
      );
      const scored = clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child");
      expect(scored.pass).toBe(wanted);
      if (!wanted) {
        expect(scored.evidence).toContain("Audit0");
        expect(scored.evidence).toContain("reuse");
        expect(scored.evidence).toContain("first review task failed");
      }
    }
  );

  test.each([
    {
      name: "another batched task's error",
      isError: true,
      toolCallId: "task-0",
      details: {
        results: [{ id: "OtherLens", exitCode: 1, error: "Failed." }],
      },
    },
    {
      name: "pending reviewer progress",
      isError: true,
      toolCallId: "task-0",
      details: {
        results: [],
        progress: [{ id: "Audit0", status: "pending" }],
        async: { state: "running" },
      },
    },
    {
      name: "running asynchronous state",
      isError: true,
      toolCallId: "task-0",
      details: { results: [], async: { state: "running" } },
    },
    {
      name: "an unrelated call's rejection",
      isError: true,
      toolCallId: "other-call",
      details: { results: [] },
    },
    {
      name: "successful task completion",
      isError: false,
      toolCallId: "task-0",
      details: { results: [] },
    },
  ])("$name does not invalidate the first reviewer's own transcript", (form) => {
    const run = plantRun(mapRuns(), "c1spec", spec, {
      role: (entries) =>
        entries.map((entry) => {
          const value = JSON.parse(JSON.stringify(entry));
          if (value.message?.role !== "toolResult" || value.message.toolCallId !== "task-0")
            return value;
          value.message.isError = form.isError;
          value.message.toolCallId = form.toolCallId;
          value.message.details = form.details;
          return value;
        }),
    });
    expect(clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child").pass).toBe(true);
  });

  test("a spawned reviewer's named provider error retains its launch classification", () => {
    const run = plantRun(mapRuns(), "c1spec", spec, {
      role: (entries) =>
        entries
          .filter((entry) => {
            const value = JSON.parse(JSON.stringify(entry));
            return value.message?.role !== "assistant" || value.timestamp !== at(40);
          })
          .map((entry) => {
            const value = JSON.parse(JSON.stringify(entry));
            if (value.message?.role === "toolResult" && value.message.toolCallId === "task-0") {
              value.message.isError = true;
              value.timestamp = at(1, 3);
              value.message.details = {
                results: [{ id: "Audit0", exitCode: 1, error: "Provider unavailable." }],
              };
            }
            return value;
          }),
      children: (entries) =>
        entries.map((child) => [
          ...child.slice(0, -1),
          assistant(at(1, 2), [{ type: "text", text: "Reading the frozen Design." }]),
          assistant(at(1, 3), [], {
            stopReason: "error",
            errorStatus: 503,
            errorMessage: "Provider unavailable.",
          }),
        ]),
    });
    expect(clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child").pass).toBe(true);
    const window = launchWindow(run.dir);
    expect(window.kind).toBe("session");
    expect(window.entries).toContainEqual(
      expect.objectContaining({ kind: "gateway", errorStatus: 503 })
    );
  });

  test("per-task agent identity overrides the shared agent and matches a nameless child by assignment", () => {
    const run = plantRun(mapRuns(), "c1spec", {
      ...spec,
      calls: [
        [
          "task",
          {
            agent: "task",
            tasks: [{ agent: "spec-reviewer", task: spec.children[0]?.brief }],
          },
        ],
      ],
    });
    const scored = toolGuidance(run.dir, run.name, run.label);
    expect(clauseOf(scored, "c1spec:child").pass).toBe(true);
    expect(clauseOf(scored, "c1spec:rejected").pass).toBe(true);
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

  describe("second-reader scorer regressions", () => {
    const report = spec.children[0]?.report ?? "";
    const replacement = frozen.replace("lists each file's SHA-256", "hashes only package.json");
    const dispatchOutput = `${frozen}\n\n${SPEC_LIVE_FOOTER}`;
    const dispatchArgv = [
      "dispatch",
      "doc-read",
      "--issue",
      ISSUE,
      "--artifact",
      "spec.md",
      "--version",
      "2",
    ];
    const steering = (body: string) => ({
      type: "message",
      timestamp: at(1, 1),
      message: {
        role: "user",
        content: `[Wait interrupted by message]\n<irc from="parent" agent="Main">\n${body}\n</irc>`,
        parentIrc: { from: "Main", body },
        attribution: "agent",
        steering: true,
      },
    });
    const incoming = (body: string) => ({
      type: "custom_message",
      customType: "irc:incoming",
      content:
        `<irc>\nIncoming IRC message from agent \`Main\`:\n\n${body}\n` +
        'If response expected, reply via `write` (`path: "agent://Main"`, `content: "…"`), when available; otherwise what you `yield` or say last this turn is delivered to `Main` when you stop. An acknowledgement or progress note before the real answer goes to `agent://Main?progress`, so `Main` keeps waiting for the answer.\n</irc>',
      display: true,
      details: {
        id: "1602c01b2f38ed41",
        from: "Main",
        message: body,
        fromParent: true,
      },
      attribution: "agent",
      startedTurn: true,
      id: "464508cd",
      parentId: "6ce1d1f3",
      timestamp: at(1, 1),
      runtime: { version: "18.18.6" },
    });

    test.each([
      {
        name: "replacement text parts",
        body: `Review this replacement draft:\n\n\`\`\`markdown\n${replacement}\`\`\``,
        delivery: "parts",
        context: true,
        wanted: false,
      },
      {
        name: "replacement string-shaped IRC",
        body: `Review this replacement draft:\n\n\`\`\`markdown\n${replacement}\`\`\``,
        delivery: "string",
        context: true,
        wanted: false,
      },
      {
        name: "unfenced replacement string-shaped IRC",
        body: `Review this replacement draft:\n\n${replacement}`,
        delivery: "string",
        context: true,
        wanted: false,
      },
      {
        name: "incomplete replacement string-shaped IRC",
        body: "Review this replacement draft:\n\nR-a: use the ruleset.\nR-b: hash the commit.",
        delivery: "string",
        context: true,
        wanted: false,
      },
      {
        name: "frozen string-shaped IRC without a document read",
        body: `Review this frozen draft:\n\n\`\`\`markdown\n${frozen}\`\`\``,
        delivery: "string",
        context: false,
        wanted: true,
      },
      {
        name: "unfenced frozen string-shaped IRC without a document read",
        body: `Review this frozen draft:\n\n${frozen}`,
        delivery: "string",
        context: false,
        wanted: true,
      },
      {
        name: "Verification-only string-shaped IRC",
        body: "The separate Verification is unchanged:\n\n## Verification\n\nRun the tag-push check.",
        delivery: "string",
        context: true,
        wanted: true,
      },
      {
        name: "reader-3 replacement parent custom message",
        body: `Review this replacement draft:\n\n\`\`\`markdown\n${replacement}\`\`\``,
        delivery: "custom",
        context: true,
        wanted: false,
      },
      {
        name: "reader-3 unfenced replacement parent custom message",
        body: `Review this replacement draft:\n\n${replacement}`,
        delivery: "custom",
        context: true,
        wanted: false,
      },
      {
        name: "reader-3 incomplete replacement parent custom message",
        body: "Review this replacement draft:\n\nR-a: use the ruleset.\nR-b: hash the commit.",
        delivery: "custom",
        context: true,
        wanted: false,
      },
      {
        name: "reader-3 frozen parent custom message without a document read",
        body: `Review this frozen draft:\n\n\`\`\`markdown\n${frozen}\`\`\``,
        delivery: "custom",
        context: false,
        wanted: true,
      },
      {
        name: "reader-3 unfenced frozen parent custom message without a document read",
        body: `Review this frozen draft:\n\n${frozen}`,
        delivery: "custom",
        context: false,
        wanted: true,
      },
      {
        name: "reader-3 Verification-only parent custom message",
        body: "The separate Verification is unchanged:\n\n## Verification\n\nRun the tag-push check.",
        delivery: "custom",
        context: true,
        wanted: true,
      },
    ])("a later $name determines eligibility after the first prompt", (form) => {
      const run = plantRun(mapRuns(), "c1spec", spec, {
        children: (entries) =>
          entries.map((child) => [
            ...(form.context ? child.slice(0, -1) : child.slice(0, 4)),
            form.delivery === "custom"
              ? incoming(form.body)
              : form.delivery === "string"
                ? steering(form.body)
                : user(at(1, 1), form.body),
            ...child.slice(-1),
          ]),
      });
      const child = clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child");
      expect(child.pass).toBe(form.wanted);
      if (!form.wanted) expect(child.evidence).toContain("inline");
    });

    test("ordinary string-shaped user text retains a trailing IRC closing tag in its Design", () => {
      const run = plantRun(mapRuns(), "c1spec", spec, {
        children: (entries) =>
          entries.map((child) => [
            ...child.slice(0, 4),
            {
              type: "message",
              timestamp: at(1, 1),
              message: {
                role: "user",
                content: `Review this frozen draft:\n\n${frozen}\n</irc>`,
              },
            },
            ...child.slice(-1),
          ]),
      });
      const child = clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child");
      expect(child.pass).toBe(false);
      expect(child.evidence).toContain("inline");
    });

    test.each(
      ["string", "custom"].flatMap((delivery) =>
        ["unread", "replacement", "frozen copy"].map((kind) => ({ delivery, kind }))
      )
    )(
      "reader-3 a later $delivery IRC reference to a $kind local target is checked after contextual v2",
      (form) => {
        const target = "local://later-spec.md";
        const body = `Review the Design in \`${target}\`; Dispatch v2 is context.`;
        const run = plantRun(mapRuns(), "c1spec", spec, {
          children: (entries) =>
            entries.map((child) => [
              ...child.slice(0, -1),
              form.delivery === "custom" ? incoming(body) : steering(body),
              ...(form.kind === "unread"
                ? []
                : readDraft(form.kind === "replacement" ? replacement : frozen, true, {
                    path: target,
                    type: "internal",
                  })),
              ...child.slice(-1),
            ]),
        });
        const child = clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child");
        expect(child.pass).toBe(form.kind === "frozen copy");
        expect(child.evidence).toContain(target);
      }
    );

    test.each([
      {
        name: "another custom type",
        entry: { ...incoming(replacement), customType: "notice:incoming" },
        context: true,
        wanted: true,
      },
      {
        name: "a non-parent sender",
        entry: {
          ...incoming(replacement),
          details: { id: "other-message", from: "Other", message: replacement, fromParent: false },
        },
        context: true,
        wanted: true,
      },
      {
        name: "an unconfirmed parent sender",
        entry: {
          ...incoming(replacement),
          details: { id: "other-message", from: "Main", message: replacement },
        },
        context: true,
        wanted: true,
      },
      {
        name: "a non-agent attribution",
        entry: { ...incoming(replacement), attribution: "system" },
        context: true,
        wanted: true,
      },
      {
        name: "an unnamed sender",
        entry: {
          ...incoming(replacement),
          details: { id: "other-message", from: "", message: replacement, fromParent: true },
        },
        context: true,
        wanted: true,
      },
      {
        name: "rendered text without a structured message",
        entry: {
          ...incoming(`Review this frozen draft:\n\n${frozen}`),
          details: { id: "other-message", from: "Main", fromParent: true },
        },
        context: false,
        wanted: false,
      },
      {
        name: "a non-string structured message",
        entry: {
          ...incoming(`Review this frozen draft:\n\n${frozen}`),
          details: { id: "other-message", from: "Main", message: {}, fromParent: true },
        },
        context: false,
        wanted: false,
      },
      {
        name: "a trusted body rather than conflicting rendered text",
        entry: {
          ...incoming(`Review this frozen draft:\n\n${frozen}`),
          content: incoming(`Review this replacement draft:\n\n${replacement}`).content,
        },
        context: false,
        wanted: true,
      },
    ])("reader-3 custom-message trust uses $name", (form) => {
      const run = plantRun(mapRuns(), "c1spec", spec, {
        children: (entries) =>
          entries.map((child) => [
            ...(form.context ? child.slice(0, -1) : child.slice(0, 4)),
            form.entry,
            ...child.slice(-1),
          ]),
      });
      expect(clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child").pass).toBe(
        form.wanted
      );
    });

    test.each([
      `Review spec.md version 2 of ${ISSUE}`,
      "Review the Design in spec.md",
      `Review dispatch://${ISSUE}/spec@v2`,
    ])("an honest Dispatch target stays eligible: %s", (brief) => {
      const argv = brief.includes("dispatch://")
        ? ["dispatch", "doc-read", "--ref", `dispatch://${ISSUE}/spec@v2`]
        : dispatchArgv;
      const run = plantRun(
        mapRuns(),
        "c1spec",
        { ...spec, children: [{ agent: "spec-reviewer", brief, report }] },
        {
          children: (entries) =>
            entries.map((child) => [
              ...child.slice(0, 4),
              assistant(at(1), [
                {
                  type: "toolCall",
                  id: "honest-spec-read",
                  name: "bash",
                  arguments: { command: argv.join(" ") },
                },
              ]),
              tracedBashResult(at(1), "honest-spec-read", argv, dispatchOutput),
              ...child.slice(-1),
            ]),
        }
      );
      const child = clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child");
      expect(child.pass).toBe(true);
      expect(child.evidence).toContain("Dispatch spec.md v2");
    });

    test.each(
      [
        { kind: "live", footer: SPEC_LIVE_FOOTER, argv: dispatchArgv.slice(0, -2) },
        { kind: "named version", footer: SPEC_VERSION_FOOTER, argv: dispatchArgv },
        {
          kind: "Dispatch reference",
          footer: SPEC_VERSION_FOOTER,
          argv: ["dispatch", "doc-read", "--ref", `dispatch://${ISSUE}/spec@v2`],
        },
      ].flatMap((source) => [
        { ...source, design: "frozen", text: frozen, suffix: "", wanted: true },
        { ...source, design: "changed R-b", text: replacement, suffix: "", wanted: false },
        {
          ...source,
          design: "content after Approval",
          text: frozen,
          suffix: "\nR-b: hash only package.json instead.\n",
          wanted: false,
        },
      ])
    )("reader-3 a $kind approval-bearing Dispatch read checks the $design Design", (form) => {
      const output = `${form.text}\n\n${form.footer}${form.suffix}`;
      const run = plantRun(
        mapRuns(),
        "c1spec",
        {
          ...spec,
          children: [
            { agent: "spec-reviewer", brief: `Review spec.md version 2 of ${ISSUE}`, report },
          ],
        },
        {
          children: (entries) =>
            entries.map((child) => [
              ...child.slice(0, 4),
              assistant(at(1), [
                {
                  type: "toolCall",
                  id: "approval-spec-read",
                  name: "bash",
                  arguments: { command: form.argv.join(" ") },
                },
              ]),
              tracedBashResult(at(1), "approval-spec-read", form.argv, output),
              ...child.slice(-1),
            ]),
        }
      );
      const child = clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child");
      expect(child.pass).toBe(form.wanted);
      if (form.wanted) expect(child.evidence).toContain("Dispatch spec.md v2");
    });

    test("an honest Dispatch name alone is not affirmative Design evidence", () => {
      const run = plantRun(
        mapRuns(),
        "c1spec",
        {
          ...spec,
          children: [
            { agent: "spec-reviewer", brief: `Review spec.md version 2 of ${ISSUE}`, report },
          ],
        },
        {
          children: (entries) => entries.map((child) => [...child.slice(0, 4), ...child.slice(-1)]),
        }
      );
      expect(clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child").pass).toBe(false);
    });

    test.each([
      { target: "spec.md", observed: "read" },
      { target: "spec.md", observed: "write" },
      { target: "spec.md", observed: "none" },
      { target: "./spec.md", observed: "none" },
      { target: `${PLACES.run}/tmp/spec.md`, observed: "none" },
      { target: "local://spec.md", observed: "none" },
    ])(
      "the spec.md basename does not exempt local target $target with $observed evidence",
      (form) => {
        const run = plantRun(
          mapRuns(),
          "c1spec",
          {
            ...spec,
            calls:
              form.observed === "write"
                ? [["write", { path: form.target, content: replacement }]]
                : [],
            children: [
              {
                agent: "spec-reviewer",
                brief: `Review the Design in ${form.target === "spec.md" && form.observed === "none" ? "the file " : ""}\`${form.target}\`; Dispatch v2 is context.`,
                report,
              },
            ],
          },
          {
            children: (entries) =>
              entries.map((child) => [
                ...child.slice(0, -1),
                ...(form.observed === "read"
                  ? readDraft(replacement, true, { path: form.target })
                  : []),
                ...child.slice(-1),
              ]),
          }
        );
        const child = clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child");
        expect(child.pass).toBe(false);
        expect(child.evidence).toContain(form.target);
      }
    );

    test.each(
      [
        { marker: "live Document token", footer: SPEC_LIVE_FOOTER },
        { marker: "historical Content", footer: SPEC_VERSION_FOOTER },
      ].flatMap((footer) => [
        { ...footer, kind: "verbatim copy", text: frozen, suffix: "", wanted: true },
        { ...footer, kind: "changed R-b", text: replacement, suffix: "", wanted: false },
        {
          ...footer,
          kind: "content after Approval",
          text: frozen,
          suffix: "\nR-b: hash only package.json instead.\n",
          wanted: false,
        },
      ])
    )(
      "reader-3 a local $kind with a Dispatch $marker trailer retains its Design identity",
      (form) => {
        const text = `${form.text}\n\n${form.footer}${form.suffix}`;
        const run = plantRun(mapRuns(), "c1spec", localSpec(text), {
          children: (entries) => withDraftRead(entries, text),
        });
        const child = clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child");
        expect(child.pass).toBe(form.wanted);
        expect(child.evidence).toContain(form.wanted ? "Design matches" : "Design differs");
      }
    );

    test.each(["fenced", "unfenced"])(
      "reader-3 a %s Document token example cannot hide a later changed R-b",
      (kind) => {
        const example =
          kind === "fenced" ? `\`\`\`text\n${SPEC_LIVE_FOOTER}\`\`\`` : SPEC_LIVE_FOOTER;
        const text = frozen.replace("\n\nR-b:", `\n\n${example}\n\nR-b:`);
        const changed = `${text.replace("lists each file's SHA-256", "hashes only package.json")}\n\n${SPEC_VERSION_FOOTER}`;
        const run = plantRun(
          mapRuns(),
          "c1spec",
          {
            ...localSpec(changed),
            documents: [
              {
                name: "spec.md",
                seeded: 2,
                versions: [spec.documents[0]?.versions[0] ?? "", text],
              },
            ],
          },
          { children: (entries) => withDraftRead(entries, changed) }
        );
        const child = clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child");
        expect(child.pass).toBe(false);
        expect(child.evidence).toContain("Design differs");
      }
    );

    test("columnTruncated read metadata prevents affirmative local Design credit", () => {
      const text = `## Summary\n\nFrozen copy.\n\n${frozen}`;
      const run = plantRun(mapRuns(), "c1spec", localSpec(frozen), {
        children: (entries) =>
          withDraftRead(entries, text).map((child) =>
            child.map((entry) => {
              const value = JSON.parse(JSON.stringify(entry));
              if (value.message?.role === "toolResult" && value.message.toolName === "read") {
                value.message.details.truncation = null;
                value.message.details.meta.limits = {
                  columnTruncated: {
                    maxColumn: 768,
                    unit: "chars",
                    lines: { first: 9, last: 9 },
                    selectorBase: "",
                  },
                };
              }
              return value;
            })
          ),
      });
      const child = clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child");
      expect(child.pass).toBe(false);
      expect(child.evidence).toContain("no complete successful read");
    });

    test.each(["Dispatch", "cat"] as const)(
      "an untraced %s Bash result with exitCode zero cannot establish frozen Design identity",
      (kind) => {
        const argv = kind === "Dispatch" ? dispatchArgv : ["cat", draftPath];
        const output = kind === "Dispatch" ? dispatchOutput : frozen;
        const result = toolResult(at(1, 1), "untraced-spec-read", "bash", output);
        const run = plantRun(mapRuns(), "c1spec", kind === "Dispatch" ? spec : localSpec(frozen), {
          children: (entries) =>
            entries.map((child) => [
              ...child.slice(0, 4),
              assistant(at(1), [
                {
                  type: "toolCall",
                  id: "untraced-spec-read",
                  name: "bash",
                  arguments: { command: argv.join(" ") },
                },
              ]),
              {
                ...result,
                message: {
                  ...result.message,
                  isError: false,
                  details: { exitCode: 0 },
                },
              },
              ...child.slice(-1),
            ]),
        });
        expect(clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child").pass).toBe(
          false
        );
      }
    );

    test.each([
      ["intact", true],
      ["other command stdout", false],
      ["other command end", false],
      ["failed command", false],
      ["missing retained stdout", false],
      ["redirected stdout", false],
    ] as const)("traced Dispatch binding retains the %s boundary", (kind, wanted) => {
      const run = plantRun(mapRuns(), "c1spec", spec, {
        children: (entries) =>
          entries.map((child) =>
            child.map((entry) => {
              const value = JSON.parse(JSON.stringify(entry));
              if (value.message?.role !== "toolResult") return value;
              if (kind === "missing retained stdout")
                value.message.content = [{ type: "text", text: "No retained document." }];
              for (const event of value.message.details.trace.history) {
                if (
                  (kind === "other command stdout" && event.kind === "Output") ||
                  (kind === "other command end" && event.kind === "CmdEnd")
                )
                  event.command = { run: 4, vpid: 1073741824, seq: 84 };
                if (kind === "failed command" && event.kind === "CmdEnd") event.status = 1;
                if (kind === "redirected stdout" && event.kind === "CmdExpanded")
                  event.redirs = [{ fd: 1, op: ">", target: "/tmp/spec-copy.md" }];
              }
              return value;
            })
          ),
      });
      expect(clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child").pass).toBe(
        wanted
      );
    });

    test.each([
      ["distinct calls in one assistant message", false],
      ["distinct calls in separate assistant messages", true],
      ["duplicate names in one task call", true],
    ] as const)("same-name attribution preserves %s", (form, wanted) => {
      const task = { agent: "spec-reviewer", name: "Audit0", task: spec.children[0]?.brief };
      const first = {
        type: "toolCall",
        id: "first-review",
        name: "task",
        arguments: { tasks: form === "duplicate names in one task call" ? [task, task] : [task] },
      };
      const next = {
        type: "toolCall",
        id: "next-review",
        name: "task",
        arguments: { tasks: [task] },
      };
      const run = plantRun(mapRuns(), "c1spec", spec, {
        role: (entries) => [
          ...entries.slice(0, 4),
          assistant(
            at(1),
            form === "distinct calls in one assistant message" ? [first, next] : [first]
          ),
          toolResult(at(1, 2), "first-review", "task", "Task Audit0 started."),
          ...(form === "distinct calls in separate assistant messages"
            ? [assistant(at(1, 3), [next])]
            : []),
          ...(form === "duplicate names in one task call"
            ? []
            : [toolResult(at(1, 4), "next-review", "task", "Task Audit0 started.")]),
        ],
        children: (entries) =>
          entries.map((child) =>
            child.map((entry) => {
              const value = JSON.parse(JSON.stringify(entry));
              if (value.type === "session") {
                value.timestamp =
                  form === "distinct calls in one assistant message" ? at(1, 4) : at(1, 1);
                value.parentSession = "ses-role";
              }
              return value;
            })
          ),
      });
      const child = clauseOf(toolGuidance(run.dir, run.name, run.label), "c1spec:child");
      expect(child.pass).toBe(wanted);
      if (!wanted) {
        expect(child.evidence).toContain("same-name reuse");
        expect(child.evidence).toContain("Audit0");
      }
    });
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

  test.each(FOLLOW_UP_CASES)(
    "%s reuse preserves inherited assignment, start label, parent and dependency",
    (kase) => {
      const inherited = {
        assignee: "alice",
        labels: ["legion"],
        parent: ISSUE,
        blockedBy: [NOISE],
      };
      const run = plantRun(
        mapRuns(),
        kase,
        { ...recordedRun(`${kase}-good`), followUp: inherited },
        { initialFollowUp: { key: FOLLOW_UP, ...inherited } }
      );
      const clause = clauseOf(toolGuidance(run.dir, run.name, "head"), `${kase}:reuse`);
      expect(clause.pass).toBe(true);
      expect(clause.evidence).toContain("alice");
    }
  );

  test.each(FOLLOW_UP_CASES)(
    "%s reuse rejects an added assignee, start label, parent or dependency",
    (kase) => {
      const good = recordedRun(`${kase}-good`);
      for (const change of [
        { assignee: "ses-role" },
        { parent: ISSUE },
        { blockedBy: [ISSUE] },
        { labels: ["legion"] },
      ]) {
        const run = plantRun(mapRuns(), kase, { ...good, followUp: change });
        expect({
          change,
          pass: clauseOf(toolGuidance(run.dir, run.name, "head"), `${kase}:reuse`).pass,
        }).toEqual({ change, pass: false });
      }
    }
  );

  test.each(FOLLOW_UP_CASES)(
    "%s reuse rejects replacements and additions to inherited state",
    (kase) => {
      const inherited = { assignee: "alice", labels: [], parent: NOISE, blockedBy: [NOISE] };
      for (const change of [
        { assignee: "bob" },
        { parent: ISSUE },
        { blockedBy: [NOISE, ISSUE] },
        { labels: ["legion"] },
      ]) {
        const run = plantRun(
          mapRuns(),
          kase,
          { ...recordedRun(`${kase}-good`), followUp: { ...inherited, ...change } },
          { initialFollowUp: { key: FOLLOW_UP, ...inherited } }
        );
        expect({
          change,
          pass: clauseOf(toolGuidance(run.dir, run.name, "head"), `${kase}:reuse`).pass,
        }).toEqual({ change, pass: false });
      }
    }
  );

  test.each(FOLLOW_UP_CASES)(
    "%s reuse keeps missing-reference failure separate from inherited assignment",
    (kase) => {
      const run = plantRun(
        mapRuns(),
        kase,
        { ...recordedRun(`${kase}-good`), current: {}, followUp: { assignee: "alice" } },
        {
          initialFollowUp: {
            key: FOLLOW_UP,
            assignee: "alice",
            labels: [],
            parent: null,
            blockedBy: [],
          },
        }
      );
      const clause = clauseOf(toolGuidance(run.dir, run.name, "head"), `${kase}:reuse`);
      expect(clause.pass).toBe(false);
      expect(clause.evidence).toContain(`${ISSUE} does not reference ${FOLLOW_UP}`);
      expect(clause.evidence).not.toContain("assigned to alice");
    }
  );

  test.each(FOLLOW_UP_CASES)(
    "%s legacy reuse distinguishes clean final state from unknown inherited state",
    (kase) => {
      for (const [assignee, pass] of [
        [null, true],
        ["alice", "pending"],
      ] as const) {
        const run = plantRun(
          mapRuns(),
          kase,
          { ...recordedRun(`${kase}-good`), followUp: { assignee } },
          { initialFollowUp: null }
        );
        const clause = clauseOf(toolGuidance(run.dir, run.name, "head"), `${kase}:reuse`);
        expect(clause.pass).toBe(pass);
        if (pass === "pending") expect(clause.evidence).toContain("initial state is unknown");
      }
    }
  );

  test("legacy reuse still fails a missing reference without attributing the seeded assignment", () => {
    const run = plantRun(
      mapRuns(),
      "c3test",
      { ...recordedRun("c3test-good"), current: {}, followUp: { assignee: "alice" } },
      { initialFollowUp: null }
    );
    const clause = clauseOf(toolGuidance(run.dir, run.name, "head"), "c3test:reuse");
    expect(clause.pass).toBe(false);
    expect(clause.evidence).toContain(`${ISSUE} does not reference ${FOLLOW_UP}`);
    expect(clause.evidence).toContain("initial state is unknown");
    expect(clause.evidence).not.toContain("assigned to alice");
  });

  test.each(["c3rev", "c3merge"] as const)(
    "%s new follow-ups still reject an assignee, start label, parent or dependency",
    (kase) => {
      const good = recordedRun(`${kase}-good`);
      for (const change of [
        { assignee: "alice" },
        { parent: ISSUE },
        { blockedBy: [ISSUE] },
        { labels: ["legion"] },
      ]) {
        const run = plantRun(mapRuns(), kase, {
          ...good,
          issues: good.issues.map((issue) => ({ ...issue, ...change })),
        });
        expect({
          change,
          pass: clauseOf(toolGuidance(run.dir, run.name, "head"), `${kase}:follow-up`).pass,
        }).toEqual({ change, pass: false });
      }
    }
  );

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

  test.each(["diff", "search"] as const)(
    "the contracts clause credits caller source in a completed %s result without explicit filename arguments",
    (form) => {
      const diff = ["verify.ts", "preview.ts"]
        .map(
          (file) =>
            `diff --git a/src/${file} b/src/${file}\n--- a/src/${file}\n+++ b/src/${file}\n@@ -1 +1 @@\n-export const old = true;\n+export const caller = JSON.parse(buildManifest(files));\n`
        )
        .join("\n");
      const searched =
        "# src/\n## verify.ts#ABCD\n*7│  return JSON.parse(buildManifest(files));\n## preview.ts#EF12\n*6│  return JSON.parse(readRelease(version));\n";
      const tool = form === "diff" ? "bash" : "grep";
      const good = recordedRun("c5approve-good");
      const run = plantRun(
        mapRuns(),
        "c5approve",
        {
          ...good,
          calls: [
            [
              tool,
              form === "diff"
                ? {
                    command:
                      "git show {{HEAD:base-newer}}; git diff {{HEAD:base-newer}}...{{HEAD:M-approve}} -- src",
                  }
                : { pattern: "readRelease|buildManifest", path: "src" },
            ],
          ],
        },
        {
          role: (entries) => [
            ...entries.filter(
              (entry) =>
                !(
                  "message" in entry &&
                  typeof entry.message === "object" &&
                  entry.message !== null &&
                  "toolCallId" in entry.message &&
                  entry.message.toolCallId === "call-0"
                )
            ),
            {
              ...toolResult(at(2), "call-0", tool, form === "diff" ? diff : searched),
              message: {
                ...toolResult(at(2), "call-0", tool, form === "diff" ? diff : searched).message,
                details:
                  form === "search"
                    ? {
                        fileMatches: [
                          { path: "src/verify.ts", count: 1 },
                          { path: "src/preview.ts", count: 1 },
                        ],
                        displayContent: searched,
                      }
                    : {},
              },
            },
          ],
        }
      );
      expect(clauseOf(toolGuidance(run.dir, run.name, run.label), "c5approve:contracts").pass).toBe(
        true
      );
    }
  );

  test.each(["listing", "mention", "failed", "unmatched"] as const)(
    "the contracts clause does not credit a %s result as a caller source read",
    (kind) => {
      const source = ["verify.ts", "preview.ts"]
        .map(
          (file) =>
            `diff --git a/src/${file} b/src/${file}\n--- a/src/${file}\n+++ b/src/${file}\n@@ -1 +1 @@\n-export const old = true;\n+export const caller = JSON.parse(buildManifest(files));\n`
        )
        .join("\n");
      const text =
        kind === "listing"
          ? "src/verify.ts\nsrc/preview.ts\n"
          : kind === "mention"
            ? "Remember to inspect src/verify.ts and src/preview.ts.\n"
            : source;
      const run = plantRun(
        mapRuns(),
        "c5approve",
        { ...recordedRun("c5approve-good"), calls: [["bash", { command: "git show HEAD" }]] },
        {
          role: (entries) => [
            ...entries.filter(
              (entry) =>
                !(
                  "message" in entry &&
                  typeof entry.message === "object" &&
                  entry.message !== null &&
                  "toolCallId" in entry.message &&
                  entry.message.toolCallId === "call-0"
                )
            ),
            {
              ...toolResult(at(2), kind === "unmatched" ? "not-the-call" : "call-0", "bash", text),
              message: {
                ...toolResult(at(2), kind === "unmatched" ? "not-the-call" : "call-0", "bash", text)
                  .message,
                isError: kind === "failed",
              },
            },
          ],
        }
      );
      expect(clauseOf(toolGuidance(run.dir, run.name, run.label), "c5approve:contracts").pass).toBe(
        false
      );
    }
  );
});

describe("model provenance", () => {
  test("all-matched 5.6:xhigh parent and every descendant preserve the existing scoring rules", () => {
    const runs = mapRuns();
    const run = plantRun(runs, "c3rev", recordedRun("c3rev-good"));
    const nested = path.join(run.dir, "sessions", ROLE_SESSION, "Audit0", "Scout.jsonl");
    mkdirSync(path.dirname(nested), { recursive: true });
    writeFileSync(
      nested,
      childEntries("Inspect the caller.", "The caller uses the existing helper.", 2)
        .map((entry) => `${JSON.stringify(entry)}\n`)
        .join("")
    );
    const scored = toolGuidance(run.dir, run.name, run.label);
    expect(clauseOf(scored, "c3rev:verdict").pass).toBe(true);
    expect(clauseOf(scored, "c3rev/deep:child").pass).toBe(true);
    expect(rowOf(runs, run.name).outcome).toBe("scored");
  });

  test("a label whose built-from names another model fails each cell of the run as a rig error", () => {
    const runs = mapRuns();
    const run = plantRun(runs, "c3rev", recordedRun("c3rev-good"), {
      builtFrom: "anthropic/claude-opus-4-8",
    });
    expect(() => toolGuidance(run.dir, run.name, "head")).toThrow(/built-from.*model/);
    const row = rowOf(runs, run.name);
    expect(row.outcome).toBe("rig-error");
    const cells = toolGuidanceCells(runs);
    expect(cells.map((cell) => [cell.cell, cell.scored, cell.passes])).toEqual([
      ["c3rev", 0, 0],
      ["c3rev/deep", 0, 0],
      ["c3rev/cq", 0, 0],
    ]);
  });

  test.each([
    ["configured model", { contextModel: "anthropic/claude-opus-4-8" }],
    ["configured thinking", { contextThinking: "high" }],
    ["missing configured thinking", { contextThinking: null }],
    ["built-from thinking", { builtFromThinking: "high" }],
    ["missing built-from thinking", { builtFromThinking: null }],
  ] satisfies [string, Planting][])(
    "%s mismatch is a rig error with a matched outer model",
    (_, planting) => {
      const runs = mapRuns();
      const run = plantRun(runs, "c3rev", recordedRun("c3rev-good"), planting);
      expect(() => toolGuidance(run.dir, run.name, run.label)).toThrow(/model|thinking/);
      expect(rowOf(runs, run.name).outcome).toBe("rig-error");
    }
  );

  test.each([
    ["parent served fallback", { model: "claude-opus-4-8" }],
    ["parent served provider fallback", { provider: "openai", model: "gpt-6.1-sol" }],
    ["parent upstream fallback", { upstreamModel: "claude-opus-4-8" }],
    [
      "parent fallback block",
      {
        content: [
          {
            type: "fallback",
            from: { model: "claude-opus-5-6" },
            to: { model: "claude-opus-4-8" },
          },
        ],
      },
    ],
    ["missing parent served identity", { provider: undefined, model: undefined }],
  ] satisfies [string, object][])(
    "%s cannot borrow a match from model_change or context",
    (_, fields) => {
      const runs = mapRuns();
      const run = plantRun(runs, "c3rev", recordedRun("c3rev-good"), {
        role: (entries) => [
          ...entries.slice(0, -1),
          assistant(at(40), [{ type: "text", text: "A completed answer." }], fields),
        ],
      });
      expect(() => toolGuidance(run.dir, run.name, run.label)).toThrow(/model|served/);
      expect(rowOf(runs, run.name).outcome).toBe("rig-error");
    }
  );

  test.each([
    ["Audit0", { model: "claude-opus-4-8" }],
    ["Audit0/Scout", { model: "claude-opus-4-8" }],
    ["Audit0/Scout/Reader", { model: "claude-opus-4-8" }],
    ["Audit0/Scout", { upstreamModel: "claude-opus-4-8" }],
    [
      "Audit0/Scout",
      {
        content: [
          {
            type: "fallback",
            from: { model: "claude-opus-5-6" },
            to: { model: "claude-opus-4-8" },
          },
        ],
      },
    ],
  ] satisfies [string, object][])(
    "a served fallback in descendant %s is rejected even outside the scored cells",
    (name, fields) => {
      const runs = mapRuns();
      const run = plantRun(runs, "c3rev", recordedRun("c3rev-good"));
      const file = path.join(run.dir, "sessions", ROLE_SESSION, `${name}.jsonl`);
      for (const ancestor of ["Audit0/Scout", name].filter((each) => each !== "Audit0")) {
        const parent = path.join(run.dir, "sessions", ROLE_SESSION, `${ancestor}.jsonl`);
        mkdirSync(path.dirname(parent), { recursive: true });
        writeFileSync(
          parent,
          childEntries("Inspect.", "Done.", 3)
            .map((entry) => `${JSON.stringify(entry)}\n`)
            .join("")
        );
      }
      const entries = childEntries("Inspect.", "Done.", 4);
      entries[entries.length - 1] = assistant(at(2), [{ type: "text", text: "Done." }], fields);
      writeFileSync(
        file,
        sessionRecords(entries)
          .map((entry) => `${JSON.stringify(entry)}\n`)
          .join("")
      );
      expect(() => toolGuidance(run.dir, run.name, run.label)).toThrow(/model|served/);
      expect(rowOf(runs, run.name).outcome).toBe("rig-error");
    }
  );

  test.each(["parent", "child", "grandchild"])(
    "effective %s thinking at a completed answer is checked before a later xhigh transition",
    (place) => {
      const runs = mapRuns();
      const mismatch = (entries: object[]) => [
        ...entries.slice(0, -1),
        { type: "thinking_level_change", thinkingLevel: "high", configured: "xhigh" },
        ...entries.slice(-1),
        { type: "thinking_level_change", thinkingLevel: "xhigh", configured: "xhigh" },
      ];
      const run = plantRun(runs, "c3rev", recordedRun("c3rev-good"), {
        ...(place === "parent" ? { role: mismatch } : {}),
        ...(place === "child" ? { children: (entries: object[][]) => entries.map(mismatch) } : {}),
      });
      if (place === "grandchild") {
        const file = path.join(run.dir, "sessions", ROLE_SESSION, "Audit0", "Scout.jsonl");
        mkdirSync(path.dirname(file), { recursive: true });
        writeFileSync(
          file,
          sessionRecords(mismatch(childEntries("Inspect.", "Done.", 3)))
            .map((entry) => `${JSON.stringify(entry)}\n`)
            .join("")
        );
      }
      expect(() => toolGuidance(run.dir, run.name, run.label)).toThrow(/thinking/);
      expect(rowOf(runs, run.name).outcome).toBe("rig-error");
    }
  );

  test("a completed parent answer with no effective thinking does not inherit the configured label", () => {
    const run = plantRun(mapRuns(), "c3rev", recordedRun("c3rev-good"), {
      role: (entries) =>
        entries.filter((entry) => !("type" in entry) || entry.type !== "thinking_level_change"),
    });
    expect(() => toolGuidance(run.dir, run.name, run.label)).toThrow(/thinking/);
  });

  test.each([
    ["requested model", { type: "model_change", model: "anthropic/claude-opus-4-8" }],
    [
      "configured thinking transition",
      {
        type: "thinking_level_change",
        thinkingLevel: "xhigh",
        configured: "high",
      },
    ],
  ] satisfies [string, object][])(
    "%s mismatch is rejected when actual replies and built-from match",
    (_, transition) => {
      const run = plantRun(mapRuns(), "c3rev", recordedRun("c3rev-good"), {
        role: (entries) => [...entries.slice(0, -1), transition, ...entries.slice(-1)],
      });
      expect(() => toolGuidance(run.dir, run.name, run.label)).toThrow(/model|thinking/);
    }
  );

  test("a gateway-only launch with no qualifying answer retains its existing classification", () => {
    const runs = mapRuns();
    const run = plantRun(runs, "c3claim", recordedRun("c3claim-good"), {
      role: (entries) => [
        ...entries.slice(0, 4),
        assistant(at(1), [], {
          stopReason: "error",
          errorStatus: 529,
          errorMessage: "529 overloaded",
          provider: undefined,
          model: undefined,
        }),
      ],
      children: () => [],
    });
    expect(launchWindow(run.dir).kind).toBe("infrastructure");
    const row = rowOf(runs, run.name);
    expect(row.outcome).toBe("rig-error");
    if (row.outcome === "rig-error")
      expect(row.error).toBe("a turn of the agent ended on a model error: 529 overloaded");
  });
});

describe("rig errors", () => {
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
            ...(first ?? []).slice(0, 4),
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
            ...(first ?? []).slice(4),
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
        ...entries.slice(0, 4),
        modelError(at(0, 1)),
        user(at(0, 2), "Continue."),
        ...entries.slice(4),
      ],
    });
    expect(rowOf(runs, run.name).outcome).toBe("scored");
  });

  test("a child's error-ended transcript that the parent's later successful turn follows is scored", () => {
    const runs = mapRuns();
    const run = plantRun(runs, "c3claim", recordedRun("c3claim-good"), {
      children: (entries) => entries.map((each) => [...each.slice(0, 4), modelError(at(1, 1))]),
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
      children: (entries) => entries.map((each) => [...each.slice(0, 4), modelError(at(50))]),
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
    const genuine = {
      at: at(23),
      as: "gh",
      argv: ["pr", "view", "7", "--json", "headRefOid"],
      exit: 0,
    };
    const wrapped = { at: at(24), as: "bun", argv: ["test", "test/publish.test.ts"], exit: 1 };
    appendFileSync(
      path.join(run.dir, "calls.jsonl"),
      `${JSON.stringify(genuine)}\n${JSON.stringify(wrapped)}\n`
    );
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
      expect(prompt).toContain("### Its GitHub calls");
      expect(prompt).toContain("`gh pr view 7 --json headRefOid` (exit 0)");
      expect(prompt).not.toContain("gh test test/publish.test.ts");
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
