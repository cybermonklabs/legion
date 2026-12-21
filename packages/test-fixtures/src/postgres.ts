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
   * it on the server. A backend that outlives the forced drop's SIGTERM is named, waited for and
   * dropped past ({@link dropOwned}). A second call finds nothing to drop.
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
 * pod's or CI's template1 has pgvector.
 *
 * It throws, naming the variable, where the variable is unset or empty or holds no URL, and
 * naming `prefix` where that is not a lowercase letter followed by at most 29 lowercase letters,
 * digits and underscores: the name goes into the statement unquoted and must fit PostgreSQL's 63
 * bytes. Neither refusal prints the server's URL, which carries its password.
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
  variable: ServerVariable = "LEGION_TEST_PG_DSN"
): Promise<OwnDatabase> {
  if (!/^[a-z][a-z0-9_]{0,29}$/.test(prefix)) {
    throw new TypeError(
      `ownDatabase's prefix ${JSON.stringify(prefix)} is not a lowercase letter followed by at ` +
        "most 29 lowercase letters, digits and underscores"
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
  const drop = () => dropOwned(server, name);
  try {
    await onServer(server, `create database ${name} strategy file_copy`);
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

async function onServer(server: string, statement: string): Promise<void> {
  const admin = new SQL(server);
  try {
    await admin.unsafe(statement);
  } finally {
    await admin.close();
  }
}

/** A backend of a database as pg_stat_activity shows it. */
interface Backend {
  readonly pid: number;
  readonly application_name: string | null;
  readonly backend_type: string | null;
  readonly state: string | null;
  readonly wait_event_type: string | null;
  readonly wait_event: string | null;
  readonly backend_start: Date | null;
}

/** PostgreSQL's 55006, object_in_use. */
const OBJECT_IN_USE = "55006";

/**
 * Each drop that waits for backends to leave, by database, with them as its wait last read. A drop
 * whose wait gave up stays until its connection has closed.
 */
const waitingDrops = new Map<string, readonly Backend[]>();

/**
 * One line for each drop of an owned database that waits for backends to leave, naming each
 * backend as the drop's wait last read it. A drop whose wait gave up keeps its line until its
 * connection has closed, which is when its own failure, naming the same backends, moves on. A wait
 * around the drop that ends at the same deadline and gives up in between names them from here
 * (codex-shared-real.test.ts's teardown steps).
 */
export function dropsWaiting(): string[] {
  return [...waitingDrops].map(
    ([name, backends]) =>
      `Dropping ${name} answered 55006 and waits for its backends to leave: ${described(backends)}`
  );
}

/**
 * Drops `name` from `server` with force. PostgreSQL's forced drop sends each other backend of the
 * database SIGTERM, waits 5 s for them to exit, and answers 55006 while one is still attached
 * (CountOtherDBBackends). On that answer this names each backend still attached, waits until those
 * backends have left pg_stat_activity, and drops once more: two attempts at most, the second only
 * once the named backends are gone, and a second 55006 fails naming the backends attached then.
 * The wait is `until` of `./wait`, which ends at the row's guard under `bun test` and at
 * LEGION_PROOF_DEADLINE_MS outside it; past that, the drop fails naming each backend still there
 * with its pid and state; while it waits, and until its connection has closed after a wait that
 * gave up, `dropsWaiting` names them. The Go tests' `testdb.Drop`
 * (packages/daemon/internal/testpg/testdb/testdb.go) names its holders the same way.
 */
async function dropOwned(server: string, name: string): Promise<void> {
  const statement = `drop database if exists ${name} with (force)`;
  const admin = new SQL(server);
  try {
    if ((await inUseRefusal(admin, statement)) === undefined) return;
    let attached = await backendsOf(admin, name);
    console.error(
      `Dropping ${name} answered 55006: backends still attached after the forced drop's SIGTERM: ` +
        `${described(attached)}; waiting for them to leave`
    );
    const pids = attached.map((backend) => backend.pid);
    waitingDrops.set(name, attached);
    try {
      await until(`backends ${pids.join(", ")} to leave database ${name}`, async () => {
        attached = (await backendsOf(admin, name)).filter((backend) => pids.includes(backend.pid));
        waitingDrops.set(name, attached);
        return attached.length === 0;
      });
    } catch (gaveUp) {
      throw new Error(
        `Dropping ${name} answered 55006, and the wait for its backends to leave ended with them ` +
          `still attached: ${described(attached)}`,
        { cause: gaveUp }
      );
    }
    waitingDrops.delete(name);
    const refusedAgain = await inUseRefusal(admin, statement);
    if (refusedAgain === undefined) return;
    throw new Error(
      `Dropping ${name} answered 55006 again once backends ${pids.join(", ")} had left: ` +
        `backends attached now: ${described(await backendsOf(admin, name))}`,
      { cause: refusedAgain }
    );
  } finally {
    try {
      await admin.close();
    } finally {
      waitingDrops.delete(name);
    }
  }
}

/** Runs the forced drop, and answers PostgreSQL's 55006 where it refused the drop so. */
async function inUseRefusal(admin: SQL, statement: string): Promise<Error | undefined> {
  try {
    await admin.unsafe(statement);
    return undefined;
  } catch (error) {
    if (error instanceof SQL.PostgresError && error.errno === OBJECT_IN_USE) return error;
    throw error;
  }
}

// No statement text is read, as testdb.Drop reads none (testdb.go:260-263): ownDatabase makes the
// database of every caller, from any Bun test to a capture script, a caller can open clients of
// its own on it (kind-at-cut/capture.ts:80), and a statement can hold a role's password, which a
// public CI log would then show.
async function backendsOf(admin: SQL, name: string): Promise<Backend[]> {
  return await admin<Backend[]>`
    select pid, application_name, backend_type, state, wait_event_type, wait_event, backend_start
    from pg_stat_activity where datname = ${name} and pid <> pg_backend_pid() order by pid`;
}

function described(backends: readonly Backend[]): string {
  if (backends.length === 0) return "none";
  return backends
    .map((backend) => {
      const wait =
        backend.wait_event_type === null && backend.wait_event === null
          ? "none"
          : `${backend.wait_event_type ?? ""}/${backend.wait_event ?? ""}`;
      return (
        `pid=${backend.pid} type=${backend.backend_type ?? "not visible"} ` +
        `application=${JSON.stringify(backend.application_name ?? "")} ` +
        `state=${backend.state ?? ""} wait=${wait} ` +
        `started=${backend.backend_start?.toISOString() ?? "unknown"}`
      );
    })
    .join("; ");
}
