import { createHash, randomBytes } from "node:crypto";
import {
  AGENT_STREAM_EVENT_ID_PREFIX,
  AGENT_STREAM_HISTORY_PROBE,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_SOURCE_HEADING_SUFFIX,
  AGENT_STREAM_TRANSCRIPT_SEQ,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  AGENT_STREAM_WATCH_TTL_MS,
  type AgentStreamCommand,
  type AgentStreamConversationFrame,
  type AgentStreamDeliveredMessage,
  type AgentStreamEventKind,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamPart,
  type AgentStreamReplay,
  type AgentStreamReplayNeededFrame,
  type AgentStreamSettings,
  type AgentStreamSettingsReported,
  type AgentStreamSettingsUnreported,
  type AgentStreamToolResult,
  type AgentStreamTurnFrame,
  agentStreamFramesSubject,
  agentStreamPiCardId,
  blockPlaceholder,
  capAgentStreamText,
  formatAgentStreamDeliveredMessage,
  formatAgentStreamPiCardText,
  isTypableCommandName,
  readAgentStreamEventKind,
} from "@legion/contracts";
import { actorName } from "@legion/contracts/actor-label";
import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamImage,
  type AgentStreamImagePiece,
  type AgentStreamPlan,
  type AgentStreamStateFrameName,
  type AgentStreamSubagent,
  capAgentStreamList,
  readAgentStreamToolCallView,
  readAgentStreamToolKind,
  readAgentStreamToolResultView,
  readAgentStreamToolStatus,
} from "@legion/contracts/agent-stream-tools";
import { readInboundCard } from "@legion/envoy-client/inbound-card";
import type { ContextUsage } from "@legion/pi-shared/pi-types";
import {
  type AgentStreamHistoryRead,
  type AgentStreamHistorySource,
  adapterCursor,
  buildHistoryPage,
  ConversationOrder,
  type ConversationRow,
  compareHistory,
  fitHistoryFrame,
  type HistoryBoundary,
  historyCursor,
  historyTie,
  imageCursor,
  JSON_ARRAY_BYTES,
  jsonBytes,
  MAX_HISTORY_FRAME_BYTES,
  type OrderedHistoryEntry,
  placedLast,
  readAdapterCursor,
  readHistoryCursor,
  readImageCursor,
  selectHistoryPage,
  selectRestoreTail,
  type TranscriptEntry,
  type UncountedRows,
} from "./agent-stream-history";
import { fitSubagents } from "./agent-work";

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

/**
 * A message and its content parts as an Oh My Pi `message_*` handler receives them. Every field
 * a frame reads is `unknown`: the host's own types are not importable here, and a build that
 * renames one must be caught by the checks below rather than by a cast that assumes it.
 */
interface HostMessage {
  readonly role?: unknown;
  readonly content?: unknown;
  readonly timestamp?: unknown;
  readonly toolCallId?: unknown;
  readonly toolName?: unknown;
  readonly isError?: unknown;
  readonly model?: unknown;
  readonly provider?: unknown;
  readonly tag?: unknown;
  /** Stable message identity supplied by a host whose live and persisted timestamps can differ. */
  readonly streamId?: unknown;
  readonly customType?: unknown;
  readonly display?: unknown;
  readonly details?: unknown;
  readonly id?: unknown;
  readonly origin?: unknown;
  /** On a runtime adapter's user message, the Dispatch message an Envoy card delivered, whole
   *  (`AgentStreamDeliveredMessage`): its frame is that message's (`AgentStreamMessage.sender`),
   *  and its content is not read. */
  readonly delivered?: unknown;
  /** On a runtime event, its kind as the adapter read it from the runtime's record
   *  (`AgentStreamMessage.eventKind`). */
  readonly eventKind?: unknown;
}

interface HostPart {
  readonly type?: unknown;
  readonly text?: unknown;
  readonly thinking?: unknown;
  readonly id?: unknown;
  readonly name?: unknown;
  readonly arguments?: unknown;
}

/**
 * One message, with the identity and role a frame needs, once the host's shape checks out. `host`
 * is the object `record` was handed for a live message, kept rather than its content: reading
 * `content` is what costs, and a streaming message's is replaced by the host on every delta, so
 * the reference is always the latest without this copying one. For a message read back from the
 * transcript it is `restore`'s copy (`detached`), which on purpose does not follow the host's
 * object: the host rewrites that object in place, and a prune would reach the ring through it.
 */
interface ReadableMessage {
  readonly role: string;
  readonly timestamp: number;
  readonly toolCallId: string | undefined;
  readonly toolName: string | undefined;
  readonly isError: boolean;
  /** `provider/model` combined (e.g. `anthropic/claude-opus-5`), when the host message named
   *  both as strings; undefined for a user message, a tool result, and an assistant message
   *  whose host object names neither (an adapter with no access to its own model identity). */
  readonly model: string | undefined;
  /** The tag the host kept on a typed input's user message (its Dispatch message id). */
  readonly tag: string | undefined;
  /** The Dispatch message a runtime adapter's user message delivered (`HostMessage.delivered`). */
  readonly delivered: AgentStreamDeliveredMessage | undefined;
  readonly host: HostMessage;
}

/** One message or tool result the session may still replay. `at` is its place in the conversation
 *  (`ConversationOrder`), on the wire and in history pages. */
interface RingEntry extends OrderedHistoryEntry {
  readonly committed: boolean;
  readonly seq: number;
  /** False once the host has settled this message; a settled entry is never replaced, but for
   *  the words of an event that went out with none (`bringsWords`). */
  readonly streaming: boolean;
  readonly message: ReadableMessage;
  /** The Dispatch message a user message delivered, when the caller says it is one: a person's
   *  direct message the session took as its own user turn. */
  readonly dispatchMessageId: string | undefined;
  /** False for a message the host never writes to its transcript (`record`'s `written`). */
  readonly written: boolean;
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
}

/** A tool call as the host message holds it, for the adapter's table of kinds. */
export interface AgentStreamHostCall {
  readonly id: string;
  readonly name: string;
  readonly arguments: unknown;
  /** The host's own part, for a field the adapter's runtime keeps beside the arguments. */
  readonly part: unknown;
}

export type AgentStreamToolCallFields = Partial<
  Pick<
    Extract<AgentStreamPart, { type: "tool-call" }>,
    "kind" | "title" | "status" | "startedAt" | "view"
  >
>;

/** An image as the adapter lists it: the publisher mints the cursor a viewer asks for its bytes
 *  by, and answers each piece from `AgentStreamPublisherDeps.imageData`. */
export interface AgentStreamHostImage {
  readonly mimeType: string;
  /** Its decoded size in bytes. */
  readonly bytes: number;
  /** The adapter's own name for the image, which `imageData` reads its bytes by. */
  readonly locator: string;
}

export type AgentStreamToolResultFields = Partial<
  Pick<AgentStreamToolResult, "status" | "endedAt" | "view">
> & { readonly images?: readonly AgentStreamHostImage[] };

/**
 * What a runtime's adapter says of its tool calls, read from the runtime's own structured records
 * and never from text: each call's kind from the adapter's table of its tool names, its one-line
 * title, its status and start, and the view its arguments give; each result's status, end, and
 * the view and images only the result gives. The publisher caps the title, gives a call the
 * adapter titles not its tool's name as its title, reads each field as
 * `@legion/contracts/agent-stream-tools` does, so a field that does not check out goes out as no
 * field, and lists each message's or result's first `AGENT_STREAM_TOOL_LIMITS.images` images
 * with the count of the rest. A call whose turn ended with no result goes out `incomplete` where
 * the adapter gave it no end of its own (`setTurn`).
 */
export interface AgentStreamToolDescriber {
  /** `streaming` says whether the call's message is still streaming its arguments. */
  readonly call: (
    call: AgentStreamHostCall,
    message: unknown,
    streaming: boolean
  ) => AgentStreamToolCallFields | undefined;
  /** `content` is the result's content as the frame read it, as for `images`. */
  readonly result: (message: unknown, content: unknown) => AgentStreamToolResultFields | undefined;
  /** The images a user or assistant message holds, in its order. `content` is the message's
   *  content as the frame read it, so a body the host materializes on read is read once per
   *  frame. */
  readonly images?: (
    message: unknown,
    content: unknown
  ) => readonly AgentStreamHostImage[] | undefined;
}

interface AttachedHistory {
  readonly framesSubject: string;
  readonly sessionID: string;
  readonly readPage: (boundary: HistoryBoundary) => Promise<AgentStreamHistoryPage | undefined>;
  readonly hasEarlier: () => boolean;
  readonly secret: Uint8Array;
  unwatchedThrough: number;
  announcedUnwatchedThrough: number | undefined;
}

/** The custom type of the card the Envoy plugin shows the session each Envoy message in. */
const ENVOY_CARD = "envoy-message";

/**
 * What an `envoy-message` card's `details` carry when the card delivers a Dispatch message to the
 * session (pi-envoy's `handCard` writes it), or answers one (the agent's copy of a person's
 * `!command` report, a notice of the session's own, `LOCAL_ENVOY_NOTICE`): that message's id. A
 * delivering card is streamed as that message's tagged frame (`AgentStreamCard`'s `message`), so
 * the live view can check its body against the stored message and place the message where the
 * session took it, live and from history. The report's copy is not streamed: the report's own
 * tagged frame already places the message.
 */
export interface DispatchMessageCardDetails {
  readonly dispatchMessageId: string;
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

type ConversationCleared = Extract<AgentStreamFrame, { kind: "conversation-cleared" }>;

type AgentStreamPlanFrame = Extract<AgentStreamFrame, { kind: "plan" }>;

type AgentStreamSubagentsFrame = Extract<AgentStreamFrame, { kind: "subagents" }>;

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

const EMPTY_COMMANDS: readonly AgentStreamCommand[] = [];

interface ListedCommands {
  readonly commands: readonly AgentStreamCommand[];
  readonly commandJson: readonly string[];
  /** UTF-8 bytes of each prefix, including the commas between commands but not the brackets. */
  readonly prefixBytes: readonly number[];
}

/** The base64 characters of one image piece: a multiple of four, so each piece decodes alone,
 *  leaving room in the history page's budget for the piece's other fields and the next piece's
 *  cursor. */
const IMAGE_PIECE_CHARS = Math.floor((AGENT_STREAM_LIMITS.historyBytes - 1024) / 4) * 4;

/**
 * Sequence numbers each millisecond of a publisher's clock is worth. A viewer keeps a frame only
 * when its `seq` beats the one it already applied, and a page held open while its session is
 * relaunched (`--resume`) keeps everything the earlier process sent, so a later process must start
 * above any number an earlier one reached: seeding from `now() * SEQ_PER_MS` does that unless the
 * earlier one averaged more than a thousand records a millisecond. `Date.now() * 1000` stays below
 * `Number.MAX_SAFE_INTEGER` until the year 2255.
 */
const SEQ_PER_MS = 1_000;

/** `provider/id` combined (e.g. `anthropic/claude-opus-5`), or undefined when either is missing or
 *  empty — an empty string still satisfies `typeof x === "string"`, and combining one anyway would
 *  publish a malformed `/claude-opus-5` or `anthropic/`. Never capped: a settings frame names the
 *  model a person's pick sends back, so it must be the exact id. */
export function modelReference(provider: unknown, id: unknown): string | undefined {
  if (typeof id !== "string" || id === "") return undefined;
  if (typeof provider !== "string" || provider === "") return undefined;
  return `${provider}/${id}`;
}

/** The model an assistant message names, `provider/model` combined and capped. */
function readModel(message: HostMessage): string | undefined {
  const model = modelReference(message.provider, message.model);
  return model === undefined
    ? undefined
    : capAgentStreamText(model, AGENT_STREAM_LIMITS.modelChars);
}

/** A runtime adapter's delivered message (`HostMessage.delivered`), where it has that shape: a
 *  sender that names someone, a text body and text notes. */
function readDelivered(value: unknown): AgentStreamDeliveredMessage | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const { body, notes, sender } = value as Record<string, unknown>;
  return typeof sender === "string" &&
    sender !== "" &&
    typeof body === "string" &&
    Array.isArray(notes) &&
    notes.every((note) => typeof note === "string")
    ? { body, notes, sender }
    : undefined;
}

/** The message the host handed over, or null for one this build cannot read. A message with no
 *  finite timestamp takes `untimed`, the place the conversation order reading it gives a row with
 *  none (`ConversationOrder`'s `next`); without `untimed` it is not read. */
function readMessage(raw: unknown, untimed?: number): ReadableMessage | null {
  if (typeof raw !== "object" || raw === null) return null;
  const message = raw as HostMessage;
  const timestamp =
    typeof message.timestamp === "number" && Number.isFinite(message.timestamp)
      ? message.timestamp
      : untimed;
  if (typeof message.role !== "string" || timestamp === undefined) return null;
  return {
    delivered: message.role === "user" ? readDelivered(message.delivered) : undefined,
    host: message,
    isError: message.isError === true,
    model: readModel(message),
    role: message.role,
    timestamp,
    toolCallId: typeof message.toolCallId === "string" ? message.toolCallId : undefined,
    toolName: typeof message.toolName === "string" ? message.toolName : undefined,
    tag: typeof message.tag === "string" ? message.tag : undefined,
  };
}

/** A string field of an object the host handed over, if it is one. */
function stringField(value: unknown, field: string): string | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const found: unknown = Reflect.get(value, field);
  return typeof found === "string" && found !== "" ? found : undefined;
}

/** Whether `host` is an Envoy card this stream carries: every `envoy-message` the session
 *  displays but the copy of a report the stream already holds (`DispatchMessageCardDetails`). */
function streamedCard(host: HostMessage): boolean {
  if (host.customType !== ENVOY_CARD || host.display !== true) return false;
  const { details } = host;
  return (
    stringField(details, "dispatchMessageId") === undefined ||
    typeof details !== "object" ||
    details === null ||
    Reflect.get(details, "localNotice") !== true
  );
}

/** The ring slot a message occupies, or null for a message this build does not carry. A tagged
 *  user message's slot names its tag too: two Sends can be stamped in the same millisecond. So
 *  does a card's: the wake's id for it, else the event it shows, else a digest of what it says.
 *  A card that names neither (one of the plugin's own notices) has nothing else that holds across
 *  its records: the pinned Oh My Pi hands `message_end` a copy of the message `message_start`
 *  was handed (`cloneMessageNotification`, `extensibility/extensions/lifecycle-mirror.ts`), and a
 *  process that takes up the session reads it from the transcript (`restore`). Two such notices
 *  stamped in the same millisecond say different things. */
function keyFor(message: ReadableMessage): string | null {
  if (message.role === "toolResult") {
    return message.toolCallId === undefined ? null : `t:${message.toolCallId}`;
  }
  // A non-empty id is the slot verbatim; an empty one names nothing, so the message takes the
  // timestamp (and tag) slot below, as one with no id does.
  const id = stringField(message.host, "streamId");
  if ((message.role === "user" || message.role === "assistant") && id !== undefined) {
    return `m:${id}`;
  }
  if (message.role === "assistant") return `m:a${message.timestamp}`;
  if (message.role === "event") {
    const { id, origin } = message.host;
    return typeof id === "string" && id !== "" && typeof origin === "string" && origin !== ""
      ? `m:${AGENT_STREAM_EVENT_ID_PREFIX}${id}`
      : null;
  }
  if (message.role === "custom") {
    if (!streamedCard(message.host)) return null;
    const { details } = message.host;
    const card =
      stringField(details, "envoyCard") ??
      stringField(details, "event_id") ??
      stringField(details, "dispatchMessageId") ??
      createHash("sha256").update(contentText(message.host.content)).digest("hex").slice(0, 16);
    return `m:${agentStreamPiCardId(message.timestamp, card)}`;
  }
  if (message.role !== "user") return null;
  return message.tag === undefined
    ? `m:u${message.timestamp}`
    : `m:u${message.timestamp}:${message.tag}`;
}

/** A message and the ring slot it occupies (`keyFor`). */
interface Slot {
  readonly key: string;
  readonly message: ReadableMessage;
  /** Where a message with no time of its own stands, which its slot names: the publisher reads
   *  such a row there (`#slot`). */
  readonly place?: number;
}

/**
 * The message `raw` and its ring slot (`keyFor`), or null for one this build does not carry. A
 * message with no time of its own is read at `place`, which must be the place the row stands at:
 * its slot names that time, since nothing else of it holds across its records, so a slot read at
 * any other place would name another row. Every reader of a slot reads it here.
 */
function readSlot(raw: unknown, place: number | undefined): Slot | null {
  const message = readMessage(raw, place);
  const key = message === null ? null : keyFor(message);
  return message === null || key === null ? null : { key, message };
}

/** The identity used by the ring, for an adapter matching an already projected row to its file;
 *  null for a message with no time, whose identity is the place the publisher gives it. */
export function agentStreamKey(raw: unknown): string | null {
  return readSlot(raw, undefined)?.key ?? null;
}

/** Flattens a message's content parts to plain text, which is how a tool result reads. */
function contentText(content: unknown): string {
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return "";
  const pieces: string[] = [];
  for (const raw of content) {
    if (typeof raw !== "object" || raw === null) continue;
    const part = raw as HostPart;
    if (typeof part.text === "string") pieces.push(part.text);
    else if (typeof part.type === "string") pieces.push(blockPlaceholder(part.type));
  }
  return pieces.join("\n");
}

/** A clipped substring must not retain an arbitrarily large backing string. UTF-16 preserves
 *  even a lone surrogate, which the wire serializes as a JSON escape. */
function retainedText(text: string, max: number): string {
  return text.length <= max ? text : Buffer.from(text.slice(0, max), "utf16le").toString("utf16le");
}

/** Own only the fields the frame reads. A code unit costs at least one JSON byte, so the
 *  retained prefix is sufficient even for the largest legal frame. The frame fit still
 *  measures the actual serialized bytes and adds its marker when space runs out. */
function detachedEvent(host: HostMessage): HostMessage {
  const { content } = host;
  let room = AGENT_STREAM_LIMITS.historyBytes;
  let kept: unknown = typeof content === "string" ? retainedText(content, room) : undefined;
  if (Array.isArray(content)) {
    const parts: HostPart[] = [];
    for (const raw of content) {
      if (typeof raw !== "object" || raw === null) continue;
      const part = raw as HostPart;
      const text = part.type === "text" && typeof part.text === "string" ? part.text : undefined;
      if (text === "") continue;
      room -= TEXT_PART_BYTES + 1;
      if (room <= 0) break;
      if (text === undefined) {
        parts.push({ type: part.type === "image" ? "image" : "unknown" });
      } else {
        parts.push({ type: "text", text: retainedText(text, room) });
        room -= text.length;
        if (room <= 0) break;
      }
    }
    kept = parts;
  }
  return {
    role: host.role,
    id: host.id,
    origin: host.origin,
    timestamp: host.timestamp,
    content: kept,
    eventKind: host.eventKind,
  };
}

/**
 * A copy of a message the host still holds, made as the pinned Oh My Pi copies one for
 * `message_end` (`cloneMessageNotification`, `extensibility/extensions/lifecycle-mirror.ts`):
 * each enumerable field read once and structured-cloned, else copied through JSON, else kept as
 * its text, so nothing of the host's object is shared. The host rewrites its own objects in place
 * (a prune blanks a tool result's content, `blankToolResult` in
 * `packages/agent/src/compaction/pruning.ts`), and a ring entry must keep what its message said
 * when the ring took it.
 */
function detached(raw: unknown): unknown {
  if (typeof raw !== "object" || raw === null) return raw;
  const copy: Record<string, unknown> = {};
  for (const field of Object.keys(raw)) {
    const value: unknown = Reflect.get(raw, field);
    try {
      copy[field] = structuredClone(value);
      continue;
    } catch {
      // A value structuredClone refuses, such as a function in an extension's metadata.
    }
    try {
      const json = JSON.stringify(value);
      if (json !== undefined) {
        copy[field] = JSON.parse(json);
        continue;
      }
    } catch {
      // A cyclic value, which JSON refuses too.
    }
    copy[field] = String(value);
  }
  return copy;
}

/** Caps every string a tool call's arguments carry as they are serialised, so the cost of
 *  rendering a call that streams a large file in is bounded by the cap rather than by the file. */
function boundedStrings(_key: string, value: unknown): unknown {
  return typeof value === "string"
    ? capAgentStreamText(value, AGENT_STREAM_LIMITS.toolChars)
    : value;
}

/** A tool call's arguments as the viewer shows them. They stream in, so the value is often a
 *  partial object and must survive being unserialisable. */
function renderArguments(value: unknown): string {
  if (value === undefined || value === null) return "";
  try {
    return JSON.stringify(value, boundedStrings, 2) ?? "";
  } catch {
    return "[unserialisable arguments]";
  }
}

/** A message's or a result's images as a frame lists them. */
type ListedImages = Pick<AgentStreamToolResult, "images" | "imagesOmitted">;

type CheckedResultFields = Partial<Pick<AgentStreamToolResult, "status" | "endedAt" | "view">> &
  ListedImages;

/** The adapter's table as a frame reads it: each field checked as the contract reads it, the
 *  title cut to one line's cap and the tool's name where the table gives none, and the images
 *  listed with cursors this publisher signed. */
interface FrameDescriber {
  readonly call: (
    call: AgentStreamHostCall,
    message: unknown,
    streaming: boolean
  ) => AgentStreamToolCallFields;
  readonly result: (message: unknown, content: unknown) => CheckedResultFields;
  readonly images: (message: unknown, content: unknown) => ListedImages;
}

function isHostImage(value: unknown): value is AgentStreamHostImage {
  if (typeof value !== "object" || value === null) return false;
  const { bytes, locator, mimeType } = value as Record<string, unknown>;
  return (
    typeof mimeType === "string" &&
    mimeType !== "" &&
    typeof bytes === "number" &&
    Number.isSafeInteger(bytes) &&
    bytes >= 0 &&
    typeof locator === "string"
  );
}

/** The first `AGENT_STREAM_TOOL_LIMITS.images` of `images` that check out and whose cursor
 *  `cursorOf` mints, in their order, and the count of the rest. */
function listedImages(
  images: unknown,
  cursorOf: (locator: string) => string | undefined
): ListedImages {
  if (!Array.isArray(images)) return {};
  const listed: AgentStreamImage[] = [];
  let omitted = 0;
  for (const image of images) {
    if (listed.length < AGENT_STREAM_TOOL_LIMITS.images && isHostImage(image)) {
      const cursor = cursorOf(image.locator);
      if (cursor !== undefined) {
        listed.push({
          bytes: image.bytes,
          cursor,
          mimeType: capAgentStreamText(image.mimeType, AGENT_STREAM_TOOL_LIMITS.lineChars),
        });
        continue;
      }
    }
    omitted += 1;
  }
  return {
    ...(listed.length === 0 ? {} : { images: listed }),
    ...(omitted === 0 ? {} : { imagesOmitted: omitted }),
  };
}

function frameDescriber(
  table: AgentStreamToolDescriber,
  cursorOf: (locator: string) => string | undefined
): FrameDescriber {
  return {
    call: (call, message, streaming) => {
      const fields = table.call(call, message, streaming);
      const kind = readAgentStreamToolKind(fields?.kind);
      const status = readAgentStreamToolStatus(fields?.status);
      const view = readAgentStreamToolCallView(fields?.view);
      const startedAt = fields?.startedAt;
      const title =
        typeof fields?.title === "string" && fields.title !== "" ? fields.title : call.name;
      return {
        ...(kind === undefined ? {} : { kind }),
        title: capAgentStreamText(title, AGENT_STREAM_TOOL_LIMITS.lineChars),
        ...(status === undefined ? {} : { status }),
        ...(typeof startedAt === "number" && Number.isFinite(startedAt) ? { startedAt } : {}),
        ...(view === undefined ? {} : { view }),
      };
    },
    images: (message, content) => listedImages(table.images?.(message, content), cursorOf),
    result: (message, content) => {
      const fields = table.result(message, content);
      const status = readAgentStreamToolStatus(fields?.status);
      const view = readAgentStreamToolResultView(fields?.view);
      const endedAt = fields?.endedAt;
      return {
        ...(status === undefined ? {} : { status }),
        ...(typeof endedAt === "number" && Number.isFinite(endedAt) ? { endedAt } : {}),
        ...(view === undefined ? {} : { view }),
        ...listedImages(fields?.images, cursorOf),
      };
    },
  };
}

function conversationParts(
  content: unknown,
  describe?: (call: AgentStreamHostCall) => AgentStreamToolCallFields
): AgentStreamPart[] {
  const { partChars, toolChars } = AGENT_STREAM_LIMITS;
  if (typeof content === "string") {
    return content === "" ? [] : [{ text: capAgentStreamText(content, partChars), type: "text" }];
  }
  if (!Array.isArray(content)) return [];
  const parts: AgentStreamPart[] = [];
  for (const raw of content) {
    if (typeof raw !== "object" || raw === null) continue;
    const part = raw as HostPart;
    if (part.type === "text" && typeof part.text === "string") {
      parts.push({ text: capAgentStreamText(part.text, partChars), type: "text" });
    } else if (part.type === "thinking" && typeof part.thinking === "string") {
      parts.push({ text: capAgentStreamText(part.thinking, partChars), type: "reasoning" });
    } else if (part.type === "toolCall" && typeof part.id === "string") {
      const toolName = typeof part.name === "string" ? part.name : "tool";
      parts.push({
        argsText: capAgentStreamText(renderArguments(part.arguments), toolChars),
        toolCallId: part.id,
        toolName,
        type: "tool-call",
        ...describe?.({ arguments: part.arguments, id: part.id, name: toolName, part: raw }),
      });
    } else if (typeof part.type === "string") {
      // An image, or any part kind this build does not know: named, never dropped silently,
      // and never carrying its bytes. The spelling is the shared one, which the Agents page's
      // guard on what a streamed row may say reads too (`PICTURE_PLACEHOLDER`, INFRA-1026).
      parts.push({ text: blockPlaceholder(part.type), type: "text" });
    }
  }
  return parts;
}

/** The ids of the tool calls `content` holds, as `conversationParts` reads them. */
function toolCallIds(content: unknown): string[] {
  if (!Array.isArray(content)) return [];
  return content.flatMap((raw) => {
    if (typeof raw !== "object" || raw === null) return [];
    const part = raw as HostPart;
    return part.type === "toolCall" && typeof part.id === "string" ? [part.id] : [];
  });
}

/** How many calls whose turn ended with no result the publisher remembers, the newest: more than
 *  any page of history holds, while a session that never ends keeps a bounded set. */
const ENDED_CALLS = 4_096;

/** `text` as a fenced block, its fence longer than any run of backticks inside it, so the viewer
 *  shows it verbatim, as the terminal's card does, and no fence inside it ends the block. */
function fenced(text: string): string {
  let longest = 2;
  for (const run of text.matchAll(/`+/g)) longest = Math.max(longest, run[0].length);
  const fence = "`".repeat(longest + 1);
  return `${fence}\n${text}\n${fence}`;
}

/** What the live view shows of an Envoy card's text (`readInboundCard`), alike on every host. */
export interface AgentStreamCard {
  /** Who the card says sent it, which its heading names (`agentStreamCardOrigin`); undefined for a
   *  card that names nobody. */
  readonly from: string | undefined;
  /** Its sender's words, then the card's notes; undefined for a card shown whole: a Dispatch
   *  event's, and one that holds no words of a sender. */
  readonly words: string | undefined;
  /** The Dispatch message the card brings, by the author its `dispatch` block recorded at
   *  delivery; undefined for a card that holds no Dispatch message's words. */
  readonly message: AgentStreamDeliveredMessage | undefined;
}

/** What the live view shows of `text`, an Envoy card's text, or undefined for text that is no card
 *  `renderInbound` wrote. */
export function agentStreamCard(text: string): AgentStreamCard | undefined {
  const card = readInboundCard(text);
  if (card === undefined) return undefined;
  const said = card.words?.text;
  const notes = [
    ...(card.note === undefined ? [] : [`note: ${card.note}`]),
    ...(card.bodyNote === undefined ? [] : [`body_note: ${card.bodyNote}`]),
  ];
  const author = card.dispatchActor === undefined ? undefined : actorName(card.dispatchActor);
  return {
    from: card.from || undefined,
    message:
      card.dispatch && said !== undefined && author !== undefined
        ? {
            body: said,
            notes,
            sender: card.dispatchOwner === undefined ? author : `${author} · ${card.dispatchOwner}`,
          }
        : undefined,
    words: card.dispatch || said === undefined ? undefined : [said, ...notes].join("\n\n"),
  };
}

/** A card message's first text block, which is its card, and its other blocks in their order,
 *  each as a part: a text block as its text, a picture as its placeholder. */
function splitCardBlocks(content: unknown): {
  readonly first: string | undefined;
  readonly rest: string[];
} {
  if (typeof content === "string") return { first: content, rest: [] };
  let first: string | undefined;
  const rest: string[] = [];
  if (!Array.isArray(content)) return { first, rest };
  for (const raw of content) {
    if (typeof raw !== "object" || raw === null) continue;
    const part = raw as HostPart;
    if (part.type === "text" && typeof part.text === "string") {
      if (first === undefined) first = part.text;
      else rest.push(part.text);
    } else if (typeof part.type === "string") {
      rest.push(blockPlaceholder(part.type));
    }
  }
  return { first, rest };
}

/** A message's content as an event's texts: each text part, and a placeholder for any other. */
function* contentTexts(content: unknown): Iterable<string> {
  if (typeof content === "string") {
    if (content !== "") yield content;
  } else if (Array.isArray(content)) {
    for (const raw of content) {
      if (typeof raw !== "object" || raw === null) continue;
      const part = raw as HostPart;
      const text =
        part.type === "text" && typeof part.text === "string"
          ? part.text
          : blockPlaceholder(part.type === "image" ? "image" : "unknown");
      if (text !== "") yield text;
    }
  }
}

/** Unlike ordinary messages, an event may carry neither reasoning nor tool calls. */
function* eventTexts(host: HostMessage): Iterable<string> {
  yield `${host.origin}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`;
  yield* contentTexts(host.content);
}

/** Whether the event `message` brings words to `previous`, a settled event of its row that went out
 *  with none: a host can send its own copy of a row, without the words it keeps private, before
 *  the record that holds the row's public words. */
function bringsWords(previous: RingEntry | undefined, message: ReadableMessage): boolean {
  if (previous?.message.role !== "event" || message.role !== "event") return false;
  const [had] = contentTexts(previous.message.host.content);
  const [brings] = contentTexts(message.host.content);
  return had === undefined && brings !== undefined;
}

const TEXT_PART_BYTES = jsonBytes({ text: "", type: "text" });
const TRUNCATION_BYTES = jsonBytes(AGENT_STREAM_TRUNCATION_SUFFIX) - 2; // Exclude the quotes.

type EventTextPart = Extract<AgentStreamPart, { type: "text" }>;

function jsonCharacterBytes(code: number): number {
  if (code > 0xffff) return 4;
  if (code >= 0xd800 && code <= 0xdfff) return 6; // A lone surrogate is escaped.
  if (code >= 0x800) return 3;
  if (code >= 0x80) return 2;
  if (code === 0x22 || code === 0x5c) return 2; // Quote or backslash.
  if (code >= 0x20) return 1;
  return code === 8 || code === 9 || code === 10 || code === 12 || code === 13 ? 2 : 6;
}

/** The JSON string contents that fit, in UTF-8 bytes, without cutting a surrogate pair. */
function jsonTextPrefix(text: string, room: number): { end: number; bytes: number } {
  let end = 0;
  let bytes = 0;
  while (end < text.length) {
    const code = text.codePointAt(end) ?? 0;
    const cost = jsonCharacterBytes(code);
    if (bytes + cost > room) break;
    bytes += cost;
    end += code > 0xffff ? 2 : 1;
  }
  return { end, bytes };
}

/** Spend only bytes actually used, so an exact fit needs no truncation marker. On overflow,
 *  retreat into the preceding part if the marker cannot fit in the part being added. */
function fillEventParts(parts: EventTextPart[], texts: Iterable<string>, room: number): boolean {
  for (const text of texts) {
    const overhead = TEXT_PART_BYTES + (parts.length === 0 ? 0 : 1);
    const { end, bytes } = jsonTextPrefix(text, room - overhead);
    if (room >= overhead && end === text.length) {
      parts.push({ text, type: "text" });
      room -= overhead + bytes;
      continue;
    }
    let clipped = text;
    let available = room - overhead - TRUNCATION_BYTES;
    while (available < 0) {
      const previous = parts.pop();
      // If even the marker cannot fit, the ID is too large to publish unchanged.
      if (previous === undefined) return false;
      room += jsonBytes(previous) + (parts.length === 0 ? 0 : 1);
      clipped = previous.text;
      available = room - TEXT_PART_BYTES - (parts.length === 0 ? 0 : 1) - TRUNCATION_BYTES;
    }
    const prefix = jsonTextPrefix(clipped, available);
    parts.push({
      text: clipped.slice(0, prefix.end) + AGENT_STREAM_TRUNCATION_SUFFIX,
      type: "text",
    });
    return true;
  }
  return true;
}

/** The frame a ring entry becomes, which is where a frame reads a message's content. Two other
 *  places read it: `keyFor`, for the text of a card that names no id, and `restore`, which copies
 *  each message its bound kept (`detached`). Every frame carries the entry's place, which the
 *  conversation order can have moved past the message's own stamp (`ConversationOrder`).
 *  `describe` is the runtime adapter's table of kinds (`AgentStreamPublisherDeps.describeTools`)
 *  as the publisher checks it (`frameDescriber`). A call whose turn ended with no result
 *  (`unanswered`) reads `incomplete` where the table gave it no end of its own. */
function frameFor(
  entry: RingEntry,
  cleared?: ConversationCleared,
  replayFrameBytes?: number,
  hasHistory = false,
  describe?: FrameDescriber,
  unanswered?: (toolCallId: string) => boolean
): Extract<AgentStreamFrame, { kind: "message" | "tool-result" }> | undefined {
  const conversationSeq = entry.seq === AGENT_STREAM_TRANSCRIPT_SEQ ? undefined : cleared?.seq;
  const { dispatchMessageId, message } = entry;
  if (message.role === "toolResult" && message.toolCallId !== undefined) {
    const content = message.host.content;
    return {
      kind: "tool-result",
      result: {
        at: entry.at,
        isError: message.isError,
        output: capAgentStreamText(contentText(content), AGENT_STREAM_LIMITS.toolChars),
        toolCallId: message.toolCallId,
        toolName: message.toolName ?? "tool",
        ...describe?.result(message.host, content),
      },
      seq: entry.seq,
      ...(conversationSeq !== undefined && { conversationSeq }),
      v: AGENT_STREAM_PROTOCOL,
    };
  }
  // A card message's first text block is its card, since the extension sends a card's text, then
  // its pictures.
  const blocks = message.role === "custom" ? splitCardBlocks(message.host.content) : undefined;
  const card = blocks?.first === undefined ? undefined : agentStreamCard(blocks.first);
  const cardMessageId =
    card?.message === undefined
      ? undefined
      : stringField(message.host.details, "dispatchMessageId");
  const delivered =
    message.delivered !== undefined
      ? { dispatchMessageId, message: message.delivered }
      : card?.message !== undefined && cardMessageId !== undefined
        ? {
            dispatchMessageId: cardMessageId,
            message: { ...card.message, notes: [...card.message.notes, ...(blocks?.rest ?? [])] },
          }
        : undefined;
  if (message.role === "custom" || message.role === "event" || delivered !== undefined) {
    if (entry.key.length > AGENT_STREAM_LIMITS.historyBytes) return undefined;
    const parts: EventTextPart[] = [];
    const eventKind =
      message.role === "event" ? readAgentStreamEventKind(message.host.eventKind) : undefined;
    const frame = {
      kind: "message",
      message: {
        at: entry.at,
        id: entry.key.slice(2),
        ...(delivered?.dispatchMessageId === undefined
          ? {}
          : { dispatchMessageId: delivered.dispatchMessageId }),
        ...(hasHistory && { historyTie: historyTie(entry) }),
        parts,
        role: "user",
        ...(delivered === undefined ? {} : { sender: delivered.message.sender }),
        ...(eventKind === undefined ? {} : { eventKind }),
        streaming: false,
      },
      seq: entry.seq,
      ...(conversationSeq !== undefined && { conversationSeq }),
      v: AGENT_STREAM_PROTOCOL,
    } as const satisfies AgentStreamFrame;
    // Live events can use a replay's entire row budget. Replay also reserves its current header,
    // so a large newest row is clipped to the physical space left rather than lost altogether.
    const budget =
      replayFrameBytes ??
      AGENT_STREAM_LIMITS.historyBytes -
        JSON_ARRAY_BYTES -
        (cleared === undefined ? 0 : jsonBytes(cleared) + 1);
    const room = budget - jsonBytes(frame);
    if (room < 0) return undefined;
    let texts: Iterable<string>;
    if (message.role === "event") {
      texts = eventTexts(message.host);
    } else if (delivered !== undefined) {
      texts = formatAgentStreamDeliveredMessage(delivered.message);
    } else {
      const head = blocks?.first;
      texts = [
        ...(head === undefined
          ? []
          : [formatAgentStreamPiCardText(card?.from, card?.words ?? fenced(head))]),
        ...(blocks?.rest ?? []),
      ];
    }
    return fillEventParts(parts, texts, room) ? frame : undefined;
  }
  const content = message.host.content;
  return {
    kind: "message",
    message: {
      at: entry.at,
      id: entry.key.slice(2),
      ...(hasHistory && { historyTie: historyTie(entry) }),
      parts: conversationParts(
        content,
        describe === undefined
          ? undefined
          : (call) => {
              const fields = describe.call(call, message.host, entry.streaming);
              const open =
                fields.status === undefined ||
                fields.status === "pending" ||
                fields.status === "in_progress";
              return open && unanswered?.(call.id) === true
                ? { ...fields, status: "incomplete" }
                : fields;
            }
      ),
      role: message.role === "assistant" ? "assistant" : "user",
      streaming: entry.streaming,
      // A row an adapter says delivered a message it could not read (`readDelivered` refused it)
      // is no person's own turn, so it carries no tag a viewer would draw a stored message for.
      ...(dispatchMessageId === undefined || message.host.delivered !== undefined
        ? {}
        : { dispatchMessageId }),
      // Only an assistant turn ever carries one: the host's own UserMessage has no model or
      // provider field to read, but a forged frame on the bus could still claim one, and the
      // contract promises "absent on a user message".
      ...(message.role === "assistant" && message.model !== undefined
        ? { model: message.model }
        : {}),
      ...describe?.images(message.host, content),
    },
    ...(conversationSeq !== undefined && { conversationSeq }),
    seq: entry.seq,
    v: AGENT_STREAM_PROTOCOL,
  };
}

export class AgentStreamPublisher {
  readonly #deps: AgentStreamPublisherDeps;
  /** The adapter's table of kinds as frames read it, or undefined for a publisher with none. */
  readonly #describer: FrameDescriber | undefined;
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
   * a viewer first arms the ring (`#prepareOrder`); undefined once read, and for a restore that
   * read the whole transcript itself.
   */
  #pendingOrder: (() => Iterable<unknown> | undefined) | undefined;
  /** The newest `seq` a viewer can have read: every entry the ring held while one watched. Only
   *  entries above it are placed again when the whole transcript is read. */
  #observedThrough = 0;
  #conversation: AgentStreamConversationFrame | undefined;
  /** Keys the host has settled. A settled message is final but for the words of an event that went
   *  out with none (`bringsWords`); see the class note. */
  readonly #settled = new Set<string>();
  /** When `#show` last put each message on the wire, the clock of its snapshot throttle, so a token
   *  storm costs one frame per `snapshotIntervalMs` rather than one per delta. `#publishHistory`,
   *  which sends a replacement and a backfill, sets none: a key it lacks has had no `#show` frame
   *  since it entered the ring, though a replay may have served it. */
  readonly #publishedAt = new Map<string, number>();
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
  /** The calls that had no result when the session's turn ended, oldest first: each reads
   *  `incomplete` until a result answers it (`#endedUnanswered`). */
  readonly #turnEndedCalls = new Set<string>();

  constructor(deps: AgentStreamPublisherDeps) {
    this.#deps = deps;
    this.#seq = Math.trunc(deps.now()) * SEQ_PER_MS;
    this.#describer =
      deps.describeTools === undefined
        ? undefined
        : frameDescriber(deps.describeTools, (locator) =>
            imageCursor(this.#adapterSecret, locator, 0)
          );
  }

  /** A viewer asked for this session: publish for the next `AGENT_STREAM_WATCH_TTL_MS`. A ring a
   *  restore filled from part of the transcript is armed only once the whole of it has been read
   *  and every entry no viewer has read stands where that read places it (`#prepareOrder`), so no
   *  frame, replay or cursor ever carries a place that read would change. */
  noteViewer(): void {
    if (this.#pendingOrder !== undefined && !this.#prepareOrder()) return;
    this.#watchedUntil = this.#deps.now() + AGENT_STREAM_WATCH_TTL_MS;
    this.#observedThrough = this.#seq;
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
      secret: randomBytes(32),
      sessionID,
      unwatchedThrough: this.#seq,
      announcedUnwatchedThrough: undefined,
    };
    this.#historySource = history;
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
    this.#listedCommands = undefined;
    this.#commands = undefined;
    this.#fitListed = undefined;
    this.#turn = undefined;
    this.#turnJson = undefined;
    this.#settings = undefined;
    this.#settingsJson = undefined;
    this.#context = undefined;
    this.#contextJson = undefined;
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
    if (messages !== undefined) this.restore(messages, dispatchMessageIdOf);
    if (publish) this.publishReplacement(subject);
  }

  #forgetConversation(): void {
    this.#history.clear();
    this.#settled.clear();
    this.#publishedAt.clear();
    this.#order.reset();
    this.#pendingOrder = undefined;
    this.#turnEndedCalls.clear();
  }

  /** Announce the bounded replacement again, for a viewer that might not have seen it change. */
  publishReplacement(subject: string): void {
    if (this.#cleared !== undefined) this.#publishHistory(subject, 0);
  }

  /**
   * Fill in older events from an external journal scan without displacing held live rows. A row of
   * the scan the ring already holds goes out again, under a new `seq`, when no `#show` frame has
   * carried it since it entered the ring (`#publishedAt`): a restore of the transcript that ran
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
    for (const frame of this.#replay("", this.#attachedHistory(subject), []).frames) {
      if (
        frame.seq > after &&
        (frame.kind === "conversation-cleared" ||
          frame.kind === "message" ||
          frame.kind === "tool-result")
      ) {
        this.#deps.publish(subject, JSON.stringify(frame));
      }
    }
  }

  /** Keeps the latest turn state for replay and sends a change at once while watched. A turn's
   *  end makes each call the ring holds with no result one whose turn ended (`#endTurnCalls`). */
  setTurn(subject: string, state: AgentStreamTurnState): void {
    // A caller can report the same state with its properties in a different order.
    const json = JSON.stringify(
      Object.fromEntries(Object.entries(state).sort(([left], [right]) => left.localeCompare(right)))
    );
    if (json === this.#turnJson) return;
    const ends = this.#turn?.running !== false && !state.running;
    this.#turnJson = json;
    this.#seq += 1;
    this.#turn = { ...state, kind: "turn", seq: this.#seq, v: AGENT_STREAM_PROTOCOL };
    if (this.watched) this.#deps.publish(subject, JSON.stringify(this.#turn));
    if (ends) this.#endTurnCalls(subject);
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
   * In Oh My Pi 18.18.6-sami.20261216-034156 (`.omp-pin`), `ExtensionRunner` returns undefined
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
   * (`fitSubagents`), and the frame counts every child left out, and those with no end. Returns
   * the ids of the children of `subagents` the frame left out.
   */
  setSubagents(
    subject: string,
    subagents: readonly AgentStreamSubagent[],
    omitted: number,
    runningOmitted: number
  ): readonly string[] {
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
    if (json === this.#subagentsJson) return kept.dropped;
    this.#subagentsJson = json;
    this.#seq += 1;
    this.#subagents = frame(kept.subagents, kept.omitted, kept.runningOmitted, this.#seq);
    if (this.watched) this.#deps.publish(subject, JSON.stringify(this.#subagents));
    this.#fitCommands(subject);
    return kept.dropped;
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

  /** Correct the place of a row its host placed itself, without changing its payload or streaming
   *  state. Rows placed after it stand after its new place. */
  reposition(subject: string, key: string, position: AgentStreamPosition): void {
    const previous = this.#history.get(key);
    if (previous === undefined || previous.at === position.at) return;
    if (this.#kindOf(previous.written, previous.committed) === "counted") {
      this.#order.count({ at: position.at, key });
    }
    const entry = { ...previous, at: position.at, seq: ++this.#seq };
    this.#history.set(key, entry);
    this.#show(subject, entry);
  }

  /** Shows the result of the call `toolCallId` again, under a new `seq`, its frame built again
   *  from the adapter's table: the runtime's record of the work the call started has changed
   *  what the result says, such as a job the call put in the background having ended. Nothing
   *  happens while the ring holds no such result. */
  redrawResult(subject: string, toolCallId: string): void {
    const key = `t:${toolCallId}`;
    const previous = this.#history.get(key);
    if (previous === undefined) return;
    const entry = { ...previous, seq: ++this.#seq };
    this.#history.set(key, entry);
    this.#show(subject, entry);
  }

  /** Notes each call of the ring's messages that has no result as one whose turn ended, and shows
   *  each such message again, under a new `seq`, with that call `incomplete`. */
  #endTurnCalls(subject: string): void {
    for (const previous of [...this.#history.values()]) {
      if (previous.message.role !== "assistant") continue;
      const ended = toolCallIds(previous.message.host.content).filter(
        (id) => !this.#history.has(`t:${id}`) && !this.#turnEndedCalls.has(id)
      );
      if (ended.length === 0) continue;
      for (const id of ended) {
        this.#turnEndedCalls.add(id);
        if (this.#turnEndedCalls.size > ENDED_CALLS) {
          this.#turnEndedCalls.delete(this.#turnEndedCalls.values().next().value as string);
        }
      }
      const entry = { ...previous, seq: ++this.#seq };
      this.#history.set(previous.key, entry);
      this.#show(subject, entry);
    }
  }

  /** Whether the call `toolCallId` had no result when its turn ended, and the ring holds none. */
  readonly #endedUnanswered = (toolCallId: string): boolean =>
    this.#turnEndedCalls.has(toolCallId) && !this.#history.has(`t:${toolCallId}`);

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
    const frame = frameFor(
      entry,
      this.#cleared,
      undefined,
      this.#attachedHistory(subject) !== undefined,
      this.#describer,
      this.#endedUnanswered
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
   * places it (`#prepareOrder`).
   */
  restore<M>(
    messages: Iterable<M>,
    dispatchMessageIdOf?: (message: M) => string | undefined,
    whole?: () => Iterable<M> | undefined
  ): void {
    const walk = new ConversationOrder();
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
    this.#order.adopt(walk);
    this.#restoreSlots(slots, dispatchMessageIdOf);
    if (whole !== undefined && this.#attachedHistory() !== undefined) this.#pendingOrder = whole;
    if (!this.watched) return;
    // No frame has shown these places yet. Order them now, or publish nothing until a later watch
    // can.
    if (this.#pendingOrder !== undefined && !this.#prepareOrder()) {
      this.#watchedUntil = 0;
      return;
    }
    this.#observedThrough = this.#seq;
  }

  /** Restore an indexed native tail without reading message bodies outside the retained slots. */
  async restoreHistory<M, Body>(
    transcript: AgentStreamHistoryRead<M, Body>,
    priorTo: number,
    isCurrent: () => boolean
  ): Promise<boolean> {
    const history = this.#attachedHistory();
    if (history === undefined || !isCurrent()) return false;
    const walk = new ConversationOrder();
    const { evicted, latest } = selectRestoreTail(
      this.#placed(transcript.messages, walk, priorTo, undefined, transcript.positionOf)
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
    this.#order.adopt(walk);
    this.#restoreSlots(slots, transcript.dispatchMessageIdOf);
    return true;
  }

  /**
   * Reads the whole transcript a partial restore left (`#pendingOrder`) in the order the session
   * wrote it, from no row counted, as a page reads it, and gives each entry no viewer has read
   * (`#observedThrough`) the place that walk gives it. An entry a viewer has read stands where it
   * is, but a draft moves past a row the walk places at or before it, as live moves it; the move
   * goes out under a new `seq`, since the viewer holds the draft's frame. An entry the transcript
   * does not hold (a message the host has not written yet, a report it never writes) is placed
   * after the walk, as live would place it now, and the walk's order is the conversation's order
   * from then on.
   * The ring stays the newest end of the conversation: an entry the transcript holds that sorts no
   * higher than a message only a page holds leaves the ring, as an eviction drops one, since the
   * replay's cursor would stand at it and no page would reach that message. Returns false, and
   * changes nothing, while the transcript cannot be read.
   */
  #prepareOrder(): boolean {
    const history = this.#attachedHistory();
    const messages = this.#pendingOrder?.();
    if (history === undefined || messages === undefined) return false;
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
        if (kind === "counted") order.count({ at, key });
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
      this.#history.delete(entry.key);
      this.#settled.delete(entry.key);
      this.#publishedAt.delete(entry.key);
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

  /**
   * The messages of a transcript the stream carries, in the order the session wrote them, each at
   * the place `order` gives it (`ConversationOrder`), or at the place its host gave it
   * (`positionOf`), which is counted there as the ring's place is and never placed again. A message
   * the ring holds stands at the ring's place and is counted there, since the ring's copy wins, and
   * a message the transcript holds twice keeps the place its first record took, as the ring keeps a
   * slot's. One at or after `priorTo`, by its host place or else its stamp, is passed over: the live
   * stream records it. `restartAt` is the row this publisher's own order began at, where a page
   * starts `order` again: claude-envoy records live messages before its restore has walked the
   * transcript, and places them against nothing before them.
   */
  *#placed<M>(
    messages: Iterable<M>,
    order: ConversationOrder,
    priorTo = Number.POSITIVE_INFINITY,
    restartAt?: string,
    positionOf?: (message: M) => { readonly at: number } | undefined
  ): Generator<TranscriptEntry<M>> {
    const walked = new Map<string, number>();
    for (const raw of messages) {
      const position = positionOf?.(raw);
      const slot = readSlot(raw, position?.at ?? order.next(undefined));
      if (slot === null) continue;
      const { key, message } = slot;
      if ((position?.at ?? message.timestamp) >= priorTo) continue;
      if (key === restartAt) order.reset();
      const at =
        this.#history.get(key)?.at ??
        walked.get(key) ??
        position?.at ??
        order.next(message.timestamp, key);
      order.count({ at, key });
      walked.set(key, walked.get(key) ?? at);
      yield { at, key, raw };
    }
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
    if (firstCommit && previous !== undefined && !previous.streaming) kept = previous.message;
    else if (message.role === "event") kept = { ...message, host: detachedEvent(message.host) };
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
      this.#history.delete(oldest.key);
      this.#settled.delete(oldest.key);
      this.#publishedAt.delete(oldest.key);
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
   * order), so a genuine viewer is never refused.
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
    if (!this.watched) return { frames: [], session_id: sessionID, v: AGENT_STREAM_PROTOCOL };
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
    for (let index = ordered.length - 1; index >= 0; index -= 1) {
      const entry = ordered[index];
      if (entry === undefined) continue;
      const frame = frameFor(
        entry,
        this.#cleared,
        replayFrameBytes,
        history !== undefined,
        this.#describer,
        this.#endedUnanswered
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
    };
  }

  /** A cursor for a page the adapter answers itself (`AgentStreamPublisherDeps.answerCursor`), or
   *  undefined when the body would pass the contract's cursor bound. */
  mintCursor(body: string): string | undefined {
    return adapterCursor(this.#adapterSecret, body);
  }

  /**
   * A page of rows an adapter read from a record of its own, such as a subagent's session file,
   * built as the session's own rows are: the newest of `messages` (host messages, oldest first, as
   * `record` takes them) that fit a history page, oldest first, each at its own time or a
   * millisecond after the row before it, as copies read from a transcript
   * (`AGENT_STREAM_TRANSCRIPT_SEQ`). `earlier(start)` gives the cursor of the page before, called
   * only when the messages before index `start` did not fit.
   */
  adapterPage(
    sessionID: string,
    messages: readonly unknown[],
    earlier: (start: number) => string | undefined
  ): AgentStreamHistoryPage {
    const entries: (RingEntry | undefined)[] = [];
    let newest: number | undefined;
    for (const raw of messages) {
      const read = readMessage(raw, newest === undefined ? 0 : newest + 1);
      const message =
        read === null
          ? null
          : {
              ...read,
              timestamp:
                newest === undefined ? read.timestamp : Math.max(read.timestamp, newest + 1),
            };
      const key = message === null ? null : keyFor(message);
      if (message === null || key === null) {
        entries.push(undefined);
        continue;
      }
      newest = message.timestamp;
      entries.push({
        at: message.timestamp,
        committed: true,
        dispatchMessageId: undefined,
        key,
        message,
        seq: AGENT_STREAM_TRANSCRIPT_SEQ,
        streaming: false,
        written: true,
      });
    }
    const frames: AgentStreamFrame[] = [];
    let bytes = JSON_ARRAY_BYTES;
    let start = entries.length;
    for (let index = entries.length - 1; index >= 0; index -= 1) {
      if (frames.length >= AGENT_STREAM_LIMITS.historyMessages) break;
      const entry = entries[index];
      const built =
        entry === undefined
          ? undefined
          : frameFor(entry, undefined, undefined, false, this.#describer);
      if (built !== undefined) {
        // A row whose frame alone passes a page is clipped to one, as a page of the session's own
        // rows clips it, and one that cannot be is stepped past: the page before starts below
        // it, so no cursor names this same row again.
        const { bytes: size, frame } = fitHistoryFrame(built);
        if (size <= MAX_HISTORY_FRAME_BYTES) {
          const cost = size + (frames.length > 0 ? 1 : 0);
          if (bytes + cost > AGENT_STREAM_LIMITS.historyBytes) break;
          bytes += cost;
          frames.push(frame);
        }
      }
      start = index;
    }
    frames.reverse();
    const cursor = start > 0 ? earlier(start) : undefined;
    return {
      frames,
      kind: "history",
      session_id: sessionID,
      v: AGENT_STREAM_PROTOCOL,
      ...(cursor === undefined ? {} : { earlier: cursor }),
    };
  }

  /** The answer to a history request: a piece of an image the adapter listed
   *  (`AgentStreamHostImage`), a page the adapter answers for a cursor it minted (`mintCursor`),
   *  else the conversation's older turns (`history`). */
  async answerHistory(
    sessionID: string,
    before: string
  ): Promise<AgentStreamHistoryPage | AgentStreamImagePiece | undefined> {
    const image = readImageCursor(this.#adapterSecret, before);
    if (image !== undefined) return this.#imagePiece(sessionID, image.locator, image.offset);
    const minted = readAdapterCursor(this.#adapterSecret, before);
    if (minted === undefined) return this.history(sessionID, before);
    if (!this.watched) return undefined;
    const answer = await this.#deps.answerCursor?.(sessionID, minted);
    return this.watched ? answer : undefined;
  }

  /** The piece at `offset` of the image the adapter names `locator`, read again now, with the
   *  cursor of the next piece. An image of no bytes answers one empty piece. */
  async #imagePiece(
    sessionID: string,
    locator: string,
    offset: number
  ): Promise<AgentStreamImagePiece | undefined> {
    if (!this.watched) return undefined;
    const data = await this.#deps.imageData?.(sessionID, locator);
    if (data === undefined || !this.watched || (offset > 0 && offset >= data.length)) {
      return undefined;
    }
    const following = offset + IMAGE_PIECE_CHARS;
    const next =
      following < data.length ? imageCursor(this.#adapterSecret, locator, following) : undefined;
    if (following < data.length && next === undefined) return undefined;
    return {
      frames: [],
      image: { data: data.slice(offset, following), ...(next === undefined ? {} : { next }) },
      kind: "history",
      session_id: sessionID,
      v: AGENT_STREAM_PROTOCOL,
    };
  }

  /** Read older turns for an attached viewer. A probe checks support without reading the source. */
  async history(sessionID: string, before: string): Promise<AgentStreamHistoryPage | undefined> {
    const history = this.#attachedHistory(agentStreamFramesSubject(sessionID));
    if (!this.watched || history === undefined) return undefined;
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
      Promise.resolve(
        frameFor(entry, this.#cleared, undefined, true, this.#describer, this.#endedUnanswered)
      )
    );
  }

  /** The ring's messages, then the transcript's others, each at the place live or a restore gave
   *  it: the transcript is read in the order the session wrote it, its order started again at the
   *  row this publisher's own order began at (`#placed`'s `restartAt`). */
  *#historyCandidates<M>(
    messages: Iterable<M>,
    positionOf?: (message: M) => { readonly at: number } | undefined
  ): Iterable<RingEntry | TranscriptEntry<M>> {
    // The ring wins even when the source contains a pruned copy of the same entry.
    yield* this.#history.values();
    const order = new ConversationOrder();
    const restartAt = this.#order.first;
    for (const entry of this.#placed(
      messages,
      order,
      Number.POSITIVE_INFINITY,
      restartAt,
      positionOf
    )) {
      if (!this.#history.has(entry.key)) yield entry;
    }
  }

  #transcriptPage<M, Body>(
    history: AttachedHistory,
    boundary: HistoryBoundary,
    transcript: AgentStreamHistoryRead<M, Body>
  ): Promise<AgentStreamHistoryPage | undefined> | undefined {
    // A result outside the ring answers a call too, so every candidate's slot is noted.
    const answered = new Set<string>();
    const noted = function* (entries: Iterable<RingEntry | TranscriptEntry<M>>) {
      for (const entry of entries) {
        if (entry.key.startsWith("t:")) answered.add(entry.key);
        yield entry;
      }
    };
    const selection = selectHistoryPage(
      noted(this.#historyCandidates(transcript.messages, transcript.positionOf)),
      boundary
    );
    if (selection === undefined) return undefined;
    const unanswered = (toolCallId: string) =>
      this.#turnEndedCalls.has(toolCallId) && !answered.has(`t:${toolCallId}`);
    return transcript.withMessageBodies((materialize) =>
      buildHistoryPage(history.sessionID, history.secret, selection, (entry) => {
        if (!("raw" in entry)) {
          return Promise.resolve(
            frameFor(entry, this.#cleared, undefined, true, this.#describer, unanswered)
          );
        }
        return materialize(entry.raw).then((body) => {
          const message = readMessage(body, entry.at);
          if (message === null || this.#attachedHistory() !== history || !this.watched) {
            return undefined;
          }
          return frameFor(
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
            this.#describer,
            unanswered
          );
        });
      })
    );
  }
}
