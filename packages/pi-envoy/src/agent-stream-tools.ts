import {
  type AgentStreamHistoryPage,
  type AgentStreamStartedChild,
  type AgentStreamSubagent,
  type AgentStreamSubagentState,
  type AgentStreamToolStatus,
  agentStreamSubagentEnded,
  capAgentStreamLine,
} from "@legion/contracts";
import {
  type AgentStreamHostCall,
  type AgentStreamToolCallFields,
  type AgentStreamToolDescriber,
  type AgentStreamToolResultFields,
  agentStreamKey,
} from "@legion/pi-shared/agent-stream";
import { AgentWork, type AgentWorkResult } from "@legion/pi-shared/agent-work";
import { ForgottenChildren } from "@legion/pi-shared/forgotten-children";
import type { HostSessionStorage } from "@legion/pi-shared/pi-types";
import { OmpCallRecords, type ReplyIndex } from "./omp-call-records";
import { activityOf, childTitle, recentKey } from "./omp-child-cards";
import { imageIn, messageImages } from "./omp-images";
import {
  type BranchCall,
  type ChildKeeper,
  type ChildTimes,
  jobRecord,
  liveRunState,
  noteRuns,
  noteWork,
  type OmpJob,
  openTaskCalls,
  type RunsNoted,
  workEnded,
} from "./omp-jobs";
import type { OmpLiveSource } from "./omp-live-source";
import { RequestedChildren } from "./omp-requested-children";
import { StoredExits } from "./omp-session-exits";
import {
  childSessionKey,
  readSessionRecords,
  SessionFileCalls,
  type SessionRecords,
  type SessionSource,
} from "./omp-session-file";
import {
  callView,
  fields,
  ompToolKind,
  type PlanSnapshot,
  planBefore,
  resultView,
  text,
  todoPlan,
} from "./omp-tool-kinds";
import { OmpTurnPins } from "./omp-turn-pins";
import { callEnd, entryTime, isCount } from "./omp-turn-rules";
import { UnheldChildren } from "./omp-unheld-children";
import { RestoreReads } from "./restore-reads";
import { transcriptHistoryStart } from "./transcript-branch";
import { transcriptMessages } from "./transcript-messages";

interface Child extends ChildTimes {
  readonly title: string;
  readonly agent: string | undefined;
  readonly path: string | undefined;
  readonly scope: readonly string[];
  toolCount?: number;
  activity?: string;
  transcript?: string;
  readKey?: string;
  progressKey?: string;
  file?: SessionFileCalls<Child>;
  keeper?: ChildKeeper<Child>;
  reading?: boolean;
  readAgain?: boolean;
  applied?: RunsNoted;
  earlierEnd?: boolean;
}

export interface OmpAgentStreamHost {
  readonly mint: (body: string) => string | undefined;
  readonly sessionFile: () => string | undefined;
  readonly storage: () => HostSessionStorage | undefined;
  readonly branch: () => readonly unknown[] | undefined;
  readonly changed: () => void;
  readonly watch: (path: string, changed: () => void) => () => void;
  readonly live: OmpLiveSource;
}

export interface OmpCursorSource {
  readonly branch: () => readonly unknown[] | undefined;
  readonly page: (
    messages: readonly unknown[],
    earlier: (start: number) => string | undefined,
    ended: boolean
  ) => AgentStreamHistoryPage;
}

export class OmpAgentStreamTools {
  readonly #host: OmpAgentStreamHost;
  readonly #calls = new OmpCallRecords();
  readonly #pins = new OmpTurnPins();
  readonly #moved = new Set<string>();
  #startedDrawn = new Map<string, string>();
  readonly #work: AgentWork<Child>;
  readonly #sessionKeeper = this.#keeper(() => this.#host.sessionFile(), []);
  readonly #following = new Map<
    Child,
    { readonly by: "poll"; readonly stop: () => void } | { readonly by: "binding" }
  >();
  #generation = 0;
  readonly #requested: RequestedChildren<Child>;
  #stopped = false;
  #scope:
    | {
        readonly child: string;
        readonly calls: ReadonlyMap<string, BranchCall>;
        readonly branch: readonly unknown[];
      }
    | undefined;
  #newestReply: string | undefined;
  #exitedReply: string | undefined;
  readonly #exits: StoredExits;
  readonly #forgotten: ForgottenChildren<Child>;
  readonly #unheld: UnheldChildren;
  readonly #restoreReads = new RestoreReads();

  constructor(host: OmpAgentStreamHost) {
    this.#host = host;
    this.#work = new AgentWork<Child>({
      callsMoved: (toolCallIds) => {
        for (const toolCallId of toolCallIds) this.#moved.add(toolCallId);
      },
      forget: (id, child, pastLimit) => {
        this.#unwatch(child);
        if (pastLimit) this.#host.live.forgotten(id);
        this.#forgotten.forgot(id, child, pastLimit);
      },
      pinned: (id, child) => this.#pins.pinned(id, child),
      served: () => host.live.served(),
      turnStartedAt: () => this.#pins.turnStartedAt(),
    });
    this.#forgotten = new ForgottenChildren(
      this.#work,
      (id, child, state) => this.#rowOf(id, child, state),
      (_id, child) => child?.path
    );
    this.#unheld = new UnheldChildren({
      changed: host.changed,
      held: (id) => this.#work.state(id)?.state,
      live: host.live,
      mint: host.mint,
      moved: (toolCallId) => this.#moved.add(toolCallId),
      path: (id) => this.#pathOf(id),
      source: (id) => this.#sourceOf(id),
      storage: host.storage,
    });
    this.#requested = new RequestedChildren(this.#work, {
      found: () => {
        this.#syncWatches();
        this.#host.changed();
      },
      generation: () => this.#generation,
      looking: () => this.#restoreReads.join(),
      storage: host.storage,
    });
    this.#exits = new StoredExits(host.sessionFile, host.storage, (at) => {
      this.#work.lateExit(at, host.live.owned);
      this.#syncWatches();
      host.changed();
    });
  }

  readonly describer: AgentStreamToolDescriber = {
    call: (call, message, streaming) => this.#describeCall(call, message, streaming),
    images: (message, content) => {
      const found = fields(message);
      return found === undefined
        ? undefined
        : messageImages(found, content, this.#scope?.child ?? "");
    },
    result: (message, content) => this.#describeResult(message, content),
  };

  get replies(): ReplyIndex {
    return this.#calls.replies;
  }

  restore(
    branch: readonly unknown[],
    liveStart: number,
    jobs?: readonly OmpJob[],
    entries: readonly unknown[] = branch
  ): void {
    this.stop();
    const ended = this.#restoreReads.begin();
    this.#requested.clear();
    this.#forgotten.clear();
    this.#unheld.clear();
    this.#work.clear();
    this.#pins.restore(branch, liveStart);
    this.#newestReply = undefined;
    this.#exitedReply = undefined;
    for (const entry of branch) {
      const at = entryTime(entry);
      if (at !== undefined) this.#work.recorded(at);
    }
    this.#calls.restore(branch, liveStart);
    for (let index = liveStart; index < branch.length; index += 1) {
      this.#noteRecord(branch[index]);
    }
    for (const { at, partialResult, toolCallId, toolName } of this.#host.live.progress()) {
      this.#noteProgress(toolCallId, toolName, partialResult, at);
    }
    for (const at of this.#exits.restore(branch, entries)) {
      this.#work.lateExit(at, this.#host.live.owned);
    }
    if (jobs !== undefined) this.#takeUp(jobs);
    this.#stopped = false;
    this.#syncWatches();
    this.#moved.clear();
    this.#startedDrawn = this.#startedNow();
    this.#requested.claim(
      [],
      this.#host.sessionFile(),
      this.#sessionKeeper,
      openTaskCalls(branch.slice(liveStart))
    );
    this.#exits.read();
    ended();
  }

  restored(): Promise<void> | undefined {
    return this.#restoreReads.settled();
  }

  moveBack(
    branch: readonly unknown[],
    entries: readonly unknown[],
    gained: readonly unknown[],
    jobs: readonly OmpJob[]
  ): void {
    const offBranch = this.#exits.moved(branch, entries);
    for (const entry of gained) this.entry(entry);
    for (const at of offBranch) this.#work.lateExit(at, this.#host.live.owned);
    this.#takeUp(jobs);
    this.#stopped = false;
    this.#syncWatches();
  }

  #takeUp(jobs: readonly OmpJob[]): void {
    const listed = {
      at: Date.now(),
      cutOf: this.#host.live.cutOf,
      jobs,
      kind: "listed",
      owned: this.#host.live.owned,
    } as const;
    this.#unheld.takeUp(listed);
    noteWork(this.#work, listed, this.#sessionKeeper);
  }

  entry(raw: unknown): void {
    const at = entryTime(raw);
    if (at !== undefined) this.#work.recorded(at);
    this.#pins.entry(raw);
    this.#calls.note(raw);
    this.#noteRecord(raw);
    this.#stopped = false;
    this.#syncWatches();
    this.#exits.read();
  }

  takeExitedTurn(): string | undefined {
    const ended = this.#exitedReply;
    this.#exitedReply = undefined;
    return ended;
  }

  started(toolCallId: string, intent: unknown, at: number): void {
    this.#calls.started(toolCallId, intent, at);
  }

  updated(toolCallId: string, toolName: string, partialResult: unknown, at: number): boolean {
    this.#stopped = false;
    const revision = this.#work.revision;
    const changed = this.#noteProgress(toolCallId, toolName, partialResult, at);
    if (this.#work.revision !== revision) this.#syncWatches();
    return changed;
  }

  #noteProgress(toolCallId: string, toolName: string, partialResult: unknown, at: number): boolean {
    return noteWork(
      this.#work,
      {
        at,
        details: fields(partialResult)?.details,
        kind: "call",
        startedAt: this.#calls.get(toolCallId)?.startedAt,
        toolCallId,
        toolName,
      },
      this.#sessionKeeper
    );
  }

  ended(toolCallId: string, toolName: string, result: unknown, isError: boolean, at: number): void {
    const call = this.#calls.ended(toolCallId, isError, at);
    const details = fields(result)?.details;
    noteWork(
      this.#work,
      { at, details, kind: "call", startedAt: call.startedAt, toolCallId, toolName },
      this.#sessionKeeper
    );
    const plan = toolName === "todo" && !isError ? todoPlan(details) : undefined;
    if (plan !== undefined) this.#pins.updated({ plan, toolCallId });
    this.#stopped = false;
    this.#syncWatches();
  }

  liveChanged(id: string): boolean {
    const revision = this.#work.revision;
    this.#syncWatches();
    const child = this.#work.facts(id);
    if (child !== undefined) this.#readCalls(id, child, true);
    return this.#work.revision !== revision;
  }

  cancelled(at: number): void {
    this.#work.jobsCancelled(at);
    this.#syncWatches();
  }

  takeRedraws(): string[] {
    const moved = new Set(this.#moved);
    this.#moved.clear();
    const drawn = this.#startedNow();
    for (const [toolCallId, started] of drawn) {
      if (this.#startedDrawn.get(toolCallId) !== started) moved.add(toolCallId);
    }
    this.#startedDrawn = drawn;
    return [...moved];
  }

  #startedNow(): Map<string, string> {
    const byCall = new Map<string, AgentStreamStartedChild[]>();
    for (const { id, toolCallId } of this.#work.children()) {
      const started = this.#forgotten.started(id);
      if (started === undefined) continue;
      const listed = byCall.get(toolCallId);
      if (listed === undefined) byCall.set(toolCallId, [started]);
      else listed.push(started);
    }
    return new Map(
      [...byCall].map(([toolCallId, started]) => [toolCallId, JSON.stringify(started)])
    );
  }

  #rowOf(id: string, child: Child, state: AgentStreamSubagentState): AgentStreamStartedChild {
    const transcript = this.#transcriptOf(id, child);
    return {
      id,
      state,
      title: child.title,
      ...(child.agent && { agent: child.agent }),
      ...(transcript && { transcript }),
    };
  }

  #transcriptOf(id: string, child: Child): string | undefined {
    if (child.transcript === undefined && child.path !== undefined) {
      child.transcript = this.#host.mint(JSON.stringify(["c", id]));
    }
    return child.transcript;
  }

  plan(): PlanSnapshot {
    return this.#pins.plan();
  }

  subagents(): AgentStreamSubagent[] {
    return this.#work
      .children()
      .flatMap(({ endedAt, facts: child, id, startedAt, state, toolCallId }) => {
        if (!this.#pins.pinned(id, { endedAt, state })) return [];
        const transcript = this.#transcriptOf(id, child);
        return [
          {
            id: capAgentStreamLine(id),
            state,
            title: child.title,
            toolCallId: capAgentStreamLine(toolCallId),
            ...(child.agent && { agent: child.agent }),
            ...(startedAt !== undefined && { startedAt }),
            ...(endedAt !== undefined && { endedAt }),
            ...(child.toolCount !== undefined && { toolCount: child.toolCount }),
            ...(child.activity && { activity: child.activity }),
            ...(transcript && { transcript }),
          },
        ];
      });
  }

  omittedSubagents(): number {
    return this.#work.omitted;
  }

  runningOmittedSubagents(): number {
    return this.#work.runningOmitted;
  }

  stop(): void {
    this.#generation += 1;
    this.#stopped = true;
    for (const following of this.#following.values()) {
      if (following.by === "poll") following.stop();
    }
    this.#following.clear();
    this.#restoreReads.stop();
  }

  async answer(body: string, source: OmpCursorSource): Promise<AgentStreamHistoryPage | undefined> {
    let parsed: unknown;
    try {
      parsed = JSON.parse(body);
    } catch {
      return undefined;
    }
    if (!Array.isArray(parsed)) return undefined;
    const [kind, child, end, ...rest] = parsed as unknown[];
    if (kind !== "c" || typeof child !== "string" || rest.length > 0) return undefined;
    if (end !== undefined && !isCount(end)) return undefined;
    const found = this.#work.facts(child);
    const path = this.#pathOf(child);
    if (path === undefined) return undefined;
    const generation = this.#generation;
    const current = () => generation === this.#generation && this.#work.facts(child) === found;
    const { file, state } =
      found === undefined
        ? this.#unheld.page(child, path)
        : { file: this.#fileOf(child, found, path), state: () => this.#work.state(child)?.state };
    const calls = await file.calls(current).catch(() => undefined);
    const records = calls === undefined ? undefined : await this.#childRecords(child, path);
    if (calls === undefined || records === undefined || !current()) return undefined;
    const { branch, entryOf } = records;
    const { messages } = transcriptMessages(
      branch,
      branch.slice(transcriptHistoryStart(branch)),
      () => undefined,
      undefined,
      entryOf
    );
    this.#scope = {
      branch,
      calls: new Map(calls.map((call) => [call.toolCallId, call])),
      child,
    };
    this.#syncWatches();
    try {
      return source.page(
        end === undefined ? messages : messages.slice(0, end),
        (start) => this.#host.mint(JSON.stringify(["c", child, start])),
        agentStreamSubagentEnded(state() ?? "pending")
      );
    } finally {
      this.#scope = undefined;
    }
  }

  async image(locator: string, source: OmpCursorSource): Promise<string | undefined> {
    let parsed: unknown;
    try {
      parsed = JSON.parse(locator);
    } catch {
      return undefined;
    }
    if (!Array.isArray(parsed)) return undefined;
    const [child, owner, part] = parsed as unknown[];
    if (typeof child !== "string" || typeof owner !== "string" || !isCount(part)) return undefined;
    const branch =
      child === ""
        ? source.branch()
        : (await this.#childRecords(child, this.#pathOf(child)))?.branch;
    return branch === undefined ? undefined : imageIn(branch, owner, part)?.data;
  }

  async #childRecords(id: string, path: string | undefined): Promise<SessionRecords | undefined> {
    if (path === undefined) return undefined;
    try {
      return await readSessionRecords(path, this.#sourceOf(id));
    } catch {
      return undefined;
    }
  }

  #pathOf(id: string): string | undefined {
    const known = this.#forgotten.path(id);
    if (known !== undefined || this.#work.state(id) !== undefined) return known;
    const file = this.#host.sessionFile();
    return file === undefined ? undefined : childSessionKey(file, id);
  }

  #sourceOf(id: string): SessionSource {
    return {
      confirmed: (toolCallId) => this.#host.live.confirmed(id, toolCallId),
      entry: (entryId) => this.#host.live.entry(id, entryId),
      live: () => this.#host.live.entries(id),
      openedAt: () => this.#host.live.openedAt(id),
      results: () => this.#host.live.results(id),
      storage: () => this.#host.storage(),
    };
  }

  #fileOf(id: string, child: Child, path: string): SessionFileCalls<Child> {
    child.file ??= new SessionFileCalls(
      path,
      this.#sourceOf(id),
      this.#work,
      this.#childKeeper(id, child),
      [...child.scope, id]
    );
    return child.file;
  }

  #childKeeper(id: string, child: Child): ChildKeeper<Child> {
    child.keeper ??= this.#keeper(() => child.path, [...child.scope, id]);
    return child.keeper;
  }

  #keeper(parentFile: () => string | undefined, scope: readonly string[]): ChildKeeper<Child> {
    return {
      heard: (id, child, { progress }) => {
        if (progress !== undefined) {
          if (isCount(progress.toolCount)) child.toolCount = progress.toolCount;
          child.activity = activityOf(progress) ?? child.activity;
          child.progressKey = recentKey(progress.recentTools) ?? child.progressKey;
        }
        this.#readCalls(id, child);
      },
      make: (id, record, since) => {
        const agent = text(record.agent);
        const file = parentFile();
        return {
          agent: agent === undefined ? undefined : capAgentStreamLine(agent),
          path: file === undefined ? undefined : childSessionKey(file, id),
          scope,
          since,
          title: childTitle(record, id),
        };
      },
      live: (id) => liveRunState(this.#host.live.runs(id), this.#host.live.reported(id)),
    };
  }

  #applyLive(): void {
    for (const { id, facts: child } of this.#work.children()) {
      const runs = this.#host.live.runs(id);
      if (runs === undefined || runs.length === 0) {
        this.#applyEarlierEnd(id, child);
        continue;
      }
      child.applied = noteRuns(this.#work, id, runs, child.applied);
      this.#applyProgress(id, child);
    }
  }

  #applyEarlierEnd(id: string, child: Child): void {
    const earlier = child.earlierEnd === true ? undefined : this.#host.live.earlierEnd(id);
    if (earlier === undefined) return;
    if (earlier.start !== undefined) {
      this.#work.laterStart(id, earlier.start);
      const held = this.#work.state(id)?.startedAt === earlier.start;
      if (!held && child.path !== undefined) return;
    }
    const { end } = earlier;
    if (end === undefined) return;
    const ended = this.#work.ended(id, { ...end, ran: earlier.windows !== undefined });
    const judged = end.state !== "completed" && this.#work.endJudged(id, end.state, end.at);
    child.earlierEnd = ended || judged;
  }

  #applyProgress(id: string, child: Child): void {
    for (const { at, partialResult, toolCallId, toolName } of this.#host.live.progress(id)) {
      noteWork(
        this.#work,
        {
          at,
          details: fields(partialResult)?.details,
          kind: "call",
          startedAt: undefined,
          toolCallId,
          toolName,
        },
        this.#childKeeper(id, child),
        [...child.scope, id]
      );
    }
  }

  #describeCall(
    call: AgentStreamHostCall,
    message: unknown,
    streaming: boolean
  ): AgentStreamToolCallFields {
    const record =
      this.#scope !== undefined
        ? undefined
        : streaming
          ? this.#calls.get(call.id)
          : this.#calls.record(call.id, fields(message)?.timestamp);
    const intent = text(fields(call.part)?.intent) ?? record?.intent;
    const status: AgentStreamToolStatus | undefined =
      record?.ended !== undefined
        ? this.#work.result(call.id, { status: record.ended }).status
        : record?.startedAt !== undefined
          ? "in_progress"
          : streaming
            ? "pending"
            : this.#scope?.calls.get(call.id)?.status;
    const view = callView(call.name, call.arguments);
    return {
      kind: ompToolKind(call.name, call.arguments),
      ...(intent && { title: intent }),
      ...(status && { status }),
      ...(record?.startedAt !== undefined && { startedAt: record.startedAt }),
      ...(view && { view }),
    };
  }

  #describeResult(raw: unknown, content: unknown): AgentStreamToolResultFields | undefined {
    const end = callEnd(raw);
    if (end === undefined) return undefined;
    const { at, isError, message, toolCallId } = end;
    const scope = this.#scope;
    const record = scope === undefined ? this.#calls.get(toolCallId) : undefined;
    const ownEnd = record?.endedAt ?? at;
    const own: AgentWorkResult = {
      status: isError ? "failed" : "completed",
      ...(ownEnd !== undefined && { endedAt: ownEnd }),
    };
    const { endedAt, status } = this.#work.result(toolCallId, own);
    const view = resultView(text(message.toolName) ?? "", message, {
      planBefore: () => {
        const branch = scope === undefined ? this.#host.branch() : scope.branch;
        return branch === undefined ? undefined : planBefore(branch, toolCallId);
      },
      startedChild: (id) => {
        const known = this.#forgotten.started(id);
        if (known !== undefined) return known;
        const listed = fields(message.details)?.progress;
        const entry = (Array.isArray(listed) ? listed : [])
          .map((item) => fields(item))
          .find((item) => text(item?.id) === id);
        return entry === undefined
          ? undefined
          : this.#unheld.started(id, entry, scope === undefined ? { at, toolCallId } : undefined);
      },
    });
    const images = messageImages(message, content, scope?.child ?? "");
    return {
      status,
      ...(endedAt !== undefined && { endedAt }),
      ...(view && { view }),
      ...(images && { images }),
    };
  }

  #noteRecord(raw: unknown): void {
    const record = jobRecord(raw);
    if (record === undefined) {
      const entry = fields(raw);
      const message = entry?.type === "message" ? fields(entry.message) : undefined;
      if (message?.role === "assistant") this.#newestReply = agentStreamKey(message) ?? undefined;
      return;
    }
    if (record.kind === "exit") this.#exitedReply = this.#newestReply;
    noteWork(
      this.#work,
      record.kind === "call"
        ? { ...record, startedAt: this.#calls.get(record.toolCallId)?.startedAt }
        : record,
      this.#sessionKeeper
    );
    this.#unheld.keepEnds(record);
  }

  #unwatch(child: Child): void {
    const following = this.#following.get(child);
    if (following?.by === "poll") following.stop();
    this.#following.delete(child);
  }

  #syncWatches(): void {
    this.#applyLive();
    const open = this.#work.openScopes();
    for (const { id, facts: child, state } of this.#work.children()) {
      if (agentStreamSubagentEnded(state) && !open.has(id)) {
        this.#unwatch(child);
        this.#readCalls(id, child);
      } else if (!this.#stopped && child.path !== undefined) {
        const by = this.#host.live.reported(id) ? "binding" : "poll";
        if (this.#following.get(child)?.by === by) continue;
        this.#unwatch(child);
        const path = child.path;
        this.#following.set(
          child,
          by === "poll"
            ? { by, stop: this.#host.watch(path, () => this.#readCalls(id, child, true)) }
            : { by }
        );
        this.#readCalls(id, child, true);
      }
    }
  }

  #readCalls(id: string, child: Child, grew = false): void {
    const key = `${workEnded(this.#work, id) ? "ended" : "runs"}:${child.progressKey ?? ""}`;
    const path = child.path;
    if ((!grew && key === child.readKey) || path === undefined) return;
    child.readKey = key;
    if (child.reading === true) {
      child.readAgain = true;
      return;
    }
    child.reading = true;
    const ended = this.#restoreReads.join();
    const calls = this.#fileOf(id, child, path);
    const generation = this.#generation;
    const current = () => generation === this.#generation && this.#work.facts(id) === child;
    void (async () => {
      let changed = false;
      try {
        do {
          child.readAgain = false;
          const read = await calls.read(current).catch(() => false);
          if (!read || !current()) return;
          changed = true;
        } while (child.readAgain);
      } finally {
        child.reading = false;
        if (changed && current()) {
          this.#syncWatches();
          this.#host.changed();
          this.#requested.claim(
            [...child.scope, id],
            child.path,
            this.#childKeeper(id, child),
            calls.openTasks()
          );
        } else if (child.readAgain && (current() || this.#following.has(child))) {
          this.#readCalls(id, child, true);
        }
        ended();
      }
    })();
  }
}
