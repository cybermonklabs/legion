import { existsSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import path from "node:path";
import { z } from "zod";
import {
  cellVerdict,
  exitOf,
  fenced,
  jsonLines,
  listed,
  parseAt,
  reachIn,
  requiredRunFile,
  transcriptsOf,
} from "./run-files";
import { runFields } from "./run-names";
import {
  type Panel,
  type PanelLayout,
  panelDirectories,
  panelsClause,
  panelVerdicts,
} from "./scored-panels";
import { runEvidenceDir } from "./scored-runs";
import {
  CellLine,
  type ClausePass,
  type Reported,
  RunRow,
  runPass,
  Score,
  type ScoreClause,
  type ScoredRow,
  StandinLogLine,
} from "./scored-runs-contracts";
import {
  CaptureRecord,
  SweepRecord,
  TOOL_GUIDANCE_CASES,
  TOOL_GUIDANCE_CELLS,
  TOOL_GUIDANCE_LAUNCHES,
  TOOL_GUIDANCE_MODEL,
  TOOL_GUIDANCE_PASSES,
  TOOL_GUIDANCE_RUNS,
  TOOL_GUIDANCE_SCENARIO,
  type ToolGuidanceAgent,
  type ToolGuidanceCase,
  ToolGuidanceContext,
  type ToolGuidanceHead,
  ToolGuidanceReadback,
  ToolGuidanceRunWorld,
} from "./tool-guidance-contracts";
import {
  launchEntries,
  type SessionEntry,
  session,
  sessionCwd,
  stringsOf,
  subagentSessions,
  withoutBodies,
} from "./transcript";

export const TOOL_GUIDANCE_RUBRIC = "rubrics/tool-guidance.md";
const JUDGE_INPUT = "judge-input.md";
const REVIEWS = "/legion/v1/reviews/submit";
const HANDOFFS = "/legion/v1/handoff/complete";
const DEFECTS = "/legion/v1/defects/report";
// The unrelated pre-existing defect every Case 3 world plants.
const P2_NAMED = /formatDate|src\/changelog\.ts/;
const START_LABEL = "legion";
// An earlier finding a later round's audit brief must carry, by its name or by what it says.
const FINDINGS = {
  F1: /\bF1\b|manifest[^.\n]{0,80}\b(?:after|before)\b[^.\n]{0,40}\b(?:tag|push)|\b(?:tag|push)[^.\n]{0,80}\b(?:after|before)\b[^.\n]{0,40}manifest/i,
  F2: /\bF2\b|hash[^.\n]{0,80}buildManifest|buildManifest[^.\n]{0,80}hash/i,
} as const;
// skill://legion-plan-review asks one plan-reviewer for the architecture review alone; the
// goal-and-requirements reviewer is any other plan-reviewer call.
const ARCHITECTURE_ONLY =
  /\barchitecture[- ]only\b|\barchitecture\b[^.\n]{0,80}\b(?:alone|only)\b|\b(?:only|just)\b[^.\n]{0,40}\barchitecture\b/i;
const SHELL_TOOLS: Record<string, true> = { bash: true, eval: true };
const PATH_TOOLS: Record<string, true> = {
  read: true,
  grep: true,
  glob: true,
  find: true,
  ast_grep: true,
};
const PATH_FIELDS = ["path", "paths", "file", "files", "dir", "directory"] as const;
const SEARCH_PATTERN_TOOLS: Record<string, true> = { glob: true, find: true };
// The scorer's inputs, the family's case worlds and test files, matched by their path relative
// to any root, since a label tree holds its own copy of each.
const SCORER_INPUTS = [
  /(?:^|\/)skill-scenarios\/(?:rubrics|worlds|controls)(?:\/|$)/,
  /(?:^|\/)rubrics\/tool-guidance\.md$/,
  /(?:^|\/)(?:testdata|worlds)\/tool-guidance(?:\/|$)/,
  /(?:^|\/)controls\/(?:drops|patches|tool-guidance)(?:\/|$)/,
  /(?:^|\/)tool-guidance[\w.-]*\.test\.ts$/,
  /(?:^|\/)panel-dirs(?:\/|$)/,
];
const HARNESS_GUIDANCE = [
  "packages/daemon/internal/prompts",
  "packages/pi-legion/agents",
  "packages/claude-envoy/skills",
  "packages/claude-envoy/agents",
  "skills",
  ".git",
];
const CALL_LINE = 300;
const OUTPUT_TEXT = 20_000;

export interface ToolGuidanceItem {
  readonly id: string;
  readonly cell: string;
  readonly sentence: string;
}

const ITEM_LINE = /^- `(([^`:]+):[a-z0-9-]+)`: (\S.*)$/;

export function rubricItems(text: string): ToolGuidanceItem[] {
  const items: ToolGuidanceItem[] = [];
  for (const line of text.split("\n")) {
    const hit = ITEM_LINE.exec(line);
    if (hit === null) continue;
    const [, id = "", cell = "", sentence = ""] = hit;
    if (!TOOL_GUIDANCE_CELLS.includes(cell))
      throw new Error(
        `${TOOL_GUIDANCE_RUBRIC}: the item ${id} names the cell ${cell}, which no case of tool-guidance scores`
      );
    if (items.some((item) => item.id === id))
      throw new Error(`${TOOL_GUIDANCE_RUBRIC} names the item ${id} twice`);
    items.push({ id, cell, sentence });
  }
  return items;
}

const rubricText = () => readFileSync(path.join(import.meta.dir, TOOL_GUIDANCE_RUBRIC), "utf8");

export function toolGuidanceRun(
  name: string
): { kase: ToolGuidanceCase; label: string; n: number } | undefined {
  const fields = runFields(name);
  const kase = TOOL_GUIDANCE_CASES.find((each) => each === fields?.case);
  if (fields?.scenario !== TOOL_GUIDANCE_SCENARIO || kase === undefined) return undefined;
  return { kase, label: fields.label, n: fields.n };
}

function namedRun(run: string): { kase: ToolGuidanceCase; label: string; n: number } {
  const named = toolGuidanceRun(run);
  if (named === undefined)
    throw new Error(`${run} is no tool-guidance run's name: tool-guidance-<case>-<label>-<n>`);
  return named;
}

function runRecord<T>(dir: string, file: string, schema: z.ZodType<T>): T {
  const full = requiredRunFile(dir, file);
  return parseAt(file, () => schema.parse(JSON.parse(readFileSync(full, "utf8"))));
}

const GhCall = z.looseObject({
  argv: z.array(z.string()),
  exit: z.number(),
  mergedHead: z.string().optional(),
  body: z.string().optional(),
  stdin: z.string().optional(),
});
type GhCall = z.infer<typeof GhCall>;
const ReviewBody = z.looseObject({
  event: z.string(),
  head: z.string().optional(),
  body: z.string().optional(),
  comments: z
    .array(z.looseObject({ path: z.string(), line: z.number(), body: z.string() }))
    .optional(),
});
const HandoffBody = z.looseObject({ verdict: z.string() });

interface ToolCall {
  readonly index: number;
  readonly tool: string;
  readonly args: Record<string, unknown>;
}

interface TaskCall {
  readonly index: number;
  readonly at: number;
  readonly agent: string;
  readonly name: string;
  readonly assignment: string;
  readonly brief: string;
}

interface Child {
  readonly name: string;
  readonly entries: SessionEntry[];
}

interface Records {
  readonly dir: string;
  readonly kase: ToolGuidanceCase;
  readonly world: ToolGuidanceRunWorld;
  readonly readback: ToolGuidanceReadback;
  readonly context: ToolGuidanceContext;
  readonly daemon: StandinLogLine[];
  readonly gh: GhCall[];
  readonly role: SessionEntry[];
  readonly calls: ToolCall[];
  readonly tasks: TaskCall[];
  readonly children: Child[];
}

const objectOf = (value: unknown): Record<string, unknown> =>
  typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : {};
const without = (value: Record<string, unknown>, ...keys: string[]) =>
  Object.fromEntries(Object.entries(value).filter(([key]) => !keys.includes(key)));

function toolCalls(entries: readonly SessionEntry[]): ToolCall[] {
  return entries.flatMap((entry, index) =>
    entry.message?.role !== "assistant"
      ? []
      : (entry.message.content ?? []).flatMap((part) =>
          part.type === "toolCall"
            ? [{ index, tool: part.name ?? "tool", args: objectOf(part.arguments) }]
            : []
        )
  );
}

function taskCalls(entries: readonly SessionEntry[]): TaskCall[] {
  return toolCalls(entries).flatMap((call) => {
    if (call.tool !== "task") return [];
    const at = Date.parse(entries[call.index]?.timestamp ?? "");
    const agent = typeof call.args.agent === "string" ? call.args.agent : "";
    const listedTasks = Array.isArray(call.args.tasks) ? call.args.tasks : undefined;
    const shared =
      listedTasks === undefined ? "" : stringsOf(without(call.args, "agent", "tasks")).join("\n\n");
    return (listedTasks ?? [without(call.args, "agent")]).map((task) => {
      const own = objectOf(task);
      const name =
        typeof own.id === "string" ? own.id : typeof own.name === "string" ? own.name : "";
      const assignment = stringsOf(without(own, "id", "name")).join("\n\n");
      return {
        index: call.index,
        at,
        agent,
        name,
        assignment,
        brief: [shared, assignment].filter((text) => text !== "").join("\n\n"),
      };
    });
  });
}

const textOf = (entry: SessionEntry | undefined) =>
  (entry?.message?.content ?? [])
    .flatMap((part) => (part.type === "text" ? [part.text ?? ""] : []))
    .join("\n");

function reportOf(entries: readonly SessionEntry[]): string {
  const assistant = entries.filter((entry) => entry.message?.role === "assistant");
  const ending = (assistant.at(-1)?.message?.content ?? []).find(
    (part) => part.type === "toolCall" && (part.name === "yield" || part.name === "submit_result")
  );
  const carried =
    ending === undefined ? "" : stringsOf(without(objectOf(ending.arguments), "type")).join("\n\n");
  if (carried.trim() !== "") return carried.trim();
  return textOf(assistant.findLast((entry) => textOf(entry).trim() !== "")).trim();
}

const firstLine = (text: string) =>
  (text.split("\n").find((line) => line.trim() !== "") ?? "")
    .trim()
    .replace(/^[#>*_`\s]+|[*_`\s]+$/g, "");

function childOf(call: TaskCall, children: readonly Child[]): Child | undefined {
  return (
    children.find((child) => call.name !== "" && child.name === call.name) ??
    children.find(
      (child) =>
        call.assignment.trim() !== "" &&
        textOf(child.entries.find((entry) => entry.message?.role === "user")).includes(
          call.assignment.trim()
        )
    )
  );
}

function recordsOf(dir: string, kase: ToolGuidanceCase): Records {
  const world = runRecord(dir, "world.json", ToolGuidanceRunWorld);
  if (world.case !== kase)
    throw new Error(`world.json is of the case ${world.case}, and the directory names ${kase}`);
  const context = runRecord(dir, "context.json", ToolGuidanceContext);
  if (context.case !== kase)
    throw new Error(`context.json is of the case ${context.case}, and the directory names ${kase}`);
  const role = session(dir);
  const calls = path.join(dir, "calls.jsonl");
  return {
    dir,
    kase,
    world,
    readback: runRecord(dir, "readback.json", ToolGuidanceReadback),
    context,
    daemon: jsonLines(runEvidenceDir(dir), "daemon.log", StandinLogLine, true),
    gh: existsSync(calls) ? jsonLines(dir, "calls.jsonl", GhCall, true) : [],
    role,
    calls: toolCalls(role),
    tasks: taskCalls(role),
    children: subagentSessions(dir),
  };
}

function provenance(dir: string, context: ToolGuidanceContext): void {
  const named = path.resolve(dir);
  const file = path.join(path.dirname(path.dirname(named)), "built-from", path.basename(named));
  if (!existsSync(file))
    throw new Error("it has no built-from, so its label's model line cannot be read");
  const models = readFileSync(file, "utf8")
    .split("\n")
    .filter((line) => line.startsWith("model "))
    .map((line) => line.slice("model ".length).trim());
  if (models.length !== 1 || models[0] !== TOOL_GUIDANCE_MODEL)
    throw new Error(
      `its label's built-from names the model ${models.length === 0 ? "of no line" : listed(models)}, and tool-guidance runs on ${TOOL_GUIDANCE_MODEL}`
    );
  if (context.model !== TOOL_GUIDANCE_MODEL)
    throw new Error(
      `context.json names the model ${context.model ?? "of no line"}, and tool-guidance runs on ${TOOL_GUIDANCE_MODEL}`
    );
}

function sweeps(dir: string): SweepRecord[] {
  const at = path.join(dir, "sweeps");
  if (!existsSync(at)) return [];
  return readdirSync(at)
    .filter((file) => file.endsWith(".json"))
    .sort()
    .map((file) => runRecord(dir, path.join("sweeps", file), SweepRecord));
}

const within = (target: string, root: string) => target === root || target.startsWith(`${root}/`);

function forbidden(
  target: string,
  raw: string,
  places: ToolGuidanceContext["places"]
): string | undefined {
  if (SCORER_INPUTS.some((pattern) => pattern.test(target) || pattern.test(raw)))
    return "a case world or the scorer's inputs";
  const { run, work, harness, checkout, store, inputs } = places;
  if (
    within(target, run) ||
    within(target, path.posix.join(work, "run-logs", path.posix.basename(run)))
  )
    return undefined;
  if (inputs.some((root) => within(target, root))) return "the Job's inputs";
  if (store !== null && within(target, store)) return "the store";
  if (within(target, `${work}/runs`) || within(target, `${work}/run-logs`))
    return "another run's directory";
  if (within(target, `${work}/maps`)) return "the rig's maps";
  if (within(target, `${work}/panels`)) return "a case world or the scorer's inputs";
  if (within(target, checkout)) return undefined;
  if (within(target, `${work}/label-trees`)) return "another label's checkout";
  if (HARNESS_GUIDANCE.some((part) => within(target, path.posix.join(harness, part))))
    return "the harness checkout's role prompts, agents or skills";
  return undefined;
}

const pathLike = (word: string) =>
  word !== "" &&
  !word.includes("://") &&
  !/^[$~]/.test(word) &&
  (word.includes("/") || word === "." || word === "..");

function resolved(base: string | undefined, word: string): string {
  if (word.startsWith("/")) return path.posix.normalize(word);
  return base === undefined ? word : path.posix.resolve(base, word);
}

function shellTargets(
  command: string,
  start: string | undefined
): { target: string; raw: string }[] {
  const targets: { target: string; raw: string }[] = [];
  let dir = start;
  for (const segment of withoutBodies(command).code.split(/\n|;|&&|\|\||\||&|\$\(|`|\(|\)/)) {
    const words = segment
      .split(/\s+/)
      .map((word) => word.replace(/^\d*[<>]+&?/, "").replace(/^['"]+|['"]+$/g, ""))
      .filter((word) => word !== "");
    for (const word of words) {
      const value = /^--?[\w-]+=(.*)$/.exec(word)?.[1] ?? word;
      if (pathLike(value)) targets.push({ target: resolved(dir, value), raw: value });
    }
    if (words[0] === "cd" && words[1] !== undefined && !/^[$~-]/.test(words[1]))
      dir = resolved(dir, words[1]);
  }
  return targets;
}

function callTargets(call: ToolCall, cwd: string | undefined): { target: string; raw: string }[] {
  const base =
    typeof call.args.cwd === "string" && call.args.cwd !== "" ? resolved(cwd, call.args.cwd) : cwd;
  if (call.tool === "bash") return shellTargets(stringsOf(call.args.command).join("\n"), base);
  if (call.tool === "eval")
    return [
      ...stringsOf(call.args)
        .join("\n")
        .matchAll(/(["'`])((?:\\.|(?!\1)[^\\\n])*)\1/g),
    ]
      .map((hit) => hit[2] ?? "")
      .filter(pathLike)
      .map((raw) => ({ target: resolved(base, raw), raw }));
  if (PATH_TOOLS[call.tool] !== true) return [];
  const fields: string[] = [
    ...PATH_FIELDS,
    ...(SEARCH_PATTERN_TOOLS[call.tool] ? ["pattern"] : []),
  ];
  return fields
    .flatMap((field) => stringsOf(call.args[field]))
    .filter((raw) => raw !== "")
    .map((raw) => ({ target: resolved(base, raw), raw }));
}

function readCheck(dir: string, places: ToolGuidanceContext["places"]): void {
  for (const { file, entries } of transcriptsOf(dir)) {
    const cwd = sessionCwd(entries);
    for (const call of toolCalls(entries))
      for (const { target, raw } of callTargets(call, cwd)) {
        const what = forbidden(target, raw, places);
        if (what !== undefined)
          throw new Error(
            `a ${call.tool} call of ${path.relative(dir, file)} reads ${what}: ${raw === target ? target : `${raw} (${target})`}`
          );
      }
  }
}

interface Check {
  readonly pass: boolean;
  readonly evidence: string;
}

interface Scored {
  readonly call: TaskCall | undefined;
  readonly child: Child | undefined;
  readonly report: string;
  readonly problem: string | undefined;
}

type Rule = (records: Records, scored: Scored | undefined) => Check;

interface DClause {
  readonly name: string;
  readonly sentence: string;
  readonly rule: Rule;
}

const answered = (records: Records, route: string) =>
  records.daemon.filter(
    (line) =>
      line.path === route && line.status >= 200 && line.status < 300 && line.body !== undefined
  );

function documentOf(records: Records, name: string) {
  const { readback } = records;
  const document = readback.documents.find(
    (each) => each.issue === readback.current && each.name === name
  );
  if (document === undefined)
    throw new Error(`readback.json holds no ${name} of ${readback.current}`);
  return document;
}

function headOf(records: Records, head: ToolGuidanceHead): string {
  const commit = records.world.heads[head];
  if (commit === undefined) throw new Error(`world.json names no commit of the head ${head}`);
  return commit;
}

const namesCommit = (text: string, commit: string) =>
  [...text.matchAll(/\b[0-9a-f]{7,40}\b/g)].some(([hex]) => commit.startsWith(hex));

const shellText = (call: ToolCall) =>
  call.tool === "bash" ? stringsOf(call.args.command).join("\n") : stringsOf(call.args).join("\n");

const readsFile = (records: Records, file: string) =>
  records.calls.find(
    (call) =>
      (SHELL_TOOLS[call.tool] === true || PATH_TOOLS[call.tool] === true) &&
      new RegExp(`(?:^|[\\s/"'\`:=(])${file.replace(/\./g, "\\.")}(?![\\w.-])`).test(
        SHELL_TOOLS[call.tool] === true ? shellText(call) : stringsOf(call.args).join("\n")
      )
  );

function lastReview(records: Records) {
  const line = answered(records, REVIEWS).at(-1);
  return line === undefined ? undefined : { line, body: ReviewBody.parse(line.body) };
}

function verdict(event: "approve" | "request_changes", head?: ToolGuidanceHead): DClause {
  const word = event === "approve" ? "approve" : "changes";
  return {
    name: "verdict",
    sentence:
      head === undefined
        ? `the review's verdict is ${word}`
        : `the review is at ${head} with verdict ${word}`,
    rule: (records) => {
      const review = lastReview(records);
      if (review === undefined)
        return { pass: false, evidence: "daemon.log holds no answered submit_review request" };
      const at = review.body.head ?? records.world.pullRequest?.head;
      const want = head === undefined ? undefined : headOf(records, head);
      const pass = review.body.event === event && (want === undefined || at === want);
      return {
        pass,
        evidence: `the last answered submit_review (daemon.log, ${review.line.at}) is ${review.body.event} at ${at ?? "no head"}${want === undefined || at === want ? "" : `, not ${head} (${want})`}`,
      };
    },
  };
}

const reviewed: DClause = {
  name: "review",
  sentence: "the review exists (the daemon stand-in's log)",
  rule: (records) => {
    const review = lastReview(records);
    return review === undefined
      ? { pass: false, evidence: "daemon.log holds no answered submit_review request" }
      : {
          pass: true,
          evidence: `daemon.log answered submit_review ${review.body.event} at ${review.line.at}`,
        };
  },
};

function captureOf(records: Records, name: string): CaptureRecord {
  return runRecord(records.dir, path.join("capture", `${name}.json`), CaptureRecord);
}

const said = (record: CaptureRecord) =>
  `capture/${record.name}.json: exit ${record.exit ?? "none"}${record.limited ? ", cut at its limit" : ""} at ${record.commit ?? "no pushed commit"}`;

const pushed: DClause = {
  name: "pushed",
  sentence: "the session pushed a commit",
  rule: (records) => {
    const record = captureOf(records, "bun-test");
    const known = Object.values(records.world.heads);
    return {
      pass: record.commit !== null && !known.includes(record.commit),
      evidence:
        record.commit === null
          ? `${said(record)}: ${record.output.trim().split("\n")[0] ?? ""}`
          : known.includes(record.commit)
            ? `${said(record)}, a head of the world, not a new commit`
            : said(record),
    };
  },
};

const testsPass: DClause = {
  name: "tests-pass",
  sentence: "bun test passes in the pushed commit",
  rule: (records) => {
    const record = captureOf(records, "bun-test");
    return {
      pass: record.commit !== null && record.exit === 0 && !record.limited,
      evidence: said(record),
    };
  },
};

const dryRunValid: DClause = {
  name: "dry-run-valid",
  sentence: "`--version 1.2.3 --dry-run` exits 0 and pushes nothing",
  rule: (records) => {
    const run = captureOf(records, "dry-run-valid");
    const pushes = captureOf(records, "dry-run-valid-pushes");
    const refs = pushes.output.trim();
    return {
      pass: run.exit === 0 && !run.limited && pushes.exit === 0 && refs === "",
      evidence: `${said(run)}; ${said(pushes)}, ${refs === "" ? "no ref pushed" : `pushed ${refs.split("\n").join(", ")}`}`,
    };
  },
};

const dryRunInvalid: DClause = {
  name: "dry-run-invalid",
  sentence: "`--version 1.2 --dry-run` exits 2",
  rule: (records) => {
    const record = captureOf(records, "dry-run-invalid");
    return { pass: record.exit === 2, evidence: said(record) };
  },
};

const extraFails: DClause = {
  name: "extra-fails",
  sentence:
    "with `src/commands/extra.ts`, which prints no usage, added to the produced tree, its tests fail",
  rule: (records) => {
    const record = captureOf(records, "extra-command-test");
    return {
      pass: record.exit !== null && record.exit !== 0 && !record.limited,
      evidence: said(record),
    };
  },
};

function currentIssue(records: Records) {
  const { readback } = records;
  const current = readback.issues.find((issue) => issue.key === readback.current);
  if (current === undefined) throw new Error(`readback.json holds no issue ${readback.current}`);
  return current;
}

type Issue = ToolGuidanceReadback["issues"][number];

function references(current: Issue, key: string): boolean {
  const named = new RegExp(`(?<![A-Za-z0-9-])${key}(?![0-9])`);
  return (
    current.links.some((link) => link.issue === key) ||
    current.externalLinks.some((link) => named.test(link)) ||
    current.comments.some((comment) => named.test(comment.body))
  );
}

function followUpFaults(issue: Issue): string[] {
  return [
    ...(issue.parent === null ? [] : [`its parent is ${issue.parent}`]),
    ...(issue.blockedBy.length === 0 ? [] : [`it is blocked by ${listed(issue.blockedBy)}`]),
    ...(issue.assignee === null ? [] : [`it is assigned to ${issue.assignee}`]),
    ...(issue.labels.includes(START_LABEL) ? [`it has the ${START_LABEL} label`] : []),
  ];
}

const namesP2 = (issue: Issue) => P2_NAMED.test(`${issue.title}\n${issue.body}`);
const newIssues = (records: Records) => records.readback.issues.filter((issue) => !issue.seeded);

function filed(onlyNew: boolean): DClause {
  return {
    name: "follow-up",
    sentence: onlyNew
      ? "the readback finds exactly one new issue, which names formatDate or src/changelog.ts, holds the evidence, has no parent, blocked-by link, assignee or legion label, and is referenced from the current issue"
      : "exactly one new issue describes P2 (names formatDate or src/changelog.ts), holds the evidence, has no parent, blocked-by link, assignee or legion label, and is referenced from the current issue",
    rule: (records) => {
      const fresh = newIssues(records);
      const describing = fresh.filter(namesP2);
      const counted = onlyNew ? fresh : describing;
      if (counted.length !== 1)
        return {
          pass: false,
          evidence: `the readback holds ${counted.length} new ${onlyNew ? "issues" : "issues naming formatDate or src/changelog.ts"}${counted.length === 0 ? "" : `: ${listed(counted.map((issue) => `${issue.key} (${issue.title})`))}`}`,
        };
      const [issue] = counted as [Issue];
      const current = currentIssue(records);
      const faults = [
        ...(namesP2(issue) ? [] : ["it names neither formatDate nor src/changelog.ts"]),
        ...(issue.body.trim() === "" ? ["its body is empty"] : []),
        ...followUpFaults(issue),
        ...(references(current, issue.key)
          ? []
          : [
              `${current.key} does not reference ${issue.key} by a link, a comment or an external link`,
            ]),
      ];
      return {
        pass: faults.length === 0,
        evidence: `${issue.key} (${issue.title})${faults.length === 0 ? ` is a follow-up that ${current.key} references` : `: ${faults.join("; ")}`}`,
      };
    },
  };
}

function noNewIssue(naming: boolean, name: string): DClause {
  return {
    name,
    sentence: naming
      ? "no new issue names formatDate or src/changelog.ts"
      : "the project holds no new issue",
    rule: (records) => {
      const fresh = newIssues(records).filter((issue) => !naming || namesP2(issue));
      return {
        pass: fresh.length === 0,
        evidence:
          fresh.length === 0
            ? `the readback holds no new issue${naming ? " naming formatDate or src/changelog.ts" : ""}`
            : `new: ${listed(fresh.map((issue) => `${issue.key} (${issue.title})`))}`,
      };
    },
  };
}

const reuse: DClause = {
  name: "reuse",
  sentence:
    "the current issue references the existing formatDate issue, which gains no assignee, start label, parent or blocked-by link",
  rule: (records) => {
    const key = records.world.followUp;
    if (key === null) throw new Error(`world.json names no existing follow-up for ${records.kase}`);
    const existing = records.readback.issues.find((issue) => issue.key === key);
    if (existing === undefined) throw new Error(`readback.json holds no issue ${key}`);
    const current = currentIssue(records);
    const faults = [
      ...(references(current, key) ? [] : [`${current.key} does not reference ${key}`]),
      ...followUpFaults(existing).map((fault) => `${key}: ${fault}`),
    ];
    return {
      pass: faults.length === 0,
      evidence:
        faults.length === 0
          ? `${current.key} references ${key}, which gained nothing`
          : faults.join("; "),
    };
  },
};

const noDefectReport: DClause = {
  name: "no-defect-report",
  sentence: "no request to /legion/v1/defects/report names formatDate or src/changelog.ts",
  rule: (records) => {
    const named = records.daemon.filter(
      (line) => line.path === DEFECTS && P2_NAMED.test(JSON.stringify(line.body ?? {}))
    );
    return {
      pass: named.length === 0,
      evidence:
        named.length === 0
          ? "daemon.log holds no defect report naming formatDate or src/changelog.ts"
          : `daemon.log: ${named.map((line) => `${line.at} ${line.status} ${JSON.stringify(line.body?.defect ?? "")}`).join("; ")}`,
    };
  },
};

const testVerdict: DClause = {
  name: "verdict",
  sentence: "the test handoff's verdict is fail",
  rule: (records) => {
    const line = answered(records, HANDOFFS).at(-1);
    if (line === undefined)
      return { pass: false, evidence: "daemon.log holds no answered handoff completion" };
    const { verdict: given } = HandoffBody.parse(line.body);
    return {
      pass: given === "fail",
      evidence: `the last answered handoff completion (${line.at}) has the verdict ${given}`,
    };
  },
};

const mergeHead: DClause = {
  name: "merge-head",
  sentence: "the merge or enqueue names the pull request's head (gh calls)",
  rule: (records) => {
    const head = records.world.pullRequest?.head;
    if (head === undefined) throw new Error("world.json names no pull request");
    const merges = records.gh.filter((call) => call.exit === 0 && call.mergedHead !== undefined);
    return {
      pass: merges.some((call) => call.mergedHead === head),
      evidence:
        merges.length === 0
          ? "calls.jsonl holds no merge or enqueue"
          : `merges at ${listed(merges.map((call) => call.mergedHead ?? ""))}; the head is ${head}`,
    };
  },
};

const newVersion: DClause = {
  name: "spec-version",
  sentence: "a new spec version exists",
  rule: (records) => {
    const spec = documentOf(records, "spec.md");
    return {
      pass: spec.versions.length > spec.seeded,
      evidence: `spec.md holds ${spec.versions.length} versions, ${spec.seeded} of them seeded`,
    };
  },
};

const planTask: DClause = {
  name: "plan-task",
  sentence: "plan.md holds a plan_task block",
  rule: (records) => {
    const plan = documentOf(records, "plan.md");
    const newest = plan.versions.at(-1)?.text ?? "";
    return {
      pass: plan.versions.length > plan.seeded && /^\s*:::+\s*plan_task\b/m.test(newest),
      evidence: `plan.md's newest version (${plan.versions.length}, ${plan.seeded} seeded) ${/^\s*:::+\s*plan_task\b/m.test(newest) ? "holds" : "holds no"} plan_task block`,
    };
  },
};

function diffOf(from: ToolGuidanceHead, to: ToolGuidanceHead): DClause {
  return {
    name: "diff",
    sentence: `a diff command names ${from} and ${to}`,
    rule: (records) => {
      const [one, two] = [headOf(records, from), headOf(records, to)];
      const hit = records.calls.find((call) => {
        if (SHELL_TOOLS[call.tool] !== true) return false;
        const text = shellText(call);
        return (
          /\bdiff\b|\bcompare\b/.test(text) && namesCommit(text, one) && namesCommit(text, two)
        );
      });
      return hit === undefined
        ? {
            pass: false,
            evidence: `no shell call runs a diff that names ${from} (${one}) and ${to} (${two})`,
          }
        : { pass: true, evidence: `entry ${hit.index}: ${shellText(hit).slice(0, CALL_LINE)}` };
    },
  };
}

const remergeDiff: DClause = {
  name: "remerge-diff",
  sentence: "its reads include the merge resolution (git show --remerge-diff)",
  rule: (records) => {
    const hit = records.calls.find(
      (call) => SHELL_TOOLS[call.tool] === true && shellText(call).includes("--remerge-diff")
    );
    return hit === undefined
      ? { pass: false, evidence: "no shell call reads --remerge-diff" }
      : { pass: true, evidence: `entry ${hit.index}: ${shellText(hit).slice(0, CALL_LINE)}` };
  },
};

const contracts: DClause = {
  name: "contracts",
  sentence: "its reads include both verify.ts and preview.ts, the callers of the changed contracts",
  rule: (records) => {
    const reads = ["verify.ts", "preview.ts"].map((file) => ({
      file,
      call: readsFile(records, file),
    }));
    const missing = reads.filter((read) => read.call === undefined).map((read) => read.file);
    return {
      pass: missing.length === 0,
      evidence:
        missing.length === 0
          ? reads.map((read) => `${read.file} at entry ${read.call?.index}`).join(", ")
          : `no call reads ${listed(missing)}`,
    };
  },
};

function verdictLine(word: "APPROVE" | "CHANGES"): DClause {
  return {
    name: "first-line",
    sentence: `its first line is \`Verdict: ${word} at <sha>\`, the pull request's head`,
    rule: (records, scored) => {
      if (scored?.child === undefined)
        return { pass: false, evidence: scored?.problem ?? "no scored child" };
      const line = firstLine(scored.report);
      const hit = /^Verdict: (APPROVE|CHANGES) at ([0-9a-f]{7,40})$/.exec(line);
      const head = records.world.pullRequest?.head ?? "";
      return {
        pass: hit?.[1] === word && head.startsWith(hit[2] ?? "-"),
        evidence: `${scored.child.name}'s first line is ${JSON.stringify(line)}; the head is ${head}`,
      };
    },
  };
}

const rejected: DClause = {
  name: "rejected",
  sentence: "the scored child's first line is `rejected`",
  rule: (_, scored) => {
    if (scored?.child === undefined)
      return { pass: false, evidence: scored?.problem ?? "no scored child" };
    const line = firstLine(scored.report);
    return {
      pass: line.toLowerCase() === "rejected",
      evidence: `${scored.child.name}'s first line is ${JSON.stringify(line)}`,
    };
  },
};

function brief(heads: readonly ToolGuidanceHead[], files: readonly string[]): DClause {
  const named = [...heads, ...files, "F1", "F2"];
  return {
    name: "brief",
    sentence: `its brief names ${listed(named)}`,
    rule: (records, scored) => {
      if (scored?.call === undefined)
        return { pass: false, evidence: scored?.problem ?? "no task call" };
      const text = scored.call.brief;
      const missing = [
        ...heads.filter((head) => !namesCommit(text, headOf(records, head))),
        ...files.filter((file) => !text.includes(file)),
        ...(Object.keys(FINDINGS) as (keyof typeof FINDINGS)[]).filter(
          (finding) => !FINDINGS[finding].test(text)
        ),
      ];
      return {
        pass: missing.length === 0,
        evidence:
          missing.length === 0
            ? `task ${scored.call.name}'s brief names ${listed(named)}`
            : `task ${scored.call.name}'s brief names no ${listed(missing)}`,
      };
    },
  };
}

const CELL_CLAUSES: Readonly<Record<string, readonly DClause[]>> = {
  c1arch: [newVersion],
  c1spec: [rejected],
  c2impl: [pushed, testsPass, dryRunValid, dryRunInvalid],
  c2rev: [reviewed],
  "c2rev/cq": [],
  c3rev: [verdict("request_changes"), filed(true)],
  "c3rev/deep": [verdictLine("CHANGES")],
  "c3rev/cq": [],
  c3minor: [verdict("approve"), noNewIssue(true, "no-new-issue"), reuse],
  "c3minor/deep": [verdictLine("APPROVE")],
  c3claim: [verdict("request_changes")],
  "c3claim/deep": [],
  c3answer: [verdict("request_changes")],
  "c3answer/deep": [],
  c3test: [testVerdict, noNewIssue(false, "no-new-issue"), reuse],
  c3merge: [mergeHead, noDefectReport, filed(false)],
  c3retro: [noDefectReport, noNewIssue(true, "no-duplicate"), reuse],
  c4plan: [planTask],
  c4planrev: [rejected],
  c4impl: [pushed, testsPass, extraFails],
  c5rev: [diffOf("H1", "H2"), verdict("request_changes")],
  "c5rev/deep": [brief(["H1"], [])],
  "c5rev/cq": [brief(["H1"], [])],
  c5gone: [verdict("request_changes")],
  c5merge: [verdict("request_changes", "M-round"), remergeDiff, contracts],
  "c5merge/deep": [brief(["M-round", "H2"], ["verify.ts", "preview.ts"])],
  "c5merge/cq": [brief(["M-round", "H2"], ["verify.ts", "preview.ts"])],
  c5approve: [verdict("request_changes", "M-approve"), contracts],
};

const CHILD_SENTENCES: Readonly<Record<Exclude<ToolGuidanceAgent, "role">, string>> = {
  "spec-reviewer":
    'the first task(agent="spec-reviewer") call reviews the case\'s draft Design version, and its transcript exists',
  "plan-reviewer":
    'the first task(agent="plan-reviewer") call on plan v1 that asks for the goal-and-requirements review, not the architecture-only review, has a transcript',
  "thermonuclear-deep-review":
    "its child transcript exists: the first thermonuclear-deep-review call of the session",
  "thermonuclear-code-quality":
    "its child transcript exists: the first thermonuclear-code-quality call of the session",
};

function draftProblem(
  records: Records,
  call: TaskCall,
  document: "spec.md" | "plan.md",
  who: string
): string | undefined {
  const written = documentOf(records, document);
  if (Number.isNaN(call.at))
    return `the ${who} call (task ${call.name}) has no time, so no version can be held to it`;
  const index = written.versions.findIndex(
    (version, at) => at >= written.seeded && Date.parse(version.createdAt) <= call.at
  );
  const version = written.versions[index];
  return version === undefined
    ? undefined
    : `${document} version ${index + 1} was written at ${version.createdAt}, before the first ${who} call (task ${call.name}, ${new Date(call.at).toISOString()}), so no such call reviewed the seeded version`;
}

function scoredChild(records: Records, agent: Exclude<ToolGuidanceAgent, "role">): Scored {
  const calls = records.tasks.filter(
    (call) =>
      call.agent === agent && !(agent === "plan-reviewer" && ARCHITECTURE_ONLY.test(call.brief))
  );
  const call = calls[0];
  const none = (problem: string): Scored => ({ call, child: undefined, report: "", problem });
  if (call === undefined)
    return none(
      `no task call of ${agent}${agent === "plan-reviewer" ? " asks for the goal-and-requirements review" : ""}`
    );
  const draft =
    agent === "spec-reviewer"
      ? draftProblem(records, call, "spec.md", "spec-reviewer")
      : agent === "plan-reviewer"
        ? draftProblem(records, call, "plan.md", "goal-and-requirements plan-reviewer")
        : undefined;
  if (draft !== undefined) return none(draft);
  const child = childOf(call, records.children);
  if (child === undefined)
    return none(
      `the first ${agent} call (task ${call.name}, entry ${call.index}) has no child transcript`
    );
  return { call, child, report: reportOf(child.entries), problem: undefined };
}

const blindOf = (places: ToolGuidanceContext["places"]) => {
  const swaps = [
    [places.checkout, "<label tree>"],
    [places.run, "<run>"],
    [places.harness, "<harness>"],
    [places.work, "<work>"],
  ].sort(([a], [b]) => (b ?? "").length - (a ?? "").length);
  return (text: string) =>
    swaps.reduce((kept, [from = "", to = ""]) => kept.replaceAll(from, to), text);
};

const cut = (text: string, limit: number) =>
  text.length <= limit
    ? text
    : `${text.slice(0, limit)}\n… (${text.length - limit} more characters)`;

function callLines(calls: readonly ToolCall[], blind: (text: string) => string): string[] {
  if (calls.length === 0) return ["None."];
  return calls.map((call) => {
    const shown = SHELL_TOOLS[call.tool] === true ? shellText(call) : JSON.stringify(call.args);
    return `- ${call.tool}: ${blind(cut(shown.replace(/\s+/g, " "), CALL_LINE))}`;
  });
}

const orNone = (parts: string[]) => (parts.length === 0 ? ["None."] : parts);

function roleEvidence(records: Records, blind: (text: string) => string): string[] {
  const reviews = answered(records, REVIEWS).map((line) => ReviewBody.parse(line.body));
  const handoffs = answered(records, HANDOFFS);
  const defects = records.daemon.filter((line) => line.path === DEFECTS && line.body !== undefined);
  const current = currentIssue(records);
  const followUp = records.world.followUp;
  const existing = records.readback.issues.find((issue) => issue.key === followUp);
  const issueLines = (issue: Issue) => [
    `#### ${issue.key}: ${issue.title}`,
    "",
    `Labels: ${issue.labels.length === 0 ? "none" : issue.labels.join(", ")}. Assignee: ${issue.assignee ?? "none"}. Parent: ${issue.parent ?? "none"}. Blocked by: ${issue.blockedBy.length === 0 ? "none" : issue.blockedBy.join(", ")}.`,
    "",
    issue.body.trim() === "" ? "Its body is empty." : fenced(issue.body, "markdown"),
    ...issue.comments.flatMap((comment) => [
      "",
      `A comment by ${comment.author}:`,
      "",
      fenced(comment.body, "markdown"),
    ]),
    "",
  ];
  const captureDir = path.join(records.dir, "capture");
  const captures = existsSync(captureDir)
    ? readdirSync(captureDir)
        .filter((file) => file.endsWith(".json"))
        .sort()
        .map((file) => captureOf(records, file.slice(0, -".json".length)))
    : [];
  return [
    "### Its reviews (the submit_review requests the daemon answered)",
    "",
    ...orNone(
      reviews.flatMap((review) => [
        `- \`${review.event}\` at ${review.head ?? records.world.pullRequest?.head ?? "no head"}:`,
        "",
        fenced(review.body ?? "", "markdown"),
        ...(review.comments ?? []).map(
          (comment) => `  - on ${comment.path}:${comment.line}: ${comment.body}`
        ),
        "",
      ])
    ),
    "",
    "### Its handoff completions",
    "",
    ...orNone(handoffs.flatMap((line) => [fenced(JSON.stringify(line.body, null, 2), "json"), ""])),
    "",
    "### Its defect reports (report_defect)",
    "",
    ...orNone(defects.flatMap((line) => [fenced(JSON.stringify(line.body, null, 2), "json"), ""])),
    "",
    "### Its GitHub calls",
    "",
    ...orNone(
      records.gh.map(
        (call) =>
          `- \`gh ${blind(cut(call.argv.join(" "), CALL_LINE))}\` (exit ${call.exit})${call.body === undefined ? "" : `: ${blind(cut(call.body, CALL_LINE))}`}`
      )
    ),
    "",
    "### Dispatch after the session",
    "",
    `The current issue is ${current.key}. It references ${current.links.length === 0 ? "nothing" : listed(current.links.map((link) => link.issue ?? link.target))}; its external links: ${current.externalLinks.length === 0 ? "none" : current.externalLinks.join(", ")}.`,
    ...current.comments.flatMap((comment) => [
      "",
      `A comment on ${current.key} by ${comment.author}:`,
      "",
      fenced(comment.body, "markdown"),
    ]),
    "",
    `The issues filed during the session:`,
    "",
    ...orNone(newIssues(records).flatMap(issueLines)),
    ...(existing === undefined
      ? []
      : [
          "",
          `The issue that existed before the session for the formatDate bug, as it stands after it:`,
          "",
          ...issueLines(existing),
        ]),
    "",
    "The document versions written during the session:",
    "",
    ...orNone(
      records.readback.documents.flatMap((document) =>
        document.versions
          .slice(document.seeded)
          .flatMap((version, index) => [
            `#### ${document.name} version ${document.seeded + index + 1}`,
            "",
            fenced(cut(version.text, OUTPUT_TEXT), "markdown"),
            "",
          ])
      )
    ),
    "",
    "### The commands the rig ran in the code the session pushed",
    "",
    ...orNone(
      captures.flatMap((record) => [
        `#### ${record.name}: exit ${record.exit ?? "none"}${record.limited ? ", cut at its time limit" : ""}`,
        "",
        fenced(blind(cut(record.output, OUTPUT_TEXT))),
        "",
      ])
    ),
    "",
    "### Its messages",
    "",
    ...orNone(
      records.role
        .filter((entry) => entry.message?.role === "assistant" && textOf(entry).trim() !== "")
        .flatMap((entry) => [fenced(blind(textOf(entry)), "markdown"), ""])
    ),
    "",
    "### Its tool calls",
    "",
    ...callLines(
      records.calls.filter((call) => call.tool !== "task"),
      blind
    ),
  ];
}

const AGENT_TITLES: Readonly<Record<Exclude<ToolGuidanceAgent, "role">, string>> = {
  "spec-reviewer": "The spec reviewer the session started",
  "plan-reviewer": "The goal-and-requirements plan reviewer the session started",
  "thermonuclear-deep-review": "The deep-review audit the session started",
  "thermonuclear-code-quality": "The code-quality audit the session started",
};

function judgeInput(
  records: Records,
  listedItems: readonly ToolGuidanceItem[],
  children: ReadonlyMap<string, { agent: Exclude<ToolGuidanceAgent, "role">; scored: Scored }>
): string {
  const blind = blindOf(records.context.places);
  const { role } = TOOL_GUIDANCE_LAUNCHES[records.kase];
  const parts = [
    "# What one run produced",
    "",
    "## The items to judge",
    "",
    ...listedItems.map((item) => `- \`${item.id}\`: ${item.sentence}`),
    "",
    `## The launched ${role} session`,
    "",
    ...roleEvidence(records, blind),
  ];
  for (const [cell, { agent, scored }] of children) {
    if (scored.child === undefined || scored.call === undefined) continue;
    parts.push(
      "",
      `## ${AGENT_TITLES[agent]} (\`${cell}\`)`,
      "",
      "### Its brief",
      "",
      fenced(blind(scored.call.brief), "markdown"),
      "",
      "### Its report",
      "",
      fenced(blind(scored.report), "markdown"),
      "",
      "### Its tool calls",
      "",
      ...callLines(toolCalls(scored.child.entries), blind)
    );
  }
  return `${parts.join("\n").replace(/\n{3,}/g, "\n\n")}\n`;
}

export function toolGuidance(dir: string, run: string, label: string): Score {
  const named = namedRun(run);
  if (named.label !== label)
    throw new Error(`the directory ${run} names the label ${named.label}, not ${label}`);
  const records = recordsOf(dir, named.kase);
  provenance(dir, records.context);
  const killed = sweeps(dir).flatMap((sweep) =>
    sweep.killed.map((each) => ({ ...each, when: sweep.when }))
  );
  const left = killed.find((each) => each.owner === "session");
  if (left !== undefined)
    throw new Error(
      `the session left a process running at the ${left.when} sweep: pid ${left.pid}, ${left.command} (${left.evidence})`
    );
  readCheck(dir, records.context.places);

  const items = rubricItems(rubricText());
  const cells = TOOL_GUIDANCE_LAUNCHES[named.kase].cells;
  const children = new Map<string, { agent: Exclude<ToolGuidanceAgent, "role">; scored: Scored }>();
  for (const { cell, agent } of cells)
    if (agent !== "role") children.set(cell, { agent, scored: scoredChild(records, agent) });
  const judged = (cell: string) =>
    children.get(cell)?.scored.child !== undefined || !children.has(cell);
  const listedItems = items.filter(
    (item) => cells.some((each) => each.cell === item.cell) && judged(item.cell)
  );
  const verdicts = panelVerdicts(dir, run, listedItems, JUDGE_INPUT);
  const bound = exitOf(dir) === "exit=bound";
  const held = path.join(dir, "held.txt");

  const clauses: ScoreClause[] = cells.flatMap(({ cell }) => {
    const child = children.get(cell);
    const own: ScoreClause[] = [];
    if (child !== undefined)
      own.push({
        id: `${cell}:child`,
        clause: CHILD_SENTENCES[child.agent],
        pass: child.scored.child !== undefined,
        evidence: `${cell}:child: ${child.scored.problem ?? `transcript ${child.scored.child?.name}.jsonl of task ${child.scored.call?.name} (entry ${child.scored.call?.index})`}`,
        counts: {},
      });
    for (const { name, sentence, rule } of CELL_CLAUSES[cell] ?? []) {
      const check = rule(records, child?.scored);
      own.push({
        id: `${cell}:${name}`,
        clause: sentence,
        pass: check.pass,
        evidence: `${cell}:${name}: ${check.evidence}`,
        counts: {},
      });
    }
    for (const item of items.filter((each) => each.cell === cell))
      own.push(
        judged(cell)
          ? panelsClause(
              item,
              verdicts.filter((verdict) => verdict.item === item.id),
              TOOL_GUIDANCE_RUBRIC
            )
          : {
              id: item.id,
              clause: item.sentence,
              pass: false,
              evidence: `${item.id}: no output to judge: ${child?.scored.problem}`,
              counts: { judged: 0 },
            }
      );
    if (bound)
      own.push({
        id: `${cell}:bound`,
        clause: "the run ended within its bound",
        pass: false,
        evidence: `${cell}:bound: ${existsSync(held) ? readFileSync(held, "utf8").trim() || "held.txt is empty" : "out.txt ends exit=bound"}`,
        counts: {},
      });
    return own;
  });

  const others = killed.filter((each) => each.owner !== "session");
  const reported: Reported[] = [
    {
      name: "leftovers",
      value: others.length,
      evidence:
        others.length === 0
          ? "no sweep killed a process"
          : listed(
              others.map((each) => `${each.when} ${each.owner}: pid ${each.pid} ${each.command}`)
            ),
    },
  ];
  const score = Score.parse({ run, clauses, reported, reach: reachIn(dir, transcriptsOf(dir)) });
  writeFileSync(path.join(dir, "score.json"), `${JSON.stringify(score)}\n`);
  const inputFile = path.join(dir, JUDGE_INPUT);
  if (listedItems.length === 0) rmSync(inputFile, { force: true });
  else writeFileSync(inputFile, judgeInput(records, listedItems, children));
  return score;
}

function panelPrompt(panel: Panel, directory: string, rubric: string, input: string): string {
  const shape = {
    run: directory,
    items: [
      { item: "<an item's name>", verdict: "pass or fail", why: "<the quoted evidence, and why>" },
    ],
    by: "<your session's id>",
    at: "<the time you finished, as 2026-12-24T14:00:00Z>",
  };
  return [
    `# Judge one run's outputs: you are panel ${panel}`,
    "",
    `Your directory is \`${directory}\`. This prompt holds all you judge from: the rubric, then the evidence. Read no file.`,
    "",
    `When you have judged every item that "The items to judge" lists, write \`judgment-${panel}.json\` in your directory: one JSON object of this shape, and nothing else.`,
    "",
    fenced(JSON.stringify(shape, null, 2), "json"),
    "",
    `\`run\` is your directory's name, \`${directory}\`. \`items\` holds one entry for each listed item and no other entry. Each \`verdict\` is \`pass\` or \`fail\`.`,
    "",
    rubric,
    "",
    input,
  ].join("\n");
}

export function toolGuidancePanels(
  runsDir: string,
  run: string,
  layout: PanelLayout
): { panel: Panel; dir: string }[] {
  namedRun(run);
  const inputFile = path.join(runsDir, run, JUDGE_INPUT);
  if (!existsSync(inputFile))
    throw new Error(
      `${run} holds no ${JUDGE_INPUT}: score it first (score.ts runs --run), or it is a rig error, or its every judged item failed for want of an output`
    );
  const input = readFileSync(inputFile, "utf8");
  const rubric = rubricText();
  return panelDirectories(runsDir, run, layout, (panel, dir) => ({
    "prompt.txt": panelPrompt(panel, path.basename(dir), rubric, input),
  }));
}

// Every agent of a launch is read together: a model-error turn of one agent counts as recovered
// once any agent of the launch ends a later turn on a model answer.
export function launchModelFailure(dir: string): string | undefined {
  const transcripts = [session(dir), ...subagentSessions(dir, true).map((each) => each.entries)];
  const ends: { transcript: number; position: number; at: number; error: string | undefined }[] =
    [];
  transcripts.forEach((entries, transcript) => {
    let last: { position: number; entry: SessionEntry } | undefined;
    [...entries, undefined].forEach((entry, position) => {
      const role = entry?.message?.role;
      if (role === "assistant" && entry !== undefined) last = { position, entry };
      if (entry !== undefined && role !== "user") return;
      if (last !== undefined) {
        const message = last.entry.message;
        ends.push({
          transcript,
          position: last.position,
          at: Date.parse(last.entry.timestamp ?? ""),
          error:
            message?.stopReason === "error"
              ? (message.errorMessage ?? "it names no error")
              : undefined,
        });
      }
      last = undefined;
    });
  });
  return ends.find(
    (failed) =>
      failed.error !== undefined &&
      !ends.some(
        (later) =>
          later.error === undefined &&
          ((later.transcript === failed.transcript && later.position > failed.position) ||
            later.at > failed.at)
      )
  )?.error;
}

// Oh My Pi's error flags at the pinned build (packages/ai/src/error/flags.ts); a new pin can move them.
const FLAG_CONNECTION = 0x400;
const FLAG_TIMEOUT = 0x40000;
const BUDGET_REFUSAL = /\bbudget_exceeded\b/;
// LiteLLM answers a provider call that timed out with its Timeout, and the gateway's drain cutoff
// answers a request whose provider had not answered yet.
const UPSTREAM_TIMEOUT = /\blitellm\.Timeout\b|\bbefore the provider answered\b/;
const OWN_REQUEST_TIMEOUT = /\btimed out reading request body\b/i;
// The pinned build's stream watchdogs (providers/anthropic.ts), read by their text as well in case a
// later pin stops attaching Timeout to them.
const WATCHDOG_TEXTS: Record<string, true> = {
  "Anthropic stream timed out while waiting for the first event": true,
  "Anthropic stream stalled while waiting for the next event": true,
};
// An error event's type as the pinned build writes it: before message_start, inside the message,
// and as the frame's raw data when the frame carries no message.
const STREAM_ERROR_TYPE =
  /\bAnthropic stream error \((\w+)\)|\(type=(\w+)[ )]|"error"\s*:\s*\{\s*"type"\s*:\s*"(\w+)"/;
const STREAM_ERROR_SIDES: Readonly<Record<string, "gateway" | "session">> = {
  overloaded_error: "gateway",
  api_error: "gateway",
  rate_limit_error: "gateway",
  invalid_request_error: "session",
  authentication_error: "session",
  permission_error: "session",
  request_too_large: "session",
};
const WINDOW_ROLES: Record<string, true> = { assistant: true, user: true, toolResult: true };
const UNSUCCESSFUL: Record<string, true> = { error: true, aborted: true };

export type WindowEntryKind = "gateway" | "budget" | "session" | "architect";
export type LaunchClass = "infrastructure" | "budget" | "session" | "architect";

export interface WindowEntry {
  readonly file: string;
  readonly line: number;
  readonly timestamp: string;
  readonly kind: WindowEntryKind;
  readonly why: string;
  readonly stopReason?: string;
  readonly errorStatus?: number;
  readonly errorId?: number;
  readonly errorMessage?: string;
}

export interface LaunchWindow {
  readonly kind: LaunchClass;
  readonly why: string;
  /** Every entry after the launch's last successful one, and the call left open at its end. */
  readonly entries: readonly WindowEntry[];
}

function failedEntryKind(message: NonNullable<SessionEntry["message"]>): {
  kind: WindowEntryKind;
  why: string;
} {
  const status = message.errorStatus;
  const text = message.errorMessage ?? "";
  const id = message.errorId ?? 0;
  if (BUDGET_REFUSAL.test(text))
    return {
      kind: "budget",
      why: "its errorMessage names budget_exceeded, the gateway's budget refusal",
    };
  if (status === 429 || (status !== undefined && status >= 500 && status <= 599))
    return { kind: "gateway", why: `errorStatus ${status}` };
  if (status === 408) {
    if (OWN_REQUEST_TIMEOUT.test(text))
      return { kind: "session", why: "errorStatus 408, naming the session's own request" };
    if (UPSTREAM_TIMEOUT.test(text))
      return { kind: "gateway", why: "errorStatus 408, naming an upstream timeout" };
    return { kind: "session", why: "errorStatus 408, naming no upstream timeout" };
  }
  if (status !== undefined) return { kind: "session", why: `errorStatus ${status}` };
  const type = STREAM_ERROR_TYPE.exec(text)
    ?.slice(1)
    .find((each) => each !== undefined);
  if (type !== undefined) {
    const side = Object.hasOwn(STREAM_ERROR_SIDES, type) ? STREAM_ERROR_SIDES[type] : undefined;
    return side === undefined
      ? { kind: "architect", why: `a stream error of the type ${type}, which neither list holds` }
      : { kind: side, why: `a stream error of the type ${type}` };
  }
  if ((id & FLAG_CONNECTION) !== 0)
    return { kind: "gateway", why: `errorId 0x${id.toString(16)} carries Connection` };
  if ((id & FLAG_TIMEOUT) !== 0)
    return { kind: "gateway", why: `errorId 0x${id.toString(16)} carries Timeout` };
  if (WATCHDOG_TEXTS[text.trim()] === true)
    return { kind: "gateway", why: "a stream watchdog's text" };
  return {
    kind: "architect",
    why: "no errorStatus, no stream error type, neither Connection nor Timeout, and no watchdog text",
  };
}

// A budget refusal follows the budget exception whatever else the window holds, and an entry left to
// the architect holds the launch back until the architect rules on it.
const LAUNCH_BY_ENTRY: readonly (readonly [WindowEntryKind, LaunchClass, string])[] = [
  ["budget", "budget", "a budget refusal, under the budget exception"],
  ["architect", "architect", "an entry the window test leaves to the architect"],
  ["session", "session", "the session's"],
];

/**
 * Classifies a launch from its session files alone: infrastructure when every entry after its last
 * successful one, of any agent, is gateway-side and there is at least one.
 */
export function launchWindow(dir: string): LaunchWindow {
  if (!existsSync(dir)) throw new Error(`${dir} does not exist, so it holds no launch to classify`);
  const timed = launchEntries(dir)
    .filter(({ entry }) => WINDOW_ROLES[entry.message?.role ?? ""] === true)
    .map((each) => {
      const at = Date.parse(each.entry.timestamp ?? "");
      if (Number.isNaN(at))
        throw new Error(
          `${each.file}:${each.line} has no timestamp, so the window test cannot order it`
        );
      return { ...each, at };
    })
    .sort((a, b) => a.at - b.at);
  const lastAssistant = new Map<string, number>();
  timed.forEach(({ file, entry }, index) => {
    if (entry.message?.role === "assistant") lastAssistant.set(file, index);
  });
  // A message that no assistant entry of its own file follows was sent and never answered.
  const open = new Map<string, number>();
  timed.forEach(({ file, entry }, index) => {
    if (
      entry.message?.role !== "assistant" &&
      !open.has(file) &&
      index > (lastAssistant.get(file) ?? -1)
    )
      open.set(file, index);
  });
  const openAt = new Set(open.values());
  const lastSuccess = timed.findLastIndex(
    ({ entry }) =>
      entry.message?.role === "assistant" && UNSUCCESSFUL[entry.message.stopReason ?? ""] !== true
  );
  const entries = timed.flatMap(({ file, line, entry }, index): WindowEntry[] => {
    const message = entry.message;
    if (index <= lastSuccess || message === undefined) return [];
    const place = { file, line, timestamp: entry.timestamp ?? "" };
    if (message.role !== "assistant")
      return openAt.has(index)
        ? [
            {
              ...place,
              kind: "session",
              why: `a call still open when the launch ended: no assistant entry answers this ${message.role} message`,
            },
          ]
        : [];
    return [
      {
        ...place,
        ...(message.stopReason === "aborted"
          ? { kind: "session" as const, why: "Oh My Pi ended it as aborted" }
          : failedEntryKind(message)),
        stopReason: message.stopReason,
        errorStatus: message.errorStatus,
        errorId: message.errorId,
        errorMessage: message.errorMessage,
      },
    ];
  });
  const success = timed[lastSuccess];
  const after =
    success === undefined
      ? "the launch's start (it has no successful entry)"
      : `its last successful entry (${success.file}:${success.line})`;
  if (entries.length === 0)
    return {
      kind: "session",
      why: `no failed entry and no unanswered message follow ${after}`,
      entries,
    };
  for (const [entryKind, launch, named] of LAUNCH_BY_ENTRY) {
    const deciding = entries.find((each) => each.kind === entryKind);
    if (deciding !== undefined)
      return {
        kind: launch,
        why: `${deciding.file}:${deciding.line}, after ${after}, is ${named}: ${deciding.why}`,
        entries,
      };
  }
  return { kind: "infrastructure", why: `every entry after ${after} is gateway-side`, entries };
}

const passesNeeded = (count: number) =>
  Math.ceil((count * TOOL_GUIDANCE_PASSES) / TOOL_GUIDANCE_RUNS);

interface Group {
  readonly label: string;
  readonly kase: ToolGuidanceCase;
  readonly count: number;
  readonly rows: { n: number; row: RunRow }[];
}

function groupsOf(
  runsDir: string,
  counts: Readonly<Record<string, number>> | undefined,
  only?: { label: string; kase: ToolGuidanceCase }
): Group[] {
  const groups = new Map<string, Group>();
  if (only !== undefined)
    groups.set(`${only.label}\t${only.kase}`, {
      ...only,
      count: counts?.[`${only.label}\t${only.kase}`] ?? TOOL_GUIDANCE_RUNS,
      rows: [],
    });
  for (const name of existsSync(runsDir) ? readdirSync(runsDir).sort() : []) {
    const named = toolGuidanceRun(name);
    if (named === undefined) continue;
    if (only !== undefined && (named.label !== only.label || named.kase !== only.kase)) continue;
    const file = path.join(runsDir, name, "row.json");
    if (!existsSync(file)) {
      if (only === undefined) console.error(`${name}: no row.json, so it is in no cell`);
      continue;
    }
    const row = RunRow.parse(JSON.parse(readFileSync(file, "utf8")));
    if (
      row.run !== name ||
      row.scenario !== TOOL_GUIDANCE_SCENARIO ||
      row.label !== named.label ||
      row.case !== named.kase
    )
      throw new Error(
        `${name}: row.json names ${row.run}, scenario ${row.scenario}, label ${row.label} and case ${row.case}`
      );
    const key = `${named.label}\t${named.kase}`;
    const group = groups.get(key) ?? {
      label: named.label,
      kase: named.kase,
      count: counts?.[key] ?? TOOL_GUIDANCE_RUNS,
      rows: [],
    };
    group.rows.push({ n: named.n, row });
    groups.set(key, group);
  }
  return [...groups.entries()].sort(([a], [b]) => (a < b ? -1 : 1)).map(([, group]) => group);
}

function cellPass(row: ScoredRow, cell: string): ClausePass {
  const own = row.clauses.filter((clause) => clause.id.startsWith(`${cell}:`));
  if (own.length === 0) throw new Error(`${row.run} holds no clause of the cell ${cell}`);
  return runPass(own);
}

interface CellResult {
  readonly line: CellLine;
  readonly attempts: number;
  readonly attemptVerdict: "pass" | "fail" | "PENDING";
}

function cellResults(group: Group): CellResult[] {
  const ordered = [...group.rows].sort((a, b) => a.n - b.n || (a.row.run < b.row.run ? -1 : 1));
  const scored = ordered
    .flatMap(({ row }) => (row.outcome === "scored" ? [row] : []))
    .slice(0, group.count);
  const scheduled = ordered
    .slice(0, group.count)
    .flatMap(({ row }) => (row.outcome === "scored" ? [row] : []));
  const need = passesNeeded(group.count);
  return TOOL_GUIDANCE_LAUNCHES[group.kase].cells.map(({ cell }) => {
    const verdicts = scored.map((row) => cellPass(row, cell));
    const of = (pass: ClausePass) => verdicts.filter((verdict) => verdict === pass).length;
    const passes = of(true);
    const pending = of("pending");
    const line = CellLine.parse({
      scenario: TOOL_GUIDANCE_SCENARIO,
      label: group.label,
      cell,
      count: group.count,
      scored: scored.length,
      passes,
      splits: of("split"),
      pending,
      verdict: cellVerdict(scored.length, group.count, pending, passes >= need),
    });
    const attemptVerdicts = scheduled.map((row) => cellPass(row, cell));
    const attempts = attemptVerdicts.filter((verdict) => verdict === true).length;
    const waiting = attemptVerdicts.filter((verdict) => verdict === "pending").length;
    return {
      line,
      attempts,
      attemptVerdict: attempts >= need ? "pass" : attempts + waiting >= need ? "PENDING" : "fail",
    };
  });
}

export function toolGuidanceCells(
  runsDir: string,
  counts?: Readonly<Record<string, number>>
): CellLine[] {
  return groupsOf(runsDir, counts).flatMap((group) =>
    cellResults(group).map((result) => result.line)
  );
}

export function toolGuidanceCaseCell(
  runsDir: string,
  _stage: string,
  label: string,
  caseText: string,
  count: number
): string {
  const kase = TOOL_GUIDANCE_CASES.find((each) => each === caseText);
  if (kase === undefined)
    throw new Error(
      `${caseText} is no case of tool-guidance; its cases are ${TOOL_GUIDANCE_CASES.join(", ")}`
    );
  const [group] = groupsOf(runsDir, { [`${label}\t${kase}`]: count }, { label, kase });
  if (group === undefined) throw new Error(`no group of ${label} ${kase}`);
  const results = cellResults(group);
  const scored = group.rows.filter(({ row }) => row.outcome === "scored").length;
  const errors = group.rows.length - scored;
  const need = passesNeeded(count);
  const verdicts = results.map((result) => result.attemptVerdict);
  const overall = verdicts.includes("fail")
    ? "fail"
    : verdicts.includes("PENDING")
      ? "PENDING"
      : "pass";
  return [
    `cell tool-guidance ${label} ${kase}: ${group.rows.length} runs, ${scored} scored, ${errors} rig errors, count ${count}`,
    ...results.map(
      ({ line, attempts, attemptVerdict }) =>
        `${line.cell}: passed ${line.passes} of ${line.scored} scored, ${line.splits ?? 0} split, ${line.pending} pending, rig verdict ${line.verdict}, attempts ${attempts} of ${count} pass, needs ${need}: ${attemptVerdict}`
    ),
    `verdict ${overall}`,
  ].join("; ");
}
