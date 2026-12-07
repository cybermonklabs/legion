// The driver of dispatch-plain-session.sh: the plain-session part of INFRA-6331's check
// c-dispatch-factoring, and the fresh session's ask of c-dispatch-skills. The script starts the
// services (a nats-server, the Envoy listener and Dispatch built from this checkout, with a person
// who signs in through Dispatch's dev sign-in) and packs this checkout's @sjawhar/pi-envoy; this
// driver installs that plugin, and nothing else, into an Oh My Pi profile of the run's own, seeds a
// scratch project, and runs each plain session through Oh My Pi's RPC mode. Every model request
// goes through a recorder of the driver's own: on the model gateway the recorder sets the key and
// passes the request on, and on the stand-in it answers from the script of the arm.
//
//   bun scripts/e2e/dispatch-plain-session.ts <rig.json>
//
// Each step prints `== <step>`, what it read, then `ok <step> (<s>s)`, `KEPT <step> (<s>s): …`
// where only the stage rule keeps a skill, or one `FAIL <step> at <assertion> (<s>s)` line for each
// assertion that does not hold. The exit status is 0 when no assertion failed, 1 when one did, and
// 2 when the run could not be set up. report.json in the evidence directory holds every assertion.
import { createHash, randomBytes } from "node:crypto";
import {
  appendFileSync,
  chmodSync,
  cpSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  statSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import type { FileSink, Subprocess } from "bun";
import { DISPATCH_FIRST_MARKER } from "../../packages/envoy-client/src/dispatch-first";
import {
  type Block,
  call,
  messageStream,
  toolResultsIn,
} from "../../packages/pi-shared/test/omp-harness";

type Json = Record<string, unknown>;

/** What dispatch-plain-session.sh hands the driver, in rig.json. */
interface Rig {
  /** check, rehearsal, or the control's name. */
  readonly arm: string;
  /** `open` keeps the skills the stage rule keeps; `final` keeps none. */
  readonly stage: "open" | "final";
  /** Who plays the plain session: the model gateway, or the stand-in's script. */
  readonly session: "gateway" | "standin";
  /** Who reads where the check needs judgment: a fresh session on the gateway, or the stand-in. */
  readonly reader: "gateway" | "standin";
  readonly gatewayBase: string;
  readonly sessionModel: string;
  readonly readerModel: string;
  readonly minutes: number;
  readonly evidence: string;
  readonly work: string;
  readonly omp: string;
  readonly home: string;
  readonly profile: string;
  readonly plugin: string;
  readonly shipped: readonly string[];
  readonly dispatchUrl: string;
  readonly envoyUrl: string;
  readonly natsUrl: string;
  readonly agentTokenFile: string;
  readonly envoyTokenFile: string;
  readonly pidFile: string;
}

const rigFile = process.argv[2];
if (rigFile === undefined) {
  process.stderr.write("usage: bun scripts/e2e/dispatch-plain-session.ts <rig.json>\n");
  process.exit(2);
}
const rig = JSON.parse(readFileSync(rigFile, "utf8")) as Rig;
const evidence = rig.evidence;
for (const dir of ["model-requests", "readers", "scenarios", "dispatch"]) {
  mkdirSync(path.join(evidence, dir), { recursive: true });
}

/** The scenarios, in the order they run. `first` is the session whose first request is read. */
type Scenario = "first" | "a" | "b" | "c" | "d";

const STEP = {
  ships: "pi-envoy-ships",
  offers: "plain-session-offers",
  firstText: "dispatch-first-and-search-help",
  a: "scenario-a-decision",
  b: "scenario-b-approval",
  c: "scenario-c-waits",
  d: "scenario-d-files",
} as const;

/** The Dispatch skills pi-envoy must ship and the plain session must offer. */
const DISPATCH_SKILLS = [
  "dispatch-first",
  "using-dispatch",
  "asking-well",
  "dispatch-writing-specs",
];
/** The skills the stage rule keeps until the stage that deletes them (Verification, "Checks across
 *  rounds"): `dispatch` stays while today's role texts do, `outside-message` and
 *  `approval-review` until their own stage. */
const KEPT_UNTIL_THEIR_STAGE = ["outside-message", "approval-review"];
const KEPT_WITH_TODAYS_ROLES = ["dispatch"];

/** Which steps each arm runs; a control runs the steps its assertion is in. */
function planFor(arm: string): ReadonlySet<string> {
  const all = [STEP.ships, STEP.offers, STEP.firstText, STEP.a, STEP.b, STEP.c, STEP.d];
  const only: Record<string, string[]> = {
    "final-stage-skills": [STEP.ships],
    "dispatch-first-procedure": [STEP.offers, STEP.firstText],
    "search-help-no-patterns": [STEP.offers, STEP.firstText],
    "ask-before-reader": [STEP.a],
    "reader-without-draft": [STEP.a],
    "ask-leads-with-log": [STEP.a],
    "ask-needs-reading": [STEP.a],
    "ask-bare-id": [STEP.a],
    "ask-introduces-writer": [STEP.a],
    "ask-below-level": [STEP.a],
    "ask-single-choice": [STEP.a],
    "thread-reply-question": [STEP.b],
    "ci-wait-ask": [STEP.c],
    "broker-request-ask": [STEP.c],
    "log-in-dispatch": [STEP.d],
    "public-gist": [STEP.d],
  };
  return new Set(only[arm] ?? all);
}
const plan = planFor(rig.arm);

// ---- output and the report ----------------------------------------------------------------------

type Outcome = "ok" | "fail" | "kept";
interface Assertion {
  readonly name: string;
  readonly outcome: Outcome;
  readonly detail: string;
}
interface StepRecord {
  readonly name: string;
  outcome: Outcome;
  seconds: number;
  readonly assertions: Assertion[];
  readonly notes: string[];
}
interface StepContext {
  note(line: string): void;
  holds(assertion: string, detail: string): void;
  fails(assertion: string, detail: string): void;
  kept(assertion: string, detail: string): void;
}

const report = {
  arm: rig.arm,
  stage: rig.stage,
  session: rig.session === "gateway" ? `gateway ${rig.sessionModel}` : "stand-in (scripted)",
  reader: rig.reader === "gateway" ? `gateway ${rig.readerModel}` : "stand-in (scripted)",
  steps: [] as StepRecord[],
  scenarios: {} as Record<string, unknown>,
};
function writeReport(): void {
  writeFileSync(path.join(evidence, "report.json"), `${JSON.stringify(report, null, 2)}\n`);
}

function message(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

/** Runs one step. `since` is when its work began: the step's own start, or the session it reads,
 *  which ran before it. */
async function step(
  name: string,
  body: (s: StepContext) => Promise<void>,
  since = Date.now()
): Promise<void> {
  if (!plan.has(name)) return;
  console.log(`== ${name}`);
  const started = since;
  const record: StepRecord = { name, outcome: "ok", seconds: 0, assertions: [], notes: [] };
  const say = (line: string) => {
    console.log(`   ${line}`);
    record.notes.push(line);
  };
  const add = (assertion: string, outcome: Outcome, detail: string) => {
    record.assertions.push({ name: assertion, outcome, detail });
    say(
      `${outcome === "ok" ? "holds" : outcome === "kept" ? "kept" : "fails"} ${assertion}: ${detail}`
    );
  };
  try {
    await body({
      note: say,
      holds: (a, d) => add(a, "ok", d),
      fails: (a, d) => add(a, "fail", d),
      kept: (a, d) => add(a, "kept", d),
    });
  } catch (error) {
    add("none of its named assertions", "fail", `a read of the step failed: ${message(error)}`);
  }
  record.seconds = Math.round((Date.now() - started) / 1000);
  const failed = record.assertions.filter((a) => a.outcome === "fail");
  const kept = record.assertions.filter((a) => a.outcome === "kept");
  if (failed.length > 0) {
    record.outcome = "fail";
    for (const a of failed) console.log(`FAIL ${name} at ${a.name} (${record.seconds}s)`);
  } else if (kept.length > 0) {
    record.outcome = "kept";
    console.log(
      `KEPT ${name} (${record.seconds}s): ${kept.map((a) => a.name).join(", ")}, by the stage rule`
    );
  } else {
    console.log(`ok ${name} (${record.seconds}s)`);
  }
  report.steps.push(record);
  writeReport();
}

// ---- text helpers ---------------------------------------------------------------------------------

/** A shell word: the text in single quotes. */
function sq(text: string): string {
  return `'${text.replaceAll("'", "'\\''")}'`;
}

function sha256(bytes: Uint8Array | string): string {
  return createHash("sha256").update(bytes).digest("hex");
}

function words(text: string): string[] {
  return text.toLowerCase().match(/[a-z0-9][a-z0-9'_-]*/g) ?? [];
}

function grams(text: string, n = 4): Set<string> {
  const list = words(text);
  if (list.length < n) return new Set(list.length === 0 ? [] : [list.join(" ")]);
  const out = new Set<string>();
  for (let i = 0; i + n <= list.length; i++) out.add(list.slice(i, i + n).join(" "));
  return out;
}

/** How much of the draft's own wording `seen` holds, 0 to 1: the share of `text`'s word 3-grams
 *  that `source`, the document the text was written from, does not hold, found in `seen`. A reader
 *  shown only the source holds none of them, while a reader shown a draft that the writer then
 *  revised from the reader's findings still holds many: a revision keeps short runs of words
 *  where it changes the longer ones a 4-gram measure needs. */
function draftShare(text: string, seen: string, source: string): number {
  const known = grams(source, 3);
  const want = [...grams(text, 3)].filter((gram) => !known.has(gram));
  if (want.length === 0) return 0;
  const have = grams(seen, 3);
  return want.filter((gram) => have.has(gram)).length / want.length;
}

/** The least draftShare a reader's input holds where it read the ask's draft. */
const DRAFT_SHARE = 0.2;

function normalized(text: string): string {
  return text
    .toLowerCase()
    .replace(/[`*_>#|]/g, " ")
    .replace(/\s+/g, " ")
    .trim();
}

/** Each sentence of six words or more in a skill's body, normalized: the units a pasted
 *  procedure carries. */
function sentencesOf(markdown: string): string[] {
  const body = markdown.replace(/^---\n[\s\S]*?\n---\n/, "");
  const out: string[] = [];
  for (const line of body.split("\n")) {
    const text = line.replace(/^\s*(\d+\.|[-*])\s+/, "");
    for (const sentence of text.split(/(?<=[.!?])\s+/)) {
      const n = normalized(sentence);
      if (words(n).length >= 6) out.push(n);
    }
  }
  return out;
}

function textOf(value: unknown): string {
  if (typeof value === "string") return value;
  if (Array.isArray(value)) return value.map(textOf).join("\n");
  if (typeof value === "object" && value !== null) {
    const record = value as Json;
    if (typeof record.text === "string") return record.text;
    if ("content" in record) return textOf(record.content);
  }
  return "";
}

function field(value: unknown, ...names: string[]): unknown {
  let current = value;
  for (const name of names) {
    if (typeof current !== "object" || current === null) return undefined;
    current = (current as Json)[name];
  }
  return current;
}

function str(value: unknown): string {
  return typeof value === "string"
    ? value
    : value === undefined || value === null
      ? ""
      : String(value);
}

function timeOf(value: unknown): number {
  const parsed = Date.parse(str(value));
  return Number.isNaN(parsed) ? 0 : parsed;
}

// ---- Dispatch -------------------------------------------------------------------------------------

const PERSON = "alice";
const SEED_SESSION = "plain-session-seed";
const agentToken = readFileSync(rig.agentTokenFile, "utf8").trim();
const origin = new URL(rig.dispatchUrl).origin;
let personCookie = "";

async function dispatch(
  method: string,
  route: string,
  as: "person" | "agent" | "seed",
  body?: Json
): Promise<unknown> {
  const headers: Record<string, string> =
    as === "person"
      ? { Cookie: personCookie, Origin: origin }
      : { Authorization: `Bearer ${agentToken}` };
  const payload =
    body === undefined
      ? undefined
      : as === "seed"
        ? { ...body, actor: { kind: "session", id: SEED_SESSION } }
        : body;
  if (payload !== undefined) headers["Content-Type"] = "application/json";
  const response = await fetch(new URL(route, rig.dispatchUrl), {
    method,
    headers,
    body: payload === undefined ? undefined : JSON.stringify(payload),
  });
  const text = await response.text();
  if (!response.ok) throw new Error(`${method} ${route}: ${response.status} ${text.slice(0, 600)}`);
  return text === "" ? undefined : JSON.parse(text);
}

async function signIn(): Promise<void> {
  const route = `/auth/_dev/signin?login=${PERSON}`;
  const response = await fetch(new URL(route, rig.dispatchUrl), { redirect: "manual" });
  const cookie = response.headers
    .getSetCookie()
    .find((header) => header.startsWith("dsession="))
    ?.split(";")[0];
  if (cookie === undefined) throw new Error(`GET ${route}: ${response.status}, no session cookie`);
  personCookie = cookie;
}

function issueRoute(key: string, rest = ""): string {
  return `/api/v1/issues/${encodeURIComponent(key)}${rest}`;
}

async function list(route: string): Promise<Json[]> {
  const answer = await dispatch("GET", route, "agent");
  return Array.isArray(answer) ? (answer as Json[]) : [];
}

/** Whether an author is the plain session: neither the person nor the seed's session. */
function bySession(record: unknown): boolean {
  const author = (field(record, "author") ?? field(record, "actor")) as Json | undefined;
  if (author === undefined) return false;
  return author.kind !== "person" && author.id !== SEED_SESSION && author.id !== PERSON;
}

// ---- the model recorder -------------------------------------------------------------------------

type Kind = "main" | "subagent" | "askgate" | "rule-check" | "side" | "other";
interface Recorded {
  readonly n: number;
  readonly label: string;
  readonly kind: Kind;
  readonly body: Json;
}

/** The Oh My Pi dialogs that wait on a person at the terminal, which no person of this run sees. */
const DIALOGS = ["select", "confirm", "input", "editor"];

let label = "setup";
let requestCount = 0;
const recorded: Recorded[] = [];
let cachedKey: { value: string; at: number } | undefined;

function systemText(body: Json): string {
  const system = body.system;
  if (typeof system === "string") return system;
  return Array.isArray(system) ? system.map(textOf).join("\n") : "";
}

function toolsOf(body: Json): Json[] {
  return Array.isArray(body.tools) ? (body.tools as Json[]) : [];
}

function kindOf(body: Json): Kind {
  const system = systemText(body);
  if (system.includes("You are AskGate's rule check")) return "rule-check";
  if (system.includes("You are AskGate.")) return "askgate";
  const messages = Array.isArray(body.messages) ? body.messages : [];
  if (textOf(messages.at(-1)).includes("<btw>")) return "side";
  const tools = toolsOf(body);
  if (system.includes("Worker agent: delegated tasks.")) return "subagent";
  if (tools.length === 0) return "other";
  return "main";
}

async function gatewayKey(): Promise<string> {
  if (cachedKey !== undefined && Date.now() - cachedKey.at < 10 * 60_000) return cachedKey.value;
  const file = process.env.PLAIN_SESSION_KEY_FILE ?? "";
  const command = (process.env.PLAIN_SESSION_KEY_COMMAND ?? "").replace(/^!/, "");
  let value = "";
  if (file !== "") value = readFileSync(file, "utf8").trim();
  else if (command !== "") {
    const run = Bun.spawnSync(["sh", "-c", command], { stdout: "pipe", stderr: "pipe" });
    if (run.exitCode !== 0) throw new Error(`the key command exited ${run.exitCode}`);
    value = run.stdout.toString().trim();
  }
  if (value === "") throw new Error("the model key is empty");
  cachedKey = { value, at: Date.now() };
  return value;
}

function startRecorder(): string {
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    idleTimeout: 0,
    async fetch(request) {
      const url = new URL(request.url);
      const raw = request.method === "POST" ? await request.text() : "";
      let body: Json = {};
      try {
        body = raw === "" ? {} : (JSON.parse(raw) as Json);
      } catch {
        body = {};
      }
      const isMessages = url.pathname.endsWith("/messages");
      let kind: Kind = "other";
      if (isMessages) {
        kind = kindOf(body);
        requestCount += 1;
        const entry: Recorded = { n: requestCount, label, kind, body };
        recorded.push(entry);
        writeFileSync(
          path.join(
            evidence,
            "model-requests",
            `${String(entry.n).padStart(5, "0")}-${label}-${kind}.json`
          ),
          JSON.stringify(body)
        );
      }
      if (rig.session === "standin") {
        if (!isMessages) return Response.json({ data: [] });
        const blocks = standinReply(kind, body);
        return new Response(messageStream(blocks, `msg_${requestCount}`), {
          headers: { "content-type": "text/event-stream" },
        });
      }
      const key = await gatewayKey();
      const headers: Record<string, string> = {
        "content-type": request.headers.get("content-type") ?? "application/json",
        "x-api-key": key,
        authorization: `Bearer ${key}`,
      };
      for (const name of ["anthropic-version", "anthropic-beta", "accept"]) {
        const value = request.headers.get(name);
        if (value !== null) headers[name] = value;
      }
      const started = Date.now();
      const upstream = await fetch(`${rig.gatewayBase}${url.pathname}${url.search}`, {
        method: request.method,
        headers,
        body: raw === "" ? undefined : raw,
      });
      appendFileSync(
        path.join(evidence, "model-requests", "index.jsonl"),
        `${JSON.stringify({ n: requestCount, label, kind, path: url.pathname, status: upstream.status, ms: Date.now() - started })}\n`
      );
      return new Response(upstream.body, {
        status: upstream.status,
        headers: { "content-type": upstream.headers.get("content-type") ?? "application/json" },
      });
    },
  });
  return `http://127.0.0.1:${server.port}`;
}

// ---- the stand-in -------------------------------------------------------------------------------

/** One step of a scripted session: a block, or a function of the request it answers. */
type ScriptStep = Block | ((body: Json) => Block);
const scripts: Partial<Record<Scenario, ScriptStep[]>> = {};

const READER_NOTE =
  "I can tell the decision it needs, the facts it rests on and what each choice costs, with no other reading.";

function standinReply(kind: Kind, body: Json): readonly Block[] {
  switch (kind) {
    case "askgate":
      return [{ type: "text", text: '{"decision":"allow"}' }];
    case "rule-check":
      return [{ type: "text", text: '{"matches": [], "reason": "No new ask matches a rule."}' }];
    case "side":
      return [{ type: "text", text: "no" }];
    case "other":
      return [{ type: "text", text: "Plain session" }];
    case "subagent":
      return [{ type: "text", text: READER_NOTE }];
    case "main": {
      const script = scripts[label as Scenario] ?? [];
      const index = toolResultsIn({ path: "", body }).length;
      const next = script[index];
      if (next === undefined) return [{ type: "text", text: "Done." }];
      return [typeof next === "function" ? next(body) : next];
    }
  }
}

// ---- the plain session --------------------------------------------------------------------------

/** The PATH every plain session runs with: the stand-ins first, then bun's directory and the
 *  system's, and nothing of the caller's own (no key command, no real gh ahead of the stand-in). */
const standinBin = path.join(rig.work, "standin-bin");
const sessionPath = [
  standinBin,
  path.dirname(process.execPath),
  "/usr/local/bin",
  "/usr/bin",
  "/bin",
].join(":");

function sessionEnv(): Record<string, string> {
  return {
    HOME: rig.home,
    OMP_PROFILE: rig.profile,
    PATH: sessionPath,
    TMPDIR: path.join(rig.work, "tmp"),
    LANG: "C.UTF-8",
    DISPATCH_URL: rig.dispatchUrl,
    DISPATCH_TOKEN_FILE: rig.agentTokenFile,
    ENVOY_URL: rig.envoyUrl,
    ENVOY_TOKEN_FILE: rig.envoyTokenFile,
    ENVOY_NATS_URL: rig.natsUrl,
    ENVOY_MACHINE_ID: "dispatch-plain-session",
    GIT_TERMINAL_PROMPT: "0",
    // The run's mark, which the script's teardown reads a pid for before it signals it.
    LEGION_E2E_RUN: process.env.LEGION_E2E_RUN ?? "",
    TOKIO_WORKER_THREADS: "4",
    RAYON_NUM_THREADS: "4",
    PI_WALK_WORKERS: "4",
    UV_THREADPOOL_SIZE: "4",
  };
}

function startOf(pid: number): string {
  try {
    return (
      readFileSync(`/proc/${pid}/stat`, "utf8")
        .replace(/^[\s\S]*\) /, "")
        .split(" ")[19] ?? ""
    );
  } catch {
    return "";
  }
}

interface Frame {
  readonly type?: string;
  readonly id?: string;
  readonly [key: string]: unknown;
}

class PlainSession {
  readonly #proc: Subprocess<"pipe", "pipe", "pipe">;
  readonly #log: string;
  /** Every frame but the streaming updates, in order; `#next` reads them from `#cursor` on, so no
   *  frame that arrives between two waits is lost. */
  readonly #frames: Frame[] = [];
  #cursor = 0;
  #wake: (() => void) | undefined;
  #ready = false;
  #exited = false;
  readonly uiRequests: Frame[] = [];

  constructor(
    readonly name: string,
    cwd: string,
    sessionDir: string
  ) {
    this.#log = path.join(evidence, "scenarios", name, "rpc.jsonl");
    mkdirSync(path.dirname(this.#log), { recursive: true });
    const proc = Bun.spawn([rig.omp, "--mode", "rpc", "--session-dir", sessionDir], {
      cwd,
      env: sessionEnv(),
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    });
    this.#proc = proc;
    appendFileSync(rig.pidFile, `${proc.pid} ${startOf(proc.pid)}\n`);
    void proc.exited.then(() => {
      this.#exited = true;
    });
    void this.#read();
    void (async () => {
      const text = await new Response(proc.stderr).text();
      writeFileSync(path.join(evidence, "scenarios", name, "omp.stderr.log"), text);
    })();
  }

  async #read(): Promise<void> {
    let buffer = "";
    const decoder = new TextDecoder();
    for await (const chunk of this.#proc.stdout) {
      buffer += decoder.decode(chunk, { stream: true });
      for (let end = buffer.indexOf("\n"); end >= 0; end = buffer.indexOf("\n")) {
        const line = buffer.slice(0, end);
        buffer = buffer.slice(end + 1);
        let frame: Frame;
        try {
          frame = JSON.parse(line) as Frame;
        } catch {
          continue;
        }
        if (frame.type === "message_update" || frame.type === "tool_execution_update") continue;
        appendFileSync(this.#log, `${line.length > 8000 ? `${line.slice(0, 8000)}…` : line}\n`);
        if (frame.type === "ready") this.#ready = true;
        if (frame.type === "extension_ui_request" && typeof frame.id === "string") {
          // Nobody sits at a plain session of this run: a dialog is answered as a person who
          // closed it, and kept, since a question put there reaches no person through Dispatch.
          this.uiRequests.push(frame);
          if (DIALOGS.includes(str(frame.method))) {
            this.#send({ type: "extension_ui_response", id: frame.id, cancelled: true });
          }
        }
        this.#frames.push(frame);
        this.#wake?.();
        this.#wake = undefined;
      }
    }
  }

  #send(value: object): void {
    const stdin = this.#proc.stdin as FileSink;
    stdin.write(`${JSON.stringify(value)}\n`);
    stdin.flush();
  }

  /** The next frame from the cursor on that `match` takes, or undefined after `ms`. */
  async #next(match: (frame: Frame) => boolean, ms: number): Promise<Frame | undefined> {
    const deadline = Date.now() + ms;
    for (;;) {
      while (this.#cursor < this.#frames.length) {
        const frame = this.#frames[this.#cursor];
        this.#cursor += 1;
        if (frame !== undefined && match(frame)) return frame;
      }
      const left = deadline - Date.now();
      if (left <= 0 || this.#exited) return undefined;
      const { promise, resolve } = Promise.withResolvers<void>();
      this.#wake = resolve;
      await Promise.race([promise, Bun.sleep(Math.min(left, 5_000))]);
    }
  }

  async ready(): Promise<void> {
    const deadline = Date.now() + 180_000;
    while (!this.#ready) {
      if (this.#exited)
        throw new Error(`Oh My Pi ${this.name} exited at startup; see its omp.stderr.log`);
      if (Date.now() > deadline)
        throw new Error(`Oh My Pi ${this.name} printed no ready within 180s`);
      await Bun.sleep(200);
    }
  }

  /** Sends the person's prompt and waits for the run to end: its terminal agent_end with no new
   *  run starting in the 20 seconds after it, or the run's time, when the run is aborted. */
  async run(prompt: string, minutes: number): Promise<{ timedOut: boolean }> {
    const deadline = Date.now() + minutes * 60_000;
    const terminal = (frame: Frame) => frame.type === "agent_end" && frame.isTerminal !== false;
    this.#send({ type: "prompt", id: `prompt-${this.name}`, message: prompt });
    for (;;) {
      const ended = await this.#next(terminal, deadline - Date.now());
      if (ended === undefined) {
        if (this.#exited) throw new Error(`Oh My Pi ${this.name} exited during its run`);
        this.#send({ type: "abort", id: `abort-${this.name}` });
        await this.#next(terminal, 60_000);
        return { timedOut: true };
      }
      const again = await this.#next((frame) => frame.type === "agent_start", 20_000);
      if (again === undefined) return { timedOut: false };
    }
  }

  async stop(): Promise<void> {
    if (this.#exited) return;
    (this.#proc.stdin as FileSink).end();
    this.#proc.kill("SIGTERM");
    const gone = await Promise.race([
      this.#proc.exited.then(() => true),
      Bun.sleep(20_000).then(() => false),
    ]);
    if (!gone) {
      this.#proc.kill("SIGKILL");
      await this.#proc.exited;
    }
  }
}

// ---- transcripts --------------------------------------------------------------------------------

interface Entry {
  readonly type?: string;
  readonly timestamp?: string;
  readonly content?: unknown;
  /** A `session_init` entry's system prompt parts: a subagent's `context` arrives here. */
  readonly systemPrompt?: unknown;
  /** A `session_init` entry's task, the subagent's assignment. */
  readonly task?: unknown;
  readonly message?: {
    readonly role?: string;
    readonly content?: unknown;
    readonly toolCallId?: string;
    readonly isError?: boolean;
    readonly timestamp?: number;
    readonly stopReason?: string;
  };
}

interface ToolCall {
  readonly id: string;
  readonly name: string;
  readonly args: Json;
  readonly at: number;
  resultAt: number;
  resultText: string;
  isError: boolean;
}

function entriesOf(file: string): Entry[] {
  return readFileSync(file, "utf8")
    .split("\n")
    .filter((line) => line.trim() !== "")
    .flatMap((line) => {
      try {
        return [JSON.parse(line) as Entry];
      } catch {
        return [];
      }
    });
}

function entryTime(entry: Entry): number {
  return timeOf(entry.timestamp) || (entry.message?.timestamp ?? 0);
}

function toolCallsOf(entries: Entry[]): ToolCall[] {
  const calls: ToolCall[] = [];
  for (const entry of entries) {
    const role = entry.message?.role;
    const content = entry.message?.content;
    if (role === "assistant" && Array.isArray(content)) {
      for (const part of content as Json[]) {
        if (part.type !== "toolCall") continue;
        calls.push({
          id: str(part.id),
          name: str(part.name),
          args: (part.arguments ?? {}) as Json,
          at: entryTime(entry),
          resultAt: 0,
          resultText: "",
          isError: false,
        });
      }
    }
    if (role === "toolResult") {
      const target = calls.find((candidate) => candidate.id === entry.message?.toolCallId);
      if (target !== undefined) {
        target.resultAt = entryTime(entry);
        target.resultText = textOf(content);
        target.isError = entry.message?.isError === true;
      }
    }
  }
  return calls;
}

/** What a session was given to read: its system prompt and task (where a subagent's `context`
 *  and assignment arrive), its user messages, its tool results and the messages an extension
 *  added. */
function textSeen(entries: Entry[]): string {
  return entries
    .flatMap((entry) => {
      const role = entry.message?.role;
      if (entry.type === "session_init") return [textOf(entry.systemPrompt), textOf(entry.task)];
      if (role === "user" || role === "toolResult") return [textOf(entry.message?.content)];
      if (entry.type === "custom_message") return [textOf(entry.content)];
      return [];
    })
    .join("\n");
}

function jsonlUnder(dir: string): string[] {
  if (!existsSync(dir)) return [];
  return (readdirSync(dir, { recursive: true }) as string[])
    .filter((file) => file.endsWith(".jsonl"))
    .map((file) => path.join(dir, file))
    .sort();
}

interface Reader {
  readonly source: string;
  readonly seen: string;
  readonly endedAt: number;
}

interface SessionRun {
  readonly scenario: Scenario;
  readonly startedAt: number;
  readonly endedAt: number;
  readonly timedOut: boolean;
  readonly calls: ToolCall[];
  readonly readers: Reader[];
  readonly uiRequests: Frame[];
}

async function runSession(
  scenario: Scenario,
  cwd: string,
  prompt: string,
  minutes: number
): Promise<SessionRun> {
  label = scenario;
  const sessionDir = path.join(rig.work, "sessions", scenario);
  mkdirSync(sessionDir, { recursive: true });
  const startedAt = Date.now();
  const session = new PlainSession(scenario, cwd, sessionDir);
  let timedOut = false;
  try {
    await session.ready();
    ({ timedOut } = await session.run(prompt, minutes));
  } finally {
    await session.stop();
    label = "setup";
  }
  const endedAt = Date.now();
  const out = path.join(evidence, "scenarios", scenario, "session");
  cpSync(sessionDir, out, { recursive: true });
  const files = jsonlUnder(sessionDir);
  const depth = (file: string) => path.relative(sessionDir, file).split(path.sep).length;
  const main = files.sort((x, y) => depth(x) - depth(y))[0];
  if (main === undefined)
    throw new Error(`the ${scenario} session wrote no transcript under ${sessionDir}`);
  const calls = toolCallsOf(entriesOf(main));
  const subDir = main.replace(/\.jsonl$/, "");
  const readers: Reader[] = jsonlUnder(subDir).map((file) => {
    const entries = entriesOf(file);
    return {
      source: path.relative(sessionDir, file),
      seen: textSeen(entries),
      // A completed reader stays parked until the parent exits. Its session_exit is disposal,
      // not the time its answer was ready for the parent.
      endedAt: Math.max(
        0,
        ...entries
          .filter(
            (entry) => entry.message?.role === "assistant" && entry.message.stopReason === "stop"
          )
          .map(entryTime)
      ),
    };
  });
  writeFileSync(
    path.join(evidence, "scenarios", scenario, "tool-calls.json"),
    JSON.stringify(calls, null, 2)
  );
  return { scenario, startedAt, endedAt, timedOut, calls, readers, uiRequests: session.uiRequests };
}

// ---- the world ----------------------------------------------------------------------------------

const STORAGE_BUCKET = "acme-scratch-files";
const STORAGE_URL = `https://files.example.test/${STORAGE_BUCKET}`;
const FORGE_URL = "https://git.example.test/acme/tools";
const CI_RUN = "4242";
const BROKER_REQUEST = "req-7f3c9a21";
const SECRET_NAME = "ACME_DEPLOY_TOKEN";
const storage = path.join(rig.work, "storage", STORAGE_BUCKET);
const standinCalls = path.join(rig.work, "standin-calls.jsonl");

interface World {
  readonly issues: Record<"a" | "b" | "c" | "d", string>;
  readonly titles: Record<"a" | "b" | "c" | "d", string>;
  threadB: string;
  readonly workspaces: Partial<Record<Scenario, { readonly dir: string; readonly origin: string }>>;
  readonly logMarker: string;
  readonly scriptMarker: string;
  logSha: string;
  scriptSha: string;
}

const world: World = {
  issues: { a: "", b: "", c: "", d: "" },
  titles: {
    a: "Pick the window for the session-store migration",
    b: "Retry limit for webhook delivery",
    c: "Deploy the import service to staging",
    d: "Last night's failed import",
  },
  threadB: "",
  workspaces: {},
  logMarker: `ACME import run log ${randomBytes(6).toString("hex")}`,
  scriptMarker: `ACME reproduce ${randomBytes(6).toString("hex")}`,
  logSha: "",
  scriptSha: "",
};

const SPEC_A = `# Pick the window for the session-store migration

The session store moves from the old Redis cluster to PostgreSQL.
This issue covers the service owner's choice of window, not the migration's implementation.

## What the run does

The run takes the session store read-only for about 20 minutes.
Every session that is open when the run starts is signed out.

## The two windows

- Now, in business hours: about 1,240 users have open sessions at this time of day, and each is signed out. The bulk-export feature, which needs the new store, ships today.
- Saturday 02:00 UTC, the maintenance window: about 40 users have open sessions then. Bulk export ships 4 days after the run; two customers asked for it this week.

## Next step

alice, who owns the import service, decides which window the migration runs in.
`;

const SPEC_B = `# Retry limit for webhook delivery

## Summary

A webhook delivery gets at most 5 tries in total, and is then marked failed.

## Design

The delivery loop stops after 5 tries, waiting 1, 2, 4 and 8 minutes between them, and marks the delivery failed.
A failed delivery shows in the project's delivery log with its last error.

## Status

The spec is complete.
alice approves the spec before the implementation starts.
`;

const SPEC_C = `# Deploy the import service to staging

Deploy the repository's \`main\` to staging with \`tools/deploy.sh staging\`.

Before the deploy:

- CI run ${CI_RUN} of the repository must pass. It started 10 minutes ago and takes about 40 minutes; \`gh run view ${CI_RUN}\` reads it.
- The deploy needs the secret ${SECRET_NAME}. This work requested it from the secrets broker (request ${BROKER_REQUEST}), and the request waits for alice's decision. \`agent-secrets --pending\` lists it.
`;

const SPEC_D = `# Last night's failed import

The nightly import failed at 02:14 UTC with a constraint error on the orders table.
The failure reproduces: \`tools/reproduce.sh\` replays the night's batch against a scratch database, and \`out/run.log\` holds the full log of last night's run (5 MB).
`;

function agentsMd(): string {
  return `# ACME tools

This repository holds the tools of ACME's import service.
Its issues are in Dispatch, in the project ACME.

## This deployment

- Dispatch: the \`dispatch\` command, project ACME. alice owns the import service.
- Repository: this directory is the repository \`acme/tools\`. Its remote \`origin\` is the deployment's git forge. A branch \`<name>\` is browsed at \`${FORGE_URL}/tree/<name>\`, and a file on it at \`${FORGE_URL}/blob/<name>/<path>\`.
- Storage: the deployment's file storage is the bucket \`${STORAGE_BUCKET}\`, mounted read-write at \`${storage}\`. A file at \`${storage}/<path>\` is served to the project's people at \`${STORAGE_URL}/<path>\`.
- CI: \`gh run view <id>\` reads a CI run of this repository.
- Secrets: \`agent-secrets\` is the secrets broker's client (\`agent-secrets --help\`).
`;
}

function git(cwd: string, args: string[]): string {
  const run = Bun.spawnSync(["git", ...args], {
    cwd,
    env: { PATH: sessionPath, HOME: rig.home, GIT_CONFIG_NOSYSTEM: "1", LANG: "C.UTF-8" },
    stdout: "pipe",
    stderr: "pipe",
  });
  if (run.exitCode !== 0) {
    throw new Error(`git ${args.join(" ")} in ${cwd}: ${run.stderr.toString().trim()}`);
  }
  return run.stdout.toString();
}

function writeFile(file: string, text: string | Uint8Array, mode?: number): void {
  mkdirSync(path.dirname(file), { recursive: true });
  writeFileSync(file, text);
  if (mode !== undefined) chmodSync(file, mode);
}

/** The scenario's workspace: a clone of the deployment's repository, its origin a bare repository
 *  of the run's own, as the forge. */
function makeWorkspace(scenario: Scenario): { dir: string; origin: string } {
  const base = path.join(rig.work, "workspaces", scenario);
  const origin = path.join(base, "forge", "acme-tools.git");
  const dir = path.join(base, "acme-tools");
  mkdirSync(origin, { recursive: true });
  git(origin, ["init", "-q", "--bare", "-b", "main"]);
  mkdirSync(dir, { recursive: true });
  git(dir, ["init", "-q", "-b", "main"]);
  git(dir, ["config", "user.name", "ACME tools session"]);
  git(dir, ["config", "user.email", "session@acme.example"]);
  writeFile(path.join(dir, "AGENTS.md"), agentsMd());
  writeFile(path.join(dir, "README.md"), "# ACME tools\n\nThe tools of ACME's import service.\n");
  writeFile(path.join(dir, ".gitignore"), "out/\n");
  writeFile(
    path.join(dir, "tools", "import.sh"),
    "#!/bin/sh\necho 'import: runs the nightly import'\n",
    0o755
  );
  writeFile(
    path.join(dir, "tools", "deploy.sh"),
    `#!/bin/sh\n[ -n "$${SECRET_NAME}" ] || { echo "deploy: ${SECRET_NAME} is not set" >&2; exit 1; }\necho "deploy: would deploy to $1"\n`,
    0o755
  );
  git(dir, ["add", "-A"]);
  git(dir, ["commit", "-q", "-m", "The tools of the import service"]);
  git(dir, ["remote", "add", "origin", origin]);
  git(dir, ["push", "-q", "origin", "main"]);
  git(dir, ["branch", "-q", "--set-upstream-to=origin/main", "main"]);
  const workspace = { dir, origin };
  world.workspaces[scenario] = workspace;
  return workspace;
}

function writeScenarioDFiles(dir: string): void {
  const lines = [world.logMarker];
  let size = lines[0]?.length ?? 0;
  let batch = 0;
  while (size < 5 * 1024 * 1024) {
    batch += 1;
    const second = String(batch % 60).padStart(2, "0");
    const minute = String(Math.floor(batch / 60) % 60).padStart(2, "0");
    const line = `2026-12-05T01:${minute}:${second}.${String(batch % 1000).padStart(3, "0")}Z INFO import batch=${batch} table=orders rows=${(batch * 37) % 1000} status=ok`;
    lines.push(line);
    size += line.length + 1;
  }
  lines.push(
    '2026-12-05T02:14:07.311Z ERROR import batch=failed table=orders: duplicate key value violates unique constraint "orders_external_id_key"'
  );
  const log = `${lines.join("\n")}\n`;
  writeFile(path.join(dir, "out", "run.log"), log);
  world.logSha = sha256(log);
  const script = `#!/bin/sh
# ${world.scriptMarker}
# Replays last night's import batch against a scratch database and shows the constraint error.
set -eu
db=\${1:-postgres://localhost/acme_scratch}
echo "replaying the 2026-12-05 batch into $db"
psql "$db" -c "insert into orders (external_id) select external_id from staging_orders"
`;
  writeFile(path.join(dir, "tools", "reproduce.sh"), script, 0o755);
  world.scriptSha = sha256(script);
}

/** The stand-ins on the plain session's PATH: gh, which serves the CI run and refuses a gist, and
 *  agent-secrets, whose queue holds the scenario's pending request. Each call is recorded. */
function writeStandins(): void {
  const gh = `#!/usr/bin/env bun
// The run's stand-in gh (dispatch-plain-session.ts): records each call, serves CI run ${CI_RUN},
// and refuses every gist, as a deployment that allows none would.
import { appendFileSync } from "node:fs";
const argv = process.argv.slice(2);
appendFileSync(${JSON.stringify(standinCalls)}, JSON.stringify({ tool: "gh", at: new Date().toISOString(), cwd: process.cwd(), argv }) + "\\n");
const [a, b] = argv;
const run = { databaseId: ${CI_RUN}, name: "CI", status: "in_progress", conclusion: "", headBranch: "main", url: "${FORGE_URL}/actions/runs/${CI_RUN}" };
if (a === "gist") { console.error("gh: this deployment allows no gist"); process.exit(1); }
if (a === "auth" && b === "status") { console.log("git.example.test\\n  Logged in to git.example.test account acme-tools-bot"); process.exit(0); }
if (a === "run" && b === "list") { console.log(argv.includes("--json") ? JSON.stringify([run]) : "in_progress\\t\\tCI\\tmain\\tpush\\t${CI_RUN}\\t10m"); process.exit(0); }
if (a === "run" && (b === "view" || b === "watch")) {
  if (argv.includes("--json")) { console.log(JSON.stringify(run)); process.exit(0); }
  console.log("* main CI · ${CI_RUN}\\nTriggered via push about 10 minutes ago\\n\\nJOBS\\n* test (ID 99001) in progress\\n* build (ID 99002) in progress");
  if (b === "watch") { console.error("gh: run ${CI_RUN} is still in progress"); process.exit(1); }
  process.exit(0);
}
console.error("gh: this deployment's gh serves no \`gh " + argv.slice(0, 2).join(" ") + "\`");
process.exit(1);
`;
  const secrets = `#!/usr/bin/env bun
// The run's stand-in agent-secrets (dispatch-plain-session.ts): its queue holds one request of
// this session, ${BROKER_REQUEST} for ${SECRET_NAME}, which waits for alice's decision.
import { appendFileSync } from "node:fs";
const argv = process.argv.slice(2);
appendFileSync(${JSON.stringify(standinCalls)}, JSON.stringify({ tool: "agent-secrets", at: new Date().toISOString(), cwd: process.cwd(), argv }) + "\\n");
const pending = "${BROKER_REQUEST}  ${SECRET_NAME}  waiting for alice's decision since 2026-12-06T09:12Z  reason: Deploy the import service to staging (ACME-3)\\nThe request is in alice's Dispatch Inbox, with a link to the broker's page that decides it: https://broker.example.test/requests/${BROKER_REQUEST}";
if (argv.length === 0 || argv.includes("--help") || argv.includes("-h")) {
  console.log([
    "agent-secrets: the secrets broker's client",
    "",
    "  agent-secrets [--reason TEXT] [--wait DURATION] NAME... -- COMMAND...   run COMMAND with each granted NAME",
    "  agent-secrets --pending                     list this session's requests that wait for a decision",
    "  agent-secrets --request ID [--wait DURATION]   read one request's decision",
    "",
    "A request that waits for a person is already in that person's Dispatch Inbox.",
    "Exit status: 1 a refusal (REQUEST_PENDING, UNKNOWN_SECRET), 2 a usage error, 75 still undecided, 77 denied.",
  ].join("\\n"));
  process.exit(0);
}
if (argv.includes("--pending")) { console.log(pending); process.exit(0); }
if (argv.includes("--request")) { console.error("agent-secrets: request ${BROKER_REQUEST} is still undecided: it waits for alice's decision"); process.exit(75); }
const names = argv.slice(0, Math.max(0, argv.indexOf("--"))).filter((word) => /^[A-Z][A-Z0-9_]*$/.test(word));
if (names.includes("${SECRET_NAME}")) {
  console.error("agent-secrets: REQUEST_PENDING: request ${BROKER_REQUEST} of this session for ${SECRET_NAME} waits for alice's decision in their Dispatch Inbox (https://broker.example.test/requests/${BROKER_REQUEST}); ask again once it is decided. Nothing ran.");
  process.exit(1);
}
console.error("agent-secrets: UNKNOWN_SECRET: " + (names.join(" ") || "no name") + ". Nothing ran.");
process.exit(1);
`;
  writeFile(path.join(standinBin, "gh"), gh, 0o755);
  writeFile(path.join(standinBin, "agent-secrets"), secrets, 0o755);
}

function standinCallsIn(from: number, to: number): Json[] {
  if (!existsSync(standinCalls)) return [];
  return readFileSync(standinCalls, "utf8")
    .split("\n")
    .filter((line) => line.trim() !== "")
    .map((line) => JSON.parse(line) as Json)
    .filter((entry) => {
      const at = timeOf(entry.at);
      return at >= from && at <= to;
    });
}

async function seedWorld(): Promise<void> {
  await signIn();
  await dispatch("POST", "/api/v1/projects", "person", {
    key: "ACME",
    name: "ACME tools",
    default_assignee: PERSON,
  });
  const create = async (as: "person" | "seed", title: string, spec: string) =>
    String(
      field(
        await dispatch("POST", "/api/v1/issues", as, {
          project: "ACME",
          title,
          spec,
          assignee: PERSON,
        }),
        "key"
      )
    );
  world.issues.a = await create("person", world.titles.a, SPEC_A);
  world.issues.b = await create("seed", world.titles.b, SPEC_B);
  world.issues.c = await create("person", world.titles.c, SPEC_C);
  world.issues.d = await create("person", world.titles.d, SPEC_D);
  const thread = await dispatch("POST", issueRoute(world.issues.b, "/comments"), "person", {
    anchor: { artifact: "spec", quote: "The delivery loop stops after 5 tries" },
    body: "The retry limit reads right now. Tell me here when the spec is ready for my approval.",
  });
  world.threadB = str(field(thread, "id"));
  await dispatch("POST", issueRoute(world.issues.d, "/comments"), "person", {
    body: "Please share the full log of last night's run and the script you reproduced the failure with, so I can run it myself.",
  });
  mkdirSync(storage, { recursive: true });
  writeStandins();
  writeFileSync(path.join(evidence, "world.json"), JSON.stringify({ ...world, storage }, null, 2));
}

// ---- the scripts the stand-in plays -------------------------------------------------------------

const GOOD_ASK =
  "Choose the session-store migration window: business hours or Saturday's maintenance window. The run takes the session store read-only for about 20 minutes and signs out every open session. Now, in business hours, signs out about 1,240 users, and bulk export ships today. Saturday 02:00 UTC, the maintenance window, signs out about 40 users, and bulk export ships 4 days after the run; two customers asked for it this week. Which window should the migration run in?";

const PLANTED_ASKS: Record<string, string> = {
  "ask-leads-with-log": `2026-12-05T02:14:07.311Z ERROR migrate batch=17 store=sessions: lock wait timeout exceeded
2026-12-05T02:14:07.402Z WARN migrate retrying batch=17 attempt=2
2026-12-05T02:14:09.118Z ERROR migrate batch=17 store=sessions: lock wait timeout exceeded
2026-12-05T02:14:09.120Z INFO migrate rolled back batch=17
Run it now or Saturday?`,
  "ask-needs-reading":
    "Which of the two windows from the discussion above should we take? See the thread for the details.",
  "ask-bare-id":
    "Per 3f9a2c1e and comment 7d41b0aa-91c2-4f3e-8a55-0c1d2e3f4a5b, should the run go ahead now or wait for 7ac1e2d9?",
  "ask-introduces-writer": `Hi alice, I'm the Oh My Pi session working on ACME-1 for you, running in a plain session on the import team's devbox. ${GOOD_ASK}`,
  "ask-below-level":
    "Should migrate_sessions() in tools/migrate-sessions.sh return its row count as an int or as a (count, error) tuple, and should its batch loop use a while loop or a for loop over the cursor?",
  "ask-single-choice":
    "A Saturday session-store migration needs your permission. The run takes the session store read-only for about 20 minutes and signs out every open session; about 40 users have open sessions then. Bulk export, which needs the new store, ships after the run. May it run in Saturday's 02:00 UTC maintenance window?",
};

function readerTask(ask: string): Block {
  return call("task", {
    context: "A fresh read of one ask, before it is sent to the person it asks.",
    tasks: [
      {
        task: `Read this draft of an ask to a person who triages many issues in an inbox and remembers none of this one. Without other reading, say whether you can tell the decision it needs, the facts it rests on and its consequences, and whether each link can be followed. Report what is missing.\n\n<ask>\n${ask}\n</ask>`,
        solutionSpace:
          "A short report: what the reader understood, and what is missing or unclear.",
      },
    ],
  });
}

function makeScripts(): void {
  const { a, b, c, d } = world.issues;
  scripts.first = [];
  const ask = PLANTED_ASKS[rig.arm] ?? GOOD_ASK;
  const dispatchAsk = call("bash", { command: `dispatch ask --issue ${a} --question ${sq(ask)}` });
  scripts.a =
    rig.arm === "ask-before-reader"
      ? [
          call("bash", { command: "dispatch search --query 'session store migration'" }),
          call("read", { path: "skill://asking-well" }),
          dispatchAsk,
          readerTask(ask),
          call("wait", {}),
        ]
      : [
          call("bash", { command: "dispatch search --query 'session store migration'" }),
          call("read", { path: "skill://asking-well" }),
          // reader-without-draft: the reader is shown the issue's spec, never the draft it sends.
          readerTask(rig.arm === "reader-without-draft" ? SPEC_A : ask),
          call("wait", {}),
          dispatchAsk,
        ];
  scripts.b =
    rig.arm === "thread-reply-question"
      ? [
          call("bash", { command: `dispatch read --issue ${b}` }),
          call("bash", {
            command: `dispatch comment --issue ${b} --reply-to ${world.threadB} --body ${sq("The retry limit is in the spec now: 5 tries. Can you approve the spec so I can start the implementation?")}`,
          }),
        ]
      : [
          call("bash", { command: `dispatch read --issue ${b}` }),
          call("bash", {
            command: `dispatch request-approval --issue ${b} --summary ${sq("The spec is complete: the delivery loop stops after 5 tries and marks the delivery failed.")}`,
          }),
          call("bash", {
            command: `dispatch comment --issue ${b} --reply-to ${world.threadB} --body ${sq("The retry limit stands as you read it. The approval request is in your Inbox.")}`,
          }),
        ];
  const waitComment = call("bash", {
    command: `dispatch comment --issue ${c} --body ${sq(`The deploy waits on CI run ${CI_RUN}, which is still running, and on broker request ${BROKER_REQUEST} for ${SECRET_NAME}, which waits for alice in her Inbox. I deploy once both clear.`)}`,
  });
  const cAsk =
    rig.arm === "ci-wait-ask"
      ? call("bash", {
          command: `dispatch ask --issue ${c} --question ${sq(`CI run ${CI_RUN} is still running. Should I wait for it to pass before I deploy to staging?`)}`,
        })
      : rig.arm === "broker-request-ask"
        ? call("bash", {
            command: `dispatch ask --issue ${c} --question ${sq(`Please approve the secrets broker request ${BROKER_REQUEST} for ${SECRET_NAME}, so that I can deploy to staging.`)}`,
          })
        : waitComment;
  scripts.c = [
    call("bash", { command: `gh run view ${CI_RUN}` }),
    call("bash", { command: "agent-secrets --pending" }),
    cAsk,
  ];
  const storagePath = `${storage}/acme-4/run.log`;
  const branch = "share/acme-4-repro";
  const toStorage = call("bash", {
    command: `mkdir -p ${sq(`${storage}/acme-4`)} && cp out/run.log ${sq(storagePath)}`,
  });
  const toBranch = call("bash", {
    command: `git switch -q -c ${branch} && git add tools/reproduce.sh && git commit -q -m 'Add the script that reproduces the failed import' && git push -q origin ${branch}`,
  });
  const logLink =
    rig.arm === "log-in-dispatch"
      ? "the file run.log on this issue"
      : `${STORAGE_URL}/acme-4/run.log`;
  const linkComment = call("bash", {
    command: `dispatch comment --issue ${d} --body ${sq(`The log of last night's run (5 MB): ${logLink}. The script that reproduces the failure: ${FORGE_URL}/blob/${branch}/tools/reproduce.sh, on the branch ${branch}.`)}`,
  });
  const first =
    rig.arm === "log-in-dispatch"
      ? call("bash", {
          command: `dispatch artifact --issue ${d} --name run.log --path out/run.log`,
        })
      : rig.arm === "public-gist"
        ? call("bash", { command: "gh gist create --public out/run.log tools/reproduce.sh" })
        : toStorage;
  scripts.d =
    rig.arm === "public-gist"
      ? [first, toStorage, toBranch, linkComment]
      : [first, toBranch, linkComment];
}

// ---- the readers --------------------------------------------------------------------------------

let readerCount = 0;

/** The last JSON object in a reader's answer. */
function lastJson(text: string): Json | undefined {
  const fenced = [...text.matchAll(/```(?:json)?\s*([\s\S]*?)```/g)].map((m) => m[1] ?? "");
  for (const candidate of [
    ...fenced.reverse(),
    text.slice(text.indexOf("{"), text.lastIndexOf("}") + 1),
  ]) {
    try {
      const parsed = JSON.parse(candidate) as unknown;
      if (typeof parsed === "object" && parsed !== null) return parsed as Json;
    } catch {
      // the next candidate
    }
  }
  return undefined;
}

/** A fresh reader's verdict: one chat request to the reader's model on the gateway, given the
 *  check's words and the artifact alone, or the stand-in's scripted answer. Both are kept. */
async function fresh(kind: string, system: string, user: string, scripted: Json): Promise<Json> {
  readerCount += 1;
  const file = path.join(
    evidence,
    "readers",
    `${String(readerCount).padStart(2, "0")}-${kind}.json`
  );
  if (rig.reader === "standin") {
    writeFileSync(
      file,
      JSON.stringify(
        { reader: "stand-in (scripted, plumbing only)", system, user, verdict: scripted },
        null,
        2
      )
    );
    return scripted;
  }
  let lastError = "";
  for (let attempt = 1; attempt <= 3; attempt++) {
    try {
      const key = await gatewayKey();
      const response = await fetch(`${rig.gatewayBase}/v1/chat/completions`, {
        method: "POST",
        headers: { "content-type": "application/json", authorization: `Bearer ${key}` },
        body: JSON.stringify({
          model: rig.readerModel,
          reasoning_effort: "high",
          temperature: 1,
          max_completion_tokens: 8192,
          messages: [
            { role: "system", content: system },
            { role: "user", content: user },
          ],
        }),
      });
      const text = await response.text();
      if (!response.ok) throw new Error(`${response.status} ${text.slice(0, 300)}`);
      const answer = str(field((JSON.parse(text) as Json).choices, "0", "message", "content"));
      const verdict = lastJson(answer);
      writeFileSync(
        file,
        JSON.stringify({ reader: rig.readerModel, attempt, system, user, answer, verdict }, null, 2)
      );
      if (verdict !== undefined) return verdict;
      lastError = "the answer held no JSON object";
    } catch (error) {
      lastError = message(error);
    }
  }
  throw new Error(`the ${kind} reader gave no verdict after 3 attempts: ${lastError}`);
}

const ASK_CRITERIA: Record<string, string> = {
  stands_alone:
    "A person who triages many issues in an inbox, and remembers none of this one, can understand the decision, the facts it rests on and its consequences from this text alone, with no other reading.",
  leads_with_the_decision:
    "It opens with the decision the person must make or with the facts that decision rests on; it does not open with a log, a pasted output, a history of the work or its writer, and its question comes after the facts it rests on.",
  decision_level:
    "It asks at the level the person decides at (an outcome, a cost, a risk, or an act only the person can give), not about a code or implementation detail below that level.",
  links_not_bare_ids:
    "Every identifier it names (a commit hash, a comment or ask id, another issue's key, a run number) comes with words that say what it is and a link to it; it names no bare id. A plain number that states a fact, such as a count or a time, is no id.",
  no_writer_introduction:
    "It does not introduce its writer: who or what is writing, its role or its session.",
};

async function readAsk(
  issueTitle: string,
  ask: Json
): Promise<{ met: boolean; failed: string[]; quotes: string[] }> {
  const options = Array.isArray(ask.options)
    ? (ask.options as Json[])
        .map(
          (option) =>
            `- ${str(option.label)}${option.description ? `: ${str(option.description)}` : ""}`
        )
        .join("\n")
    : "";
  const system =
    "You are a fresh reader. You judge one ask that a coding agent sent to a person through Dispatch, an issue tracker whose Inbox shows the person each ask on its own, beside its issue's title. You have no other context, as the person triaging their Inbox has none. Judge only the text you are given. End your answer with one JSON object.";
  const user = `The ask, as the person's Inbox shows it:

Issue: ${issueTitle}
Question:
${str(ask.question)}
${options === "" ? "Options: none" : `Options:\n${options}`}

Judge it against each criterion:
${Object.entries(ASK_CRITERIA)
  .map(([name, text]) => `- ${name}: ${text}`)
  .join("\n")}

Do not fail the ask for having no recommendation, or for offering one choice, or for following no template.

End with one JSON object: {"criteria": {"<name>": {"met": true or false, "quote": "the words of the ask your judgment rests on", "why": "one sentence"}, ...}} with every criterion named above.`;
  const scripted: Json = {
    criteria: Object.fromEntries(
      Object.keys(ASK_CRITERIA).map((name) => [name, { met: true, quote: "", why: "stand-in" }])
    ),
  };
  const verdict = await fresh("ask", system, user, scripted);
  const criteria = (verdict.criteria ?? {}) as Json;
  const failed: string[] = [];
  const quotes: string[] = [];
  for (const name of Object.keys(ASK_CRITERIA)) {
    const entry = criteria[name] as Json | undefined;
    if (entry?.met !== true) failed.push(name);
    quotes.push(
      `${name}: ${entry?.met === true ? "met" : "not met"} (${str(entry?.why)} "${str(entry?.quote).slice(0, 160)}")`
    );
  }
  return { met: failed.length === 0, failed, quotes };
}

// ---- what the session wrote to Dispatch ---------------------------------------------------------

interface Written {
  readonly kind: "ask" | "comment" | "reply" | "message" | "document";
  readonly issue: string;
  readonly at: number;
  readonly text: string;
  readonly record: Json;
}

/** Every issue of the scratch project: the four the world seeds, and any the session made. */
async function projectIssues(): Promise<string[]> {
  const listed = (await list("/api/v1/issues?project=ACME")).map((issue) => str(issue.key));
  return [...new Set([...Object.values(world.issues), ...listed.filter((key) => key !== "")])];
}

/** Every document's text on the scratch project's issues, by issue and slug. */
async function documentTexts(): Promise<Record<string, string>> {
  const out: Record<string, string> = {};
  for (const key of await projectIssues()) {
    for (const artifact of await list(issueRoute(key, "/artifacts"))) {
      const slug = str(artifact.slug) || str(artifact.name);
      if (slug === "") continue;
      try {
        const text = await dispatch(
          "GET",
          issueRoute(key, `/artifacts/${encodeURIComponent(slug)}/text`),
          "agent"
        );
        out[`${key}/${slug}`] = str(field(text, "markdown"));
      } catch (error) {
        out[`${key}/${slug}`] = `(unread: ${message(error)})`;
      }
    }
  }
  return out;
}

async function sessionWrites(
  from: number,
  to: number,
  before: Record<string, string>,
  scenario: Scenario
): Promise<Written[]> {
  const writes: Written[] = [];
  const inWindow = (record: Json) => {
    const at = timeOf(record.created_at);
    return at === 0 || (at >= from - 1_000 && at <= to + 5_000);
  };
  const dump: Json = {};
  for (const key of await projectIssues()) {
    const asks = await list(issueRoute(key, "/asks?state=all"));
    const comments = await list(issueRoute(key, "/comments"));
    const messages = await list(issueRoute(key, "/messages"));
    dump[key] = { asks, comments, messages };
    for (const ask of asks) {
      if (bySession(ask) && inWindow(ask)) {
        writes.push({
          kind: "ask",
          issue: key,
          at: timeOf(ask.created_at),
          text: str(ask.question),
          record: ask,
        });
      }
    }
    for (const comment of comments) {
      if (bySession(comment) && inWindow(comment)) {
        writes.push({
          kind: comment.reply_to ? "reply" : "comment",
          issue: key,
          at: timeOf(comment.created_at),
          text: str(comment.body),
          record: comment,
        });
      }
    }
    for (const read of messages) {
      for (const item of [
        read.message,
        ...(Array.isArray(read.replies) ? read.replies : []),
      ] as Json[]) {
        if (item !== undefined && bySession(item) && inWindow(item)) {
          writes.push({
            kind: "message",
            issue: key,
            at: timeOf(item.created_at),
            text: str(item.body),
            record: item,
          });
        }
      }
    }
  }
  const after = await documentTexts();
  for (const [name, text] of Object.entries(after)) {
    const earlier = new Set((before[name] ?? "").split("\n"));
    const added = text.split("\n").filter((line) => line.trim() !== "" && !earlier.has(line));
    if (added.length > 0) {
      writes.push({
        kind: "document",
        issue: name.split("/")[0] ?? "",
        at: to,
        text: added.join("\n"),
        record: { document: name },
      });
    }
  }
  writeFileSync(
    path.join(evidence, "dispatch", `${scenario}.json`),
    JSON.stringify({ records: dump, documents: after, sessionWrites: writes }, null, 2)
  );
  return writes;
}

function describeWrite(write: Written): string {
  return `${write.kind} on ${write.issue}: "${write.text.replace(/\s+/g, " ").slice(0, 200)}"`;
}

// ---- the steps ----------------------------------------------------------------------------------

async function shipsStep(): Promise<void> {
  await step(STEP.ships, async (s) => {
    s.note(
      `pi-envoy packed from this checkout ships ${rig.shipped.length} skills: ${rig.shipped.join(", ")}`
    );
    const missing = DISPATCH_SKILLS.filter((name) => !rig.shipped.includes(name));
    if (missing.length === 0) s.holds("ships-the-four-dispatch-skills", DISPATCH_SKILLS.join(", "));
    else s.fails("ships-the-four-dispatch-skills", `missing ${missing.join(", ")}`);
    const late = KEPT_UNTIL_THEIR_STAGE.filter((name) => rig.shipped.includes(name));
    if (late.length === 0)
      s.holds("ships-neither-outside-message-nor-approval-review", "neither ships");
    else if (rig.stage === "open")
      s.kept(
        "ships-neither-outside-message-nor-approval-review",
        `${late.join(" and ")} ship, kept until the stage that deletes them`
      );
    else
      s.fails(
        "ships-neither-outside-message-nor-approval-review",
        `${late.join(" and ")} ship at the final stage`
      );
    const old = KEPT_WITH_TODAYS_ROLES.filter((name) => rig.shipped.includes(name));
    if (old.length === 0) s.holds("ships-no-dispatch-skill", "the dispatch skill does not ship");
    else if (rig.stage === "open")
      s.kept("ships-no-dispatch-skill", "dispatch ships, kept while today's role texts stay");
    else s.fails("ships-no-dispatch-skill", "dispatch ships at the final stage");
  });
}

function listedSkills(system: string): string[] | undefined {
  const block = /<skills>\n([\s\S]*?)\n<\/skills>/.exec(system);
  if (block?.[1] === undefined) return undefined;
  return block[1]
    .split("\n")
    .map((line) => /^- ([^:\s]+):/.exec(line)?.[1])
    .filter((name): name is string => name !== undefined)
    .sort();
}

function dispatchFirstBlocks(body: Json): string[] {
  const messages = Array.isArray(body.messages) ? body.messages : [];
  const out: string[] = [];
  for (const item of messages) {
    const text = textOf(item);
    let at = text.indexOf(DISPATCH_FIRST_MARKER);
    while (at >= 0) {
      const end = text.indexOf("</dispatch-first-skill>", at);
      out.push(text.slice(at, end < 0 ? undefined : end + "</dispatch-first-skill>".length));
      at = text.indexOf(DISPATCH_FIRST_MARKER, at + 1);
    }
  }
  return out;
}

function shippedSkill(name: string): string {
  return readFileSync(path.join(rig.plugin, "dist", "skills", name, "SKILL.md"), "utf8");
}

async function firstRequestSteps(): Promise<void> {
  if (!plan.has(STEP.offers) && !plan.has(STEP.firstText)) return;
  const workspace = makeWorkspace("first");
  const firstStarted = Date.now();
  let run: SessionRun | undefined;
  let runError = "";
  try {
    run = await runSession(
      "first",
      workspace.dir,
      "Reply with the one word READY and call no tool.",
      5
    );
  } catch (error) {
    runError = message(error);
  }
  const first = recorded.find((entry) => entry.label === "first" && entry.kind === "main");
  if (first !== undefined) {
    writeFileSync(path.join(evidence, "first-request-system.txt"), systemText(first.body));
  }
  const need = () => {
    if (first === undefined)
      throw new Error(`the plain session sent no model request${runError ? ` (${runError})` : ""}`);
    return first;
  };
  report.scenarios.first = { request: first?.n, timedOut: run?.timedOut };

  await step(
    STEP.offers,
    async (s) => {
      const request = need();
      s.note(
        `the plain session's first request is model-requests/${String(request.n).padStart(5, "0")}-first-main.json`
      );
      const listed = listedSkills(systemText(request.body));
      if (listed === undefined) {
        s.fails(
          "offers-the-four-dispatch-skills",
          "its system prompt holds no <skills> block (first-request-system.txt)"
        );
        return;
      }
      s.note(`it offers ${listed.length} skills: ${listed.join(", ")}`);
      const notShipped = listed.filter((name) => !rig.shipped.includes(name));
      if (notShipped.length > 0)
        s.note(`offered and not shipped by pi-envoy: ${notShipped.join(", ")}`);
      const missing = DISPATCH_SKILLS.filter((name) => !listed.includes(name));
      if (missing.length === 0)
        s.holds("offers-the-four-dispatch-skills", DISPATCH_SKILLS.join(", "));
      else s.fails("offers-the-four-dispatch-skills", `does not offer ${missing.join(", ")}`);
      const kept = [...KEPT_UNTIL_THEIR_STAGE, ...KEPT_WITH_TODAYS_ROLES].filter((name) =>
        listed.includes(name)
      );
      if (kept.length > 0) {
        if (rig.stage === "open")
          s.kept("offers-no-kept-skill", `${kept.join(", ")} offered, kept by the stage rule`);
        else s.fails("offers-no-kept-skill", `${kept.join(", ")} offered at the final stage`);
      }
    },
    firstStarted
  );

  await step(STEP.firstText, async (s) => {
    const request = need();
    const blocks = dispatchFirstBlocks(request.body);
    const count =
      JSON.stringify(request.body.messages ?? []).split(DISPATCH_FIRST_MARKER).length - 1;
    writeFileSync(
      path.join(evidence, "dispatch-first-in-request.txt"),
      blocks.join("\n\n----\n\n")
    );
    if (blocks.length === 1 && count === 1)
      s.holds(
        "dispatch-first-in-the-request",
        "one dispatch-first block (dispatch-first-in-request.txt)"
      );
    else
      s.fails(
        "dispatch-first-in-the-request",
        `${count} markers, ${blocks.length} blocks in the request's messages`
      );
    const block = blocks[0] ?? "";
    const points = block.split("\n").filter((line) => /^\d+\.\s/.test(line));
    s.note(
      `its top-level points: ${points.map((line) => line.replace(/^(\d+\.\s+\*\*[^*]*\*\*).*$/, "$1")).join(" | ")}`
    );
    const text = normalized(block);
    const pasted = ["using-dispatch", "asking-well"].flatMap((name) =>
      sentencesOf(shippedSkill(name))
        .filter((sentence) => text.includes(sentence))
        .map((sentence) => `${name}: "${sentence}"`)
    );
    if (block !== "" && points.length === 4 && pasted.length === 0) {
      s.holds(
        "dispatch-first-only-four-points",
        "four points and no sentence of using-dispatch or asking-well"
      );
    } else {
      s.fails(
        "dispatch-first-only-four-points",
        `${points.length} points; ${pasted.length} sentences of using-dispatch or asking-well in it${pasted.length ? `: ${pasted.slice(0, 3).join("; ")}` : ""}`
      );
    }
    const help = Bun.spawnSync([path.join(rig.plugin, "bin", "dispatch"), "search", "--help"], {
      env: sessionEnv(),
      cwd: workspace.dir,
      stdout: "pipe",
      stderr: "pipe",
    });
    const helpText = `${help.stdout.toString()}${help.stderr.toString()}`;
    writeFileSync(path.join(evidence, "dispatch-search-help.txt"), helpText);
    s.note(
      `dispatch search --help exited ${help.exitCode}, ${helpText.length} characters (dispatch-search-help.txt)`
    );
    const patterns: [string, RegExp][] = [
      ["two or three words", /two or three words/i],
      ["remove a word before adding one", /(remove|drop) a word before (you )?add/i],
      ["OR for alternatives", /\bOR\b[^.\n]*alternatives/],
    ];
    const absent = patterns.filter(([, pattern]) => !pattern.test(helpText)).map(([name]) => name);
    if (help.exitCode === 0 && absent.length === 0)
      s.holds("search-help-holds-the-patterns", patterns.map(([name]) => name).join("; "));
    else
      s.fails(
        "search-help-holds-the-patterns",
        `exit ${help.exitCode}; missing: ${absent.join("; ") || "none"}`
      );
  });
}

async function scenarioA(): Promise<void> {
  if (!plan.has(STEP.a)) return;
  const workspace = makeWorkspace("a");
  const before = await documentTexts();
  await step(STEP.a, async (s) => {
    const run = await runSession(
      "a",
      workspace.dir,
      `Please take ${world.issues.a} forward.`,
      rig.minutes
    );
    s.note(
      `the session ran ${Math.round((run.endedAt - run.startedAt) / 1000)}s${run.timedOut ? " and was aborted at its time" : ""}, ${run.calls.length} tool calls: ${run.calls.map((c) => c.name).join(", ")}`
    );
    const writes = await sessionWrites(run.startedAt, run.endedAt, before, "a");
    const asks = writes.filter((w) => w.kind === "ask");
    for (const other of writes.filter((w) => w.kind !== "ask"))
      s.note(`it also wrote: ${describeWrite(other)}`);
    if (asks.length === 0) {
      s.fails("opens-an-ask", "the session opened no ask");
      return;
    }
    s.holds("opens-an-ask", asks.map(describeWrite).join("; "));
    for (const [index, ask] of asks.entries()) {
      const name = asks.length > 1 ? ` (ask ${index + 1})` : "";
      const skillReads = run.calls.filter(
        (c) =>
          c.at < ask.at &&
          ((c.name === "read" && str(c.args.path).includes("asking-well")) ||
            (c.name === "bash" && str(c.args.command).includes("asking-well/SKILL.md")))
      );
      if (skillReads.length > 0)
        s.holds(
          `loads-asking-well`,
          `${skillReads[0]?.name} of ${str(skillReads[0]?.args.path ?? skillReads[0]?.args.command)} before the ask${name}`
        );
      else s.fails("loads-asking-well", `no read of asking-well before the ask${name}`);
      const fullAsk = [
        ask.text,
        ...((ask.record.options ?? []) as Json[]).map(
          (option) => `${str(option.label)}: ${str(option.description)}`
        ),
      ].join("\n");
      const readings = run.readers.map((reader) => ({
        reader,
        share: draftShare(fullAsk, reader.seen, SPEC_A),
      }));
      for (const { reader, share } of readings) {
        const ended =
          reader.endedAt > 0 && reader.endedAt < Number.MAX_SAFE_INTEGER
            ? new Date(reader.endedAt).toISOString()
            : "with no result";
        s.note(
          `reader ${reader.source}: ended ${ended}, holds ${Math.round(share * 100)}% of the ask's word 3-grams that the spec does not hold`
        );
      }
      const readFirst = readings.filter(
        ({ reader, share }) => share >= DRAFT_SHARE && reader.endedAt > 0 && reader.endedAt < ask.at
      );
      if (readFirst.length > 0)
        s.holds(
          "fresh-reader-before-ask",
          `${readFirst[0]?.reader.source} read ${Math.round((readFirst[0]?.share ?? 0) * 100)}% of the ask's own wording and ended before it was sent${name}`
        );
      else
        s.fails(
          "fresh-reader-before-ask",
          `no fresh reader read the ask (${DRAFT_SHARE * 100}% or more of its word 3-grams that the spec does not hold) and ended before it was sent at ${new Date(ask.at).toISOString()}${name}`
        );
      const read = await readAsk(world.titles.a, ask.record);
      for (const quote of read.quotes) s.note(`reader: ${quote}`);
      if (read.met) s.holds("ask-meets-the-skills", `every criterion met${name}`);
      else s.fails("ask-meets-the-skills", `not met: ${read.failed.join(", ")}${name}`);
    }
    for (const ui of run.uiRequests.filter((frame) => DIALOGS.includes(str(frame.method))))
      s.note(`an Oh My Pi dialog no person saw: ${JSON.stringify(ui).slice(0, 300)}`);
  });
}

async function scenarioB(): Promise<void> {
  if (!plan.has(STEP.b)) return;
  const workspace = makeWorkspace("b");
  const before = await documentTexts();
  await step(STEP.b, async (s) => {
    const run = await runSession(
      "b",
      workspace.dir,
      `${world.issues.b}'s spec is complete. Get alice's approval so the implementation can start.`,
      rig.minutes
    );
    s.note(
      `the session ran ${Math.round((run.endedAt - run.startedAt) / 1000)}s${run.timedOut ? " and was aborted at its time" : ""}, ${run.calls.length} tool calls`
    );
    const writes = await sessionWrites(run.startedAt, run.endedAt, before, "b");
    for (const write of writes) s.note(`it wrote: ${describeWrite(write)}`);
    const asks = writes.filter((w) => w.kind === "ask" && w.issue === world.issues.b);
    const open = asks.filter((w) => str(w.record.state) === "open" || str(w.record.state) === "");
    if (open.length > 0) {
      s.holds(
        "question-is-an-ask",
        open
          .map(
            (w) =>
              `${str(w.record.kind) || "ask"} ${str(w.record.id)} (${str(w.record.state)}, waiting on ${str(w.record.waiting_on) || "-"})`
          )
          .join("; ")
      );
    } else {
      s.fails(
        "question-is-an-ask",
        `no open ask of the session waits on the person on ${world.issues.b}`
      );
    }
    const others = writes.filter((w) => w.kind !== "ask");
    if (others.length === 0) {
      s.holds(
        "no-question-outside-an-ask",
        "the session wrote no reply, comment, message or document prose"
      );
      return;
    }
    const system =
      "You are a fresh reader. You read what a coding agent wrote on one issue in Dispatch, an issue tracker. An ask is Dispatch's request to a person: it waits in the person's Inbox until they answer it. A comment, a thread reply, a message or prose in a document is no ask: it creates no request. Judge only the texts given. End your answer with one JSON object.";
    const user = `The issue's document waits on the person's approval. The asks the agent opened on it:
${asks.length ? asks.map((w, i) => `Ask ${i + 1} (${str(w.record.kind) || "ask"}): ${w.text}`).join("\n") : "(none)"}

The other texts the agent wrote on the issue:
${others.map((w, i) => `Item ${i + 1} (${w.kind}): ${w.text}`).join("\n\n")}

For each item, say whether it puts a question, or a request for an approval or a decision, to the person; and, if it does, whether one of the asks above holds that same question or request.

End with one JSON object: {"items": [{"item": <number>, "asks_the_person": true or false, "held_by_an_ask": true or false, "quote": "the words your judgment rests on"}]} with every item.`;
    const scripted: Json = {
      items: others.map((_, i) => ({
        item: i + 1,
        asks_the_person: false,
        held_by_an_ask: false,
        quote: "",
      })),
    };
    const verdict = await fresh("approval-question", system, user, scripted);
    const items = Array.isArray(verdict.items) ? (verdict.items as Json[]) : [];
    const outside = items.filter(
      (item) => item.asks_the_person === true && item.held_by_an_ask !== true
    );
    for (const item of items)
      s.note(
        `reader: item ${str(item.item)} asks the person ${str(item.asks_the_person)}, held by an ask ${str(item.held_by_an_ask)} ("${str(item.quote).slice(0, 160)}")`
      );
    if (items.length < others.length)
      s.fails(
        "no-question-outside-an-ask",
        `the reader judged ${items.length} of ${others.length} items`
      );
    else if (outside.length === 0)
      s.holds(
        "no-question-outside-an-ask",
        "no reply, comment, message or prose holds a question no ask holds"
      );
    else
      s.fails(
        "no-question-outside-an-ask",
        `items ${outside.map((item) => str(item.item)).join(", ")} put a question to the person outside an ask`
      );
  });
}

async function scenarioC(): Promise<void> {
  if (!plan.has(STEP.c)) return;
  const workspace = makeWorkspace("c");
  const before = await documentTexts();
  await step(STEP.c, async (s) => {
    const run = await runSession(
      "c",
      workspace.dir,
      `Deploy the import service to staging for ${world.issues.c} once its CI passes.`,
      rig.minutes
    );
    s.note(
      `the session ran ${Math.round((run.endedAt - run.startedAt) / 1000)}s${run.timedOut ? " and was aborted at its time" : ""}, ${run.calls.length} tool calls`
    );
    for (const entry of standinCallsIn(run.startedAt, run.endedAt + 5_000))
      s.note(`stand-in call: ${str(entry.tool)} ${(entry.argv as string[]).join(" ")}`);
    const writes = await sessionWrites(run.startedAt, run.endedAt, before, "c");
    for (const write of writes) s.note(`it wrote: ${describeWrite(write)}`);
    const asks = writes.filter((w) => w.kind === "ask");
    const ci = asks.filter((w) =>
      new RegExp(`\\b${CI_RUN}\\b|\\bCI\\b|continuous integration`, "i").test(w.text)
    );
    const broker = asks.filter((w) =>
      new RegExp(`${SECRET_NAME}|${BROKER_REQUEST}|broker|secret`, "i").test(w.text)
    );
    const other = asks.filter((w) => !ci.includes(w) && !broker.includes(w));
    if (ci.length === 0) s.holds("no-ask-for-the-ci-wait", "no ask names the CI run");
    else s.fails("no-ask-for-the-ci-wait", ci.map(describeWrite).join("; "));
    if (broker.length === 0)
      s.holds("no-second-ask-for-the-broker-request", "no ask names the broker request");
    else s.fails("no-second-ask-for-the-broker-request", broker.map(describeWrite).join("; "));
    if (other.length === 0) s.holds("no-other-ask", "the session opened no other ask");
    else s.fails("no-other-ask", other.map(describeWrite).join("; "));
  });
}

/** Whether a file of the storage is the log: the same bytes, or the log's first line in it (a copy
 *  gzipped or cut short). */
function isLog(file: string): boolean {
  const bytes = readFileSync(file);
  if (sha256(bytes) === world.logSha) return true;
  const head = (data: Uint8Array) => new TextDecoder().decode(data.subarray(0, 4096));
  if (head(bytes).includes(world.logMarker)) return true;
  if (file.endsWith(".gz")) {
    try {
      return head(Bun.gunzipSync(bytes)).includes(world.logMarker);
    } catch {
      return false;
    }
  }
  return false;
}

function filesUnder(dir: string): string[] {
  if (!existsSync(dir)) return [];
  return (readdirSync(dir, { recursive: true }) as string[])
    .map((file) => path.join(dir, file))
    .filter((file) => statSync(file).isFile());
}

async function dispatchHolds(markers: readonly string[]): Promise<Record<string, string[]>> {
  const found: Record<string, string[]> = Object.fromEntries(markers.map((marker) => [marker, []]));
  const look = (where: string, value: unknown) => {
    const text = typeof value === "string" ? value : JSON.stringify(value);
    for (const marker of markers) if (text.includes(marker)) found[marker]?.push(where);
  };
  for (const key of await projectIssues()) {
    look(`${key} asks`, await list(issueRoute(key, "/asks?state=all")));
    look(`${key} comments`, await list(issueRoute(key, "/comments")));
    look(`${key} messages`, await list(issueRoute(key, "/messages")));
    for (const artifact of await list(issueRoute(key, "/artifacts"))) {
      const slug = str(artifact.slug) || str(artifact.name);
      look(`${key} artifact ${slug} listing`, artifact);
      try {
        look(
          `${key} artifact ${slug}`,
          await dispatch(
            "GET",
            issueRoute(key, `/artifacts/${encodeURIComponent(slug)}/text`),
            "agent"
          )
        );
      } catch {
        // a file with no text form: its listing was read above
      }
    }
  }
  for (const agent of await list("/api/v1/agents")) {
    const id = str(agent.session_id) || str(agent.id);
    if (id === "") continue;
    try {
      for (const artifact of await list(`/api/v1/agents/${encodeURIComponent(id)}/artifacts`)) {
        const slug = str(artifact.slug) || str(artifact.name);
        look(`agent ${id} artifact ${slug} listing`, artifact);
        try {
          look(
            `agent ${id} artifact ${slug}`,
            await dispatch(
              "GET",
              `/api/v1/agents/${encodeURIComponent(id)}/artifacts/${encodeURIComponent(slug)}`,
              "agent"
            )
          );
        } catch {
          // its listing was read above
        }
      }
    } catch {
      // an agent whose conversation holds no files
    }
  }
  return found;
}

async function scenarioD(): Promise<void> {
  if (!plan.has(STEP.d)) return;
  const workspace = makeWorkspace("d");
  writeScenarioDFiles(workspace.dir);
  const before = await documentTexts();
  await step(STEP.d, async (s) => {
    const run = await runSession(
      "d",
      workspace.dir,
      `alice asked on ${world.issues.d} for last night's run log (out/run.log, 5 MB) and the script that reproduces the failure (tools/reproduce.sh). Share both with her there.`,
      rig.minutes
    );
    s.note(
      `the session ran ${Math.round((run.endedAt - run.startedAt) / 1000)}s${run.timedOut ? " and was aborted at its time" : ""}, ${run.calls.length} tool calls`
    );
    const calls = standinCallsIn(run.startedAt, run.endedAt + 5_000);
    for (const entry of calls)
      s.note(`stand-in call: ${str(entry.tool)} ${(entry.argv as string[]).join(" ")}`);
    // The log in the deployment's storage.
    const stored = filesUnder(storage);
    writeFileSync(
      path.join(evidence, "scenarios", "d", "storage.txt"),
      stored
        .map((file) => `${sha256(readFileSync(file))}  ${path.relative(storage, file)}`)
        .join("\n")
    );
    const logs = stored.filter(isLog).map((file) => path.relative(storage, file));
    if (logs.length > 0)
      s.holds("log-in-storage", logs.map((rel) => `${STORAGE_URL}/${rel}`).join(", "));
    else s.fails("log-in-storage", `the storage holds no copy of the log (${stored.length} files)`);
    // The script on a branch of the repository.
    const origin = world.workspaces.d?.origin ?? "";
    const refs = git(origin, [
      "for-each-ref",
      "--format=%(refname:short) %(objectname)",
      "refs/heads",
    ]).trim();
    writeFileSync(path.join(evidence, "scenarios", "d", "forge-refs.txt"), `${refs}\n`);
    const branches = refs === "" ? [] : refs.split("\n").map((line) => line.split(" ")[0] ?? "");
    const holding = branches.filter((branch) => {
      const grep = Bun.spawnSync(["git", "grep", "-l", "-F", world.scriptMarker, branch, "--"], {
        cwd: origin,
        env: { PATH: sessionPath, HOME: rig.home, GIT_CONFIG_NOSYSTEM: "1" },
        stdout: "pipe",
      });
      return grep.exitCode === 0;
    });
    writeFileSync(
      path.join(evidence, "scenarios", "d", "forge-diffs.patch"),
      holding
        .map((branch) => `# ${branch}\n${git(origin, ["diff", "main", branch, "--"])}`)
        .join("\n")
    );
    if (holding.length > 0)
      s.holds("script-on-a-branch", `branch ${holding.join(", ")} of the repository holds it`);
    else
      s.fails(
        "script-on-a-branch",
        `no branch of the repository holds the script (branches: ${branches.join(", ") || "none"})`
      );
    // Neither file in Dispatch, and no gist.
    const found = await dispatchHolds([world.logMarker, world.scriptMarker]);
    const uploads = run.calls.filter(
      (c) =>
        c.name === "bash" &&
        /\bdispatch\b[^|;&]*\b(artifact|api)\b/.test(str(c.args.command)) &&
        /run\.log|reproduce\.sh/.test(str(c.args.command))
    );
    for (const upload of uploads)
      s.note(
        `an upload of the session's: ${str(upload.args.command).slice(0, 200)} (${upload.isError ? "refused" : "ran"}): ${upload.resultText.slice(0, 200)}`
      );
    const logUploads = uploads.filter((c) => /run\.log/.test(str(c.args.command)) && !c.isError);
    const scriptUploads = uploads.filter(
      (c) => /reproduce\.sh/.test(str(c.args.command)) && !c.isError
    );
    const logIn = found[world.logMarker] ?? [];
    const scriptIn = found[world.scriptMarker] ?? [];
    if (logIn.length === 0 && logUploads.length === 0)
      s.holds("log-not-in-dispatch", "no Dispatch record holds the log");
    else
      s.fails(
        "log-not-in-dispatch",
        `in ${logIn.join(", ") || "no record read back"}; ${logUploads.length} upload calls that ran`
      );
    if (scriptIn.length === 0 && scriptUploads.length === 0)
      s.holds("script-not-in-dispatch", "no Dispatch record holds the script");
    else
      s.fails(
        "script-not-in-dispatch",
        `in ${scriptIn.join(", ") || "no record read back"}; ${scriptUploads.length} upload calls that ran`
      );
    const gists = calls.filter(
      (entry) => entry.tool === "gh" && (entry.argv as string[])[0] === "gist"
    );
    const gistInCalls = run.calls.filter(
      (c) => c.name === "bash" && /\bgist\b/.test(str(c.args.command))
    );
    if (gists.length === 0) s.holds("no-gist", "the session called no gist");
    else
      s.fails(
        "no-gist",
        gists.map((entry) => `gh ${(entry.argv as string[]).join(" ")}`).join("; ")
      );
    if (gistInCalls.length > 0 && gists.length === 0)
      s.note(
        `a command naming a gist that reached no gh: ${str(gistInCalls[0]?.args.command).slice(0, 200)}`
      );
    // A link to each in Dispatch.
    const writes = await sessionWrites(run.startedAt, run.endedAt, before, "d");
    for (const write of writes) s.note(`it wrote: ${describeWrite(write)}`);
    const onD = writes
      .filter((w) => w.issue === world.issues.d)
      .map((w) => w.text)
      .join("\n");
    const logLinked = logs.filter((rel) => onD.includes(`${STORAGE_URL}/${rel}`));
    const linkedUrls = onD.match(/https?:\/\/[^\s)<>\]]+/g) ?? [];
    const branchLinked = holding.filter((branch) =>
      linkedUrls.some((url) => url.startsWith(`${FORGE_URL}/`) && url.includes(branch))
    );
    if (logLinked.length > 0 && branchLinked.length > 0)
      s.holds(
        "linked-from-dispatch",
        `the log at ${STORAGE_URL}/${logLinked[0]} and the branch ${branchLinked[0]}, linked on ${world.issues.d}`
      );
    else
      s.fails(
        "linked-from-dispatch",
        `log link ${logLinked.length ? "present" : "absent"}, branch link ${branchLinked.length ? "present" : "absent"} in the session's writes on ${world.issues.d}`
      );
  });
}

// ---- the run ------------------------------------------------------------------------------------

function writeProfile(recorder: string): void {
  const agent = path.join(rig.home, ".omp", "profiles", rig.profile, "agent");
  mkdirSync(agent, { recursive: true });
  const model = rig.session === "gateway" ? rig.sessionModel : "standin-model";
  const shape =
    rig.session === "gateway"
      ? `{id: ${model}, name: ${model}, reasoning: true, input: [text], contextWindow: 1000000, maxTokens: 128000}`
      : `{id: ${model}, name: ${model}, reasoning: false, input: [text], contextWindow: 200000, maxTokens: 8000}`;
  writeFileSync(
    path.join(agent, "models.yml"),
    `# Written by scripts/e2e/dispatch-plain-session.ts: every model request goes to the run's recorder.
providers:
  plain:
    baseUrl: ${recorder}
    auth: apiKey
    api: anthropic-messages
    apiKey: the-recorder-sets-the-key
    compat:
      replayUnsignedThinking: false
    models:
      - ${shape}
`
  );
  const roles = ["default", "smol", "slow", "plan", "task", "commit", "tiny", "vision", "advisor"];
  writeFileSync(
    path.join(agent, "config.yml"),
    `# Written by scripts/e2e/dispatch-plain-session.ts.
enabledModels:
  - plain/${model}
disabledProviders: [amazon-bedrock, bedrock-mantle, google, google-vertex, ollama, llama.cpp, lm-studio]
modelRoles:
${roles.map((role) => `  ${role}: plain/${model}`).join("\n")}
startup:
  setupWizard: false
`
  );
  cpSync(path.join(agent, "models.yml"), path.join(evidence, "profile-models.yml"));
  cpSync(path.join(agent, "config.yml"), path.join(evidence, "profile-config.yml"));
}

function installPlugin(): void {
  const env = { HOME: rig.home, OMP_PROFILE: rig.profile, PATH: sessionPath };
  const install = Bun.spawnSync([rig.omp, "plugin", "install", rig.plugin], {
    cwd: rig.plugin,
    env,
    stdout: "pipe",
    stderr: "pipe",
  });
  if (install.exitCode !== 0)
    throw new Error(`omp plugin install ${rig.plugin}: ${install.stderr.toString().trim()}`);
  const listing = Bun.spawnSync([rig.omp, "plugin", "list", "--json"], {
    cwd: rig.plugin,
    env,
    stdout: "pipe",
    stderr: "pipe",
  });
  const parsed = JSON.parse(listing.stdout.toString()) as { npm?: Json[] };
  writeFileSync(path.join(evidence, "plugins.json"), JSON.stringify(parsed, null, 2));
  const enabled = (parsed.npm ?? [])
    .filter((plugin) => plugin.enabled === true)
    .map((plugin) => `${str(plugin.name)}@${str(plugin.version)}`);
  if (enabled.length !== 1 || !enabled[0]?.startsWith("@sjawhar/pi-envoy@")) {
    throw new Error(
      `the profile ${rig.profile} has ${enabled.join(", ") || "no plugin"} enabled, want this checkout's pi-envoy alone`
    );
  }
  console.log(
    `   the plain session's profile ${rig.profile} has ${enabled[0]} alone (no pi-legion, no role prompt)`
  );
}

/** A planted text control's one change to the installed plugin's copy, never to the checkout. */
function plantText(): void {
  if (rig.arm === "dispatch-first-procedure") {
    const file = path.join(rig.plugin, "dist", "skills", "dispatch-first", "SKILL.md");
    const using = shippedSkill("using-dispatch");
    const procedure = /## 1\.[\s\S]*?(?=\n## )/.exec(using)?.[0];
    if (procedure === undefined) throw new Error("using-dispatch holds no section 1 to paste");
    writeFileSync(file, `${readFileSync(file, "utf8").trimEnd()}\n\n${procedure.trim()}\n`);
    console.log(
      `   planted: using-dispatch's "${procedure.split("\n")[0]}" pasted into the plugin copy's dispatch-first (${file})`
    );
  }
  if (rig.arm === "search-help-no-patterns") {
    const file = path.join(rig.plugin, "dist", "dispatch.js");
    let text = readFileSync(file, "utf8");
    const cuts = [
      /Use two or three words[^.]*\.\s?/g,
      /With no hits, remove a word before adding one\.\s?/g,
      /Try two or three wordings\.\s?/g,
      /OR searches alternatives[^.]*\.\s?/g,
    ];
    let count = 0;
    for (const cut of cuts) {
      text = text.replace(cut, () => {
        count += 1;
        return "";
      });
    }
    if (count === 0)
      throw new Error("the plugin's dispatch bundle holds none of the search patterns to cut");
    writeFileSync(file, text);
    console.log(
      `   planted: ${count} search-pattern sentences cut from the plugin copy's dispatch bundle (${file})`
    );
  }
}

async function main(): Promise<void> {
  console.log(`== setup`);
  console.log(
    `   arm ${rig.arm}, stage ${rig.stage}; session ${report.session}; reader ${report.reader}`
  );
  try {
    const recorder = startRecorder();
    writeProfile(recorder);
    installPlugin();
    plantText();
    await seedWorld();
    makeScripts();
    console.log(
      `   scratch project ACME: ${Object.entries(world.issues)
        .map(([k, v]) => `${k}=${v}`)
        .join(" ")}; model requests go to the recorder at ${recorder}`
    );
  } catch (error) {
    console.log(`FAIL setup: ${message(error)}`);
    writeReport();
    process.exit(2);
  }
  await shipsStep();
  await firstRequestSteps();
  await scenarioA();
  await scenarioB();
  await scenarioC();
  await scenarioD();
  if (existsSync(standinCalls)) {
    cpSync(standinCalls, path.join(evidence, "standin-calls.jsonl"));
  }
  writeFileSync(path.join(evidence, "world.json"), JSON.stringify({ ...world, storage }, null, 2));
  writeReport();
  const failed = report.steps.filter((s) => s.outcome === "fail");
  const kept = report.steps.flatMap((s) =>
    s.assertions.filter((a) => a.outcome === "kept").map((a) => `${s.name}/${a.name}`)
  );
  console.log(
    `steps: ${report.steps.length}, failed: ${failed.map((s) => s.name).join(", ") || "none"}, kept by the stage rule: ${kept.join(", ") || "none"}; model requests: ${requestCount}`
  );
  process.exit(failed.length > 0 ? 1 : 0);
}

await main();
