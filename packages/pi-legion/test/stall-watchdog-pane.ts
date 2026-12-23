// The pane the stall watch's live proof drives: one Legion phase-worker session on the real Oh My
// Pi, with the stand-in that is its model gateway, its daemon and its Envoy listener, and the
// helpers a case reads it with. Each watchdog test file registers its cleanup in its own scope.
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

/** The binary (LEGION_TEST_OMP) and the NATS server (LEGION_TEST_NATS_URL) every case here runs
 *  against: a run without both skips, except on GitHub Actions, where it throws (`ompNatsGuard`). */
const ompNats = ompNatsGuard();

/** What each watchdog case passes to `test.skipIf`. */
export const skip = ompNats.skip;

const PROJECT = "watch";
export const ROLE = "implementer";
const TREE = "WATCH-1";
export const ISSUE = "WATCH-2";

/** The registration secret the stand-in daemon answers, and the boot token the pane starts with:
 * random, as the daemon's are, since the pane holds each (`@legion/contracts/held-secrets`). */
const REGISTRATION_SECRET = fixtureSecret("reg");
const BOOT_TOKEN = fixtureSecret("boot");

/** The daemon's assignment, sent as the RPC prompt. Every turn of the pane's own conversation
 * carries it, which is what tells a turn from a side request. */
const ASSIGNMENT = `Implement ${ISSUE}. WATCH-ROLE-ASSIGNMENT.`;

/** Who a phase worker's stuck call is told about: the tree's architect, on the role topic
 * `roleToken` builds (`packages/contracts/src/legion-roles.ts`). */
export const ARCHITECT_TOPIC = `notifications.role.legion-${PROJECT}-${TREE.toLowerCase()}-architect`;

/** The bound for a call no deadline judges (`LEGION_STALL_CALL_BOUND_MS`): six seconds, `main`'s,
 * so a wedged cell is overdue seconds after it starts rather than four hours later. It holds what
 * a case needs done inside a call before the watch may judge it: the wedging cell's 1.5-second
 * wait past its gate and its child's start (`wedgeCell`), the warming cell's kernel start (about
 * 1.4 s unloaded, measurement 2 in `extensions/legion-stall-watchdog-omp.test.ts`'s header, which
 * a loaded runner stretches several times over), and the control case's cell, which starts the
 * kernel and returns. A shorter bound would let a slow warming cell be judged in place of the
 * wedging one, so it stays at `main`'s. */
export const BOUND_MS = 6_000;

/** The gap between the ladder's steps (`LEGION_STALL_STEP_MS`) on a pane whose host has its
 * `abort()`: five seconds, which is the gap the steps had when they landed on the plugin's old
 * 5-second sweep, and longer than the host's own `abort()` takes to end a turn (about five
 * seconds, the measurements in `extensions/legion-stall-watchdog-omp.test.ts`'s header), so the
 * step after the abort never runs while the abort is still landing. */
export const STEP_MS = 5_000;

/** The gap between the ladder's steps on a pane whose host has no `abort()` (`denyAbort`): two
 * and a half seconds. `STEP_MS` is as long as it is to outlast an abort that is still landing,
 * and on that host the abort fails at once, so no abort is landing when the step after it runs.
 * The plugin then sweeps every second, `stallSweepMs`'s floor. */
export const NO_ABORT_STEP_MS = 2_500;

/** How often the plugin sweeps its book on the `STEP_MS` gap (`stallSweepMs`): a quarter of it,
 * 1.25 s. A pane on `NO_ABORT_STEP_MS` sweeps more often, every second. */
export const SWEEP_MS = stallSweepMs({ stepMs: STEP_MS });

/** The grace the watch gives a call past the deadline its own arguments declare
 * (`LEGION_STALL_CALL_GRACE_MS`): one second. */
export const GRACE_MS = 1_000;

/** The deadline the backgrounded-call case's shell command declares, which is the rule that
 * would judge that call were its record still open, and also when the host kills the job it
 * backgrounded: ten seconds. The steer backgrounds the call the moment it begins (measurement 5
 * in `@legion/pi-shared/stall-watchdog`'s header), so the background lands well inside it, and
 * the rule comes due well within the case. */
export const SHELL_DEADLINE_MS = 10_000;

/** How long a case watches for something that must not happen once a moment `dueMs` passes,
 * when a record due then would be written by the next sweep: past `dueMs` by two of the
 * plugin's sweeps (`SWEEP_MS`) and a margin of two seconds. */
export function quietPast(dueMs: number): number {
  return dueMs + 2 * SWEEP_MS + 2_000;
}

/** How long a case watches for something that must not happen: the bound, two of the plugin's
 * sweeps, and a margin (`quietPast`). */
export const QUIET_MS = quietPast(BOUND_MS);

export const COLD_PANE_GUARD_MS = 300_000;

const cleanup: Cleanup = [];

/** Register cleanup in the calling test file, not when this shared module is first loaded. */
export function useWatchdogCleanup() {
  afterEach(async () => {
    for (const step of cleanup.splice(0).reverse()) await step();
  }, COLD_PANE_GUARD_MS);
  return temporaryDirectories("legion-watch");
}

/** A Messages request's whole conversation, as one string to find texts in. */
export function conversation(request: Request): string {
  return JSON.stringify(request.body.messages ?? null);
}

/**
 * Whether a process is still running, asked of `/proc` rather than read from a log line. A
 * process the kernel holds as a zombie has ended and is waiting for its parent to reap it, which
 * a signal of 0 still answers for: a cell that was killed while looping never reaps the child the
 * first step ended, so the state letter is what says the child is gone.
 */
export async function runs(pid: number): Promise<boolean> {
  if (!Number.isInteger(pid) || pid <= 0) throw new Error(`${pid} is no process to ask about`);
  let stat: string;
  try {
    stat = await readFile(`/proc/${pid}/stat`, "utf8");
  } catch {
    return false;
  }
  // `/proc/<pid>/stat` holds the executable's name in parentheses, which may itself hold spaces
  // and parentheses, and the state letter is the field after the last of them.
  return (
    stat
      .slice(stat.lastIndexOf(")") + 1)
      .trim()
      .charAt(0) !== "Z"
  );
}

/**
 * Waits until `pid` is gone, and fails at the row's deadline if it never is.
 *
 * The ladder's first step sends SIGKILL and counts the signal (`src/stall-recovery.ts:242-243`);
 * it does not wait for the task to end, and the kernel ends it after that call has returned. So
 * the step's record is written while the process may still be on its way out, and a read of
 * `/proc` taken the moment a case sees that record can still find it running — once in 20 runs
 * of the first case under six busy loops on a 2-CPU pod, where the margin is thinnest
 * (dispatch://INFRA-2188). Waiting proves what the immediate read meant to prove, since a
 * process the step never ended still fails the case.
 */
export async function gone(pane: StallPane, pid: number): Promise<void> {
  await pane.until(`process ${pid} to be gone after the step ended it`, async () =>
    (await runs(pid)) ? undefined : true
  );
}

/** The counter file one claim counts its own stall exits in, under `stateDir`. */
export function exitsFile(stateDir: string): string {
  return stallExitsFile(stateDir, { kind: "phase-worker", role: ROLE, tree: TREE, issue: ISSUE });
}

/** The file the gate extension below writes as the call whose cell writes `pidFile` begins, and
 * which that cell waits for before it starts its child. */
function gateFile(pidFile: string): string {
  return `${pidFile}.started`;
}

/**
 * The cell a case wedges its turn with. It waits for its gate (`gateExtension`, which the case's
 * pane loads with `PaneOptions.gate`), which is written once the host's `tool_execution_start`
 * for this call, the event the plugin starts the call's clock at, has reached the extensions
 * (measurement 2). It then waits 1.5 s more before it starts its child, because rule 2 of
 * `src/stall-recovery.ts` compares the call's start with the child's, and the evidence reads the
 * child's start in ticks after `/proc/stat`'s whole-second `btime` (`bootTimeMs` in
 * `src/stall-evidence.ts`): a child started at the gate could read as up to a second older than
 * the call, which rule 2 cannot see. With `goOn` it keeps running after that child has died,
 * which is what carries the ladder to its second step, and without it the cell is waiting on the
 * child and returns the moment the first step ends it.
 */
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

/** The cell that warms this session's `eval` kernel: a call of its own that starts the kernel and
 * returns, so the kernel is older than every call made after it (measurement 2). */
export const WARM_CELL = call("eval", {
  language: "py",
  code: WARM_CODE,
  timeout: 600,
});

// A cold interpreter under load can take longer than the watchdog's test bound. Hold the pane's
// clock only for this setup cell. The next call starts on real time so its age and its children's
// /proc start times remain comparable, and every assertion still sees the real watchdog.
const HOLD_WARM_CLOCK = `export default function holdWarmClock(pi) {
  const realNow = Date.now;
  let warmAt;
  Date.now = () => warmAt ?? realNow();
  pi.on("tool_call", (event) => {
    // Resume at the next call, after Legion has had a chance to close the preparation call.
    warmAt = event.toolName === "eval" && event.input.code === ${JSON.stringify(WARM_CODE)}
      ? realNow()
      : undefined;
  });
}
`;

/**
 * The turns of a case whose kernel must outlive the call that wedges: the warming cell, then the
 * wedging cell, then `then` for every turn after. The case's pane loads that cell's gate, given
 * the same `pidFile` as `PaneOptions.gate`. The warming cell is what keeps the first step
 * about the cell's own child. A kernel the wedged call itself started is a descendant of the agent
 * that started inside that call, so rule 2 of `src/stall-recovery.ts` is right to take it — and on
 * a host slower than this one to start `python3`, takes it, ending the cell with it (measurement
 * 2). A case about what becomes of the cell must therefore be a case whose kernel is older.
 */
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

/**
 * The one-handler extension a case that wedges its turn loads beside the plugin
 * (`PaneOptions.gate`). As the call whose arguments carry `pidFile` begins — the wedging cell,
 * which writes its child's pid there — it writes that cell's gate (`gateFile`). It is handed the
 * same `tool_execution_start` the plugin starts the call's clock at (`extensions/legion.ts`), and
 * `startPane` loads it after the plugin, so the cell that waits for the file starts its child
 * once the call's clock runs, rather than a fixed time after the cell began. The 1.5 s the cell
 * waits after the gate covers the reading of the child's start (`wedgeCell`), far more than any
 * gap between the two handlers of one event. Nothing of the plugin is replaced.
 */
const gateExtension = (pidFile: string): string => `import { writeFileSync } from "node:fs";
export default function gate(pi) {
  pi.on("tool_execution_start", (event) => {
    if (!JSON.stringify(event.args ?? {}).includes(${JSON.stringify(pidFile)})) return;
    writeFileSync(${JSON.stringify(gateFile(pidFile))}, "");
  });
}
`;

/**
 * The one-handler extension the last step's cases load beside the plugin. `abort` is not an own
 * property of the session context: it lives on the object every context is made from, so dropping
 * it there leaves every extension of that run — this plugin included — with the host
 * `src/stall-abort.ts` documents, the one whose `ctx.abort()` is not a function. The plugin's own
 * second step still runs; it fails for the host's reason and the ladder goes on to the step that
 * ends the process.
 */
const NO_ABORT_EXTENSION = `export default function noAbort(pi) {
  pi.on("session_start", (_event, context) => {
    const host = Object.getPrototypeOf(context);
    if (host !== null && Object.getOwnPropertyDescriptor(host, "abort") !== undefined) {
      Object.defineProperty(host, "abort", { value: undefined, configurable: true });
    }
  });
}
`;

/** What the steering delivery below carries, and what the pane's answer to it must contain, so a
 * case can find the turn the steer started among the pane's own. */
export const STEER_TEXT = "WATCH-STEER: your architect asks how the work is going.";

/** The file the extension below writes one line into for each run end of its session, under the
 * pane's own state directory. */
const AGENT_ENDS_FILE = "agent-ends.jsonl";

/** What an extension of the pane is handed at one run end: the two fields a continuing end sets
 * and the one the host answers for a steered one, as the entry's `agent_end` handler could read
 * them. */
export interface AgentEndSeen {
  readonly willContinue: boolean | null;
  readonly awaitingAsyncWork: boolean | null;
  readonly pendingMessages: boolean | null;
}

/**
 * The one-handler extension a steering case loads beside the plugin. It sends one steering
 * delivery as the call whose arguments carry `marker` begins — the case's wedging call — with the
 * options an Envoy role delivery is sent with
 * (`pi.sendMessage(…, { deliverAs: "steer", triggerTurn: false })` in
 * `packages/pi-envoy/extensions/envoy.ts`), so what lands on the running turn is what a message
 * from this worker's architect lands as. Nothing of the plugin is replaced: this extension only
 * does what a delivery on this session's own consumer would have done, which this case's
 * stand-in listener relays none of.
 *
 * It also writes down what each run end hands an extension, which is how a case shows that the
 * entry's close at either end is a choice: the host does tell them apart, and the watch reads
 * none of it.
 */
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

/** How one pane differs from the others. */
export interface PaneOptions {
  /** The scratch root's prefix. */
  readonly name: string;
  /** `LEGION_STATE_DIR`: where this claim's stall exit count lives, shared by its launches. */
  readonly stateDir: string;
  /** Answers turn `index` (1 for the first) of the pane's own conversation. */
  readonly reply: (index: number, request: Request) => readonly Block[];
  /** `LEGION_STALL_CALL_BOUND_MS` for this pane, `BOUND_MS` by default. A case whose
   * proposition is about the deadline rule raises it, so the bound judges nothing of its own
   * while it waits. */
  readonly boundMs?: number;
  /** Loads the no-abort extension above (`NO_ABORT_EXTENSION`), so the host has no `abort()` and
   * the ladder reaches its last step, and steps on that host's own gap, `NO_ABORT_STEP_MS`. A
   * pane that loads it may end its own process, which `until` then expects. */
  readonly denyAbort?: boolean;
  /** Loads the steering extension above: `text` is delivered as the call whose arguments carry
   * `when` begins. */
  readonly steer?: { readonly text: string; readonly when: string };
  /** The pid file of the case's wedging cell (`warmedWedge`): loads the gate extension above
   * (`gateExtension`), whose file the cell waits for before it starts its child. */
  readonly gate?: string;
}

/** One running pane, and what a case may ask of it. */
export interface StallPane {
  /** Every request the stand-in served: the gateway's, the daemon's and the listener's. */
  readonly requests: Request[];
  /** The turns of the pane's own conversation, in order. */
  readonly turns: () => Request[];
  /** Every `POST /v1/messages/publish` the pane made: the stuck call's notice, and the notice
   * that the ladder stopped short of a step. */
  readonly publishes: () => Record<string, unknown>[];
  /** This launch's stall-watch records, in the order its transcript holds them. */
  readonly records: () => Promise<StallWatchRecord[]>;
  /** The text of each message the worker sent its own session to start the work again. */
  readonly restarts: () => Promise<string[]>;
  /** Every RPC frame omp printed, in order: what the host says it did, beside what the plugin
   * recorded that it did. */
  readonly frames: () => Record<string, unknown>[];
  /** What each run end of this session handed an extension, in order; empty for a pane that
   * loads no steering extension (`steerExtension`). */
  readonly agentEnds: () => Promise<AgentEndSeen[]>;
  /** The status omp exited with, once it has. */
  readonly exited: Promise<number>;
  /** Whether omp is still running. */
  readonly running: () => boolean;
  /** Waits until a read of the transcript finds it ending on a finished line. A case that reads
   * an empty result as proof a record is absent calls this first, after the quiet period in
   * which nothing should be written: the only line that could falsify such a read is one a
   * write has not finished, which `records()` withholds while the pane runs. It is a separate
   * read from the one that follows, so it does not promise that one finds the file whole — it
   * narrows the window to the gap between the two. Fails naming the file at the row's deadline. */
  settled(): Promise<void>;
  /** Waits through the shared wait until `probe` answers, failing on `what` at the row's
   * deadline, and at once when omp has exited while the case waits on it. */
  until<T>(what: string, probe: () => T | undefined | Promise<T | undefined>): Promise<T>;
}

/**
 * Starts one Legion phase-worker pane on the real Oh My Pi: pi-envoy's extension and this
 * package's, the role's `LEGION_*` environment against a stand-in that is the model gateway, the
 * daemon's register, ready, activity, owed and grant routes and the Envoy listener, and the three
 * stall numbers set low. The pane takes no NATS delivery of its own and is given a real server
 * all the same (`LEGION_TEST_NATS_URL`): a session receives only what its own consumer holds
 * (INFRA-771), so one that can open no relay subject is answered no consumer, every registration
 * of its fails, and its claim boot ends the session rather than running on deaf. A side request —
 * the run-end self-check, a routing hint — is answered at once with one word, since none of them
 * is a turn; a turn of the pane's own conversation is answered from `reply`.
 */
export async function startPane(options: PaneOptions): Promise<StallPane> {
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
    // The phase reminder asks the daemon what the claim owes, and the stand-in answers nothing,
    // so the reminder puts nothing in front of this role and every turn a case sees is one it
    // asked for. The stall watch's notice asks the same route for the architect that owns the
    // claim, and the answer names none, so it goes to the tree's architect (`stallNoticeTopic`,
    // `pi-legion/src/stall-evidence.ts`).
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
    // The Envoy listener, which serves `/v1/` and nothing else: registration, the role claim, the
    // publish below, and any other `/v1/` read answer with an interest. A path outside it is a
    // route this stand-in does not serve, and it is refused.
    if (!url.pathname.startsWith("/v1/")) {
      return Response.json({ error: `no stand-in route ${url.pathname}` }, { status: 404 });
    }
    if (url.pathname === "/v1/messages/publish") {
      // The listener's answer to a publish it took: an envelope, which the client parses before it
      // answers the worker (`EnvelopeSchema`, packages/contracts/src/envelope.ts).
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
    // Registration, the role claim, and any other `/v1/` read answer with an interest. A
    // registration is answered a consumer on the session's own relay subject, the one path a
    // message reaches a session by (INFRA-771); an answer without one leaves the pane deaf and
    // its claim boot fails.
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
  // The `eval` kernel is written under this pane's own TMPDIR, as it is under a pod's, rather than
  // into the machine's shared /tmp.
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
  // The stream closing is how a case learns the pane ended itself; the rejection is handled here,
  // so a case reads `exited` and `running` rather than racing a promise.
  rpc.closed.catch(() => undefined);
  let running = true;
  void rpc.exited.then(() => {
    running = false;
  });
  rpc.send({ type: "prompt", message: ASSIGNMENT });

  /** This launch's transcript entries of `customType`. The file is appended to as the session
   * runs, so a case reads it while the pane is still running — and after it has ended itself.
   * While it runs, a read can land between a line's bytes and its newline, so the unfinished
   * last line is withheld rather than handed to `JSON.parse` half-written
   * (`transcript-entries.ts`, dispatch://INFRA-2188); once the pane has exited nothing will
   * finish it, so every line is parsed and a fragment throws where it is written. A case that
   * reads an empty result as proof a record is absent waits for `settled()` first. */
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
      // Read the pane's state before the file, never after: a read that catches half a line
      // while the pane then exits would be marked "gone" and parsed, and the parse error would
      // stand in for the real failure, which is that omp exited (dispatch://INFRA-2188).
      const writer = running ? "alive" : "gone";
      let written: string;
      try {
        written = await readFile(endsFile, "utf8");
      } catch {
        return [];
      }
      // The pane's own extension appends to this file (`steerExtension`), so the last line can
      // be half-written while the pane runs; see `entries` above.
      return writtenLines(written, writer).map(
        (line): AgentEndSeen => JSON.parse(line) as AgentEndSeen
      );
    },
    exited: rpc.exited,
    running: () => running,
    settled: () => awaitSettled(sessions),
    async until(what, probe) {
      // The answer is boxed, so a probe whose answer is falsy (a 0, an empty string) still ends
      // the wait: only `undefined` is "not yet". A poll, because what is awaited is a line in a
      // transcript the pane writes and a request it makes, neither of which this process can be
      // woken by.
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

/** The pid the pane's cell wrote to `pidFile`, once it has; the case ends that process at
 * cleanup, so no `sleep` of a case outlives its run. */
export async function childOf(pane: StallPane, pidFile: string): Promise<number> {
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
    } catch {
      // The step under test ended it, which is what most of these cases are about.
    }
  });
  return pid;
}

/** Drives the same real wedge in every launch whose host has no abort method. */
export async function startWedgedExitPane(name: string, stateDir: string, pidFile: string) {
  const pane = await startPane({
    name,
    stateDir,
    denyAbort: true,
    gate: pidFile,
    reply: warmedWedge(pidFile, { goOn: true }, "Noted."),
  });
  await childOf(pane, pidFile);
  return pane;
}

/** The records of one kind this launch wrote. */
export function ofKind<K extends StallWatchRecord["kind"]>(
  records: readonly StallWatchRecord[],
  kind: K
): Extract<StallWatchRecord, { kind: K }>[] {
  return records.filter(
    (record): record is Extract<StallWatchRecord, { kind: K }> => record.kind === kind
  );
}

/** The step of `kind` this launch recorded, if it has recorded one. */
export function stepOf(
  records: readonly StallWatchRecord[],
  step: "end-processes" | "abort-turn" | "exit-process"
) {
  return ofKind(records, "step").find((record) => record.step === step);
}

/** This session's `eval` kernel, as the evidence found it in the agent's tree: the one process
 * whose command is the Python runner (`STALL_TOOL_RUNNERS`, `src/stall-recovery.ts`). */
export function kernelOf(evidence: StallEvidenceRecord): StallEvidenceProcess {
  if (!evidence.tree.read) throw new Error(`the tree was not read: ${evidence.tree.reason}`);
  const kernel = evidence.tree.processes.find((process) =>
    process.command.includes("omp-python-runner-")
  );
  if (kernel === undefined) throw new Error("no `eval` kernel was in the agent's tree");
  return kernel;
}
