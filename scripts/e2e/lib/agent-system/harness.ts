import { randomBytes } from "node:crypto";
import { closeSync, openSync, readFileSync } from "node:fs";
import {
  mkdir,
  readdir,
  readFile,
  readlink,
  realpath,
  rename,
  rm,
  writeFile,
} from "node:fs/promises";
import { basename, dirname, join, resolve } from "node:path";
import type { Subprocess } from "bun";
import type { Api, Kube } from "./api";
import type { Model } from "./models";
import { freePort } from "./processes";

export const program = "legion-harness";

export const account = { namespace: "legion", account: "central-harness" };
export const brokerService = "legion-harness";
export const harnessHost = `${account.account}.${account.namespace}.svc`;
export const daemonServerName = "agent-staging.legion.svc";
export const daemonPort = 13370;
const daemonNames = [daemonServerName, "legion-daemon.legion.svc"];
const daemonMount = "/etc/legion-harness";
const caVolume = "legion-harness-ca";
const caMount = "/etc/legion-harness-ca";
const ownerVariable = "LEGION_HARNESS_OWNER";
const systemAuthorities = "/etc/ssl/certs/ca-certificates.crt";

type Subject = `system:serviceaccount:${string}:${string}`;
export const subjectOf = ({ namespace, account: name }: typeof account): Subject =>
  `system:serviceaccount:${namespace}:${name}`;

export type Certificates = {
  ca: string;
  daemonCert: string;
  daemonKey: string;
  executorCert: string;
  executorKey: string;
};

type Role = {
  names: string[];
  daemonUrl: string;
  api: Pick<Api, "make" | "patch" | "call">;
  issuer: string;
  namespace: string;
  broker: { url: string; tokenFile: string; audience: string };
  tls: Certificates;
};

export type HarnessSystem = {
  commit: string;
  built: string;
  directory: string;
  postgres: string;
  psql?: string;
  model: Model;
  role?: Role;
  signal?: AbortSignal;
};

export type Settings = {
  agent?: string;
  agentText?: string;
  operators?: string[];
  extraArgs?: string[];
  keepDatabase?: boolean;
  graceSeconds?: number;
};

export type StopReport = {
  children: {
    name: string;
    before: "running" | "exited" | "retired";
    exit: number | null;
    signal: string | null;
    forced: boolean;
  }[];
  leftovers: { pid: number; exe: string }[];
  database: "dropped" | "kept" | "drop failed";
  verdict: "clean" | "UNKNOWN";
  notes: string[];
};

export type DaemonFiles = Record<"daemon.crt" | "daemon.key" | "ca.crt", string>;

export type Started = {
  env: Record<string, string>;
  stop(options?: { keep?: boolean }): Promise<StopReport>;
} & (
  | { addresses: { connect: string }; daemonConfig?: undefined; daemonFiles?: undefined }
  | {
      addresses: { executorListen: string; executorAddress: string; enrollment: string };
      daemonConfig: DaemonConfig;
      daemonFiles: DaemonFiles;
    }
);

const actor = "service:agent-system";
const provider = "system";
const waitReady = 60_000;
const modelKeyEvery = 600_000;
const tokenCheckEvery = 5_000;
const podTokenEvery = 1_200_000;

type Child = {
  name: string;
  proc: Subprocess;
  forced: boolean;
  retired: boolean;
  start?: number;
};
type Every = (what: string, ms: number, task: (signal: AbortSignal) => Promise<void>) => void;
type Hide = (text: string) => string;

export async function start(system: HarnessSystem, settings: Settings = {}): Promise<Started> {
  const dir = resolve(system.directory);
  const signal = system.signal ?? new AbortController().signal;
  signal.throwIfAborted();
  const server = passwordless(system.postgres);
  const hide = hider(server.secrets);
  const paths = {
    records: join(dir, "records"),
    output: join(dir, "output"),
    work: join(dir, "work"),
    agents: join(dir, "agents"),
    home: join(dir, "home"),
    tmp: join(dir, "tmp"),
    enrollment: join(dir, "enrollment"),
  };
  for (const path of Object.values(paths)) await mkdir(path, { recursive: true, mode: 0o700 });
  const bin = join(system.built, "legion", "bin", program);
  const children: Child[] = [];
  const timers: ReturnType<typeof setInterval>[] = [];
  const upkeep = new AbortController();
  const pending = new Set<Promise<void>>();
  const notes: string[] = [];
  const database = databaseName(system.commit);
  const owner = randomBytes(16).toString("hex");
  let created = false;
  let stopped: Promise<StopReport> | undefined;
  const work = await realpath(paths.work);
  const psqlEnv = await passwordFileEnv(dir, server.password);
  const psql = (statement: string) =>
    output([system.psql ?? "psql", "-X", "-qAtc", statement, "--dbname", server.url], {
      cwd: dir,
      env: psqlEnv,
      hide,
    });

  const stop = (options: { keep?: boolean } = {}): Promise<StopReport> =>
    (stopped ??= finish(options));

  async function finish(options: { keep?: boolean }): Promise<StopReport> {
    for (const timer of timers) clearInterval(timer);
    upkeep.abort();
    const grace = (settings.graceSeconds ?? 30) * 1000;
    const ended: StopReport["children"] = [];
    for (const child of [...children].reverse()) ended.push(await end(child, grace));
    await Promise.all(pending);
    const starts = children.flatMap(({ start }) => (start === undefined ? [] : [start]));
    const scan = await ownedProcesses({
      work,
      sessions: children.map((child) => child.proc.pid),
      owner,
      since: starts.length ? Math.min(...starts) : undefined,
    });
    const failed = ended.filter(
      (child) =>
        child.before !== "retired" &&
        (child.before !== "running" || child.exit !== 0 || child.signal !== null || child.forced)
    );
    const sure = failed.length === 0 && scan.leftovers.length === 0 && scan.unread.length === 0;
    for (const child of failed)
      notes.push(
        `${child.name} ${child.before === "exited" ? "had ended before the stop" : "did not exit 0 on SIGTERM"} (exit ${child.exit}, signal ${child.signal}${child.forced ? ", killed after the grace" : ""})`
      );
    if (scan.leftovers.length)
      notes.push(`${scan.leftovers.length} processes that the harness started still run`);
    if (scan.unread.length)
      notes.push(`ownership could not be checked: ${scan.unread.slice(0, 20).join("; ")}`);
    let db: StopReport["database"] = "kept";
    if (created && sure && !options.keep && !settings.keepDatabase) {
      try {
        await psql(`drop database ${database}`);
        db = "dropped";
      } catch (error) {
        db = "drop failed";
        notes.push(hide(`drop ${database}: ${error}`));
      }
    }
    if (created && !sure) notes.push(`the database ${database} is kept`);
    const report: StopReport = {
      children: ended,
      leftovers: scan.leftovers,
      database: db,
      verdict: sure && db !== "drop failed" ? "clean" : "UNKNOWN",
      notes: notes.map(hide),
    };
    await writeFile(join(dir, "stop.json"), hide(`${JSON.stringify(report, null, 2)}\n`));
    await rm(join(dir, "dsn"), { force: true });
    await rm(join(dir, "pgpass"), { force: true });
    return report;
  }

  const every: Every = (what, ms, task) => {
    let active = false;
    timers.push(
      setInterval(() => {
        if (active || upkeep.signal.aborted) return;
        active = true;
        const current = task(upkeep.signal)
          .catch((error) => {
            if (!upkeep.signal.aborted) notes.push(`${what}: ${error}`);
          })
          .finally(() => {
            active = false;
            pending.delete(current);
          });
        pending.add(current);
      }, ms)
    );
  };

  try {
    const { role } = system;
    const agent = settings.agent ?? "system";
    const prompt =
      settings.agentText ??
      "You are the agent of an agent-system.ts run. Do what each prompt asks.";
    const modelKey = join(dir, "model-key");
    const writeModelKey = async (signal: AbortSignal) => {
      const command = system.model.tokenCommand;
      const key = command
        ? (
            await output(["sh", "-c", command], {
              cwd: process.cwd(),
              env: process.env,
              signal,
            })
          ).stdout.trim()
        : "no-key";
      signal.throwIfAborted();
      await keep(`${modelKey}.new`, `${key}\n`);
      await rename(`${modelKey}.new`, modelKey);
    };
    await writeModelKey(signal);
    every("the model's key", modelKeyEvery, writeModelKey);
    const modelsFile = join(dir, "models.yaml");
    await writeFile(modelsFile, modelTable({ ...system.model, tokenFile: modelKey }), {
      mode: 0o600,
    });
    for (const name of role?.names ?? [agent])
      await writeFile(
        join(paths.agents, `${name}.md`),
        agentDefinition(name, system.model.name, prompt)
      );
    const dsnFile = join(dir, "dsn");
    const dsn = databaseAt(system.postgres, database);
    const shared = [
      "--postgres-dsn-file",
      dsnFile,
      "--models-file",
      modelsFile,
      "--agents-dir",
      paths.agents,
      ...(settings.operators ?? []).flatMap((email) => ["--operator", email]),
    ];
    const env = { ...childEnv(bin, paths), [ownerVariable]: owner };
    const base = {
      LEGION_HARNESS_BIN: bin,
      LEGION_HARNESS_DSN_FILE: dsnFile,
      LEGION_HARNESS_MODELS_FILE: modelsFile,
      LEGION_HARNESS_AGENTS_DIR: paths.agents,
      LEGION_HARNESS_DATABASE: database,
      LEGION_HARNESS_LOG_DIR: dir,
    };
    const readyFile = join(dir, "ready.json");
    const rolesFlags = (enrolled: Enrolled, address: string) =>
      role ? rolesArgs(role, role.tls, enrolled, address, readyFile) : [];
    let help = "";
    if (role)
      await needFlags(
        bin,
        "roles",
        [...rolesFlags({ id: "", idFile: "", keyFile: "" }, "127.0.0.1:1"), ...shared],
        dir,
        signal
      );
    else help = (await output([bin, "run", "--help"], { cwd: dir, signal })).text;

    signal.throwIfAborted();
    await psql(`create database ${database}`);
    created = true;
    await keep(dsnFile, `${dsn}\n`);
    await output([bin, "migrate", "--postgres-dsn-file", dsnFile], {
      cwd: dir,
      log: "migrate.log",
      signal,
      hide,
    });

    if (role) {
      const ca = await readFile(role.tls.ca, "utf8");
      const enrolled = await enrol(system.built, role, paths.enrollment, dir, every, signal);
      const maps = `/api/v1/namespaces/${role.namespace}/configmaps`;
      const map = await role.api.make(maps, {
        apiVersion: "v1",
        kind: "ConfigMap",
        metadata: { name: caVolume, namespace: role.namespace },
        data: { "ca.crt": ca },
      });
      if (map?.data?.["ca.crt"] !== ca)
        await role.api.patch(`${maps}/${caVolume}`, { data: { "ca.crt": ca } });
      const [daemonCert, daemonKey] = await Promise.all([
        readFile(role.tls.daemonCert, "utf8"),
        readFile(role.tls.daemonKey, "utf8"),
      ]);
      const renew = spawnLogged(
        [
          join(system.built, "bin", "agent-secrets"),
          "renew",
          "--pod-token-file",
          enrolled.tokenFile,
        ],
        dir,
        { ...env, AGENT_SECRETS_URL: role.broker.url, AGENT_SECRETS_KEY_DIR: paths.enrollment },
        dir,
        "renew",
        children
      );
      void renew.proc.exited.then(() => {
        if (!upkeep.signal.aborted) notes.push("the harness's lease renewer exited; see renew.err");
      });
      const executorListen = await listen(
        "roles",
        (address) => [
          bin,
          "roles",
          ...rolesFlags(enrolled, address),
          ...shared,
          ...(settings.extraArgs ?? []),
        ],
        env,
        dir,
        children,
        signal,
        readyFile
      );
      if (!running(renew.proc)) throw new Error("agent-secrets renew exited; see renew.err");
      const executorAddress = `${harnessHost}:${executorListen.split(":")[1]}`;
      return {
        env: {
          ...base,
          ...(await commandTrust(dir, role.tls.ca)),
          LEGION_HARNESS_EXECUTOR_LISTEN: executorListen,
          LEGION_HARNESS_ENROLLMENT_DIR: paths.enrollment,
        },
        addresses: { executorListen, executorAddress, enrollment: enrolled.id },
        daemonConfig: daemonSettings(role.issuer, executorAddress),
        daemonFiles: { "daemon.crt": daemonCert, "daemon.key": daemonKey, "ca.crt": ca },
        stop,
      };
    }

    const tokenFile = join(dir, "caller-token");
    await keep(tokenFile, `${randomBytes(32).toString("hex")}\n`);
    const args = [
      ...shared,
      "--caller",
      `${actor}=${tokenFile}`,
      "--agent",
      agent,
      "--record-dir",
      paths.records,
      "--output-dir",
      paths.output,
      "--workdir",
      paths.work,
      "--toolwrap",
      join(system.built, "legion", "bin", "legion-toolwrap"),
      ...(hasFlag(help, "toolreap")
        ? ["--toolreap", join(system.built, "legion", "bin", "legion-toolreap")]
        : []),
      ...(settings.extraArgs ?? []),
    ];
    const connect = await listen(
      "run",
      (address) => [bin, "run", "--listen", address, ...args],
      env,
      dir,
      children,
      signal
    );
    return {
      env: {
        ...base,
        LEGION_HARNESS_AGENT: agent,
        LEGION_HARNESS_CONNECT: connect,
        LEGION_HARNESS_TOKEN_FILE: tokenFile,
        LEGION_HARNESS_ACTOR: actor,
        LEGION_HARNESS_WORKDIR: paths.work,
      },
      addresses: { connect },
      stop,
    };
  } catch (error) {
    const failure = new Error(hide(error instanceof Error ? error.message : `${error}`));
    try {
      const report = await stop();
      if (report.verdict === "UNKNOWN")
        throw new Error(`harness cleanup: ${report.notes.join("; ")}`);
    } catch (cleanupError) {
      throw new AggregateError(
        [failure, new Error(hide(`${cleanupError}`))],
        hide(`harness start failed: ${error}; ${cleanupError}`)
      );
    }
    throw failure;
  }
}

export function legionRoles(settings: unknown): string[] {
  const backends =
    settings !== null && typeof settings === "object" && "worker_backends" in settings
      ? settings.worker_backends
      : undefined;
  if (!backends || typeof backends !== "object" || Array.isArray(backends)) return [];
  return Object.entries(backends)
    .filter(([, backend]) => backend === "legion")
    .map(([role]) => role);
}

export function databaseName(commit: string): string {
  const head =
    commit
      .toLowerCase()
      .replace(/[^0-9a-f]/g, "")
      .slice(0, 12) || "nocommit";
  return `harness_${head}_${randomBytes(4).toString("hex")}`;
}

function postgresUrl(server: string): URL {
  const url = URL.parse(server);
  if (!url?.host || (url.protocol !== "postgres:" && url.protocol !== "postgresql:"))
    throw new Error(
      "the PostgreSQL server's address is not a URL with a host and a PostgreSQL scheme"
    );
  return url;
}

function withoutOption(url: URL, name: string) {
  if (!url.searchParams.has(name)) return;
  url.search = url.search
    .slice(1)
    .split("&")
    .filter((option) => !new URLSearchParams(option).has(name))
    .join("&");
}

export function databaseAt(server: string, name: string): string {
  const url = postgresUrl(server);
  url.pathname = `/${encodeURIComponent(name)}`;
  withoutOption(url, "dbname");
  return url.toString();
}

export function passwordless(server: string): { url: string; password: string; secrets: string[] } {
  const url = postgresUrl(server);
  const inQuery = url.searchParams.get("password") ?? "";
  const encoded = url.password;
  const password = encoded ? decodeURIComponent(encoded) : inQuery;
  url.password = "";
  withoutOption(url, "password");
  const secrets = [password, encoded, inQuery, password.replace(/[\\:]/g, "\\$&")];
  return { url: url.toString(), password, secrets };
}

export function hider(secrets: string[]): Hide {
  const forms = [...new Set(secrets.flatMap((secret) => [secret, encodeURIComponent(secret)]))]
    .filter(Boolean)
    .sort((a, b) => b.length - a.length);
  return (text) => forms.reduce((hidden, form) => hidden.replaceAll(form, "[password]"), text);
}

async function passwordFileEnv(dir: string, password: string): Promise<Record<string, string>> {
  if (!password) return {};
  if (/[\r\n]/.test(password))
    throw new Error("the PostgreSQL server's password holds a line break");
  const file = join(dir, "pgpass");
  await keep(file, `*:*:*:*:${password.replace(/[\\:]/g, "\\$&")}\n`);
  return { PGPASSFILE: file };
}

export function modelTable(model: { url: string; name: string; tokenFile: string }): string {
  if (!/^[A-Za-z0-9._-]+$/.test(model.name))
    throw new Error(`the model name ${JSON.stringify(model.name)} is not one name`);
  return `${JSON.stringify(
    {
      providers: {
        [provider]: {
          api: "anthropic-messages",
          base_url: model.url,
          token_file: model.tokenFile,
          account: "agent-system",
          api_version: "2023-06-01",
          models: { [model.name]: {} },
        },
      },
      roles: { default: [`${provider}/${model.name}`] },
    },
    null,
    2
  )}\n`;
}

export function agentDefinition(name: string, model: string, prompt: string): string {
  if (!/^[a-z][a-z0-9-]*$/.test(name))
    throw new Error(
      `the agent name ${JSON.stringify(name)} is not lowercase letters, digits and dashes`
    );
  return `---\nname: ${name}\ndescription: The agent of agent-system.ts for legion-harness.\nmodel: ${provider}/${model}\n---\n${prompt.trim()}\n`;
}

export function hasFlag(help: string, flag: string): boolean {
  return new RegExp(`(^|\\s)--${flag}(\\s|=|$)`, "m").test(help);
}

type Enrolled = { id: string; idFile: string; keyFile: string };

export function rolesArgs(
  role: Pick<Role, "daemonUrl" | "broker">,
  tls: Certificates,
  enrolled: Enrolled,
  executorListen: string,
  readyFile: string
): string[] {
  if (!/^wss:\/\/[^/\s]+:[1-9][0-9]{0,4}\/stream$/.test(role.daemonUrl))
    throw new Error(`the daemon's worker stream ${role.daemonUrl} is not wss://HOST:PORT/stream`);
  return [
    "--daemon-url",
    role.daemonUrl,
    "--daemon-ca-file",
    tls.ca,
    "--daemon-server-name",
    daemonServerName,
    "--broker-url",
    role.broker.url,
    "--broker-token-file",
    role.broker.tokenFile,
    "--enrollment-id-file",
    enrolled.idFile,
    "--enrollment-key-file",
    enrolled.keyFile,
    "--executor-listen",
    executorListen,
    "--executor-tls-cert-file",
    tls.executorCert,
    "--executor-tls-key-file",
    tls.executorKey,
    "--ready-file",
    readyFile,
  ];
}

export type DaemonConfig = {
  daemon_url: `https://${string}`;
  tls_cert_file: string;
  tls_key_file: string;
  harness: {
    issuer: string;
    service_account: Subject;
    executor_address: string;
    executor_ca_file: string;
    executor_server_name: string;
  };
  runtime: {
    kubernetes: {
      pod: {
        volumes: { name: string; config_map: { name: string } }[];
        volume_mounts: { volume: string; mount_path: string }[];
      };
    };
  };
};

export function daemonSettings(issuer: string, executorAddress: string): DaemonConfig {
  return {
    daemon_url: `https://${daemonServerName}:${daemonPort}`,
    tls_cert_file: `${daemonMount}/daemon.crt`,
    tls_key_file: `${daemonMount}/daemon.key`,
    harness: {
      issuer,
      service_account: subjectOf(account),
      executor_address: executorAddress,
      executor_ca_file: `${caMount}/ca.crt`,
      executor_server_name: harnessHost,
    },
    runtime: {
      kubernetes: {
        pod: {
          volumes: [{ name: caVolume, config_map: { name: caVolume } }],
          volume_mounts: [{ volume: caVolume, mount_path: caMount }],
        },
      },
    },
  };
}

export function checkDaemonConfig(config: Kube, brokerUrl: string): void {
  const url = typeof config?.daemon_url === "string" ? config.daemon_url : "";
  if ((config?.tls_cert_file || config?.tls_key_file) && !url.startsWith("https://"))
    throw new Error(
      `legion.yaml has tls_cert_file or tls_key_file with daemon_url ${JSON.stringify(url)}: the daemon then serves HTTPS alone and refuses an address that is not https`
    );
  const acp: unknown[] = Array.isArray(config?.acp_roles) ? config.acp_roles : [];
  const outside = legionRoles(config).filter((role) => !acp.includes(role));
  if (outside.length)
    throw new Error(
      `legion.yaml puts ${outside.join(", ")} on the worker backend legion, but acp_roles does not name it: the daemon refuses a legion role outside acp_roles`
    );
  const broker = config?.runtime?.kubernetes?.agent_secrets?.url;
  if (broker !== brokerUrl)
    throw new Error(
      `legion.yaml's runtime.kubernetes.agent_secrets.url is ${JSON.stringify(broker)}, not the broker's ${JSON.stringify(brokerUrl)}: each enrolment proof names one URL, and the broker refuses any other`
    );
}

export async function testCertificates(tlsDir: string): Promise<Certificates> {
  await mkdir(tlsDir, { recursive: true, mode: 0o700 });
  const at = (name: string) => join(tlsDir, name);
  const ec = ["-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:P-256", "-nodes"];
  const names = [...daemonNames, harnessHost];
  await output(
    [
      "openssl",
      "req",
      "-x509",
      ...ec,
      "-keyout",
      at("ca.key"),
      "-out",
      at("ca.crt"),
      "-days",
      "2",
      "-subj",
      "/CN=agent-system legion-harness CA",
      "-addext",
      "basicConstraints=critical,CA:TRUE",
      "-addext",
      "keyUsage=critical,keyCertSign",
      "-addext",
      `nameConstraints=critical,${names.map((name) => `permitted;DNS:${name}`).join(",")}`,
    ],
    { cwd: tlsDir }
  );
  for (const [leaf, leafNames] of [
    ["daemon", daemonNames],
    ["executor", [harnessHost]],
  ] as const) {
    await writeFile(
      at(`${leaf}.ext`),
      `subjectAltName=${leafNames.map((name) => `DNS:${name}`).join(",")}\nextendedKeyUsage=serverAuth\n`
    );
    await output(
      [
        "openssl",
        "req",
        ...ec,
        "-keyout",
        at(`${leaf}.key`),
        "-out",
        at(`${leaf}.csr`),
        "-subj",
        `/CN=${leafNames[0]}`,
      ],
      { cwd: tlsDir }
    );
    await output(
      [
        "openssl",
        "x509",
        "-req",
        "-in",
        at(`${leaf}.csr`),
        "-CA",
        at("ca.crt"),
        "-CAkey",
        at("ca.key"),
        "-CAcreateserial",
        "-out",
        at(`${leaf}.crt`),
        "-days",
        "2",
        "-extfile",
        at(`${leaf}.ext`),
      ],
      { cwd: tlsDir }
    );
  }
  return {
    ca: at("ca.crt"),
    daemonCert: at("daemon.crt"),
    daemonKey: at("daemon.key"),
    executorCert: at("executor.crt"),
    executorKey: at("executor.key"),
  };
}

export async function daemonAnswers(url: string, trust: string): Promise<true> {
  const answer = await fetch(url, {
    signal: AbortSignal.timeout(3000),
    tls: { ca: await readFile(trust, "utf8"), serverName: daemonServerName },
  });
  if (!answer.ok) throw new Error(`${url} answered ${answer.status} as ${daemonServerName}`);
  return true;
}

export async function commandTrust(
  dir: string,
  ca: string,
  env: Record<string, string | undefined> = process.env
): Promise<Record<"SSL_CERT_FILE" | "NODE_EXTRA_CA_CERTS" | "LEGION_HARNESS_CA_FILE", string>> {
  const authority = await readFile(ca, "utf8");
  const text = async (file: string | undefined) =>
    file
      ? readFile(file, "utf8").catch((error) => {
          if (error.code === "ENOENT" && file === systemAuthorities) return "";
          throw error;
        })
      : "";
  const sslCertFile = join(dir, "command-authorities.pem");
  const nodeExtra = join(dir, "command-extra-authorities.pem");
  await writeFile(
    sslCertFile,
    `${await text(env.SSL_CERT_FILE || systemAuthorities)}\n${authority}`
  );
  await writeFile(nodeExtra, `${await text(env.NODE_EXTRA_CA_CERTS)}\n${authority}`);
  return { SSL_CERT_FILE: sslCertFile, NODE_EXTRA_CA_CERTS: nodeExtra, LEGION_HARNESS_CA_FILE: ca };
}

export function boundTokenRequest(audience: string, pod: { name: string; uid: string }) {
  return {
    apiVersion: "authentication.k8s.io/v1",
    kind: "TokenRequest",
    spec: {
      audiences: [audience],
      expirationSeconds: 3600,
      boundObjectRef: { apiVersion: "v1", kind: "Pod", name: pod.name, uid: pod.uid },
    },
  };
}

export function enrolmentId(printed: string, file: string): string {
  const id = printed.trim();
  if (!/^\S+$/.test(id) || id !== file.trim())
    throw new Error(
      `agent-secrets enroll printed ${JSON.stringify(id.slice(0, 200))} and wrote ${JSON.stringify(file.trim().slice(0, 200))}`
    );
  return id;
}

async function enrol(
  built: string,
  role: Role,
  keyDir: string,
  dir: string,
  every: Every,
  signal: AbortSignal
): Promise<Enrolled & { tokenFile: string }> {
  const pod = await role.api.make(`/api/v1/namespaces/${account.namespace}/pods`, {
    apiVersion: "v1",
    kind: "Pod",
    metadata: { name: account.account, namespace: account.namespace },
    spec: {
      serviceAccountName: account.account,
      automountServiceAccountToken: false,
      nodeSelector: { "agent-system.example/runs": "nowhere" },
      containers: [{ name: "harness", image: "agent-system.example/legion-harness" }],
    },
  });
  if (pod?.metadata?.name !== account.account || !pod.metadata.uid)
    throw new Error("the harness's Pod has no matching name and UID for its token request");
  const tokenFile = join(dir, "pod-token");
  let refreshAt = 0;
  const askToken = async (signal: AbortSignal) => {
    if (Date.now() < refreshAt && (await Bun.file(tokenFile).exists())) return;
    const deadline = AbortSignal.any([signal, AbortSignal.timeout(30_000)]);
    deadline.throwIfAborted();
    const abort = Promise.withResolvers<never>();
    const interrupted = () => abort.reject(deadline.reason);
    deadline.addEventListener("abort", interrupted, { once: true });
    try {
      const at = `/api/v1/namespaces/${account.namespace}/serviceaccounts/${account.account}/token`;
      const asked = await Promise.race([
        role.api.call("POST", at, boundTokenRequest(role.broker.audience, pod.metadata)),
        abort.promise,
      ]);
      deadline.throwIfAborted();
      const token: unknown = asked?.status?.token;
      const expiration: unknown = asked?.status?.expirationTimestamp;
      const now = Date.now();
      const expires = typeof expiration === "string" ? Date.parse(expiration) : NaN;
      if (typeof token !== "string" || !token.trim() || !(expires > now))
        throw new Error("the API server returned no current token for the harness's Pod");
      await keep(`${tokenFile}.new`, token);
      await rename(`${tokenFile}.new`, tokenFile);
      refreshAt = now + Math.min(podTokenEvery, (expires - now) / 2);
    } finally {
      deadline.removeEventListener("abort", interrupted);
    }
  };
  await askToken(signal);
  every("the harness's pod token", tokenCheckEvery, askToken);
  const printed = await output(
    [
      join(built, "bin", "agent-secrets"),
      "enroll",
      "--pod",
      "--service",
      brokerService,
      "--pod-token-file",
      tokenFile,
      "--out",
      keyDir,
    ],
    { cwd: dir, log: "enroll.log", env: { AGENT_SECRETS_URL: role.broker.url }, signal }
  );
  const idFile = join(keyDir, "enrollment");
  const keyFile = join(keyDir, "key.pem");
  const id = enrolmentId(printed.stdout, await readFile(idFile, "utf8"));
  if (!(await readFile(keyFile, "utf8")).includes("PRIVATE KEY"))
    throw new Error(`agent-secrets enroll wrote no key to ${keyFile}`);
  return { id, idFile, keyFile, tokenFile };
}

async function needFlags(
  bin: string,
  subcommand: string,
  args: string[],
  dir: string,
  signal: AbortSignal
) {
  let help: string;
  try {
    help = (await output([bin, subcommand, "--help"], { cwd: dir, signal })).text;
  } catch (error) {
    signal.throwIfAborted();
    throw new Error(
      `UNKNOWN: legion-harness at this commit has no ${subcommand} command: ${error}`
    );
  }
  const absent = args
    .filter((arg) => arg.startsWith("--"))
    .filter((flag) => !hasFlag(help, flag.slice(2)));
  if (absent.length)
    throw new Error(
      `UNKNOWN: legion-harness ${subcommand} at this commit has no ${absent.join(", ")}`
    );
}

export function readyListen(text: string): string {
  const executorListen: unknown = JSON.parse(text)?.executorListen;
  if (
    typeof executorListen !== "string" ||
    !/^127\.0\.0\.1:[1-9][0-9]{0,4}$/.test(executorListen) ||
    Number(executorListen.split(":")[1]) > 65535
  )
    throw new Error(
      `the ready file names no loopback executor listener: ${text.trim().slice(0, 200)}`
    );
  return executorListen;
}

async function readyAddress(file: string, expected: string): Promise<boolean> {
  const text = await readFile(file, "utf8").catch((error) => {
    if (error.code !== "ENOENT") throw error;
    return undefined;
  });
  if (text === undefined) return false;
  const address = readyListen(text);
  if (address !== expected)
    throw new Error(`the ready file names ${address}; expected ${expected}`);
  return true;
}

function childEnv(bin: string, paths: { home: string; tmp: string }): Record<string, string> {
  return {
    PATH: `${dirname(bin)}:/usr/local/bin:/usr/bin:/bin`,
    HOME: paths.home,
    XDG_CONFIG_HOME: join(paths.home, ".config"),
    XDG_CACHE_HOME: join(paths.home, ".cache"),
    XDG_STATE_HOME: join(paths.home, ".local/state"),
    TMPDIR: paths.tmp,
    LANG: "C.UTF-8",
  };
}

async function keep(file: string, text: string) {
  await writeFile(file, text, { mode: 0o600 });
}

const running = (proc: Subprocess) => proc.exitCode === null && proc.signalCode === null;

const tail = (text: string) => text.trim().slice(-600);

type Run = {
  cwd: string;
  log?: string;
  env?: Record<string, string | undefined>;
  signal?: AbortSignal;
  hide?: Hide;
};

async function output(argv: string[], { cwd, log, env = {}, signal, hide = (text) => text }: Run) {
  signal?.throwIfAborted();
  const proc = Bun.spawn(argv, {
    cwd,
    stdout: "pipe",
    stderr: "pipe",
    env: { PATH: "/usr/local/bin:/usr/bin:/bin", HOME: join(cwd, "home"), ...env },
    signal,
  });
  const [out, err, code] = await Promise.all([
    new Response(proc.stdout).text(),
    new Response(proc.stderr).text(),
    proc.exited,
  ]);
  signal?.throwIfAborted();
  if (log) await writeFile(join(cwd, log), hide(out + err), { flag: "a" });
  if (code !== 0)
    throw new Error(hide(`${basename(argv[0])} ${argv[1]} exited ${code}: ${tail(err || out)}`));
  return { text: out + err, stdout: out };
}

function spawnLogged(
  argv: string[],
  cwd: string,
  env: Record<string, string>,
  dir: string,
  name: string,
  children: Child[]
): Child {
  const out = openSync(join(dir, `${name}.out`), "w");
  try {
    const err = openSync(join(dir, `${name}.err`), "w");
    try {
      const proc = Bun.spawn(argv, {
        cwd,
        env,
        stdin: "ignore",
        stdout: out,
        stderr: err,
        detached: true,
      });
      const child = { name, proc, forced: false, retired: false, start: startedAt(proc.pid) };
      children.push(child);
      return child;
    } finally {
      closeSync(err);
    }
  } finally {
    closeSync(out);
  }
}

async function listen(
  mode: "run" | "roles",
  command: (address: string) => string[],
  env: Record<string, string>,
  dir: string,
  children: Child[],
  signal: AbortSignal,
  readyFile?: string
): Promise<string> {
  for (let attempt = 1; attempt <= 3; attempt++) {
    signal.throwIfAborted();
    if (readyFile) await rm(readyFile, { force: true });
    const port = await freePort();
    const address = `127.0.0.1:${port}`;
    const name = `${mode}-${attempt}`;
    const child = spawnLogged(command(address), join(dir, "work"), env, dir, name, children);
    const { proc } = child;
    const until = Date.now() + waitReady;
    while (Date.now() < until && running(proc)) {
      signal.throwIfAborted();
      if (
        (!readyFile || (await readyAddress(readyFile, address))) &&
        (await listensOn(proc.pid, port)) &&
        running(proc)
      ) {
        signal.throwIfAborted();
        return address;
      }
      await Bun.sleep(200);
    }
    const said = await readFile(join(dir, `${name}.err`), "utf8").catch(() => "");
    if (running(proc)) {
      throw new Error(
        `UNKNOWN: legion-harness ${mode} did not become ready on ${address} within ${waitReady / 1000}s: ${tail(said)}`
      );
    }
    if (!/address already in use|\bEADDRINUSE\b/i.test(said))
      throw new Error(
        `legion-harness ${mode} exited ${proc.exitCode ?? proc.signalCode}: ${tail(said)}`
      );
    child.retired = true;
  }
  throw new Error(`legion-harness ${mode} found no free port in 3 tries`);
}

export function listeningInodes(procNetTcp: string, port: number): Set<string> {
  const local = `0100007F:${port.toString(16).toUpperCase().padStart(4, "0")}`;
  const found = new Set<string>();
  for (const line of procNetTcp.split("\n").slice(1)) {
    const f = line.trim().split(/\s+/);
    if (f.length > 9 && f[1] === local && f[3] === "0A") found.add(f[9]);
  }
  return found;
}

async function listensOn(pid: number, port: number): Promise<boolean> {
  const inodes = listeningInodes(await readFile("/proc/net/tcp", "utf8"), port);
  if (inodes.size === 0) return false;
  const fds = await readdir(`/proc/${pid}/fd`).catch(() => [] as string[]);
  for (const fd of fds) {
    const target = await readlink(`/proc/${pid}/fd/${fd}`).catch(() => "");
    const inode = /^socket:\[(\d+)\]$/.exec(target)?.[1];
    if (inode && inodes.has(inode)) return true;
  }
  return false;
}

async function exitedUnseen(pid: number): Promise<boolean> {
  const stat = await readFile(`/proc/${pid}/stat`, "utf8").catch(() => "");
  return !stat || stat.slice(stat.lastIndexOf(")") + 2).startsWith("Z");
}

async function end(child: Child, grace: number): Promise<StopReport["children"][number]> {
  const { proc } = child;
  const before = child.retired
    ? "retired"
    : running(proc) && !(await exitedUnseen(proc.pid))
      ? "running"
      : "exited";
  if (running(proc)) {
    proc.kill("SIGTERM");
    const graceElapsed = Promise.withResolvers<void>();
    const timeout = setTimeout(graceElapsed.resolve, grace);
    try {
      await Promise.race([proc.exited, graceElapsed.promise]);
    } finally {
      clearTimeout(timeout);
    }
    if (running(proc)) {
      proc.kill("SIGKILL");
      child.forced = true;
    }
  }
  await proc.exited;
  return {
    name: child.name,
    before,
    exit: proc.exitCode,
    signal: proc.signalCode,
    forced: child.forced,
  };
}

const gone = (error: { code?: string }) => error.code === "ENOENT" || error.code === "ESRCH";

const statFields = (stat: string) => stat.slice(stat.lastIndexOf(")") + 2).split(" ");

function startedAt(pid: number): number | undefined {
  try {
    return Number(statFields(readFileSync(`/proc/${pid}/stat`, "utf8"))[19]);
  } catch {
    return undefined;
  }
}

type Seen = {
  pid: number;
  parent: number;
  session: number;
  start: string;
  comm: string;
  owned: boolean;
  unreadable?: string;
};

type Scope = { work: string; sessions: number[]; owner: string; since?: number };

type Scan =
  | { leftovers: StopReport["leftovers"]; unread: Map<string, string> }
  | { failed: string };

export async function ownedProcesses(
  scope: Scope,
  proc = "/proc",
  settle = { rounds: 10, wait: () => Bun.sleep(300) }
): Promise<{ leftovers: StopReport["leftovers"]; unread: string[] }> {
  const first = await scanOnce(scope, proc);
  if ("failed" in first) return { leftovers: [], unread: [first.failed] };
  const leftovers = new Map(first.leftovers.map((each) => [each.pid, each]));
  let unread = first.unread;
  for (let round = 0; round < settle.rounds && unread.size; round++) {
    await settle.wait();
    const again = await scanOnce(scope, proc);
    if ("failed" in again) return { leftovers: [...leftovers.values()], unread: [again.failed] };
    for (const each of again.leftovers) leftovers.set(each.pid, each);
    unread = new Map([...unread].filter(([key]) => again.unread.has(key)));
  }
  return { leftovers: [...leftovers.values()], unread: [...unread.values()] };
}

async function scanOnce(scope: Scope, proc: string): Promise<Scan> {
  const unread = new Map<string, string>();
  const uid = process.getuid?.();
  let names: string[];
  try {
    names = await readdir(proc);
    await readFile(join(proc, "self", "stat"), "utf8");
  } catch (error) {
    return { failed: `${proc} cannot be read: ${error}` };
  }
  const marker = `${ownerVariable}=${scope.owner}`;
  const seen = new Map<number, Seen>();
  for (const name of names) {
    if (!/^\d+$/.test(name)) continue;
    const at = (file: string) => join(proc, name, file);
    let stat: string;
    try {
      stat = await readFile(at("stat"), "utf8");
    } catch (error) {
      if (!gone(error as { code?: string })) unread.set(`${name}/stat`, `${name}: ${error}`);
      continue;
    }
    const comm = stat.slice(stat.indexOf("(") + 1, stat.lastIndexOf(")"));
    const fields = statFields(stat);
    if (fields[0] === "Z") continue;
    const pid = Number(name);
    const parent = Number(fields[1]);
    const group = Number(fields[2]);
    const session = Number(fields[3]);
    const start = fields[19] ?? "";
    if (scope.sessions.includes(session) || scope.sessions.includes(group)) {
      seen.set(pid, { pid, parent, session, start, comm, owned: true });
      continue;
    }
    let failure: unknown;
    for (let attempt = 0; attempt < 5; attempt++) {
      if (attempt) await Bun.sleep(50);
      try {
        const environ = await readFile(at("environ"), "utf8");
        const cwd = await readlink(at("cwd"));
        const owned =
          environ.split("\0").includes(marker) ||
          cwd === scope.work ||
          cwd.startsWith(`${scope.work}/`);
        seen.set(pid, { pid, parent, session, start, comm, owned });
        failure = undefined;
        break;
      } catch (error) {
        failure = error;
        if (gone(error as { code?: string })) break;
      }
    }
    if (failure === undefined || gone(failure as { code?: string })) continue;
    const now = await readFile(at("stat"), "utf8").catch(() => "");
    if (!now || statFields(now)[0] === "Z") continue;
    const status = await readFile(at("status"), "utf8").catch(() => "");
    if (status && Number(/^Uid:\s+(\d+)/m.exec(status)?.[1]) !== uid) continue;
    if (scope.since !== undefined && Number(start) < scope.since) continue;
    seen.set(pid, { pid, parent, session, start, comm, owned: false, unreadable: `${failure}` });
  }
  const ours = new Set<number>([0, 1]);
  for (let at = seen.get(process.pid); at && !ours.has(at.pid); at = seen.get(at.parent))
    ours.add(at.pid);
  const leftovers: StopReport["leftovers"] = [];
  for (const each of seen.values()) {
    let owned = each.owned;
    if (each.unreadable) {
      const leader = seen.get(each.session);
      let above = seen.get(each.parent);
      while (above?.unreadable) above = seen.get(above.parent);
      if (leader && leader !== each && !leader.unreadable) owned = leader.owned;
      else if (above && !ours.has(above.pid)) owned = above.owned;
      else {
        unread.set(`${each.pid}/${each.start}`, `${each.pid} (${each.comm}): ${each.unreadable}`);
        continue;
      }
    }
    if (!owned) continue;
    const exe = await readlink(join(proc, `${each.pid}`, "exe")).catch(() => "");
    leftovers.push({ pid: each.pid, exe: basename(exe) || each.comm });
  }
  return { leftovers, unread };
}
