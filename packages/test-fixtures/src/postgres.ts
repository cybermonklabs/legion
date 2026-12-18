import { randomUUID } from "node:crypto";
import { SQL } from "bun";
import { until } from "./wait";

// A PostgreSQL database of a test's own. A Bun test that writes to PostgreSQL writes to a database
// of its own and never to the database a variable of the environment names: that one is the
// server's shared database, which another test binary, another file or another role of the pod
// writes too. The server is the one LEGION_TEST_PG_DSN names, the variable the pod and CI give
// every suite, or DISPATCH_TEST_DATABASE_URL's for a caller that names it: that is the variable
// the Dispatch stack of packages/envoy-client is given. A suite that takes its database from here
// reads neither variable itself.

export type ServerVariable = "LEGION_TEST_PG_DSN" | "DISPATCH_TEST_DATABASE_URL";

export interface OwnDatabase {
  readonly name: string;
  readonly url: string;
  /**
   * Drops the database with force, so a connection a client or a child left open does not keep
   * it on the server. A second call finds nothing to drop.
   */
  drop(): Promise<void>;
}

export function available(variable: ServerVariable = "LEGION_TEST_PG_DSN"): boolean {
  const server = process.env[variable];
  return server !== undefined && server !== "";
}

/**
 * Makes a database of the caller's own on the server `variable` names and returns its name, its
 * URL and its drop. The database is made `strategy file_copy`, a copy of template1's files, as the
 * Go tests' own fixture makes one: it writes no WAL for the copy, and every database made from the
 * pod's or CI's template1 has pgvector. With `template`, the name of a database on the same server
 * that no session is connected to, it is a copy of that database's files instead, so a caller
 * that migrated one database once copies its schema rather than migrating each database again.
 *
 * It throws, naming the variable, where the variable is unset or empty or holds no URL, and
 * naming `prefix` where that is not a lowercase letter followed by at most 29 lowercase letters,
 * digits and underscores, and `template` where that is not a lowercase letter followed by at most
 * 62 of them: each name goes into the statement unquoted and must fit PostgreSQL's 63 bytes.
 * Neither refusal prints the server's URL, which carries its password.
 *
 * If creation fails, even while closing the administrative connection after CREATE committed,
 * it attempts to drop that exact owned name before rejecting with the original error. If that
 * cleanup also fails, it rejects with an AggregateError whose `cause` and first error are the
 * original error. Its second error names the database, says its drop failed, and has the drop's
 * error as its `cause`, so Bun's renderer, which prints the member errors and not the aggregate's
 * own message, still names the database.
 */
export async function ownDatabase(
  prefix: string,
  variable: ServerVariable = "LEGION_TEST_PG_DSN",
  template?: string
): Promise<OwnDatabase> {
  if (!/^[a-z][a-z0-9_]{0,29}$/.test(prefix)) {
    throw new TypeError(
      `ownDatabase's prefix ${JSON.stringify(prefix)} is not a lowercase letter followed by at ` +
        "most 29 lowercase letters, digits and underscores"
    );
  }
  if (template !== undefined && !/^[a-z][a-z0-9_]{0,62}$/.test(template)) {
    throw new TypeError(
      `ownDatabase's template ${JSON.stringify(template)} is not a lowercase letter followed by ` +
        "at most 62 lowercase letters, digits and underscores"
    );
  }
  const server = process.env[variable];
  if (server === undefined || server === "") {
    throw new Error(
      `${variable} must name the PostgreSQL server a test makes a database of its own on, and ` +
        "it is not set"
    );
  }
  let url: URL;
  try {
    url = new URL(server);
  } catch {
    throw new Error(
      `${variable} holds no URL: a test's own database is given as the server's URL with that ` +
        "database as its path"
    );
  }
  const name = `${prefix}_${randomUUID().replaceAll("-", "")}`;
  url.pathname = `/${name}`;
  const drop = () => onServer(server, `drop database if exists ${name} with (force)`);
  try {
    await onServer(
      server,
      `create database ${name}${template === undefined ? "" : ` template ${template}`} strategy file_copy`
    );
  } catch (acquisitionError) {
    try {
      await drop();
    } catch (rollbackError) {
      throw new AggregateError(
        [
          acquisitionError,
          new Error(`Dropping owned database ${name} failed after its creation failed`, {
            cause: rollbackError,
          }),
        ],
        `Failed to clean up owned database ${name} after its acquisition failed`,
        { cause: acquisitionError }
      );
    }
    throw acquisitionError;
  }
  return {
    name,
    url: url.toString(),
    drop,
  };
}

/**
 * Closes `database`, one that ownDatabase made on the server `variable` names, to new connections,
 * and waits until no session is connected to it, so ownDatabase can copy it as a template:
 * PostgreSQL refuses to copy a database another session is connected to, and it ends a backend a
 * moment after its client closes the connection. The wait is `until`'s, under the row's deadline.
 * The database's drop still removes it.
 */
export async function closeForCopies(
  database: OwnDatabase,
  variable: ServerVariable = "LEGION_TEST_PG_DSN"
): Promise<void> {
  const server = process.env[variable];
  if (server === undefined || server === "") {
    throw new Error(`${variable} must name the PostgreSQL server ${database.name} is on`);
  }
  await onServer(server, `alter database ${database.name} with allow_connections false`);
  const admin = new SQL(server);
  try {
    await until(`no session connected to ${database.name}`, async () => {
      const [row] =
        await admin`select count(*)::int as sessions from pg_stat_activity where datname = ${database.name}`;
      return row.sessions === 0;
    });
  } finally {
    await admin.close();
  }
}

async function onServer(server: string, statement: string): Promise<void> {
  const admin = new SQL(server);
  try {
    await admin.unsafe(statement);
  } finally {
    await admin.close();
  }
}
