import { closeSync, openSync } from "node:fs";
import { mkdir, writeFile } from "node:fs/promises";
import { resolve } from "node:path";

export type Account = { namespace: string; account: string };

export type Token = Account & { audience: string; file: string; pod: boolean };

export type BrokerSettings = {
  binary: string;
  databaseUrl: string;
  issuer: string;
  issuerCaFile: string;
  directory: string;
  project: string;
  person: string;
  daemon: Account;
  workers: Account;
  dispatch: Account;
  listener: Account;
  /** NATS behind the broker's logins: where it is, the directory of its keys, and the machine of each service. */
  nats: { url: string; keys: string; machines: Record<"listener" | "dispatch", string> };
  callers?: Record<string, Account>;
  controllerPod?: string;
};

const podAudience = "cipher";
const exchangeAudience = "legion-broker-exchange";
const natsAudience = "envoy-nats";

const subject = (of: Account) => `system:serviceaccount:${of.namespace}:${of.account}`;

function freePort(): number {
  const held = Bun.listen({ hostname: "127.0.0.1", port: 0, socket: { data() {} } });
  const { port } = held;
  held.stop(true);
  return port;
}

export async function startBroker(settings: BrokerSettings) {
  const { project, person } = settings;
  const directory = resolve(settings.directory);
  const memory = `${directory}/memory.json`;
  const log = `${directory}/broker.log`;
  await mkdir(directory, { recursive: true, mode: 0o700 });
  await writeFile(memory, '{"secrets":[]}', { mode: 0o600 });

  const token = (of: Account, audience: string, name: string, pod = false): Token => ({
    ...of,
    audience,
    file: `${directory}/${name}-token`,
    pod,
  });
  const login = token(settings.daemon, podAudience, "daemon-login");
  const identity = token(settings.daemon, exchangeAudience, "daemon-exchange", true);
  const parties = { ...settings.callers, dispatch: settings.dispatch, listener: settings.listener };
  const callers = Object.fromEntries(
    Object.entries(parties).map(([name, of]) => [name, token(of, podAudience, name)])
  ) as Record<string, Token> & Record<"dispatch" | "listener", Token>;
  // The listener takes the source "dispatch" from Dispatch's own verified identity alone, so that
  // a person's message reaches an agent; the cluster is the issuer the listener verifies.
  const listenerAudience = "envoy-listener";
  const dispatchAtListener = token(settings.dispatch, listenerAudience, "dispatch-listener");

  const natsLogins = {
    dispatch: token(settings.dispatch, natsAudience, "dispatch-nats"),
    listener: token(settings.listener, natsAudience, "listener-nats"),
  };
  const daemonAtNats = token(settings.daemon, natsAudience, "daemon-nats", true);
  const { nats } = settings;

  const address = `127.0.0.1:${freePort()}`;
  const url = `http://${address}`;
  const daemon = subject(settings.daemon);
  const workers = subject(settings.workers);
  const controller = settings.controllerPod ?? `legion-${project.toLowerCase()}-controller`;
  const env = {
    PATH: process.env.PATH ?? "",
    SSL_CERT_FILE: resolve(settings.issuerCaFile),
    BROKER_DATABASE_URL: settings.databaseUrl,
    BROKER_LISTEN_ADDR: address,
    BROKER_PUBLIC_URL: url,
    BROKER_METRICS_LISTEN_ADDR: "127.0.0.1:0",
    BROKER_DRAIN_SECONDS: "0",
    BROKER_SECRETS_STORE: "memory",
    BROKER_MEMORY_SECRETS_FILE: memory,
    BROKER_SECRETS_PREFIX: "example/agent-system/",
    BROKER_SIGNIN: "off",
    BROKER_K8S_OIDC_ISSUER: settings.issuer,
    BROKER_K8S_OIDC_AUDIENCE: podAudience,
    BROKER_EXCHANGE_K8S_AUDIENCE: exchangeAudience,
    BROKER_API_ACCOUNTS: Object.entries(parties)
      .map(([name, of]) => `${name}=${subject(of)}`)
      .join(" "),
    BROKER_SERVICE_LOGINS: `legion-daemon=${daemon}`,
    BROKER_POD_REGISTRARS: `${daemon}=${workers}`,
    BROKER_SERVICES: `legion-worker=${workers}`,
    BROKER_SERVICE_ENROLLERS: "legion-daemon=legion-worker",
    BROKER_EXCHANGE_ACCOUNTS: [
      `${daemon}=${project}=${person}=legion-daemon:${project}`,
      `${workers}=${project}=${person}`,
    ].join(" "),
    BROKER_EXCHANGE_ISSUE_CREATE_PODS: `${workers}=${controller}`,
    BROKER_NATS_URLS: nats.url,
    BROKER_NATS_SEED_FILE: `${nats.keys}/service.seed`,
    BROKER_NATS_ISSUER_SEED_FILE: `${nats.keys}/issuer.seed`,
    BROKER_NATS_XKEY_SEED_FILE: `${nats.keys}/xkey.seed`,
    BROKER_NATS_K8S_AUDIENCE: natsAudience,
    BROKER_NATS_LEGION_PROJECTS: project,
    BROKER_NATS_LISTENER_MACHINE_IDS: Object.values(nats.machines).join(" "),
    BROKER_NATS_SERVICES: [
      `webhook-listener/${nats.machines.listener}/*=${subject(settings.listener)}`,
      `dispatch/${nats.machines.dispatch}/*=${subject(settings.dispatch)}`,
      `daemon/-/*=${daemon}`,
    ].join(" "),
  };

  let running: Bun.Subprocess | undefined;

  async function stop() {
    const ending = running;
    running = undefined;
    if (!ending) return;
    for (const signal of ["SIGTERM", "SIGTERM", "SIGKILL"] as const) {
      ending.kill(signal);
      if (await Promise.race([ending.exited.then(() => true), Bun.sleep(10_000)])) return;
    }
    throw new Error(`the broker, process ${ending.pid}, outlives SIGKILL`);
  }

  async function start() {
    if (running) throw new Error("the broker runs already");
    const output = openSync(log, "a", 0o600);
    const started = Bun.spawn([resolve(settings.binary)], {
      cwd: directory,
      env,
      stdin: "ignore",
      stdout: output,
      stderr: output,
    });
    closeSync(output);
    running = started;
    const until = Date.now() + 60_000;
    while (Date.now() < until && started.exitCode === null && started.signalCode === null) {
      const health = await fetch(`${url}/healthz`, { signal: AbortSignal.timeout(5_000) })
        .then((answer) => answer.text())
        .catch(() => "");
      if (health.includes('"ok"')) return;
      await Bun.sleep(200);
    }
    const ended = started.exitCode ?? started.signalCode;
    await stop();
    throw new Error(
      ended === null
        ? `the broker did not answer ${url}/healthz within 60 seconds, see ${log}`
        : `the broker ended with ${ended}, see ${log}`
    );
  }

  await start();
  return {
    url,
    log,
    tokens: [
      ...[login, identity, daemonAtNats, dispatchAtListener],
      ...Object.values(natsLogins),
      ...Object.values(callers),
    ],
    callers,
    dispatchEnv: {
      DISPATCH_AGENT_SECRETS_URL: url,
      DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE: callers.dispatch.file,
      DISPATCH_ISSUE_CREATE_SCOPE: "on",
      ENVOY_ACCOUNT_TOKEN_FILE: dispatchAtListener.file,
      NATS_SERVICE_TOKEN_FILE: natsLogins.dispatch.file,
    },
    listenerEnv: {
      ENVOY_AGENT_SECRETS_URL: url,
      ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE: callers.listener.file,
      ENVOY_OIDC_ISSUER: settings.issuer,
      ENVOY_OIDC_AUDIENCE: listenerAudience,
      ENVOY_DISPATCH_PRINCIPAL: subject(settings.dispatch),
      NATS_SERVICE_TOKEN_FILE: natsLogins.listener.file,
      SSL_CERT_FILE: env.SSL_CERT_FILE,
    },
    daemonEnv: {
      AGENT_SECRETS_URL: url,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: identity.file,
    },
    daemonConfig: {
      dispatch_token_broker: true,
      nats_daemon_service_token_file: daemonAtNats.file,
      runtime: {
        kubernetes: {
          agent_secrets: { url, token_file: login.file, exchange_audience: exchangeAudience },
          pod: { service_account: settings.workers.account, env: { NATS_AUTH: "broker" } },
        },
      },
    },
    start,
    stop,
  };
}
