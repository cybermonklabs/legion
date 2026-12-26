import { createHash, randomBytes, randomUUID } from "node:crypto";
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

const SESSION_ACTIVITY_PERIOD_MS = 5_000;
const CHILD_EXIT_BOUND_MS = 10_000;
const SHUTDOWN_BOUND_MS = 10_000;

const ENVOY = "@sjawhar/pi-envoy";
const LEGION = "@sjawhar/pi-legion";
type Extension = typeof ENVOY | typeof LEGION;

interface Answer {
  readonly status: number;
  readonly code: string | null;
  readonly error?: string | null;
  readonly prerequisiteInjection?: {
    readonly originalStatus: number;
    readonly originalCode: string | null;
    readonly originalError: string | null;
    readonly body: { readonly owes: false; readonly work: "" };
  };
}

const NOT_SENT: Answer = { status: 0, code: "not-sent" };
const TRANSPORT_FAILURE = "transport-failure";

interface DaemonRequest {
  readonly route: string;
  readonly own: boolean;
  answer?: Answer;
  readonly answered: Promise<Answer>;
}

const daemonBase = daemonURL.pathname.replace(/\/+$/, "");
const route = (path: string): string => `${daemonBase}${path}`;
const REGISTER_ROUTE = route("/legion/v1/claims/register");
const READY_ROUTE = route("/legion/v1/claims/ready");
const ACTIVITY_ROUTE = route("/legion/v1/claims/activity");
const TASK_ROUTE = route("/legion/v1/claims/task");
const READY_REPLAY = "ready";
const ACTIVITY_REPLAY = "activity";

interface NormalReader {
  register(input: Record<string, unknown>): Promise<Record<string, unknown>>;
  ready(input: Record<string, unknown>): Promise<void>;
  activity(input: Record<string, unknown>): Promise<void>;
  task(input: Record<string, unknown>): Promise<unknown>;
}

interface NormalReaderModule {
  readonly LegionDaemonApiError: new (...args: never[]) => Error;
  createLegionDaemonClient(
    base: string,
    options: { pluginContract: number; fetch: typeof fetch }
  ): NormalReader;
}

interface ReaderOutcome {
  readonly completed: boolean;
  readonly accepted: boolean;
  readonly name?: string;
  readonly status?: number;
  readonly code?: string;
  readonly apiError?: boolean;
  readonly refusalShape?: boolean;
  readonly detail?: string;
  readonly provenance?: string;
  readonly route?: string;
  readonly responseBytes?: number;
  readonly responseHeaders?: Record<string, string>;
  readonly responseSHA256?: string;
  readonly pluginContract?: number;
}

interface CapturedCall {
  readonly url: string;
  readonly init: RequestInit;
  readonly input: Record<string, unknown>;
  readonly status: number;
  readonly body: string;
  readonly headers: Headers;
}

const capturedCalls = new Map<string, CapturedCall>();
let oldReader: NormalReaderModule | undefined;

async function normalReader(fetcher: typeof fetch): Promise<NormalReader> {
  oldReader ??= (await import(required("STALE_PLUGIN_OLD_READER"))) as NormalReaderModule;
  const contract = Number(required("STALE_PLUGIN_OLD_CONTRACT"));
  if (!Number.isSafeInteger(contract) || contract <= 0)
    throw new Error("old reader has no contract");
  return oldReader.createLegionDaemonClient(daemonURL.toString(), {
    pluginContract: contract,
    fetch: fetcher,
  });
}

async function readerOutcome(work: () => Promise<unknown>): Promise<ReaderOutcome> {
  try {
    await work();
    return { completed: true, accepted: true };
  } catch (error) {
    const apiError = oldReader !== undefined && error instanceof oldReader.LegionDaemonApiError;
    const fields = error as {
      status?: number;
      code?: string;
      refusalShape?: boolean;
      detail?: string;
    };
    return {
      completed: true,
      accepted: false,
      name: error instanceof Error ? error.name : "unknown",
      apiError,
      ...(typeof fields.status === "number" ? { status: fields.status } : {}),
      ...(typeof fields.code === "string" ? { code: fields.code } : {}),
      ...(typeof fields.refusalShape === "boolean" ? { refusalShape: fields.refusalShape } : {}),
      ...(typeof fields.detail === "string" ? { detail: fields.detail } : {}),
    };
  }
}

async function decodeCaptured(
  path: string,
  method: "register" | "ready" | "activity",
  malformed = false
): Promise<ReaderOutcome> {
  const captured = capturedCalls.get(path);
  if (captured === undefined) throw new Error(`the old bundle made no ${path} request`);
  const headers = new Headers(captured.headers);
  headers.delete("content-length");
  headers.delete("content-encoding");
  headers.delete("transfer-encoding");
  const status = malformed ? 200 : captured.status;
  const body = malformed ? "{}" : captured.body;
  if (status === 204 && body !== "")
    throw new Error(`captured ${path} 204 has ${body.length} bytes`);
  const replay = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: () => new Response(status === 204 ? null : body, { status, headers }),
  });
  try {
    let consumedHeaders: Record<string, string> = {};
    const reader = await normalReader((async (_input, init) => {
      const response = await hostFetch(new URL(path, replay.url), init);
      consumedHeaders = Object.fromEntries(response.headers);
      return response;
    }) as typeof fetch);
    return {
      ...(await readerOutcome(() => reader[method](captured.input))),
      provenance: malformed
        ? "protocol-valid malformed loopback replay"
        : "captured actual old-bundle exchange loopback replay",
      route: path,
      status,
      responseBytes: Buffer.byteLength(body),
      responseHeaders: consumedHeaders,
      responseSHA256: createHash("sha256").update(body).digest("hex"),
      pluginContract: Number(required("STALE_PLUGIN_OLD_CONTRACT")),
    };
  } finally {
    await replay.stop(true);
  }
}

async function exchangeFreshActivity(): Promise<ReaderOutcome> {
  const captured = capturedCalls.get(ACTIVITY_ROUTE);
  if (captured === undefined) throw new Error(`the old bundle made no ${ACTIVITY_ROUTE} request`);
  const payload = structuredClone(captured.input);
  if (isObject(payload.activity)) payload.activity.at = new Date().toISOString();
  let status = 0;
  let responseBody = "";
  const reader = await normalReader((async (input, init) => {
    const marked: RequestInit = { ...init };
    ownRequests.add(marked);
    const response = await globalThis.fetch(input, marked);
    status = response.status;
    responseBody = await response.clone().text();
    return response;
  }) as typeof fetch);
  const outcome = await readerOutcome(() => reader.activity(payload));
  return {
    ...outcome,
    provenance: "fresh authenticated daemon exchange",
    route: ACTIVITY_ROUTE,
    status,
    responseBytes: Buffer.byteLength(responseBody),
    responseSHA256: createHash("sha256").update(responseBody).digest("hex"),
    pluginContract: Number(required("STALE_PLUGIN_OLD_CONTRACT")),
  };
}

const daemonRequests: DaemonRequest[] = [];
let qualifyNextOwed = false;
const ownRequests = new WeakSet<RequestInit>();
let bundleActivity:
  | { readonly url: string; readonly init: RequestInit; readonly body: Record<string, unknown> }
  | undefined;

function isObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function parsed(body: string): unknown {
  try {
    return JSON.parse(body);
  } catch {
    return undefined;
  }
}

function responseAnswer(status: number, text: string): Answer {
  const body = parsed(text);
  return {
    status,
    code: isObject(body) && typeof body.code === "string" ? body.code : null,
    error: isObject(body) && typeof body.error === "string" ? body.error : null,
  };
}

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
      `${JSON.stringify({
        at,
        method,
        route: path,
        ...answer,
        source: own ? "harness-normal-reader-or-crafted-input" : "running-old-bundle",
        pluginContract: new Headers(init?.headers).get("Legion-Plugin-Contract"),
      })}\n`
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
  const responseBody = await response.clone().text();
  const answer = responseAnswer(response.status, responseBody);
  if (qualifyNextOwed && path === route("/legion/v1/claims/owed")) {
    qualifyNextOwed = false;
    const injected = { owes: false, work: "" } as const;
    appendFileSync(
      requestLog,
      `${JSON.stringify({
        at,
        method,
        route: path,
        prerequisiteInjection: "owed-response-only",
        originalStatus: response.status,
        originalBody: responseBody,
        injectedStatus: 200,
        injectedBody: injected,
      })}\n`
    );
    settle({
      status: 200,
      code: null,
      error: null,
      prerequisiteInjection: {
        originalStatus: response.status,
        originalCode: answer.code,
        originalError: answer.error ?? null,
        body: injected,
      },
    });
    return Response.json(injected, { status: 200 });
  }
  if (!own && init !== undefined && typeof init.body === "string") {
    const value = parsed(init.body);
    if (isObject(value)) {
      capturedCalls.set(path, {
        url,
        init,
        input: value,
        status: response.status,
        body: responseBody,
        headers: new Headers(response.headers),
      });
    }
  }
  settle(answer);
  return response;
}) as typeof fetch;

function bundleRequest(from: number, path: string): DaemonRequest | undefined {
  return daemonRequests.slice(from).find((request) => !request.own && request.route === path);
}

async function bundleRequestsSince(from: number): Promise<(Answer & { readonly route: string })[]> {
  const made = daemonRequests.slice(from).filter((request) => !request.own);
  const answers = await Promise.all(made.map((request) => request.answered));
  return made.map((request, index) => ({ route: request.route, ...answers[index] }));
}

interface Child {
  readonly job: string;
  readonly name: string;
  readonly markerFile: string;
  readonly startTime: number;
  readonly spawned: Subprocess;
  readonly ended: Promise<void>;
  endTime?: number;
  exitCode?: number;
}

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

let sessionID = "";
let sessionFile: string | undefined;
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

interface KeptTimer {
  readonly extension: Extension;
  readonly kind: "interval" | "timeout";
  readonly callback: () => void | Promise<void>;
  readonly delayMs: number;
  readonly afterReady: boolean;
}

const timers: KeptTimer[] = [];

type HostContext = HostSessionContext &
  StandInSessionContext & { readonly getAsyncJobSnapshot: () => AsyncJobSnapshot };
type Handler = (event: unknown, context: HostContext) => Promise<unknown>;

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

const handlers: {
  readonly event: string;
  readonly extension: Extension;
  readonly handler: Handler;
}[] = [];
const toolOwners = new Map<string, Extension>();
let activeTools: readonly string[] = [];
const sentMessages: string[] = [];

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
    sendMessage: (message: Parameters<typeof standIn.pi.sendMessage>[0], options: unknown) => {
      sentMessages.push(JSON.stringify(message));
      standIn.pi.sendMessage(message, options);
      queueMicrotask(() => {
        void emit("message_end", {
          message: { role: "custom", ...message, timestamp: Date.now() },
        });
      });
    },
    sendUserMessage: (content: string, options?: unknown) => {
      sentMessages.push(JSON.stringify({ boundary: "sendUserMessage", content }));
      standIn.pi.sendUserMessage(content, options);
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
  return api as unknown as PiApi;
}

interface Plugin {
  readonly name: Extension;
  readonly version: string;
  readonly entry: string;
}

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
  const loaded: unknown = await import(plugin.entry);
  const factory = isObject(loaded) ? loaded.default : undefined;
  if (typeof factory !== "function") refuse(`${plugin.entry} exports no extension factory`);
  await factory(hostApi(plugin.name));
  console.error(`${me}: loaded ${plugin.name} ${plugin.version} from ${plugin.entry}`);
}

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
        normalReader: {
          register:
            register === undefined
              ? { completed: false }
              : await decodeCaptured(REGISTER_ROUTE, "register"),
          ready:
            ready === undefined
              ? { completed: false }
              : await decodeCaptured(READY_ROUTE, READY_REPLAY),
        },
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
      let sent = bundleRequest(from, ACTIVITY_ROUTE);
      if (sent === undefined) {
        const turn = Promise.withResolvers<void>();
        setImmediate(turn.resolve);
        await turn.promise;
        sent = bundleRequest(from, ACTIVITY_ROUTE);
      }
      const answer = sent === undefined ? NOT_SENT : await sent.answered;
      const replay =
        sent === undefined
          ? { completed: false }
          : await decodeCaptured(ACTIVITY_ROUTE, ACTIVITY_REPLAY);
      const captured = capturedCalls.get(ACTIVITY_ROUTE);
      const activity = captured?.input.activity;
      const background = isObject(activity) ? activity.backgroundWork : undefined;
      const fresh =
        sent !== undefined && isObject(background) && background.running === true
          ? await exchangeFreshActivity()
          : undefined;
      return {
        ...answer,
        normalReader: replay,
        ...(fresh === undefined ? {} : { normalReaderFresh: fresh }),
      };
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
    case "reader-controls":
      return {
        activity: await decodeCaptured(ACTIVITY_ROUTE, ACTIVITY_REPLAY, true),
        ready: await decodeCaptured(READY_ROUTE, READY_REPLAY, true),
        register: await decodeCaptured(REGISTER_ROUTE, "register", true),
        mutation: { status: 200, body: "{}" },
      };
    case "task-read": {
      const captured = capturedCalls.get(ACTIVITY_ROUTE);
      if (captured === undefined)
        throw new Error("no authenticated old activity request to bind task read");
      const { claimToken, sessionId, secret } = captured.input;
      const reader = await normalReader((async (input, init) => {
        const marked: RequestInit = { ...init };
        ownRequests.add(marked);
        return globalThis.fetch(input, marked);
      }) as typeof fetch);
      const from = daemonRequests.length;
      const outcome = await readerOutcome(() => reader.task({ claimToken, sessionId, secret }));
      return {
        normalReader: outcome,
        requests: await Promise.all(
          daemonRequests.slice(from).map(async (request) => ({
            route: request.route,
            ...(await request.answered),
          }))
        ),
        sentMessages: sentMessages.length,
      };
    }
    case "reminder-task": {
      const timer = timers.findLast(
        (timer) =>
          timer.extension === LEGION &&
          timer.kind === "timeout" &&
          (timer.delayMs === 120_000 || timer.delayMs === 300_000)
      );
      if (timer === undefined) throw new Error("old bundle armed no reminder timer");
      const uninjectedFrom = daemonRequests.length;
      const uninjectedSentFrom = sentMessages.length;
      await timer.callback();
      const uninjectedRequests = await bundleRequestsSince(uninjectedFrom);
      const uninjectedMessages = sentMessages.slice(uninjectedSentFrom);
      const rearmed = timers.findLast(
        (timer) =>
          timer.extension === LEGION &&
          timer.kind === "timeout" &&
          (timer.delayMs === 120_000 || timer.delayMs === 300_000)
      );
      if (rearmed === undefined) throw new Error("old bundle did not re-arm its reminder timer");
      const from = daemonRequests.length;
      const sentBefore = sentMessages.length;
      qualifyNextOwed = true;
      await rearmed.callback();
      qualifyNextOwed = false;
      const requests = await bundleRequestsSince(from);
      return {
        uninjectedOwed: { requests: uninjectedRequests, sentMessages: uninjectedMessages },
        requests,
        taskRead: requests.some((request) => request.route === TASK_ROUTE),
        sentMessages: sentMessages.slice(sentBefore),
        alive: true,
        completed: true,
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
