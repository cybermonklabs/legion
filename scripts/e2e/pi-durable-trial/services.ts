import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdirSync, writeFileSync } from "node:fs";
import { type AddressInfo, createServer } from "node:net";
import { join } from "node:path";
import { type Machine, TrialFault, until } from "./machine.ts";
import type { Json } from "./server.ts";

/**
 * Where the trial's shared services listen; `address` is the name that every machine reaches them by. The destination
 * has a key of its own, since the model's shell holds its URL.
 */
export interface Services {
  readonly address: string;
  readonly destination: string;
  readonly relay: string;
  readonly postgresPort: number;
  readonly rivetPort: number;
}

/** What the services need to start. */
export interface ServiceOptions {
  readonly control: Machine;
  readonly address: string;
  readonly bind: string;
  readonly key: string;
  readonly directory: string;
  readonly gateway: string;
  readonly tokenFile: string;
  readonly postgres: string;
  readonly rivet: string;
}

async function freePorts(count: number): Promise<number[]> {
  const servers = await Promise.all(
    Array.from({ length: count }, async () => {
      const server = createServer();
      const { promise, resolve } = Promise.withResolvers<void>();
      server.listen(0, "127.0.0.1", resolve);
      await promise;
      return server;
    })
  );
  const ports = servers.map((server) => (server.address() as AddressInfo).port);
  for (const server of servers) server.close();
  return ports;
}

function run(program: string, argv: readonly string[], env: Record<string, string> = {}): string {
  const done = spawnSync(program, argv, { encoding: "utf8", env: { ...process.env, ...env } });
  if (done.status !== 0)
    throw new Error(`${program} ${argv[0] ?? ""} failed: ${done.error ?? done.stderr}`);
  return done.stdout;
}

/** Calls the Rivet control plane's own API. */
export async function rivetApi(
  origin: string,
  key: string,
  method: string,
  path: string,
  body?: Json
): Promise<Json> {
  const response = await fetch(`${origin}${path}`, {
    method,
    headers: { authorization: `Bearer ${key}`, "content-type": "application/json" },
    ...(body === undefined ? {} : { body: JSON.stringify(body) }),
  });
  const text = await response.text();
  if (!response.ok) throw new Error(`${method} ${path}: ${response.status} ${text}`);
  return text === "" ? {} : (JSON.parse(text) as Json);
}

function query(services: Services, key: string, database: string, statement: string): string {
  const { address, postgresPort } = services;
  const where = ["-h", address, "-p", String(postgresPort), "-U", "trial", "-d", database];
  const flags = ["-X", "-q", "-A", "-t", "-v", "ON_ERROR_STOP=1", "-c", statement];
  return run("psql", [...where, ...flags], { PGPASSWORD: key });
}

/** Runs one SQL statement on the trial's own PostgreSQL and returns its rows as unaligned text. */
export function sql(services: Services, key: string, database: string, statement: string): string {
  try {
    return query(services, key, database, statement);
  } catch (error) {
    throw new TrialFault(String(error), { cause: error });
  }
}

/** The URL of one database of the trial's own PostgreSQL. */
export function dsn(
  services: Services,
  key: string,
  database: string,
  port = services.postgresPort
): string {
  const host = port === services.postgresPort ? services.address : "127.0.0.1";
  return `postgres://trial:${key}@${host}:${port}/${database}?sslmode=disable`;
}

/** Starts the destination, the model relay, PostgreSQL and the Rivet control plane on the control machine. */
export async function startServices(options: ServiceOptions): Promise<Services> {
  const { control, address, bind, key, directory } = options;
  const data = join(directory, `services-${Date.now()}`);
  for (const part of ["objects", "log", "sockets"])
    mkdirSync(join(data, part), { recursive: true });
  const destinationKey = createHash("sha256").update(`${key} destination`).digest("hex");
  const serve = (program: string, itsKey: string, extra: readonly string[]) => [
    process.execPath,
    join(import.meta.dirname, program),
    ...["--host", bind, "--port", "0", "--port-file", "port", "--key", itsKey],
    ...["--log", "log.jsonl"],
    ...extra,
  ];
  await control.start("destination", serve("destination.ts", destinationKey, []));
  await control.start(
    "relay",
    serve("relay.ts", key, ["--upstream", options.gateway, "--token-file", options.tokenFile])
  );

  const [postgresPort, guard, peer, metrics, gateway] = (await freePorts(5)) as [
    number,
    number,
    number,
    number,
    number,
  ];
  const password = join(data, "password");
  writeFileSync(password, key, { mode: 0o600 });
  const cluster = join(data, "postgres");
  run(join(options.postgres, "initdb"), [
    ...["-D", cluster, "-U", "trial", "-E", "UTF8", "--no-sync"],
    ...["--auth-local=trust", "--auth-host=scram-sha-256", `--pwfile=${password}`],
  ]);
  writeFileSync(
    join(cluster, "pg_hba.conf"),
    "host all trial all scram-sha-256\nlocal all all trust\n"
  );
  await control.start("postgres", [
    join(options.postgres, "postgres"),
    ...["-D", cluster, "-p", String(postgresPort), "-k", join(data, "sockets")],
    ...["-c", `listen_addresses=${bind}`, "-c", "max_connections=200"],
  ]);

  const origin = `http://${address}:${guard}`;
  const configuration = join(data, "rivet.json");
  writeFileSync(
    configuration,
    JSON.stringify({
      auth: { admin_token: key },
      guard: { host: bind, port: guard },
      api_peer: { host: "127.0.0.1", port: peer },
      metrics: { host: "127.0.0.1", port: metrics },
      object_storage: { primary: { file_system: { path: join(data, "objects") } } },
      storage: { log_directory: join(data, "log"), auto_provision_partitions: 1 },
      telemetry: { enabled: false },
      pegboard: { gateway_port: gateway },
      topology: {
        datacenter_label: 1,
        datacenters: {
          default: {
            datacenter_label: 1,
            is_leader: true,
            public_url: origin,
            peer_url: `http://127.0.0.1:${peer}`,
          },
        },
      },
    }),
    { mode: 0o600 }
  );
  await control.start("rivet", [options.rivet, "--config", configuration], { RUST_LOG: "info" });

  const local = (url: string) => url.replace(control.address, address);
  const services: Services = {
    address,
    destination: local(await control.listening("destination", destinationKey)),
    relay: local(await control.listening("relay", key)),
    postgresPort,
    rivetPort: guard,
  };
  await until("PostgreSQL", 60, async () => query(services, key, "postgres", "select 1") !== "");
  await until("the Rivet control plane", 600, async () => (await fetch(`${origin}/ready`)).ok);
  return services;
}
