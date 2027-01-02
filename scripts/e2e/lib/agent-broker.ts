import { closeSync, openSync, renameSync, rmSync } from "node:fs";
import { mkdir, writeFile } from "node:fs/promises";
import { resolve } from "node:path";

export type Account = { namespace: string; account: string };

export type Token = Account & { audience: string; file: string; pod: boolean };

export type BrokerSettings<Caller extends KnownCaller = never> = {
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
  callers?: Record<Caller, Account>;
  logins?: Record<string, Account> & { "legion-daemon"?: never };
  controllerPod?: string;
};

const podAudience = "agent-secrets";
const exchangeAudience = "legion-broker-exchange";
/** The audience of the token that legion-harness roles relays to the daemon for each pod it
 * registers (roles' --pod-registration-token-file). */
const podRegistrationAudience = "legion-broker-pod-registration";

const subject = (of: Account) => `system:serviceaccount:${of.namespace}:${of.account}`;

/** The API callers the broker knows: it refuses any other BROKER_API_ACCOUNTS name at boot
 * (packages/envoy/internal/cipher/api/routes_table.go, accountPowers). A service that only logs in
 * belongs in `logins`, not here. */
export const knownCallers = [
  "access-review",
  "dispatch",
  "group-sync",
  "legion-daemond",
  "listener",
  "token-reader",
] as const;
export type KnownCaller = (typeof knownCallers)[number];

/** A started broker. `ReturnType<typeof startBroker>` alone would take the constraint of `Caller`,
 * every known caller, and so ask for callers that a copy never starts. */
export type Broker<Caller extends KnownCaller = never> = Awaited<
  ReturnType<typeof startBroker<Caller>>
>;

/** Writes a fresh token for each token the copy mints itself (not a pod's own, not one `skip`
 * names), replacing each file whole so that a reader never sees half a token. */
export async function refreshTokens(
  tokens: readonly Token[],
  ask: (token: Token) => Promise<string>,
  skip: (token: Token) => boolean = () => false,
  aborted: () => boolean = () => false
) {
  for (const token of tokens) {
    if (token.pod || skip(token)) continue;
    const value = await ask(token);
    if (aborted()) return;
    await writeFile(`${token.file}.new`, value, { mode: 0o600 });
    renameSync(`${token.file}.new`, token.file);
  }
}

function freePort(): number {
  const held = Bun.listen({ hostname: "127.0.0.1", port: 0, socket: { data() {} } });
  const { port } = held;
  held.stop(true);
  return port;
}

export async function startBroker<Caller extends KnownCaller = never>(
  settings: BrokerSettings<Caller>
) {
  const { project, person } = settings;
  for (const name of Object.keys(settings.callers ?? {}))
    if (!(knownCallers as readonly string[]).includes(name))
      throw new Error(
        `the broker knows no API caller ${JSON.stringify(name)}; its callers are ${knownCallers.join(", ")}`
      );
  const extraLogins = Object.entries(settings.logins ?? {});
  for (const [name, of] of extraLogins) {
    if (!name || /[\s\p{White_Space}=\0/]/u.test(name) || name === "legion-daemon")
      throw new Error(`invalid additional broker service login name ${JSON.stringify(name)}`);
    if (
      !of ||
      [of.namespace, of.account].some(
        (part) => typeof part !== "string" || !part || /[\s\p{White_Space}=:\0]/u.test(part)
      )
    )
      throw new Error(`invalid ServiceAccount for broker service login ${JSON.stringify(name)}`);
  }
  const logins = [["legion-daemon", settings.daemon] as const, ...extraLogins];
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
  ) as Record<Caller | "dispatch" | "listener", Token>;
  const loginTokens: Record<string, Token> = Object.fromEntries(
    extraLogins.map(([name, of]) => [name, token(of, podAudience, `${name}-login`)])
  );
  // The listener takes the source "dispatch" from Dispatch's own verified identity alone, so that
  // a person's message reaches an agent; the cluster is the issuer the listener verifies.
  const listenerAudience = "envoy-listener";
  const dispatchAtListener = token(settings.dispatch, listenerAudience, "dispatch-listener");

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
    BROKER_SERVICE_LOGINS: logins.map(([name, of]) => `${name}=${subject(of)}`).join(" "),
    ...(extraLogins.length > 0 && {
      BROKER_HARNESS_ENROLLMENT_VERIFIERS: [...new Set(logins.map(([, of]) => subject(of)))].join(
        " "
      ),
    }),
    BROKER_POD_REGISTRARS: `${daemon}=${workers}`,
    BROKER_SERVICES: `legion-worker=${workers}`,
    BROKER_SERVICE_ENROLLERS: "legion-daemon=legion-worker",
    BROKER_EXCHANGE_ACCOUNTS: [
      `${daemon}=${project}=${person}=legion-daemon:${project}`,
      `${workers}=${project}=${person}`,
    ].join(" "),
    BROKER_EXCHANGE_ISSUE_CREATE_PODS: `${workers}=${controller}`,
  };
  const tokens = [
    login,
    identity,
    dispatchAtListener,
    ...Object.values<Token>(callers),
    ...Object.values(loginTokens),
  ];

  let running: Bun.Subprocess | undefined;

  async function end(ending: Bun.Subprocess) {
    for (const signal of ["SIGTERM", "SIGTERM", "SIGKILL"] as const) {
      ending.kill(signal);
      const elapsed = Promise.withResolvers<boolean>();
      const timeout = setTimeout(() => elapsed.resolve(false), 10_000);
      try {
        if (await Promise.race([ending.exited.then(() => true), elapsed.promise])) return;
      } finally {
        clearTimeout(timeout);
      }
    }
    throw new Error(`the broker, process ${ending.pid}, outlives SIGKILL`);
  }

  /** Ends the broker and keeps the token files of its clients, so that `start` after it serves
   * the same clients at once. */
  async function stop() {
    const ending = running;
    running = undefined;
    if (ending) await end(ending);
  }

  /** Ends the broker and removes the token files that the copy wrote for its clients. */
  async function dispose() {
    try {
      await stop();
    } finally {
      for (const { file } of tokens)
        for (const each of [file, `${file}.new`]) rmSync(each, { force: true });
    }
  }

  async function start() {
    if (running) throw new Error("the broker runs already");
    const output = openSync(log, "a", 0o600);
    let started: Bun.Subprocess;
    try {
      started = Bun.spawn([resolve(settings.binary)], {
        cwd: directory,
        env,
        stdin: "ignore",
        stdout: output,
        stderr: output,
      });
    } finally {
      closeSync(output);
    }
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
    audience: podAudience,
    exchangeAudience,
    registrationAudience: podRegistrationAudience,
    tokens,
    callers,
    logins: loginTokens,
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
          agent_secrets: {
            url,
            token_file: login.file,
            audience: podAudience,
            exchange_audience: exchangeAudience,
          },
          pod: { service_account: settings.workers.account },
        },
      },
    },
    start,
    stop,
    dispose,
  };
}
