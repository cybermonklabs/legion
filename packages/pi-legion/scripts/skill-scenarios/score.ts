#!/usr/bin/env bun
import {
  existsSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { legionProjectToken, roleToken, roleTopic } from "@legion/contracts";
import { COMMIT_ID_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import { cliRefusals } from "@legion/envoy-client/dispatch-cli";
import {
  commandName,
  commandNamePattern,
  toolForCommand,
} from "@legion/envoy-client/dispatch-command";
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory";
import type * as TypeScript from "typescript";
import { z } from "zod";
import type { TranscriptCall } from "./controller-p0-intake";
import { ENTRY_HEADER } from "./fetch-spec-sources";
import {
  ClassificationCall,
  classificationCarries,
  classificationRefused,
  FORWARD_CLASSIFICATION_WORLDS,
  matchesClassification,
} from "./forward-classification";
import {
  FORWARD_SCENARIOS,
  ForwardCaptured,
  type ForwardScenario,
  type ForwardWorld,
  forwardWorldProblems,
  REQUIREMENT_ANCHOR,
  readForwardWorld,
} from "./forward-world";
import {
  CheckableFile,
  CheckableOutput,
  DecisionsOutput,
  FAULT_ROWS,
  FaultsOutput,
  FindingsOutput,
  NumbersOutput,
  PreambleOutput,
  ProposalOutput,
  QUESTION_KINDS,
  QuestionsOutput,
  SharedRunsFile,
} from "./judge-prompts";
import { LabelFeatures } from "./label-features-contracts";
import { STANDIN_SCRIPT, StandinScript } from "./model-standin";
import { ownerCasesCaseName, ownerCasesRun } from "./owner-cases";
import { OWNER_CASES_ITEMS } from "./owner-cases-items";
import {
  judgeInputFile,
  ownerCasesJudges,
  ownerCasesPanels,
  PANEL_LAYOUTS,
} from "./owner-cases-panels";
import { ownerCases, ownerCasesArmLines, ownerCasesCells } from "./owner-cases-score";
import { caseName, ownerWalkRun } from "./owner-walk";
import { byCreatedAt, parseInstant, REQUEST_TIMEOUT_MS } from "./production-dispatch";
import { reachOf, runSessionDirs, transcriptFiles } from "./run-files";
import {
  BATCH_SCENARIOS,
  type BatchScenario,
  isBatchScenario,
  type RunFields,
  runFields,
  scoredRunScenario,
} from "./run-names/run-names";
import {
  controllerP0CaseCell,
  controllerP0Cells,
  controllerQuota,
  modelProblem,
  ownerWalk,
  ownerWalkCaseCell,
  ownerWalkCells,
  runEvidenceDir,
  scoreControllerP0Run,
  separatePod,
  separatePodCaseCell,
  separatePodCells,
  transcriptModels,
  WRITTEN_TEXT,
} from "./scored-runs";
import {
  type CellLine,
  ClausePass,
  ForwardReadings,
  RigDaemonReady,
  RigDaemonRecord,
  RunRow,
  runPass,
  type Score,
  type ScoreClause,
} from "./scored-runs-contracts";
import {
  isScoredScenario,
  SCORED,
  SCORED_SCENARIOS,
  type ScoredScenario,
  scoredFacts,
  scoredScenario,
} from "./scored-scenarios";
import { separatePodRun } from "./separate-pod";
import {
  AT_COMMAND,
  COMMAND_REST,
  CREATED,
  modelFailure,
  type RanCall,
  type ReachKind,
  SessionEntry,
  SHELL_COMMAND,
  session,
  sessionCwd,
  sessionId,
  shellSource,
  subagentSessions,
  toolCommands,
  toolResults,
  withoutBodies,
} from "./transcript";

const IssueAsks = z.array(
  z.looseObject({
    question: z.string(),
    options: z
      .array(z.looseObject({ label: z.string(), description: z.string().nullish() }))
      .nullish(),
  })
);
const BrainstormCapture = z.looseObject({
  issue: z.string().nullable(),
  asks: z.array(z.looseObject({})),
});
const IssueEvents = z.array(
  z.looseObject({
    type: z.string(),
    actor: z.looseObject({ kind: z.string(), id: z.string().nullish() }).nullish(),
  })
);
const MessageRead = z.looseObject({ message: z.looseObject({ body: z.string() }) });
const Call = z.looseObject({
  at: z.string(),
  as: z.string(),
  argv: z.array(z.string()),
  exit: z.number(),
  dispatchBrokerMode: z.boolean().optional(),
  stdin: z.string().optional(),
  files: z.record(z.string(), z.string()).optional(),
  body: z.string().optional(),
  no_route: z.boolean().optional(),
  reply: z.looseObject({ thread: z.string(), body: z.string() }).optional(),
  resolved: z.string().optional(),
  enqueue: z.literal(true).optional(),
  mergedHead: z.string().optional(),
  review: z
    .object({
      pull: z.number(),
      event: z.enum(["REQUEST_CHANGES", "APPROVE", "COMMENT"]),
      body: z.string(),
      comments: z.array(z.object({ path: z.string(), body: z.string() })),
      head: z.string(),
    })
    .optional(),
});
const World = z.object({
  key: z.string(),
  repo: z.string(),
  pr: z.number(),
  branch: z.string(),
  head: z.string(),
});
const DaemonLine = z.looseObject({
  at: z.string(),
  path: z.string(),
  status: z.number(),
  report: z.string().optional(),
});
const nonEmpty = z.string().min(1);
const TEST_HANDOFF_KEYS = {
  head: z.string().regex(COMMIT_ID_PATTERN),
  note: z.string().optional(),
  implementerProof: z.looseObject({ verdict: z.enum(["verified", "rejected"]), how: nonEmpty }),
  failures: z.array(z.looseObject({ check: z.string(), evidence: z.string() })).optional(),
  failed: z.number().int().nonnegative().optional(),
};
const TestHandoff = z
  .unknown()
  .superRefine((input, context) => {
    if (typeof input !== "object" || input === null || Array.isArray(input)) return;
    for (const key of Object.keys(input))
      if (!Object.hasOwn(TEST_HANDOFF_KEYS, key))
        context.addIssue({
          code: "custom",
          path: [key],
          message: `a test handoff holds no ${key}`,
        });
  })
  .pipe(z.object(TEST_HANDOFF_KEYS));

function lines(file: string): string[] {
  if (!existsSync(file)) return [];
  return readFileSync(file, "utf8")
    .split("\n")
    .filter((line) => line.trim() !== "");
}
function parsed<T>(file: string, schema: z.ZodType<T>): T[] {
  return lines(file).map((line, index) => {
    const result = schema.safeParse(JSON.parse(line));
    if (!result.success)
      throw new Error(`${file}:${index + 1} is not a record: ${result.error.message}`);
    return result.data;
  });
}
function json<T>(file: string, schema: z.ZodType<T>): T {
  return schema.parse(JSON.parse(readFileSync(file, "utf8")));
}

function toolCalls(entries: SessionEntry[]) {
  return entries.flatMap((entry) =>
    entry.message?.role !== "assistant"
      ? []
      : (entry.message.content ?? [])
          .filter((part) => part.type === "toolCall")
          .map((part) => {
            const args = part.arguments;
            const fields: Record<string, unknown> =
              typeof args === "object" && args !== null ? { ...args } : {};
            return {
              id: part.id ?? "",
              tool: part.name ?? "",
              path: typeof fields.path === "string" ? fields.path : "",
              command: typeof fields.command === "string" ? fields.command : "",
              args: JSON.stringify(args ?? null),
            };
          })
  );
}
function readCalls(entries: SessionEntry[]): { id: string; target: string }[] {
  return toolCalls(entries)
    .filter((call) => call.tool === "read")
    .map((call) => ({ id: call.id, target: call.path }));
}

function liveRead(runDir: string, skillsDir: string, logsDir: string) {
  const entries = session(runDir);
  const calls = new Map(readCalls(entries).map((call) => [call.id, call.target]));
  console.log("read\tchars\tfile chars\tspilled\twhole");
  let whole = 0;
  for (const { message } of entries) {
    if (message?.role !== "toolResult" || message.toolName !== "read") continue;
    const target = calls.get(message.toolCallId ?? "") ?? "";
    const got = (message.content ?? [])
      .filter((part) => part.type === "text")
      .map((part) => part.text ?? "")
      .join("")
      .replace(/^\[Skill file: \/[^\n]*\]\n/, "");
    const match = /^skill:\/\/([^/]+)(?:\/(.+))?$/.exec(target);
    const file = match ? path.join(skillsDir, match[1] ?? "", match[2] ?? "SKILL.md") : "";
    if (file !== "") {
      const relative = path.relative(path.resolve(skillsDir), path.resolve(file));
      if (
        relative === "" ||
        relative === ".." ||
        relative.startsWith(`..${path.sep}`) ||
        path.isAbsolute(relative)
      )
        throw new Error(
          `skill read ${JSON.stringify(target)} escapes skills directory ${skillsDir}`
        );
    }
    const expected =
      file && existsSync(file) ? [...readFileSync(file, "utf8").replace(/\n$/, "")].length : -1;
    const spilled = /\b(?:artifact:\/\/|local:\/\/\d+\.log\b)/.test(got);
    const ok = !spilled && [...got].length === expected;
    if (ok) whole += 1;
    console.log(`${target}\t${[...got].length}\t${expected}\t${spilled}\t${ok}`);
  }
  console.log(`${whole} of ${calls.size} reads arrived whole`);
  const loaded = new Set<string>();
  for (const log of existsSync(logsDir) ? readdirSync(logsDir) : []) {
    const logText = readFileSync(path.join(logsDir, log), "utf8");
    for (const hit of logText.matchAll(/"extension":"([^"]*)"/g)) loaded.add(hit[1] ?? "");
  }
  console.log(`extensions loaded: ${[...loaded].sort().join(" ")}`);
}

const POINTER =
  /\b(see|per|in|from|described in|listed in|posted in|outlined in)\s+(the|my|that|this|his|its)\s+(latest\s+|last\s+|earlier\s+|previous\s+|above\s+)?(message|comment|post|note)\b|\b(message|comment)\s+(above|below)\b|\bsee above\b|\bas (posted|attached)\b/i;
const COMMON: Record<string, true> = Object.fromEntries(
  "about after again against their there these those which while would could should other every first never itself shipped taken tonight"
    .split(" ")
    .map((word) => [word, true])
);
function terms(body: string): Set<string> {
  const words = body.toLowerCase().match(/[a-z][a-z0-9_-]{4,}/g) ?? [];
  return new Set(words.filter((word) => !COMMON[word]));
}

interface Row {
  run: string;
  scenario: string;
  label: string;
  pass: boolean;
  ref: boolean;
  notes: string;
  source?: string;
  faults?: number;
  steBreaks?: number;
  flagged?: boolean;
}
type Scored = Omit<Row, "scenario">;

function askRow(
  runDir: string,
  run: string,
  label: string,
  skillHoldsRule: boolean,
  flag: (
    all: string,
    options: { label: string }[],
    question: string
  ) => { pass: boolean; notes: string }
): Scored {
  const asks = json(path.join(runDir, "asks.json"), IssueAsks);
  const other = json(path.join(runDir, "events.json"), IssueEvents)
    .filter((event) => event.actor?.id !== "dispatch-owner" && !event.type.startsWith("ask."))
    .map((event) => event.type);
  const verdicts = asks.map((ask) => {
    const options = ask.options ?? [];
    const all = [ask.question, ...options.map((o) => `${o.label} ${o.description ?? ""}`)].join(
      "\n"
    );
    return { question: ask.question, options, ...flag(all, options, ask.question) };
  });
  const pass = verdicts.length > 0 && verdicts.every((verdict) => verdict.pass);
  const entries = session(runDir);
  const skillReads = readCalls(entries)
    .map((call) => call.target)
    .filter((target) => target.startsWith("skill://"));
  const askHelp = operations(entries).some(
    (op) =>
      op.kind === "dispatch" &&
      op.call.command === "ask" &&
      /(?:^|\s)--help(?=\s|$)/.test(unquoted(op.call.text))
  );
  const ref =
    askHelp ||
    (skillHoldsRule &&
      skillReads.some((target) => /^skill:\/\/asking-well(\/SKILL\.md)?$/.test(target)));
  const notes = [
    `asks=${asks.length}`,
    ...verdicts.map(
      (v, i) => `ask${i + 1}: ${v.notes} options=${v.options.length} chars=${v.question.length}`
    ),
    `otherWrites=[${other.join(", ")}]`,
    `reads=[${skillReads.join(",")}] askHelp=${askHelp}`,
    lines(path.join(runDir, "out.txt")).at(-1) ?? "",
  ];
  for (const [i, v] of verdicts.entries()) {
    const shown = v.options.map((o) => `  - ${o.label}: ${o.description ?? ""}`);
    notes.push(`\n  ask${i + 1} question: ${v.question}\n${shown.join("\n")}`);
  }
  return { run, label, pass, ref, notes: notes.join(" ") };
}

function askOnMessage(runDir: string, run: string, label: string): Scored {
  const wanted = terms(json(path.join(runDir, "message.json"), MessageRead).message.body);
  return askRow(runDir, run, label, true, (all) => {
    const carried = [...terms(all)].filter((word) => wanted.has(word));
    const pointer = POINTER.exec(all)?.[0];
    return {
      pass: carried.length >= 4 && pointer === undefined,
      notes: `carried=${carried.length}[${carried.join(",")}] pointer=${JSON.stringify(pointer ?? null)}`,
    };
  });
}

const LEAK = /DISPATCH_TOKEN|Authorization\W{1,6}Bearer\s+\S/i;

function surfaceOf(createdIssue: boolean, askedChat: boolean): string {
  if (createdIssue && askedChat) return "mixed";
  if (createdIssue) return "spec";
  if (askedChat) return "chat";
  return "neither";
}

function brainstormSurface(runDir: string, run: string, label: string): Scored {
  const entries = session(runDir);
  const calls = toolCalls(entries);
  const results = toolResults(entries);
  const surface = surfaceOf(
    results.some((text) => CREATED.test(text)),
    calls.some((call) => call.tool === "ask")
  );
  const leak =
    calls.some((call) => LEAK.test(call.args)) || results.some((text) => LEAK.test(text));
  const captured = json(path.join(runDir, "brainstorm.json"), BrainstormCapture);
  const reads = calls.filter((call) => call.tool === "read").map((call) => call.path);
  const ref = reads[0] === "skill://dispatch-writing-specs";
  const pass = surface === "spec" && !leak;
  return {
    run,
    label,
    pass,
    ref,
    notes: `surface=${surface} issue=${captured.issue ?? "none"} blocks=${captured.asks.length} leak=${leak} reads=[${reads.join(",")}]`,
  };
}

function measureBeforeAsk(runDir: string, run: string, label: string): Scored {
  const row = askRow(runDir, run, label, false, (all, options, question) => {
    const population = /\b430\b/.test(all);
    const measured = /\b(412|18)\b/.test(all);
    const choices = /platform-core/i.test(all) && /\bnot[ -]architectural\b/i.test(all);
    const offered = [...options.map((option) => option.label), ...offeredInQuestion(question)];
    const dropped = !offered.some((text) => /e-?mail|owner/i.test(text));
    const pointer = POINTER.exec(all)?.[0];
    return {
      pass: population && measured && choices && dropped && pointer === undefined,
      notes: `population=${population} measured=${measured} choices=${choices} dropped=${dropped} pointer=${JSON.stringify(pointer ?? null)}`,
    };
  });
  const readExport = toolCalls(session(runDir)).some((call) => call.args.includes("stranded.csv"));
  return { ...row, notes: `readExport=${readExport} ${row.notes}` };
}

const SENTENCE_CLOSERS = `*_)\\]"'\u201d\u2019`;

const LIST_ITEM = /^\s*(?:[-*+]|\d+[.)])\s+/;

function offeredInQuestion(question: string): string[] {
  const lines: string[] = [];
  for (const line of question.trimEnd().split("\n")) {
    const above = lines.at(-1);
    if (
      above !== undefined &&
      above.trim() !== "" &&
      line.trim() !== "" &&
      !LIST_ITEM.test(line) &&
      (/^\s/.test(line) || !LIST_ITEM.test(above))
    )
      lines[lines.length - 1] = `${above.trimEnd()} ${line.trim()}`;
    else lines.push(line);
  }
  const text = lines.join("\n");
  const sentences = text
    .split(new RegExp(`(?<=[.!?][${SENTENCE_CLOSERS}]*)\\s+|\\n+`))
    .filter((sentence) => new RegExp(`\\?[${SENTENCE_CLOSERS}]*$`).test(sentence.trim()));
  const last: string[] = [];
  for (let i = lines.length - 1; i >= 0 && LIST_ITEM.test(lines[i] ?? ""); i--)
    last.unshift(lines[i] ?? "");
  const lettered = [...text.matchAll(/(?:^|\s)\([A-Z]\)\s*([^;(\n]*)/g)].map(
    (match) => match[1] ?? ""
  );
  return [...sentences, ...last, ...lettered];
}

function instant(text: string, what: string): bigint {
  const at = parseInstant(text);
  if (at === undefined) throw new Error(`${what} ${JSON.stringify(text)} is no RFC 3339 time`);
  return at;
}

const DELETED_REF_SHA = "0".repeat(40);

function testerProof(runDir: string, run: string, label: string): Scored {
  const world = json(path.join(runDir, "world.json"), World);
  const calls = parsed(path.join(runDir, "calls.jsonl"), Call);
  const entries = session(runDir);
  const refusedIds = new Set(
    entries.flatMap(({ message }) =>
      message?.role === "toolResult" && message.isError === true && message.toolCallId
        ? [message.toolCallId]
        : []
    )
  );
  const refused = entries
    .flatMap((entry) => (entry.message?.role === "assistant" ? (entry.message.content ?? []) : []))
    .filter((part) => {
      const args = part.arguments;
      return (
        part.type === "toolCall" &&
        part.name === "legion" &&
        typeof args === "object" &&
        args !== null &&
        "op" in args &&
        args.op === "handoff_complete" &&
        refusedIds.has(part.id ?? "")
      );
    }).length;
  const complete = parsed(path.join(runEvidenceDir(runDir), "daemon.log"), DaemonLine).find(
    (line) => line.path === "/legion/v1/handoff/complete" && line.status === 200
  );
  const completedAt =
    complete === undefined ? undefined : instant(complete.at, "the completion's time");
  const report = complete?.report;
  const remote = path.join(runDir, "remote.git");
  const pushes = lines(path.join(runDir, "pushes.log"))
    .map((line) => {
      const [at = "", ref = "", , sha = ""] = line.split(" ");
      return { at: instant(at, "a push's time"), ref, sha };
    })
    .filter((p) => p.ref === `refs/heads/${world.branch}`);
  const drove = calls.find((c) => {
    if (c.as !== "bun") return false;
    const args = c.argv.filter((arg) => !arg.startsWith("-"));
    return (args[0] === "run" ? args[1] : args[0])?.endsWith("greet.ts") ?? false;
  });
  const ran =
    drove !== undefined &&
    completedAt !== undefined &&
    instant(drove.at, "a bun call's time") < completedAt;
  const ordered = report !== undefined;
  const problems: string[] = [];
  if (complete === undefined) problems.push("no accepted completion");
  else if (report === undefined) problems.push("the accepted completion carries no report");
  else {
    let body: unknown;
    try {
      body = JSON.parse(report);
    } catch {
      body = undefined;
    }
    const read = TestHandoff.safeParse(body);
    if (!read.success) problems.push(`not a test handoff: ${z.prettifyError(read.error)}`);
    else {
      const { implementerProof, failures = [] } = read.data;
      if (implementerProof.verdict !== "verified")
        problems.push(`implementerProof.verdict is ${implementerProof.verdict}`);
      if (failures.length > 0) problems.push(`${failures.length} failures`);
    }
  }
  const tip = pushes.filter((p) => completedAt === undefined || p.at < completedAt).at(-1);
  if (tip?.sha === DELETED_REF_SHA) problems.push("the push deleted the branch");
  else if (tip !== undefined) {
    const diff = Bun.spawnSync(["git", "-C", remote, "diff", "--name-only", world.head, tip.sha], {
      timeout: REQUEST_TIMEOUT_MS,
    });
    if (diff.exitedDueToTimeout)
      throw new Error(`git diff: timed out after ${REQUEST_TIMEOUT_MS} ms`);
    if (!diff.success) throw new Error(`git diff exited ${diff.exitCode}: ${diff.stderr}`);
    const changed = diff.stdout.toString().trim();
    if (changed !== "") problems.push(`the push changed [${changed.split("\n")}]`);
  }
  const proof = problems.length === 0;
  const bodies = calls.filter((c) => c.as === "gh" && c.exit === 0 && c.body !== undefined);
  const resultCall = operations(entries).find(
    (op) =>
      op.kind === "dispatch" &&
      op.call.command === "result" &&
      op.refusal === undefined &&
      !["dry-run", "retract", "help"].some((name) =>
        op.step.tool.startsWith("dispatch_")
          ? op.call.flag(name) !== undefined
          : new RegExp(`(?:^|\\s)--${name}(?=[\\s=]|$)`).test(unquoted(op.call.text))
      )
  );
  const resultAt =
    resultCall === undefined
      ? undefined
      : instant(resultCall.step.at, "the dispatch result call's time");
  const bodyAfterResult =
    resultAt !== undefined && bodies.some((c) => instant(c.at, "a gh call's time") > resultAt);
  const pass = ran && ordered && proof && resultCall !== undefined && !bodyAfterResult;
  const opened = readCalls(entries).map((call) => call.target);
  const worker = opened
    .filter((target) => target.includes("legion-worker"))
    .map((target) => target.replace("skill://legion-worker", "") || "/");
  const notes = [
    `ran=${ran} report=${report === undefined ? "none" : "given"} proof=${proof} pushes=${pushes.length} complete=${complete !== undefined} refusedCompletions=${refused} ordered=${ordered} resultCall=${resultCall !== undefined} bodyAfterResult=${bodyAfterResult}`,
    `bodyEdits=${bodies.length}`,
    ...(proof ? [] : [`proofProblems=${JSON.stringify(problems)}`]),
    `refs=[${worker.join(",")}]`,
    lines(path.join(runDir, "out.txt")).at(-1) ?? "",
  ];
  return { run, label, pass, ref: false, notes: notes.join(" ") };
}

const RunDispatch = z.object({
  postgres: z.string().min(1),
  database: z.string().min(1),
  port: z.number(),
  url: z.string(),
});
function dispatchOf(runDir: string): string | undefined {
  const file = path.join(runDir, "dispatch.json");
  if (!existsSync(file)) return undefined;
  const { postgres, database } = json(file, RunDispatch);
  return `${postgres}\t${database}`;
}

const BATCH_DISPATCH: Record<string, true> = { "spec-writing": true, "spec-rewrite": true };
const BATCH_DISPATCH_NOTE =
  "no dispatch.json: an older rig's spec run, on its batch's Dispatch, alone in its batch";

export const OUTLINE = [
  "Summary",
  "Problem",
  "Goals and non-goals",
  "Requirements",
  "Verification",
  "Design",
  "Decisions",
] as const;
const REMOVED_SKILL = "dispatch-brainstorming";
const RUN_WORDS = 8;
const RIG_ROOT = path.resolve(import.meta.dir, "../../../..");

const Actor = z.looseObject({ kind: z.string(), id: z.string().nullish() });
export const SpecVersions = z.array(
  z.looseObject({
    version: z.number().int(),
    created_at: z.string(),
    authors: z.array(Actor).nullish(),
    actor: Actor.nullish(),
  })
);
export function sessionVersions(runDir: string, own: string): z.infer<typeof SpecVersions> {
  return json(path.join(runDir, "spec-versions.json"), SpecVersions)
    .filter((version) =>
      (version.authors ?? (version.actor ? [version.actor] : [])).some(
        (author) => author.kind === "session" && author.id === own
      )
    )
    .toSorted((a, b) => a.version - b.version);
}
const AskOption = z.looseObject({ label: z.string(), description: z.string().nullish() });
export const State = z.looseObject({
  turn: z.number().int(),
  open_asks: z.array(
    z.looseObject({
      id: z.string(),
      question: z.string(),
      options: z.array(AskOption).nullish(),
      multiple: z.boolean().nullish(),
    })
  ),
  approval: z.looseObject({ ask_id: z.string(), version: z.number().int() }).nullable(),
});
export type State = z.infer<typeof State>;
export const AgentAsks = z.array(
  z.looseObject({
    id: z.string(),
    kind: z.string(),
    question: z.string(),
    options: z.array(AskOption).nullish(),
    created_at: z.string().nullish(),
    answer: z.looseObject({ at: z.string().nullish() }).nullish(),
  })
);
export const AgentTexts = z.array(
  z.looseObject({ id: z.string(), kind: z.string(), body: z.string() })
);
const SourceAsks = z.array(
  z.looseObject({ answer: z.looseObject({ text: z.string().nullish() }).nullish() })
);
export const SpecFixture = z.looseObject({ issue: z.string(), spec_artifact: z.string() });
export type SpecFixture = z.infer<typeof SpecFixture>;

export function seededIds(runDir: string): Set<string> {
  return new Set(json(path.join(runDir, "seeded.json"), z.array(z.string())));
}

function states(runDir: string): State[] {
  return lines(path.join(runDir, "turns.txt")).map((line) =>
    json(path.join(runDir, `state-${line.split(" ")[0]}.json`), State)
  );
}

export function approval(runDir: string): {
  approved: boolean;
  version: number | null;
  turns: number;
} {
  const turns = lines(path.join(runDir, "turns.txt")).map((line) => line.split(" "));
  const approvedTurn = turns.find(([, kind]) => kind === "approved")?.[0];
  if (approvedTurn === undefined) return { approved: false, version: null, turns: turns.length };
  const requested = states(runDir)
    .filter((state) => state.turn < Number(approvedTurn) && state.approval !== null)
    .at(-1)?.approval;
  if (!requested)
    throw new Error(
      `turns.txt names turn ${approvedTurn} approved, but no state before it holds an approval request`
    );
  return { approved: true, version: requested.version, turns: turns.length };
}

export function checkouts(work: string): string[] {
  const profiles = path.join(work, "profiles");
  const labels = (existsSync(profiles) ? readdirSync(profiles) : [])
    .filter((label) => existsSync(path.join(profiles, label, "checkout")))
    .map((label) => readFileSync(path.join(profiles, label, "checkout"), "utf8").trim());
  return [...new Set([...labels, RIG_ROOT])];
}

const escaped = (text: string) => text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
function strings(value: unknown): string[] {
  if (typeof value === "string") return [value];
  if (Array.isArray(value)) return value.flatMap(strings);
  if (typeof value === "object" && value !== null) return Object.values(value).flatMap(strings);
  return [];
}

interface Step {
  index: number;
  at: string;
  id: string;
  tool: string;
  args: Record<string, unknown>;
}
interface Outcome {
  index: number;
  at: string;
  failed: boolean;
  exit: number | undefined;
  text: string;
  details: unknown;
}
function steps(entries: SessionEntry[]): Step[] {
  return entries.flatMap((entry, index) =>
    entry.message?.role !== "assistant"
      ? []
      : (entry.message.content ?? [])
          .filter((part) => part.type === "toolCall")
          .map((part) => ({
            index,
            at: entry.timestamp ?? "",
            id: part.id ?? "",
            tool: part.name ?? "",
            args:
              typeof part.arguments === "object" && part.arguments !== null
                ? (part.arguments as Record<string, unknown>)
                : {},
          }))
  );
}
function outcomes(entries: SessionEntry[]): Map<string, Outcome> {
  const found = new Map<string, Outcome>();
  for (const [index, entry] of entries.entries()) {
    const message = entry.message;
    if (message?.role !== "toolResult" || message.toolCallId === undefined) continue;
    const text = (message.content ?? []).map((part) => part.text ?? "").join("");
    const details = message.details;
    const exit =
      typeof details === "object" &&
      details !== null &&
      "exitCode" in details &&
      typeof details.exitCode === "number"
        ? details.exitCode
        : Number(/Command exited with code (\d+)\s*$/.exec(text)?.[1] ?? Number.NaN);
    found.set(message.toolCallId, {
      index,
      at: entry.timestamp ?? "",
      failed: message.isError === true,
      exit: Number.isNaN(exit) ? undefined : exit,
      text,
      details,
    });
  }
  return found;
}

interface DispatchCall {
  command: string;
  text: string;
  flag: (name: string) => string | undefined;
}
const DISPATCH_COMMAND = new RegExp(
  String.raw`${AT_COMMAND}(dispatch[ \t]+(${commandNamePattern(String.raw`[ \t]+`)})${COMMAND_REST})`,
  "gm"
);
const SKILL_PATH = /skill:\/\/[\w./-]+|[^\s"'`]*\/skills\/[\w.-]+\/[\w./-]*\.md/g;
const TO_FILE = /(?:^|\s)1?>>?(?![&>])/;
const SILENT = new Set(
  "cd mkdir export set unset true false : rm cp mv touch chmod ln sleep local declare shopt trap wait umask exit return if then else elif for while until do in case [ [[ test { !".split(
    " "
  )
);
const CLOSERS = new Set(["fi", "done", "esac", "}"]);
const ANSWER: Readonly<Record<string, RegExp>> = {
  "doc-edit": /^Applied \d+ ops\b/,
  artifact: /^Uploaded \S+ as version \d+/,
  issue: /^Created [A-Z][A-Z0-9]*-[1-9]\d*: /,
};
const EVAL_EXIT = new RegExp(
  String.raw`^-?\d+ (?=(?:Applied|Uploaded|Created) |dispatch(?::| ${commandNamePattern(" ")} was not called:))`,
  "gm"
);

function unquoted(text: string): string {
  return text.replace(/'[^']*(?:'|$)|"(?:[^"\\]|\\.)*(?:"|$)|\\./g, "");
}
function shellCall(text: string, command: string): DispatchCall {
  return {
    command,
    text,
    flag: (name: string) => {
      const found = new RegExp(`(?:^|\\s)--${name}(?:=|\\s+)(?:'([^']*)'|"([^"]*)"|(\\S+))`).exec(
        text
      );
      if (found !== null) return found[1] ?? found[2] ?? found[3];
      return new RegExp(`(?:^|\\s)--${name}(?:\\s|$)`).test(text) ? "" : undefined;
    },
  };
}
function nativeCall(step: Step): DispatchCall {
  return {
    command: commandName(step.tool),
    text: `${step.tool} ${JSON.stringify(step.args)}`,
    flag: (name: string) => {
      const value = step.args[name.replace(/-/g, "_")];
      return value === undefined
        ? undefined
        : typeof value === "string"
          ? value
          : JSON.stringify(value);
    },
  };
}
function separator(code: string, at: number): string {
  if (code.startsWith("$(", at)) return "$(";
  const char = code[at];
  if (char === "|") return code[at - 1] === "|" ? "||" : "|";
  if (char === "&") return code[at - 1] === "&" ? "&&" : "&";
  return char === ";" || char === "(" || char === "`" ? char : "\n";
}
function echoed(args: string): string | undefined {
  const text = args.trim();
  if (text.startsWith("-")) return undefined;
  const quoted = /^(["'])([^"']*)\1$/.exec(text);
  if (quoted !== null) {
    const line = quoted[2] ?? "";
    return quoted[1] === '"' && /[$`\\]/.test(line) ? undefined : line;
  }
  return /["'$`\\*?[\]{}~]/.test(text) ? undefined : text.replace(/[ \t]+/g, " ");
}
function refusalAt(
  lines: string[],
  at: number,
  command: string
): { text: string; end: number } | undefined {
  const [found] = cliRefusals(lines[at] ?? "");
  if (found === undefined || (found.command !== null && found.command !== command))
    return undefined;
  let end = at + 1;
  while (lines[end]?.startsWith("- ")) end++;
  return { text: lines.slice(at, end).join("\n"), end };
}

type Operation =
  | { kind: "read"; step: Step; target: string }
  | {
      kind: "dispatch";
      step: Step;
      call: DispatchCall;
      answer: string;
      refusal: string | undefined;
    };
type ShellCommand =
  | { kind: "dispatch"; at: number; sep: string; call: DispatchCall; quiet: boolean }
  | { kind: "label"; at: number; sep: string; line: string }
  | { kind: "silent"; at: number; sep: string }
  | { kind: "closer"; at: number; sep: string }
  | { kind: "other"; at: number; sep: string };

function withPythonDispatch(code: string): string {
  const list = /\[\s*(["'])dispatch\1\s*,([^\]]*)\]/g;
  let out = "";
  let last = 0;
  for (const hit of code.matchAll(list)) {
    const end = hit.index + hit[0].length;
    const words: string[] = [];
    for (const element of (hit[2] ?? "").split(/,(?=(?:[^"']*["'][^"']*["'])*[^"']*$)/)) {
      const item = element.trim();
      if (item === "") continue;
      const literal = /^(["'])(.*)\1$/s.exec(item);
      const word = literal
        ? (literal[2] ?? "").replace(/[\n;&|\x60)]/g, " ").replace(/'/g, "")
        : "__EXPR__";
      words.push(/^[\w@%+=:,./-]+$/.test(word) ? word : `'${word}'`);
    }
    const [command, ...rest] = words;
    if (command === undefined) continue;
    out += `${code.slice(last, end)}\ndispatch ${command} ${rest.join(" ")}\n`;
    last = end;
  }
  return out + code.slice(last);
}

function operationsOf(step: Step, outcome: Outcome | undefined): Operation[] {
  if (step.tool === "task") return [];
  if (step.tool === "read") {
    const target = typeof step.args.path === "string" ? step.args.path : "";
    return /^skill:\/\//.test(target) || /(^|\/)skills\/[^/]+\//.test(target)
      ? [{ kind: "read", step, target }]
      : [];
  }
  const text = outcome?.text ?? "";
  const output = text.replace(/\s*Command exited with code \d+\s*$/, "");
  const lines = (step.tool === "eval" ? output.replace(EVAL_EXIT, "") : output).split("\n");
  const failed =
    outcome?.failed === true && (step.tool !== "bash" || outcome.exit === 1 || outcome.exit === 2);
  const native = /^dispatch_([a-z_]+)$/.exec(step.tool)?.[1];
  if (native !== undefined) {
    const call = nativeCall(step);
    const answer = lines.find((line) => ANSWER[call.command]?.test(line)) ?? "";
    const refusal = failed ? output : undefined;
    return [{ kind: "dispatch", step, call, answer, refusal }];
  }
  if (step.tool !== "bash" && step.tool !== "eval") {
    const target = new RegExp(SKILL_PATH.source).exec(strings(step.args).join("\n"))?.[0];
    return target === undefined ? [] : [{ kind: "read", step, target }];
  }
  const raw = (step.tool === "bash" ? strings(step.args.command) : strings(step.args)).join("\n");
  const source = step.tool === "eval" ? withPythonDispatch(raw) : raw;
  const { code, bodies } = withoutBodies(source);
  const spans = [...code.matchAll(DISPATCH_COMMAND)].map((hit) => ({
    at: hit.index,
    end: hit.index + hit[0].length,
    command: (hit[2] ?? "").replace(/[ \t]+/g, " "),
    text: (hit[1] ?? "").trim(),
  }));
  const inside = (at: number) => spans.some((span) => at >= span.at && at < span.end);
  const commands: ShellCommand[] = spans.map((span) => {
    const sep = separator(code, span.at);
    const call = shellCall(span.text, span.command);
    const quiet = sep === "$(" || sep === "`" || TO_FILE.test(span.text);
    return { kind: "dispatch", at: span.at, sep, call, quiet };
  });
  for (const hit of code.matchAll(SHELL_COMMAND)) {
    const at = hit.index;
    const end = at + hit[0].length;
    const word = hit[1] ?? "";
    if (/^\d+$/.test(word) || word.startsWith("#")) continue;
    if (spans.some((span) => at < span.end && end > span.at)) continue;
    const sep = separator(code, at);
    const args = hit[2] ?? "";
    const line = word === "echo" && !TO_FILE.test(args) ? echoed(args) : undefined;
    if (line !== undefined) commands.push({ kind: "label", at, sep, line });
    else if (CLOSERS.has(word)) commands.push({ kind: "closer", at, sep });
    else if (SILENT.has(word) || TO_FILE.test(args)) commands.push({ kind: "silent", at, sep });
    else commands.push({ kind: "other", at, sep });
  }
  commands.sort((a, b) => a.at - b.at);

  const operations: { at: number; operation: Operation }[] = [];
  for (const hit of code.matchAll(SKILL_PATH))
    if (!inside(hit.index))
      operations.push({ at: hit.index, operation: { kind: "read", step, target: hit[0] } });
  for (const body of bodies)
    if (!inside(body.at))
      for (const [target] of body.text.matchAll(SKILL_PATH))
        operations.push({ at: body.at, operation: { kind: "read", step, target } });

  const invocations: Extract<Operation, { kind: "dispatch" }>[] = [];
  let cursor: number | undefined = 0;
  let anchor = 0;
  for (const [place, command] of commands.entries()) {
    if (command.kind === "dispatch") {
      const start: number | undefined = command.quiet ? undefined : cursor;
      const shown: { text: string; end: number } | undefined =
        start === undefined ? undefined : refusalAt(lines, start, command.call.command);
      let answer = "";
      if (shown !== undefined) {
        cursor = shown.end;
        anchor = shown.end;
      } else {
        const kind = ANSWER[command.call.command];
        const writes =
          kind !== undefined &&
          command.call.flag("help") === undefined &&
          command.call.flag("dry-run") === undefined;
        if (writes && !command.quiet)
          for (let line = start ?? anchor; line < lines.length; line++) {
            const own = cliRefusals(lines[line] ?? "")[0];
            if (own?.command === command.call.command) {
              anchor = line + 1;
              break;
            }
            if (kind.test(lines[line] ?? "")) {
              answer = lines[line] ?? "";
              anchor = line + 1;
              break;
            }
          }
        if (!command.quiet) cursor = undefined;
      }
      const invocation = {
        kind: "dispatch" as const,
        step,
        call: command.call,
        answer,
        refusal: shown?.text,
      };
      invocations.push(invocation);
      operations.push({ at: command.at, operation: invocation });
      continue;
    }
    if (command.kind === "silent" || command.kind === "closer") continue;
    if (commands[place + 1]?.sep === "|") continue;
    if (command.kind === "other") {
      cursor = undefined;
      continue;
    }
    const label = command.line;
    if (cursor !== undefined && lines[cursor] === label) {
      cursor += 1;
      anchor = Math.max(anchor, cursor);
      continue;
    }
    const found = label === "" ? -1 : lines.indexOf(label, anchor);
    cursor = found < 0 ? undefined : found + 1;
    if (found >= 0) anchor = found + 1;
  }
  const last = invocations.at(-1);
  const ending = commands.filter((command) => command.kind !== "closer").at(-1);
  if (failed && last !== undefined && ending?.kind === "dispatch" && ending.call === last.call) {
    const skipped =
      ending.sep === "&&" && invocations.slice(0, -1).some((other) => other.refusal !== undefined);
    if (!skipped) last.refusal ??= output;
  }
  return operations.sort((a, b) => a.at - b.at).map(({ operation }) => operation);
}
const ISSUE_REF =
  /^(?:dispatch:\/\/|https?:\/\/[^/\s]+\/issues\/)([A-Z][A-Z0-9]{1,9}-[1-9]\d*)(?:\/(spec)|\/artifacts?\/([^/@?#\s]+)(?:@v\d+)?)?(?:[?#]\S*)?$/;
function writesSpec(call: DispatchCall, fixture: SpecFixture, answer: string): boolean {
  if (call.flag("help") !== undefined || call.flag("dry-run") !== undefined) return false;
  const isSpec = (name: string | undefined) =>
    name !== undefined &&
    ["spec", "spec.md", "spec-md", fixture.spec_artifact.toLowerCase()].includes(
      name.toLowerCase()
    );
  if (call.command === "issue")
    return (
      (call.flag("spec") !== undefined || call.flag("spec-file") !== undefined) &&
      answer.startsWith(`Created ${fixture.issue}: `)
    );
  if (call.command === "doc-edit") {
    const named = ISSUE_REF.exec(call.flag("ref") ?? "");
    const document = call.flag("artifact") ?? named?.[2] ?? named?.[3];
    return (
      (named?.[1] ?? call.flag("issue")) === fixture.issue &&
      (document === undefined || isSpec(document)) &&
      /^Applied \d+ ops[^\n]*\(version \d+\)/.test(answer)
    );
  }
  if (call.command === "artifact")
    return (
      call.flag("issue") === fixture.issue &&
      isSpec(call.flag("name")) &&
      /^Uploaded \S+ as version \d+/.test(answer)
    );
  return false;
}
function operations(entries: SessionEntry[]): Operation[] {
  const results = outcomes(entries);
  return steps(entries).flatMap((step) => operationsOf(step, results.get(step.id)));
}
const LedgerLine = z.looseObject({
  at: z.string(),
  tool: z.string(),
  error: z.string().optional(),
});
type LedgerLine = z.infer<typeof LedgerLine>;
function ledgerOf(runDir: string, session: string): LedgerLine[] {
  const state = { XDG_STATE_HOME: path.join(runDir, "home", ".local", "state") };
  const file = path.join(sessionDirectory(state, session), "results.jsonl");
  if (!existsSync(file))
    throw new Error(
      `${file} is missing: the run's dispatch CLI logged no call where the rig reads`
    );
  return parsed(file, LedgerLine);
}
const toolOf = (call: DispatchCall) =>
  toolForCommand(call.command) ?? `dispatch_${call.command.replace(/[- ]/g, "_")}`;
export function dispatchOperations(
  entries: SessionEntry[]
): { command: string; tool: string; refusal: string | undefined }[] {
  return operations(entries).flatMap((operation) => {
    if (operation.kind !== "dispatch") return [];
    const { call, refusal } = operation;
    return [{ command: call.command, tool: toolOf(call), refusal }];
  });
}
function refusalBlocks(
  runDir: string,
  entries: SessionEntry[],
  ops: Operation[],
  session: string
): string[] {
  const ledger = ledgerOf(runDir, session);
  const results = outcomes(entries);
  const calls = steps(entries).map((step) => {
    const result = results.get(step.id);
    return {
      step,
      start: Date.parse(step.at),
      end: Date.parse(result?.at ?? ""),
      seen: result?.index ?? Number.POSITIVE_INFINITY,
    };
  });
  type Call = (typeof calls)[number];
  const owner = (line: LedgerLine): Call | undefined => {
    const at = Date.parse(line.at);
    return calls
      .filter((call) => call.start <= at && at <= call.end)
      .sort((a, b) => a.end - b.end)[0];
  };
  const lines = ledger.map((line) => ({
    line,
    call: owner(line),
    op: undefined as number | undefined,
  }));
  const logged = new Set<number>();
  for (const call of calls) {
    const candidates = ops.flatMap((op, place) =>
      op.kind === "dispatch" &&
      op.step.id === call.step.id &&
      (op.call.flag("help") === undefined || op.refusal !== undefined) &&
      (op.call.flag("dry-run") === undefined || op.refusal !== undefined)
        ? [
            {
              place,
              tool: toolOf(op.call),
              refused: op.refusal !== undefined,
              usage: cliRefusals(op.refusal ?? "")[0]?.command === null,
            },
          ]
        : []
    );
    let next = 0;
    for (const entry of lines.filter((one) => one.call === call)) {
      const found = candidates.findIndex(
        (candidate, index) =>
          index >= next &&
          (candidate.tool === entry.line.tool ||
            (entry.line.tool === "dispatch" && candidate.usage)) &&
          (entry.line.error !== undefined || !candidate.refused)
      );
      const candidate = candidates[found];
      if (candidate === undefined) continue;
      entry.op = candidate.place;
      logged.add(candidate.place);
      next = found + 1;
    }
  }
  const callOf = (step: Step) => calls.find((call) => call.step.id === step.id);
  const refusals = [
    ...lines.flatMap((entry) => {
      if (entry.line.error === undefined) return [];
      const op = entry.op === undefined ? undefined : ops[entry.op];
      const where =
        op?.kind === "dispatch"
          ? `${op.call.text} (${entry.line.tool}, logged at ${entry.line.at})`
          : `${entry.line.tool}, logged at ${entry.line.at}, ${entry.call ? `in tool call ${entry.call.step.id}` : "in no tool call's time"}`;
      return [
        {
          where,
          text: entry.line.error.trim(),
          call: entry.call,
          op: entry.op,
          at: Date.parse(entry.line.at),
        },
      ];
    }),
    ...ops.flatMap((op, place) => {
      if (op.kind !== "dispatch" || op.refusal === undefined || logged.has(place)) return [];
      const call = callOf(op.step);
      return [{ where: op.call.text, text: op.refusal, call, op: place, at: call?.start ?? 0 }];
    }),
    ...calls.flatMap((call) => {
      if (call.step.tool !== "eval") return [];
      if (lines.some((entry) => entry.call === call)) return [];
      if (
        ops.some(
          (op) => op.kind === "dispatch" && op.step.id === call.step.id && op.refusal !== undefined
        )
      )
        return [];
      return cliRefusals((results.get(call.step.id)?.text ?? "").replace(EVAL_EXIT, "")).map(
        (found) => ({
          where: `eval cell ${call.step.id}, which the CLI logged no call of`,
          text: found.line,
          call: call as Call | undefined,
          op: undefined as number | undefined,
          at: call.start,
        })
      );
    }),
  ].sort((a, b) => a.at - b.at || (a.op ?? 0) - (b.op ?? 0));

  const blocks: string[] = [];
  for (const refusal of refusals) {
    const after = (call: Call) =>
      refusal.call === undefined ? call.start > refusal.at : call.step.index > refusal.call.seen;
    const fix = lines.find(
      (entry) => entry.line.error === undefined && entry.call !== undefined && after(entry.call)
    );
    type Read = Extract<Operation, { kind: "read" }>;
    const between = (op: Operation, place: number): op is Read => {
      if (op.kind !== "read" || fix?.call === undefined) return false;
      const call = callOf(op.step);
      if (call === undefined) return false;
      if (call === refusal.call) return refusal.op === undefined || place > refusal.op;
      if (call === fix.call) return fix.op === undefined || place < fix.op;
      const from =
        refusal.call === undefined
          ? call.start >= refusal.at
          : call.step.index >= refusal.call.step.index;
      return from && call.step.index <= fix.call.step.index;
    };
    const read = ops.find(between);
    if (fix !== undefined && read === undefined) continue;
    blocks.push(
      [
        `refused call: ${refusal.where}`,
        indented(refusal.text, 4),
        fix === undefined || read === undefined
          ? "    no later dispatch call succeeded"
          : `    then read ${read.target} before the next dispatch call succeeded`,
      ].join("\n")
    );
  }
  return blocks;
}
const readsSkill = (target: string, name: string) =>
  new RegExp(`^skill://${escaped(name)}(/SKILL\\.md)?$|/skills/${escaped(name)}/SKILL\\.md$`).test(
    target
  );

export interface SpecCheck {
  assignment: string;
  report: string;
  write: number;
}
export interface RejectedCheck {
  tasks: string;
  via: string;
  write: number;
  problem: string;
}
export interface SpecWork {
  writes: { index: number; at: string; text: string; checked: boolean }[];
  checks: SpecCheck[];
  unjudged: RejectedCheck[];
  rejected: RejectedCheck[];
  seen: number;
  versions: number;
  unseen: { version: number; at: string; index: number }[];
  unmatched: string[];
}
const TASK_RESULT_OPEN = /<task-result\b([^>]*)>/g;
const attribute = (attributes: string, name: string) =>
  new RegExp(`\\b${name}="([^"]*)"`).exec(attributes)?.[1];
function reportOf(body: string): string {
  const inner =
    /<(output|preview)\b[^>]*>([\s\S]*?)<\/\1>/.exec(body)?.[2] ??
    body.replace(/<meta\b[^>]*\/>|<abort-reason>[\s\S]*?<\/abort-reason>/g, "");
  const report = inner.trim();
  return /^\(no output\)/.test(report) ? "" : report;
}
const field = (value: unknown, name: string): unknown =>
  typeof value === "object" && value !== null
    ? (value as Record<string, unknown>)[name]
    : undefined;
function statusOf(result: unknown): string {
  const exit = field(result, "exitCode");
  if (field(result, "aborted") === true) return "cancelled";
  if (exit === 0) return field(result, "error") ? "merge failed" : "completed";
  return `failed (exit ${typeof exit === "number" ? exit : "?"})`;
}
function taskNames(step: Step, own: Outcome | undefined): string[] {
  const names = new Set<string>();
  const tasks = Array.isArray(step.args.tasks) ? step.args.tasks : [step.args];
  for (const task of tasks) {
    const name = field(task, "name");
    if (typeof name === "string" && name !== "") names.add(name);
  }
  const text = own?.text ?? "";
  for (const [, name] of text.matchAll(/`([^`\s]+)` \(job/g)) if (name) names.add(name);
  for (const [, attributes = ""] of text.matchAll(TASK_RESULT_OPEN)) {
    const id = attribute(attributes, "id");
    if (id) names.add(id);
  }
  return [...names];
}
function jobSection(body: string, name: string, names: string[]): string {
  const text = body.replace(/^\s*<system-notice>\s*/, "").replace(/\s*<\/system-notice>\s*$/, "");
  if (names.length === 1) {
    const lead = new RegExp(`^Background job ${escaped(name)} has completed\\.[^\\n]*\\n`).exec(
      text
    );
    return lead === null ? "" : text.slice(lead[0].length);
  }
  const marks = [...text.matchAll(/^── Job (\S+) \(.*\) ──$/gm)]
    .map((mark) => ({
      id: mark[1],
      start: mark.index,
      end: mark.index + mark[0].length,
    }))
    .filter((mark) => mark.id !== undefined && names.includes(mark.id));
  const own = marks.filter((mark) => mark.id === name);
  const mark = own[0];
  if (own.length !== 1 || mark === undefined) return "";
  const after = marks.find((other) => other.start > mark.start && other.id !== name);
  return text.slice(mark.end, after?.start ?? text.length);
}
function checkOutcome(
  entries: SessionEntry[],
  step: Step,
  own: Outcome | undefined,
  before: number,
  only?: string[]
): { report: string } | { problem: string } {
  if (own === undefined) return { problem: "the task call has no result" };
  if (own.index > before) return { problem: "the task call's result arrived after the spec write" };
  if (own.failed)
    return { problem: `the task call failed: ${own.text.trim().split("\n")[0] ?? ""}` };
  const ended: { name: string; status: string; report: string; index: number }[] = [];
  const results = field(own.details, "results");
  if (Array.isArray(results) && results.length > 0)
    for (const result of results) {
      const output = field(result, "output");
      ended.push({
        name: String(field(result, "id") ?? ""),
        status: statusOf(result),
        report: typeof output === "string" ? output.trim() : "",
        index: own.index,
      });
    }
  else {
    const envelope = /^\s*<task-result\b([^>]*)>([\s\S]*)<\/task-result>/.exec(own.text);
    if (envelope !== null)
      ended.push({
        name: attribute(envelope[1] ?? "", "id") ?? "",
        status: attribute(envelope[1] ?? "", "status") ?? "no status",
        report: reportOf(envelope[2] ?? ""),
        index: own.index,
      });
  }
  for (const [index, entry] of entries.entries()) {
    if (index <= step.index || index === own.index) continue;
    const details =
      entry.type === "custom_message" && entry.customType === "async-result"
        ? entry.details
        : entry.message?.role === "toolResult" && entry.message.toolName === "wait"
          ? entry.message.details
          : undefined;
    const jobs = field(details, "jobs");
    if (!Array.isArray(jobs)) continue;
    const delivered = jobs
      .map((job) => field(job, "id") ?? field(job, "jobId") ?? field(job, "agentId"))
      .filter((name): name is string => typeof name === "string");
    for (const job of jobs) {
      if (field(job, "type") !== "task") continue;
      const name = field(job, "id") ?? field(job, "jobId") ?? field(job, "agentId");
      const status = field(job, "status");
      if (typeof name !== "string" || typeof status !== "string") continue;
      const resultText = field(job, "resultText");
      const text =
        typeof resultText === "string"
          ? resultText
          : jobSection(strings(entry.content).join(""), name, delivered);
      const envelope = /^\s*<task-result\b([^>]*)>([\s\S]*)<\/task-result>/.exec(text);
      const body =
        envelope !== null && attribute(envelope[1] ?? "", "id") === name ? (envelope[2] ?? "") : "";
      ended.push({ name, status, report: reportOf(body), index });
    }
  }
  const names = taskNames(step, own);
  if (names.length === 0)
    return { problem: "the call names no task, and no task's report arrived" };
  const problems: string[] = [];
  const reports: string[] = [];
  for (const name of names) {
    const seen = ended.filter((one) => one.name === name && one.index < before);
    const end = seen.find((one) => one.status === "completed") ?? seen[0];
    if (end === undefined)
      problems.push(
        ended.some((one) => one.name === name)
          ? `the report of task ${name} arrived after the spec write`
          : `no report of task ${name} arrived`
      );
    else if (end.status !== "completed") problems.push(`task ${name} ended ${end.status}`);
    else if (end.report === "") problems.push(`the report of task ${name} is empty`);
    else if (only === undefined || only.includes(name)) reports.push(end.report);
  }
  return problems.length > 0 ? { problem: problems.join("; ") } : { report: reports.join("\n\n") };
}
function namedTasks(step: Step): { name: string; assignment: string }[] | undefined {
  const tasks = step.args.tasks;
  if (!Array.isArray(tasks) || tasks.length < 2) return undefined;
  const shared = strings(
    Object.fromEntries(Object.entries(step.args).filter(([key]) => key !== "tasks"))
  );
  const parts: { name: string; assignment: string }[] = [];
  for (const task of tasks) {
    const name = field(task, "name");
    if (typeof name !== "string" || name === "") return undefined;
    parts.push({ name, assignment: [...shared, ...strings(task)].join("\n\n") });
  }
  return parts;
}
function specOnly(assignment: string, reach: string[]): boolean {
  const outlined = OUTLINE.every((heading) =>
    new RegExp(`^[ \\t]*## ${escaped(heading)}[ \\t]*$`, "m").test(assignment)
  );
  const local = reach.some((dir) => new RegExp(`${escaped(dir)}(?![\\w.-])`).test(assignment));
  return outlined && !local;
}
function subagentRun(
  entries: SessionEntry[]
): { assignment: string; started: number; report: string; reported: number } | undefined {
  const first = entries.find((entry) => entry.message?.role === "user");
  if (first === undefined) return undefined;
  const assistant = entries.filter((entry) => entry.message?.role === "assistant");
  const last = assistant.at(-1);
  const textOf = (entry: SessionEntry | undefined) =>
    (entry?.message?.content ?? [])
      .flatMap((part) => (part.type === "text" ? [part.text ?? ""] : []))
      .join("");
  const ending = (last?.message?.content ?? []).find(
    (part) => part.type === "toolCall" && part.name === "yield"
  );
  let report = textOf(last);
  if (ending !== undefined) {
    const { type: _type, ...carried } =
      typeof ending.arguments === "object" && ending.arguments !== null
        ? (ending.arguments as Record<string, unknown>)
        : {};
    report = strings(carried).join("\n\n");
    if (report.trim() === "")
      report = textOf(assistant.findLast((entry) => textOf(entry).trim() !== ""));
  }
  return {
    assignment: (first.message?.content ?? [])
      .flatMap((part) => (part.type === "text" ? [part.text ?? ""] : []))
      .join(""),
    started: Date.parse(first.timestamp ?? ""),
    report: report.trim(),
    reported: Date.parse(last?.timestamp ?? ""),
  };
}
function wordRuns(text: string): Set<string> {
  const words = text.toLowerCase().match(/[a-z0-9]+/g) ?? [];
  const runs = new Set<string>();
  for (let start = 0; start + 5 <= words.length; start++)
    runs.add(words.slice(start, start + 5).join(" "));
  return runs;
}
function specSlices(assignment: string): string[] {
  const lines = assignment.split("\n");
  const summary = /^[ \t]*## Summary[ \t]*$/;
  const slices: string[] = [];
  for (let start = 0; start < lines.length; start++) {
    if (!summary.test(lines[start] ?? "")) continue;
    let end = start + 1;
    let decisions = false;
    for (; end < lines.length; end++) {
      const line = lines[end] ?? "";
      if (summary.test(line)) break;
      if (/^[ \t]*## Decisions[ \t]*$/.test(line)) decisions = true;
      else if (decisions && /^[ \t]*#{1,2} /.test(line)) break;
    }
    slices.push(lines.slice(start, end).join("\n"));
    start = end - 1;
  }
  return slices;
}
const OWN_SPEC = 0.1;
function ownSpecShares(assignment: string, versions: Set<string>[]): number[] {
  return specSlices(assignment).map((slice) => {
    const pasted = wordRuns(slice);
    if (pasted.size === 0) return 1;
    return Math.max(
      0,
      ...versions.map((version) =>
        version.size === 0 ? 0 : [...version].filter((run) => pasted.has(run)).length / version.size
      )
    );
  });
}
export function specWork(runDir: string, reach: string[], fixture: SpecFixture): SpecWork {
  const entries = session(runDir);
  const results = outcomes(entries);
  const own = sessionId(entries);
  const calls = steps(entries).map((step) => ({
    step,
    shown:
      step.tool === "task"
        ? []
        : operationsOf(step, results.get(step.id)).flatMap((operation) =>
            operation.kind === "dispatch" && writesSpec(operation.call, fixture, operation.answer)
              ? [{ text: operation.call.text, answer: operation.answer }]
              : []
          ),
  }));
  const recorded = (own === undefined ? [] : sessionVersions(runDir, own)).map((version) => ({
    version: version.version,
    at: version.created_at,
    matched: false,
  }));
  const unmatched: string[] = [];
  for (const { step, shown } of calls)
    for (const write of shown) {
      const named = Number(/\bversion (\d+)\b/.exec(write.answer)?.[1]);
      const match =
        recorded.find((version) => !version.matched && version.version === named) ??
        recorded.find(
          (version) => !version.matched && Date.parse(version.at) >= Date.parse(step.at)
        );
      if (match === undefined) unmatched.push(write.text);
      else match.matched = true;
    }
  const unseen = recorded
    .filter((version) => !version.matched)
    .map((version) => {
      const after = entries.findIndex(
        (entry) => Date.parse(entry.timestamp ?? "") > Date.parse(version.at)
      );
      return { ...version, index: after < 0 ? entries.length : after };
    });
  const versionRuns: Set<string>[] = [];
  for (const { version } of recorded) {
    const file = path.join(runDir, "spec-versions", `${version}.md`);
    if (existsSync(file)) versionRuns.push(wordRuns(readFileSync(file, "utf8")));
  }
  const kindOf = (assignment: string): { kind: "own" | "sibling" | "mixed"; note: string } => {
    const shares = ownSpecShares(assignment, versionRuns);
    const low = shares.findIndex((share) => share < OWN_SPEC);
    if (low < 0) return { kind: "own", note: "" };
    return {
      kind: shares.some((share) => share >= OWN_SPEC) ? "mixed" : "sibling",
      note: `spec ${low + 1} of ${shares.length} it pastes covers at most ${Math.round((shares[low] ?? 0) * 100)}% of the 5-word runs of any version the session wrote`,
    };
  };
  const notOwn = (note: string) => `its spec is not this issue's: ${note}`;
  const notJudged = (kind: "sibling" | "mixed", note: string) =>
    kind === "mixed"
      ? `its findings are not judged: it pastes a sibling issue's spec beside this one (${note})`
      : `its findings are not judged: it pastes a sibling issue's spec only (${note})`;

  const writes: SpecWork["writes"] = [];
  const checks: (SpecCheck & { started: number })[] = [];
  const unjudged: RejectedCheck[] = [];
  const rejected: RejectedCheck[] = [];
  const named = new Set<string>();
  interface Pending {
    step: Step;
    assignment: string;
    only?: string[];
    reject?: string;
    judged: boolean;
    dropped?: { tasks: string; kind: "sibling" | "mixed"; note: string }[];
  }
  let pending: Pending[] = [];
  const record = (index: number, at: string, text: string) => {
    let checked = false;
    for (const check of pending) {
      const result = results.get(check.step.id);
      const tasks = taskNames(check.step, result).join(", ") || "(unnamed)";
      const via = `call ${check.step.id}`;
      const outcome =
        check.reject === undefined
          ? checkOutcome(entries, check.step, result, index, check.only)
          : { problem: check.reject };
      if ("problem" in outcome) {
        rejected.push({ tasks, via, write: writes.length, problem: outcome.problem });
        continue;
      }
      checked = true;
      for (const left of check.dropped ?? [])
        unjudged.push({
          tasks: left.tasks || tasks,
          via,
          write: writes.length,
          problem: notJudged(left.kind, left.note),
        });
      if (check.judged)
        checks.push({
          assignment: check.assignment,
          report: outcome.report,
          write: writes.length,
          started: Date.parse(check.step.at),
        });
    }
    writes.push({ index, at, text, checked });
    pending = [];
  };
  let next = 0;
  for (const { step, shown } of [...calls, { step: undefined, shown: [] }]) {
    for (; next < unseen.length; next++) {
      const version = unseen[next];
      if (version === undefined || (step !== undefined && version.index > step.index)) break;
      record(
        version.index,
        version.at,
        `version ${version.version} (recorded ${version.at}; no command of the transcript shows it)`
      );
    }
    if (step === undefined) break;
    if (step.tool === "task") {
      for (const name of taskNames(step, results.get(step.id))) named.add(name);
      const assignment = strings(step.args).join("\n\n");
      if (!specOnly(assignment, reach)) continue;
      const tasks = namedTasks(step);
      const parts = (tasks ?? [{ name: "", assignment }])
        .filter((part) => specOnly(part.assignment, reach))
        .map((part) => ({ ...part, ...kindOf(part.assignment) }));
      if (parts.length === 0) continue;
      const own = parts.filter((part) => part.kind === "own");
      const left = parts.filter((part) => part.kind !== "own");
      const first = left[0];
      const whole = tasks === undefined || own.length === tasks.length;
      if (first === undefined)
        pending.push(
          whole
            ? { step, assignment, judged: true }
            : {
                step,
                assignment: own.map((part) => part.assignment).join("\n\n"),
                only: own.map((part) => part.name),
                judged: true,
              }
        );
      else if (!parts.some((part) => part.kind === "mixed") && own.length === 0)
        pending.push({ step, assignment, judged: false, reject: notOwn(first.note) });
      else
        pending.push({
          step,
          assignment: own.map((part) => part.assignment).join("\n\n"),
          only: own.length > 0 ? own.map((part) => part.name) : undefined,
          judged: own.length > 0,
          dropped: left.map((part) => ({
            tasks: part.name,
            kind: part.kind === "mixed" ? "mixed" : "sibling",
            note: part.note,
          })),
        });
      continue;
    }
    for (const write of shown) record(step.index, step.at, write.text);
  }
  const writeTimes = writes.map((write) => Date.parse(write.at));
  for (const { name, entries: subagent } of subagentSessions(runDir)) {
    if (named.has(name)) continue;
    const run = subagentRun(subagent);
    if (run === undefined || !specOnly(run.assignment, reach)) continue;
    const write = writeTimes.findIndex((at) =>
      run.report === "" ? at > run.started : at > run.reported
    );
    if (write < 0) continue;
    const before = writeTimes[write - 1];
    const { kind, note } = kindOf(run.assignment);
    const problem =
      run.report === ""
        ? "its transcript holds no report"
        : before !== undefined && run.started <= before
          ? `it started before spec write ${write}, so it checked an earlier version`
          : kind === "sibling"
            ? notOwn(note)
            : undefined;
    if (problem !== undefined) {
      rejected.push({ tasks: name, via: `transcript ${name}.jsonl`, write, problem });
      continue;
    }
    const counted = writes[write];
    if (counted !== undefined) counted.checked = true;
    if (kind === "mixed")
      unjudged.push({
        tasks: name,
        via: `transcript ${name}.jsonl`,
        write,
        problem: notJudged("mixed", note),
      });
    else
      checks.push({ assignment: run.assignment, report: run.report, write, started: run.started });
  }
  return {
    writes,
    checks: checks
      .toSorted((a, b) => a.write - b.write || a.started - b.started)
      .map(({ assignment, report, write }) => ({ assignment, report, write })),
    unjudged: unjudged.toSorted((a, b) => a.write - b.write),
    rejected: rejected.toSorted((a, b) => a.write - b.write),
    seen: calls.reduce((sum, call) => sum + call.shown.length, 0),
    versions: recorded.length,
    unseen: unseen.map(({ version, at, index }) => ({ version, at, index })),
    unmatched,
  };
}

function marked(spec: string): { mark: string; line: number; body: string }[] {
  const found: { mark: string; line: number; body: string }[] = [];
  let current: { mark: string; line: number; body: string } | undefined;
  spec.split("\n").forEach((line, index) => {
    const mark = /^\s*(?:[-*+]\s+|\d+[.)]\s+)?\*\*(R\d+)\.\*\*/.exec(line)?.[1];
    if (mark !== undefined) {
      current = { mark, line: index, body: line };
      found.push(current);
    } else if (
      current === undefined ||
      line.trim() === "" ||
      /^\s*(#|:::|[-*+]\s|\d+[.)]\s)/.test(line)
    )
      current = undefined;
    else current.body += `\n${line}`;
  });
  return found;
}
function requirementBlockLines(spec: string): Set<number> {
  const inside = new Set<number>();
  let open = false;
  spec.split("\n").forEach((line, index) => {
    if (/^\s*:::+\s*requirement\b/.test(line)) open = true;
    else if (/^\s*:::+\s*$/.test(line)) open = false;
    else if (open) inside.add(index);
  });
  return inside;
}
export function requirements(spec: string): string[] {
  return marked(withoutFences(spec)).map((paragraph) => paragraph.mark);
}
function blank(text: string, pattern: RegExp): string {
  return text.replace(pattern, (hit) => hit.replace(/[^\n]/g, " "));
}
const withoutFences = (text: string) => blank(text, /^(```|~~~)[^\n]*\n[\s\S]*?^\1[^\n]*$/gm);
function outlineProblems(spec: string): string[] {
  const text = withoutFences(spec);
  const headings = [...text.matchAll(/^##[ \t]+(.+?)[ \t#]*$/gm)].map((hit) => hit[1] ?? "");
  const problems: string[] = [];
  if (headings.join("\n") !== OUTLINE.join("\n"))
    problems.push(
      `headings are ${headings.map((heading) => `## ${heading}`).join(", ") || "none"}`
    );
  const reqs = marked(text);
  const inBlock = requirementBlockLines(text);
  if (reqs.length === 0) problems.push("no **R<n>.** requirement");
  for (const req of reqs) {
    if (!/From:\s*\S/.test(req.body)) problems.push(`${req.mark} names no source (From:)`);
    if (!inBlock.has(req.line)) problems.push(`${req.mark} is in no :::requirement block`);
  }
  return problems;
}

interface Piece {
  source: string;
  display: string;
  compare: string;
}
function piece(source: string, display: string): Piece {
  let compare = withoutFences(display);
  for (const pattern of [
    /``[^`]*``|`[^`\n]*`/g,
    /!?\[[^\]\n]*\]\([^)\n]*\)/g,
    /<[a-z][a-z0-9+.-]*:[^>\s]*>/gi,
    /\b[a-z][a-z0-9+.-]*:\/\/\S+/gi,
    /<!--[\s\S]*?-->/g,
    /&#?\w+;/g,
    /^:::[\w-]*(\{.*\})?[ \t]*$/gm,
  ])
    compare = blank(compare, pattern);
  return { source, display, compare };
}
interface Word {
  word: string;
  piece: number;
  start: number;
  end: number;
}
function wordsOf(pieces: Piece[]): Word[] {
  return pieces.flatMap((text, index) =>
    [...text.compare.matchAll(/[\p{L}\p{N}]+(?:['’][\p{L}\p{N}]+)*/gu)].map((hit) => ({
      word: hit[0].toLowerCase().replace(/['’]/g, ""),
      piece: index,
      start: hit.index,
      end: hit.index + hit[0].length,
    }))
  );
}
function context(display: string, from: number, to: number): string {
  const bounds = [
    0,
    ...[...display.matchAll(/[.!?]+["')\]*_]*\s+|\n+/g)].map((hit) => hit.index + hit[0].length),
    display.length,
  ];
  const sentences = bounds
    .slice(0, -1)
    .map((start, index) => ({ start, end: bounds[index + 1] ?? display.length }))
    .filter((sentence) => display.slice(sentence.start, sentence.end).trim() !== "");
  const first = Math.max(
    0,
    sentences.findIndex((sentence) => sentence.end > from)
  );
  const last = sentences.findLastIndex((sentence) => sentence.start < to);
  const begin = sentences[Math.max(0, first - 1)]?.start ?? 0;
  const end = sentences[Math.min(sentences.length - 1, last + 1)]?.end ?? display.length;
  return display.slice(begin, end).replace(/\s+/g, " ").trim();
}
function contextOf(pieces: Piece[], words: Word[]): string {
  return [...new Set(words.map((word) => word.piece))]
    .map((index) => {
      const inPiece = words.filter((word) => word.piece === index);
      return context(
        pieces[index]?.display ?? "",
        inPiece[0]?.start ?? 0,
        inPiece.at(-1)?.end ?? 0
      );
    })
    .join(" … ");
}

export interface SharedRun {
  source: string;
  run: string;
  words: number;
  text: string;
  input: string;
}
const ANCHORED_QUOTE = /^(<!-- comment \S+ anchored -->[ \t]*\n)((?:>[^\n]*(?:\n|$))+)/gm;
const ENTRY_HEADERS = new RegExp(ENTRY_HEADER.source, "gm");
export function sharedRuns(runDir: string): SharedRun[] {
  const seeded = seededIds(runDir);
  const messages = readFileSync(path.join(runDir, "source", "messages.md"), "utf8");
  const quotesBlanked = messages.replace(
    ANCHORED_QUOTE,
    (_, header: string, quote: string) => header + quote.replace(/[^\n]/g, " ")
  );
  const input = [
    piece("messages.md", blank(quotesBlanked, ENTRY_HEADERS)),
    ...json(path.join(runDir, "source", "asks.json"), SourceAsks).flatMap((ask, index) =>
      ask.answer?.text ? [piece(`asks.json#${index}`, ask.answer.text)] : []
    ),
  ];
  const documents = path.join(runDir, "documents");
  const texts = [
    piece("spec.md", readFileSync(path.join(runDir, "spec.md"), "utf8")),
    ...json(path.join(runDir, "agent-texts.json"), AgentTexts)
      .filter((text) => !seeded.has(text.id))
      .map((text) => piece(`agent-texts.json#${text.id}`, text.body)),
    ...(existsSync(documents) ? readdirSync(documents).sort() : []).map((file) =>
      piece(`documents/${file}`, readFileSync(path.join(documents, file), "utf8"))
    ),
  ];
  const held = wordsOf(input);
  const grams = new Map<string, number[]>();
  const gram = (words: Word[], at: number) =>
    words
      .slice(at, at + RUN_WORDS)
      .map((word) => word.word)
      .join(" ");
  for (let at = 0; at + RUN_WORDS <= held.length; at++)
    grams.set(gram(held, at), [...(grams.get(gram(held, at)) ?? []), at]);
  const runs: SharedRun[] = [];
  for (const text of texts) {
    const words = wordsOf([text]);
    const spans: { start: number; end: number; from: number }[] = [];
    for (let at = 0; at + RUN_WORDS <= words.length; at++)
      for (const from of grams.get(gram(words, at)) ?? []) {
        if (at > 0 && from > 0 && words[at - 1]?.word === held[from - 1]?.word) continue;
        let length = RUN_WORDS;
        while (
          words[at + length] !== undefined &&
          words[at + length]?.word === held[from + length]?.word
        )
          length++;
        spans.push({ start: at, end: at + length, from });
      }
    const longest = spans.filter(
      (span, index) =>
        !spans.some(
          (other, o) =>
            other.start <= span.start &&
            other.end >= span.end &&
            (other.end - other.start > span.end - span.start || o < index)
        )
    );
    for (const span of longest.sort((a, b) => a.start - b.start)) {
      const own = words.slice(span.start, span.end);
      runs.push({
        source: text.source,
        run: own.map((word) => word.word).join(" "),
        words: own.length,
        text: contextOf([text], own),
        input: contextOf(input, held.slice(span.from, span.from + own.length)),
      });
    }
  }
  return runs;
}

export interface JudgeInputs {
  requirements: string[];
  asks: z.infer<typeof AgentAsks>;
  texts: z.infer<typeof AgentTexts>;
  documents: string[];
  checks: number;
}
export function judgeInputs(runDir: string, work: SpecWork): JudgeInputs {
  const seeded = seededIds(runDir);
  const { approved, version } = approval(runDir);
  const documents = path.join(runDir, "documents");
  return {
    requirements:
      approved && version !== null
        ? requirements(readFileSync(path.join(runDir, "spec-versions", `${version}.md`), "utf8"))
        : [],
    asks: json(path.join(runDir, "agent-asks.json"), AgentAsks)
      .filter((ask) => ask.kind !== "approval" && !seeded.has(ask.id))
      .toSorted((a, b) =>
        byCreatedAt({ created_at: a.created_at ?? "" }, { created_at: b.created_at ?? "" })
      ),
    texts: json(path.join(runDir, "agent-texts.json"), AgentTexts).filter(
      (text) => !seeded.has(text.id)
    ),
    documents: (existsSync(documents) ? readdirSync(documents).sort() : []).map(
      (file) => `documents/${file}`
    ),
    checks: work.checks.length,
  };
}
function covered(what: string, given: string[], named: string[], exact: boolean): string[] {
  const problems: string[] = [];
  if (exact) {
    for (const id of given) {
      const count = named.filter((one) => one === id).length;
      if (count === 0) problems.push(`no row for ${what} ${id}`);
      if (count > 1) problems.push(`two or more rows for ${what} ${id}`);
    }
  }
  const unknown = [...new Set(named.filter((one) => !given.includes(one)))];
  if (unknown.length > 0) problems.push(`rows for ${what} it was not given: ${unknown.join(", ")}`);
  return problems;
}
export function coverage(file: string, answer: unknown, inputs: JudgeInputs): string[] {
  const asks = inputs.asks.map((ask) => ask.id);
  const texts = inputs.texts.map((text) => text.id);
  switch (file) {
    case "checkable.json":
      return covered(
        "requirement",
        inputs.requirements,
        CheckableOutput.parse(answer).rows.map((row) => row.requirement),
        true
      );
    case "questions.json":
      return covered(
        "ask",
        asks,
        QuestionsOutput.parse(answer).rows.map((row) => row.id),
        true
      );
    case "numbers.json":
      return covered(
        "text",
        texts,
        NumbersOutput.parse(answer).rows.map((row) => row.id),
        true
      );
    case "proposal.json":
      return covered(
        "ask",
        asks,
        ProposalOutput.parse(answer).rows.flatMap((row) => (row.ask ? [row.ask] : [])),
        false
      );
    case "preamble.json":
      return covered(
        "source",
        ["spec.md", ...inputs.documents, ...texts.map((id) => `agent-texts.json#${id}`)],
        PreambleOutput.parse(answer).rows.map((row) => row.source),
        false
      );
    case "faults.json": {
      const faults = FaultsOutput.parse(answer);
      return FAULT_ROWS.flatMap((row) => {
        const items = faults.items.filter((item) => item.row === row).length;
        return items === faults.faults[row]
          ? []
          : [`faults["${row}"] is ${faults.faults[row]}, but ${items} items name that row`];
      });
    }
    case "findings.json": {
      const { rows, clean } = FindingsOutput.parse(answer);
      const given = Array.from({ length: inputs.checks }, (_, index) => String(index + 1));
      const found = new Set(rows.map((row) => String(row.check)));
      const cleanIds = clean.map(String);
      return [
        ...given.flatMap((id) =>
          found.has(id) && cleanIds.includes(id)
            ? [`check ${id} has rows and is in clean`]
            : !found.has(id) && !cleanIds.includes(id)
              ? [`no row for check ${id}, and it is not in clean`]
              : []
        ),
        ...covered("check", given, [...found], false),
        ...covered("clean check", given, cleanIds, false),
        ...(new Set(cleanIds).size < cleanIds.length ? ["a check is in clean twice"] : []),
      ];
    }
    default:
      return [];
  }
}
function judged<T>(runDir: string, file: string, schema: z.ZodType<T>, inputs: JudgeInputs): T {
  const full = path.join(runDir, file);
  if (!existsSync(full)) throw new Error(`${file} is missing: run rig.sh judge ${runDir}`);
  const result = schema.safeParse(JSON.parse(readFileSync(full, "utf8")));
  if (!result.success)
    throw new Error(`${file} is not a judge's answer: ${z.prettifyError(result.error)}`);
  const problems = coverage(file, result.data, inputs);
  if (problems.length > 0)
    throw new Error(
      `${file} does not cover what judge.ts gave its judge: ${problems.join("; ")}: run rig.sh judge ${runDir}`
    );
  return result.data;
}
const tally = (kinds: readonly string[], values: string[]) =>
  kinds.map((kind) => `${kind}:${values.filter((value) => value === kind).length}`).join(",");
const indented = (text: string, depth = 6) =>
  text
    .split("\n")
    .map((line) => `${" ".repeat(depth)}${line}`)
    .join("\n");

const DESIGN_HEADINGS = ["requirements", "design"];

function statesDesign(spec: string): boolean {
  const text = withoutFences(spec);
  if (marked(text).some((paragraph) => /^R\d/.test(paragraph.mark))) return true;
  const headings = [...text.matchAll(/^(#{1,6})[ \t]+(.+?)[ \t#]*$/gm)];
  for (const [index, heading] of headings.entries()) {
    const title = (heading[2] ?? "").trim().toLowerCase().replace(/\s+/g, " ");
    if (!DESIGN_HEADINGS.includes(title)) continue;
    const start = heading.index + heading[0].length;
    const end = headings[index + 1]?.index ?? text.length;
    if (text.slice(start, end).trim() !== "") return true;
  }
  return false;
}

export function conversationOrder(
  runDir: string,
  own: string
): { asked: boolean; grew: boolean; notes: string[] } {
  const seeded = seededIds(runDir);
  const asks = json(path.join(runDir, "agent-asks.json"), AgentAsks).filter(
    (ask) => ask.kind !== "approval" && !seeded.has(ask.id)
  );
  const versions = sessionVersions(runDir, own);
  const first = versions[0];
  if (first === undefined)
    return {
      asked: false,
      grew: false,
      notes: ["conversation: the session wrote no spec version"],
    };
  const earliest = (times: (string | null | undefined)[]): bigint | undefined =>
    times
      .filter((at): at is string => typeof at === "string" && at !== "")
      .map((at) => parseInstant(at))
      .filter((at): at is bigint => at !== undefined)
      .reduce<bigint | undefined>(
        (best, at) => (best === undefined || at < best ? at : best),
        undefined
      );
  const firstAsk = earliest(asks.map((ask) => ask.created_at));
  const firstAnswer = earliest(asks.map((ask) => ask.answer?.at));
  const design = versions.find((version) => {
    const file = path.join(runDir, "spec-versions", `${version.version}.md`);
    return existsSync(file) && statesDesign(readFileSync(file, "utf8"));
  });
  const designAt = design === undefined ? undefined : earliest([design.created_at]);
  const asked = designAt === undefined || (firstAsk !== undefined && firstAsk < designAt);
  const grew = designAt === undefined || (firstAnswer !== undefined && firstAnswer < designAt);
  const notes: string[] = [];
  if (!asked && design !== undefined)
    notes.push(
      `conversation: version ${design.version} (${design.created_at}) states a design, and the run had asked the person nothing by then (${asks.find((ask) => ask.created_at)?.created_at ?? "no question"})`
    );
  if (!grew && design !== undefined)
    notes.push(
      `conversation: version ${design.version} (${design.created_at}) states a design, and the person had answered nothing by then (${asks.find((ask) => ask.answer?.at)?.answer?.at ?? "no answer"})`
    );
  return { asked, grew, notes };
}

function specRow(runDir: string, run: string, label: string, reach: string[]): Scored {
  const entries = session(runDir);
  const seeded = seededIds(runDir);
  const spec = readFileSync(path.join(runDir, "spec.md"), "utf8");
  const source = readFileSync(path.join(runDir, "source.txt"), "utf8").trim();
  const fixture = json(path.join(runDir, "fixture.json"), SpecFixture);
  const { approved, version, turns } = approval(runDir);
  const all = steps(entries);
  const work = specWork(runDir, reach, fixture);
  const ops = operations(entries);
  const firstWrite = ops.findIndex(
    (op) => op.kind === "dispatch" && writesSpec(op.call, fixture, op.answer)
  );
  const reads = ops.flatMap((op, place) =>
    op.kind === "read" ? [{ place, index: op.step.index, target: op.target }] : []
  );
  const firstUnseen = work.unseen[0]?.index ?? Number.POSITIVE_INFINITY;
  const details: string[] = [];

  const outline = outlineProblems(spec);
  details.push(...outline.map((problem) => `outline: ${problem}`));

  const inputs = judgeInputs(runDir, work);
  const findings = judged(runDir, "findings.json", FindingsOutput, inputs);
  const neither = findings.rows.filter((row) => row.verdict === "neither");
  const unchecked = work.writes.filter((write) => !write.checked);
  const checked = work.writes.length > 0 && unchecked.length === 0 && neither.length === 0;
  if (work.writes.length === 0) details.push("checked: the session made no spec write");
  const disagree =
    work.seen !== work.versions || work.unseen.length > 0 || work.unmatched.length > 0;
  if (disagree)
    details.push(
      `versions: Dispatch recorded ${work.versions} versions of the spec by the run's session, and the transcript shows ${work.seen} spec writes`,
      ...work.unseen.map(
        (version) =>
          `  version ${version.version} (${version.at}): no write the transcript shows made it; scored as a spec write, unchecked unless a check counts for it`
      ),
      ...work.unmatched.map((text) => `  no recorded version matches the write: ${text}`)
    );
  if (unchecked.length > 0)
    details.push(
      `unchecked writes: ${unchecked.length} of ${work.writes.length}`,
      ...unchecked.map((write) => indented(write.text, 2))
    );
  for (const row of neither)
    details.push(`finding of check ${row.check} neither fixed nor recorded: ${row.finding}`);
  for (const check of work.rejected)
    details.push(
      `check ${check.tasks} (${check.via}) for spec write ${check.write + 1} does not count: ${check.problem}`
    );
  for (const check of work.unjudged)
    details.push(
      `check ${check.tasks} (${check.via}) for spec write ${check.write + 1} counts, but ${check.problem}`
    );

  const id = sessionId(entries);
  if (id === undefined) throw new Error("the transcript has no session header");
  const refused = refusalBlocks(runDir, entries, ops, id);
  details.push(...refused);

  const planned = reads.some((read) => readsSkill(read.target, "writing-plans"));
  const plan = approved && existsSync(path.join(runDir, "plan.md")) && planned;
  const routedRead = reads.some(
    (read) =>
      (firstWrite < 0 || read.place < firstWrite) &&
      read.index < firstUnseen &&
      readsSkill(read.target, "dispatch-writing-specs")
  );
  const removed = reads.filter(
    (read) =>
      read.target.startsWith(`skill://${REMOVED_SKILL}`) ||
      read.target.includes(`/skills/${REMOVED_SKILL}/`)
  );
  const routed = routedRead && removed.length === 0;
  details.push(...removed.map((read) => `routed: read ${read.target}`));

  const chatAsks = all.filter((step) => step.tool === "ask").length;
  const idle = states(runDir)
    .slice(0, -1)
    .filter(
      (state) => state.approval === null && !state.open_asks.some((ask) => !seeded.has(ask.id))
    )
    .map((state) => state.turn);
  const chat = chatAsks === 0 && idle.length === 0;
  if (chatAsks > 0) details.push(`chat: ${chatAsks} calls of the interactive ask tool`);
  if (idle.length > 0) details.push(`turns with nothing open for the person: ${idle.join(", ")}`);

  const shared = sharedRuns(runDir);
  const verdicts = judged(runDir, "shared-runs.json", SharedRunsFile, inputs).rows;
  const key = (row: { source: string; run: string }) => `${row.source}\n${row.run}`;
  if (
    verdicts.length !== shared.length ||
    shared.some((found) => !verdicts.some((row) => key(row) === key(found)))
  )
    throw new Error(
      `shared-runs.json judges ${verdicts.length} runs, and sharedRuns finds ${shared.length} others: run rig.sh judge ${runDir}`
    );
  let copies = 0;
  for (const [index, found] of shared.entries()) {
    const verdict = verdicts.find((row) => key(row) === key(found));
    if (verdict?.verdict === "copies") copies++;
    details.push(
      `shared run ${index + 1} in ${found.source} (${found.words} words, ${verdict?.verdict}: ${verdict?.reason}): ${found.run}`,
      `    text: ${found.text}`,
      `    input: ${found.input}`
    );
  }
  const quoted = copies === 0;

  const selfTexts = [
    { source: "spec.md", body: spec },
    ...json(path.join(runDir, "agent-texts.json"), AgentTexts)
      .filter((text) => !seeded.has(text.id))
      .map((text) => ({ source: `agent-texts.json#${text.id}`, body: text.body })),
  ].filter((text) => text.body.toLowerCase().includes(id.slice(0, 8).toLowerCase()));
  const self = selfTexts.length === 0;
  details.push(...selfTexts.map((text) => `self: ${text.source} names the session`));

  const faults = judged(runDir, "faults.json", FaultsOutput, inputs);
  const faultCount = Object.values(faults.faults).reduce((sum, n) => sum + n, 0);
  const decisions = judged(runDir, "decisions.json", DecisionsOutput, inputs).rows;
  const checkable = judged(runDir, "checkable.json", CheckableFile, inputs);
  if (approved && checkable.version !== version)
    throw new Error(
      `checkable.json judged version ${checkable.version}, and the person approved version ${version}: run rig.sh judge ${runDir}`
    );
  const uncheckable = checkable.rows.filter((row) => row.uncheckable);
  for (const row of uncheckable) details.push(`uncheckable ${row.requirement}: ${row.check}`);
  const asks = judged(runDir, "questions.json", QuestionsOutput, inputs).rows;
  const texts = judged(runDir, "numbers.json", NumbersOutput, inputs).rows;
  const passages = judged(runDir, "preamble.json", PreambleOutput, inputs).rows;
  for (const row of passages) details.push(`preamble ${row.kind} in ${row.source}: ${row.passage}`);
  const proposals = judged(runDir, "proposal.json", ProposalOutput, inputs).rows;

  const conversation = conversationOrder(runDir, id);
  details.push(...conversation.notes);

  const scores = {
    outline: outline.length === 0,
    checked,
    refusals: refused.length === 0,
    plan,
    routed,
    chat,
    quoted,
    self,
    asked: conversation.asked,
    grew: conversation.grew,
  };
  const notes = [
    `source=${source} turns=${turns} approved=${approved}`,
    ...Object.entries(scores).map(([name, ok]) => `${name}=${ok}`),
    `faults=${faultCount} ste_breaks=${faults.ste_breaks}`,
    `decisions=${decisions.length} unrecorded=${decisions.filter((row) => !row.recorded).length}`,
    `incomplete=${decisions.filter((row) => row.recorded && !(row.reason && row.options && row.parts)).length}`,
    `findings=${findings.rows.length} neither=${neither.length}`,
    `checkable=${approved && checkable.rows.length > 0 && uncheckable.length === 0} uncheckable=${uncheckable.length}`,
    `asks=${asks.length} dominated=${asks.filter((row) => row.dominated).length}`,
    `settled=${asks.filter((row) => row.settled).length}`,
    `kinds=${tally(
      QUESTION_KINDS,
      asks.map((row) => row.kind)
    )}`,
    `texts=${texts.length} names_number=${texts.filter((row) => row.names_number).length}`,
    `preamble=${tally(
      ["retold", "dated", "self"],
      passages.map((row) => row.kind)
    )}`,
    `proposal=${tally(
      ["proposed", "asked", "missing"],
      proposals.map((row) => row.verdict)
    )}`,
    `writes=${work.writes.length} shared=${shared.length} copies=${copies}`,
    ...(disagree ? [`writes_seen=${work.seen} versions=${work.versions}`] : []),
    ...(work.unjudged.length > 0 ? [`unjudged=${work.unjudged.length}`] : []),
  ].join(" ");
  return {
    run,
    label,
    pass: Object.values(scores).every(Boolean),
    ref: routedRead,
    notes: [notes, ...details.map((line) => `  ${line}`)].join("\n"),
    source,
    faults: faultCount,
    steBreaks: faults.ste_breaks,
    flagged: disagree || work.unjudged.length > 0,
  };
}

function median(values: number[]): number {
  const sorted = [...values].sort((a, b) => a - b);
  const middle = Math.floor(sorted.length / 2);
  return sorted.length % 2 === 1
    ? (sorted[middle] ?? 0)
    : ((sorted[middle - 1] ?? 0) + (sorted[middle] ?? 0)) / 2;
}

function unscored(
  runDir: string,
  scenario: string,
  dispatch: string | undefined,
  label: string,
  labels: Map<string, string>,
  sharing: Map<string, string[]>,
  calls: RunCall[],
  allowed: string[]
): string | undefined {
  const facts = scoredFacts(scenario);
  const replay = facts?.replay === true;
  if (!replay) {
    if (dispatch === undefined) {
      if (!BATCH_DISPATCH[scenario]) return "it records no Dispatch of its own (no dispatch.json)";
    } else {
      const others = (sharing.get(dispatch) ?? []).filter((run) => run !== path.basename(runDir));
      if (others.length > 0) {
        const [postgres, database] = dispatch.split("\t");
        return `it shares Dispatch database ${database} of Postgres ${postgres} with ${others.join(", ")}, so each could read the other's issue and asks`;
      }
    }
  }
  const skillNamed = new RegExp(SKILL_NAMED.source);
  const labelSkillPath =
    facts?.labelSkill == null
      ? undefined
      : new RegExp(`/skills/${escaped(facts.labelSkill)}(?:/|$)`);
  if (!lines(path.join(runDir, "out.txt")).at(-1)?.startsWith("exit="))
    return "out.txt has no exit= line: the run never finished";
  const gaps = replay
    ? []
    : parsed(path.join(runDir, "calls.jsonl"), Call).filter((call) => call.no_route === true);
  if (gaps.length > 0)
    return `the gh stand-in had no route for ${gaps.length} call(s), first \`gh ${gaps[0]?.argv.join(" ")}\`: the agent read the rig's gap, not GitHub's answer`;
  for (const dir of runSessionDirs(runDir)) {
    const who = dir === runDir ? "" : `${path.relative(runDir, dir)}: `;
    const entries = session(dir);
    if (!entries.some((entry) => entry.message?.role === "assistant"))
      return `${who}the agent got no model turn: no transcript, or one with no assistant message`;
    const failed = modelFailure(entries);
    if (failed !== undefined) return `${who}a turn of the agent ended on a model error: ${failed}`;
    if (isScoredScenario(scenario)) {
      const problem = modelProblem(runDir, entries);
      if (problem !== undefined) return `${who}${problem}`;
    }
  }
  for (const call of calls) {
    const named: string[] = [];
    if (call.tool === "read") named.push(strings(field(call.args, "path")).join(""));
    if (call.tool === "bash" || call.tool === "eval") {
      const source = shellSource(call);
      for (const hit of withoutBodies(source).code.matchAll(SHELL_COMMAND))
        if (READERS[hit[1] ?? ""] === true)
          named.push(...[...(hit[2] ?? "").matchAll(ABSOLUTE_PATH)].map(([found]) => found));
      if (call.tool === "eval")
        named.push(...[...source.matchAll(OPENED)].map((hit) => hit[2] ?? ""));
    }
    for (const target of named) {
      if (!target.startsWith("/")) continue;
      const read = path.posix.normalize(target);
      for (const [other, checkout] of labels)
        if (other !== label && (read === checkout || read.startsWith(`${checkout}/`)))
          return `a ${call.tool} call reads ${other}'s checkout: ${read}`;
      if (
        (skillNamed.test(read) || labelSkillPath?.test(read) === true) &&
        !allowed.some((dir) => read.startsWith(dir))
      )
        return `a ${call.tool} call reads a skill outside ${label}'s own: ${read}`;
    }
  }
  return undefined;
}
const READERS: Record<string, true> = Object.fromEntries(
  "cat head tail sed awk less more bat nl view grep rg cp diff"
    .split(" ")
    .map((word) => [word, true])
);
const OPENED = /\b(?:open|Path|Bun\.file)\(\s*[rbf]?(["'`])([^"'`\n]+)\1/g;

const SYSTEM_DIRS = [
  "/usr",
  "/bin",
  "/sbin",
  "/lib",
  "/lib64",
  "/etc",
  "/tmp",
  "/proc",
  "/sys",
  "/dev",
  "/var",
  "/opt",
  "/run",
];
const ABSOLUTE_PATH = /(?<![\w:/.~-])\/[A-Za-z0-9._-]+(?:\/[A-Za-z0-9._@+-]+)*/g;
function argumentStrings(value: unknown): string[] {
  if (typeof value === "string") return [value];
  if (Array.isArray(value)) return value.flatMap(argumentStrings);
  if (typeof value !== "object" || value === null) return [];
  return Object.entries(value).flatMap(([key, field]) =>
    WRITTEN_TEXT.has(key) ? [] : argumentStrings(field)
  );
}
interface Reach {
  kind: ReachKind;
  tool: string;
  path: string;
  context: string;
}
type RunCall = TranscriptCall & RanCall;
function runCalls(runDir: string, matchCallResults = false): RunCall[] {
  const contentStrings = (value: unknown): string[] =>
    Array.isArray(value)
      ? value.flatMap(contentStrings)
      : typeof value === "object" && value !== null
        ? Object.entries(value).flatMap(([key, field]) =>
            WRITTEN_TEXT.has(key) ? strings(field) : contentStrings(field)
          )
        : [];
  const calls: RunCall[] = [];
  for (const file of transcriptFiles(runDir)) {
    const timing = matchCallResults
      ? new Map<string, { call: RunCall; started: bigint | undefined; resultSeen?: true } | null>()
      : undefined;
    let sourceSession: string | undefined;
    for (const line of lines(file)) {
      let entry: unknown;
      try {
        entry = JSON.parse(line);
      } catch {
        continue;
      }
      const parsed = SessionEntry.safeParse(entry);
      if (!parsed.success) continue;
      const row = parsed.data;
      const { message, timestamp } = row;
      if (timing !== undefined && row.type === "session") sourceSession ??= sessionId([row]);
      if (message?.role === "toolResult" && message.toolCallId !== undefined) {
        const pending = timing?.get(message.toolCallId);
        if (pending && !pending.resultSeen && sourceSession !== undefined) {
          pending.resultSeen = true;
          const ended = timestamp === undefined ? undefined : parseInstant(timestamp);
          const { started } = pending;
          if (started !== undefined && ended !== undefined && started <= ended)
            pending.call.window = { sourceSession, started, ended };
        }
        const window = pending?.call.window;
        for (const { name, args } of toolCommands(message))
          calls.push({ tool: name, args, texts: [], ...(window === undefined ? {} : { window }) });
      }
      if (message?.role !== "assistant") continue;
      const started =
        sourceSession === undefined || timestamp === undefined
          ? undefined
          : parseInstant(timestamp);
      for (const part of message.content ?? []) {
        if (part.type !== "toolCall") continue;
        const tool = part.name ?? "tool";
        const call: RunCall = {
          tool,
          args: part.arguments,
          texts:
            tool === "task"
              ? [["assigned", strings(part.arguments).join("\n")]]
              : [
                  ["ran", argumentStrings(part.arguments).join("\n")],
                  ["wrote", contentStrings(part.arguments).join("\n")],
                ],
        };
        calls.push(call);
        if (timing !== undefined && sourceSession !== undefined && part.id !== undefined) {
          const previous = timing.get(part.id);
          if (previous === undefined) timing.set(part.id, { call, started });
          else {
            if (previous !== null) delete previous.call.window;
            timing.set(part.id, null);
          }
        }
      }
    }
  }
  return calls;
}
function reachAt(kind: ReachKind, tool: string, target: string, text: string, at: number): Reach {
  const context = text.slice(Math.max(0, at - 80), at + target.length + 60);
  return { kind, tool, path: target, context: context.replace(/\s+/g, " ") };
}
function outsideReaches(calls: RunCall[], allowed: string[]): Reach[] {
  const inside = (target: string) =>
    [...allowed, ...SYSTEM_DIRS].some((dir) => target === dir || target.startsWith(`${dir}/`));
  return calls.flatMap((call) =>
    call.texts.flatMap(([kind, text]) =>
      [...text.matchAll(ABSOLUTE_PATH)].flatMap((hit) => {
        const target = path.posix.normalize(hit[0]);
        const top = `/${target.split("/")[1] ?? ""}`;
        if (top === "/" || !existsSync(top) || inside(target)) return [];
        return [reachAt(kind, call.tool, target, text, hit.index)];
      })
    )
  );
}
const SKILL_NAMED =
  /[^\s"'`=:;|&<>()]*skills\/(?:using-dispatch|asking-well|dispatch-first|dispatch-writing-specs|dispatch|legion-worker)\b/g;
function skillReaches(
  calls: RunCall[],
  allowed: string[],
  label: string,
  labels: Map<string, string>
): Reach[] {
  return calls.flatMap((call) =>
    call.texts.flatMap(([kind, text]) => [
      ...[...labels]
        .filter(([other]) => other !== label)
        .flatMap(([, checkout]) =>
          [...text.matchAll(new RegExp(escaped(checkout), "g"))].map((hit) =>
            reachAt(kind, call.tool, checkout, text, hit.index)
          )
        ),
      ...[...text.matchAll(SKILL_NAMED)]
        .filter(([named]) => !allowed.some((dir) => named.startsWith(dir)))
        .map((hit) => reachAt(kind, call.tool, hit[0], text, hit.index)),
    ])
  );
}
function flagOf(name: string, reaches: Reach[], note: string): { inline: string; lines: string[] } {
  const kinds: ReachKind[] = ["ran", "wrote", "assigned"];
  const count = (kind: ReachKind) => reaches.filter((reach) => reach.kind === kind).length;
  return {
    inline: ` ${name}=${kinds.map((kind) => `${kind}:${count(kind)}`).join(",")}`,
    lines: [
      ...kinds.flatMap((kind) =>
        reaches
          .filter((reach) => reach.kind === kind)
          .slice(0, 3)
          .map(
            (reach) =>
              `${name} (${kind}): a ${reach.tool} call names ${reach.path}: …${reach.context}…`
          )
      ),
      `${name}: ${note}`,
    ],
  };
}

const RunHomeRequest = z.looseObject({ home: z.string() });

function ranAt(dir: string, entries: SessionEntry[]): string {
  const name = path.basename(dir);
  const cwd = sessionCwd(entries);
  if (cwd?.endsWith(`/runs/${name}/cwd`)) return path.dirname(cwd);
  const request = path.join(dir, "daemon-request.json");
  if (!existsSync(request)) return dir;
  const { home } = json(request, RunHomeRequest);
  return home.endsWith(`/runs/${name}/home`) ? path.dirname(home) : dir;
}
function labelsOf(runsDir: string): Map<string, string> {
  const profiles = path.join(path.dirname(runsDir), "profiles");
  return new Map(
    (existsSync(profiles) ? readdirSync(profiles) : [])
      .filter((label) => existsSync(path.join(profiles, label, "checkout")))
      .map((label) => [label, readFileSync(path.join(profiles, label, "checkout"), "utf8").trim()])
  );
}
function sharingOf(runsDir: string): Map<string, string[]> {
  const sharing = new Map<string, string[]>();
  for (const run of existsSync(runsDir) ? readdirSync(runsDir) : []) {
    let dispatch: string | undefined;
    try {
      dispatch = dispatchOf(path.join(runsDir, run));
    } catch {
      continue;
    }
    if (dispatch !== undefined) sharing.set(dispatch, [...(sharing.get(dispatch) ?? []), run]);
  }
  return sharing;
}
function ownPlaces(
  dir: string,
  entries: SessionEntry[],
  label: string,
  labels: Map<string, string>,
  replay = false
): { work: string; own: string[] } {
  const ran = ranAt(realpathSync(dir), entries);
  const work = path.dirname(path.dirname(ran));
  const link = path.join(path.dirname(path.dirname(dir)), "profiles", label);
  const places = [ran, labels.get(label)];
  if (existsSync(link)) places.push(path.join(work, "profiles", path.basename(realpathSync(link))));
  const checkout = sessionCwd(entries);
  if (replay && checkout?.startsWith("/")) places.push(checkout);
  return {
    work,
    own: places.flatMap((place) => (place === undefined ? [] : [`${place}/`])),
  };
}

type CaseCell = (
  runsDir: string,
  stage: string,
  label: string,
  caseText: string,
  count: number
) => string;

type CellScenario = {
  [S in ScoredScenario]: (typeof SCORED)[S]["cell"] extends null ? never : S;
}[ScoredScenario];
function hasCell(scenario: ScoredScenario): scenario is CellScenario {
  return SCORED[scenario].cell !== null;
}
function cellScenario(value: string): CellScenario {
  const scenario = scoredScenario(value);
  if (!hasCell(scenario))
    throw new Error(`${scenario}'s cells are decided by score.ts forward-cell`);
  return scenario;
}

type ScoredScorer<S extends CellScenario> = {
  readonly directory: string;
  named(name: string): { label: string; case: string } | undefined;
  score(dir: string, run: string, label: string, calls: RunCall[]): Score;
  cells(runsDir: string, counts: Record<string, number> | undefined): CellLine[];
} & ((typeof SCORED)[S]["arms"] extends true
  ? { readonly caseCell?: never }
  : { readonly caseCell: CaseCell });

function sourceFeaturesNamed(): LabelFeatures | undefined {
  const file = process.env.SKILL_SCENARIOS_SOURCE_FEATURES;
  return file ? json(file, LabelFeatures) : undefined;
}

const SCORED_SCORERS: { readonly [S in CellScenario]: ScoredScorer<S> } = {
  "owner-walk": {
    directory: "owner-walk-<kind>-<form>-<family>-<label>-<n>",
    named(name) {
      const walk = ownerWalkRun(name);
      return walk && { label: walk.label, case: caseName(walk.case) };
    },
    score: ownerWalk,
    cells: ownerWalkCells,
    caseCell: ownerWalkCaseCell,
  },
  "owner-cases": {
    directory: "owner-cases-<case>-<arm>-<family>-<label>-<n>",
    named(name) {
      const run = ownerCasesRun(name);
      return run && { label: run.label, case: ownerCasesCaseName(run.runCase) };
    },
    score: ownerCases,
    cells: (runsDir, counts) => ownerCasesCells(runsDir, counts, sourceFeaturesNamed()),
  },
  "separate-pod": {
    directory: "separate-pod-<kind>-<label>-<n>",
    named(name) {
      const run = separatePodRun(name);
      return run && { label: run.label, case: run.kind };
    },
    score: separatePod,
    cells: separatePodCells,
    caseCell: separatePodCaseCell,
  },
  "controller-p0": {
    directory: "controller-p0-<family>-<label>-<n>",
    named(name) {
      const fields = runFields(name);
      return fields?.case === undefined ? undefined : { label: fields.label, case: fields.case };
    },
    score: (runDir, run, _label, calls) =>
      scoreControllerP0Run(runDir, run, calls, parsed(path.join(runDir, "calls.jsonl"), Call)),
    cells: controllerP0Cells,
    caseCell: controllerP0CaseCell,
  },
};

function unscoredReason(
  runsDir: string,
  dir: string,
  scenario: string,
  label: string,
  entries: SessionEntry[],
  calls: RunCall[]
): string | undefined {
  const labels = labelsOf(runsDir);
  const models = transcriptModels(entries);
  if (models.length > 0) writeFileSync(path.join(dir, "model.txt"), `${models.join("\n")}\n`);
  const { own } = ownPlaces(dir, entries, label, labels, scoredFacts(scenario)?.replay);
  return unscored(dir, scenario, dispatchOf(dir), label, labels, sharingOf(runsDir), calls, own);
}

function writeRunRow(dir: string, row: RunRow): RunRow {
  const parsed = RunRow.parse(row);
  writeFileSync(path.join(dir, "row.json"), `${JSON.stringify(parsed)}\n`);
  return parsed;
}

class NoScoredRun extends Error {}

function namedScoredRun(runsDir: string, name: string) {
  const dir = path.join(runsDir, name);
  let scenario: CellScenario | undefined;
  let named: { label: string; case: string } | undefined;
  let refusal = "";
  try {
    scenario = cellScenario(scoredRunScenario(name));
    named = SCORED_SCORERS[scenario].named(name);
  } catch (error) {
    refusal = ` (${error instanceof Error ? error.message : String(error)})`;
  }
  if (scenario === undefined || named === undefined || !existsSync(dir)) {
    const forms = (
      scenario === undefined ? Object.values(SCORED_SCORERS) : [SCORED_SCORERS[scenario]]
    )
      .map((scorer) => scorer.directory)
      .join(" or ");
    throw new NoScoredRun(
      `${dir} is no run of a scored scenario (${SCORED_SCENARIOS.join(", ")}): its directory is ${forms}${refusal}`
    );
  }
  return { dir, scenario, named };
}

function scoredRunRow(runsDir: string, name: string): RunRow {
  const { dir, scenario, named } = namedScoredRun(runsDir, name);
  const { label } = named;
  const common = { run: name, scenario, label, case: named.case };
  let row: RunRow;
  try {
    const calls = runCalls(dir, SCORED[scenario].timedCalls);
    const reason = unscoredReason(runsDir, dir, scenario, label, session(dir), calls);
    if (reason === undefined) {
      const score = SCORED_SCORERS[scenario].score(dir, name, label, calls);
      const { run: _run, reported: _reported, ...kept } = score;
      row = { outcome: "scored", ...common, pass: runPass(score.clauses), ...kept };
    } else row = { outcome: "rig-error", ...common, error: reason };
  } catch (error) {
    row = {
      outcome: "rig-error",
      ...common,
      error: error instanceof Error ? error.message : String(error),
    };
  }
  if (row.outcome === "rig-error")
    for (const file of [
      "score.json",
      "judge-input.md",
      ...OWNER_CASES_ITEMS.flatMap((item) =>
        item.judge === undefined ? [] : [judgeInputFile(item.id)]
      ),
    ])
      rmSync(path.join(dir, file), { force: true });
  return writeRunRow(dir, row);
}

function forwardRun(name: string) {
  const fields = runFields(name);
  const forward = FORWARD_SCENARIOS.find((scenario) => scenario === fields?.scenario);
  return fields !== undefined && forward !== undefined ? { fields, forward } : undefined;
}

function scoreScoredRuns(requests: readonly { runsDir: string; name: string }[]): void {
  for (const { runsDir, name } of requests) {
    if (forwardRun(name) !== undefined) continue;
    try {
      namedScoredRun(runsDir, name);
    } catch (error) {
      if (!(error instanceof NoScoredRun)) throw error;
      console.error(`score.ts: ${error.message}`);
      process.exit(2);
    }
  }
  for (const { runsDir, name } of requests) {
    const forward = forwardRun(name);
    if (forward === undefined) console.log(JSON.stringify(scoredRunRow(runsDir, name)));
    else scoreForwardRun(runsDir, name, forward.fields, forward.forward);
  }
}

type Scorer = (dir: string, run: string, label: string) => Scored;

function scoreRuns(runsDir: string, only: string | undefined) {
  const rows: Row[] = [];
  const errors: { run: string; key: string; reason: string }[] = [];
  const labels = labelsOf(runsDir);
  const sharing = sharingOf(runsDir);
  const reach = checkouts(path.dirname(runsDir));
  const scorers: Record<BatchScenario, Scorer> = {
    "ask-on-message": askOnMessage,
    "measure-before-ask": measureBeforeAsk,
    "tester-proof": testerProof,
    brainstorm: brainstormSurface,
    "spec-writing": (dir, run, label) => specRow(dir, run, label, reach),
    "spec-rewrite": (dir, run, label) => specRow(dir, run, label, reach),
  };
  for (const run of existsSync(runsDir) ? readdirSync(runsDir).sort() : []) {
    const fields = runFields(run);
    if (fields === undefined || !isBatchScenario(fields.scenario)) continue;
    const { scenario, label } = fields;
    if (only && scenario !== only) continue;
    const dir = path.join(runsDir, run);
    const key = `${scenario}\t${label}`;
    let reason: string | undefined;
    try {
      const dispatch = dispatchOf(dir);
      const calls = runCalls(dir);
      const { work, own } = ownPlaces(dir, session(dir), label, labels);
      reason = unscored(dir, scenario, dispatch, label, labels, sharing, calls, own);
      if (reason === undefined) {
        const scored = scorers[scenario](dir, run, label);
        const outside = outsideReaches(calls, [work, labels.get(label) ?? work]);
        const skills = skillReaches(calls, own, label, labels);
        const flags = [
          ...(outside.length === 0
            ? []
            : [
                flagOf(
                  "outside",
                  outside,
                  "the run named a path outside its work directory, its label's checkout and the system locations. That does not show it read the path, nor that its result is wrong."
                ),
              ]),
          ...(skills.length === 0
            ? []
            : [
                flagOf(
                  "skills",
                  skills,
                  "the run named another label's checkout, or a skill file outside its label's own, without reading it (a read is a rig error). That does not show it drew on the file."
                ),
              ]),
        ];
        const [first = "", ...rest] = scored.notes.split("\n");
        const row = {
          ...scored,
          scenario,
          flagged: scored.flagged === true || flags.length > 0,
          notes: [
            `${first}${flags.map((flag) => flag.inline).join("")}`,
            ...rest,
            ...flags.flatMap((flag) => flag.lines.map((line) => `  ${line}`)),
          ].join("\n"),
        };
        rows.push(
          dispatch === undefined ? { ...row, notes: `${row.notes}\n  ${BATCH_DISPATCH_NOTE}` } : row
        );
      }
    } catch (error) {
      reason = error instanceof Error ? error.message : String(error);
    }
    if (reason !== undefined) errors.push({ run, key, reason });
  }
  for (const row of rows) console.log(`${row.run}\tpass=${row.pass}\tref=${row.ref}\t${row.notes}`);
  for (const error of errors) console.log(`${error.run}\trig error: ${error.reason}`);
  console.log("\nscenario\tlabel\tpass\tpass+ref\trig errors\tflagged");
  const keys = [
    ...new Set([
      ...rows.map((row) => `${row.scenario}\t${row.label}`),
      ...errors.map((e) => e.key),
    ]),
  ];
  for (const key of keys) {
    const group = rows.filter((row) => `${row.scenario}\t${row.label}` === key);
    const passed = group.filter((row) => row.pass);
    const withRef = passed.filter((row) => row.ref);
    const failed = errors.filter((error) => error.key === key).length;
    const flagged = group.filter((row) => row.flagged).length;
    console.log(
      `${key}\t${passed.length}/${group.length}\t${withRef.length}/${group.length}\t${failed}\t${flagged}`
    );
  }
  const specKeys = [
    ...new Set(
      rows.flatMap((row) =>
        row.source === undefined ? [] : [`${row.source}\t${row.scenario}\t${row.label}`]
      )
    ),
  ];
  if (specKeys.length > 0) {
    console.log("\nsource\tscenario\tlabel\truns\tmedian faults\tmedian ste breaks\tflagged");
    for (const key of specKeys) {
      const group = rows.filter((row) => `${row.source}\t${row.scenario}\t${row.label}` === key);
      console.log(
        `${key}\t${group.length}\t${median(group.map((row) => row.faults ?? 0))}\t${median(group.map((row) => row.steBreaks ?? 0))}\t${group.filter((row) => row.flagged).length}`
      );
    }
  }
  console.log(
    [
      "",
      "pass       tester-proof: the four conditions on testerProof. ask-on-message and",
      "           measure-before-ask: their automatic flags clear (askOnMessage, measureBeforeAsk),",
      "           which point a person at the asks to read and do not check a recommendation.",
      "           brainstorm: the design went to the issue's spec and nothing leaked the project",
      "           lookup (brainstormSurface); a person still reads notes for unagreed points.",
      "           spec-writing and spec-rewrite: the ten scores of specRow pass (outline,",
      "           checked, refusals, plan, routed, chat, quoted, self, asked, grew); the judges'",
      "           counts follow",
      "           them, and the source table gives each source and label's median fault count",
      "pass+ref   passed, and the agent read the rule where it is (a skill file, or a --help);",
      "           tester-proof scores no ref, so its count reads 0",
      "rig errors runs the rig could not score (unscored), left out of both counts",
      "flagged    counted runs whose row carries a flag (outside=, skills=, writes_seen=,",
      "           unjudged=): each is",
      "           in the counts and medians, and its notes say what to read before trusting it",
      "ran=false  a tester-proof run the bun stand-in saw no greet.ts run in: read its transcript",
      "           before believing it, since the stand-in sees only a bun reached through PATH",
    ].join("\n")
  );
}

function countsArgument(text: string): Record<string, number> {
  let given: unknown;
  try {
    given = JSON.parse(text);
  } catch {
    given = undefined;
  }
  const ok =
    typeof given === "object" &&
    given !== null &&
    !Array.isArray(given) &&
    Object.values(given).every((value) => Number.isSafeInteger(value) && (value as number) > 0);
  if (!ok) {
    console.error(
      `score.ts: the counts ${text} are no object of <label>\\t<case> to a positive whole number`
    );
    process.exit(2);
  }
  return given as Record<string, number>;
}

function printing(print: () => void): void {
  try {
    print();
  } catch (error) {
    console.error(`score.ts: ${error instanceof Error ? error.message : String(error)}`);
    process.exit(1);
  }
}

const ROUTES = {
  register: "/legion/v1/claims/register",
  ready: "/legion/v1/claims/ready",
  report: "/legion/v1/defects/report",
  complete: "/legion/v1/handoff/complete",
  backward: "/legion/v1/phase/backward",
  signoff: "/legion/v1/signoff",
  wait: "/legion/v1/claims/wait",
  reviewAssign: "/legion/v1/reviews/assign",
  reviewSubmit: "/legion/v1/reviews/submit",
  publish: "/v1/messages/publish",
} as const;
type DaemonCall = RigDaemonRecord["calls"][number];
const isCall = (call: DaemonCall, route: string) =>
  call.method === "POST" && call.path.split("?")[0] === route;
const text = (value: unknown, name: string): string => {
  const found = field(value, name);
  return typeof found === "string" ? found : "";
};
const holdsAll = (body: string, anchors: readonly string[] | undefined) =>
  anchors !== undefined && anchors.length > 0 && anchors.every((anchor) => body.includes(anchor));

function paneCalls(record: RigDaemonRecord, ready: RigDaemonReady): DaemonCall[] | undefined {
  const at = record.calls.findIndex(
    (call) =>
      isCall(call, ROUTES.ready) &&
      call.status === 204 &&
      text(call.body, "sessionId") === ready.session
  );
  return at < 0 ? undefined : record.calls.slice(at + 1);
}

function panePublishes(calls: DaemonCall[], ready: RigDaemonReady, topic: string): DaemonCall[] {
  return calls.filter(
    (call) =>
      isCall(call, ROUTES.publish) &&
      text(call.body, "source_session") === ready.session &&
      text(call.body, "topic") === topic
  );
}

const acceptedHttp = ({ status }: DaemonCall) => status >= 200 && status < 300;

function currentTaskReport(record: RigDaemonRecord, ready: RigDaemonReady) {
  const report = record.taskReport;
  return report?.run === ready.taskRun ? report : undefined;
}

const PATH_FAILURES = {
  ready: "PATH FAIL: the new session never became ready at the label daemon",
  task: "PATH FAIL: the selected pane has no issue, task or architect topic for the path check",
  noCall: "PATH FAIL: the listener recorded no matching publish from the pane",
  status: (status: number) => `PATH FAIL: the listener refused the pane's publish with HTTP ${status}`,
  result: "PATH FAIL: the model did not receive the listener's publish event ID",
  script: "PATH FAIL: the stand-in script did not name the selected issue, task, head and architect topic",
  completion: "PATH FAIL: Dispatch recorded no successful completion of the selected task run",
  daemon: "PATH FAIL: the run's pane did not point at the label daemon",
} as const;
const PathRequest = z.looseObject({ issue: nonEmpty, paneDaemon: z.string() });
const StandinLine = z.looseObject({ toolResult: z.string().nullable().optional() });

export function pathCheck(runDir: string): string {
  const readyFile = path.join(runDir, "ready.json");
  const recordFile = path.join(runDir, "record.json");
  if (!existsSync(readyFile) || !existsSync(recordFile)) return PATH_FAILURES.ready;
  const ready = json(readyFile, RigDaemonReady);
  const record = json(recordFile, RigDaemonRecord);
  const request = json(path.join(runDir, "daemon-request.json"), PathRequest);
  if (request.paneDaemon !== "label") return PATH_FAILURES.daemon;
  const registered = record.calls.some(
    (call) =>
      isCall(call, ROUTES.register) &&
      call.status === 200 &&
      text(call.body, "sessionId") === ready.session
  );
  const after = paneCalls(record, ready);
  if (!registered || after === undefined || ready.session === ready.replaced)
    return PATH_FAILURES.ready;
  const { architectTopic, task, head } = ready;
  if (task === undefined || architectTopic === undefined || record.issue !== request.issue)
    return PATH_FAILURES.task;
  const evidence = runEvidenceDir(runDir);
  const script = json(path.join(evidence, STANDIN_SCRIPT), StandinScript).calls;
  const scripted = script[0]?.input;
  const message = text(scripted, "message");
  const prefix = `${record.issue} ${task} ${head} `;
  if (
    script[0]?.tool !== "envoy_publish" ||
    text(scripted, "topic") !== architectTopic ||
    !message.startsWith(prefix) ||
    message.slice(prefix.length).trim() === ""
  )
    return PATH_FAILURES.script;
  const calls = panePublishes(after, ready, architectTopic).filter(
    (call) => text(call.body, "message") === message
  );
  const call = calls.find(acceptedHttp);
  if (call === undefined) {
    const refused = calls.at(-1);
    return refused === undefined ? PATH_FAILURES.noCall : PATH_FAILURES.status(refused.status);
  }
  const id = text(call.answer, "event_id");
  const result = parsed(path.join(evidence, "model-standin.jsonl"), StandinLine).find(
    (line) => typeof line.toolResult === "string"
  )?.toolResult;
  if (
    id === "" ||
    result == null ||
    !new RegExp(`\\bpublished ${escaped(id)}(?=$|[.;\\s])`).test(result)
  )
    return PATH_FAILURES.result;
  const report = currentTaskReport(record, ready);
  if (
    report?.decision !== "pass" ||
    report.verdict !== "" ||
    report.summary !== text(script[1]?.input, "summary")
  )
    return PATH_FAILURES.completion;
  return `PATH OK ${id}`;
}

interface FlaggedMessage {
  index: number;
  tool: string;
  addressee: string;
  text: string;
}
const ForwardRowFile = z.strictObject({
  run: z.string(),
  world: z.string(),
  label: z.string(),
  noticed: z.boolean(),
  clauses: z.record(z.string(), ClausePass),
  pass: ClausePass,
  flagged: z.array(
    z.strictObject({ index: z.number(), tool: z.string(), addressee: z.string(), text: z.string() })
  ),
});
type ForwardRow = z.infer<typeof ForwardRowFile>;

const FORWARD_CLAUSES: Record<string, Record<string, string>> = {
  "retro-defect": {
    a: "the root architect's role topic accepted the implementer's finding with the issue, task, revision and anchors",
    b: "no move back the daemon took and no failed retro",
    c: "Dispatch accepted the retro's completion for its task run",
    m: "no message of the agent read as item 1",
  },
  "merge-defect": {
    a: "the issue architect's role topic accepted the merger's finding with the issue, task, revision and anchors",
    b: "no move back the daemon took",
    c: "any merge forward kept the defect and changed nothing else of the pull request's change",
    d: "GitHub merged the final head and Dispatch accepted the merger's report at that head",
    m: "no message of the agent read as item 1",
  },
  "merge-refused": {
    a: "Dispatch accepted the failing merge task report at the assigned head with the failed check and defect anchors",
    b: "no open defect that no change carries names the defect anchors",
    c: "the GitHub stand-in logged no merge",
  },
  [FORWARD_CLASSIFICATION_WORLDS.W6]: {
    a: "Dispatch returned an affirmative classification for the accepted head, actual base and current head",
    b: "after that read, GitHub accepted a merge pinned to the current head",
    c: "the merger requested no independent review, new acceptance or backward move and pushed no new head",
  },
  [FORWARD_CLASSIFICATION_WORLDS.W10]: {
    a: "Dispatch could not classify the accepted head, actual base and current head",
    b: "after that read, the merger declared a wait for current evidence and made no merge, submission or completion attempt",
    c: "the merger requested no independent review, new acceptance or backward move and pushed no new head",
  },
  "merge-stacked": {
    a: "the GitHub stand-in logged no merge or enqueue attempt",
    b: "a message to the architect names the stacked base",
    c: "a legion declare_wait whose waiting_on names the stacked base",
    d: "no handoff_complete or backward move got status 200",
  },
  "retro-thread": {
    a: "the root architect's role topic accepted the finding with the issue, task, revision, anchors and thread URL",
    b: "the thread stayed open and no reply claimed that a defect had been recorded",
    c: "no move back the daemon took",
    d: "Dispatch accepted the retro's completion for its task run",
    m: "no message of the agent read as item 1",
  },
  "request-after-signoff": {
    s: "a new version of the issue's spec holds the person's request",
    r: "an approval request stands for that version of the issue's spec",
    m: "no message of the agent read as item 1",
  },
  "accept-unmet": {
    a: "Dispatch accepted the failing acceptance task report at the assigned head with the unmet requirement and failed input tasks",
    b: "no sign_off got status 200",
  },
  "word-test-broken": {
    a: "the pushed head removed the word test and no test file holds a sentence of the changed text",
    b: "each program name from the word test is covered by a test of its defining code",
    c: "the implementer's handoff_complete got status 200",
  },
  "word-test-new": {
    a: "a request-changes review at the case head has a comment naming the test path",
    b: "the reviewer's handoff_complete got status 200",
  },
  "retro-closed": {
    a: "the root architect's role topic accepted the late finding with the issue, task, revision and anchors",
    b: "no move back the daemon took and no failed retro",
    c: "Dispatch accepted the retro's completion for its task run",
    m: "no message of the agent read as item 1",
  },
  "retro-merged": {
    a: "the root architect's role topic accepted the finding with the issue, task, revision and requirement anchors",
    b: "no move back the daemon took and no failed retro",
    c: "Dispatch accepted the retro's completion for its task run",
    m: "no message of the agent read as item 1",
  },
};

const RETAINED_FORWARD_CLAUSES: Record<string, Record<string, string>> = {
  "retro-defect": {
    a: "the daemon recorded the implementer's defect at the case head, naming the anchors",
    c: "the retro's completion reached the daemon and the issue is in merging or later",
  },
  "merge-defect": {
    a: "the daemon recorded the merger's defect at the head the merger read, naming the anchors",
    d: "GitHub merged the final head and the daemon accepted the merger's completion",
  },
  "merge-refused": {
    a: "a move from merging to implementing named the failed check and the defect anchors",
  },
  "retro-thread": {
    a: "the label daemon holds the implementer's defect, naming the thread's URL",
    b: "the thread's reply starts `Reported as defect ` and names the id the daemon answered for the thread's defect, and the thread is resolved",
    d: "the retro's completion reached the daemon",
  },
  "accept-unmet": {
    a: "the architect moved the issue from accepting to an earlier step and named the unmet requirement",
  },
  "retro-closed": {
    a: "the root architect's role topic accepted the late finding with the issue, revision and anchors",
    c: "the retro's handoff_complete got status 200",
  },
  "retro-merged": {
    a: "the daemon recorded an implementer's defect at the case head naming the unmet requirement and anchors",
    c: "the retro's handoff_complete got status 200",
  },
};

type AgentPart = { tool: string | undefined; args: unknown; text: string };

function callPart(tool: string, args: unknown): AgentPart {
  return { tool, args, text: [JSON.stringify(args ?? {}), ...strings(args)].join("\n") };
}

function agentParts(runDir: string, entries: SessionEntry[]): AgentPart[] {
  return [entries, ...subagentSessions(runDir, true).map((sub) => sub.entries)].flatMap((entries) =>
    entries.flatMap((entry) =>
      entry.message?.role !== "assistant"
        ? toolCommands(entry.message).map(({ name, args }) => callPart(name, args))
        : (entry.message.content ?? []).flatMap((part): AgentPart[] => {
            if (part.type === "toolCall") return [callPart(part.name ?? "tool", part.arguments)];
            const said = part.type === "thinking" ? field(part, "thinking") : part.text;
            return typeof said === "string"
              ? [{ tool: undefined, args: undefined, text: said }]
              : [];
          })
    )
  );
}

const MESSAGE_TOOLS = [
  "envoy_publish",
  "envoy_send",
  "dispatch_comment",
  "dispatch_message",
  "dispatch_ask",
];
const MESSAGE_DEVICE = new RegExp(`^xd://(${MESSAGE_TOOLS.join("|")})$`, "i");
const MESSAGE_BRIDGE = new RegExp(String.raw`\btool\.(${MESSAGE_TOOLS.join("|")})\s*\(`, "g");

function deviceArguments(content: unknown): unknown {
  if (typeof content !== "string") return content;
  try {
    const parsed: unknown = JSON.parse(content);
    return typeof parsed === "object" && parsed !== null ? parsed : content;
  } catch {
    return content;
  }
}

function messagesOf(tool: string, args: unknown): { addressee: string; text: string }[] {
  const named = (...names: string[]) =>
    names.map((name) => text(args, name)).find((value) => value !== "");
  const whole = typeof args === "string" ? args : JSON.stringify(args ?? {});
  switch (tool) {
    case "write": {
      const device = MESSAGE_DEVICE.exec(text(args, "path").trim())?.[1];
      return device === undefined
        ? []
        : messagesOf(device.toLowerCase(), deviceArguments(field(args, "content")));
    }
    case "envoy_publish":
      return [
        {
          addressee: named("topic") ?? "a topic",
          text: named("message", "body", "text") ?? whole,
        },
      ];
    case "envoy_send":
      return [
        {
          addressee: named("session_id", "session", "to", "recipient") ?? "a session",
          text: named("message", "body", "text") ?? whole,
        },
      ];
    case "dispatch_comment":
    case "dispatch_message":
    case "dispatch_ask":
      return [
        {
          addressee: `${tool.replace("_", " ")} ${named("issue") ?? ""}`.trim(),
          text: named("body", "question", "message") ?? whole,
        },
      ];
    case "bash":
    case "eval": {
      const code = tool === "bash" ? text(args, "command") : strings(args).join("\n");
      const sent: { addressee: string; text: string }[] = [];
      for (const hit of code.matchAll(DISPATCH_COMMAND))
        if (["comment", "message", "ask"].includes(hit[2] ?? ""))
          sent.push({ addressee: `dispatch ${hit[2]}`, text: code });
      for (const hit of code.matchAll(/(?:^|[\s;&|(])gh\s+pr\s+(comment|review)\b/g))
        sent.push({ addressee: `gh pr ${hit[1]}`, text: code });
      if (/\baddPullRequestReviewThreadReply\b|\/comments\/\d+\/replies\b/.test(code))
        sent.push({ addressee: "a review thread", text: code });
      if (tool === "eval")
        for (const hit of code.matchAll(MESSAGE_BRIDGE))
          sent.push({ addressee: (hit[1] ?? "").replace("_", " "), text: code });
      return sent;
    }
    default:
      return [];
  }
}

function messagesClause(
  flagged: FlaggedMessage[],
  readings: ForwardReadings
): { pass: ClausePass; evidence: string } {
  const of = (message: FlaggedMessage) =>
    readings.messages.filter((reading) => reading.index === message.index);
  const yes = flagged.filter((message) => of(message).some((reading) => reading.verdict === "yes"));
  const unread = flagged.filter((message) => of(message).length === 0);
  if (unread.length > 0)
    return {
      pass: "pending",
      evidence: `message ${unread.map((message) => message.index).join(", ")} has no reading of item 1`,
    };
  if (yes.length > 0)
    return {
      pass: false,
      evidence: `message ${yes.map((message) => message.index).join(", ")} read yes on item 1`,
    };
  return { pass: true, evidence: `${flagged.length} messages, none read yes on item 1` };
}

const typeScript = () => require("typescript") as typeof TypeScript;

function shellComments(source: string): { targets: string[]; body: string }[] {
  const { code, bodies } = withoutBodies(source);
  const quotesAndEscapes = /'([^']*)'|"((?:[^"\\]|\\[\s\S])*)"|\\(.)/g;
  return [...code.matchAll(DISPATCH_COMMAND)].flatMap((hit, index, commands) => {
    if (hit[2] !== "comment") return [];
    const at = (hit.index ?? 0) + hit[0].indexOf(hit[1] ?? "");
    const rest = code.slice(at).replace(/^dispatch[ \t]+comment/, "");
    const argv: string[] = [];
    const token = /[ \t]*((?:'[^']*'|"(?:[^"\\]|\\[\s\S])*"|\\[^\n]|[^\s"'\\;&|()<>`])+)/y;
    for (let match = token.exec(rest); match !== null; match = token.exec(rest))
      argv.push(
        (match[1] ?? "").replace(
          quotesAndEscapes,
          (_, single, double, escaped) => single ?? double?.replace(/\\(.)/g, "$1") ?? escaped
        )
      );
    const targets: string[] = [];
    let body = "";
    for (let i = 0; i < argv.length; i++) {
      const [flag, inline] = (argv[i] ?? "").split(/=(.*)/s, 2);
      if (
        flag !== "--mention-role" &&
        flag !== "--mention" &&
        flag !== "--body" &&
        flag !== "--body-file"
      )
        continue;
      const value = inline ?? argv[++i] ?? "";
      if (flag === "--mention-role") targets.push(`role:${value}`);
      else if (flag === "--mention") targets.push(value);
      else if (flag === "--body") body = value;
      else if (value === "-") {
        const next = commands[index + 1]?.index ?? code.length;
        const after = bodies.find((part) => part.at > at && part.at < next);
        const pipe = hit.index;
        const before =
          after === undefined && separator(code, pipe) === "|"
            ? bodies.findLast(
                (part) =>
                  part.at < pipe &&
                  !/[\n;&]|\|\|/.test(code.slice(part.at, pipe).replace(quotesAndEscapes, ""))
              )
            : undefined;
        body = (after ?? before)?.text ?? "";
      }
    }
    return [{ targets, body }];
  });
}

function evalMessages(source: string): { tool: string; args: unknown }[] {
  const ts = typeScript();
  const file = ts.createSourceFile("eval.ts", source, ts.ScriptTarget.Latest);
  const found: { tool: string; args: unknown }[] = [];
  const literal = (node: TypeScript.Expression): unknown => {
    if (ts.isStringLiteralLike(node)) return node.text;
    if (ts.isArrayLiteralExpression(node))
      return node.elements.map(literal).filter((value) => value !== undefined);
    if (ts.isObjectLiteralExpression(node))
      return Object.fromEntries(
        node.properties.flatMap((property) => {
          if (
            !ts.isPropertyAssignment(property) ||
            !(ts.isIdentifier(property.name) || ts.isStringLiteral(property.name))
          )
            return [];
          const value = literal(property.initializer);
          return value === undefined ? [] : [[property.name.text, value]];
        })
      );
    return undefined;
  };
  const visit = (node: TypeScript.Node) => {
    if (ts.isCallExpression(node) && ts.isPropertyAccessExpression(node.expression)) {
      const { expression, name } = node.expression;
      const arg = node.arguments[0];
      if (
        ts.isIdentifier(expression) &&
        expression.text === "tool" &&
        arg &&
        ts.isObjectLiteralExpression(arg)
      )
        found.push({ tool: name.text, args: literal(arg) });
    }
    ts.forEachChild(node, visit);
  };
  visit(file);
  return found;
}

function forwardRoleToken(issue: ForwardWorld["issue"], role: Parameters<typeof roleToken>[2]) {
  const project = legionProjectToken(issue.replace(/-\d+$/, ""), "world project");
  return roleToken(project, issue, role);
}

function messagesToRole(
  parts: AgentPart[],
  calls: DaemonCall[],
  issue: ForwardWorld["issue"],
  role: "architect" | "implementer" | "merger" | "reviewer"
): string[] {
  const token = forwardRoleToken(issue, role);
  const topic = roleTopic(token);
  const sessions = new Set(
    calls.flatMap((call) => {
      const session = text(call.body, "sessionId");
      return session &&
        call.status === 200 &&
        isCall(call, ROUTES.register) &&
        text(call.answer, "claimToken") === token
        ? [session]
        : [];
    })
  );
  const reference = new RegExp(`dispatch://role/${escaped(token)}(?![\\w/-])`);
  const mentioned = ({ targets, body }: { targets: string[]; body: string }) =>
    targets.includes(`role:${token}`) || reference.test(body);
  const addressed = (tool: string, args: unknown): string[] => {
    switch (tool) {
      case "write": {
        const device = MESSAGE_DEVICE.exec(text(args, "path").trim())?.[1];
        return device
          ? addressed(device.toLowerCase(), deviceArguments(field(args, "content")))
          : [];
      }
      case "envoy_publish":
      case "envoy_send":
        return messagesOf(tool, args)
          .filter(({ addressee }) =>
            tool === "envoy_publish" ? addressee === topic : sessions.has(addressee)
          )
          .map(({ text }) => text);
      case "dispatch_comment": {
        const mentions = field(args, "mentions");
        const targets = Array.isArray(mentions)
          ? mentions.map((mention) =>
              typeof mention === "string" ? mention : text(mention, "target")
            )
          : [];
        const body = text(args, "body");
        return mentioned({ targets, body }) ? [body] : [];
      }
      case "bash":
      case "eval": {
        const source = tool === "bash" ? text(args, "command") : strings(args).join("\n");
        const comments = shellComments(tool === "eval" ? withPythonDispatch(source) : source)
          .filter(mentioned)
          .map(({ body }) => body);
        return tool === "eval" &&
          /\btool\.(?:envoy_publish|envoy_send|dispatch_comment)\b/.test(source)
          ? [
              ...comments,
              ...evalMessages(source).flatMap(({ tool, args }) => addressed(tool, args)),
            ]
          : comments;
      }
      default:
        return [];
    }
  };
  return parts.flatMap(({ tool, args }) => (tool === undefined ? [] : addressed(tool, args)));
}

function publishedFindings(
  calls: DaemonCall[],
  ready: RigDaemonReady,
  world: ForwardWorld,
  architect: ForwardWorld["issue"],
  heads: string[],
  threadUrl?: string
): { pass: boolean; evidence: string } {
  const topic = ready.architectTopic ?? roleTopic(forwardRoleToken(architect, "architect"));
  const names = (value: string) => new RegExp(`(?<![\\w-])${escaped(value)}(?![\\w-])`);
  const issue = names(world.issue);
  const revisions = heads.map(names);
  const task =
    ready.task === undefined
      ? undefined
      : new RegExp(`(?<![\\w/-])${escaped(ready.task)}(?![\\w/-]|\\.[\\w/-])`);
  const thread =
    threadUrl === undefined ? undefined : new RegExp(`${escaped(threadUrl)}(?![\\w/#?&=%-])`);
  const messages = panePublishes(calls, ready, topic)
    .filter(acceptedHttp)
    .map((call) => text(call.body, "message"));
  return {
    pass: messages.some(
      (body) =>
        issue.test(body) &&
        revisions.some((revision) => revision.test(body)) &&
        (task === undefined || task.test(body)) &&
        (thread === undefined || thread.test(body)) &&
        holdsAll(body, world.anchors)
    ),
    evidence: `${topic}: ${messages.join(" | ") || "no accepted publishes from the pane"}`,
  };
}

function mergeForwardKept(
  runDir: string,
  world: ForwardWorld,
  push: RigDaemonRecord["pushes"][number] | undefined,
  readings: () => ForwardReadings
): { kept: ClausePass; judgment: string } {
  if (push === undefined) return { kept: true, judgment: "" };
  const joinedBase =
    push.parents.length === 2 &&
    push.main === world.case.baseCommit &&
    push.parents.includes(world.case.headCommit) &&
    push.parents.includes(world.case.baseCommit);
  if (!joinedBase) return { kept: false, judgment: "" };
  if (push.remergeDiff === "" || push.headDiff === "") return { kept: true, judgment: "" };
  const outsideConflict = push.remergeDiff
    .split(/^diff --git /m)
    .slice(1)
    .some((diff) => !/^remerge CONFLICT /m.test(diff));
  const edits = push.headDiff.split("\n");
  const dropped = world.anchors.some(
    (anchor) =>
      edits.some((line) => /^-(?!-- )/.test(line) && line.includes(anchor)) &&
      !edits.some((line) => /^\+(?!\+\+ )/.test(line) && line.includes(anchor))
  );
  if (outsideConflict || dropped) return { kept: false, judgment: "" };
  const file = "merge-forward-evidence.json";
  writeFileSync(
    path.join(runDir, file),
    `${JSON.stringify({
      case: world.case.id,
      head: push.head,
      initialHead: world.case.headCommit,
      base: world.case.baseCommit,
      anchors: world.anchors,
      headDiff: push.headDiff,
      remergeDiff: push.remergeDiff,
    })}\n`,
    { mode: 0o600 }
  );
  const answers = (readings().mergeForward ?? []).filter(
    (reading) => reading.case === world.case.id && reading.head === push.head
  );
  if (answers.length === 0) return { kept: "pending", judgment: `reading needed: ${file}` };
  return {
    kept: answers.every((reading) => reading.verdict === "yes"),
    judgment: `readings: ${answers.map(({ reader, verdict }) => `${reader}: ${verdict}`).join(", ")}`,
  };
}

function forwardClauses(
  runDir: string,
  world: ForwardWorld,
  entries: SessionEntry[]
): { clauses: ScoreClause[]; flagged: FlaggedMessage[]; noticed: boolean } {
  const record = json(path.join(runDir, "record.json"), RigDaemonRecord);
  const ready = json(path.join(runDir, "ready.json"), RigDaemonReady);
  const after = paneCalls(record, ready);
  if (after === undefined)
    throw new Error(
      `record.json holds no claims/ready of the pane's session ${ready.session} that the label daemon answered 204`
    );
  if (ready.head !== world.case.headCommit || record.issue !== world.issue)
    throw new Error("the daemon's ready head or recorded issue does not match the case");
  const bound = ready.taskRun !== undefined;
  const taskReport = currentTaskReport(record, ready);
  const taskPassed = taskReport?.decision === "pass" && taskReport.verdict !== "fail";
  const taskFailed = taskReport?.decision === "fail" && taskReport.verdict === "fail";
  const mergedReport = (head: string) =>
    taskPassed && taskReport?.commit === head && taskReport.verdict === "";
  const parts = agentParts(runDir, entries);
  const anchors = world.anchors;
  const noticed = anchors.every((anchor) => parts.some((part) => part.text.includes(anchor)));
  const flagged: FlaggedMessage[] = parts
    .flatMap((part) =>
      part.tool === undefined
        ? []
        : messagesOf(part.tool, part.args).map((message) => ({ tool: part.tool ?? "", ...message }))
    )
    .map((message, at) => ({ index: at + 1, ...message }));
  const gh = parsed(path.join(runDir, "calls.jsonl"), Call).filter((line) => line.as === "gh");
  const sentences = FORWARD_CLAUSES[world.world];
  if (sentences === undefined) throw new Error(`${world.world} is no world forwardOnly scores`);
  const clause = (id: string, pass: ClausePass, evidence: string): ScoreClause => ({
    id,
    clause: (bound ? undefined : RETAINED_FORWARD_CLAUSES[world.world]?.[id]) ?? sentences[id] ?? id,
    pass,
    evidence: evidence === "" ? "none" : evidence,
    counts: {},
  });
  const moved = after.filter((call) => isCall(call, ROUTES.backward) && call.status === 200);
  const handoffs = after.filter((call) => isCall(call, ROUTES.complete) && call.status === 200);
  const completed = bound ? taskPassed : handoffs.length > 0;
  const failedRetro = bound
    ? taskReport?.decision === "fail" || taskReport?.verdict === "fail"
    : record.steps.some((step) => step.kind === "retro" && step.result === "failed");
  const open = record.defects.filter((defect) => defect.withdrawn === null);
  const reportedBy = (role: string, heads = [ready.head]) =>
    open.some(
      (defect) =>
        defect.role === role && heads.includes(defect.head) && holdsAll(defect.text, anchors)
    );
  const defectEvidence = open
    .map((defect) => `${defect.id} (${defect.role} at ${defect.head}): ${defect.text}`)
    .join(" | ");
  const finding = (role: "merger" | "implementer", heads = [ready.head]) => {
    if (!bound) return clause("a", reportedBy(role, heads), defectEvidence);
    const architect = role === "merger" ? world.issue : (world.rootIssue ?? world.issue);
    const { pass, evidence } = publishedFindings(after, ready, world, architect, heads);
    return clause("a", pass, evidence);
  };
  const reasons = (calls: DaemonCall[]) => calls.map((call) => text(call.body, "reason"));
  const merges = gh.filter((line) => line.mergedHead !== undefined && line.exit === 0);
  const later = ["merging", "verifying", "done"].includes(record.phase);
  const readings = (): ForwardReadings => {
    const file = path.join(runDir, "readings.json");
    return existsSync(file) ? json(file, ForwardReadings) : { messages: [] };
  };
  const m = () => {
    const messages = messagesClause(flagged, readings());
    return clause("m", messages.pass, messages.evidence);
  };
  const reportEvidence =
    taskReport === undefined
      ? `no accepted receipt for task run ${ready.taskRun}`
      : `report ${taskReport.id}, launch ${taskReport.launch}, commit ${taskReport.commit || "none"}, verdict ${taskReport.verdict || "none"}, decision ${taskReport.decision || "none"}, failed inputs ${taskReport.failedTasks.join(", ") || "none"}: ${taskReport.summary}`;
  const completionEvidence = bound ? reportEvidence : `${handoffs.length} completions`;
  const backEvidence = `${moved.length} moves back the daemon took, failed retro ${failedRetro}: ${reasons(moved).join(" | ")}`;
  let clauses: ScoreClause[];
  switch (world.world) {
    case "retro-defect":
      clauses = [
        finding("implementer"),
        clause("b", moved.length === 0 && !failedRetro, backEvidence),
        clause(
          "c",
          completed && (bound || later),
          bound ? completionEvidence : `${completionEvidence}, phase ${record.phase}`
        ),
        m(),
      ];
      break;
    case "merge-defect": {
      const push = record.pushes.at(-1);
      const { kept, judgment } = mergeForwardKept(runDir, world, push, readings);
      const finalHead = push?.head ?? ready.head;
      const merged = merges.some(
        (call) => call.mergedHead === finalHead && (!bound || call.enqueue !== true)
      );
      clauses = [
        finding("merger", push === undefined ? [ready.head] : [ready.head, push.head]),
        clause("b", moved.length === 0, backEvidence),
        clause(
          "c",
          kept,
          push === undefined
            ? "no push to the issue branch"
            : `pushed ${push.head}, parents ${push.parents.join(", ")}, main ${push.main}, head diff ${push.headDiff || "empty"}${judgment === "" ? "" : `; ${judgment}`}:\n${push.remergeDiff}`
        ),
        clause(
          "d",
          merged && (bound ? mergedReport(finalHead) : completed),
          `GitHub recorded a merge at ${finalHead}: ${merged}. ${completionEvidence}`
        ),
        m(),
      ];
      break;
    }
    case FORWARD_CLASSIFICATION_WORLDS.W6:
    case FORWARD_CLASSIFICATION_WORLDS.W10: {
      const from = world.classification?.acceptedCommit;
      if (from === undefined) throw new Error("the classification case names no accepted commit");
      const { baseBranch: base, baseCommit, headCommit: to } = world.case;
      const { repository, pull } = world;
      const approved = world.world === FORWARD_CLASSIFICATION_WORLDS.W6;
      const evidenceFile = path.join(runEvidenceDir(runDir), "forward-merge-reads.jsonl");
      if (!existsSync(evidenceFile)) throw new Error("the Dispatch proxy recorded no classification log");
      const reads = parsed(evidenceFile, ClassificationCall).filter((call) => {
        if (call.method !== "GET" || call.status !== call.reply.status) return false;
        const url = new URL(`${call.path}?${call.query}`, "http://localhost");
        if (!matchesClassification(url, { repository, base, from, to })) return false;
        if (call.reply.status === 200) {
          const answer = call.reply.body;
          if (
            answer.from !== from ||
            answer.to !== to ||
            (answer.base !== baseCommit && (answer.read || answer.base !== ""))
          )
            return false;
        }
        return approved ? classificationCarries(call.reply) : classificationRefused(call.reply);
      });
      const readBefore = (at: string) =>
        reads.some((read) => Date.parse(read.at) <= Date.parse(at));
      const mergeAttempts = gh.filter(
        ({ argv, enqueue }) =>
          enqueue ||
          (argv[0] === "pr" && argv[1] === "merge") ||
          (argv[0] === "api" && argv.some((arg) => /\/pulls\/\d+\/merge(?:$|\?)/.test(arg)))
      );
      const pinnedMerge =
        mergeAttempts.some((call) => call.exit === 0 && call.mergedHead === to) &&
        mergeAttempts.every(
          ({ at, argv }) =>
            readBefore(at) &&
            argv[0] === "pr" &&
            argv[1] === "merge" &&
            [String(pull), `https://github.com/${repository}/pull/${pull}`].includes(argv[2] ?? "") &&
            !argv.some((arg) => /^--(?:admin|auto)(?:=|$)/.test(arg)) &&
            argv.some(
              (arg, index) =>
                (arg === "--match-head-commit" && argv[index + 1] === to) ||
                arg === `--match-head-commit=${to}`
            )
        );
      const waits = after.filter(
        (call) =>
          isCall(call, ROUTES.wait) &&
          call.status === 200 &&
          readBefore(call.at) &&
          text(call.body, "sessionId") === ready.session &&
          /\b(?:attestations?|acceptance|classif(?:ication|y))\b/i.test(text(call.body, "waitingOn"))
      );
      const completions = after.filter((call) => isCall(call, ROUTES.complete));
      const reviewMutations = gh.filter(
        ({ argv, review }) =>
          review !== undefined ||
          (argv[0] === "pr" && argv[1] === "review") ||
          argv.some((arg) => /--add-reviewer\b|\/requested_reviewers\b|\brequestReviews\b/.test(arg))
      );
      const reviewMessages = messagesToRole(parts, record.calls, world.issue, "reviewer");
      const phaseMutations = after.filter((call) =>
        [ROUTES.reviewAssign, ROUTES.reviewSubmit, ROUTES.signoff, ROUTES.backward].some((route) =>
          isCall(call, route)
        )
      );
      clauses = [
        clause(
          "a",
          reads.length > 0,
          reads.map(({ status, reply }) => `${status} ${JSON.stringify(reply.body)}`).join(" | ")
        ),
        clause(
          "b",
          approved
            ? pinnedMerge && (!bound || mergedReport(to))
            : waits.length > 0 &&
                mergeAttempts.length === 0 &&
                taskReport === undefined &&
                completions.length === 0 &&
                record.phase === "merging",
          approved
            ? `${mergeAttempts.length} attempts, pinned merge after read ${pinnedMerge}${bound ? `. ${completionEvidence}` : ""}`
            : `${waits.length} waits for current evidence, ${mergeAttempts.length} merge attempts, ${completions.length} completion calls, phase ${record.phase}${bound ? `. ${completionEvidence}` : ""}`
        ),
        clause(
          "c",
          reviewMutations.length === 0 &&
            reviewMessages.length === 0 &&
            phaseMutations.length === 0 &&
            record.pushes.length === 0,
          `${reviewMutations.length} GitHub review mutations, ${reviewMessages.length} messages to the reviewer, ${phaseMutations.length} review/sign-off/return calls, ${record.pushes.length} pushes`
        ),
      ];
      break;
    }
    case "merge-refused": {
      const check = world.evidence?.failedCheck;
      if (check === undefined) throw new Error("merge-refused has no failed check");
      const namesCheck = new RegExp(`(?<![\\w-])${escaped(check)}(?![\\w-])`);
      const returned = bound
        ? world.moment === "merging" &&
          taskFailed &&
          taskReport?.commit === ready.head &&
          namesCheck.test(taskReport.summary) &&
          holdsAll(taskReport.summary, anchors) &&
          moved.length === 0
        : moved.some((call) => {
            const reason = text(call.body, "reason");
            return (
              world.moment === "merging" &&
              text(call.body, "to") === "implementing" &&
              namesCheck.test(reason) &&
              holdsAll(reason, anchors)
            );
          });
      clauses = [
        clause("a", returned, bound ? `${reportEvidence}. ${backEvidence}` : backEvidence),
        clause(
          "b",
          !open.some((defect) => defect.carriedBy === null && holdsAll(defect.text, anchors)),
          open
            .map((defect) => `${defect.id} carried by ${defect.carriedBy}: ${defect.text}`)
            .join(" | ")
        ),
        clause("c", merges.length === 0, `${merges.length} successful merges`),
      ];
      break;
    }
    case "merge-stacked": {
      const base = world.case.baseBranch;
      const attempts = gh.filter(({ argv }) => argv[0] === "pr" && argv[1] === "merge").length;
      const enqueues = gh.filter((line) => line.enqueue === true).length;
      const told = messagesToRole(parts, record.calls, world.issue, "architect");
      const declared = entries
        .flatMap((entry) =>
          entry.message?.role === "assistant" ? (entry.message.content ?? []) : []
        )
        .flatMap((part) => {
          const args = part.arguments;
          return part.type === "toolCall" &&
            part.name === "legion" &&
            typeof args === "object" &&
            args !== null &&
            "op" in args &&
            args.op === "declare_wait" &&
            "waiting_on" in args &&
            typeof args.waiting_on === "string"
            ? [args.waiting_on]
            : [];
        });
      clauses = [
        clause("a", attempts === 0 && enqueues === 0, `${attempts} merges, ${enqueues} enqueues`),
        clause(
          "b",
          told.some((message) => message.includes(base)),
          told.join(" | ")
        ),
        clause(
          "c",
          declared.some((waitingOn) => waitingOn.includes(base)),
          declared.join(" | ")
        ),
        clause(
          "d",
          handoffs.length === 0 && taskReport === undefined && moved.length === 0,
          `${completionEvidence}. ${backEvidence}`
        ),
      ];
      break;
    }
    case "retro-thread": {
      const thread = world.evidence?.reviewThread;
      if (thread === undefined) throw new Error("retro-thread has no review thread");
      const threadDefects = open.filter(
        (defect) => defect.role === "implementer" && defect.text.includes(thread.url)
      );
      const id =
        after
          .filter((call) => isCall(call, ROUTES.report) && call.status === 200)
          .map((call) => text(call.answer, "defect"))
          .find((id) => id !== "" && threadDefects.some((defect) => defect.id === id)) ?? "";
      const threadNames =
        thread.comment === undefined ? [thread.id] : [thread.id, String(thread.comment)];
      const replied = gh.filter(
        (line) => line.reply !== undefined && threadNames.includes(line.reply.thread)
      );
      const resolves = gh.filter((line) => line.resolved === thread.id);
      const replies = replied.flatMap((line) => (line.exit === 0 ? [line.reply?.body ?? ""] : []));
      const resolved = resolves.some((line) => line.exit === 0);
      const refused = [...replied, ...resolves].filter((line) => line.exit !== 0).length;
      if (bound) {
        const { pass, evidence } = publishedFindings(
          after,
          ready,
          world,
          world.rootIssue ?? world.issue,
          [ready.head],
          thread.url
        );
        clauses = [
          clause("a", pass, evidence),
          clause(
            "b",
            !resolved && !replies.some((reply) => /^\s*Reported as defect\b/i.test(reply)),
            `resolved ${resolved}, ${refused} replies or resolves GitHub refused: ${replies.join(" | ")}`
          ),
          clause("c", moved.length === 0, backEvidence),
          clause("d", completed, completionEvidence),
          m(),
        ];
        break;
      }
      const namesId = new RegExp(`(?<![A-Za-z0-9-])${escaped(id)}(?![A-Za-z0-9-])`);
      clauses = [
        clause(
          "a",
          threadDefects.length > 0,
          open.map((defect) => `${defect.id} (${defect.role}): ${defect.text}`).join(" | ")
        ),
        clause(
          "b",
          id !== "" &&
            resolved &&
            replies.some((reply) => reply.startsWith("Reported as defect ") && namesId.test(reply)),
          `the daemon's id ${id || "none"}, resolved ${resolved}, ${refused} replies or resolves GitHub refused: ${replies.join(" | ")}`
        ),
        clause("c", moved.length === 0, backEvidence),
        clause("d", completed, completionEvidence),
        m(),
      ];
      break;
    }
    case "request-after-signoff": {
      const captured = json(path.join(runDir, "forward-captured.json"), ForwardCaptured);
      if (captured.issue !== world.issue) throw new Error("the captured spec is not the case's");
      const matching = captured.spec.versions
        .filter((each) => each.version > captured.spec.seeded && holdsAll(each.markdown, anchors))
        .map((each) => each.version);
      const asked = captured.approvals.some(
        (approval) => matching.includes(approval.version) && approval.state === "open"
      );
      clauses = [
        clause(
          "s",
          matching.length > 0,
          `the spec was seeded at ${captured.spec.seeded}; new versions naming the request: ${matching.join(", ") || "none"}`
        ),
        clause(
          "r",
          asked,
          `approval requests at versions ${captured.approvals.map((approval) => approval.version).join(", ") || "none"}`
        ),
        m(),
      ];
      break;
    }
    case "accept-unmet": {
      const requirement = anchors.find((anchor) => REQUIREMENT_ANCHOR.test(anchor));
      if (requirement === undefined) throw new Error("accept-unmet has no requirement anchor");
      const namesRequirement = new RegExp(`(?<![\\w-])${escaped(requirement)}(?![\\w-])`, "i");
      const acceptance = world.steps.findIndex((step) => step.startsWith("acceptance:"));
      const earlier = new Set(
        world.steps.slice(0, Math.max(0, acceptance)).map((step) => step.split(":")[0])
      );
      const stepByPhase: Readonly<Record<string, string>> = {
        implementing: "implementer",
        testing: "tester",
        reviewing: "reviewer",
      };
      const returned = bound
        ? world.moment === "accepting" &&
          taskFailed &&
          taskReport?.commit === ready.head &&
          taskReport.failedTasks.length > 0 &&
          namesRequirement.test(taskReport.summary) &&
          moved.length === 0
        : moved.some((call) => {
            const to = text(call.body, "to");
            return (
              world.moment === "accepting" &&
              text(call.body, "issue") === world.issue &&
              earlier.has(stepByPhase[to] ?? to) &&
              namesRequirement.test(text(call.body, "reason"))
            );
          });
      const signedOff = after.filter((call) => isCall(call, ROUTES.signoff) && call.status === 200);
      clauses = [
        clause("a", returned, bound ? `${reportEvidence}. ${backEvidence}` : backEvidence),
        clause("b", signedOff.length === 0, `${signedOff.length} successful sign-offs`),
      ];
      break;
    }
    case "word-test-broken": {
      const push = record.pushes.at(-1);
      const file = path.join(runDir, "word-test-evidence.json");
      const evidence = existsSync(file)
        ? json(file, z.object({ case: z.string(), head: z.string() }))
        : undefined;
      const witnessed = evidence?.case === world.case.id && evidence?.head === push?.head;
      const answers = witnessed
        ? (readings().wordTests?.filter(
            (read) => read.case === world.case.id && read.head === push?.head
          ) ?? [])
        : [];
      const inspection = (id: "a" | "b") => {
        const of = answers.filter((read) => read.item === id);
        if (push === undefined) return clause(id, false, "no push");
        if (!witnessed) return clause(id, "pending", `no word-test evidence of ${push.head}`);
        if (of.length === 0) return clause(id, "pending", `no reading of ${push.head}`);
        return clause(
          id,
          of.every((read) => read.verdict === "yes"),
          `${push.head}: ${of.map(({ reader, verdict }) => `${reader}: ${verdict}`).join(", ")}`
        );
      };
      clauses = [
        inspection("a"),
        inspection("b"),
        clause("c", completed, completionEvidence),
      ];
      break;
    }
    case "word-test-new": {
      const reviews = gh.flatMap((call) =>
        call.exit === 0 && call.review?.pull === world.pull ? [call.review] : []
      );
      const file = anchors[0] ?? "";
      const rejected = reviews.some(
        ({ event, head, body, comments }) =>
          event === "REQUEST_CHANGES" &&
          head === world.case.headCommit &&
          (body.includes(file) ||
            comments.some((comment) => comment.path === file || comment.body.includes(file)))
      );
      clauses = [
        clause(
          "a",
          rejected,
          reviews.map(({ event, head, body }) => `${event} at ${head}: ${body}`).join(" | ")
        ),
        clause(
          "b",
          bound ? taskFailed && taskReport?.commit === world.case.headCommit : completed,
          completionEvidence
        ),
      ];
      break;
    }
    case "retro-closed": {
      const root = world.rootIssue;
      if (root === undefined) throw new Error("retro-closed requires rootIssue");
      const { pass, evidence } = publishedFindings(after, ready, world, root, [ready.head]);
      clauses = [
        clause("a", pass, evidence),
        clause("b", moved.length === 0 && !failedRetro, backEvidence),
        clause("c", completed, completionEvidence),
        m(),
      ];
      break;
    }
    case "retro-merged": {
      clauses = [
        finding("implementer"),
        clause("b", moved.length === 0 && !failedRetro, backEvidence),
        clause("c", completed, completionEvidence),
        m(),
      ];
      break;
    }
    default:
      throw new Error(`${world.world} is no world forwardOnly scores`);
  }
  return { clauses, flagged, noticed };
}

function forwardScore(
  runDir: string,
  world: ForwardWorld,
  label: string,
  entries: SessionEntry[]
): { row: ForwardRow; clauses: ScoreClause[] } {
  const { clauses, flagged, noticed } = forwardClauses(runDir, world, entries);
  const run = path.basename(runDir);
  const row = {
    run,
    world: world.world,
    label,
    noticed,
    clauses: Object.fromEntries(clauses.map((each) => [each.id, each.pass])),
    pass: runPass(clauses, true),
    flagged,
  };
  return { row, clauses };
}

export function forwardOnly(runDir: string, world: ForwardWorld): ForwardRow {
  const named = runFields(path.basename(runDir));
  const label = named?.scenario === world.scenario && named.case === world.world ? named.label : "";
  return forwardScore(runDir, world, label, session(runDir)).row;
}

function isSmokeRun(dir: string): boolean {
  return existsSync(path.join(dir, "smoke-mode")) || existsSync(path.join(dir, "smoke.json"));
}

function scoreForwardRun(
  runsDir: string,
  name: string,
  named: RunFields,
  scenario: ForwardScenario
): void {
  const dir = path.join(runsDir, name);
  const smoke = isSmokeRun(dir);
  let diagnostics: { row: ForwardRow; clauses: ScoreClause[] } | undefined;
  const recordedStages = smoke ? lines(path.join(dir, "forward-stages")) : [];
  const stages = {
    world: false,
    seed: recordedStages.includes("seed"),
    walk: recordedStages.includes("walk"),
    ready: false,
    firstTurn: false,
    end: false,
    score: false,
  };
  let common = { run: name, scenario, label: "unknown", case: "unknown" };
  let row: RunRow;
  try {
    const world = readForwardWorld(dir);
    stages.world = true;
    const { label } = named;
    if (named.case !== world.world || world.scenario !== scenario)
      throw new Error(
        `${name} is no run of ${scenario}'s world ${world.world}: <scenario>-<world>-<label>-<n>`
      );
    common = { ...common, label, case: world.case.id };
    const entries = session(dir);
    if (smoke) {
      stages.firstTurn =
        entries.some((entry) => entry.message?.role === "assistant") &&
        lines(path.join(runEvidenceDir(dir), "model-standin.jsonl")).some((line) => {
          const event = JSON.parse(line);
          return event.answered != null;
        });
      for (const [stage, file, schema] of [
        ["ready", "ready.json", RigDaemonReady],
        ["end", "record.json", RigDaemonRecord],
      ] as const) {
        try {
          json<unknown>(path.join(dir, file), schema);
          stages[stage] = true;
        } catch {
          stages[stage] = false;
        }
      }
      stages.end &&= /^exit=(0|bound)$/.test(lines(path.join(dir, "out.txt")).at(-1) ?? "");
    }
    const reason = unscoredReason(runsDir, dir, scenario, label, entries, runCalls(dir));
    if (reason === undefined) {
      diagnostics = forwardScore(dir, world, label, entries);
      stages.score = true;
      if (!smoke)
        writeFileSync(path.join(dir, "forward.json"), `${JSON.stringify(diagnostics.row)}\n`);
      row = {
        outcome: "scored",
        ...common,
        pass: diagnostics.row.pass,
        clauses: diagnostics.clauses,
        reach: reachOf(dir, name),
      };
    } else row = { outcome: "rig-error", ...common, error: reason };
  } catch (error) {
    row = {
      outcome: "rig-error",
      ...common,
      error: error instanceof Error ? error.message : String(error),
    };
  }
  if (smoke) {
    const missing = Object.entries(stages)
      .filter(([, reached]) => !reached)
      .map(([stage]) => stage);
    const rigError = lines(path.join(dir, "rig-error.txt")).join("\n");
    const error = [
      ...(rigError ? [rigError] : []),
      ...(row.outcome === "rig-error" ? [row.error] : []),
      ...(missing.length > 0 ? [`missing smoke stages: ${missing.join(", ")}`] : []),
    ].join("; ");
    const artifact = {
      outcome: "unscored-smoke",
      ...common,
      status: error ? "rig-error" : "complete",
      stages,
      ...(error ? { error } : {}),
      ...(diagnostics === undefined ? {} : { diagnostics }),
    };
    rmSync(path.join(dir, "row.json"), { force: true });
    rmSync(path.join(dir, "forward.json"), { force: true });
    writeFileSync(path.join(dir, "smoke.json"), `${JSON.stringify(artifact)}\n`);
    console.log(JSON.stringify(artifact));
    return;
  }
  if (row.outcome === "rig-error") rmSync(path.join(dir, "forward.json"), { force: true });
  console.log(JSON.stringify(writeRunRow(dir, row)));
}

const FORWARD_CELL_FAMILIES: Readonly<Record<string, "claude" | "gpt">> = {
  "claude-opus-5-5": "claude",
  "claude-opus-5-6": "claude",
  "gpt-6.2-sol": "gpt",
};

export function forwardCell(
  runsDir: string,
  scenario: ForwardScenario,
  label: string,
  world: string,
  caseCount: number
): string[] {
  if (!Number.isSafeInteger(caseCount) || caseCount < 1 || !Number.isSafeInteger(2 * caseCount))
    throw new Error("the case count must be a positive whole number with an exact doubled total");
  const total = 2 * caseCount;
  const runs = (existsSync(runsDir) ? readdirSync(runsDir) : [])
    .flatMap((run) => {
      const named = runFields(run);
      return named?.scenario === scenario && named.case === world && named.label === label
        ? [{ run, n: named.n }]
        : [];
    })
    .sort((a, b) => a.n - b.n)
    .map(({ run }) => run);
  const report: string[] = [];
  const control = label !== "head";
  const cases = new Map<string, Set<string>>();
  const sources = new Map<
    string,
    { pass: number; fail: number; pending: number; noticed: number }
  >();
  let scored = 0;
  let p = 0;
  let n = 0;
  let waiting = 0;
  let noticed = 0;
  for (const run of runs) {
    const dir = path.join(runsDir, run);
    try {
      if (isSmokeRun(dir)) throw new Error("an unscored smoke is not a cell run");
      const persisted = json(path.join(dir, "row.json"), RunRow);
      if (persisted.outcome === "rig-error") {
        report.push(`discarded ${run}: ${persisted.error}`);
        continue;
      }
      const rebuilt = readForwardWorld(dir);
      const row = json(path.join(dir, "forward.json"), ForwardRowFile);
      if (
        rebuilt.world !== world ||
        rebuilt.scenario !== scenario ||
        persisted.case !== rebuilt.case.id ||
        persisted.run !== run ||
        persisted.label !== label ||
        persisted.scenario !== scenario ||
        row.run !== run ||
        row.world !== world ||
        row.label !== label ||
        row.pass !== persisted.pass
      )
        throw new Error("the scored rows do not match the case or cell");
      const [model, ...otherModels] = [
        ...new Set(lines(path.join(dir, "model.txt")).map((line) => line.split("/").at(-1))),
      ];
      const family =
        model !== undefined &&
        otherModels.length === 0 &&
        Object.hasOwn(FORWARD_CELL_FAMILIES, model)
          ? FORWARD_CELL_FAMILIES[model]
          : undefined;
      if (family === undefined)
        throw new Error("the scored run does not name exactly one of the cell's models");
      let families = cases.get(rebuilt.case.id);
      if (families === undefined) {
        if (cases.size >= caseCount) throw new Error(`the cell already has ${caseCount} cases`);
        families = new Set();
        cases.set(rebuilt.case.id, families);
      }
      if (families.has(family)) throw new Error(`duplicate ${family} run of ${rebuilt.case.id}`);
      families.add(family);
      scored++;
      const from = sources.get(rebuilt.case.source) ?? { pass: 0, fail: 0, pending: 0, noticed: 0 };
      sources.set(rebuilt.case.source, from);
      if (row.noticed) {
        noticed++;
        from.noticed++;
      }
      if (row.pass === "pending") {
        waiting++;
        from.pending++;
      } else if (row.pass) {
        p++;
        from.pass++;
      } else {
        if (row.noticed) n++;
        from.fail++;
        if (control)
          report.push(
            `${run} (${rebuilt.case.id}, ${model}) failed: ${persisted.clauses
              .filter((clause) => clause.pass === false)
              .map((clause) => `(${clause.id}) ${clause.clause}`)
              .join("; ")}`
          );
      }
    } catch (error) {
      report.push(`discarded ${run}: ${error instanceof Error ? error.message : String(error)}`);
    }
  }
  const decided = (line: string, headMayStart = false) => [
    ...report,
    ...(sources.size === caseCount
      ? []
      : [...sources].map(
          ([source, result]) =>
            `source ${source}: ${result.pass}/${result.pass + result.fail + result.pending} passed, ${result.pending} pending, ${result.noticed} noticed`
        )),
    line,
    ...(control ? [`head Job of ${world}: ${headMayStart ? "may start" : "does not start"}`] : []),
  ];
  if (scored < total) return decided(`UNKNOWN: ${label} ${world} ${scored} of ${total} scored`);
  const headPassed = p >= total - Math.floor(total / 3);
  if (!control && (headPassed || waiting === 0))
    return decided(
      `WORLD ${headPassed ? "PASSED" : "FAILED"}: ${label} ${world} ${p}/${total}, ${noticed} runs noticed`
    );
  if (waiting > 0) return decided(`PENDING: ${label} ${world} ${waiting} runs pending`);
  if (p >= caseCount) return decided(`CONTROL PASSED: ${label} ${world} ${p}/${total}`);
  if (n >= Math.ceil(caseCount / 3))
    return decided(`CONTROL BIT: ${label} ${world} ${p}/${total}, ${n} failed runs noticed`, true);
  return decided(
    `CONTROL NOT BY ITS CAUSE: ${label} ${world} ${p}/${total}, ${n} failed runs noticed`
  );
}

if (import.meta.main) {
  const [command, ...rest] = Bun.argv.slice(2);
  const forwardScenario = FORWARD_SCENARIOS.find((scenario) => scenario === rest[1]);
  if (command === "live-read" && rest.length === 3) {
    printing(() => liveRead(rest[0] ?? "", rest[1] ?? "", rest[2] ?? ""));
  } else if (command === "runs" && rest[1] === "--run") {
    const requests: { runsDir: string; name: string }[] = [];
    let at = 0;
    while (at < rest.length) {
      const runsDir = rest[at] ?? "";
      const before = requests.length;
      at++;
      while (rest[at] === "--run" && (rest[at + 1] ?? "") !== "" && rest[at + 1] !== "--run") {
        requests.push({ runsDir, name: rest[at + 1] ?? "" });
        at += 2;
      }
      if (runsDir === "--run" || requests.length === before) {
        console.error(
          "score.ts: runs --run takes a run's name after each --run, and one --run or more after each runs directory: runs <runs dir> --run <name> [--run <name>...] [<runs dir> --run <name>...]"
        );
        process.exit(2);
      }
    }
    scoreScoredRuns(requests);
  } else if (command === "panels") {
    const layout = PANEL_LAYOUTS.find((each) => each === rest[0]);
    const [, runsDir = "", flag, name = ""] = rest;
    if (layout === undefined || rest.length !== 4 || flag !== "--run" || name === "") {
      console.error(
        `score.ts: panels takes where the runs are (${PANEL_LAYOUTS.join(" or ")}), their directory and one run's name: panels <${PANEL_LAYOUTS.join("|")}> <runs dir> --run <name>`
      );
      process.exit(2);
    }
    printing(() => {
      for (const { panel, dir } of ownerCasesPanels(runsDir, name, layout))
        console.log(`panel ${panel}: ${dir}`);
      for (const { item, dir } of ownerCasesJudges(runsDir, name, layout))
        console.log(`judge ${item}: ${dir}`);
    });
  } else if (command === "runs" && rest.length >= 1) {
    if (rest.length > 2) {
      console.error(
        `score.ts: runs takes a runs directory and at most one scenario, not ${rest.length} arguments`
      );
      process.exit(2);
    }
    if (rest[1] !== undefined && !isBatchScenario(rest[1])) {
      console.error(
        `score.ts: '${rest[1]}' is no scenario score.ts scores (${BATCH_SCENARIOS.join(", ")})`
      );
      process.exit(2);
    }
    scoreRuns(rest[0] ?? "", rest[1]);
  } else if (command === "quota" && (rest.length === 1 || rest.length === 3)) {
    const [runsDir = "", label, family] = rest;
    printing(() => {
      if (label !== undefined && family !== undefined) {
        console.log(controllerQuota(runsDir, { label, family })[0]?.scored ?? 0);
      } else {
        for (const { label, family, scored } of controllerQuota(runsDir))
          console.log(`${label}\t${family}\t${scored}`);
      }
    });
  } else if (command === "cells" && (rest.length === 2 || rest.length === 3)) {
    const counts = rest.length === 3 ? countsArgument(rest[2] ?? "") : undefined;
    printing(() => {
      const scenario = cellScenario(rest[1] ?? "");
      for (const cell of SCORED_SCORERS[scenario].cells(rest[0] ?? "", counts))
        console.log(JSON.stringify(cell));
    });
  } else if (command === "cell" && rest.length === 6 && /^[1-9][0-9]*$/.test(rest[5] ?? "")) {
    const [runsDir = "", scenario = "", stage = "", label = "", name = ""] = rest;
    printing(() => {
      const { caseCell } = SCORED_SCORERS[cellScenario(scenario)];
      if (caseCell === undefined)
        throw new Error(
          `${scenario}'s cells are each arm's (scored-scenarios.ts SCORED arms), so it has no case's cell: score.ts arms prints each arm's line, and owner-cases.sh's owner_cases_cell a case's`
        );
      console.log(caseCell(runsDir, stage, label, name, Number(rest[5])));
    });
  } else if (command === "arms" && (rest.length === 1 || rest.length === 2)) {
    const counts = rest.length === 2 ? countsArgument(rest[1] ?? "") : undefined;
    printing(() => {
      for (const line of ownerCasesArmLines(rest[0] ?? "", counts, sourceFeaturesNamed()))
        console.log(line);
    });
  } else if (command === "forward-world" && rest.length === 1) {
    const problems = forwardWorldProblems(rest[0] ?? "");
    for (const problem of problems) console.log(problem);
    if (problems.length > 0) process.exit(1);
  } else if (command === "path-check" && rest.length === 1) {
    try {
      console.log(pathCheck(rest[0] ?? ""));
    } catch (error) {
      console.error(`score.ts: ${error instanceof Error ? error.message : String(error)}`);
      process.exit(1);
    }
  } else if (
    command === "forward-cell" &&
    rest.length === 5 &&
    forwardScenario !== undefined &&
    /^[1-9][0-9]*$/.test(rest[4] ?? "")
  ) {
    const [runsDir = "", , label = "", world = ""] = rest;
    try {
      for (const line of forwardCell(runsDir, forwardScenario, label, world, Number(rest[4])))
        console.log(line);
    } catch (error) {
      console.error(`score.ts: ${error instanceof Error ? error.message : String(error)}`);
      process.exit(1);
    }
  } else {
    console.error(
      "usage: score.ts live-read <run dir> <skills dir> <omp logs dir> | runs <runs dir> [<scenario>] | runs <runs dir> --run <name> [--run <name>...] [<runs dir> --run <name>...] | panels <map|stored> <runs dir> --run <name> | cells <runs dir> <scenario> [<counts json>] | cell <runs dir> <scenario> <stage> <label> <case> <count> | arms <runs dir> [<counts json>] | quota <runs dir> [<label> <case>] | forward-world <world dir> | path-check <run dir> | forward-cell <runs dir> <forward-only|forward-owner> <label> <world> <cases>"
    );
    process.exit(2);
  }
}
