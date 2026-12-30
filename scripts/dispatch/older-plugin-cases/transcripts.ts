import { z } from "zod";
import { CARD_ROLES, type Card, cardsOf } from "./cards.ts";
import { DATABASE_VARIABLE } from "./dispatch-records.ts";
import { grouped } from "./grouped.ts";
import { type PersonTurn, personTurnsOf, TURN_ROLES } from "./person-turns.ts";
import type { StoredSession } from "./rule.ts";
import type { ConversationRow } from "./turns.ts";

export type SessionHead = Omit<StoredSession, "cards">;

export interface SecondRead {
  readonly session: StoredSession;
  readonly conversation: readonly ConversationRow[];
}

export interface StoredDelivery {
  readonly sessionId: string;
  readonly at: string;
  readonly role: string;
  readonly text: string;
}

export interface TranscriptSource {
  heads(sessionIds: readonly string[]): Promise<SessionHead[]>;
  deliveries(sessionIds: readonly string[], from: string): AsyncIterable<StoredDelivery>;
  prompts(sessionIds: readonly string[], from: string): AsyncIterable<StoredDelivery>;
  conversations(
    sessionIds: readonly string[],
    from: string
  ): Promise<Map<string, ConversationRow[]>>;
}

const SESSIONS_A_QUERY = 200;
export const SESSIONS_AT_A_TIME = 20;

const Head = z.object({
  id: z.string(),
  host: z.string(),
  cwd: z.string().nullable(),
  format: z.string(),
  parent: z.string().nullable(),
  startedAt: z.string().nullable(),
  endedAt: z.string().nullable(),
  openCallAt: z.string().nullable(),
});
const Delivery = z.object({
  sessionId: z.string(),
  at: z.string(),
  role: z.string(),
  text: z.string(),
});
const Conversation = z.object({
  sessionId: z.string(),
  at: z.string(),
  kind: z.string(),
  role: z.string(),
});

async function* tqLines(statement: string): AsyncGenerator<string> {
  const child = Bun.spawn(["tq", "sql", "--format", "JSONEachRow", "-"], {
    env: { ...process.env, [DATABASE_VARIABLE]: undefined },
    stdin: new Blob([statement]),
    stdout: "pipe",
    stderr: "pipe",
  });
  const stderr = new Response(child.stderr).text();
  const decoder = new TextDecoder();
  let rest = "";
  for await (const chunk of child.stdout) {
    const lines = (rest + decoder.decode(chunk, { stream: true })).split("\n");
    rest = lines.pop() ?? "";
    yield* lines;
  }
  const code = await child.exited;
  if (code !== 0) throw new Error(`tq sql exited ${code}: ${(await stderr).trim()}`);
  if (rest !== "") throw new Error("tq sql ended inside a row");
}

const copyWithoutTheRow = <Part>(part: Part): Part => structuredClone(part);

const quoted = (value: string): string =>
  `'${value.replaceAll("\\", "\\\\").replaceAll("'", "\\'")}'`;
const utc = (column: string): string =>
  `concat(replaceOne(toString(toTimeZone(${column}, 'UTC')), ' ', 'T'), 'Z')`;
const since = (from: string): string => `parseDateTime64BestEffort(${quoted(from)}, 3, 'UTC')`;

const inRoles = (roles: readonly string[]): string => `role IN (${roles.map(quoted).join(", ")})`;
const HOLDS_A_CARD = `${inRoles(CARD_ROLES)} AND position(text, 'envoy:') > 0`;
const OF_THE_CONVERSATION = `(kind IN ('user', 'assistant', 'tool_result', 'thinking', 'error')
  OR role IN ('custom:envoy-message', 'custom:async-result', 'user:meta'))`;

export function transcriptStore(): TranscriptSource {
  async function* rows<T>(
    row: z.ZodType<T>,
    sessionIds: readonly string[],
    statement: (sessions: string) => string
  ): AsyncGenerator<T> {
    for (let start = 0; start < sessionIds.length; start += SESSIONS_A_QUERY) {
      const sessions = sessionIds.slice(start, start + SESSIONS_A_QUERY).map(quoted);
      for await (const line of tqLines(statement(sessions.join(", ")))) {
        yield row.parse(JSON.parse(line));
      }
    }
  }
  const texts = (sessionIds: readonly string[], from: string, which: string) =>
    rows(
      Delivery,
      sessionIds,
      (sessions) => `
          SELECT session_id AS sessionId, ${utc("ts")} AS at, role, text FROM messages
          WHERE session_id IN (${sessions}) AND ts >= ${since(from)} AND ${which}
          ORDER BY session_id, seq`
    );
  return {
    heads: (sessionIds) =>
      Array.fromAsync(
        rows(
          Head,
          sessionIds,
          (sessions) => `
          SELECT s.session_id AS id, s.host AS host, nullIf(s.cwd, '') AS cwd, s.format AS format,
            nullIf(s.parent_session, '') AS parent, ${utc("s.started_at")} AS startedAt,
            ${utc("s.ended_at")} AS endedAt, c.openCallAt AS openCallAt
          FROM sessions_latest AS s
          LEFT JOIN (SELECT session_id, toNullable(${utc("max(started_at)")}) AS openCallAt
            FROM calls WHERE session_id IN (${sessions}) AND ended_at IS NULL
            GROUP BY session_id) AS c ON c.session_id = s.session_id
          WHERE s.session_id IN (${sessions})`
        )
      ),
    deliveries: (sessionIds, from) => texts(sessionIds, from, HOLDS_A_CARD),
    prompts: (sessionIds, from) => texts(sessionIds, from, inRoles(TURN_ROLES)),
    async conversations(sessionIds, from) {
      const read = await Array.fromAsync(
        rows(
          Conversation,
          sessionIds,
          (sessions) => `
          SELECT sessionId, at, kind, role FROM (
            SELECT session_id AS sessionId, seq, ${utc("ts")} AS at, kind, role FROM messages
            WHERE session_id IN (${sessions}) AND ts >= ${since(from)} AND ${OF_THE_CONVERSATION}
            UNION ALL
            SELECT * FROM (
              SELECT session_id AS sessionId, seq, ${utc("ts")} AS at, kind, role FROM messages
              WHERE session_id IN (${sessions}) AND ts < ${since(from)} AND ${OF_THE_CONVERSATION}
              ORDER BY seq DESC LIMIT 1 BY session_id)
          ) ORDER BY sessionId, seq`
        )
      );
      return grouped(read, (row) => row.sessionId);
    },
  };
}

async function rowsOfPosts<Part>(
  rows: AsyncIterable<StoredDelivery>,
  heads: ReadonlyMap<string, SessionHead>,
  known: ReadonlyMap<string, ReadonlySet<string>>,
  partsOf: (format: string, row: StoredDelivery) => readonly Part[],
  namesOf: (part: Part) => readonly (string | undefined)[]
): Promise<Map<string, Part[]>> {
  const kept = new Map<string, Part[]>([...heads.keys()].map((id) => [id, []]));
  for await (const row of rows) {
    const own = known.get(row.sessionId);
    for (const part of partsOf(heads.get(row.sessionId)?.format ?? "", row)) {
      if (namesOf(part).some((name) => name !== undefined && own?.has(name))) {
        kept.get(row.sessionId)?.push(copyWithoutTheRow(part));
      }
    }
  }
  return kept;
}

const readCards = (
  source: TranscriptSource,
  heads: ReadonlyMap<string, SessionHead>,
  names: ReadonlyMap<string, ReadonlySet<string>>,
  from: string
): Promise<Map<string, Card[]>> =>
  rowsOfPosts(source.deliveries([...heads.keys()], from), heads, names, cardsOf, (card) => [
    card.commentId,
    card.eventId,
    card.askId,
  ]);

export function readTurns(
  source: TranscriptSource,
  sessions: readonly SessionHead[],
  idsAndDigests: ReadonlyMap<string, ReadonlySet<string>>,
  from: string
): Promise<Map<string, PersonTurn[]>> {
  const heads = new Map(sessions.map((session) => [session.id, session]));
  const rows = source.prompts([...heads.keys()], from);
  return rowsOfPosts(rows, heads, idsAndDigests, personTurnsOf, (turn) => [
    turn.postId,
    turn.words,
  ]);
}

export async function readSessions(
  source: TranscriptSource,
  names: Map<string, Set<string>>,
  from: string
): Promise<Map<string, StoredSession>> {
  const sessions = await source.heads([...names.keys()]);
  const heads = new Map(sessions.map((head) => [head.id, head]));
  const parents = new Set<string>();
  for (const { id, parent } of sessions) {
    if (parent === null) continue;
    names.set(parent, new Set([...(names.get(parent) ?? []), ...(names.get(id) ?? [])]));
    if (!heads.has(parent)) parents.add(parent);
  }
  for (const head of await source.heads([...parents])) heads.set(head.id, head);
  const cards = await readCards(source, heads, names, from);
  return new Map([...heads].map(([id, head]) => [id, { ...head, cards: cards.get(id) ?? [] }]));
}

export async function readAgain(
  source: TranscriptSource,
  sessions: readonly SessionHead[],
  names: ReadonlyMap<string, ReadonlySet<string>>,
  from: string
): Promise<Map<string, SecondRead>> {
  const heads = new Map(sessions.map((session) => [session.id, session]));
  const conversations = await source.conversations([...heads.keys()], from);
  const cards = await readCards(source, heads, names, from);
  return new Map(
    [...heads].map(([id, head]) => [
      id,
      {
        session: { ...head, cards: cards.get(id) ?? [] },
        conversation: conversations.get(id) ?? [],
      },
    ])
  );
}
