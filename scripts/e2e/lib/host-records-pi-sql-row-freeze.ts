import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { SQL } from "bun";
import { piRow } from "./host-records-pi-rows";

const [databaseFile, path, from, words, target] = process.argv.slice(2);
assert(
  databaseFile && path && from && words && target,
  "Usage: host-records-pi-sql-row-freeze.ts DATABASE_FILE TRANSCRIPT_PATH OFFSET WORDS PID"
);
const pid = Number(target);
let offset = Number(from);
assert(Number.isSafeInteger(pid) && pid > 0, "The target PID must be a positive integer");
assert(Number.isSafeInteger(offset) && offset >= 0, "The starting byte offset is invalid");

interface Piece {
  readonly kind: number;
  readonly start_offset: string;
  readonly bytes: Uint8Array;
  readonly byte_len: string;
}

async function freeze(): Promise<void> {
  let sql: SQL;
  try {
    sql = new SQL(readFileSync(databaseFile!, "utf8").trim(), {
      max: 1,
      connectionTimeout: 10,
      idleTimeout: 0,
    });
  } catch {
    throw new Error("The SQL row watcher could not open its database configuration");
  }
  try {
    await sql`SET statement_timeout = 10000`;
    const end = Date.now() + 150_000;
    let pending = Buffer.alloc(0);
    console.log(JSON.stringify({ ready: true }));
    for (;;) {
      if (Date.now() > end)
        throw new Error("The SQL row watcher timed out before a complete conversation row");
      const pieces: Piece[] = await sql`
        WITH stored AS MATERIALIZED (
          SELECT content, coalesce(byte_len, octet_length(content)) AS byte_len
          FROM public.omp_session_files WHERE path = ${path!}
        ), pieces AS (
          SELECT 0 AS kind,
                 least(octet_length(content), ${offset})::bigint AS start_offset,
                 substring(convert_to(content, 'UTF8') FROM (${offset} + 1)::integer) AS bytes,
                 byte_len
          FROM stored
          UNION ALL
          SELECT 1, greatest(start_offset, ${offset}),
                 substring(convert_to(content, 'UTF8') FROM
                   (greatest(0, ${offset} - start_offset) + 1)::integer),
                 (SELECT byte_len FROM stored)
          FROM public.omp_session_files_parts
          WHERE path = ${path!} AND start_offset + octet_length(content) > ${offset}
        )
        SELECT kind, start_offset::text, bytes, byte_len::text
        FROM pieces ORDER BY kind, pieces.start_offset
      `;
      assert(pieces.length > 0, "The watched SQL transcript disappeared");
      const length = Number(pieces[0]!.byte_len);
      assert(Number.isSafeInteger(length) && length >= offset, "The SQL transcript shrank");
      for (const piece of pieces) {
        const bytes = Buffer.from(piece.bytes.buffer, piece.bytes.byteOffset, piece.bytes.byteLength);
        if (bytes.length === 0) continue;
        assert.equal(Number(piece.start_offset), offset, "The SQL transcript has a byte gap or overlap");
        offset += bytes.length;
        pending = pending.length === 0 ? bytes : Buffer.concat([pending, bytes]);
        let start = 0;
        for (let newline = pending.indexOf(10); newline >= 0; newline = pending.indexOf(10, start)) {
          const line = pending.subarray(start, newline).toString("utf8");
          start = newline + 1;
          if (line.trim() === "") continue;
          const row = piRow(JSON.parse(line), "sql-row-watch");
          if (row === undefined || !row.message.content.includes(words!)) continue;
          process.kill(pid, "SIGSTOP");
          console.log(JSON.stringify({ stopped: true, at: Date.now(), offset }));
          return;
        }
        pending = pending.subarray(start);
      }
      assert.equal(offset, length, "The SQL transcript tail did not reach its durable byte length");
      await Bun.sleep(1);
    }
  } finally {
    await sql.close({ timeout: 1 });
  }
}

try {
  await freeze();
} catch (error) {
  const message = error instanceof Error ? error.message : "SQL row watcher failed";
  const safe = message.includes("SQL transcript") || message.includes("SQL row watcher")
    ? message
    : "The SQL row watcher failed while reading or stopping the host";
  console.error(safe);
  process.exitCode = 1;
}
