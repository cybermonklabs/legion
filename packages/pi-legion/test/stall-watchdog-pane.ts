import { afterEach } from "bun:test";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { stallSweepMs } from "@legion/pi-shared/stall-limits";
import {
  type Block,
  type Cleanup,
  call,
  deliveryFor,
  isSelfCheck,
  messageStream,
  ompNatsGuard,
  ompRoot,
  type Request,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { writtenLines } from "@legion/test-fixtures/transcript-lines";
import { until } from "@legion/test-fixtures/wait";
import { STALL_RESTART_MESSAGE } from "../src/stall-abort";
import {
  STALL_WATCH_ENTRY,
  type StallEvidenceProcess,
  type StallEvidenceRecord,
  type StallWatchRecord,
} from "../src/stall-evidence";
import { stallExitsFile } from "../src/stall-exits";
import { awaitSettled, transcriptEntries } from "./transcript-entries";

const ompNats = ompNatsGuard();

export const skip = ompNats.skip;

const PROJECT = "watch";
export const ROLE = "implementer";
const TREE = "WATCH-1";
export const ISSUE = "WATCH-2";

const REGISTRATION_SECRET = fixtureSecret("reg");
const BOOT_TOKEN = fixtureSecret("boot");

const ASSIGNMENT = `Implement ${ISSUE}. WATCH-ROLE-ASSIGNMENT.`;

export const ARCHITECT_TOPIC = `notifications.role.legion-${PROJECT}-${TREE.toLowerCase()}-architect`;

export const BOUND_MS = 6_000;

export const STEP_MS = 5_000;

export const NO_ABORT_STEP_MS = 2_500;

export const SWEEP_MS = stallSweepMs({ stepMs: STEP_MS });

export const GRACE_MS = 1_000;

export const SHELL_DEADLINE_MS = 10_000;

export function quietPast(dueMs: number): number {
  return dueMs + 2 * SWEEP_MS + 2_000;
}

export const QUIET_MS = quietPast(BOUND_MS);

export const COLD_PANE_GUARD_MS = 300_000;

export function useWatchdogPane() {
  const cleanup: Cleanup = [];
  afterEach(async () => {
    for (const step of cleanup.splice(0).reverse()) await step();
  }, COLD_PANE_GUARD_MS);
  const launch = startPane.bind(undefined, cleanup);
  const child = childOf.bind(undefined, cleanup);
  return {
    scratchDir: temporaryDirectories("legion-watch"),
    startPane: launch,
    childOf: child,
    async startWedgedExitPane(name: string, stateDir: string, pidFile: string) {
      const pane = await launch({
        name,
        stateDir,
        denyAbort: true,
        gate: pidFile,
        reply: warmedWedge(pidFile, { goOn: true }, "Noted."),
      });
      await child(pane, pidFile);
      return pane;
    },
  };
}

export function conversation(request: Request): string {
  return JSON.stringify(request.body.messages ?? null);
}

export async function runs(pid: number): Promise<boolean> {
  if (!Number.isInteger(pid) || pid <= 0) throw new Error(`${pid} is no process to ask about`);
  let stat: string;
  try {
    stat = await readFile(`/proc/${pid}/stat`, "utf8");
  } catch {
    return false;
  }
  return (
    stat
      .slice(stat.lastIndexOf(")") + 1)
      .trim()
      .charAt(0) !== "Z"
  );
}

export async function gone(pane: StallPane, pid: number): Promise<void> {
  await pane.until(`process ${pid} to be gone after the step ended it`, async () =>
    (await runs(pid)) ? undefined : true
  );
}

export function exitsFile(stateDir: string): string {
  return stallExitsFile(stateDir, { kind: "phase-worker", role: ROLE, tree: TREE, issue: ISSUE });
}

function gateFile(pidFile: string): string {
  return `${pidFile}.started`;
}

function wedgeCell(pidFile: string, options: { readonly goOn: boolean }) {
  return [
    "import pathlib, subprocess, time",
    `gate = pathlib.Path(${JSON.stringify(gateFile(pidFile))})`,
    "while not gate.exists():",
    "    time.sleep(0.05)",
    "time.sleep(1.5)",
    'p = subprocess.Popen(["/bin/sleep", "3000"])',
    `pathlib.Path(${JSON.stringify(pidFile)}).write_text(str(p.pid))`,
    "print('the child is', p.pid)",
    ...(options.goOn
      ? ["while True:", "    time.sleep(0.5)"]
      : ["p.wait()", "print('the child is gone')"]),
  ].join("\n");
}

const WARM_CODE = "print('the kernel is ready')";

export const WARM_CELL = call("eval", {
  language: "py",
  code: WARM_CODE,
  timeout: 600,
});

const HOLD_WARM_CLOCK = `export default function holdWarmClock(pi) {
  const realNow = Date.now;
  let warmAt;
  Date.now = () => warmAt ?? realNow();
  pi.on("tool_call", (event) => {
    warmAt = event.toolName === "eval" && event.input.code === ${JSON.stringify(WARM_CODE)}
      ? realNow()
      : undefined;
  });
}
`;

export function warmedWedge(
  pidFile: string,
  options: { readonly goOn: boolean },
  then: string
): (index: number) => readonly Block[] {
  return (index) => {
    if (index === 1) return [WARM_CELL];
    if (index === 2) {
      return [call("eval", { language: "py", code: wedgeCell(pidFile, options), timeout: 600 })];
    }
    return [{ type: "text", text: then }];
  };
}

const gateExtension = (pidFile: string): string => `import { writeFileSync } from "node:fs";
export default function gate(pi) {
  pi.on("tool_execution_start", (event) => {
    if (!JSON.stringify(event.args ?? {}).includes(${JSON.stringify(pidFile)})) return;
    writeFileSync(${JSON.stringify(gateFile(pidFile))}, "");
  });
}
`;

const NO_ABORT_EXTENSION = `export default function noAbort(pi) {
  pi.on("session_start", (_event, context) => {
    const host = Object.getPrototypeOf(context);
    if (host !== null && Object.getOwnPropertyDescriptor(host, "abort") !== undefined) {
      Object.defineProperty(host, "abort", { value: undefined, configurable: true });
    }
  });
}
`;

export const STEER_TEXT = "WATCH-STEER: your architect asks how the work is going.";

const AGENT_ENDS_FILE = "agent-ends.jsonl";

export interface AgentEndSeen {
  readonly willContinue: boolean | null;
  readonly awaitingAsyncWork: boolean | null;
  readonly pendingMessages: boolean | null;
}

const steerExtension = (
  text: string,
  marker: string,
  endsFile: string
): string => `import { appendFileSync } from "node:fs";
export default function steer(pi) {
  let sent = false;
  pi.on("tool_execution_start", (event) => {
    if (sent || !JSON.stringify(event.args ?? {}).includes(${JSON.stringify(marker)})) return;
    sent = true;
    pi.sendMessage(${JSON.stringify(text)}, { deliverAs: "steer", triggerTurn: false });
  });
  pi.on("agent_end", (event, context) => {
    const seen = {
      willContinue: event.willContinue ?? null,
      awaitingAsyncWork: event.awaitingAsyncWork ?? null,
      pendingMessages:
        typeof context?.hasPendingMessages === "function" ? context.hasPendingMessages() : null,
    };
    appendFileSync(${JSON.stringify(endsFile)}, JSON.stringify(seen) + "\\n");
  });
}
`;

export interface PaneOptions {
  readonly name: string;
  readonly stateDir: string;
  readonly reply: (index: number, request: Request) => readonly Block[];
  readonly boundMs?: number;
  readonly denyAbort?: boolean;
  readonly steer?: { readonly text: string; readonly when: string };
  readonly gate?: string;
}

export interface StallPane {
  readonly requests: Request[];
  readonly turns: () => Request[];
  readonly publishes: () => Record<string, unknown>[];
  readonly records: () => Promise<StallWatchRecord[]>;
  readonly restarts: () => Promise<string[]>;
  readonly frames: () => Record<string, unknown>[];
  readonly agentEnds: () => Promise<AgentEndSeen[]>;
  readonly exited: Promise<number>;
  readonly running: () => boolean;
  settled(): Promise<void>;
  until<T>(what: string, probe: () => T | undefined | Promise<T | undefined>): Promise<T>;
}

async function startPane(cleanup: Cleanup, options: PaneOptions): Promise<StallPane> {
  const { binary, nats } = ompNats.setup();
  const registered: Record<string, unknown> = JSON.parse(
    await readFile(
      path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api/register.json"),
      "utf8"
    )
  );
  const { root, home, workspace, sessions } = await ompRoot(
    binary,
    `legion-${options.name}-`,
    cleanup
  );

  const turns: Request[] = [];
  let sides = 0;
  let grants = 0;
  const { requests, base } = serveStandin(cleanup, (url, body) => {
    if (url.pathname === "/anthropic/v1/messages") {
      const request: Request = { path: url.pathname, body };
      const own = conversation(request).includes("WATCH-ROLE-ASSIGNMENT") && !isSelfCheck(request);
      if (!own) {
        sides += 1;
        return new Response(
          messageStream([{ type: "text", text: "PROCEEDING" }], `side_${sides}`),
          {
            headers: { "content-type": "text/event-stream" },
          }
        );
      }
      turns.push(request);
      return new Response(
        messageStream(options.reply(turns.length, request), `msg_${turns.length}`),
        { headers: { "content-type": "text/event-stream" } }
      );
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    if (url.pathname === "/legion/v1/claims/register") {
      return Response.json({
        ...registered,
        claimToken: `legion-${PROJECT}-${ISSUE.toLowerCase()}-${ROLE}`,
        tree: TREE,
        issue: ISSUE,
        role: ROLE,
        generation: 1,
        secret: REGISTRATION_SECRET,
      });
    }
    if (url.pathname === "/legion/v1/claims/ready") return new Response(null, { status: 204 });
    if (url.pathname === "/legion/v1/claims/activity") return new Response(null, { status: 204 });
    if (url.pathname === "/legion/v1/claims/owed") return Response.json({ owes: false, work: "" });
    if (url.pathname === "/legion/v1/grants") {
      grants += 1;
      return Response.json({
        grantId: `${PROJECT}-grant-${grants}`,
        expiresAt: "2099-01-01T00:00:00Z",
      });
    }
    if (url.pathname.startsWith("/legion/")) {
      return Response.json({ error: `no stand-in route ${url.pathname}` }, { status: 404 });
    }
    if (!url.pathname.startsWith("/v1/")) {
      return Response.json({ error: `no stand-in route ${url.pathname}` }, { status: 404 });
    }
    if (url.pathname === "/v1/messages/publish") {
      const key = String(body.idempotency_key ?? "");
      return Response.json({
        event_id: `evt-${key}`,
        source: "agent",
        source_event_id: key,
        topic: String(body.topic ?? ""),
        dedupe_key: `publish.${key}`,
        issued_at: 1,
        payload_summary: "a worker has a tool call that has not returned",
        trace_id: `trace-${key}`,
      });
    }
    return Response.json({
      session_id: typeof body.session_id === "string" ? body.session_id : "",
      machine_id: `${PROJECT}-machine`,
      dir: workspace,
      topics: [],
      ...deliveryFor(url.pathname, body, `ses_${PROJECT}`),
    });
  });
  await writeStandinProfile(home, base);

  const warmClock = path.join(root, "hold-warm-clock.ts");
  await writeFile(warmClock, HOLD_WARM_CLOCK);
  const extensions = [
    warmClock,
    path.resolve(import.meta.dir, "../../pi-envoy/extensions/envoy.ts"),
    path.resolve(import.meta.dir, "../extensions/legion.ts"),
  ];
  if (options.denyAbort === true) {
    const file = path.join(root, "no-abort.ts");
    await writeFile(file, NO_ABORT_EXTENSION);
    extensions.push(file);
  }
  const endsFile = path.join(options.stateDir, AGENT_ENDS_FILE);
  if (options.steer !== undefined) {
    const file = path.join(root, "steer.ts");
    await writeFile(file, steerExtension(options.steer.text, options.steer.when, endsFile));
    extensions.push(file);
  }
  if (options.gate !== undefined) {
    const file = path.join(root, "gate.ts");
    await writeFile(file, gateExtension(options.gate));
    extensions.push(file);
  }
  const temporary = path.join(root, "tmp");
  await mkdir(temporary, { recursive: true });

  const frames: Record<string, unknown>[] = [];
  const rpc = spawnRpc(
    binary,
    {
      extensions,
      home,
      workspace,
      sessions,
      env: {
        TMPDIR: temporary,
        ENVOY_URL: base,
        ENVOY_NATS_URL: nats,
        LEGION_DAEMON_URL: base,
        LEGION_ROLE: ROLE,
        LEGION_TREE: TREE,
        LEGION_ISSUE: ISSUE,
        LEGION_GENERATION: "1",
        LEGION_PROJECT: PROJECT,
        LEGION_BOOT_TOKEN: BOOT_TOKEN,
        LEGION_STATE_DIR: options.stateDir,
        LEGION_WORKSPACE: workspace,
        LEGION_STALL_CALL_GRACE_MS: String(GRACE_MS),
        LEGION_STALL_CALL_BOUND_MS: String(options.boundMs ?? BOUND_MS),
        LEGION_STALL_STEP_MS: String(options.denyAbort === true ? NO_ABORT_STEP_MS : STEP_MS),
      },
      onFrame: (frame) => frames.push(frame as Record<string, unknown>),
    },
    cleanup
  );
  rpc.closed.catch(() => undefined);
  let running = true;
  void rpc.exited.then(() => {
    running = false;
  });
  rpc.send({ type: "prompt", message: ASSIGNMENT });

  const entries = async (customType: string): Promise<Record<string, unknown>[]> =>
    transcriptEntries(sessions, customType, running ? "alive" : "gone");

  const pane: StallPane = {
    requests,
    turns: () => turns,
    publishes: () =>
      requests
        .filter((request) => request.path === "/v1/messages/publish")
        .map((request) => request.body),
    records: async () =>
      (await entries(STALL_WATCH_ENTRY)).map((entry) => entry.data as StallWatchRecord),
    restarts: async () =>
      (await entries(STALL_RESTART_MESSAGE)).map((entry) => String(entry.content ?? "")),
    frames: () => frames,
    agentEnds: async () => {
      const writer = running ? "alive" : "gone";
      let written: string;
      try {
        written = await readFile(endsFile, "utf8");
      } catch {
        return [];
      }
      return writtenLines(written, writer).map(
        (line): AgentEndSeen => JSON.parse(line) as AgentEndSeen
      );
    },
    exited: rpc.exited,
    running: () => running,
    settled: () => awaitSettled(sessions),
    async until(what, probe) {
      const answered = await until(what, async () => {
        const value = await probe();
        if (value !== undefined) return { value };
        if (options.denyAbort !== true && !running) {
          throw new Error(`omp exited while this case waited for ${what}`);
        }
        return undefined;
      });
      return answered.value;
    },
  };
  await pane.until("the pane's registration with the Envoy listener", () =>
    requests.find((request) => request.path === "/v1/interests/subscribe")
  );
  return pane;
}

async function childOf(cleanup: Cleanup, pane: StallPane, pidFile: string): Promise<number> {
  const pid = await pane.until("the pid of the child the cell started", async () => {
    try {
      const read = Number(await readFile(pidFile, "utf8"));
      return Number.isInteger(read) && read > 0 ? read : undefined;
    } catch {
      return undefined;
    }
  });
  cleanup.push(async () => {
    try {
      process.kill(pid, "SIGKILL");
    } catch {}
  });
  return pid;
}

export function ofKind<K extends StallWatchRecord["kind"]>(
  records: readonly StallWatchRecord[],
  kind: K
): Extract<StallWatchRecord, { kind: K }>[] {
  return records.filter(
    (record): record is Extract<StallWatchRecord, { kind: K }> => record.kind === kind
  );
}

export function stepOf(
  records: readonly StallWatchRecord[],
  step: "end-processes" | "abort-turn" | "exit-process"
) {
  return ofKind(records, "step").find((record) => record.step === step);
}

export function kernelOf(evidence: StallEvidenceRecord): StallEvidenceProcess {
  if (!evidence.tree.read) throw new Error(`the tree was not read: ${evidence.tree.reason}`);
  const kernel = evidence.tree.processes.find((process) =>
    process.command.includes("omp-python-runner-")
  );
  if (kernel === undefined) throw new Error("no `eval` kernel was in the agent's tree");
  return kernel;
}

export type PaneRead<T> = { readonly value: T } | { readonly error: unknown };

export async function paneRead<T>(read: () => Promise<T>): Promise<PaneRead<T>> {
  try {
    return { value: await read() };
  } catch (error) {
    return { error };
  }
}

export function readValue<T>(read: PaneRead<T>): T {
  if ("error" in read) throw read.error;
  return read.value;
}

export function asPromise<T>(read: PaneRead<T>): Promise<T> {
  return "error" in read ? Promise.reject(read.error) : Promise.resolve(read.value);
}
