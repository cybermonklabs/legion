import { readFileSync, writeFileSync } from "node:fs";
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

interface Refusal {
  code: string;
  claim?: string;
  issue?: string;
  file?: string;
  record?: string;
}

class Unknown extends Error {
  constructor(
    readonly reasons: string[],
    readonly refusal: Refusal = { code: "input" }
  ) {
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

function transcriptSession(path: string, harness: Harness, claim: string): string {
  const named = transcriptSessions(path, harness);
  if (named.size === 0) {
    throw new Unknown([`the transcript ${path} names no session on any of its lines`], {
      code: "transcript-no-session",
      claim,
      file: path,
    });
  }
  if (named.size !== 1 || named.has("")) {
    throw new Unknown(
      [`the transcript ${path} names the sessions ${[...named].join(", ")}, want one`],
      {
        code: "transcript-sessions",
        claim,
        file: path,
      }
    );
  }
  return [...named][0];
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
    if (held === null)
      throw new Unknown([`the receipts file ${path} holds a value that is no object`]);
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
      throw new Unknown([
        `the receipts file ${path} holds a receipt without a claim, a model, an id and its two times`,
      ]);
    }
    if (startedAt > at) {
      throw new Unknown(
        [
          `the receipts file ${path} holds the receipt ${held.id} of ${held.claim}, which ends before it starts`,
        ],
        {
          code: "receipt-order",
          claim: held.claim,
          file: path,
        }
      );
    }
    if (receipts.some((receipt) => receipt.claim === held.claim && receipt.id === held.id)) {
      throw new Unknown(
        [`the receipts file ${path} holds the receipt ${held.id} of ${held.claim} twice`],
        {
          code: "receipt-duplicate",
          claim: held.claim,
          file: path,
        }
      );
    }
    receipts.push({ claim: held.claim, model: held.model, id: held.id, at, startedAt });
  }
  if (receipts.length === 0)
    throw new Unknown([`the receipts file ${path} holds no conversation receipt`]);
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
    if (asked > at) {
      throw new Unknown(
        [
          `the observations file ${path} holds an observation of ${held.claim} asked at ${String(held.askedAt)}, after its answer at ${String(held.answeredAt)}`,
        ],
        { code: "observation-order", claim: held.claim, file: path }
      );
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
      throw new Unknown(
        [
          `the observations file ${path} holds a launch observation without an attempt, a launch number and an ordinal`,
        ],
        { code: "observation-identity", claim: held.claim, file: path }
      );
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
  agent: string;
  model: string | null;
  setModel: string | null;
  startedAt: bigint | null;
  endedAt: bigint | null;
  result: string;
}

function recordedKey(step: {
  issue: string;
  task: string;
  place: number;
  kind: string;
  attempt: string;
}): string {
  return `${step.issue} ${step.task} ${step.place} ${step.kind} attempt ${step.attempt}`;
}

function nullable(value: unknown): string | null {
  return typeof value === "string" && value !== "" && value !== "-" ? value : null;
}

function acceptances(issue: string, path: string): Map<string, bigint> {
  const refuse = (reason: string): never => {
    throw new Unknown([`the events file ${path} ${reason}`], {
      code: "workflow-inconsistent",
      issue,
      file: path,
    });
  };
  const text = readText(path, "the events file");
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch {
    return refuse("is no JSON");
  }
  if (!Array.isArray(parsed)) return refuse("is no JSON array of events");
  const accepted = new Map<string, bigint>();
  for (const value of parsed) {
    const event = object(value);
    if (event === null || typeof event.type !== "string")
      return refuse("holds an event with no type");
    if (event.issue_key !== issue || event.type !== "workflow.report.accepted") continue;
    const at = instant(event.created_at);
    const payload = object(event.payload);
    if (
      at === null ||
      payload === null ||
      typeof payload.receipt !== "string" ||
      typeof payload.run !== "string"
    ) {
      return refuse(`holds the acceptance event ${String(event.id)} with no time, receipt and run`);
    }
    const key = `${payload.receipt} ${payload.run}`;
    const earlier = accepted.get(key);
    if (earlier === undefined || at < earlier) accepted.set(key, at);
  }
  return accepted;
}

function recordedAttempts(
  issue: string,
  path: string,
  log: string,
  accepted: Map<string, bigint>
): Map<string, RecordedAttempt> {
  const refuse = (reason: string, record?: string): never => {
    throw new Unknown([`the workflow file ${path} ${reason}`], {
      code: "workflow-inconsistent",
      issue,
      file: path,
      record,
    });
  };
  const file = jsonObject(readText(path, "the workflow file"));
  if (file === null) return refuse("is no JSON object");
  if (file.issue !== issue) return refuse(`is of ${String(file.issue)}, not of ${issue}`);
  if (!Array.isArray(file.attempts)) return refuse("lists no attempts");
  const recorded = new Map<string, RecordedAttempt>();
  for (const value of file.attempts) {
    const attempt = object(value);
    if (attempt === null) return refuse("holds an attempt that is no object");
    if (attempt.step === undefined || attempt.step === null) {
      const launched = (Array.isArray(attempt.launches) ? attempt.launches : [])
        .map(object)
        .filter((one): one is Json => one !== null);
      const reported = object(attempt.report);
      const projected =
        reported === null
          ? launched[launched.length - 1]
          : launched.find(
              (one) => one.number === reported.launch && one.session === reported.session
            );
      const session = projected === undefined ? "" : projected.session;
      if (
        typeof attempt.plan_id === "string" &&
        attempt.plan_id !== "" &&
        typeof session === "string" &&
        session !== ""
      ) {
        return refuse(
          `holds the attempt ${String(attempt.id)} of task ${String(attempt.task)}, launched in session ${session}, with no record`,
          String(attempt.id)
        );
      }
      continue;
    }
    const held = object(attempt.step);
    if (
      held === null ||
      typeof held.id !== "string" ||
      typeof held.task !== "string" ||
      typeof held.step !== "number" ||
      typeof held.kind !== "string" ||
      typeof held.attempt !== "number" ||
      typeof held.agent !== "string"
    ) {
      return refuse(
        `holds attempt ${String(attempt.id)} whose record has no id, task, place, kind, attempt and agent`
      );
    }
    const key = recordedKey({
      issue,
      task: held.task,
      place: held.step,
      kind: held.kind,
      attempt: String(held.attempt),
    });
    if (recorded.has(key)) return refuse(`holds two records of ${key}`, key);
    if (held.issue !== issue)
      return refuse(`gives the record ${key} the issue ${String(held.issue)}`, key);
    if (attempt.id !== held.id || attempt.task !== held.task) {
      return refuse(
        `gives the attempt ${String(attempt.id)} of task ${String(attempt.task)} the record ${held.id} of task ${held.task}`,
        key
      );
    }
    const launches: Json[] = [];
    for (const launch of Array.isArray(attempt.launches) ? attempt.launches : []) {
      const one = object(launch);
      if (
        one === null ||
        typeof one.number !== "number" ||
        !Number.isInteger(one.number) ||
        one.number < 1
      ) {
        return refuse(`gives the record ${key} a launch with no number`, key);
      }
      launches.push(one);
    }
    if (launches.length === 0) return refuse(`gives the record ${key} no launch`, key);
    const report = object(attempt.report);
    let launch = launches[launches.length - 1];
    if (report !== null) {
      if (report.run !== attempt.id || report.issue !== issue) {
        return refuse(
          `gives the record ${key} a report of the run ${String(report.run)} of ${String(report.issue)}, not of ${String(attempt.id)} of ${issue}`,
          key
        );
      }
      const of = launches.filter(
        (one) => one.number === report.launch && one.session === report.session
      );
      if (of.length !== 1) {
        return refuse(
          `gives the record ${key} a report of launch ${String(report.launch)} in session ${String(report.session)}, and the attempt holds ${of.length} such launches`,
          key
        );
      }
      launch = of[0];
    }
    if (typeof launch.session !== "string" || launch.session === "") {
      return refuse(`gives the record ${key} a launch with no session`, key);
    }
    if (held.session !== launch.session) {
      return refuse(
        `gives the record ${key} the session ${String(held.session)}, and its launch ${launch.number} the session ${launch.session}`,
        key
      );
    }
    if (held.agent !== launch.agent_key) {
      return refuse(
        `gives the record ${key} the agent ${held.agent}, and its launch ${launch.number} the agent ${String(launch.agent_key)}`,
        key
      );
    }
    if (nullable(held.model) !== nullable(launch.execution_model)) {
      return refuse(
        `gives the record ${key} the model ${String(held.model)}, and its launch ${launch.number} the model ${String(launch.execution_model)}`,
        key
      );
    }
    const definition = object(attempt.definition);
    if (definition !== null && nullable(held.set_model) !== nullable(definition.model)) {
      return refuse(
        `gives the record ${key} the set model ${String(held.set_model)}, and its task the model ${String(definition.model)}`,
        key
      );
    }
    const retired = launch.retired === true;
    const ended = instant(launch.ended_at);
    // Dispatch's rule: a committed stop bound to the launch, its confirmed end, and no report. The
    // stop is the release that closed the task's slot while the slot held this attempt; outside
    // work's end is confirmed only with its scope end.
    const slot = (Array.isArray(file.tasks) ? file.tasks : [])
      .map(object)
      .find((one): one is Json => one !== null && one.key === attempt.task_key);
    const released =
      slot !== undefined &&
      slot.attempt === attempt.id &&
      typeof slot.release_id === "string" &&
      slot.release_id !== "";
    const closed = released ? instant(slot.closed_at) : null;
    const outside =
      typeof attempt.team_issue === "string" &&
      attempt.team_issue !== "" &&
      attempt.team_issue !== issue;
    const scopeEnded = !outside || instant(launch.scope_ended_at) !== null;
    const endedUnderRelease =
      !retired && closed !== null && ended !== null && scopeEnded && ended >= closed;
    let allowed = ["-"];
    if (report !== null) {
      if (attempt.decision === "pass") allowed = ["passed"];
      else if (attempt.decision === "fail") allowed = ["failed"];
      else if (attempt.decision === "waiting") allowed = ["passed", "failed", "-"];
    } else if (retired || endedUnderRelease) {
      allowed = ["stopped"];
    }
    const result = nullable(held.result) ?? "-";
    if (!allowed.includes(result)) {
      return refuse(
        `gives the record ${key} the result ${String(held.result)}, and its report, its decision ${String(attempt.decision ?? "-")} and its launch allow ${allowed.join(" or ")}`,
        key
      );
    }
    const startedAt = held.started_at === null ? null : instant(held.started_at);
    const endedAt = held.ended_at === null ? null : instant(held.ended_at);
    if (
      (held.started_at !== null && startedAt === null) ||
      (held.ended_at !== null && endedAt === null)
    ) {
      return refuse(`gives the record ${key} a start or an end that is no time`, key);
    }
    const begun =
      attempt.started_at === null || attempt.started_at === undefined
        ? null
        : instant(attempt.started_at);
    if (
      begun !== startedAt ||
      (attempt.started_at !== null && attempt.started_at !== undefined && begun === null)
    ) {
      return refuse(
        `gives the record ${key} the start ${String(held.started_at)}, and its attempt the start ${String(attempt.started_at ?? null)}`,
        key
      );
    }
    let end = ended;
    let ends = `its launch ${launch.number} the end ${String(launch.ended_at ?? null)}`;
    const acceptance =
      report === null ? undefined : accepted.get(`${String(report.id)} ${String(attempt.id)}`);
    if (report !== null && acceptance === undefined && report.status !== "historical") {
      return refuse(
        `gives the record ${key} the report ${String(report.id)} with the status ${String(report.status)}, and the events file ${log} holds no acceptance of it`,
        key
      );
    }
    if (report !== null && acceptance !== undefined) {
      end = acceptance;
      ends = `the events file ${log} the acceptance of its report ${String(report.id)} at ${acceptance}`;
    }
    if (endedAt !== end || (result === "stopped" && ended === null)) {
      return refuse(`gives the record ${key} the end ${String(held.ended_at)}, and ${ends}`, key);
    }
    recorded.set(key, {
      id: held.id,
      session: launch.session,
      launch: Number(launch.number),
      agent: held.agent,
      model: nullable(held.model),
      setModel: nullable(held.set_model),
      startedAt,
      endedAt,
      result,
    });
  }
  return recorded;
}

function recordsAgree(
  issue: string,
  path: string,
  steps: StepLine[],
  recorded: Map<string, RecordedAttempt>
): void {
  function refuse(reason: string, record: string): never {
    throw new Unknown(
      [`the workflow file ${path} and the steps answer of ${issue} disagree: ${reason}`],
      {
        code: "workflow-records",
        issue,
        file: path,
        record,
      }
    );
  }
  const listed = new Set<string>();
  for (const step of steps) {
    const key = recordedKey(step);
    if (listed.has(key)) refuse(`the steps answer holds ${key} twice`, key);
    listed.add(key);
    const held = recorded.get(key);
    if (held === undefined)
      refuse(`the steps answer holds ${key}, and the workflow holds no record of it`, key);
    const differs: string[] = [];
    if (held.agent !== step.agent) differs.push(`agent ${step.agent} against ${held.agent}`);
    if (held.model !== step.lastModel)
      differs.push(`model ${step.lastModel ?? "-"} against ${held.model ?? "-"}`);
    if (held.setModel !== step.setModel)
      differs.push(`set model ${step.setModel ?? "-"} against ${held.setModel ?? "-"}`);
    if (held.startedAt !== step.startedAt) differs.push("its start");
    if (held.endedAt !== step.endedAt) differs.push("its end");
    if (held.result !== step.result) differs.push(`result ${step.result} against ${held.result}`);
    if (differs.length > 0) refuse(`${key} differs in ${differs.join(", ")}`, key);
  }
  for (const key of recorded.keys()) {
    if (!listed.has(key))
      refuse(`the workflow holds ${key}, and the steps answer holds no record of it`, key);
  }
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
        throw new Unknown([
          `the agents file ${path} gives ${claim} transcripts that are no list of files`,
        ]);
      }
      transcripts = (agent.transcripts as string[]).map(located);
    }
    if (
      agent.sessions !== undefined &&
      (!Array.isArray(agent.sessions) ||
        agent.sessions.some((value) => typeof value !== "string" || value === ""))
    ) {
      throw new Unknown(
        [`the agents file ${path} gives ${claim} sessions that are no list of session ids`],
        {
          code: "session-labels",
          claim,
          file: path,
        }
      );
    }
    const sessions = agent.sessions as string[] | undefined;
    const files = transcripts ?? [located(agent.transcript)];
    if (sessions !== undefined) {
      if (sessions.length !== files.length) {
        throw new Unknown(
          [
            `the agents file ${path} gives ${claim} ${sessions.length} sessions and ${files.length} transcripts`,
          ],
          { code: "session-label-count", claim, file: path }
        );
      }
      for (const session of sessions) {
        if (sessions.indexOf(session) !== sessions.lastIndexOf(session)) {
          throw new Unknown(
            [`the agents file ${path} names the session ${session} of ${claim} twice`],
            {
              code: "session-label-twice",
              claim,
              file: path,
            }
          );
        }
      }
      for (const [at, file] of files.entries()) {
        const named = transcriptSession(file, agent.harness, claim);
        if (named !== sessions[at]) {
          throw new Unknown(
            [
              `the agents file ${path} gives ${claim} the session ${sessions[at]} for ${file}, whose own lines name ${named}`,
            ],
            { code: "session-label-mismatch", claim, file }
          );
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
      agentKey:
        typeof agent.agentKey === "string" && agent.agentKey !== "" ? agent.agentKey : undefined,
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
  held: RecordedAttempt;
  transcript: Transcript;
  endedAt: bigint | null;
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

interface Judgement {
  lines: string[];
  verdict: Verdict;
  codes: string[];
}

function judgement(lines: string[], verdict: Verdict, codes: string[]): Judgement {
  return { lines, verdict, codes };
}

function judgeNative(
  comparison: string,
  taken: Native,
  receipts: Receipt[],
  lowerOne: boolean
): Judgement {
  const { step, agent } = taken;
  const head = `${comparison}: harness ${agent.harness}: ${stepName(step)}`;
  const window = nativeWindow(step, taken.endedAt);
  if (window === null) {
    return judgement(
      [`${comparison}: UNKNOWN: ${stepName(step)} names no start or end`],
      "UNKNOWN",
      ["no-window"]
    );
  }
  const faults: string[] = [];
  const codes: string[] = [];
  const fault = (code: string, text: string) => {
    codes.push(code);
    faults.push(text);
  };
  if (step.setModel !== agent.setModel) {
    fault(
      "set-model-mismatch",
      `its set model is ${step.setModel ?? "-"}, and the settings give its role ${agent.setModel}`
    );
  }
  const answered = taken.transcript.responses.filter(
    (response) => response.counts && response.at > window.from && response.at <= window.to
  );
  const observed = receipts.filter(
    (receipt) => receipt.claim === step.agent && receipt.at > window.from && receipt.at <= window.to
  );
  if (answered.length === 0 || observed.length === 0) {
    return judgement(
      [
        `${comparison}: UNKNOWN: ${stepName(step)} holds ${answered.length} transcript responses and ${observed.length} independent receipts between its start and its end`,
      ],
      "UNKNOWN",
      ["zero-responses"]
    );
  }
  const counted = countsIn(answered.map((response) => modelID(response.model)));
  let independent = countsIn(observed.map((receipt) => modelID(receipt.model)));
  if (lowerOne) {
    const lowered = lowerOneOf(independent);
    if (lowered === null) {
      return judgement(
        [
          `${comparison}: UNKNOWN: ${stepName(step)} holds no model that answered twice, so the control cannot lower one of them`,
        ],
        "UNKNOWN",
        ["no-repeat-model"]
      );
    }
    independent = lowered;
  }
  if (!sameCounts(counted, independent)) {
    fault(
      "count-mismatch",
      `its transcript holds ${countsText(counted)} between its start and its end, and the independent receipts of its session hold ${countsText(independent)}`
    );
  }
  if (
    step.lastModel === null ||
    !counted.some((answer) => answer.model === modelID(step.lastModel ?? ""))
  ) {
    fault(
      "model-not-counted",
      `its model is ${step.lastModel ?? "-"}, and its transcript holds ${countsText(counted)} between its start and its end`
    );
  }
  if (faults.length > 0) {
    return judgement(
      faults.map((fault) => `FAIL: ${head}: ${fault}`),
      "FAIL",
      codes
    );
  }
  return judgement([`PASS: ${head}: ${countsText(counted)}`], "PASS", []);
}

function stopOf(
  step: StepLine,
  observations: Observation[],
  after?: bigint
): Observation | undefined {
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
  lowerOne: boolean
): Judgement {
  const { step, agent, held } = taken;
  const head = `live-at-both-reads: harness ${agent.harness}: ${stepName(step)}`;
  const unknown = (code: string, text: string) =>
    judgement([`live-at-both-reads: UNKNOWN: ${stepName(step)} ${text}`], "UNKNOWN", [code]);
  const failed = (code: string, text: string) =>
    judgement([`FAIL: ${head}: ${text}`], "FAIL", [code]);
  const ofOrdinal = (seen: Observation) =>
    seen.kind === "launch" &&
    seen.claim === step.agent &&
    seen.issue === step.issue &&
    seen.task === step.task &&
    String(seen.ordinal) === step.attempt;
  const strayed = observations.filter(
    (seen) =>
      ofOrdinal(seen) &&
      (seen.attempt !== held.id || seen.session !== held.session || seen.launch !== held.launch)
  );
  if (strayed.length > 0) {
    const codes = new Set<string>();
    for (const seen of strayed) {
      if (seen.attempt !== held.id) codes.add("attempt-mismatch");
      if (seen.session !== held.session) codes.add("session-mismatch");
      if (seen.launch !== held.launch) codes.add("launch-mismatch");
    }
    const seen = strayed[0];
    return judgement(
      [
        `FAIL: ${head}: an observation of its ordinal names attempt ${seen.attempt}, session ${seen.session} and launch ${seen.launch}, and the workflow gives it attempt ${held.id}, session ${held.session} and launch ${held.launch}`,
      ],
      "FAIL",
      [...codes].sort()
    );
  }
  const live = observations
    .filter((seen) => ofOrdinal(seen) && !seen.ended && !seen.retired)
    .sort((a, b) =>
      a.asked < b.asked ? -1 : a.asked > b.asked ? 1 : a.at < b.at ? -1 : a.at > b.at ? 1 : 0
    );
  if (live.length < 2) {
    return unknown(
      "too-few-live-reads",
      `holds ${live.length} live observations of its launch, want two`
    );
  }
  const first = live[0];
  const last = live[live.length - 1];
  if (last.asked <= first.at) {
    return failed(
      "live-reads-overlap",
      `its second live observation was asked at ${last.asked}, before its first was answered at ${first.at}`
    );
  }
  if (
    step.startedAt === null ||
    step.endedAt === null ||
    first.at < step.startedAt ||
    last.at > step.endedAt
  ) {
    return failed(
      "out-of-window",
      `its two live observations stand at ${first.at} and ${last.at}, outside the run its record gives, ${step.startedAt ?? "-"} to ${step.endedAt ?? "-"}`
    );
  }
  const between = taken.transcript.responses.filter(
    (response) => response.counts && response.at > first.at && response.at < last.asked
  );
  const observed = receipts.filter(
    (receipt) => receipt.claim === step.agent && receipt.at > first.at && receipt.at < last.asked
  );
  if (between.length === 0 || observed.length === 0) {
    return failed(
      "zero-responses",
      `its two live observations hold ${between.length} transcript responses and ${observed.length} independent receipts between them`
    );
  }
  const counted = countsIn(between.map((response) => modelID(response.model)));
  let independent = countsIn(observed.map((receipt) => modelID(receipt.model)));
  if (lowerOne) {
    const lowered = lowerOneOf(independent);
    if (lowered === null) {
      return unknown(
        "no-repeat-model",
        "holds no model that answered twice between its live observations, so the control cannot lower one of them"
      );
    }
    independent = lowered;
  }
  const faults: string[] = [];
  const codes: string[] = [];
  const fault = (code: string, text: string) => {
    codes.push(code);
    faults.push(text);
  };
  if (!sameCounts(counted, independent)) {
    fault(
      "count-mismatch",
      `its transcript holds ${countsText(counted)} between its two live observations, and the independent receipts of its session hold ${countsText(independent)}`
    );
  }
  if (step.setModel !== agent.setModel) {
    fault(
      "set-model-mismatch",
      `its set model is ${step.setModel ?? "-"}, and the settings give its role ${agent.setModel}`
    );
  }
  const stop = stopOf(step, observations, last.at);
  if (stop === undefined) {
    fault("no-stop", "no stop of its task was answered after its second live observation");
  } else {
    const retired = observations.filter((seen) => ofOrdinal(seen) && seen.retired);
    const early = retired.find((seen) => seen.asked <= stop.at);
    const end = step.endedAt;
    const beforeEnd = retired.find((seen) => seen.at < end);
    const unended = retired.find((seen) => !seen.ended);
    if (!observations.some((seen) => ofOrdinal(seen) && seen.ended && seen.asked > stop.at)) {
      fault(
        "not-ended",
        `its launch was not observed ended by a read asked after the stop was answered at ${stop.at}`
      );
    }
    if (early !== undefined) {
      fault(
        "retired-read-before-stop",
        `its launch was observed retired by a read asked at ${early.asked}, before the stop was answered at ${stop.at}`
      );
    }
    if (beforeEnd !== undefined) {
      fault(
        "retired-read-before-end",
        `its launch was observed retired by a read answered at ${beforeEnd.at}, before the launch's recorded end at ${end}`
      );
    }
    if (unended !== undefined) {
      fault(
        "retired-read-unended",
        `its launch was observed retired with no end by a read answered at ${unended.at}`
      );
    }
    if (step.endedAt < stop.asked) {
      fault("ended-before-stop", `its record ends at ${step.endedAt}, before the stop was asked`);
    }
  }
  if (faults.length > 0) {
    return judgement(
      faults.map((fault) => `FAIL: ${head}: ${fault}`),
      "FAIL",
      codes
    );
  }
  return judgement(
    [
      `PASS: ${head}: ${countsText(counted)} between its two live observations of session ${held.session}, then the stop and the stopped record`,
    ],
    "PASS",
    []
  );
}

interface Inputs {
  steps: Array<[string, string]>;
  workflows: Array<[string, string]>;
  events: Array<[string, string]>;
  verdicts: string;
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
    events: [],
    verdicts: "",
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
    } else if (flag === "--events" && index + 2 < argv.length) {
      inputs.events.push([argv[index + 1], argv[index + 2]]);
      index += 2;
    } else if (flag === "--verdicts" && index + 1 < argv.length) {
      inputs.verdicts = argv[++index];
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

interface RecordVerdict {
  comparison: string;
  harness: Harness;
  claim: string;
  issue: string;
  task: string;
  place: number;
  kind: string;
  ordinal: string;
  attempt: string;
  verdict: Verdict;
  codes: string[];
}

interface HarnessVerdict {
  comparison: string;
  harness: Harness;
  verdict: Verdict;
  code: string;
}

interface Checked {
  lines: string[];
  code: number;
  verdicts: Record<string, Verdict>;
  records: RecordVerdict[];
  harnesses: HarnessVerdict[];
}

function nativeWorkflows(steps: StepLine[], inputs: Inputs): Map<string, RecordedAttempt> {
  const issues: string[] = [];
  for (const [issue] of inputs.steps) {
    if (issues.includes(issue)) {
      throw new Unknown([`--steps names ${issue} twice`], { code: "steps-twice", issue });
    }
    issues.push(issue);
  }
  const given = new Map<string, string>();
  for (const [issue, path] of inputs.workflows) {
    if (!issues.includes(issue)) {
      throw new Unknown([`--workflow names ${issue}, which no --steps names`], {
        code: "workflow-unknown-issue",
        issue,
        file: path,
      });
    }
    if (given.has(issue)) {
      throw new Unknown([`--workflow names ${issue} twice, with ${given.get(issue)} and ${path}`], {
        code: "workflow-twice",
        issue,
        file: path,
      });
    }
    given.set(issue, path);
  }
  const logs = new Map<string, string>();
  for (const [issue, path] of inputs.events) {
    if (!issues.includes(issue)) {
      throw new Unknown([`--events names ${issue}, which no --steps names`], {
        code: "workflow-unknown-issue",
        issue,
        file: path,
      });
    }
    if (logs.has(issue)) {
      throw new Unknown([`--events names ${issue} twice, with ${logs.get(issue)} and ${path}`], {
        code: "workflow-twice",
        issue,
        file: path,
      });
    }
    logs.set(issue, path);
  }
  const recorded = new Map<string, RecordedAttempt>();
  for (const issue of issues) {
    const path = given.get(issue);
    if (path === undefined) {
      throw new Unknown([`no --workflow names ${issue}, and a task run needs one for each issue`], {
        code: "workflow-missing",
        issue,
      });
    }
    const log = logs.get(issue);
    if (log === undefined) {
      throw new Unknown(
        [`no --events names ${issue}, and a task run needs the event log of each issue`],
        {
          code: "workflow-missing",
          issue,
        }
      );
    }
    const held = recordedAttempts(issue, path, log, acceptances(issue, log));
    recordsAgree(
      issue,
      path,
      steps.filter((step) => step.issue === issue),
      held
    );
    for (const [key, attempt] of held) recorded.set(key, attempt);
  }
  return recorded;
}

function labelsAgree(
  steps: StepLine[],
  agents: Map<string, Agent>,
  recorded: Map<string, RecordedAttempt>
): void {
  const used = new Map<string, Map<string, string>>();
  for (const step of steps) {
    const held = recorded.get(recordedKey(step));
    if (held === undefined) continue;
    const sessions = used.get(step.agent) ?? new Map<string, string>();
    if (!sessions.has(held.session)) sessions.set(held.session, recordedKey(step));
    used.set(step.agent, sessions);
  }
  const owner = new Map<string, string>();
  for (const [claim, agent] of agents) {
    if (agent.sessions === undefined) {
      throw new Unknown(
        [
          `the agents file gives ${claim} no sessions, and a task run needs the session of each transcript`,
        ],
        { code: "session-labels-missing", claim }
      );
    }
    for (const session of agent.sessions) {
      const other = owner.get(session);
      if (other !== undefined) {
        throw new Unknown(
          [`the agents file gives the session ${session} to both ${other} and ${claim}`],
          {
            code: "session-label-shared",
            claim,
          }
        );
      }
      owner.set(session, claim);
    }
    const sessions = used.get(claim) ?? new Map<string, string>();
    for (const [session, record] of sessions) {
      if (!agent.sessions.includes(session)) {
        throw new Unknown(
          [
            `the workflow gives ${record} the session ${session}, and no transcript of ${claim} is of that session`,
          ],
          { code: "session-unlabelled", claim, record }
        );
      }
    }
    for (const session of agent.sessions) {
      if (!sessions.has(session)) {
        throw new Unknown(
          [
            `the agents file gives a transcript of ${claim} the session ${session}, and no record of ${claim} ran in it`,
          ],
          { code: "session-label-unused", claim }
        );
      }
    }
  }
}

function sessionTranscript(agent: Agent, session: string): Transcript {
  const files = agent.transcripts ?? [agent.transcript];
  return transcriptOf(files[(agent.sessions ?? []).indexOf(session)], agent.harness);
}

function nativeCheck(
  steps: StepLine[],
  agents: Map<string, Agent>,
  inputs: Inputs,
  recorded: Map<string, RecordedAttempt>
): Checked {
  const receipts = receiptsOf(inputs.receipts);
  const observations = observationsOf(inputs.observations);
  const transcripts = new Map<string, Transcript>();
  const taken: Native[] = [];
  for (const step of steps) {
    const agent = agents.get(step.agent);
    const held = recorded.get(recordedKey(step));
    if (agent === undefined || held === undefined) continue;
    const cached = `${step.agent} ${held.session}`;
    let transcript = transcripts.get(cached);
    if (transcript === undefined) {
      transcript = sessionTranscript(agent, held.session);
      transcripts.set(cached, transcript);
    }
    taken.push({ step, agent, held, transcript, endedAt: step.endedAt });
  }
  const records = new Map<string, RecordVerdict>();
  const harnessVerdicts: HarnessVerdict[] = [];
  const keep = (
    comparison: string,
    entry: Native,
    judged: { verdict: Verdict; codes: string[] }
  ) => {
    const key = `${comparison} ${recordedKey(entry.step)}`;
    const seen = records.get(key);
    if (seen === undefined) {
      records.set(key, {
        comparison,
        harness: entry.agent.harness,
        claim: entry.step.agent,
        issue: entry.step.issue,
        task: entry.step.task,
        place: entry.step.place,
        kind: entry.step.kind,
        ordinal: entry.step.attempt,
        attempt: entry.held.id,
        verdict: judged.verdict,
        codes: [...new Set(judged.codes)].sort(),
      });
      return;
    }
    const rank = (verdict: Verdict) => (verdict === "FAIL" ? 2 : verdict === "UNKNOWN" ? 1 : 0);
    if (rank(judged.verdict) > rank(seen.verdict)) seen.verdict = judged.verdict;
    seen.codes = [...new Set([...seen.codes, ...judged.codes])].sort();
  };
  const harnesses = [...new Set([...agents.values()].map((agent) => agent.harness))];
  const real: string[] = [];
  const live: string[] = [];
  let realUnknown = false;
  let liveUnknown = false;
  for (const harness of harnesses) {
    const ended = taken.filter(
      (entry) =>
        entry.agent.harness === harness &&
        (entry.step.result === "passed" || entry.step.result === "failed")
    );
    if (ended.length === 0) {
      real.push(`c-real: UNKNOWN: took no task record of harness ${harness} that its agent ended`);
      harnessVerdicts.push({
        comparison: "c-real",
        harness,
        verdict: "UNKNOWN",
        code: "no-ended-record",
      });
      realUnknown = true;
    }
    for (const entry of ended) {
      const judged = judgeNative("c-real", entry, receipts, inputs.lowerOne);
      if (judged.verdict === "UNKNOWN") realUnknown = true;
      real.push(...judged.lines);
      keep("c-real", entry, judged);
    }
    const stopped = taken.filter(
      (entry) => entry.agent.harness === harness && entry.step.result === "stopped"
    );
    if (stopped.length === 0) {
      live.push(`live-at-both-reads: UNKNOWN: took no stopped task record of harness ${harness}`);
      harnessVerdicts.push({
        comparison: "live-at-both-reads",
        harness,
        verdict: "UNKNOWN",
        code: "no-stopped-record",
      });
      liveUnknown = true;
    }
    for (const entry of stopped) {
      const judged = judgeNativeStop(entry, receipts, observations, inputs.lowerOne);
      if (judged.verdict === "UNKNOWN") liveUnknown = true;
      live.push(...judged.lines);
      keep("live-at-both-reads", entry, judged);
    }
  }
  const unheld: string[] = [];
  for (const entry of taken) {
    const whole = agentTranscript(entry.agent);
    for (const [which, model] of namedModels(entry.step)) {
      if (heldNative(whole, model)) continue;
      unheld.push(
        `FAIL: c-real: ${stepName(entry.step)}: its ${which} model ${model} is held by no entry of the transcripts of ${entry.step.agent}`
      );
      keep("c-real", entry, { verdict: "FAIL", codes: ["model-unheld"] });
    }
  }
  const verdict = (judged: string[], unknown: boolean): Verdict =>
    judged.some((line) => line.startsWith("FAIL: ")) ? "FAIL" : unknown ? "UNKNOWN" : "PASS";
  const realVerdict = unheld.length > 0 ? "FAIL" : verdict(real, realUnknown);
  const liveVerdict = verdict(live, liveUnknown);
  const lines = [
    ...real,
    ...unheld,
    ...live,
    `c-real: ${realVerdict}`,
    `live-at-both-reads: ${liveVerdict}`,
  ];
  return {
    lines,
    code: realVerdict === "PASS" ? 0 : realVerdict === "FAIL" ? 1 : 2,
    verdicts: { "c-real": realVerdict, "live-at-both-reads": liveVerdict },
    records: [...records.values()],
    harnesses: harnessVerdicts,
  };
}

function stepModelsCheck(argv: string[]): Checked {
  const inputs = inputsOf(argv);
  const steps = inputs.steps.flatMap(([issue, path]) => stepLines(issue, path));
  const agents = agentsOf(inputs.agents);
  if (inputs.receipts !== "") {
    const recorded = nativeWorkflows(steps, inputs);
    const named = new Map<string, string>();
    for (const [claim, agent] of agents) {
      if (agent.issue !== undefined && agent.agentKey !== undefined)
        named.set(`${agent.issue} ${agent.agentKey}`, claim);
    }
    const resolved = steps.map((step) => ({
      ...step,
      agent: named.get(`${step.issue} ${step.agent}`) ?? step.agent,
    }));
    const missingNative = [
      ...new Set(resolved.flatMap((step) => (agents.has(step.agent) ? [] : [step.agent]))),
    ];
    if (missingNative.length > 0) {
      throw new Unknown(missingNative.map((claim) => `no transcript of ${claim}`));
    }
    const counted = resolved.filter((step) => step.answers !== null);
    if (counted.length > 0) {
      throw new Unknown(
        counted.map(
          (step) => `${stepName(step)} carries counts, and a task run judges records without them`
        )
      );
    }
    labelsAgree(resolved, agents, recorded);
    return nativeCheck(resolved, agents, inputs, recorded);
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
  return {
    lines,
    code: realVerdict === "PASS" ? 0 : realVerdict === "FAIL" ? 1 : 2,
    verdicts: { "c-real": realVerdict, "live-at-both-reads": live.verdict },
    records: [],
    harnesses: [],
  };
}

if (import.meta.main) {
  const argv = process.argv.slice(2);
  const at = argv.indexOf("--verdicts");
  const verdictsFile = at === -1 ? "" : (argv[at + 1] ?? "");
  let result: Checked;
  let refused: (Refusal & { reasons: string[] }) | null = null;
  try {
    result = stepModelsCheck(argv);
  } catch (error) {
    const reasons =
      error instanceof Unknown ? error.reasons : [`the comparison stopped: ${String(error)}`];
    refused = { ...(error instanceof Unknown ? error.refusal : { code: "stopped" }), reasons };
    result = {
      lines: [
        ...reasons.map((reason) => `UNKNOWN: ${reason}`),
        "c-real: UNKNOWN",
        "live-at-both-reads: UNKNOWN",
      ],
      code: 2,
      verdicts: { "c-real": "UNKNOWN", "live-at-both-reads": "UNKNOWN" },
      records: [],
      harnesses: [],
    };
  }
  if (verdictsFile !== "") {
    const { verdicts, records, harnesses } = result;
    writeFileSync(
      verdictsFile,
      `${JSON.stringify({ refused, verdicts, records, harnesses }, null, 2)}\n`
    );
  }
  process.stdout.write(`${result.lines.join("\n")}\n`);
  process.exitCode = result.code;
}
