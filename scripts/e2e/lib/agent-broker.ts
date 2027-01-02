import { appendFileSync, closeSync, existsSync, openSync, readFileSync, statSync } from "node:fs";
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
  callers?: Record<string, Account>;
  controllerPod?: string;
  /** Makes the broker the sign-in service of these NATS servers. */
  hub?: BrokerHub;
};

export type BrokerHub = {
  servers: string;
  /** The directory of the keys that the servers and the broker share, as natsd writes them. */
  keys: string;
  audience: string;
  listenerMachines: string[];
  /** The place of each service, as BROKER_NATS_SERVICES names it, and who takes it. */
  services: Record<string, Account>;
  /** The way of an agent's messages that a new session gets, where its program can take both. */
  newSessions: "legacy" | "native";
};

const podAudience = "cipher";
const exchangeAudience = "legion-broker-exchange";

const hubAnswers = "the NATS auth service is answering";

const hubEnv = (hub: BrokerHub, project: string) => ({
  BROKER_NATS_URLS: hub.servers,
  BROKER_NATS_SEED_FILE: `${hub.keys}/service.seed`,
  BROKER_NATS_ISSUER_SEED_FILE: `${hub.keys}/issuer.seed`,
  BROKER_NATS_XKEY_SEED_FILE: `${hub.keys}/xkey.seed`,
  BROKER_NATS_K8S_AUDIENCE: hub.audience,
  BROKER_NATS_LEGION_PROJECTS: project,
  BROKER_NATS_LISTENER_MACHINE_IDS: hub.listenerMachines.join(" "),
  BROKER_NATS_SERVICES: Object.entries(hub.services)
    .map(([place, of]) => `${place}=${subject(of)}`)
    .join(" "),
  BROKER_NATS_SESSION_PROFILES: "legacy,native",
  BROKER_NATS_NEW_SESSION_PATH: hub.newSessions,
  BROKER_NATS_NATIVE_INSTALL: "agent-system 1.0.0",
});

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

  const address = `127.0.0.1:${freePort()}`;
  const registrations = `${directory}/registrations.jsonl`;
  const refused = new Set<string>();
  const front = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    idleTimeout: 255,
    async fetch(request) {
      const { pathname, search } = new URL(request.url);
      const body = request.body ? await request.arrayBuffer() : undefined;
      const registers = request.method === "POST" && pathname === "/v1/oauth/exchange/pod-sessions";
      const said = registers ? JSON.parse(Buffer.from(body ?? []).toString("utf8") || "{}") : {};
      const note = (status: number, by: string) =>
        appendFileSync(
          registrations,
          `${JSON.stringify({ at: new Date().toISOString(), session: said.session, thumbprint: said.thumbprint, status, by })}\n`
        );
      if (registers && /^keys-.*refused/.test(process.env.CASE_NAME ?? "") && !refused.has(said.session)) {
        refused.add(said.session);
        note(503, "the run");
        return Response.json({ error: "unavailable" }, { status: 503 });
      }
      // A case writes this file while it wants each registration refused for good.
      if (registers && existsSync(`${directory}/refuses-registrations`)) {
        note(403, "the run");
        return Response.json({ error: "access_denied" }, { status: 403 });
      }
      const headers = new Headers(request.headers);
      headers.delete("host");
      headers.delete("accept-encoding");
      const answer = await fetch(`http://${address}${pathname}${search}`, {
        method: request.method,
        headers,
        body,
        redirect: "manual",
      });
      if (registers) note(answer.status, "the broker");
      return new Response(answer.body, { status: answer.status, headers: answer.headers });
    },
  });
  const url = `http://127.0.0.1:${front.port}`;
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
    ...(settings.hub && hubEnv(settings.hub, project)),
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
    const said = existsSync(log) ? statSync(log).size : 0;
    const signsIn = () =>
      !settings.hub || readFileSync(log).subarray(said).toString("utf8").includes(hubAnswers);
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
      if (health.includes('"ok"') && signsIn()) return;
      await Bun.sleep(200);
    }
    const ended = started.exitCode ?? started.signalCode;
    await stop();
    throw new Error(
      ended === null
        ? `the broker was not ready at ${url}/healthz within 60 seconds, see ${log}`
        : `the broker ended with ${ended}, see ${log}`
    );
  }

  await start();
  return {
    url,
    log,
    tokens: [login, identity, dispatchAtListener, ...Object.values(callers)],
    callers,
    dispatchEnv: {
      DISPATCH_AGENT_SECRETS_URL: url,
      DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE: callers.dispatch.file,
      DISPATCH_ISSUE_CREATE_SCOPE: "on",
      ENVOY_ACCOUNT_TOKEN_FILE: dispatchAtListener.file,
    },
    listenerEnv: {
      ENVOY_AGENT_SECRETS_URL: url,
      ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE: callers.listener.file,
      ENVOY_OIDC_ISSUER: settings.issuer,
      ENVOY_OIDC_AUDIENCE: listenerAudience,
      ENVOY_DISPATCH_PRINCIPAL: subject(settings.dispatch),
      SSL_CERT_FILE: env.SSL_CERT_FILE,
    },
    daemonEnv: {
      AGENT_SECRETS_URL: url,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: identity.file,
    },
    daemonConfig: {
      dispatch_token_broker: true,
      runtime: {
        kubernetes: {
          agent_secrets: { url, token_file: login.file, exchange_audience: exchangeAudience },
          pod: { service_account: settings.workers.account },
        },
      },
    },
    start,
    stop,
  };
}
