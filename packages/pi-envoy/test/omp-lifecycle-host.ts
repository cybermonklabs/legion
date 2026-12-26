import { setSystemTime } from "bun:test";
import path from "node:path";
import {
  AGENT_STREAM_PROTOCOL,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  agentStreamControlSubject,
  agentStreamFramesSubject,
} from "@legion/contracts";
import type {
  AsyncJob,
  AsyncJobSnapshot,
  HostSessionStorage,
  PiApi,
} from "@legion/pi-shared/pi-types";
import { testAgentRoster } from "@legion/pi-shared/test/host-registry";
import { until } from "@legion/test-fixtures/wait";
import type { OmpLiveSource } from "../src/omp-live-source";
import type { EnvoyModule } from "./envoy-module";
import {
  createPi,
  type PiFixture,
  sessionContext,
  settle,
  topLevelSession,
} from "./extension-harness";
import { advanceRowGeneration, natsState, responseWithRegistration } from "./listener-stand-in";
import { keysIn, type RowSessionStorage } from "./session-storage";
import type { SessionContext } from "./stand-in-host";

const LIFECYCLE = "task:subagent:lifecycle";

type Fields = Record<string, unknown>;
type Entry = { readonly id: string; readonly [field: string]: unknown };

const decoder = new TextDecoder();

export function clockAt(at: number): void {
  setSystemTime(new Date(at));
}

export class Journal {
  readonly entries: Entry[] = [];
  readonly all: Entry[] = [];
  readonly lines: string[] = [];
  #madeAt: number | undefined;

  constructor(
    readonly file: string,
    readonly session: string,
    readonly write: (key: string, text: string) => void
  ) {}

  made(at: number): void {
    this.#madeAt ??= at;
  }

  header(): Fields | undefined {
    if (this.#madeAt === undefined) return undefined;
    return { id: this.session, timestamp: new Date(this.#madeAt).toISOString(), type: "session" };
  }

  entry(id: string): Entry | undefined {
    return this.all.find((each) => each.id === id);
  }

  add(fields: Fields, at: number): Entry {
    const entry = this.#written(fields, at, this.entries.at(-1)?.id ?? null);
    this.entries.push(entry);
    return entry;
  }

  aside(fields: Fields, at: number, parentId: string | null): Entry {
    return this.#written(fields, at, parentId);
  }

  discardNewest(at: number): void {
    const dropped = this.entries.pop();
    if (dropped === undefined) return;
    const fromId = this.entries.at(-1)?.id ?? null;
    const details = { discardedEntryId: dropped.id, kind: "discarded-entry-branch" };
    this.add({ details, fromId, summary: "", type: "branch_summary" }, at);
  }

  copied(from: Journal, at: number): void {
    this.made(at);
    const made = new Date(at).toISOString();
    this.#line(JSON.stringify({ id: this.session, timestamp: made, type: "session" }));
    this.#take(from);
  }

  mirrored(from: Journal): void {
    const [header] = from.lines;
    if (header !== undefined) this.#line(header);
    this.#take(from);
  }

  #take(from: Journal): void {
    for (const entry of from.all) {
      this.#line(JSON.stringify(entry));
      this.all.push(entry);
    }
    this.entries.push(...from.entries);
  }

  #written(fields: Fields, at: number, parentId: string | null): Entry {
    if (this.lines.length === 0) {
      const made = new Date(this.#madeAt ?? at).toISOString();
      this.#line(JSON.stringify({ id: this.session, timestamp: made, type: "session" }));
    }
    const entry: Entry = {
      ...fields,
      id: `${path.basename(this.file, ".jsonl")}-${this.all.length + 1}`,
      parentId,
      timestamp: new Date(at).toISOString(),
    };
    this.#line(JSON.stringify(entry));
    this.all.push(entry);
    return entry;
  }

  #line(line: string): void {
    this.lines.push(line);
    this.write(this.file, `${line}\n`);
  }
}

export class Disk {
  readonly #journals = new Map<string, Journal>();

  constructor(
    readonly root: string,
    readonly rows?: RowSessionStorage
  ) {}

  sessionFile(session: string): string {
    return path.join(this.root, `${session}.jsonl`);
  }

  childFile(parentFile: string, id: string): string {
    return path.join(parentFile.slice(0, -".jsonl".length), `${id}.jsonl`);
  }

  journal(file: string, session: string): Journal {
    let journal = this.#journals.get(file);
    if (journal === undefined) {
      journal = new Journal(file, session, (key, text) => this.rows?.append(key, text));
      this.#journals.set(file, journal);
    }
    return journal;
  }

  copyBeside(from: string, to: string): void {
    const fromDir = from.slice(0, -".jsonl".length);
    const toDir = to.slice(0, -".jsonl".length);
    for (const [file, journal] of [...this.#journals]) {
      if (!file.startsWith(`${fromDir}/`) || journal.lines.length === 0) continue;
      const copy = `${toDir}${file.slice(fromDir.length)}`;
      this.journal(copy, journal.session).mirrored(journal);
    }
  }

  readonly #files: HostSessionStorage = {
    listFilesSync: (dir, pattern) =>
      keysIn(
        [...this.#journals].flatMap(([key, journal]) => (journal.lines.length > 0 ? [key] : [])),
        dir,
        pattern
      ),
    readText: async (key) => this.#text(key),
    readTextFrom: async (key, offset) => {
      const bytes = Buffer.from(this.#text(key));
      return { size: bytes.length, text: bytes.subarray(offset).toString("utf8") };
    },
  };

  get storage(): HostSessionStorage {
    return this.rows ?? this.#files;
  }

  readonly stored = { getStorage: () => this.storage };

  #text(key: string): string {
    const lines = this.#journals.get(key)?.lines ?? [];
    if (lines.length === 0) throw new Error(`ENOENT: no session file at ${key}`);
    return `${lines.join("\n")}\n`;
  }
}

export function listedJob(
  id: string,
  type: "bash" | "task",
  owner: string,
  startTime: number
): AsyncJob {
  return {
    ...(type === "task" && { agentId: id }),
    id,
    label: type === "task" ? id : "sleep 900",
    ownerId: owner,
    startTime,
    status: "running",
    type,
  };
}

const RETENTION_MS = 5 * 60 * 1000;

export class JobList {
  running: AsyncJob[] = [];
  settled: AsyncJob[] = [];

  snapshot(): AsyncJobSnapshot {
    const now = Date.now();
    this.settled = this.settled.filter(
      (job) => job.endTime === undefined || now - job.endTime < RETENTION_MS
    );
    return {
      delivery: { delivering: false, pendingJobIds: [], queued: 0 },
      recent: this.settled.toSorted((one, other) => other.startTime - one.startTime).slice(0, 5),
      running: this.running,
    };
  }

  add(job: AsyncJob): void {
    this.running = [...this.running.filter((each) => each.id !== job.id), job];
  }

  cancel(id: string, startTime?: number): void {
    const job = this.running.find(
      (each) => each.id === id && (startTime === undefined || each.startTime === startTime)
    );
    if (job === undefined) return;
    this.running = this.running.filter((each) => each !== job);
    this.settled = [...this.settled, { ...job, status: "cancelled" as const }];
  }

  settle(id: string, status: AsyncJob["status"], at: number): void {
    const cancelled = this.settled.find((each) => each.id === id && each.endTime === undefined);
    if (cancelled !== undefined) {
      this.settled = this.settled.map((each) =>
        each === cancelled ? { ...each, endTime: at } : each
      );
      return;
    }
    const job = this.running.find((each) => each.id === id);
    if (job === undefined) return;
    this.running = this.running.filter((each) => each !== job);
    this.settled = [...this.settled, { ...job, endTime: at, status }];
  }
}

export class Binding {
  readonly jobs = new JobList();
  disposed = false;

  constructor(
    readonly fixture: PiFixture,
    readonly context: () => SessionContext,
    readonly journal: () => Journal
  ) {}

  hook(name: string, event: unknown = {}): Promise<unknown> {
    return Promise.resolve(this.fixture.handlers.get(name)?.(event, this.context()));
  }

  async message(message: Fields, at: number): Promise<void> {
    const stamped = {
      ...message,
      ...(message.role === "assistant" && { completedAt: at }),
      timestamp: at,
    };
    await this.hook("message_start", { message: stamped });
    this.journal().add({ message: stamped, type: "message" }, at);
    await this.hook("message_end", { message: stamped });
  }

  async call(toolCallId: string, toolName: string, args: Fields, at: number): Promise<void> {
    const intent = `Running ${toolName}`;
    await this.message(
      {
        content: [{ arguments: args, id: toolCallId, intent, name: toolName, type: "toolCall" }],
        role: "assistant",
        stopReason: "toolUse",
      },
      at
    );
    this.journal().add(
      {
        customType: "tool_execution_start",
        data: { intent, startedAt: new Date(at).toISOString(), toolCallId, toolName },
        type: "custom",
      },
      at
    );
    await this.hook("tool_execution_start", { args, intent, toolCallId, toolName });
  }

  async result(toolCallId: string, toolName: string, details: Fields, at: number): Promise<void> {
    const content = [{ text: "", type: "text" }];
    await this.hook("tool_execution_end", {
      isError: false,
      result: { content, details },
      toolCallId,
      toolName,
    });
    const message = {
      content,
      details,
      isError: false,
      role: "toolResult",
      timestamp: at,
      toolCallId,
      toolName,
    };
    await this.hook("message_start", { message });
    await this.hook("message_end", { message });
    this.journal().add({ message, type: "message" }, at);
  }

  progress(toolCallId: string, ids: readonly string[]): Promise<unknown> {
    const progress = ids.map((id, index) => ({
      assignment: `Task ${id}`,
      id,
      index,
      status: "pending",
    }));
    return this.hook("tool_execution_update", {
      args: {},
      partialResult: { content: [], details: { progress } },
      toolCallId,
      toolName: "task",
    });
  }

  async jobsEnded(jobs: readonly Fields[], at: number): Promise<void> {
    const details = {
      jobs,
      meta: { source: { type: "report", value: "background job delivery" } },
    };
    const content = "Background jobs ended.";
    const message = {
      content,
      customType: "async-result",
      details,
      display: true,
      role: "custom",
      startedTurn: true,
    };
    await this.hook("message_start", { message: { ...message, timestamp: at } });
    this.journal().add(
      {
        content,
        customType: "async-result",
        details,
        display: true,
        startedTurn: true,
        type: "custom_message",
      },
      at
    );
    await this.hook("message_end", { message: { ...message, timestamp: at } });
  }

  frame(id: string, status: string, parentToolCallId: string, sessionFile: string): void {
    this.fixture.pi.events.emit(LIFECYCLE, {
      agent: "task",
      agentSource: "bundled",
      description: `Task ${id}`,
      detached: true,
      id,
      index: 0,
      parentToolCallId,
      sessionFile,
      status,
    });
  }
}

export class OmpProcess {
  readonly subs: Binding[] = [];
  current: string;
  ended = false;

  private constructor(
    readonly module: PooledModule,
    readonly disk: Disk,
    readonly main: Binding,
    first: string,
    readonly intervals: readonly (() => void)[]
  ) {
    this.current = first;
  }

  heartbeat(): void {
    this.intervals[0]?.();
  }

  static async start(slot: number, disk: Disk, first: string): Promise<OmpProcess> {
    globalThis.fetch = (async (input, init) =>
      responseWithRegistration(input, init, [])) as typeof fetch;
    const module = await pooledModule(slot);
    const fixture = createPi();
    let process: OmpProcess | undefined;
    const current = () => process?.current ?? first;
    const journal = () => disk.journal(disk.sessionFile(current()), current());
    const read = () => journal().entries;
    const main: Binding = new Binding(
      fixture,
      () => context,
      () => journal()
    );
    const leaf = {
      getEntry: (id: string) => journal().entry(id),
      getLeafId: () => read().at(-1)?.id ?? null,
    };
    const intervals: (() => void)[] = [];
    const context: SessionContext = {
      ...sessionContext(first),
      setInterval: (callback) => {
        intervals.push(callback);
      },
      agent: { id: "Main", kind: "main" },
      getAsyncJobSnapshot: () => main.jobs.snapshot(),
      sessionManager: {
        ...topLevelSession,
        ...disk.stored,
        ...leaf,
        getBranch: read,
        getEntries: () => journal().all,
        getSessionFile: () => disk.sessionFile(current()),
        getSessionId: () => current(),
      },
    };
    testAgentRoster().push({ id: "Main", kind: "main", session: context, sessionFile: null });
    await module.default(fixture.pi as unknown as PiApi);
    process = new OmpProcess(module, disk, main, first, intervals);
    return process;
  }

  async bind(id: string, file: string, parent?: string): Promise<Binding> {
    const fixture = createPi();
    await this.module.default(fixture.pi as unknown as PiApi);
    const session = `${path.basename(path.dirname(file))}.${id}`;
    let own = file;
    const journal = () => this.disk.journal(own, session);
    const read = () => (binding.disposed ? [] : journal().entries);
    const binding: Binding = new Binding(
      fixture,
      () => context,
      () => journal()
    );
    this.#follows.push((from, to) => {
      if (own.startsWith(`${from}/`)) own = `${to}${own.slice(from.length)}`;
    });
    const context: SessionContext = {
      ...sessionContext(session),
      agent: { id, kind: "sub", parentId: parent ?? "Main" },
      getAsyncJobSnapshot: () => binding.jobs.snapshot(),
      sessionManager: {
        ...topLevelSession,
        ...this.disk.stored,
        getBranch: read,
        getEntries: read,
        getHeader: () => journal().header(),
        getSessionFile: () => own,
        getSessionId: () => session,
      },
    };
    testAgentRoster().push({ id, kind: "sub", session: context, sessionFile: file });
    this.subs.push(binding);
    await binding.hook("session_start");
    return binding;
  }

  follow(from: string, to: string): void {
    const dirs = [from, to].map((each) => each.slice(0, -".jsonl".length));
    for (const follow of this.#follows) follow(dirs[0] ?? "", dirs[1] ?? "");
  }

  readonly #follows: ((from: string, to: string) => void)[] = [];
  crash(): void {
    this.ended = true;
    advanceRowGeneration();
  }

  async stop(): Promise<void> {
    for (const binding of this.subs) {
      if (!binding.disposed) await binding.hook("session_shutdown");
    }
    await this.main.hook("session_shutdown");
    this.ended = true;
  }
}

type PooledModule = EnvoyModule & {
  readonly ompLiveRecordForTests?: () => {
    readonly sessions: readonly string[];
    readonly agents: readonly string[];
    readonly kept: readonly string[];
  };
  readonly ompLiveSourceForTests?: (session: string) => OmpLiveSource;
};

const pool: PooledModule[] = [];

async function pooledModule(slot: number): Promise<PooledModule> {
  pool[slot] ??= (await import(`../extensions/envoy.ts?lifecycle-model-${slot}`)) as PooledModule;
  const module = pool[slot];
  const held = module.ompLiveRecordForTests?.();
  if (held !== undefined && held.sessions.length + held.agents.length + held.kept.length > 0) {
    throw new Error(`module instance ${slot} still holds facts: ${JSON.stringify(held)}`);
  }
  return module;
}

export const SESSION_EXIT = {
  customType: "session_exit",
  data: { kind: "normal", reason: "dispose" },
  type: "custom",
} as const;

export async function dispose(binding: Binding, at: number): Promise<void> {
  binding.journal().add(SESSION_EXIT, at);
  await binding.hook("session_shutdown");
  binding.disposed = true;
}

let inboxes = 0;

export function published(session: string, from = 0): AgentStreamFrame[] {
  const subject = agentStreamFramesSubject(session);
  const frames: AgentStreamFrame[] = [];
  for (let index = from; index < natsState.published.length; index += 1) {
    const { subject: on, data } = natsState.published[index] ?? {};
    if (on === subject) frames.push(JSON.parse(decoder.decode(data)) as AgentStreamFrame);
  }
  return frames;
}

export async function waitFor<T>(
  what: string,
  read: () => T | undefined,
  seen: () => string
): Promise<T> {
  try {
    return (await until(what, read)) as T;
  } catch (error) {
    throw new Error(`${(error as Error).message}; it saw ${seen()}`, { cause: error });
  }
}

async function answerOn(inbox: string): Promise<unknown> {
  const read = () => {
    const answer = natsState.published.find(({ subject }) => subject === inbox);
    return answer === undefined ? undefined : JSON.parse(decoder.decode(answer.data));
  };
  await settle();
  return (
    read() ??
    waitFor(
      `the answer on ${inbox}`,
      read,
      () => `${natsState.published.length} messages published, none on ${inbox}`
    )
  );
}

export async function replay(session: string): Promise<readonly AgentStreamFrame[]> {
  const subject = agentStreamControlSubject(session);
  const control =
    natsState.controls.get(subject) ??
    (await waitFor(
      `the control subscription of ${session}`,
      () => natsState.controls.get(subject),
      () => `control subscriptions of ${[...natsState.controls.keys()].join(", ") || "none"}`
    ));
  const inbox = `inbox-lifecycle-model-${++inboxes}`;
  control.push(JSON.stringify({ type: "watch", v: AGENT_STREAM_PROTOCOL }));
  control.push(
    JSON.stringify({ frames: ["plan", "subagents"], type: "replay", v: AGENT_STREAM_PROTOCOL }),
    inbox
  );
  return ((await answerOn(inbox)) as { readonly frames: readonly AgentStreamFrame[] }).frames;
}

export async function childPage(
  session: string,
  cursor: string
): Promise<readonly AgentStreamFrame[] | undefined> {
  const control = natsState.controls.get(agentStreamControlSubject(session));
  if (control === undefined) return undefined;
  const inbox = `inbox-lifecycle-model-${++inboxes}`;
  control.push(
    JSON.stringify({ before: cursor, type: "history", v: AGENT_STREAM_PROTOCOL }),
    inbox
  );
  await settle();
  const answer = natsState.published.find(({ subject }) => subject === inbox);
  return answer === undefined
    ? undefined
    : (JSON.parse(decoder.decode(answer.data)) as AgentStreamHistoryPage).frames;
}

export function controlsOf(session: string): number {
  return natsState.controlsByTopic.get(agentStreamControlSubject(session))?.length ?? 0;
}
