import type { AgentStreamPlanEntry } from "@legion/contracts/agent-stream";
import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamDiffFile,
  type AgentStreamDiffHunk,
  type AgentStreamDiffLine,
  type AgentStreamToolCallView,
  type AgentStreamToolKind,
  type AgentStreamToolResultView,
  capAgentStreamDiff,
  capAgentStreamList,
  capAgentStreamToolText,
} from "@legion/contracts/agent-stream-tools";
import {
  type AgentStreamToolDescriber,
  type AgentStreamToolOutcome,
  agentStreamPlanUpdate,
} from "@legion/pi-shared/agent-stream-tools";
import { grownFold } from "@legion/pi-shared/grown-fold";
import { readOnce } from "@legion/pi-shared/read-once";
import { logger } from "@oh-my-pi/pi-utils";
import { structuredPatch } from "diff";
import { latestPlan } from "./agent-stream-work";
import { resultEnds, runningWork } from "./omp-job-ends";
import { fields } from "./transcript-messages";

type FormReader = (html: string) => AgentStreamToolCallView | undefined;

export type FormReaderLoad = () => { readonly askFormView?: unknown };

// The reader is a file of its own, beside this module and beside the packed bundle, so that the
// HTML parser loads at the first ask call and not at start.
const FORM_READER = "./ask-form-question";
const loadFormReader: FormReaderLoad = () => require(FORM_READER);
const formReaders = new WeakMap<FormReaderLoad, FormReader | undefined>();

function formReaderFrom(load: FormReaderLoad): FormReader | undefined {
  if (formReaders.has(load)) return formReaders.get(load);
  let reader: FormReader | undefined;
  try {
    const loaded = load();
    if (typeof loaded.askFormView !== "function") {
      throw new Error("the module exports no askFormView");
    }
    reader = loaded.askFormView as FormReader;
  } catch (error) {
    logger.warn(
      "envoy: the ask form reader did not load; ask calls go out without their question",
      {
        error: error instanceof Error ? error.message : String(error),
        location: FORM_READER,
      }
    );
  }
  formReaders.set(load, reader);
  return reader;
}

const KINDS: Readonly<Record<string, AgentStreamToolKind>> = {
  ask: "question",
  ast_edit: "edit",
  ast_grep: "search",
  bash: "execute",
  edit: "edit",
  eval: "execute",
  find: "search",
  glob: "search",
  grep: "search",
  read: "read",
  task: "subagent",
  todo: "plan",
  web_search: "fetch",
  write: "edit",
};

const WEB_URL = /^https?:\/\//i;
const INTERNAL_URL = /^[a-z][a-z0-9+.-]*:\/\//i;

function text(value: unknown): string | undefined {
  return typeof value === "string" && value.trim() !== "" ? value : undefined;
}

function firstLine(value: string): string {
  return value.trim().split("\n", 1)[0] ?? "";
}

const HASHLINE_TAG = /#[0-9A-Fa-f]{4}$/;
const PATCH_HEADER = /^\*\*\* (?:Edit|Update|Add|Delete) File: (.+?)(?: all)?$/;
const HASHLINE_HEADER = /^\[(.+)\]$/;

function unwrappedPath(value: string): string {
  const inner = HASHLINE_HEADER.exec(value.trimEnd())?.[1];
  if (inner === undefined) return value;
  const tag = HASHLINE_TAG.exec(inner);
  const path = tag === null ? inner : inner.slice(0, tag.index);
  return path === "" || (tag === null && path.includes("#")) ? value : path;
}

function unquotedPath(value: string): string {
  const trimmed = value.trim();
  if (!trimmed.startsWith('"')) return trimmed;
  try {
    const parsed: unknown = JSON.parse(trimmed);
    return typeof parsed === "string" ? parsed : trimmed;
  } catch {
    return trimmed;
  }
}

function inputPath(input: string): string | undefined {
  for (const raw of input.split("\n")) {
    const line = raw.trim();
    const patched = PATCH_HEADER.exec(line)?.[1];
    if (patched !== undefined) return text(unquotedPath(patched));
    if (HASHLINE_HEADER.test(line)) {
      const path = unwrappedPath(line);
      if (path !== line) return path;
    }
  }
  return undefined;
}

function editPath(args: Record<string, unknown>): string | undefined {
  const path = text(args.path);
  if (path !== undefined) return unwrappedPath(path);
  if (Array.isArray(args.paths)) return args.paths.map(text).find((each) => each !== undefined);
  const input = text(args.input);
  return input === undefined ? undefined : inputPath(input);
}

export function ompToolKind(name: string, args: unknown): AgentStreamToolKind {
  const given = text(fields(args)?.path);
  const path = given === undefined ? "" : unwrappedPath(given);
  if (name === "read" && WEB_URL.test(path)) return "fetch";
  if (name === "write" && INTERNAL_URL.test(path)) return "other";
  return (Object.hasOwn(KINDS, name) && KINDS[name]) || "other";
}

function subagentView(args: Record<string, unknown>): AgentStreamToolCallView | undefined {
  const items = Array.isArray(args.tasks)
    ? args.tasks
    : text(args.task) === undefined
      ? []
      : [args];
  const tasks = items.flatMap((item) => {
    const task = fields(item);
    const words = text(task?.name) ?? text(task?.description) ?? text(task?.task);
    if (words === undefined) return [];
    const agent = text(task?.agent) ?? text(args.agent);
    return [
      {
        title: capAgentStreamToolText(firstLine(words)),
        ...(agent !== undefined && { agent: capAgentStreamToolText(agent) }),
      },
    ];
  });
  if (tasks.length === 0) return undefined;
  const capped = capAgentStreamList(tasks, AGENT_STREAM_TOOL_LIMITS.tasks);
  return {
    kind: "subagent",
    tasks: capped.items,
    ...(capped.omitted !== undefined && { omitted: capped.omitted }),
  };
}

export function ompCallView(
  name: string,
  raw: unknown,
  formReader = loadFormReader
): AgentStreamToolCallView | undefined {
  const args = fields(raw);
  if (args === undefined) return undefined;
  const path = text(args.path);
  switch (ompToolKind(name, args)) {
    case "execute": {
      const command = text(name === "eval" ? args.code : args.command);
      if (command === undefined) return undefined;
      const cwd = text(args.cwd);
      return {
        command: capAgentStreamToolText(command),
        kind: "execute",
        ...(cwd !== undefined && { cwd: capAgentStreamToolText(cwd) }),
      };
    }
    case "read":
      return path === undefined ? undefined : { kind: "read", path: capAgentStreamToolText(path) };
    case "fetch": {
      if (name === "web_search") {
        const query = text(args.query);
        return query === undefined
          ? undefined
          : { kind: "fetch", query: capAgentStreamToolText(query) };
      }
      return path === undefined ? undefined : { kind: "fetch", url: capAgentStreamToolText(path) };
    }
    case "edit": {
      const edited = editPath(args);
      return edited === undefined
        ? undefined
        : { kind: "edit", path: capAgentStreamToolText(edited) };
    }
    case "search": {
      const query =
        name === "glob" ? path : (text(args.pattern) ?? text(args.pat) ?? text(args.query));
      if (query === undefined) return undefined;
      const scope = name === "glob" ? undefined : path;
      return {
        kind: "search",
        query: capAgentStreamToolText(query),
        ...(scope !== undefined && { path: capAgentStreamToolText(scope) }),
      };
    }
    case "question": {
      const html = text(args.html);
      return html === undefined ? undefined : formReaderFrom(formReader)?.(html);
    }
    case "subagent":
      return subagentView(args);
    case "plan":
      return { kind: "plan" };
    default:
      return undefined;
  }
}

const DIFF_CONTEXT_LINES = 3;
const DIFF_TIMEOUT_MS = 50;
const DIFF_LINE_KINDS: Readonly<Record<string, AgentStreamDiffLine["kind"]>> = {
  " ": "context",
  "+": "added",
  "-": "removed",
};

function replacementHunks(
  before: string,
  after: string,
  timeout: number
): readonly AgentStreamDiffHunk[] | undefined {
  if (timeout <= 0) return undefined;
  const patch = structuredPatch("", "", before, after, undefined, undefined, {
    context: DIFF_CONTEXT_LINES,
    timeout,
  });
  if (patch === undefined) return undefined;
  return patch.hunks.map(({ lines, newStart, oldStart }) => ({
    lines: lines.flatMap((line) => {
      const kind = DIFF_LINE_KINDS[line.charAt(0)];
      return kind === undefined ? [] : [{ kind, text: line.slice(1) }];
    }),
    newStart,
    oldStart,
  }));
}

const NUMBERED_ROW = /^([+\- ])\s*(\d+)\|(.*)$/;

function numberedHunks(listing: string): readonly AgentStreamDiffHunk[] {
  const hunks: AgentStreamDiffHunk[] = [];
  let lines: AgentStreamDiffLine[] | undefined;
  let offset = 0;
  let nextOld = 0;
  let nextNew = 0;
  for (const row of listing.split("\n")) {
    const match = NUMBERED_ROW.exec(row);
    const kind = match === null ? undefined : DIFF_LINE_KINDS[match[1] ?? ""];
    if (match === null || kind === undefined) {
      lines = undefined;
      continue;
    }
    const number = Number(match[2]);
    const added = kind === "added";
    if (lines === undefined || number !== (added ? nextNew : nextOld)) {
      nextOld = added ? number - offset : number;
      nextNew = added ? number : number + offset;
      lines = [];
      hunks.push({ lines, newStart: nextNew, oldStart: nextOld });
    }
    lines.push({ kind, text: match[3] ?? "" });
    if (kind !== "added") nextOld += 1;
    if (kind !== "removed") nextNew += 1;
    offset += added ? 1 : kind === "removed" ? -1 : 0;
  }
  return hunks;
}

function shownWhole(hunks: readonly AgentStreamDiffHunk[] | undefined): boolean {
  return (
    hunks?.every(({ lines }) =>
      lines.every(({ text }) => text.length <= AGENT_STREAM_TOOL_LIMITS.lineChars)
    ) ?? false
  );
}

function editedFiles(
  details: Record<string, unknown>,
  deadline: number,
  now: () => number
): AgentStreamDiffFile[] | undefined {
  const entries = Array.isArray(details.perFileResults) ? details.perFileResults : [details];
  const files: AgentStreamDiffFile[] = [];
  for (const raw of entries) {
    const entry = fields(raw);
    const path = text(entry?.path);
    if (entry === undefined || path === undefined || entry.isError === true) continue;
    const before = typeof entry.oldText === "string" ? entry.oldText : undefined;
    const after = typeof entry.newText === "string" ? entry.newText : undefined;
    const hunks =
      before !== undefined || after !== undefined
        ? replacementHunks(before ?? "", after ?? "", deadline - now())
        : typeof entry.diff === "string"
          ? numberedHunks(entry.diff)
          : [];
    if (!shownWhole(hunks)) return undefined;
    if (hunks !== undefined && hunks.length > 0) files.push({ hunks, path });
  }
  return files;
}

function planOfPhases(phases: readonly unknown[]): readonly AgentStreamPlanEntry[] {
  return latestPlan([
    { message: { details: { phases }, role: "toolResult", toolName: "todo" }, type: "message" },
  ]).plan;
}

const planSnapshot = readOnce(
  (raw: object): { readonly plan: readonly AgentStreamPlanEntry[] } | undefined => {
    const entry = fields(raw);
    let phases: unknown;
    if (entry?.type === "custom" && entry.customType === "user_todo_edit") {
      phases = fields(entry.data)?.phases;
    } else {
      const message = entry?.type === "message" ? fields(entry.message) : undefined;
      if (message?.role !== "toolResult" || message.toolName !== "todo" || message.isError) {
        return undefined;
      }
      const details = fields(message.details);
      if (details?.op === "view") return undefined;
      phases = details?.phases;
    }
    return Array.isArray(phases) ? { plan: planOfPhases(phases) } : undefined;
  }
);

interface PlansBefore {
  readonly before: Map<string, readonly AgentStreamPlanEntry[]>;
  plan: readonly AgentStreamPlanEntry[];
}

const plansBefore = grownFold<PlansBefore>(
  () => ({ before: new Map(), plan: [] }),
  (plans, raw) => {
    if (typeof raw !== "object" || raw === null) return;
    const message = fields(fields(raw)?.message);
    const toolCallId = message?.role === "toolResult" ? text(message.toolCallId) : undefined;
    if (toolCallId !== undefined) plans.before.set(toolCallId, plans.plan);
    const snapshot = planSnapshot(raw);
    if (snapshot !== undefined) plans.plan = snapshot.plan;
  }
);

function planBefore(branch: readonly unknown[], toolCallId: string) {
  const plans = plansBefore(branch);
  return plans.before.get(toolCallId) ?? plans.plan;
}

export function ompResultView(
  outcome: AgentStreamToolOutcome,
  branch: () => readonly unknown[] | undefined,
  now: () => number = Date.now
): AgentStreamToolResultView | undefined {
  const details = fields(outcome.details);
  if (details === undefined) return undefined;
  switch (ompToolKind(outcome.toolName, undefined)) {
    case "execute": {
      const exitCode =
        outcome.toolName === "eval" && Array.isArray(details.cells)
          ? details.cells.map((cell) => fields(cell)?.exitCode).findLast(Number.isSafeInteger)
          : details.exitCode;
      return Number.isSafeInteger(exitCode) && typeof exitCode === "number"
        ? { exitCode, kind: "execute" }
        : undefined;
    }
    case "edit": {
      const files = editedFiles(details, now() + DIFF_TIMEOUT_MS, now);
      const diff = files === undefined ? undefined : capAgentStreamDiff(files);
      return diff === undefined ? undefined : { diff, kind: "edit" };
    }
    case "plan": {
      if (outcome.isError || details.op === "view") return undefined;
      const after = Array.isArray(details.phases) ? planOfPhases(details.phases) : [];
      const held = branch();
      if (held === undefined) {
        const { plan } = agentStreamPlanUpdate(after, after);
        return { kind: "plan", plan };
      }
      return agentStreamPlanUpdate(planBefore(held, outcome.toolCallId), after);
    }
    default:
      return undefined;
  }
}

const recordedStart = readOnce(
  (raw: object): { readonly toolCallId: string; readonly at: number } | undefined => {
    const entry = fields(raw);
    if (entry?.type !== "custom" || entry.customType !== "tool_execution_start") return undefined;
    const data = fields(entry.data);
    const toolCallId = text(data?.toolCallId);
    const stamp = text(data?.startedAt) ?? text(entry.timestamp);
    const at = stamp === undefined ? Number.NaN : Date.parse(stamp);
    return toolCallId === undefined || !Number.isFinite(at) ? undefined : { at, toolCallId };
  }
);

const recordedStarts = grownFold<Map<string, number>>(
  () => new Map(),
  (starts, raw) => {
    const start = typeof raw === "object" && raw !== null ? recordedStart(raw) : undefined;
    if (start !== undefined && !starts.has(start.toolCallId)) {
      starts.set(start.toolCallId, start.at);
    }
  }
);

export async function readToolStartsAhead(entries: readonly unknown[]): Promise<void> {
  await recordedStarts.advance(entries);
}

export function ompToolDescriber(deps: {
  readonly branch: () => readonly unknown[] | undefined;
  readonly now?: () => number;
  readonly formReader?: FormReaderLoad;
}): AgentStreamToolDescriber {
  const now = deps.now ?? Date.now;
  let held: { readonly branch: readonly unknown[] | undefined } | undefined;
  const branch = () => {
    if (held === undefined) {
      held = { branch: deps.branch() };
      queueMicrotask(() => {
        held = undefined;
      });
    }
    return held.branch;
  };
  return {
    call: ({ arguments: args, name }) => {
      const view = ompCallView(name, args, deps.formReader);
      return {
        kind: ompToolKind(name, args),
        ...(view !== undefined && { view }),
      };
    },
    result: (outcome) => {
      const details = fields(outcome.details);
      if (details?.__synthetic === true && details.executed === false) {
        return { status: "incomplete" };
      }
      const view = ompResultView(outcome, branch, now);
      return view === undefined ? {} : { view };
    },
    work: ({ details, timestamp, toolName }) => ({
      ends: resultEnds(toolName, details, timestamp),
      work: runningWork(details),
    }),
    started: (toolCallId) => {
      const entries = branch();
      return entries === undefined ? undefined : recordedStarts(entries).get(toolCallId);
    },
  };
}
