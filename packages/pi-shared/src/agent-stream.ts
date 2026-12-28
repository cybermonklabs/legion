import { randomBytes } from "node:crypto";
import {
  AGENT_STREAM_EVENT_ID_PREFIX,
  AGENT_STREAM_HISTORY_PROBE,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_TRANSCRIPT_SEQ,
  AGENT_STREAM_WATCH_TTL_MS,
  type AgentStreamCommand,
  type AgentStreamConversationFrame,
  type AgentStreamEventKind,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamReplay,
  type AgentStreamReplayNeededFrame,
  type AgentStreamSettings,
  type AgentStreamSettingsReported,
  type AgentStreamSettingsUnreported,
  type AgentStreamToolApproval,
  type AgentStreamTurnFrame,
  agentStreamFramesSubject,
  capAgentStreamText,
  isTypableCommandName,
} from "@legion/contracts";
import type { AgentStreamBackgroundJob } from "@legion/contracts/agent-stream";
import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamImagePiece,
  type AgentStreamPlan,
  type AgentStreamStateFrameName,
  type AgentStreamSubagent,
  agentStreamSubagentEnded,
  agentStreamSubagentToEvict,
  capAgentStreamList,
  capAgentStreamSubagents,
  readAgentStreamSubagentIds,
} from "@legion/contracts/agent-stream-tools";
import type { ContextUsage } from "@legion/pi-shared/pi-types";
import { type AgentStreamToolDescriber, frameDescriber } from "./agent-stream-describer";
import {
  bringsWords,
  type CallSettling,
  type ConversationCleared,
  detached,
  detachedEvent,
  type FrameOf,
  type FramePresentation,
  frameMaker,
  type HostMessage,
  keepHeardStop,
  type RingEntry,
  readMessage,
  readSlot,
  type Slot,
  toolCallIds,
} from "./agent-stream-frames";
import {
  type AgentStreamHistoryRead,
  type AgentStreamHistorySource,
  adapterCursor,
  buildHistoryPage,
  ConversationOrder,
  type ConversationRow,
  compareHistory,
  type HistoryBoundary,
  historyCursor,
  imageCursor,
  JSON_ARRAY_BYTES,
  jsonBytes,
  type OrderedHistoryEntry,
  placedLast,
  readHistoryCursor,
  selectHistoryPage,
  selectRestoreTail,
  type TranscriptEntry,
  type TranscriptRow,
  TranscriptRows,
  type UncountedRows,
} from "./agent-stream-history";
import { answerHistoryRequest, buildAdapterPage, type HistoryAnswerer } from "./agent-stream-pages";
import { rememberBounded } from "./bounded-set";
import { LoopSlice } from "./loop-slice";

export type {
  AgentStreamHostCall,
  AgentStreamHostImage,
  AgentStreamToolCallFields,
  AgentStreamToolDescriber,
  AgentStreamToolResultFields,
} from "./agent-stream-describer";
export {
  type AgentStreamCard,
  agentStreamCard,
  agentStreamKey,
  type DispatchMessageCardDetails,
  failedReplyEvent,
  failedReplyEventId,
  keepRecordedStop,
  modelReference,
} from "./agent-stream-frames";
export type { AgentStreamHistoryRead, AgentStreamHistorySource } from "./agent-stream-history";
export { conversationPlace } from "./agent-stream-history";

export interface AgentStreamEvent {
  readonly role: "event";
  readonly id: string;
  readonly timestamp: number | undefined;
  readonly origin: string;
  readonly readBackgroundJobs?: () => readonly AgentStreamBackgroundJob[];
  readonly content?: unknown;
  readonly eventKind?: AgentStreamEventKind;
  readonly subagentIds?: readonly string[];
}

export interface AgentStreamPosition {
  readonly at: number;
}

export interface PositionedAgentStreamEvent {
  readonly event: AgentStreamEvent;
  readonly position: AgentStreamPosition;
}

export interface AgentStreamPublisherDeps {
  readonly publish: (subject: string, payload: string) => void;
  readonly now: () => number;
  readonly journalOrder?: boolean;
  readonly dispatchCards?: true;
  readonly describeTools?: AgentStreamToolDescriber;
  readonly answerCursor?: (
    sessionID: string,
    body: string
  ) => Promise<AgentStreamHistoryPage | undefined>;
  readonly imageData?: (sessionID: string, locator: string) => Promise<string | undefined>;
  readonly failedReply?: (message: unknown) => AgentStreamEvent | undefined;
  readonly failed?: (error: unknown) => void;
}

const ORDER_UNSLICED_MESSAGES = 1_024;

interface AttachedHistory {
  readonly framesSubject: string;
  readonly sessionID: string;
  readonly readPage: (boundary: HistoryBoundary) => Promise<AgentStreamHistoryPage | undefined>;
  readonly readResult: (toolCallId: string) => Promise<AgentStreamFrame | undefined>;
  readonly hasEarlier: () => boolean;
  readonly secret: Uint8Array;
  unwatchedThrough: number;
  announcedUnwatchedThrough: number | undefined;
}

interface TranscriptWalk {
  readonly order: ConversationOrder;
  readonly walked: Map<string, number>;
  readonly priorTo: number;
  readonly restartAt: string | undefined;
}

function transcriptWalk(priorTo = Number.POSITIVE_INFINITY, restartAt?: string): TranscriptWalk {
  return { order: new ConversationOrder(), priorTo, restartAt, walked: new Map() };
}

interface PageIndex {
  readonly history: AttachedHistory;
  readonly messages: readonly unknown[];
  readonly walk: TranscriptWalk;
  readonly rows: TranscriptRows;
  readonly results: Map<string, TranscriptRow>;
  read: number;
}

type TurnStateOf<Frame> = Frame extends AgentStreamTurnFrame
  ? Omit<Frame, "v" | "kind" | "seq">
  : never;

export type AgentStreamTurnState = TurnStateOf<AgentStreamTurnFrame>;

export type AgentStreamSettingsState =
  | Omit<AgentStreamSettingsReported, "v" | "kind" | "seq">
  | Omit<AgentStreamSettingsUnreported, "v" | "kind" | "seq">;

export type AgentStreamContextState = Omit<
  Extract<AgentStreamFrame, { kind: "context" }>,
  "v" | "kind" | "seq"
>;

export type AgentStreamContextTiming = Required<
  Pick<AgentStreamContextState, "interval" | "at" | "readAt">
>;

type AgentStreamContextSlot =
  | Omit<Extract<AgentStreamFrame, { kind: "context" }>, "v" | "seq">
  | Omit<Extract<AgentStreamFrame, { kind: "context-cleared" }>, "v" | "seq">;

const encoder = new TextEncoder();

type AgentStreamPlanFrame = Extract<AgentStreamFrame, { kind: "plan" }>;

type AgentStreamSubagentsFrame = Extract<AgentStreamFrame, { kind: "subagents" }>;

export function fitSubagents(
  subagents: readonly AgentStreamSubagent[],
  omitted: number,
  runningOmitted: number,
  frame: (
    subagents: readonly AgentStreamSubagent[],
    omitted: number,
    runningOmitted: number
  ) => unknown
): {
  readonly subagents: readonly AgentStreamSubagent[];
  readonly omitted: number;
  readonly runningOmitted: number;
} {
  const running = (children: readonly AgentStreamSubagent[]) =>
    children.filter((child) => !agentStreamSubagentEnded(child.state)).length;
  const listed = running(subagents);
  const capped = capAgentStreamSubagents(subagents);
  let kept = capped.items;
  let left = omitted + (capped.omitted ?? 0);
  const runningLeft = () => runningOmitted + listed - running(kept);
  while (
    kept.length > 0 &&
    jsonBytes(frame(kept, left, runningLeft())) > AGENT_STREAM_TOOL_LIMITS.stateFrameBytes
  ) {
    const evicted = agentStreamSubagentToEvict(kept);
    kept = kept.filter((child) => child !== evicted);
    left += 1;
  }
  return {
    omitted: left,
    runningOmitted: runningLeft(),
    subagents: kept,
  };
}

function fitPlan(
  plan: AgentStreamPlan,
  frame: (plan: AgentStreamPlan) => unknown
): AgentStreamPlan {
  const capped = capAgentStreamList(plan.entries, AGENT_STREAM_TOOL_LIMITS.planEntries);
  let entries = capped.items;
  let omitted = (plan.omitted ?? 0) + (capped.omitted ?? 0);
  const fitted = () => ({ entries, ...(omitted === 0 ? {} : { omitted }) });
  while (
    entries.length > 0 &&
    jsonBytes(frame(fitted())) > AGENT_STREAM_TOOL_LIMITS.stateFrameBytes
  ) {
    entries = entries.slice(0, -1);
    omitted += 1;
  }
  return fitted();
}

function showsSame(host: HostMessage, other: HostMessage): boolean {
  if (JSON.stringify(host.content) !== JSON.stringify(other.content)) return false;
  const ids = readAgentStreamSubagentIds(host.subagentIds) ?? [];
  const otherIds = readAgentStreamSubagentIds(other.subagentIds) ?? [];
  return ids.length === otherIds.length && ids.every((id, index) => id === otherIds[index]);
}

const EMPTY_COMMANDS: readonly AgentStreamCommand[] = [];

interface ListedCommands {
  readonly commands: readonly AgentStreamCommand[];
  readonly commandJson: readonly string[];
  readonly prefixBytes: readonly number[];
}

const SEQ_PER_MS = 1_000;

const RESULTS_OUTSIDE_RING_MAX = 4_096;

export class AgentStreamPublisher {
  readonly #deps: AgentStreamPublisherDeps;
  readonly #frameFor: FrameOf;
  readonly #answerer: HistoryAnswerer;
  readonly #adapterSecret = randomBytes(32);
  readonly #history = new Map<string, RingEntry>();
  readonly #approvals = new Map<
    string,
    Map<string, { callKey: string | undefined; requests: AgentStreamToolApproval[] }>
  >();
  #approvalSubject: string | undefined;
  #approvalsUntil = 0;
  #historySource: AttachedHistory | undefined;
  #historyEvicted = false;
  #order = new ConversationOrder();
  #pendingOrder: (() => Iterable<unknown> | undefined) | undefined;
  #ordering: Generator<undefined, boolean> | undefined;
  #armWhenOrdered = false;
  #observedThrough = 0;
  #pageIndex: PageIndex | undefined;
  #conversation: AgentStreamConversationFrame | undefined;
  readonly #settled = new Set<string>();
  readonly #publishedAt = new Map<string, number>();
  readonly #latestResult = new Map<string, string>();
  readonly #resultsOutsideRing = new Set<string>();
  #seq: number;
  #cleared: ConversationCleared | undefined;
  #watchedUntil = 0;
  #listedCommands: ListedCommands | undefined;
  #commands: readonly AgentStreamCommand[] | undefined;
  #commandsSeq = 0;
  #fitListed: ListedCommands | undefined;
  #turn: AgentStreamTurnFrame | undefined;
  #turnJson: string | undefined;
  #settings: AgentStreamSettingsState | undefined;
  #settingsSeq = 0;
  #settingsJson: string | undefined;
  #context: AgentStreamContextSlot | undefined;
  #contextSeq = 0;
  #contextJson: string | undefined;
  #plan: AgentStreamPlanFrame | undefined;
  #subagents: AgentStreamSubagentsFrame | undefined;
  #planJson: string | undefined;
  #subagentsJson: string | undefined;
  #turnEndedThrough: number | undefined;

  constructor(deps: AgentStreamPublisherDeps) {
    this.#deps = deps;
    this.#seq = Math.trunc(deps.now()) * SEQ_PER_MS;
    this.#frameFor = frameMaker(
      deps.describeTools === undefined
        ? undefined
        : frameDescriber(deps.describeTools, (locator) =>
            imageCursor(this.#adapterSecret, locator, 0)
          ),
      (entry, callId) => {
        const groups = this.#approvals.get(callId);
        if (!groups) return undefined;
        if (entry.turnId !== undefined) return groups.get(entry.turnId)?.requests;
        for (const group of groups.values()) {
          if (group.callKey === entry.key) return group.requests;
          if (groups.size === 1 && group.callKey === undefined) {
            return group.requests;
          }
          if (entry.message.role === "toolResult" && group.callKey !== undefined) {
            const call = this.#history.get(group.callKey);
            if (call && call.at <= entry.at && groups.size === 1) return group.requests;
          }
        }
        return undefined;
      }
    );
    this.#answerer = {
      answerCursor: deps.answerCursor,
      history: (sessionID, before) => this.history(sessionID, before),
      imageData: deps.imageData,
      secret: this.#adapterSecret,
      watched: () => this.watched,
    };
  }

  get approvalSurfaceReady(): boolean {
    return this.watched && this.#deps.now() < this.#approvalsUntil;
  }

  noteViewer(approvals = false): void {
    if (approvals) this.#approvalsUntil = this.#deps.now() + AGENT_STREAM_WATCH_TTL_MS;
    if (this.#pendingOrder === undefined) {
      this.#arm();
      return;
    }
    this.#armWhenOrdered = true;
    if (this.#ordering === undefined) this.#continueOrdering(false);
  }

  #arm(): void {
    if (!this.watched) this.#pageIndex = undefined;
    this.#watchedUntil = this.#deps.now() + AGENT_STREAM_WATCH_TTL_MS;
    this.#observedThrough = this.#seq;
    this.#armWhenOrdered = false;
  }

  publishState(subject: string): void {
    if (!this.watched) return;
    if (this.#conversation !== undefined) {
      this.#deps.publish(subject, JSON.stringify(this.#conversation));
    }
    if (this.#turn !== undefined) {
      this.#deps.publish(subject, JSON.stringify(this.#turn));
    }
    if (this.#settings !== undefined) {
      this.#deps.publish(subject, JSON.stringify(this.#settingsFrame(this.#settings)));
    }
    if (this.#context !== undefined) {
      this.#deps.publish(subject, JSON.stringify(this.#contextFrame(this.#context)));
    }
    if (this.#plan !== undefined) this.#deps.publish(subject, JSON.stringify(this.#plan));
    if (this.#subagents !== undefined) this.#deps.publish(subject, JSON.stringify(this.#subagents));
    if (this.#commands !== undefined) {
      this.#deps.publish(subject, JSON.stringify(this.#commandsFrame(this.#commands)));
    }
    const history = this.#attachedHistory(subject);
    if (history === undefined) return;
    const seq = history.unwatchedThrough;
    if (seq === history.announcedUnwatchedThrough) return;
    const notice: AgentStreamReplayNeededFrame = {
      kind: "replay-needed",
      seq,
      v: AGENT_STREAM_PROTOCOL,
    };
    this.#deps.publish(subject, JSON.stringify(notice));
    history.announcedUnwatchedThrough = seq;
  }

  get watched(): boolean {
    return this.#deps.now() < this.#watchedUntil;
  }

  attachHistory<M, Body>(
    sessionID: string,
    source: AgentStreamHistorySource<M, Body>,
    hasEarlier: () => boolean = () => false
  ): void {
    this.#seq += 1;
    const history: AttachedHistory = {
      framesSubject: agentStreamFramesSubject(sessionID),
      hasEarlier,
      readPage: async (boundary) => {
        const transcript = await source.read();
        if (transcript === undefined || this.#attachedHistory() !== history || !this.watched) {
          return undefined;
        }
        return this.#transcriptPage(history, boundary, transcript);
      },
      readResult: async (toolCallId) => {
        const transcript = await source.read();
        if (transcript === undefined || this.#attachedHistory() !== history || !this.watched) {
          return undefined;
        }
        return this.#transcriptResult(history, transcript, toolCallId);
      },
      secret: randomBytes(32),
      sessionID,
      unwatchedThrough: this.#seq,
      announcedUnwatchedThrough: undefined,
    };
    this.#historySource = history;
    this.#pageIndex = undefined;
  }

  #attachedHistory(framesSubject?: string): AttachedHistory | undefined {
    const history = this.#historySource;
    return framesSubject === undefined || history?.framesSubject === framesSubject
      ? history
      : undefined;
  }

  #needsTranscript(history: AttachedHistory): boolean {
    return this.#historyEvicted || history.hasEarlier();
  }

  setConversation(subject: string, id: string, changed = false): void {
    if (this.#conversation?.id === id) return;
    this.#seq += 1;
    this.#conversation = {
      id,
      kind: "conversation",
      seq: this.#seq,
      v: AGENT_STREAM_PROTOCOL,
      ...(changed && { changed: true as const }),
    };
    if (changed && this.watched) this.#deps.publish(subject, JSON.stringify(this.#conversation));
  }

  resetConversation(): void {
    this.#forgetConversation();
    this.#approvals.clear();
    this.#approvalSubject = undefined;
    this.#approvalsUntil = 0;
    this.#historySource = undefined;
    this.#historyEvicted = false;
    this.#conversation = undefined;
    this.#cleared = undefined;
    this.#plan = undefined;
    this.#planJson = undefined;
    this.#subagents = undefined;
    this.#subagentsJson = undefined;
  }

  reset(): void {
    this.resetConversation();
    this.#watchedUntil = 0;
    this.#armWhenOrdered = false;
    this.#listedCommands = undefined;
    this.#commands = undefined;
    this.#fitListed = undefined;
    this.#turn = undefined;
    this.#turnJson = undefined;
    this.#settings = undefined;
    this.#settingsJson = undefined;
    this.#context = undefined;
    this.#contextJson = undefined;
    this.#turnEndedThrough = undefined;
  }

  replaceConversation(
    subject: string,
    messages?: readonly unknown[],
    dispatchMessageIdOf?: (message: unknown) => string | undefined,
    publish = true
  ): void {
    this.#forgetConversation();
    this.#cleared = { kind: "conversation-cleared", seq: ++this.#seq, v: AGENT_STREAM_PROTOCOL };
    this.#fitCommands(subject);
    const announced = messages !== undefined && this.restore(messages, dispatchMessageIdOf);
    if (publish && !announced) this.publishReplacement(subject);
  }

  #forgetConversation(): void {
    this.#history.clear();
    this.#settled.clear();
    this.#publishedAt.clear();
    this.#latestResult.clear();
    this.#resultsOutsideRing.clear();
    this.#order.reset();
    this.#pendingOrder = undefined;
    this.#ordering = undefined;
    this.#pageIndex = undefined;
  }

  publishReplacement(subject: string): void {
    if (this.#cleared !== undefined) this.#publishHistory(subject, 0);
  }

  backfill(subject: string, rows: readonly PositionedAgentStreamEvent[]): void {
    if (rows.length === 0) return;
    const before = this.#seq;
    const held = new Map(this.#history);
    this.#history.clear();
    for (const { event, position } of rows) {
      const slot = readSlot(event, position.at);
      if (slot === null) continue;
      const unsent = held.get(slot.key);
      if (unsent !== undefined && bringsWords(unsent, slot.message)) {
        this.#history.set(slot.key, unsent);
      }
      if (this.#keep(event, false, undefined, undefined, position).entry !== undefined) {
        held.delete(slot.key);
        continue;
      }
      if (unsent !== undefined && !this.#publishedAt.has(unsent.key)) {
        held.set(unsent.key, { ...unsent, seq: ++this.#seq });
      }
    }
    for (const [key, entry] of held) this.#history.set(key, entry);
    this.#evict();
    this.#publishHistory(subject, before);
  }

  #publishHistory(subject: string, after: number): void {
    if (!this.watched) return;
    const sent = new Set<number>();
    for (const frame of this.#replay("", this.#attachedHistory(subject), [], after).frames) {
      if (
        frame.seq > after &&
        (frame.kind === "conversation-cleared" ||
          frame.kind === "message" ||
          frame.kind === "tool-result")
      ) {
        this.#deps.publish(subject, JSON.stringify(frame));
        sent.add(frame.seq);
      }
    }
    const now = this.#deps.now();
    for (const entry of this.#history.values()) {
      if (sent.has(entry.seq)) this.#publishedAt.set(entry.key, now);
    }
  }

  setTurn(subject: string, state: AgentStreamTurnState): void {
    const json = JSON.stringify(
      Object.fromEntries(Object.entries(state).sort(([left], [right]) => left.localeCompare(right)))
    );
    if (json === this.#turnJson) return;
    this.#turnJson = json;
    this.#seq += 1;
    this.#turn = { ...state, kind: "turn", seq: this.#seq, v: AGENT_STREAM_PROTOCOL };
    if (this.watched) this.#deps.publish(subject, JSON.stringify(this.#turn));
    this.#fitCommands(subject);
  }

  setCommands(subject: string, commands: readonly AgentStreamCommand[]): void {
    const seen = new Set<string>();
    const listed: AgentStreamCommand[] = [];
    const commandJson: string[] = [];
    const prefixBytes = [0];
    let bytes = 0;
    for (const command of commands) {
      if (listed.length >= AGENT_STREAM_LIMITS.commands) break;
      const name = command.name;
      if (name.length > AGENT_STREAM_LIMITS.commandNameChars) continue;
      if (!isTypableCommandName(name) || seen.has(name)) continue;
      seen.add(name);
      const normalized: AgentStreamCommand = {
        name,
        source: command.source,
        ...(command.description !== undefined && {
          description: capAgentStreamText(
            command.description,
            AGENT_STREAM_LIMITS.commandDescriptionChars
          ),
        }),
        ...(command.terminalOnly === true && { terminalOnly: true as const }),
      };
      const json = JSON.stringify(normalized);
      bytes += encoder.encode(json).length + (listed.length === 0 ? 0 : 1);
      commandJson.push(json);
      prefixBytes.push(bytes);
      listed.push(normalized);
    }
    this.#listedCommands = { commandJson, commands: listed, prefixBytes };
    this.#fitCommands(subject);
  }

  setSettings(subject: string, settings: AgentStreamSettingsState): void {
    const kept: AgentStreamSettingsState = settings.reported
      ? {
          ...(settings.model !== undefined && { model: settings.model }),
          models: [...settings.models],
          reported: true,
          thinking:
            settings.thinking === null
              ? null
              : { level: settings.thinking.level, levels: [...settings.thinking.levels] },
        }
      : { reported: false };
    const json = JSON.stringify(kept);
    if (json === this.#settingsJson) return;
    this.#settings = kept;
    this.#settingsJson = json;
    this.#seq += 1;
    this.#settingsSeq = this.#seq;
    if (this.watched) this.#deps.publish(subject, JSON.stringify(this.#settingsFrame(kept)));
    this.#fitCommands(subject);
  }

  setContext(
    subject: string,
    usage: ContextUsage | undefined,
    timing?: AgentStreamContextTiming
  ): void {
    if (usage === undefined || !(usage.contextWindow > 0)) {
      if (this.#context?.kind === "context-cleared") return;
      this.#context = { kind: "context-cleared", ...timing };
      this.#contextJson = undefined;
    } else {
      if (typeof usage.percent !== "number" && !(usage.tokens > 0)) return;
      const figures = { contextWindow: usage.contextWindow, tokens: usage.tokens };
      const json = JSON.stringify(figures);
      if (json === this.#contextJson) return;
      this.#context = { kind: "context", ...figures, ...timing };
      this.#contextJson = json;
    }
    this.#seq += 1;
    this.#contextSeq = this.#seq;
    if (this.watched) {
      this.#deps.publish(subject, JSON.stringify(this.#contextFrame(this.#context)));
    }
    this.#fitCommands(subject);
  }

  setPlan(subject: string, plan: AgentStreamPlan, toolCallId?: string): void {
    const frame = (fitted: AgentStreamPlan, seq = this.#seq + 1): AgentStreamPlanFrame => ({
      kind: "plan",
      plan: fitted,
      seq,
      v: AGENT_STREAM_PROTOCOL,
      ...(toolCallId === undefined ? {} : { toolCallId }),
    });
    const kept = fitPlan(plan, frame);
    const json = JSON.stringify([kept, toolCallId]);
    if (json === this.#planJson) return;
    this.#planJson = json;
    this.#seq += 1;
    this.#plan = frame(kept, this.#seq);
    if (this.watched) this.#deps.publish(subject, JSON.stringify(this.#plan));
    this.#fitCommands(subject);
  }

  setSubagents(
    subject: string,
    subagents: readonly AgentStreamSubagent[],
    omitted: number,
    runningOmitted: number
  ): void {
    const frame = (
      fitted: readonly AgentStreamSubagent[],
      left: number,
      running: number,
      seq = this.#seq + 1
    ): AgentStreamSubagentsFrame => ({
      kind: "subagents",
      seq,
      subagents: fitted,
      v: AGENT_STREAM_PROTOCOL,
      ...(left === 0 ? {} : { omitted: left, runningOmitted: running }),
    });
    const kept = fitSubagents(subagents, omitted, runningOmitted, frame);
    const json = JSON.stringify([kept.subagents, kept.omitted, kept.runningOmitted]);
    if (json === this.#subagentsJson) return;
    this.#subagentsJson = json;
    this.#seq += 1;
    this.#subagents = frame(kept.subagents, kept.omitted, kept.runningOmitted, this.#seq);
    if (this.watched) this.#deps.publish(subject, JSON.stringify(this.#subagents));
    this.#fitCommands(subject);
  }

  #fitCommands(subject: string): void {
    const listed = this.#listedCommands;
    if (listed === undefined) return;
    const turn = this.#turn === undefined ? 0 : jsonBytes(this.#turn) + 1;
    const settings =
      this.#settings === undefined ? 0 : jsonBytes(this.#settingsFrame(this.#settings)) + 1;
    const context =
      this.#context === undefined ? 0 : jsonBytes(this.#contextFrame(this.#context)) + 1;
    const plan = this.#plan === undefined ? 0 : jsonBytes(this.#plan) + 1;
    const subagents = this.#subagents === undefined ? 0 : jsonBytes(this.#subagents) + 1;
    const clear = this.#cleared === undefined ? 0 : jsonBytes(this.#cleared) + 1;
    const emptyBytes = jsonBytes(this.#commandsFrame(EMPTY_COMMANDS, this.#seq + 1));
    const limit =
      AGENT_STREAM_LIMITS.historyBytes -
      JSON_ARRAY_BYTES -
      clear -
      turn -
      settings -
      context -
      plan -
      subagents -
      emptyBytes;
    const { commandJson, commands, prefixBytes } = listed;
    const previous = this.#commands;
    const previousList = this.#fitListed;
    const sameList = listed === previousList;
    let count = sameList ? (previous?.length ?? 0) : commands.length;
    while (count > 0 && (prefixBytes[count] ?? Infinity) > limit) count -= 1;
    while (count < commands.length && (prefixBytes[count + 1] ?? Infinity) <= limit) count += 1;
    this.#fitListed = listed;
    if (
      previous?.length === count &&
      (sameList ||
        previous.every((_, index) => previousList?.commandJson[index] === commandJson[index]))
    ) {
      return;
    }
    const kept = count === commands.length ? commands : commands.slice(0, count);
    this.#commands = kept;
    this.#seq += 1;
    this.#commandsSeq = this.#seq;
    if (this.watched) this.#deps.publish(subject, JSON.stringify(this.#commandsFrame(kept)));
  }

  #commandsFrame(
    commands: readonly AgentStreamCommand[],
    seq = this.#commandsSeq
  ): AgentStreamFrame {
    return { commands, kind: "commands", seq, v: AGENT_STREAM_PROTOCOL };
  }

  #settingsFrame(settings: AgentStreamSettingsState): AgentStreamSettings {
    return { ...settings, kind: "settings", seq: this.#settingsSeq, v: AGENT_STREAM_PROTOCOL };
  }

  #contextFrame(context: AgentStreamContextSlot): AgentStreamFrame {
    return { ...context, seq: this.#contextSeq, v: AGENT_STREAM_PROTOCOL };
  }

  record(
    subject: string,
    raw: unknown,
    streaming: boolean,
    dispatchMessageId?: string,
    source?: "journal" | "update" | AgentStreamPosition,
    written = true
  ): boolean {
    this.#approvalSubject = subject;
    if (this.#pageIndex !== undefined && !this.watched) this.#pageIndex = undefined;
    const kept = this.#record(subject, raw, streaming, dispatchMessageId, source, written);
    const ending = streaming ? undefined : this.#deps.failedReply?.(raw);
    if (ending !== undefined) {
      const journal = typeof source === "string" ? source : undefined;
      this.#record(subject, ending, false, undefined, journal, written);
    }
    return kept;
  }

  #record(
    subject: string,
    raw: unknown,
    streaming: boolean,
    dispatchMessageId: string | undefined,
    source: "journal" | "update" | AgentStreamPosition | undefined,
    written: boolean
  ): boolean {
    const { entry, moved } = this.#keep(
      raw,
      streaming,
      dispatchMessageId,
      typeof source === "string" ? source : undefined,
      typeof source === "object" ? source : undefined,
      undefined,
      written
    );
    for (const draft of moved) this.#show(subject, draft);
    if (entry === undefined) return false;
    this.#show(subject, entry, entry.streaming);
    return true;
  }

  reviseEvent(subject: string, id: string, event?: AgentStreamEvent): void {
    const key = `m:${AGENT_STREAM_EVENT_ID_PREFIX}${id}`;
    const previous = this.#history.get(key);
    if (previous === undefined) return;
    if (event === undefined) {
      this.#withdraw(subject, key);
      return;
    }
    const slot = readSlot(event, previous.at);
    if (slot === null || slot.key !== key) return;
    const host = detachedEvent(slot.message.host);
    if (showsSame(host, previous.message.host)) return;
    this.#showAgain(subject, { ...previous, message: { ...slot.message, host } });
  }

  #withdraw(subject: string, key: string): void {
    this.#history.delete(key);
    this.#settled.delete(key);
    this.#publishedAt.delete(key);
    this.#cleared = { kind: "conversation-cleared", seq: ++this.#seq, v: AGENT_STREAM_PROTOCOL };
    for (const entry of [...this.#history.values()]) {
      this.#history.set(entry.key, { ...entry, seq: ++this.#seq });
    }
    if (this.#plan !== undefined) this.#plan = { ...this.#plan, seq: ++this.#seq };
    if (this.#subagents !== undefined) this.#subagents = { ...this.#subagents, seq: ++this.#seq };
    this.#fitCommands(subject);
    const history = this.#attachedHistory(subject);
    if (!this.watched) {
      if (history !== undefined) history.unwatchedThrough = this.#seq;
      return;
    }
    this.publishReplacement(subject);
    if (this.#plan !== undefined) this.#deps.publish(subject, JSON.stringify(this.#plan));
    if (this.#subagents !== undefined) this.#deps.publish(subject, JSON.stringify(this.#subagents));
    const seq = ++this.#seq;
    this.#observedThrough = seq;
    if (history !== undefined) {
      history.unwatchedThrough = seq;
      history.announcedUnwatchedThrough = seq;
    }
    const notice: AgentStreamReplayNeededFrame = {
      kind: "replay-needed",
      seq,
      v: AGENT_STREAM_PROTOCOL,
    };
    this.#deps.publish(subject, JSON.stringify(notice));
  }

  placeOf(key: string): number | undefined {
    return this.#history.get(key)?.at;
  }

  newestPlace(): number | undefined {
    let newest: number | undefined;
    for (const { at } of this.#history.values()) newest = Math.max(newest ?? at, at);
    return newest;
  }

  reposition(subject: string, key: string, position: AgentStreamPosition): void {
    const previous = this.#history.get(key);
    if (previous === undefined || previous.at === position.at) return;
    if (this.#kindOf(previous.written, previous.committed) === "counted") {
      this.#order.count({ at: position.at, key });
    }
    this.#showAgain(subject, previous, position.at);
  }

  setToolApproval(approval: AgentStreamToolApproval, callKey?: string): string | undefined {
    const { id, toolCallId, turnId } = approval;
    let groups = this.#approvals.get(toolCallId);
    if (!groups) {
      groups = new Map();
      this.#approvals.set(toolCallId, groups);
    }
    let group = groups.get(turnId);
    if (!group) {
      group = { callKey, requests: [] };
      groups.set(turnId, group);
    }
    const { requests } = group;
    const index = requests.findIndex((item) => item.id === id);
    const prior = requests[index];
    if (prior !== undefined) {
      if ((prior.state !== "pending" && prior.state !== "unknown") || approval.state === "pending") {
        return group.callKey;
      }
      requests[index] = approval;
    } else {
      requests.push(approval);
    }
    const subject = this.#historySource?.framesSubject ?? this.#approvalSubject;
    if (subject === undefined) return group.callKey;
    let call: RingEntry | undefined;
    for (const row of this.#history.values()) {
      if (row.message.role !== "assistant" || (group.callKey && row.key !== group.callKey)) continue;
      if (row.turnId !== undefined && row.turnId !== turnId) continue;
      if (toolCallIds(row.message.host.content).includes(toolCallId)) call = row;
    }
    if (call) {
      group.callKey = call.key;
      this.#showAgain(subject, call);
    }
    const result = this.#currentResult(toolCallId);
    if ((result && (result.turnId === turnId || (result.turnId === undefined && groups.size === 1))) ||
      (!result && groups.size === 1 && this.#resultsOutsideRing.has(toolCallId))) {
      this.redrawResult(subject, toolCallId);
    }
    return group.callKey;
  }

  #currentResult(toolCallId: string): RingEntry | undefined {
    const key = this.#latestResult.get(toolCallId);
    return key === undefined ? undefined : this.#history.get(key);
  }

  redrawResult(subject: string, toolCallId: string): void {
    const previous = this.#currentResult(toolCallId);
    if (previous !== undefined) {
      this.#showAgain(subject, previous);
      return;
    }
    const history = this.#attachedHistory(subject);
    if (history === undefined || !this.#resultsOutsideRing.has(toolCallId)) return;
    if (!this.watched) {
      history.unwatchedThrough = ++this.#seq;
      return;
    }
    void history.readResult(toolCallId).then(
      (frame) => {
        if (
          frame === undefined ||
          this.#attachedHistory(subject) !== history ||
          !this.watched ||
          this.#currentResult(toolCallId) !== undefined
        ) {
          return;
        }
        const seq = ++this.#seq;
        this.#observedThrough = seq;
        this.#deps.publish(
          subject,
          JSON.stringify(Object.assign(frame, { publishedAt: this.#deps.now(), seq }))
        );
      },
      () => undefined
    );
  }

  redrawCall(subject: string, toolCallId: string): void {
    for (const previous of this.#history.values()) {
      if (
        previous.message.role !== "assistant" ||
        !toolCallIds(previous.message.host.content).includes(toolCallId)
      ) {
        continue;
      }
      this.#showAgain(subject, previous);
      return;
    }
  }

  turnEnded(subject: string, through: number): void {
    const before = this.#turnEndedThrough;
    if (before !== undefined && through <= before) return;
    this.#turnEndedThrough = through;
    for (const previous of [...this.#history.values()]) {
      if (
        previous.message.role !== "assistant" ||
        previous.at > through ||
        (before !== undefined && previous.at <= before) ||
        toolCallIds(previous.message.host.content).every(
          (id) => (this.#currentResult(id)?.at ?? -Infinity) >= previous.at
        )
      ) {
        continue;
      }
      this.#showAgain(subject, previous);
    }
  }

  #ringSettling(): CallSettling {
    return {
      answered: (id, at) => (this.#currentResult(id)?.at ?? -Infinity) >= at,
      through: this.#turnEndedThrough,
    };
  }

  #showAgain(subject: string, previous: RingEntry, at = previous.at): void {
    const entry = { ...previous, at, seq: ++this.#seq };
    this.#history.set(entry.key, entry);
    this.#show(subject, entry);
  }

  supersede(subject: string, key: string, superseded: string): void {
    const previous = this.#history.get(key);
    if (previous === undefined || key === superseded || !this.#history.has(superseded)) return;
    for (const groups of this.#approvals.values()) {
      for (const group of groups.values()) {
        if (group.callKey === superseded) group.callKey = key;
      }
    }
    this.#forget(superseded);
    const entry: RingEntry = {
      ...previous,
      seq: ++this.#seq,
      supersedes: [...(previous.supersedes ?? []), superseded.slice(2)],
    };
    this.#history.set(key, entry);
    this.#show(subject, entry);
  }

  #forget(key: string): void {
    const held = this.#history.get(key);
    if (held !== undefined) this.#pageIndex?.rows.move(key, held.at);
    const callId = held?.message.toolCallId;
    if (callId !== undefined && this.#latestResult.get(callId) === key) this.#latestResult.delete(callId);
    this.#history.delete(key);
    this.#settled.delete(key);
    this.#publishedAt.delete(key);
  }

  #show(subject: string, entry: RingEntry, snapshot = false): void {
    if (!this.watched) {
      const history = this.#attachedHistory(subject);
      if (history !== undefined) history.unwatchedThrough = entry.seq;
      return;
    }
    this.#observedThrough = entry.seq;
    const now = this.#deps.now();
    const published = this.#publishedAt.get(entry.key);
    if (
      snapshot &&
      published !== undefined &&
      now - published < AGENT_STREAM_LIMITS.snapshotIntervalMs
    ) {
      return;
    }
    if (this.#history.has(entry.key)) this.#publishedAt.set(entry.key, now);
    const publishedAt =
      entry.message.role === "event" && entry.message.host.readBackgroundJobs !== undefined
        ? this.#deps.now()
        : undefined;
    const frame = this.#frameFor(entry, this.#cleared, this.#ringSettling(), {
      hasHistory: this.#attachedHistory(subject) !== undefined,
      publishedAt,
    });
    if (frame === undefined || frame === null) return;
    const timed = JSON.stringify({ ...frame, publishedAt: publishedAt ?? this.#deps.now() });
    const omitStamp =
      publishedAt !== undefined &&
      encoder.encode(timed).length + JSON_ARRAY_BYTES > AGENT_STREAM_LIMITS.historyBytes;
    this.#deps.publish(subject, omitStamp ? JSON.stringify(frame) : timed);
  }

  restore<M>(
    messages: Iterable<M>,
    dispatchMessageIdOf?: (message: M) => string | undefined,
    whole?: () => Iterable<M> | undefined
  ): boolean {
    const walk = transcriptWalk();
    const placed = this.#placed(messages, walk);
    const slots = new Map<string, TranscriptEntry<M>>();
    if (this.#attachedHistory() !== undefined) {
      const { evicted, latest } = selectRestoreTail(placed);
      for (const entry of latest) slots.set(entry.key, entry);
      this.#historyEvicted ||= evicted;
    } else {
      for (const entry of placed) {
        slots.set(entry.key, entry);
        if (slots.size <= AGENT_STREAM_LIMITS.historyMessages) continue;
        const oldest = slots.keys().next();
        if (oldest.done !== true) slots.delete(oldest.value);
        this.#historyEvicted = true;
      }
    }
    this.#order.adopt(walk.order);
    this.#restoreSlots(slots, dispatchMessageIdOf);
    if (whole !== undefined && this.#attachedHistory() !== undefined) this.#pendingOrder = whole;
    this.#ordering = undefined;
    if (!this.watched && !this.#armWhenOrdered) return false;
    if (this.#pendingOrder === undefined) {
      if (!this.watched) return this.#ordered(true, true);
      this.#observedThrough = this.#seq;
      return false;
    }
    this.#armWhenOrdered = true;
    return this.#continueOrdering(true);
  }

  async restoreHistory<M, Body>(
    transcript: AgentStreamHistoryRead<M, Body>,
    priorTo: number,
    isCurrent: () => boolean
  ): Promise<boolean> {
    const history = this.#attachedHistory();
    if (history === undefined || !isCurrent()) return false;
    const walk = transcriptWalk(priorTo);
    const { evicted, latest } = selectRestoreTail(
      this.#placed(transcript.messages, walk, transcript.positionOf)
    );
    const slots = new Map<string, { readonly at: number; readonly raw: Body }>();
    const collected = await transcript.withMessageBodies(async (materialize) => {
      for (const { at, key, raw } of latest) {
        if (!isCurrent() || this.#attachedHistory() !== history) return false;
        slots.set(key, { at, raw: await materialize(raw) });
      }
      return true;
    });
    if (collected !== true || !isCurrent() || this.#attachedHistory() !== history) return false;
    this.#historyEvicted ||= evicted;
    this.#order.adopt(walk.order);
    this.#restoreSlots(slots, transcript.dispatchMessageIdOf);
    return true;
  }

  #continueOrdering(announce: boolean): boolean {
    const pending = this.#pendingOrder;
    if (pending === undefined) return false;
    this.#ordering ??= this.#orderWalk(pending);
    const walk = this.#ordering;
    const slice = new LoopSlice();
    try {
      for (;;) {
        const step = walk.next();
        if (step.done === true) return this.#ordered(step.value, announce);
        if (slice.spent) break;
      }
    } catch (error) {
      this.#ordered(false, announce);
      throw error;
    }
    this.#watchedUntil = 0;
    setTimeout(() => {
      if (this.#ordering !== walk) return;
      try {
        this.#continueOrdering(true);
      } catch (error) {
        this.#deps.failed?.(error);
      }
    }, 0);
    return false;
  }

  #ordered(ready: boolean, announce: boolean): boolean {
    this.#ordering = undefined;
    if (!ready) {
      this.#watchedUntil = 0;
      this.#armWhenOrdered = false;
      return false;
    }
    if (this.watched) {
      this.#observedThrough = this.#seq;
      this.#armWhenOrdered = false;
      return false;
    }
    this.#arm();
    const history = this.#attachedHistory();
    if (!announce || history === undefined) return false;
    this.publishState(history.framesSubject);
    this.publishReplacement(history.framesSubject);
    return true;
  }

  *#orderWalk(pending: () => Iterable<unknown> | undefined): Generator<undefined, boolean> {
    const history = this.#attachedHistory();
    const messages = pending();
    if (history === undefined || messages === undefined) return false;
    const sliced = !Array.isArray(messages) || messages.length > ORDER_UNSLICED_MESSAGES;
    const order = new ConversationOrder();
    const drafts = new Map<string, OrderedHistoryEntry>();
    const reports: OrderedHistoryEntry[] = [];
    for (const { at, committed, key, seq, written } of this.#history.values()) {
      if (seq > this.#observedThrough) continue;
      const kind = this.#kindOf(written, committed);
      if (kind === "draft") drafts.set(key, { at, key });
      else if (kind === "report") reports.push({ at, key });
    }
    const placed = new Map<string, number>();
    const take = (entry: OrderedHistoryEntry): void => {
      for (const { at, draft } of order.take(entry, [...drafts.values()])) {
        drafts.set(draft.key, { at, key: draft.key });
        placed.set(draft.key, at);
      }
    };
    const inTranscript = new Set<string>();
    let pagesOnly: OrderedHistoryEntry | undefined;
    for (const raw of messages) {
      if (sliced) yield;
      const slot = readSlot(raw, order.next(undefined));
      if (slot === null) continue;
      const { key, message } = slot;
      inTranscript.add(key);
      drafts.delete(key);
      const held = this.#history.get(key);
      if (held !== undefined && held.seq <= this.#observedThrough) {
        order.count({ at: placed.get(key) ?? held.at, key });
        continue;
      }
      const entry = { at: order.next(message.timestamp, key), key };
      take(entry);
      if (held !== undefined) placed.set(key, entry.at);
      else if (pagesOnly === undefined || compareHistory(entry, pagesOnly) > 0) pagesOnly = entry;
    }
    for (const { at, committed, key, message, seq, written } of this.#history.values()) {
      if (inTranscript.has(key)) continue;
      const kind = this.#kindOf(written, committed);
      if (seq <= this.#observedThrough) {
        if (kind === "counted") order.count({ at: placed.get(key) ?? at, key });
        continue;
      }
      const place = order.place(kind, message.timestamp, key, {
        drafts: [...drafts.values()],
        reports,
      });
      if (kind === "counted") take({ at: place, key });
      else if (kind === "draft") drafts.set(key, { at: place, key });
      else reports.push({ at: place, key });
      placed.set(key, place);
    }
    this.#pendingOrder = undefined;
    const moved: RingEntry[] = [];
    for (const [key, at] of placed) {
      const entry = this.#history.get(key);
      if (entry === undefined) continue;
      if (entry.seq > this.#observedThrough) {
        this.#history.set(key, { ...entry, at });
        continue;
      }
      moved.push(this.#moveDraft(entry, at));
    }
    for (const entry of [...this.#history.values()]) {
      if (pagesOnly === undefined || !inTranscript.has(entry.key)) continue;
      if (compareHistory(entry, pagesOnly) > 0) continue;
      this.#noteOutsideRing(entry.key);
      this.#forget(entry.key);
      this.#historyEvicted = true;
    }
    this.#order = order;
    for (const draft of moved) this.#show(history.framesSubject, draft);
    return true;
  }

  #moveDraft(draft: RingEntry, at: number): RingEntry {
    const moved = { ...draft, at, seq: ++this.#seq };
    this.#history.set(draft.key, moved);
    return moved;
  }

  *#placed<M>(
    messages: Iterable<M>,
    walk: TranscriptWalk,
    positionOf?: (message: M) => { readonly at: number } | undefined
  ): Generator<TranscriptEntry<M>> {
    for (const raw of messages) {
      const entry = this.#placeNext(walk, raw, positionOf);
      if (entry !== undefined) yield entry;
    }
  }

  #placeNext<M>(
    walk: TranscriptWalk,
    raw: M,
    positionOf: ((message: M) => { readonly at: number } | undefined) | undefined
  ): TranscriptEntry<M> | undefined {
    const { order, walked } = walk;
    const position = positionOf?.(raw);
    const slot = readSlot(raw, position?.at ?? order.next(undefined));
    if (slot === null) return undefined;
    const { key, message } = slot;
    if ((position?.at ?? message.timestamp) >= walk.priorTo) return undefined;
    if (key === walk.restartAt) order.reset();
    const first = walked.get(key);
    const at =
      this.#history.get(key)?.at ?? first ?? position?.at ?? order.next(message.timestamp, key);
    order.count({ at, key });
    if (first === undefined) walked.set(key, at);
    return { at, key, raw, ...(slot.historyTie !== undefined && { historyTie: slot.historyTie }) };
  }

  #restoreSlots<M>(
    slots: ReadonlyMap<string, { readonly at: number; readonly raw: M }>,
    dispatchMessageIdOf: ((message: M) => string | undefined) | undefined
  ): void {
    const held = new Map(this.#history);
    this.#history.clear();
    for (const [key, { at, raw }] of slots) {
      const previous = held.get(key);
      const message = readMessage(raw, at);
      if (message === null) continue;
      if (previous !== undefined) {
        if (!this.#deps.journalOrder) continue;
        held.delete(key);
        if (!previous.streaming) {
          keepHeardStop(raw, previous);
          this.#history.set(key, { ...previous, committed: true });
          continue;
        }
      }
      this.#keep(
        message.role === "event" ? raw : detached(raw),
        false,
        dispatchMessageIdOf?.(raw) ?? previous?.dispatchMessageId,
        this.#deps.journalOrder ? "journal" : undefined,
        undefined,
        at
      );
    }
    for (const [key, entry] of held) this.#history.set(key, entry);
    this.#evict();
  }

  readonly keepHeardStop = (raw: unknown): void => {
    if (typeof raw !== "object" || raw === null || (raw as HostMessage).role !== "assistant")
      return;
    const slot = readSlot(raw, undefined);
    const heard = slot === null ? undefined : this.#history.get(slot.key);
    if (heard !== undefined) keepHeardStop(raw, heard);
  };

  #kindOf(written: boolean, committed: boolean): ConversationRow {
    if (!written) return "report";
    return committed || this.#deps.journalOrder !== true ? "counted" : "draft";
  }

  #uncounted(): UncountedRows<RingEntry> {
    const drafts: RingEntry[] = [];
    const reports: RingEntry[] = [];
    for (const entry of this.#history.values()) {
      const kind = this.#kindOf(entry.written, entry.committed);
      if (kind === "draft") drafts.push(entry);
      else if (kind === "report") reports.push(entry);
    }
    return { drafts, reports };
  }

  #slot(raw: unknown, kind: ConversationRow): Slot | null {
    const timed = readSlot(raw, undefined);
    if (timed !== null) return timed;
    const uncounted = this.#uncounted();
    if (kind !== "counted") {
      const last = placedLast(kind === "draft" ? uncounted.drafts : uncounted.reports);
      if (last !== undefined) {
        const again = readSlot(raw, last.at);
        if (again?.key === last.key) return again;
      }
    }
    const place = this.#order.place(kind, undefined, undefined, uncounted);
    const slot = readSlot(raw, place);
    return slot === null ? null : { ...slot, place };
  }

  #keep(
    raw: unknown,
    streaming: boolean,
    dispatchMessageId: string | undefined,
    source?: "journal" | "update",
    position?: AgentStreamPosition,
    restoredAt?: number,
    written = true
  ): { readonly entry?: RingEntry; readonly moved: readonly RingEntry[] } {
    const committed = source === "journal";
    const kind = this.#kindOf(written, committed);
    const given = restoredAt ?? position?.at;
    const slot = given === undefined ? this.#slot(raw, kind) : readSlot(raw, given);
    if (slot === null) return { moved: [] };
    const { key, message } = slot;
    const stillStreaming = message.role === "assistant" && streaming;
    const previous = this.#history.get(key);
    const firstCommit = committed && previous?.committed !== true;
    const heardEvent = firstCommit && previous !== undefined;
    if (
      this.#settled.has(key) &&
      (stillStreaming ||
        (message.role === "event" && !heardEvent && !bringsWords(previous, message)))
    ) {
      return { moved: [] };
    }
    if (source === "update" && this.#cleared !== undefined && previous === undefined) {
      return { moved: [] };
    }
    if (
      previous?.committed &&
      !previous.streaming &&
      (dispatchMessageId === undefined || dispatchMessageId === previous.dispatchMessageId)
    ) {
      return { moved: [] };
    }
    const unplaced = given === undefined;
    let kept = message;
    if (firstCommit && previous !== undefined && !previous.streaming) {
      keepHeardStop(raw, previous);
      kept = previous.message;
    } else if (message.role === "event") kept = { ...message, host: detachedEvent(message.host) };
    else if (firstCommit && unplaced) kept = { ...message, host: detached(raw) as HostMessage };
    let at: number;
    const moved: RingEntry[] = [];
    if (given !== undefined) {
      at = given;
      if (kind === "counted") this.#order.count({ at, key });
    } else if (previous !== undefined && !(firstCommit && this.#deps.journalOrder)) {
      at = previous.at;
    } else {
      const uncounted = this.#uncounted();
      at = slot.place ?? this.#order.place(kind, message.timestamp, key, uncounted);
      if (kind === "counted") {
        for (const { at: place, draft } of this.#order.take({ at, key }, uncounted.drafts)) {
          moved.push(this.#moveDraft(draft, place));
        }
      }
    }
    if (firstCommit && previous !== undefined && unplaced) {
      this.#history.delete(key);
      if (
        at === previous.at &&
        !previous.streaming &&
        (dispatchMessageId === undefined || dispatchMessageId === previous.dispatchMessageId)
      ) {
        this.#history.set(key, { ...previous, committed: true });
        return { moved };
      }
    }
    this.#seq += 1;
    const entry: RingEntry = {
      at,
      committed: committed || previous?.committed === true,
      dispatchMessageId: dispatchMessageId ?? previous?.dispatchMessageId,
      key,
      ...(slot.historyTie !== undefined && { historyTie: slot.historyTie }),
      message: kept,
      seq: this.#seq,
      streaming: stillStreaming,
      written,
      ...(previous?.turnId !== undefined
        ? { turnId: previous.turnId }
        : restoredAt === undefined && this.#turn?.running
          ? { turnId: this.#turn.turnId }
          : {}),
      ...(previous?.supersedes !== undefined && { supersedes: previous.supersedes }),
    };
    this.#history.set(key, entry);
    if (kept.role === "toolResult" && kept.toolCallId !== undefined &&
        (this.#currentResult(kept.toolCallId)?.at ?? -Infinity) <= at) {
      this.#latestResult.set(kept.toolCallId, key);
    }
    if (!stillStreaming) this.#settled.add(key);
    this.#evict();
    return { entry, moved };
  }

  #evict(): void {
    while (this.#history.size > AGENT_STREAM_LIMITS.historyMessages) {
      let oldest = this.#history.values().next().value;
      if (oldest === undefined) break;
      if (this.#attachedHistory() !== undefined) {
        for (const entry of this.#history.values()) {
          if (compareHistory(entry, oldest) < 0) oldest = entry;
        }
      }
      this.#noteOutsideRing(oldest.key);
      this.#forget(oldest.key);
      this.#historyEvicted = true;
    }
  }

  replay(
    sessionID: string,
    stateFrames: readonly AgentStreamStateFrameName[] = []
  ): AgentStreamReplay {
    if (!this.watched) {
      return {
        frames: [],
        session_id: sessionID,
        v: AGENT_STREAM_PROTOCOL,
        ...(this.#deps.dispatchCards && { dispatchCards: true as const }),
      };
    }
    const history = this.#attachedHistory(agentStreamFramesSubject(sessionID));
    return this.#replay(sessionID, history, stateFrames);
  }

  #replay(
    sessionID: string,
    history: AttachedHistory | undefined,
    stateFrames: readonly AgentStreamStateFrameName[],
    after?: number
  ): AgentStreamReplay {
    const ordered = [...this.#history.values()].sort(
      history === undefined ? (left, right) => left.at - right.at : compareHistory
    );
    const tail: AgentStreamFrame[] = [];
    const clear = this.#cleared === undefined ? 0 : jsonBytes(this.#cleared) + 1;
    if (this.#turn !== undefined) tail.push(this.#turn);
    if (this.#settings !== undefined) tail.push(this.#settingsFrame(this.#settings));
    if (this.#context !== undefined) tail.push(this.#contextFrame(this.#context));
    if (this.#plan !== undefined && stateFrames.includes("plan")) tail.push(this.#plan);
    if (this.#subagents !== undefined && stateFrames.includes("subagents")) {
      tail.push(this.#subagents);
    }
    if (this.#commands !== undefined) tail.push(this.#commandsFrame(this.#commands));
    let used =
      JSON_ARRAY_BYTES +
      clear +
      tail.reduce((bytes, frame, index) => bytes + jsonBytes(frame) + (index === 0 ? 0 : 1), 0);
    const replayFrameBytes = AGENT_STREAM_LIMITS.historyBytes - used - (tail.length > 0 ? 1 : 0);
    const frames: AgentStreamFrame[] = [];
    let cut = false;
    let first: RingEntry | undefined;
    const settling = this.#ringSettling();
    for (let index = ordered.length - 1; index >= 0; index -= 1) {
      const entry = ordered[index];
      if (entry === undefined) continue;
      const separator = frames.length > 0 || tail.length > 0 ? 1 : 0;
      const frame = this.#frameFor(entry, this.#cleared, settling, {
        after: after ?? 0,
        byteLimit: replayFrameBytes,
        hasHistory: history !== undefined,
        page: history !== undefined && after === undefined ? "replay" : undefined,
        remainingBytes:
          first === undefined ? undefined : AGENT_STREAM_LIMITS.historyBytes - used - separator,
      });
      if (frame === undefined) continue;
      if (frame === null) {
        cut = true;
        break;
      }
      const cost = jsonBytes(frame) + separator;
      if (used + cost > AGENT_STREAM_LIMITS.historyBytes) {
        cut = true;
        break;
      }
      used += cost;
      first = entry;
      frames.push(frame);
    }
    frames.reverse();
    if (this.#cleared !== undefined) frames.unshift(this.#cleared);
    frames.push(...tail);
    const earlier =
      history === undefined
        ? undefined
        : cut || this.#needsTranscript(history)
          ? historyCursor(history.secret, first)
          : null;
    const unwatchedThrough = history?.unwatchedThrough;
    return {
      frames,
      session_id: sessionID,
      v: AGENT_STREAM_PROTOCOL,
      ...(this.#conversation === undefined ? {} : { conversation: this.#conversation }),
      ...(earlier === undefined ? {} : { earlier }),
      ...(unwatchedThrough === undefined ? {} : { unwatchedThrough }),
      ...(this.#deps.dispatchCards && { dispatchCards: true as const }),
    };
  }

  mintCursor(body: string): string | undefined {
    return adapterCursor(this.#adapterSecret, body);
  }

  adapterPage(
    sessionID: string,
    messages: readonly unknown[],
    earlier: (start: number) => string | undefined,
    ended: boolean
  ): { readonly page: AgentStreamHistoryPage; readonly start: number } {
    return buildAdapterPage(this.#frameFor, sessionID, messages, earlier, ended);
  }

  answerHistory(
    sessionID: string,
    before: string
  ): Promise<AgentStreamHistoryPage | AgentStreamImagePiece | undefined> {
    return answerHistoryRequest(this.#answerer, sessionID, before);
  }

  async history(sessionID: string, before: string): Promise<AgentStreamHistoryPage | undefined> {
    if (!this.watched) {
      this.#pageIndex = undefined;
      return undefined;
    }
    const history = this.#attachedHistory(agentStreamFramesSubject(sessionID));
    if (history === undefined) return undefined;
    if (before === AGENT_STREAM_HISTORY_PROBE) {
      return { kind: "history", session_id: sessionID, v: AGENT_STREAM_PROTOCOL, frames: [] };
    }
    const boundary = readHistoryCursor(history.secret, before);
    if (boundary === undefined) return undefined;

    const page = this.#needsTranscript(history)
      ? await history.readPage(boundary)
      : await this.#ringPage(history, boundary);
    return this.#attachedHistory() === history && this.watched ? page : undefined;
  }

  #ringPage(
    history: AttachedHistory,
    boundary: HistoryBoundary
  ): Promise<AgentStreamHistoryPage | undefined> | undefined {
    const selection = selectHistoryPage(this.#history.values(), boundary);
    if (selection === undefined) return undefined;
    return buildHistoryPage(history.sessionID, history.secret, selection, (entry, remainingBytes) =>
      this.#frameFor(entry, this.#cleared, this.#ringSettling(), {
        hasHistory: true,
        page: "earlier",
        remainingBytes,
      })
    );
  }

  async #indexed<M>(
    history: AttachedHistory,
    messages: readonly M[],
    positionOf: ((message: M) => { readonly at: number } | undefined) | undefined
  ): Promise<PageIndex | undefined> {
    let index = this.#pageIndex;
    if (
      index === undefined ||
      index.history !== history ||
      index.messages !== messages ||
      messages.length < index.read
    ) {
      index = {
        history,
        messages,
        read: 0,
        results: new Map(),
        rows: new TranscriptRows(),
        walk: transcriptWalk(Number.POSITIVE_INFINITY, this.#order.first),
      };
      this.#pageIndex = index;
    }
    const slice = new LoopSlice();
    while (index.read < messages.length) {
      const position = index.read;
      const raw = messages[position];
      const entry = raw === undefined ? undefined : this.#placeNext(index.walk, raw, positionOf);
      if (entry !== undefined) {
        const row = index.rows.add(entry.key, entry.at, position, entry.historyTie);
        if (entry.key.startsWith("t:")) {
          const callId = entry.key.slice(entry.key.indexOf(":", 2) + 1);
          index.results.set(callId, row);
        }
      }
      index.read = position + 1;
      if (!slice.spent) continue;
      await slice.next();
      if (this.#attachedHistory() !== history || !this.watched) return undefined;
    }
    return index;
  }

  async #transcriptPage<M, Body>(
    history: AttachedHistory,
    boundary: HistoryBoundary,
    transcript: AgentStreamHistoryRead<M, Body>
  ): Promise<AgentStreamHistoryPage | undefined> {
    const messages = transcript.messages;
    const index = await this.#indexed(history, messages, transcript.positionOf);
    if (index === undefined) return undefined;
    const selection = selectHistoryPage(
      [...this.#history.values(), ...index.rows.page(boundary, this.#history)],
      boundary
    );
    if (selection === undefined) return undefined;
    const settling: CallSettling = {
      answered: (id, at) =>
        (this.#currentResult(id)?.at ?? -Infinity) >= at || (index.results.get(id)?.at ?? -Infinity) >= at,
      through: this.#turnEndedThrough,
    };
    return transcript.withMessageBodies((materialize) =>
      buildHistoryPage(history.sessionID, history.secret, selection, (entry, remainingBytes) => {
        const presentation = { hasHistory: true, page: "earlier", remainingBytes } as const;
        if (!("position" in entry)) {
          return this.#frameFor(entry, this.#cleared, settling, presentation);
        }
        const raw = messages[entry.position];
        if (raw === undefined) return Promise.resolve(undefined);
        this.#noteOutsideRing(entry.key);
        return this.#transcriptFrame(
          history,
          transcript,
          materialize,
          raw,
          entry,
          settling,
          presentation
        );
      })
    );
  }

  #noteOutsideRing(key: string): void {
    if (!key.startsWith("t:")) return;
    const callId = key.slice(key.indexOf(":", 2) + 1);
    this.#resultsOutsideRing.delete(callId);
    rememberBounded(this.#resultsOutsideRing, callId, RESULTS_OUTSIDE_RING_MAX);
  }

  async #transcriptFrame<M, Body>(
    history: AttachedHistory,
    transcript: AgentStreamHistoryRead<M, Body>,
    materialize: (message: M) => Promise<Body>,
    raw: M,
    entry: TranscriptRow,
    settling: CallSettling,
    presentation: FramePresentation = { hasHistory: true }
  ): Promise<AgentStreamFrame | null | undefined> {
    const body = await materialize(raw);
    const message = readMessage(body, entry.at);
    if (message === null || this.#attachedHistory() !== history || !this.watched) return undefined;
    return this.#frameFor(
      {
        ...entry,
        committed: true,
        dispatchMessageId: transcript.dispatchMessageIdOf?.(body),
        message,
        seq: AGENT_STREAM_TRANSCRIPT_SEQ,
        streaming: false,
        written: true,
      },
      this.#cleared,
      settling,
      presentation
    );
  }

  async #transcriptResult<M, Body>(
    history: AttachedHistory,
    transcript: AgentStreamHistoryRead<M, Body>,
    toolCallId: string
  ): Promise<AgentStreamFrame | undefined> {
    if (this.#currentResult(toolCallId) !== undefined) return undefined;
    const messages = transcript.messages;
    const index = await this.#indexed(history, messages, transcript.positionOf);
    // A live redraw can carry a later timestamp than the stored result.
    // Restore the last journal occurrence at its own position.
    const row = index?.results.get(toolCallId);
    const raw = row === undefined ? undefined : messages[row.position];
    if (row === undefined || raw === undefined) return undefined;
    const result = await transcript.withMessageBodies((materialize) =>
      this.#transcriptFrame(history, transcript, materialize, raw, row, this.#ringSettling())
    );
    return result ?? undefined;
  }
}
