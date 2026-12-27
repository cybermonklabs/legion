import { readFile } from "node:fs/promises";
import { z } from "zod";
import { CLAUDE_PROMPT, CODEX_HOOK, cardsOf } from "./cards.ts";
import { grouped } from "./grouped.ts";
import type { StoredSession } from "./rule.ts";
import type { ConversationRow } from "./turns.ts";

/** A stored session before its cards and its conversation are read. */
export type SessionHead = Omit<StoredSession, "cards" | "conversation">;

/** One row of a transcript in which a plugin may have delivered a message. */
export interface StoredDelivery {
  readonly sessionId: string;
  readonly at: string;
  readonly role: string;
  readonly text: string;
}

/** Where the count reads the stored transcripts. */
export interface TranscriptSource {
  heads(sessionIds: readonly string[]): Promise<SessionHead[]>;
  deliveries(sessionIds: readonly string[], from: string): Promise<StoredDelivery[]>;
  /** Each session's conversation in its order, from the last row before `from`. */
  conversations(
    sessionIds: readonly string[],
    from: string
  ): Promise<Map<string, ConversationRow[]>>;
}

/** Runs one statement on the transcript store and gives its rows as JSON lines. */
export type TranscriptQuery = (statement: string) => Promise<string>;

const SESSIONS_A_QUERY = 200;

const Head = z.object({
  id: z.string(),
  host: z.string(),
  cwd: z.string().nullable(),
  format: z.string(),
  parent: z.string().nullable(),
  startedAt: z.string().nullable(),
  endedAt: z.string().nullable(),
  loadedAt: z.string().nullable(),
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
const PlantedRow = z.object({
  at: z.string(),
  kind: z.string(),
  role: z.string(),
  text: z.string(),
});
const Planted = z.array(Head.extend({ rows: z.array(PlantedRow) }));

/** Whole transcripts, as a test or a saved file gives them. */
export type PlantedSession = z.infer<typeof Planted>[number];

async function tq(statement: string): Promise<string> {
  const child = Bun.spawn(["tq", "sql", "--format", "JSONEachRow", "-"], {
    stdin: new Blob([statement]),
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  if (code !== 0) throw new Error(`tq sql exited ${code}: ${stderr.trim()}`);
  return stdout;
}

const quoted = (value: string): string =>
  `'${value.replaceAll("\\", "\\\\").replaceAll("'", "\\'")}'`;
const utc = (column: string): string =>
  `concat(replaceOne(toString(toTimeZone(${column}, 'UTC')), ' ', 'T'), 'Z')`;
const since = (from: string): string => `parseDateTime64BestEffort(${quoted(from)}, 3, 'UTC')`;

const A_DELIVERY = `(role IN ('custom:envoy-message', 'user:meta')
  OR role = 'user' AND (startsWith(text, 'envoy:') OR startsWith(text, ${quoted(CLAUDE_PROMPT.trim())}))
  OR role IN ('developer', 'developer:harness') AND startsWith(text, ${quoted(CODEX_HOOK)}))`;
const OF_THE_CONVERSATION = `(kind IN ('user', 'assistant', 'tool_result', 'thinking', 'error')
  OR role IN ('custom:envoy-message', 'custom:async-result', 'user:meta'))`;

/** The transcript store, read with `tq sql`, which refuses a statement that writes. */
export function transcriptStore(query: TranscriptQuery = tq): TranscriptSource {
  async function rows<T>(
    row: z.ZodType<T>,
    sessionIds: readonly string[],
    statement: (sessions: string) => string
  ): Promise<T[]> {
    const read: T[] = [];
    for (let start = 0; start < sessionIds.length; start += SESSIONS_A_QUERY) {
      const sessions = sessionIds.slice(start, start + SESSIONS_A_QUERY).map(quoted);
      for (const line of (await query(statement(sessions.join(", ")))).split("\n")) {
        if (line !== "") read.push(row.parse(JSON.parse(line)));
      }
    }
    return read;
  }
  return {
    heads: (sessionIds) =>
      rows(
        Head,
        sessionIds,
        (sessions) => `
          SELECT s.session_id AS id, s.host AS host, nullIf(s.cwd, '') AS cwd, s.format AS format,
            nullIf(s.parent_session, '') AS parent, ${utc("s.started_at")} AS startedAt,
            ${utc("s.ended_at")} AS endedAt, l.loadedAt AS loadedAt, c.openCallAt AS openCallAt
          FROM sessions_latest AS s
          LEFT JOIN (SELECT host, toNullable(${utc("max(loaded_at)")}) AS loadedAt
            FROM loads GROUP BY host) AS l ON l.host = s.host
          LEFT JOIN (SELECT session_id, toNullable(${utc("max(started_at)")}) AS openCallAt
            FROM calls WHERE session_id IN (${sessions}) AND ended_at IS NULL
            GROUP BY session_id) AS c ON c.session_id = s.session_id
          WHERE s.session_id IN (${sessions})`
      ),
    deliveries: (sessionIds, from) =>
      rows(
        Delivery,
        sessionIds,
        (sessions) => `
          SELECT session_id AS sessionId, ${utc("ts")} AS at, role, text FROM messages
          WHERE session_id IN (${sessions}) AND ts >= ${since(from)} AND ${A_DELIVERY}
            AND position(text, 'envoy:') > 0
          ORDER BY session_id, seq`
      ),
    async conversations(sessionIds, from) {
      const read = await rows(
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
      );
      return grouped(read, (row) => row.sessionId);
    },
  };
}

/** Transcripts held in memory. */
export function plantedTranscripts(sessions: readonly PlantedSession[]): TranscriptSource {
  const asked = (ids: readonly string[]) => sessions.filter(({ id }) => ids.includes(id));
  return {
    heads: async (ids) => asked(ids).map(({ rows: _rows, ...head }) => head),
    deliveries: async (ids) =>
      asked(ids).flatMap(({ id, rows }) => rows.map((row) => ({ sessionId: id, ...row }))),
    conversations: async (ids) => new Map(asked(ids).map(({ id, rows }) => [id, rows])),
  };
}

/** Transcripts saved as a JSON file, one object for each session with all its rows. */
export async function transcriptFile(path: string): Promise<TranscriptSource> {
  return plantedTranscripts(Planted.parse(JSON.parse(await readFile(path, "utf8"))));
}

/**
 * Reads the sessions with their cards, and each session that one of them was forked from. The
 * conversations are left for `withConversations`, since only a session with no card needs one.
 */
export async function readSessions(
  source: TranscriptSource,
  sessionIds: readonly string[],
  from: string
): Promise<Map<string, StoredSession>> {
  const heads = new Map<string, SessionHead>();
  let wanted = [...new Set(sessionIds)];
  while (wanted.length > 0) {
    const found = await source.heads(wanted);
    for (const head of found) heads.set(head.id, head);
    const parents = new Set(found.flatMap(({ parent }) => parent ?? []));
    wanted = [...parents].filter((id) => !heads.has(id));
  }
  const deliveries = await source.deliveries([...heads.keys()], from);
  const bySession = grouped(deliveries, (row) => row.sessionId);
  return new Map(
    [...heads].map(([id, head]) => {
      const cards = (bySession.get(id) ?? []).flatMap((row) => cardsOf(head.format, row));
      return [id, { ...head, cards, conversation: [] }];
    })
  );
}

/** The same sessions, with the conversation of each one that `sessionIds` names. */
export async function withConversations(
  source: TranscriptSource,
  stored: ReadonlyMap<string, StoredSession>,
  sessionIds: readonly string[],
  from: string
): Promise<Map<string, StoredSession>> {
  const conversations = await source.conversations([...new Set(sessionIds)], from);
  return new Map(
    [...stored].map(([id, session]) => [
      id,
      { ...session, conversation: conversations.get(id) ?? [] },
    ])
  );
}
