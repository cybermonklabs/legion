import { dayMs } from "./own-work-search-model";

/** Recorded-write discovery: one bounded, source-filtered statement per configured session store
 * and window, over every session the store holds, not only the case's role sessions. */
export type CaptureWindow = { from: string; until: string };

/** Each session database keeps the sessions written in the last 14 days (the deployment's read
 * guide, "The session stores"). */
export const retentionDays = 14;

/** Why a store's answer is incomplete. An incomplete answer never means "no write". */
export type IncompleteCause =
  | "store-read-failed"
  | "answer-unreadable"
  | "candidate-cap"
  | "answer-size-cap"
  | "unreadable-relevant-lines"
  | "patch-adds-tool-call";

/** One configured store's answer. `readAt` is the database's own statement time of that read, in
 * UTC; a cached answer replayed later keeps it. `complete` is whether the store gave every
 * candidate, and `causes` says why not; `covered` is whether, in addition, the whole window lay
 * inside the store's retention at `readAt`. */
export type StoreRead = {
  store: string;
  window: CaptureWindow;
  readAt?: string;
  retentionDays: typeof retentionDays;
  complete: boolean;
  causes?: IncompleteCause[];
  covered: boolean;
};

/** Whether the store still held every session that wrote in `window` when it was read. */
export function windowCovered(window: CaptureWindow, readAt: string) {
  const at = Date.parse(readAt);
  const from = Date.parse(window.from);
  const until = Date.parse(window.until);
  return (
    Number.isFinite(at) &&
    Number.isFinite(from) &&
    Number.isFinite(until) &&
    from <= until &&
    until <= at &&
    from >= at - retentionDays * dayMs
  );
}

/** A recorded tool call that may have written to GitHub, with its recorded result. */
export type WriteCandidate = {
  path: string;
  call: string;
  tool: string;
  arguments?: Record<string, unknown>;
  at?: string;
  outputAt?: string;
  output?: string;
  failed: boolean;
  pruned: boolean;
  asynchronous: boolean;
  truncated: boolean;
};

export type WriteDiscovery = {
  source: "configured-session-store-corpus" | "synthetic-corpus";
  /** Every store read covered the window. */
  covered: boolean;
  reads: StoreRead[];
  candidates: WriteCandidate[];
};

/** What the record keeps of a discovery: its store reads, without the candidates. */
export type WriteProvenance = Omit<WriteDiscovery, "candidates">;

export const discoveryLimits = {
  /** A stored row longer than this many bytes is read in slices of this many characters. */
  sliceChars: 8 * 1024 * 1024,
  /** A line across rows is assembled only up to this size. */
  maxLineBytes: 64 * 1024 * 1024,
  maxCandidates: 2048,
  maxArgumentsBytes: 64 * 1024,
  maxOutcomeChars: 8192,
  maxResultBytes: 8 * 1024 * 1024,
} as const;

/** The store's answer, as `recordedWrites` reads it: the statement's time, each cap, the relevant
 * lines it could not read, and the bounded candidates. */
export type StoreAnswer = {
  readAt?: unknown;
  candidateCap?: unknown;
  answerSizeCap?: unknown;
  unreadableLines?: unknown;
  patchedCalls?: unknown;
  candidates?: unknown;
};

/** One read-only statement per store and window over the established path/content interface,
 * one stored row at a time and never as one value per transcript. A transcript is its row's
 * `content`, then its own parts in `start_offset` order; staged parts have no row and are never
 * read. A row longer than `sliceChars` bytes is read in character slices. Each row or slice is
 * split on newlines; the first and last piece of each are kept and joined with their neighbours
 * into whole lines, in transcript order, and a line across rows is assembled only up to
 * `maxLineBytes`. A marker cut by a row or slice boundary is found from the 18 characters on each
 * side of each boundary, so a line over that size is still known to be relevant without being built.
 * Only tool-call, prune and patch lines are parsed, and a tool-result line only where its call id,
 * from its first 4 KiB, is one of the file's candidate calls; the rows are read a second time for
 * those results alone. Prunes apply before the last valid entry patch of each entry, as Oh My Pi
 * reads a transcript.
 *
 * A call is a candidate where its command, URL or inline code is GitHub-capable text, or longer
 * than `maxArgumentsBytes`, or its tool's name says GitHub; it started by the window's end; and its
 * result came at or after the window's start, never came or was not read, or says the command went
 * on running in the background. A relevant line too long or malformed to parse, or a patch that
 * gives tool calls to an entry with no tool-call line, makes the answer incomplete, as do the
 * candidate and answer caps. The statement's own time is the read's time. */
export const writeCandidatesQuery = `SET LOCAL statement_timeout = '120s';
WITH bounds AS (
  SELECT (config->>'from')::timestamptz AS window_from,
         (config->>'until')::timestamptz AS window_until,
         (config->>'sliceChars')::bigint AS slice_chars,
         (config->>'maxLineBytes')::bigint AS max_line_bytes,
         (config->>'maxCandidates')::bigint AS max_candidates,
         (config->>'maxArgumentsBytes')::bigint AS max_arguments_bytes,
         (config->>'maxOutcomeChars')::int AS max_outcome_chars,
         (config->>'maxResultBytes')::bigint AS max_result_bytes
  FROM (SELECT :'capture_window'::jsonb AS config) given
), files AS (
  SELECT path FROM public.omp_session_files WHERE path LIKE '%.jsonl'
), found AS (
  SELECT x.item, x.unreadable, x.patched
  FROM files f CROSS JOIN bounds b CROSS JOIN LATERAL (
    WITH units AS (
      SELECT r.start_offset, s.slice, s.text
      FROM (
        SELECT -1::bigint AS start_offset, root.content FROM public.omp_session_files root
        WHERE root.path = f.path AND root.content <> ''
        UNION ALL
        SELECT part.start_offset, part.content FROM public.omp_session_files_parts part
        WHERE part.path = f.path AND part.content <> ''
      ) r
      CROSS JOIN LATERAL (
        SELECT 0::bigint AS slice, r.content AS text
        WHERE octet_length(r.content) <= b.slice_chars
        UNION ALL
        SELECT k, substr(r.content, (k * b.slice_chars + 1)::int, b.slice_chars::int)
        FROM generate_series(0::bigint, (octet_length(r.content) - 1) / b.slice_chars) k
        WHERE octet_length(r.content) > b.slice_chars
      ) s
      WHERE s.text <> ''
    ), pieces AS NOT MATERIALIZED (
      SELECT u.start_offset, u.slice, t.n, t.m, t.piece
      FROM units u CROSS JOIN LATERAL (
        SELECT p.n, count(*) OVER () AS m, p.piece
        FROM string_to_table(u.text, E'\\n') WITH ORDINALITY p(piece, n)
      ) t
    ), kept AS MATERIALIZED (
      -- Each row's first and last piece, and each tool-call, prune or patch line, with its text;
      -- of a tool-result line inside a row, only its size and the call id it answers.
      SELECT start_offset, slice, n, m, octet_length(piece) AS bytes, marked,
             CASE WHEN n = 1 OR n = m OR marked THEN piece END AS text,
             CASE WHEN n > 1 AND n < m AND NOT marked AND strpos(piece, '"toolResult"') > 0
                  THEN substring(left(piece, 4096) from '"toolCallId":"([^"\\\\]+)"') END AS result_of
      FROM (
        SELECT q.*, strpos(q.piece, '"toolCall"') > 0 OR strpos(q.piece, '"tool_result_prune"') > 0
                    OR strpos(q.piece, '"entry_patch"') > 0 AS marked
        FROM pieces q
      ) classified
      WHERE n = 1 OR n = m OR marked OR strpos(piece, '"toolResult"') > 0
    ), firsts AS MATERIALIZED (
      SELECT start_offset, slice,
             1 + COALESCE(sum(m - 1) OVER (ORDER BY start_offset, slice
                                           ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING), 0) AS first
      FROM kept WHERE n = 1
    ), placed AS NOT MATERIALIZED (
      SELECT fi.first + k.n - 1 AS ordinal, k.start_offset, k.slice, k.n,
             k.n = 1 OR k.n = k.m AS fragment, k.text, k.bytes, k.marked, k.result_of
      FROM kept k JOIN firsts fi USING (start_offset, slice)
    ), sizes AS (
      -- A marker cut by a boundary has at most 18 characters before the piece it ends in, and those
      -- are the line's last 18 before that piece: they lie in the 18 pieces before it, as only a
      -- line's first and last piece can be empty. Joined to the piece's first 18, they show it.
      SELECT ordinal, sum(bytes) AS bytes,
             bool_or(marked OR strpos(ends, '"toolCall"') > 0 OR strpos(ends, '"tool_result_prune"') > 0
                     OR strpos(ends, '"entry_patch"') > 0) AS marked
      FROM (
        SELECT ordinal, bytes, marked,
               COALESCE(right(string_agg(right(text, 18), '') OVER (
                          PARTITION BY ordinal ORDER BY start_offset, slice, n
                          ROWS BETWEEN 18 PRECEDING AND 1 PRECEDING), 18), '') || left(text, 18) AS ends
        FROM placed WHERE fragment
      ) cut
      GROUP BY ordinal
    ), lines AS (
      SELECT ordinal, text, marked, result_of FROM placed WHERE NOT fragment
      UNION ALL
      -- A line across rows: its text only where its size allows, never built before that test.
      SELECT p.ordinal,
             string_agg(p.text, '' ORDER BY p.start_offset, p.slice, p.n)
               FILTER (WHERE s.bytes <= b.max_line_bytes),
             s.marked, NULL
      FROM placed p JOIN sizes s USING (ordinal)
      WHERE p.fragment GROUP BY p.ordinal, s.marked
    ), relevant AS MATERIALIZED (
      SELECT ordinal, text, marked,
             COALESCE(result_of, CASE WHEN strpos(text, '"toolResult"') > 0
               THEN substring(left(text, 4096) from '"toolCallId":"([^"\\\\]+)"') END) AS result_of,
             marked AND text IS NOT NULL AND pg_input_is_valid(text, 'jsonb') AS readable
      FROM (
        SELECT ordinal, text, result_of,
               marked OR COALESCE(strpos(text, '"toolCall"') > 0 OR strpos(text, '"tool_result_prune"') > 0
                                  OR strpos(text, '"entry_patch"') > 0, false) AS marked
        FROM lines
      ) l
    ), entries AS MATERIALIZED (
      SELECT ordinal, text::jsonb AS entry FROM relevant WHERE readable
    ), prunes AS (
      SELECT DISTINCT ON (r.value->>'entryId') r.value->>'entryId' AS target,
             r.value->>'notice' AS notice, r.value->>'prunedAt' AS pruned_at
      FROM entries e, LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(e.entry#>'{data,results}') = 'array'
                                                        THEN e.entry#>'{data,results}' ELSE '[]'::jsonb END) r(value)
      WHERE e.entry->>'type' = 'custom' AND e.entry->>'customType' = 'tool_result_prune'
      ORDER BY r.value->>'entryId', e.ordinal DESC
    ), patches AS MATERIALIZED (
      SELECT e.ordinal, p.value->>'entryId' AS target, p.value->'message' AS message
      FROM entries e, LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(e.entry#>'{data,patches}') = 'array'
                                                        THEN e.entry#>'{data,patches}' ELSE '[]'::jsonb END) p(value)
      WHERE e.entry->>'type' = 'custom' AND e.entry->>'customType' = 'entry_patch'
    ), assistants AS MATERIALIZED (
      SELECT e.ordinal, e.entry,
             COALESCE((SELECT p.message->'content' FROM patches p
                       WHERE p.target = e.entry->>'id' AND jsonb_typeof(p.message->'content') = 'array'
                       ORDER BY p.ordinal DESC LIMIT 1),
                      e.entry#>'{message,content}') AS content
      FROM entries e WHERE e.entry#>>'{message,role}' = 'assistant'
    ), patched AS (
      SELECT count(*) AS lines FROM patches p
      WHERE jsonb_typeof(p.message->'content') = 'array'
        AND EXISTS (SELECT 1 FROM jsonb_array_elements(p.message->'content') c(part)
                    WHERE c.part->>'type' = 'toolCall')
        AND NOT EXISTS (SELECT 1 FROM assistants a WHERE a.entry->>'id' = p.target)
    ), calls AS MATERIALIZED (
      SELECT a.ordinal, part.position,
             CASE WHEN pg_input_is_valid(a.entry->>'timestamp', 'timestamptz')
                  THEN a.entry->>'timestamp' END AS started,
             part.value AS part
      FROM assistants a, LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(a.content) = 'array'
                                                           THEN a.content ELSE '[]'::jsonb END)
                         WITH ORDINALITY part(value, position)
      CROSS JOIN LATERAL (
        SELECT concat_ws(' ', part.value#>>'{arguments,command}', part.value#>>'{arguments,url}',
                         part.value#>>'{arguments,code}') AS words
      ) w
      WHERE part.value->>'type' = 'toolCall'
        AND (strpos(lower(part.value->>'name'), 'github') > 0
             OR CASE WHEN octet_length(w.words) > b.max_arguments_bytes THEN true
                     ELSE w.words ~* '\\mgh\\M|\\mgit\\M.*\\mpush\\M|\\mjj\\M.*\\mpush\\M|\\mcurl\\M|\\mwget\\M|github|octokit' END)
    ), wanted AS MATERIALIZED (
      SELECT DISTINCT l.ordinal, l.text IS NULL AS reread
      FROM relevant l JOIN calls c ON l.result_of = c.part->>'id' AND l.ordinal > c.ordinal
    ), result_lines AS (
      SELECT l.ordinal, l.text FROM relevant l JOIN wanted w USING (ordinal) WHERE NOT w.reread
      UNION ALL
      SELECT fi.first + p.n - 1, p.piece
      FROM pieces p JOIN firsts fi USING (start_offset, slice)
      WHERE EXISTS (SELECT 1 FROM wanted WHERE reread)
        AND p.n > 1 AND p.n < p.m
        AND fi.first + p.n - 1 IN (SELECT ordinal FROM wanted WHERE reread)
    ), results AS MATERIALIZED (
      SELECT ordinal, text::jsonb AS entry FROM result_lines
      WHERE text IS NOT NULL AND octet_length(text) <= b.max_line_bytes AND pg_input_is_valid(text, 'jsonb')
    ), answers AS MATERIALIZED (
      SELECT r.ordinal, r.entry#>>'{message,toolCallId}' AS call_id, r.entry,
             COALESCE(pc.content,
                      CASE WHEN pr.target IS NOT NULL
                           THEN jsonb_build_array(jsonb_build_object('type', 'text', 'text', pr.notice))
                           ELSE r.entry#>'{message,content}' END) AS content,
             COALESCE(pp.pruned_at, pr.pruned_at, r.entry#>>'{message,prunedAt}') AS pruned_at
      FROM results r
      LEFT JOIN prunes pr ON pr.target = r.entry->>'id'
      LEFT JOIN LATERAL (
        SELECT p.message->'content' AS content FROM patches p
        WHERE p.target = r.entry->>'id' AND jsonb_typeof(p.message->'content') = 'array'
        ORDER BY p.ordinal DESC LIMIT 1
      ) pc ON true
      LEFT JOIN LATERAL (
        SELECT p.message->>'prunedAt' AS pruned_at FROM patches p
        WHERE p.target = r.entry->>'id' AND jsonb_typeof(p.message->'prunedAt') = 'string'
        ORDER BY p.ordinal DESC LIMIT 1
      ) pp ON true
      WHERE r.entry#>>'{message,role}' = 'toolResult'
    ), joined AS (
      -- Each call, by its entry and its place there, with the first result after it that names its
      -- id: one join of the calls with the results, not a scan of the results per call.
      SELECT DISTINCT ON (c.ordinal, c.position)
             c.started, c.part, a.entry AS result, a.content AS result_content, a.pruned_at,
             CASE WHEN pg_input_is_valid(a.entry->>'timestamp', 'timestamptz')
                  THEN (a.entry->>'timestamp')::timestamptz END AS ended,
             COALESCE(c.part#>>'{arguments,async}' = 'true', false)
               OR COALESCE(strpos(a.content::text, 'Backgrounded as job') > 0
                           OR strpos(a.content::text, 'Backgrounded early') > 0, false) AS asynchronous
      FROM calls c
      LEFT JOIN answers a ON a.call_id = c.part->>'id' AND a.ordinal > c.ordinal
      ORDER BY c.ordinal, c.position, a.ordinal
    )
    SELECT jsonb_strip_nulls(jsonb_build_object(
      'path', f.path,
      'call', j.part->>'id', 'tool', j.part->>'name', 'at', j.started,
      'arguments', CASE WHEN octet_length((j.part->'arguments')::text) <= b.max_arguments_bytes
                        THEN j.part->'arguments' END,
      'outputAt', j.result->>'timestamp',
      'failed', COALESCE(jsonb_typeof(j.result#>'{message,isError}') = 'boolean'
                         AND (j.result#>>'{message,isError}')::boolean, false),
      'pruned', COALESCE(j.pruned_at <> '', false),
      'asynchronous', j.asynchronous,
      'output', CASE WHEN COALESCE(j.pruned_at, '') = ''
                     THEN left(CASE WHEN jsonb_typeof(j.result_content) = 'string' THEN j.result_content#>>'{}'
                                    ELSE (SELECT string_agg(p.value->>'text', E'\\n')
                                          FROM jsonb_array_elements(CASE WHEN jsonb_typeof(j.result_content) = 'array'
                                                                         THEN j.result_content ELSE '[]'::jsonb END) p(value)
                                          WHERE p.value->>'type' = 'text') END,
                               b.max_outcome_chars) END,
      'truncated', octet_length((j.part->'arguments')::text) > b.max_arguments_bytes
    )) AS item, 0::bigint AS unreadable, 0::bigint AS patched
    FROM joined j
    WHERE (j.started IS NULL OR j.started::timestamptz <= b.window_until)
      AND (j.ended IS NULL OR j.ended >= b.window_from OR j.asynchronous)
    UNION ALL
    SELECT NULL, (SELECT count(*) FROM relevant WHERE marked AND NOT readable), (SELECT lines FROM patched)
  ) x
), limited AS MATERIALIZED (
  -- One count row per file and the candidates: more rows than files plus the cap means the cap
  -- was passed, so reading stops there.
  SELECT * FROM found
  LIMIT (SELECT count(*) FROM files) + (SELECT max_candidates FROM bounds) + 1
), candidates AS (
  SELECT item FROM limited WHERE item IS NOT NULL
), sized AS (
  SELECT item, sum(octet_length(item::text)) OVER (
           ORDER BY item->>'path', item->>'at', item->>'call', item::text) AS bytes
  FROM candidates
), answered AS (
  SELECT item FROM sized WHERE bytes <= (SELECT max_result_bytes FROM bounds)
  ORDER BY item->>'path', item->>'at', item->>'call', item::text
  LIMIT (SELECT max_candidates FROM bounds)
)
SELECT jsonb_build_object(
  'readAt', to_char(statement_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'),
  'candidateCap', (SELECT count(*) FROM candidates) > (SELECT max_candidates FROM bounds),
  'answerSizeCap', (SELECT count(*) FROM answered)
                   < LEAST((SELECT count(*) FROM candidates), (SELECT max_candidates FROM bounds)),
  'unreadableLines', (SELECT COALESCE(sum(unreadable), 0) FROM limited),
  'patchedCalls', (SELECT COALESCE(sum(patched), 0) FROM limited),
  'candidates', COALESCE((SELECT jsonb_agg(item ORDER BY item->>'path', item->>'at', item->>'call', item::text)
                          FROM answered), '[]'::jsonb)
);`;

/** Why a store's answer, as the statement gave it, is incomplete. */
export function incompleteCauses(answer: StoreAnswer): IncompleteCause[] {
  const causes: IncompleteCause[] = [];
  if (!Array.isArray(answer.candidates) || typeof answer.readAt !== "string")
    causes.push("answer-unreadable");
  if (answer.candidateCap !== false) causes.push("candidate-cap");
  if (answer.answerSizeCap !== false) causes.push("answer-size-cap");
  if (answer.unreadableLines !== 0) causes.push("unreadable-relevant-lines");
  if (answer.patchedCalls !== 0) causes.push("patch-adds-tool-call");
  return causes;
}
