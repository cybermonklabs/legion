import { dayMs } from "./own-work-search-model";

/** Recorded-write discovery over every session of every configured store. Windows share one
 * source-filtered pass and one repeatable-read snapshot; each keeps its own answer bounds. */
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

/** Shared by whole-range and chunk-state discovery. Size and ordering always use this exact
 * server-side JSONB representation, including fields whose JS numeric representation differs. */
export const candidateProjection = `jsonb_strip_nulls(jsonb_build_object(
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
))`;

/** Final bounds shared by full-range and chunk-state reads; `found` is left open by its caller. */
export const windowAnswerProjection = `), windows AS MATERIALIZED (
  SELECT w.* FROM config, LATERAL jsonb_to_recordset(config->'windows')
    AS w(id int, "from" timestamptz, until timestamptz, count bigint, bytes bigint, answered bigint)
), faults AS (
  SELECT COALESCE(sum(unreadable), 0) AS unreadable, COALESCE(sum(patched), 0) AS patched FROM found
)
SELECT frame FROM windows w CROSS JOIN bounds b CROSS JOIN faults
CROSS JOIN LATERAL (
  WITH candidates AS MATERIALIZED (
    SELECT item FROM found
    WHERE item IS NOT NULL AND (started IS NULL OR started <= w.until)
      AND (ended IS NULL OR ended >= w."from" OR asynchronous)
    LIMIT greatest(0, b.max_candidates + 1 - w.count)
  ), sized AS MATERIALIZED (
    -- Default RANGE includes every equal sort-key peer at the size boundary.
    SELECT item, w.bytes + sum(octet_length(item::text)) OVER (
      ORDER BY item->>'path', item->>'at', item->>'call', item::text) AS bytes
    FROM candidates
  ), answered AS MATERIALIZED (
    SELECT item FROM sized WHERE bytes <= b.max_result_bytes
    ORDER BY item->>'path', item->>'at', item->>'call', item::text
    LIMIT greatest(0, b.max_candidates - w.answered)
  ), frames AS (
    SELECT 0 AS phase, item, jsonb_build_object('kind', 'candidate', 'window', w.id, 'item', item) AS frame
    FROM answered
    UNION ALL
    SELECT 1, NULL, jsonb_build_object(
      'kind', 'summary', 'window', w.id,
      'count', w.count + (SELECT count(*) FROM candidates),
      'bytes', w.bytes + (SELECT COALESCE(sum(octet_length(item::text)), 0) FROM candidates),
      'answered', w.answered + (SELECT count(*) FROM answered),
      'unreadableLines', faults.unreadable, 'patchedCalls', faults.patched)
  )
  SELECT frame FROM frames ORDER BY phase, item->>'path', item->>'at', item->>'call', item::text
) result;`;

/** One path range of the corpus. The client supplies JSON as a quoted SQL literal over stdin,
 * never executable database text or an argv-sized list. All comparisons use database collation.
 * `result_lines` must stay materialized: otherwise PostgreSQL validates unrelated result text
 * before the wanted join and splits the entire file again. */
export const writeCandidatesQuery = `SET LOCAL statement_timeout = '120s';
WITH config AS MATERIALIZED (
  SELECT :'capture_window'::jsonb AS config
), bounds AS (
  SELECT
         (config->>'sliceChars')::bigint AS slice_chars,
         (config->>'maxLineBytes')::bigint AS max_line_bytes,
         (config->>'maxCandidates')::bigint AS max_candidates,
         (config->>'maxArgumentsBytes')::bigint AS max_arguments_bytes,
         (config->>'maxOutcomeChars')::int AS max_outcome_chars,
         (config->>'maxResultBytes')::bigint AS max_result_bytes
  FROM config
), files AS MATERIALIZED (
  SELECT path FROM public.omp_session_files, config
  WHERE path LIKE '%.jsonl'
    AND (config->>'lower' IS NULL OR path >= config->>'lower')
    AND (config->>'upper' IS NULL OR path < config->>'upper')
  ORDER BY path
), found AS MATERIALIZED (
  SELECT x.*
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
    ), result_metadata AS MATERIALIZED (
      SELECT ordinal, result_of, text IS NULL AS reread FROM relevant WHERE result_of IS NOT NULL
    ), wanted AS MATERIALIZED (
      SELECT DISTINCT l.ordinal, l.reread
      FROM result_metadata l JOIN calls c ON l.result_of = c.part->>'id' AND l.ordinal > c.ordinal
    ), result_lines AS MATERIALIZED (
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
    SELECT ${candidateProjection} AS item, j.started::timestamptz AS started, j.ended, j.asynchronous,
       0::bigint AS unreadable, 0::bigint AS patched
    FROM joined j
    UNION ALL
    SELECT NULL, NULL, NULL, false,
           (SELECT count(*) FROM relevant WHERE marked AND NOT readable), (SELECT lines FROM patched)
  ) x
${windowAnswerProjection}`;

/** Sizing fixes the snapshot too. Unknown lengths count as a full batch; empty roots and
 * parts-only transcripts are included. Ranges, not this list, select the actual corpus. */
export const discoverySizingQuery = `SET LOCAL statement_timeout = '120s';
SELECT jsonb_build_object('kind', 'snapshot', 'readAt',
  to_char(statement_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'));
SELECT jsonb_build_object('kind', 'file', 'path', path, 'bytes', byte_len)
FROM public.omp_session_files WHERE path LIKE '%.jsonl' ORDER BY path;`;

/** A throughput target, not an exclusion or a maximum file size. Oversized files run alone. */
export const discoveryBatchBytes = 16 * 1024 * 1024;

export type DiscoveryProgress = CaptureWindow & {
  id: number;
  count: number;
  bytes: number;
  answered: number;
};

/** Quoting data with a collision-free dollar tag avoids SQL/psql interpolation and argv limits.
 * Database content is never interpreted as a statement. */
export function discoveryBatchQuery(
  windows: readonly DiscoveryProgress[],
  lower: string | null,
  upper: string | null
) {
  // Non-null bounds are scalar initplans, so every inner range can use the path index.
  // An optional-bound OR against a materialized config otherwise forces repeated root scans.
  return writeCandidatesQuery
    .replace(
      "(config->>'lower' IS NULL OR path >= config->>'lower')",
      lower === null ? "true" : "path >= (SELECT config->>'lower' FROM config)"
    )
    .replace(
      "(config->>'upper' IS NULL OR path < config->>'upper')",
      upper === null ? "true" : "path < (SELECT config->>'upper' FROM config)"
    )
    .replace(":'capture_window'", discoveryData({ ...discoveryLimits, lower, upper, windows }));
}

/** A SQL JSON data literal, not executable query text and never an argv parameter. */
export function discoveryData(value: unknown) {
  const data = JSON.stringify(value);
  let tag = "$capture$";
  while (data.includes(tag)) tag = `${tag.slice(0, -1)}_$`;
  return `${tag}${data}${tag}::jsonb`;
}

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
