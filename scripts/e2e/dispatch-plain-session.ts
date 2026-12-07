// The driver of dispatch-plain-session.sh: the plain-session part of INFRA-6331's check
// c-dispatch-factoring, the lists and the search help. The script starts the services (a
// nats-server, the Envoy listener and Dispatch built from this checkout) and packs
// this checkout's @sjawhar/pi-envoy; this driver installs that plugin, and nothing else, into an
// Oh My Pi profile of the run's own, and runs one plain session through Oh My Pi's RPC mode. Every
// model request goes through a recorder of the driver's own, which keeps it and answers each turn
// as the stand-in: the steps read what the session sends, never what a model answers.
//
//   bun scripts/e2e/dispatch-plain-session.ts <rig.json>
//
// Each step prints `== <step>`, what it read, then `ok <step> (<s>s)`, `KEPT <step> (<s>s): …`
// where only the stage rule keeps a skill, or one `FAIL <step> at <assertion> (<s>s)` line for each
// assertion that does not hold. The exit status is 0 when no assertion failed, 1 when one did, and
// 2 when the run could not be set up. report.json in the evidence directory holds every assertion.
import {
  appendFileSync,
  cpSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import type { FileSink, Subprocess } from "bun";
import {
  type Block,
  messageStream,
  STANDIN_MODEL_ROLES,
  systemText,
} from "../../packages/pi-shared/test/omp-harness";

type Json = Record<string, unknown>;

/** What dispatch-plain-session.sh hands the driver, in rig.json. */
interface Rig {
  /** check, rehearsal, or the control's name. */
  readonly arm: string;
  /** `open` keeps the skills the stage rule keeps; `final` keeps none. */
  readonly stage: "open" | "final";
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
for (const dir of ["model-requests", "scenarios"]) {
  mkdirSync(path.join(evidence, dir), { recursive: true });
}

/** The one plain session the run starts, whose first request is read. */
type Scenario = "first";

const STEP = {
  ships: "pi-envoy-ships",
  offers: "plain-session-offers",
  help: "dispatch-search-help",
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
  const all = [STEP.ships, STEP.offers, STEP.help];
  const only: Record<string, string[]> = {
    "final-stage-skills": [STEP.ships],
    "search-help-no-patterns": [STEP.help],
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
  session: "stand-in",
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
  record.seconds = Math.round((Date.now() - since) / 1000);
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

// ---- the model recorder -------------------------------------------------------------------------

type Kind = "main" | "subagent" | "askgate" | "rule-check" | "side" | "other";
interface Recorded {
  readonly n: number;
  readonly label: string;
  readonly kind: Kind;
  readonly path: string;
  readonly body: Json;
}

/** The Oh My Pi dialogs that wait on a person at the terminal, which no person of this run sees. */
const DIALOGS = ["select", "confirm", "input", "editor"];

let label = "setup";
let requestCount = 0;
/** The first session's first main request, which the first-request steps read. */
let firstMain: Recorded | undefined;

function toolsOf(body: Json): Json[] {
  return Array.isArray(body.tools) ? (body.tools as Json[]) : [];
}

function kindOf(request: Pick<Recorded, "path" | "body">): Kind {
  const system = systemText(request);
  if (system.includes("You are AskGate's rule check")) return "rule-check";
  if (system.includes("You are AskGate.")) return "askgate";
  const messages = Array.isArray(request.body.messages) ? request.body.messages : [];
  if (textOf(messages.at(-1)).includes("<btw>")) return "side";
  const tools = toolsOf(request.body);
  if (system.includes("Worker agent: delegated tasks.")) return "subagent";
  if (tools.length === 0) return "other";
  return "main";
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
        const sent = { path: url.pathname, body };
        kind = kindOf(sent);
        requestCount += 1;
        const entry: Recorded = { ...sent, n: requestCount, label, kind };
        if (firstMain === undefined && label === "first" && kind === "main") firstMain = entry;
        writeFileSync(
          path.join(
            evidence,
            "model-requests",
            `${String(entry.n).padStart(5, "0")}-${label}-${kind}.json`
          ),
          JSON.stringify(body)
        );
      }
      if (!isMessages) return Response.json({ data: [] });
      return new Response(messageStream(standinReply(kind), `msg_${requestCount}`), {
        headers: { "content-type": "text/event-stream" },
      });
    },
  });
  return `http://127.0.0.1:${server.port}`;
}

// ---- the stand-in -------------------------------------------------------------------------------

/** The stand-in's answer to a request of kind: its session ends each turn at once. */
function standinReply(kind: Kind): readonly Block[] {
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
    case "main":
      return [{ type: "text", text: "Done." }];
  }
}

// ---- the plain session --------------------------------------------------------------------------

/** The PATH every plain session runs with: bun's directory and the system's, and nothing of the
 *  caller's own (no key command). */
const sessionPath = [path.dirname(process.execPath), "/usr/local/bin", "/usr/bin", "/bin"].join(
  ":"
);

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
        // Nobody sits at a plain session of this run: a dialog is answered as a person who closed
        // it.
        if (
          frame.type === "extension_ui_request" &&
          typeof frame.id === "string" &&
          DIALOGS.includes(str(frame.method))
        ) {
          this.#send({ type: "extension_ui_response", id: frame.id, cancelled: true });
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

function jsonlUnder(dir: string): string[] {
  if (!existsSync(dir)) return [];
  return (readdirSync(dir, { recursive: true }) as string[])
    .filter((file) => file.endsWith(".jsonl"))
    .map((file) => path.join(dir, file))
    .sort();
}

interface SessionRun {
  readonly scenario: Scenario;
  readonly startedAt: number;
  readonly endedAt: number;
  readonly timedOut: boolean;
  readonly calls: ToolCall[];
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
  writeFileSync(
    path.join(evidence, "scenarios", scenario, "tool-calls.json"),
    JSON.stringify(calls, null, 2)
  );
  return { scenario, startedAt, endedAt, timedOut, calls };
}

// ---- the world ----------------------------------------------------------------------------------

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

function writeFile(file: string, text: string): void {
  mkdirSync(path.dirname(file), { recursive: true });
  writeFileSync(file, text);
}

/** The session's workspace: a clone of the deployment's repository, its origin a bare repository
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
  writeFile(
    path.join(dir, "AGENTS.md"),
    "# ACME tools\n\nThis repository holds the tools of ACME's import service.\n"
  );
  writeFile(path.join(dir, "README.md"), "# ACME tools\n\nThe tools of ACME's import service.\n");
  git(dir, ["add", "-A"]);
  git(dir, ["commit", "-q", "-m", "The tools of the import service"]);
  git(dir, ["remote", "add", "origin", origin]);
  git(dir, ["push", "-q", "origin", "main"]);
  git(dir, ["branch", "-q", "--set-upstream-to=origin/main", "main"]);
  return { dir, origin };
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

async function firstRequestSteps(): Promise<void> {
  if (!plan.has(STEP.offers)) return;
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
  const first = firstMain;
  if (first !== undefined) {
    writeFileSync(path.join(evidence, "first-request-system.txt"), systemText(first));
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
      const listed = listedSkills(systemText(request));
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
}

async function searchHelpStep(): Promise<void> {
  await step(STEP.help, async (s) => {
    const help = Bun.spawnSync([path.join(rig.plugin, "bin", "dispatch"), "search", "--help"], {
      env: sessionEnv(),
      cwd: rig.work,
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

// ---- the run ------------------------------------------------------------------------------------

function writeProfile(recorder: string): void {
  const agent = path.join(rig.home, ".omp", "profiles", rig.profile, "agent");
  mkdirSync(agent, { recursive: true });
  const model = "standin-model";
  const shape = `{id: ${model}, name: ${model}, reasoning: false, input: [text], contextWindow: 200000, maxTokens: 8000}`;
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
  writeFileSync(
    path.join(agent, "config.yml"),
    `# Written by scripts/e2e/dispatch-plain-session.ts.
enabledModels:
  - plain/${model}
disabledProviders: [amazon-bedrock, bedrock-mantle, google, google-vertex, ollama, llama.cpp, lm-studio]
modelRoles:
${STANDIN_MODEL_ROLES.map((role) => `  ${role}: plain/${model}`).join("\n")}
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
  console.log(`   arm ${rig.arm}, stage ${rig.stage}; session ${report.session}`);
  try {
    const recorder = startRecorder();
    writeProfile(recorder);
    installPlugin();
    plantText();
    console.log(`   model requests go to the recorder at ${recorder}`);
  } catch (error) {
    console.log(`FAIL setup: ${message(error)}`);
    writeReport();
    process.exit(2);
  }
  await shipsStep();
  await firstRequestSteps();
  await searchHelpStep();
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
