import {
  AGENT_STREAM_SOURCE_HEADING_SUFFIX,
  agentStreamCardOrigin,
  isAgentStreamEventId,
  isAgentStreamPiCardId,
} from "@legion/contracts";
import { isRenderableFrame } from "../../../packages/dispatch/web/src/features/agent-view/renderable-frame";
import { type DispatchLogLine, dispatchLogLine } from "./dispatch-log-line";
import {
  type AttachmentExpectation,
  type AttachmentReceipt,
  containsPrivatePath,
  type ExpectedClaudeAttachment,
  expectedClaudeAttachment,
} from "./live-conversation-attachments";
import type {
  ConversationPage,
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
  type Journal,
  type PiModeKind,
  piInstructionMarker,
  piLongTail,
  piModePrefixChars,
  piRawMarker,
  readObject,
  type TranscriptRow,
  text,
  WaitTimeout,
  waitFor,
  within,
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
type Tool = { name: string; command: string; id: string } & (
  | { kind: "call" }
  | { kind: "result"; output: string }
);
type QueueWitness = { eventId: string; callId: string; callRow: string; bridgeLogLine: number };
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
  baselinePersonId?: (row: TranscriptRow, at: unknown) => string;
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
  carriers?: (rows: TranscriptRow[]) => TranscriptRow[];
  queue?: QueueWitness;
  heldTurn?: HeldTurnWitness;
  reasoning?: boolean;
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
};
type Captured = { messages: Map<string, Fields>; results: Map<string, Fields> };
type Observation = {
  exposed: boolean;
  results: Result[];
  settled: boolean;
  capturedFrames: number;
  ids: string[];
  replayed: string[];
  lines: (number | undefined)[];
};
type EarlierTurns = {
  opening: Observation;
  presses: number;
  start: boolean;
  failure?: string;
};

export const DISPATCH_ANSWER = "CONVERSATION-DISPATCH-ANSWER-PRIVATE";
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
const asText = (parts: Fields[]) =>
  parts.filter((part) => part.type === "text").map((part) => text(part.text));

export type LiteralInput = {
  body: string;
  nativeId?: string;
  uuid?: string;
  dispatchMessageId?: string;
};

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

const dispatchKey = (row: Row) => row.dispatchTurn ?? row.id;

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

type Placed = { line: number; index: number; shown: number };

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

type DrawnAt = readonly [name: string, at: readonly number[]];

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

function typedTerminal(check: Check, row: TranscriptRow | undefined): boolean {
  const item = fields(fields(row?.payload).item);
  return (
    check.dispatch === undefined &&
    check.personText !== undefined &&
    item.type === "UserMessage" &&
    text(item.client_id) !== ""
  );
}

function drawnAsEvent(check: Check, baseline: boolean, olderWeb: boolean): boolean {
  return check.source !== undefined && !olderWeb && (!baseline || check.piCard === true);
}

function firstLine(row: Row): string {
  const words = (row.text.find((part) => part.trim() !== "") ?? "").trimStart();
  const end = words.indexOf("\n");
  return normalize(end < 0 ? words : words.slice(0, end));
}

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
  olderWeb: boolean
): Result {
  const { row, hook, tool, body } = selected;
  if (!row && !hook) {
    return { count: 0, index: -1, source: false, wireKeys: [], transport: false };
  }
  const nativeId = typeof check.id === "string" ? check.id : row && check.id?.(row);
  const baselinePersonId = expected === "wrong source" ? check.baselinePersonId : undefined;
  const event = check.source !== undefined;
  const styledEvent = drawnAsEvent(check, baseline, olderWeb);
  const legacyEvent = event && olderWeb && !baseline;
  const uuid = text(row?.uuid);
  const dispatch = check.dispatch;
  const typed = typedTerminal(check, row);
  const marker = check.marker;
  const attachmentWords =
    expected === "missing" && check.attachment?.version !== undefined
      ? check.attachment.first
      : undefined;
  const matchesMarker = (part: string): boolean =>
    marker !== undefined && (check.exactPart === marker ? part === marker : part.includes(marker));
  const label = check.source === undefined ? undefined : `${check.source}:`;
  const modeEnd = hook?.kind === "native message_end" ? hook : undefined;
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
    const parts = blocks(message.parts);
    if (tool) {
      return parts.some((part) => part.type === "tool-call" && part.toolCallId === tool.id);
    }
    const nativeMatch =
      (nativeId !== undefined && message.id === nativeId) ||
      (row && baselinePersonId && message.id === baselinePersonId(row, message.at)) ||
      ((event || expected === "missing") && uuid !== "" && text(message.id).endsWith(`:${uuid}`));
    if (typed) return nativeMatch;
    if (
      nativeMatch ||
      matchesMissingSource(parts[0]?.text) ||
      (attachmentWords !== undefined &&
        message.role === "user" &&
        asText(parts).some((part) => part.includes(attachmentWords))) ||
      (dispatch &&
        (message.dispatchMessageId === dispatch.id ||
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
      (event || !isAgentStreamEventId(text(message.id))) &&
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
  const matchesDom = rows.flatMap((shown, index) => {
    if (ids.has(shown.id) || (nativeId !== undefined && shown.id === nativeId)) return [index];
    if (
      dispatch &&
      expected !== "missing" &&
      expected !== "withheld" &&
      dispatchKey(shown) === `dispatch:${dispatch.id}`
    ) {
      return [index];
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
    const separateEvent = !event && isAgentStreamEventId(shown.id);
    if (
      (marker !== undefined &&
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
      const card = dom.tools[slot];
      const args = text(call?.argsText);
      source =
        ids.has(dom.id) &&
        dom.model !== "" &&
        dom.model === message.model &&
        callParts.filter((part) => part.toolCallId === tool.id).length === 1 &&
        call?.toolName === tool.name &&
        readObject(args).command === tool.command &&
        card?.name === tool.name &&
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
      source = isEventFrame() && dom.id === nativeId && firstLine(dom) === label;
    } else if (baselinePersonId && row) {
      source =
        message.role === "user" &&
        message.dispatchMessageId === undefined &&
        message.id === baselinePersonId(row, message.at) &&
        dom.id === message.id &&
        parts.length === 1 &&
        parts[0]?.type === "text" &&
        body?.length === 1 &&
        first === body[0] &&
        domText.join(" ") === normalize(check.personText ?? body[0] ?? "");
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
      source =
        message.role === "user" &&
        message.dispatchMessageId === dispatch.id &&
        (nativeId === undefined || message.id === nativeId) &&
        parts.length === 1 &&
        parts[0]?.type === "text" &&
        first === dispatch.body &&
        dispatchKey(dom) === `dispatch:${dispatch.id}` &&
        domText.join(" ") === normalize(dispatch.body);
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
          (wireText.includes(check.exactPart) && domText.includes(normalize(check.exactPart)))) &&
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
  const shownWords =
    dom?.testId === eventRow ? [dom.event.source ?? "", dom.event.body ?? ""] : dom?.text;
  let words: Result["words"];
  if (shownWords !== undefined && wire) {
    const drawn = normalize(shownWords.join(" "));
    const frameWords = wireText.join("\n");
    words = {
      frame: digest(frameWords),
      drawn: digest(drawn),
      own: drawn === normalize(frameWords),
    };
  }
  return {
    count: matchesDom.length,
    index,
    source,
    wireKeys: [...ids].sort(),
    transport: tool?.kind === "result" ? resultFrame !== undefined : matches.length > 0,
    ...(dom && { domId: dom.id, dispatchKey: dispatchKey(dom), style: dom.testId }),
    ...(words && { words }),
    ...((check.foldLong || check.foldInitially) &&
      dom && {
        bodyLength: dom.event.body?.length ?? 0,
        openedFromFolded,
      }),
    ...(projected && { domDigest: digest(projected) }),
    ...(carried !== undefined && { carried }),
  };
}

type Result = {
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
  style?: string;
  words?: { frame: string; drawn: string; own: boolean };
  carried?: string[];
};

function nativeWitness(row: TranscriptRow): NativeWitness {
  return {
    id: text(row.id) || text(row.uuid) || undefined,
    kind: "journal",
    line: row.line,
    type: text(row.type),
  };
}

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
    | "runtime cannot produce";
  beforeReload?: Result;
  afterReload?: Result;
  orderInversions?: { beforeReload: OrderInversion[]; afterReload: OrderInversion[] };
  openingReplay?: { beforeReload?: Result; afterReload?: Result };
  earlierTurns?: Record<
    "beforeReload" | "afterReload",
    { presses: number; start: boolean; openingRows: number } | undefined
  >;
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
  evidence?: Record<string, unknown>;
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
  return failures;
}

export function stillUndrawn(
  check: Check,
  selected: Selected,
  rows: Row[],
  frames: Captured,
  expected: Baseline,
  modeIds: ReadonlySet<string>,
  baseline: boolean,
  olderWeb: boolean
): boolean {
  if (selected.row === undefined && selected.hook === undefined) return false;
  const result = assess(check, selected, rows, frames, expected, modeIds, baseline, olderWeb);
  return result.count === 0 || (check.dispatch !== undefined && !result.transport);
}

export function referenceProblems(
  observed: Result,
  recorded: Result,
  { restyled, modelWords }: { restyled: boolean; modelWords: boolean }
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
  if (observed.count !== 1) failures.push(`${observed.count} matching rendered rows, expected one`);
  if (observed.wireKeys.length > 1) failures.push("duplicate wire identities");
  if (observed.count === 0) return failures;
  if (restyled) {
    if (!observed.source) failures.push("wrong frame shape, source or rendered content");
    return failures;
  }
  if (recorded.source && !observed.source) {
    failures.push("wrong frame shape, source or rendered content");
  }
  if (observed.style !== recorded.style) {
    failures.push(`drawn as ${observed.style}, where main's web draws ${recorded.style}`);
  }
  const [mine, main] = [observed.words, recorded.words];
  if (
    mine !== undefined &&
    main !== undefined &&
    (mine.frame === main.frame ? mine.drawn !== main.drawn : !modelWords && mine.own !== main.own)
  ) {
    failures.push("drawn in other words than main's web draws");
  }
  return failures;
}

function recordedResult(value: unknown): Result | undefined {
  const { count, index, source, transport, wireKeys, style, words } = fields(value);
  if (
    typeof count !== "number" ||
    typeof index !== "number" ||
    typeof source !== "boolean" ||
    typeof transport !== "boolean" ||
    !Array.isArray(wireKeys) ||
    (count > 0 && typeof style !== "string")
  ) {
    return undefined;
  }
  const recorded: Result = { count, index, source, transport, wireKeys: wireKeys.map(text) };
  if (typeof style === "string") recorded.style = style;
  const { frame, drawn, own } = fields(words);
  if (typeof frame === "string" && typeof drawn === "string" && typeof own === "boolean") {
    recorded.words = { frame, drawn, own };
  }
  return recorded;
}

type ReferenceCase = { beforeReload: Result; afterReload: Result };

export class MainReference {
  readonly path: string;
  readonly revision: string;
  private readonly cases = new Map<string, Fields[]>();
  private readonly taken = new Map<string, number>();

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
      if (item.witness === undefined && item.beforeReload === undefined) continue;
      const key = JSON.stringify([text(item.phase), text(item.kind), text(item.operation)]);
      const items = this.cases.get(key);
      if (items) items.push(item);
      else this.cases.set(key, [item]);
    }
    if (this.cases.size === 0) throw new Error(`${path} records no case`);
  }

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
    return { beforeReload, afterReload };
  }

  untaken(): number {
    let left = 0;
    for (const [key, items] of this.cases) {
      left += Math.max(0, items.length - (this.taken.get(key) ?? 0));
    }
    return left;
  }
}

function refusedStatus(parsed: DispatchLogLine): boolean {
  const status = Number(parsed.fields.status);
  return status >= 400 && status <= 599;
}
export function dispatchLogRefusals(log: string): string[] {
  return log.split("\n").filter((line) => {
    const parsed = dispatchLogLine(line);
    if (parsed === undefined) return false;
    return (
      parsed.severity === "ERROR" ||
      (parsed.severity === "WARNING" && /agent|frame|stream/i.test(line)) ||
      refusedStatus(parsed)
    );
  });
}

export type HistoryProbeRecord = Pick<
  ConversationPage,
  "errors" | "historyProbeErrors" | "historyProbeResponses" | "historyProbeFailures" | "session"
>;

export function historyProbeExcused(page: Omit<HistoryProbeRecord, "session">): boolean {
  const refusals = page.historyProbeResponses.filter(({ status }) => status === 409).length;
  return (
    page.errors.length === page.historyProbeErrors.length &&
    page.historyProbeErrors.length === refusals &&
    page.historyProbeFailures.length === 0 &&
    page.historyProbeResponses.every(
      ({ status }) => status === 409 || (status >= 200 && status < 300)
    )
  );
}

export function historyProbesOwed(
  inFlight: readonly string[],
  page: Pick<HistoryProbeRecord, "historyProbeErrors" | "historyProbeResponses">
): string[] {
  const logged = page.historyProbeResponses.filter(({ status }) => status >= 400).length;
  const errorsToCome = logged - page.historyProbeErrors.length;
  return [
    ...inFlight.map((url) => `the history probe ${url} has no answer and no failure`),
    ...(errorsToCome > 0
      ? [`history probe answers of 400 or more with no console error: ${errorsToCome}`]
      : []),
  ];
}

export type WatchedRow = { id: string; text: string };

export type DoubledMarker = { change: number; at: number; marker: string; ids: string[] };

export type RowWatch = {
  markers: readonly string[];
  changes: number;
  seen: Record<string, number>;
  doubled: DoubledMarker[];
};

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

function stringLeaves(value: unknown): string {
  if (typeof value === "string") return value;
  return value !== null && typeof value === "object"
    ? Object.values(value).map(stringLeaves).join("\n")
    : "";
}

export function failureStatus(error: unknown): string {
  return (error instanceof Error ? error.message.split("\n", 1)[0] : "") || "failed";
}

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

export type SendTake = { line: number | null; next: number | null; journalAtBinding: number };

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
    const taken = take.line ?? Number.POSITIVE_INFINITY;
    const next = take.next ?? Number.POSITIVE_INFINITY;
    const waited = taken > take.journalAtBinding;
    for (const [index, key] of turn.ids.entries()) {
      if (index === turn.index) continue;
      const side = index < turn.index ? "above" : "below";
      let place: number | "pressed" | "waiting" | undefined;
      if (key.startsWith("dispatch:") || key.startsWith("send:")) {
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
  historyOffered: boolean,
  undrawn: boolean
): string[] {
  const failures: string[] = [];
  if (failure !== undefined) failures.push(`${when}: ${failure}`);
  if (opening.ids.length === 0) {
    failures.push(`${when}: the thread drew no rows`);
  } else if (opening.replayed.length === 0) {
    failures.push(`${when}: the thread drew no row of the session's replay`);
  }
  if (!historyOffered) {
    if (presses > 0) failures.push(`${when}: a press of Load earlier turns read a page`);
  } else if (presses === 0) {
    failures.push(`${when}: no press of Load earlier turns read a page`);
  } else if (!start && undrawn) {
    failures.push(`${when}: earlier turns were still offered after ${presses} presses`);
  }
  return failures;
}

export async function checkPhase({
  view,
  journal,
  scope,
  phase,
  cases,
  mode,
  baseline,
  rejectPiAnswerLists = false,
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
  rejectPiAnswerLists?: boolean;
  globalPrivateValues?: readonly string[];
  pages?: number;
  historyOffered?: boolean;
  journalLine?: (rows: TranscriptRow[]) => (frameId: string) => number | undefined;
  reference?: MainReference;
  liveReplay?: boolean;
}): Promise<Report[]> {
  const expected = cases.map((check): Baseline => {
    if (!baseline && check.baseline !== "withheld") return "shown";
    return reference !== undefined && check.baseline === "wrong order" ? "shown" : check.baseline;
  });
  const recorded: (ReferenceCase | string | undefined)[] =
    reference === undefined ? [] : cases.map((check) => reference.take(phase, check));
  let selected: Selected[] = [];
  let excludedIds = new Set<string>();
  let journalRows: TranscriptRow[] = [];
  try {
    await waitFor(
      "this phase's native witnesses",
      async () => {
        const rows = scope(await journal.read());
        journalRows = rows;
        excludedIds = new Set(
          rows.flatMap((row) => {
            const id = text(row.uuid) || text(row.id);
            if (!id) return [];
            const message = fields(row.message);
            const parts = blocks(message.content);
            const toolOutput =
              message.role === "toolResult" ||
              (parts.length > 0 && parts.every((part) => part.type === "tool_result"));
            const terminal =
              baseline && /^<local-command-(?:stdout|stderr)>/.test(text(message.content));
            return toolOutput || terminal ? [id] : [];
          })
        );
        selected = await Promise.all(
          cases.map(async (check) => {
            const row = check.select?.(rows);
            const bodyRow = row && check.bodyRow?.(row, rows);
            const bodyInput = check.bodyRow ? bodyRow : row;
            const attachment =
              row && check.attachment ? expectedClaudeAttachment(row, check.attachment) : undefined;
            return {
              hook: await check.hook?.(rows),
              row,
              tool: row && check.tool?.(row, rows),
              body: attachment?.body ?? (bodyInput && check.eventBody?.(bodyInput)),
              attachment,
              bodyRow,
              carriers: check.carriers?.(rows),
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
  const reveals = (found: ExpectedClaudeAttachment | undefined, value: string) =>
    found !== undefined &&
    (found.privateValues.some((path) => containsPrivatePath(value, path)) ||
      found.guardValues.some((guard) => value.includes(guard)));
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
        (marker) => value.includes(marker) && !(marker === DISPATCH_ANSWER && /^c\d+:/.test(id))
      )) ||
    (!baseline &&
      rejectPiAnswerLists &&
      (value.includes("Envoy Dispatch answers context") ||
        value.includes("[Dispatch: what people wrote to this session in the last 72 hours,") ||
        value.includes(
          "[Dispatch: people's answers from the last 72 hours could not be read ("
        ))) ||
    (!baseline &&
      value.includes(LEGACY_TASK) &&
      taskBookkeeping.some((marker) => value.includes(marker)));
  const expandTools = cases.some((check) => check.tool !== undefined);
  const olderWeb = view.olderDispatch;
  const sendPlacement = baseline || !olderWeb;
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
    if (typeof record === "string") return [];
    const check = cases[index];
    return referenceProblems(result, record[when], {
      restyled: check !== undefined && drawnAsEvent(check, baseline, olderWeb),
      modelWords: check?.role === "assistant" || check?.tool !== undefined,
    });
  };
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
    try {
      await waitFor(
        "the browser to draw this phase's settled rows",
        async (budget) => {
          const frames = currentFrames(view.frames, transport, liveReplay);
          const rows = await view.rows(budget, expandTools, eventIds);
          drawn = rows;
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
          results = cases.map((check, index) =>
            assess(
              check,
              selected[index] ?? {},
              rows,
              frames,
              wanted[index] ?? "shown",
              modeIds,
              baseline,
              olderWeb
            )
          );
          exposed ||= rows.some((row) => {
            const value = [row.event.source, row.event.body, ...row.text].join("\n");
            if (value.includes(piInstructionMarker)) return true;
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
          if (
            results.some(
              (result, index) =>
                (selected[index]?.row || selected[index]?.hook) &&
                judge(when, result, index, wanted).length > 0
            )
          ) {
            settledAt = undefined;
            return undefined;
          }
          const projection = JSON.stringify(
            results.map(({ domId, domDigest, wireKeys }) => [domId, domDigest, wireKeys])
          );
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
    };
  };
  const absent = cases.map((): Baseline => "withheld");
  const observeEarlier = async (transport: "frame" | "replay", limit: number) => {
    const earlier: Omit<EarlierTurns, "opening"> = { presses: 0, start: false };
    try {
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
    try {
      while (earlier.presses < limit) {
        const frames = currentFrames(view.frames, transport);
        const rows = await within(
          "the thread's rows",
          (budget) => view.rows(budget, false, new Set()),
          15000,
          view.signal
        );
        const undrawn = cases.some((check, index) =>
          stillUndrawn(
            check,
            selected[index] ?? {},
            rows,
            frames,
            expected[index] ?? "shown",
            modeIds,
            baseline,
            olderWeb
          )
        );
        if (!undrawn) break;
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
    return { ...earlier, opening };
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
        ids.length !== (baseline ? 0 : 3) ||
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
    const whileScrolled = aboveSend.filter((insertion) => insertion.window !== null);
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
        }
      }
      for (const { when, earlier, below } of paged) {
        const opening = earlier.opening.results[index];
        if (opening && (opening.count > 0 || opening.transport)) {
          failures.push(`${when}: drawn or sent before Load earlier turns`);
        }
        if (below.has(index)) failures.push(`${when}: drawn below a row the replay drew`);
      }
      if (
        before &&
        after &&
        (before.dispatchKey !== after.dispatchKey ||
          before.domDigest !== after.domDigest ||
          JSON.stringify(before.wireKeys) !== JSON.stringify(after.wireKeys))
      ) {
        failures.push("reload changed a settled wire identity or rendered row");
      }
      if (
        sendPlacement &&
        check.kind === "Dispatch Send" &&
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
    const orderable = observed.map((result, index) =>
      sendPlacement || !cases[index]?.dispatch ? result : { ...result, index: -1 }
    );
    for (const { previous, current } of journalOrderInversions(withIds, orderable)) {
      const report = reports[current.index];
      const against = cases[previous.index]?.kind;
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
    for (const report of reports) {
      if (report.orderInversions?.[key].length === 0) {
        report.failures.push(
          `${label}: the baseline was expected to draw this row out of journal order`
        );
      }
    }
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
    for (const [key, when, earlier, settledView] of [
      ["beforeReload", "opening replay", liveEarlier, live],
      ["afterReload", "reload replay", replayEarlier, replay],
    ] as const) {
      if (!earlier) {
        failures.push(`${when}: no observation`);
        continue;
      }
      const { opening, presses, start } = earlier;
      earlierTurns[key] = { presses, start, openingRows: opening.ids.length };
      const undrawn =
        settledView?.results.some(
          (result, index) => (selected[index]?.row || selected[index]?.hook) && result.count === 0
        ) ?? false;
      failures.push(...earlierTurnsProblems(when, earlier, historyOffered, undrawn));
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
  for (const [index, report] of reports.entries()) {
    if (report.failures.length === 0) {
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
