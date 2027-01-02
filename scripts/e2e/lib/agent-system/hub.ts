import { appendFileSync, mkdirSync } from "node:fs";
import { connect } from "node:net";
import { join } from "node:path";
import type { Account, BrokerHub, Token } from "../agent-broker";
import type { Kube } from "./api";
import { answers, freePort, type Processes, run, tell } from "./processes";
import type { Settings } from "./services";

/** How the messages of Envoy reach an agent of the copy. */
export const mailWays = ["open", "listener", "mailbox", "moves"] as const;
export type MailWay = (typeof mailWays)[number];

export type HubSettings = {
  processes: Processes;
  built: string;
  directory: string;
  /** The port of the first server; the others take free ones. */
  port: number;
  way: Exclude<MailWay, "open">;
  project: string;
  daemon: Account;
  listener: Account;
  dispatch: Account;
};

const audience = "envoy-nats";
const mailboxes = join(
  import.meta.dir,
  "../../../../packages/envoy/nativeclient/testdata/mailbox-stream.json"
);

type Build = { version: string; git_commit: string };

/** What a NATS server says of itself to each client that connects. */
function buildOf(port: number): Promise<Build> {
  const { promise, resolve, reject } = Promise.withResolvers<Build>();
  let said = "";
  const socket = connect(port, "127.0.0.1");
  const late = setTimeout(() => reject(new Error(`port ${port} says ${said || "nothing"}`)), 5000);
  socket.on("error", reject);
  socket.on("data", (data) => {
    said += data;
    const info = /^INFO (\{.*\})\s*\n/.exec(said);
    if (info) resolve(JSON.parse(info[1]));
  });
  return promise.finally(() => {
    clearTimeout(late);
    socket.destroy();
  });
}

/** The names in the namespace of the services, one for each of Envoy's programs that signs in. */
export const hubAccounts = [
  "catchup",
  "role-service",
  "session-move",
  "fanout",
  "dispatch-listener",
] as const;
type HubAccount = (typeof hubAccounts)[number];

/** The row of the role service for the daemon of the project, which sends as itself. */
const trustedDaemon = (project: string) => ({
  kind: "daemon",
  identity: project.toLowerCase().replace(/[^a-z0-9]/g, ""),
  scope: {
    scope: "named",
    read_only: false,
    approve_only: false,
    projects: [project],
    binding_generation: 0,
  },
});

/** Starts three NATS servers that ask the broker who a client is, with the stores that Envoy's services need. */
export async function startHub(own: HubSettings) {
  const { processes, built, directory, way } = own;
  const program = (name: string) => join(built, "bin", name);
  const keys = join(directory, "hub");
  mkdirSync(keys, { mode: 0o700 });
  const seed = join(keys, "static.seed");
  const clients = [own.port, await freePort(), await freePort()];
  const routes = [await freePort(), await freePort(), await freePort()].map(
    (port) => `nats://127.0.0.1:${port}`
  );
  for (const [at, port] of clients.entries()) {
    const words = {
      a: "127.0.0.1",
      p: `${port}`,
      n: `envoy-${at + 1}`,
      store_dir: join(directory, `nats-${at + 1}`),
      cluster: routes[at],
      cluster_name: "envoy-local",
      routes: routes.join(","),
      "callout-keys": keys,
      "callout-static-seed": seed,
    };
    await processes.start(`nats-${at + 1}`, {
      argv: [program("natsd"), ...Object.entries(words).flatMap(([key, of]) => [`-${key}`, of])],
      healthy: () => buildOf(port),
    });
  }
  const servers = clients.map((port) => `nats://127.0.0.1:${port}`);
  tell(`three NATS servers with a sign-in serve ${servers.join(",")}`);
  const list = servers.join(",");
  const made = async (name: string, words: string[], env: Settings = {}) => {
    const said = await run([program(name), ...words], {
      env: { ...(process.env as Settings), ...env },
    });
    appendFileSync(processes.logOf("hub-stores"), said);
  };
  const stores = (...words: string[]) =>
    made("nativestores", ["-servers", list, "-seed-file", seed, ...words]);
  const topology = () =>
    made("topologyrun", [
      ...["apply", "--servers", list, "--seed-file", seed, "--set", "one"],
      ...["--max-store-bytes", "268435456", "--placement-wait", "180s"],
    ]);
  await stores("await");
  await made(
    "fixturebuckets",
    ["-url", servers[0], "-replicas", "3", "-ci-evidence", "-private-projects"],
    { FIXTUREBUCKETS_NKEY_SEED_FILE: seed }
  );
  await topology();
  await stores("-mailboxes", mailboxes, "stores");
  tell("the NATS servers have the stores of Envoy's services");

  const token = (name: string, of: Account): Token => ({
    ...of,
    audience,
    file: join(keys, `${name}-token`),
    pod: false,
  });
  const party = (account: HubAccount): Account => ({ namespace: own.dispatch.namespace, account });
  const tokens = {
    listener: token("listener", own.listener),
    dispatch: token("dispatch", own.dispatch),
    catchup: token("catchup", party("catchup")),
    roles: token("role-service", party("role-service")),
    move: token("session-move", party("session-move")),
    fanout: token("fanout", party("fanout")),
    dispatchListener: token("dispatch-listener", party("dispatch-listener")),
  };
  const hasMailboxes = way !== "listener";

  /** Starts what needs the log that the listener makes, before Dispatch starts. */
  async function serve() {
    await stores("log");
    await topology();
    await stores(way === "mailbox" ? "roles-to-service" : "roles-to-listener");
    const { version, git_commit } = await buildOf(clients[0]);
    const build = { Version: version, GitCommit: git_commit };
    const shared = { PATH: process.env.PATH ?? "", HOME: keys, TMPDIR: directory };
    const begin = async (name: string, env: (port: number) => Settings, runs = name) => {
      const port = await freePort();
      await processes.start(name, {
        argv: [program(runs)],
        env: { ...shared, ...env(port) },
        healthy: answers(`http://127.0.0.1:${port}/readyz`),
        within: 180,
      });
      tell(`${name} serves`);
    };
    await begin("fanout", (port) => ({
      NATS_URLS: list,
      ENVOY_FANOUT_NATS_TOKEN_FILE: tokens.fanout.file,
      ENVOY_FANOUT_HEALTH_PORT: `${port}`,
      ENVOY_FANOUT_INSTRUCTIONS_FROM: "2026-01-01T00:00:00Z",
      ENVOY_TEST_HUB_RULE: JSON.stringify({
        Patched: [build],
        Marks: [{ Build: build, Members: ["fix-numbered-old-block-get"] }],
      }),
    }));
    await stores("placed");
    await begin("catchup", (port) => ({
      ENVOY_CATCHUP_NATS_URLS: list,
      ENVOY_CATCHUP_NATS_TOKEN_FILE: tokens.catchup.file,
      ENVOY_CATCHUP_HEALTH_PORT: `${port}`,
      ENVOY_CATCHUP_OLD_MAIL_GIB: "2",
      GOMEMLIMIT: "3GiB",
    }));
    await begin("role-service", (port) => ({
      NATS_URLS: list,
      NATS_SERVICE_TOKEN_FILE: tokens.roles.file,
      ENVOY_ROLE_LISTEN_ADDR: `127.0.0.1:${port}`,
      ENVOY_ROLE_TRUSTED_SCOPES: JSON.stringify([trustedDaemon(own.project)]),
    }));
    // Dispatch asks this listener about sessions at DISPATCH_SESSION_DELIVERY=envoy.
    if (hasMailboxes)
      await begin(
        "dispatch-listener",
        (port) => ({
          NATS_URLS: list,
          NATS_SERVICE_TOKEN_FILE: tokens.dispatchListener.file,
          ENVOY_LISTEN_HOST: "127.0.0.1",
          PORT: `${port}`,
          ENVOY_API_TOKEN: crypto.randomUUID(),
          ENVOY_MACHINE_ID: "agent-system-dispatch",
          ENVOY_NO_SESSION_CONSUMER_GRANT: "true",
          ENVOY_DISPATCH_ENDPOINTS: "on",
        }),
        "listener"
      );
  }

  const broker: BrokerHub = {
    servers: list,
    keys,
    audience,
    listenerMachines: ["agent-system", "agent-system-dispatch"],
    newSessions: way === "mailbox" ? "native" : "legacy",
    services: {
      "webhook-listener/agent-system/*": own.listener,
      "dispatch/agent-system-dispatch/*": own.dispatch,
      "dispatch-listener/agent-system-dispatch/*": party("dispatch-listener"),
      "daemon/-/-": own.daemon,
      "catchup-answer/-/*": party("catchup"),
      "catchup-store/-/*": party("catchup"),
      "role-service/-/*": party("role-service"),
      "role-storage/-/*": party("role-service"),
      "session-move/-/*": party("session-move"),
      "fanout/-/*": party("fanout"),
      "fanout-answer/-/*": party("fanout"),
    },
  };
  /** The daemon's own settings, where its pods reach the servers at the name HOST. */
  const daemonConfig = (host: string): Kube => {
    const urls = () => clients.map((port) => `nats://${host}:${port}`);
    return {
      nats_urls: urls(),
      ...(hasMailboxes && { native_nats_urls: urls() }),
      nats_daemon_service_token_file: "/var/run/legion-broker/hub",
      scoped_nats_intake: true,
      ...(hasMailboxes && { role_service: true }),
      runtime: { kubernetes: { pod: { env: { NATS_AUTH: "broker" } } } },
    };
  };
  return {
    url: list,
    broker,
    tokens: Object.values(tokens),
    audience,
    serve,
    listenerEnv: { NATS_SERVICE_TOKEN_FILE: tokens.listener.file },
    dispatchEnv: {
      NATS_SERVICE_TOKEN_FILE: tokens.dispatch.file,
      DISPATCH_ROLE_DELIVERY: hasMailboxes ? "service" : "listener",
      ...(hasMailboxes && { DISPATCH_NATIVE_NATS_URLS: list, DISPATCH_SESSION_DELIVERY: "envoy" }),
    },
    daemonConfig,
    described: {
      way,
      servers: list,
      seed_file: seed,
      stores: program("nativestores"),
      admin: program("envoy-admin"),
      move_token_file: tokens.move.file,
    },
  };
}

export type Hub = Awaited<ReturnType<typeof startHub>>;
