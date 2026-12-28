import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_TRANSCRIPT_SEQ,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
} from "@legion/contracts";
import type { AgentStreamImagePiece } from "@legion/contracts/agent-stream-tools";
import {
  type CallSettling,
  type FrameOf,
  keyFor,
  type RingEntry,
  readMessage,
} from "./agent-stream-frames";
import {
  fitHistoryFrame,
  imageCursor,
  JSON_ARRAY_BYTES,
  MAX_HISTORY_FRAME_BYTES,
  readAdapterCursor,
  readImageCursor,
} from "./agent-stream-history";

export interface HistoryAnswerer {
  readonly secret: Uint8Array;
  readonly watched: () => boolean;
  readonly history: (
    sessionID: string,
    before: string
  ) => Promise<AgentStreamHistoryPage | undefined>;
  readonly answerCursor:
    | ((sessionID: string, body: string) => Promise<AgentStreamHistoryPage | undefined>)
    | undefined;
  readonly imageData:
    | ((sessionID: string, locator: string) => Promise<string | undefined>)
    | undefined;
}

const IMAGE_PIECE_CHARS = Math.floor((AGENT_STREAM_LIMITS.historyBytes - 1024) / 4) * 4;

export function buildAdapterPage(
  frameFor: FrameOf,
  sessionID: string,
  messages: readonly unknown[],
  earlier: (start: number) => string | undefined,
  ended: boolean
): { readonly page: AgentStreamHistoryPage; readonly start: number } {
  const entries: (RingEntry | undefined)[] = [];
  const answered = new Map<string, number>();
  let newest: number | undefined;
  for (const raw of messages) {
    const read = readMessage(raw, newest === undefined ? 0 : newest + 1);
    const message =
      read === null
        ? null
        : {
            ...read,
            timestamp: newest === undefined ? read.timestamp : Math.max(read.timestamp, newest + 1),
          };
    const key = message === null ? null : keyFor(message);
    if (message === null || key === null) {
      entries.push(undefined);
      continue;
    }
    newest = message.timestamp;
    if (message.role === "toolResult" && message.toolCallId !== undefined) {
      answered.set(message.toolCallId, message.timestamp);
    }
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
  const settling: CallSettling = {
    answered: (id, callAt) => (answered.get(id) ?? -Infinity) >= callAt,
    through: ended ? Number.POSITIVE_INFINITY : undefined,
  };
  const frames: AgentStreamFrame[] = [];
  let bytes = JSON_ARRAY_BYTES;
  let start = entries.length;
  let before = entries.length;
  for (let index = entries.length - 1; index >= 0; index -= 1) {
    if (frames.length >= AGENT_STREAM_LIMITS.historyMessages) break;
    const entry = entries[index];
    const built =
      entry === undefined
        ? undefined
        : frameFor(entry, undefined, settling, {
            page: "earlier",
            remainingBytes:
              frames.length === 0 ? undefined : AGENT_STREAM_LIMITS.historyBytes - bytes - 1,
          });
    if (built === null) break;
    if (built !== undefined) {
      const { bytes: size, frame } = fitHistoryFrame(built);
      if (size <= MAX_HISTORY_FRAME_BYTES) {
        const cost = size + (frames.length > 0 ? 1 : 0);
        if (bytes + cost > AGENT_STREAM_LIMITS.historyBytes) break;
        bytes += cost;
        frames.push(frame);
        start = index;
      }
    }
    before = index;
  }
  frames.reverse();
  const cursor = before > 0 ? earlier(before) : undefined;
  return {
    page: {
      frames,
      kind: "history",
      session_id: sessionID,
      v: AGENT_STREAM_PROTOCOL,
      ...(cursor === undefined ? {} : { earlier: cursor }),
    },
    start,
  };
}

export async function answerHistoryRequest(
  answerer: HistoryAnswerer,
  sessionID: string,
  before: string
): Promise<AgentStreamHistoryPage | AgentStreamImagePiece | undefined> {
  const image = readImageCursor(answerer.secret, before);
  if (image !== undefined) return imagePiece(answerer, sessionID, image.locator, image.offset);
  const minted = readAdapterCursor(answerer.secret, before);
  if (minted === undefined) return answerer.history(sessionID, before);
  if (!answerer.watched()) return undefined;
  const answer = await answerer.answerCursor?.(sessionID, minted);
  return answerer.watched() ? answer : undefined;
}

async function imagePiece(
  answerer: HistoryAnswerer,
  sessionID: string,
  locator: string,
  offset: number
): Promise<AgentStreamImagePiece | undefined> {
  if (!answerer.watched()) return undefined;
  const data = await answerer.imageData?.(sessionID, locator);
  if (data === undefined || !answerer.watched() || (offset > 0 && offset >= data.length)) {
    return undefined;
  }
  const following = offset + IMAGE_PIECE_CHARS;
  const next =
    following < data.length ? imageCursor(answerer.secret, locator, following) : undefined;
  if (following < data.length && next === undefined) return undefined;
  return {
    frames: [],
    image: { data: data.slice(offset, following), ...(next === undefined ? {} : { next }) },
    kind: "history",
    session_id: sessionID,
    v: AGENT_STREAM_PROTOCOL,
  };
}
