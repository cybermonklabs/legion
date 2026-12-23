// A stand-in Oh My Pi process for the live view's lifecycle: one top-level session's binding of
// the extension and each subagent's own binding of the same module, as the pinned release binds
// the extension's factory once for each session it runs (`sdk.ts:2347-2377`), the session files
// its storage keeps, the host's job list (`session/async-job-views.ts:32-44`) and the lifecycle
// frames on each spawner's bus (`task/executor.ts:3233-3244`, `:3615-3626`, `:5123-5135`). Every
// record carries the time its caller names and every hook runs on the clock its caller sets, so a
// caller can hold a record's time and a hook's arrival apart, as the release does. The files are
// read from memory, so a read of one ends within the turns a caller lets run, whatever the disk.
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

/** The bus channel the release sends a subagent's lifecycle frames on
 *  (`TASK_SUBAGENT_LIFECYCLE_CHANNEL`, `packages/tui/src/overlays/session-observer-registry.ts:7`). */
const LIFECYCLE = "task:subagent:lifecycle";

type Fields = Record<string, unknown>;
type Entry = { readonly id: string; readonly [field: string]: unknown };

const decoder = new TextDecoder();

/** Sets the clock every hook and every read of the extension sees. */
export function clockAt(at: number): void {
  setSystemTime(new Date(at));
}

/** One session's records as the release appends them to its file: the header with the time the
 *  session was made (`session/session-manager.ts:5867-5877`), written with its first entry, since
 *  a new session's file is written only once it holds one (`#fileIsCurrent`, `:5894`), then each
 *  entry, its parent the one before it on the active branch (`entries`). Each line also goes to
 *  `write`, as a storage of rows takes it. */
export class Journal {
  /** The active branch, root first. */
  readonly entries: Entry[] = [];
  /** Every entry of the file, in the order written, those off the active branch included
   *  (`getEntries`). */
  readonly all: Entry[] = [];
  /** The file's lines, the header first. */
  readonly lines: string[] = [];
  #madeAt: number | undefined;

  constructor(
    readonly file: string,
    readonly session: string,
    readonly write: (key: string, text: string) => void
  ) {}

  /** The session was made at `at`, which its header gives once it is written. */
  made(at: number): void {
    this.#madeAt ??= at;
  }

  /** The header the session was made with, which its manager holds before the file has it
   *  (`ReadonlySessionManager.getHeader`). */
  header(): Fields | undefined {
    if (this.#madeAt === undefined) return undefined;
    return { id: this.session, timestamp: new Date(this.#madeAt).toISOString(), type: "session" };
  }

  /** Any entry of the file by its id, one off the active branch included (`getEntry`). */
  entry(id: string): Entry | undefined {
    return this.all.find((each) => each.id === id);
  }

  add(fields: Fields, at: number): Entry {
    const entry = this.#written(fields, at, this.entries.at(-1)?.id ?? null);
    this.entries.push(entry);
    return entry;
  }

  /** An entry another process appended after this one took the session up, whose parent
   *  `parentId` that process wrote: the release keeps it as a side branch, the leaf staying this
   *  process's (`#adoptForeignEntries`, `session/session-manager.ts:3500-3546`), so it is in the
   *  file and found by id, on no branch the host gives. */
  aside(fields: Fields, at: number, parentId: string | null): Entry {
    return this.#written(fields, at, parentId);
  }

  /** The release takes the branch's newest entry, a reply, off the branch as it retries its turn
   *  on another route: an empty `branch_summary` from the reply's parent, written at `at`, names
   *  it, and the entry stays in the file (`discardEntryDurably`,
   *  `session/session-manager.ts:11434-11457`; its marker `branchWithSummary`, `:11501-11518`). */
  discardNewest(at: number): void {
    const dropped = this.entries.pop();
    if (dropped === undefined) return;
    const fromId = this.entries.at(-1)?.id ?? null;
    const details = { discardedEntryId: dropped.id, kind: "discarded-entry-branch" };
    this.add({ details, fromId, summary: "", type: "branch_summary" }, at);
  }

  /** This file takes every record of `from`, its active branch as `from`'s, under its own header
   *  made at `at`: the copy a whole-session fork writes (`session/session-manager.ts` `fork`) and
   *  the one a move off a file another process took writes (`#moveOffSessionFile`, `:3875-3925`). */
  copied(from: Journal, at: number): void {
    this.made(at);
    const made = new Date(at).toISOString();
    this.#line(JSON.stringify({ id: this.session, timestamp: made, type: "session" }));
    this.#take(from);
  }

  /** This file takes `from`'s every line, its header included, as a byte copy does. */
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

/** The files one top-level session and its subagents keep, which outlive the process that wrote
 *  them: kept as files, or, with `rows`, as rows of SQL storage's stand-in, with no file. */
export class Disk {
  readonly #journals = new Map<string, Journal>();

  constructor(
    readonly root: string,
    readonly rows?: RowSessionStorage
  ) {}

  /** The file of the top-level session `session`. */
  sessionFile(session: string): string {
    return path.join(this.root, `${session}.jsonl`);
  }

  /** The file of the subagent `id` that the session at `parentFile` spawned, beside it as the
   *  release keeps it (`task/output-manager.ts:135-146`). */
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

  /** The session file `to` takes a copy of the directory beside `from`, its subagents' own files,
   *  as a fork and a move off a file another process took copy the session's artifacts
   *  (`copySessionArtifacts`, `session/agent-session.ts:18466`, `session/session-manager.ts:
   *  3875-3925`). */
  copyBeside(from: string, to: string): void {
    const fromDir = from.slice(0, -".jsonl".length);
    const toDir = to.slice(0, -".jsonl".length);
    for (const [file, journal] of [...this.#journals]) {
      if (!file.startsWith(`${fromDir}/`) || journal.lines.length === 0) continue;
      const copy = `${toDir}${file.slice(fromDir.length)}`;
      this.journal(copy, journal.session).mirrored(journal);
    }
  }

  /** The files as file storage reads them (`readText`, `readTextFrom`, `listFilesSync`;
   *  `session/session-storage.ts:2166-2239`), from memory, so a read ends within the turns a
   *  caller lets run. */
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

  /** The storage the release reads each session through. */
  get storage(): HostSessionStorage {
    return this.rows ?? this.#files;
  }

  /** The part of a session manager that hands the release's storage out (`getStorage`), which
   *  the stand-in host's context type leaves out. */
  readonly stored = { getStorage: () => this.storage };

  #text(key: string): string {
    const lines = this.#journals.get(key)?.lines ?? [];
    if (lines.length === 0) throw new Error(`ENOENT: no session file at ${key}`);
    return `${lines.join("\n")}\n`;
  }
}

/** A job as the host's list gives it (`session/async-job-views.ts:14-28`). */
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

/** How long the host's list keeps a settled job, from its settle on (`DEFAULT_RETENTION_MS`,
 *  `async/job-manager.ts:13`, its eviction armed as the job settles, `:616`). */
const RETENTION_MS = 5 * 60 * 1000;

/** A binding's own jobs, its context's `getAsyncJobSnapshot` (owner-filtered,
 *  `session/async-job-views.ts:32-44`). */
export class JobList {
  running: AsyncJob[] = [];
  /** Every settled job the retention keeps, a cancelled one with no end time yet among them. */
  settled: AsyncJob[] = [];

  /** The list on the clock its caller set: a job settled longer than the retention ago is gone,
   *  and of the rest the five newest by their start (`getRecentJobs(5)`,
   *  `async/job-manager.ts:715-719`). */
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

  /** A cancel of the running job `id`, the one started at `startTime` where it says: the job reads
   *  cancelled at once, with no end time until its run settles (`async/job-manager.ts:695-703`,
   *  `:589`). */
  cancel(id: string, startTime?: number): void {
    const job = this.running.find(
      (each) => each.id === id && (startTime === undefined || each.startTime === startTime)
    );
    if (job === undefined) return;
    this.running = this.running.filter((each) => each !== job);
    this.settled = [...this.settled, { ...job, status: "cancelled" as const }];
  }

  /** The job's run settled at `at`; a cancelled one keeps its status. */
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

/** One binding of the extension: the top-level session's or a subagent's, with the file its own
 *  records go to. `disposed`: the release disposed a subagent's session and emptied its entries
 *  (`session/agent-session.ts:10042`, `:10239`, `session/session-manager.ts:9311-9328`). */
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

  /** A message the session records at `at`: its `message_start`, the record, its `message_end`.
   *  A reply carries the time it completed, which the release stamps at its `message_end` and
   *  keeps in the record (`session/agent-session.ts:7161-7163`). */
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

  /** A call `toolCallId` of `toolName`: the reply that makes it, then its start, which the release
   *  journals before its extensions hear of it (`session/agent-session.ts:7192-7194`, `:6179-6191`). */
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

  /** The call's result: its `tool_execution_end`, then the result's `message_start` and
   *  `message_end`, after which the host appends it (`packages/agent/src/agent-loop.ts:4374-4381`,
   *  `session/agent-session.ts:7165-7170`, `:7222`). */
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

  /** A `task` call's progress (`tool_execution_update`). */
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

  /** The release's `async-result` message for `jobs`, written at `at`
   *  (`session/async-job-delivery.ts:173-200`), which a run takes as its input, so it carries
   *  `startedTurn` (`session/agent-session.ts:6529-6537`). */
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

  /** A lifecycle frame on this binding's bus of the subagent `id` its call `parentToolCallId`
   *  spawned (`SubagentLifecyclePayload`, `session-observer-registry.ts:23-40`). */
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

/** One Oh My Pi process: the top-level session's binding, on the session `current` names, and the
 *  bindings of the subagents it runs. */
export class OmpProcess {
  /** Every subagent binding it bound, each stopped at the end of a run. */
  readonly subs: Binding[] = [];
  current: string;
  /** Whether it ended: a crash stops it with no event, so nothing it does reaches a viewer. */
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

  /** The main binding's heartbeat ticks: its pass is the first hook to read the host's id. */
  heartbeat(): void {
    this.intervals[0]?.();
  }

  /** The `slot`th process of a run, serving `first`, on that slot's module instance. */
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
    // The release's session manager reads any entry, one off the branch included, and the leaf
    // too, which the stand-in host's context type leaves out.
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

  /** Binds the extension for the subagent `id`, spawned by `parent` (the session's own agent
   *  where undefined), whose records go to `file`. */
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

  /** The subagents' files of the session file `from` go on under `to`, as a subagent's transcript
   *  follows its parent session to the file it moved to under SQL storage, keeping its id
   *  (`#followParentMove`, `session/session-manager.ts:3145-3160`); the files were copied there
   *  first (`Disk.copyBeside`). */
  follow(from: string, to: string): void {
    const dirs = [from, to].map((each) => each.slice(0, -".jsonl".length));
    for (const follow of this.#follows) follow(dirs[0] ?? "", dirs[1] ?? "");
  }

  readonly #follows: ((from: string, to: string) => void)[] = [];
  /** The process ends with no event: nothing it publishes from here reaches a viewer. */
  crash(): void {
    this.ended = true;
    advanceRowGeneration();
  }

  /** Stops every binding it bound, as the end of a run: its subagents', then its session's. */
  async stop(): Promise<void> {
    for (const binding of this.subs) {
      if (!binding.disposed) await binding.hook("session_shutdown");
    }
    await this.main.hook("session_shutdown");
    this.ended = true;
  }
}

/** The extension's module with the record of facts and the reader of a session's facts it exports
 *  for a suite. */
type PooledModule = EnvoyModule & {
  readonly ompLiveRecordForTests?: () => {
    readonly sessions: readonly string[];
    readonly agents: readonly string[];
    readonly kept: readonly string[];
  };
  readonly ompLiveSourceForTests?: (session: string) => OmpLiveSource;
};

const pool: PooledModule[] = [];

/** The module instance of a run's `slot`th process, each process of a run on its own one, so its
 *  module-level record of facts is that process's alone. A loaded instance stays loaded for the
 *  life of the test process, so the instances are reused from run to run, each run stopping every
 *  binding it bound; an instance that still holds facts, a cut or an ended serving at its next run
 *  fails it. */
async function pooledModule(slot: number): Promise<PooledModule> {
  pool[slot] ??= (await import(`../extensions/envoy.ts?lifecycle-model-${slot}`)) as PooledModule;
  const module = pool[slot];
  const held = module.ompLiveRecordForTests?.();
  if (held !== undefined && held.sessions.length + held.agents.length + held.kept.length > 0) {
    throw new Error(`module instance ${slot} still holds facts: ${JSON.stringify(held)}`);
  }
  return module;
}

/** The `session_exit` record the release appends as it disposes a session
 *  (`session/agent-session.ts:6244`, `session/exit-diagnostics.ts:9`). */
export const SESSION_EXIT = {
  customType: "session_exit",
  data: { kind: "normal", reason: "dispose" },
  type: "custom",
} as const;

/** Disposes a subagent's session at `at`: its `session_exit` record, then its `session_shutdown`
 *  (`session/agent-session.ts:10036-10042`), then its entries emptied. */
export async function dispose(binding: Binding, at: number): Promise<void> {
  binding.journal().add(SESSION_EXIT, at);
  await binding.hook("session_shutdown");
  binding.disposed = true;
}

let inboxes = 0;

/** The frames a viewer of `session` sees live: those published on its subject, the newest last. */
export function published(session: string, from = 0): AgentStreamFrame[] {
  const subject = agentStreamFramesSubject(session);
  const frames: AgentStreamFrame[] = [];
  for (let index = from; index < natsState.published.length; index += 1) {
    const { subject: on, data } = natsState.published[index] ?? {};
    if (on === subject) frames.push(JSON.parse(decoder.decode(data)) as AgentStreamFrame);
  }
  return frames;
}

/** Waits until `read` gives what it waits for, as `until` does; a wait that ends at the row's
 *  guard also says what `seen` reads then, since `read`'s own last reading is only that nothing
 *  came. */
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

/** The reply on `inbox` once it came. */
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

/** Arms `session` for a viewer that reads the subagents frame, and answers a fresh replay. */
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

/** The frames of the page of a child's own rows that `cursor` names, as a viewer of `session`
 *  asks for it from the child's card, once the reads its answer makes ended; undefined where no
 *  answer came, as for a child whose session holds no record yet. The answer reads the child's
 *  session itself. */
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

/** How many control subscriptions `session`'s subject had: a new process opens its own. */
export function controlsOf(session: string): number {
  return natsState.controlsByTopic.get(agentStreamControlSubject(session))?.length ?? 0;
}
