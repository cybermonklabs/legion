import { randomUUID } from "node:crypto";
import { SQL } from "bun";
import { until } from "./wait";

export type ServerVariable = "LEGION_TEST_PG_DSN" | "DISPATCH_TEST_DATABASE_URL";

export interface OwnDatabase {
  readonly name: string;
  readonly url: string;
  drop(): Promise<void>;
}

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

interface Backend {
  readonly pid: number;
  readonly application_name: string | null;
  readonly backend_type: string | null;
  readonly state: string | null;
  readonly wait_event_type: string | null;
  readonly wait_event: string | null;
  readonly backend_start: Date | null;
}

const OBJECT_IN_USE = "55006";

const waitingDrops = new Map<string, readonly Backend[]>();

export function dropsWaiting(): string[] {
  return [...waitingDrops].map(
    ([name, backends]) =>
      `Dropping ${name} answered 55006 and waits for its backends to leave: ${described(backends)}`
  );
}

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

async function inUseRefusal(admin: SQL, statement: string): Promise<Error | undefined> {
  try {
    await admin.unsafe(statement);
    return undefined;
  } catch (error) {
    if (error instanceof SQL.PostgresError && error.errno === OBJECT_IN_USE) return error;
    throw error;
  }
}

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
