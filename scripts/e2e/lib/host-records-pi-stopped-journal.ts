import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import type { PiHost } from "./host-records-pi-host";
import { asJsonl, piEntries } from "./host-records-pi-rows";
import type { Json } from "./host-records-runtime";

const PART_BYTES = 1024 * 1024;
const SESSION_LOCK_CLASS = 0x6f6d70;
const LEASE_LOCK_KEY = '"public".omp_session_leases:';

interface StoredJournal {
  readonly path: string;
  readonly byteLen: number;
  readonly lines: readonly string[];
}

const quoted = (value: string): string => `'${value.replaceAll("'", "''")}'`;

async function storedJournal(host: PiHost): Promise<StoredJournal> {
  assert(!host.active, "Only a stopped host's journal can be changed");
  const path = quoted(await host.sqlTranscriptPath());
  const rows = await host.sql(
    `select row_to_json(t) from (select kind,start_offset,byte_len,content from (select 0 kind,0::bigint start_offset,byte_len,content from public.omp_session_files where path=${path} union all select 1,start_offset,null,content from public.omp_session_files_parts where path=${path}) p order by kind,start_offset) t`
  );
  let byteLen = 0;
  for (const { start_offset: start, content } of rows) {
    assert.equal(start, byteLen, `The journal in PostgreSQL is not whole at byte ${byteLen}`);
    byteLen += Buffer.byteLength(content);
  }
  assert.equal(rows[0]?.byte_len, byteLen, "The journal's byte_len is not what PostgreSQL holds");
  const raw = rows.map((row) => row.content).join("");
  assert(raw.endsWith("\n"), "The journal in PostgreSQL ends inside an entry");
  return { path, byteLen, lines: raw.split(/(?<=\n)/) };
}

async function replaceFrom(
  host: PiHost,
  { path, byteLen }: StoredJournal,
  cut: number,
  lines: readonly string[]
): Promise<void> {
  let end = cut;
  const inserts = lines.map((line) => {
    const bytes = Buffer.byteLength(line);
    assert(bytes <= PART_BYTES, `An entry has ${bytes} bytes, more than one part can hold`);
    const insert = `insert into public.omp_session_files_parts (path, start_offset, content) values (${path}, ${end}, ${quoted(line)});`;
    end += bytes;
    return insert;
  });
  assert(!host.active, "The host started while its journal was being changed");
  await host.sql(
    [
      "begin;",
      "do $guard$ declare held bigint; begin",
      `perform pg_catalog.pg_advisory_xact_lock_shared(${SESSION_LOCK_CLASS}, pg_catalog.hashtext(${quoted(`${LEASE_LOCK_KEY}${host.id}`)}));`,
      `select byte_len into held from public.omp_session_files where path=${path} for update;`,
      `if held is distinct from ${byteLen} then raise exception 'The journal has % bytes, not ${byteLen}', held; end if;`,
      "end $guard$;",
      `delete from public.omp_session_files_parts where path=${path} and start_offset>=${cut};`,
      `update public.omp_session_files_parts set content=convert_from(substr(convert_to(content,'UTF8'),1,(${cut}-start_offset)::int),'UTF8') where path=${path} and start_offset+octet_length(content)>${cut};`,
      ...inserts,
      `update public.omp_session_files set content=convert_from(substr(convert_to(content,'UTF8'),1,${cut}),'UTF8'), byte_len=${end}, mtime_ms=${Date.now()} where path=${path};`,
      "commit;",
    ].join("\n")
  );
}

export async function appendStopped(
  host: PiHost,
  additions: readonly { customType: string; data: Json }[]
): Promise<void> {
  if (host.storage === "file") {
    host.appendStopped(additions);
    return;
  }
  const journal = await storedJournal(host);
  let parentId = piEntries(journal.lines.join("")).at(-1)?.id ?? null;
  const lines = additions.map((addition) => {
    const id = randomUUID();
    const line = asJsonl([
      { type: "custom", id, parentId, timestamp: new Date().toISOString(), ...addition },
    ]);
    parentId = id;
    return line;
  });
  await replaceFrom(host, journal, journal.byteLen, lines);
}

export async function truncateStopped(host: PiHost, last: (entry: Json) => boolean): Promise<void> {
  if (host.storage === "file") {
    host.truncateStopped(last);
    return;
  }
  const journal = await storedJournal(host);
  const index = journal.lines.findIndex(
    (line) => line.trim() !== "" && last(JSON.parse(line) as Json)
  );
  assert(index >= 0, "The journal holds no entry to cut it after");
  const cut = Buffer.byteLength(journal.lines.slice(0, index + 1).join(""));
  await replaceFrom(host, journal, cut, []);
}

export async function rewriteStopped(host: PiHost, change: (entry: Json) => Json): Promise<void> {
  if (host.storage === "file") {
    await host.rewriteStopped(change);
    return;
  }
  const journal = await storedJournal(host);
  const lines = journal.lines.map((line) => {
    if (line.trim() === "") return line;
    const entry = JSON.parse(line) as Json;
    const next = change(entry);
    return next === entry ? line : asJsonl([next]);
  });
  await replaceFrom(host, journal, 0, lines);
}
