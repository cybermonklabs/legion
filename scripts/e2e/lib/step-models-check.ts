import { readFileSync } from "node:fs";
import { dirname, isAbsolute, resolve } from "node:path";

export type Harness = "omp" | "claude";

export interface Response {
  model: string;
  time: string;
  at: bigint;
  counts: boolean;
  completes: boolean;
}

const COMPLETION_OPS: readonly unknown[] = ["handoff_complete", "sign_off"];

function holdsCompletion(content: unknown, type: string, tool: string, field: string): boolean {
  if (!Array.isArray(content)) return false;
  return content.some((value) => {
    const block = object(value);
    return (
      block !== null &&
      block.type === type &&
      block.name === tool &&
      COMPLETION_OPS.includes(object(block[field])?.op)
    );
  });
}

const READ_LINE = "workflow: a step used a read of its agent's calls";

class Unknown extends Error {
  constructor(readonly reasons: string[]) {
    super(reasons.join("\n"));
  }
}

type Json = Record<string, unknown>;

function object(value: unknown): Json | null {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Json)
    : null;
}

function jsonObject(text: string): Json | null {
  try {
    return object(JSON.parse(text));
  } catch {
    return null;
  }
}

function readText(path: string, what: string): string {
  try {
    return readFileSync(path, "utf8");
  } catch (error) {
    throw new Unknown([`cannot read ${what} ${path}: ${(error as Error).message}`]);
  }
}

const INSTANT = /^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d{1,9}))?(Z|[+-]\d{2}:\d{2})$/;

function instant(value: unknown): bigint | null {
  if (typeof value !== "string") return null;
  const match = INSTANT.exec(value);
  if (match === null) return null;
  const milliseconds = Date.parse(`${match[1]}${match[3]}`);
  if (Number.isNaN(milliseconds)) return null;
  return BigInt(milliseconds) * 1_000_000n + BigInt((match[2] ?? "").padEnd(9, "0"));
}

interface Transcript {
  responses: Response[];
  held: Set<string>;
}

function transcriptLines(path: string, what: string): Array<[number, Json]> {
  const lines: Array<[number, Json]> = [];
  const texts = readText(path, what).split("\n");
  for (let index = 0; index < texts.length; index++) {
    if (texts[index].trim() === "") continue;
    const entry = jsonObject(texts[index]);
    if (entry === null) {
      throw new Unknown([`line ${index + 1} of ${what} ${path} is no JSON object`]);
    }
    lines.push([index + 1, entry]);
  }
  return lines;
}

function ompTranscript(path: string): Transcript {
  const what = "the Oh My Pi session";
  const responses: Response[] = [];
  const held = new Set<string>();
  for (const [line, entry] of transcriptLines(path, what)) {
    if (entry.type === "model_change") {
      if (typeof entry.model !== "string") {
        throw new Unknown([
          `line ${line} of ${what} ${path} is a model change that names no model`,
        ]);
      }
      held.add(entry.model);
      continue;
    }
    const message = object(entry.message);
    if (entry.type !== "message" || message === null || message.role !== "assistant") continue;
    const at = instant(entry.timestamp);
    if (typeof message.provider !== "string" || typeof message.model !== "string" || at === null) {
      throw new Unknown([
        `line ${line} of ${what} ${path} is an assistant message with no provider, model or time`,
      ]);
    }
    const model = `${message.provider}/${message.model}`;
    responses.push({
      model,
      time: String(entry.timestamp),
      at,
      counts: message.stopReason !== "error",
      completes: holdsCompletion(message.content, "toolCall", "legion", "arguments"),
    });
    held.add(model);
  }
  return { responses, held };
}

function claudeTranscript(path: string): Transcript {
  const what = "the Claude Code transcript";
  const responses = new Map<string, Response>();
  const held = new Set<string>();
  for (const [line, entry] of transcriptLines(path, what)) {
    if (typeof entry.parent_tool_use_id === "string" || entry.isSidechain === true) continue;
    if (entry.type === "system" && entry.subtype === "init") {
      if (typeof entry.model !== "string") {
        throw new Unknown([`line ${line} of ${what} ${path} is an init line that names no model`]);
      }
      held.add(`anthropic/${entry.model}`);
      continue;
    }
    if (entry.type !== "assistant") continue;
    const message = object(entry.message);
    const at = instant(entry.timestamp);
    if (
      message === null ||
      typeof message.id !== "string" ||
      typeof message.model !== "string" ||
      at === null
    ) {
      throw new Unknown([
        `line ${line} of ${what} ${path} is an assistant line with no id, model or time`,
      ]);
    }
    const model = `anthropic/${message.model}`;
    const seen = responses.get(message.id);
    if (seen !== undefined && seen.model !== model) {
      throw new Unknown([
        `line ${line} of ${what} ${path} gives response ${message.id} the model ${model}, and an earlier line gives it ${seen.model}`,
      ]);
    }
    const completes = holdsCompletion(message.content, "tool_use", "mcp__legion__legion", "input");
    responses.set(message.id, {
      model,
      time: String(entry.timestamp),
      at,
      counts: message.model !== "<synthetic>",
      completes: completes || seen?.completes === true,
    });
    held.add(model);
    if (typeof entry.requestedModel === "string") held.add(`anthropic/${entry.requestedModel}`);
  }
  return { responses: [...responses.values()], held };
}

function transcriptOf(path: string, harness: Harness): Transcript {
  const { responses, held } = harness === "omp" ? ompTranscript(path) : claudeTranscript(path);
  responses.sort((a, b) => (a.at < b.at ? -1 : a.at > b.at ? 1 : 0));
  return { responses, held };
}

function agentTranscript(agent: Agent): Transcript {
  const files = agent.transcripts ?? [agent.transcript];
  const responses: Response[] = [];
  const held = new Set<string>();
  for (const file of files) {
    const one = transcriptOf(file, agent.harness);
    responses.push(...one.responses);
    for (const model of one.held) held.add(model);
  }
  responses.sort((a, b) => (a.at < b.at ? -1 : a.at > b.at ? 1 : 0));
  return { responses, held };
}

function transcriptSessions(path: string, harness: Harness): Set<string> {
  const named = new Set<string>();
  for (const [, entry] of transcriptLines(path, "the transcript")) {
    const held = entry as { sessionId?: unknown; type?: unknown; id?: unknown };
    const id = harness === "omp" ? (held.type === "session" ? held.id : undefined) : held.sessionId;
    if (id !== undefined) named.add(typeof id === "string" ? id : "");
  }
  return named;
}

function transcriptSession(path: string, harness: Harness): string {
  const named = transcriptSessions(path, harness);
  if (named.size !== 1 || named.has("")) {
    throw new Unknown([
      named.size === 0
        ? `the transcript ${path} names no session on any of its lines`
        : `the transcript ${path} names the sessions ${[...named].join(", ")}, want one`,
    ]);
  }
  return [...named][0];
}

function sessionTranscript(agent: Agent, session: string): Transcript | undefined {
  const files = agent.transcripts ?? [agent.transcript];
  if (session === "") return undefined;
  const of = files.filter((file) => transcriptSession(file, agent.harness) === session);
  return of.length === 1 ? transcriptOf(of[0], agent.harness) : undefined;
}

export function transcriptResponses(path: string, harness: Harness): Response[] {
  return transcriptOf(path, harness).responses;
}

export function heldModels(path: string, harness: Harness): Set<string> {
  return transcriptOf(path, harness).held;
}

interface Answer {
  model: string;
  calls: number;
}

interface StepLine {
  issue: string;
  task: string;
  place: number;
  kind: string;
  attempt: string;
  agent: string;
  lastModel: string | null;
  startedAt: bigint | null;
  endedAt: bigint | null;
  result: string;
  setModel: string | null;
  answered: string;
  answers: Answer[] | null;
}

function stepName(step: StepLine): string {
  return `${step.issue} ${step.task} ${step.place} ${step.kind} attempt ${step.attempt}`;
}

const ANSWER = /^(.+?)=([0-9]+)\([0-9]+%\)(,|$)/;

function answersOf(text: string): Answer[] | null | undefined {
  if (text === "unknown" || text === "running") return null;
  if (text === "none") return [];
  const answers: Answer[] = [];
  let rest = text;
  while (rest !== "") {
    const match = ANSWER.exec(rest);
    if (match === null || (match[3] === "," && match[0].length === rest.length)) return undefined;
    answers.push({ model: match[1], calls: Number(match[2]) });
    rest = rest.slice(match[0].length);
  }
  return answers;
}

const RUN_LINE =
  /^(\S+(?: \S+){15})(?: profile [!-~]{1,128})?(?: pr [A-Za-z0-9][A-Za-z0-9_-]{0,38}\/[A-Za-z0-9._-]{1,100}#[1-9][0-9]*)?(?: at (?:-|[0-9a-f]{10})\.\.(?:-|[0-9a-f]{10}))?(?: fix of (?:[^\s"\\\p{Cc}]+|"(?:[^"\\\p{Cc}]|\\["\\/bfnrt]|\\u[0-9a-fA-F]{4})*"))?$/u;

function stepLine(issue: string, line: string): StepLine {
  const text = line.trim();
  const run = RUN_LINE.exec(text);
  if (run === null) {
    const count = text.split(/\s+/).length;
    throw new Unknown([
      count < 16
        ? `a line of ${issue} has ${count} words, not the 16 that name a step's models: ${line}`
        : `a line of ${issue} has words after the 16 that name a step's models that are neither its profile, its pull request, a run's commits nor the check of a fix: ${line}`,
    ]);
  }
  const words = run[1].split(" ");
  const answers = answersOf(words[15]);
  const startedAt = words[9] === "-" ? null : instant(words[9]);
  if (
    words[5] !== "attempt" ||
    words[12] !== "set" ||
    words[14] !== "answered" ||
    !/^[0-9]+$/.test(words[1]) ||
    answers === undefined ||
    (words[9] !== "-" && startedAt === null)
  ) {
    throw new Unknown([`a line of ${issue} is no run of dispatch steps: ${line}`]);
  }
  return {
    issue,
    task: words[0],
    place: Number(words[1]),
    kind: words[2],
    attempt: words[6],
    agent: words[7],
    lastModel: words[8] === "-" ? null : words[8],
    startedAt,
    endedAt: instant(words[10]),
    result: words[11],
    setModel: words[13] === "-" ? null : words[13],
    answered: words[15],
    answers,
  };
}

const variantLine = /^Experiment [a-z0-9-]+: variant [a-z0-9-]+\.$/;

const taskLine = /^task \S+ needs /;

function stepLines(issue: string, path: string): StepLine[] {
  const lines = readText(path, `the steps answer of ${issue}`).split("\n");
  const header = /^(.+): ([0-9]+) steps in [0-9]+ tasks$/.exec(lines[0]);
  if (header === null || header[1] !== issue) {
    throw new Unknown([`the first line of the steps answer is no header of ${issue}: ${lines[0]}`]);
  }
  const steps = lines
    .slice(variantLine.test(lines[1] ?? "") ? 2 : 1)
    .filter((line) => line.trim() !== "" && !taskLine.test(line))
    .map((line) => stepLine(issue, line));
  if (steps.length !== Number(header[2])) {
    throw new Unknown([
      `the header of ${issue} says ${header[2]} records, and ${steps.length} lines of runs follow it`,
    ]);
  }
  return steps;
}

interface Agent {
  harness: Harness;
  transcript: string;
  transcripts?: string[];
  sessions?: string[];
  setModel: string;
  responseWindows?: Array<[bigint, bigint]>;
  issue?: string;
  agentKey?: string;
}

export interface Receipt {
  claim: string;
  model: string;
  id: string;
  at: bigint;
  startedAt: bigint;
}

interface Observation {
  kind: string;
  issue: string;
  task: string;
  claim: string;
  session: string;
  launch: number;
  attempt: string;
  ordinal: number;
  ended: boolean;
  retired: boolean;
  asked: bigint;
  at: bigint;
  status: number;
  why: string;
}

function modelID(model: string): string {
  const at = model.lastIndexOf("/");
  return at === -1 ? model : model.slice(at + 1);
}

function receiptsOf(path: string): Receipt[] {
  const file = readText(path, "the receipts file");
  let parsed: unknown;
  try {
    parsed = JSON.parse(file);
  } catch (error) {
    throw new Unknown([`the receipts file ${path} is no JSON: ${(error as Error).message}`]);
  }
  if (!Array.isArray(parsed)) throw new Unknown([`the receipts file ${path} is no JSON array`]);
  const receipts: Receipt[] = [];
  for (const value of parsed) {
    const held = object(value);
    if (held === null) throw new Unknown([`the receipts file ${path} holds a value that is no object`]);
    if (held.subagent === true || held.side === true) continue;
    const at = instant(held.endedAt);
    const startedAt = instant(held.startedAt);
    if (
      typeof held.claim !== "string" ||
      typeof held.model !== "string" ||
      typeof held.id !== "string" ||
      at === null ||
      startedAt === null
    ) {
      throw new Unknown([`the receipts file ${path} holds a receipt without a claim, a model, an id and its two times`]);
    }
    receipts.push({ claim: held.claim, model: held.model, id: held.id, at, startedAt });
  }
  if (receipts.length === 0) throw new Unknown([`the receipts file ${path} holds no conversation receipt`]);
  return receipts;
}

function observationsOf(path: string): Observation[] {
  const file = readText(path, "the observations file");
  let parsed: unknown;
  try {
    parsed = JSON.parse(file);
  } catch (error) {
    throw new Unknown([`the observations file ${path} is no JSON: ${(error as Error).message}`]);
  }
  if (!Array.isArray(parsed)) throw new Unknown([`the observations file ${path} is no JSON array`]);
  const seen: Observation[] = [];
  for (const value of parsed) {
    const held = object(value);
    const at = held === null ? null : instant(held.answeredAt);
    const asked = held === null ? null : instant(held.askedAt);
    if (
      held === null ||
      at === null ||
      asked === null ||
      typeof held.kind !== "string" ||
      typeof held.claim !== "string"
    ) {
      throw new Unknown([
        `the observations file ${path} holds an observation without a kind, a claim and its two times`,
      ]);
    }
    if (
      held.kind === "launch" &&
      (typeof held.attempt !== "string" ||
        held.attempt === "" ||
        typeof held.launch !== "number" ||
        held.launch < 1 ||
        typeof held.ordinal !== "number" ||
        held.ordinal < 1)
    ) {
      throw new Unknown([
        `the observations file ${path} holds a launch observation without an attempt, a launch number and an ordinal`,
      ]);
    }
    seen.push({
      kind: held.kind,
      issue: typeof held.issue === "string" ? held.issue : "",
      task: typeof held.task === "string" ? held.task : "",
      claim: held.claim,
      session: typeof held.session === "string" ? held.session : "",
      launch: typeof held.launch === "number" ? held.launch : 0,
      attempt: typeof held.attempt === "string" ? held.attempt : "",
      ordinal: typeof held.ordinal === "number" ? held.ordinal : 0,
      ended: held.ended === true,
      retired: held.retired === true,
      asked,
      at,
      status: typeof held.status === "number" ? held.status : 0,
      why: typeof held.why === "string" ? held.why : "",
    });
  }
  if (seen.length === 0) throw new Unknown([`the observations file ${path} holds no observation`]);
  return seen;
}

interface RecordedAttempt {
  id: string;
  session: string;
  launch: number;
}

function recordedKey(step: { issue: string; task: string; kind: string; attempt: string }): string {
  return `${step.issue}|${step.task}|${step.kind}|${step.attempt}`;
}

function recordedAttempts(issue: string, path: string): Map<string, RecordedAttempt> {
  const text = readText(path, "the workflow file");
  const file = jsonObject(text);
  if (file === null) throw new Unknown([`the workflow file ${path} is no JSON object`]);
  if (file.issue !== issue) {
    throw new Unknown([`the workflow file ${path} is of ${String(file.issue)}, not of ${issue}`]);
  }
  const attempts = Array.isArray(file.attempts) ? file.attempts : null;
  if (attempts === null) throw new Unknown([`the workflow file ${path} lists no attempts`]);
  const recorded = new Map<string, RecordedAttempt>();
  for (const value of attempts) {
    const attempt = object(value);
    const held = attempt === null ? null : object(attempt.step);
    if (attempt === null || held === null) continue;
    const launches = Array.isArray(attempt.launches) ? attempt.launches : [];
    const last = object(launches[launches.length - 1]);
    if (
      typeof held.id !== "string" ||
      typeof held.issue !== "string" ||
      typeof held.task !== "string" ||
      typeof held.kind !== "string" ||
      typeof held.attempt !== "number" ||
      typeof held.session !== "string" ||
      held.session === "" ||
      last === null ||
      typeof last.number !== "number"
    ) {
      throw new Unknown([
        `the workflow file ${path} holds an attempt whose record has no id, issue, task, kind, attempt, session and launch`,
      ]);
    }
    const key = recordedKey({
      issue: held.issue,
      task: held.task,
      kind: held.kind,
      attempt: String(held.attempt),
    });
    if (recorded.has(key)) {
      throw new Unknown([`the workflow file ${path} holds two records of ${key}`]);
    }
    recorded.set(key, { id: held.id, session: held.session, launch: last.number });
  }
  if (recorded.size === 0) throw new Unknown([`the workflow file ${path} holds no task record`]);
  return recorded;
}

function agentsOf(path: string): Map<string, Agent> {
  const text = readText(path, "the agents file");
  const file = jsonObject(text);
  if (file === null) throw new Unknown([`the agents file ${path} is no JSON object`]);
  const agents = new Map<string, Agent>();
  for (const [claim, value] of Object.entries(file)) {
    const agent = object(value);
    if (
      agent === null ||
      (agent.harness !== "omp" && agent.harness !== "claude") ||
      typeof agent.transcript !== "string" ||
      agent.transcript === "" ||
      typeof agent.setModel !== "string" ||
      agent.setModel === ""
    ) {
      throw new Unknown([
        `the agents file ${path} does not give ${claim} a harness of omp or claude, a transcript and a setModel`,
      ]);
    }
    let responseWindows: Agent["responseWindows"];
    if (agent.responseWindows !== undefined) {
      if (!Array.isArray(agent.responseWindows) || agent.responseWindows.length === 0) {
        throw new Unknown([`the agents file ${path} has no response windows for ${claim}`]);
      }
      responseWindows = agent.responseWindows.map((range) => {
        if (!Array.isArray(range) || range.length !== 2) {
          throw new Unknown([
            `the agents file ${path} has an invalid response window for ${claim}`,
          ]);
        }
        const [start, end] = range.map(instant);
        if (start === null || end === null || start > end) {
          throw new Unknown([
            `the agents file ${path} has an invalid response window for ${claim}`,
          ]);
        }
        return [start, end];
      });
    }
    const located = (file: string) => (isAbsolute(file) ? file : resolve(dirname(path), file));
    let transcripts: string[] | undefined;
    if (agent.transcripts !== undefined) {
      if (
        !Array.isArray(agent.transcripts) ||
        agent.transcripts.length === 0 ||
        agent.transcripts.some((file) => typeof file !== "string" || file === "")
      ) {
        throw new Unknown([`the agents file ${path} gives ${claim} transcripts that are no list of files`]);
      }
      transcripts = (agent.transcripts as string[]).map(located);
    }
    const sessions =
      Array.isArray(agent.sessions) && agent.sessions.every((value) => typeof value === "string")
        ? (agent.sessions as string[])
        : undefined;
    const files = transcripts ?? [located(agent.transcript)];
    if (sessions !== undefined) {
      if (sessions.length !== files.length) {
        throw new Unknown([
          `the agents file ${path} gives ${claim} ${sessions.length} sessions and ${files.length} transcripts`,
        ]);
      }
      for (const session of sessions) {
        if (sessions.indexOf(session) !== sessions.lastIndexOf(session)) {
          throw new Unknown([`the agents file ${path} names the session ${session} of ${claim} twice`]);
        }
      }
      for (const [at, file] of files.entries()) {
        const named = transcriptSession(file, agent.harness);
        if (named !== sessions[at]) {
          throw new Unknown([
            `the agents file ${path} gives ${claim} the session ${sessions[at]} for ${file}, whose own lines name ${named}`,
          ]);
        }
      }
    }
    agents.set(claim, {
      harness: agent.harness,
      transcript: located(agent.transcript),
      transcripts,
      sessions,
      setModel: agent.setModel,
      responseWindows,
      issue: typeof agent.issue === "string" && agent.issue !== "" ? agent.issue : undefined,
      agentKey: typeof agent.agentKey === "string" && agent.agentKey !== "" ? agent.agentKey : undefined,
    });
  }
  if (agents.size === 0) throw new Unknown([`the agents file ${path} names no claim`]);
  return agents;
}

interface ReadLine {
  issue: string;
  task: string;
  kind: string;
  place: number;
  startedAt: bigint;
  side: "start" | "end";
  claim: string;
  generation: number;
  final: boolean;
  readAt: bigint;
  readTime: string;
  endedBy: string | null;
}

function readLines(path: string, required = true): ReadLine[] {
  const reads: ReadLine[] = [];
  const texts = readText(path, "the daemon log").split("\n");
  for (let index = 0; index < texts.length; index++) {
    const entry = jsonObject(texts[index]);
    if (entry === null && texts[index].includes(READ_LINE)) {
      throw new Unknown([
        `line ${index + 1} of the daemon log ${path} holds "${READ_LINE}" and is no JSON object`,
      ]);
    }
    if (entry === null || entry.msg !== READ_LINE) continue;
    const startedAt = instant(entry.startedAt);
    const readAt = instant(entry.readAt);
    const side = entry.side;
    if (
      typeof entry.issue !== "string" ||
      typeof entry.task !== "string" ||
      typeof entry.kind !== "string" ||
      typeof entry.place !== "number" ||
      startedAt === null ||
      (side !== "start" && side !== "end") ||
      typeof entry.claim !== "string" ||
      typeof entry.generation !== "number" ||
      typeof entry.final !== "boolean" ||
      readAt === null ||
      (side === "end" && typeof entry.endedBy !== "string")
    ) {
      throw new Unknown([
        `line ${index + 1} of the daemon log ${path} is a read line without the keys this check reads`,
      ]);
    }
    reads.push({
      issue: entry.issue,
      task: entry.task,
      kind: entry.kind,
      place: entry.place,
      startedAt,
      side,
      claim: entry.claim,
      generation: entry.generation,
      final: entry.final,
      readAt,
      readTime: String(entry.readAt),
      endedBy: side === "end" ? String(entry.endedBy) : null,
    });
  }
  if (reads.length === 0 && required) {
    throw new Unknown([`the daemon log ${path} holds no line "${READ_LINE}"`]);
  }
  return reads;
}

const SAME_START = 1_000n;

function joinedReads(step: StepLine, reads: ReadLine[]): { starts: ReadLine[]; ends: ReadLine[] } {
  const { startedAt } = step;
  const joined =
    startedAt === null
      ? []
      : reads.filter(
          (read) =>
            read.issue === step.issue &&
            read.task === step.task &&
            read.place === step.place &&
            read.kind === step.kind &&
            read.startedAt - startedAt > -SAME_START &&
            read.startedAt - startedAt < SAME_START
        );
  return {
    starts: joined.filter((read) => read.side === "start"),
    ends: joined.filter((read) => read.side === "end"),
  };
}

const NEAR = 2_000_000_000n;
const TRANSCRIPT_RESOLUTION = 1_000_000n;

function gapsOf(
  at: bigint,
  responses: Response[],
  leftOut: Response | null
): { before: bigint | null; after: bigint | null } {
  let before: bigint | null = null;
  let after: bigint | null = null;
  for (const response of responses) {
    if (response === leftOut) continue;
    if (response.at <= at) before = at - response.at;
    else if (after === null) after = response.at - at;
  }
  return { before, after };
}

function seconds(nanoseconds: bigint): string {
  return (Number(nanoseconds) / 1e9).toFixed(3);
}

interface Window {
  start: ReadLine;
  end: ReadLine;
  completion: Response | null;
}

interface Judged {
  step: StepLine;
  agent: Agent;
  transcript: Transcript;
  ends: ReadLine[];
  window: Window | null;
  gaps: string;
  why: string;
}

function readGaps(
  side: string,
  reads: ReadLine[],
  responses: Response[],
  leftOut: Response | null
): string {
  if (reads.length === 0) return `no ${side} read`;
  if (reads.length > 1) return `${reads.length} ${side} reads`;
  const [read] = reads;
  if (read.final) return `${side} read ${read.readTime}: final totals`;
  const { before, after } = gapsOf(read.readAt, responses, leftOut);
  const last =
    before === null
      ? "no response ended before it"
      : `the last response ended ${seconds(before)} s before it`;
  const next = after === null ? "none after it" : `the next ${seconds(after)} s after it`;
  return `${side} read ${read.readTime}: ${last}, ${next}`;
}

function completionOf(
  responses: Response[],
  start: ReadLine,
  end: ReadLine,
  reads: ReadLine[]
): Response | null {
  let found: Response | null = null;
  for (const response of responses) {
    if (response.at <= start.readAt) continue;
    if (response.at > end.readAt) {
      if (found !== null || !response.completes) return found;
      const later = reads.some(
        (read) => read.claim === end.claim && read.readAt > end.readAt && read.readAt < response.at
      );
      return later ? null : response;
    }
    if (response.completes) found = response;
  }
  return found;
}

function whyNot(
  starts: ReadLine[],
  ends: ReadLine[],
  responses: Response[],
  reads: ReadLine[],
  responseWindows: Agent["responseWindows"]
): { why: string; completion?: Response | null } {
  if (starts.length !== 1) return { why: `it has ${starts.length} start reads, not one` };
  if (ends.length !== 1) return { why: `it has ${ends.length} end reads, not one` };
  const [start] = starts;
  const [end] = ends;
  if (start.final) return { why: "its start read is final totals" };
  if (end.final) return { why: "its end read is final totals" };
  if (start.claim !== end.claim || start.generation !== end.generation) {
    return { why: "its two reads name two launches" };
  }
  const completion =
    end.endedBy === "agent" ? completionOf(responses, start, end, reads) : undefined;
  const leftOut = completion ?? null;
  for (const [read, without] of [
    [start, null],
    [end, leftOut],
  ] as const) {
    const { before, after } = gapsOf(read.readAt, responses, without);
    if (responseWindows !== undefined) {
      if (
        responseWindows.some(([start, end]) => start <= read.readAt && read.readAt <= end) ||
        (before !== null && before < TRANSCRIPT_RESOLUTION) ||
        (after !== null && after < TRANSCRIPT_RESOLUTION)
      ) {
        return { why: `a model response overlapped its ${read.side} read`, completion };
      }
    } else if ((before !== null && before < NEAR) || (after !== null && after < NEAR)) {
      return { why: `a response ended within 2 s of its ${read.side} read`, completion };
    }
  }
  return { why: "", completion };
}

function leftOutText(completion: Response | null | undefined, ends: ReadLine[]): string {
  if (completion === undefined) return "";
  if (completion === null) {
    return " No response holds the completion call, so the end read leaves out none.";
  }
  const [end] = ends;
  const [gap, side] =
    completion.at <= end.readAt
      ? [end.readAt - completion.at, "before"]
      : [completion.at - end.readAt, "after"];
  return ` The end read leaves out the response of ${completion.time}, which holds the completion call and ended ${seconds(gap)} s ${side} it.`;
}

function countsText(answers: Answer[]): string {
  return answers.length === 0
    ? "none"
    : answers.map((answer) => `${answer.model}=${answer.calls}`).join(",");
}

function totals(answers: Answer[]): Map<string, number> {
  const by = new Map<string, number>();
  for (const answer of answers) by.set(answer.model, (by.get(answer.model) ?? 0) + answer.calls);
  return by;
}

function countedBetween(responses: Response[], window: Window): Answer[] {
  const counted: Answer[] = [];
  for (const response of responses) {
    const between = response.at > window.start.readAt && response.at <= window.end.readAt;
    if (!response.counts || !(between || response === window.completion)) continue;
    const answer = counted.find((entry) => entry.model === response.model);
    if (answer === undefined) counted.push({ model: response.model, calls: 1 });
    else answer.calls++;
  }
  return counted;
}

function sameCounts(a: Answer[], b: Answer[]): boolean {
  const left = totals(a);
  const right = totals(b);
  return (
    left.size === right.size && [...left].every(([model, calls]) => right.get(model) === calls)
  );
}

type Verdict = "PASS" | "FAIL" | "UNKNOWN";

function judge(comparison: string, taken: Judged, window: Window, lowerOne: boolean): string[] {
  const { step, agent } = taken;
  const faults: string[] = [];
  if (step.setModel !== agent.setModel) {
    faults.push(
      `its set model is ${step.setModel ?? "-"}, and the settings give its role ${agent.setModel}`
    );
  }
  let answers = step.answers;
  if (answers !== null && lowerOne && answers.length > 0) {
    answers = [{ ...answers[0], calls: answers[0].calls - 1 }, ...answers.slice(1)];
  }
  if (answers === null) {
    faults.push(`its counts are ${step.answered}, not known`);
  } else {
    const total = answers.reduce((sum, answer) => sum + answer.calls, 0);
    if (total < 1) faults.push(`its counts total ${total}`);
    const counted = countedBetween(taken.transcript.responses, window);
    if (!sameCounts(answers, counted)) {
      faults.push(
        `its counts are ${countsText(answers)}, and its transcript holds ${countsText(counted)} between the two reads`
      );
    }
  }
  const head = `${comparison}: harness ${agent.harness}: ${stepName(step)}`;
  if (faults.length > 0) return faults.map((fault) => `FAIL: ${head}: ${fault}`);
  return [`PASS: ${head}: ${countsText(answers ?? [])}`];
}

function compare(
  comparison: string,
  harnesses: Harness[],
  judged: Judged[],
  takes: (end: ReadLine) => boolean,
  lowerOne: boolean
): { lines: string[]; verdict: Verdict } {
  const lines: string[] = [];
  let unknown = false;
  for (const harness of harnesses) {
    const taken = judged.find(
      (entry) => entry.agent.harness === harness && entry.window !== null && takes(entry.window.end)
    );
    if (taken === undefined || taken.window === null) {
      lines.push(`${comparison}: UNKNOWN: took no step of harness ${harness}`);
      unknown = true;
      continue;
    }
    lines.push(...judge(comparison, taken, taken.window, lowerOne));
  }
  const failed = lines.some((line) => line.startsWith("FAIL: "));
  return { lines, verdict: failed ? "FAIL" : unknown ? "UNKNOWN" : "PASS" };
}

function namedModels(step: StepLine): Array<[string, string]> {
  const named: Array<[string, string | null]> = [
    ["set", step.setModel],
    ...(step.answers ?? []).map((answer): [string, string] => ["answering", answer.model]),
    ["last", step.lastModel],
  ];
  return named.filter((entry): entry is [string, string] => entry[1] !== null);
}

function unheldModels(judged: Judged[]): string[] {
  const lines: string[] = [];
  for (const { step, transcript } of judged) {
    for (const [which, model] of namedModels(step)) {
      if (transcript.held.has(model)) continue;
      lines.push(
        `FAIL: c-real: ${stepName(step)}: its ${which} model ${model} is held by no entry of the transcript of ${step.agent}`
      );
    }
  }
  return lines;
}

interface Native {
  step: StepLine;
  agent: Agent;
  transcript: Transcript;
  endedAt: bigint | null;
  why: string;
}

function countsIn(models: string[]): Answer[] {
  const counted: Answer[] = [];
  for (const model of models) {
    const answer = counted.find((entry) => entry.model === model);
    if (answer === undefined) counted.push({ model, calls: 1 });
    else answer.calls++;
  }
  return counted;
}

function lowerOneOf(counted: Answer[]): Answer[] | null {
  const at = counted.findIndex((answer) => answer.calls > 1);
  if (at === -1) return null;
  return counted.map((answer, index) =>
    index === at ? { ...answer, calls: answer.calls - 1 } : answer
  );
}

function nativeWindow(step: StepLine, endedAt: bigint | null): { from: bigint; to: bigint } | null {
  return step.startedAt === null || endedAt === null ? null : { from: step.startedAt, to: endedAt };
}

function judgeNative(
  comparison: string,
  taken: Native,
  receipts: Receipt[],
  lowerOne: boolean
): string[] {
  const { step, agent } = taken;
  const head = `${comparison}: harness ${agent.harness}: ${stepName(step)}`;
  const window = nativeWindow(step, taken.endedAt);
  if (window === null) return [`${comparison}: UNKNOWN: ${stepName(step)} names no start or end`];
  const faults: string[] = [];
  if (step.setModel !== agent.setModel) {
    faults.push(
      `its set model is ${step.setModel ?? "-"}, and the settings give its role ${agent.setModel}`
    );
  }
  const answered = taken.transcript.responses.filter(
    (response) => response.counts && response.at > window.from && response.at <= window.to
  );
  const observed = receipts.filter(
    (receipt) =>
      receipt.claim === step.agent && receipt.at > window.from && receipt.at <= window.to
  );
  if (answered.length === 0 || observed.length === 0) {
    return [
      `${comparison}: UNKNOWN: ${stepName(step)} holds ${answered.length} transcript responses and ${observed.length} independent receipts between its start and its end`,
    ];
  }
  const counted = countsIn(answered.map((response) => modelID(response.model)));
  let independent = countsIn(observed.map((receipt) => modelID(receipt.model)));
  if (lowerOne) {
    const lowered = lowerOneOf(independent);
    if (lowered === null) {
      return [
        `${comparison}: UNKNOWN: ${stepName(step)} holds no model that answered twice, so the control cannot lower one of them`,
      ];
    }
    independent = lowered;
  }
  if (!sameCounts(counted, independent)) {
    faults.push(
      `its transcript holds ${countsText(counted)} between its start and its end, and the independent receipts of its session hold ${countsText(independent)}`
    );
  }
  if (step.lastModel === null || !counted.some((answer) => answer.model === modelID(step.lastModel ?? ""))) {
    faults.push(
      `its model is ${step.lastModel ?? "-"}, and its transcript holds ${countsText(counted)} between its start and its end`
    );
  }
  if (faults.length > 0) return faults.map((fault) => `FAIL: ${head}: ${fault}`);
  return [`PASS: ${head}: ${countsText(counted)}`];
}

function stopOf(step: StepLine, observations: Observation[], after?: bigint): Observation | undefined {
  return observations.find(
    (seen) =>
      seen.kind === "stop" &&
      seen.claim === step.agent &&
      seen.issue === step.issue &&
      seen.task === step.task &&
      seen.status === 200 &&
      (after === undefined || seen.asked > after)
  );
}

function judgeNativeStop(
  taken: Native,
  receipts: Receipt[],
  observations: Observation[],
  lowerOne: boolean,
  recorded: Map<string, RecordedAttempt>
): string[] {
  const { step, agent } = taken;
  const head = `live-at-both-reads: harness ${agent.harness}: ${stepName(step)}`;
  const held = recorded.get(recordedKey(step));
  if (held === undefined) {
    return [
      `live-at-both-reads: UNKNOWN: ${stepName(step)} stands in no workflow this check was given, so its attempt is not known`,
    ];
  }
  const ofLaunch = (seen: Observation) =>
    seen.kind === "launch" &&
    seen.claim === step.agent &&
    seen.issue === step.issue &&
    seen.task === step.task &&
    String(seen.ordinal) === step.attempt &&
    seen.attempt === held.id &&
    seen.session === held.session &&
    seen.launch === held.launch;
  const strayed = observations.filter(
    (seen) =>
      seen.kind === "launch" &&
      seen.claim === step.agent &&
      seen.issue === step.issue &&
      seen.task === step.task &&
      String(seen.ordinal) === step.attempt &&
      (seen.attempt !== held.id || seen.session !== held.session || seen.launch !== held.launch)
  );
  if (strayed.length > 0) {
    const seen = strayed[0];
    return [
      `FAIL: ${head}: an observation of its ordinal names attempt ${seen.attempt}, session ${seen.session} and launch ${seen.launch}, and the workflow gives it attempt ${held.id}, session ${held.session} and launch ${held.launch}`,
    ];
  }
  const live = observations.filter(
    (seen) => ofLaunch(seen) && !seen.ended && !seen.retired && seen.session !== ""
  );
  if (live.length < 2) {
    return [
      `live-at-both-reads: UNKNOWN: ${stepName(step)} holds ${live.length} live observations of its launch, want two`,
    ];
  }
  const first = live[0];
  const last = live[live.length - 1];
  if (first.session !== last.session || first.launch !== last.launch || first.attempt !== last.attempt) {
    return [
      `FAIL: ${head}: its two live observations name session ${first.session} of launch ${first.launch} and session ${last.session} of launch ${last.launch}`,
    ];
  }
  const ofSession = sessionTranscript(agent, first.session);
  if (ofSession === undefined) {
    return [
      `live-at-both-reads: UNKNOWN: ${stepName(step)} ran in session ${first.session}, and no transcript of ${step.agent} is of it`,
    ];
  }
  if (step.startedAt === null || step.endedAt === null || first.at < step.startedAt || last.at > step.endedAt) {
    return [
      `FAIL: ${head}: its two live observations stand at ${first.at} and ${last.at}, outside the run its record gives, ${step.startedAt ?? "-"} to ${step.endedAt ?? "-"}`,
    ];
  }
  const between = ofSession.responses.filter(
    (response) => response.counts && response.at > first.at && response.at < last.at
  );
  const observed = receipts.filter(
    (receipt) => receipt.claim === step.agent && receipt.at > first.at && receipt.at < last.at
  );
  if (between.length === 0 || observed.length === 0) {
    return [
      `FAIL: ${head}: its two live observations hold ${between.length} transcript responses and ${observed.length} independent receipts between them`,
    ];
  }
  const counted = countsIn(between.map((response) => modelID(response.model)));
  let independent = countsIn(observed.map((receipt) => modelID(receipt.model)));
  if (lowerOne) {
    const lowered = lowerOneOf(independent);
    if (lowered === null) {
      return [
        `live-at-both-reads: UNKNOWN: ${stepName(step)} holds no model that answered twice between its live observations, so the control cannot lower one of them`,
      ];
    }
    independent = lowered;
  }
  const faults: string[] = [];
  if (!sameCounts(counted, independent)) {
    faults.push(
      `its transcript holds ${countsText(counted)} between its two live observations, and the independent receipts of its session hold ${countsText(independent)}`
    );
  }
  if (step.setModel !== agent.setModel) {
    faults.push(
      `its set model is ${step.setModel ?? "-"}, and the settings give its role ${agent.setModel}`
    );
  }
  const stop = stopOf(step, observations, last.at);
  if (stop === undefined) {
    faults.push("no stop of its task was answered after its second live observation");
  } else {
    const retired = observations.find(
      (seen) =>
        ofLaunch(seen) &&
        seen.retired &&
        seen.attempt === last.attempt &&
        seen.launch === last.launch &&
        seen.session === last.session &&
        seen.at > stop.at
    );
    if (retired === undefined) faults.push("its launch was not observed retired after the stop");
    if (step.endedAt === null || step.endedAt < stop.asked) {
      faults.push(`its record ends at ${step.endedAt ?? "-"}, before the stop was asked`);
    }
  }
  if (faults.length > 0) return faults.map((fault) => `FAIL: ${head}: ${fault}`);
  return [
    `PASS: ${head}: ${countsText(counted)} between its two live observations of session ${first.session}, then the stop and the stopped record`,
  ];
}

interface Inputs {
  steps: Array<[string, string]>;
  workflows: Array<[string, string]>;
  daemonLog: string;
  agents: string;
  observations: string;
  receipts: string;
  lowerOne: boolean;
}

function inputsOf(argv: string[]): Inputs {
  const inputs: Inputs = {
    steps: [],
    workflows: [],
    daemonLog: "",
    agents: "",
    observations: "",
    receipts: "",
    lowerOne: false,
  };
  for (let index = 0; index < argv.length; index++) {
    const flag = argv[index];
    if (flag === "--steps" && index + 2 < argv.length) {
      inputs.steps.push([argv[index + 1], argv[index + 2]]);
      index += 2;
    } else if (flag === "--workflow" && index + 2 < argv.length) {
      inputs.workflows.push([argv[index + 1], argv[index + 2]]);
      index += 2;
    } else if (flag === "--daemon-log" && index + 1 < argv.length) {
      inputs.daemonLog = argv[++index];
    } else if (flag === "--agents" && index + 1 < argv.length) {
      inputs.agents = argv[++index];
    } else if (flag === "--observations" && index + 1 < argv.length) {
      inputs.observations = argv[++index];
    } else if (flag === "--receipts" && index + 1 < argv.length) {
      inputs.receipts = argv[++index];
    } else if (flag === "--lower-one") {
      inputs.lowerOne = true;
    } else {
      throw new Unknown([`lib/step-models-check.ts takes no argument ${flag}`]);
    }
  }
  if (inputs.steps.length === 0 || inputs.daemonLog === "" || inputs.agents === "") {
    throw new Unknown(["lib/step-models-check.ts needs a --steps, a --daemon-log and an --agents"]);
  }
  if ((inputs.observations === "") !== (inputs.receipts === "")) {
    throw new Unknown([
      "lib/step-models-check.ts judges task records with both an --observations and a --receipts, or neither",
    ]);
  }
  return inputs;
}

function heldNative(transcript: Transcript, model: string): boolean {
  if (transcript.held.has(model)) return true;
  return !model.includes("/") && [...transcript.held].some((held) => modelID(held) === model);
}

function nativeCheck(
  steps: StepLine[],
  agents: Map<string, Agent>,
  inputs: Inputs
): { lines: string[]; code: number } {
  const receipts = receiptsOf(inputs.receipts);
  const observations = observationsOf(inputs.observations);
  const recorded = new Map<string, RecordedAttempt>();
  for (const [issue, path] of inputs.workflows) {
    for (const [key, attempt] of recordedAttempts(issue, path)) recorded.set(key, attempt);
  }
  const transcripts = new Map<string, Transcript>();
  const taken: Native[] = [];
  for (const step of steps) {
    const agent = agents.get(step.agent);
    if (agent === undefined) continue;
    let transcript = transcripts.get(step.agent);
    if (transcript === undefined) {
      transcript = agentTranscript(agent);
      transcripts.set(step.agent, transcript);
    }
    taken.push({ step, agent, transcript, endedAt: step.endedAt, why: "" });
  }
  const harnesses = [...new Set([...agents.values()].map((agent) => agent.harness))];
  const lines: string[] = [];
  const real: string[] = [];
  const live: string[] = [];
  let realUnknown = false;
  let liveUnknown = false;
  for (const harness of harnesses) {
    const ended = taken.filter(
      (entry) =>
        entry.agent.harness === harness && (entry.step.result === "passed" || entry.step.result === "failed")
    );
    if (ended.length === 0) {
      real.push(`c-real: UNKNOWN: took no task record of harness ${harness} that its agent ended`);
      realUnknown = true;
    }
    for (const entry of ended) {
      const judged = judgeNative("c-real", entry, receipts, inputs.lowerOne);
      if (judged.some((line) => line.startsWith("c-real: UNKNOWN"))) realUnknown = true;
      real.push(...judged);
    }
    const stopped = taken.filter(
      (entry) => entry.agent.harness === harness && entry.step.result === "stopped"
    );
    if (stopped.length === 0) {
      live.push(`live-at-both-reads: UNKNOWN: took no stopped task record of harness ${harness}`);
      liveUnknown = true;
    }
    for (const entry of stopped) {
      const judged = judgeNativeStop(entry, receipts, observations, inputs.lowerOne, recorded);
      if (judged.some((line) => line.startsWith("live-at-both-reads: UNKNOWN"))) liveUnknown = true;
      live.push(...judged);
    }
  }
  const unheld: string[] = [];
  for (const { step, transcript } of taken) {
    for (const [which, model] of namedModels(step)) {
      if (heldNative(transcript, model)) continue;
      unheld.push(
        `FAIL: c-real: ${stepName(step)}: its ${which} model ${model} is held by no entry of the transcripts of ${step.agent}`
      );
    }
  }
  const verdict = (judged: string[], unknown: boolean): Verdict =>
    judged.some((line) => line.startsWith("FAIL: ")) ? "FAIL" : unknown ? "UNKNOWN" : "PASS";
  const realVerdict = unheld.length > 0 ? "FAIL" : verdict(real, realUnknown);
  const liveVerdict = verdict(live, liveUnknown);
  lines.push(...real, ...unheld, ...live);
  lines.push(`c-real: ${realVerdict}`, `live-at-both-reads: ${liveVerdict}`);
  return { lines, code: realVerdict === "PASS" ? 0 : realVerdict === "FAIL" ? 1 : 2 };
}

function stepModelsCheck(argv: string[]): { lines: string[]; code: number } {
  const inputs = inputsOf(argv);
  const steps = inputs.steps.flatMap(([issue, path]) => stepLines(issue, path));
  const agents = agentsOf(inputs.agents);
  if (inputs.receipts !== "") {
    const named = new Map<string, string>();
    for (const [claim, agent] of agents) {
      if (agent.issue !== undefined && agent.agentKey !== undefined) named.set(`${agent.issue} ${agent.agentKey}`, claim);
    }
    const resolved = steps.map((step) => ({ ...step, agent: named.get(`${step.issue} ${step.agent}`) ?? step.agent }));
    const missingNative = [
      ...new Set(resolved.flatMap((step) => (agents.has(step.agent) ? [] : [step.agent]))),
    ];
    if (missingNative.length > 0) {
      throw new Unknown(missingNative.map((claim) => `no transcript of ${claim}`));
    }
    const counted = resolved.filter((step) => step.answers !== null);
    if (counted.length > 0) {
      throw new Unknown(
        counted.map((step) => `${stepName(step)} carries counts, and a task run judges records without them`)
      );
    }
    return nativeCheck(resolved, agents, inputs);
  }
  const reads = readLines(inputs.daemonLog);
  const missing = [
    ...new Set(
      steps
        .filter((step) => namedModels(step).length > 0)
        .flatMap((step) => (agents.has(step.agent) ? [] : [step.agent]))
    ),
  ];
  if (missing.length > 0) throw new Unknown(missing.map((claim) => `no transcript of ${claim}`));

  const transcripts = new Map<string, Transcript>();
  const judged: Judged[] = [];
  for (const step of steps) {
    const agent = agents.get(step.agent);
    if (agent === undefined) continue;
    let transcript = transcripts.get(step.agent);
    if (transcript === undefined) {
      transcript = transcriptOf(agent.transcript, agent.harness);
      transcripts.set(step.agent, transcript);
    }
    const { starts, ends } = joinedReads(step, reads);
    const { responses } = transcript;
    const { why, completion } = whyNot(starts, ends, responses, reads, agent.responseWindows);
    const leftOut = completion ?? null;
    const startGaps = readGaps("start", starts, responses, null);
    const endGaps = readGaps("end", ends, responses, leftOut);
    judged.push({
      step,
      agent,
      transcript,
      ends,
      window: why === "" ? { start: starts[0], end: ends[0], completion: leftOut } : null,
      gaps: `${startGaps}. ${endGaps}.${leftOutText(completion, ends)}`,
      why,
    });
  }

  const harnesses = [...new Set([...agents.values()].map((agent) => agent.harness))];
  const lines: string[] = [];
  for (const harness of harnesses) {
    const ended = judged.filter(
      (entry) =>
        entry.agent.harness === harness && entry.ends.some((end) => end.endedBy === "agent")
    );
    for (const entry of ended) {
      const taken = entry.why === "" ? "" : ` Not taken: ${entry.why}.`;
      lines.push(`GAP: ${stepName(entry.step)} (${harness}): ${entry.gaps}${taken}`);
    }
    if (ended.length === 0) lines.push(`GAP: harness ${harness}: saw no step that its agent ended`);
  }
  const real = compare(
    "c-real",
    harnesses,
    judged,
    (end) => end.endedBy === "agent",
    inputs.lowerOne
  );
  const unheld = unheldModels(judged);
  const live = compare(
    "live-at-both-reads",
    harnesses,
    judged,
    (end) => end.endedBy !== "agent",
    inputs.lowerOne
  );
  const realVerdict: Verdict = unheld.length > 0 ? "FAIL" : real.verdict;
  lines.push(...real.lines, ...unheld, ...live.lines);
  lines.push(`c-real: ${realVerdict}`, `live-at-both-reads: ${live.verdict}`);
  return { lines, code: realVerdict === "PASS" ? 0 : realVerdict === "FAIL" ? 1 : 2 };
}

if (import.meta.main) {
  let result: { lines: string[]; code: number };
  try {
    result = stepModelsCheck(process.argv.slice(2));
  } catch (error) {
    const reasons =
      error instanceof Unknown ? error.reasons : [`the comparison stopped: ${String(error)}`];
    result = {
      lines: [
        ...reasons.map((reason) => `UNKNOWN: ${reason}`),
        "c-real: UNKNOWN",
        "live-at-both-reads: UNKNOWN",
      ],
      code: 2,
    };
  }
  process.stdout.write(`${result.lines.join("\n")}\n`);
  process.exitCode = result.code;
}
