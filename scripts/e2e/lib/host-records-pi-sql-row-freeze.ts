import assert from "node:assert/strict";
import { randomInt } from "node:crypto";
import { readFileSync } from "node:fs";
import { SQL } from "bun";
import type { PiHost, SaveHold } from "./host-records-pi-host";

const STATEMENT_MS = 50_000;

/** A hold of the save of a message's record, once the message's row is saved. */
export interface RecordHold extends SaveHold {
  /** Ends the connections of the stopped program, as its kill would, so that the hold can go before that kill. The driver's own `psql` reads go on. */
  readonly endConnections: () => Promise<void>;
}

/**
 * Holds the insert of a message's record after PostgreSQL has committed the message's row.
 *
 * Oh My Pi saves the lines that waited behind an earlier save in one statement.
 * A row and its record that share a statement commit together, so no kill can come between them.
 * The trigger refuses such a statement, and Oh My Pi then saves the same lines in the same order, each in a transaction of its own.
 * The release drops the trigger, since Oh My Pi refuses at its start a table that has one.
 */
export async function holdRecordBehindRow(host: PiHost, words: string): Promise<RecordHold> {
  assert.equal(host.storage, "sql");
  const key = randomInt(1, 2 ** 31);
  const name = `host_records_cut_${key}`;
  const marker = `'${words.replaceAll("'", "''")}'`;
  const client = new SQL(readFileSync(host.rig.databaseFile, "utf8").trim(), {
    max: 1,
    connectionTimeout: 10,
    idleTimeout: 0,
  });
  const close = (): Promise<void> => client.close({ timeout: 1 });
  try {
    await client.unsafe(`
      set statement_timeout = ${STATEMENT_MS};
      select pg_advisory_lock(${key});
      create function public.${name}() returns trigger language plpgsql as $$
      begin
        if position('envoy-host-record' in new.content) = 0
          or position('"kind":"completion"' in new.content) = 0 then
          return new;
        end if;
        if position(${marker} in new.content) > 0
          and position(E'\\n' in rtrim(new.content, E'\\n')) > 0 then
          raise exception 'The host records proof takes a row and its record one at a time';
        end if;
        if exists (
          select from public.omp_session_files_parts
          where path = new.path and position(${marker} in content) > 0
        ) then
          perform pg_advisory_xact_lock(${key});
        end if;
        return new;
      end $$;
      create trigger ${name} before insert on public.omp_session_files_parts
        for each row execute function public.${name}();
    `);
  } catch (error) {
    await close();
    throw error;
  }
  return {
    isHeld: async () => {
      const [row] = await client.unsafe(
        `select exists (select from pg_locks where locktype = 'advisory' and objid = ${key} and not granted) as waits`
      );
      return row.waits === true;
    },
    endConnections: async () => {
      await client.unsafe(
        "select pg_terminate_backend(pid) from pg_stat_activity where datname = current_database() and backend_type = 'client backend' and pid <> pg_backend_pid() and application_name <> 'psql'"
      );
    },
    release: async () => {
      try {
        await client.unsafe(`select pg_advisory_unlock(${key})`);
        await client.unsafe(`drop function public.${name}() cascade`);
      } finally {
        await close();
      }
    },
  };
}
