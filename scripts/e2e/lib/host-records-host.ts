import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import {
  copyFileSync,
  createWriteStream,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { createServer, type Server, type Socket } from "node:net";
import { join } from "node:path";
import { Readable } from "node:stream";
import { pipeline } from "node:stream/promises";
import type { DispatchGate } from "./host-records-dispatch-gate";
import type { Model } from "./host-records-model";
import { type NativeServers, nativeServersFor } from "./host-records-native-servers";
import {
  bounded,
  cleanEnvironment,
  command,
  commandToFile,
  DeadlineError,
  driverAddress,
  type Json,
  jsonl,
  lines,
  Process,
  Refusal,
  Rpc,
  record,
  until,
} from "./host-records-runtime";

const EVIDENCE_MS = 600_000;
const FIRST_SAVE_MS = 30_000;
export type Rig = {
  root: string;
  work: string;
  listener: string;
  dispatch: string;
  nats: string;
  localNats: string;
  natsMonitor?: string;
  database: string;
  databaseFile: string;
  dispatchDatabaseFile?: string;
  listenerBinary?: string;
  accessBroker?: string;
  realServices?: string;
  claude: string;
  claudeVersion: string;
  plugin: string;
  basePlugin?: string;
  legion: string;
  agentToken: string;
};
export type StartupFailureReason = "child-exited" | "endpoint-timeout" | "start-failed";
export class StartupFailure extends Error {
  override readonly name = "StartupFailure";
  constructor(
    readonly reason: StartupFailureReason,
    message: string,
    readonly log: string | undefined,
    options: ErrorOptions
  ) {
    super(message, options);
  }
}
type Registration = { status: number; instance?: string };
async function registration(listener: string, session: string): Promise<Registration> {
  const answer = await fetch(`${listener}/v1/registry/${session}?view=registration`, {
    signal: AbortSignal.timeout(3_000),
  });
  return {
    status: answer.status,
    instance: answer.ok ? ((await answer.json()) as Json).client_instance_id : undefined,
  };
}
export async function registeredProcess(
  listener: string,
  session: string
): Promise<string | undefined> {
  let last: Registration | undefined;
  const { instance } = await until(
    `the listener's answer for the registration of ${session}`,
    async () => {
      last = await registration(listener, session);
      return last.status === 200 || last.status === 404 ? last : undefined;
    },
    30_000,
    () => last
  );
  return instance;
}
export async function newRegistration(
  listener: string,
  session: string,
  ended: string | undefined,
  what: string,
  ms: number
): Promise<void> {
  let last: Registration | undefined;
  await until(
    what,
    async () => {
      last = await registration(listener, session);
      return last.instance !== undefined && last.instance !== ended ? true : undefined;
    },
    ms,
    () => ({ ...last, ended })
  );
}
export class Host {
  readonly id: string;
  readonly run: string;
  readonly root: string;
  generation = 0;
  process?: Process;
  url = "";
  pod?: string;
  uid?: string;
  server?: Server;
  rpc?: Rpc;
  private launcherExit?: Json;
  /** The `legion` that runs the bridge and the local launcher, where it is not the head's. */
  legion?: string;
  private recordsEnding?: "ndjson" | "jsonl";
  readonly launcherSockets = new Set<Socket>();
  active = false;
  opened = false;
  readonly pods: Json[] = [];
  image?: string;
  /** Where a pod's launcher reaches the session database, instead of the database's own address. */
  sessionDatabase?: { readonly host: string; readonly port: number };
  /** The plugin's data directory, under Claude Code's own configuration directory. */
  pluginData = "envoy-plugin-data";
  /** The address of Dispatch that a start gives to the host. */
  dispatch: string;
  /** The Bun that runs the plugin's server, where it is not the driver's own. */
  serverBun: string | undefined = undefined;
  /** The plugin's own configuration starts its server, and not the driver's. */
  startsOwnServer = false;
  /** Claude Code installs the plugin from this marketplace before its first start, in place of a plugin folder. */
  marketplace: { folder: string; name: string; plugin: string; updatesItself: boolean } | undefined = undefined;
  /** What a start adds to the environment of the host itself. */
  environment: Readonly<Record<string, string>> = {};
  /** Files that each start writes, by their path below the host's root. */
  readonly files: Record<string, string> = {};
  transcriptPath?: string;
  forkFrom?: string;
  receiptEvidence = false;
  localKeeper = false;
  /** Another terminal of this conversation runs on the same root. */
  isBeside = false;
  /** What a local launcher's start adds to the environment that the launcher itself reads. */
  launcherEnvironment: Readonly<Record<string, string>> = {};
  /** How many starts of a program that does not exist go before the next start, in a local launcher. */
  startsThatFail = 0;
  /** The launcher's answers to those starts. */
  readonly refusals: string[] = [];
  readonly agentFile: string = "scripts/e2e/lib/host-records-agent.ts";
  readonly podSetup: string =
    "mkdir -p /proof/claude; cp /opt/legion/claude-code/package*.json /proof/claude/; cd /proof/claude && npm ci --ignore-scripts --no-audit --no-fund && ";
  podEnvironment(): string[] {
    return [`LEGION_CLAUDE_SESSION_ID=${this.id}`, "CLAUDE_CONFIG_DIR=/proof/session/config"];
  }
  launchedAt = 0;
  /** The address of the listener that the host is given, from its next start on. */
  listener: string;
  constructor(
    readonly rig: Rig,
    readonly model: Model,
    readonly dir: string,
    readonly placement: "local" | "pod",
    readonly terminal = false,
    id: string = randomUUID(),
    run: string = randomUUID(),
    sharedRoot?: string
  ) {
    this.run = run;
    this.id = id;
    this.root = sharedRoot ?? (placement === "pod" ? "/proof/session" : mkdtempSync("/tmp/hr-"));
    mkdirSync(dir, { recursive: true });
    this.dispatch = rig.dispatch;
    this.listener = rig.listener;
  }
  /** Sends the host's calls of Dispatch by `gate` from its next start on. */
  reachDispatchBy(gate: DispatchGate): void {
    this.dispatch = gate.url;
    if (gate.proxy === undefined) return;
    this.files["proxy-ca.pem"] = gate.proxy.ca;
    this.environment = {
      ...this.environment,
      HTTPS_PROXY: gate.proxy.url,
      NO_PROXY: new URL(this.model.url).host,
      NODE_EXTRA_CA_CERTS: join(this.root, "proxy-ca.pem"),
    };
  }
  private where(): string {
    return `session ${this.id} (generation ${this.generation}${this.pod === undefined ? "" : `, pod ${this.pod}`})`;
  }
  private note(operation: string, failures: readonly unknown[]): void {
    record(join(this.dir, "host-failures.jsonl"), {
      at: Date.now(),
      operation,
      session: this.id,
      generation: this.generation,
      pod: this.pod,
      uid: this.uid,
      failures: failures.map((failure) =>
        failure instanceof Error ? failure.message : String(failure)
      ),
    });
  }
  private raise(operation: string, failures: readonly unknown[]): void {
    if (failures.length === 0) return;
    this.note(operation, failures);
    if (failures.length === 1) throw failures[0];
    throw new AggregateError(
      failures,
      `${operation} of ${this.where()} failed: ${failures.map((failure) => (failure instanceof Error ? failure.message : String(failure))).join("; ")}`
    );
  }
  private async execute(
    operation: string,
    argv: string[],
    env: NodeJS.ProcessEnv,
    ms: number,
    input?: string
  ): Promise<string> {
    try {
      return await command(argv, undefined, env, ms, input);
    } catch (error) {
      if (error instanceof DeadlineError) this.note(operation, [error]);
      throw error;
    }
  }
  kubectl(...args: string[]): Promise<string> {
    return this.kubectlWithin(60_000, ...args);
  }
  async kubectlWithin(ms: number, ...args: string[]): Promise<string> {
    assert(
      process.env.HOST_RECORDS_KUBECONFIG && process.env.HOST_RECORDS_KUBE_CONTEXT,
      "The kind driver must supply its own kubeconfig and context"
    );
    return this.execute(
      `kubectl ${args[0]}`,
      [
        "kubectl",
        "--kubeconfig",
        process.env.HOST_RECORDS_KUBECONFIG!,
        "--context",
        process.env.HOST_RECORDS_KUBE_CONTEXT!,
        `--request-timeout=${Math.floor(ms / 1_000) - 5}s`,
        "-n",
        "legion",
        ...args,
      ],
      process.env,
      ms
    );
  }
  async podState(): Promise<string> {
    try {
      const listed = JSON.parse(
        await this.kubectlWithin(
          30_000,
          "get",
          "pods",
          "-l",
          `host-records-run=${this.run}`,
          "-o",
          "json"
        )
      ) as Json;
      const pods = listed.items.map(({ metadata, status }: Json) => ({
        name: metadata.name,
        uid: metadata.uid,
        status,
      }));
      if (this.uid === undefined && pods.length === 1) this.pod = pods[0]!.name;
      writeFileSync(
        join(this.dir, `pod-state-${this.generation}.json`),
        JSON.stringify(pods, null, 2)
      );
      return JSON.stringify(
        pods.map(({ name, status }: Json) => ({
          name,
          phase: status.phase,
          waitingFor: status.conditions
            ?.filter((condition: Json) => condition.status !== "True")
            .map(({ type, reason, message }: Json) => ({ type, reason, message })),
          containers: status.containerStatuses?.map((container: Json) => container.state),
        }))
      );
    } catch (error) {
      return `unreadable: ${error instanceof Error ? error.message : String(error)}`;
    }
  }
  private namedServers: NativeServers | undefined;
  /** Runs in the pod of another host, so it signs in with that pod's token and is not registered as a pod of its own. */
  isInThePodOf(other: Host): void {
    this.namedServers = other.native();
  }
  protected native(): NativeServers {
    this.namedServers ??= nativeServersFor(this.dir, this.rig.accessBroker, this.rig.realServices, this.id);
    return this.namedServers;
  }
  launch(resume: boolean, plugin = this.rig.plugin): Json {
    return {
      session: this.id,
      run: this.run,
      root: this.root,
      plugin: this.placement === "pod" ? "/opt/legion/claude-envoy" : plugin,
      model: this.model.url,
      listener: this.listener,
      nats: this.rig.nats,
      dispatch: this.dispatch,
      agentToken: this.rig.agentToken,
      resume,
      forkFrom: this.forkFrom,
      isBeside: this.isBeside,
      startsOwnServer: this.startsOwnServer,
      marketplace: this.marketplace,
      terminal: this.terminal,
      pluginData: this.pluginData,
      bun: this.placement === "pod" ? "/usr/local/bin/bun" : (this.serverBun ?? process.execPath),
      claude:
        this.placement === "pod"
          ? "/proof/claude/node_modules/@anthropic-ai/claude-code-linux-x64/claude"
          : this.rig.claude,
      claudeVersion: this.rig.claudeVersion,
      legion:
        this.placement === "pod" ? "/opt/legion/bin/legion" : (this.legion ?? this.rig.legion),
      bind: "127.0.0.1",
      controlPort: this.placement === "pod" ? 8787 : 0,
      environment: { ...this.native().environment, ...this.environment },
      envoyFile: this.native().file,
      files: this.files,
      recordsFile: this.recordsFile(),
    };
  }
  async start(resume = false, plugin = this.rig.plugin, waitForRegistration = true): Promise<void> {
    this.generation += 1;
    this.launchedAt = Date.now();
    const ended = waitForRegistration
      ? await registeredProcess(this.rig.listener, this.id)
      : undefined;
    try {
      if (this.placement === "local") {
        const agent = this.localKeeper
          ? await this.startLocalLauncher(resume, plugin)
          : new Process(
              [process.execPath, join(this.rig.root, this.agentFile)],
              join(this.dir, `launch-${this.generation}`),
              cleanEnvironment({
                HOST_RECORDS_LAUNCH_JSON: JSON.stringify(this.launch(resume, plugin)),
                HOST_RECORDS_RUN: this.run,
              })
            );
        this.process = agent;
        const ready = await until(
          `the real host control endpoint of ${this.where()}`,
          () => {
            const row = agent.rows.find((each) => each.ready === true);
            if (row === undefined) this.assertAgentRuns();
            if (
              row === undefined &&
              (agent.child.exitCode !== null || agent.child.signalCode !== null)
            )
              throw new Error(
                `The host agent ended before it was ready: ${JSON.stringify(agent.observed())}`
              );
            return row;
          },
          120_000,
          () => agent.observed()
        );
        this.url = `http://127.0.0.1:${ready.port}`;
      } else await this.startPod(resume);
    } catch (error) {
      const seen =
        this.placement === "pod" ? await this.podState() : JSON.stringify(this.process?.observed());
      await this.kill().catch(() => undefined);
      const reason: StartupFailureReason =
        this.launcherExit !== undefined
          ? "child-exited"
          : error instanceof DeadlineError
            ? "endpoint-timeout"
            : "start-failed";
      const log = join(
        this.dir,
        this.placement === "pod" ? `pod-${this.generation}.log` : `launch-${this.generation}`
      );
      throw new StartupFailure(
        reason,
        `${this.where()} did not start: ${error instanceof Error ? error.message : String(error)}; host state: ${seen}`,
        existsSync(log) ? log : undefined,
        { cause: error }
      );
    }
    this.active = true;
    this.opened = true;
    let last: unknown = "no state read yet";
    if (this.terminal)
      await until(
        `the actual terminal prompt of ${this.where()}`,
        async () => {
          const state = await this.state();
          last = state;
          return state.prompt ? true : undefined;
        },
        120_000,
        () => last
      );
    if (!waitForRegistration) return;
    await this.awaitRegistered(ended);
  }
  async promptStarted(content: string): Promise<() => Promise<void>> {
    const id = await this.prompt(content);
    return async () => {
      if (id === undefined) return;
      await until(
        `the prompt turn of ${this.where()} to finish`,
        async () => {
          const rows = jsonl(await this.file("output"));
          return rows.some((row) => row.type === "prompt_result" && row.id === id)
            ? true
            : undefined;
        },
        120_000
      );
    };
  }
  async awaitRegistered(ended?: string): Promise<void> {
    const done = await this.promptStarted(`HOST-RECORDS-START-${this.generation}`);
    await newRegistration(
      this.rig.listener,
      this.id,
      ended,
      `the packed plugin registration of ${this.where()}`,
      120_000
    );
    let last: unknown = "no transcript read yet";
    await until(
      `the completed real startup row of ${this.where()}`,
      async () => {
        const rows = jsonl(await this.file("transcript"));
        last = { transcriptRows: rows.length, lastType: rows.at(-1)?.type };
        return rows.some(
          (row) =>
            row.type === "user" &&
            JSON.stringify(row.message).includes(`HOST-RECORDS-START-${this.generation}`)
        )
          ? true
          : undefined;
      },
      120_000,
      () => last
    );
    await done();
    this.transcriptPath = (await this.state()).transcript;
  }
  private async openLauncher(): Promise<{ port: number; connected: Promise<void> }> {
    this.launcherExit = undefined;
    const connected = Promise.withResolvers<void>();
    this.server = createServer((socket) => {
      this.launcherSockets.add(socket);
      socket.once("close", () => {
        this.launcherSockets.delete(socket);
      });
      socket.on("error", (error) =>
        record(join(this.dir, "launcher-errors.jsonl"), {
          at: Date.now(),
          generation: this.generation,
          error: String(error),
        })
      );
      let first = true;
      lines(socket, (line) => {
        const row = JSON.parse(line);
        if (!first) {
          if (row.type === "launcher_state" && row.lastExit?.generation === this.generation)
            this.launcherExit = row.lastExit;
          return;
        }
        first = false;
        assert.equal(row.type, "launcher_hello");
        assert.equal(row.token, this.run);
        this.uid = row.podUid;
        record(join(this.dir, "launcher-hello.jsonl"), { ...row, token: "[run-local token]" });
        socket.write(`${JSON.stringify({ type: "launcher_hello_ack" })}\n`);
        this.rpc = new Rpc(socket, join(this.dir, `launcher-${this.generation}.jsonl`));
        connected.resolve();
      });
    });
    const listening = Promise.withResolvers<void>();
    this.server.once("error", listening.reject);
    this.server.listen(0, driverAddress(this.placement), listening.resolve);
    await bounded(`the launcher server of ${this.where()} to listen`, listening.promise, 10_000);
    const address = this.server.address();
    assert(address && typeof address !== "string");
    return { port: address.port, connected: connected.promise };
  }
  private assertAgentRuns(): void {
    assert(
      this.launcherExit === undefined,
      `The launcher reported that the host agent exited before its control endpoint opened: ${JSON.stringify(this.launcherExit)}`
    );
  }
  private async startAgent(argv: string[], env: string[], resume: boolean): Promise<void> {
    const transcript = resume ? await this.sqlTranscriptPath() : undefined;
    const answer = await this.rpc!.call({
      type: "launcher_start",
      id: randomUUID(),
      generation: this.generation,
      claim: this.run,
      taskScope: true,
      argv,
      env,
      ...(transcript ? { resumeFile: transcript } : {}),
    });
    assert.equal(answer.ok, true, answer.error);
  }
  private async startLocalLauncher(resume: boolean, plugin: string): Promise<Process> {
    const home = join(this.root, "home"),
      privateDir = join(this.root, "private"),
      token = join(this.root, "launcher-token");
    for (const directory of [home, privateDir])
      mkdirSync(directory, { recursive: true, mode: 0o700 });
    writeFileSync(token, this.run, { mode: 0o600 });
    const { port, connected } = await this.openLauncher();
    const launcher = new Process(
      [
        this.legion ?? this.rig.legion,
        "launcher",
        "--connect",
        `tcp://127.0.0.1:${port}`,
        "--sandbox",
        `host-records-${this.run.slice(0, 8)}-${this.generation}`,
        "--pod-uid",
        `local-${this.run}`,
        "--token-file",
        token,
        "--role",
        "implementer",
        "--private-dir",
        privateDir,
      ],
      join(this.dir, `launch-${this.generation}`),
      cleanEnvironment({ HOST_RECORDS_RUN: this.run, HOME: home }),
      this.root
    );
    this.process = launcher;
    const connectedOrExited = await bounded(
      `the real launcher of ${this.where()} to connect`,
      Promise.race([
        connected.then(() => ({ kind: "connected" as const })),
        launcher.exited.then((status) => ({ kind: "exited" as const, status })),
      ]),
      180_000,
      () => launcher.observed()
    );
    assert.equal(
      connectedOrExited.kind,
      "connected",
      `The local launcher ended with ${connectedOrExited.kind === "exited" ? connectedOrExited.status : ""} before it connected`
    );
    const environment = cleanEnvironment({
      HOST_RECORDS_RUN: this.run,
      HOME: home,
      LEGION_CLAUDE_SESSION_ID: this.id,
      CLAUDE_CONFIG_DIR: join(this.root, "config"),
      OMP_SESSION_STORAGE: "sql",
      OMP_SESSION_SQL_DSN_FILE: this.rig.databaseFile,
      OMP_SESSION_SQL_CREATE_TABLE: "1",
      ...this.launcherEnvironment,
    });
    for (; this.startsThatFail > 0; this.startsThatFail -= 1) {
      const answer = await this.rpc!.call({
        type: "launcher_start",
        id: randomUUID(),
        generation: this.generation,
        claim: this.run,
      taskScope: true,
        argv: ["/host-records-no-such-program"],
        env: Object.entries(environment).flatMap(([name, value]) =>
          value === undefined ? [] : [`${name}=${value}`]
        ),
        ...(resume ? { resumeFile: await this.sqlTranscriptPath() } : {}),
      });
      assert.equal(answer.ok, false, "The launcher started a program that does not exist");
      this.refusals.push(String(answer.error));
      this.generation += 1;
      mkdirSync(join(this.dir, `launch-${this.generation}`), { recursive: true });
    }
    const env = cleanEnvironment({
      ...this.launcherEnvironment,
      HOST_RECORDS_LAUNCH_JSON: JSON.stringify(this.launch(resume, plugin)),
      HOST_RECORDS_RUN: this.run,
      HOME: home,
      LEGION_CLAUDE_SESSION_ID: this.id,
      CLAUDE_CONFIG_DIR: join(this.root, "config"),
      LEGION_HOST_RECORDS_PROOF_DIR: join(this.root, "proof"),
      OMP_SESSION_STORAGE: "sql",
      OMP_SESSION_SQL_DSN_FILE: this.rig.databaseFile,
      OMP_SESSION_SQL_CREATE_TABLE: "1",
    });
    await this.startAgent(
      [process.execPath, join(this.rig.root, this.agentFile)],
      Object.entries(env).flatMap(([name, value]) =>
        value === undefined ? [] : [`${name}=${value}`]
      ),
      resume
    );
    return launcher;
  }
  async startPod(resume: boolean): Promise<void> {
    const image = this.image ?? process.env.HOST_RECORDS_IMAGE;
    assert(
      image &&
        (/@sha256:[0-9a-f]{64}$/.test(image) ||
          image === process.env.HOST_RECORDS_VERIFIED_LOCAL_IMAGE),
      "The candidate image must have a verified digest or a source-bound local image ID"
    );
    const { port, connected } = await this.openLauncher();
    const name = `host-records-${this.run.slice(0, 8)}-${this.generation}`;
    this.pod = name;
    const source = readFileSync(join(this.rig.root, this.agentFile), "utf8");
    const dsn = new URL(readFileSync(this.rig.databaseFile, "utf8").trim());
    const { HOST_RECORDS_SESSION_PG_HOST, HOST_RECORDS_SESSION_PG_PORT } = process.env;
    assert(
      HOST_RECORDS_SESSION_PG_HOST && HOST_RECORDS_SESSION_PG_PORT,
      "The isolated PostgreSQL pod address is required"
    );
    dsn.hostname = this.sessionDatabase?.host ?? HOST_RECORDS_SESSION_PG_HOST;
    dsn.port = String(this.sessionDatabase?.port ?? HOST_RECORDS_SESSION_PG_PORT);
    const config = {
      apiVersion: "v1",
      kind: "ConfigMap",
      metadata: { name },
      data: { "agent.ts": source, dsn: dsn.toString() },
    };
    const configFile = join(this.dir, `config-${this.generation}.json`);
    writeFileSync(configFile, JSON.stringify(config), { mode: 0o600 });
    await this.kubectl("create", "-f", configFile);
    const launch = this.launch(resume);
    const env = (launch.environment ?? {}) as Record<string, string>;
    const credentials = Object.entries(env).filter(
      ([key]) => key === "CIPHER_TOKEN_FILE" || key === "AGENT_SECRETS_KEY_DIR"
    );
    if (credentials.length > 0) {
      const credentialData = Object.fromEntries(
        credentials.map(([key, file]) => [
          key === "AGENT_SECRETS_KEY_DIR" ? "key.pem" : "token.json",
          readFileSync(key === "AGENT_SECRETS_KEY_DIR" ? join(file, "key.pem") : file, "utf8"),
        ])
      );
      const secretFile = join(this.rig.work, `credentials-${name}.json`);
      writeFileSync(
        secretFile,
        JSON.stringify({
          apiVersion: "v1",
          kind: "Secret",
          metadata: { name },
          type: "Opaque",
          stringData: credentialData,
        }),
        { mode: 0o600 }
      );
      try {
        await this.kubectl("create", "-f", secretFile);
      } finally {
        rmSync(secretFile, { force: true });
      }
      launch.environment = { ...env };
      for (const [key] of credentials)
        launch.environment[key] =
          key === "AGENT_SECRETS_KEY_DIR" ? "/credentials" : "/credentials/token.json";
    }
    const sandbox = {
      apiVersion: "agents.x-k8s.io/v1beta1",
      kind: "Sandbox",
      metadata: { name },
      spec: {
        operatingMode: "Running",
        podTemplate: {
          metadata: { labels: { "host-records-run": this.run } },
          spec: {
            restartPolicy: "Never",
            automountServiceAccountToken: false,
            runtimeClassName: "gvisor",
            terminationGracePeriodSeconds: 1,
            securityContext: { runAsUser: 1000, runAsGroup: 1000, fsGroup: 1000 },
            volumes: [
              { name: "disk", emptyDir: {} },
              { name: "memory", emptyDir: { medium: "Memory", sizeLimit: "16Mi" } },
              { name: "driver", configMap: { name } },
              ...(credentials.length > 0
                ? [{ name: "credentials", secret: { secretName: name, defaultMode: 0o440 } }]
                : []),
            ],
            containers: [
              {
                name: "roles",
                image,
                imagePullPolicy: "IfNotPresent",
                resources: {
                  requests: { cpu: "1", memory: "2Gi" },
                  limits: { cpu: "2", memory: "4Gi" },
                },
                volumeMounts: [
                  { name: "disk", mountPath: "/proof" },
                  { name: "memory", mountPath: "/run/host-records" },
                  { name: "driver", mountPath: "/driver", readOnly: true },
                  ...(credentials.length > 0
                    ? [{ name: "credentials", mountPath: "/credentials", readOnly: true }]
                    : []),
                ],
                env: [{ name: "POD_UID", valueFrom: { fieldRef: { fieldPath: "metadata.uid" } } }],
                command: [
                  "/bin/bash",
                  "-c",
                  `mkdir -p /proof/private; printf '%s' "$1" > /proof/token; ${this.podSetup}exec legion launcher --connect "$2" --sandbox "$3" --pod-uid "$POD_UID" --token-file /proof/token --role implementer --private-dir /proof/private`,
                  "host-records",
                  this.run,
                  `tcp://${driverAddress(this.placement)}:${port}`,
                  name,
                ],
              },
            ],
          },
        },
      },
    };
    const manifest = join(this.dir, `sandbox-${this.generation}.json`);
    writeFileSync(manifest, JSON.stringify(sandbox));
    await this.kubectl("create", "-f", manifest);
    await bounded(`the real launcher of ${this.where()} to connect`, connected, 180_000, () => ({
      openConnections: this.launcherSockets.size,
    }));
    const podList = JSON.parse(
      await this.kubectl("get", "pods", "-l", `host-records-run=${this.run}`, "-o", "json")
    );
    const pod = podList.items.find((item: Json) => item.metadata.uid === this.uid);
    assert(pod, "The launcher's actual pod UID was not in the isolated cluster");
    this.pod = pod.metadata.name;
    this.url = "http://127.0.0.1:8787";
    await this.startAgent(
      ["/usr/local/bin/bun", "/driver/agent.ts"],
      [
        `HOST_RECORDS_LAUNCH_JSON=${JSON.stringify(launch)}`,
        ...this.podEnvironment(),
        "LEGION_HOST_RECORDS_PROOF_DIR=/proof/session/proof",
        "OMP_SESSION_STORAGE=sql",
        "OMP_SESSION_SQL_DSN_FILE=/driver/dsn",
        "OMP_SESSION_SQL_CREATE_TABLE=1",
        "PATH=/opt/legion/bin:/usr/local/bin:/usr/bin:/bin",
        "HOME=/proof/session/home",
      ],
      resume
    );
    this.pods.push({
      generation: this.generation,
      uid: this.uid,
      pod: this.pod,
      image: pod.spec.containers[0].image,
      imageID: pod.status.containerStatuses?.[0]?.imageID,
    });
    writeFileSync(join(this.dir, "pods.json"), JSON.stringify(this.pods, null, 2));
    let last: unknown = "no answer yet";
    await until(
      `the actual pod host endpoint of ${this.where()}`,
      async () => {
        this.assertAgentRuns();
        try {
          const state = await this.state();
          last = state;
          return state.session === this.id ? true : undefined;
        } catch (error) {
          last = String(error);
          return undefined;
        }
      },
      120_000,
      () => last
    );
  }
  async request(path: string, body?: Json): Promise<Response> {
    if (this.placement === "pod") {
      const seconds = body === undefined ? 30 : 90;
      const raw = await this.kubectlWithin(
        (seconds + 15) * 1_000,
        "exec",
        this.pod!,
        "-c",
        "roles",
        "--",
        "curl",
        "-sS",
        "--max-time",
        String(seconds),
        "-X",
        body === undefined ? "GET" : "POST",
        "-H",
        `x-host-records-run: ${this.run}`,
        "-H",
        "content-type: application/json",
        ...(body === undefined ? [] : ["--data-binary", JSON.stringify(body)]),
        "-w",
        "\n%{http_code}",
        `${this.url}${path}`
      );
      const split = raw.lastIndexOf("\n");
      return new Response(raw.slice(0, split), { status: Number(raw.slice(split + 1)) });
    }
    return fetch(`${this.url}${path}`, {
      method: body === undefined ? "GET" : "POST",
      headers: { "x-host-records-run": this.run, "content-type": "application/json" },
      ...(body === undefined ? {} : { body: JSON.stringify(body) }),
      signal: AbortSignal.timeout((body as Json | undefined)?.type === "new_session" ? 310_000 : 90_000),
    });
  }
  async state(): Promise<Json> {
    const response = await this.request("/state");
    assert(response.ok);
    return response.json();
  }
  private async assertHostRuns(): Promise<void> {
    if (this.placement === "pod") return;
    const { exited } = await this.state();
    if (exited === null) return;
    const last = readFileSync(join(this.root, "host-stderr.log"), "utf8")
      .trimEnd()
      .split("\n")
      .slice(-20)
      .join("\n");
    throw new Error(
      `The host of ${this.where()} ended with code ${exited}. Last lines of its host-stderr.log:\n${last}`
    );
  }
  async prompt(content: string): Promise<string | undefined> {
    for (;;) {
      const answer = await this.request("/prompt", { content });
      assert(answer.ok, await answer.clone().text());
      const { bridgePrompt: id } = (await answer.json()) as { bridgePrompt?: string };
      if (id === undefined) return undefined;
      const started = await until(
        `the bridge of ${this.where()} to start or refuse a prompt`,
        async () => {
          const rows = jsonl(await this.file("output"));
          const taken = rows.findIndex((row) => row.type === "response" && row.id === id);
          const next = taken < 0 ? undefined : rows[taken + 1];
          if (next === undefined) {
            await this.assertHostRuns();
            return undefined;
          }
          const refused = next.type === "response" && next.id === id;
          assert(
            !refused || next.code === "session_busy",
            `The bridge refused a prompt: ${JSON.stringify(next)}`
          );
          if (!refused) return { started: true };
          return rows.slice(taken + 2).some((row) => row.type === "agent_end")
            ? { started: false }
            : undefined;
        },
        120_000
      );
      if (started.started) return id;
    }
  }
  /** Presses Ctrl-C in the session's terminal until Claude Code has ended. */
  async escapeTurn(): Promise<void> {
    const answer = await this.request("/escape", {});
    assert(answer.ok, await answer.clone().text());
  }
  /** Presses keys in the session's terminal, by tmux's names for them. */
  async press(...keys: string[]): Promise<void> {
    const answer = await this.request("/keys", { keys });
    assert(answer.ok, await answer.clone().text());
  }
  async closeTerminal(): Promise<void> {
    const answer = await this.request("/close", {});
    assert(answer.ok, await answer.clone().text());
    assert((await answer.json()).presses > 0, "The terminal had ended before Ctrl-C");
  }
  /** The file of the packed plugin that would hold or refuse a step. */
  protected bundle(): string {
    return join(this.rig.plugin, "dist", "envoy-channel.js");
  }
  /** Refuses a schedule that needs a held or refused step, or the plugin's events, on a plugin that is built without them. */
  requireProofHook(): void {
    if (
      this.placement === "local" &&
      !readFileSync(this.bundle(), "utf8").includes("LEGION_HOST_RECORDS_PROOF_DIR")
    )
      throw new Refusal(
        "The packed plugin holds and refuses no step; apply the patch of its host in scripts/e2e/controls/host-records first"
      );
  }
  async control(operation: string, action = "hold", eventId?: string): Promise<void> {
    this.requireProofHook();
    assert(
      (await this.request("/control", { operation, action, ...(eventId ? { eventId } : {}) })).ok
    );
  }
  async clearControl(): Promise<void> {
    assert((await this.request("/clear-control", {})).ok);
  }
  async socket(kind: string, body: Json): Promise<Json> {
    const answer = await this.request("/socket", { kind, body });
    assert(answer.ok, await answer.clone().text());
    return answer.json();
  }
  /** The path under which the session's records are kept, on the disk or in the session database. */
  recordsFile(): string {
    this.recordsEnding ??= readFileSync(this.bundle(), "utf8").includes(".ndjson")
      ? "ndjson"
      : "jsonl";
    return join(this.root, "config", `envoy-host-records-${this.id}.${this.recordsEnding}`);
  }
  /** The local file that holds the session's records, or `undefined` where the session database holds them. */
  recordsPath(): string | undefined {
    return this.placement === "local" && !this.localKeeper ? this.recordsFile() : undefined;
  }
  async file(name: string): Promise<string> {
    const answer = await this.request(`/files?name=${encodeURIComponent(name)}`);
    if (answer.status === 404) return "";
    assert(answer.ok);
    return answer.text();
  }
  async saveFile(name: string, destination: string): Promise<void> {
    if (this.placement === "local") {
      const answer = await this.request(`/files?name=${encodeURIComponent(name)}`);
      if (answer.status === 404) {
        writeFileSync(destination, "", { mode: 0o600 });
        return;
      }
      assert(answer.ok && answer.body, `The host refused evidence file ${name}: ${answer.status}`);
      await pipeline(Readable.from(answer.body), createWriteStream(destination, { mode: 0o600 }));
      return;
    }
    assert(process.env.HOST_RECORDS_KUBECONFIG && process.env.HOST_RECORDS_KUBE_CONTEXT);
    try {
      await commandToFile(
        [
          "kubectl",
          "--kubeconfig",
          process.env.HOST_RECORDS_KUBECONFIG,
          "--context",
          process.env.HOST_RECORDS_KUBE_CONTEXT,
          `--request-timeout=${EVIDENCE_MS / 1_000 - 5}s`,
          "-n",
          "legion",
          "exec",
          this.pod!,
          "-c",
          "roles",
          "--",
          "curl",
          "-fsS",
          "--max-time",
          String(EVIDENCE_MS / 1_000 - 10),
          "-H",
          `x-host-records-run: ${this.run}`,
          `${this.url}/files?name=${encodeURIComponent(name)}`,
        ],
        destination,
        process.env,
        EVIDENCE_MS
      );
    } catch (error) {
      if (error instanceof DeadlineError) this.note(`stream evidence ${name}`, [error]);
      throw error;
    }
  }
  async saveSqlStored(path: string, destination: string): Promise<void> {
    const url = new URL(readFileSync(this.rig.databaseFile, "utf8").trim());
    const escaped = path.replaceAll("'", "''");
    const sql = `select content from (select 0 kind,0::bigint start_offset,content from public.omp_session_files where path='${escaped}' union all select 1,start_offset,content from public.omp_session_files_parts where path='${escaped}') p order by kind,start_offset`;
    await commandToFile(
      ["psql", "-XAtq", "-R", "", "-v", "ON_ERROR_STOP=1", "-c", sql],
      destination,
      cleanEnvironment({
        PGHOST: url.hostname,
        PGPORT: url.port || "5432",
        PGUSER: decodeURIComponent(url.username),
        PGPASSWORD: decodeURIComponent(url.password),
        PGDATABASE: url.pathname.slice(1),
        PGCONNECT_TIMEOUT: "10",
        PGOPTIONS: `-c statement_timeout=${EVIDENCE_MS / 1_000 - 10}s`,
      }),
      EVIDENCE_MS
    );
  }
  async saveStored(name: "transcript" | "records", destination: string): Promise<void> {
    if (this.placement === "local" && !this.localKeeper) {
      await this.saveFile(name, destination);
      return;
    }
    const path = name === "transcript" ? await this.sqlTranscriptPath() : this.recordsFile();
    await this.saveSqlStored(path, destination);
  }
  async sqlFile(file: string, sql: string): Promise<Json[]> {
    const dsn = readFileSync(file, "utf8").trim();
    const url = new URL(dsn);
    return jsonl(
      await this.execute(
        "psql",
        ["psql", "-XAtq", "-v", "ON_ERROR_STOP=1", "-f", "-"],
        cleanEnvironment({
          PGHOST: url.hostname,
          PGPORT: url.port || "5432",
          PGUSER: decodeURIComponent(url.username),
          PGPASSWORD: decodeURIComponent(url.password),
          PGDATABASE: url.pathname.slice(1),
          PGCONNECT_TIMEOUT: "10",
          PGOPTIONS: "-c statement_timeout=50s",
        }),
        60_000,
        sql
      )
    );
  }
  sql(sql: string): Promise<Json[]> {
    return this.sqlFile(this.rig.databaseFile, sql);
  }
  dispatchSql(sql: string): Promise<Json[]> {
    assert(
      this.rig.dispatchDatabaseFile,
      "The isolated scratch Dispatch database URL file is missing"
    );
    return this.sqlFile(this.rig.dispatchDatabaseFile, sql);
  }
  async sqlTranscriptPath(): Promise<string> {
    const { path } = await until(
      "the launcher's first save of the transcript",
      async () => {
        const rows = await this.sql(
          `select row_to_json(t) from (select path from public.omp_session_files where right(path,43)='/${this.id}.jsonl') t`
        );
        assert(rows.length <= 1, `The session database holds ${rows.length} transcripts`);
        return rows[0];
      },
      FIRST_SAVE_MS
    );
    return path;
  }
  async stored(name: "transcript" | "records"): Promise<string> {
    if (this.placement === "local" && !this.localKeeper) {
      if (this.active) return this.file(name);
      const path = name === "transcript" ? this.localTranscript() : this.recordsFile();
      return existsSync(path) ? readFileSync(path, "utf8") : "";
    }
    const path = name === "transcript" ? await this.sqlTranscriptPath() : this.recordsFile();
    const escaped = path.replaceAll("'", "''");
    const rows = await this.sql(
      `select row_to_json(t) from (select kind,start_offset,content from (select 0 kind,0::bigint start_offset,content from public.omp_session_files where path='${escaped}' union all select 1,start_offset,content from public.omp_session_files_parts where path='${escaped}') p order by kind,start_offset) t`
    );
    return rows.map((row) => row.content).join("");
  }
  async capture(label: string): Promise<void> {
    const failures: unknown[] = [];
    let silent = false;
    const save = async (name: string, read: () => Promise<string>): Promise<void> => {
      try {
        writeFileSync(join(this.dir, `${label}-${name}.jsonl`), await read(), { mode: 0o600 });
      } catch (error) {
        failures.push(error);
        silent ||=
          error instanceof DeadlineError ||
          (error instanceof Error && error.name === "TimeoutError");
      }
    };
    if (this.receiptEvidence) {
      for (const name of ["transcript", "records", "events", "output"]) {
        try {
          await this.saveFile(name, join(this.dir, `${label}-${name}.jsonl`));
        } catch (error) {
          failures.push(error);
        }
      }
      if (this.placement === "pod" || this.localKeeper)
        for (const name of ["transcript", "records"] as const) {
          try {
            await this.saveStored(name, join(this.dir, `${label}-sql-${name}.jsonl`));
          } catch (error) {
            failures.push(error);
          }
        }
      this.raise(`Capture ${label}`, failures);
      return;
    }
    for (const name of ["transcript", "records", "events", "output"]) {
      if (silent)
        failures.push(
          new Error(`${label}-${name} was not read, because the host had stopped answering`)
        );
      else await save(name, () => this.file(name));
    }
    if (this.placement === "pod" || this.localKeeper)
      for (const name of ["transcript", "records"] as const)
        await save(`sql-${name}`, () => this.stored(name));
    this.raise(`Capture ${label}`, failures);
  }
  localTranscript(): string {
    if (this.transcriptPath) return this.transcriptPath;
    const projects = join(this.root, "config", "projects");
    const paths = readdirSync(projects)
      .map((name) => join(projects, name, `${this.id}.jsonl`))
      .filter(existsSync);
    assert.equal(paths.length, 1);
    return paths[0]!;
  }
  async replaceStored(name: "transcript" | "records", content?: string): Promise<void> {
    const path =
      name === "transcript"
        ? this.placement === "pod"
          ? await this.sqlTranscriptPath()
          : this.localTranscript()
        : this.recordsFile();
    if (this.placement === "local") {
      if (content === undefined) rmSync(path);
      else writeFileSync(path, content);
      return;
    }
    const quoted = path.replaceAll("'", "''");
    const body = content?.replaceAll("'", "''");
    await this.sql(
      `begin; delete from public.omp_session_files_parts where path='${quoted}'; ${content === undefined ? `delete from public.omp_session_files where path='${quoted}';` : `update public.omp_session_files set content='${body}',byte_len=${Buffer.byteLength(content)} where path='${quoted}';`} commit;`
    );
  }
  async killExecutables(): Promise<void> {
    if (this.placement === "local") {
      const run = this.run;
      const pids = readdirSync("/proc")
        .filter((name) => /^\d+$/.test(name))
        .flatMap((name) => {
          try {
            return readFileSync(`/proc/${name}/environ`, "utf8")
              .split("\0")
              .includes(`HOST_RECORDS_RUN=${run}`)
              ? [Number(name)]
              : [];
          } catch (error) {
            if (
              ["ENOENT", "ESRCH", "EACCES", "EPERM"].includes(
                (error as NodeJS.ErrnoException).code ?? ""
              )
            )
              return [];
            throw error;
          }
        });
      record(join(this.dir, "killed-executables.jsonl"), { at: Date.now(), pids });
      for (const pid of pids)
        try {
          process.kill(pid, "SIGKILL");
        } catch (error) {
          if ((error as NodeJS.ErrnoException).code !== "ESRCH") throw error;
        }
      const agent = this.process;
      if (agent)
        await agent.settle().catch(async (error: unknown) => {
          if (!(error instanceof DeadlineError)) throw error;
          await agent.kill();
        });
      const left = () =>
        pids.filter((pid) => {
          try {
            const raw = readFileSync(`/proc/${pid}/stat`, "utf8");
            return !["Z", "X"].includes(raw.slice(raw.lastIndexOf(")") + 2).split(" ")[0]!);
          } catch (error) {
            if (["ENOENT", "ESRCH"].includes((error as NodeJS.ErrnoException).code ?? ""))
              return false;
            throw error;
          }
        });
      await until(
        `the real Claude and plugin executables of ${this.where()} to end`,
        () => (left().length === 0 ? true : undefined),
        20_000,
        left
      );
      return;
    }
    const script = `const fs=require("fs");const p=[];for(const n of fs.readdirSync("/proc")){if(!/^\\d+$/.test(n))continue;try{if(fs.readFileSync("/proc/"+n+"/environ","utf8").split("\\0").includes("HOST_RECORDS_RUN="+process.argv[1]))p.push(+n)}catch(e){if(!["ENOENT","ESRCH","EACCES","EPERM"].includes(e.code))throw e}}if(p.length===0)throw new Error("no process of this run to kill");console.log(JSON.stringify({at:Date.now(),pids:p}));for(const n of p)try{process.kill(n,"SIGKILL")}catch(e){if(e.code!=="ESRCH")throw e}`;
    const killed = await this.kubectlWithin(
      30_000,
      "exec",
      this.pod!,
      "-c",
      "roles",
      "--",
      "node",
      "-e",
      script,
      this.run
    );
    writeFileSync(join(this.dir, `killed-${this.generation}.json`), killed);
  }
  private async closeServer(): Promise<void> {
    const server = this.server;
    if (server === undefined) return;
    const closed = Promise.withResolvers<void>();
    server.close(() => closed.resolve());
    server.unref();
    for (const socket of this.launcherSockets) socket.destroy();
    await bounded(
      `the launcher server of ${this.where()} to close`,
      closed.promise,
      10_000,
      () => ({ openConnections: this.launcherSockets.size })
    );
  }
  async kill(deleteDisk = true): Promise<void> {
    const failures: unknown[] = [];
    const step = async (work: () => Promise<unknown>): Promise<void> => {
      try {
        await work();
      } catch (error) {
        failures.push(error);
      }
    };
    if (this.placement === "local") {
      await step(() => this.killExecutables());
      for (const name of ["host-stderr.log", ...(this.localKeeper ? ["host-output.log"] : [])])
        await step(async () => {
          const path = join(this.root, name);
          if (existsSync(path))
            copyFileSync(path, join(this.dir, `launch-${this.generation}`, name));
        });
    } else {
      const pod = this.pod;
      if (pod !== undefined) {
        await step(async () =>
          writeFileSync(
            join(this.dir, `pod-${this.generation}.log`),
            await this.kubectlWithin(30_000, "logs", pod, "-c", "roles")
          )
        );
        await step(() => this.killExecutables());
        if (deleteDisk) {
          const sandbox = `host-records-${this.run.slice(0, 8)}-${this.generation}`;
          await step(() =>
            this.kubectlWithin(
              30_000,
              "delete",
              "sandbox",
              sandbox,
              "--wait=false",
              "--ignore-not-found=true"
            )
          );
          await step(() =>
            this.kubectlWithin(
              140_000,
              "delete",
              "pod",
              pod,
              "--grace-period=0",
              "--force=true",
              "--wait=true",
              "--timeout=120s",
              "--ignore-not-found=true"
            )
          );
          await step(() =>
            this.kubectlWithin(30_000, "delete", "configmap", sandbox, "--ignore-not-found=true")
          );
          await step(() =>
            this.kubectlWithin(30_000, "delete", "secret", sandbox, "--ignore-not-found=true")
          );
        }
      }
    }
    await step(() => this.closeServer());
    this.active = false;
    this.raise("Cleanup", failures);
  }
  /** Empties the disk of a stopped session, as a new pod finds it. */
  emptyRoot(): void {
    for (const name of readdirSync(this.root))
      rmSync(join(this.root, name), { recursive: true, force: true });
  }
  removeRoot(): void {
    if (this.placement === "local") rmSync(this.root, { recursive: true, force: true });
  }
}
