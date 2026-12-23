// The event table of Oh My Pi's subagent lifecycle as the live view records it. Each row drives
// the extension with the hooks, the bus frames, the session files and the job snapshots the
// pinned release (`.omp-pin`, 18.18.6-sami.20261219-064046) sends, in its order: the top-level
// session's binding and each subagent's own binding of the same module, as the release binds the
// extension's factory once for each session it runs (`sdk.ts:2347-2377`), and the lifecycle
// frames the release sends on the session's bus (`task:subagent:lifecycle`,
// `task/executor.ts:3233-3244` and `:3615-3626`).
import { describe, expect, spyOn, test } from "bun:test";
import { appendFileSync, existsSync, mkdirSync } from "node:fs";
import path from "node:path";
import {
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_REPLAY_TIMEOUT_MS,
  AGENT_STREAM_REPLAY_WAIT_MS,
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamSubagent,
  type AgentStreamSubagentState,
  agentStreamControlSubject,
  agentStreamFramesSubject,
  agentStreamSubagentEnded,
} from "@legion/contracts";
import type { AsyncJob, AsyncJobSnapshot } from "@legion/pi-shared/pi-types";
import { testAgentRoster } from "@legion/pi-shared/test/host-registry";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import * as sessionFile from "../src/omp-session-file";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  type PiFixture,
  sessionContext,
  settle,
  topLevelSession,
  useExtensionHarness,
} from "../test/extension-harness";
import { natsState, responseWithRegistration } from "../test/listener-stand-in";
import { RowSessionStorage } from "../test/session-storage";
import type { SessionContext } from "../test/stand-in-host";

useExtensionHarness();

/** The bus channel the release sends a subagent's lifecycle frames on (`TASK_SUBAGENT_LIFECYCLE_CHANNEL`,
 *  `packages/tui/src/overlays/session-observer-registry.ts:7`). */
const LIFECYCLE = "task:subagent:lifecycle";

const scratch = temporaryDirectories("omp-lifecycle");
const decoder = new TextDecoder();

type Fields = Record<string, unknown>;
type Entry = { readonly id: string; readonly [field: string]: unknown };

/** What a row reads of the module-level record of facts, where the extension exports it: the
 *  sessions and the subagents it holds facts of. */
type LiveRecordProbe = {
  readonly ompLiveRecordForTests?: () => {
    readonly sessions: readonly string[];
    readonly agents: readonly string[];
  };
};

/** Appends `text` to the session file at `key`, as file storage keeps a session. */
function writeFile(key: string, text: string): void {
  mkdirSync(path.dirname(key), { recursive: true });
  appendFileSync(key, text);
}

/** A session's records as Oh My Pi appends them: each one's parent the one before it, the
 *  header written with its first record, through `write` to its storage's key `file`. The header
 *  is dated when the session was made (`createdAt`), as the release dates it however late it is
 *  written, else at its first record. */
class Journal {
  readonly entries: Entry[] = [];
  #count = 0;

  constructor(
    readonly prefix: string,
    readonly file: string,
    readonly session: string,
    readonly write: (key: string, text: string) => void = writeFile,
    readonly createdAt?: number
  ) {}

  add(fields: Fields, at = Date.now()): Entry {
    this.#count += 1;
    const timestamp = new Date(at).toISOString();
    const entry: Entry = {
      ...fields,
      id: `${this.prefix}${this.#count}`,
      parentId: this.entries.at(-1)?.id ?? null,
      timestamp,
    };
    if (this.entries.length === 0) {
      const header = new Date(this.createdAt ?? at).toISOString();
      this.write(
        this.file,
        `${JSON.stringify({ id: this.session, timestamp: header, type: "session" })}\n`
      );
    }
    this.write(this.file, `${JSON.stringify(entry)}\n`);
    this.entries.push(entry);
    return entry;
  }
}

function snapshot(jobs: { running: AsyncJob[]; recent: AsyncJob[] }): AsyncJobSnapshot {
  return {
    delivery: { delivering: false, pendingJobIds: [], queued: 0 },
    recent: jobs.recent,
    running: jobs.running,
  };
}

/** A `task` job as the host's snapshot lists it (`async-job-views.ts:14-28`). */
function taskJob(id: string, owner: string, status: AsyncJob["status"] = "running"): AsyncJob {
  return {
    agentId: id,
    id,
    label: id,
    ownerId: owner,
    startTime: Date.now(),
    status,
    type: "task",
  };
}

function bashJob(id: string, owner: string, status: AsyncJob["status"] = "running"): AsyncJob {
  return { id, label: "sleep 900", ownerId: owner, startTime: Date.now(), status, type: "bash" };
}

/** A job of an `async-result` message, as `async-job-delivery.ts:173-184` writes it: a run time
 *  counted from the job's registration, and no time it settled. */
function deliveredTask(id: string, status: string, durationMs: number): Fields {
  return { agentId: id, durationMs, jobId: id, label: id, status, type: "task" };
}

/** One binding of the extension: the top-level session's or a subagent's, with the session
 *  file its records go to. */
class Binding {
  constructor(
    readonly handlers: ReadonlyMap<string, (event: unknown, context: SessionContext) => unknown>,
    readonly context: () => SessionContext,
    readonly journal: () => Journal
  ) {}

  /** The time of this binding's newest message: the publisher keys a message by its role and time
   *  (`agentStreamKey`), and a host stamps each of one session's messages apart. */
  #stamped = 0;

  /** The file each of this binding's `task` calls was journaled in, by call id. */
  readonly taskFiles = new Map<string, string>();

  hook(name: string, event: unknown = {}): Promise<unknown> {
    return Promise.resolve(this.handlers.get(name)?.(event, this.context()));
  }

  async message(message: Fields, at = Date.now()): Promise<void> {
    this.#stamped = Math.max(at, this.#stamped + 1);
    const stamped = { ...message, timestamp: this.#stamped };
    await this.hook("message_start", { message: stamped });
    this.journal().add({ message: stamped, type: "message" }, this.#stamped);
    await this.hook("message_end", { message: stamped });
  }

  /** The release's `async-result` message (`async-job-delivery.ts:191-200`). */
  async jobsEnded(jobs: readonly Fields[], at = Date.now()): Promise<Entry> {
    const details = {
      jobs,
      meta: { source: { type: "report", value: "background job delivery" } },
    };
    const content = "Background jobs ended.";
    const message = { content, customType: "async-result", details, display: true, role: "custom" };
    await this.hook("message_start", { message: { ...message, timestamp: at } });
    const entry = this.journal().add(
      { content, customType: "async-result", details, display: true, type: "custom_message" },
      at
    );
    await this.hook("message_end", { message: { ...message, timestamp: at } });
    return entry;
  }

  async call(toolCallId: string, toolName: string, args: Fields = {}): Promise<void> {
    if (toolName === "task") this.taskFiles.set(toolCallId, this.journal().file);
    const intent = `Running ${toolName}`;
    await this.message({
      content: [{ arguments: args, id: toolCallId, intent, name: toolName, type: "toolCall" }],
      role: "assistant",
      stopReason: "toolUse",
    });
    const at = Date.now();
    // The release journals a call's start before its extensions hear of it
    // (`session/agent-session.ts:7192-7194`, `:6179-6191`).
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

  update(toolCallId: string, toolName: string, details: Fields): Promise<unknown> {
    return this.hook("tool_execution_update", {
      args: {},
      partialResult: { content: [], details },
      toolCallId,
      toolName,
    });
  }

  async result(toolCallId: string, toolName: string, details: Fields = {}): Promise<void> {
    const content = [{ text: "", type: "text" }];
    await this.hook("tool_execution_end", {
      isError: false,
      result: { content, details },
      toolCallId,
      toolName,
    });
    await this.message({
      content,
      details,
      isError: false,
      role: "toolResult",
      toolCallId,
      toolName,
    });
  }

  /** A call's result as the release writes it: its `tool_execution_end`, then the result's
   *  `message_start` and `message_end` (`packages/agent/src/agent-loop.ts:4374-4381`), whose
   *  write the host queues behind the session's earlier writes before the extensions hear it
   *  (`session/agent-session.ts:7165-7170`, then `:7222`): the result lands on the branch when
   *  `append` is called. */
  async resultHeld(
    toolCallId: string,
    toolName: string,
    output: string
  ): Promise<{ readonly append: () => void }> {
    const content = [{ text: output, type: "text" }];
    await this.hook("tool_execution_end", {
      isError: false,
      result: { content, details: {} },
      toolCallId,
      toolName,
    });
    this.#stamped = Math.max(Date.now(), this.#stamped + 1);
    const message = {
      content,
      details: {},
      isError: false,
      role: "toolResult",
      timestamp: this.#stamped,
      toolCallId,
      toolName,
    };
    await this.hook("message_start", { message });
    await this.hook("message_end", { message });
    return {
      append: () => {
        this.journal().add({ message, type: "message" }, message.timestamp);
      },
    };
  }

  /** A `bash` call whose command the release moved to the background as the job `job`. */
  async background(toolCallId: string, job: string): Promise<void> {
    await this.call(toolCallId, "bash", { command: "sleep 900" });
    await this.result(toolCallId, "bash", {
      async: { jobId: job, state: "running", type: "bash" },
    });
  }

  /** A `task` call that started each of `ids` in the background, as its result records it. */
  async delegate(toolCallId: string, ids: readonly string[]): Promise<void> {
    const progress = ids.map((id, index) => ({
      assignment: `Task ${id}`,
      id,
      index,
      status: "pending",
    }));
    await this.call(toolCallId, "task", { tasks: ids });
    await this.update(toolCallId, "task", { progress });
    await this.result(toolCallId, "task", {
      async: { jobId: ids[0], state: "running", type: "task" },
      progress,
      results: [],
      totalDurationMs: 1,
    });
  }
}

/** A subagent's own binding of the extension in this module: its session, its own file beside
 *  its parent's, and its own jobs. */
class Child extends Binding {
  readonly jobs = { recent: [] as AsyncJob[], running: [] as AsyncJob[] };
  /** Whether the release disposed its session, whose manager then holds no entries
   *  (`session/session-manager.ts:9311-9328`). */
  disposed = false;

  constructor(
    readonly id: string,
    readonly fixture: PiFixture,
    readonly ownContext: SessionContext,
    readonly file: Journal
  ) {
    super(
      fixture.handlers,
      () => ownContext,
      () => file
    );
  }

  /** A run the release starts: `before_agent_start` with its reason (`types.ts:1274-1290`), then
   *  `agent_start`. */
  async run(reason: "prompt" | "wake" | "revive"): Promise<void> {
    await this.hook("before_agent_start", {
      prompt: reason === "prompt" ? `Task ${this.id}` : "",
      reason,
      systemPrompt: [],
    });
    if (reason === "revive") return;
    await this.hook("agent_start");
    if (reason === "prompt") await this.message({ content: `Task ${this.id}`, role: "user" });
  }

  /** The run's settle (`agent-session.ts:8851-8857`): a pause while background work runs when
   *  `willContinue` and `awaitingAsyncWork` say so, else its end. */
  end(
    options: {
      readonly stopReason?: string;
      readonly willContinue?: boolean;
      readonly awaitingAsyncWork?: boolean;
    } = {}
  ): Promise<unknown> {
    const { stopReason = "stop", ...settle } = options;
    return this.hook("agent_end", {
      messages: [{ content: [{ text: "Done.", type: "text" }], role: "assistant", stopReason }],
      ...settle,
    });
  }

  /** The release's dispose of its session: its exit record, its `session_shutdown`, then its
   *  entries emptied (`session/agent-session.ts:10036`, `:10042`, `:10239`). */
  async dispose(): Promise<void> {
    const recordedAt = new Date().toISOString();
    this.file.add({
      customType: "session_exit",
      data: { kind: "normal", reason: "dispose", recordedAt },
      type: "custom",
    });
    await this.hook("session_shutdown");
    this.disposed = true;
  }

  override async background(toolCallId: string, job: string): Promise<void> {
    this.jobs.running.push(bashJob(job, this.id));
    await super.background(toolCallId, job);
  }

  override async delegate(toolCallId: string, ids: readonly string[]): Promise<void> {
    for (const id of ids) this.jobs.running.push(taskJob(id, this.id));
    await super.delegate(toolCallId, ids);
  }
}

interface Host {
  readonly module: EnvoyModule & LiveRecordProbe;
  readonly main: Binding;
  readonly fixture: PiFixture;
  readonly context: SessionContext;
  readonly jobs: { running: AsyncJob[]; recent: AsyncJob[] };
  readonly intervals: (() => void)[];
  current: string;
  live: string;
  journalOf(session: string): Journal;
  fileOf(session: string): string;
  /** Where the host's storage keeps a session's records: files, else rows (`storage`). */
  readonly write: (key: string, text: string) => void;
}

/** A frame of the release on the bus of the subagent `on`, of the subagent `id` it spawned with
 *  its call `parentToolCallId` (`sdk.ts:3006`). */
function lifecycleOn(on: Child, id: string, status: string, parentToolCallId: string): void {
  on.fixture.pi.events.emit(LIFECYCLE, {
    agent: "task",
    agentSource: "bundled",
    description: `Task ${id}`,
    id,
    index: 0,
    parentToolCallId,
    status,
  });
}

/** One Oh My Pi process serving the top-level session `first`, its binding's context reading the
 *  session the host is on; `lazy`, a fresh terminal whose id the host mints after
 *  `session_start`; `storage`, sessions kept as rows of that storage, as SQL storage keeps them,
 *  with no file on disk; `root`, the directory its sessions' files are kept in, which a later
 *  process of the row shares, so it reads every file the earlier one wrote. */
async function omp(
  row: string,
  first: string,
  options: {
    readonly lazy?: boolean;
    readonly fetch?: typeof globalThis.fetch;
    readonly storage?: RowSessionStorage;
    readonly root?: string;
  } = {}
): Promise<Host> {
  globalThis.fetch =
    options.fetch ?? (async (input, init) => responseWithRegistration(input, init, []));
  // A fresh module per row: its module-level state, and its NATS fixture, are this row's alone.
  const entry = `./envoy.ts?lifecycle-${row}`;
  const module = (await import(entry)) as EnvoyModule & LiveRecordProbe;
  const root = options.root ?? scratch();
  const journals = new Map<string, Journal>();
  const fileOf = (session: string) => path.join(root, `${session}.jsonl`);
  const journalOf = (session: string) => {
    let journal = journals.get(session);
    if (journal === undefined) {
      journal = new Journal(`${session}-`, fileOf(session), session, write);
      journals.set(session, journal);
    }
    return journal;
  };
  const { storage } = options;
  const write =
    storage === undefined ? writeFile : (key: string, text: string) => storage.append(key, text);
  const jobs = { recent: [] as AsyncJob[], running: [] as AsyncJob[] };
  const intervals: (() => void)[] = [];
  const fixture = createPi();
  const host = { current: first, live: options.lazy === true ? "" : first } as Host;
  const read = () => journalOf(host.current).entries;
  const context: SessionContext = {
    ...sessionContext(first),
    agent: { id: "Main", kind: "main" },
    getAsyncJobSnapshot: () => snapshot(jobs),
    sessionManager: {
      ...topLevelSession,
      ...(storage !== undefined && { getStorage: () => storage }),
      getBranch: read,
      getEntries: read,
      getEntry: (id: string) => read().find((each) => each.id === id),
      getLeafId: () => read().at(-1)?.id ?? null,
      getSessionFile: () => fileOf(host.current),
      getSessionId: () => host.live,
    },
    setInterval: (callback) => {
      intervals.push(callback);
    },
  };
  testAgentRoster().push({ id: "Main", kind: "main", session: context, sessionFile: null });
  await module.default(fixture.pi);
  return Object.assign(host, {
    context,
    fileOf,
    fixture,
    intervals,
    journalOf,
    jobs,
    main: new Binding(
      fixture.handlers,
      () => context,
      () => journalOf(host.current)
    ),
    module,
    write,
  });
}

/** Binds the extension for the subagent `id` of the session the host is on, or of `parent`, as
 *  the release does as it builds that subagent's session; `same` is the binding a cold revive
 *  builds again for a parked subagent, on the same file; `file`, a session made before this
 *  binding, one an earlier process wrote that a revive opens again among them; `unstored`, a
 *  subagent whose session the storage holds none of yet, as a write the storage has not taken. */
async function bind(
  host: Host,
  id: string,
  options: {
    readonly parent?: Child;
    readonly same?: Child;
    readonly file?: Journal;
    readonly unstored?: boolean;
  } = {}
): Promise<Child> {
  const fixture = createPi();
  await host.module.default(fixture.pi);
  const parentFile = options.parent?.file.file ?? host.fileOf(host.current);
  const file =
    options.same?.file ??
    options.file ??
    new Journal(
      `${id}-`,
      path.join(parentFile.slice(0, -".jsonl".length), `${id}.jsonl`),
      `${id}-session`,
      options.unstored === true ? () => undefined : host.write,
      Date.now()
    );
  const read = () => (child.disposed ? [] : file.entries);
  const child: Child = new Child(
    id,
    fixture,
    {
      ...sessionContext(`${id}-session`),
      agent: { id, kind: "sub", parentId: options.parent?.id ?? "Main" },
      getAsyncJobSnapshot: () => snapshot(child.jobs),
      sessionManager: {
        ...topLevelSession,
        getBranch: read,
        getEntries: read,
        getHeader: () => ({
          id: `${id}-session`,
          timestamp: new Date(file.createdAt ?? Date.now()).toISOString(),
          type: "session",
        }),
        getSessionFile: () => file.file,
        getSessionId: () => `${id}-session`,
      },
    },
    file
  );
  if (options.same !== undefined) child.jobs.running.push(...options.same.jobs.running);
  testAgentRoster().push({ id, kind: "sub", session: child.ownContext, sessionFile: file.file });
  await child.hook("session_start");
  return child;
}

/** The release's lifecycle frame of the subagent `id` on the session's bus
 *  (`SubagentLifecyclePayload`, `session-observer-registry.ts:23-40`). It names the subagent's own
 *  file, beside the file of the session whose call spawned it, wherever the host is now: the file
 *  its spawn was given (`task/executor.ts:3241`), or for a wake turn the one the registry kept of
 *  it (`:3539`, `:3623`). A call no binding of the row made is one an earlier process wrote in the
 *  session the host is on. */
function lifecycle(host: Host, id: string, status: string, parentToolCallId: string): void {
  const spawner = host.main.taskFiles.get(parentToolCallId) ?? host.fileOf(host.current);
  host.fixture.pi.events.emit(LIFECYCLE, {
    agent: "task",
    agentSource: "bundled",
    description: `Task ${id}`,
    detached: true,
    id,
    index: 0,
    parentToolCallId,
    sessionFile: path.join(spawner.slice(0, -".jsonl".length), `${id}.jsonl`),
    status,
  });
}

/** The session's own `task` call `toolCallId` starting each of `ids` in the background, with
 *  the start frame of each (`executor.ts:3615-3626`) unless `frames` is false. */
async function spawn(
  host: Host,
  toolCallId: string,
  ids: readonly string[],
  frames = true
): Promise<void> {
  const progress = ids.map((id, index) => ({
    assignment: `Task ${id}`,
    id,
    index,
    status: "pending",
  }));
  await host.main.call(toolCallId, "task", { tasks: ids });
  await host.main.update(toolCallId, "task", { progress });
  if (frames) for (const id of ids) lifecycle(host, id, "started", toolCallId);
  for (const id of ids) host.jobs.running.push(taskJob(id, "Main"));
  await host.main.result(toolCallId, "task", {
    async: { jobId: ids[0], state: "running", type: "task" },
    progress,
    results: [],
    totalDurationMs: 1,
  });
}

function published(session: string): AgentStreamFrame[] {
  return natsState.published
    .filter(({ subject }) => subject === agentStreamFramesSubject(session))
    .map(({ data }) => JSON.parse(decoder.decode(data)) as AgentStreamFrame);
}

let inboxes = 0;

async function answerOn(inbox: string): Promise<unknown> {
  return until(`the answer on ${inbox}`, () => {
    const answer = natsState.published.find(({ subject }) => subject === inbox);
    return answer === undefined ? undefined : JSON.parse(decoder.decode(answer.data));
  });
}

/** Arms the session the host is on for a viewer that reads the subagents frame, and answers a
 *  fresh replay of it. */
async function replay(host: Host): Promise<readonly AgentStreamFrame[]> {
  const control = natsState.controls.get(agentStreamControlSubject(host.current));
  if (control === undefined) throw new Error(`no control subscription for ${host.current}`);
  const inbox = `inbox-lifecycle-${++inboxes}`;
  control.push(JSON.stringify({ type: "watch", v: AGENT_STREAM_PROTOCOL }));
  control.push(
    JSON.stringify({ frames: ["plan", "subagents"], type: "replay", v: AGENT_STREAM_PROTOCOL }),
    inbox
  );
  return ((await answerOn(inbox)) as { readonly frames: readonly AgentStreamFrame[] }).frames;
}

interface View {
  readonly frames: readonly AgentStreamFrame[];
  readonly subagents: readonly AgentStreamSubagent[];
  readonly runningOmitted: number;
}

function viewOf(frames: readonly AgentStreamFrame[]): View {
  const frame = frames.findLast((each) => each.kind === "subagents");
  return frame?.kind === "subagents"
    ? { frames, runningOmitted: frame.runningOmitted ?? 0, subagents: frame.subagents }
    : { frames, runningOmitted: 0, subagents: [] };
}

/** What a fresh replay of the session the host is on shows, once the events so far settled. */
async function view(host: Host): Promise<View> {
  await settle();
  return viewOf(await replay(host));
}

/** The first fresh replay of the session the host is on that `holds`. A wait that ends at the
 *  row's guard names what it waited for and what the last replay showed of each child and of
 *  each call's result, since the probe's own last reading is only that it did not hold. */
async function viewUntil(
  host: Host,
  what: string,
  holds: (at: View) => boolean | Promise<boolean>
): Promise<View> {
  let last: View | undefined;
  try {
    return await until(what, async () => {
      last = await view(host);
      return (await holds(last)) ? last : undefined;
    });
  } catch (error) {
    if (last === undefined) throw error;
    const children = last.subagents.map(({ endedAt, id, startedAt, state }) => ({
      endedAt,
      id,
      startedAt,
      state,
    }));
    const results = last.frames.flatMap((frame) =>
      frame.kind === "tool-result"
        ? [[frame.result.toolCallId, frame.result.status, frame.result.endedAt]]
        : []
    );
    const shown = JSON.stringify({ children, results });
    throw new Error(
      `waiting for ${what}: ${(error as Error).message}; the last replay showed ${shown}`,
      {
        cause: error,
      }
    );
  }
}

/** What the frames the session already published show. */
function liveView(host: Host): View {
  return viewOf(published(host.current));
}

function card(at: View, id: string): AgentStreamSubagent | undefined {
  return at.subagents.find((child) => child.id === id);
}

function stateOf(at: View, id: string): AgentStreamSubagentState | "absent" {
  return card(at, id)?.state ?? "absent";
}

/** The children the bar counts running: those listed with no end, and those left out running. */
function bar(at: View): string[] {
  const listed = at.subagents
    .filter((child) => !agentStreamSubagentEnded(child.state))
    .map(({ id }) => id);
  return at.runningOmitted > 0 ? [...listed, `+${at.runningOmitted}`] : listed;
}

/** The status the newest frame that holds the call `toolCallId` gives it: its result's, else
 *  its call's. */
function statusOf(at: View, toolCallId: string): string | undefined {
  const result = at.frames.findLast(
    (frame) => frame.kind === "tool-result" && frame.result.toolCallId === toolCallId
  );
  if (result?.kind === "tool-result") return result.result.status;
  return at.frames
    .flatMap((frame) => (frame.kind === "message" ? frame.message.parts : []))
    .flatMap((part) =>
      part.type === "tool-call" && part.toolCallId === toolCallId ? [part.status] : []
    )
    .at(-1);
}

/** The status `page` gives each call it holds, oldest first. */
function callStatuses(page: View): (string | undefined)[] {
  const calls = new Set<string>();
  for (const frame of page.frames) {
    if (frame.kind !== "message") continue;
    for (const part of frame.message.parts) {
      if (part.type === "tool-call") calls.add(part.toolCallId);
    }
  }
  return [...calls].map((toolCallId) => statusOf(page, toolCallId));
}

/** The status the page of `id`'s own rows gives each of its calls, oldest first, as a viewer reads
 *  them from `id`'s card; undefined where the card gives no page. The page reads the child's own
 *  session as it answers. */
async function pageCalls(
  host: Host,
  at: View,
  id: string
): Promise<(string | undefined)[] | undefined> {
  const page = await pageOf(host, at, id);
  return page && callStatuses(page);
}

/** The page of `id`'s own rows, as a viewer asks for it from `id`'s card. */
async function pageOf(host: Host, at: View, id: string): Promise<View | undefined> {
  const cursor = card(at, id)?.transcript;
  if (cursor === undefined) return undefined;
  const inbox = `inbox-lifecycle-${++inboxes}`;
  natsState.controls
    .get(agentStreamControlSubject(host.current))
    ?.push(JSON.stringify({ before: cursor, type: "history", v: AGENT_STREAM_PROTOCOL }), inbox);
  return viewOf(((await answerOn(inbox)) as AgentStreamHistoryPage).frames);
}

/** The status the page of `id`'s own rows gives its call `toolCallId`. */
async function pageStatus(host: Host, at: View, id: string, toolCallId: string) {
  const page = await pageOf(host, at, id);
  return page === undefined ? "no page" : (statusOf(page, toolCallId) ?? "absent");
}

/** The output the result row of the call `toolCallId` shows, where `at` holds one. */
function outputOf(at: View, toolCallId: string): string | undefined {
  const result = at.frames.findLast(
    (frame) => frame.kind === "tool-result" && frame.result.toolCallId === toolCallId
  );
  return result?.kind === "tool-result" ? result.result.output : undefined;
}

/** The end the newest tool-result frame of `toolCallId` gives it. */
function endOf(at: View, toolCallId: string): number | undefined {
  const result = at.frames.findLast(
    (frame) => frame.kind === "tool-result" && frame.result.toolCallId === toolCallId
  );
  return result?.kind === "tool-result" ? result.result.endedAt : undefined;
}

/** A reload of the session the host is on: a switch to its own file
 *  (`session/agent-session.ts:20025-20029`). */
async function reload(host: Host): Promise<void> {
  const own = host.fileOf(host.current);
  await host.main.hook("session_before_switch", { reason: "resume", targetSessionFile: own });
  await host.main.hook("session_switch", { previousSessionFile: own, reason: "resume" });
}

/** Whether `time` lies in `[from, to]`. */
function within(time: number | undefined, from: number, to = Number.POSITIVE_INFINITY): boolean {
  return time !== undefined && time >= from && time <= to;
}

async function stop(host: Host): Promise<void> {
  await host.main.hook("session_shutdown");
}

/** A child the release runs in a worker thread: no hook of it reaches this module
 *  (`thread/services/integrations.ts:17-21`, `:291-339`), only its lifecycle frames on the
 *  session's bus and its own session file, which the worker writes. */
function workerFile(host: Host, id: string): Journal {
  return new Journal(
    `${id}-`,
    path.join(host.fileOf(host.current).slice(0, -6), `${id}.jsonl`),
    `${id}-session`
  );
}

/** `journal`'s own call, its start recorded and, with `details`, its result. */
function recordCall(journal: Journal, toolCallId: string, toolName: string, details?: Fields) {
  journal.add({
    message: {
      content: [
        { arguments: {}, id: toolCallId, intent: toolName, name: toolName, type: "toolCall" },
      ],
      role: "assistant",
      timestamp: Date.now(),
    },
    type: "message",
  });
  journal.add({
    customType: "tool_execution_start",
    data: { startedAt: new Date().toISOString(), toolCallId, toolName },
    type: "custom",
  });
  if (details === undefined) return;
  journal.add({
    message: {
      content: [],
      details,
      isError: false,
      role: "toolResult",
      timestamp: Date.now(),
      toolCallId,
      toolName,
    },
    type: "message",
  });
}

describe("Oh My Pi's subagent lifecycle, recorded live", () => {
  test("a child its owner wakes after its end runs again from the wake's start, and ends at the wake's end, whatever run time the wake job's async-result gives", async () => {
    const host = await omp("wake-after-end", "ses_lc_wake");
    const seen: unknown[] = [];
    try {
      await host.main.hook("session_start");
      await replay(host);
      const spawned = Date.now();
      await spawn(host, "T", ["C"]);
      const child = await bind(host, "C");
      await child.run("prompt");
      await child.call("k1", "bash", { command: "date" });
      await child.result("k1", "bash");
      await child.end();
      lifecycle(host, "C", "completed", "T");
      await host.main.jobsEnded([deliveredTask("C", "completed", Date.now() - spawned)]);
      const first = await view(host);
      seen.push(["first run ended", stateOf(first, "C"), statusOf(first, "T"), bar(first)]);

      // The owner's message wakes the kept-alive child: the release runs a wake turn
      // (`attachIrcWakeTurnMonitor`, `task/executor.ts:3508-3536`), sends its start frame
      // (`:3615-3626`) and, since the owner woke it (`:3546`), registers a job for that turn
      // (`:3553-3581`), which is what the owner's `wait` reads and what its async-result reports.
      await host.main.call("w1", "write", { content: "Count again", path: "agent://C" });
      await host.main.result("w1", "write");
      const woken = Date.now();
      await child.run("wake");
      lifecycle(host, "C", "started", "T");
      const waking = await view(host);
      seen.push([
        "wake runs",
        stateOf(waking, "C"),
        within(card(waking, "C")?.startedAt, woken),
        statusOf(waking, "T"),
        bar(waking),
      ]);
      // The owner waits on the wake job: its snapshot counts the run time from the job's
      // registration and gives no settle time while it runs (`async/job-control.ts:222-231`).
      await host.main.call("w2", "wait");
      await host.main.result("w2", "wait", {
        jobs: [
          { durationMs: Date.now() - woken, id: "C", label: "C", status: "running", type: "task" },
        ],
        op: "wait",
      });
      await child.call("k2", "bash", { command: "date" });
      await child.result("k2", "bash");
      const ending = Date.now();
      await child.end();
      lifecycle(host, "C", "completed", "T");
      // The wake turn's run time is its own (`executor.ts:3715`), and the job's end comes with a
      // run time and no settle time (`session/async-job-delivery.ts:173-184`).
      await host.main.jobsEnded([deliveredTask("C", "completed", Date.now() - woken)]);
      const ended = await view(host);
      seen.push([
        "wake ended",
        stateOf(ended, "C"),
        within(card(ended, "C")?.endedAt, ending),
        statusOf(ended, "T"),
        bar(ended),
      ]);
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([
      ["first run ended", "completed", "completed", []],
      ["wake runs", "running", true, "in_progress", ["C"]],
      ["wake ended", "completed", true, "completed", []],
    ]);
  });

  // A subagent with an output schema that ends its turn without calling `yield` gets a reminder
  // inside the run its call began (`task/executor.ts:2736-2790`), sent through `session.prompt`
  // (`:2666-2697`) with no start frame and recorded as a synthetic developer message, which starts
  // no turn (`session/agent-session.ts:12916-12923`); each reminder turn ends with an `agent_end` of
  // its own (`:8850-8857`) before the run's one end frame.
  test("a yield reminder inside the run a child's call began keeps that one run: running from its session's start through the reminder, and ended at the reminder's end", async () => {
    const host = await omp("yield-reminder", "ses_lc_yield");
    const seen: unknown[] = [];
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["C"]);
      const child = await bind(host, "C");
      const header = child.file.createdAt;
      await child.run("prompt");
      await child.end();
      seen.push(["first turn ended", stateOf(await view(host), "C")]);
      await child.hook("before_agent_start", {
        prompt: "Call yield with your result.",
        reason: "prompt",
        systemPrompt: [],
      });
      await child.hook("agent_start");
      await child.message({
        attribution: "agent",
        content: [{ text: "Call yield with your result.", type: "text" }],
        role: "developer",
        synthetic: true,
      });
      await child.message({ content: [{ text: "Done.", type: "text" }], role: "assistant" });
      const reminding = await view(host);
      seen.push([
        "reminder",
        stateOf(reminding, "C"),
        card(reminding, "C")?.startedAt === header,
        statusOf(reminding, "T"),
      ]);
      const ending = Date.now();
      await child.end();
      lifecycle(host, "C", "completed", "T");
      const ended = await view(host);
      seen.push([
        "ended",
        stateOf(ended, "C"),
        card(ended, "C")?.startedAt === header,
        within(card(ended, "C")?.endedAt, ending),
      ]);
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([
      ["first turn ended", "completed"],
      ["reminder", "running", true, "in_progress"],
      ["ended", "completed", true, true],
    ]);
  });

  // The reminder turn is still the run the child's call began, which a move's cancel of the
  // child's job aborts, and that run's end reaps every job the child owns, its own subagents'
  // among them (`task/executor.ts:5413-5425`); only a later run's job, a wake's, is that run's
  // alone (`:3553-3582`). The session's frame lists the child's own subagent with its own.
  test("a move's cancel of a child's job during its yield reminder ends the subagent the reminder turn started, as it does those of the run the child's call began", async () => {
    const session = "ses_lc_yield_cut";
    const host = await omp("yield-reminder-cut", session);
    const seen: unknown[] = [];
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["C"]);
      const child = await bind(host, "C");
      await child.run("prompt");
      await child.end();
      await child.hook("before_agent_start", {
        prompt: "Call yield with your result.",
        reason: "prompt",
        systemPrompt: [],
      });
      await child.hook("agent_start");
      await child.message({
        attribution: "agent",
        content: [{ text: "Call yield with your result.", type: "text" }],
        role: "developer",
        synthetic: true,
      });
      await child.delegate("n1", ["G"]);
      lifecycleOn(child, "G", "started", "n1");
      const reminding = await view(host);
      seen.push([stateOf(reminding, "C"), stateOf(reminding, "G")]);
      await host.main.hook("session_before_switch", { reason: "new" });
      host.jobs.running.length = 0;
      host.current = "ses_lc_yield_cut_2";
      host.live = "ses_lc_yield_cut_2";
      await host.main.hook("session_switch", {
        previousSessionFile: host.fileOf(session),
        reason: "new",
      });
      await settle();
      const left = viewOf(published(session));
      seen.push([stateOf(left, "C"), stateOf(left, "G")]);
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([
      ["running", "running"],
      ["incomplete", "incomplete"],
    ]);
  });

  test("after a kill, a take-up ends the work a wake turn of an ended child started, which no session_exit ended", async () => {
    const host = await omp("wake-work-taken-up", "ses_lc_wake_work");
    const seen: unknown[] = [];
    try {
      // The killed process's records, ten minutes old: the session's, the child's own and its
      // wake turn's child's, none ended by a session_exit.
      let at = Date.now() - 600_000;
      const next = () => {
        at += 1_000;
        return at;
      };
      const session = host.journalOf(host.current);
      const message = (journal: Journal, body: Fields) =>
        journal.add({ message: { ...body, timestamp: next() }, type: "message" }, at);
      const call = (journal: Journal, toolCallId: string, toolName: string) => {
        message(journal, {
          content: [
            { arguments: {}, id: toolCallId, intent: toolName, name: toolName, type: "toolCall" },
          ],
          role: "assistant",
        });
        journal.add(
          {
            customType: "tool_execution_start",
            data: { startedAt: new Date(next()).toISOString(), toolCallId, toolName },
            type: "custom",
          },
          at
        );
      };
      const result = (journal: Journal, toolCallId: string, toolName: string, details: Fields) =>
        message(journal, {
          content: [],
          details,
          isError: false,
          role: "toolResult",
          toolCallId,
          toolName,
        });
      const ended = (journal: Journal, jobs: readonly Fields[]) =>
        journal.add(
          { content: "", customType: "async-result", details: { jobs }, type: "custom_message" },
          next()
        );
      const child = new Journal(
        "C-",
        path.join(host.fileOf(host.current).slice(0, -6), "C.jsonl"),
        "C-session"
      );
      const grandchild = new Journal(
        "G2-",
        path.join(child.file.slice(0, -6), "G2.jsonl"),
        "G2-session"
      );

      message(session, { content: "Delegate it", role: "user" });
      call(session, "T", "task");
      result(session, "T", "task", {
        async: { jobId: "C", state: "running", type: "task" },
        progress: [{ assignment: "Count", id: "C", status: "pending" }],
        results: [],
      });
      message(child, { content: "Count", role: "user" });
      call(child, "k1", "bash");
      result(child, "k1", "bash", {});
      ended(session, [deliveredTask("C", "completed", 3_000)]);
      call(session, "w1", "write");
      result(session, "w1", "write", {});
      // The wake turn: the child starts its own child in the background, and ends; the release
      // reaps nothing at a wake turn's end (`executor.ts:5417` reaps only at the end of the run
      // its `task` call began).
      message(child, { content: "Count again", role: "user" });
      call(child, "n2", "task");
      result(child, "n2", "task", {
        async: { jobId: "G2", state: "running", type: "task" },
        progress: [{ assignment: "Sleep", id: "G2", status: "pending" }],
        results: [],
      });
      message(grandchild, { content: "Sleep", role: "user" });
      call(grandchild, "g1", "bash");
      ended(session, [deliveredTask("C", "completed", 2_000)]);

      await host.main.hook("session_start");
      await replay(host);
      const taken = await viewUntil(
        host,
        "the grandchild read from the child's file",
        (read) => card(read, "G2") !== undefined
      );
      seen.push(
        stateOf(taken, "C"),
        stateOf(taken, "G2"),
        await pageCalls(host, taken, "C"),
        statusOf(taken, "T")
      );
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["completed", "incomplete", ["completed", "incomplete"], "completed"]);
  });

  /** S1 runs a background job and a child with its own job; `/resume` moves the host to S2, which
   *  cancels S1's own jobs first (`agent-session.ts:20304` -> `:5310-5323`, before
   *  `session_switch` at `:20309-20313`), and the child's cancelled job aborts its run
   *  (`executor.ts:1583-1594`), whose end comes with the host on S2, after S2's child starts
   *  where `lateEnd` says so; S2 runs a child of its own, `second`; the host comes back to S1
   *  after the list's retention, with S1's jobs no longer listed. `watched`: a viewer watches S1
   *  throughout, so S1's ring and facts are kept while S2 is served; else S1's ring, and its facts
   *  with it, go when the host leaves it. */
  async function awayAndBack(
    row: string,
    watched: boolean,
    options: { readonly second?: string; readonly lateEnd?: boolean } = {}
  ) {
    const { second = "C2", lateEnd = false } = options;
    const host = await omp(row, "ses_lc_s1");
    await host.main.hook("session_start");
    if (watched) await replay(host);
    await host.main.background("b1", "bg_1");
    host.jobs.running.push(bashJob("bg_1", "Main"));
    await spawn(host, "t1", ["C1"]);
    const first = await bind(host, "C1");
    await first.run("prompt");
    await first.background("k1", "bg_c1");
    if (watched) {
      await viewUntil(
        host,
        "the first child's file read",
        async (at) => (await pageCalls(host, at, "C1"))?.length === 1
      );
    }

    // Every record of S1 so far lies before the move's first hook, its cut.
    const quiet = Date.now();
    await until("a later millisecond", () => Date.now() > quiet);
    const cutFrom = Date.now();
    await host.main.hook("session_before_switch", {
      reason: "resume",
      targetSessionFile: host.fileOf("ses_lc_s2"),
    });
    const cut = { from: cutFrom, to: Date.now() };
    host.jobs.recent = host.jobs.running.map((job) => ({
      ...job,
      endTime: Date.now(),
      status: "cancelled",
    }));
    host.jobs.running = [];
    host.current = "ses_lc_s2";
    host.live = "ses_lc_s2";
    await host.main.hook("session_switch", {
      previousSessionFile: host.fileOf("ses_lc_s1"),
      reason: "resume",
    });
    // The release cancels S1's jobs between the two hooks (`session/agent-session.ts:20299-20303`,
    // then `session_switch` at `:20309-20313`); S1's ring, kept by a viewer, has their end by then.
    await settle();
    const atSwitch = statusOf(viewOf(published("ses_lc_s1")), "b1");
    let firstEnded = Date.now();
    const endFirst = async () => {
      firstEnded = Date.now();
      await first.end({ stopReason: "aborted" });
      lifecycle(host, "C1", "aborted", "t1");
    };
    if (!lateEnd) await endFirst();
    await replay(host);
    // The child's run starts by its start frame, which the task call's spawn sends.
    const secondStarted = Date.now();
    await spawn(host, "t2", [second]);
    const secondChild = await bind(host, second);
    await secondChild.run("prompt");
    await secondChild.call("k2", "bash", { command: "date" });
    if (lateEnd) await endFirst();
    const away = await view(host);

    host.jobs.recent = [];
    host.jobs.running = [];
    await host.main.hook("session_before_switch", {
      reason: "resume",
      targetSessionFile: host.fileOf("ses_lc_s1"),
    });
    host.current = "ses_lc_s1";
    host.live = "ses_lc_s1";
    await host.main.hook("session_switch", {
      previousSessionFile: host.fileOf("ses_lc_s2"),
      reason: "resume",
    });
    const back = await viewUntil(
      host,
      "S1's child read again",
      (read) => card(read, "C1") !== undefined
    );
    // What a viewer who watched S1 all along holds: every frame S1's subject carried.
    const live = liveView(host);
    return { atSwitch, away, back, cut, firstEnded, host, live, secondStarted };
  }

  // The switch's cancel cut the child's run, which neither completed nor failed on its own, so it
  // and its call end incomplete; so does the background job, which writes no result.
  test("back on a session after `/resume` away past the list's retention, the work the switch cancelled has ended incomplete by what this process saw: its background job, a child's run and that child's own job, live and in a fresh replay", async () => {
    const { atSwitch, back, host, live } = await awayAndBack("away-and-back", true);
    try {
      const shown = async (at: View) => [
        statusOf(at, "b1"),
        stateOf(at, "C1"),
        await pageCalls(host, at, "C1"),
        statusOf(at, "t1"),
        bar(at),
      ];
      expect({ atSwitch, live: await shown(live), replay: await shown(back) }).toEqual({
        atSwitch: "incomplete",
        live: ["incomplete", "incomplete", ["incomplete"], "incomplete", []],
        replay: ["incomplete", "incomplete", ["incomplete"], "incomplete", []],
      });
    } finally {
      await stop(host);
    }
  });

  // Back on S1, its child ends as work this process saw start, incomplete where the switch cut
  // it, at the end this process heard while S2 was served: its own agent_end where a viewer kept
  // S1's facts, and its end frame, kept with the session, where S1's ring and facts went. After
  // `/resume` the release gives S2's child no name S1's holds, one output manager naming both
  // (`task/output-manager.ts:43`, `:139-146`); two root sessions of one process have one each
  // (`sdk.ts:2851`, `:3199`), so their children can share a name, which the cases where S2's
  // child has S1's child's name, and starts before S1's ends, stand for.
  test.each([
    ["a viewer kept S1's facts", true, "C2"],
    ["S1's facts went with its ring", false, "C2"],
    [
      "a viewer kept S1's facts, and S2's child of the same name starts before S1's ends",
      true,
      "C1",
    ],
    [
      "S1's facts went with its ring, and S2's child of the same name starts before S1's ends",
      false,
      "C1",
    ],
  ] as const)(
    "two sessions in one process never mix: S1's child, whose end comes with the host on S2, lands in S1's work at that end, and S2's child in S2's, where %s",
    async (_name, watched, second) => {
      const { away, back, firstEnded, host, live, secondStarted } = await awayAndBack(
        `two-sessions-${watched}-${second}`,
        watched,
        { lateEnd: second === "C1", second }
      );
      try {
        expect({
          away: [
            away.subagents.map(({ id }) => id),
            stateOf(away, second),
            within(card(away, second)?.startedAt, secondStarted),
          ],
          back: [back.subagents.map(({ id }) => id), stateOf(back, "C1"), statusOf(back, "t1")],
          filed: within(card(back, "C1")?.endedAt, firstEnded),
          // What a viewer who watched S1 all along holds; none did where S1's ring went.
          ...(watched && { live: [stateOf(live, "C1"), statusOf(live, "t1")] }),
        }).toEqual({
          away: [[second], "running", true],
          back: [["C1"], "incomplete", "incomplete"],
          filed: true,
          ...(watched && { live: ["incomplete", "incomplete"] }),
        });
      } finally {
        await stop(host);
      }
    }
  );

  // No viewer keeps S1's ring while S2 is served, so back on S1 the take-up reads S1 again, its
  // background job no longer listed: that job ran in this process's earlier serving of S1, whose
  // records count for no earlier process, and the move's cut ended it.
  test("back on a session after `/resume` away past the list's retention, with no viewer, its background job ends at the switch's cut, never at its own start or at a record this process wrote before the cut", async () => {
    const { back, cut, host } = await awayAndBack("away-and-back-cut", false);
    try {
      expect([statusOf(back, "b1"), within(endOf(back, "b1"), cut.from, cut.to)]).toEqual([
        "incomplete",
        true,
      ]);
    } finally {
      await stop(host);
    }
  });

  test("a switch to a session another process ran after this process started, and crashed in, ends that session's work", async () => {
    const host = await omp("crashed-elsewhere", "ses_lc_here");
    const seen: unknown[] = [];
    try {
      await host.main.hook("session_start");
      await replay(host);
      // The other process wrote these after this process started, and wrote no session_exit.
      let at = Math.max(performance.timeOrigin, Date.now() - 2_000);
      const next = () => {
        at += 10;
        return at;
      };
      const other = host.journalOf("ses_lc_there");
      const child = new Journal(
        "C9-",
        path.join(host.fileOf("ses_lc_there").slice(0, -6), "C9.jsonl"),
        "C9-session"
      );
      const message = (journal: Journal, body: Fields) =>
        journal.add({ message: { ...body, timestamp: next() }, type: "message" }, at);
      const call = (journal: Journal, toolCallId: string, toolName: string, details: Fields) => {
        message(journal, {
          content: [
            { arguments: {}, id: toolCallId, intent: toolName, name: toolName, type: "toolCall" },
          ],
          role: "assistant",
        });
        journal.add(
          {
            customType: "tool_execution_start",
            data: { startedAt: new Date(next()).toISOString(), toolCallId, toolName },
            type: "custom",
          },
          at
        );
        message(journal, {
          content: [],
          details,
          isError: false,
          role: "toolResult",
          toolCallId,
          toolName,
        });
      };
      message(other, { content: "Build it", role: "user" });
      call(other, "b9", "bash", { async: { jobId: "bg_9", state: "running", type: "bash" } });
      call(other, "t9", "task", {
        async: { jobId: "C9", state: "running", type: "task" },
        progress: [{ assignment: "Sleep", id: "C9", status: "pending" }],
        results: [],
      });
      message(child, { content: "Sleep", role: "user" });
      call(child, "k9", "bash", { async: { jobId: "bg_k9", state: "running", type: "bash" } });

      await host.main.hook("session_before_switch", {
        reason: "resume",
        targetSessionFile: host.fileOf("ses_lc_there"),
      });
      host.current = "ses_lc_there";
      host.live = "ses_lc_there";
      await host.main.hook("session_switch", {
        previousSessionFile: host.fileOf("ses_lc_here"),
        reason: "resume",
      });
      // No frame or binding of this process reports C9, so only its own file's first record
      // gives it a start.
      const there = await viewUntil(
        host,
        "the child's file read",
        (read) => card(read, "C9")?.startedAt !== undefined
      );
      seen.push(
        statusOf(there, "b9"),
        stateOf(there, "C9"),
        await pageCalls(host, there, "C9"),
        bar(there)
      );
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["incomplete", "incomplete", ["incomplete"], []]);
  });

  test("a child's run its task call began ends at its agent_end, and with it its own background child and its own job, which leave the bar, the child's file no longer watched", async () => {
    const realWatch = sessionFile.watchChildSession;
    const watched = new Set<string>();
    const watch = spyOn(sessionFile, "watchChildSession").mockImplementation(
      (storage, file, changed) => {
        const unwatch = realWatch(storage, file, changed);
        watched.add(file);
        return () => {
          watched.delete(file);
          unwatch();
        };
      }
    );
    const host = await omp("child-run-end", "ses_lc_reap");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["C"]);
      const child = await bind(host, "C");
      await child.run("prompt");
      await child.delegate("n1", ["G"]);
      const grandchild = await bind(host, "G", { parent: child });
      await grandchild.run("prompt");
      await child.background("b1", "bg_c");
      await viewUntil(
        host,
        "the grandchild running and both calls on the child's page",
        async (read) =>
          stateOf(read, "G") === "running" && (await pageCalls(host, read, "C"))?.length === 2
      );
      await child.end();
      const ended = await view(host);
      seen = [
        stateOf(ended, "C"),
        stateOf(ended, "G"),
        await pageCalls(host, ended, "C"),
        bar(ended),
        watched.has(grandchild.file.file),
      ];
    } finally {
      await stop(host);
      watch.mockRestore();
    }
    expect(seen).toEqual(["completed", "incomplete", ["incomplete", "incomplete"], [], false]);
  });

  test("a child is polled only while no binding of this process reports it: the one its task call lists before it binds stops being polled as it binds, and a worker's never binds", async () => {
    const realWatch = sessionFile.watchChildSession;
    const watched = new Set<string>();
    const watch = spyOn(sessionFile, "watchChildSession").mockImplementation(
      (storage, file, changed) => {
        const unwatch = realWatch(storage, file, changed);
        watched.add(path.basename(file));
        return () => {
          watched.delete(path.basename(file));
          unwatch();
        };
      }
    );
    const host = await omp("polled", "ses_lc_polled");
    const seen: unknown[] = [];
    try {
      await host.main.hook("session_start");
      await replay(host);
      // The task call's progress lists both children before either binds; W runs in a worker.
      await spawn(host, "T", ["C", "W"]);
      await settle();
      seen.push([...watched].sort());
      const child = await bind(host, "C");
      await child.run("prompt");
      await settle();
      seen.push([...watched].sort());
    } finally {
      await stop(host);
      watch.mockRestore();
    }
    expect(seen).toEqual([["C.jsonl", "W.jsonl"], ["W.jsonl"]]);
  });

  test("a take-up at a fresh terminal's id heal, while a turn runs, leaves running a bash call the release backgrounds after it, and an inline child and its call", async () => {
    const host = await omp("heal", "ses_lc_heal", { lazy: true });
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      // The host mints the id after `session_start`; the turn starts before the heartbeat heals.
      host.live = "ses_lc_heal";
      await host.main.hook("agent_start");
      await host.main.call("b1", "bash", { command: "sleep 120" });
      await host.main.call("t1", "task", { tasks: ["K"] });
      const inline = await bind(host, "K");
      await inline.run("prompt");
      host.intervals[0]?.();
      await until("the healed session's control subject", () =>
        natsState.controls.has(agentStreamControlSubject("ses_lc_heal"))
      );
      await host.main.result("b1", "bash", {
        async: { jobId: "bg_1", state: "running", type: "bash" },
      });
      await host.main.update("t1", "task", {
        progress: [{ assignment: "Task K", id: "K", status: "running" }],
      });
      const healed = await view(host);
      seen = [statusOf(healed, "b1"), statusOf(healed, "t1"), stateOf(healed, "K")];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["in_progress", "in_progress", "running"]);
  });

  test("a background grandchild its parent's records name only as pending reads running once its own agent_start comes, started at its own session's header", async () => {
    const host = await omp("pending-grandchild", "ses_lc_nest");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["C"]);
      const child = await bind(host, "C");
      await child.run("prompt");
      await child.delegate("n1", ["G"]);
      await viewUntil(
        host,
        "the child's file read",
        async (at) => (await pageCalls(host, at, "C"))?.length === 1
      );
      const grandchild = await bind(host, "G", { parent: child });
      const header = grandchild.file.createdAt;
      // Its run starts before its own file holds a record.
      await grandchild.hook("before_agent_start", {
        prompt: "Task G",
        reason: "prompt",
        systemPrompt: [],
      });
      await grandchild.hook("agent_start");
      const running = await view(host);
      seen = [stateOf(running, "G"), card(running, "G")?.startedAt === header, bar(running)];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["running", true, ["C", "G"]]);
  });

  test("an ended child revived by a message runs again: the bar counts it, its card runs, a subagents frame goes out, its new calls show on its page as it runs, and it ends with the new end, live and in a fresh replay", async () => {
    const host = await omp("revived", "ses_lc_revive");
    const seen: unknown[] = [];
    try {
      await host.main.hook("session_start");
      await replay(host);
      const spawned = Date.now();
      await spawn(host, "T", ["C"]);
      const parked = await bind(host, "C");
      await parked.run("prompt");
      await parked.call("k1", "bash", { command: "date" });
      await parked.result("k1", "bash");
      await parked.end();
      lifecycle(host, "C", "completed", "T");
      await host.main.jobsEnded([deliveredTask("C", "completed", Date.now() - spawned)]);
      await parked.dispose();

      // A message to the parked child revives it: the release builds its session again, binds
      // the extension anew and replays `before_agent_start` with reason "revive"
      // (`subagent-session-options.ts:519-531`, `executor.ts:4284-4286`), then runs the wake turn
      // the message starts (`attachIrcWakeTurnMonitor`), whose start frame goes out.
      await host.main.call("w1", "write", { content: "Sleep 40", path: "agent://C" });
      await host.main.result("w1", "write");
      const revived = await bind(host, "C", { same: parked });
      await revived.run("revive");
      const before = published(host.current).length;
      const started = Date.now();
      await revived.run("wake");
      lifecycle(host, "C", "started", "T");
      await revived.message({ content: "Sleep 40", role: "user" });
      await revived.call("k2", "bash", { command: "sleep 40" });
      await settle();
      const sent = viewOf(published(host.current).slice(before));
      const running = await view(host);
      seen.push([
        "revived",
        stateOf(sent, "C"),
        bar(running),
        stateOf(running, "C"),
        within(card(running, "C")?.startedAt, started),
        await pageStatus(host, running, "C", "k2"),
      ]);

      await revived.result("k2", "bash");
      const ending = Date.now();
      await revived.end();
      lifecycle(host, "C", "completed", "T");
      await host.main.jobsEnded([deliveredTask("C", "completed", Date.now() - started)]);
      await settle();
      const live = liveView(host);
      const replayed = await view(host);
      for (const [name, at] of [
        ["live", live],
        ["replay", replayed],
      ] as const) {
        seen.push([name, stateOf(at, "C"), within(card(at, "C")?.endedAt, ending), bar(at)]);
      }
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([
      ["revived", "running", ["C"], "running", true, "in_progress"],
      ["live", "completed", true, []],
      ["replay", "completed", true, []],
    ]);
  });

  test("a child woken while its own child runs ends once, at the end of the run its task call began, its first stop a pause", async () => {
    const host = await omp("paused", "ses_lc_pause");
    const seen: unknown[] = [];
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["C"]);
      const childStarted = Date.now();
      const child = await bind(host, "C");
      await child.run("prompt");
      await child.delegate("n1", ["G"]);
      const grandchildStarted = Date.now();
      const grandchild = await bind(host, "G", { parent: child });
      await grandchild.run("prompt");
      await grandchild.call("g1", "bash", { command: "sleep 150" });
      // The child's first stop waits on its background child (`agent-session.ts:8834-8840`).
      await child.end({ awaitingAsyncWork: true, willContinue: true });
      const paused = await viewUntil(
        host,
        "the grandchild running",
        (read) => stateOf(read, "G") === "running"
      );
      seen.push(["paused", stateOf(paused, "C"), stateOf(paused, "G"), bar(paused)]);

      await grandchild.result("g1", "bash");
      await grandchild.end();
      await child.jobsEnded([deliveredTask("G", "completed", Date.now() - grandchildStarted)]);
      // The background result wakes the child within the same run.
      await child.run("wake");
      const afterGrandchild = await viewUntil(
        host,
        "the grandchild's end read",
        (read) => stateOf(read, "G") === "completed"
      );
      seen.push(["grandchild ended", stateOf(afterGrandchild, "C"), bar(afterGrandchild)]);
      const ending = Date.now();
      await child.end();
      lifecycle(host, "C", "completed", "T");
      // One result for the whole run, its run time counted from the child's start.
      await host.main.jobsEnded([deliveredTask("C", "completed", Date.now() - childStarted)]);
      const ended = await view(host);
      seen.push([
        "ended",
        stateOf(ended, "C"),
        within(card(ended, "C")?.endedAt, ending),
        statusOf(ended, "T"),
        bar(ended),
      ]);
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([
      ["paused", "running", "running", ["C", "G"]],
      ["grandchild ended", "running", ["C"]],
      ["ended", "completed", true, "completed", []],
    ]);
  });

  test("a worker-thread child runs and ends by its lifecycle frames, from when its session was made, its own calls show on its page as it runs, its child runs from its file, and at its end the release's reaping rule ends that child", async () => {
    const host = await omp("worker-child", "ses_lc_worker");
    const seen: unknown[] = [];
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["W"], false);
      const worker = workerFile(host, "W");
      // The worker made the child's session, its file's first record, a moment before the frame.
      const made = Date.now() - 1_000;
      worker.add(
        { message: { content: "Task W", role: "user", timestamp: made }, type: "message" },
        made
      );
      lifecycle(host, "W", "started", "T");
      recordCall(worker, "k1", "bash");
      recordCall(worker, "n1", "task", {
        async: { jobId: "W.G", state: "running", type: "task" },
        progress: [{ assignment: "Sleep", id: "W.G", status: "pending" }],
        results: [],
      });
      const grandchild = new Journal(
        "WG-",
        path.join(worker.file.slice(0, -6), "W.G.jsonl"),
        "W.G-session"
      );
      grandchild.add({
        message: { content: "Sleep", role: "user", timestamp: Date.now() },
        type: "message",
      });
      recordCall(grandchild, "g1", "bash");
      const running = await viewUntil(
        host,
        "the worker child's own child running",
        (read) => stateOf(read, "W.G") === "running"
      );
      seen.push([
        "running",
        stateOf(running, "W"),
        card(running, "W")?.startedAt === made,
        await pageStatus(host, running, "W", "k1"),
        bar(running),
      ]);

      const ending = Date.now();
      lifecycle(host, "W", "completed", "T");
      const ended = await view(host);
      seen.push([
        "ended",
        stateOf(ended, "W"),
        within(card(ended, "W")?.endedAt, ending),
        stateOf(ended, "W.G"),
        bar(ended),
      ]);
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([
      ["running", "running", true, "in_progress", ["W", "W.G"]],
      ["ended", "completed", true, "incomplete", []],
    ]);
  });

  test("the ninth run in flight, the first the release places in a worker, shows as the other eight do: running from its start, its calls on its page, ended at its end", async () => {
    const host = await omp("ninth-run", "ses_lc_ninth");
    const seen: unknown[] = [];
    try {
      await host.main.hook("session_start");
      await replay(host);
      const ids = ["C1", "C2", "C3", "C4", "C5", "C6", "C7", "C8"];
      await spawn(host, "T", [...ids, "W9"], false);
      const starts = new Map<string, number>();
      const children: Child[] = [];
      for (const id of ids) {
        starts.set(id, Date.now());
        const child = await bind(host, id);
        lifecycle(host, id, "started", "T");
        await child.run("prompt");
        await child.call(`k-${id}`, "bash", { command: "sleep 60" });
        children.push(child);
      }
      // The release's pool places the ninth run in flight in a worker (`subagent-worker.ts:54-75`).
      const worker = workerFile(host, "W9");
      const made = Date.now() - 1_000;
      worker.add(
        { message: { content: "Task W9", role: "user", timestamp: made }, type: "message" },
        made
      );
      starts.set("W9", made);
      lifecycle(host, "W9", "started", "T");
      recordCall(worker, "k-W9", "bash");
      const shape = async (at: View, id: string) => [
        stateOf(at, id),
        within(card(at, id)?.startedAt, starts.get(id) ?? Number.POSITIVE_INFINITY),
        await pageCalls(host, at, id),
      ];
      const running = await viewUntil(host, "every child's own call on its page", async (read) => {
        for (const id of [...ids, "W9"]) {
          if ((await pageCalls(host, read, id))?.length !== 1) return false;
        }
        return true;
      });
      seen.push([
        "running W9",
        ...(await shape(running, "W9")),
        await pageStatus(host, running, "W9", "k-W9"),
      ]);
      seen.push([
        "running C1",
        ...(await shape(running, "C1")),
        await pageStatus(host, running, "C1", "k-C1"),
      ]);

      const ends = new Map<string, number>();
      for (const child of children) {
        await child.result(`k-${child.id}`, "bash");
        ends.set(child.id, Date.now());
        await child.end();
        lifecycle(host, child.id, "completed", "T");
      }
      worker.add({
        message: {
          content: [],
          details: {},
          isError: false,
          role: "toolResult",
          timestamp: Date.now(),
          toolCallId: "k-W9",
          toolName: "bash",
        },
        type: "message",
      });
      ends.set("W9", Date.now());
      lifecycle(host, "W9", "completed", "T");
      const ended = await view(host);
      const endShape = (id: string) => [
        stateOf(ended, id),
        within(card(ended, id)?.endedAt, ends.get(id) ?? 0),
      ];
      seen.push(
        ["ended W9", ...endShape("W9")],
        ["ended C1", ...endShape("C1")],
        ["bar", bar(ended)]
      );
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([
      ["running W9", "running", true, ["in_progress"], "in_progress"],
      ["running C1", "running", true, ["in_progress"], "in_progress"],
      ["ended W9", "completed", true],
      ["ended C1", "completed", true],
      ["bar", []],
    ]);
  });

  // A worker drops a frame it cannot copy across the thread boundary (`runtime-remote.ts:191-196`),
  // and a listener added while the presence push is in flight misses the frames sent meanwhile
  // (`:153-155`). The view then reads the files: the child starts at its own file's first record,
  // and a dropped end frame leaves its end to the parent's record of the job's end, at that
  // record's time, the reaping rule ending the child's own work there. No run time dates either.
  test.each([
    ["its start frame dropped", { started: false, completed: true }],
    ["both its frames dropped", { started: false, completed: false }],
  ] as const)(
    "a worker child with %s starts at its own file's first record and ends at the frame or the parent's record of its end",
    async (_name, delivered) => {
      const host = await omp(`dropped-${delivered.completed}`, "ses_lc_dropped");
      let seen: unknown;
      let expected: unknown;
      try {
        await host.main.hook("session_start");
        await replay(host);
        await spawn(host, "T", ["W"], false);
        const worker = workerFile(host, "W");
        const opened = worker.add({
          message: { content: "Task W", role: "user", timestamp: Date.now() },
          type: "message",
        });
        if (delivered.started) lifecycle(host, "W", "started", "T");
        recordCall(worker, "n1", "task", {
          async: { jobId: "W.G", state: "running", type: "task" },
          progress: [{ assignment: "Sleep", id: "W.G", status: "pending" }],
          results: [],
        });
        const grandchild = new Journal(
          "WG-",
          path.join(worker.file.slice(0, -6), "W.G.jsonl"),
          "W.G-session"
        );
        grandchild.add({
          message: { content: "Sleep", role: "user", timestamp: Date.now() },
          type: "message",
        });
        await viewUntil(
          host,
          "the worker child's own child running",
          (at) => stateOf(at, "W.G") === "running"
        );
        const ending = Date.now();
        if (delivered.completed) lifecycle(host, "W", "completed", "T");
        // The job ran from its registration, before the child's first record: its run time
        // counted from the child's start would end it later than the record.
        const record = await host.main.jobsEnded([
          deliveredTask(
            "W",
            "completed",
            Date.now() - Date.parse(String(opened.timestamp)) + 5_000
          ),
        ]);
        const ended = await view(host);
        seen = [
          card(ended, "W")?.startedAt,
          delivered.completed
            ? within(card(ended, "W")?.endedAt, ending, Date.parse(String(record.timestamp)))
            : card(ended, "W")?.endedAt,
          stateOf(ended, "W"),
          stateOf(ended, "W.G"),
        ];
        expected = [
          Date.parse(String(opened.timestamp)),
          delivered.completed ? true : Date.parse(String(record.timestamp)),
          "completed",
          "incomplete",
        ];
      } finally {
        await stop(host);
      }
      expect(seen).toEqual(expected);
    }
  );

  test("a ring pruned and made again before the first pass of a serving takes the session up and leaves that serving's live work running", async () => {
    const gate = Promise.withResolvers<void>();
    const open = () => gate.resolve();
    const host = await omp("pruned", "ses_lc_pruned");
    let seen: unknown;
    try {
      // The first pass waits on its connection, before it opens the control subject.
      natsState.heldConnect = gate.promise;
      const starting = host.main.hook("session_start");
      await settle();
      const beforePass = natsState.controls.has(agentStreamControlSubject("ses_lc_pruned"));
      await host.main.hook("agent_start");
      await host.main.call("b1", "bash", { command: "sleep 120" });
      await host.main.call("t1", "task", { tasks: ["K"] });
      const inline = await bind(host, "K");
      await inline.run("prompt");
      await host.main.update("t1", "task", {
        progress: [{ assignment: "Task K", id: "K", status: "running" }],
      });
      // A message the host records under another session prunes this session's ring, which no
      // viewer watches; this session's next message makes it again and takes the session up.
      const other: SessionContext = {
        ...host.context,
        sessionManager: { ...host.context.sessionManager, getSessionId: () => "ses_lc_other" },
      };
      await host.fixture.handlers.get("message_start")?.(
        {
          message: {
            content: [{ text: "Elsewhere", type: "text" }],
            role: "assistant",
            timestamp: Date.now(),
          },
        },
        other
      );
      await host.main.message({ content: [{ text: "Waiting", type: "text" }], role: "assistant" });
      // The release backgrounds the bash call after the take-up; the child sends no progress
      // between the take-up and the viewer's replay.
      await host.main.result("b1", "bash", {
        async: { jobId: "bg_1", state: "running", type: "bash" },
      });
      open();
      await starting;
      const after = await view(host);
      seen = [beforePass, statusOf(after, "b1"), statusOf(after, "t1"), stateOf(after, "K")];
    } finally {
      open();
      await stop(host);
    }
    expect(seen).toEqual([false, "in_progress", "in_progress", "running"]);
  });

  test("a child whose agent_start this process saw starts at its own session's header and ends at its own agent_end, whatever its file's records and its parent's records say", async () => {
    const host = await omp("one-source", "ses_lc_source");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["C"], false);
      const child = await bind(host, "C");
      // The child's file opens a moment before its run starts.
      await child.message({ content: "Task C", role: "user" }, Date.now() - 1_000);
      await child.hook("before_agent_start", {
        prompt: "Task C",
        reason: "prompt",
        systemPrompt: [],
      });
      await child.hook("agent_start");
      await child.call("k1", "bash", { command: "date" });
      await child.result("k1", "bash");
      const ending = Date.now();
      await child.end();
      const ended = Date.now();
      // The job settles after the run's `agent_end` (`finalizeRunResult`, `task/executor.ts:3065`),
      // so a `wait` in between still lists it running.
      await host.main.call("w1", "wait");
      await host.main.result("w1", "wait", {
        jobs: [{ durationMs: 5, id: "C", label: "C", status: "running", type: "task" }],
        op: "wait",
      });
      // The parent's record of the job's end, its run time counted from the job's registration.
      await host.main.jobsEnded([deliveredTask("C", "completed", 1)]);
      const after = await view(host);
      seen = [
        card(after, "C")?.startedAt === child.file.createdAt,
        within(card(after, "C")?.endedAt, ending, ended),
        stateOf(after, "C"),
      ];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([true, true, "completed"]);
  });

  // While S2 is served, no viewer holding S1, S1's ring goes and its facts with it: back on S1
  // the facts of its earlier serving are gone, and a child's end that came meanwhile adds none.
  test("the module-level record of facts holds only the served session's: through S1, S2, S3 and back to S1, with subagents in each, a child forgotten past the limit, and nothing after the session's stop", async () => {
    const host = await omp("bounded", "ses_lc_churn_1");
    const seen: unknown[] = [];
    const record = () => host.module.ompLiveRecordForTests?.() ?? "no module-level record of facts";
    const serve = async (session: string, reason: "new" | "resume", child: string) => {
      await host.main.hook("session_before_switch", { reason });
      host.current = session;
      host.live = session;
      await host.main.hook("session_switch", { previousSessionFile: undefined, reason });
      await spawn(host, `t-${child}`, [child]);
      const bound = await bind(host, child);
      await bound.run("prompt");
      return bound;
    };
    try {
      await host.main.hook("session_start");
      await spawn(host, "t-A1", ["A1"]);
      const first = await bind(host, "A1");
      await first.run("prompt");
      seen.push(["S1", record()]);
      await serve("ses_lc_churn_2", "new", "A2");
      // S1's cancelled child ends with the host on S2.
      await first.end({ stopReason: "aborted" });
      seen.push(["S2", record()]);
      await serve("ses_lc_churn_3", "new", "A3");
      seen.push(["S3", record()]);
      await serve("ses_lc_churn_1", "resume", "B1");
      seen.push(["back on S1", record()]);
      const limit = AGENT_STREAM_TOOL_LIMITS.subagents;
      const many = Array.from({ length: limit + 3 }, (_, index) => `M${index}`);
      await spawn(host, "TM", many);
      for (const id of many) {
        const child = await bind(host, id);
        await child.run("prompt");
        await child.end();
        lifecycle(host, id, "completed", "TM");
      }
      const full = host.module.ompLiveRecordForTests?.();
      seen.push([
        "past the limit",
        full === undefined ? "no module-level record of facts" : full.sessions,
        full !== undefined && full.agents.length <= limit,
      ]);
      await stop(host);
      seen.push(["stopped", record()]);
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([
      ["S1", { agents: ["ses_lc_churn_1:A1"], kept: [], sessions: ["ses_lc_churn_1"] }],
      [
        "S2",
        {
          agents: ["ses_lc_churn_2:A2"],
          kept: ["ses_lc_churn_1"],
          sessions: ["ses_lc_churn_2"],
        },
      ],
      [
        "S3",
        {
          agents: ["ses_lc_churn_3:A3"],
          kept: ["ses_lc_churn_1", "ses_lc_churn_2"],
          sessions: ["ses_lc_churn_3"],
        },
      ],
      [
        "back on S1",
        {
          agents: ["ses_lc_churn_1:B1"],
          kept: ["ses_lc_churn_1", "ses_lc_churn_2", "ses_lc_churn_3"],
          sessions: ["ses_lc_churn_1"],
        },
      ],
      ["past the limit", ["ses_lc_churn_1"], true],
      ["stopped", { agents: [], kept: [], sessions: [] }],
    ]);
  });

  test("one rule at every depth: a child, its child and that child's child each run from their own agent_start and end at their own agent_end, and a grandchild's end reaps its own background child", async () => {
    const host = await omp("depth-three", "ses_lc_depth");
    const seen: unknown[] = [];
    try {
      await host.main.hook("session_start");
      await replay(host);
      // The child's run starts by its start frame, which the task call's spawn sends.
      const starts = new Map<string, number>([["C", Date.now()]]);
      await spawn(host, "T", ["C"]);
      const run = async (child: Child) => {
        if (!starts.has(child.id)) starts.set(child.id, Date.now());
        await child.run("prompt");
      };
      const child = await bind(host, "C");
      await run(child);
      await child.delegate("n1", ["G"]);
      // Each nested run opens at its start frame, which goes on its spawner's bus before the
      // subagent binds (`task/executor.ts:5122-5135`, `sdk.ts:3006`).
      starts.set("G", Date.now());
      lifecycleOn(child, "G", "started", "n1");
      const grandchild = await bind(host, "G", { parent: child });
      await run(grandchild);
      await grandchild.delegate("m1", ["H", "H2"]);
      starts.set("H", Date.now());
      lifecycleOn(grandchild, "H", "started", "m1");
      starts.set("H2", Date.now());
      lifecycleOn(grandchild, "H2", "started", "m1");
      const great = await bind(host, "H", { parent: grandchild });
      await run(great);
      await great.call("h1", "bash", { command: "date" });
      const other = await bind(host, "H2", { parent: grandchild });
      await run(other);
      await other.background("h2", "bg_h2");
      const started = (at: View) =>
        ["C", "G", "H", "H2"].map((id) => [
          id,
          stateOf(at, id),
          within(card(at, id)?.startedAt, starts.get(id) ?? Number.POSITIVE_INFINITY),
        ]);
      const running = await viewUntil(
        host,
        "each level's file read",
        async (read) =>
          (await pageCalls(host, read, "G"))?.length === 1 &&
          (await pageCalls(host, read, "H"))?.length === 1
      );
      seen.push(["running", started(running), bar(running)]);

      const ends = new Map<string, number>();
      const end = async (each: Child) => {
        ends.set(each.id, Date.now());
        await each.end();
      };
      await great.result("h1", "bash");
      await end(great);
      await grandchild.call("g1", "bash", { command: "date" });
      await grandchild.result("g1", "bash");
      await end(grandchild);
      const ended = (at: View, id: string) => [
        id,
        stateOf(at, id),
        within(card(at, id)?.endedAt, ends.get(id) ?? Number.POSITIVE_INFINITY),
      ];
      const afterGrandchild = await view(host);
      seen.push([
        "grandchild ended",
        ended(afterGrandchild, "H"),
        ended(afterGrandchild, "G"),
        stateOf(afterGrandchild, "H2"),
        bar(afterGrandchild),
      ]);
      await end(child);
      const afterChild = await view(host);
      seen.push([
        "child ended",
        ended(afterChild, "C"),
        statusOf(afterChild, "T"),
        bar(afterChild),
      ]);
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([
      [
        "running",
        [
          ["C", "running", true],
          ["G", "running", true],
          ["H", "running", true],
          ["H2", "running", true],
        ],
        ["C", "G", "H", "H2"],
      ],
      ["grandchild ended", ["H", "completed", true], ["G", "completed", true], "incomplete", ["C"]],
      ["child ended", ["C", "completed", true], "completed", []],
    ]);
  });

  test("a foreground task call's child runs on after the parent's turn is aborted, until its own agent_end", async () => {
    const host = await omp("foreground-abort", "ses_lc_abort");
    const seen: unknown[] = [];
    try {
      await host.main.hook("session_start");
      await replay(host);
      await host.main.hook("agent_start");
      await host.main.call("T", "task", { tasks: ["K"] });
      await host.main.update("T", "task", {
        progress: [{ assignment: "Task K", id: "K", status: "running" }],
      });
      const child = await bind(host, "K");
      await child.run("prompt");
      await child.call("k1", "bash", { command: "sleep 30" });
      // A person aborts the parent's turn; the release lets the child go on.
      await host.main.hook("agent_end", {
        messages: [{ content: [], role: "assistant", stopReason: "aborted" }],
      });
      const aborted = await view(host);
      seen.push(["parent aborted", stateOf(aborted, "K"), bar(aborted)]);
      await child.result("k1", "bash");
      await child.call("k2", "bash", { command: "date" });
      await child.result("k2", "bash");
      const ending = Date.now();
      await child.end();
      const ended = await view(host);
      seen.push([
        "child ended",
        stateOf(ended, "K"),
        within(card(ended, "K")?.endedAt, ending),
        bar(ended),
      ]);
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([
      ["parent aborted", "running", ["K"]],
      ["child ended", "completed", true, []],
    ]);
  });

  test("a subagent's own binding records its facts and publishes nothing of its own: no stream, ring, registration or card, and its run starts at its own session's header", async () => {
    const registered: string[] = [];
    const host = await omp("sub-binding", "ses_lc_sub", {
      fetch: async (input, init) => {
        const body =
          typeof init?.body === "string" ? (JSON.parse(init.body) as { session_id?: string }) : {};
        if (body.session_id !== undefined) registered.push(body.session_id);
        return responseWithRegistration(input, init, []);
      },
    });
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["C"], false);
      const child = await bind(host, "C");
      const header = child.file.createdAt ?? 0;
      // Its run starts a millisecond after the release made its session, so its `agent_start`
      // and its session's header give two times.
      await until("a later millisecond", () => Date.now() > header);
      await child.run("prompt");
      await child.call("k1", "bash", { command: "date" });
      await child.result("k1", "bash");
      const running = await view(host);
      await child.end();
      await child.hook("session_shutdown");
      seen = [
        stateOf(running, "C"),
        card(running, "C")?.startedAt === header,
        natsState.controls.has(agentStreamControlSubject("C-session")),
        published("C-session").length,
        registered.includes("C-session"),
        running.subagents.map(({ id }) => id),
      ];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["running", true, false, 0, false, ["C"]]);
  });

  test("a lifecycle frame that is unknown or partial changes nothing, and a whole one starts its child", async () => {
    const host = await omp("partial-frames", "ses_lc_frames");
    const seen: unknown[] = [];
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["W"], false);
      const at = (label: string, read: View) => [
        label,
        read.subagents.map(({ id, state }) => [id, state]),
      ];
      seen.push(at("named", await view(host)));
      // The release's frame carries no time of its own (`SubagentLifecyclePayload`); these lack
      // the rest.
      for (const [label, payload] of [
        ["no frame", null],
        ["a string", "started"],
        ["no id", { parentToolCallId: "T", status: "started" }],
        ["an id that is no string", { id: 7, parentToolCallId: "T", status: "started" }],
        ["an unknown phase", { id: "W", parentToolCallId: "T", status: "begun" }],
        ["no phase", { id: "W", parentToolCallId: "T" }],
        ["a child the session never named", { id: "X", parentToolCallId: "T", status: "started" }],
      ] as const) {
        host.fixture.pi.events.emit(LIFECYCLE, payload);
        seen.push(at(label, await view(host)));
      }
      lifecycle(host, "W", "started", "T");
      seen.push(at("whole", await view(host)));
    } finally {
      await stop(host);
    }
    const pending = [["W", "pending"]];
    expect(seen).toEqual([
      ["named", pending],
      ["no frame", pending],
      ["a string", pending],
      ["no id", pending],
      ["an id that is no string", pending],
      ["an unknown phase", pending],
      ["no phase", pending],
      ["a child the session never named", pending],
      ["whole", [["W", "running"]]],
    ]);
  });
});

describe("Oh My Pi's subagents, from each binding's events and the session's own storage", () => {
  /** The records an earlier process of the session the host is on wrote at `at`: its `task` call
   *  `T` starting each of `ids` in the background, and each child's own session beside it. */
  function earlierTask(host: Host, ids: readonly string[], at: number): Map<string, Journal> {
    const journal = host.journalOf(host.current);
    const progress = ids.map((id, index) => ({
      assignment: `Task ${id}`,
      id,
      index,
      status: "running",
    }));
    const intent = "Running task";
    journal.add(
      {
        message: {
          content: [{ arguments: { tasks: ids }, id: "T", intent, name: "task", type: "toolCall" }],
          role: "assistant",
          stopReason: "toolUse",
          timestamp: at,
        },
        type: "message",
      },
      at
    );
    journal.add(
      {
        customType: "tool_execution_start",
        data: { intent, startedAt: new Date(at).toISOString(), toolCallId: "T", toolName: "task" },
        type: "custom",
      },
      at
    );
    journal.add(
      {
        message: {
          content: [],
          details: { async: { jobId: ids[0], state: "running", type: "task" }, progress },
          isError: false,
          role: "toolResult",
          timestamp: at + 1,
          toolCallId: "T",
          toolName: "task",
        },
        type: "message",
      },
      at + 1
    );
    const stem = host.fileOf(host.current).slice(0, -".jsonl".length);
    return new Map(
      ids.map((id) => [
        id,
        new Journal(`${id}-`, path.join(stem, `${id}.jsonl`), `${id}-session`, host.write),
      ])
    );
  }

  /** The `async-result` message an earlier process wrote at `at` (`async-job-delivery.ts:191-200`). */
  function earlierEnd(host: Host, jobs: readonly Fields[], at: number): void {
    host.journalOf(host.current).add(
      {
        content: "Background jobs ended.",
        customType: "async-result",
        details: { jobs, meta: { source: { type: "report", value: "background job delivery" } } },
        display: true,
        type: "custom_message",
      },
      at
    );
  }

  /** A message of `role` written at `at` in `journal`. */
  function written(journal: Journal, role: string, content: unknown, at: number): void {
    journal.add(
      { message: { content, role, stopReason: "stop", timestamp: at }, type: "message" },
      at
    );
  }

  test("a grandchild's run its parent's task call began starts at its frame on the parent's bus, before it binds; its calls come from its own binding, never its stored session; its end reaps its own job", async () => {
    const storage = new RowSessionStorage();
    const host = await omp("grandchild-first", "ses_lc_gfirst", { storage });
    const seen: unknown[] = [];
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["C"]);
      const child = await bind(host, "C");
      await child.run("prompt");
      await child.call("t2", "task", { tasks: ["G"] });
      // The launch sends the run's start as it makes G's session, before G's own binding
      // (`task/executor.ts:5122-5135`, `task/subagent-session-options.ts:479-526`).
      lifecycleOn(child, "G", "started", "t2");
      await child.update("t2", "task", {
        progress: [{ assignment: "Task G", id: "G", index: 0, status: "running" }],
      });
      const grandchild = await bind(host, "G", { parent: child, unstored: true });
      await grandchild.run("prompt");
      await grandchild.background("g1", "bg_g");
      const running = await viewUntil(
        host,
        "G's own call on its page",
        async (at) => (await pageCalls(host, at, "G"))?.length === 1
      );
      seen.push(["running", stateOf(running, "G"), await pageCalls(host, running, "G")]);
      await grandchild.end();
      lifecycleOn(child, "G", "completed", "t2");
      const ended = await view(host);
      const stored = [...storage.rows.keys()].filter((key) => key.endsWith("/G.jsonl"));
      seen.push(["ended", stateOf(ended, "G"), await pageCalls(host, ended, "G"), stored]);
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([
      ["running", "running", ["in_progress"]],
      ["ended", "completed", ["incomplete"], []],
    ]);
  });

  test("a heal that moves the running session to a new id keeps the work this process saw start: the turn's inline child, its call and a backgrounded bash call no list names; that child and its own child, bound before the move, go on reporting after it", async () => {
    const host = await omp("moved", "ses_lc_moved_a");
    const seen: unknown[] = [];
    try {
      await host.main.hook("session_start");
      await replay(host);
      await host.main.hook("agent_start");
      await host.main.call("t1", "task", { tasks: ["K"] });
      await host.main.update("t1", "task", {
        progress: [{ assignment: "Task K", id: "K", index: 0, status: "running" }],
      });
      const inline = await bind(host, "K");
      await inline.run("prompt");
      await inline.call("k1", "task", { tasks: ["G"] });
      lifecycleOn(inline, "G", "started", "k1");
      await inline.update("k1", "task", {
        progress: [{ assignment: "Task G", id: "G", index: 0, status: "running" }],
      });
      const grandchild = await bind(host, "G", { parent: inline });
      await grandchild.run("prompt");
      await host.main.background("b1", "bg_1");
      // Another process takes the session's file: the release moves the conversation to a new id
      // and no event says so (`session/session-manager.ts:3879-3925`).
      const moved = host.journalOf("ses_lc_moved_b");
      for (const entry of host.journalOf("ses_lc_moved_a").entries) moved.entries.push(entry);
      host.current = "ses_lc_moved_b";
      host.live = "ses_lc_moved_b";
      host.intervals[0]?.();
      await until("the moved session's control subject", () =>
        natsState.controls.has(agentStreamControlSubject("ses_lc_moved_b"))
      );
      const after = await view(host);
      seen.push([stateOf(after, "K"), statusOf(after, "t1"), statusOf(after, "b1")]);

      await inline.call("k2", "bash", { command: "date" });
      await settle();
      seen.push(await pageCalls(host, await view(host), "K"));
      await inline.result("k2", "bash");
      await grandchild.end();
      lifecycleOn(inline, "G", "completed", "k1");
      await inline.result("k1", "task", {
        progress: [{ assignment: "Task G", id: "G", index: 0, status: "completed" }],
        results: [],
      });
      const ending = Date.now();
      await inline.end();
      const settled = Date.now();
      await until("a time after K's agent_end", () => Date.now() > settled);
      lifecycle(host, "K", "completed", "t1");
      const ended = await view(host);
      seen.push([
        stateOf(ended, "G"),
        stateOf(ended, "K"),
        within(card(ended, "K")?.endedAt, ending, settled),
        await pageCalls(host, ended, "K"),
      ]);
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([
      ["running", "in_progress", "in_progress"],
      ["in_progress", "in_progress"],
      ["completed", "completed", true, ["completed", "completed"]],
    ]);
  });

  test("a subagent the release disposes after its end keeps its calls on its page, and its own child's card, read from the session's storage", async () => {
    const host = await omp("disposed", "ses_lc_disposed");
    const seen: unknown[] = [];
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["C"]);
      const child = await bind(host, "C");
      await child.run("prompt");
      await child.call("c1", "bash", { command: "date" });
      await child.result("c1", "bash");
      await child.call("c2", "task", { tasks: ["G"] });
      lifecycleOn(child, "G", "started", "c2");
      await child.update("c2", "task", {
        progress: [{ assignment: "Task G", id: "G", index: 0, status: "running" }],
      });
      const grandchild = await bind(host, "G", { parent: child });
      await grandchild.run("prompt");
      await grandchild.end();
      lifecycleOn(child, "G", "completed", "c2");
      await child.result("c2", "task", {
        progress: [{ assignment: "Task G", id: "G", index: 0, status: "completed" }],
        results: [],
      });
      await child.end();
      lifecycle(host, "C", "completed", "T");
      const shown = async (at: View) => [
        stateOf(at, "C"),
        await pageCalls(host, at, "C"),
        stateOf(at, "G"),
      ];
      seen.push(await shown(await view(host)));
      // The run's cleanup disposes each subagent's session (`task/executor.ts:3856-3871`).
      await grandchild.dispose();
      await child.dispose();
      const disposed = await view(host);
      seen.push([...(await shown(disposed)), await pageStatus(host, disposed, "C", "c1")]);
      seen.push(await shown(await view(host)));
    } finally {
      await stop(host);
    }
    const ended = ["completed", ["completed", "completed"], "completed"];
    expect(seen).toEqual([ended, [...ended, "completed"], ended]);
  });

  test("a child's call whose result the host appends only after a queued write reads completed, live, from the result's message_end, with no later hook of the child", async () => {
    const host = await omp("result-heard", "ses_lc_heard");
    const seen: unknown[] = [];
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["C"]);
      const child = await bind(host, "C");
      await child.run("prompt");
      await child.call("c1", "bash", { command: "date" });
      await settle();
      seen.push(await pageCalls(host, liveView(host), "C"));
      const held = await child.resultHeld("c1", "bash", "Sat Dec 19");
      // The write waits behind the session's earlier writes, each a transaction under SQL storage
      // (`session/agent-session.ts:6530-6549`, `:6680-6690`), past many turns of the event loop.
      await settle();
      const live = liveView(host);
      seen.push(await pageCalls(host, live, "C"), await pageStatus(host, live, "C", "c1"));
      held.append();
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([["in_progress"], ["completed"], "completed"]);
  });

  test("a read of a child's branch that comes between its call's result message_end and the host's append leaves the call completed, and its page shows the result's output once the append lands", async () => {
    const host = await omp("result-between", "ses_lc_between");
    const seen: unknown[] = [];
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["C"]);
      const child = await bind(host, "C");
      await child.run("prompt");
      await child.call("c1", "bash", { command: "date" });
      const held = await child.resultHeld("c1", "bash", "Sat Dec 19");
      // The child's next call has its branch read before the host appended c1's result.
      await child.call("c2", "bash", { command: "sleep 60" });
      await settle();
      const before = liveView(host);
      const pageBefore = await pageOf(host, before, "C");
      seen.push([
        pageBefore && callStatuses(pageBefore),
        pageBefore && statusOf(pageBefore, "c1"),
        pageBefore && outputOf(pageBefore, "c1"),
      ]);
      held.append();
      await settle();
      const after = liveView(host);
      const pageAfter = await pageOf(host, after, "C");
      seen.push([
        pageAfter && callStatuses(pageAfter),
        pageAfter && statusOf(pageAfter, "c1"),
        pageAfter && outputOf(pageAfter, "c1"),
      ]);
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([
      [["completed", "in_progress"], "completed", undefined],
      [["completed", "in_progress"], "completed", "Sat Dec 19"],
    ]);
  });

  test("a worker grandchild that its in-thread parent's task call starts runs and ends by the frames on that parent's bus alone", async () => {
    const host = await omp("worker-grandchild", "ses_lc_wgc");
    const seen: unknown[] = [];
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["C"]);
      const child = await bind(host, "C");
      await child.run("prompt");
      await child.call("c1", "task", { tasks: ["W"] });
      // The release runs W in a worker, whose hooks reach no binding here
      // (`thread/services/integrations.ts:17-21`): only C's bus carries W's run.
      lifecycleOn(child, "W", "started", "c1");
      await child.update("c1", "task", {
        progress: [{ assignment: "Task W", id: "W", index: 0, status: "running" }],
      });
      seen.push(stateOf(await view(host), "W"));
      lifecycleOn(child, "W", "completed", "c1");
      const ended = await view(host);
      seen.push(stateOf(ended, "W"), stateOf(ended, "C"));
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["running", "completed", "running"]);
  });

  test("a record of a run's end written after the child's next run started leaves that run to its own agent_end", async () => {
    const host = await omp("late-record", "ses_lc_late");
    const seen: unknown[] = [];
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["C"]);
      const child = await bind(host, "C");
      const started = Date.now();
      await child.run("prompt");
      await child.end();
      lifecycle(host, "C", "completed", "T");
      // The owner wakes C while the first run's async-result still waits in the queue.
      lifecycle(host, "C", "started", "T");
      const woken = Date.now();
      await child.run("wake");
      await host.main.jobsEnded([deliveredTask("C", "completed", Date.now() - started)]);
      seen.push(["during the wake", stateOf(await view(host), "C")]);
      await child.end();
      lifecycle(host, "C", "completed", "T");
      const ended = await view(host);
      seen.push(["after the wake", stateOf(ended, "C"), within(card(ended, "C")?.endedAt, woken)]);
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([
      ["during the wake", "running"],
      ["after the wake", "completed", true],
    ]);
  });

  test("a record of a run's end that comes between the next run's start frame and its agent_start leaves that run to its own agent_end", async () => {
    const host = await omp("frame-gap", "ses_lc_gap");
    const seen: unknown[] = [];
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["C"]);
      const child = await bind(host, "C");
      const started = Date.now();
      await child.run("prompt");
      await child.end();
      lifecycle(host, "C", "completed", "T");
      // The owner wakes C: the wake turn's start frame comes before C's own agent_start
      // (`task/executor.ts:3615-3626`), and the first run's async-result lands in between.
      const woken = Date.now();
      lifecycle(host, "C", "started", "T");
      await host.main.jobsEnded([deliveredTask("C", "completed", Date.now() - started)]);
      seen.push(["before its agent_start", stateOf(await view(host), "C")]);
      await child.run("wake");
      seen.push(["during the wake", stateOf(await view(host), "C")]);
      await child.end();
      lifecycle(host, "C", "completed", "T");
      const ended = await view(host);
      seen.push(["after the wake", stateOf(ended, "C"), within(card(ended, "C")?.endedAt, woken)]);
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([
      ["before its agent_start", "running"],
      ["during the wake", "running"],
      ["after the wake", "completed", true],
    ]);
  });

  test("a fresh terminal's binding stops, and the record holds nothing of the serving its first turn began", async () => {
    const host = await omp("fresh-stop", "ses_lc_fresh", { lazy: true });
    const record = () => host.module.ompLiveRecordForTests?.();
    let held: unknown;
    try {
      await host.main.hook("session_start");
      host.live = "ses_lc_fresh";
      await host.main.hook("agent_start");
      await host.main.call("t1", "task", { tasks: ["C"] });
      lifecycle(host, "C", "started", "t1");
      held = record();
    } finally {
      await stop(host);
    }
    expect([held, record()]).toEqual([
      { agents: ["ses_lc_fresh:C"], kept: [], sessions: ["ses_lc_fresh"] },
      { agents: [], kept: [], sessions: [] },
    ]);
  });

  test("a late end frame of a subagent of the session a switch left lands nowhere: the session switched to holds no facts of it", async () => {
    const host = await omp("late-frame", "ses_lc_lf1");
    let held: { readonly agents: readonly string[] } | undefined;
    try {
      await host.main.hook("session_start");
      await spawn(host, "T1", ["A1"]);
      await host.main.hook("session_before_switch", { reason: "new" });
      host.current = "ses_lc_lf2";
      host.live = "ses_lc_lf2";
      await host.main.hook("session_switch", {
        previousSessionFile: host.fileOf("ses_lc_lf1"),
        reason: "new",
      });
      // A viewer of S2 makes its ring, which prunes S1's and lets go of S1's facts.
      await replay(host);
      lifecycle(host, "A1", "aborted", "T1");
      held = host.module.ompLiveRecordForTests?.();
    } finally {
      await stop(host);
    }
    expect(held?.agents.filter((agent) => agent.startsWith("ses_lc_lf2:"))).toEqual([]);
  });

  // A wake turn's start frame names the call that first spawned the subagent
  // (`task/executor.ts:3612-3626`), which a later serving of the session never saw start, and the
  // subagent's own file, beside the session's. A viewer that watched the session all along keeps
  // its view, which counted the subagent's earlier runs.
  test.each([
    ["a viewer kept the session's view", true],
    ["the session's view went", false],
  ] as const)(
    "a worker child's wake frame in a later serving of its session starts a later run of it, where %s",
    async (_name, watched) => {
      const host = await omp(`wake-later-${watched}`, "ses_lc_wl1");
      let seen: unknown;
      try {
        await host.main.hook("session_start");
        if (watched) await replay(host);
        await spawn(host, "T", ["W"]);
        lifecycle(host, "W", "completed", "T");
        await host.main.jobsEnded([deliveredTask("W", "completed", 1)]);
        await host.main.hook("session_before_switch", { reason: "new" });
        host.current = "ses_lc_wl2";
        host.live = "ses_lc_wl2";
        await host.main.hook("session_switch", {
          previousSessionFile: host.fileOf("ses_lc_wl1"),
          reason: "new",
        });
        await host.main.hook("session_before_switch", {
          reason: "resume",
          targetSessionFile: host.fileOf("ses_lc_wl1"),
        });
        host.current = "ses_lc_wl1";
        host.live = "ses_lc_wl1";
        await host.main.hook("session_switch", {
          previousSessionFile: host.fileOf("ses_lc_wl2"),
          reason: "resume",
        });
        const back = await view(host);
        lifecycle(host, "W", "started", "T");
        seen = [stateOf(back, "W"), stateOf(await view(host), "W")];
      } finally {
        await stop(host);
      }
      expect(seen).toEqual(["completed", "running"]);
    }
  );

  test("a run whose last reply stopped normally, and whose end frame says it failed, reads failed on its card and its call", async () => {
    const host = await omp("failed-frame", "ses_lc_failed");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["C"]);
      const child = await bind(host, "C");
      await child.run("prompt");
      await child.end();
      // The release judges the run once it is finalized, after its agent_end: a missing yield
      // fails it (`task/executor.ts:976-982`, `:3225-3244`).
      lifecycle(host, "C", "failed", "T");
      const ended = await view(host);
      seen = [stateOf(ended, "C"), statusOf(ended, "T")];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["failed", "failed"]);
  });

  test("a run whose last reply stopped normally, and whose end frame says it was aborted, reads incomplete on its card and its call, at its agent_end", async () => {
    const host = await omp("aborted-frame", "ses_lc_aborted");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["C"]);
      const child = await bind(host, "C");
      await child.run("prompt");
      const before = Date.now();
      await child.end();
      const after = Date.now();
      // The release judges the run once it is finalized, after its agent_end: a yield that
      // aborted it, or its runtime limit, reads aborted (`task/executor.ts:3213-3226`). The frame
      // comes a millisecond on at least, so its time is no end the run keeps.
      await until("a later millisecond", () => Date.now() > after);
      lifecycle(host, "C", "aborted", "T");
      const ended = await view(host);
      seen = [
        stateOf(ended, "C"),
        statusOf(ended, "T"),
        within(card(ended, "C")?.endedAt, before, after),
      ];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["incomplete", "incomplete", true]);
  });

  test("a child whose runs this process's events give, ended completed at its agent_end, reads failed once its job's result says the run failed", async () => {
    const host = await omp("result-fails", "ses_lc_result_fails");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["C"]);
      const child = await bind(host, "C");
      await child.run("prompt");
      await child.end();
      // The release's exit code judges the run after its last reply: one that ends with an
      // error, a failed merge of its work included, failed (`task/executor.ts:976-982`,
      // `:2920-2944`).
      await host.main.jobsEnded([{ ...deliveredTask("C", "failed", 10), errorText: "no merge" }]);
      const ended = await view(host);
      seen = [stateOf(ended, "C"), statusOf(ended, "T")];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["failed", "failed"]);
  });

  test("an end frame that comes after a run's agent_end keeps that agent_end's time, in a later read of the whole branch too", async () => {
    const host = await omp("end-time", "ses_lc_end_a");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["C"]);
      const child = await bind(host, "C");
      await child.run("prompt");
      const before = Date.now();
      await child.end();
      const after = Date.now();
      await until("a later millisecond", () => Date.now() > after);
      lifecycle(host, "C", "completed", "T");
      // Another process takes the session's file: under the new id the whole branch is read
      // again, and the child's runs given to its work anew.
      const moved = host.journalOf("ses_lc_end_b");
      for (const entry of host.journalOf("ses_lc_end_a").entries) moved.entries.push(entry);
      host.current = "ses_lc_end_b";
      host.live = "ses_lc_end_b";
      host.intervals[0]?.();
      await until("the moved session's control subject", () =>
        natsState.controls.has(agentStreamControlSubject("ses_lc_end_b"))
      );
      const read = await view(host);
      seen = [stateOf(read, "C"), within(card(read, "C")?.endedAt, before, after)];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["completed", true]);
  });

  test("a grandchild's run starts when the release made its session, before its start frame on its parent's bus, not at its own agent_start that follows", async () => {
    const host = await omp("grandchild-start", "ses_lc_gstart");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["C"]);
      const child = await bind(host, "C");
      await child.run("prompt");
      await child.call("t2", "task", { tasks: ["G"] });
      // The release makes the grandchild's session, then sends its start frame, then binds its
      // extensions (`task/executor.ts:5122-5135`); the storage has taken no write of it yet.
      const made = Date.now();
      const session = new Journal(
        "G-",
        path.join(child.file.file.slice(0, -".jsonl".length), "G.jsonl"),
        "G-session",
        () => undefined,
        made
      );
      await until("a later millisecond", () => Date.now() > made);
      const framed = Date.now();
      lifecycleOn(child, "G", "started", "t2");
      await until("a later millisecond", () => Date.now() > framed);
      const grandchild = await bind(host, "G", { file: session, parent: child });
      await grandchild.run("prompt");
      await child.update("t2", "task", {
        progress: [{ assignment: "Task G", id: "G", index: 0, status: "pending" }],
      });
      const read = await viewUntil(host, "G's card", (at) => card(at, "G") !== undefined);
      seen = [stateOf(read, "G"), card(read, "G")?.startedAt === made];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["running", true]);
  });

  test("a reload of the session, a switch to the session it serves, keeps its serving: a background child that runs through it shows its call on its page and its end, and its own background child runs on, its start unmoved", async () => {
    const host = await omp("reload", "ses_lc_reload");
    const seen: unknown[] = [];
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["K"]);
      const child = await bind(host, "K");
      await child.run("prompt");
      await child.call("t2", "task", { tasks: ["G"] });
      lifecycleOn(child, "G", "started", "t2");
      await child.result("t2", "task", {
        async: { jobId: "G", state: "running", type: "task" },
        progress: [{ assignment: "Task G", id: "G", index: 0, status: "pending" }],
        results: [],
      });
      const grandchild = await bind(host, "G", { parent: child });
      await grandchild.run("prompt");
      const before = await viewUntil(host, "G running", (at) => stateOf(at, "G") === "running");
      const started = card(before, "G")?.startedAt;
      const mark = published(host.current).length;
      // `reload` switches to the session's own file (`session/agent-session.ts:20025-20029`).
      await host.main.hook("session_before_switch", {
        reason: "resume",
        targetSessionFile: host.fileOf("ses_lc_reload"),
      });
      await host.main.hook("session_switch", {
        previousSessionFile: host.fileOf("ses_lc_reload"),
        reason: "resume",
      });
      const reloaded = await view(host);
      // Every subagents frame sent since the reload: none shows G other than running from its
      // start.
      const otherwise = published(host.current)
        .slice(mark)
        .flatMap((frame) => (frame.kind === "subagents" ? frame.subagents : []))
        .filter(
          ({ id, startedAt, state }) => id === "G" && (state !== "running" || startedAt !== started)
        );
      seen.push([stateOf(reloaded, "G"), card(reloaded, "G")?.startedAt === started, otherwise]);
      await child.call("k1", "bash", { command: "date" });
      await child.result("k1", "bash");
      await child.end();
      lifecycle(host, "K", "completed", "T");
      const ended = await viewUntil(
        host,
        "K's call read",
        async (at) => (await pageCalls(host, at, "K"))?.length === 2
      );
      seen.push([stateOf(ended, "K"), await pageCalls(host, ended, "K")]);
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([
      ["running", true, []],
      ["completed", ["incomplete", "completed"]],
    ]);
  });

  // A turn may start while a branch's hook awaits (`session/agent-session.ts:20729`).
  test.each([
    ["", false],
    [", and a turn that starts while its hook awaits", true],
  ] as const)(
    "a branch into a new session cancels the jobs of the session it left, a pass during its awaits that finds the new id included%s",
    async (_name, turn) => {
      const host = await omp(`branch-cancel-${turn}`, `ses_lc_br1_${turn}`);
      const left = `ses_lc_br1_${turn}`;
      const made = `ses_lc_br2_${turn}`;
      let seen: unknown;
      try {
        await host.main.hook("session_start");
        await replay(host);
        host.jobs.running.push(bashJob("bg_1", "Main"));
        await host.main.background("b1", "bg_1");
        await host.main.hook("session_before_branch", { entryId: "x", reason: "branch" });
        if (turn) await host.main.hook("agent_start");
        // The release cancels every job the session owns once the branch made the new session,
        // and before `session_branch` (`session/agent-session.ts:20790`, `:20808-20815`).
        host.jobs.running.length = 0;
        host.current = made;
        host.live = made;
        host.intervals[0]?.();
        await until("the new session's control subject", () =>
          natsState.controls.has(agentStreamControlSubject(made))
        );
        await host.main.hook("session_branch", {
          previousSessionFile: host.fileOf(left),
          reason: "branch",
        });
        await settle();
        seen = statusOf(viewOf(published(left)), "b1");
      } finally {
        await stop(host);
      }
      expect(seen).toBe("incomplete");
    }
  );

  // The model's shortest sequences that a reload broke, each a row here.
  test.each([
    ["a child running through it keeps its run and ends at its own failed end", "running"],
    ["a child launched after it starts at its own session's start", "launched"],
    ["a child bound before it whose agent_start came after ends at its own aborted end", "bound"],
    ["a child running through it takes the judgment its later end frame gives", "judged"],
    ["a child whose own job its aborted end reaped ends that job then", "reaped"],
    ["a child that replied before its abort's frame ends incomplete at that reply", "replied"],
    ["a child's aborted end ends the child it started at that end", "grandchild"],
    [
      "then a switch away and back, the cut of a child ends the child it started after the reload",
      "away",
    ],
  ] as const)("a same-file reload: %s", async (_name, shape) => {
    const session = `ses_lc_reload_${shape}`;
    const host = await omp(`reload-${shape}`, session);
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["A"]);
      if (shape === "launched") await reload(host);
      const child = await bind(host, "A");
      if (shape === "bound" || shape === "reaped" || shape === "away") await reload(host);
      await child.run("prompt");
      if (shape === "running" || shape === "judged") await reload(host);
      if (shape === "reaped") await child.background("k1", "bg_a");
      if (shape === "grandchild" || shape === "away") await child.delegate("g1", ["G"]);
      if (shape === "grandchild") await reload(host);
      if (shape === "away") {
        await resume(host, `${session}_other`);
        await resume(host, session);
      } else {
        const stopReason = {
          bound: "aborted",
          grandchild: "aborted",
          judged: "stop",
          launched: "stop",
          reaped: "aborted",
          replied: "stop",
          running: "error",
        }[shape];
        await child.end({ stopReason });
      }
      if (shape === "replied") await reload(host);
      if (shape === "judged") lifecycle(host, "A", "failed", "T");
      if (shape === "replied") lifecycle(host, "A", "aborted", "T");
      const want = {
        away: "incomplete",
        bound: "incomplete",
        grandchild: "incomplete",
        judged: "failed",
        launched: "completed",
        reaped: "incomplete",
        replied: "incomplete",
        running: "failed",
      }[shape];
      const opened = child.file.createdAt;
      const read = await viewUntil(
        host,
        `A ${want} from its session's start`,
        (at) => stateOf(at, "A") === want && card(at, "A")?.startedAt === opened
      );
      const ended = card(read, "A")?.endedAt;
      const below =
        shape === "reaped"
          ? await pageStatus(host, read, "A", "k1")
          : shape === "grandchild" || shape === "away"
            ? [stateOf(read, "G"), card(read, "G")?.endedAt === ended]
            : "none";
      seen = [stateOf(read, "A"), below];
      expect(seen).toEqual([
        want,
        shape === "reaped"
          ? "incomplete"
          : shape === "grandchild" || shape === "away"
            ? ["incomplete", true]
            : "none",
      ]);
    } finally {
      await stop(host);
    }
  });

  test("a child's first read of its own session, begun before that session was written and failed only after the child's binding attached and its run ended, reads the session again: its card starts at its session's start, and its page lists the child's own call", async () => {
    const storage = new RowSessionStorage();
    const host = await omp("read-again", "ses_lc_read_again", { storage });
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      const own = path.join(host.fileOf(host.current).slice(0, -".jsonl".length), "A.jsonl");
      const failed = Promise.withResolvers<void>();
      storage.missing.set(own, failed.promise);
      await spawn(host, "T", ["A"]);
      await until("the read of A's own session that finds no row", () => storage.read.has(own));
      const child = await bind(host, "A");
      const made = child.file.createdAt ?? Number.POSITIVE_INFINITY;
      // Its run starts in a later millisecond than its session was made, so only a read of its
      // session gives its card the session's start, and a page, which reads the session itself,
      // waits for none.
      await until("a later millisecond", () => Date.now() > made);
      await child.run("prompt");
      await child.call("r1", "read", { path: "README.md" });
      await child.result("r1", "read");
      await child.end();
      failed.resolve();
      const read = await viewUntil(
        host,
        "A completed from its session's start",
        (at) => stateOf(at, "A") === "completed" && card(at, "A")?.startedAt === made
      );
      seen = [
        stateOf(read, "A"),
        await pageCalls(host, read, "A"),
        card(read, "A")?.startedAt === made,
      ];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["completed", ["completed"], true]);
  });

  // Another extension cancels the move after its first hook, and no event of the move follows:
  // `session/agent-session.ts:20084-20094` for a switch, `:20717-20727` and the idle checks at
  // `:20730` and `:20740` for a branch.
  test.each([
    ["switch", "session_before_switch", { reason: "resume", targetSessionFile: "elsewhere.jsonl" }],
    ["branch", "session_before_branch", { entryId: "x", reason: "branch" }],
  ] as const)(
    "a heal after a %s another extension cancelled moves the session's serving, so its take-up ends nothing this process saw start",
    async (move, hook, event) => {
      const host = await omp(`cancelled-${move}`, "ses_lc_cs1");
      let seen: unknown;
      try {
        await host.main.hook("session_start");
        await replay(host);
        await host.main.background("b1", "bg_1");
        await host.main.hook(hook, event);
        // Another process takes the session's file: the host moves the session to a new id,
        // which no event reports (`session/session-manager.ts:3088`), and its list names no job.
        const moved = host.journalOf("ses_lc_cs2");
        for (const entry of host.journalOf("ses_lc_cs1").entries) moved.entries.push(entry);
        host.current = "ses_lc_cs2";
        host.live = "ses_lc_cs2";
        host.intervals[0]?.();
        await until("the moved session's control subject", () =>
          natsState.controls.has(agentStreamControlSubject("ses_lc_cs2"))
        );
        seen = statusOf(await view(host), "b1");
      } finally {
        await stop(host);
      }
      expect(seen).toBe("in_progress");
    }
  );

  // A run starts only once a switch returned, and a switch that ran sends its event before it
  // returns (`session/agent-session.ts:20309-20313`, `:20473`), so a turn's `agent_start` ends a
  // switch another extension cancelled.
  test("after a switch another extension cancelled, the next turn ends the switch: a move of the host's id that turn heals keeps its task call's progress, which moves the child on", async () => {
    const host = await omp("cancelled-turn", "ses_lc_ct1");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      await host.main.hook("session_before_switch", {
        reason: "resume",
        targetSessionFile: "elsewhere.jsonl",
      });
      // Another process takes the session's file: the host moves the session to a new id, which
      // no event reports (`session/session-manager.ts:3088`).
      const moved = host.journalOf("ses_lc_ct2");
      for (const entry of host.journalOf("ses_lc_ct1").entries) moved.entries.push(entry);
      host.current = "ses_lc_ct2";
      host.live = "ses_lc_ct2";
      await host.main.hook("agent_start");
      await host.main.call("T", "task", { tasks: ["C"] });
      await host.main.update("T", "task", {
        progress: [{ assignment: "Task C", id: "C", index: 0, status: "running" }],
      });
      host.intervals[0]?.();
      await until("the moved session's control subject", () =>
        natsState.controls.has(agentStreamControlSubject("ses_lc_ct2"))
      );
      seen = stateOf(await view(host), "C");
    } finally {
      await stop(host);
    }
    expect(seen).toBe("running");
  });

  test("a pass during a switch's awaits that finds the host's new id leaves the switch to cancel the jobs of the session it left", async () => {
    const host = await omp("switch-heal", "ses_lc_sh1");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      host.jobs.running.push(bashJob("bg_1", "Main"));
      await host.main.background("b1", "bg_1");
      await host.main.hook("session_before_switch", { reason: "new" });
      // The release's awaits of the switch let a pass see the new id first
      // (`session/agent-session.ts:20190-20309`).
      host.jobs.running.length = 0;
      host.current = "ses_lc_sh2";
      host.live = "ses_lc_sh2";
      host.intervals[0]?.();
      await until("the new session's control subject", () =>
        natsState.controls.has(agentStreamControlSubject("ses_lc_sh2"))
      );
      await host.main.hook("session_switch", {
        previousSessionFile: host.fileOf("ses_lc_sh1"),
        reason: "new",
      });
      await settle();
      seen = statusOf(viewOf(published("ses_lc_sh1")), "b1");
    } finally {
      await stop(host);
    }
    expect(seen).toBe("incomplete");
  });

  // A run starts only once a switch returned (`session/agent-session.ts:20309-20313`, `:20473`),
  // so a top-level `agent_start` ends a switch only while the host's id is still the session the
  // switch leaves.
  test("an agent_start that comes with the host's id already moved ends no switch: a pass then moves the session's facts as a heal does, and the switch's event still cancels the jobs of the session it left", async () => {
    const host = await omp("switch-turn", "ses_lc_st1");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      host.jobs.running.push(bashJob("bg_1", "Main"));
      await host.main.background("b1", "bg_1");
      await host.main.hook("session_before_switch", { reason: "new" });
      host.jobs.running.length = 0;
      host.current = "ses_lc_st2";
      host.live = "ses_lc_st2";
      await host.main.hook("agent_start");
      host.intervals[0]?.();
      await until("the new session's control subject", () =>
        natsState.controls.has(agentStreamControlSubject("ses_lc_st2"))
      );
      await host.main.hook("session_switch", {
        previousSessionFile: host.fileOf("ses_lc_st1"),
        reason: "new",
      });
      await settle();
      seen = statusOf(viewOf(published("ses_lc_st1")), "b1");
    } finally {
      await stop(host);
    }
    expect(seen).toBe("incomplete");
  });

  // A wake turn's run is not the one its task call began, so its end reaps none of the child's
  // jobs (`task/executor.ts:5417`, `:5456`, `:5461`), whether its start frame came or only its
  // own binding's `agent_start` reported it.
  test.each([
    ["its start frame came", true],
    ["only its own binding's agent_start reported it", false],
  ] as const)(
    "a wake turn's own background job runs on past the wake's agent_end, until its own end, where %s",
    async (_name, framed) => {
      const host = await omp(`wake-job-${framed}`, "ses_lc_wakejob");
      let seen: unknown;
      try {
        await host.main.hook("session_start");
        await replay(host);
        await spawn(host, "T", ["C"]);
        const child = await bind(host, "C");
        await child.run("prompt");
        await child.end();
        lifecycle(host, "C", "completed", "T");
        if (framed) lifecycle(host, "C", "started", "T");
        await child.run("wake");
        await child.background("w1", "bg_w");
        await child.end();
        lifecycle(host, "C", "completed", "T");
        const ended = await view(host);
        seen = [stateOf(ended, "C"), await pageCalls(host, ended, "C")];
      } finally {
        await stop(host);
      }
      expect(seen).toEqual(["completed", ["in_progress"]]);
    }
  );

  test.each([
    ["file storage", false],
    ["SQL storage", true],
  ] as const)(
    "after a crash, under %s, a take-up reads each child from the session's own storage: one revived before the crash shows its latest run, one the crash cut keeps its start and ends at its last record, and that child's own child shows",
    async (name, rows) => {
      const storage = rows ? new RowSessionStorage() : undefined;
      const host = await omp(`takeup-${rows}`, `ses_lc_takeup_${rows}`, { storage });
      const t0 = Date.now() - 60_000;
      let seen: unknown;
      try {
        const files = earlierTask(host, ["R", "X"], t0);
        const revived = files.get("R");
        const cut = files.get("X");
        if (revived === undefined || cut === undefined) throw new Error("no child sessions");
        written(revived, "user", "Task R", t0 + 10);
        earlierEnd(host, [deliveredTask("R", "completed", 20)], t0 + 30);
        // A message revives R after its end, which the release records as starting a turn
        // (`startedTurn`, `session/agent-session.ts:6531-6537`), and the revived run's
        // async-result ends it.
        revived.add(
          {
            content: "Run again",
            customType: "irc:incoming",
            display: true,
            startedTurn: true,
            type: "custom_message",
          },
          t0 + 40
        );
        written(revived, "assistant", [{ text: "again", type: "text" }], t0 + 45);
        earlierEnd(host, [deliveredTask("R", "completed", 10)], t0 + 50);
        written(cut, "user", "Task X", t0 + 12);
        // X's own task call starts its own child, kept at the release's key for it: X's key
        // without `.jsonl`, then `/X.Y.jsonl` (`task/structured-subagent.ts:814-821`).
        const content = [
          { arguments: { tasks: ["X.Y"] }, id: "tx", name: "task", type: "toolCall" },
        ];
        written(cut, "assistant", content, t0 + 14);
        cut.add(
          {
            message: {
              content: [],
              details: {
                async: { jobId: "X.Y", state: "running", type: "task" },
                progress: [{ assignment: "Task X.Y", id: "X.Y", index: 0, status: "running" }],
              },
              isError: false,
              role: "toolResult",
              timestamp: t0 + 15,
              toolCallId: "tx",
              toolName: "task",
            },
            type: "message",
          },
          t0 + 15
        );
        const grandchild = new Journal(
          "X.Y-",
          path.join(cut.file.slice(0, -".jsonl".length), "X.Y.jsonl"),
          "X.Y-session",
          host.write
        );
        written(grandchild, "user", "Task X.Y", t0 + 20);
        // X.Y runs a call when the crash cuts it: a reply that runs calls ends no turn
        // (`packages/agent/src/agent-loop.ts:2527-2529`).
        grandchild.add(
          {
            message: {
              content: [{ arguments: {}, id: "y1", name: "bash", type: "toolCall" }],
              role: "assistant",
              stopReason: "toolUse",
              timestamp: t0 + 52,
            },
            type: "message",
          },
          t0 + 52
        );
        written(cut, "assistant", [{ text: "working", type: "text" }], t0 + 55);
        await host.main.hook("session_start");
        await replay(host);
        const read = await viewUntil(host, "each child's own session read", (at) => {
          const own =
            card(at, "X.Y")?.startedAt === t0 + 20 && card(at, "X.Y")?.endedAt === t0 + 55;
          return card(at, "R")?.startedAt === t0 + 40 && own;
        });
        const times = (id: string) => [
          stateOf(read, id),
          card(read, id)?.startedAt,
          card(read, id)?.endedAt,
        ];
        const onDisk = [revived.file, cut.file, grandchild.file].some((key) => existsSync(key));
        seen = [times("R"), times("X"), times("X.Y"), onDisk];
      } finally {
        await stop(host);
      }
      // The revived child ends at its own last reply, as its run's end live would; the cut child's
      // start is its own session's header, its first record; it and its own child end at the
      // earlier process's newest record of any file, the cut child's last. Under SQL storage no
      // session is a file.
      expect(seen).toEqual([
        ["completed", t0 + 40, t0 + 45],
        ["incomplete", t0 + 12, t0 + 55],
        ["incomplete", t0 + 20, t0 + 55],
        name === "file storage",
      ]);
    }
  );

  test("after a restart's take-up at the id heal, a new turn's bash call the release backgrounds reads in progress while its job runs, and incomplete once a switch cancels it", async () => {
    const host = await omp("restart-bash", "ses_lc_restart", { lazy: true });
    const seen: unknown[] = [];
    try {
      const t0 = Date.now() - 60_000;
      written(host.journalOf(host.current), "user", "Earlier", t0);
      written(host.journalOf(host.current), "assistant", [{ text: "Done.", type: "text" }], t0 + 1);
      // The resumed process's id comes after its `session_start`; the pass heals it and the
      // take-up reads the session's records.
      await host.main.hook("session_start");
      host.live = "ses_lc_restart";
      host.intervals[0]?.();
      await until("the taken-up session's control subject", () =>
        natsState.controls.has(agentStreamControlSubject("ses_lc_restart"))
      );
      await replay(host);
      // Later, a new turn backgrounds a bash call as a job of this process.
      await host.main.hook("agent_start");
      host.jobs.running.push(bashJob("bg_3", "Main"));
      await host.main.background("b3", "bg_3");
      seen.push(statusOf(await view(host), "b3"));
      await host.main.hook("session_before_switch", { reason: "new" });
      host.jobs.running.length = 0;
      host.current = "ses_lc_restart_2";
      host.live = "ses_lc_restart_2";
      await host.main.hook("session_switch", {
        previousSessionFile: host.fileOf("ses_lc_restart"),
        reason: "new",
      });
      await settle();
      seen.push(statusOf(viewOf(published("ses_lc_restart")), "b3"));
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["in_progress", "incomplete"]);
  });

  test("back on a session, the take-up ends a child its earlier serving saw start that no event ended and no job list names, as work of no serving now", async () => {
    const host = await omp("serving-back", "ses_lc_back1");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await spawn(host, "t1", ["C1"]);
      const first = await bind(host, "C1");
      await first.run("prompt");
      host.jobs.running.length = 0;
      await host.main.hook("session_before_switch", { reason: "resume" });
      host.current = "ses_lc_back2";
      host.live = "ses_lc_back2";
      await host.main.hook("session_switch", {
        previousSessionFile: host.fileOf("ses_lc_back1"),
        reason: "resume",
      });
      await replay(host);
      await host.main.hook("session_before_switch", { reason: "resume" });
      host.current = "ses_lc_back1";
      host.live = "ses_lc_back1";
      await host.main.hook("session_switch", {
        previousSessionFile: host.fileOf("ses_lc_back2"),
        reason: "resume",
      });
      seen = stateOf(await view(host), "C1");
    } finally {
      await stop(host);
    }
    expect(seen).toBe("incomplete");
  });

  test("in a session taken up by a restart, a bash call the release backgrounds under a job id the earlier process used reads in progress, and incomplete once a switch cancels it", async () => {
    const host = await omp("reused-job", "ses_lc_reused");
    const seen: unknown[] = [];
    try {
      const t0 = Date.now() - 60_000;
      const journal = host.journalOf(host.current);
      const content = [
        { arguments: {}, id: "b0", intent: "sleep", name: "bash", type: "toolCall" },
      ];
      written(journal, "assistant", content, t0);
      journal.add(
        {
          message: {
            content: [],
            details: { async: { jobId: "bg_1", state: "running", type: "bash" } },
            isError: false,
            role: "toolResult",
            timestamp: t0 + 1,
            toolCallId: "b0",
            toolName: "bash",
          },
          type: "message",
        },
        t0 + 1
      );
      earlierEnd(host, [{ id: "bg_1", jobId: "bg_1", status: "completed", type: "bash" }], t0 + 5);
      await host.main.hook("session_start");
      await replay(host);
      // The release numbers this process's jobs from bg_1 again (`async/job-manager.ts:1146`).
      host.jobs.running.push(bashJob("bg_1", "Main"));
      await host.main.background("b1", "bg_1");
      seen.push(statusOf(await view(host), "b1"));
      host.jobs.running.length = 0;
      await host.main.hook("session_before_switch", { reason: "new" });
      host.current = "ses_lc_reused_2";
      host.live = "ses_lc_reused_2";
      await host.main.hook("session_switch", {
        previousSessionFile: host.fileOf("ses_lc_reused"),
        reason: "new",
      });
      await settle();
      seen.push(statusOf(viewOf(published("ses_lc_reused")), "b1"));
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["in_progress", "incomplete"]);
  });

  /** A `bash` call `toolCallId` of a process the row does not run, which the release moved to the
   *  background as the job `job`, written in `journal` at `at`, its result a millisecond later. */
  function foreignJob(journal: Journal, toolCallId: string, job: string, at: number): void {
    const content = [
      { arguments: {}, id: toolCallId, intent: "sleep", name: "bash", type: "toolCall" },
    ];
    written(journal, "assistant", content, at);
    journal.add(
      {
        message: {
          content: [],
          details: { async: { jobId: job, state: "running", type: "bash" } },
          isError: false,
          role: "toolResult",
          timestamp: at + 1,
          toolCallId,
          toolName: "bash",
        },
        type: "message",
      },
      at + 1
    );
  }

  /** The earlier process's `bash` call `b0`, which the release moved to the background as the job
   *  `bg_1` at `t0`. */
  function earlierJob(host: Host, t0: number): void {
    foreignJob(host.journalOf(host.current), "b0", "bg_1", t0);
  }

  test("after a hard kill, a bash call the release backgrounds under the job id the killed process left running is a new job, in a later read of the whole branch too: the earlier call incomplete at the killed process's newest record, the new one in progress", async () => {
    const host = await omp("killed-job", "ses_lc_killed_a");
    const seen: unknown[] = [];
    try {
      // A kill writes no session_exit: the release writes one on its exit path alone
      // (`session/agent-session.ts:6244`).
      const t0 = Date.now() - 60_000;
      earlierJob(host, t0);
      written(
        host.journalOf(host.current),
        "assistant",
        [{ text: "Waiting.", type: "text" }],
        t0 + 50
      );
      await host.main.hook("session_start");
      await replay(host);
      // The release never gives the id of a live job to another (`async/job-manager.ts:1140-1160`).
      host.jobs.running.push(bashJob("bg_1", "Main"));
      await host.main.background("b1", "bg_1");
      const live = await view(host);
      seen.push([statusOf(live, "b0"), endOf(live, "b0") === t0 + 50, statusOf(live, "b1")]);
      // Another process takes the session's file: under the new id the whole branch is read again.
      const moved = host.journalOf("ses_lc_killed_b");
      for (const entry of host.journalOf("ses_lc_killed_a").entries) moved.entries.push(entry);
      host.current = "ses_lc_killed_b";
      host.live = "ses_lc_killed_b";
      host.intervals[0]?.();
      await until("the moved session's control subject", () =>
        natsState.controls.has(agentStreamControlSubject("ses_lc_killed_b"))
      );
      const read = await view(host);
      seen.push([statusOf(read, "b0"), endOf(read, "b0") === t0 + 50, statusOf(read, "b1")]);
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([
      ["incomplete", true, "in_progress"],
      ["incomplete", true, "in_progress"],
    ]);
  });

  test("after a crash, a background job no list names ends incomplete at the earlier process's newest record, not at its own start, nor at a record of this process a later read of the whole branch finds", async () => {
    const host = await omp("crashed-job", "ses_lc_crashed_job");
    const seen: unknown[] = [];
    try {
      const t0 = Date.now() - 60_000;
      earlierJob(host, t0);
      written(
        host.journalOf(host.current),
        "assistant",
        [{ text: "Waiting.", type: "text" }],
        t0 + 50
      );
      await host.main.hook("session_start");
      await replay(host);
      const read = await view(host);
      seen.push([statusOf(read, "b0"), endOf(read, "b0") === t0 + 50]);
      await host.main.message({
        content: [{ text: "Still here.", type: "text" }],
        role: "assistant",
        stopReason: "stop",
      });
      // A move along the session's tree reads its branch again in the same view.
      await host.main.hook("session_tree");
      const reread = await view(host);
      seen.push([statusOf(reread, "b0"), endOf(reread, "b0") === t0 + 50]);
      // Another process takes the session's file: under the new id the whole branch is read
      // again, this process's record the newest.
      const moved = host.journalOf("ses_lc_crashed_job_b");
      for (const entry of host.journalOf("ses_lc_crashed_job").entries) moved.entries.push(entry);
      host.current = "ses_lc_crashed_job_b";
      host.live = "ses_lc_crashed_job_b";
      host.intervals[0]?.();
      await until("the moved session's control subject", () =>
        natsState.controls.has(agentStreamControlSubject("ses_lc_crashed_job_b"))
      );
      const again = await view(host);
      seen.push([statusOf(again, "b0"), endOf(again, "b0") === t0 + 50]);
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([
      ["incomplete", true],
      ["incomplete", true],
      ["incomplete", true],
    ]);
  });

  const asyncResult = {
    content: "Background jobs ended.",
    customType: "async-result",
    details: { jobs: [{ id: "bg_q", jobId: "bg_q", status: "cancelled", type: "bash" }] },
    display: true,
    type: "custom_message",
  };

  // A delivery a child's own session records without a turn of its own runs nothing; one that
  // starts a turn, as a job's result handed to an idle session does (`session/agent-session.ts:
  // 3950-3991`), is marked so (`startedTurn`, `session/session-entries.ts:499-500`) and runs the
  // child again, a run the earlier process's end left with no end.
  test.each([
    ["a job's async-result recorded without a turn", asyncResult, "completed"],
    [
      "an IRC message recorded without a turn, as one to an idle session in plan mode",
      {
        content: "Status?",
        customType: "irc:incoming",
        details: { from: "Main", id: "m1", message: "Status?" },
        display: true,
        type: "custom_message",
      },
      "completed",
    ],
    [
      "a job's async-result that started a turn",
      { ...asyncResult, startedTurn: true },
      "incomplete",
    ],
  ] as const)(
    "a delivery an ended child's own session records, %s, starts a later run of it only where it started a turn",
    async (_name, delivery, state) => {
      const row = `unwaking-${state}-${delivery.customType.replace(":", "-")}`;
      const host = await omp(row, "ses_lc_unwaking");
      const t0 = Date.now() - 60_000;
      let seen: unknown;
      try {
        const child = earlierTask(host, ["Q"], t0).get("Q");
        if (child === undefined) throw new Error("no child session");
        written(child, "user", "Task Q", t0 + 10);
        const call = [{ arguments: {}, id: "q1", intent: "date", name: "bash", type: "toolCall" }];
        written(child, "assistant", call, t0 + 12);
        child.add(
          {
            message: {
              content: [{ text: "", type: "text" }],
              isError: false,
              role: "toolResult",
              timestamp: t0 + 14,
              toolCallId: "q1",
              toolName: "bash",
            },
            type: "message",
          },
          t0 + 14
        );
        written(child, "assistant", [{ text: "done", type: "text" }], t0 + 20);
        earlierEnd(host, [deliveredTask("Q", "completed", 20)], t0 + 30);
        child.add(delivery, t0 + 40);
        await host.main.hook("session_start");
        await replay(host);
        // An earlier process ran Q, so only its own file's first record gives it a start.
        const read = await viewUntil(
          host,
          "the child's own session read",
          (at) => card(at, "Q")?.startedAt !== undefined
        );
        const shown = card(read, "Q");
        seen = [stateOf(read, "Q"), state === "completed" ? shown?.endedAt : shown?.startedAt];
      } finally {
        await stop(host);
      }
      expect(seen).toEqual([state, state === "completed" ? t0 + 20 : t0 + 40]);
    }
  );

  /** The records an earlier process wrote at `t0` of a child G whose own task call started G.L,
   *  and G.L's own session under G's (`task/structured-subagent.ts:814-821`), whose records
   *  `grandchildJob` writes. */
  function earlierGrandchild(host: Host, t0: number): Journal {
    const child = earlierTask(host, ["G"], t0).get("G");
    if (child === undefined) throw new Error("no child session");
    written(child, "user", "Task G", t0 + 10);
    const task = [{ arguments: { tasks: ["G.L"] }, id: "tg", name: "task", type: "toolCall" }];
    written(child, "assistant", task, t0 + 11);
    child.add(
      {
        message: {
          content: [],
          details: {
            async: { jobId: "G.L", state: "running", type: "task" },
            progress: [{ assignment: "Task G.L", id: "G.L", index: 0, status: "running" }],
          },
          isError: false,
          role: "toolResult",
          timestamp: t0 + 12,
          toolCallId: "tg",
          toolName: "task",
        },
        type: "message",
      },
      t0 + 12
    );
    return new Journal(
      "G.L-",
      path.join(child.file.slice(0, -".jsonl".length), "G.L.jsonl"),
      "G.L-session",
      host.write
    );
  }

  /** G.L backgrounding a command as the earlier process's job bg_3 at `t0 + 22`. */
  function grandchildJob(grandchild: Journal, t0: number): void {
    written(grandchild, "user", "Task G.L", t0 + 20);
    const bash = [
      { arguments: { command: "sleep 900" }, id: "gl1", name: "bash", type: "toolCall" },
    ];
    written(grandchild, "assistant", bash, t0 + 21);
    grandchild.add(
      {
        message: {
          content: [],
          details: { async: { jobId: "bg_3", state: "running", type: "bash" } },
          isError: false,
          role: "toolResult",
          timestamp: t0 + 22,
          toolCallId: "gl1",
          toolName: "bash",
        },
        type: "message",
      },
      t0 + 22
    );
  }

  test("after a restart, a bash call the release backgrounds under the job id a grandchild's job had before the restart is a new job: running, then a wait lists it running, then its async-result ends it completed at that record's time, the grandchild's own job staying incomplete", async () => {
    const host = await omp("reused-job-grandchild", "ses_lc_reused_gc");
    const seen: unknown[] = [];
    try {
      const t0 = Date.now() - 60_000;
      grandchildJob(earlierGrandchild(host, t0), t0);
      await host.main.hook("session_start");
      await replay(host);
      // An earlier process ran G.L, so only its own file's first record gives it a start.
      await viewUntil(
        host,
        "the grandchild's own session read",
        (at) => card(at, "G.L")?.startedAt !== undefined
      );
      // The new process numbers its jobs from bg_1 again (`async/job-manager.ts:1146`).
      host.jobs.running.push(bashJob("bg_3", "Main"));
      await host.main.background("b3", "bg_3");
      seen.push(statusOf(await view(host), "b3"));
      await host.main.call("w1", "wait");
      await host.main.result("w1", "wait", {
        jobs: [{ id: "bg_3", jobId: "bg_3", status: "running", type: "bash" }],
      });
      seen.push(statusOf(await view(host), "b3"));
      const ended = Date.now();
      await host.main.jobsEnded(
        [{ id: "bg_3", jobId: "bg_3", status: "completed", type: "bash" }],
        ended
      );
      const after = await view(host);
      seen.push(
        statusOf(after, "b3"),
        endOf(after, "b3") === ended,
        await pageCalls(host, after, "G.L")
      );
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["in_progress", "in_progress", "completed", true, ["incomplete"]]);
  });

  test("a grandchild's job of an earlier process read after this process's job took the same id stays apart: its own record of its end ends it, and changes nothing of the new job", async () => {
    const storage = new RowSessionStorage();
    const host = await omp("reused-job-late", "ses_lc_reused_late", { storage });
    const seen: unknown[] = [];
    try {
      const t0 = Date.now() - 60_000;
      const grandchild = earlierGrandchild(host, t0);
      grandchildJob(grandchild, t0);
      // The earlier process's own record of that job's end, in the grandchild's session: it failed,
      // which no other record of it says.
      grandchild.add(
        {
          content: "Background jobs ended.",
          customType: "async-result",
          details: { jobs: [{ id: "bg_3", jobId: "bg_3", status: "failed", type: "bash" }] },
          display: true,
          type: "custom_message",
        },
        t0 + 30
      );
      // The grandchild's session is read only after this process's job took the same id.
      const late = Promise.withResolvers<void>();
      storage.held.set(grandchild.file, late.promise);
      await host.main.hook("session_start");
      await replay(host);
      host.jobs.running.push(bashJob("bg_3", "Main"));
      await host.main.background("b3", "bg_3");
      late.resolve();
      // An earlier process ran G.L, so only its own file's first record gives it a start.
      const read = await viewUntil(
        host,
        "the grandchild's own session read",
        (at) => card(at, "G.L")?.startedAt !== undefined
      );
      seen.push(statusOf(read, "b3"), await pageCalls(host, read, "G.L"));
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["in_progress", ["failed"]]);
  });

  test("a move of a child's records to another branch keeps its own child's live facts: that grandchild's agent_end still ends it", async () => {
    const host = await omp("branch-move", "ses_lc_branch");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["C"]);
      const child = await bind(host, "C");
      await child.run("prompt");
      await child.call("t2", "task", { tasks: ["C.G"] });
      lifecycleOn(child, "C.G", "started", "t2");
      await child.update("t2", "task", {
        progress: [{ assignment: "Task C.G", id: "C.G", index: 0, status: "running" }],
      });
      const grandchild = await bind(host, "C.G", { parent: child });
      await grandchild.run("prompt");
      await viewUntil(host, "C.G running", (at) => stateOf(at, "C.G") === "running");
      // C's newest record is replaced by another: its records move to another branch, and the
      // work they named is read anew (`AgentWork.clear`).
      child.file.entries.pop();
      written(child.file, "user", "Elsewhere", Date.now());
      await child.call("t3", "bash", { command: "date" });
      await grandchild.end();
      lifecycleOn(child, "C.G", "completed", "t2");
      seen = stateOf(await view(host), "C.G");
    } finally {
      await stop(host);
    }
    expect(seen).toBe("completed");
  });

  test("a worker child's start frame that comes after its own session's first record was read keeps that record's start", async () => {
    const host = await omp("late-start-frame", "ses_lc_latestart");
    const first = Date.now() - 1_000;
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["W"], false);
      const worker = new Journal(
        "W-",
        path.join(host.fileOf(host.current).slice(0, -".jsonl".length), "W.jsonl"),
        "W-session"
      );
      written(worker, "user", "Task W", first);
      await viewUntil(host, "W's own session read", (at) => card(at, "W")?.startedAt === first);
      lifecycle(host, "W", "started", "T");
      seen = card(await view(host), "W")?.startedAt;
    } finally {
      await stop(host);
    }
    expect(seen).toBe(first);
  });

  test("a background task's progress during a switch's awaits moves nothing: the child the switch's cancel cut ends incomplete at the cut", async () => {
    const host = await omp("switch-progress", "ses_lc_swp1");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["C"]);
      const child = await bind(host, "C");
      await child.run("prompt");
      await child.call("n1", "task", { tasks: ["G"] });
      lifecycleOn(child, "G", "started", "n1");
      const grandchild = await bind(host, "G", { parent: child });
      await grandchild.run("prompt");
      await child.end({ awaitingAsyncWork: true, willContinue: true });
      await host.main.hook("session_before_switch", { reason: "new" });
      // `/new` cancels the session's jobs and moves the host's id before its `session_switch`
      // (`session/agent-session.ts:17966`, `:17987`, `:18063-18069`): the cut runs' own reports,
      // and the task call's last progress, come in between.
      host.jobs.running = [];
      host.current = "ses_lc_swp2";
      host.live = "ses_lc_swp2";
      const cut = Date.now();
      await grandchild.end({ stopReason: "aborted" });
      lifecycleOn(child, "G", "aborted", "n1");
      await host.main.update("T", "task", {
        progress: [{ assignment: "Task C", id: "C", index: 0, status: "running" }],
      });
      lifecycle(host, "C", "aborted", "T");
      const before = Date.now();
      await host.main.hook("session_switch", {
        previousSessionFile: host.fileOf("ses_lc_swp1"),
        reason: "new",
      });
      const live = viewOf(published("ses_lc_swp1"));
      seen = [
        stateOf(live, "C"),
        within(card(live, "C")?.endedAt, cut, before),
        statusOf(live, "T"),
      ];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["incomplete", true, "incomplete"]);
  });

  /** A worker child W of the session's task call `T`, no binding of this process reporting it:
   *  its start frame and its own session, made at once, whose own task call `n1` starts W.G, a
   *  pending background child with a session of its own. */
  async function workerWithChild(host: Host): Promise<Journal> {
    await spawn(host, "T", ["W"], false);
    const stem = host.fileOf(host.current).slice(0, -".jsonl".length);
    const worker = new Journal(
      "W-",
      path.join(stem, "W.jsonl"),
      "W-session",
      host.write,
      Date.now()
    );
    lifecycle(host, "W", "started", "T");
    written(worker, "user", "Task W", Date.now());
    const call = [{ arguments: { tasks: ["W.G"] }, id: "n1", name: "task", type: "toolCall" }];
    written(worker, "assistant", call, Date.now());
    const progress = [{ assignment: "Task W.G", id: "W.G", index: 0, status: "pending" }];
    worker.add({
      message: {
        content: [],
        details: { async: { jobId: "W.G", state: "running", type: "task" }, progress },
        isError: false,
        role: "toolResult",
        timestamp: Date.now(),
        toolCallId: "n1",
        toolName: "task",
      },
      type: "message",
    });
    const grandchild = new Journal(
      "W.G-",
      path.join(stem, "W", "W.G.jsonl"),
      "W.G-session",
      host.write,
      Date.now()
    );
    written(grandchild, "user", "Task W.G", Date.now());
    await viewUntil(host, "W.G running", (at) => stateOf(at, "W.G") === "running");
    return worker;
  }

  /** W's own session's record of its process's end, at `at`. */
  function exited(worker: Journal, at: number): void {
    worker.add(
      { customType: "session_exit", data: { kind: "normal", reason: "dispose" }, type: "custom" },
      at
    );
  }

  test("a worker child whose own session records its exit with its run open ends incomplete at that exit, and its own child with it", async () => {
    const host = await omp("worker-exit", "ses_lc_wexit");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      const worker = await workerWithChild(host);
      const at = Date.now();
      exited(worker, at);
      const read = await viewUntil(
        host,
        "W's exit read",
        (shown) => stateOf(shown, "W") === "incomplete"
      );
      seen = [
        card(read, "W")?.endedAt === at,
        stateOf(read, "W.G"),
        card(read, "W.G")?.endedAt === at,
        statusOf(read, "T"),
      ];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([true, "incomplete", true, "incomplete"]);
  });

  // A run whose session the release does not keep alive, one aborted for good or one that threw
  // before it was ready, has its session disposed, which writes the exit (`task/executor.ts:5436`
  // -> `:3907-3948` -> `:3871` -> `session/agent-session.ts:10036`), before its settled end frame
  // (`task/executor.ts:5583` -> `:3244`); a kept-alive child sends its end frame first, and its
  // exit comes when the release parks it (`:3950-3957`). The end the release judged last shows.
  test.each([
    ["its exit, then its failed end frame", true, "failed"],
    ["its end frame, then its exit", false, "completed"],
  ] as const)(
    "a worker child whose run ends and whose session records its exit, %s, shows the end the release gave its run",
    async (_name, exitFirst, state) => {
      const host = await omp(`exit-order-${exitFirst}`, "ses_lc_exitorder");
      let seen: unknown;
      try {
        await host.main.hook("session_start");
        await replay(host);
        const worker = await workerWithChild(host);
        let ended = 0;
        if (exitFirst) {
          exited(worker, Date.now());
          await viewUntil(host, "W's exit read", (at) => stateOf(at, "W") === "incomplete");
          ended = Date.now();
          lifecycle(host, "W", state, "T");
        } else {
          ended = Date.now();
          lifecycle(host, "W", state, "T");
          await viewUntil(host, "W's end", (at) => stateOf(at, "W") === "completed");
          const at = Date.now() + 1;
          exited(worker, at);
          await viewUntil(host, "W's exit read", (read) => stateOf(read, "W.G") === "incomplete");
        }
        const read = await view(host);
        seen = [stateOf(read, "W"), within(card(read, "W")?.endedAt, ended, ended + 1_000)];
      } finally {
        await stop(host);
      }
      expect(seen).toEqual([state, true]);
    }
  );

  test("a child whose session the release disposes with its run open ends incomplete at the dispose", async () => {
    const host = await omp("dispose-open", "ses_lc_dispose_open");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["C"]);
      const child = await bind(host, "C");
      await child.run("prompt");
      await child.end({ awaitingAsyncWork: true, willContinue: true });
      const before = Date.now();
      await child.dispose();
      const after = Date.now();
      const read = await view(host);
      seen = [
        stateOf(read, "C"),
        within(card(read, "C")?.endedAt, before, after),
        statusOf(read, "T"),
      ];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["incomplete", true, "incomplete"]);
  });

  // A run the release does not keep alive has its session disposed before its end frame
  // (`task/executor.ts:5436` -> `:3907-3948` -> `session/agent-session.ts:10036`, `:10042`, then
  // `task/executor.ts:5583` -> `:3244`).
  test("a bound child whose session the release disposes with its run open, then judges the run failed, reads failed", async () => {
    const host = await omp("dispose-failed", "ses_lc_dispose_failed");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["C"]);
      const child = await bind(host, "C");
      await child.run("prompt");
      await child.end({ awaitingAsyncWork: true, willContinue: true });
      await child.dispose();
      lifecycle(host, "C", "failed", "T");
      const read = await viewUntil(
        host,
        "C's judged end",
        (at) => stateOf(at, "C") !== "incomplete"
      );
      seen = [stateOf(read, "C"), statusOf(read, "T")];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["failed", "failed"]);
  });

  test("each child of one task call starts at its own session's start, not at its call's start, though its job reads running first", async () => {
    const host = await omp("own-starts", "ses_lc_starts");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      const ids = ["A", "B"];
      const pending = ids.map((id, index) => ({
        assignment: `Task ${id}`,
        id,
        index,
        status: "pending",
      }));
      await host.main.call("T", "task", { tasks: ids });
      for (const id of ids) host.jobs.running.push(taskJob(id, "Main"));
      await host.main.result("T", "task", {
        async: { jobId: "A", state: "running", type: "task" },
        progress: pending,
        results: [],
      });
      // Each job reads running as it holds its permit, before the launch makes its session
      // (`task/index.ts:1976-1981`, `task/executor.ts:5122-5135`).
      await host.main.update("T", "task", {
        progress: pending.map((each) => ({ ...each, status: "running" })),
      });
      const aStarted = Date.now();
      lifecycle(host, "A", "started", "T");
      const a = await bind(host, "A");
      await a.run("prompt");
      const aMade = Date.now();
      await until("a later millisecond", () => Date.now() > aMade);
      const bStarted = Date.now();
      lifecycle(host, "B", "started", "T");
      const b = await bind(host, "B");
      await b.run("prompt");
      const read = await view(host);
      seen = [
        within(card(read, "A")?.startedAt, aStarted, bStarted - 1),
        within(card(read, "B")?.startedAt, bStarted),
      ];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([true, true]);
  });

  test("a child whose job held its permit but was cancelled before the release made its session shows no start, never its call's", async () => {
    const host = await omp("no-session", "ses_lc_nosession");
    const seen: unknown[] = [];
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["X"], false);
      await host.main.update("T", "task", {
        progress: [{ assignment: "Task X", id: "X", index: 0, status: "running" }],
      });
      // A task's progress goes out at most twice a second.
      const running = await viewUntil(
        host,
        "X running",
        (read) => stateOf(read, "X") === "running"
      );
      seen.push([stateOf(running, "X"), card(running, "X")?.startedAt]);
      // The release delivers no result of a cancelled job (`async/job-manager.ts:596-598`,
      // `:609-613`); a `wait` on it lists it cancelled (`tools/wait.ts:394`).
      await host.main.call("w1", "wait");
      await host.main.result("w1", "wait", {
        jobs: [deliveredTask("X", "cancelled", 5)],
        op: "wait",
      });
      const ended = await view(host);
      seen.push([stateOf(ended, "X"), card(ended, "X")?.startedAt]);
    } finally {
      await stop(host);
    }
    // The release's own views read a cancelled job's run as cut, never failed: its job list
    // (`modes/controllers/command-controller.ts:2509-2514`) and its task result
    // (`task/result-summary.ts:56-57`).
    expect(seen).toEqual([
      ["running", undefined],
      ["incomplete", undefined],
    ]);
  });

  test.each([
    ["file storage", false],
    ["SQL storage", true],
  ] as const)(
    "a child's start is its own session's header time, the same live, from a stored read after its dispose, and in a read of the whole branch again, under %s",
    async (_name, rows) => {
      const storage = rows ? new RowSessionStorage() : undefined;
      const host = await omp(`header-start-${rows}`, `ses_lc_hstart_${rows}`, { storage });
      const seen: unknown[] = [];
      try {
        await host.main.hook("session_start");
        await replay(host);
        await spawn(host, "T", ["C"]);
        const framed = Date.now();
        await until("a later millisecond", () => Date.now() > framed);
        const child = await bind(host, "C");
        await child.run("prompt");
        const header = child.file.createdAt;
        await child.call("c1", "bash", { command: "date" });
        await child.result("c1", "bash");
        await viewUntil(
          host,
          "C's own session read",
          async (read) => (await pageCalls(host, read, "C"))?.length === 1
        );
        seen.push(card(await view(host), "C")?.startedAt === header);
        await child.end();
        lifecycle(host, "C", "completed", "T");
        await child.dispose();
        // A move along the session's tree reads its branch again, and the child's own session
        // from the storage, its binding gone.
        await host.main.hook("session_tree");
        await viewUntil(
          host,
          "C's own session read again",
          async (read) => (await pageCalls(host, read, "C"))?.length === 1
        );
        seen.push(card(await view(host), "C")?.startedAt === header);
      } finally {
        await stop(host);
      }
      expect(seen).toEqual([true, true]);
    }
  );

  test("after a crash, a ring pruned and made again keeps the end the session's first take-up gave the earlier process's job", async () => {
    const host = await omp("crashed-pruned", "ses_lc_crashed_pruned");
    let seen: unknown;
    try {
      const t0 = Date.now() - 60_000;
      earlierJob(host, t0);
      written(
        host.journalOf(host.current),
        "assistant",
        [{ text: "Waiting.", type: "text" }],
        t0 + 50
      );
      await host.main.hook("session_start");
      await host.main.message({
        content: [{ text: "Still here.", type: "text" }],
        role: "assistant",
        stopReason: "stop",
      });
      // A message the host records under another session prunes this session's ring, which no
      // viewer watches; this session's next message makes it again and takes the session up.
      const other: SessionContext = {
        ...host.context,
        sessionManager: { ...host.context.sessionManager, getSessionId: () => "ses_lc_other" },
      };
      await host.fixture.handlers.get("message_start")?.(
        {
          message: {
            content: [{ text: "Elsewhere", type: "text" }],
            role: "assistant",
            timestamp: Date.now(),
          },
        },
        other
      );
      await host.main.message({
        content: [{ text: "Back.", type: "text" }],
        role: "assistant",
        stopReason: "stop",
      });
      const read = await view(host);
      seen = [statusOf(read, "b0"), endOf(read, "b0") === t0 + 50];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["incomplete", true]);
  });

  test("a /new away from a session whose work runs ends that work, live, when the move arrived", async () => {
    const host = await omp("leave", "ses_lc_leave");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      host.jobs.running.push(bashJob("bg_1", "Main"));
      await host.main.background("b1", "bg_1");
      const left = host.current;
      const arrived = Date.now();
      await host.main.hook("session_before_switch", { reason: "new" });
      const hooked = Date.now();
      // The release cancels the session's jobs, then moves its id (`session/agent-session.ts:
      // 17966`, `:17987`), and sends the move's own event later.
      host.jobs.running = [];
      await until("a later millisecond", () => Date.now() > hooked);
      host.current = `${left}_b`;
      host.live = host.current;
      await host.main.hook("session_switch", {
        previousSessionFile: host.fileOf(left),
        reason: "new",
      });
      await settle();
      const live = viewOf(published(left));
      seen = [statusOf(live, "b1"), within(endOf(live, "b1"), arrived, hooked)];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["incomplete", true]);
  });

  test.each([
    ["file storage", false],
    ["SQL storage", true],
  ] as const)(
    "after a crash during a /new, under %s, a take-up ends the work the move cut at the earlier process's newest record",
    async (_name, rows) => {
      const storage = rows ? new RowSessionStorage() : undefined;
      const session = `ses_lc_leave_r${rows}`;
      const before = await omp(`leave-before-${rows}`, session, { storage });
      let entries: Entry[] = [];
      try {
        await before.main.hook("session_start");
        await replay(before);
        before.jobs.running.push(bashJob("bg_1", "Main"));
        await before.main.background("b1", "bg_1");
        // A later record of the process, so its newest is no record of the job's own.
        await before.main.message({
          content: [{ text: "Waiting.", type: "text" }],
          role: "assistant",
          stopReason: "stop",
        });
        await before.main.hook("session_before_switch", { reason: "new" });
        entries = [...before.journalOf(session).entries];
      } finally {
        await stop(before);
      }
      const newest = Math.max(...entries.map((entry) => Date.parse(String(entry.timestamp))));
      const after = await omp(`leave-after-${rows}`, session, { storage });
      let seen: unknown;
      try {
        after.journalOf(session).entries.push(...entries);
        await after.main.hook("session_start");
        await replay(after);
        const read = await view(after);
        seen = [statusOf(read, "b1"), endOf(read, "b1") === newest];
      } finally {
        await stop(after);
      }
      expect(seen).toEqual(["incomplete", true]);
    }
  );

  test("a switch another extension cancels ends nothing that runs", async () => {
    const host = await omp("leave-cancelled", "ses_lc_leave_c");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      host.jobs.running.push(bashJob("bg_1", "Main"));
      await host.main.background("b1", "bg_1");
      await host.main.hook("session_before_switch", { reason: "new" });
      seen = statusOf(await view(host), "b1");
    } finally {
      await stop(host);
    }
    expect(seen).toBe("in_progress");
  });

  test.each([
    ["file storage", false],
    ["SQL storage", true],
  ] as const)(
    "after a crash, under %s, a take-up ends the earlier process's job at the newest record of any of the session's files, a subagent's included, and a read again moves it no more",
    async (_name, rows) => {
      const storage = rows ? new RowSessionStorage() : undefined;
      const host = await omp(`takeup-newest-${rows}`, `ses_lc_newest_${rows}`, { storage });
      const t0 = Date.now() - 60_000;
      const seen: unknown[] = [];
      try {
        earlierJob(host, t0);
        const cut = earlierTask(host, ["X"], t0 + 2).get("X");
        if (cut === undefined) throw new Error("no child session");
        written(cut, "user", "Task X", t0 + 10);
        written(
          host.journalOf(host.current),
          "assistant",
          [{ text: "Waiting.", type: "text" }],
          t0 + 50
        );
        written(cut, "assistant", [{ text: "working", type: "text" }], t0 + 80);
        await host.main.hook("session_start");
        await replay(host);
        const read = await viewUntil(
          host,
          "X's own session read",
          (at) => card(at, "X")?.endedAt === t0 + 80
        );
        seen.push([statusOf(read, "b0"), endOf(read, "b0")]);
        await host.main.hook("session_tree");
        const again = await viewUntil(
          host,
          "X's own session read again",
          (at) => card(at, "X")?.endedAt === t0 + 80
        );
        seen.push([statusOf(again, "b0"), endOf(again, "b0")]);
      } finally {
        await stop(host);
      }
      expect(seen).toEqual([
        ["incomplete", t0 + 80],
        ["incomplete", t0 + 80],
      ]);
    }
  );

  test.each([
    ["file storage", false],
    ["SQL storage", true],
  ] as const)(
    "after a crash, under %s, a child waiting on its own child ends with it at that child's newest record, the newest of any of the session's files, live and in a read again",
    async (_name, rows) => {
      const storage = rows ? new RowSessionStorage() : undefined;
      const host = await omp(`takeup-waiting-${rows}`, `ses_lc_waiting_${rows}`, { storage });
      const t0 = Date.now() - 60_000;
      const seen: unknown[] = [];
      try {
        const parent = earlierTask(host, ["P"], t0).get("P");
        if (parent === undefined) throw new Error("no child session");
        written(parent, "user", "Task P", t0 + 5);
        const call = [{ arguments: { tasks: ["P.L"] }, id: "tp", name: "task", type: "toolCall" }];
        written(parent, "assistant", call, t0 + 8);
        parent.add(
          {
            message: {
              content: [],
              details: {
                progress: [{ assignment: "Task P.L", id: "P.L", index: 0, status: "running" }],
              },
              isError: false,
              role: "toolResult",
              timestamp: t0 + 10,
              toolCallId: "tp",
              toolName: "task",
            },
            type: "message",
          },
          t0 + 10
        );
        const own = new Journal(
          "P.L-",
          path.join(parent.file.slice(0, -".jsonl".length), "P.L.jsonl"),
          "P.L-session",
          host.write
        );
        written(own, "user", "Task P.L", t0 + 20);
        written(own, "assistant", [{ text: "sleep 900", type: "text" }], t0 + 90);
        await host.main.hook("session_start");
        await replay(host);
        const ends = async () => {
          const read = await viewUntil(host, "P.L's own session read", (at) => {
            const own = card(at, "P.L");
            return own?.startedAt === t0 + 20 && own.endedAt !== undefined;
          });
          return [card(read, "P")?.endedAt, card(read, "P.L")?.endedAt];
        };
        seen.push(await ends());
        await host.main.hook("session_tree");
        seen.push(await ends());
      } finally {
        await stop(host);
      }
      expect(seen).toEqual([
        [t0 + 90, t0 + 90],
        [t0 + 90, t0 + 90],
      ]);
    }
  );

  // The record that starts a wake turn has the shape of one a run takes in mid-turn: a custom
  // message the run takes as its input (`session/agent-session.ts:6531-6537`), an IRC wake's and a
  // mid-run interrupt's alike (`session/irc-bridge.ts:299-351`). Only an end of the run before
  // tells them apart.
  test.each([
    ["after the take-up ended the run before, starts a later run there", true],
    [
      "that the earlier process wrote while no record ended the run before, reads as part of it",
      false,
    ],
  ] as const)("after a crash, a child's wake record %s", async (_name, afterTakeUp) => {
    const host = await omp(`wake-merge-${afterTakeUp}`, `ses_lc_wake_merge_${afterTakeUp}`);
    const t0 = Date.now() - 60_000;
    const wake = (journal: Journal, at: number) =>
      journal.add(
        {
          content: "Again",
          customType: "irc:incoming",
          display: true,
          startedTurn: true,
          type: "custom_message",
        },
        at
      );
    const working = (journal: Journal, at: number) =>
      journal.add(
        {
          message: {
            content: [{ arguments: {}, id: `r${at}`, name: "read", type: "toolCall" }],
            role: "assistant",
            stopReason: "toolUse",
            timestamp: at,
          },
          type: "message",
        },
        at
      );
    let seen: unknown;
    try {
      const own = earlierTask(host, ["X"], t0).get("X");
      if (own === undefined) throw new Error("no child session");
      written(own, "user", "Task X", t0 + 10);
      working(own, t0 + 20);
      if (!afterTakeUp) {
        wake(own, t0 + 30);
        working(own, t0 + 40);
      }
      await host.main.hook("session_start");
      await replay(host);
      const taken = await viewUntil(
        host,
        "X's own session read",
        (at) => card(at, "X")?.endedAt === t0 + (afterTakeUp ? 20 : 40)
      );
      const woken = Date.now();
      if (afterTakeUp) {
        // A revive opens X's session again and runs its wake turn, whose input is the record.
        const revived = await bind(host, "X", { file: own });
        await revived.run("revive");
        lifecycle(host, "X", "started", "T");
        await revived.hook("agent_start");
        const message = {
          content: "Again",
          customType: "irc:incoming",
          display: true,
          role: "custom",
        };
        await revived.hook("message_start", { message: { ...message, timestamp: woken } });
        wake(own, woken);
        await revived.hook("message_end", {
          message: { ...message, startedTurn: true, timestamp: woken },
        });
      }
      const read = await viewUntil(host, "X read again", (at) =>
        afterTakeUp ? card(at, "X")?.startedAt === woken : card(at, "X") !== undefined
      );
      await host.main.hook("session_tree");
      const again = await view(host);
      seen = [
        [stateOf(taken, "X"), card(taken, "X")?.startedAt, card(taken, "X")?.endedAt],
        [stateOf(read, "X"), card(read, "X")?.startedAt],
        [stateOf(again, "X"), card(again, "X")?.startedAt],
      ];
      expect(seen).toEqual(
        afterTakeUp
          ? [
              ["incomplete", t0 + 10, t0 + 20],
              ["running", woken],
              ["running", woken],
            ]
          : [
              ["incomplete", t0 + 10, t0 + 40],
              ["incomplete", t0 + 10],
              ["incomplete", t0 + 10],
            ]
      );
    } finally {
      await stop(host);
    }
  });

  test("a wake of a child whose run was cancelled before its turn started runs a run of its own in the process that saw it, live and in a read again, and reads as part of that run only after a restart", async () => {
    const root = scratch();
    const session = "ses_lc_wake_live";
    const first = await omp("wake-live-1", session, { root });
    let seen: unknown;
    let made = Number.NaN;
    let woken = Number.NaN;
    let entries: readonly Entry[] = [];
    try {
      await first.main.hook("session_start");
      await replay(first);
      await spawn(first, "T", ["X"]);
      const child = await bind(first, "X");
      made = child.file.createdAt ?? Number.NaN;
      // The move's cancel ends X before its turn started, so X wrote no record.
      lifecycle(first, "X", "aborted", "T");
      await viewUntil(first, "X's end frame", (at) => stateOf(at, "X") === "incomplete");
      woken = await past(Date.now());
      lifecycle(first, "X", "started", "T");
      await child.run("wake");
      const message = {
        content: "Again",
        customType: "irc:incoming",
        display: true,
        role: "custom",
      };
      await child.hook("message_start", { message: { ...message, timestamp: woken } });
      child.file.add(
        {
          content: "Again",
          customType: "irc:incoming",
          display: true,
          startedTurn: true,
          type: "custom_message",
        },
        woken
      );
      await child.hook("message_end", {
        message: { ...message, startedTurn: true, timestamp: woken },
      });
      const live = await viewUntil(
        first,
        "X's wake run",
        (at) => card(at, "X")?.startedAt === woken
      );
      await first.main.hook("session_tree");
      const again = await view(first);
      seen = [
        [stateOf(live, "X"), card(live, "X")?.startedAt],
        [stateOf(again, "X"), card(again, "X")?.startedAt],
      ];
      entries = [...first.journalOf(session).entries];
    } finally {
      await stop(first);
    }
    const second = await omp("wake-live-2", session, { root });
    try {
      second.journalOf(session).entries.push(...entries);
      await second.main.hook("session_start");
      await replay(second);
      const read = await viewUntil(
        second,
        "X's records read",
        (at) => card(at, "X")?.endedAt === woken
      );
      seen = [...(seen as unknown[]), [stateOf(read, "X"), card(read, "X")?.startedAt]];
    } finally {
      await stop(second);
    }
    expect(seen).toEqual([
      ["running", woken],
      ["running", woken],
      ["incomplete", made],
    ]);
  });

  test.each([
    ["crashes", false],
    ["exits", true],
  ] as const)(
    "a job no record ends moves its end at each restart to the newest record before it, never earlier, to the exit where the process before %s, and an end a record holds stays",
    async (_name, exits) => {
      const id = `ses_lc_restarts_${exits}`;
      const take = async (
        name: string,
        entries: readonly Entry[],
        more?: (host: Host) => Promise<void>
      ) => {
        const host = await omp(`${name}-${exits}`, id);
        try {
          host.journalOf(id).entries.push(...entries);
          await host.main.hook("session_start");
          await replay(host);
          const read = await view(host);
          const ends = [endOf(read, "b0"), statusOf(read, "b1"), endOf(read, "b1")];
          await more?.(host);
          return { ends, entries: [...host.journalOf(id).entries] };
        } finally {
          await stop(host);
        }
      };
      const first = await omp(`restarts-1-${exits}`, id);
      let entries: Entry[] = [];
      let ended: number | undefined;
      try {
        await first.main.hook("session_start");
        await replay(first);
        first.jobs.running.push(bashJob("bg_0", "Main"), bashJob("bg_1", "Main"));
        await first.main.background("b0", "bg_0");
        await first.main.background("b1", "bg_1");
        first.jobs.running = first.jobs.running.filter((job) => job.id !== "bg_0");
        await first.main.jobsEnded([
          { id: "bg_0", jobId: "bg_0", status: "completed", type: "bash" },
        ]);
        ended = endOf(await view(first), "b0");
        entries = [...first.journalOf(id).entries];
      } finally {
        await stop(first);
      }
      /** The newest record of `all`, by its own stamp, whatever its place. */
      const newestOf = (all: readonly Entry[]) =>
        Math.max(...all.map((entry) => Date.parse(String(entry.timestamp))));
      let last = Number.NaN;
      const second = await take("restarts-2", entries, async (host) => {
        await host.main.message({
          content: [{ text: "Later.", type: "text" }],
          role: "assistant",
          stopReason: "stop",
        });
        last = Date.now() + 1;
        if (exits) {
          // The exit's entry lands after the time it records, so it is the newest record and
          // the exit's own time differs from it.
          const data = { kind: "normal", reason: "exit", recordedAt: new Date(last).toISOString() };
          host.journalOf(id).add({ customType: "session_exit", data, type: "custom" }, last + 5);
        } else {
          last = newestOf(host.journalOf(id).entries);
        }
      });
      const third = await take("restarts-3", second.entries);
      const fourth = await take("restarts-4", third.entries);
      expect([second.ends, third.ends, fourth.ends]).toEqual([
        [ended, "incomplete", newestOf(entries)],
        [ended, "incomplete", last],
        [ended, "incomplete", last],
      ]);
    }
  );

  test("after a switch another extension cancelled and later turns, a take-up after a crash ends the work still running at the earlier process's newest record, not at the cancelled switch", async () => {
    const before = await omp("leave-cancelled-crash", "ses_lc_leave_cc");
    let entries: Entry[] = [];
    let cancelled = Number.NaN;
    try {
      await before.main.hook("session_start");
      await replay(before);
      before.jobs.running.push(bashJob("bg_1", "Main"));
      await before.main.background("b1", "bg_1");
      cancelled = Date.now();
      await before.main.hook("session_before_switch", { reason: "new" });
      await until("a later millisecond", () => Date.now() > cancelled);
      await before.main.message({
        content: [{ text: "Still here.", type: "text" }],
        role: "assistant",
        stopReason: "stop",
      });
      entries = [...before.journalOf("ses_lc_leave_cc").entries];
    } finally {
      await stop(before);
    }
    const newest = Date.parse(String(entries.at(-1)?.timestamp));
    const after = await omp("leave-cancelled-crash-after", "ses_lc_leave_cc");
    let seen: unknown;
    try {
      after.journalOf("ses_lc_leave_cc").entries.push(...entries);
      await after.main.hook("session_start");
      await replay(after);
      const read = await view(after);
      seen = [statusOf(read, "b1"), endOf(read, "b1") === newest, newest > cancelled];
    } finally {
      await stop(after);
    }
    expect(seen).toEqual(["incomplete", true, true]);
  });

  test("a switch another extension cancelled, then a /new: the /new's cut ends the work, not the cancelled switch", async () => {
    const host = await omp("leave-cancelled-then-new", "ses_lc_leave_cn");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      host.jobs.running.push(bashJob("bg_1", "Main"));
      await host.main.background("b1", "bg_1");
      const left = host.current;
      const cancelled = Date.now();
      await host.main.hook("session_before_switch", { reason: "new" });
      await until("a later millisecond", () => Date.now() > cancelled + 1);
      await host.main.message({
        content: [{ text: "Still here.", type: "text" }],
        role: "assistant",
        stopReason: "stop",
      });
      const moving = Date.now();
      await host.main.hook("session_before_switch", { reason: "new" });
      host.jobs.running = [];
      host.current = `${left}_b`;
      host.live = host.current;
      await host.main.hook("session_switch", {
        previousSessionFile: host.fileOf(left),
        reason: "new",
      });
      const moved = Date.now();
      await settle();
      const live = viewOf(published(left));
      seen = [statusOf(live, "b1"), within(endOf(live, "b1"), moving, moved)];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["incomplete", true]);
  });

  /** The host's `/resume` from the session it is on to `session`, each hook at its time. */
  async function resume(host: Host, session: string): Promise<void> {
    const left = host.current;
    await host.main.hook("session_before_switch", {
      reason: "resume",
      targetSessionFile: host.fileOf(session),
    });
    host.current = session;
    host.live = session;
    await host.main.hook("session_switch", {
      previousSessionFile: host.fileOf(left),
      reason: "resume",
    });
  }

  /** The time once the clock is past `at`, so a record dated then comes after one dated `at`. */
  async function past(at: number): Promise<number> {
    await until("a later millisecond", () => Date.now() > at);
    return Date.now();
  }

  test("an aborted end frame after a child's completed reply, sent while the host is on another session, ends the child incomplete at its reply once the host is back", async () => {
    const host = await omp("aborted-away", "ses_lc_aborted_away1");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["C"]);
      const child = await bind(host, "C");
      await child.run("prompt");
      await child.end();
      const replied = await viewUntil(host, "C completed", (at) =>
        stateOf(at, "C") === "completed" ? at : undefined
      );
      const ended = card(replied, "C")?.endedAt;
      await resume(host, "ses_lc_aborted_away2");
      lifecycle(host, "C", "aborted", "T");
      await resume(host, "ses_lc_aborted_away1");
      const back = await viewUntil(host, "C incomplete", (at) => stateOf(at, "C") === "incomplete");
      seen = [stateOf(back, "C"), card(back, "C")?.endedAt === ended];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["incomplete", true]);
  });

  /** The worker child W of the session's `task` call T, whose first run ended, and whose wake's
   *  run started W.H in the background, as W's own file records it: W's own file and W.H's. The
   *  host's list holds none of their jobs, as past its retention once a move away came. */
  async function wokenWorker(
    host: Host
  ): Promise<{ readonly worker: Journal; readonly own: Journal }> {
    await spawn(host, "T", ["W"], false);
    const worker = workerFile(host, "W");
    const made = Date.now() - 1_000;
    worker.add(
      { message: { content: "Task W", role: "user", timestamp: made }, type: "message" },
      made
    );
    lifecycle(host, "W", "started", "T");
    worker.add({
      message: {
        content: [{ text: "Done.", type: "text" }],
        role: "assistant",
        stopReason: "stop",
        timestamp: Date.now(),
      },
      type: "message",
    });
    lifecycle(host, "W", "completed", "T");
    host.jobs.running.length = 0;
    const woken = await past(Date.now());
    worker.add(
      {
        content: "Again",
        customType: "irc:incoming",
        display: true,
        startedTurn: true,
        type: "custom_message",
      },
      woken
    );
    lifecycle(host, "W", "started", "T");
    recordCall(worker, "n2", "task", {
      async: { jobId: "W.H", state: "running", type: "task" },
      progress: [{ assignment: "Sleep", id: "W.H", status: "running" }],
      results: [],
    });
    const own = new Journal("WH-", path.join(worker.file.slice(0, -6), "W.H.jsonl"), "W.H-session");
    own.add({
      message: { content: "Sleep", role: "user", timestamp: Date.now() },
      type: "message",
    });
    await viewUntil(host, "W.H running", (at) => stateOf(at, "W.H") === "running");
    return { own, worker };
  }

  // The release registers a wake as a job of the session (`task/executor.ts:3553-3581` at the
  // pinned tag), so the move's cancel ends that run of W alone; the work it started runs on.
  test("back on a session after `/resume` away past the list's retention, the work a worker child's wake started runs on, as this process saw that wake start, live and after a reload", async () => {
    const host = await omp("worker-wake-away", "ses_lc_wwake1");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      await wokenWorker(host);
      await resume(host, "ses_lc_wwake2");
      await resume(host, "ses_lc_wwake1");
      const back = await view(host);
      const live = liveView(host);
      await reload(host);
      const reloaded = await view(host);
      seen = [
        stateOf(back, "W"),
        stateOf(back, "W.H"),
        stateOf(live, "W.H"),
        stateOf(reloaded, "W.H"),
      ];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["incomplete", "running", "running", "running"]);
  });

  test("back on a session after `/resume` away, the work a worker child's wake started that ended while the host was away reads ended at its own last reply, as its own file records that end", async () => {
    const host = await omp("worker-wake-ended", "ses_lc_wwake_end1");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      const { own } = await wokenWorker(host);
      await resume(host, "ses_lc_wwake_end2");
      const replied = await past(Date.now());
      own.add(
        {
          message: {
            content: [{ text: "Slept.", type: "text" }],
            role: "assistant",
            stopReason: "stop",
            timestamp: replied,
          },
          type: "message",
        },
        replied
      );
      own.add({
        customType: "session_exit",
        data: { kind: "normal", reason: "dispose", recordedAt: new Date().toISOString() },
        type: "custom",
      });
      await resume(host, "ses_lc_wwake_end1");
      const back = await viewUntil(host, "W.H ended", (at) => stateOf(at, "W.H") !== "running");
      seen = [stateOf(back, "W.H"), card(back, "W.H")?.endedAt === replied];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["completed", true]);
  });

  test("a process that never saw a worker child start ends at its take-up the work that child's wake started", async () => {
    const root = scratch();
    const session = "ses_lc_wwake_other";
    const first = await omp("worker-wake-first", session, { root });
    let entries: readonly Entry[] = [];
    try {
      await first.main.hook("session_start");
      await replay(first);
      await wokenWorker(first);
      entries = [...first.journalOf(session).entries];
    } finally {
      await stop(first);
    }
    const second = await omp("worker-wake-second", session, { root });
    let seen: unknown;
    try {
      second.journalOf(session).entries.push(...entries);
      await second.main.hook("session_start");
      await replay(second);
      const read = await viewUntil(second, "W.H read", (at) => stateOf(at, "W.H") !== "absent");
      seen = stateOf(read, "W.H");
    } finally {
      await stop(second);
    }
    expect(seen).toBe("incomplete");
  });

  /** An irc message that starts a turn of W's own: a wake. */
  const wake = { content: "Again", customType: "irc:incoming", display: true, startedTurn: true };

  // The move's cancel ends the wake's run of W, whose end frame the release sends then; another
  // process that takes the session up meanwhile runs W again, which starts W.H2 there, and is
  // killed with no exit. This process saw that run start nowhere, though it may wake W again.
  test.each([
    ["", "else", false],
    [", though this process wakes that child again before it comes back", "again", true],
  ] as const)(
    "back on a session after `/resume` away past the list's retention, the work another process's run of a worker child started while the host was away ends at the take-up%s, while the work of the wake's run this process saw runs on",
    async (_case, name, wakesAgain) => {
      const host = await omp(`worker-wake-${name}`, `ses_lc_wwake_${name}1`);
      let seen: unknown;
      try {
        await host.main.hook("session_start");
        await replay(host);
        const { worker } = await wokenWorker(host);
        await resume(host, `ses_lc_wwake_${name}2`);
        lifecycle(host, "W", "aborted", "T");
        worker.add({ ...wake, type: "custom_message" }, await past(Date.now()));
        recordCall(worker, "n3", "task", {
          async: { jobId: "W.H2", state: "running", type: "task" },
          progress: [{ assignment: "Sleep", id: "W.H2", status: "running" }],
          results: [],
        });
        if (wakesAgain) {
          worker.add({ ...wake, type: "custom_message" }, await past(Date.now()));
          lifecycle(host, "W", "started", "T");
        }
        await resume(host, `ses_lc_wwake_${name}1`);
        const back = await viewUntil(host, "W.H2 read", (at) => stateOf(at, "W.H2") !== "absent");
        seen = [stateOf(back, "W.H"), stateOf(back, "W.H2")];
      } finally {
        await stop(host);
      }
      expect(seen).toEqual(["running", "incomplete"]);
    }
  );

  // The case above with W bound in this process: its binding goes on past the move's cancel of
  // its wake's run, so the records it writes until that binding stops are this process's own, but
  // that run, once ended, owns no work begun after its end, as another process's run of W starts
  // W.H2.
  test("back on a session after `/resume` away past the list's retention, the work another process's run of a bound child started while the host was away ends at the take-up, while the work of the wake's run this process saw runs on", async () => {
    const host = await omp("bound-wake-other", "ses_lc_bwake_other1");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["W"]);
      const worker = await bind(host, "W");
      await worker.run("prompt");
      await worker.end();
      lifecycle(host, "W", "completed", "T");
      host.jobs.running.length = 0;
      lifecycle(host, "W", "started", "T");
      await worker.run("wake");
      await worker.call("n2", "task", { tasks: ["W.H"] });
      await worker.result("n2", "task", {
        async: { jobId: "W.H", state: "running", type: "task" },
        progress: [{ assignment: "Sleep", id: "W.H", status: "running" }],
        results: [],
      });
      const own = new Journal("WH-", path.join(worker.file.file.slice(0, -6), "W.H.jsonl"), "W.H");
      own.add({
        message: { content: "Sleep", role: "user", timestamp: Date.now() },
        type: "message",
      });
      await viewUntil(host, "W.H running", (at) => stateOf(at, "W.H") === "running");
      await resume(host, "ses_lc_bwake_other2");
      await worker.end({ stopReason: "aborted" });
      lifecycle(host, "W", "aborted", "T");
      worker.file.add({ ...wake, type: "custom_message" }, await past(Date.now()));
      recordCall(worker.file, "n3", "task", {
        async: { jobId: "W.H2", state: "running", type: "task" },
        progress: [{ assignment: "Sleep", id: "W.H2", status: "running" }],
        results: [],
      });
      await resume(host, "ses_lc_bwake_other1");
      const back = await viewUntil(host, "W.H2 read", (at) => stateOf(at, "W.H2") !== "absent");
      seen = [stateOf(back, "W.H"), stateOf(back, "W.H2")];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["running", "incomplete"]);
  });

  // The runs past those the process keeps whole stay apart, so the time between two of them,
  // while another process served the session, is no run of this process's.
  test("back on a session after `/resume` away, the work another process's run of a worker child started while the host was away ends at the take-up, though this process woke that child again more times than the runs it keeps whole", async () => {
    const host = await omp("worker-wake-gap", "ses_lc_wwake_gap1");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      const { worker } = await wokenWorker(host);
      await resume(host, "ses_lc_wwake_gap2");
      lifecycle(host, "W", "aborted", "T");
      worker.add({ ...wake, type: "custom_message" }, await past(Date.now()));
      recordCall(worker, "n3", "task", {
        async: { jobId: "W.H2", state: "running", type: "task" },
        progress: [{ assignment: "Sleep", id: "W.H2", status: "running" }],
        results: [],
      });
      for (let index = 0; index < 9; index += 1) {
        worker.add({ ...wake, type: "custom_message" }, await past(Date.now()));
        lifecycle(host, "W", "started", "T");
        lifecycle(host, "W", "completed", "T");
      }
      await resume(host, "ses_lc_wwake_gap1");
      const back = await viewUntil(host, "W.H2 read", (at) => stateOf(at, "W.H2") !== "absent");
      seen = [stateOf(back, "W.H"), stateOf(back, "W.H2")];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["running", "incomplete"]);
  });

  // The process keeps a subagent's eight newest runs; the work a wake run started stays this
  // process's once the process let go of that run.
  test("back on a session after `/resume` away past the list's retention, the work a worker child's wake started runs on after that child woke more times than the runs the process keeps of it", async () => {
    const host = await omp("worker-wake-many", "ses_lc_wwake_many1");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      const { worker } = await wokenWorker(host);
      lifecycle(host, "W", "completed", "T");
      for (let index = 0; index < 8; index += 1) {
        worker.add({ ...wake, type: "custom_message" }, await past(Date.now()));
        lifecycle(host, "W", "started", "T");
        lifecycle(host, "W", "completed", "T");
      }
      await resume(host, "ses_lc_wwake_many2");
      await resume(host, "ses_lc_wwake_many1");
      seen = stateOf(await view(host), "W.H");
    } finally {
      await stop(host);
    }
    expect(seen).toBe("running");
  });

  // W's first wake spawns W.H, bound in this process, and ends; W.H's first run then starts the
  // background job J and parks at a terminal `yield` on it, to go on from it with a notice turn
  // (`task/executor.ts:2143-2150`, `:2845-2868`), and W wakes again. J began between W's two
  // wakes, in no run of W's, so only W.H's run owns it; the move's cancel ends W's second wake
  // alone, so W.H and J run on across the move away and back.
  test("back on a session after `/resume` away past the list's retention, the background job a child's own child started between two wakes of that child, and parked its first run at a terminal yield on, reads in progress on its page", async () => {
    const host = await omp("parked-own-child", "ses_lc_parked_own1");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["W"]);
      const worker = await bind(host, "W");
      await worker.run("prompt");
      await worker.end();
      lifecycle(host, "W", "completed", "T");
      lifecycle(host, "W", "started", "T");
      await worker.run("wake");
      await worker.delegate("n1", ["W.H"]);
      lifecycleOn(worker, "W.H", "started", "n1");
      const own = await bind(host, "W.H", { parent: worker });
      await own.run("prompt");
      await worker.end();
      lifecycle(host, "W", "completed", "T");
      await past(Date.now());
      await own.background("j1", "bg_j");
      const reply = {
        completedAt: Date.now(),
        content: [{ arguments: { data: {} }, id: "y1", name: "yield", type: "toolCall" }],
        role: "assistant",
        stopReason: "toolUse",
      };
      await own.message(reply);
      await own.result("y1", "yield");
      const yielded = { content: [], details: {}, isError: false, role: "toolResult" };
      await own.hook("agent_end", {
        messages: [reply, { ...yielded, toolCallId: "y1", toolName: "yield" }],
      });
      const parked = await pageStatus(host, await view(host), "W.H", "j1");
      await past(Date.now());
      lifecycle(host, "W", "started", "T");
      await worker.run("wake");
      host.jobs.running = [];
      host.jobs.recent = [];
      await resume(host, "ses_lc_parked_own2");
      await worker.end({ stopReason: "aborted" });
      lifecycle(host, "W", "aborted", "T");
      await resume(host, "ses_lc_parked_own1");
      const back = await viewUntil(host, "W.H read", (at) => stateOf(at, "W.H") !== "absent");
      seen = [parked, await pageStatus(host, back, "W.H", "j1")];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["in_progress", "in_progress"]);
  });

  test("a same-file reload in the other session keeps a never-launched child of the first ended at the move's cut, though a child of its name starts there", async () => {
    const host = await omp("reload-other", "ses_lc_reload_other1");
    let seen: unknown;
    try {
      await host.main.hook("session_start");
      await replay(host);
      await spawn(host, "T", ["A"], false);
      const cut = await past(Date.now());
      await resume(host, "ses_lc_reload_other2");
      await spawn(host, "U", ["C", "A"]);
      await reload(host);
      await resume(host, "ses_lc_reload_other1");
      const back = await viewUntil(host, "A incomplete", (at) => stateOf(at, "A") === "incomplete");
      seen = [card(back, "A")?.startedAt, within(card(back, "A")?.endedAt, cut, Date.now())];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([undefined, true]);
  });

  // The bound of the earlier processes' records: a record dated in a time this process served the
  // session is its own, and any other dated before the current serving's start an earlier
  // process's (B and C below are two processes).
  test("a /resume to a session another process took up after this one loaded, and ran a background job in until a kill, ends that job at that process's newest record, not at the job's own start", async () => {
    const host = await omp("bound-resumed", "ses_lc_bound_a1");
    let seen: unknown;
    let newest = Number.NaN;
    try {
      await host.main.hook("session_start");
      const loaded = Date.now();
      const other = host.journalOf("ses_lc_bound_a2");
      written(other, "user", "Resumed.", loaded + 1);
      foreignJob(other, "b1", "bg_1", loaded + 2);
      newest = loaded + 6;
      written(other, "assistant", [{ text: "Waiting.", type: "text" }], newest);
      await past(newest);
      await resume(host, "ses_lc_bound_a2");
      const read = await view(host);
      seen = [statusOf(read, "b1"), endOf(read, "b1")];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["incomplete", newest]);
  });

  test.each([
    ["an id heal while a turn runs", true],
    ["a /resume away and back past the list's retention", false],
  ] as const)(
    "after a crash, a take-up at %s ends the earlier process's job at that process's newest record, not at a later record of this process's own child",
    async (_name, heal) => {
      const session = `ses_lc_bound_b_${heal}`;
      const host = await omp(`bound-own-child-${heal}`, session, { lazy: heal });
      const t0 = Date.now() - 60_000;
      let seen: unknown;
      try {
        earlierJob(host, t0);
        written(
          host.journalOf(session),
          "assistant",
          [{ text: "Waiting.", type: "text" }],
          t0 + 200
        );
        await host.main.hook("session_start");
        if (heal) await host.main.hook("agent_start");
        await spawn(host, "tk", ["K"]);
        const child = await bind(host, "K");
        await child.run("prompt");
        await child.message({
          content: [{ text: "Working.", type: "text" }],
          role: "assistant",
          stopReason: "toolUse",
        });
        if (heal) {
          host.live = session;
          host.intervals[0]?.();
          await until("the healed session's control subject", () =>
            natsState.controls.has(agentStreamControlSubject(session))
          );
        } else {
          await resume(host, `${session}_away`);
          await child.end({ stopReason: "aborted" });
          host.jobs.running = [];
          await resume(host, session);
        }
        const read = await viewUntil(
          host,
          "K's own session read",
          (at) => card(at, "K")?.startedAt === child.file.createdAt
        );
        seen = [statusOf(read, "b0"), endOf(read, "b0")];
      } finally {
        await stop(host);
      }
      expect(seen).toEqual(["incomplete", t0 + 200]);
    }
  );

  test("back on a session another process resumed after this one left it, and ran a background job in until a kill, the take-up ends that job at that process's newest record", async () => {
    const host = await omp("bound-returned", "ses_lc_bound_d1");
    let seen: unknown;
    let newest = Number.NaN;
    try {
      await host.main.hook("session_start");
      await host.main.message({
        content: [{ text: "Here.", type: "text" }],
        role: "assistant",
        stopReason: "stop",
      });
      await resume(host, "ses_lc_bound_d2");
      const left = Date.now();
      const other = host.journalOf("ses_lc_bound_d1");
      written(other, "user", "Resumed.", left + 1);
      foreignJob(other, "bx", "bg_x", left + 2);
      newest = left + 6;
      written(other, "assistant", [{ text: "Waiting.", type: "text" }], newest);
      await past(newest);
      await resume(host, "ses_lc_bound_d1");
      const read = await view(host);
      seen = [statusOf(read, "bx"), endOf(read, "bx")];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["incomplete", newest]);
  });

  /** The words of each message `at` shows, oldest first. */
  function said(at: View): string[] {
    return at.frames.flatMap((frame) =>
      frame.kind === "message"
        ? frame.message.parts.flatMap((part) => (part.type === "text" ? [part.text] : []))
        : []
    );
  }

  test("back on a session a viewer kept, whose branch another process moved back past the view's newest entry while the host was away, the view is replaced by the branch it moved to", async () => {
    const host = await omp("kept-moved", "ses_lc_kept_moved1");
    let seen: unknown;
    try {
      const journal = host.journalOf("ses_lc_kept_moved1");
      written(journal, "user", "Build it.", Date.now() - 1_000);
      await host.main.hook("session_start");
      await replay(host);
      await host.main.background("b1", "bg_1");
      await host.main.message({
        content: [{ text: "Waiting.", type: "text" }],
        role: "assistant",
        stopReason: "stop",
      });
      // What the viewer was shown live, each message once: a replay now would move the host's read
      // of the leaf on.
      const kept = [...new Set(said(liveView(host)))];
      await resume(host, "ses_lc_kept_moved2");
      // The branch goes on from the entry before the view's newest, which the host read as the
      // session's leaf as that newest message started.
      journal.entries.pop();
      written(journal, "assistant", [{ text: "Moved.", type: "text" }], await past(Date.now()));
      await resume(host, "ses_lc_kept_moved1");
      seen = [kept, said(await view(host))];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([["Waiting."], ["Build it.", "Moved."]]);
  });

  test("back on a session a viewer kept while it held no entry, the view takes the records another process wrote while the host was away, and the take-up ends that process's job", async () => {
    const host = await omp("kept-empty", "ses_lc_kept_empty1");
    let seen: unknown;
    let newest = Number.NaN;
    try {
      await host.main.hook("session_start");
      await replay(host);
      await resume(host, "ses_lc_kept_empty2");
      const left = Date.now();
      const other = host.journalOf("ses_lc_kept_empty1");
      written(other, "user", "Resumed.", left + 1);
      foreignJob(other, "bx", "bg_x", left + 2);
      newest = left + 6;
      written(other, "assistant", [{ text: "Waiting.", type: "text" }], newest);
      await past(newest);
      await resume(host, "ses_lc_kept_empty1");
      const back = await view(host);
      seen = [said(back), statusOf(back, "bx"), endOf(back, "bx")];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([["Resumed.", "Waiting."], "incomplete", newest]);
  });

  /** The earlier process's `session_exit`, recorded at `at`, which it appended to the session's
   *  stored transcript after this process took the session up: the release keeps it as a side
   *  branch off `parentId` (`session/session-manager.ts:3500-3546`), so no branch the host gives
   *  holds it. */
  function exitAppended(host: Host, parentId: string | undefined, at: number): void {
    const recordedAt = new Date(at).toISOString();
    const entry = {
      customType: "session_exit",
      data: { kind: "signal", reason: "sigterm", recordedAt },
      id: "late-exit",
      parentId: parentId ?? null,
      timestamp: recordedAt,
      type: "custom",
    };
    host.write(host.fileOf(host.current), `${JSON.stringify(entry)}\n`);
  }

  /** The earlier process's job `b0` and its newest record at `t0 + 900`, the id of that record. */
  function crashedJob(host: Host, t0: number): string | undefined {
    earlierJob(host, t0);
    const journal = host.journalOf(host.current);
    written(journal, "assistant", [{ text: "Waiting.", type: "text" }], t0 + 900);
    return journal.entries.at(-1)?.id;
  }

  /** A message this process writes, after which it reads the session's storage again. */
  function stillHere(host: Host): Promise<void> {
    return host.main.message({
      content: [{ text: "Still here.", type: "text" }],
      role: "assistant",
      stopReason: "stop",
    });
  }

  test.each([
    ["file storage", false],
    ["SQL storage", true],
  ] as const)(
    "an exit the earlier process appends after this one took the session up, under %s, ends that process's open job at the time it recorded, read from the session's storage off the branch",
    async (_name, rows) => {
      const storage = rows ? new RowSessionStorage() : undefined;
      const host = await omp(`late-exit-${rows}`, `ses_lc_late_exit_${rows}`, { storage });
      const t0 = Date.now() - 60_000;
      let seen: unknown;
      let exited = Number.NaN;
      try {
        const parent = crashedJob(host, t0);
        await host.main.hook("session_start");
        await replay(host);
        const taken = endOf(await view(host), "b0");
        exited = Date.now();
        exitAppended(host, parent, exited);
        await stillHere(host);
        const read = await viewUntil(
          host,
          "the exit read off the branch",
          (at) => endOf(at, "b0") !== taken
        );
        seen = [taken, statusOf(read, "b0"), endOf(read, "b0")];
      } finally {
        await stop(host);
      }
      expect(seen).toEqual([t0 + 900, "incomplete", exited]);
    }
  );

  // The release loads the extensions before it starts the session (`sdk.ts:2386`), so the earlier
  // process can append its exit between this binding's load and its `session_start`.
  test("an exit the earlier process appends after this process loaded and before its session_start still dates that process's open job", async () => {
    const host = await omp("seam-exit", "ses_lc_seam_exit");
    const t0 = Date.now() - 60_000;
    let seen: unknown;
    let exited = Number.NaN;
    try {
      const parent = crashedJob(host, t0);
      exited = await past(Date.now());
      exitAppended(host, parent, exited);
      await host.main.hook("session_start");
      await replay(host);
      const read = await viewUntil(
        host,
        "b0's end at the exit",
        (at) => endOf(at, "b0") === exited
      );
      seen = [statusOf(read, "b0"), endOf(read, "b0")];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["incomplete", exited]);
  });

  test("an exit the earlier process appends after this one took the session up ends none of the work this process started before it: a bash job this process backgrounded runs on", async () => {
    const host = await omp("late-exit-own", "ses_lc_late_exit_own");
    const t0 = Date.now() - 60_000;
    let seen: unknown;
    try {
      const parent = crashedJob(host, t0);
      await host.main.hook("session_start");
      await replay(host);
      host.jobs.running.push(bashJob("bg_2", "Main"));
      await host.main.background("b2", "bg_2");
      const exited = await past(Date.now());
      exitAppended(host, parent, exited);
      await stillHere(host);
      const read = await viewUntil(
        host,
        "the exit read off the branch",
        (at) => endOf(at, "b0") === exited
      );
      seen = [statusOf(read, "b2"), statusOf(read, "b0")];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["in_progress", "incomplete"]);
  });

  // The release loads the extensions (`sdk.ts:2386`) before it writes records of its own on a
  // resume, an interrupted turn's end or the session's model among them (`:2525-2537`,
  // `:5591-5596`), and before `session_start`.
  test("a record this process writes on a resume between its load and its session_start is its own: the take-up ends the earlier process's job at that process's newest record", async () => {
    const host = await omp("load-start", "ses_lc_load_start");
    const t0 = Date.now() - 60_000;
    let seen: unknown;
    try {
      crashedJob(host, t0);
      const resumed = await past(Date.now());
      host.journalOf(host.current).add({ model: "stand-in/model", type: "model_change" }, resumed);
      await past(resumed);
      await host.main.hook("session_start");
      await replay(host);
      const read = await view(host);
      seen = [statusOf(read, "b0"), endOf(read, "b0")];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual(["incomplete", t0 + 900]);
  });

  test("a later read of a child's own file that moves the end a take-up gave an earlier process's job redraws that job's result live", async () => {
    const storage = new RowSessionStorage();
    const host = await omp("moved-end-live", "ses_lc_moved_end", { storage });
    const t0 = Date.now() - 60_000;
    let seen: unknown;
    try {
      earlierJob(host, t0);
      const cut = earlierTask(host, ["X"], t0 + 2).get("X");
      if (cut === undefined) throw new Error("no child session");
      written(cut, "user", "Task X", t0 + 10);
      written(
        host.journalOf(host.current),
        "assistant",
        [{ text: "Waiting.", type: "text" }],
        t0 + 50
      );
      written(cut, "assistant", [{ text: "working", type: "text" }], t0 + 80);
      // X's own session is read only once a viewer watches the session's frames.
      const held = Promise.withResolvers<void>();
      storage.held.set(cut.file, held.promise);
      await host.main.hook("session_start");
      const taken = endOf(viewOf(await replay(host)), "b0");
      held.resolve();
      const live = await until("b0's moved end drawn live", () => {
        const drawn = liveView(host);
        return endOf(drawn, "b0") === t0 + 80 ? drawn : undefined;
      });
      seen = [taken, statusOf(live, "b0")];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([t0 + 50, "incomplete"]);
  });

  /** The child's run ends with its last reply, stopped as `stopReason` says: the reply its own
   *  session records, which the release stamps at its `message_end` (`completedAt`,
   *  `session/agent-session.ts:7161-7163`), and the `agent_end` that carries it. When it was
   *  stamped. */
  async function settles(child: Child, stopReason = "stop"): Promise<number> {
    const completedAt = Date.now();
    const content = [{ text: "Done.", type: "text" }];
    const reply = { completedAt, content, role: "assistant", stopReason };
    await child.message(reply, completedAt);
    await child.hook("agent_end", { messages: [reply] });
    return completedAt;
  }

  /** A later process of the session, in the directory `root` the earlier ones wrote in: it takes
   *  the session up from `entries` and, once `read` holds of a view, gives `shown` of it, then
   *  records its clean exit. Its records, the exit among them. */
  async function restarted(
    row: string,
    session: string,
    root: string,
    entries: readonly Entry[],
    read: (at: View) => boolean,
    shown: (at: View) => unknown
  ): Promise<{ readonly seen: unknown; readonly entries: readonly Entry[] }> {
    const host = await omp(row, session, { root });
    try {
      host.journalOf(session).entries.push(...entries);
      await host.main.hook("session_start");
      await replay(host);
      const at = await viewUntil(host, `${row}'s records read`, read);
      const seen = shown(at);
      const exited = await past(Date.now());
      host.journalOf(session).add(
        {
          customType: "session_exit",
          data: { kind: "signal", reason: "sigterm", recordedAt: new Date(exited).toISOString() },
          type: "custom",
        },
        exited
      );
      return { entries: [...host.journalOf(session).entries], seen };
    } finally {
      await stop(host);
    }
  }

  test("a child's end is its own last reply's, live and after each restart, whatever later record of its parent's ends its job", async () => {
    const root = scratch();
    const session = "ses_lc_one_end";
    const first = await omp("one-end-live", session, { root });
    let entries: Entry[] = [];
    let replied = Number.NaN;
    let opened: number | undefined;
    let live: unknown;
    try {
      await first.main.hook("session_start");
      await replay(first);
      await spawn(first, "T", ["R"]);
      const child = await bind(first, "R");
      opened = child.file.createdAt;
      await child.run("prompt");
      replied = await settles(child);
      lifecycle(first, "R", "completed", "T");
      // The job's result is delivered after its run settled (`session/async-job-delivery.ts`).
      await past(replied);
      await first.main.jobsEnded([deliveredTask("R", "completed", 900)]);
      const read = await view(first);
      const drawn = liveView(first);
      live = [
        [stateOf(drawn, "R"), card(drawn, "R")?.endedAt],
        [stateOf(read, "R"), card(read, "R")?.endedAt],
      ];
      entries = [...first.journalOf(session).entries];
    } finally {
      await stop(first);
    }
    const ownRead = (at: View) => card(at, "R")?.startedAt === opened;
    const ends = (at: View) => [stateOf(at, "R"), card(at, "R")?.endedAt];
    const second = await restarted("one-end-2", session, root, entries, ownRead, ends);
    const third = await restarted("one-end-3", session, root, second.entries, ownRead, ends);
    const end = ["completed", replied];
    expect([live, second.seen, third.seen]).toEqual([[end, end], end, end]);
  });

  test("a kept-alive child parked after its run ended, and its own completed child, keep the end each one's own last reply gave after each restart, though each one's session records its dispose after that end", async () => {
    const root = scratch();
    const session = "ses_lc_parked";
    const first = await omp("parked-live", session, { root });
    let entries: Entry[] = [];
    let ended: Record<string, number> = {};
    const opened: Record<string, number | undefined> = {};
    let live: unknown;
    const ids = ["G", "G.E"];
    const ends = (at: View) => ids.map((id) => [stateOf(at, id), card(at, id)?.endedAt]);
    try {
      await first.main.hook("session_start");
      await replay(first);
      await spawn(first, "T", ["G"]);
      const child = await bind(first, "G");
      opened.G = child.file.createdAt;
      await child.run("prompt");
      await child.call("n1", "task", { tasks: ["G.E"] });
      lifecycleOn(child, "G.E", "started", "n1");
      await child.result("n1", "task", {
        async: { jobId: "G.E", state: "running", type: "task" },
        progress: [{ assignment: "Task G.E", id: "G.E", index: 0, status: "pending" }],
        results: [],
      });
      const grandchild = await bind(first, "G.E", { parent: child });
      opened["G.E"] = grandchild.file.createdAt;
      await grandchild.run("prompt");
      const grandchildEnd = await settles(grandchild);
      lifecycleOn(child, "G.E", "completed", "n1");
      await child.call("w1", "wait");
      await child.result("w1", "wait", {
        jobs: [{ id: "G.E", status: "completed", type: "task" }],
        op: "wait",
      });
      const childEnd = await settles(child);
      lifecycle(first, "G", "completed", "T");
      await past(childEnd);
      await first.main.jobsEnded([deliveredTask("G", "completed", 900)]);
      ended = { G: childEnd, "G.E": grandchildEnd };
      // The idle timer parks each kept-alive child, whose dispose records its exit
      // (`registry/agent-lifecycle.ts:1197-1211`, `session/agent-session.ts:10036`).
      await grandchild.dispose();
      await child.dispose();
      live = ends(await view(first));
      entries = [...first.journalOf(session).entries];
    } finally {
      await stop(first);
    }
    const ownRead = (at: View) => ids.every((id) => card(at, id)?.startedAt === opened[id]);
    const second = await restarted("parked-2", session, root, entries, ownRead, ends);
    const third = await restarted("parked-3", session, root, second.entries, ownRead, ends);
    const end = ids.map((id) => ["completed", ended[id]]);
    expect([live, second.seen, third.seen]).toEqual([end, end, end]);
  });

  /** The row a `subagents` frame gives each child: its place, its state and its end, which only
   *  the child's own last reply gives (`settles`), so a row holds it once the child's own session
   *  was read. */
  function rowsOf(at: View): unknown[] {
    return at.subagents.map(({ endedAt, id, state }) => [id, state, endedAt]);
  }

  /** When the `subagents` frame of `at` says each child started. */
  function startsOf(at: View): unknown[] {
    return at.subagents.map(({ id, startedAt }) => [id, startedAt]);
  }

  /** The session's child G, whose own `task` call started G.E in the background, each ended by its
   *  own last reply and then parked, as in the row above, once a replay shows each read from its
   *  own session: the rows that replay gives them, when each one's own session was made, a
   *  millisecond past its start frame, and G's own session's key. */
  async function parkedWithGrandchild(host: Host): Promise<{
    readonly rows: unknown[];
    readonly starts: unknown[];
    readonly file: string;
  }> {
    await host.main.hook("session_start");
    await replay(host);
    await spawn(host, "T", ["G"]);
    await past(Date.now());
    const child = await bind(host, "G");
    await child.run("prompt");
    await child.call("n1", "task", { tasks: ["G.E"] });
    lifecycleOn(child, "G.E", "started", "n1");
    await past(Date.now());
    await child.result("n1", "task", {
      async: { jobId: "G.E", state: "running", type: "task" },
      progress: [{ assignment: "Task G.E", id: "G.E", index: 0, status: "pending" }],
      results: [],
    });
    const grandchild = await bind(host, "G.E", { parent: child });
    await grandchild.run("prompt");
    const grandchildEnd = await settles(grandchild);
    lifecycleOn(child, "G.E", "completed", "n1");
    await child.call("w1", "wait");
    await child.result("w1", "wait", {
      jobs: [{ id: "G.E", status: "completed", type: "task" }],
      op: "wait",
    });
    const childEnd = await settles(child);
    lifecycle(host, "G", "completed", "T");
    await past(childEnd);
    await host.main.jobsEnded([deliveredTask("G", "completed", 900)]);
    await grandchild.dispose();
    await child.dispose();
    const rows = [
      ["G", "completed", childEnd],
      ["G.E", "completed", grandchildEnd],
    ];
    await viewUntil(host, "G and G.E read from their own sessions", (at) =>
      Bun.deepEquals(rowsOf(at), rows)
    );
    return {
      file: child.file.file,
      rows,
      starts: [
        ["G", child.file.createdAt],
        ["G.E", grandchild.file.createdAt],
      ],
    };
  }

  /** The host's leaf moves past the one the view read last, and a move along the session's tree
   *  (`/tree`) reads the branch again. */
  async function movedAlongTree(host: Host): Promise<void> {
    host.journalOf(host.current).add({ model: "stand-in/model", type: "model_change" });
    await host.main.hook("session_tree");
  }

  test("a child and its own child keep the start their own sessions' headers gave across a move along the session's tree, as live", async () => {
    const host = await omp("tree-start", "ses_lc_tree_start");
    let seen: unknown[] = [];
    let starts: unknown[] = [];
    try {
      ({ starts } = await parkedWithGrandchild(host));
      const live = startsOf(await view(host));
      await movedAlongTree(host);
      seen = [live, startsOf(await view(host))];
    } finally {
      await stop(host);
    }
    expect(seen).toEqual([starts, starts]);
  });

  test("a replay answered right after a move along the session's tree holds the grandchild the work held, in its place, though its parent's own session is read again only after the replay was asked", async () => {
    const storage = new RowSessionStorage();
    const host = await omp("tree-grandchild", "ses_lc_tree_grandchild", { storage });
    const held = Promise.withResolvers<void>();
    let seen: unknown;
    let rows: unknown[] = [];
    try {
      const parked = await parkedWithGrandchild(host);
      rows = parked.rows;
      storage.held.set(parked.file, held.promise);
      await movedAlongTree(host);
      const asked = replay(host);
      await settle();
      held.resolve();
      seen = rowsOf(viewOf(await asked));
    } finally {
      held.resolve();
      await stop(host);
    }
    expect(seen).toEqual(rows);
  });

  test("a replay asked before a second move along the session's tree waits for the reads that move began too, and holds the grandchild in its place", async () => {
    const storage = new RowSessionStorage();
    const host = await omp("tree-twice", "ses_lc_tree_twice", { storage });
    const held = Promise.withResolvers<void>();
    let seen: unknown;
    let rows: unknown[] = [];
    try {
      const parked = await parkedWithGrandchild(host);
      rows = parked.rows;
      storage.held.set(parked.file, held.promise);
      await movedAlongTree(host);
      const asked = replay(host);
      await settle();
      await movedAlongTree(host);
      await settle();
      held.resolve();
      seen = rowsOf(viewOf(await asked));
    } finally {
      held.resolve();
      await stop(host);
    }
    expect(seen).toEqual(rows);
  });

  test("a replay right after a move along the session's tree, whose child's own session the storage never answers, is answered at the bound past its arrival, while the viewer still waits, with the child and none of the children that session names", async () => {
    const storage = new RowSessionStorage();
    const host = await omp("tree-unread", "ses_lc_tree_unread", { storage });
    let seen: unknown;
    let took = Number.NaN;
    try {
      const { file } = await parkedWithGrandchild(host);
      storage.held.set(file, Promise.withResolvers<void>().promise);
      await movedAlongTree(host);
      const asked = Date.now();
      seen = viewOf(await replay(host)).subagents.map(({ id }) => id);
      took = Date.now() - asked;
    } finally {
      await stop(host);
    }
    // The answer goes out at the bound past the request's arrival, which comes after the row asked,
    // a quarter of the viewer's wait before that wait ends, so it comes while the viewer still
    // waits for it.
    expect(seen).toEqual(["G"]);
    expect(took).toBeGreaterThanOrEqual(AGENT_STREAM_REPLAY_WAIT_MS);
    expect(took).toBeLessThan(AGENT_STREAM_REPLAY_TIMEOUT_MS);
  });

  test("a new process's first replay holds the grandchild the session's records hold, in its place, though its parent's own session is read only after the replay was asked", async () => {
    const root = scratch();
    const storage = new RowSessionStorage();
    const session = "ses_lc_started_grandchild";
    const first = await omp("started-grandchild-live", session, { root, storage });
    let entries: Entry[] = [];
    let rows: unknown[] = [];
    let file = "";
    try {
      ({ file, rows } = await parkedWithGrandchild(first));
      entries = [...first.journalOf(session).entries];
    } finally {
      await stop(first);
    }
    const held = Promise.withResolvers<void>();
    storage.held.set(file, held.promise);
    const second = await omp("started-grandchild-2", session, { root, storage });
    let seen: unknown;
    try {
      second.journalOf(session).entries.push(...entries);
      await second.main.hook("session_start");
      const asked = replay(second);
      await settle();
      held.resolve();
      seen = rowsOf(viewOf(await asked));
    } finally {
      held.resolve();
      await stop(second);
    }
    expect(seen).toEqual(rows);
  });

  // G's own session ends with a foreground `task` call naming E, which registers no job and whose
  // progress no file keeps, so only that call's arguments and E's own session in G's folder name
  // G.E (`RequestedChildren`), found by a look the read of G's session begins.
  test("a new process's first replay holds the grandchild only an open task call of its parent's own session requests, in its place, though that parent's session is read only after the replay was asked", async () => {
    const storage = new RowSessionStorage();
    const host = await omp("requested-grandchild", "ses_lc_requested_gc", { storage });
    const t0 = Date.now() - 60_000;
    const held = Promise.withResolvers<void>();
    let seen: unknown;
    try {
      const parent = earlierTask(host, ["G"], t0).get("G");
      if (parent === undefined) throw new Error("no child session");
      written(parent, "user", "Task G", t0 + 10);
      const call = { arguments: { tasks: ["E"] }, id: "n1", name: "task", type: "toolCall" };
      parent.add(
        {
          message: {
            content: [call],
            role: "assistant",
            stopReason: "toolUse",
            timestamp: t0 + 12,
          },
          type: "message",
        },
        t0 + 12
      );
      const own = new Journal(
        "G.E-",
        path.join(parent.file.slice(0, -".jsonl".length), "G.E.jsonl"),
        "G.E-session",
        host.write
      );
      written(own, "user", "Task E", t0 + 20);
      written(own, "assistant", [{ text: "Done.", type: "text" }], t0 + 30);
      storage.held.set(parent.file, held.promise);
      await host.main.hook("session_start");
      const asked = replay(host);
      await settle();
      held.resolve();
      seen = rowsOf(viewOf(await asked));
    } finally {
      held.resolve();
      await stop(host);
    }
    expect(seen).toEqual([
      ["G", "incomplete", t0 + 30],
      ["G.E", "completed", t0 + 30],
    ]);
  });

  test("a replay asked with no watch while a new process reads its children's own sessions is answered at once, and empty", async () => {
    const root = scratch();
    const storage = new RowSessionStorage();
    const session = "ses_lc_unwatched_replay";
    const first = await omp("unwatched-replay-live", session, { root, storage });
    let entries: Entry[] = [];
    let file = "";
    try {
      ({ file } = await parkedWithGrandchild(first));
      entries = [...first.journalOf(session).entries];
    } finally {
      await stop(first);
    }
    const held = Promise.withResolvers<void>();
    storage.held.set(file, held.promise);
    const second = await omp("unwatched-replay-2", session, { root, storage });
    let seen: unknown;
    try {
      second.journalOf(session).entries.push(...entries);
      await second.main.hook("session_start");
      const inbox = `inbox-lifecycle-${++inboxes}`;
      natsState.controls.get(agentStreamControlSubject(second.current))?.push(
        JSON.stringify({
          frames: ["plan", "subagents"],
          type: "replay",
          v: AGENT_STREAM_PROTOCOL,
        }),
        inbox
      );
      await settle();
      seen = natsState.published
        .filter(({ subject }) => subject === inbox)
        .map(({ data }) => (JSON.parse(decoder.decode(data)) as { frames: unknown }).frames);
    } finally {
      held.resolve();
      await stop(second);
    }
    expect(seen).toEqual([[]]);
  });

  test("a child whose own last reply was aborted ended then, though its own background job still ran: that end stays after a crash and after a clean restart", async () => {
    const root = scratch();
    const session = "ses_lc_aborted_end";
    const first = await omp("aborted-end-live", session, { root });
    let entries: Entry[] = [];
    let aborted = Number.NaN;
    let opened: number | undefined;
    let live: unknown;
    const ends = (at: View) => [stateOf(at, "D"), card(at, "D")?.endedAt];
    try {
      await first.main.hook("session_start");
      await replay(first);
      await spawn(first, "T", ["D"]);
      const child = await bind(first, "D");
      opened = child.file.createdAt;
      await child.run("prompt");
      await child.background("k1", "bg_d");
      aborted = await settles(child, "aborted");
      lifecycle(first, "D", "aborted", "T");
      await past(aborted);
      await first.main.message({
        content: [{ text: "Later.", type: "text" }],
        role: "assistant",
        stopReason: "stop",
      });
      live = ends(await view(first));
      entries = [...first.journalOf(session).entries];
    } finally {
      await stop(first);
    }
    const ownRead = (at: View) => card(at, "D")?.startedAt === opened;
    const second = await restarted("aborted-end-2", session, root, entries, ownRead, ends);
    const third = await restarted("aborted-end-3", session, root, second.entries, ownRead, ends);
    const end = ["incomplete", aborted];
    expect([live, second.seen, third.seen]).toEqual([end, end, end]);
  });

  // One rule reads how a reply ended its run (`replyEnd`, `terminalYield`): a child's live
  // `agent_end`, the child's own records after a restart, and the session's own turns. The
  // release ends a run at a reply with no call left to run whatever its stop, at a failed or
  // aborted one whatever calls it holds (`packages/agent/src/agent-loop.ts:2454-2500`,
  // `:2527-2529`, `:2646-2670`), and past a terminal `yield` result
  // (`session/agent-session.ts:6458-6464`, `:18668-18680`).
  test("a child's run ends alike live and after a restart for each stop its last reply gives and at the reply its terminal yield answered, and a reply of the session's own that stopped at its output limit ends the session's turn", async () => {
    const root = scratch();
    const session = "ses_lc_reply_ends";
    const first = await omp("reply-ends-live", session, { root });
    const stops = { A: "aborted", E: "error", L: "length", S: "stop" } as const;
    const ids = ["S", "L", "E", "A", "Y"] as const;
    const ended: Record<string, number> = {};
    const opened: Record<string, number | undefined> = {};
    const ends = (at: View) => [
      stateOf(at, "D"),
      ...ids.map((id) => [id, stateOf(at, id), card(at, id)?.endedAt === ended[id]]),
    ];
    let entries: Entry[] = [];
    let live: unknown;
    try {
      await first.main.hook("session_start");
      await replay(first);
      // D ends before the session's reply that ended its run, so the prompt after that reply
      // starts a turn D's end is no part of.
      await spawn(first, "TD", ["D"]);
      const done = await bind(first, "D");
      opened.D = done.file.createdAt;
      await done.run("prompt");
      await past(await settles(done));
      await first.main.message({
        content: [{ text: "Cut short.", type: "text" }],
        role: "assistant",
        stopReason: "length",
      });
      await first.main.message({ content: "Go on.", role: "user" });
      for (const id of ids) {
        await spawn(first, `T${id}`, [id]);
        const child = await bind(first, id);
        opened[id] = child.file.createdAt;
        await child.run("prompt");
        if (id !== "Y") {
          ended[id] = await settles(child, stops[id]);
          continue;
        }
        const completedAt = Date.now();
        const answer = { data: { done: true } };
        const call = { arguments: answer, id: "y1", intent: "Yielding", name: "yield" };
        const reply = {
          completedAt,
          content: [{ ...call, type: "toolCall" }],
          role: "assistant",
          stopReason: "toolUse",
        };
        await child.message(reply, completedAt);
        await child.result("y1", "yield", { ...answer, status: "success" });
        await child.hook("agent_end", { messages: [reply] });
        ended[id] = completedAt;
      }
      live = ends(await view(first));
      entries = [...first.journalOf(session).entries];
    } finally {
      await stop(first);
    }
    // D leaves the list only once its own records gave its end, before the session's turn.
    const ownRead = (at: View) =>
      ids.every((id) => card(at, id)?.startedAt === opened[id]) &&
      (stateOf(at, "D") === "absent" || card(at, "D")?.startedAt === opened.D);
    const second = await restarted("reply-ends-2", session, root, entries, ownRead, ends);
    const end = [
      "absent",
      ["S", "completed", true],
      ["L", "completed", true],
      ["E", "failed", true],
      ["A", "incomplete", true],
      ["Y", "completed", true],
    ];
    expect([live, second.seen]).toEqual([end, end]);
  });

  // One rule reads where a turn starts (`startsTurnMessage`): a child's later run live, as its own
  // binding hears the message end, the child's own records after a restart (`turnInput`), and the
  // session's own turns. A prompt, and a delivery the release records as starting a turn
  // (`startedTurn`, `session/agent-session.ts:6531-6537`), an `async-result` or an IRC message,
  // start one; an IRC message recorded without a turn (`session/irc-bridge.ts:346-349`) and a
  // synthetic developer message (`session/agent-session.ts:12916-12923`) start none.
  test("a child's later run starts alike live and after a restart at the first message of it that starts a turn, of each kind, and the session's own turns start at the same kinds of message", async () => {
    const root = scratch();
    const session = "ses_lc_turn_starts";
    const first = await omp("turn-starts-live", session, { root });
    const irc = { customType: "irc:incoming", display: true, role: "custom" };
    const kinds: Readonly<Record<string, { readonly message: Fields; readonly starts: boolean }>> =
      {
        I: { message: { ...irc, content: "Count again.", startedTurn: true }, starts: true },
        N: { message: { ...irc, content: "Noted." }, starts: false },
        P: { message: { content: "Count again.", role: "user" }, starts: true },
        R: {
          message: {
            content: "Background jobs ended.",
            customType: "async-result",
            display: true,
            role: "custom",
            startedTurn: true,
          },
          starts: true,
        },
        V: {
          message: {
            attribution: "agent",
            content: [{ text: "Go on.", type: "text" }],
            role: "developer",
            synthetic: true,
          },
          starts: false,
        },
      };
    const ids = ["P", "R", "I", "N", "V"] as const;
    /** Says `message` on `binding` once the clock is past its newest record, as the release
     *  records it: a custom message as a `custom_message` entry. When it was recorded. */
    const say = async (binding: Binding, message: Fields): Promise<number> => {
      const at = await past(Date.parse(String(binding.journal().entries.at(-1)?.timestamp)));
      if (message.role !== "custom") {
        await binding.message(message, at);
        return Date.parse(String(binding.journal().entries.at(-1)?.timestamp));
      }
      const { role: _role, ...entry } = message;
      await binding.hook("message_start", { message: { ...message, timestamp: at } });
      binding.journal().add({ ...entry, type: "custom_message" }, at);
      await binding.hook("message_end", { message: { ...message, timestamp: at } });
      return at;
    };
    const started: Record<string, number> = {};
    const opened: Record<string, number | undefined> = {};
    const shown = (at: View) => [
      ...ids.map((id) => [`D${id}`, stateOf(at, `D${id}`)]),
      ...ids.map((id) => [id, card(at, id)?.startedAt === started[id]]),
    ];
    const turns: unknown[] = [];
    const runs: unknown[] = [];
    let entries: Entry[] = [];
    let live: unknown;
    try {
      await first.main.hook("session_start");
      await replay(first);
      // The session's own turns: each D ends after the reply that ended the session's run and
      // before a message of one kind, which leaves it out of the turn it starts.
      for (const id of ids) {
        await spawn(first, `TD${id}`, [`D${id}`]);
        const done = await bind(first, `D${id}`);
        opened[`D${id}`] = done.file.createdAt;
        await done.run("prompt");
        await settles(done);
        await first.main.message({
          content: [{ text: "Done.", type: "text" }],
          role: "assistant",
          stopReason: "stop",
        });
        await say(first.main, kinds[id].message);
        turns.push([`D${id}`, stateOf(await view(first), `D${id}`)]);
      }
      // A child's later run, woken after its first run ended, whose first message is of one kind;
      // one of a kind that starts no turn is followed by a prompt.
      for (const id of ids) {
        await spawn(first, `T${id}`, [id]);
        const child = await bind(first, id);
        await child.run("prompt");
        await settles(child);
        await child.run("wake");
        lifecycle(first, id, "started", `T${id}`);
        const said = await say(child, kinds[id].message);
        started[id] = kinds[id].starts
          ? said
          : await say(child, { content: "Count again.", role: "user" });
        runs.push([id, card(await view(first), id)?.startedAt === started[id]]);
        await past(started[id]);
        await settles(child);
      }
      live = shown(await view(first));
      entries = [...first.journalOf(session).entries];
    } finally {
      await stop(first);
    }
    // A D leaves the list only once its own records gave its end, before the session's turn.
    const read = (at: View) =>
      ids.every((id) => stateOf(at, id) === "completed") &&
      ids.every(
        (id) =>
          stateOf(at, `D${id}`) === "absent" || card(at, `D${id}`)?.startedAt === opened[`D${id}`]
      );
    const second = await restarted("turn-starts-2", session, root, entries, read, shown);
    const kept = [
      ["DP", "absent"],
      ["DR", "absent"],
      ["DI", "absent"],
      ["DN", "completed"],
      ["DV", "completed"],
    ];
    const begun = ids.map((id) => [id, true]);
    expect([turns, runs, live, second.seen]).toEqual([
      kept,
      begun,
      [...kept, ...begun],
      [...kept, ...begun],
    ]);
  });
});
