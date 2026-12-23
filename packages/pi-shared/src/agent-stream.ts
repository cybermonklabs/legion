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
  type AgentStreamTurnFrame,
  agentStreamFramesSubject,
  capAgentStreamText,
  isTypableCommandName,
} from "@legion/contracts";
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
  frameMaker,
  type HostMessage,
  keepReplyStop,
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
import { LOOP_SLICE_MS, LoopSlice } from "./loop-slice";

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

/**
 * Turns this Oh My Pi session's own messages into the frames a Dispatch viewer renders
 * (LEGION-232).
 *
 * Two rules shape it. **Nothing leaves the session unwatched:** a frame is published only inside
 * the window a viewer's `watch` or `replay` arms, so a session nobody is looking at puts no
 * conversation on the bus at all. **Nothing is stored anywhere else:** the only history is the
 * bounded ring below, in this process, beside the transcript the session already keeps on disk;
 * the relay and the dashboard hold frames no longer than a viewer's connection. A process that
 * takes up a session whose transcript already holds turns fills the ring from the part of that
 * transcript the session is still in (`restore`), so a session resumed after a restart replays
 * those turns, where it replayed none.
 *
 * The ring holds the message object the host hands over, not a built frame; a message read back
 * from the transcript is a copy (`restore`). A streamed tool call arrives as one `message_update`
 * per delta — tens of thousands for a large write — and building a frame for each would serialise
 * the whole growing argument object every time, which is quadratic in its size and was measured
 * at 1.2 s of main-thread CPU for a 100 KB call in a session nobody was even watching. Frames are
 * built where they are actually needed: at a publish the throttle allows, and at a replay.
 *
 * Oh My Pi hands `message_update` to extensions through its own queue while `message_start`
 * and `message_end` are emitted directly, so a message's last few updates arrive
 * *after* it has already settled. A settled message is therefore final here: once a key holds
 * one, a later streaming record for it is dropped outright — no ring write, no sequence number —
 * so a finished turn can never be left looking like a running one.
 *
 * Every row stands where the conversation order puts it (`ConversationOrder`, by the one rule
 * `conversationPlace`): at its own time or a millisecond after the row before it in the transcript,
 * whichever is later. That place is the row's `at`, the one position its frames carry and history
 * pages are cut by. A host that places its rows itself on its transcript's timeline (Claude Code's
 * transcript follower), by that same rule, hands the publisher that place for a live row
 * (`AgentStreamPosition`) and for a row it reads back (`AgentStreamHistoryRead`'s `positionOf`),
 * and the publisher takes it as given rather than placing the row again.
 *
 * Beside the session's own turns it carries each Envoy card the session displays (an
 * `envoy-message` custom message: the brief a session launcher sends, another agent's
 * message, a Dispatch notification), as a user message saying who sent it and what they wrote, so
 * the live view shows the conversation the terminal shows. A card that delivers a Dispatch message
 * is that message's tagged frame, as Claude Code's and Codex's are: the heading that names who
 * wrote it, then its body, each a part of its own, and its `sender`; the view checks the body part
 * against the stored message and draws it at the card's place.
 * Runtime adapters can also pass an `AgentStreamEvent` with a source label and optional public
 * content. It uses a settled version-1 message with a heading, not a new wire role.
 */

/**
 * A conversation event normalized by its runtime adapter. `id` identifies the source record
 * across reconnects and restarts; `origin` names the source, not the sender of a human turn.
 * The adapter must leave `content` absent for private input. Only plain text and placeholders
 * for non-text parts can go on the wire.
 */
export interface AgentStreamEvent {
  readonly role: "event";
  readonly id: string;
  /** Undefined when the source row has no time: the row then stands a millisecond after the row
   *  before it. The publisher reads any value that is not a finite number as none (`readMessage`),
   *  since the bus is open to any client. */
  readonly timestamp: number | undefined;
  readonly origin: string;
  readonly content?: unknown;
  /** What kind of row the runtime records: a viewer draws a `compaction` as a divider. */
  readonly eventKind?: AgentStreamEventKind;
  /** On a notice about subagents, the ids of the children it is about, as the `subagents` frame
   *  names them, which the adapter reads from the runtime's record, never from the notice's words. */
  readonly subagentIds?: readonly string[];
}

/** A row's place in the conversation, from a host that places its rows itself on its transcript's
 *  timeline: the publisher sends it as the row's `at` and pages by it. */
export interface AgentStreamPosition {
  readonly at: number;
}

export interface PositionedAgentStreamEvent {
  readonly event: AgentStreamEvent;
  readonly position: AgentStreamPosition;
}

export interface AgentStreamPublisherDeps {
  /** A core NATS publish. Never JetStream: see the subject note in `@legion/contracts`. */
  readonly publish: (subject: string, payload: string) => void;
  readonly now: () => number;
  /** The host comes from a journal whose physical order can differ from the order it hands records
   *  over in. Each record takes its place in journal order when its commit (`record`'s `journal`)
   *  says the journal holds it; a record the host hands over before that stands where its commit
   *  would place it now, and no later row stands after it until then. */
  readonly journalOrder?: boolean;
  /** The host streams the card of an Envoy delivery that names a person's Dispatch message as a
   *  `message` frame naming that message, which each replay says (`dispatchCards`). */
  readonly dispatchCards?: true;
  /** The runtime adapter's table of kinds: what each call and result says beyond its name and
   *  text. A publisher with none sends calls as an older publisher does. */
  readonly describeTools?: AgentStreamToolDescriber;
  /** Answers a history request whose cursor the adapter minted (`mintCursor`), such as a page of a
   *  subagent's own rows. Undefined for a body it does not know. */
  readonly answerCursor?: (
    sessionID: string,
    body: string
  ) => Promise<AgentStreamHistoryPage | undefined>;
  /** The base64 bytes of the image the adapter listed as `locator` (`AgentStreamHostImage`), read
   *  again when a viewer asks for a piece of it; undefined once the session's records no longer
   *  hold it. */
  readonly imageData?: (sessionID: string, locator: string) => Promise<string | undefined>;
  /** The notice of how a reply the host settled ended, read from the runtime's own record of the
   *  reply (`failedReplyEvent` for Oh My Pi's), or undefined where the runtime shows none. `record`
   *  keeps it right after the reply. A host that places its rows itself gives none. */
  readonly failedReply?: (message: unknown) => AgentStreamEvent | undefined;
  /** Told of an error the read of the whole transcript threw in a slice that ran after the call
   *  that started it returned (`noteViewer`): the ring stays unarmed, and the next watch reads the
   *  transcript again. */
  readonly failed?: (error: unknown) => void;
}

/** The longest transcript placed in the call that asks for it, so a viewer of a short session is
 *  armed at once; a longer one is placed in slices, since a long session's hundreds of thousands of
 *  entries hold the loop for most of a second. */
const ORDER_UNSLICED_MESSAGES = 1_024;

interface AttachedHistory {
  readonly framesSubject: string;
  readonly sessionID: string;
  readonly readPage: (boundary: HistoryBoundary) => Promise<AgentStreamHistoryPage | undefined>;
  /** The frame a page draws of the result of the call `toolCallId`, read alone (`readPage`'s
   *  read); undefined where the transcript holds none or the read is no longer current. */
  readonly readResult: (toolCallId: string) => Promise<AgentStreamFrame | undefined>;
  readonly hasEarlier: () => boolean;
  readonly secret: Uint8Array;
  unwatchedThrough: number;
  announcedUnwatchedThrough: number | undefined;
}

/** One walk of a transcript's messages in the order the session wrote them, which places each as
 *  `#placeNext` does. */
interface TranscriptWalk {
  readonly order: ConversationOrder;
  /** The place each slot's first record took. */
  readonly walked: Map<string, number>;
  /** A message at or after it, by its host place or else its stamp, is passed over: the live
   *  stream records it. */
  readonly priorTo: number;
  /** The row this publisher's own order began at, where a page starts `order` again: claude-envoy
   *  records live messages before its restore has walked the transcript, and places them against
   *  nothing before them. */
  readonly restartAt: string | undefined;
}

function transcriptWalk(priorTo = Number.POSITIVE_INFINITY, restartAt?: string): TranscriptWalk {
  return { order: new ConversationOrder(), priorTo, restartAt, walked: new Map() };
}

/**
 * The transcript's rows from one walk of an array of messages the source handed, with that walk's
 * state: a page then reads only its own rows, and the rows the array gains are placed once as they
 * come, while the source hands the same array.
 */
interface PageIndex {
  readonly history: AttachedHistory;
  readonly messages: readonly unknown[];
  readonly walk: TranscriptWalk;
  readonly rows: TranscriptRows;
  /** How many of `messages` the walk has read. */
  read: number;
}

type TurnStateOf<Frame> = Frame extends AgentStreamTurnFrame
  ? Omit<Frame, "v" | "kind" | "seq">
  : never;

/** The turn and its stop ability without the frame envelope, keeping both discriminants. */
export type AgentStreamTurnState = TurnStateOf<AgentStreamTurnFrame>;

/** What a `settings` frame says without its envelope: what the session's host reports of its
 *  model and thinking level, or that it cannot report them. */
export type AgentStreamSettingsState =
  | Omit<AgentStreamSettingsReported, "v" | "kind" | "seq">
  | Omit<AgentStreamSettingsUnreported, "v" | "kind" | "seq">;

/** What a `context` frame says without its envelope: the two figures the host's own
 *  `getContextUsage()` answered with, once `setContext`'s rule has let them through, and the
 *  caller's record of when they were read and went out (`AgentStreamContextTiming`), where the
 *  caller gave one. */
export type AgentStreamContextState = Omit<
  Extract<AgentStreamFrame, { kind: "context" }>,
  "v" | "kind" | "seq"
>;

/** The caller's record of one reading: the number of its interval it goes out in, when it goes
 *  out under that number, and when it was read, each as the `context` frame carries it, and as the
 *  `context-cleared` frame carries it for an answer of no window. */
export type AgentStreamContextTiming = Required<
  Pick<AgentStreamContextState, "interval" | "at" | "readAt">
>;

/** What the context slot holds without its envelope: a `context` frame's reading, or the
 *  `context-cleared` frame an answer of no window puts in its place, each with the caller's record
 *  of it where the caller gave one. */
type AgentStreamContextSlot =
  | Omit<Extract<AgentStreamFrame, { kind: "context" }>, "v" | "seq">
  | Omit<Extract<AgentStreamFrame, { kind: "context-cleared" }>, "v" | "seq">;

const encoder = new TextEncoder();

type AgentStreamPlanFrame = Extract<AgentStreamFrame, { kind: "plan" }>;

type AgentStreamSubagentsFrame = Extract<AgentStreamFrame, { kind: "subagents" }>;

/**
 * The subagents whose frame fits `subagents` and `stateFrameBytes`, as `capAgentStreamSubagents`
 * and `agentStreamSubagentToEvict` leave children out, since the bar pins only a child that still
 * runs; and the count of all left out, with `omitted` the adapter's own count, and of those that
 * have no end, with `runningOmitted` the adapter's own. A child the fit drops keeps its state
 * where the adapter holds it, so its call's status stays as it was.
 */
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

/** The plan's first entries whose frame fits `stateFrameBytes`, the rest counted as left out. */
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

/** Whether the events `host` and `other` show the same words and name the same subagents, in the
 *  same order (`readAgentStreamSubagentIds`). */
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
  /** UTF-8 bytes of each prefix, including the commas between commands but not the brackets. */
  readonly prefixBytes: readonly number[];
}

/**
 * Sequence numbers each millisecond of a publisher's clock is worth. A viewer keeps a frame only
 * when its `seq` beats the one it already applied, and a page held open while its session is
 * relaunched (`--resume`) keeps everything the earlier process sent, so a later process must start
 * above any number an earlier one reached: seeding from `now() * SEQ_PER_MS` does that unless the
 * earlier one averaged more than a thousand records a millisecond. `Date.now() * 1000` stays below
 * `Number.MAX_SAFE_INTEGER` until the year 2255.
 */
const SEQ_PER_MS = 1_000;

/** How many results outside the ring the publisher remembers (`#resultsOutsideRing`): the pages a
 *  viewer reads and the rows the ring drops, a few hundred each, rarely pass it within one
 *  conversation. */
const RESULTS_OUTSIDE_RING_MAX = 4_096;

export class AgentStreamPublisher {
  readonly #deps: AgentStreamPublisherDeps;
  /** The frame each ring entry becomes, read with the adapter's table of kinds where it has one. */
  readonly #frameFor: FrameOf;
  /** What answering a history request reads of this publisher (`answerHistoryRequest`). */
  readonly #answerer: HistoryAnswerer;
  /** The key of every cursor the adapter mints, for this process's life: a cursor in a state
   *  frame or a view outlives a history attachment. */
  readonly #adapterSecret = randomBytes(32);
  /** Newest state per message or tool result, in the order each was first seen. */
  readonly #history = new Map<string, RingEntry>();
  #historySource: AttachedHistory | undefined;
  #historyEvicted = false;
  /** The conversation order of every record the ring has kept in this conversation, a restore's
   *  walk of the transcript included. It outlives the ring's eviction, so a message the host
   *  writes late is placed after rows the ring no longer holds. The rows it does not count stand
   *  in the ring alone (`#uncounted`). */
  #order = new ConversationOrder();
  /**
   * The whole transcript a restore of only part of it was handed (`restore`'s `whole`), read when
   * a viewer first arms the ring (`#continueOrdering`); undefined once read, and for a restore
   * that read the whole transcript itself.
   */
  #pendingOrder: (() => Iterable<unknown> | undefined) | undefined;
  /** The read of `#pendingOrder` under way (`#orderWalk`), between the slices it runs in. A
   *  restore, a forget and a reset each drop it with the `#pendingOrder` it reads. */
  #ordering: Generator<undefined, boolean> | undefined;
  /** A viewer asked for the ring while `#pendingOrder` was unread: arm it once the read ends. */
  #armWhenOrdered = false;
  /** The newest `seq` a viewer can have read: every entry the ring held while one watched. Only
   *  entries above it are placed again when the whole transcript is read. */
  #observedThrough = 0;
  /** The transcript's rows a history page reads (`#indexed`), for the attached history. It holds
   *  the source's whole array of messages, so it goes at the first record, arm or page read after
   *  the watch lapses; a session that records nothing and is not watched keeps it until then. */
  #pageIndex: PageIndex | undefined;
  #conversation: AgentStreamConversationFrame | undefined;
  /** Keys the host has settled. A settled message is final but for the words of an event that went
   *  out with none (`bringsWords`); see the class note. */
  readonly #settled = new Set<string>();
  /** When each message held in the ring was last put on the wire, by a live frame (`#show`) or by
   *  a frame `#publishHistory` sends (a replacement, a catch-up, a reannounce): the clock of
   *  `#show`'s snapshot throttle, so a token storm costs one frame per `snapshotIntervalMs` rather
   *  than one per delta, and `backfill` sends again only a held row no frame has carried since it
   *  entered the ring, though a replay may have served it. */
  readonly #publishedAt = new Map<string, number>();
  /** A viewer can retain results from a transcript page, a ring page or a live frame after
   *  `#evict` or `#orderWalk` drops them, so their later redraws must reread the history source.
   *  Keeping the newest `RESULTS_OUTSIDE_RING_MAX` keys bounds that record. */
  readonly #resultsOutsideRing = new Set<string>();
  /** The last sequence number handed out. Seeded from the clock, so it is monotonic across the
   *  session's processes as well as within one: see `SEQ_PER_MS`. `reset` never touches it. */
  #seq: number;
  #cleared: ConversationCleared | undefined;
  #watchedUntil = 0;
  /** The slash commands the session takes from Dispatch, capped and each name once, before the
   *  byte fit; undefined for a session whose host cannot run typed input, which publishes none. */
  #listedCommands: ListedCommands | undefined;
  /** The host-order prefix of `#listedCommands` that fits the replay, as last published. */
  #commands: readonly AgentStreamCommand[] | undefined;
  #commandsSeq = 0;
  /** The list that supplied the last fit, even if its prefix matched the previous list's. */
  #fitListed: ListedCommands | undefined;
  /** The latest turn frame, absent until the owner first reports one. */
  #turn: AgentStreamTurnFrame | undefined;
  /** The turn state as JSON, without the frame envelope and with its keys ordered. */
  #turnJson: string | undefined;
  /** The session's model and thinking level, as last published; undefined until first read. */
  #settings: AgentStreamSettingsState | undefined;
  #settingsSeq = 0;
  /** `#settings` as JSON, which a new state is compared against. */
  #settingsJson: string | undefined;
  /** How much of its context window the session fills, as last kept: the reading `setContext`
   *  last let through, the clearing frame once the host has answered no window, and undefined
   *  until the host first answers either (and again after `reset`). */
  #context: AgentStreamContextSlot | undefined;
  #contextSeq = 0;
  /** The two figures of the reading `#context` holds as JSON, which a new reading is compared
   *  against; undefined while it holds none. The caller's record of the reading is left out, so
   *  the same figures in a later interval are no news. */
  #contextJson: string | undefined;
  /** The session's to-do list and the subagents it started, as last kept (`setPlan`,
   *  `setSubagents`): state a replay carries only to a viewer that names it, and that `publishState`
   *  sends live to every viewer. */
  #plan: AgentStreamPlanFrame | undefined;
  #subagents: AgentStreamSubagentsFrame | undefined;
  /** Each slot as last kept, as JSON without its sequence, which a new state is compared against. */
  #planJson: string | undefined;
  #subagentsJson: string | undefined;
  /** The place the session's newest recorded turn boundary stands at (`turnEnded`). */
  #turnEndedThrough: number | undefined;

  constructor(deps: AgentStreamPublisherDeps) {
    this.#deps = deps;
    this.#seq = Math.trunc(deps.now()) * SEQ_PER_MS;
    this.#frameFor = frameMaker(
      deps.describeTools === undefined
        ? undefined
        : frameDescriber(deps.describeTools, (locator) =>
            imageCursor(this.#adapterSecret, locator, 0)
          )
    );
    this.#answerer = {
      answerCursor: deps.answerCursor,
      history: (sessionID, before) => this.history(sessionID, before),
      imageData: deps.imageData,
      secret: this.#adapterSecret,
      watched: () => this.watched,
    };
  }

  /** A viewer asked for this session: publish for the next `AGENT_STREAM_WATCH_TTL_MS`. A ring a
   *  restore filled from part of the transcript is armed only once the whole of it has been read
   *  and every entry no viewer has read stands where that read places it (`#continueOrdering`), so
   *  no frame, replay or cursor ever carries a place that read would change. A read longer than a
   *  slice ends in later turns of the event loop, and the arm then publishes the state and the
   *  replacement itself; a watch meanwhile joins it. */
  noteViewer(): void {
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

  /**
   * Publishes the active chain and current turn and header state when a viewer arms a publisher
   * nobody was watching. The first arm of a transcript can follow a process that left unwatched
   * turns on disk. Signal that possibility even when this process has recorded nothing, and
   * signal subsequent unwatched writes. An explicit replay covers the queued notice.
   */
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

  /** Attach a session's reader. `hasEarlier` says whether the source may hold turns outside
   *  the ring, such as before a compaction or while the native tail has not been restored.
   *  The predicate is checked on each replay and page without replacing the cursor's signer. */
  attachHistory<M, Body>(
    sessionID: string,
    source: AgentStreamHistorySource<M, Body>,
    hasEarlier: () => boolean = () => false
  ): void {
    this.#seq += 1;
    // This closure keeps the host's metadata and body types paired without making the ring generic.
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

  /** Set the replay's stable identity before restoring turns. A replacement also tells mounted
   *  viewers to request the new replay, even when no new turn will be published. */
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

  /** A same-session branch move or `/clear` discards the old turns and invalidates their cursors,
   *  without losing the viewer or settings, and forgets the old conversation's to-do list and
   *  subagents, which its runtime sends again for the new one where it has any. Attach the new
   *  branch's reader after this. */
  resetConversation(): void {
    this.#forgetConversation();
    this.#historySource = undefined;
    this.#historyEvicted = false;
    this.#conversation = undefined;
    this.#cleared = undefined;
    this.#plan = undefined;
    this.#planJson = undefined;
    this.#subagents = undefined;
    this.#subagentsJson = undefined;
  }

  /**
   * Forget everything but the sequence counter: the session under this publisher has been
   * replaced and will be published under a different id. A viewer opening the new id must not be
   * served the previous conversation.
   * The counter carries on, so a session resumed back into this process still
   * numbers its frames above what a page held open on it already applied.
   */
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

  /** Replace the conversation without changing its subject, watch, header, or current turn. */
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
    this.#resultsOutsideRing.clear();
    this.#order.reset();
    this.#pendingOrder = undefined;
    this.#ordering = undefined;
    this.#pageIndex = undefined;
  }

  /** Announce the bounded replacement again, for a viewer that might not have seen it change. */
  publishReplacement(subject: string): void {
    if (this.#cleared !== undefined) this.#publishHistory(subject, 0);
  }

  /**
   * Fill in older events from an external journal scan without displacing held live rows. A row of
   * the scan the ring already holds goes out again, under a new `seq`, when no frame has put it on
   * the wire since it entered the ring (`#publishedAt`): a restore of the transcript that ran
   * first keeps such a row for replays alone (`restoreHistory`), and the scan is how a viewer
   * already watching sees it. What goes out is the ring's own entry, which may be the host's copy
   * of the row rather than the scan's event, and which a replay serves already. Where the ring's
   * entry is an event that went out without words and the scan's brings some (`bringsWords`), the
   * scan's event takes its place.
   */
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
    for (const frame of this.#replay("", this.#attachedHistory(subject), []).frames) {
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

  /** Keeps the latest turn state for replay and sends a change at once while watched. Its idle
   *  edge ends no turn: a host can report idle where only its link to the runtime dropped while a
   *  call still runs, so only a boundary the adapter reads from its runtime ends one (`turnEnded`). */
  setTurn(subject: string, state: AgentStreamTurnState): void {
    // A caller can report the same state with its properties in a different order.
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

  /**
   * The session's slash commands: kept for every replay, whose last frame they are, and published
   * at once when they differ from the list last kept while a viewer is attached. Each name is
   * capped and kept once, a name a person could not type dropped (`isTypableCommandName`). The
   * list keeps the host-order prefix that fits the space the conversation clear, turn, settings
   * and context frames leave in the replay (`#fitCommands`). The caps count characters, and a
   * character JSON escapes (`\u0001`) costs six bytes.
   */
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

  /**
   * The session's model and thinking level: kept for every replay, before context and commands,
   * and published at once when they differ from what was last kept while a viewer is attached.
   * The replay keeps this frame whole, so a change here can change the command prefix that fits.
   */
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

  /**
   * How much of its context window the session fills now, as the host's own `getContextUsage()`
   * answered: kept for every replay, whose frame between the settings and the commands it is, and
   * published at once when it differs from what was last kept while a viewer is attached.
   * `timing`, where the caller gives it, is the caller's record of the reading, and the frame
   * carries it as given: the number of the caller's interval the reading goes out in, when it goes
   * out, and when it was read. The publisher numbers no interval itself. A reading or a clear that
   * is no news sends nothing and keeps the record it went out with, and a frame the caller gave no
   * record for carries none.
   *
   * A reading is kept and published only when the host answers a window above zero and a usable
   * figure: either a `percent` the host computed or tokens of its own. An answer of no usage, or
   * of a window of zero or below, clears instead: the publisher sends `context-cleared` and keeps
   * it in every replay in the reading's place, so a viewer takes its ring away. It does so even
   * before any reading: a page held open while the session is relaunched with `--resume` holds
   * the earlier process's reading, and only a clearing frame with a newer `seq` takes that ring
   * away. The `{tokens: 0, contextWindow, percent: null}` answer reports a window and no figure,
   * so it leaves the slot as it is, neither replacing nor clearing it.
   *
   * In Oh My Pi 18.18.6-sami.20261221-233719 (`.omp-pin`), `ExtensionRunner` returns undefined
   * before it binds the host's context actions. After binding, `SessionStats.getContextUsage`
   * returns a window of zero when the model has no usable window or there is no model.
   * The `percent: null` guard stays for an older pinned build,
   * 18.16.0-sami.20261105-032528, whose status line's startup wiring answered that shape: sent,
   * it would draw a ring at nought per cent over a conversation well underway.
   */
  setContext(
    subject: string,
    usage: ContextUsage | undefined,
    timing?: AgentStreamContextTiming
  ): void {
    if (usage === undefined || !(usage.contextWindow > 0)) {
      if (this.#context?.kind === "context-cleared") return;
      this.#context = { kind: "context-cleared", ...timing };
      // Forgotten, so a reading equal to the one before the clear is news again.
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

  /**
   * The session's to-do list, whole, as its runtime last wrote it, with the call that wrote it
   * where a call did: kept for each replay that names `plan`, and published at once when it
   * differs from what was last kept while a viewer is attached. A list past one state frame's
   * bound keeps its first entries and counts the rest as left out.
   */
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

  /**
   * The subagents the session started, newest last, each as its runtime's lifecycle records last
   * told: kept for each replay that names `subagents`, and published at once when the list
   * differs from what was last kept while a viewer is attached. `omitted` counts the children
   * the adapter itself left out, and `runningOmitted` those of them with no end. A list past the
   * cap or one state frame's bound leaves out an ended child before a running one
   * (`fitSubagents`), and the frame counts every child left out, and those with no end.
   */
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

  /** Keeps the host-order prefix of the listed commands whose frame fits the replay's byte budget
   *  after the conversation clear, turn, settings, context, plan and subagents frames, and
   *  publishes it when it differs from the list last kept. */
  #fitCommands(subject: string): void {
    const listed = this.#listedCommands;
    if (listed === undefined) return;
    // Measured as `replay` pays for it: the whole tail frames before commands and the comma after
    // each, then this frame under the highest sequence number it can carry, then each command and
    // the comma before it. A replay that names no state frame has room to spare.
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
    // Start at the last fit for this list. A small change in room usually leaves its length alone.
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

  /** The frame the context slot rides in: the reading it keeps, or the clearing frame in its
   *  place. */
  #contextFrame(context: AgentStreamContextSlot): AgentStreamFrame {
    return { ...context, seq: this.#contextSeq, v: AGENT_STREAM_PROTOCOL };
  }

  /**
   * Records one of the session's messages and, while a viewer is attached, publishes it.
   * `streaming` is false for a settled message (`message_end`, and every user, tool-result or card
   * message) and true for an assistant message still being produced. `dispatchMessageId` is the
   * Dispatch message a user message delivered, which the caller alone can know.
   * A `journal` record says the journal holds the message, which under `journalOrder` places it; a
   * position is the row's `at` where the host placed the row itself. A queued `update` cannot open
   * a slot after a conversation replacement. `written` is false for a report the host never writes,
   * which the conversation order then does not count.
   * Returns whether there is a new snapshot to publish.
   */
  record(
    subject: string,
    raw: unknown,
    streaming: boolean,
    dispatchMessageId?: string,
    source?: "journal" | "update" | AgentStreamPosition,
    written = true
  ): boolean {
    if (this.#pageIndex !== undefined && !this.watched) this.#pageIndex = undefined;
    const kept = this.#record(subject, raw, streaming, dispatchMessageId, source, written);
    const ending = streaming ? undefined : this.#deps.failedReply?.(raw);
    if (ending !== undefined) {
      // The notice has no host place of its own: it stands where the order puts it, after the reply.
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

  /**
   * The runtime's later record of the event `id` it gave changes what the event shows or which
   * subagents it names: `event` is what it shows now, absent where the runtime now shows no row for
   * it, such as an attempt a later retry superseded. A changed event goes out again under its id
   * and place, under a new `seq`. One the runtime no longer shows leaves the ring, and since no
   * frame removes a single row the conversation is replaced as a branch move replaces it
   * (`#withdraw`). Nothing happens while the ring holds no such event.
   */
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

  /**
   * Takes row `key` out of the conversation: a new conversation-cleared fence, every row the ring
   * keeps again above it, since a viewer keeps no frame of a cleared conversation that is not
   * numbered above its fence, and the to-do list and the subagents above it too. A viewer gets the
   * replacement as a branch move sends it (`publishReplacement`), then a replay-needed notice, on
   * which it reads a replay, the cursor to the pages before included, as a move's new conversation
   * makes it read one.
   */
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

  /** The place (`at`) the ring holds row `key` (`agentStreamKey`) at, by which a host that places
   *  no rows itself names a turn boundary (`turnEnded`); undefined while the ring holds no such
   *  row. */
  placeOf(key: string): number | undefined {
    return this.#history.get(key)?.at;
  }

  /** The newest place the ring holds, by which a host whose own turn end comes as a live event
   *  rather than a record names that boundary (`turnEnded`); undefined while the ring is empty. */
  newestPlace(): number | undefined {
    let newest: number | undefined;
    for (const { at } of this.#history.values()) newest = Math.max(newest ?? at, at);
    return newest;
  }

  /** Correct the place of a row its host placed itself, without changing its payload or streaming
   *  state. Rows placed after it stand after its new place. */
  reposition(subject: string, key: string, position: AgentStreamPosition): void {
    const previous = this.#history.get(key);
    if (previous === undefined || previous.at === position.at) return;
    if (this.#kindOf(previous.written, previous.committed) === "counted") {
      this.#order.count({ at: position.at, key });
    }
    this.#showAgain(subject, previous, position.at);
  }

  /** Shows the result of the call `toolCallId` again, under a new `seq`, its frame built again
   *  from the adapter's table: the runtime's record of the work the call started has changed
   *  what the result says, such as a job the call put in the background having ended. A result
   *  the ring no longer holds is read alone from the history source and goes out as a page draws
   *  it, since a viewer can hold it from a page. */
  redrawResult(subject: string, toolCallId: string): void {
    const key = `t:${toolCallId}`;
    const previous = this.#history.get(key);
    if (previous !== undefined) {
      this.#showAgain(subject, previous);
      return;
    }
    const history = this.#attachedHistory(subject);
    if (history === undefined || !this.#resultsOutsideRing.has(key)) return;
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
          this.#history.has(key)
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
      // A read that fails leaves the copy a page drew, as a read of a page that fails does.
      () => undefined
    );
  }

  /** Shows the assistant message that holds the call `toolCallId` again, under a new `seq`, its
   *  frame built again from the adapter's table: the runtime's record of the call has changed
   *  what the call says, such as its start or its end, after the message settled. Nothing happens
   *  while the ring holds no such message. */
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

  /**
   * The owner's records ended a turn: each call whose message stands at or before place `through`
   * in the conversation order (a frame's `at`) had its turn end, so one with no result goes out
   * `incomplete` where the adapter gave it no end of its own, in every frame built from now on.
   * The newest boundary holds through a clear, a replacement and a restore, which change the rows
   * the ring holds but not which of the session's turns ended; an older one changes nothing. Each
   * ring message the new boundary reaches that holds a call with no result goes out again, under a
   * new `seq`.
   */
  turnEnded(subject: string, through: number): void {
    const before = this.#turnEndedThrough;
    if (before !== undefined && through <= before) return;
    this.#turnEndedThrough = through;
    for (const previous of [...this.#history.values()]) {
      if (
        previous.message.role !== "assistant" ||
        previous.at > through ||
        (before !== undefined && previous.at <= before) ||
        toolCallIds(previous.message.host.content).every((id) => this.#history.has(`t:${id}`))
      ) {
        continue;
      }
      this.#showAgain(subject, previous);
    }
  }

  /** What settles a call in a frame the ring's rows make: a result the ring holds answers it. */
  #ringSettling(): CallSettling {
    return { answered: (id) => this.#history.has(`t:${id}`), through: this.#turnEndedThrough };
  }

  /** Shows `previous` again, at `at`, under a new `seq`, its frame built again: a viewer keeps a
   *  frame only when its `seq` beats the one it already applied. */
  #showAgain(subject: string, previous: RingEntry, at = previous.at): void {
    const entry = { ...previous, at, seq: ++this.#seq };
    this.#history.set(entry.key, entry);
    this.#show(subject, entry);
  }

  /**
   * Takes `superseded` out of the ring and names it on `key`'s frames (`supersedes`): a copy a
   * restore drew under a transcript key before the session knew the message `key` holds was the
   * same one. A viewer removes the copy in the update that applies `key`'s frame, and no replay
   * holds it again. Nothing changes unless the ring holds both.
   */
  supersede(subject: string, key: string, superseded: string): void {
    const previous = this.#history.get(key);
    if (previous === undefined || key === superseded || !this.#history.has(superseded)) return;
    this.#forget(superseded);
    const entry: RingEntry = {
      ...previous,
      seq: ++this.#seq,
      supersedes: [...(previous.supersedes ?? []), superseded.slice(2)],
    };
    this.#history.set(key, entry);
    this.#show(subject, entry);
  }

  /** Takes `key`'s entry out of the ring and out of the records kept beside it. */
  #forget(key: string): void {
    // A row the page index read while the ring held it took the ring's place, which the ring may
    // have moved since: the index keeps the place the ring last gave it.
    const held = this.#history.get(key);
    if (held !== undefined) this.#pageIndex?.rows.move(key, held.at);
    this.#history.delete(key);
    this.#settled.delete(key);
    this.#publishedAt.delete(key);
  }

  /** Publishes `entry`'s frame while a viewer watches, else marks `subject`'s replay stale through
   *  it, so a page that kept its frames through a lapsed watch learns of the change. A `snapshot`
   *  of a message still streaming goes out at most once each `snapshotIntervalMs`, so a token storm
   *  costs one frame per interval rather than one per delta. */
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
    const frame = this.#frameFor(
      entry,
      this.#cleared,
      undefined,
      this.#attachedHistory(subject) !== undefined,
      this.#ringSettling()
    );
    if (frame === undefined) return;
    // Keep the throttle's clock above separate from the stamp on the finished wire frame.
    this.#deps.publish(
      subject,
      JSON.stringify(Object.assign(frame, { publishedAt: this.#deps.now() }))
    );
  }

  /**
   * Fills the ring with turns this process did not run: the messages the caller reads back from
   * the session's transcript when the process takes the session up (a pod's restart and `omp
   * --continue`, a `--resume`, a `/resume`), oldest first, each as the host handed it to
   * `message_end` when it ran. The caller decides which part of the transcript that is; only what
   * it passes is read. Each is kept as `record` keeps a settled message, into the ring's own
   * bounds, so a replay after a restart holds those turns as the process that ran them recorded
   * them. A message whose slot the ring already holds stands: a restore after a turn of this
   * process adds the turns before it and replaces none of them.
   *
   * Which messages survive is decided as the ring itself decides it: by position and identity
   * when a transcript reader is attached, by insertion order otherwise. The ring's existing
   * copies take priority over copies from the transcript. Choosing them reads only the
   * slot each message takes: no body, except the text of a card that names no id of its own,
   * which is what its slot is (`keyFor`). Each message the bound kept is then copied (`detached`),
   * as the host copies a message for `message_end`: the host rewrites its own object in place (a
   * prune blanks a tool result's content), and the ring keeps what the message said when the
   * session was taken up, as it keeps what a live message said at its end. So the fill reads the
   * body of each message its bound kept, and of the others only the text of a card that names no
   * id. Nothing is published, since a viewer reads these from its replay. `dispatchMessageIdOf`
   * names the Dispatch message a user message delivered, which only the caller can know
   * (`record`'s `dispatchMessageId`).
   *
   * Each message takes the place the conversation order gives it over the messages passed, read in
   * the order the session wrote them, a message the ring holds counted at the ring's place
   * (`ConversationOrder`), and the live order goes on from the newest row they hold. Where the
   * messages passed are only the end of the transcript, as Oh My Pi's live context after a
   * compaction is, a message written after the cut can sort before rows behind it, so those
   * places are not yet final. `whole` then reads the transcript from its first message, as a page
   * does, taking of each message only what its place takes: when the first viewer arms the ring
   * (`noteViewer`), or at once if one already watches, and never at a restore no viewer watches,
   * such as a session's start. That read places every message no viewer has read where a page
   * places it, in slices of the event loop, and a watching viewer is shown nothing until it ends
   * (`#continueOrdering`).
   *
   * Returns true only where this call armed the ring and published the state and the replacement
   * itself (`#ordered`): for a viewer whose watch it kept waiting, or whose watch ended while it
   * read the whole transcript. Its caller publishes a replacement only where it returns false.
   */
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
    // A read under way placed what it passed against the ring this restore replaced.
    this.#ordering = undefined;
    // A viewer that watches, or one that asked while the read of a whole transcript an earlier
    // restore left was under way, is shown none of these places before they are ordered.
    if (!this.watched && !this.#armWhenOrdered) return false;
    if (this.#pendingOrder === undefined) {
      if (!this.watched) return this.#ordered(true, true);
      this.#observedThrough = this.#seq;
      return false;
    }
    this.#armWhenOrdered = true;
    return this.#continueOrdering(true);
  }

  /** Restore an indexed native tail without reading message bodies outside the retained slots. */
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

  /**
   * Runs the read of the whole transcript a partial restore left (`#orderWalk` over
   * `#pendingOrder`) for one slice of the event loop, until `LOOP_SLICE_MS` has passed after a
   * message; the read of a transcript no longer than `ORDER_UNSLICED_MESSAGES` is one slice. A
   * read that ends in the slice changes the ring as one call would, a viewer that watches seeing
   * each move. One that does not leaves the ring unarmed and goes on in a later turn of the loop,
   * so a Stop or a Send waits for no more than a slice of it and nothing goes out until it ends; a
   * record made meanwhile is kept, and placed when the read ends, as one made before it is. A read
   * that a forget, a reset or another restore replaced is left as it stands, and one that throws
   * is ended before its error goes on. `announce` is false only in the watch that starts the read,
   * which publishes the state and the replacement itself once the read ends in its slice. Returns
   * whether the read ended in this slice and armed and announced the ring (`#ordered`).
   */
  #continueOrdering(announce: boolean): boolean {
    const pending = this.#pendingOrder;
    if (pending === undefined) return false;
    this.#ordering ??= this.#orderWalk(pending);
    const walk = this.#ordering;
    const until = performance.now() + LOOP_SLICE_MS;
    try {
      for (;;) {
        const step = walk.next();
        if (step.done === true) return this.#ordered(step.value, announce);
        if (performance.now() >= until) break;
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

  /** The read of the whole transcript ended: `ready` once it placed every entry, else it could
   *  not read the transcript and the ring stays unarmed until a later watch reads it again. A ring
   *  a viewer still watches, as after a restore whose read ended in its first slice, keeps that
   *  watch as it stands. Else the viewer that asked for it arms the ring now, and where `announce`
   *  says the call that asked has returned, the arm publishes the state and the replacement.
   *  Returns whether it armed the ring and published them. */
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

  /**
   * Reads the whole transcript `pending` gives (a partial restore's `#pendingOrder`) in the order
   * the session wrote it, from no row counted, as a page reads it, and gives each entry no viewer
   * has read (`#observedThrough`) the place that walk gives it. An entry a viewer has read stands
   * where it is, but a draft moves past a row the walk places at or before it, as live moves it;
   * the move goes out under a new `seq`, since the viewer holds the draft's frame. An entry the
   * transcript does not hold (a message the host has not written yet, a report it never writes) is
   * placed after the walk, as live would place it now, and the walk's order is the conversation's
   * order from then on.
   * The ring stays the newest end of the conversation: an entry the transcript holds that sorts no
   * higher than a message only a page holds leaves the ring, as an eviction drops one, since the
   * replay's cursor would stand at it and no page would reach that message. It yields before each
   * message it reads of a transcript longer than `ORDER_UNSLICED_MESSAGES` (`#continueOrdering`
   * runs it in slices), and changes the ring only once it has read the last. Returns false, and
   * changes nothing, while the transcript cannot be read.
   */
  *#orderWalk(pending: () => Iterable<unknown> | undefined): Generator<undefined, boolean> {
    const history = this.#attachedHistory();
    const messages = pending();
    if (history === undefined || messages === undefined) return false;
    const sliced = !Array.isArray(messages) || messages.length > ORDER_UNSLICED_MESSAGES;
    const order = new ConversationOrder();
    // The walk's own drafts and reports, at the places it gives them: the ring's places for the
    // entries the walk has not reached yet are the ones it replaces.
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

  /** The draft at its new place `at`, kept under a new `seq`, since a viewer holds the draft's
   *  frame, and returned for publication. */
  #moveDraft(draft: RingEntry, at: number): RingEntry {
    const moved = { ...draft, at, seq: ++this.#seq };
    this.#history.set(draft.key, moved);
    return moved;
  }

  /** The messages of a transcript the stream carries, in the order the session wrote them, each
   *  at the place `walk` gives it (`#placeNext`). */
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

  /**
   * Places `raw`, the next message of `walk`'s transcript, at the place `walk.order` gives it
   * (`ConversationOrder`), or at the place its host gave it (`positionOf`), which is counted there
   * as the ring's place is and never placed again. A message the ring holds stands at the ring's
   * place and is counted there, since the ring's copy wins, and a message the transcript holds
   * twice keeps the place its first record took, as the ring keeps a slot's. Undefined for a
   * message the stream does not carry, and for one `walk` passes over (`priorTo`).
   */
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
    return { at, key, raw };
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
          this.#keepHeardStop(raw, previous);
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

  /**
   * Fixes how the reply `raw`, the message the journal holds, ended at what the ring's copy of the
   * same reply says, where the ring holds one from the reply's `message_end` (`keepReplyStop`):
   * that copy holds the reply as the release appended it, as a reload reads it. A walk of the
   * journal calls it before it reads the reply.
   */
  keepHeardStop(raw: unknown): void {
    if (typeof raw !== "object" || raw === null || (raw as HostMessage).role !== "assistant")
      return;
    const slot = readSlot(raw, undefined);
    const previous = slot === null ? undefined : this.#history.get(slot.key);
    if (previous !== undefined) this.#keepHeardStop(raw, previous);
  }

  #keepHeardStop(raw: unknown, previous: RingEntry): void {
    const heard = previous.message;
    if (typeof raw !== "object" || raw === null || previous.streaming) return;
    if (heard.role === "assistant" && heard.host !== raw) keepReplyStop(raw, heard.host);
  }

  /** What a row is to the conversation order: a report when the host never writes it, else
   *  counted, under `journalOrder` only once the journal holds it and a draft till then. */
  #kindOf(written: boolean, committed: boolean): ConversationRow {
    if (!written) return "report";
    return committed || this.#deps.journalOrder !== true ? "counted" : "draft";
  }

  /** The ring's rows the order does not count (`#kindOf`), each where it stands now. */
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

  /**
   * The slot of `raw`, a row of `kind` the order places now (`readSlot`). A row with no time of
   * its own is read at the place it takes, which its slot names. A counted row takes the place
   * every read of the transcript reads it at. A draft or a report, which no read of the transcript
   * holds, is the one of its kind placed last again where its slot read at that row's place names
   * that row; else it takes the place a new one would.
   */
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

  /** Keeps a message within the ring's bound. Returns its entry if it needs publication, and each
   *  draft its place moved up (`ConversationOrder`'s `take`), which needs publication too.
   *  `restoredAt` is the place a read of the transcript gave the message. */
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
    // The host's updates outlive its own `message_end`. Runtime events are immutable, but for the
    // words a copy that went out without any lacked.
    if (
      this.#settled.has(key) &&
      (stillStreaming || (message.role === "event" && !bringsWords(previous, message)))
    ) {
      return { moved: [] };
    }
    if (source === "update" && this.#cleared !== undefined && previous === undefined) {
      return { moved: [] };
    }
    // A notification's draft can precede its journal write. Once committed, the row keeps its id,
    // and ordinary later snapshots keep its place.
    const firstCommit = committed && previous?.committed !== true;
    if (
      previous?.committed &&
      !previous.streaming &&
      (dispatchMessageId === undefined || dispatchMessageId === previous.dispatchMessageId)
    ) {
      return { moved: [] };
    }
    // A row a read of the transcript or its host placed comes as a copy already.
    const unplaced = given === undefined;
    let kept = message;
    if (firstCommit && previous !== undefined && !previous.streaming) {
      this.#keepHeardStop(raw, previous);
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
      // Under `journalOrder` a commit places the record in journal order, the order every read of
      // the journal walks.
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
      // A commit that leaves a settled row where it stood has nothing new to publish.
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
      message: kept,
      seq: this.#seq,
      streaming: stillStreaming,
      written,
      ...(previous?.supersedes !== undefined && { supersedes: previous.supersedes }),
    };
    this.#history.set(key, entry);
    if (!stillStreaming) this.#settled.add(key);
    this.#evict();
    return { entry, moved };
  }

  /** Drop the oldest slot, by insertion order on a stream without a history source. */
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

  /**
   * What this session can still replay, oldest first, inside the byte budget.
   *
   * Answered only while a viewer has already armed the session. The ring itself fills whether
   * or not anyone is watching — it never leaves this process, and it is what lets the first
   * viewer to open a session see the turn it is already in — but handing it out is publishing,
   * so it obeys the same rule as a frame: a session nobody has opened answers nothing. The
   * relay arms the session before it asks (`Watch` then `Replay` on one connection, in that
   * order), so a genuine viewer is refused only while the first watch's read of the whole
   * transcript runs, and is told to replay once it ends (`replay-needed`).
   *
   * The budget is UTF-8 bytes, which is what NATS measures. Counting UTF-16 code units would let
   * a history of box-drawing tool output or CJK text build a reply three times its measured size,
   * over the server's 1 MiB `max_payload`, and the publish would throw. It bounds what `frames`
   * serialises to: every frame, the commas between them and the array's brackets.
   *
   * `stateFrames` names the state frames the viewer reads (`AgentStreamControlMessage.frames`):
   * the replay carries the `plan` and `subagents` frames only when they are named, since a viewer
   * older than them counts a frame it does not know in a replay as an unreadable record.
   */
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
    stateFrames: readonly AgentStreamStateFrameName[]
  ): AgentStreamReplay {
    // Select a contiguous suffix of history order so every omitted row remains pageable. Without a
    // history source, the ring's own record order breaks an equal place.
    const ordered = [...this.#history.values()].sort(
      history === undefined ? (left, right) => left.at - right.at : compareHistory
    );
    // The conversation clear rides first. The turn, settings, context slot (a reading or the
    // clearing frame), the state frames the viewer names and commands ride last, in that order.
    // All are paid for first, so a full history never crowds them out. `#fitCommands` keeps them
    // inside the budget.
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
      const frame = this.#frameFor(
        entry,
        this.#cleared,
        replayFrameBytes,
        history !== undefined,
        settling
      );
      if (frame === undefined) continue;
      const cost = jsonBytes(frame) + (frames.length > 0 || tail.length > 0 ? 1 : 0);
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

  /** A cursor for a page the adapter answers itself (`AgentStreamPublisherDeps.answerCursor`), or
   *  undefined when the body would pass the contract's cursor bound. */
  mintCursor(body: string): string | undefined {
    return adapterCursor(this.#adapterSecret, body);
  }

  /**
   * A page of rows an adapter read from a record of its own, such as a subagent's session file
   * (`buildAdapterPage`). `earlier(start)` gives the cursor of the page before. `ended` says the
   * record's owner has ended: each of its calls with no result among `messages` then goes out
   * `incomplete` where the adapter gave it no end of its own.
   * `start` is the index of the oldest of `messages` the page holds a frame of.
   */
  adapterPage(
    sessionID: string,
    messages: readonly unknown[],
    earlier: (start: number) => string | undefined,
    ended: boolean
  ): { readonly page: AgentStreamHistoryPage; readonly start: number } {
    return buildAdapterPage(this.#frameFor, sessionID, messages, earlier, ended);
  }

  /** The answer to a history request (`answerHistoryRequest`). */
  answerHistory(
    sessionID: string,
    before: string
  ): Promise<AgentStreamHistoryPage | AgentStreamImagePiece | undefined> {
    return answerHistoryRequest(this.#answerer, sessionID, before);
  }

  /** Read older turns for an attached viewer. A probe checks support without reading the source. */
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
    return buildHistoryPage(history.sessionID, history.secret, selection, (entry) =>
      Promise.resolve(this.#frameFor(entry, this.#cleared, undefined, true, this.#ringSettling()))
    );
  }

  /**
   * The page index for `messages` (`PageIndex`), walked to the end of the array: the kept one, with
   * the rows the array gained since, while the source hands the same array, else a new walk. The
   * walk lets the event loop run between its slices, as the first watch's does, and goes on to the
   * end of its own array though a later page started another. Undefined once the history it was
   * read for is no longer the attached one or no viewer watches.
   */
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
      if (entry !== undefined) index.rows.add(entry.key, entry.at, position);
      index.read = position + 1;
      if (!slice.spent) continue;
      await slice.next();
      if (this.#attachedHistory() !== history || !this.watched) return undefined;
    }
    return index;
  }

  /** The page of `boundary` from the ring and the transcript, the ring's copy of a row winning. A
   *  row of the transcript is drawn from the record its array holds now. */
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
    // A result outside the ring answers a call too.
    const settling: CallSettling = {
      answered: (id) => this.#history.has(`t:${id}`) || index.rows.row(`t:${id}`) !== undefined,
      through: this.#turnEndedThrough,
    };
    return transcript.withMessageBodies((materialize) =>
      buildHistoryPage(history.sessionID, history.secret, selection, (entry) => {
        if (!("position" in entry)) {
          return Promise.resolve(this.#frameFor(entry, this.#cleared, undefined, true, settling));
        }
        const raw = messages[entry.position];
        if (raw === undefined) return Promise.resolve(undefined);
        this.#noteOutsideRing(entry.key);
        return this.#transcriptFrame(history, transcript, materialize, raw, entry, settling);
      })
    );
  }

  /** Only a result can be redrawn (`redrawResult`). One served or dropped again is the newest a
   *  viewer can hold, so it moves to the end, where `rememberBounded` alone would keep its first
   *  place. */
  #noteOutsideRing(key: string): void {
    if (!key.startsWith("t:")) return;
    this.#resultsOutsideRing.delete(key);
    rememberBounded(this.#resultsOutsideRing, key, RESULTS_OUTSIDE_RING_MAX);
  }

  /** The frame a page draws of the transcript's row `entry`, from its record `raw`, its body read
   *  by `materialize`. */
  async #transcriptFrame<M, Body>(
    history: AttachedHistory,
    transcript: AgentStreamHistoryRead<M, Body>,
    materialize: (message: M) => Promise<Body>,
    raw: M,
    entry: TranscriptRow,
    settling: CallSettling
  ): Promise<AgentStreamFrame | undefined> {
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
      undefined,
      true,
      settling
    );
  }

  /** The frame a page draws of the result of the call `toolCallId`, read from the transcript alone:
   *  the page index's row of that result, its body read alone. Undefined where the ring holds the
   *  result or the transcript holds none. */
  async #transcriptResult<M, Body>(
    history: AttachedHistory,
    transcript: AgentStreamHistoryRead<M, Body>,
    toolCallId: string
  ): Promise<AgentStreamFrame | undefined> {
    const key = `t:${toolCallId}`;
    if (this.#history.has(key)) return undefined;
    const messages = transcript.messages;
    const index = await this.#indexed(history, messages, transcript.positionOf);
    const row = index?.rows.row(key);
    const raw = row === undefined ? undefined : messages[row.position];
    if (row === undefined || raw === undefined) return undefined;
    return transcript.withMessageBodies((materialize) =>
      this.#transcriptFrame(history, transcript, materialize, raw, row, this.#ringSettling())
    );
  }
}
