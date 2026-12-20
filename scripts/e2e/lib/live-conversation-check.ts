import { existsSync } from "node:fs";
import {
  AGENT_STREAM_SOURCE_HEADING_SUFFIX,
  type AgentStreamToolKind,
  agentStreamCardOrigin,
  isAgentStreamEventId,
  isAgentStreamPiCardId,
  PICTURE_PLACEHOLDER,
  pictureSyntax,
} from "@legion/contracts";
import { isRenderableFrame } from "../../../packages/dispatch/web/src/features/agent-view/renderable-frame";
import {
  type AttachmentExpectation,
  type AttachmentReceipt,
  containsPrivatePath,
  type ExpectedClaudeAttachment,
  expectedClaudeAttachment,
} from "./live-conversation-attachments";
import type {
  ConversationPage,
  FormQuestion,
  HistoryProbeResponse,
  ReaderPlace,
  Row,
  SendBinding,
  SendOrder,
  SendWatch,
  StoredSend,
  Wire,
} from "./live-conversation-browser";
import {
  blocks,
  digest,
  type Fields,
  fields,
  fixturePng,
  isPiModeKind,
  Journal,
  type PiModeKind,
  piInstructionMarker,
  piLongTail,
  piModePrefixChars,
  piRawMarker,
  readObject,
  render,
  type TranscriptRow,
  text,
  WaitTimeout,
  waitFor,
} from "./live-conversation-runtime";

export type Baseline = "shown" | "missing" | "wrong source" | "withheld" | "wrong order";
type PostModeRequest = {
  request: number;
  modeInputs: number;
  displayMetadataInputs: number;
  bodyMatches: string[];
};
export type HookWitness =
  | {
      kind: "context hook";
      session: string;
      turn: string;
      request: number;
      bodyDigest: string;
    }
  | {
      kind: "native message_end";
      mode: PiModeKind;
      timestamp: number;
      session: string;
      turn: string;
      turnTimestamp: number;
      position: number;
      userPosition: number;
      bodyDigest: string;
      bodyLength: number;
      prefixDigest: string;
    }
  | {
      kind: "post-mode context hook";
      session: string;
      turn: string;
      turnTimestamp: number;
      promptDigest: string;
      requests: PostModeRequest[];
      displayRecordIds: string[];
      modelJournalEntries: number;
    };
type NativeWitness = { kind: "journal"; line: number; id?: string; type: string };
/**
 * A tool call a case names by its tool's name, its `command` argument where it runs a command,
 * and `toolKind`, the kind a plugin of this checkout sends it as, whose words head its card, then
 * `title`, the title its case expects, never one read from a frame. A question names the questions
 * it asks and each one's choices, in their order (`form`), which its frame's form and the form
 * its opened card draws must hold.
 */
type Tool = {
  name: string;
  command?: string;
  id: string;
  toolKind: AgentStreamToolKind;
  title: string;
  form?: readonly FormQuestion[];
} & ({ kind: "call" } | { kind: "result"; output: string });
type QueueWitness = { eventId: string; callId: string; callRow: string; bridgeLogLine: number };
/**
 * A Pi Send pressed while a held Bash call kept the turn running: `get_state` once the session
 * had queued it, and the journal lines that must come in this order.
 */
export type HeldTurnWitness = {
  firstCallId: string;
  steer: string;
  streaming: boolean;
  steering: string[];
  lines: { firstResult: number; steer: number; secondCall: number; send: number; reply: number };
};
export type Check = {
  kind: string;
  operation: string;
  baseline: Baseline;
  select?: (rows: TranscriptRow[]) => TranscriptRow | undefined;
  hook?: (rows: TranscriptRow[]) => Promise<HookWitness | undefined>;
  id?: string | ((row: TranscriptRow) => string);
  baselinePersonId?: (row: TranscriptRow) => string;
  eventBody?: (row: TranscriptRow) => string[] | undefined;
  attachment?: AttachmentExpectation;
  bodyRow?: (row: TranscriptRow, rows: TranscriptRow[]) => TranscriptRow | undefined;
  source?: string;
  piCard?: boolean;
  foldInitially?: boolean;
  foldLong?: boolean;
  marker?: string;
  exactPart?: string;
  personText?: string;
  role?: "assistant" | "user";
  testId?: string;
  tool?: (row: TranscriptRow, rows: TranscriptRow[]) => Tool | undefined;
  dispatch?: StoredSend;
  /** The case is a person's whole input typed or pasted at a Claude Code or Oh My Pi terminal,
   *  `personText`: its own row only, by its id, and its words the person's literal input
   *  (`typedTerminal`). */
  typed?: boolean;
  /**
   * Each row of the transcript that carries the case's delivery, a redelivery among them: each
   * must be drawn by one row, and, for a Send, as the person's own (`carrierProblems`).
   */
  carriers?: (rows: TranscriptRow[]) => TranscriptRow[];
  queue?: QueueWitness;
  heldTurn?: HeldTurnWitness;
  reasoning?: boolean;
  /** Whether the case is a picture: on the head its row must draw the picture's bytes
   *  (`Row.pictures`), since the row's words stand also where every picture draws its failed
   *  state. */
  picture?: boolean;
  nativeOrder?: number;
};

type Selected = {
  row?: TranscriptRow;
  hook?: HookWitness;
  tool?: Tool;
  body?: string[];
  attachment?: ExpectedClaudeAttachment;
  bodyRow?: TranscriptRow;
  carriers?: TranscriptRow[];
  /** For a reply's case that names its row by an id (`Check.id`), the id that gives each other
   *  row of the phase: a row drawn under one is another reply, never the case's. */
  others?: ReadonlySet<string>;
};
type Captured = { messages: Map<string, Fields>; results: Map<string, Fields> };
type Observation = {
  exposed: boolean;
  results: Result[];
  settled: boolean;
  capturedFrames: number;
  /** The ids of the rows the last read found drawn, top to bottom. */
  ids: string[];
  /** Those of `ids` that a frame of this document's replay drew (`replayedRowIds`). */
  replayed: string[];
  /** The journal line of the native row each of `ids` draws, where `checkPhase`'s `journalLine`
   *  knows it (`drawnLines`); empty without one. */
  lines: (number | undefined)[];
  /** Every row the last read found drawn (`PageRecord`). */
  page: PageRecord;
};
/** The size of the replay a document opened on (`replaySize`). */
export type ReplaySize = { frames: number; messages: number; bytes: number };
/** One observation's presses of the thread's "Load earlier turns" (`checkPhase`'s `pages`). */
type EarlierTurns = {
  /** The opening replay before the first press, each case expected absent from it. */
  opening: Observation;
  replay: ReplaySize;
  presses: number;
  /** A page answered with no older page: the presses reached the conversation's start. */
  start: boolean;
  failure?: string;
};

export const DISPATCH_ANSWER = "CONVERSATION-DISPATCH-ANSWER-PRIVATE";
export const DISPATCH_ANSWERS_SOURCE = "Envoy Dispatch answers context";
const excludedMarkers = [
  "CONVERSATION-SHELL-EXCLUDED",
  "CONVERSATION-SYSTEM-PROMPT-ONLY",
  piRawMarker,
  fixturePng,
  "<irc>",
  "<local-command-stdout>",
  "<local-command-stderr>",
  "/conversation-typed ",
  "/conversation-controller-start ",
  "/conversation-claim",
  "/conversation-vibe ",
];
const eventOnlyMarkers = [
  "<dispatch-first-skill>",
  DISPATCH_ANSWER,
  "CONVERSATION-CTX-HIDDEN",
  "CONVERSATION-CTX-VISIBLE",
  "CONVERSATION-CTX-ENVOY-HIDDEN",
  "CONVERSATION-CTX-NOTE",
  "CONVERSATION-CTX-FILE",
  "CONVERSATION-DEVELOPER-PRIVATE",
  "CONVERSATION-LEGACY-HOOK-PRIVATE",
  "CONVERSATION-CLAUDE-HOOK-PRIVATE",
  "CONVERSATION-CLAUDE-PLUGIN-NOTE",
  "CONVERSATION-CLAUDE-SKILL-PRIVATE",
  "CONVERSATION-PYTHON-PRIVATE",
];
const taskBookkeeping = ["<task-id>", "<tool-use-id>", "<output-file>"];
const eventRow = "agent-message-event";
const personRow = "agent-message-user";

const LEGACY_TASK = "<task-notification>";
const normalize = (value: string) => value.replace(/\s+/g, " ").trim();
/** What this checkout's web calls each kind of tool call in the call's header (`KIND_WORDS` in
 *  `packages/dispatch/web/src/features/agent-view/parts/tool-parts.tsx`). */
const KIND_WORDS: Readonly<Record<AgentStreamToolKind, string>> = {
  edit: "Edit",
  execute: "Run",
  fetch: "Fetch",
  other: "Tool",
  plan: "To-do list",
  question: "Question from the agent",
  read: "Read",
  search: "Search",
  subagent: "Subagents",
};
const asText = (parts: Fields[]) =>
  parts.filter((part) => part.type === "text").map((part) => text(part.text));

export type LiteralInput = {
  body: string;
  nativeId?: string;
  uuid?: string;
  dispatchMessageId?: string;
};

/**
 * Remove only the declared literal body of its own identified input, once. All other text,
 * including another row with identical tags, remains subject to the fixture exposure guard.
 * Frames require byte-exact words; only DOM whitespace is normalized. A stored Dispatch message the
 * observation names decides which input it is, whatever its native id: a frame or a drawn row
 * names one in `dispatchMessageId` (a row's `data-dispatch-turn`), and a row without one names it
 * where its own id is that message's key, `dispatch:<id>`, as a stored Send's row is after a
 * reload. A frame's own id never names one: the view draws a raw id of that form under another key.
 */
export function literalTagsExposed(
  inputs: readonly LiteralInput[],
  observation: {
    id: string;
    value: string;
    dispatchMessageId?: string;
    body?: string;
    dom?: boolean;
  }
): boolean {
  const { id, value, body, dom } = observation;
  const dispatchMessageId =
    observation.dispatchMessageId ??
    (dom && id.startsWith("dispatch:") ? id.slice("dispatch:".length) : undefined);
  let remaining = value;
  for (const input of inputs) {
    const own =
      dispatchMessageId === undefined
        ? (input.nativeId !== undefined && input.nativeId === id) ||
          (input.uuid !== undefined && (input.uuid === id || id.endsWith(`:${input.uuid}`)))
        : input.dispatchMessageId === dispatchMessageId;
    if (!own) continue;
    if (dom) {
      if (normalize(value) === normalize(input.body)) remaining = "";
    } else if (body === input.body) {
      remaining = value.replace(JSON.stringify(input.body).slice(1, -1), "");
    }
    break;
  }
  return excludedMarkers.some((marker) => remaining.includes(marker));
}

/**
 * The words of a person's message a frame carries, which `literalTagsExposed` removes from it: a
 * card that delivers a Dispatch message names its `sender`, and holds the heading
 * `Envoy message from <sender>:` as its first text part and the message's words as its second; any
 * other frame holds them as its one text part.
 */
export function frameBody(message: Fields): string | undefined {
  const parts = blocks(message.parts);
  if (typeof message.sender === "string") {
    const [heading, body] = parts;
    const own = `${agentStreamCardOrigin(message.sender)}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`;
    return heading?.type === "text" && heading.text === own && body?.type === "text"
      ? text(body.text)
      : undefined;
  }
  return parts.length === 1 && parts[0]?.type === "text" ? text(parts[0].text) : undefined;
}

// A Send made from this view keeps its local key and names its Dispatch message in
// `data-dispatch-turn`.
const dispatchKey = (row: Row) => row.dispatchTurn ?? row.id;

/** Whether a drawn row's key is a Send's: its stored Dispatch message's (`dispatch:<id>`) or, until
 *  Dispatch stores it, the view's own (`send:<id>`). */
const isSendKey = (key: string) => key.startsWith("dispatch:") || key.startsWith("send:");

/**
 * The ids of the rows of `rows` that a frame of the replay in `wires` drew: a row keyed by the
 * frame's message, or by the stored Dispatch message that message takes over (`dispatch:<id>`).
 * Dispatch draws its own copy of each stored Send whether or not the replay holds the session's
 * row of it, so a copy no replayed frame takes over is no row of the replay; the pages place it.
 */
export function replayedRowIds(rows: readonly Row[], wires: readonly Wire[]): string[] {
  const replayed = new Set<string>();
  for (const { frame, mode } of wires) {
    if (mode !== "replay" || frame.kind !== "message") continue;
    const message = fields(frame.message);
    const id = text(message.id);
    const stored = text(message.dispatchMessageId);
    if (id !== "") replayed.add(id);
    if (stored !== "") replayed.add(`dispatch:${stored}`);
  }
  return rows.flatMap((row) =>
    replayed.has(row.id) || replayed.has(dispatchKey(row)) ? [row.id] : []
  );
}

/**
 * The cases a settled observation drew below the first row the opening replay drew, by each case's
 * place in it (`shown`, -1 where it drew none): `settled` holds that observation's row ids and
 * `replayed` the opening's replayed rows (`replayedRowIds`). A row a history page drew is older
 * than every row of the replay, so it stands above all of them.
 */
export function drawnBelowReplay(
  replayed: readonly string[],
  settled: readonly string[],
  shown: readonly number[]
): Set<number> {
  const opening = new Set(replayed);
  const top = settled.findIndex((id) => opening.has(id));
  return new Set(
    shown.flatMap((place, index) => (place >= 0 && top >= 0 && place > top ? [index] : []))
  );
}

/** A case's native journal line, and where an observation drew the case (`Result.index`). */
type Placed = { line: number; index: number; shown: number };

/**
 * Transcript order: each pair of cases an observation drew in another order than the journal's,
 * `current` drawn at or above `previous`, whose native row the journal wrote on an earlier line, or
 * on the same line as an earlier item: one row of a bundled entry draws each of its items, and a
 * case's frame id ends in its item's place in it (`<entry>:<n>`). Two cases of one line that do not
 * both name an item of it have no order between them. Tool results are nested in the earlier
 * call's card, not placed at the later journal line, and a Pi mode's `message_end` row can be
 * written before its host predecessor (`Check.nativeOrder`), so neither takes a place.
 */
export function journalOrderInversions(
  selected: readonly (Pick<Selected, "row" | "hook" | "tool"> & { id?: string })[],
  observed: readonly Pick<Result, "index">[]
): { previous: Placed; current: Placed }[] {
  const inOrder = selected
    .flatMap(({ row, hook, tool, id }, index): (Placed & { item?: number })[] => {
      const shown = observed[index]?.index ?? -1;
      const item = /:(\d+)$/.exec(id ?? "")?.[1];
      return row && hook?.kind !== "native message_end" && tool?.kind !== "result" && shown >= 0
        ? [{ line: row.line, item: item === undefined ? undefined : Number(item), index, shown }]
        : [];
    })
    .sort((a, b) => a.line - b.line || (a.item ?? -1) - (b.item ?? -1));
  return inOrder.flatMap((current, later) =>
    inOrder.slice(0, later).flatMap((previous) => {
      const before =
        previous.line < current.line ||
        (previous.item !== undefined && current.item !== undefined && previous.item < current.item);
      return before && previous.shown >= current.shown ? [{ previous, current }] : [];
    })
  );
}

/**
 * The journal line of the native row each of `rows` draws, where `lineOf` knows it: its own
 * message frame's, or, for a row keyed by a stored Dispatch message (`dispatch:<id>`), that of the
 * frame that takes the message over. A tool result is drawn in its call's card, so that card's row
 * stands at the call's line, not the result's.
 */
export function drawnLines(
  rows: readonly Row[],
  messages: ReadonlyMap<string, Fields>,
  lineOf: (frameId: string) => number | undefined
): (number | undefined)[] {
  const takers = new Map<string, string>();
  for (const [id, frame] of messages) {
    const stored = text(fields(frame.message).dispatchMessageId);
    if (stored !== "" && !takers.has(`dispatch:${stored}`)) takers.set(`dispatch:${stored}`, id);
  }
  return rows.map((row) => {
    const id = messages.has(row.id) ? row.id : takers.get(dispatchKey(row));
    return id === undefined ? undefined : lineOf(id);
  });
}

/**
 * Each case of `placed` an observation drew out of its place among all of its rows, `ids` top to
 * bottom, `lines` the journal line of each one's native row (`drawnLines`): above a row the
 * journal wrote before the case's own, or below one it wrote after, named by `against`. A case
 * whose own drawn row the journal does not place at the case's line has no `against`.
 */
export function misplacedAmongRows(
  placed: readonly Placed[],
  ids: readonly string[],
  lines: readonly (number | undefined)[]
): { index: number; against?: string }[] {
  return placed.flatMap(({ line, index, shown }): { index: number; against?: string }[] => {
    if (lines[shown] !== line) return [{ index }];
    const wrong = lines.findIndex(
      (other, place) =>
        other !== undefined && other !== line && (other < line ? place > shown : place < shown)
    );
    return wrong < 0 ? [] : [{ index, against: ids[wrong] }];
  });
}

/** A row of one observation, by its name, and every index the observation draws it at. */
type DrawnAt = readonly [name: string, at: readonly number[]];

/**
 * Where a Send stands in one observation against the row that took it: `send` is its index (-1
 * where it is not drawn), `earlier` the rows the session wrote before its take and `later` those
 * it wrote after. Answers the earlier rows drawn below the Send and the later rows drawn above it,
 * by name; a row not drawn stands on neither side. A Send drawn at its stored time, not where the
 * session took it, stands above the rows written between its press and its take (`aboveEarlier`),
 * and one that waits again stands below every later row (`belowLater`).
 */
export function takePlaceInversions(
  send: number,
  earlier: readonly DrawnAt[],
  later: readonly DrawnAt[]
): { aboveEarlier: string[]; belowLater: string[] } {
  const aboveEarlier: string[] = [];
  const belowLater: string[] = [];
  if (send < 0) return { aboveEarlier, belowLater };
  for (const [name, at] of earlier) {
    if (at.some((index) => index > send)) aboveEarlier.push(name);
  }
  for (const [name, at] of later) {
    if (at.some((index) => index >= 0 && index < send)) belowLater.push(name);
  }
  return { aboveEarlier, belowLater };
}

function currentFrames(wires: Wire[], mode: "frame" | "replay", liveReplay = false): Captured {
  // Keep final snapshots, including malformed ones: newer output cannot be excused by an
  // earlier, valid frame for the same ID. Never compare the transport sequence across reloads.
  // A history page the thread read belongs to either observation, and with `liveReplay` so does
  // a replay the live document asked for.
  const messages = new Map<string, Fields>();
  const results = new Map<string, Fields>();
  for (const { frame, mode: actual } of wires) {
    if (actual !== mode && actual !== "page" && !(liveReplay && actual === "replay")) continue;
    const map = frame.kind === "message" ? messages : frame.kind === "tool-result" ? results : null;
    if (map === null) continue;
    const id = text(
      frame.kind === "message" ? fields(frame.message).id : fields(frame.result).toolCallId
    );
    const before = map.get(id);
    if (!before || Number(frame.seq) >= Number(before.seq)) map.set(id, frame);
  }
  return { messages, results };
}

/** A person's whole input typed or pasted at a terminal: the selected row is a Claude Code or Oh
 *  My Pi terminal's row of it, which its case declares (`Check.typed`), or Codex's own
 *  UserMessage, on which Codex recorded the terminal's client id. A queued Dispatch Send also has
 *  a client id, but it is judged by its Dispatch message instead. */
function typedTerminal(check: Check, row: TranscriptRow | undefined): boolean {
  const item = fields(fields(row?.payload).item);
  return (
    check.dispatch === undefined &&
    check.personText !== undefined &&
    (check.typed === true || (item.type === "UserMessage" && text(item.client_id) !== ""))
  );
}

/**
 * Whether the web under test draws a case with a source as an event row naming that source. A web
 * with event rows draws so every event a head plugin sends and, of an old plugin's rows, only an
 * Oh My Pi Envoy card, whose id names it a card whatever plugin sent it. A web older than event
 * rows (`olderWeb`, `--older-dispatch`) draws each as the person's row, its source heading first.
 */
function drawnAsEvent(check: Check, baseline: boolean, olderWeb: boolean): boolean {
  return check.source !== undefined && !olderWeb && (!baseline || check.piCard === true);
}

/** A drawn row's first line of words. */
function firstLine(row: Row): string {
  const words = (row.text.find((part) => part.trim() !== "") ?? "").trimStart();
  const end = words.indexOf("\n");
  return normalize(end < 0 ? words : words.slice(0, end));
}

/**
 * Why the rows the thread draws of a case's carriers (`carriers`, `Check.carriers`) fail the case.
 * The thread draws a transcript row under its uuid (`u:<uuid>`, or `e:<uuid>` as an event), and a
 * Send's own row, under the view's key or `dispatch:<id>`, can draw only the first carrier whose
 * frame names the Send's stored message, where that carrier has no row of its own. Each carrier
 * must be drawn by one row, and for a Send (`dispatch`) as the person's own and never beside
 * Dispatch's own copy of the Send, a row of the Send that no carrier's frame took over. Any other
 * row `assess` takes for the case (`matched`, indexes into `rows`) draws it twice too.
 */
function carrierProblems(
  carriers: readonly TranscriptRow[],
  rows: readonly Row[],
  frames: Captured,
  dispatch: StoredSend | undefined,
  matched: readonly number[]
): string[] {
  const what = dispatch === undefined ? "the delivery" : "the Send";
  const uuids = carriers.flatMap((carrier) => (text(carrier.uuid) ? [text(carrier.uuid)] : []));
  const drawsCarrier = (shown: Row) => uuids.some((uuid) => shown.id.endsWith(`:${uuid}`));
  const sendRows =
    dispatch === undefined
      ? []
      : rows.filter(
          (shown) => dispatchKey(shown) === `dispatch:${dispatch.id}` && !drawsCarrier(shown)
        );
  const first = uuids.find(
    (uuid) =>
      dispatch !== undefined &&
      [...frames.messages.values()].some(({ message }) => {
        const sent = fields(message);
        return text(sent.id).endsWith(`:${uuid}`) && sent.dispatchMessageId === dispatch.id;
      })
  );
  let taken = false;
  const drawn = uuids.map((uuid) => {
    const own = rows.filter((shown) => shown.id.endsWith(`:${uuid}`));
    if (own.length > 0 || uuid !== first || sendRows.length === 0) return { uuid, own };
    taken = true;
    return { uuid, own: sendRows };
  });
  const copies = taken ? [] : sendRows;
  const ids = (shown: readonly Row[]) => shown.map(({ id }) => id).join(", ");
  const failures: string[] = [];
  for (const { uuid, own } of drawn) {
    if (own.length === 0) {
      failures.push(`a transcript row that carries ${what} is not drawn: ${uuid}`);
      continue;
    }
    if (own.length > 1) {
      failures.push(`a transcript row that carries ${what} is drawn twice: ${uuid} (${ids(own)})`);
    }
    if (copies.length > 0) {
      failures.push(
        `a transcript row that carries ${what} is drawn beside Dispatch's own copy: ${uuid} (${ids(copies)})`
      );
    }
    const otherwise =
      dispatch === undefined ? [] : own.filter((shown) => shown.testId !== personRow);
    if (otherwise.length > 0) {
      failures.push(
        `a row that carries the Send is not drawn as the person's own: ${ids(otherwise)}`
      );
    }
  }
  const ofCarriers = new Set([...drawn.flatMap(({ own }) => own), ...copies]);
  const extra = matched.flatMap((at) => {
    const shown = rows[at];
    return shown && !ofCarriers.has(shown) ? [shown] : [];
  });
  if (extra.length > 0) {
    failures.push(`${what} is also drawn as ${ids(extra)}, which no row that carries it draws`);
  }
  return failures;
}

export function assess(
  check: Check,
  selected: Selected,
  rows: Row[],
  frames: Captured,
  expected: Baseline,
  modeIds: ReadonlySet<string>,
  baseline: boolean,
  olderWeb: boolean,
  compactions: ReadonlySet<string> = new Set()
): Result {
  const { row, hook, tool, body } = selected;
  if (!row && !hook) {
    return { count: 0, index: -1, source: false, wireKeys: [], transport: false, rows: [] };
  }
  const nativeId = typeof check.id === "string" ? check.id : row && check.id?.(row);
  const baselinePersonId = expected === "wrong source" ? check.baselinePersonId : undefined;
  const event = check.source !== undefined;
  const styledEvent = drawnAsEvent(check, baseline, olderWeb);
  // A head plugin's event on a web older than event rows: the person's row, drawn from the exact
  // frame, its source heading first. An old plugin's event stays its baseline's row.
  const legacyEvent = event && olderWeb && !baseline;
  const uuid = text(row?.uuid);
  const dispatch = check.dispatch;
  const typed = typedTerminal(check, row);
  const marker = check.marker;
  // On head, two native rows can legitimately have the same text (for example, a style reminder).
  // The baseline's negative control also looks for the words under an unrelated identity.
  const attachmentWords =
    expected === "missing" && check.attachment?.version !== undefined
      ? check.attachment.first
      : undefined;
  const matchesMarker = (part: string): boolean =>
    marker !== undefined && (check.exactPart === marker ? part === marker : part.includes(marker));
  // A row of the case's words under another reply's id is that reply; an omission guard still
  // counts every row of them.
  const others = expected === "missing" || expected === "withheld" ? undefined : selected.others;
  const label = check.source === undefined ? undefined : `${check.source}:`;
  const modeEnd = hook?.kind === "native message_end" ? hook : undefined;
  // The head's web draws a message's pictures in place of the `[image]` part its publisher writes
  // for older viewers (`toThreadMessages`); an older web keeps that part among the row's words,
  // and so does any web for a baseline's older plugins, which send no picture.
  const picturesDrawn = !baseline && !olderWeb;
  const drawnPart = (part: string) => !picturesDrawn || part !== PICTURE_PLACEHOLDER;
  // A compaction's summary can quote any earlier row's words, and its row is no case's but its own:
  // a head plugin's frame names its kind, and an older plugin's row is the one `main` drew as its
  // compaction case's own (`mainCompactions`), or, in the run that records `main`'s drawing, the
  // compaction case's own row whose frame names a compaction's heading (`frameCompactions`).
  const summaries = new Set(
    [
      ...[...frames.messages.values()].flatMap(({ message: value }) => {
        const message = fields(value);
        return message.eventKind === "compaction" ? [text(message.id)] : [];
      }),
      ...compactions,
    ].filter((id) => id !== nativeId)
  );
  // Still refuse the old generic heading in the baseline, even under a different row ID.
  const oldAttachmentLabel =
    baseline && check.attachment?.version !== undefined
      ? `Claude Code ${check.attachment.kind}:`
      : undefined;
  const matchesMissingSource = (value: unknown): boolean =>
    !modeEnd &&
    expected === "missing" &&
    label !== undefined &&
    (value === label || (oldAttachmentLabel !== undefined && value === oldAttachmentLabel));
  const modeHeading = modeEnd ? `${label}\n\n` : "";
  const matchesModeBody = (value: string | null | undefined): boolean =>
    modeEnd !== undefined &&
    typeof value === "string" &&
    value.length >= piModePrefixChars &&
    digest(value.slice(0, piModePrefixChars)) === modeEnd.prefixDigest;
  const matches = [...frames.messages.values()].filter(({ message: value }) => {
    const message = fields(value);
    if (summaries.has(text(message.id))) return false;
    const parts = blocks(message.parts);
    if (tool) {
      return parts.some((part) => part.type === "tool-call" && part.toolCallId === tool.id);
    }
    const nativeMatch =
      (nativeId !== undefined && message.id === nativeId) ||
      (row && baselinePersonId && message.id === baselinePersonId(row)) ||
      // Where the row is expected missing, any frame of it counts, whatever sender it names.
      ((event || expected === "missing") && uuid !== "" && text(message.id).endsWith(`:${uuid}`));
    // A typed terminal input is its own native row only: equal words elsewhere are another input.
    if (typed) return nativeMatch;
    if (
      nativeMatch ||
      matchesMissingSource(parts[0]?.text) ||
      (attachmentWords !== undefined &&
        message.role === "user" &&
        asText(parts).some((part) => part.includes(attachmentWords))) ||
      (dispatch &&
        (message.dispatchMessageId === dispatch.id ||
          // A known Send is joined by its Dispatch message alone: equal words in another row are
          // another input. Only an omission guard still counts any row of its words, since the
          // control must see the Send wherever the view drew it, tagged or not.
          (expected === "missing" &&
            message.role === "user" &&
            parts.some((part) => part.type === "text" && part.text === dispatch.body))))
    ) {
      return true;
    }
    if (modeEnd && !modeIds.has(text(message.id))) {
      return parts.some((part) => {
        if (part.type !== "text") return false;
        const body = text(part.text);
        return matchesModeBody(
          body.startsWith(modeHeading) ? body.slice(modeHeading.length) : body
        );
      });
    }
    return (
      message.role === check.role &&
      // A separate runtime event can quote the input, such as a file mention or an answer context.
      (event || !isAgentStreamEventId(text(message.id))) &&
      others?.has(text(message.id)) !== true &&
      asText(parts).some(matchesMarker)
    );
  });
  const ids = new Set(matches.map(({ message }) => text(fields(message).id)));
  const wire = matches[0];
  const message = fields(wire?.message);
  const parts = blocks(message.parts);
  const wireText = asText(parts);
  const callParts = parts.filter((part) => part.type === "tool-call");
  const slot = tool ? callParts.findIndex((part) => part.toolCallId === tool.id) : -1;
  const call = callParts[slot];
  const resultFrame = tool?.kind === "result" ? frames.results.get(tool.id) : undefined;
  const result = fields(resultFrame?.result);
  const taken =
    dispatch !== undefined &&
    matches.some(({ message }) => fields(message).dispatchMessageId === dispatch.id);
  const matchesDom = rows.flatMap((shown, index) => {
    if (ids.has(shown.id) || (nativeId !== undefined && shown.id === nativeId)) return [index];
    if (summaries.has(shown.id)) return [];
    // The page draws Dispatch's own copy of a stored Send whatever the session does, so where the
    // session's row of it is expected missing, that copy is not counted, and where it must be
    // absent (`withheld`), as before any press of "Load earlier turns", it is counted only once a
    // frame of the session's row takes it over (`replayedRowIds`).
    if (dispatch && dispatchKey(shown) === `dispatch:${dispatch.id}`) {
      if (expected === "withheld") return taken ? [index] : [];
      if (expected !== "missing") return [index];
    }
    if (typed) return [];
    if (
      attachmentWords !== undefined &&
      (shown.testId === eventRow ||
        shown.testId === personRow ||
        shown.testId === "agent-message-other") &&
      [shown.event.body, ...shown.text].some((part) => part?.includes(attachmentWords))
    ) {
      return [index];
    }
    if (
      modeEnd &&
      !modeIds.has(shown.id) &&
      (matchesModeBody(shown.event.body) || shown.text.some(matchesModeBody))
    ) {
      return [index];
    }
    if (
      matchesMissingSource(shown.event.source) ||
      matchesMissingSource(normalize(shown.text[0] ?? ""))
    ) {
      return [index];
    }
    // A separate runtime event can quote the input, as for its frame above; an older web draws
    // that event as a person's row too, under its own `e:` id.
    const separateEvent = !event && isAgentStreamEventId(shown.id);
    if (
      (marker !== undefined &&
        others?.has(shown.id) !== true &&
        ((shown.testId === check.testId && !separateEvent && shown.text.some(matchesMarker)) ||
          (event && shown.event.body?.includes(marker)))) ||
      (dispatch !== undefined && expected === "missing" && shown.event.body === dispatch.body)
    ) {
      return [index];
    }
    return [];
  });
  const index = matchesDom[0] ?? -1;
  const carried = selected.carriers?.length
    ? carrierProblems(selected.carriers, rows, frames, dispatch, matchesDom)
    : undefined;
  const dom = rows[index];
  const domText = dom?.text.map(normalize) ?? [];
  const first = wireText[0];
  const displayBody = body?.join("\n") || null;
  const preview = dom?.foldedBody;
  const openedFromFolded =
    dom?.event.expanded === "true" &&
    preview !== undefined &&
    preview.endsWith("…") &&
    preview.length > 1 &&
    displayBody !== null &&
    preview.length < displayBody.length &&
    displayBody.startsWith(preview.slice(0, -1)) &&
    !preview.includes(piLongTail);
  // Whether the frame is the event's exact frame: its source heading, then its body, or a Pi
  // Envoy card's single part. Only the branches of a row drawn from an event read it.
  const isEventFrame = (): boolean => {
    if (message.role !== "user" || message.id !== nativeId) return false;
    if (label === undefined || body === undefined) return false;
    const wanted = check.piCard ? [`${label}\n\n${displayBody ?? ""}`] : [label, ...body];
    return (
      parts.length === wanted.length &&
      parts.every((part, index) => part.type === "text" && part.text === wanted[index])
    );
  };
  let source = false;
  if (
    dom &&
    !dom.pending &&
    wire &&
    isRenderableFrame(wire) &&
    wire.kind === "message" &&
    wire.message.streaming !== true &&
    dom.testId === (styledEvent ? eventRow : check.testId)
  ) {
    if (tool) {
      // Join by the exact wire turn and its tool-part slot, and check that the card at that slot
      // renders that call's name, command and result. A plugin of this checkout sends the call as
      // the case's kind, with the title the session's record gives it, and this checkout's card
      // names the call and heads it with that kind's words and then that title. A baseline runs
      // an older release's plugins, which send no kind and no title, so the card heads the call
      // with its tool's name. `main`'s older card names no call and names its tool, and passes
      // only on a run whose web may be that old: an older Dispatch's, or a baseline's, which is
      // `main`'s unless the run names another.
      const card = dom.tools[slot];
      const args = text(call?.argsText);
      const title = normalize(tool.title);
      const sent =
        baseline ||
        (call?.kind === tool.toolKind && title !== "" && normalize(text(call?.title)) === title);
      const named =
        card?.callId === null
          ? (olderWeb || baseline) && card.name === tool.name
          : card?.callId === tool.id &&
            (baseline
              ? card.name === tool.name
              : card.name === KIND_WORDS[tool.toolKind] && normalize(card.title) === title);
      const view = fields(call?.view);
      const formWords = (form: readonly FormQuestion[]) =>
        JSON.stringify(form.map(({ question, choices }) => [question, ...choices].map(normalize)));
      const asked = [fields(view.question), ...blocks(view.more)].map((question) => ({
        question: text(question.question),
        choices: Array.isArray(question.choices) ? question.choices.map(text) : [],
      }));
      source =
        ids.has(dom.id) &&
        dom.model !== "" &&
        dom.model === message.model &&
        callParts.filter((part) => part.toolCallId === tool.id).length === 1 &&
        call?.toolName === tool.name &&
        (tool.command === undefined || readObject(args).command === tool.command) &&
        // An older web draws no question card, only the call's generic box, so there the form is
        // judged in the frame the head's plugin sent.
        (tool.form === undefined ||
          baseline ||
          (view.kind === "question" &&
            formWords(asked) === formWords(tool.form) &&
            (olderWeb || (card !== undefined && formWords(card.form) === formWords(tool.form))))) &&
        card !== undefined &&
        sent &&
        named &&
        normalize(card.args) === normalize(args) &&
        (tool.kind === "call" ||
          (isRenderableFrame(resultFrame) &&
            normalize(tool.output) !== "" &&
            normalize(text(result.output)) === normalize(tool.output) &&
            normalize(card.output) === normalize(tool.output)));
    } else if (styledEvent) {
      source =
        isEventFrame() &&
        ids.has(dom.id) &&
        dom.event.source === label &&
        dom.event.body === displayBody &&
        (check.foldInitially !== true || openedFromFolded) &&
        (check.foldLong !== true ||
          (displayBody !== null &&
            displayBody.length > 16000 &&
            displayBody.endsWith(piLongTail) &&
            openedFromFolded));
    } else if (legacyEvent) {
      // That web renders the row's words as markdown, so they are not the frame's raw words: the
      // exact frame holds every word, and the row, drawn under the frame's own id, starts with
      // the frame's source heading.
      source = isEventFrame() && dom.id === nativeId && firstLine(dom) === label;
    } else if (baselinePersonId && row) {
      // The person's row of the case's words: a text part for each line of the body, as main's
      // publisher sends a person's text and the `[image]` a picture becomes.
      const said = body?.join("\n");
      source =
        message.role === "user" &&
        message.dispatchMessageId === undefined &&
        message.id === baselinePersonId(row) &&
        dom.id === message.id &&
        parts.length > 0 &&
        parts.every((part) => part.type === "text") &&
        said !== undefined &&
        wireText.join("\n") === said &&
        domText.join(" ") === normalize(check.personText ?? said);
    } else if (expected === "wrong source") {
      const actualFirst = parts[0]?.type === "text" ? first : undefined;
      source =
        message.role === "user" &&
        ids.has(dom.id) &&
        text(message.id).startsWith("u") &&
        text(actualFirst).startsWith(LEGACY_TASK) &&
        actualFirst === fields(row?.message).content &&
        domText[0] === normalize(text(actualFirst));
    } else if (dispatch) {
      // The session's row of the Send carries the stored body as its one text part, or, where the
      // case reads the row's own parts (`body`), those: a picture Send's text, then the `[image]`
      // its image block became. The row draws a picture's line as the picture, with no words, and
      // that `[image]` as words only where the web does not draw the picture in its place.
      const said = body ?? [dispatch.body];
      source =
        message.role === "user" &&
        message.dispatchMessageId === dispatch.id &&
        (nativeId === undefined || message.id === nativeId) &&
        parts.length === said.length &&
        parts.every((part, at) => part.type === "text" && part.text === said[at]) &&
        dispatchKey(dom) === `dispatch:${dispatch.id}` &&
        normalize(domText.join(" ")) ===
          normalize(
            said
              .filter(drawnPart)
              .map((words) => words.replace(pictureSyntax(), ""))
              .join(" ")
          );
    } else {
      source =
        ids.has(dom.id) &&
        (nativeId === undefined ||
          message.id === nativeId ||
          (baseline && event && uuid !== "" && text(message.id).endsWith(`:${uuid}`))) &&
        message.role === check.role &&
        marker !== undefined &&
        wireText.some((part) => part.includes(marker)) &&
        domText.some((part) => part.includes(normalize(marker))) &&
        (check.exactPart === undefined ||
          (wireText.includes(check.exactPart) &&
            domText.includes(normalize(check.exactPart)) === drawnPart(check.exactPart))) &&
        (check.personText === undefined ||
          (parts.length === 1 &&
            first === check.personText &&
            domText.join(" ") === normalize(check.personText))) &&
        (check.role !== "assistant" ||
          (dom.model !== "" &&
            dom.model === message.model &&
            (check.reasoning !== true ||
              (dom.reasoning.some((part) => part.trim() !== "") &&
                parts.some((part) => part.type === "reasoning" && text(part.text) !== "")))));
    }
  }
  const pictureDrawn =
    check.picture === true && picturesDrawn && dom !== undefined
      ? dom.pictures.length > 0 && dom.pictures.every((drawn) => drawn)
      : undefined;
  const projected = dom
    ? JSON.stringify({
        text: domText,
        model: dom.model,
        reasoning: dom.reasoning.map(normalize),
        testId: dom.testId,
        ...(styledEvent && { event: dom.event }),
        ...(tool && { card: dom.tools[slot] }),
      })
    : undefined;
  // Each row taken for the case, which a run judged against another run's drawing pairs with that
  // run's row of the same order (`referenceProblems`). An event row's words are its source and
  // body, read against the row's own frame, or against the case's frame where it has one row. A
  // row's place counts only the rows above it that are no Send's: a Send stands at its journal
  // place, which can differ from `main`'s, and so moves no other row's place.
  const places: number[] = [];
  let place = 0;
  for (const shown of rows) {
    places.push(place);
    if (!isSendKey(dispatchKey(shown))) place++;
  }
  const drawnRows = matchesDom.flatMap((at): DrawnRow[] => {
    const shown = rows[at];
    if (shown === undefined) return [];
    const said =
      shown.testId === eventRow ? [shown.event.source ?? "", shown.event.body ?? ""] : shown.text;
    const drawn = normalize(said.join(" "));
    const own = frames.messages.get(shown.id) ?? (matchesDom.length === 1 ? wire : undefined);
    const frameWords = own && asText(blocks(fields(own.message).parts)).join("\n");
    const frameAt = own && fields(own.message).at;
    return [
      {
        index: at,
        place: places[at],
        style: shown.testId,
        source: shown.event.source,
        native: shown.id === nativeId,
        drawnWords:
          drawn.length > keptWords
            ? `${drawn.slice(0, keptWords)}… [${drawn.length - keptWords} more characters]`
            : drawn,
        ...(own && { frameId: text(fields(own.message).id) }),
        ...(typeof frameAt === "number" && { frameAt }),
        words:
          frameWords === undefined
            ? { drawn: digest(drawn) }
            : {
                drawn: digest(drawn),
                frame: digest(frameWords),
                own: drawn === normalize(frameWords),
              },
      },
    ];
  });
  return {
    count: matchesDom.length,
    index,
    source,
    wireKeys: [...ids].sort(),
    transport: tool?.kind === "result" ? resultFrame !== undefined : matches.length > 0,
    rows: drawnRows,
    ...(dom && { domId: dom.id, dispatchKey: dispatchKey(dom) }),
    ...((check.foldLong || check.foldInitially) &&
      dom && {
        bodyLength: dom.event.body?.length ?? 0,
        openedFromFolded,
      }),
    ...(projected && { domDigest: digest(projected) }),
    ...(carried !== undefined && { carried }),
    ...(pictureDrawn !== undefined && { pictureDrawn }),
  };
}

export type Result = {
  count: number;
  index: number;
  source: boolean;
  wireKeys: string[];
  transport: boolean;
  domId?: string;
  dispatchKey?: string;
  bodyLength?: number;
  openedFromFolded?: boolean;
  domDigest?: string;
  /** Each row taken for the case, in the order the page draws them. */
  rows: DrawnRow[];
  /** Why the rows drawn of the case's carriers (`Check.carriers`) fail it, by `carrierProblems`. */
  carried?: string[];
  /** For a picture case on the head, whether its row drew each picture's bytes. */
  pictureDrawn?: boolean;
};

/**
 * One row taken for a case: its index among the drawn rows, its place among those that are no
 * Send's (`place`), the style it is drawn in (its `data-testid`), the source heading an event row
 * names, whether it is the case's own native row, its words as drawn, whitespace aside, at most
 * `keptWords` characters of them (`drawnWords`), the id and the time of the frame they are read
 * against (`frameId`, `frameAt`), and digests of its words as drawn (`drawn`) and of that frame's
 * words (`frame`), with whether those are the frame's words (`own`), where the observation holds
 * that frame.
 */
export type DrawnRow = {
  index: number;
  place: number;
  style: string;
  source: string | null;
  native: boolean;
  drawnWords: string;
  frameId?: string;
  frameAt?: number;
  words: { drawn: string; frame?: string; own?: boolean };
};

/** How many characters of a row's drawn words its record keeps, for a person to read where its
 *  words are not compared (`unjudgedWords`). */
const keptWords = 600;

/** The source headings an older plugin's compaction row names, Claude Code's and Oh My Pi's: the
 *  model writes its summary anew each run. */
const compactionHeadings: readonly string[] = [
  "Claude Code compaction:",
  "Oh My Pi compaction summary:",
];

/** Whether `main` drew a row under a compaction's heading. */
function compactionRow({ source }: Pick<DrawnRow, "source">): boolean {
  return source !== null && compactionHeadings.includes(source);
}

function nativeWitness(row: TranscriptRow): NativeWitness {
  return {
    id: text(row.id) || text(row.uuid) || undefined,
    kind: "journal",
    line: row.line,
    type: text(row.type),
  };
}

/** This row drawn at or above a case the journal wrote before it (`journalOrderInversions`). */
type OrderInversion = {
  against: string;
  againstLine: number;
  againstShown: number;
  line: number;
  shown: number;
};

export type Report = {
  phase: string;
  kind: string;
  operation: string;
  source?: string;
  bodyWitness?: NativeWitness;
  hook?: HookWitness;
  baseline: Baseline;
  verdict?:
    | "shown"
    | "omission witnessed"
    | "misattribution witnessed"
    | "withheld"
    | "ordering defect witnessed"
    /** A case the runtime does not produce, named with its transcript and source evidence. */
    | "runtime cannot produce";
  beforeReload?: Result;
  afterReload?: Result;
  /** On a baseline that expects the wrong order, this row's inversions in each observation. */
  orderInversions?: { beforeReload: OrderInversion[]; afterReload: OrderInversion[] };
  /** A row older than the replay window: what each opening replay showed of it before the first
   *  press of "Load earlier turns". */
  openingReplay?: { beforeReload?: Result; afterReload?: Result };
  /** A phase of such rows: each observation's presses, whether they reached the start, the rows
   *  the opening drew and the size of the replay it opened on. */
  earlierTurns?: Record<
    "beforeReload" | "afterReload",
    (Pick<EarlierTurns, "presses" | "start" | "replay"> & { openingRows: number }) | undefined
  >;
  /** A phase of such rows: the rows that pushed them out of the replay window, their characters,
   *  and the model calls made while they were written. */
  padding?: { rows: number; characters: number; modelCalls: number };
  witness?: NativeWitness | HookWitness;
  nativeAttachment?: AttachmentReceipt & { beforeReloadMode: "frame" | "replay" };
  nativeOrder?: number;
  toolCallId?: string;
  queue?: QueueWitness;
  heldTurn?: HeldTurnWitness;
  sendWatch?: SendWatch & { rowsAboveSend: number; rowsAboveSendWhileScrolled: number };
  privacy?: {
    guardedValues: number;
    beforeReloadFrames: number;
    afterReloadFrames: number;
    wholeDom: true;
    allFrameKinds: true;
  };
  /** What a focused case read of the runtime, the transport and the page beside its rows: the
   *  native take or card, the delivery record, the Send's binding, the order it checked. */
  evidence?: Record<string, unknown>;
  /** Against `main`'s drawing, each pair of rows whose words the run does not compare, for a
   *  person to judge (`unjudgedWords`). */
  wordsNotCompared?: UnjudgedWords[];
  /** For the report each phase adds of its page (`PAGE_ROWS`), every row it drew, live and after
   *  the reload. */
  page?: RecordedPage;
  failures: string[];
};

export function problems(observed: Result, expected: Baseline): string[] {
  if (expected === "missing" || expected === "withheld") {
    if (observed.count === 0 && !observed.transport) return [];
    return [
      expected === "withheld"
        ? "the protected notice reached the conversation"
        : "the baseline was expected to omit this native event",
    ];
  }
  const failures: string[] = [];
  if (!observed.transport) failures.push("no matching frame");
  // Where transcript rows carry the case, each has its own row and frame, so the case is judged by
  // carrier, not by one count of its rows and frames.
  if (observed.carried === undefined) {
    if (observed.count !== 1) {
      failures.push(`${observed.count} matching rendered rows, expected one`);
    }
  } else {
    failures.push(...observed.carried);
  }
  if (observed.count > 0 && !observed.source) {
    failures.push(
      expected === "wrong source"
        ? "expected the exact native text under the old user attribution"
        : "wrong frame shape, source or rendered content"
    );
  }
  if (observed.carried === undefined && observed.wireKeys.length > 1) {
    failures.push("duplicate wire identities");
  }
  if (observed.pictureDrawn === false) {
    failures.push("the row did not draw its picture's bytes");
  }
  return failures;
}

/**
 * What differs between a case as the head's web drew it (`observed`) and as `main`'s own web drew
 * that case of the same plugins (`recorded`, from a `MainReference`). A case `main` drew must be
 * drawn as many times as `main` drew it, each row paired with `main`'s row of the same order: at
 * its place (`placed`, all but a Send, which stands at its journal place), with its frame in the
 * same order among the case's rows, in its style, under its source heading, with its words. Words
 * compare across the runs only where both frames hold the same words; where they differ, a row
 * must hold its own frame's words exactly where `main`'s row held its own, except a model's
 * (`modelWords`). A compaction's summary, which `main`'s row names by its heading, is not
 * compared at all. Where `main`'s row passed the case's own check, the head's must too. A case
 * `main` drew no row of must have none, and no frame where `main`'s stack carried none. A row
 * that is not the person's and that the head's web draws as an event row on purpose (`restyled`)
 * keeps its count, place and frame order and is judged by that event check alone.
 */
export function referenceProblems(
  observed: Result,
  recorded: Result,
  { restyled, modelWords, placed }: { restyled: boolean; modelWords: boolean; placed: boolean }
): string[] {
  const failures: string[] = [];
  if (recorded.count === 0) {
    if (observed.count > 0) {
      failures.push(`${observed.count} matching rendered rows, where main's web draws none`);
    }
    if (observed.transport && !recorded.transport) {
      failures.push("a frame of this row crossed the transport, where main's stack carried none");
    }
    return failures;
  }
  if (!observed.transport) failures.push("no matching frame");
  if (observed.count !== recorded.count) {
    failures.push(
      `${observed.count} matching rendered rows, where main's web draws ${recorded.count}`
    );
  }
  // Other events can share a case's heading, each under its own identity, as `main` drew them.
  if (observed.wireKeys.length > Math.max(1, recorded.wireKeys.length)) {
    failures.push("duplicate wire identities");
  }
  if (observed.count === 0) return failures;
  if (restyled ? !observed.source : recorded.source && !observed.source) {
    failures.push("wrong frame shape, source or rendered content");
  }
  const reordered = frameOrderChanges(observed.rows, recorded.rows);
  for (const [at, mine] of observed.rows.entries()) {
    const main = recorded.rows[at];
    if (main === undefined) break;
    const which = recorded.count > 1 ? `row ${at + 1} of ${recorded.count}: ` : "";
    if (placed && mine.place !== main.place) {
      failures.push(`${which}drawn at ${mine.place}, where main's web draws it at ${main.place}`);
    }
    if (reordered.has(at)) {
      failures.push(
        `${which}drawn in another order among the case's rows than main's web draws it`
      );
    }
    if (restyled) continue;
    if (mine.style !== main.style) {
      failures.push(`${which}drawn as ${mine.style}, where main's web draws ${main.style}`);
    }
    if (mine.source !== main.source) {
      failures.push(
        `${which}drawn under ${mine.source ?? "no source heading"}, where main's web draws it under ${main.source ?? "none"}`
      );
    }
    if (!compactionRow(main) && otherWords(mine.words, main.words, modelWords)) {
      failures.push(`${which}drawn in other words than main's web draws`);
    }
  }
  return failures;
}

/**
 * The pairs of a case's rows whose frames stand in the reverse order among the case's rows of the
 * one `main`'s frames stand in, by each row's own time (`frameAt`), among the pairs whose frames
 * both observations hold: two rows of one heading the head's web swaps keep `main`'s places and
 * styles, and only their frames show the swap. Two frames of one time in either run, whose order
 * the stream breaks by its own tie, reverse nothing.
 */
function frameOrderChanges(
  mine: readonly { frameAt?: number }[],
  main: readonly { frameAt?: number }[]
): Set<number> {
  const paired = mine.flatMap((row, at) => {
    const theirs = main[at]?.frameAt;
    return row.frameAt === undefined || theirs === undefined
      ? []
      : [{ at, mine: row.frameAt, main: theirs }];
  });
  const reversed = new Set<number>();
  for (const one of paired) {
    for (const other of paired) {
      if ((one.mine - other.mine) * (one.main - other.main) < 0) reversed.add(one.at);
    }
  }
  return reversed;
}

/**
 * Whether a row's words (`mine`) differ from those of `main`'s row of the same order: its drawn
 * words where both frames hold the same words; elsewhere, unless they are a model's
 * (`modelWords`), whether it holds its own frame's words otherwise than `main`'s row holds its
 * own, either way. A row whose frame its observation does not hold, as one the opening replay drew
 * before the live frames began, is compared where the reload's replay holds it.
 */
function otherWords(
  mine: DrawnRow["words"],
  main: DrawnRow["words"],
  modelWords: boolean
): boolean {
  if (mine.frame === undefined || main.frame === undefined) return false;
  return mine.frame === main.frame
    ? mine.drawn !== main.drawn
    : !modelWords && mine.own !== main.own;
}

/** A pair of rows whose words a run against `main`'s drawing does not compare (`unjudgedWords`):
 *  the observation (`when`), the row's order among `main`'s rows of the case, and each run's frame
 *  id and drawn words. */
export type UnjudgedWords = {
  when: string;
  row: number;
  of: number;
  main: { frame?: string; words: string };
  head: { frame?: string; words: string };
};

/**
 * The pairs of a case's rows, in `main`'s order, whose words `referenceProblems` does not compare,
 * as observation `when` drew them: a compaction's, whose summary the model writes anew; one whose
 * frame either observation does not hold; a model's (`modelWords`) whose frames differ, which
 * only its case's own check judges; and one whose frames differ where neither row holds its own
 * frame's words, which leaves nothing of `main`'s row to hold the head's row to. A row the head's
 * web restyles on purpose (`restyled`) is judged by its own event check instead.
 */
export function unjudgedWords(
  when: string,
  observed: Result,
  recorded: Result,
  { restyled, modelWords }: { restyled: boolean; modelWords: boolean }
): UnjudgedWords[] {
  if (restyled) return [];
  return observed.rows.flatMap((mine, at) => {
    const main = recorded.rows[at];
    if (main === undefined) return [];
    const unframed = mine.words.frame === undefined || main.words.frame === undefined;
    const unheld =
      !unframed &&
      mine.words.frame !== main.words.frame &&
      (modelWords || (main.words.own === false && mine.words.own === false));
    if (!compactionRow(main) && !unframed && !unheld) return [];
    return [
      {
        when,
        row: at + 1,
        of: recorded.count,
        main: { frame: main.frameId, words: main.drawnWords },
        head: { frame: mine.frameId, words: mine.drawnWords },
      },
    ];
  });
}

/** The line of the run's log that shows a pair of rows whose words are not compared. */
export function unjudgedLine(
  { phase, kind }: Pick<Report, "phase" | "kind">,
  { when, row, of, main, head }: UnjudgedWords
): string {
  const side = ({ frame, words }: UnjudgedWords["main"]) =>
    `${frame ?? "no frame"} ${JSON.stringify(words)}`;
  return `Words not compared: ${phase} / ${kind}, ${when}, row ${row} of ${of}: main ${side(main)} | head ${side(head)}`;
}

/**
 * The lines of the run's log for a case's report: its verdict, with `expectation` beside it, each
 * failure, and each pair whose words the run did not compare (`unjudgedLine`).
 */
export function reportLines(item: Report, expectation: string): string[] {
  return [
    `${item.verdict ?? "FAIL"} ${item.phase} / ${item.kind}${expectation}`,
    ...item.failures.map((failure) => `  ${failure}`),
    ...(item.wordsNotCompared ?? []).map((pair) => unjudgedLine(item, pair)),
  ];
}

/**
 * Where a case `main` drew changed across the reload otherwise than `main`'s rows did, from the
 * live observation (`before`) to the reload's (`after`): its count, wherever `main`'s stayed the
 * same, and row k by row k each row's place, style, source heading and drawn words, wherever
 * `main`'s row kept them (`recorded`). Only what `main`'s web itself changed may change.
 */
export function reloadChanges(before: Result, after: Result, recorded: ReferenceCase): string[] {
  const { beforeReload: mainBefore, afterReload: mainAfter } = recorded;
  const failures: string[] = [];
  if (mainBefore.count === mainAfter.count && before.count !== after.count) {
    failures.push(
      `reload changed its rows from ${before.count} to ${after.count}, where main's web kept ${mainBefore.count}`
    );
  }
  const kept: [string, (row: DrawnRow) => unknown][] = [
    ["place", (row) => row.place],
    ["style", (row) => row.style],
    ["source heading", (row) => row.source],
    ["drawn words", (row) => row.words.drawn],
  ];
  for (const [at, mainLive] of mainBefore.rows.entries()) {
    const [mainReloaded, mine, mineReloaded] = [
      mainAfter.rows[at],
      before.rows[at],
      after.rows[at],
    ];
    if (mainReloaded === undefined || mine === undefined || mineReloaded === undefined) continue;
    const which = mainAfter.count > 1 ? `row ${at + 1} of ${mainAfter.count}: ` : "";
    for (const [what, of] of kept) {
      if (of(mainLive) === of(mainReloaded) && of(mine) !== of(mineReloaded)) {
        failures.push(
          `${which}reload changed its ${what}, which main's web kept across its reload`
        );
      }
    }
  }
  return failures;
}

/**
 * A case's observation (`Result`) as a report holds it, or undefined where the report holds none,
 * or holds it without each row taken for the case.
 */
function recordedResult(value: unknown): Result | undefined {
  const { count, index, source, transport, wireKeys, rows } = fields(value);
  if (
    typeof count !== "number" ||
    typeof index !== "number" ||
    typeof source !== "boolean" ||
    typeof transport !== "boolean" ||
    !Array.isArray(wireKeys) ||
    !Array.isArray(rows)
  ) {
    return undefined;
  }
  const drawn = rows.flatMap(recordedRow);
  if (drawn.length !== count || rows.length !== count) return undefined;
  return { count, index, source, transport, wireKeys: wireKeys.map(text), rows: drawn };
}

/** A row taken for a case (`DrawnRow`) as a report holds it, or none where it holds less. */
function recordedRow(value: unknown): DrawnRow[] {
  const { index, place, style, source, native, drawnWords, frameId, frameAt, words } =
    fields(value);
  const { drawn, frame, own } = fields(words);
  if (
    typeof index !== "number" ||
    typeof place !== "number" ||
    typeof style !== "string" ||
    typeof native !== "boolean" ||
    typeof drawnWords !== "string" ||
    typeof drawn !== "string"
  ) {
    return [];
  }
  if (source !== null && typeof source !== "string") return [];
  return [
    {
      index,
      place,
      style,
      source: typeof source === "string" ? source : null,
      native,
      drawnWords,
      ...(typeof frameId === "string" && { frameId }),
      ...(typeof frameAt === "number" && { frameAt }),
      words: {
        drawn,
        ...(typeof frame === "string" && { frame }),
        ...(typeof own === "boolean" && { own }),
      },
    },
  ];
}

/** One case of a `MainReference`: what `main`'s web drew of it live and after the reload, and, for
 *  a post-mode case, how many display-only mode records its journal kept (`displayRecordsWanted`). */
export type ReferenceCase = { beforeReload: Result; afterReload: Result; displayRecords?: number };

/**
 * `main`'s own drawing of one revision's plugins (`revision`), read from the report of a
 * `--baseline --older-dispatch` run of them at `path`. A run of the same plugins on the head's web
 * takes each recorded case in the order its own cases come, by phase, kind and operation, never by
 * a row's id, which differs from run to run.
 */
export class MainReference {
  readonly path: string;
  readonly revision: string;
  private readonly cases = new Map<string, Fields[]>();
  private readonly taken = new Map<string, number>();
  private readonly pages = new Map<string, RecordedPage[]>();
  private readonly pagesTaken = new Map<string, number>();

  constructor(path: string, report: unknown) {
    this.path = path;
    const recorded = fields(report);
    if (recorded.label !== "baseline" || recorded.olderDispatch !== true) {
      throw new Error(`${path} is no report of a --baseline --older-dispatch run`);
    }
    const revision = /^[0-9a-f]{40}(?= |$)/.exec(text(recorded.plugins))?.[0];
    if (revision === undefined) {
      throw new Error(`${path} names no revision its plugins were built from`);
    }
    this.revision = revision;
    for (const item of blocks(recorded.cases)) {
      if (item.kind === PAGE_ROWS) {
        const phase = text(item.phase);
        const page = recordedPages(item.page);
        if (page === undefined) {
          throw new Error(
            `${path} records ${phase}'s page without each row main drew of it: record the reference with this checkout`
          );
        }
        this.pages.set(phase, [...(this.pages.get(phase) ?? []), page]);
        continue;
      }
      // A report a phase adds after its cases observes no case.
      if (item.witness === undefined && item.beforeReload === undefined) continue;
      // An observation recorded without each row `main` drew of it cannot judge a run row by row,
      // so the run refuses the report before its stack starts.
      for (const observed of [item.beforeReload, item.afterReload]) {
        if (observed !== undefined && recordedResult(observed) === undefined) {
          throw new Error(
            `${path} records ${text(item.phase)} / ${text(item.kind)} without each row main drew of it: record the reference with this checkout`
          );
        }
      }
      const key = JSON.stringify([text(item.phase), text(item.kind), text(item.operation)]);
      const items = this.cases.get(key);
      if (items) items.push(item);
      else this.cases.set(key, [item]);
    }
    if (this.cases.size === 0) throw new Error(`${path} records no case`);
    if (this.pages.size === 0) {
      throw new Error(
        `${path} records no rows of any page main drew: record the reference with this checkout`
      );
    }
  }

  /** `main`'s drawing of the next case of `phase` with `check`'s kind and operation, or why the
   *  report holds none. */
  take(phase: string, check: Pick<Check, "kind" | "operation">): ReferenceCase | string {
    const key = JSON.stringify([phase, check.kind, check.operation]);
    const at = this.taken.get(key) ?? 0;
    this.taken.set(key, at + 1);
    const item = this.cases.get(key)?.[at];
    if (item === undefined) return "the reference run recorded no such case";
    const beforeReload = recordedResult(item.beforeReload);
    const afterReload = recordedResult(item.afterReload);
    if (item.witness === undefined || !beforeReload || !afterReload) {
      return "the reference run did not record main's drawing of this case";
    }
    const hook = fields(item.hook);
    return {
      beforeReload,
      afterReload,
      ...(hook.kind === "post-mode context hook" &&
        Array.isArray(hook.displayRecordIds) && { displayRecords: hook.displayRecordIds.length }),
    };
  }

  /** Every row `main`'s web drew of the next page of `phase`, or undefined where the report
   *  records no more of that phase's pages. */
  takePage(phase: string): RecordedPage | undefined {
    const at = this.pagesTaken.get(phase) ?? 0;
    this.pagesTaken.set(phase, at + 1);
    return this.pages.get(phase)?.[at];
  }

  /** How many of the report's cases no case of this run took. */
  untaken(): number {
    let left = 0;
    for (const [key, items] of this.cases) {
      left += Math.max(0, items.length - (this.taken.get(key) ?? 0));
    }
    return left;
  }
}

/** The kind of the report each phase adds of every row its page draws (`PageRecord`). */
export const PAGE_ROWS = "rows of the page";

/** A row of the page: its id, its style, the source heading an event row names, its first drawn
 *  words, whether they are a model's (`model`), the time of its own frame (`frameAt`), and the
 *  digests a case's row keeps (`words`). */
export type PageRow = {
  id: string;
  style: string;
  source: string | null;
  firstWords: string;
  model: boolean;
  frameAt?: number;
  words: DrawnRow["words"];
};

/** Every row an observation drew of the page, in order, taken by a case or not: each that is no
 *  Send's (`rows`), and each Send row (`sends`), which stands at its journal place. */
export type PageRecord = { rows: PageRow[]; sends: PageRow[] };

/** What a reference records of one phase's page, live and after the reload. */
type RecordedPage = { beforeReload: PageRecord; afterReload?: PageRecord };

/** How many characters of a page row's drawn words a failure names it by. */
const pageWords = 60;

/** Every row of `rows`, the page an observation drew (`PageRecord`), each row's words read against
 *  its own frame among `messages` as a case's row is (`assess`). */
export function pageRecord(
  rows: readonly Row[],
  messages: ReadonlyMap<string, Fields>
): PageRecord {
  const page: PageRecord = { rows: [], sends: [] };
  for (const shown of rows) {
    const said =
      shown.testId === eventRow ? [shown.event.source ?? "", shown.event.body ?? ""] : shown.text;
    const drawn = normalize(said.join(" "));
    const own = messages.get(shown.id);
    const frameWords = own && asText(blocks(fields(own.message).parts)).join("\n");
    const frameAt = own && fields(own.message).at;
    (isSendKey(dispatchKey(shown)) ? page.sends : page.rows).push({
      id: shown.id,
      style: shown.testId,
      source: shown.event.source,
      firstWords: drawn.slice(0, pageWords),
      model: shown.testId === "agent-message-assistant",
      ...(typeof frameAt === "number" && { frameAt }),
      words:
        frameWords === undefined
          ? { drawn: digest(drawn) }
          : {
              drawn: digest(drawn),
              frame: digest(frameWords),
              own: drawn === normalize(frameWords),
            },
    });
  }
  return page;
}

/**
 * What differs between every row an observation drew of the page (`observed`) and every row
 * `main`'s web drew in the same observation (`recorded`), taken by a case or not: each row that is
 * no Send's is paired with `main`'s of the same order, in its style, under its source heading and
 * in its words, and each Send row with `main`'s Send row of the same order, in its words. Words
 * compare as a case's row's do (`otherWords`), a model's whose frames differ not at all, and each
 * pair's frames stand in the order `main`'s do, by each row's own frame time, as a case's rows'
 * frames do (`frameOrderChanges`). Each row drawn otherwise, more or fewer, is named by its id and
 * first words.
 */
export function pageProblems(observed: PageRecord, recorded: PageRecord): string[] {
  return [
    ...pagePairProblems("row", observed.rows, recorded.rows, true),
    ...pagePairProblems("Send row", observed.sends, recorded.sends, false),
  ];
}

function pagePairProblems(
  what: string,
  mine: readonly PageRow[],
  main: readonly PageRow[],
  styled: boolean
): string[] {
  const named = ({ id, firstWords }: PageRow) => `${id} ${JSON.stringify(firstWords)}`;
  const drawnAs = ({ style, source }: PageRow) =>
    source === null ? style : `${style} under ${source}`;
  const failures: string[] = [];
  const reordered = frameOrderChanges(mine, main);
  for (let at = 0; at < Math.max(mine.length, main.length); at++) {
    const head = mine[at];
    const theirs = main[at];
    const which = `${what} ${at + 1} of the page`;
    if (theirs === undefined) {
      if (head !== undefined) {
        failures.push(`${which}, ${named(head)}, is drawn where main's web draws none`);
      }
      continue;
    }
    if (head === undefined) {
      failures.push(`${which} is not drawn, where main's web draws ${named(theirs)}`);
      continue;
    }
    const otherwise = [
      ...(styled && (head.style !== theirs.style || head.source !== theirs.source)
        ? [`as ${drawnAs(head)}, where main's web draws ${drawnAs(theirs)}`]
        : []),
      ...(otherWords(head.words, theirs.words, head.model || theirs.model)
        ? ["in other words than main's web draws"]
        : []),
      ...(reordered.has(at)
        ? ["in another order among the page's rows than main's web draws it"]
        : []),
    ];
    if (otherwise.length > 0) {
      failures.push(
        `${which}, ${named(head)}, is drawn ${otherwise.join(" and ")}, beside main's ${named(theirs)}`
      );
    }
  }
  return failures;
}

/** A row of the page as a report holds it (`PageRow`), or undefined where it holds less. */
function recordedPageRow(value: unknown): PageRow | undefined {
  const { id, style, source, firstWords, model, frameAt, words } = fields(value);
  const { drawn, frame, own } = fields(words);
  if (
    typeof id !== "string" ||
    typeof style !== "string" ||
    (source !== null && typeof source !== "string") ||
    typeof firstWords !== "string" ||
    typeof model !== "boolean" ||
    typeof drawn !== "string"
  ) {
    return undefined;
  }
  return {
    id,
    style,
    source: typeof source === "string" ? source : null,
    firstWords,
    model,
    ...(typeof frameAt === "number" && { frameAt }),
    words: {
      drawn,
      ...(typeof frame === "string" && { frame }),
      ...(typeof own === "boolean" && { own }),
    },
  };
}

/** A page as a report holds it (`PageRecord`), or undefined where it holds less. */
function recordedPage(value: unknown): PageRecord | undefined {
  const { rows, sends } = fields(value);
  if (!Array.isArray(rows) || !Array.isArray(sends)) return undefined;
  const kept = rows.flatMap((row) => recordedPageRow(row) ?? []);
  const keptSends = sends.flatMap((row) => recordedPageRow(row) ?? []);
  return kept.length === rows.length && keptSends.length === sends.length
    ? { rows: kept, sends: keptSends }
    : undefined;
}

/** One phase's page as a report holds it, live and after the reload, or undefined where it holds
 *  less. */
function recordedPages(value: unknown): RecordedPage | undefined {
  const page = fields(value);
  const beforeReload = recordedPage(page.beforeReload);
  if (beforeReload === undefined) return undefined;
  if (page.afterReload === undefined) return { beforeReload };
  const afterReload = recordedPage(page.afterReload);
  return afterReload === undefined ? undefined : { beforeReload, afterReload };
}

/**
 * How many display-only mode records a post-mode case's journal must keep: as many as `main`'s own
 * run of the same plugins kept, where a reference records that (`record`), else none for a
 * baseline's older plugins and three for the head's.
 */
export function displayRecordsWanted(
  baseline: boolean,
  record: ReferenceCase | string | undefined
): number {
  if (typeof record === "object" && record.displayRecords !== undefined) {
    return record.displayRecords;
  }
  return baseline ? 0 : 3;
}

/**
 * The rows no case but its own takes (`assess`'s `compactions`): the own row of each case, by the
 * id this run gives it (`ids`, by case), where `main` drew that case's own row under a compaction's
 * heading (`recorded`). Only `main`'s recorded row names a compaction, never a row of this run, and
 * any other row of this run that quotes a case's words still counts there.
 */
export function mainCompactions(
  ids: readonly (string | undefined)[],
  recorded: readonly (ReferenceCase | string | undefined)[]
): Set<string> {
  return new Set(
    ids.flatMap((id, index) => {
      const record = recorded[index];
      if (id === undefined || typeof record !== "object") return [];
      const compaction = [record.beforeReload, record.afterReload].some(({ rows }) =>
        rows.some((drawn) => drawn.native && compactionRow(drawn))
      );
      return compaction ? [id] : [];
    })
  );
}

/**
 * The rows no case but its own takes in the run that records `main`'s drawing
 * (`--records-reference`): the own row of each case (`ids`, by case) whose own frame, among the
 * page's frames (`wires`), names a compaction's heading first, as an older plugin's compaction
 * frame does in place of a kind.
 */
export function frameCompactions(
  ids: readonly (string | undefined)[],
  wires: readonly Wire[]
): Set<string> {
  const own = new Set(ids.filter((id) => id !== undefined));
  return new Set(
    wires.flatMap(({ frame }) => {
      if (frame.kind !== "message") return [];
      const message = fields(frame.message);
      const id = text(message.id);
      const first = blocks(message.parts)[0];
      const heading = first?.type === "text" ? text(first.text) : "";
      return own.has(id) && compactionHeadings.includes(heading) ? [id] : [];
    })
  );
}

/**
 * The ids of the journal rows whose words no frame or drawn row may show (`checkPhase`'s exposure
 * guard): each tool's output and, on a baseline judged by its own expectations, each slash
 * command's output, which that baseline's older plugins draw nothing of. The head draws a
 * command's words, checked as a `Claude Code command output` case of their own, and so does a
 * baseline judged against `main`'s own drawing (`referenced`), wherever `main` draws them.
 */
export function excludedRowIds(
  rows: readonly TranscriptRow[],
  baseline: boolean,
  referenced: boolean
): Set<string> {
  const commandOutput = baseline && !referenced;
  return new Set(
    rows.flatMap((row) => {
      const id = text(row.uuid) || text(row.id);
      if (!id) return [];
      const message = fields(row.message);
      const parts = blocks(message.content);
      const toolOutput =
        message.role === "toolResult" ||
        (parts.length > 0 && parts.every((part) => part.type === "tool_result"));
      const terminal =
        commandOutput && /^<local-command-(?:stdout|stderr)>/.test(text(message.content));
      return toolOutput || terminal ? [id] : [];
    })
  );
}

/**
 * The lines of Dispatch's log that refuse or fail what a session or a view asked: every error,
 * every warning that names an agent, a frame or a stream, and every request answered 4xx or 5xx.
 */
export function dispatchLogRefusals(log: string): string[] {
  const lines = log.split("\n");
  return lines.filter(
    (line) =>
      line.includes("level=ERROR") ||
      (line.includes("level=WARN") && /agent|frame|stream/i.test(line)) ||
      /\bstatus=[45]\d\d\b/.test(line)
  );
}

/** What a page recorded of its browser errors and of its history support probe, for its session. */
export type HistoryProbeRecord = Pick<
  ConversationPage,
  "errors" | "historyProbeErrors" | "historyProbeResponses" | "historyProbeFailures" | "session"
>;

/**
 * How many console errors Chromium logs of `answers`, a page's answers to its history support
 * probe: one for each answer of 400 or more, after the answer itself.
 */
function historyProbeErrorsLogged(answers: readonly HistoryProbeResponse[]): number {
  return answers.filter(({ status }) => status >= 400).length;
}

/**
 * Whether every browser error of `page` is a 409 answer to its history support probe, which an
 * older web sends and its Dispatch answers 409 for a session with no history responder: every
 * error at the probe's address, as many as the probe's answers Chromium logs, every answer a 409
 * or a 2xx, and no probe request failed, whether or not Chromium logged it. The address alone
 * excuses nothing: a probe answered 400, 403 or 500, a failed probe, a page error or any other
 * error excuses none.
 */
export function historyProbeExcused(page: Omit<HistoryProbeRecord, "session">): boolean {
  return (
    page.errors.length === page.historyProbeErrors.length &&
    page.historyProbeErrors.length === historyProbeErrorsLogged(page.historyProbeResponses) &&
    page.historyProbeFailures.length === 0 &&
    page.historyProbeResponses.every(
      ({ status }) => status === 409 || (status >= 200 && status < 300)
    )
  );
}

/**
 * What a page's document has not yet recorded of the history support probes it sent: each probe
 * still in flight (`inFlight`, by address), with no answer and no failure, and, by their count,
 * the console errors still to come of `document`'s answers (`historyProbeErrorsLogged`).
 * `document` holds only what that document recorded of its own probes, since a probe an earlier
 * document sent owes it nothing. `historyProbeExcused` reads both the answers and those errors.
 */
export function historyProbesOwed(
  inFlight: readonly string[],
  document: Pick<HistoryProbeRecord, "historyProbeErrors" | "historyProbeResponses">
): string[] {
  const errorsToCome =
    historyProbeErrorsLogged(document.historyProbeResponses) - document.historyProbeErrors.length;
  return [
    ...inFlight.map((url) => `the history probe ${url} has no answer and no failure`),
    ...(errorsToCome > 0
      ? [`history probe answers of 400 or more with no console error: ${errorsToCome}`]
      : []),
  ];
}

/** A row of the thread as a watch of it read the row at one change: its id and its words. */
export type WatchedRow = { id: string; text: string };

/** A change at which a watch of the thread found one marker's words in more than one row. */
export type DoubledMarker = { change: number; at: number; marker: string; ids: string[] };

/**
 * A watch of the thread's rows for `markers`: the changes it saw, the most rows each marker's
 * words stood in at any one change (`seen`), and each change at which they stood in more than one.
 */
export type RowWatch = {
  markers: readonly string[];
  changes: number;
  seen: Record<string, number>;
  doubled: DoubledMarker[];
};

/** Records in `watch` its `change`th change, `at` ms into it, at which the thread drew `rows`. */
export function noteWatchedRows(
  watch: RowWatch,
  change: number,
  at: number,
  rows: readonly WatchedRow[]
): void {
  watch.changes += 1;
  for (const marker of watch.markers) {
    const ids = rows.filter((row) => row.text.includes(marker)).map((row) => row.id);
    watch.seen[marker] = Math.max(watch.seen[marker] ?? 0, ids.length);
    if (ids.length > 1) watch.doubled.push({ change, at, marker, ids });
  }
}

/**
 * What is wrong with `watch`: one that saw no change observed nothing, one that never read a row
 * of a marker of `drawn` says nothing of that marker, and each doubled marker is a row drawn beside
 * another of its words.
 */
export function rowWatchProblems(watch: RowWatch, drawn: readonly string[]): string[] {
  return [
    ...(watch.changes === 0 ? ["the thread watch saw no change of the thread's rows"] : []),
    ...drawn.flatMap((marker) =>
      (watch.seen[marker] ?? 0) === 0 ? [`the thread watch never read a row of ${marker}`] : []
    ),
    ...watch.doubled.map(
      ({ change, at, marker, ids }) =>
        `${marker} drawn in rows ${ids.join(", ")} at once, at change ${change} (${Math.round(at)} ms into the watch)`
    ),
  ];
}

/** Every string in a wire value, decoded, so a guard reads words rather than JSON escapes. */
function stringLeaves(value: unknown): string {
  if (typeof value === "string") return value;
  return value !== null && typeof value === "object"
    ? Object.values(value).map(stringLeaves).join("\n")
    : "";
}

/** What a failed operation reports: the first line of its error, or `failed` where that line is
 *  empty or the operation threw something other than an error. */
export function failureStatus(error: unknown): string {
  return (error instanceof Error ? error.message.split("\n", 1)[0] : "") || "failed";
}

// What a refusal of a prompt past the model's window says: Claude Code's own words for it ("Prompt
// is too long", which its 2.1.310 bundle reads an API error row by), the model API's and the
// gateway's error names, and Codex's ContextWindowExceeded message and error kind.
const windowRefusal =
  /prompt is too long|context ?window|context_window_exceeded|context_length_exceeded|context limit reached/i;

/** The words of a runtime's error record on `row`, or undefined for any other row: Claude Code's
 *  API error row (`isApiErrorMessage`), an Oh My Pi reply that stopped on an error, and a Codex
 *  turn that completed with one. */
function errorRecord(row: TranscriptRow): string | undefined {
  const message = fields(row.message);
  if (row.isApiErrorMessage === true) {
    const { content } = message;
    return typeof content === "string" ? content : asText(blocks(content)).join("\n");
  }
  if (message.role === "assistant" && message.stopReason === "error") {
    return text(message.errorMessage);
  }
  const payload = fields(row.payload);
  if (row.type === "event_msg" && payload.type === "task_complete" && payload.error != null) {
    const error = fields(payload.error);
    return `${text(error.message)} ${render(error.codex_error_info)}`.trim();
  }
  return undefined;
}

/** The input tokens of the model call `row` records: Claude Code's usage, its cache reads and
 *  writes among them, Oh My Pi's, and Codex's last token count; 0 for any other row. */
function promptTokens(row: TranscriptRow): number {
  const count = (value: unknown) => (typeof value === "number" ? value : 0);
  const usage = fields(fields(row.message).usage);
  if (row.type === "assistant") {
    return (
      count(usage.input_tokens) +
      count(usage.cache_creation_input_tokens) +
      count(usage.cache_read_input_tokens)
    );
  }
  if (fields(row.message).role === "assistant") {
    return count(usage.input) + count(usage.cacheRead) + count(usage.cacheWrite);
  }
  const payload = fields(row.payload);
  return row.type === "event_msg" && payload.type === "token_count"
    ? count(fields(fields(payload.info).last_token_usage).input_tokens)
    : 0;
}

/** Whether `row` is an input that opens a turn: a person's or a session's prompt row of Claude
 *  Code, a user message of Oh My Pi, or a user message Codex completed. */
function opensTurn(row: TranscriptRow): boolean {
  const message = fields(row.message);
  if (row.type === "user") {
    const parts = blocks(message.content);
    return row.isMeta !== true && !parts.some((part) => part.type === "tool_result");
  }
  if (row.type === "message") return message.role === "user";
  const payload = fields(row.payload);
  return payload.type === "item_completed" && fields(payload.item).type === "UserMessage";
}

/**
 * What transcript `rows` says of its model's window: its largest prompt, in input tokens, and each
 * turn its model refused for the window, named by the error record's line, the line and first
 * words of the input that opened the turn, and the error's words. A run whose session holds such a
 * refusal proves only what happened before it.
 */
export function transcriptWindow(rows: readonly TranscriptRow[]): {
  largestPrompt: number;
  refusals: string[];
} {
  let largestPrompt = 0;
  let turn: TranscriptRow | undefined;
  const refusals: string[] = [];
  for (const row of rows) {
    largestPrompt = Math.max(largestPrompt, promptTokens(row));
    if (opensTurn(row)) turn = row;
    const error = errorRecord(row);
    if (error === undefined || !windowRefusal.test(error)) continue;
    const content = fields(turn?.message).content ?? fields(fields(turn?.payload).item).content;
    const words = typeof content === "string" ? content : asText(blocks(content)).join(" ");
    const opened =
      turn === undefined
        ? "no input before it"
        : `the turn of line ${turn.line} (${normalize(words).slice(0, 80)})`;
    refusals.push(
      `line ${row.line}, ${opened}: the model refused it for its window: ${normalize(error).slice(0, 200)}`
    );
  }
  return { largestPrompt, refusals };
}

/** `transcriptWindow` of each JSONL transcript under `directory` that records a model call or a
 *  refusal, by its path; none where a stack that stopped early made no such directory. */
export async function sessionWindows(
  directory: string
): Promise<{ transcript: string; largestPrompt: number; refusals: string[] }[]> {
  const windows: { transcript: string; largestPrompt: number; refusals: string[] }[] = [];
  if (!existsSync(directory)) return windows;
  const found = new Bun.Glob("**/*.jsonl").scan({
    cwd: directory,
    absolute: true,
    onlyFiles: true,
  });
  for await (const transcript of found) {
    const { largestPrompt, refusals } = transcriptWindow(await new Journal(transcript).read());
    if (largestPrompt > 0 || refusals.length > 0) {
      windows.push({ transcript, largestPrompt, refusals });
    }
  }
  return windows.sort((a, b) => a.transcript.localeCompare(b.transcript));
}

/** The report of `phase`'s session (`transcript` names it) on its model's window: its largest
 *  prompt, and each turn its model refused for the window (`transcriptWindow`), which fails it. */
export function windowReport(
  phase: string,
  transcript: string,
  rows: readonly TranscriptRow[]
): Report {
  const { largestPrompt, refusals } = transcriptWindow(rows);
  return {
    baseline: "shown",
    evidence: { transcript, largestPrompt },
    failures: refusals,
    kind: "the model's window",
    operation: "every turn under the model's window",
    phase,
    ...(refusals.length === 0 && { verdict: "shown" as const }),
  };
}

/** A report for each failed operation of `phase` that no report of `reports` names, so an
 *  operation that failed before it could make its case still fails the run. */
export function unreportedFailures(
  failures: ReadonlyMap<string, string>,
  reports: readonly Report[],
  phase: string
): Report[] {
  return [...failures].flatMap(([operation, failure]): Report[] =>
    reports.some((report) => report.operation === operation)
      ? []
      : [
          {
            baseline: "shown",
            failures: [`native operation: ${failure}`],
            kind: "native operation",
            operation,
            phase,
          },
        ]
  );
}

/**
 * Where the session's journal places a pending Send's take, read once the case is done with the
 * Send: the line of the row that took it (null for a Send the session never took), the line of the
 * next input the session took after that one (null where it took none), and how many lines the
 * journal held when the driver found the Send bound (`waitBound`), which came after the record
 * that bound it.
 */
export type SendTake = { line: number | null; next: number | null; journalAtBinding: number };

/**
 * What a pending Send's row did up to the record that set its `data-dispatch-turn` to its stored
 * message (`SendOrder.turn`), judged by the session's order and not by when rows came. The Send
 * must be the element drawn at the press, drawn once, with the focus in the composer or the Send
 * row (`binding`, the first poll that found it bound). At that record each row above it must be
 * one the session took before it took the Send (`take`), and each row below it one of the Send's
 * own turn: written after that take and before the next input the session took. `lineOf` answers
 * the journal line of the row a key names, its own or, for `dispatch:<id>`, the one that took
 * stored message `<id>`. A row is placed by what its key (`SendOrder.shown`, `TurnChange.ids`)
 * names:
 * - another stored message stands at the line of the row that took it, where the journal held
 *   that line when the binding was found; else it is a Send the session had not taken, as is a
 *   Send of this view whose stored message the page had not named (`send:<key>`). Dispatch keeps
 *   such Sends in the order they were pressed, so one may stand only above a Send the session had
 *   not taken either, and only where the thread drew it before the press.
 * - any other key is the session's own row. One the thread drew before the press was written
 *   before the press, so before the take; any other must be a key `lineOf` answers, or it fails,
 *   named. The composer stands outside the thread, so no key names it.
 * A row drawn after that record, its own turn's among them, is no part of this, so where the poll
 * found the Send decides nothing.
 */
export function bindingProblems(
  binding: SendBinding,
  order: SendOrder,
  take: SendTake,
  lineOf: (key: string) => number | undefined
): string[] {
  const failures: string[] = [];
  const { drawn, turn } = order;
  if (!binding.sameElement || turn?.sameElement === false) {
    failures.push("another element stood for the Send before it bound");
  }
  if (drawn === null || turn === null) {
    failures.push("no record of the Send's own element bound it to its stored message");
  } else if (turn.index < 0) {
    failures.push("the Send was not among the thread's rows at the record that bound it");
  } else {
    const shown = new Set(order.shown);
    // A Send the session never took has no row after its take, and none of its own turn.
    const taken = take.line ?? Number.POSITIVE_INFINITY;
    const next = take.next ?? Number.POSITIVE_INFINITY;
    const waited = taken > take.journalAtBinding;
    for (const [index, key] of turn.ids.entries()) {
      if (index === turn.index) continue;
      const side = index < turn.index ? "above" : "below";
      // A journal line, a row drawn before the press, or a Send the session had not taken.
      let place: number | "pressed" | "waiting" | undefined;
      if (isSendKey(key)) {
        const at = key.startsWith("dispatch:") ? lineOf(key) : undefined;
        place = at !== undefined && at <= take.journalAtBinding ? at : "waiting";
      } else {
        place = shown.has(key) ? "pressed" : lineOf(key);
      }
      if (place === undefined) {
        failures.push(
          `${key} stood ${side} the Send when it bound, and names no row of the session's journal`
        );
      } else if (key === turn.to || place === taken) {
        failures.push(`the Send stood again ${side} itself when it bound, as ${key}`);
      } else if (place === "waiting") {
        if (side === "below" || !waited || !shown.has(key)) {
          failures.push(
            `${key}, a Send the session had not taken, stood ${side} the Send when it bound`
          );
        }
      } else if (side === "above") {
        if (place !== "pressed" && place > taken) {
          failures.push(
            `${key}, written at line ${place} after the Send's take, stood above it when it bound`
          );
        }
      } else if (take.line === null) {
        failures.push(`${key} stood below the Send, which the session never took, when it bound`);
      } else if (place === "pressed") {
        failures.push(`${key}, drawn before the press, stood below the Send when it bound`);
      } else if (place < taken) {
        failures.push(
          `${key}, written at line ${place} before the Send's take, stood below it when it bound`
        );
      } else if (place >= next) {
        failures.push(
          `${key}, written at line ${place} in a later turn, stood below the Send when it bound`
        );
      }
    }
  }
  if (!binding.focusKept) failures.push("the focus moved before the Send bound");
  return failures;
}

/**
 * What a Send watch (`ConversationPage.send`) says went wrong while the Send was pending: a Send
 * row never drawn or drawn again, the focus moved by a row drawn above it, or the reader's place
 * moved by one. A `heldTurn` Send also needs its reader inside the pending Send, and a checked row
 * that moved the Send down the transcript while the reader stood there.
 */
export function sendWatchProblems(watch: SendWatch, heldTurn: boolean): string[] {
  const failures: string[] = [];
  const aboveSend = watch.insertions.filter((insertion) => insertion.aboveSend);
  const whileScrolled = aboveSend.filter((insertion) => insertion.window !== null);
  if (watch.sendId === null) failures.push("the pending Send row was never drawn");
  if (watch.insertions.some((insertion) => !insertion.sameSend)) {
    failures.push("a row drawn while the Send was pending redrew the Send row");
  }
  if (aboveSend.some((insertion) => !insertion.focusKept)) {
    failures.push("a row drawn above the pending Send moved the focus");
  }
  const { baselines, finalPlace, readerTarget } = watch;
  const insideSend = readerTarget === "inside-send";
  const samples = [
    ...whileScrolled,
    // A resize or frame callback can move the reader after a checked row was recorded.
    ...(whileScrolled.some((insertion) => insertion.window === finalPlace.window)
      ? [finalPlace]
      : []),
  ];
  if (
    samples.some((sample) => {
      const place = sample.window && baselines[sample.window];
      return (
        !place ||
        sample.anchorTop === null ||
        sample.scrollTop === null ||
        Math.abs(sample.anchorTop - place.anchorTop) > 1 ||
        // A row drawn above the Send comes in below a history anchor, so holding the reader
        // there moves nothing. Inside the Send, holding the reader moves the box by the
        // row's height, so the Send's own offset is the whole place.
        (!insideSend && Math.abs(sample.scrollTop - place.scrollTop) > 1)
      );
    })
  ) {
    failures.push("a row drawn above the pending Send moved the reader's place");
  }
  if (insideSend) {
    const inside = (place: ReaderPlace | null): place is ReaderPlace =>
      place !== null &&
      place.anchorId === watch.sendId &&
      place.anchorTop < -1 &&
      place.anchorBottom > 1 &&
      place.fromEnd > 1;
    if (Object.values(baselines).some((place) => place !== null && !inside(place))) {
      failures.push("the reader's place was not inside the pending Send");
    }
    // The Send's place in the transcript is the box's offset plus the Send's own: rows drawn
    // above the Send move it down by their height, whether or not the reader is held.
    const witnessed = whileScrolled.some((sample) => {
      const place = sample.window && baselines[sample.window];
      return (
        inside(place) &&
        sample.anchorTop !== null &&
        sample.scrollTop !== null &&
        sample.scrollTop + sample.anchorTop - (place.scrollTop + place.anchorTop) > 1
      );
    });
    if (!witnessed) {
      failures.push(
        "no checked row drawn above the pending Send moved it while the reader was inside it"
      );
    }
  }
  if (heldTurn && !insideSend) {
    failures.push("the busy Send's reader was not placed inside the pending Send");
  }
  return failures;
}

/**
 * Why one observation's presses of "Load earlier turns" (`when`) fail, where the session offers
 * history pages (`historyOffered`), which the presses must read back to its start, or answers
 * none, as a baseline's does.
 */
export function earlierTurnsProblems(
  when: string,
  {
    failure,
    opening,
    presses,
    start,
  }: Pick<EarlierTurns, "failure" | "presses" | "start"> & {
    opening: Pick<Observation, "ids" | "replayed">;
  },
  historyOffered: boolean
): string[] {
  const failures: string[] = [];
  if (failure !== undefined) failures.push(`${when}: ${failure}`);
  if (opening.ids.length === 0) {
    failures.push(`${when}: the thread drew no rows`);
  } else if (opening.replayed.length === 0) {
    // The replay's own rows bound the pages' rows, and a baseline that drew none of them would
    // witness no omission of the pages; a stored Send Dispatch drew alone is no such row.
    failures.push(`${when}: the thread drew no row of the session's replay`);
  }
  if (!historyOffered) {
    if (presses > 0) failures.push(`${when}: a press of Load earlier turns read a page`);
  } else if (presses === 0) {
    failures.push(`${when}: no press of Load earlier turns read a page`);
  } else if (!start) {
    failures.push(`${when}: earlier turns were still offered after ${presses} presses`);
  }
  return failures;
}

/** The size of the replay a document opened on: the frames its replays carried, those that are
 *  messages, which the replay keeps at most `AGENT_STREAM_LIMITS.historyMessages` of, and their
 *  bytes as JSON, which it keeps at most `historyBytes` of. */
export function replaySize(wires: readonly Wire[]): ReplaySize {
  const frames = wires.filter(({ mode }) => mode === "replay").map(({ frame }) => frame);
  return {
    frames: frames.length,
    messages: frames.filter((frame) => frame.kind === "message").length,
    bytes: frames.reduce((sum, frame) => sum + Buffer.byteLength(JSON.stringify(frame)), 0),
  };
}

/**
 * One phase's cases as its check judged them: `scope` keeps the session's rows that check read,
 * and `failed` names each of the phase's native operations that failed, by operation.
 */
export type JudgedPhase = {
  cases: readonly Check[];
  scope: (rows: TranscriptRow[]) => TranscriptRow[];
  failed: ReadonlyMap<string, string>;
};

/**
 * The cases of `phases`, one session's, to be judged again once their rows are older than the
 * session's replay, each with the failure of its own native operation where its phase recorded
 * one. Each case selects from its own phase's rows, as that phase's check did. A baseline that drew
 * a Send out of transcript order live draws it at its journal place in a replay, and the earlier
 * turns read replays and their pages alone, so there that Send is expected in its place. A host
 * that answers no history page (`historyOffered` false), as a baseline older than history pages,
 * draws no case there, so each is expected missing, and a withheld one stays withheld.
 */
export function earlierTurnsCases(
  phases: readonly JudgedPhase[],
  historyOffered = true
): { check: Check; failed?: string }[] {
  return phases.flatMap(({ cases, scope, failed }) =>
    cases.map((check) => {
      const { select, hook, bodyRow, tool, carriers } = check;
      const failure = failed.get(check.operation);
      return {
        check: {
          ...check,
          ...(check.baseline === "wrong order" && { baseline: "shown" as const }),
          ...(!historyOffered && check.baseline !== "withheld" && { baseline: "missing" as const }),
          ...(select && { select: (rows: TranscriptRow[]) => select(scope(rows)) }),
          ...(hook && { hook: (rows: TranscriptRow[]) => hook(scope(rows)) }),
          ...(bodyRow && {
            bodyRow: (row: TranscriptRow, rows: TranscriptRow[]) => bodyRow(row, scope(rows)),
          }),
          ...(tool && {
            tool: (row: TranscriptRow, rows: TranscriptRow[]) => tool(row, scope(rows)),
          }),
          ...(carriers && { carriers: (rows: TranscriptRow[]) => carriers(scope(rows)) }),
        },
        ...(failure !== undefined && { failed: failure }),
      };
    })
  );
}

export async function checkPhase({
  view,
  journal,
  scope,
  phase,
  cases,
  mode,
  baseline,
  globalPrivateValues,
  pages,
  historyOffered = true,
  journalLine,
  reference,
  liveReplay = false,
}: {
  view: ConversationPage;
  journal: Journal;
  scope: (rows: TranscriptRow[]) => TranscriptRow[];
  phase: string;
  cases: Check[];
  mode: "frame" | "replay";
  baseline: boolean;
  globalPrivateValues?: readonly string[];
  /**
   * Every case's row is older than the replay window, and the view opened after it: each row
   * must be absent from the opening replay, then drawn from the history pages that pressing the
   * thread's "Load earlier turns" reads, at most this many presses an observation, above every
   * row the replay drew.
   */
  pages?: number;
  /**
   * False for a baseline session that answers no history page: each observation's presses must
   * then read none, and the `earlier turns` report witnesses that omission.
   */
  historyOffered?: boolean;
  /**
   * Where the phase's journal (`rows`) wrote the native row a frame names, by the frame's message
   * id, or undefined where it wrote none. With it, each Dispatch Send must stand, in each settled
   * observation, below every drawn row whose native row the journal wrote before the Send's own
   * and above every one it wrote after: its place among all the rows, not only among the cases.
   */
  journalLine?: (rows: TranscriptRow[]) => (frameId: string) => number | undefined;
  /**
   * `main`'s own drawing of the same plugins (`--main-reference`): each case is judged against
   * what that run drew of it (`referenceProblems`), not against its baseline expectation.
   */
  reference?: MainReference;
  /**
   * The session replaces its conversation while the view is live (a branch move), and the live
   * document draws the new conversation from the replay it then asks for: the live observation
   * reads that replay's frames beside the live ones.
   */
  liveReplay?: boolean;
}): Promise<Report[]> {
  const expected = cases.map((check): Baseline => {
    if (!baseline && check.baseline !== "withheld") return "shown";
    // Against `main`'s own drawing, a Send stands at the head's take order, its journal place,
    // which no baseline's wrong order excuses.
    return reference !== undefined && check.baseline === "wrong order" ? "shown" : check.baseline;
  });
  // That drawing of each case, taken in the order the cases come, or why the reference has none.
  const recorded: (ReferenceCase | string | undefined)[] =
    reference === undefined ? [] : cases.map((check) => reference.take(phase, check));
  // A case `main` drew stands where `main`'s rows stand, which `referenceProblems` judges row by row
  // in each observation and `reloadChanges` across the reload; a Send stands at its journal place,
  // as at the head.
  const placedByMain = (index: number) =>
    typeof recorded[index] === "object" && cases[index]?.dispatch === undefined;
  // A model writes a reply's or a tool call's words anew each run.
  const modelWordsOf = (check: Check | undefined) =>
    check?.role === "assistant" || check?.tool !== undefined;
  let selected: Selected[] = [];
  let excludedIds = new Set<string>();
  let journalRows: TranscriptRow[] = [];
  try {
    await waitFor(
      "this phase's native witnesses",
      async () => {
        const rows = scope(await journal.read());
        journalRows = rows;
        excludedIds = excludedRowIds(rows, baseline, reference !== undefined);
        selected = await Promise.all(
          cases.map(async (check) => {
            const row = check.select?.(rows);
            const bodyRow = row && check.bodyRow?.(row, rows);
            const bodyInput = check.bodyRow ? bodyRow : row;
            const attachment =
              row && check.attachment ? expectedClaudeAttachment(row, check.attachment) : undefined;
            const { id } = check;
            const own = row !== undefined && typeof id === "function" ? id(row) : undefined;
            // Two replies of the same words are two messages of the model's, never a copy of one.
            const others =
              check.role === "assistant" && typeof id === "function" && own !== undefined
                ? new Set(rows.map(id).filter((other) => other !== "" && other !== own))
                : undefined;
            return {
              hook: await check.hook?.(rows),
              row,
              tool: row && check.tool?.(row, rows),
              body: attachment?.body ?? (bodyInput && check.eventBody?.(bodyInput)),
              attachment,
              bodyRow,
              carriers: check.carriers?.(rows),
              ...(others !== undefined && { others }),
            };
          })
        );
        return selected.every(
          ({ row, hook, bodyRow }, index) =>
            (row || (baseline && hook)) &&
            (!cases[index]?.hook || hook) &&
            (!cases[index]?.bodyRow || bodyRow)
        )
          ? true
          : undefined;
      },
      12000,
      view.signal
    );
  } catch (error) {
    if (!(error instanceof WaitTimeout)) throw error;
  }

  const privateByUuid = new Map(
    selected.flatMap(({ row, attachment }) =>
      row &&
      attachment &&
      (attachment.privateValues.length > 0 || attachment.guardValues.length > 0)
        ? [[text(row.uuid), attachment] as const]
        : []
    )
  );
  const nativeIds = cases.map((check, index) => {
    const row = selected[index]?.row;
    return typeof check.id === "string" ? check.id : row && check.id?.(row);
  });
  // A compaction's row is its own case's alone in both runs: `main`'s record names it in a run
  // judged against that record, and its own frame in the run that records `main`'s drawing.
  const referencedCompactions =
    reference === undefined ? undefined : mainCompactions(nativeIds, recorded);
  const reveals = (found: ExpectedClaudeAttachment | undefined, value: string) =>
    found !== undefined &&
    (found.privateValues.some((path) => containsPrivatePath(value, path)) ||
      found.guardValues.some((guard) => value.includes(guard)));
  // Opt-in fixture guards apply to every captured frame and the whole DOM, not only joined UUIDs.
  const globalGuards =
    globalPrivateValues === undefined
      ? []
      : [
          ...new Set([
            ...globalPrivateValues,
            ...selected.flatMap(({ attachment }) =>
              attachment ? [...attachment.privateValues, ...attachment.guardValues] : []
            ),
          ]),
        ].filter((value) => value !== "");
  const wireGuards = globalGuards.map((value) => JSON.stringify(value).slice(1, -1));
  // A person's Send may hold any words, a Claude Code row's tags among them, and its own words
  // are no excluded fixture data.
  const literalInputs: LiteralInput[] = cases.flatMap((check, index) => {
    const row = selected[index]?.row;
    const body = check.dispatch?.body ?? (typedTerminal(check, row) ? check.personText : undefined);
    if (body === undefined) return [];
    return [
      {
        body,
        nativeId: typeof check.id === "string" ? check.id : row && check.id?.(row),
        uuid: text(row?.uuid) || text(row?.id) || undefined,
        dispatchMessageId: check.dispatch?.id,
      },
    ];
  });
  const exposes = (
    id: string,
    value: string,
    event: boolean,
    dispatchMessageId?: string,
    body?: string,
    dom = false
  ) =>
    excludedIds.has(id.slice(id.lastIndexOf(":") + 1)) ||
    reveals(privateByUuid.get(id.slice(id.lastIndexOf(":") + 1)), value) ||
    literalTagsExposed(literalInputs, { id, value, dispatchMessageId, body, dom }) ||
    (!event &&
      eventOnlyMarkers.some(
        (marker) =>
          value.includes(marker) &&
          // An answered ask also arrives as an ordinary, independently visible Envoy card.
          !(marker === DISPATCH_ANSWER && /^c\d+:/.test(id))
      )) ||
    (!baseline &&
      value.includes(LEGACY_TASK) &&
      taskBookkeeping.some((marker) => value.includes(marker)));
  const expandTools = cases.some((check) => check.tool !== undefined);
  const olderWeb = view.olderDispatch;
  // The head's plugins on a web older than event rows (c-old-clients step 2): that web keeps its
  // own place for a Send, so no check of the head's Send placement holds it there; c-send-order
  // and c-shown-local prove that placement at the head.
  const sendPlacement = baseline || !olderWeb;
  // The browser opens each case's event row where this web draws one (`drawnAsEvent`); the mode
  // cases' own rows are the head's alone.
  const eventIds = new Set<string>();
  const modeIds = new Set<string>();
  for (const [index, check] of cases.entries()) {
    const row = selected[index]?.row;
    if (!check.source || !row) continue;
    const id = typeof check.id === "string" ? check.id : check.id?.(row);
    if (id === undefined) continue;
    if (drawnAsEvent(check, baseline, olderWeb)) eventIds.add(id);
    if (!baseline && selected[index]?.hook?.kind === "native message_end") modeIds.add(id);
  }
  const lineOf = journalLine?.(journalRows);
  /**
   * What is wrong with case `index` as an observation found it (`when`, undefined for an opening
   * replay before any press): against `main`'s own drawing of it where a reference holds that,
   * else against what the case expects (`wanted`).
   */
  const judge = (
    when: "beforeReload" | "afterReload" | undefined,
    result: Result,
    index: number,
    wanted: readonly Baseline[]
  ): string[] => {
    const record = recorded[index];
    if (when === undefined || record === undefined) {
      return problems(result, wanted[index] ?? "shown");
    }
    // The case's report names what the reference lacks.
    if (typeof record === "string") return [];
    const check = cases[index];
    return referenceProblems(result, record[when], {
      restyled: check !== undefined && drawnAsEvent(check, baseline, olderWeb),
      modelWords: modelWordsOf(check),
      placed: placedByMain(index),
    });
  };
  // Every row of the page, taken by a case or not, in a run that records `main`'s drawing and in a
  // run judged against it, which pairs those rows with the rows `main`'s web drew of the same page.
  const keepsPage = reference !== undefined || view.recordsReference;
  const recordedPage = reference?.takePage(phase);
  const inspect = async (
    transport: "frame" | "replay",
    wanted: readonly Baseline[] = expected,
    when?: "beforeReload" | "afterReload"
  ): Promise<Observation> => {
    const observesAbsence = wanted.includes("missing") || wanted.includes("withheld");
    let results: Result[] = [];
    let drawn: Row[] = [];
    let exposed = false;
    let settled = false;
    let previous = "";
    let settledAt: number | undefined;
    let page: PageRecord = { rows: [], sends: [] };
    try {
      await waitFor(
        "the browser to draw this phase's settled rows",
        async (budget) => {
          const frames = currentFrames(view.frames, transport, liveReplay);
          // Event IDs come from native rows, so the browser opens only disclosures under test.
          const rows = await view.rows(budget, expandTools, eventIds);
          drawn = rows;
          if (keepsPage) page = pageRecord(rows, frames.messages);
          if (globalGuards.length > 0) {
            const dom = await view.page
              .locator("html")
              .evaluate(
                (root) =>
                  [
                    root.textContent,
                    ...Array.from(root.querySelectorAll("*"), (node) =>
                      Array.from(node.attributes, (attribute) => attribute.value).join("\n")
                    ),
                  ].join("\n"),
                undefined,
                { timeout: budget.remaining() }
              );
            exposed ||= globalGuards.some((value) => dom.includes(value));
            exposed ||= view.frames.some(({ frame }) => {
              const raw = JSON.stringify(frame);
              return wireGuards.some((value) => raw.includes(value));
            });
          }
          const compactions =
            referencedCompactions ??
            (view.recordsReference ? frameCompactions(nativeIds, view.frames) : new Set<string>());
          results = cases.map((check, index) =>
            assess(
              check,
              selected[index] ?? {},
              rows,
              frames,
              wanted[index] ?? "shown",
              modeIds,
              baseline,
              olderWeb,
              compactions
            )
          );
          // The section notice must be absent everywhere. The other input guards still
          // allow a model to quote context in its own reply.
          exposed ||= rows.some((row) => {
            const value = [row.event.source, row.event.body, ...row.text].join("\n");
            if (value.includes(piInstructionMarker)) return true;
            // A Dispatch that predates event rows draws an event frame or a Pi Envoy card as a
            // person's row; that row still carries the event's words, so it is judged as the
            // event it came from.
            const event =
              row.testId === eventRow ||
              (view.olderDispatch &&
                (isAgentStreamEventId(row.id) || isAgentStreamPiCardId(row.id)));
            return (
              (row.testId === personRow ||
                row.testId === "agent-message-other" ||
                row.testId === eventRow) &&
              exposes(
                row.id,
                value,
                event,
                row.dispatchTurn?.startsWith("dispatch:")
                  ? row.dispatchTurn.slice("dispatch:".length)
                  : undefined,
                undefined,
                true
              )
            );
          });
          exposed ||= view.frames.some(({ frame }) => {
            if (frame.kind !== "message")
              return JSON.stringify(frame).includes(piInstructionMarker);
            const message = fields(frame.message);
            const id = text(message.id);
            const raw = JSON.stringify(message);
            if (raw.includes(fixturePng) || raw.includes(piInstructionMarker)) return true;
            const found = privateByUuid.get(id.slice(id.lastIndexOf(":") + 1));
            if (found && reveals(found, stringLeaves(message))) return true;
            return (
              message.role === "user" &&
              exposes(
                id,
                raw,
                isAgentStreamEventId(id),
                text(message.dispatchMessageId) || undefined,
                frameBody(message)
              )
            );
          });
          const wantedPage = when === undefined ? undefined : recordedPage?.[when];
          if (
            results.some(
              (result, index) =>
                (selected[index]?.row || selected[index]?.hook) &&
                judge(when, result, index, wanted).length > 0
            ) ||
            (wantedPage !== undefined && pageProblems(page, wantedPage).length > 0)
          ) {
            settledAt = undefined;
            return undefined;
          }
          // Omitted cases have no arrival to wait for. Give them one collective observation
          // window after the ordinary controls settle, then require the same result on replay.
          const projection = JSON.stringify([
            results.map(({ domId, domDigest, wireKeys }) => [domId, domDigest, wireKeys]),
            ...(keepsPage ? [page] : []),
          ]);
          const now = performance.now();
          if (settledAt === undefined || projection !== previous) {
            settledAt = now;
            previous = projection;
          } else if (!observesAbsence || now - settledAt >= 900) {
            return true;
          }
          return undefined;
        },
        12000,
        view.signal
      );
      settled = true;
    } catch (error) {
      if (!(error instanceof WaitTimeout)) throw error;
    }
    return {
      exposed,
      ids: drawn.map(({ id }) => id),
      replayed: replayedRowIds(drawn, view.frames),
      lines:
        lineOf === undefined
          ? []
          : drawnLines(drawn, currentFrames(view.frames, transport, liveReplay).messages, lineOf),
      results,
      settled,
      capturedFrames: view.frames.length,
      page,
    };
  };
  // Absent from what the view opened on: no frame of the row's own identity and no row of it or
  // of its words (`withheld`). Its heading alone does not count, as a newer row can share it.
  const absent = cases.map((): Baseline => "withheld");
  /** The opening replay without the rows, then presses of "Load earlier turns" back to the
   *  conversation's start, at most `limit`. */
  const observeEarlier = async (transport: "frame" | "replay", limit: number) => {
    const earlier: Omit<EarlierTurns, "opening" | "replay"> = { presses: 0, start: false };
    try {
      // The thread draws the replay before a row can be absent from what it drew.
      await waitFor(
        "the opening replay's rows",
        async (budget) =>
          (await view.rows(budget, false, new Set())).length > 0 ? true : undefined,
        60000,
        view.signal
      );
    } catch (error) {
      if (!(error instanceof WaitTimeout)) throw error;
    }
    const opening = await inspect(transport, absent);
    const opened = replaySize(view.frames);
    try {
      while (earlier.presses < limit) {
        const more = await view.loadEarlier();
        if (more === undefined) break;
        earlier.presses++;
        if (!more) {
          earlier.start = true;
          break;
        }
      }
    } catch (error) {
      view.signal.throwIfAborted();
      earlier.failure = failureStatus(error);
    }
    return { ...earlier, opening, replay: opened };
  };

  const liveEarlier = pages === undefined ? undefined : await observeEarlier(mode, pages);
  const live = await inspect(mode, expected, "beforeReload");
  let replay: Observation | undefined;
  let replayEarlier: EarlierTurns | undefined;
  try {
    await view.reload();
    if (pages !== undefined) replayEarlier = await observeEarlier("replay", pages);
    replay = await inspect("replay", expected, "afterReload");
  } catch (error) {
    view.signal.throwIfAborted();
    if (!(error instanceof WaitTimeout)) throw error;
  }
  view.clearCapture();
  // Each observation with presses, and the cases its settled thread drew below the first row the
  // opening replay drew (`drawnBelowReplay`). A stored Send that replay had no row of is no bound.
  const paged = (
    [
      ["opening replay", liveEarlier, live],
      ["reload replay", replayEarlier, replay],
    ] as const
  ).flatMap(([when, earlier, settledView]) => {
    if (earlier === undefined) return [];
    const below = drawnBelowReplay(
      earlier.opening.replayed,
      settledView?.ids ?? [],
      settledView?.results.map(({ index }) => index) ?? []
    );
    return [{ when, earlier, below }];
  });

  const reports = cases.map((check, index): Report => {
    const { row, hook, tool, bodyRow, attachment } = selected[index] ?? {};
    const before = live.results[index];
    const after = replay?.results[index];
    const wants = expected[index] ?? "shown";
    const failures: string[] = [];
    const unjudged: UnjudgedWords[] = [];
    const record = recorded[index];
    if (typeof record === "string") failures.push(record);
    if (!row && !(baseline && check.hook)) failures.push("no native journal witness");
    if (attachment) failures.push(...attachment.failures);
    if (check.hook && !hook) {
      failures.push(
        isPiModeKind(check.kind)
          ? "no independent Pi mode message_end witness"
          : "no native provider-input hook witness"
      );
    }
    if (hook?.kind === "post-mode context hook") {
      if (
        hook.requests.some(
          (item) =>
            item.modeInputs !== 0 || item.displayMetadataInputs !== 0 || item.bodyMatches.length > 0
        )
      ) {
        failures.push("a post-mode provider request carried prior mode context");
      }
      const ids = hook.displayRecordIds;
      if (
        ids.length !== displayRecordsWanted(baseline, record) ||
        ids.includes("") ||
        new Set(ids).size !== ids.length ||
        hook.modelJournalEntries !== 0
      ) {
        failures.push("the journal did not keep exactly the expected display-only mode records");
      }
    }
    if (check.bodyRow && !bodyRow) failures.push("no linked native body witness");
    if (check.kind === "Dispatch Send" && !check.dispatch) failures.push("no stored Dispatch Send");
    const held = check.heldTurn;
    if (held) {
      const [first, second] = held.steering;
      if (
        held.firstCallId === "" ||
        !held.streaming ||
        held.steering.length !== 2 ||
        first !== held.steer ||
        second !== check.dispatch?.body
      ) {
        failures.push("the Send was not queued behind the steer while the turn ran");
      }
      const { firstResult, steer, secondCall, send, reply } = held.lines;
      const order = [firstResult, steer, secondCall, send, reply];
      if (row?.line !== send || order.some((line, index) => line <= (order[index - 1] ?? 0))) {
        failures.push("the held turn's journal lines are missing or out of order");
      }
    }
    const watch = check.dispatch?.watch;
    const aboveSend = watch?.insertions.filter((insertion) => insertion.aboveSend) ?? [];
    // Checked: drawn once the reader had settled into its window's place, and that place read
    // again after the second frame's layout, in the same window.
    const whileScrolled = aboveSend.filter((insertion) => insertion.window !== null);
    // The pinned baseline's viewer predates the pending Send row, so only the head is held to it,
    // and not on a web that keeps its own place for a Send (`sendPlacement`).
    if (watch && !baseline && sendPlacement) {
      failures.push(...sendWatchProblems(watch, check.heldTurn !== undefined));
    }
    if (check.tool && !tool) failures.push("no exact native tool call ID");
    if (row || hook) {
      const later = pages === undefined ? "" : " and its pages";
      for (const [when, key, observed] of [
        [mode === "frame" ? "live" : `opening replay${later}`, "beforeReload", before],
        [`reload replay${later}`, "afterReload", after],
      ] as const) {
        if (!observed) failures.push(`${when}: no observation`);
        else {
          for (const problem of judge(key, observed, index, expected)) {
            failures.push(`${when}: ${problem}`);
          }
          if (typeof record === "object") {
            const restyled = drawnAsEvent(check, baseline, olderWeb);
            const modelWords = modelWordsOf(check);
            unjudged.push(...unjudgedWords(when, observed, record[key], { restyled, modelWords }));
          }
        }
      }
      for (const { when, earlier, below } of paged) {
        const opening = earlier.opening.results[index];
        if (opening && (opening.count > 0 || opening.transport)) {
          failures.push(`${when}: drawn or sent before Load earlier turns`);
        }
        if (below.has(index)) failures.push(`${when}: drawn below a row the replay drew`);
      }
      if (placedByMain(index)) {
        if (before && after && typeof record === "object") {
          failures.push(...reloadChanges(before, after, record));
        }
      } else if (
        before &&
        after &&
        (before.dispatchKey !== after.dispatchKey ||
          before.domDigest !== after.domDigest ||
          JSON.stringify(before.wireKeys) !== JSON.stringify(after.wireKeys))
      ) {
        failures.push("reload changed a settled wire identity or rendered row");
      }
      // A live Send keeps its local key, so its place, not its key, shows it settled where the
      // replay draws it. A baseline that draws it out of order live and then at its journal place
      // moves it on the reload as part of the defect it witnesses.
      if (
        sendPlacement &&
        check.kind === "Dispatch Send" &&
        wants !== "wrong order" &&
        before &&
        after &&
        before.index !== after.index
      ) {
        failures.push("reload moved the Dispatch Send to another place");
      }
    }
    return {
      afterReload: after,
      baseline: check.baseline,
      beforeReload: before,
      failures,
      kind: check.kind,
      nativeOrder: check.nativeOrder,
      nativeAttachment: check.attachment && {
        kind: check.attachment.kind,
        exactUuidObserved: false,
        beforeReloadMode: mode,
        ...attachment?.receipt,
      },
      operation: check.operation,
      ...(wants === "wrong order" && { orderInversions: { beforeReload: [], afterReload: [] } }),
      ...(pages !== undefined && {
        openingReplay: {
          beforeReload: liveEarlier?.opening.results[index],
          afterReload: replayEarlier?.opening.results[index],
        },
      }),
      phase,
      queue: check.queue,
      heldTurn: check.heldTurn,
      sendWatch: watch && {
        ...watch,
        rowsAboveSend: aboveSend.length,
        rowsAboveSendWhileScrolled: whileScrolled.length,
      },
      source: check.source,
      toolCallId: tool?.id,
      hook: row ? hook : undefined,
      witness: row ? nativeWitness(row) : hook,
      bodyWitness: bodyRow && nativeWitness(bodyRow),
      ...(unjudged.length > 0 && { wordsNotCompared: unjudged }),
    };
  });
  const withIds = selected.map((chosen, index) => {
    const id = cases[index]?.id;
    return { ...chosen, id: typeof id === "string" ? id : chosen.row && id?.(chosen.row) };
  });
  for (const [label, key, observed] of [
    ["before reload", "beforeReload", live.results],
    ["after reload", "afterReload", replay?.results ?? []],
  ] as const) {
    // A web that keeps its own place for a Send (`sendPlacement`) gives the Sends no place here. A
    // case `main` drew stands where `main`'s rows stand (`placedByMain`), so here it stands at its
    // own row alone, against which a Send keeps its journal place.
    const orderable = observed.map((result, index) => {
      if (placedByMain(index)) {
        return { ...result, index: result.rows.find(({ native }) => native)?.index ?? -1 };
      }
      return sendPlacement || !cases[index]?.dispatch ? result : { ...result, index: -1 };
    });
    for (const { previous, current } of journalOrderInversions(withIds, orderable)) {
      if (placedByMain(previous.index) && placedByMain(current.index)) continue;
      const report = reports[current.index];
      const against = cases[previous.index]?.kind;
      // The baseline's known ordering defect is this case's witness; the head still fails it.
      if (report?.orderInversions) {
        report.orderInversions[key].push({
          against,
          againstLine: previous.line,
          againstShown: previous.shown,
          line: current.line,
          shown: current.shown,
        });
      } else {
        report?.failures.push(`${label}: transcript order reversed against ${against}`);
      }
    }
    // Mode metadata can be appended before its host predecessor has been written.
    const nativeOrder = cases
      .flatMap(({ nativeOrder }, index) => {
        const shown = observed[index]?.index ?? -1;
        return nativeOrder !== undefined && shown >= 0 ? [{ index, nativeOrder, shown }] : [];
      })
      .sort((a, b) => a.nativeOrder - b.nativeOrder);
    for (const [index, current] of nativeOrder.entries()) {
      const previous = nativeOrder[index - 1];
      if (previous && previous.shown >= current.shown) {
        reports[current.index]?.failures.push(
          `${label}: native message_end order reversed against ${cases[previous.index]?.kind}`
        );
      }
    }
  }
  for (const report of reports) {
    const inversions = report.orderInversions;
    if (inversions && inversions.beforeReload.length + inversions.afterReload.length === 0) {
      report.failures.push(
        "the baseline was expected to draw this row out of journal order, live or after the reload"
      );
    }
  }
  // Each Send at its native place among every drawn row whose native row the journal holds, the
  // rows of no case among them (`journalLine`), where the web places it as the head does.
  if (lineOf !== undefined && sendPlacement) {
    for (const [label, observation] of [
      ["before reload", live],
      ["after reload", replay],
    ] as const) {
      if (observation === undefined) continue;
      const sends = cases.flatMap((check, index): Placed[] => {
        const row = selected[index]?.row;
        const shown = observation.results[index]?.index ?? -1;
        return check.dispatch && row && shown >= 0 ? [{ line: row.line, index, shown }] : [];
      });
      const misplaced = misplacedAmongRows(sends, observation.ids, observation.lines);
      for (const { index, against } of misplaced) {
        reports[index]?.failures.push(
          against === undefined
            ? `${label}: the Send's row is not drawn from its native journal row`
            : `${label}: drawn out of transcript order against ${against}`
        );
      }
    }
  }
  if (!live.settled || !replay?.settled) {
    reports.push({
      baseline: "shown",
      failures: [
        ...(!live.settled ? ["the live observation did not settle"] : []),
        ...(!replay?.settled ? ["the reload observation did not settle"] : []),
      ],
      kind: "settled conversation",
      operation: "inspect rendered thread",
      phase,
    });
  }
  if (pages !== undefined) {
    const failures: string[] = [];
    const earlierTurns: NonNullable<Report["earlierTurns"]> = {
      beforeReload: undefined,
      afterReload: undefined,
    };
    for (const [key, when, earlier] of [
      ["beforeReload", "opening replay", liveEarlier],
      ["afterReload", "reload replay", replayEarlier],
    ] as const) {
      if (!earlier) {
        failures.push(`${when}: no observation`);
        continue;
      }
      const { opening, presses, start, replay: opened } = earlier;
      earlierTurns[key] = { presses, start, openingRows: opening.ids.length, replay: opened };
      failures.push(...earlierTurnsProblems(when, earlier, historyOffered));
    }
    reports.push({
      baseline: historyOffered ? "shown" : "missing",
      earlierTurns,
      failures,
      kind: "earlier turns",
      operation: "Load earlier turns",
      phase,
    });
  }
  const exposed =
    live.exposed || replay?.exposed || paged.some(({ earlier }) => earlier.opening.exposed);
  if (exposed || globalPrivateValues !== undefined) {
    reports.push({
      baseline: "shown",
      failures: exposed ? ["the stream or thread exposed excluded fixture data"] : [],
      ...(globalPrivateValues !== undefined && {
        privacy: {
          guardedValues: globalGuards.length,
          beforeReloadFrames: live.capturedFrames,
          afterReloadFrames: replay?.capturedFrames ?? 0,
          wholeDom: true as const,
          allFrameKinds: true as const,
        },
      }),
      kind: "guarded content",
      operation: "inspect rendered thread",
      phase,
    });
  }
  if (keepsPage) {
    const throughPages = pages === undefined ? "" : " and its pages";
    const pageFailures =
      reference === undefined
        ? []
        : recordedPage === undefined
          ? ["the reference run recorded no rows of this phase's page"]
          : [
              ...pageProblems(live.page, recordedPage.beforeReload).map(
                (problem) =>
                  `${mode === "frame" ? "live" : "opening replay"}${throughPages}: ${problem}`
              ),
              ...(replay !== undefined && recordedPage.afterReload !== undefined
                ? pageProblems(replay.page, recordedPage.afterReload).map(
                    (problem) => `reload replay${throughPages}: ${problem}`
                  )
                : []),
            ];
    reports.push({
      baseline: "shown",
      failures: pageFailures,
      kind: PAGE_ROWS,
      operation: "inspect rendered thread",
      page: { beforeReload: live.page, ...(replay !== undefined && { afterReload: replay.page }) },
      phase,
    });
  }
  for (const [index, report] of reports.entries()) {
    if (report.failures.length === 0) {
      // A report this phase appended after its cases is judged by its own expectation, and a case
      // judged against `main`'s own drawing passes as what `main` drew of it.
      let wants = expected[index] ?? report.baseline;
      const record = recorded[index];
      if (typeof record === "object") {
        const drawn = record.beforeReload.count > 0 || record.afterReload.count > 0;
        wants = drawn ? "shown" : report.baseline === "withheld" ? "withheld" : "missing";
      }
      report.verdict =
        wants === "missing"
          ? "omission witnessed"
          : wants === "wrong source"
            ? "misattribution witnessed"
            : wants === "withheld"
              ? "withheld"
              : wants === "wrong order"
                ? "ordering defect witnessed"
                : "shown";
    }
  }
  return reports;
}
