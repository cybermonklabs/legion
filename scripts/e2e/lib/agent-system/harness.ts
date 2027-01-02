import { randomBytes } from "node:crypto";
import { closeSync, existsSync, openSync, rmSync } from "node:fs";
import {
  mkdir,
  mkdtemp,
  readdir,
  readFile,
  readlink,
  realpath,
  rename,
  rm,
  writeFile,
} from "node:fs/promises";
import { tmpdir } from "node:os";
import { basename, dirname, join, posix, resolve } from "node:path";
import type { Subprocess } from "bun";
import type { Api, Kube } from "./api";
import type { Model } from "./models";
import { freePort } from "./processes";
import { descendants, type Killed, killTree, startedAt, statFields } from "./tree";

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

/** The broker logins that the copy adds for the harness: the service legion-harness is the
 * ServiceAccount legion/central-harness, as on staging. agent-system.ts takes them from here. */
export const harnessLogins = () => ({ [brokerService]: account });

/** What roles gets of the copy's broker: the harness's service login token, and the audience of
 * each token bound to its Pod, which the broker takes for that use. agent-system.ts takes it from
 * here. */
export function roleBroker(broker: {
  url: string;
  audience: string;
  exchangeAudience: string;
  registrationAudience: string;
  logins: Record<string, { file: string }>;
}): RoleBroker {
  const login = broker.logins[brokerService];
  if (!login) throw new Error(`the copy's broker has no login for the service ${brokerService}`);
  return {
    url: broker.url,
    tokenFile: login.file,
    audience: broker.audience,
    exchangeAudience: broker.exchangeAudience,
    registrationAudience: broker.registrationAudience,
  };
}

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
  broker: RoleBroker;
  tls: Certificates;
};

/** The broker as roles meets it: its URL, the harness's service login token, and the audience of
 * each of the three tokens bound to the harness's Pod. */
export type RoleBroker = {
  url: string;
  tokenFile: string;
  audience: string;
  exchangeAudience: string;
  registrationAudience: string;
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
  readySeconds?: number;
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
const defaultReady = 60;
const modelKeyEvery = 600_000;
const tokenCheckEvery = 5_000;
const podTokenEvery = 1_200_000;

type Child = {
  name: string;
  proc: Subprocess;
  status: string;
  forced: boolean;
  retired: boolean;
  start?: number;
  /** Set by the first end(), so that a retired attempt that the start ended is not ended twice. */
  ending?: Promise<Ended>;
};
type Every = (what: string, ms: number, task: (signal: AbortSignal) => Promise<void>) => void;
type Hide = (text: string) => string;

export async function start(system: HarnessSystem, settings: Settings = {}): Promise<Started> {
  const dir = resolve(system.directory);
  const signal = system.signal ?? new AbortController().signal;
  signal.throwIfAborted();
  const server = passwordless(system.postgres);
  // Each credential that the copy hands a child: the model's keys, the caller token and the tokens
  // of the harness's Pod and login. Each is masked, as the database password is, in errors, in the
  // stop report and in the children's logs. The set only grows, so a key that was replaced is
  // still masked.
  const keys = new Set<string>();
  const hide: Hide = (text) => hider(server.secrets)(hider([...keys], "[secret]")(text));
  const secretFiles: string[] = [];
  const remember = (value: string) => {
    if (value.trim()) keys.add(value.trim());
  };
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
  // Set when roles loses its readiness after it was ready, for example when the broker refused
  // its lease; the stop then cannot call the run clean. `readiness` checks it, every few seconds
  // and once more at the stop.
  const lost: string[] = [];
  let readiness: (() => Promise<void>) | undefined;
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
    await readiness?.();
    upkeep.abort();
    // The login token is the copy's, and it may have been replaced since the start, so it is read
    // again before any note or log is masked.
    const login = system.role?.broker.tokenFile;
    if (login) remember(await readFile(login, "utf8").catch(() => ""));
    const grace = (settings.graceSeconds ?? 30) * 1000;
    const results: StopReport["children"] = [];
    const left = new Map<number, StopReport["leftovers"][number]>();
    const alive = new Map<number, Killed>();
    let byPid: string | undefined;
    for (const child of [...children].reverse()) {
      const ended = await end(child, grace);
      results.push(ended.report);
      for (const each of ended.left) left.set(each.pid, each);
      for (const each of ended.alive) alive.set(each.pid, each);
      byPid ??= ended.byPid;
    }
    await Promise.all(pending);
    const starts = children.flatMap(({ start }) => (start === undefined ? [] : [start]));
    const scan = await ownedProcesses({
      work,
      sessions: children.map((child) => child.proc.pid),
      owner,
      since: starts.length ? Math.min(...starts) : undefined,
    });
    for (const each of scan.leftovers) if (!left.has(each.pid)) left.set(each.pid, each);
    const failed = results.filter(
      (child) =>
        child.before !== "running" || child.exit !== 0 || child.signal !== null || child.forced
    );
    const sure =
      failed.length === 0 &&
      left.size === 0 &&
      alive.size === 0 &&
      scan.unread.length === 0 &&
      !lost.length;
    for (const child of failed)
      notes.push(
        `${child.name} ${child.before === "retired" ? "found its port taken and never served" : child.before === "exited" ? "had ended before the stop" : "did not exit 0 on SIGTERM"} (exit ${child.exit}, signal ${child.signal}${child.forced ? ", killed after the grace" : ""})`
      );
    notes.push(...lost);
    if (left.size) notes.push(`${left.size} processes that the harness started still ran`);
    if (alive.size)
      notes.push(
        `${alive.size} of them could not be ended: ${[...alive.values()].map(({ pid, exe }) => `${pid} (${exe})`).join(", ")}`
      );
    if (byPid) notes.push(`the stop signalled by PID after a start-time check, as ${byPid}`);
    if (scan.unread.length)
      notes.push(`ownership could not be checked: ${scan.unread.slice(0, 20).join("; ")}`);
    let db: StopReport["database"] = "kept";
    if (created && sure && !options.keep && !settings.keepDatabase) {
      try {
        await psql(`drop database ${database}`);
        db = "dropped";
      } catch (error) {
        db = "drop failed";
        notes.push(`drop ${database}: ${error}`);
      }
    }
    if (created && !sure) notes.push(`the database ${database} is kept`);
    const report: StopReport = {
      children: results.map((child) => ({ ...child, name: hide(child.name) })),
      leftovers: [...left.values()].map((each) => ({ pid: each.pid, exe: hide(each.exe) })),
      database: db,
      verdict: sure && db !== "drop failed" ? "clean" : "UNKNOWN",
      notes: notes.map(hide),
    };
    await writeFile(join(dir, "stop.json"), `${JSON.stringify(report, null, 2)}\n`);
    for (const file of ["dsn", "pgpass", ...secretFiles])
      for (const each of [file, `${file}.new`]) await rm(resolve(dir, each), { force: true });
    for (const name of await readdir(dir).catch(() => [] as string[])) {
      if (name === "stop.json") continue;
      const file = join(dir, name);
      const text = await readFile(file, "utf8").catch(() => undefined);
      if (text !== undefined && hide(text) !== text) await writeFile(file, hide(text));
    }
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
    if (role) remember(await readFile(role.broker.tokenFile, "utf8").catch(() => ""));
    const agent = settings.agent ?? "system";
    const prompt =
      settings.agentText ??
      "You are the agent of an agent-system.ts run. Do what each prompt asks.";
    const modelKey = join(dir, "model-key");
    secretFiles.push("model-key");
    const writeModelKey = async (signal: AbortSignal) => {
      const command = system.model.tokenCommand;
      const key = command
        ? (
            await output(["sh", "-c", command], {
              cwd: process.cwd(),
              env: process.env,
              signal,
              what: "the model's token command",
              secret: true,
            })
          ).stdout.trim()
        : "no-key";
      signal.throwIfAborted();
      if (command) remember(key);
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
    const waitMs = (settings.readySeconds ?? defaultReady) * 1000;
    const rolesFlags = (tokens: PodTokens, address: string) =>
      role
        ? rolesArgs(
            role,
            role.tls,
            { ...tokens, enrollmentDir: paths.enrollment },
            address,
            readyFile
          )
        : [];
    let help = "";
    if (role)
      await needFlags(
        bin,
        "roles",
        [...rolesFlags({ pod: "", exchange: "", registration: "" }, "127.0.0.1:1"), ...shared],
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
      const tokens = await podTokens(role, dir, every, signal, (file, token) => {
        if (!secretFiles.includes(file)) secretFiles.push(file);
        remember(token);
      });
      const maps = `/api/v1/namespaces/${role.namespace}/configmaps`;
      const map = await within(
        "the CA ConfigMap",
        30_000,
        signal,
        role.api.make(maps, {
          apiVersion: "v1",
          kind: "ConfigMap",
          metadata: { name: caVolume, namespace: role.namespace },
          data: { "ca.crt": ca },
        })
      );
      if (map?.data?.["ca.crt"] !== ca)
        await within(
          "the CA ConfigMap",
          30_000,
          signal,
          role.api.patch(`${maps}/${caVolume}`, { data: { "ca.crt": ca } })
        );
      const [daemonCert, daemonKey] = await Promise.all([
        readFile(role.tls.daemonCert, "utf8"),
        readFile(role.tls.daemonKey, "utf8"),
      ]);
      const rolesCommand = (address: string) => [
        bin,
        "roles",
        ...rolesFlags(tokens, address),
        ...shared,
        ...(settings.extraArgs ?? []),
      ];
      const executorListen = await listen(
        "roles",
        rolesCommand,
        env,
        dir,
        children,
        signal,
        waitMs,
        hide,
        readyFile
      );
      // The command line of the roles that serves holds file names alone. A case script reads it
      // to start roles of its own against the same broker (agent-system-harness-enrolment.sh).
      await writeFile(
        join(dir, "roles.argv.json"),
        `${JSON.stringify(rolesCommand(executorListen))}\n`
      );
      // During a re-enrolment the ready file and the keeper's file can differ for a moment, so a
      // difference is read again before it counts.
      let enrollment = "";
      for (let attempt = 1; !enrollment; attempt++) {
        const ready = await readFile(readyFile, "utf8");
        const file = await readFile(join(paths.enrollment, "enrollment"), "utf8").catch((error) => {
          if (error.code !== "ENOENT") throw error;
          return undefined;
        });
        try {
          enrollment = enrolmentId(ready, file);
        } catch (error) {
          if (attempt >= 10) throw error;
          await Bun.sleep(200);
        }
      }
      const roles = children[children.length - 1];
      readiness = async () => {
        if (lost.length) return;
        const gone = !existsSync(readyFile);
        const over = ended(roles);
        if (!gone && !over) return;
        const said = await readFile(join(dir, `${roles.name}.err`), "utf8").catch(() => "");
        lost.push(
          `legion-harness roles ${gone ? "removed its ready file" : "kept its ready file"} and ${over ? "ended" : "still ran"} after it was ready: ${tail(said.trim().split("\n").at(-1) ?? "", hide)}`
        );
      };
      every("roles' readiness", tokenCheckEvery, readiness);
      const executorAddress = `${harnessHost}:${executorListen.split(":")[1]}`;
      return {
        env: {
          ...base,
          ...(await commandTrust(dir, role.tls.ca)),
          LEGION_HARNESS_EXECUTOR_LISTEN: executorListen,
          LEGION_HARNESS_ENROLLMENT_DIR: paths.enrollment,
        },
        addresses: { executorListen, executorAddress, enrollment },
        daemonConfig: daemonSettings(role.issuer, executorAddress),
        daemonFiles: { "daemon.crt": daemonCert, "daemon.key": daemonKey, "ca.crt": ca },
        stop,
      };
    }

    const tokenFile = join(dir, "caller-token");
    const callerToken = randomBytes(32).toString("hex");
    remember(callerToken);
    secretFiles.push("caller-token");
    await keep(tokenFile, `${callerToken}\n`);
    const args = [
      ...shared,
      "--caller",
      `${actor}=${tokenFile}`,
      ...(settings.operators ?? []).flatMap((email) => ["--operator", email]),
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
      signal,
      waitMs,
      hide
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

export function hider(secrets: string[], label = "[password]"): Hide {
  const forms = [...new Set(secrets.flatMap((secret) => [secret, encodeURIComponent(secret)]))]
    .filter(Boolean)
    .sort((a, b) => b.length - a.length);
  return (text) => forms.reduce((hidden, form) => hidden.replaceAll(form, label), text);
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

/** The three tokens bound to the harness's Pod, by their use: `pod` for the keeper's enrolment
 * and renewals, `exchange` for each session's Dispatch credential, `registration` for the pods
 * that the runner registers at the daemon. */
type PodTokens = { pod: string; exchange: string; registration: string };

/** The files that roles' in-process enrolment reads and writes. roles enrols, renews and keeps
 * its key in `enrollmentDir` itself, so the copy starts no other renewer. */
type Enrolment = PodTokens & { enrollmentDir: string };

export function rolesArgs(
  role: Pick<Role, "daemonUrl" | "broker">,
  tls: Certificates,
  enrolment: Enrolment,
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
    "--pod-token-file",
    enrolment.pod,
    "--exchange-token-file",
    enrolment.exchange,
    "--pod-registration-token-file",
    enrolment.registration,
    "--enrollment-dir",
    enrolment.enrollmentDir,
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

/** The keys whose values the copy generates for the harness. A case's settings may not change
 * them: the certificates, the CA file and the executor address all come from this run. */
const generatedKeys: readonly (readonly string[])[] = [
  ["daemon_url"],
  ["tls_cert_file"],
  ["tls_key_file"],
  ["harness", "issuer"],
  ["harness", "service_account"],
  ["harness", "executor_address"],
  ["harness", "executor_ca_file"],
  ["harness", "executor_server_name"],
];

/** Whether two mount paths cover each other: one is the other, or lies below it. */
export function overlaps(a: string, b: string): boolean {
  const [x, y] = [a, b].map((path) => `${posix.normalize(`/${path}`).replace(/\/+$/, "")}/`);
  return x.startsWith(y) || y.startsWith(x);
}

export function checkDaemonConfig(config: Kube, generated: DaemonConfig): void {
  // The generated daemon_url is https and names the generated certificate, so this check also
  // keeps a case from serving the harness's TLS files under an http address.
  for (const path of generatedKeys) {
    const have = path.reduce((at: Kube, key) => at?.[key], config);
    const want = path.reduce((at: Kube, key) => at?.[key], generated);
    if (have !== want)
      throw new Error(
        `legion.yaml sets ${path.join(".")} to ${JSON.stringify(have)}, but the copy generated ${JSON.stringify(want)} for the harness: the case settings may not change it`
      );
  }
  // A case mount at the CA's directory, below it or above it could put another file where the
  // issue pods read executor_ca_file, whatever order the node mounts them in.
  const mounts: Kube[] = config?.runtime?.kubernetes?.pod?.volume_mounts ?? [];
  for (const mount of mounts) {
    if (mount?.volume === caVolume && mount?.mount_path === caMount) continue;
    if (typeof mount?.mount_path === "string" && overlaps(mount.mount_path, caMount))
      throw new Error(
        `runtime.kubernetes.pod.volume_mounts mounts ${JSON.stringify(mount.mount_path)}, which covers the harness's CA at ${caMount}: the case settings may not cover it`
      );
  }
  const acp: unknown[] = Array.isArray(config?.acp_roles) ? config.acp_roles : [];
  const outside = legionRoles(config).filter((role) => !acp.includes(role));
  if (outside.length)
    throw new Error(
      `legion.yaml puts ${outside.join(", ")} on the worker backend legion, but acp_roles does not name it: the daemon refuses a legion role outside acp_roles`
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

/** The enrolment that roles holds. It is the ready file's enrollmentId, which must equal the
 * enrolment file in roles' enrolment directory when that file exists; a roles build whose ready
 * file names no enrolment is read from the file alone. */
export function enrolmentId(ready: string, file: string | undefined): string {
  const named: unknown = JSON.parse(ready)?.enrollmentId;
  const stored = file?.trim();
  const id = typeof named === "string" ? named.trim() : stored;
  if (!id || !/^\S+$/.test(id) || (stored !== undefined && id !== stored))
    throw new Error(
      `the ready file names enrolment ${JSON.stringify(typeof named === "string" ? named.slice(0, 200) : (named ?? null))} and the enrolment file holds ${JSON.stringify(stored?.slice(0, 200) ?? null)}`
    );
  return id;
}

/** Makes the harness's Pod object and keeps three tokens bound to it, one for each audience that
 * roles uses (PodTokens), which roles reads again before each use. The Pod is never scheduled; it
 * exists so that the broker's TokenReview sees a live pod-bound token. `kept` learns each file and
 * each token, so that the stop removes the files and masks the tokens. */
async function podTokens(
  role: Role,
  dir: string,
  every: Every,
  signal: AbortSignal,
  kept: (file: string, token: string) => void
): Promise<PodTokens> {
  const pod = await within(
    "the harness's Pod",
    30_000,
    signal,
    role.api.make(`/api/v1/namespaces/${account.namespace}/pods`, {
      apiVersion: "v1",
      kind: "Pod",
      metadata: { name: account.account, namespace: account.namespace },
      spec: {
        serviceAccountName: account.account,
        automountServiceAccountToken: false,
        nodeSelector: { "agent-system.example/runs": "nowhere" },
        containers: [{ name: "harness", image: "agent-system.example/legion-harness" }],
      },
    })
  );
  if (pod?.metadata?.name !== account.account || !pod.metadata.uid)
    throw new Error("the harness's Pod has no matching name and UID for its token request");
  const uses = [
    ["pod", "pod-token", role.broker.audience],
    ["exchange", "exchange-token", role.broker.exchangeAudience],
    ["registration", "pod-registration-token", role.broker.registrationAudience],
  ] as const;
  const files = Object.fromEntries(uses.map(([use, name]) => [use, join(dir, name)])) as PodTokens;
  let refreshAt = 0;
  const askTokens = async (signal: AbortSignal) => {
    const present = await Promise.all(uses.map(([use]) => Bun.file(files[use]).exists()));
    if (Date.now() < refreshAt && present.every(Boolean)) return;
    const at = `/api/v1/namespaces/${account.namespace}/serviceaccounts/${account.account}/token`;
    let next = Date.now() + podTokenEvery;
    for (const [use, name, audience] of uses) {
      const asked = await within(
        `the harness's ${use} token request`,
        30_000,
        signal,
        role.api.call("POST", at, boundTokenRequest(audience, pod.metadata))
      );
      const token: unknown = asked?.status?.token;
      const expiration: unknown = asked?.status?.expirationTimestamp;
      const now = Date.now();
      const expires = typeof expiration === "string" ? Date.parse(expiration) : NaN;
      if (typeof token !== "string" || !token.trim() || !(expires > now))
        throw new Error(`the API server returned no current ${use} token for the harness's Pod`);
      kept(name, token);
      await keep(`${files[use]}.new`, token);
      await rename(`${files[use]}.new`, files[use]);
      next = Math.min(next, now + (expires - now) / 2);
    }
    refreshAt = next;
  };
  await askTokens(signal);
  every("the harness's pod tokens", tokenCheckEvery, askTokens);
  return files;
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

const tail = (text: string, hide: Hide = (each) => each) => hide(text).trim().slice(-600);

type Run = {
  cwd: string;
  log?: string;
  env?: Record<string, string | undefined>;
  signal?: AbortSignal;
  hide?: Hide;
  timeoutMs?: number;
  /** The name of the command in errors: the first two words of argv when not given. */
  what?: string;
  /** The command prints a credential, so an error names how it ended and never its output. */
  secret?: boolean;
};

/** Reads a pipe until it ends or `cancel` is called. */
function collect(stream: ReadableStream<Uint8Array>) {
  const reader = stream.getReader();
  const decoder = new TextDecoder();
  let text = "";
  const done = (async () => {
    try {
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        text += decoder.decode(value, { stream: true });
      }
    } catch {}
    text += decoder.decode();
  })();
  return { done, cancel: () => reader.cancel().catch(() => {}), text: () => text };
}

/** Runs one command to its end below a reaper, so that whatever the command starts, in whatever
 * session, ends with it. At the command's end, at the deadline or when `signal` aborts, every
 * process below the reaper is killed, and the pipes are read for two seconds more at most, so that
 * a descriptor held open by any process cannot keep the caller waiting. */
async function output(
  argv: string[],
  {
    cwd,
    log,
    env = {},
    signal,
    hide = (text) => text,
    timeoutMs = 120_000,
    what = `${basename(argv[0])} ${argv[1] ?? ""}`.trim(),
    secret = false,
  }: Run
) {
  signal?.throwIfAborted();
  const scratch = await mkdtemp(join(tmpdir(), "harness-output."));
  const status = join(scratch, "status");
  try {
    const proc = Bun.spawn([process.execPath, reaper, status, ...argv], {
      cwd,
      stdin: "ignore",
      stdout: "pipe",
      stderr: "pipe",
      env: { PATH: "/usr/local/bin:/usr/bin:/bin", HOME: join(cwd, "home"), ...env },
    });
    const pipes = [collect(proc.stdout), collect(proc.stderr)];
    const limit = AbortSignal.any([AbortSignal.timeout(timeoutMs), ...(signal ? [signal] : [])]);
    const wake = Promise.withResolvers<void>();
    const stopWaiting = () => wake.resolve();
    limit.addEventListener("abort", stopWaiting, { once: true });
    try {
      while (!limit.aborted && !existsSync(status) && running(proc))
        await Promise.race([Bun.sleep(25), wake.promise]);
    } finally {
      limit.removeEventListener("abort", stopWaiting);
    }
    const late = limit.aborted && !signal?.aborted && !existsSync(status);
    const tree = await killTree(proc.pid);
    proc.kill("SIGKILL");
    await proc.exited;
    await Promise.race([Promise.all(pipes.map((pipe) => pipe.done)), Bun.sleep(2_000)]);
    for (const pipe of pipes) pipe.cancel();
    await Promise.all(pipes.map((pipe) => pipe.done));
    const [out, err] = pipes.map((pipe) => pipe.text());
    signal?.throwIfAborted();
    if (log) await writeFile(join(cwd, log), hide(out + err), { flag: "a" });
    if (late) throw new Error(`${what} did not end within ${timeoutMs / 1000}s`);
    if (tree.alive.length)
      throw new Error(
        `${what} left processes that could not be ended: ${tree.alive.map(({ pid, exe }) => `${pid} (${exe})`).join(", ")}`
      );
    // Without a status file the command's end is unknown, so the reaper's own end stands for it.
    const ended: { exit?: unknown; signal?: unknown } | null = JSON.parse(
      await readFile(status, "utf8").catch(() => "null")
    );
    const code = ended ? ended.exit : proc.exitCode;
    if (code !== 0) {
      const how =
        ended && typeof ended.signal === "string" ? `ended by ${ended.signal}` : `exited ${code}`;
      throw new Error(
        secret
          ? `${what} ${how}; its output is not shown, as it may hold the credential it prints`
          : hide(`${what} ${how}: ${tail(err || out, hide)}`)
      );
    }
    return { text: out + err, stdout: out };
  } finally {
    await rm(scratch, { recursive: true, force: true });
  }
}

/** Ends with an error naming `what` when `task` has not settled within `ms` or `signal` aborts,
 * so that a hung call cannot keep the start from reaching the stop. */
export async function within<T>(
  what: string,
  ms: number,
  signal: AbortSignal,
  task: Promise<T>
): Promise<T> {
  const limit = AbortSignal.any([signal, AbortSignal.timeout(ms)]);
  limit.throwIfAborted();
  const late = Promise.withResolvers<never>();
  const expire = () =>
    late.reject(
      signal.aborted ? signal.reason : new Error(`${what} did not answer within ${ms / 1000}s`)
    );
  limit.addEventListener("abort", expire, { once: true });
  try {
    return await Promise.race([task, late.promise]);
  } finally {
    limit.removeEventListener("abort", expire);
  }
}

const reaper = join(import.meta.dir, "reaper.ts");

function spawnLogged(
  argv: string[],
  cwd: string,
  env: Record<string, string>,
  dir: string,
  name: string,
  children: Child[]
): Child {
  const status = join(dir, `${name}.status`);
  // A status file of an earlier start in the same directory would read as this child's end.
  rmSync(status, { force: true });
  const out = openSync(join(dir, `${name}.out`), "w");
  try {
    const err = openSync(join(dir, `${name}.err`), "w");
    try {
      const proc = Bun.spawn([process.execPath, reaper, status, ...argv], {
        cwd,
        env,
        stdin: "ignore",
        stdout: out,
        stderr: err,
        detached: true,
      });
      const child = {
        name,
        proc,
        status,
        forced: false,
        retired: false,
        start: startedAt(proc.pid),
      };
      children.push(child);
      return child;
    } finally {
      closeSync(err);
    }
  } finally {
    closeSync(out);
  }
}

/** The command under `child`'s reaper has ended once the reaper wrote its status. */
const ended = (child: Child) => existsSync(child.status) || !running(child.proc);

async function listen(
  mode: "run" | "roles",
  command: (address: string) => string[],
  env: Record<string, string>,
  dir: string,
  children: Child[],
  signal: AbortSignal,
  waitMs: number,
  hide: Hide,
  readyFile?: string
): Promise<string> {
  for (let attempt = 1; attempt <= 3; attempt++) {
    signal.throwIfAborted();
    if (readyFile) await rm(readyFile, { force: true });
    const port = await freePort();
    const address = `127.0.0.1:${port}`;
    const name = `${mode}-${attempt}`;
    const child = spawnLogged(command(address), join(dir, "work"), env, dir, name, children);
    const until = Date.now() + waitMs;
    while (Date.now() < until && !ended(child)) {
      signal.throwIfAborted();
      if (
        (!readyFile || (await readyAddress(readyFile, address))) &&
        (await listensUnder(child.proc.pid, port)) &&
        !ended(child)
      ) {
        signal.throwIfAborted();
        return address;
      }
      await Bun.sleep(200);
    }
    const said = await readFile(join(dir, `${name}.err`), "utf8").catch(() => "");
    if (!ended(child))
      throw new Error(
        `UNKNOWN: legion-harness ${mode} did not become ready on ${address} within ${waitMs / 1000}s: ${tail(said, hide)}`
      );
    if (!/address already in use|\bEADDRINUSE\b/i.test(said))
      throw new Error(`legion-harness ${mode} ended before it was ready: ${tail(said, hide)}`);
    // The next attempt starts only once this one's tree is gone, so that nothing this attempt left
    // behind runs beside the attempt that serves.
    child.retired = true;
    const drained = await end(child, 0);
    if (drained.alive.length)
      throw new Error(
        `UNKNOWN: legion-harness ${name} left processes that could not be ended before the next attempt: ${drained.alive.map(({ pid, exe }) => `${pid} (${exe})`).join(", ")}`
      );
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

/** Whether a process below `root` holds the listening socket of `port`. */
async function listensUnder(root: number, port: number): Promise<boolean> {
  const inodes = listeningInodes(await readFile("/proc/net/tcp", "utf8"), port);
  if (inodes.size === 0) return false;
  for (const { pid } of await descendants(root)) {
    const fds = await readdir(`/proc/${pid}/fd`).catch(() => [] as string[]);
    for (const fd of fds) {
      const target = await readlink(`/proc/${pid}/fd/${fd}`).catch(() => "");
      const inode = /^socket:\[(\d+)\]$/.exec(target)?.[1];
      if (inode && inodes.has(inode)) return true;
    }
  }
  return false;
}

type Ended = {
  report: StopReport["children"][number];
  left: StopReport["leftovers"];
  /** Processes of `left` that SIGKILL had not ended when the wait ran out. */
  alive: Killed[];
  byPid?: string;
};

/** Ends `child` and everything below its reaper, once; a second call gets the first one's result. */
function end(child: Child, grace: number): Promise<Ended> {
  child.ending ??= endOnce(child, grace);
  return child.ending;
}

async function endOnce(child: Child, grace: number): Promise<Ended> {
  const { proc } = child;
  const before = child.retired ? "retired" : ended(child) ? "exited" : "running";
  let byPid: string | undefined;
  if (!ended(child)) {
    proc.kill("SIGTERM");
    const until = Date.now() + grace;
    while (Date.now() < until && !ended(child)) await Bun.sleep(100);
    if (!ended(child)) {
      child.forced = true;
      byPid = (await killTree(proc.pid, 5_000)).byPid;
      const more = Date.now() + 5_000;
      while (Date.now() < more && !ended(child)) await Bun.sleep(100);
    }
  }
  const left: StopReport["leftovers"] = [];
  let alive: Killed[] = [];
  if (running(proc)) {
    // A process that the command told to stop may still be exiting; it is not a leftover then.
    for (const until = Date.now() + 1_000; Date.now() < until; await Bun.sleep(100))
      if (!(await descendants(proc.pid)).length) break;
    // A report that names a leftover says it is ended, so killTree waits until SIGKILL took each.
    const tree = await killTree(proc.pid);
    byPid ??= tree.byPid;
    for (const { pid, exe } of tree.killed) left.push({ pid, exe });
    alive = tree.alive;
    proc.kill("SIGKILL");
  }
  await proc.exited;
  // Without a status file the command's end is unknown, so the reaper's own end stands for it.
  const status: { exit?: unknown; signal?: unknown } | null = JSON.parse(
    await readFile(child.status, "utf8").catch(() => "null")
  );
  return {
    report: {
      name: child.name,
      before,
      exit: status ? (typeof status.exit === "number" ? status.exit : null) : proc.exitCode,
      signal: status
        ? typeof status.signal === "string"
          ? status.signal
          : null
        : (proc.signalCode ?? null),
      forced: child.forced,
    },
    left,
    alive,
    ...(byPid ? { byPid } : {}),
  };
}

const gone = (error: { code?: string }) => error.code === "ENOENT" || error.code === "ESRCH";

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
