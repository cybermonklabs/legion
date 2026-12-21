/**
 * stale-plugin-background-host.ts — the old side's packed `@sjawhar/pi-envoy` and
 * `@sjawhar/pi-legion` bundles in a process of their own, for the host part of
 * `stale-plugin-background.sh` (`TestStalePluginBackgroundLive` drives it).
 *
 * The fixed daemon holds role H's refresh while H's process reports background work. This process
 * stands beside H's pane as one more process of H's claim, on the plugin contract the daemon
 * holds as stale: it loads both bundles as the old side packed them, unmodified, and hands each
 * the stand-in host of pi-envoy's own suite (`createStandInHost` in
 * `packages/pi-envoy/test/stand-in-host.ts`, which
 * `packages/pi-envoy/scripts/role-takeover/omp-client.ts` runs the source extension against too).
 * So the registration client, the activity report and the stop callback that talk to the daemon
 * are the bundles' own; nothing here speaks for them.
 *
 * Run it as
 *
 *   bun --preload scripts/e2e/lib/stale-plugin-background-host-stub.ts \
 *     scripts/e2e/stale-plugin-background-host.ts
 *
 * with H's pane environment (its `LEGION_*`, `ENVOY_*` and `DISPATCH_*` variables, the boot token
 * file and the daemon URL among them), in H's workspace, and with:
 *
 * - `STALE_PLUGIN_HOST_BUNDLES`: a directory whose subdirectories hold the two unpacked packages;
 *   each bundle's entry is the one its packed manifest names in `omp.extensions`, as Oh My Pi
 *   finds it. pi-envoy loads first, so pi-legion finds the interface it publishes.
 * - `STALE_PLUGIN_HOST_SESSION_ID` and `STALE_PLUGIN_HOST_SESSION_FILE`: H's recorded session and
 *   its transcript, which the session manager answers from `start` on. The host never writes the
 *   transcript: every entry a bundle appends stays in this process.
 * - `STALE_PLUGIN_HOST_REQUEST_LOG`: a file this process appends one JSON line to for each request
 *   to the daemon URL, `{"at","method","route","status","code"}` (`at` when it was sent, `route`
 *   the URL's path, `code` the answer's JSON `code` or null; a request that got no answer logs
 *   status 0 and code `transport-failure`). No secret and no body is written.
 *
 * Timers the bundles arm on the session context are kept and never run on their own, as
 * omp-client keeps the heartbeat: a report pass runs when the driver asks for one (`report`), so
 * no pass of the host's own comes between the driver's steps. A failed claim's stop callback is
 * the bundle's own and ends this process with status 1; nothing here catches it.
 *
 * Protocol: the host writes `{"ready":true,"pid":N,"plugins":[...]}` once both bundles loaded,
 * then reads one JSON object per line on stdin and writes one answer per line on stdout, matched by
 * `id`, with `"ok":true` and the op's fields, or `"ok":false` and `"error"`.
 *
 *   {"id":"1","op":"start"}
 *     `session_start` to both bundles, in load order, each handler awaited as Oh My Pi awaits it;
 *     answers the bundle's own `claims/register` and boot `claims/ready`:
 *     {"register":{"status":200,"code":null},"ready":{"status":204,"code":null}}
 *   {"id":"2","op":"child","name":"H2","pidFile":"…","flagFile":"…","markerFile":"…"}
 *     starts a real `bash -c` that writes its pid, waits for the flag file, and writes the marker
 *     with its finish time (RFC 3339, nanoseconds); `getAsyncJobSnapshot` names it as a running
 *     `bash` job until it exits. Answers {"pid":N,"job":"bg_1"}.
 *   {"id":"3","op":"report"}
 *     waits for each child whose marker is written to exit, then runs pi-legion's own report
 *     interval once; answers the status and code of the `claims/activity` it sent, or
 *     {"status":0,"code":"not-sent"} where the pass sent none (it sends only a report that differs
 *     from the last one it sent, or the first after one that failed).
 *   {"id":"4","op":"raw-activity","variant":"wrong-secret"|"other-session"|"malformed"}
 *     one `claims/activity` whose body is the bundle's last report with the one change the variant
 *     names (another secret, another session, an `at` that is no time); answers its status and
 *     code.
 *   {"id":"5","op":"tool","name":"legion","args":{"op":"read_record"}}
 *   {"id":"6","op":"tool","name":"legion","args":{"op":"request_backward_move","to":"planning",
 *    "reason":"…"}}
 *     runs the registered tool's `execute`; answers {"isError","text","route","status","code",
 *     "requests"}: the route, status and code of the last daemon request it made (status 0 and
 *     code "not-sent" where it made none) and every one of them in order.
 *   {"id":"7","op":"turn"}
 *     the events of one turn, each awaited in the order Oh My Pi publishes them for a run that
 *     settles on a reply of its own: `before_agent_start`, `agent_start`, `turn_start`,
 *     `before_provider_request`, `assistant_message`, `message_start`, `message_end`, `turn_end`,
 *     the `session_stop` pass and `agent_end`. pi-legion's pass sends its turn-end report, which
 *     goes whether or not it changed; answers that `claims/activity`'s status and code (status 0
 *     and code "not-sent" where none went) and every daemon request of the turn in `requests`.
 *   {"id":"8","op":"alive"}
 *     answers {"alive":true,"uptimeMs":N}.
 *
 * Its input ending is the host going away: `session_shutdown` runs on both bundles, bounded at
 * 10 s, and the process exits 0.
 */
import { randomBytes, randomUUID } from "node:crypto";
import { appendFileSync, existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import type { Subprocess } from "bun";
import {
  createStandInHost,
  type RegisteredTool,
  type SessionContext as StandInSessionContext,
} from "../../packages/pi-envoy/test/stand-in-host.ts";
import type {
  AsyncJob,
  AsyncJobSnapshot,
  SessionContext as HostSessionContext,
  PiApi,
} from "../../packages/pi-shared/src/pi-types.ts";
import { testAgentRoster } from "../../packages/pi-shared/test/host-registry.ts";

const me = "stale-plugin-background-host";

function refuse(why: string): never {
  console.error(`${me}: ${why}`);
  process.exit(2);
}

function required(name: string): string {
  const value = process.env[name];
  if (value === undefined || value === "") refuse(`${name} is required`);
  return value;
}

const bundles = required("STALE_PLUGIN_HOST_BUNDLES");
const requestLog = required("STALE_PLUGIN_HOST_REQUEST_LOG");
const recordedSession = required("STALE_PLUGIN_HOST_SESSION_ID");
const recordedSessionFile = required("STALE_PLUGIN_HOST_SESSION_FILE");
const daemonURL = (() => {
  const value = required("LEGION_DAEMON_URL");
  try {
    return new URL(value);
  } catch {
    refuse("LEGION_DAEMON_URL is no URL");
  }
})();

/** pi-legion's report interval (`SESSION_ACTIVITY_PERIOD_MS`, in
 *  `packages/pi-legion/src/session-activity-period.ts`, or in
 *  `packages/pi-legion/extensions/legion.ts` in a bundle that predates that file), by which
 *  `report` tells it from the bundles' other intervals. */
const SESSION_ACTIVITY_PERIOD_MS = 5_000;
/** How long `report` waits for a child that wrote its marker to exit. */
const CHILD_EXIT_BOUND_MS = 10_000;
/** How long the bundles' `session_shutdown` may take once the input ends, as omp-client bounds it. */
const SHUTDOWN_BOUND_MS = 10_000;

const ENVOY = "@sjawhar/pi-envoy";
const LEGION = "@sjawhar/pi-legion";
type Extension = typeof ENVOY | typeof LEGION;

// --- The daemon's requests, as the bundles and this host send them ----------------------------

/** What the daemon answered one request: its status, and its JSON body's `code` where it has one.
 *  A request that got no answer is status 0 with `TRANSPORT_FAILURE`. */
interface Answer {
  readonly status: number;
  readonly code: string | null;
}

const NOT_SENT: Answer = { status: 0, code: "not-sent" };
const TRANSPORT_FAILURE = "transport-failure";

interface DaemonRequest {
  readonly route: string;
  /** Sent by this host (`raw-activity`), not by a bundle. */
  readonly own: boolean;
  /** Set when the answer arrives, before the caller reads the response. */
  answer?: Answer;
  readonly answered: Promise<Answer>;
}

/** The daemon URL's own path, which every route of it extends; empty for a URL at the root. */
const daemonBase = daemonURL.pathname.replace(/\/+$/, "");
const route = (path: string): string => `${daemonBase}${path}`;
const REGISTER_ROUTE = route("/legion/v1/claims/register");
const READY_ROUTE = route("/legion/v1/claims/ready");
const ACTIVITY_ROUTE = route("/legion/v1/claims/activity");

/** Every daemon request this process made, bundles' and host's, in the order they were sent. */
const daemonRequests: DaemonRequest[] = [];
/** The requests this host sends itself, told apart by their init. */
const ownRequests = new WeakSet<RequestInit>();
/** The bundle's last activity report as it sent it: what `raw-activity` copies. Held in memory
 *  only, since it carries the claim's secret. */
let bundleActivity:
  | { readonly url: string; readonly init: RequestInit; readonly body: Record<string, unknown> }
  | undefined;

function isObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

/** The JSON `body` holds, or undefined for text that is no JSON. */
function parsed(body: string): unknown {
  try {
    return JSON.parse(body);
  } catch {
    return undefined;
  }
}

/** The answer's JSON `code`, or null for a body that holds none. */
function answerCode(text: string): string | null {
  const body = parsed(text);
  return isObject(body) && typeof body.code === "string" ? body.code : null;
}

/** The path of `url` when it is a request to the daemon URL, else undefined. */
function daemonRoute(url: string): string | undefined {
  let target: URL;
  try {
    target = new URL(url);
  } catch {
    return undefined;
  }
  if (target.origin !== daemonURL.origin) return undefined;
  const { pathname } = target;
  if (daemonBase !== "" && pathname !== daemonBase && !pathname.startsWith(`${daemonBase}/`)) {
    return undefined;
  }
  return pathname;
}

// Installed before either bundle is imported, so the daemon client each builds reaches the daemon
// through it whenever it reads `fetch`.
const hostFetch = globalThis.fetch;
globalThis.fetch = (async (input: Parameters<typeof fetch>[0], init?: RequestInit) => {
  const url = input instanceof Request ? input.url : input.toString();
  const path = daemonRoute(url);
  if (path === undefined) return hostFetch(input, init);
  const own = init !== undefined && ownRequests.has(init);
  if (!own && path === ACTIVITY_ROUTE && init !== undefined && typeof init.body === "string") {
    const body = parsed(init.body);
    if (isObject(body)) bundleActivity = { url, init, body };
  }
  const at = new Date().toISOString();
  const method = init?.method ?? (input instanceof Request ? input.method : "GET");
  const answered = Promise.withResolvers<Answer>();
  const request: DaemonRequest = { route: path, own, answered: answered.promise };
  daemonRequests.push(request);
  const settle = (answer: Answer): void => {
    request.answer = answer;
    appendFileSync(
      requestLog,
      `${JSON.stringify({ at, method, route: path, status: answer.status, code: answer.code })}\n`
    );
    answered.resolve(answer);
  };
  let response: Response;
  try {
    response = await hostFetch(input, init);
  } catch (error) {
    settle({ status: 0, code: TRANSPORT_FAILURE });
    throw error;
  }
  const code = await response
    .clone()
    .text()
    .then(answerCode, () => null);
  settle({ status: response.status, code });
  return response;
}) as typeof fetch;

/** The first request to `path` a bundle sent from index `from` on. */
function bundleRequest(from: number, path: string): DaemonRequest | undefined {
  return daemonRequests.slice(from).find((request) => !request.own && request.route === path);
}

/** Each request the bundles sent from index `from` on, with its route and its answer. */
async function bundleRequestsSince(
  from: number
): Promise<{ readonly route: string; readonly status: number; readonly code: string | null }[]> {
  const made = daemonRequests.slice(from).filter((request) => !request.own);
  const answers = await Promise.all(made.map((request) => request.answered));
  return made.map((request, index) => ({ route: request.route, ...answers[index] }));
}

// --- The children whose work the session reports ------------------------------------------------

/** One child: a real process this host started, which the session runs as an async `bash` job. */
interface Child {
  readonly job: string;
  readonly name: string;
  readonly markerFile: string;
  readonly startTime: number;
  readonly spawned: Subprocess;
  /** Settles once the process has exited and `endTime` is set. */
  readonly ended: Promise<void>;
  endTime?: number;
  exitCode?: number;
}

/** The child's script: its pid, the wait for the flag (a sleep inside the child, so the wait holds
 *  no CPU), then the marker with the time it finished. Each file is written whole, through a
 *  rename, so a reader never sees half of one. */
const CHILD_SCRIPT = [
  "set -eu",
  'printf "%s\\n" "$$" >"$1.tmp" && mv "$1.tmp" "$1"',
  'while [ ! -e "$2" ]; do sleep 0.2; done',
  'date -u +%Y-%m-%dT%H:%M:%S.%NZ >"$3.tmp" && mv "$3.tmp" "$3"',
].join("\n");

const children: Child[] = [];

function startChild(name: string, pidFile: string, flagFile: string, markerFile: string): Child {
  const spawned = Bun.spawn(["bash", "-c", CHILD_SCRIPT, name, pidFile, flagFile, markerFile], {
    stdin: "ignore",
    // The host's stdout carries its answers.
    stdout: "ignore",
    stderr: "inherit",
  });
  const child: Child = {
    job: `bg_${children.length + 1}`,
    name,
    markerFile,
    startTime: Date.now(),
    spawned,
    ended: spawned.exited.then((code) => {
      child.endTime = Date.now();
      child.exitCode = code;
    }),
  };
  children.push(child);
  return child;
}

function asyncJob(child: Child): AsyncJob {
  return {
    id: child.job,
    type: "bash",
    status: child.endTime === undefined ? "running" : child.exitCode === 0 ? "completed" : "failed",
    label: child.name,
    startTime: child.startTime,
    ...(child.endTime === undefined ? {} : { endTime: child.endTime }),
    ownerId: "Main",
  };
}

/** The session's async jobs as Oh My Pi's job manager answers them (`AsyncJobSnapshot`): the
 *  children still running, and the five that ended last, newest first. */
function asyncJobSnapshot(): AsyncJobSnapshot {
  const ended = children
    .filter((child) => child.endTime !== undefined)
    .sort((one, other) => (other.endTime ?? 0) - (one.endTime ?? 0));
  return {
    running: children.filter((child) => child.endTime === undefined).map(asyncJob),
    recent: ended.slice(0, 5).map(asyncJob),
    delivery: { queued: 0, delivering: false, pendingJobIds: [] },
  };
}

const LATE = Symbol("late");

/** `work`, or a rejection naming `what` once `ms` passed without it. */
async function within<T>(ms: number, work: Promise<T>, what: string): Promise<T> {
  const late = Promise.withResolvers<typeof LATE>();
  const timer = setTimeout(() => late.resolve(LATE), ms);
  try {
    const result = await Promise.race([work, late.promise]);
    if (result === LATE) throw new Error(`${what} within ${ms} ms`);
    return result;
  } finally {
    clearTimeout(timer);
  }
}

/** Waits for every child that wrote its marker to exit, so a report the driver asks for after it
 *  read a marker never names that child as running. */
async function settleMarkedChildren(): Promise<void> {
  const marked = children.filter(
    (child) => child.endTime === undefined && existsSync(child.markerFile)
  );
  await within(
    CHILD_EXIT_BOUND_MS,
    Promise.all(marked.map((child) => child.ended)),
    `the children ${marked.map((child) => child.name).join(", ")} wrote their markers and did not exit`
  );
}

// --- The session and the stand-in host ----------------------------------------------------------

/** The session's id and transcript: none until `start`, then H's. */
let sessionID = "";
let sessionFile: string | undefined;
/** The title `pi.setSessionName` last stored. */
let sessionName: string | undefined;

const standIn = createStandInHost();

const sessionManager = {
  getSessionId: () => sessionID,
  getSessionName: () => sessionName,
  getSessionFile: () => sessionFile,
  ensureOnDisk: async (): Promise<void> => undefined,
  getBranch: (): readonly unknown[] => standIn.entries,
  getEntries: (): readonly unknown[] => standIn.entries,
};

/** A timer a bundle armed on its session context: kept, never run on its own. */
interface KeptTimer {
  readonly extension: Extension;
  readonly kind: "interval" | "timeout";
  readonly callback: () => void | Promise<void>;
  readonly delayMs: number;
  /** Whether the bundle's boot `claims/ready` had been answered when it was armed. */
  readonly afterReady: boolean;
}

const timers: KeptTimer[] = [];

/** The session context both bundles are handed: Oh My Pi's handler context, which the stand-in
 *  host's tools take too, with the async-job snapshot this host always answers. */
type HostContext = HostSessionContext &
  StandInSessionContext & { readonly getAsyncJobSnapshot: () => AsyncJobSnapshot };
type Handler = (event: unknown, context: HostContext) => Promise<unknown>;

/** The session context Oh My Pi hands `extension`'s handlers, tools and timers: an RPC host's
 *  main session, idle, with no message queued, whose async jobs are this host's children. */
function sessionContext(extension: Extension): HostContext {
  const keep = (kind: KeptTimer["kind"], callback: KeptTimer["callback"], delayMs: number) => {
    const afterReady = daemonRequests.some(
      (request) => !request.own && request.route === READY_ROUTE && request.answer !== undefined
    );
    timers.push({ extension, kind, callback, delayMs, afterReady });
  };
  return {
    cwd: process.cwd(),
    hasUI: true,
    mode: "rpc",
    agent: { kind: "main" },
    sessionManager,
    isIdle: () => true,
    hasPendingMessages: () => false,
    getAsyncJobSnapshot: asyncJobSnapshot,
    setInterval: (callback, intervalMs) => keep("interval", callback, intervalMs),
    setTimeout: (callback, delayMs) => keep("timeout", callback, delayMs),
    ui: {
      notify: (message, level) => {
        console.error(`${me}: ${extension} notice (${level}): ${message}`);
      },
      setWidget: () => undefined,
      onTerminalInput: () => () => undefined,
      getEditorText: () => "",
    },
  };
}

const contexts: Record<Extension, HostContext> = {
  [ENVOY]: sessionContext(ENVOY),
  [LEGION]: sessionContext(LEGION),
};

/** Every handler the bundles registered, in the order they registered them: pi-envoy's first, as it
 *  loads first. The stand-in host keeps one handler per event, and each bundle registers several
 *  for some events, so this host keeps them all, as Oh My Pi's runner does. */
const handlers: {
  readonly event: string;
  readonly extension: Extension;
  readonly handler: Handler;
}[] = [];
const toolOwners = new Map<string, Extension>();
let activeTools: readonly string[] = [];

/** Runs every handler of `event`, one after another, each awaited and each failure contained and
 *  told on stderr, as Oh My Pi's runner does; answers the failures. */
async function emit(event: string, payload: unknown): Promise<string[]> {
  const failures: string[] = [];
  for (const entry of handlers.filter((candidate) => candidate.event === event)) {
    try {
      await entry.handler(payload, contexts[entry.extension]);
    } catch (error) {
      const failure = `${entry.extension} ${event}: ${error instanceof Error ? error.message : String(error)}`;
      console.error(`${me}: handler failed: ${failure}`);
      failures.push(failure);
    }
  }
  return failures;
}

/** The API `extension` is handed: the stand-in host's, whose branch, tools and messages both
 *  bundles share as one session's, with the members it lacks that the bundles call. */
function hostApi(extension: Extension): PiApi {
  const api = {
    ...standIn.pi,
    on: (event: string, handler: Handler) => {
      handlers.push({ event, extension, handler });
    },
    registerTool: (tool: RegisteredTool) => {
      toolOwners.set(tool.name, extension);
      standIn.pi.registerTool(tool);
    },
    // A host writes each card it is handed and then tells the extensions so (`message_end`),
    // which settles the delivery, as omp-client's host does.
    sendMessage: (message: Parameters<typeof standIn.pi.sendMessage>[0], options: unknown) => {
      standIn.pi.sendMessage(message, options);
      queueMicrotask(() => {
        void emit("message_end", {
          message: { role: "custom", ...message, timestamp: Date.now() },
        });
      });
    },
    getCommands: () => [],
    getActiveTools: () => activeTools,
    setActiveTools: async (tools: string[]): Promise<void> => {
      activeTools = [...tools];
    },
    setSessionName: async (name: string): Promise<void> => {
      sessionName = name;
    },
  };
  // The stand-in host is a subset of the real `PiApi`, as omp-client's cast says too.
  return api as unknown as PiApi;
}

// --- The bundles -------------------------------------------------------------------------------

interface Plugin {
  readonly name: Extension;
  readonly version: string;
  readonly entry: string;
}

/** The unpacked package `name` under `bundles`, and its one extension entry as its packed manifest
 *  names it (`omp.extensions`, which `scripts/pi-plugin-prepack.sh` requires to be the bundle). */
function findPlugin(name: Extension): Plugin {
  const found: Plugin[] = [];
  for (const directory of readdirSync(bundles, { withFileTypes: true })) {
    if (!directory.isDirectory()) continue;
    const dir = join(bundles, directory.name);
    const manifestFile = join(dir, "package.json");
    if (!existsSync(manifestFile)) continue;
    const manifest: unknown = JSON.parse(readFileSync(manifestFile, "utf8"));
    if (!isObject(manifest) || manifest.name !== name) continue;
    const extensions = isObject(manifest.omp) ? manifest.omp.extensions : undefined;
    if (
      !Array.isArray(extensions) ||
      extensions.length !== 1 ||
      typeof extensions[0] !== "string"
    ) {
      refuse(`${manifestFile} names no one extension entry in omp.extensions`);
    }
    found.push({ name, version: String(manifest.version), entry: join(dir, extensions[0]) });
  }
  if (found.length !== 1) {
    refuse(`${bundles} holds ${found.length} unpacked packages named ${name}, not one`);
  }
  return found[0];
}

const plugins = [findPlugin(ENVOY), findPlugin(LEGION)];
for (const plugin of plugins) {
  // The entry is the one the packed manifest names, which only this run knows.
  const loaded: unknown = await import(plugin.entry);
  const factory = isObject(loaded) ? loaded.default : undefined;
  if (typeof factory !== "function") refuse(`${plugin.entry} exports no extension factory`);
  await factory(hostApi(plugin.name));
  console.error(`${me}: loaded ${plugin.name} ${plugin.version} from ${plugin.entry}`);
}

// --- The driver's steps ------------------------------------------------------------------------

interface Command {
  readonly id?: string;
  readonly op?: string;
  readonly name?: string;
  readonly pidFile?: string;
  readonly flagFile?: string;
  readonly markerFile?: string;
  readonly variant?: string;
  readonly args?: Record<string, unknown>;
}

const startedAt = performance.now();
let started = false;

function field(command: Command, key: "name" | "pidFile" | "flagFile" | "markerFile"): string {
  const value = command[key];
  if (typeof value !== "string" || value === "") {
    throw new Error(`${command.op} requires ${key}`);
  }
  return value;
}

/** pi-legion's report interval: the first one it arms at 5 s once its boot `claims/ready`
 *  answered. A bundle that predates `CAPABILITY_TICK_MS`
 *  (`packages/pi-legion/src/capability-schedule.ts`) arms that interval alone, and ticks its
 *  capability schedule on it; a later bundle, when its claim has a capability, arms the capability
 *  schedule's own 5 s interval right after it, at the same session_start
 *  (`packages/pi-legion/extensions/legion.ts`). A pass that is not the report interval sends no
 *  `claims/activity`, so `report` answers it as not sent. The stall sweep runs at 5 s too, armed
 *  before the claim boots. */
function activityPass(): () => void | Promise<void> {
  const passes = timers.filter(
    (timer) =>
      timer.extension === LEGION &&
      timer.kind === "interval" &&
      timer.delayMs === SESSION_ACTIVITY_PERIOD_MS &&
      timer.afterReady
  );
  const [pass] = passes;
  if (pass === undefined || passes.length > 2) {
    throw new Error(
      `${LEGION} armed ${passes.length} intervals of ${SESSION_ACTIVITY_PERIOD_MS} ms after its claim's ready, not one or two`
    );
  }
  return pass.callback;
}

/** `report`, the bundle's last activity report, with the one change `variant` names; its `at` is
 *  read afresh, so only that change can make the daemon refuse it. */
function craftedActivity(
  report: Record<string, unknown>,
  variant: string | undefined
): Record<string, unknown> {
  const body = structuredClone(report);
  const activity = body.activity;
  if (!isObject(activity)) throw new Error("the bundle's activity report holds no activity");
  activity.at = new Date().toISOString();
  switch (variant) {
    case "wrong-secret": {
      const secret = String(body.secret);
      const size = Math.max(secret.length, 32);
      let other = secret;
      while (other === secret) other = randomBytes(size).toString("hex").slice(0, size);
      body.secret = other;
      return body;
    }
    case "other-session": {
      let other = String(body.sessionId);
      while (other === body.sessionId) other = randomUUID();
      body.sessionId = other;
      return body;
    }
    case "malformed":
      activity.at = "not-a-time";
      return body;
    default:
      throw new Error(`unknown raw-activity variant ${variant}`);
  }
}

async function run(command: Command): Promise<Record<string, unknown>> {
  switch (command.op) {
    case "start": {
      if (started) throw new Error("the session has started already");
      started = true;
      sessionID = recordedSession;
      sessionFile = recordedSessionFile;
      // Oh My Pi lists each session it runs in its agent roster before `session_start`, which the
      // bundles' subagent check reads.
      testAgentRoster().push({
        id: "Main",
        kind: "main",
        session: { sessionManager },
        sessionFile: recordedSessionFile,
      });
      const from = daemonRequests.length;
      const failures = await emit("session_start", {});
      const register = bundleRequest(from, REGISTER_ROUTE);
      const ready = bundleRequest(from, READY_ROUTE);
      return {
        register: register === undefined ? NOT_SENT : await register.answered,
        ready: ready === undefined ? NOT_SENT : await ready.answered,
        ...(failures.length > 0 ? { failures } : {}),
      };
    }
    case "child": {
      const child = startChild(
        field(command, "name"),
        field(command, "pidFile"),
        field(command, "flagFile"),
        field(command, "markerFile")
      );
      return { pid: child.spawned.pid, job: child.job };
    }
    case "report": {
      await settleMarkedChildren();
      const pass = activityPass();
      const from = daemonRequests.length;
      void pass();
      // The pass sends its request inside the call, or within the promises it starts there.
      let sent = bundleRequest(from, ACTIVITY_ROUTE);
      if (sent === undefined) {
        const turn = Promise.withResolvers<void>();
        setImmediate(turn.resolve);
        await turn.promise;
        sent = bundleRequest(from, ACTIVITY_ROUTE);
      }
      return { ...(sent === undefined ? NOT_SENT : await sent.answered) };
    }
    case "raw-activity": {
      const copied = bundleActivity;
      if (copied === undefined) {
        throw new Error("the bundle has sent no activity report yet, so there is none to copy");
      }
      const init: RequestInit = {
        method: "POST",
        headers: copied.init.headers,
        body: JSON.stringify(craftedActivity(copied.body, command.variant)),
      };
      ownRequests.add(init);
      const from = daemonRequests.length;
      await globalThis
        .fetch(copied.url, init)
        .then((response) => response.arrayBuffer())
        .catch(() => undefined);
      const request = daemonRequests[from];
      if (request === undefined) throw new Error("the crafted report reached no daemon route");
      return { ...(await request.answered) };
    }
    case "tool": {
      const tool = standIn.tools.find((candidate) => candidate.name === command.name);
      const owner = command.name === undefined ? undefined : toolOwners.get(command.name);
      if (tool === undefined || owner === undefined) {
        throw new Error(`no tool named ${command.name}`);
      }
      const from = daemonRequests.length;
      const result = await tool.execute(
        me,
        command.args ?? {},
        undefined,
        undefined,
        contexts[owner]
      );
      const requests = await bundleRequestsSince(from);
      const last = requests.at(-1);
      return {
        isError: result.isError === true,
        text: result.content.map((part) => part.text).join("\n"),
        route: last?.route ?? null,
        status: last?.status ?? NOT_SENT.status,
        code: last === undefined ? NOT_SENT.code : last.code,
        requests,
      };
    }
    case "turn": {
      await settleMarkedChildren();
      // The run's one reply, which stopped of its own accord, as the turn's events carry it.
      const reply = {
        role: "assistant",
        content: [{ type: "text", text: "This turn is done." }],
        stopReason: "stop",
        provider: me,
        model: me,
        timestamp: Date.now(),
      };
      const events: readonly (readonly [string, unknown])[] = [
        ["before_agent_start", { prompt: "" }],
        ["agent_start", {}],
        ["turn_start", {}],
        ["before_provider_request", {}],
        ["assistant_message", { message: reply }],
        ["message_start", { message: reply }],
        ["message_end", { message: reply }],
        ["turn_end", { message: reply, toolResults: [] }],
        [
          "session_stop",
          {
            last_assistant_message: reply,
            stop_hook_active: false,
            signal: new AbortController().signal,
          },
        ],
        ["agent_end", { messages: [reply] }],
      ];
      const from = daemonRequests.length;
      const failures: string[] = [];
      for (const [event, payload] of events) failures.push(...(await emit(event, payload)));
      const report = bundleRequest(from, ACTIVITY_ROUTE);
      return {
        ...(report === undefined ? NOT_SENT : await report.answered),
        requests: await bundleRequestsSince(from),
        ...(failures.length > 0 ? { failures } : {}),
      };
    }
    case "alive":
      return { alive: true, uptimeMs: Math.round(performance.now() - startedAt) };
    default:
      throw new Error(`unknown op ${command.op}`);
  }
}

function answer(line: Record<string, unknown>): void {
  process.stdout.write(`${JSON.stringify(line)}\n`);
}

answer({ ready: true, pid: process.pid, plugins });
for await (const line of console) {
  const text = line.trim();
  if (text === "") continue;
  const command = parsed(text);
  if (!isObject(command)) {
    answer({ id: "", ok: false, error: `not a JSON command: ${text}` });
    continue;
  }
  const id = typeof command.id === "string" ? command.id : "";
  try {
    answer({ id, ok: true, ...(await run(command as Command)) });
  } catch (error) {
    answer({ id, ok: false, error: error instanceof Error ? error.message : String(error) });
  }
}
await Promise.race([emit("session_shutdown", {}), Bun.sleep(SHUTDOWN_BOUND_MS)]);
process.exit(0);
