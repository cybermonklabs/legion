import { chmodSync, mkdirSync, rmSync, writeFileSync } from "node:fs";
import { connect, createServer } from "node:net";
import { join } from "node:path";
import { answers, freePort, type Processes, run, tell, until } from "./processes";

export type Settings = Record<string, string>;
export type Ports = { nats: number; listener: number; dispatch: number };
/** An address at which a program outside this machine's loopback, or a pod, reaches a service. */
export type Names = { dispatch: string[]; listener: string[] };
export type ServicesSettings = {
  processes: Processes;
  /** What agent-system-build.sh made. */
  built: string;
  directory: string;
  listen: string;
  ports: Ports;
  /** A server whose user may create databases; without it, one of this run's own starts. */
  postgres?: string;
  project: string;
  repository: string;
  /** The person whose work the copy does. */
  person: string;
  dispatchEnv: Settings;
  listenerEnv: Settings;
  webhookSecret: string;
  names?: Names;
};
export type Services = {
  postgres: string;
  databases: Record<"dispatch" | "legion" | "sessions" | "broker", string>;
  nats: string;
  listener: string;
  listenerToken: string;
  dispatch: string;
  dispatchToken: string;
};

/** The machine of each service at Envoy, which its login at NATS names. */
export const machines = { listener: "agent-system", dispatch: "agent-system-dispatch" };

export const random = () => Buffer.from(crypto.getRandomValues(new Uint8Array(24))).toString("hex");

export function keep(file: string, text: string): string {
  writeFileSync(file, text, { mode: 0o600 });
  return file;
}

const postgresBinaries = process.env.AGENT_SYSTEM_PG_BIN ?? "/usr/lib/postgresql/18/bin";

async function startPostgres(processes: Processes, directory: string): Promise<string> {
  const data = join(directory, "postgres");
  const sockets = join("/tmp", `as-${process.pid}`);
  const port = await freePort();
  const program = (name: string) => join(postgresBinaries, name);
  mkdirSync(sockets, { recursive: true, mode: 0o700 });
  process.on("exit", () => rmSync(sockets, { recursive: true, force: true }));
  const init = ["--username=postgres", "--auth=trust", "--encoding=UTF8", "--locale=en_US.UTF-8"];
  await run([program("initdb"), "--pgdata", data, "--no-sync", ...init]);
  const options = {
    port: `${port}`,
    listen_addresses: "127.0.0.1",
    unix_socket_directories: sockets,
    fsync: "off",
    full_page_writes: "off",
    synchronous_commit: "off",
    max_connections: "600",
    max_prepared_transactions: "10",
    shared_buffers: "256MB",
    shared_preload_libraries: "pg_textsearch",
    "pg_textsearch.compress_segments": "off",
    huge_pages: "off",
    dynamic_shared_memory_type: "mmap",
    jit: "off",
    wal_level: "minimal",
    max_wal_senders: "0",
  };
  const words = Object.entries(options).flatMap(([name, value]) => ["-c", `${name}=${value}`]);
  const url = `postgres://postgres@127.0.0.1:${port}/postgres?sslmode=disable`;
  await processes.start("postgres", {
    argv: [program("postgres"), "-D", data, ...words],
    healthy: () => run(["psql", url, "-Atc", "select 1"]),
  });
  return url;
}

async function makeDatabases(postgres: string): Promise<Services["databases"]> {
  const at = (name: string) => postgres.replace(/^([^/]+\/\/[^/?]+)\/[^/?]*/, `$1/${name}`);
  const names = ["dispatch", "legion", "sessions", "broker"] as const;
  for (const name of names) {
    await run(["psql", postgres, "-qAtc", `create database ${name}`]);
    const extensions =
      "create extension if not exists vector; create extension if not exists pg_textsearch";
    if (name === "dispatch") await run(["psql", at(name), "-qAtc", extensions]);
  }
  return Object.fromEntries(names.map((name) => [name, at(name)])) as Services["databases"];
}

export const near = (listen: string) => (listen === "0.0.0.0" ? "127.0.0.1" : listen);

/** natsd takes loopback alone, so a run that pods reach gets a door in front of it. */
async function natsPort(listen: string, port: number): Promise<number> {
  if (listen === near(listen)) return port;
  const behind = await freePort();
  const door = createServer((client) => {
    const server = connect(behind, "127.0.0.1");
    for (const [one, other] of [
      [client, server],
      [server, client],
    ]) {
      one.on("error", () => other.destroy());
      one.on("close", () => other.destroy());
      one.pipe(other);
    }
  });
  await new Promise<void>((resolve, reject) => {
    door.once("error", reject);
    door.listen(port, listen, resolve);
  });
  door.unref();
  return behind;
}

/** Starts PostgreSQL and NATS, which every other service needs. With logins, NATS admits only whom the broker admits. */
export async function startStores(settings: ServicesSettings, logins = false) {
  const { processes, built, directory, listen, ports } = settings;
  const postgres = settings.postgres ?? (await startPostgres(processes, directory));
  const store = join(directory, "nats");
  const nats = `nats://${near(listen)}:${ports.nats}`;
  const natsAt = `${await natsPort(listen, ports.nats)}`;
  const natsKeys = join(directory, "nats-keys");
  const seed = join(natsKeys, "static.seed");
  if (logins) mkdirSync(natsKeys, { mode: 0o700 });
  const login = logins ? ["-callout-keys", natsKeys, "-callout-static-seed", seed] : [];
  const buckets = [join(built, "bin/fixturebuckets"), "-url", nats];
  const ready = () =>
    run(
      [...buckets, "-ci-evidence", "-private-projects"],
      logins ? { env: { FIXTUREBUCKETS_NKEY_SEED_FILE: seed } } : {}
    );
  const [databases] = await Promise.all([
    makeDatabases(postgres),
    processes.start("nats", {
      argv: [
        join(built, "bin/natsd"),
        ...["-a", near(listen), "-p", natsAt, "-store_dir", store],
        ...login,
      ],
      healthy: ready,
    }),
  ]);
  return { postgres, databases, nats, natsKeys };
}

/** Starts the listener and Dispatch over these stores and makes the project. */
export async function startServices(
  settings: ServicesSettings,
  stores: Awaited<ReturnType<typeof startStores>>
): Promise<Services> {
  const { processes, built, directory, listen, ports, person, project, repository } = settings;
  const [listenerToken, dispatchToken] = [random(), random()];
  const listener = `http://${near(listen)}:${ports.listener}`;
  const dispatch = `http://${near(listen)}:${ports.dispatch}`;
  const home = join(directory, "dispatch-home");
  mkdirSync(home, { recursive: true });
  chmodSync(home, 0o700);
  const shared = { PATH: process.env.PATH ?? "", HOME: home, TMPDIR: directory };
  const origins = (own: string, names: string[] = [], port: number) =>
    [own, ...names.map((name) => `http://${name}:${port}`)].join(",");
  const nats = { NATS_URLS: stores.nats, ENVOY_ALLOW_REMOTE_NATS: "1" };
  await processes.start("listener", {
    argv: [join(built, "bin/listener")],
    env: {
      ...shared,
      ...nats,
      ENVOY_LISTEN_HOST: listen,
      PORT: `${ports.listener}`,
      ...(settings.listenerEnv.ENVOY_AGENT_SECRETS_URL && {
        ENVOY_PUBLIC_URL: listener,
        ENVOY_PROOF_ORIGINS: origins(listener, settings.names?.listener, ports.listener),
      }),
      ENVOY_HOST_BRIDGE: near(listen),
      ENVOY_API_TOKEN: listenerToken,
      ENVOY_GITHUB_WEBHOOK_SECRET: settings.webhookSecret,
      ENVOY_MACHINE_ID: machines.listener,
      ...settings.listenerEnv,
    },
    healthy: answers(`${listener}/readyz`),
  });
  await processes.start("dispatch", {
    argv: [join(built, "bin/dispatch")],
    env: {
      ...shared,
      ...nats,
      XDG_CONFIG_HOME: join(home, "config"),
      XDG_DATA_HOME: join(home, "data"),
      XDG_CACHE_HOME: join(home, "cache"),
      DATABASE_URL: stores.databases.dispatch,
      DISPATCH_LISTEN_HOST: listen,
      DISPATCH_PORT: `${ports.dispatch}`,
      DISPATCH_SERVER_URL: dispatch,
      DISPATCH_IDENTITY: "header:X-Dispatch-User",
      DISPATCH_IDENTITY_HEADER_TRUSTED: "1",
      DISPATCH_AGENT_TOKEN: dispatchToken,
      DISPATCH_SIGNING_KEY: random(),
      DISPATCH_WEB_DIST: join(built, "web"),
      DISPATCH_CREATE_HELD_PLAN_FIELDS: "on",
      DISPATCH_PROOF_ORIGINS: origins(dispatch, settings.names?.dispatch, ports.dispatch),
      ENVOY_URL: listener,
      ENVOY_TOKEN: listenerToken,
      ENVOY_MACHINE_ID: machines.dispatch,
      ...settings.dispatchEnv,
    },
    healthy: answers(`${dispatch}/healthz`),
    within: 300,
  });
  const call = async (method: string, path: string, body?: unknown) => {
    const answer = await fetch(`${dispatch}${path}`, {
      method,
      headers: { "content-type": "application/json", "x-dispatch-user": person },
      body: body ? JSON.stringify(body) : undefined,
    });
    const text = await answer.text();
    if (!answer.ok) throw new Error(`${method} ${path} answered ${answer.status}: ${text}`);
    return text;
  };
  await until("the project", 30, () =>
    call("POST", "/api/v1/projects", { key: project, name: project })
  );
  await call("PATCH", `/api/v2/projects/${project}`, { default_repository: repository });
  tell(`Dispatch serves ${dispatch} with the project ${project} of ${repository}`);
  const { natsKeys: _, ...kept } = stores;
  return { ...kept, listener, listenerToken, dispatch, dispatchToken };
}
