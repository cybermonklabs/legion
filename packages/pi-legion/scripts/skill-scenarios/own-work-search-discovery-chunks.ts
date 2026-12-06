import { Database } from "bun:sqlite";
import { mkdtemp, rm } from "node:fs/promises";
import path from "node:path";
import {
  candidateProjection,
  type DiscoveryProgress,
  discoveryData,
  discoveryLimits,
  windowAnswerProjection,
} from "./own-work-search-discovery";
import type { SessionStoreSelect } from "./rebuild";

type Location = { unit: number; char: number };
type Line = {
  start: Location;
  end: Location;
  ordinal: number;
  bytes: number;
  prefix: string;
  suffix: string;
  marked: boolean;
  result: boolean;
};
type Unit = { id: number; offset: string; slice: number };
type Assistant = { ordinal: number; entry: string | null; started: string | null; content: string };
type Patch = { content: string | null; pruned: string | null };
type Result = { ordinal: number; location: string; bytes: number; text: string | null };
const markers = ['"toolCall"', '"tool_result_prune"', '"entry_patch"'];
const possibleCall = `part.value->>'type' = 'toolCall' AND (
  strpos(lower(part.value->>'name'), 'github') > 0
  OR CASE WHEN octet_length(concat_ws(' ', part.value#>>'{arguments,command}',
    part.value#>>'{arguments,url}', part.value#>>'{arguments,code}')) > ${discoveryLimits.maxArgumentsBytes}
  THEN true ELSE concat_ws(' ', part.value#>>'{arguments,command}', part.value#>>'{arguments,url}',
    part.value#>>'{arguments,code}') ~* '\\mgh\\M|\\mgit\\M.*\\mpush\\M|\\mjj\\M.*\\mpush\\M|\\mcurl\\M|\\mwget\\M|github|octokit' END)`;

/** Oversized or unknown-length files never enter a whole-file statement. Only bounded source
 * slices and relevant lines cross the connection. SQLite holds call metadata, late patches,
 * prunes and result locations, not a transcript copy; its page cache is bounded. Every SELECT
 * uses the caller's one read-only snapshot. Result text is reread only for a candidate's first
 * later result. Server-side JSONB, ordering and RANGE prefixes remain authoritative. */
export async function discoverChunkedFile(
  select: SessionStoreSelect,
  sessionPath: string,
  windows: readonly DiscoveryProgress[],
  scratch: string,
  emit: (line: string) => Promise<void>
) {
  const directory = await mkdtemp(path.join(scratch, "chunk-state."));
  const db = new Database(path.join(directory, "state.sqlite"));
  db.exec(`PRAGMA cache_size = -8192; PRAGMA temp_store = FILE;
    CREATE TABLE units(id INTEGER PRIMARY KEY, offset TEXT, slice INTEGER);
    CREATE TABLE assistants(ordinal INTEGER PRIMARY KEY, entry TEXT, started TEXT, content TEXT);
    CREATE INDEX assistant_entry ON assistants(entry);
    CREATE TABLE patches(seq INTEGER PRIMARY KEY, ordinal INTEGER, target TEXT, content TEXT, pruned TEXT, adds INTEGER);
    CREATE INDEX patch_target ON patches(target, ordinal DESC);
    CREATE TABLE prunes(seq INTEGER PRIMARY KEY, ordinal INTEGER, target TEXT, notice TEXT, pruned TEXT);
    CREATE INDEX prune_target ON prunes(target, ordinal DESC);
    CREATE TABLE results(ordinal INTEGER PRIMARY KEY, call TEXT, location TEXT, bytes INTEGER, text TEXT);
    CREATE INDEX result_call ON results(call, ordinal);
    CREATE TABLE candidates(id INTEGER PRIMARY KEY, item TEXT, started TEXT, ended TEXT, asynchronous INTEGER);
    CREATE TABLE call_parts(part TEXT, call TEXT);
    CREATE TABLE kept(item TEXT); CREATE TABLE next_kept(item TEXT);`);
  const data = (extra: Record<string, unknown>) => discoveryData({ path: sessionPath, ...extra });
  const source = `SELECT -1::bigint AS start_offset, content FROM public.omp_session_files
      WHERE path = c->>'path' AND c->>'offset' = '-1'
    UNION ALL SELECT start_offset, content FROM public.omp_session_files_parts
      WHERE path = c->>'path' AND start_offset = (c->>'offset')::bigint`;
  let unreadable = 0;
  let first = 1;
  let carry: Line | undefined;
  let unitId = 0;
  try {
    // Row sizes are metadata only. Spool them because issuing a SELECT inside a row consumer
    // would interleave two framed statements on the same psql connection.
    db.exec("CREATE TABLE rows(offset TEXT, bytes INTEGER)");
    await select(
      `SET LOCAL statement_timeout = '120s';
      WITH config AS (SELECT ${data({})} AS c)
      SELECT jsonb_build_object('offset', start_offset::text, 'bytes', octet_length(content))
      FROM config, LATERAL (
        SELECT -1::bigint AS start_offset, content FROM public.omp_session_files WHERE path = c->>'path'
        UNION ALL SELECT start_offset, content FROM public.omp_session_files_parts WHERE path = c->>'path'
      ) source ORDER BY start_offset;`,
      (line) => {
        const row = JSON.parse(line) as { offset: string; bytes: number };
        db.query("INSERT INTO rows VALUES(?, ?)").run(row.offset, row.bytes);
      }
    );
    const readLine = async (location: { start: Location; end: Location }) => {
      const pieces: string[] = [];
      for (const unit of db
        .query<Unit, [number, number]>("SELECT * FROM units WHERE id BETWEEN ? AND ? ORDER BY id")
        .iterate(location.start.unit, location.end.unit)) {
        const start = unit.id === location.start.unit ? location.start.char : 0;
        const length =
          unit.id === location.end.unit
            ? location.end.char - start
            : discoveryLimits.sliceChars - start;
        await select(
          `SET LOCAL statement_timeout = '120s';
          WITH config AS (SELECT ${data({ offset: unit.offset })} AS c)
          SELECT to_json(substr(content, ${unit.slice * discoveryLimits.sliceChars + start + 1}, ${length}))
          FROM config, LATERAL (${source}) source;`,
          (line) => {
            pieces.push(JSON.parse(line) as string);
          }
        );
      }
      return pieces.join("");
    };
    const finish = async (line: Line) => {
      if (line.result) {
        const call = /"toolCallId":"([^"\\]+)"/.exec(line.prefix)?.[1];
        if (call)
          db.query("INSERT OR REPLACE INTO results VALUES(?, ?, ?, ?, NULL)").run(
            line.ordinal,
            call,
            JSON.stringify({ start: line.start, end: line.end }),
            line.bytes
          );
      }
      if (!line.marked) return;
      if (line.bytes > discoveryLimits.maxLineBytes) {
        unreadable++;
        return;
      }
      const text = await readLine(line);
      // Validate only the selected, bounded relevant line. Store original candidate parts as
      // JSONB text strings, preserving numbers and server serialization without JS round trips.
      await select(
        `SET LOCAL statement_timeout = '120s';
        WITH raw AS MATERIALIZED (SELECT ${discoveryData(text)}#>>'{}' AS text),
        parsed AS MATERIALIZED (SELECT text::jsonb AS entry FROM raw WHERE pg_input_is_valid(text, 'jsonb')),
        events AS (
          SELECT jsonb_build_object('kind', 'valid', 'valid', EXISTS(SELECT 1 FROM parsed)) AS event
          UNION ALL
          SELECT jsonb_build_object('kind', 'assistant', 'entry', entry->>'id', 'started', entry->>'timestamp',
            'content', COALESCE((SELECT jsonb_agg(part.value) FROM jsonb_array_elements(
              CASE WHEN jsonb_typeof(entry#>'{message,content}') = 'array' THEN entry#>'{message,content}' ELSE '[]'::jsonb END
            ) part(value) WHERE ${possibleCall}), '[]'::jsonb)::text)
          FROM parsed WHERE entry#>>'{message,role}' = 'assistant'
          UNION ALL
          SELECT jsonb_build_object('kind', 'patch', 'target', p.value->>'entryId',
            'content', CASE WHEN jsonb_typeof(p.value#>'{message,content}') = 'array' THEN (p.value#>'{message,content}')::text END,
            'pruned', CASE WHEN jsonb_typeof(p.value#>'{message,prunedAt}') = 'string' THEN p.value#>>'{message,prunedAt}' END,
            'adds', EXISTS(SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(p.value#>'{message,content}') = 'array'
              THEN p.value#>'{message,content}' ELSE '[]'::jsonb END) part(value) WHERE part.value->>'type' = 'toolCall'))
          FROM parsed, LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(entry#>'{data,patches}') = 'array'
            THEN entry#>'{data,patches}' ELSE '[]'::jsonb END) p(value)
          WHERE entry->>'type' = 'custom' AND entry->>'customType' = 'entry_patch'
          UNION ALL
          SELECT jsonb_build_object('kind', 'prune', 'target', p.value->>'entryId', 'notice', p.value->>'notice', 'pruned', p.value->>'prunedAt')
          FROM parsed, LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(entry#>'{data,results}') = 'array'
            THEN entry#>'{data,results}' ELSE '[]'::jsonb END) p(value)
          WHERE entry->>'type' = 'custom' AND entry->>'customType' = 'tool_result_prune'
        ) SELECT event FROM events;`,
        (raw) => {
          const event = JSON.parse(raw) as {
            kind: string;
            valid?: boolean;
            entry: string | null;
            started: string | null;
            content: string | null;
            target: string | null;
            pruned: string | null;
            adds: boolean;
            notice: string | null;
          };
          if (event.kind === "valid") {
            if (!event.valid) unreadable++;
          } else if (event.kind === "assistant") {
            db.query("INSERT INTO assistants VALUES(?, ?, ?, ?)").run(
              line.ordinal,
              event.entry,
              event.started,
              event.content
            );
          } else if (event.kind === "patch") {
            db.query(
              "INSERT INTO patches(ordinal,target,content,pruned,adds) VALUES(?, ?, ?, ?, ?)"
            ).run(line.ordinal, event.target, event.content, event.pruned, Number(event.adds));
          } else if (event.kind === "prune") {
            db.query("INSERT INTO prunes(ordinal,target,notice,pruned) VALUES(?, ?, ?, ?)").run(
              line.ordinal,
              event.target,
              event.notice,
              event.pruned
            );
          } else throw new SyntaxError("Unknown chunk entry frame");
        }
      );
    };
    for (const row of db
      .query<{ offset: string; bytes: number }, []>("SELECT * FROM rows")
      .iterate()) {
      for (let slice = 0; slice < Math.ceil(row.bytes / discoveryLimits.sliceChars); slice++) {
        const unit: Unit = { id: ++unitId, offset: row.offset, slice };
        db.query("INSERT INTO units VALUES(?, ?, ?)").run(unit.id, unit.offset, unit.slice);
        const fragments: {
          n: number;
          m: number;
          start: number;
          chars: number;
          bytes: number;
          prefix: string;
          suffix: string;
          marked: boolean;
          result: boolean;
        }[] = [];
        // At most one source slice is represented here. Unrelated interior lines never leave SQL.
        await select(
          `SET LOCAL statement_timeout = '120s';
          WITH config AS (SELECT ${data({ offset: row.offset })} AS c),
          unit AS MATERIALIZED (SELECT substr(content, ${slice * discoveryLimits.sliceChars + 1}, ${discoveryLimits.sliceChars}) AS text
            FROM config, LATERAL (${source}) source),
          pieces AS MATERIALIZED (
            SELECT piece, n, count(*) OVER () AS m,
              COALESCE(sum(length(piece) + 1) OVER (ORDER BY n ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING), 0) AS start
            FROM unit, LATERAL string_to_table(text, E'\\n') WITH ORDINALITY p(piece, n) WHERE text <> ''
          ), classified AS MATERIALIZED (
            SELECT *, strpos(piece, '"toolCall"') > 0 OR strpos(piece, '"tool_result_prune"') > 0
              OR strpos(piece, '"entry_patch"') > 0 AS marked, strpos(piece, '"toolResult"') > 0 AS result FROM pieces
          ) SELECT jsonb_build_object('n', n, 'm', m, 'start', start, 'chars', length(piece), 'bytes', octet_length(piece),
            'prefix', left(piece, 4096), 'suffix', right(piece, 18), 'marked', marked, 'result', result)
          FROM classified WHERE n = 1 OR n = m OR marked OR result ORDER BY n;`,
          (line) => {
            fragments.push(JSON.parse(line));
          }
        );
        for (const fragment of fragments) {
          const current: Line = {
            start: { unit: unit.id, char: fragment.start },
            end: { unit: unit.id, char: fragment.start + fragment.chars },
            ordinal: first + fragment.n - 1,
            bytes: fragment.bytes,
            prefix: fragment.prefix,
            suffix: fragment.suffix,
            marked: fragment.marked,
            result: fragment.result,
          };
          if (fragment.n === 1 && carry) {
            const boundary = carry.suffix + current.prefix;
            current.start = carry.start;
            current.bytes += carry.bytes;
            current.prefix = Array.from(carry.prefix + current.prefix)
              .slice(0, 4096)
              .join("");
            current.suffix = Array.from(carry.suffix + current.suffix)
              .slice(-18)
              .join("");
            current.marked ||= carry.marked || markers.some((marker) => boundary.includes(marker));
            current.result ||= carry.result || boundary.includes('"toolResult"');
            carry = undefined;
          }
          if (fragment.n < fragment.m) await finish(current);
          else carry = current;
        }
        first += (fragments[0]?.m ?? 1) - 1;
      }
    }
    if (carry) await finish(carry);
    const patched = db
      .query<{ count: number }, []>(`SELECT count(*) AS count FROM patches p WHERE adds
      AND NOT EXISTS(SELECT 1 FROM assistants a WHERE a.entry = p.target)`)
      .get()!.count;
    // Resolve all late content patches before choosing calls. The original ordinal survives a
    // patch, so a reused call id still pairs only with its first result after this call position.
    for (const assistant of db
      .query<Assistant, []>(`SELECT ordinal, entry, started, COALESCE(
      (SELECT content FROM patches WHERE target = a.entry AND content IS NOT NULL ORDER BY ordinal DESC, seq LIMIT 1), content) AS content
      FROM assistants a ORDER BY ordinal`)
      .iterate()) {
      db.exec("DELETE FROM call_parts");
      await select(
        `SET LOCAL statement_timeout = '120s';
        SELECT jsonb_build_object('part', part.value::text, 'call', part.value->>'id')
        FROM jsonb_array_elements((${discoveryData(assistant.content)}#>>'{}')::jsonb) part(value)
        WHERE ${possibleCall};`,
        (line) => {
          const row = JSON.parse(line) as { part: string; call: string | null };
          db.query("INSERT INTO call_parts VALUES(?, ?)").run(row.part, row.call);
        }
      );
      for (const call of db
        .query<{ part: string; call: string | null }, []>("SELECT * FROM call_parts")
        .iterate()) {
        let normalized: string | null = null;
        let after = assistant.ordinal;
        for (;;) {
          const result = db
            .query<Result, [string | null, number]>(
              "SELECT ordinal, location, bytes, text FROM results WHERE call = ? AND ordinal > ? ORDER BY ordinal LIMIT 1"
            )
            .get(call.call, after);
          if (!result) break;
          after = result.ordinal;
          if (result.bytes > discoveryLimits.maxLineBytes || result.text === "null") continue;
          if (result.text !== null) {
            normalized = result.text;
            break;
          }
          const text = await readLine(JSON.parse(result.location));
          let target: string | null = null;
          let valid = false;
          await select(
            `SET LOCAL statement_timeout = '120s';
            WITH raw AS MATERIALIZED (SELECT ${discoveryData(text)}#>>'{}' AS text),
            parsed AS MATERIALIZED (SELECT text::jsonb AS entry FROM raw WHERE pg_input_is_valid(text,'jsonb'))
            SELECT jsonb_build_object('valid',true,'target',entry->>'id') FROM parsed
            WHERE entry#>>'{message,role}'='toolResult';`,
            (line) => {
              const row = JSON.parse(line) as { valid: boolean; target: string | null };
              valid = row.valid;
              target = row.target;
            }
          );
          if (!valid) {
            db.query("UPDATE results SET text = 'null' WHERE ordinal = ?").run(result.ordinal);
            continue;
          }
          const content = db
            .query<Patch, [string | null]>(
              "SELECT content,pruned FROM patches WHERE target = ? AND content IS NOT NULL ORDER BY ordinal DESC,seq LIMIT 1"
            )
            .get(target)?.content;
          const pruned = db
            .query<Patch, [string | null]>(
              "SELECT content,pruned FROM patches WHERE target = ? AND pruned IS NOT NULL ORDER BY ordinal DESC,seq LIMIT 1"
            )
            .get(target)?.pruned;
          const prune = db
            .query<{ notice: string | null; pruned: string | null }, [string | null]>(
              "SELECT notice,pruned FROM prunes WHERE target = ? ORDER BY ordinal DESC,seq LIMIT 1"
            )
            .get(target);
          await select(
            `SET LOCAL statement_timeout = '120s';
            WITH config AS (SELECT ${data({ text, content, pruned, prune })} AS c),
            b AS (SELECT ${discoveryLimits.maxArgumentsBytes} AS max_arguments_bytes, ${discoveryLimits.maxOutcomeChars} AS max_outcome_chars),
            f AS (SELECT c->>'path' AS path FROM config),
            resolved AS (
              SELECT (c->>'text')::jsonb AS result,
                COALESCE((c->>'content')::jsonb,
                  CASE WHEN c->'prune' IS NOT NULL AND c->'prune' <> 'null'::jsonb
                    THEN jsonb_build_array(jsonb_build_object('type','text','text',c#>>'{prune,notice}'))
                    ELSE (c->>'text')::jsonb#>'{message,content}' END) AS content,
                COALESCE(c->>'pruned',c#>>'{prune,pruned}',(c->>'text')::jsonb#>>'{message,prunedAt}') AS pruned_at
              FROM config
            ), j AS (
              SELECT '{}'::jsonb AS part,NULL::text AS started,result,content AS result_content,pruned_at,
                COALESCE(strpos(content::text,'Backgrounded as job')>0 OR strpos(content::text,'Backgrounded early')>0,false) AS asynchronous
              FROM resolved
            ) SELECT to_json((${candidateProjection} - 'path')::text) FROM j CROSS JOIN f CROSS JOIN b;`,
            (line) => {
              normalized = JSON.parse(line) as string;
            }
          );
          db.query("UPDATE results SET text = ? WHERE ordinal = ?").run(normalized, result.ordinal);
          break;
        }
        await select(
          `SET LOCAL statement_timeout = '120s';
          WITH config AS (SELECT ${data({ part: call.part, started: assistant.started, normalized })} AS c),
          b AS (SELECT ${discoveryLimits.maxArgumentsBytes} AS max_arguments_bytes, ${discoveryLimits.maxOutcomeChars} AS max_outcome_chars),
          f AS (SELECT c->>'path' AS path FROM config),
          raw AS (SELECT (c->>'part')::jsonb AS part,c->>'started' AS started,(c->>'normalized')::jsonb AS outcome FROM config),
          j AS (
            SELECT part,CASE WHEN pg_input_is_valid(started,'timestamptz') THEN started END AS started,
              CASE WHEN outcome IS NOT NULL THEN jsonb_build_object('timestamp',outcome->'outputAt','message',
                jsonb_build_object('isError',outcome->'failed')) END AS result,
              outcome->'output' AS result_content,CASE WHEN (outcome->>'pruned')::boolean THEN 'pruned' END AS pruned_at,
              CASE WHEN pg_input_is_valid(outcome->>'outputAt','timestamptz') THEN outcome->>'outputAt' END AS ended,
              COALESCE(part#>>'{arguments,async}'='true',false) OR COALESCE((outcome->>'asynchronous')::boolean,false) AS asynchronous
            FROM raw
          ) SELECT jsonb_build_object('item', (${candidateProjection})::text, 'started',j.started,'ended',j.ended,'asynchronous',j.asynchronous)
          FROM j CROSS JOIN f CROSS JOIN b;`,
          (line) => {
            const row = JSON.parse(line) as {
              item: string;
              started: string | null;
              ended: string | null;
              asynchronous: boolean;
            };
            db.query(
              "INSERT INTO candidates(item,started,ended,asynchronous) VALUES(?, ?, ?, ?)"
            ).run(row.item, row.started, row.ended, Number(row.asynchronous));
          }
        );
      }
    }
    // Merge bounded sorted prefixes a window at a time. PostgreSQL owns collation and JSONB
    // item sizes; SQLite never substitutes byte ordering for database/default collation.
    for (const window of windows) {
      db.exec("DELETE FROM kept");
      let chunk: string[] = [];
      let chunkBytes = 0;
      const merge = async () => {
        if (!chunk.length) return;
        const previous = [...db.query<{ item: string }, []>("SELECT item FROM kept").iterate()].map(
          ({ item }) => item
        );
        db.exec("DELETE FROM next_kept");
        await select(
          `SET LOCAL statement_timeout = '120s';
          WITH config AS (SELECT ${discoveryData({ previous, incoming: chunk, window })} AS c),
          items AS MATERIALIZED (
            SELECT value::jsonb AS item FROM config, LATERAL jsonb_array_elements_text(c->'previous')
            UNION ALL
            SELECT (value::jsonb->>'item')::jsonb FROM config, LATERAL jsonb_array_elements_text(c->'incoming') raw(serialized)
            CROSS JOIN LATERAL (SELECT serialized::jsonb AS value) decoded
            WHERE ((value->>'started') IS NULL OR (value->>'started')::timestamptz <= (c#>>'{window,until}')::timestamptz)
              AND ((value->>'ended') IS NULL OR (value->>'ended')::timestamptz >= (c#>>'{window,from}')::timestamptz OR (value->>'asynchronous')::boolean)
          ), bounded AS MATERIALIZED (
            SELECT item FROM items LIMIT ${Math.max(0, discoveryLimits.maxCandidates + 1 - window.count)}
          ) SELECT to_json(item::text) FROM bounded
          ORDER BY item->>'path',item->>'at',item->>'call',item::text;`,
          (line) => {
            db.query("INSERT INTO next_kept VALUES(?)").run(JSON.parse(line) as string);
          }
        );
        db.exec("DELETE FROM kept; INSERT INTO kept SELECT * FROM next_kept");
        chunk = [];
        chunkBytes = 0;
      };
      for (const row of db
        .query<
          { item: string; started: string | null; ended: string | null; asynchronous: number },
          []
        >("SELECT item,started,ended,asynchronous FROM candidates ORDER BY id")
        .iterate()) {
        const item = JSON.stringify({ ...row, asynchronous: !!row.asynchronous });
        chunk.push(item);
        chunkBytes += Buffer.byteLength(item);
        if (chunkBytes >= 1024 * 1024) await merge();
      }
      await merge();
      const items = [...db.query<{ item: string }, []>("SELECT item FROM kept").iterate()].map(
        ({ item }) => item
      );
      await select(
        `SET LOCAL statement_timeout = '120s';
        WITH config AS (SELECT ${discoveryData({ windows: [window], items })} AS config),
        bounds AS (SELECT ${discoveryLimits.maxCandidates}::bigint AS max_candidates, ${discoveryLimits.maxResultBytes}::bigint AS max_result_bytes),
        found AS MATERIALIZED (
          SELECT value::jsonb AS item,NULL::timestamptz AS started,NULL::timestamptz AS ended,false AS asynchronous,
            0::bigint AS unreadable,0::bigint AS patched FROM config,LATERAL jsonb_array_elements_text(config->'items')
          UNION ALL SELECT NULL,NULL,NULL,false,${unreadable},${patched}
        ${windowAnswerProjection}`,
        emit
      );
    }
  } finally {
    db.close();
    await rm(directory, { recursive: true });
  }
}

export const chunkDiscoveryStatement = JSON.stringify({
  driver: discoverChunkedFile.toString(),
  possibleCall,
});
