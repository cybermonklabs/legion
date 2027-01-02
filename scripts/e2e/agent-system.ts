#!/usr/bin/env bun
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  renameSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { parseArgs } from "node:util";
import { startBroker } from "./lib/agent-broker";
import { type Cluster, startCluster } from "./lib/agent-system/cluster";
import { daemonConfig, daemonName, namespace, startDaemon } from "./lib/agent-system/daemon";
import { doorsOver, planDoors, startDoors } from "./lib/agent-system/doors";
import { Ends } from "./lib/agent-system/ends";
import { githubNames, startGithub } from "./lib/agent-system/github";
import {
  daemonPort,
  daemonSettings,
  account as harnessAccount,
  harnessHost,
  brokerService as harnessService,
  legionRoles,
  start as startHarness,
  testCertificates,
} from "./lib/agent-system/harness";
import { freePort, ownAddress, Processes, tell } from "./lib/agent-system/processes";
import {
  keep,
  type Ports,
  random,
  type Services,
  type Settings,
  startServices,
  startStores,
} from "./lib/agent-system/services";

const usage = `usage: bun scripts/e2e/agent-system.ts --binaries DIR [OPTIONS] [-- COMMAND...]

Runs a copy of the whole system on this machine, without root and without Docker: PostgreSQL, NATS,
the listener, Dispatch, the secrets broker, a stand-in for GitHub, a Kubernetes control plane with
one node, and the daemon in it. Each is a process with a log of its own. It runs in the worker image.
--binaries is what scripts/e2e/agent-system-build.sh made.
The first line of output is the directory of this run. The copy ends with COMMAND, or on SIGTERM
without one. COMMAND finds kubectl for the copy on its PATH, and AGENT_SYSTEM names the file with
the address of each part. Exit: COMMAND's own, or 2 when the copy did not start, or 3 in place of 0
when legion-harness did not stop clean.
MODEL_TOKEN_COMMAND prints the key of the model; the copy runs it again every ten minutes.

  --program PROGRAM        omp or claude-code, for every role of an issue but the architect (omp)
  --settings FILE          a piece of legion.yaml, laid over the copy's own
  --without-plugins        the pods do not have the Envoy and Legion plugins of the image
  --model URL              the base URL of Anthropic's messages API ($MODEL_GATEWAY_URL)
  --model-name NAME        the model of every agent (claude-sonnet-5-6)
  --harness                start legion-harness beside the copy; the roles that --settings puts on
                           the worker backend legion run in it
  --services-only          start PostgreSQL, NATS, the listener and Dispatch alone
  --addresses FILE         write where each part is, once all are healthy, as JSON
  --listen HOST            the address of each service (127.0.0.1)
  --ports NAME=PORT,...    fixed ports for dispatch, listener and nats
  --postgres URL           a PostgreSQL server whose user may create databases
  --project KEY            the project in Dispatch (ACME)
  --repository OWNER/NAME  the repository of the project (acme/widgets)
  --person EMAIL           the person whose work it is
  --dispatch-env FILE      more settings of Dispatch, one NAME=VALUE on each line
  --listener-env FILE      more settings of the listener
  --webhook-secret FILE    the secret of GitHub's deliveries`;

const text = { type: "string" } as const;
const { values, positionals } = parseArgs({
  options: {
    binaries: text,
    settings: text,
    "without-plugins": { type: "boolean" },
    program: { ...text, default: "omp" },
    model: { ...text, default: process.env.MODEL_GATEWAY_URL ?? "http://127.0.0.1:1" },
    "model-name": { ...text, default: "claude-sonnet-5-6" },
    harness: { type: "boolean" },
    "services-only": { type: "boolean" },
    addresses: text,
    listen: { ...text, default: "127.0.0.1" },
    ports: { ...text, default: "" },
    postgres: text,
    project: { ...text, default: "ACME" },
    repository: { ...text, default: "acme/widgets" },
    person: { ...text, default: "ada@example.com" },
    "dispatch-env": text,
    "listener-env": text,
    "webhook-secret": text,
    help: { type: "boolean", short: "h" },
  },
  allowPositionals: true,
});
const backend = { omp: "omp", "claude-code": "claude" }[values.program] ?? "";
if (values.help || !backend || !values.binaries || !existsSync(join(values.binaries, "commit"))) {
  console.error(usage);
  process.exit(values.help ? 0 : 2);
}

function settingsOf(file?: string): Settings {
  if (!file) return {};
  const lines = readFileSync(file, "utf8")
    .split("\n")
    .filter((line) => /^[A-Z_]+=/.test(line));
  return Object.fromEntries(
    lines.map((line) => [line.replace(/=.*/, ""), line.replace(/^[^=]*=/, "")])
  );
}

const built = resolve(values.binaries);
const directory = mkdtempSync(join(tmpdir(), "agent-system."));
const processes = new Processes(join(directory, "logs"));
const tokens = join(directory, "tokens");
mkdirSync(tokens, { mode: 0o700 });
console.log(directory);

const dispatchName = "dispatch.services.svc";
const listenerName = "envoy-listener.services.svc";
const natsName = "envoy-hub.services.svc";
const outside = [dispatchName, listenerName, natsName, harnessHost, ...githubNames];
const image = `agent-system.example/legion-worker@sha256:${"0".repeat(64)}`;

/** Every file and directory that the build made for the worker image, at its place there. */
function builtOver(): Record<string, string> {
  const legion = join(built, "legion");
  const programs = readdirSync(join(legion, "bin"));
  const parts = readdirSync(legion).filter((name) => name !== "bin");
  const places = [...programs.map((name) => `bin/${name}`), ...parts];
  return Object.fromEntries(places.map((place) => [`/opt/legion/${place}`, join(legion, place)]));
}

/** With --without-plugins, no pod has the plugins for whose tools an agent has the commands dispatch and envoy. */
const gone = (
  values["without-plugins"] ? ["pi-envoy", "pi-legion", "claude-envoy", "codex-envoy"] : []
).map((name) => `/opt/legion/${name}`);

const imageEnv = {
  PATH: "/opt/legion/bin:/opt/omp/bin:/opt/codegraph/bin:/usr/local/bin:/usr/bin:/bin",
  HOME: "/home/legion",
  USER: "legion",
  OMP_PROFILE: "legion",
  LEGION_OMP_PATH: "/opt/omp/bin/omp",
  PUBLIC_LEAK_CHECK_GITLEAKS: "/usr/local/bin/gitleaks",
  LEGION_LEAK_CHECK_TAG: process.env.LEGION_LEAK_CHECK_TAG ?? "",
  LEAK_CHECK_READ_TARGET: "",
  AWS_CA_BUNDLE: "/etc/ssl/certs/ca-certificates.crt",
  DO_NOT_TRACK: "1",
  CODEGRAPH_NO_WAL_DEFER: "1",
  COREPACK_DEFAULT_TO_LATEST: "0",
  CGO_ENABLED: "0",
};

type Broker = Awaited<ReturnType<typeof startBroker>>;
async function writeTokens({ api }: Cluster, broker: Broker) {
  for (const { namespace: at, account, audience, file, pod } of broker.tokens) {
    if (pod || (at === namespace && account === daemonName)) continue;
    const asked = await api.call(
      "POST",
      `/api/v1/namespaces/${at}/serviceaccounts/${account}/token`,
      {
        apiVersion: "authentication.k8s.io/v1",
        kind: "TokenRequest",
        spec: { audiences: [audience], expirationSeconds: 3600 },
      }
    );
    if (shutdown.signal.aborted) return;
    keep(`${file}.new`, asked.status.token);
    renameSync(`${file}.new`, file);
  }
}

async function start() {
  const named = Object.fromEntries(values.ports.split(",").map((each) => each.split("=")));
  const ports: Ports = {
    nats: Number(named.nats ?? (await freePort())),
    listener: Number(named.listener ?? (await freePort())),
    dispatch: Number(named.dispatch ?? (await freePort())),
  };
  const secret = values["webhook-secret"];
  const { project, person, repository } = values;
  const daemonOwn = ownAddress();
  const {
    doors,
    host: doorsHost,
    ...planned
  } = await planDoors(namespace, {
    dispatch: `http://${dispatchName}:${ports.dispatch}`,
    envoy: `http://${listenerName}:${ports.listener}`,
    model: values.model,
    daemon: `http://${daemonOwn}:13370`,
    stream: `http://${daemonOwn}:13371`,
  });
  const settings = {
    processes,
    built,
    directory,
    listen: values.listen,
    ports,
    postgres: values.postgres,
    project,
    repository,
    person,
    dispatchEnv: settingsOf(values["dispatch-env"]),
    listenerEnv: settingsOf(values["listener-env"]),
    webhookSecret: secret ? readFileSync(secret, "utf8").trim() : random(),
    names: { dispatch: [dispatchName, doorsHost], listener: [listenerName, doorsHost] },
  };
  const described = (services: Services) => ({
    directory,
    commit: readFileSync(join(built, "commit"), "utf8").trim(),
    project,
    repository,
    person,
    postgres: { url: services.postgres, databases: services.databases },
    nats: { url: services.nats, log: processes.logOf("nats") },
    listener: {
      url: services.listener,
      token_file: keep(join(tokens, "listener"), services.listenerToken),
      log: processes.logOf("listener"),
    },
    dispatch: {
      url: services.dispatch,
      token_file: keep(join(tokens, "dispatch"), services.dispatchToken),
      log: processes.logOf("dispatch"),
    },
  });
  if (values["services-only"])
    return {
      addresses: described(await startServices(settings, await startStores(settings))),
      env: {},
    };

  const caseSettings = values.settings ? Bun.YAML.parse(readFileSync(values.settings, "utf8")) : {};
  const roles = values.harness ? legionRoles(caseSettings) : [];
  const harnessTls = roles.length
    ? await testCertificates(join(directory, "harness", "tls"))
    : undefined;
  const github = await startGithub(processes, {
    directory,
    repository,
    listener: `http://127.0.0.1:${ports.listener}`,
    webhookSecret: settings.webhookSecret,
    authorities: harnessTls && [harnessTls.ca],
  });
  const own = {
    processes,
    built,
    directory,
    over: { ...builtOver(), ...doorsOver(built), ...github.over },
    gone,
    podEnv: { ...imageEnv, ...github.podEnv },
    hosts: outside,
  };
  const [storesResult, clusterResult] = await Promise.allSettled([
    startStores(settings),
    startCluster(own),
  ]);
  if (clusterResult.status === "rejected") throw clusterResult.reason;
  const cluster = clusterResult.value;
  ends.add("pods", () => cluster.node.end());
  if (storesResult.status === "rejected") throw storesResult.reason;
  const stores = storesResult.value;
  shutdown.signal.throwIfAborted();
  const party = (account: string, at = "services") => ({ namespace: at, account });
  for (const name of ["services", namespace])
    await cluster.api.make("/api/v1/namespaces", {
      apiVersion: "v1",
      kind: "Namespace",
      metadata: { name },
    });
  for (const { namespace: at, account: name } of [
    party("dispatch"),
    party("envoy-listener"),
    ...(values.harness ? [harnessAccount] : []),
  ])
    await cluster.api.make(`/api/v1/namespaces/${at}/serviceaccounts`, {
      apiVersion: "v1",
      kind: "ServiceAccount",
      metadata: { name },
    });
  const broker = await startBroker({
    binary: join(built, "bin/broker"),
    databaseUrl: stores.databases.broker,
    issuer: cluster.issuer,
    issuerCaFile: cluster.ca,
    directory: join(directory, "broker"),
    project,
    person,
    daemon: party(daemonName, namespace),
    workers: party("legion-worker", namespace),
    dispatch: party("dispatch"),
    listener: party("envoy-listener"),
    ...(values.harness
      ? { callers: { harness: harnessAccount }, logins: { [harnessService]: harnessAccount } }
      : {}),
  });
  ends.add("broker", () => broker.stop());
  shutdown.signal.throwIfAborted();
  await writeTokens(cluster, broker);
  shutdown.signal.throwIfAborted();
  const tokenTimer = setInterval(
    () => writeTokens(cluster, broker).catch((error) => tell("tokens:", error)),
    1_200_000
  );
  shutdown.signal.addEventListener("abort", () => clearInterval(tokenTimer), { once: true });
  const services = await startServices(
    {
      ...settings,
      dispatchEnv: { ...broker.dispatchEnv, ...github.dispatchEnv, ...settings.dispatchEnv },
      listenerEnv: { ...broker.listenerEnv, ...github.listenerEnv, ...settings.listenerEnv },
    },
    stores
  );
  const bin = join(directory, "bin");
  mkdirSync(bin);
  const program = `#!/bin/sh\nexec ${process.execPath} ${join(import.meta.dir, "lib/agent-system/kubectl.ts")} "$@"\n`;
  writeFileSync(join(bin, "kubectl"), program, { mode: 0o755 });
  const kubectl = join(built, "bin/kubectl");
  await startDoors(cluster, kubectl, image, planned);
  shutdown.signal.throwIfAborted();
  const daemonWith = {
    cluster,
    kubectl,
    services,
    broker,
    directory,
    project,
    backend,
    settings: caseSettings,
    signal: shutdown.signal,
    model: {
      url: doors.model,
      name: values["model-name"],
      tokenCommand: process.env.MODEL_TOKEN_COMMAND,
    },
    addresses: { ...doors, daemonOwn, host: doorsHost, nats: `nats://${natsName}:${ports.nats}` },
    image,
    github,
  };
  if (harnessTls)
    daemonConfig({
      ...daemonWith,
      harness: { config: daemonSettings(cluster.issuer, `${harnessHost}:1`) },
    });
  const starting = !values.harness
    ? undefined
    : startHarness({
        commit: readFileSync(join(built, "commit"), "utf8").trim(),
        built,
        directory: join(directory, "harness"),
        postgres: stores.postgres,
        signal: shutdown.signal,
        model: {
          url: values.model,
          name: values["model-name"],
          tokenCommand: process.env.MODEL_TOKEN_COMMAND,
        },
        role: harnessTls && {
          names: roles,
          daemonUrl: `wss://${daemonOwn}:${daemonPort}/stream`,
          api: cluster.api,
          issuer: cluster.issuer,
          namespace,
          broker: {
            url: broker.url,
            tokenFile: broker.callers.harness.file,
            audience: broker.audience,
          },
          tls: harnessTls,
        },
      });
  if (starting)
    ends.add("harness", async () => {
      const started = await starting.catch(() => undefined);
      if (!started) return;
      harnessVerdict = "UNKNOWN";
      const { verdict, notes } = await started.stop();
      harnessVerdict = verdict;
      if (verdict !== "clean") tell(`legion-harness stopped ${verdict}:`, notes.join("; "));
    });
  const harness = await starting;
  shutdown.signal.throwIfAborted();
  const daemon = await startDaemon({
    ...daemonWith,
    harness: harness?.daemonConfig && {
      config: harness.daemonConfig,
      files: harness.daemonFiles,
    },
  });
  return {
    addresses: {
      ...described(services),
      broker: { url: broker.url, log: broker.log },
      github: { url: github.url, log: github.log, repository: github.repository },
      kubernetes: {
        kubeconfig: cluster.kubeconfig,
        kubectl: join(bin, "kubectl"),
        namespace,
        logs: join(directory, "node/logs"),
      },
      daemon: { deployment: daemonName, ...daemon },
      ...(harness && { harness: harness.addresses }),
    },
    env: {
      ...cluster.env,
      PATH: `${bin}:${process.env.PATH}`,
      AGENT_STAGING: join(import.meta.dir, "agent-staging.ts"),
      AGENT_STAGING_CONTEXT: "kind-agent-system",
      AGENT_STAGING_NAMESPACE: namespace,
      AGENT_STAGING_DAEMON: daemonName,
      AGENT_STAGING_DISPATCH_HOST: dispatchName,
      AGENT_STAGING_DATABASE: keep(join(tokens, "legion-database"), services.databases.legion),
      AGENT_ROLES_ENVOY_URL: services.listener,
      AGENT_ROLES_ENVOY_TOKEN_FILE: join(tokens, "listener"),
      STAGING_RUN_TARGET: "scratch",
      STAGING_RUN_PROJECT: project,
      STAGING_RUN_REPOSITORY: repository,
      STAGING_RUN_DISPATCH_URL: services.dispatch,
      STAGING_RUN_DISPATCH_BIN: join(built, "legion/pi-envoy/bin/dispatch"),
      STAGING_RUN_SCRATCH_TOKEN: services.dispatchToken,
      STAGING_RUN_PERSON: person,
      STAGING_RUN_GITHUB_URL: github.url,
      STAGING_RUN_BROKER_URL: broker.url,
      ...harness?.env,
    },
  };
}

const ends = new Ends();
let harnessVerdict: "clean" | "UNKNOWN" | undefined;
const shutdown = new AbortController();
const ended = Promise.withResolvers<number>();
for (const signal of ["SIGTERM", "SIGINT"] as const)
  process.on(signal, () => {
    shutdown.abort(new Error(`the copy received ${signal}`));
    ended.resolve(0);
  });

let code = 2;
try {
  const began = Date.now();
  const { addresses, env } = await start();
  shutdown.signal.throwIfAborted();
  const file = values.addresses ?? join(directory, "addresses.json");
  keep(`${file}.new`, `${JSON.stringify(addresses, null, 2)}\n`);
  renameSync(`${file}.new`, file);
  tell(`ready after ${Date.now() - began} ms; ${file} says where each part is`);
  if (positionals.length === 0) code = await ended.promise;
  else {
    const command = Bun.spawn(positionals, {
      env: { ...process.env, ...env, AGENT_SYSTEM: file },
      stdio: ["inherit", "inherit", "inherit"],
    });
    code = await Promise.race([command.exited, ended.promise.then(() => 143)]);
    if (command.exitCode === null && !command.signalCode) {
      command.kill();
      const timeout = setTimeout(() => command.kill("SIGKILL"), 10_000);
      try {
        await command.exited;
      } finally {
        clearTimeout(timeout);
      }
    }
  }
} catch (error) {
  tell("the copy did not start:", error);
}
shutdown.abort();
await ends.run((part, error) => tell(`at the end of ${part}:`, error));
if (harnessVerdict === "UNKNOWN" && code === 0) code = 3;
await processes.end();
process.exit(code);
