import assert from "node:assert/strict";
import { codexLayout, prepareCodexLayout } from "./host-records-codex-layout";
import { createHash, randomUUID } from "node:crypto";
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  renameSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { homedir } from "node:os";
import { basename, dirname, join, sep } from "node:path";
import { Kvm } from "@nats-io/kv";
import { codeModeConfig } from "./host-records-codex-code-mode";
import type { CodexModel } from "./host-records-codex-model";
import {
  freeze,
  inspect,
  killOwned,
  owned,
  type ProcessInfo,
  QueueWatch,
} from "./host-records-codex-process";
import {
  conversation,
  type Rollout,
  readRollouts,
  rolloutThreads,
  type ShownRow,
  shownRows,
  turnEnded,
} from "./host-records-codex-rollout";
import type { DispatchGate } from "./host-records-dispatch-gate";
import { newRegistration, type Rig, registeredProcess } from "./host-records-host";
import { type NativeServers, nativeServersFor } from "./host-records-native-servers";
import type { Relay } from "./host-records-relay-wire";
import {
  cleanEnvironment,
  command,
  hostRecords,
  type Json,
  jsonl,
  Process,
  present,
  Refusal,
  record,
  until,
  withoutMarks,
} from "./host-records-runtime";

export type CodexMode = "shared" | "no-daemon" | "custom";
export type CodexPack = {
  work: string;
  market: string;
  version: string;
  tarballSHA256: string;
  namesProofVariable: boolean;
};
export type CodexInstall = {
  binary: string;
  version: string;
  sha256: string;
  head: CodexPack;
  base?: CodexPack;
};
export type QueueExit = {
  code: number | null;
  signal: string | number | null;
  stdout: string;
  stderr: string;
};

const INSTALLER = join(import.meta.dir, "host-records-codex-install.sh");
const PANE = `
import os, signal, sys
child = os.fork()
if child == 0:
    os.setpgid(0, 0)
    signal.signal(signal.SIGTTOU, signal.SIG_IGN)
    os.tcsetpgrp(0, os.getpid())
    signal.signal(signal.SIGTTOU, signal.SIG_DFL)
    os.execv(sys.argv[1], sys.argv[1:])
sys.exit(os.waitstatus_to_exitcode(os.waitpid(child, 0)[1]))
`;

export async function prepareCodex(rig: Rig, baseCommit?: string): Promise<CodexInstall> {
  const root = join(rig.work, "codex-artifacts");
  const cliWork = join(root, "cli");
  const headWork = join(root, "head");
  const env = cleanEnvironment({ TMPDIR: process.env.TMPDIR });
  if (!existsSync(join(cliWork, "cli.json")))
    await command(["bash", INSTALLER, "cli", cliWork], rig.root, env);
  if (!existsSync(join(headWork, "plugin.json")))
    await command(["bash", INSTALLER, "pack", headWork, rig.root], rig.root, env);
  const cli = JSON.parse(readFileSync(join(cliWork, "cli.json"), "utf8")) as {
    binary: string;
    version: string;
    sha256: string;
  };
  const head = {
    work: headWork,
    ...JSON.parse(readFileSync(join(headWork, "plugin.json"), "utf8")),
  } as CodexPack;
  let base: CodexPack | undefined;
  if (baseCommit !== undefined) {
    const baseWork = join(root, "base");
    const tree = join(rig.work, "base-source");
    assert(
      existsSync(tree),
      `Expected host-records-stack.sh to unpack --base ${baseCommit} at ${tree}`
    );
    if (!existsSync(join(baseWork, "plugin.json")))
      await command(["bash", INSTALLER, "pack", baseWork, tree], rig.root, env);
    base = {
      work: baseWork,
      ...JSON.parse(readFileSync(join(baseWork, "plugin.json"), "utf8")),
    } as CodexPack;
  }
  return { ...cli, head, ...(base === undefined ? {} : { base }) };
}

function cacheDirectory(): string {
  const cache = process.env.XDG_CACHE_HOME || join(homedir(), ".cache");
  const temporary = ["/tmp", process.env.TMPDIR]
    .filter((path) => path)
    .some((path) => `${cache}${sep}`.startsWith(`${path!.replace(/\/+$/, "")}${sep}`));
  assert(
    !temporary,
    `${cache} is under a temporary directory, where Codex makes no helper links: set XDG_CACHE_HOME outside it`
  );
  mkdirSync(cache, { recursive: true, mode: 0o700 });
  return cache;
}

export class CodexHost {
  readonly rig: Rig;
  readonly layout = codexLayout();
  readonly root: string;
  readonly ownRoot: boolean;
  readonly tmux: string;
  readonly run = randomUUID();
  readonly queues: QueueWatch;
  readonly group: Set<CodexHost>;
  thread = "";
  generation = 0;
  active = false;
  market = "";
  private appServer?: Process;
  private remoteSocket?: string;
  constructor(
    readonly relay: Relay,
    readonly install: CodexInstall,
    readonly model: CodexModel,
    readonly dir: string,
    readonly mode: CodexMode = "no-daemon",
    readonly parent?: CodexHost,
    readonly natsUrl: string = relay.rig.nats,
    readonly podSession?: string
  ) {
    this.rig = relay.rig;
    mkdirSync(dir, { recursive: true, mode: 0o700 });
    this.ownRoot = parent === undefined;
    this.root = parent?.root ?? this.layout?.root ?? mkdtempSync(join(cacheDirectory(), "hrc-"));
    if (this.layout) prepareCodexLayout(this.layout, model.url, install.head.work);
    this.tmux = join(this.root, `t-${this.run.slice(0, 8)}`);
    this.queues = parent?.queues ?? new QueueWatch(this.root, join(dir, "queue-runs.jsonl"), this.codexHome);
    this.group = parent?.group ?? new Set();
    if (parent !== undefined) this.market = parent.market;
    else if (!this.layout?.restore) this.prepareHome();
    else {
      mkdirSync(join(this.home, ".config", "legion"), { recursive: true });
      this.writeEnvoyConfig(this.rig.dispatch);
      writeFileSync(this.machineTokenFile, "host-records-proof-placeholder", { mode: 0o600 });
    }
  }
  get id(): string {
    return this.podSession ?? this.thread;
  }
  get codexHome(): string {
    return this.layout?.codexHome ?? join(this.root, "c");
  }
  get home(): string {
    return this.layout?.home ?? join(this.root, "h");
  }
  get cwd(): string {
    return this.layout?.cwd ?? join(this.root, "w");
  }
  get tmp(): string {
    return this.layout?.tmp ?? join(this.root, "t");
  }
  get proofDir(): string {
    return this.layout?.proofDir ?? join(this.root, "p");
  }
  get stateDir(): string {
    assert(this.market !== "", "Plugin marketplace name is not known before install");
    return join(this.codexHome, "plugins", "data", `codex-envoy-${this.market}`);
  }
  get recordsPath(): string {
    assert(this.id !== "", "Codex thread id is not known before start");
    return join(this.stateDir, "codex-host-records", `${this.id}.jsonl`);
  }
  private prepareHome(): void {
    for (const directory of [
      this.codexHome,
      join(this.codexHome, "app-server-daemon"),
      this.home,
      join(this.home, ".config", "legion"),
      this.cwd,
      this.tmp,
      this.proofDir,
    ]) {
      mkdirSync(directory, { recursive: true, mode: 0o700 });
    }
    writeFileSync(
      join(this.codexHome, "app-server-daemon", "settings.json"),
      JSON.stringify({ updater: { autoUpdateEnabled: false } }),
      { mode: 0o600 }
    );
    writeFileSync(
      join(this.codexHome, "config.toml"),
      [
        'model = "standin-model"',
        'model_provider = "standin"',
        'approval_policy = "never"',
        'sandbox_mode = "danger-full-access"',
        "check_for_update_on_startup = false",
        "[analytics]",
        "enabled = false",
        "[model_providers.standin]",
        'name = "standin"',
        `base_url = ${JSON.stringify(this.model.url)}`,
        'wire_api = "responses"',
        "requires_openai_auth = false",
        "request_max_retries = 0",
        "stream_max_retries = 0",
        "stream_idle_timeout_ms = 3600000",
        `[projects.${JSON.stringify(this.cwd)}]`,
        'trust_level = "trusted"',
        "[tui]",
        "screen_reader_detection_done = true",
        ...codeModeConfig(),
        "",
      ].join("\n"),
      { mode: 0o600 }
    );
    this.writeEnvoyConfig(this.rig.dispatch);
    writeFileSync(this.machineTokenFile, "host-records-proof-placeholder", { mode: 0o600 });
  }
  /** Sends the host's calls of the listener by the route at `url` from its next start on. */
  reachListenerBy(url: string): void {
    this.writeEnvoyConfig(this.rig.dispatch, url);
  }
  private namedServers: NativeServers | undefined;
  /** What a start puts over the servers' own setting. */
  environment: Readonly<Record<string, string | undefined>> = {};
  /** The session that the broker of Envoy's real services knows this Codex's machine by, since a thread has no name before its first prompt. */
  readonly machine = randomUUID();
  /** Runs in the pod of another host, so it signs in with that pod's token. */
  isInThePodOf(other: CodexHost): void {
    this.namedServers = other.native();
  }
  private native(): NativeServers {
    this.namedServers ??= nativeServersFor(this.dir, this.rig.accessBroker, this.rig.realServices, this.machine);
    return this.namedServers;
  }
  private writeEnvoyConfig(dispatch: string, listener = this.rig.listener): void {
    writeFileSync(
      join(this.home, ".config", "legion", "envoy.json"),
      JSON.stringify({
        envoy: { enabled: true, url: listener, natsUrls: [this.natsUrl], ...this.native().file },
        dispatch: { enabled: true, serverUrl: dispatch },
      }),
      { mode: 0o600 }
    );
  }
  /** Sends the host's calls of Dispatch by `gate` from its next start on. */
  reachDispatchBy(gate: DispatchGate): void {
    this.writeEnvoyConfig(gate.url);
  }
  private get machineTokenFile(): string {
    return join(this.home, "machine-token");
  }
  env(): NodeJS.ProcessEnv {
    assert(this.rig.accessBroker, "The stack started no secrets broker for Codex");
    return {
      PATH: `${dirname(process.execPath)}:${process.env.PATH}`,
      LANG: "C.UTF-8",
      TERM: "xterm-256color",
      HOME: this.home,
      CODEX_HOME: this.codexHome,
      XDG_CONFIG_HOME: join(this.home, ".config"),
      XDG_STATE_HOME: this.layout ? process.env.XDG_STATE_HOME : join(this.home, ".local", "state"),
      ...(this.layout ? {
        XDG_CACHE_HOME: process.env.XDG_CACHE_HOME,
        XDG_DATA_HOME: process.env.XDG_DATA_HOME,
        XDG_RUNTIME_DIR: process.env.XDG_RUNTIME_DIR,
      } : {}),
      TMPDIR: this.tmp,
      ENVOY_HEARTBEAT_MS: "5000",
      AGENT_SECRETS_URL: this.rig.accessBroker,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: this.machineTokenFile,
      DISPATCH_TOKEN_BROKER: "1",
      NATS_AUTH: "broker",
      ...this.native().environment,
      ...this.environment,
      PERSON_SIGNIN_TRADE: "off",
      LEGION_HOST_RECORDS_PROOF_DIR: this.proofDir,
      HOST_RECORDS_CODEX_RUN: this.run,
      ...(this.podSession === undefined ? {} : { AGENT_SESSION_OMP_ID: this.podSession }),
      ...(this.remoteSocket ? { LEGION_CODEX_QUEUE_REMOTE: `unix://${this.remoteSocket}` } : {}),
    };
  }
  async installPlugin(pack: CodexPack, step: "first" | "upgrade"): Promise<void> {
    await command(
      ["bash", INSTALLER, "plugin", pack.work, this.root, this.install.binary, step],
      this.rig.root,
      cleanEnvironment({ TMPDIR: this.tmp })
    );
    this.market = pack.market;
    await this.trustHooks(pack.version);
  }
  private async withAppServer(
    label: string,
    work: (call: (method: string, params: Json) => Promise<Json>) => Promise<void>
  ): Promise<void> {
    const server = new Process(
      [this.install.binary, "app-server", "--stdio"],
      join(this.dir, `${label}-${Date.now()}`),
      this.env(),
      this.cwd
    );
    const replies = new Map<number, Json>();
    let nextId = 0;
    const call = async (method: string, params: Json): Promise<Json> => {
      const id = ++nextId;
      server.write({ jsonrpc: "2.0", id, method, params });
      const reply = await until(
        `app-server ${method}`,
        () => {
          for (const row of server.rows) if (typeof row.id === "number") replies.set(row.id, row);
          if (server.child.exitCode !== null && !replies.has(id))
            throw new Error(`app-server exited ${server.child.exitCode} during ${method}`);
          return replies.get(id);
        },
        30_000
      );
      assert(!reply.error, `app-server ${method}: ${JSON.stringify(reply.error)}`);
      return reply.result;
    };
    try {
      await call("initialize", {
        clientInfo: { name: "host-records-proof", version: "1" },
        capabilities: { experimentalApi: true },
      });
      server.write({ jsonrpc: "2.0", method: "initialized" });
      await work(call);
    } finally {
      server.child.stdin.end();
      const ended = await Promise.race([
        server.exited,
        Bun.sleep(5_000).then(() => "still-running" as const),
      ]);
      if (ended === "still-running") await server.kill();
    }
  }
  private async trustHooks(version: string): Promise<void> {
    await this.withAppServer("trust", async (call) => {
      const list = async (): Promise<Json[]> =>
        (await call("hooks/list", { cwds: [this.cwd] })).data
          .flatMap((entry: Json) => entry.hooks)
          .filter((hook: Json) => hook.pluginId?.includes("codex-envoy"));
      const root = join(this.codexHome, "plugins", "cache", this.market, "codex-envoy", version);
      const declarationsFile = join(root, "hooks", "hooks.json");
      const declarationBytes = readFileSync(declarationsFile);
      const declarations = JSON.parse(declarationBytes.toString("utf8")) as Json;
      const expected = Object.entries(declarations.hooks as Record<string, Json[]>).flatMap(
        ([event, groups]) => groups.flatMap((group) => (group.hooks as Json[]).map((hook) => {
          assert.equal(hook.type, "command", `Unsupported declared hook type in ${event}`);
          const command = String(hook.command)
            .replaceAll("${PLUGIN_ROOT}", root).replaceAll("${CLAUDE_PLUGIN_ROOT}", root);
          return { eventName: event[0]!.toLowerCase() + event.slice(1), command, timeoutSec: hook.timeout };
        }))
      );
      const describe = (hooks: Json[]): string[] => hooks.map((hook) =>
        JSON.stringify([hook.eventName, hook.command, hook.timeoutSec])).sort();
      const pluginHooks = await list();
      assert.deepEqual(describe(pluginHooks), describe(expected),
        "Codex did not discover every installed declared hook exactly once");
      assert(pluginHooks.every((hook) => hook.enabled === true && typeof hook.currentHash === "string"),
        "Codex discovered a disabled or unhashed plugin hook");
      await call("config/batchWrite", {
        edits: pluginHooks.map((hook) => ({
          keyPath: `hooks.state.${JSON.stringify(hook.key)}.trusted_hash`,
          value: hook.currentHash,
          mergeStrategy: "upsert",
        })),
      });
      const after = await list();
      assert.deepEqual(describe(after), describe(expected),
        "Codex changed its discovered hook set while trusting it");
      assert(after.every((hook) => hook.trustStatus === "trusted" && hook.enabled === true),
        "Codex did not trust and enable every installed declared hook");
      const hashes = new Map(pluginHooks.map((hook) => [hook.key, hook.currentHash]));
      assert(after.every((hook) => hashes.get(hook.key) === hook.currentHash),
        "Codex changed a declared hook's hash while trusting it");
      const bundles = [...new Set(expected.flatMap((hook) =>
        [...hook.command.matchAll(/"([^"]+\/dist\/[^"]+\.js)"/g)].map((match) => match[1]!)))];
      assert(bundles.length > 0, "The installed hook declarations name no bundles");
      record(join(this.dir, "declared-hook-bindings.jsonl"), {
        at: Date.now(), version, declarationsFile,
        sha256: createHash("sha256").update(declarationBytes).digest("hex"),
        declared: expected,
        discovered: after.map((hook) => ({
          key: hook.key, eventName: hook.eventName, command: hook.command,
          timeoutSec: hook.timeoutSec, enabled: hook.enabled,
          trustStatus: hook.trustStatus, currentHash: hook.currentHash,
        })),
        bundles: bundles.map((path) => ({
          path, sha256: createHash("sha256").update(readFileSync(path)).digest("hex"),
        })),
      });
    });
  }
  async leaveThread(threadId: string, how: "archive" | "delete"): Promise<void> {
    await this.withAppServer(how, async (call) => {
      await call(`thread/${how}`, { threadId });
    });
  }
  private async runTmux(args: string[]): Promise<string> {
    return command(["tmux", "-S", this.tmux, ...args], this.cwd, this.env());
  }
  async screen(): Promise<string> {
    return this.runTmux(["capture-pane", "-p", "-J", "-t", "codex"]);
  }
  /** How the terminal's program ended, as tmux tells it. The pane's own wrapper answers a signal's number below 256. */
  async paneEnd(): Promise<string> {
    return (await this.runTmux(["display-message", "-p", "-t", "codex", "#{pane_dead} #{pane_dead_status} #{pane_dead_signal}"])).trim();
  }
  private async sendKeys(...keys: string[]): Promise<void> {
    await this.runTmux(["send-keys", "-t", "codex", ...keys]);
  }
  private async composerText(): Promise<string | undefined> {
    const [cursor, row] = (
      await this.runTmux(["display-message", "-p", "-t", "codex", "#{cursor_flag} #{cursor_y}"])
    )
      .trim()
      .split(" ");
    if (cursor !== "1" || row === undefined) return undefined;
    const line = await this.runTmux(["capture-pane", "-p", "-t", "codex", "-S", row, "-E", row]);
    const match = /^(?:.*│)?[ \t]*›(?:[ \t](.*))?$/.exec(line.trimEnd());
    return match === null ? undefined : (match[1] ?? "");
  }
  async emptyComposer(): Promise<void> {
    await until(
      "the Codex composer to be empty",
      async () => {
        await this.sendKeys("C-u");
        const held = await this.composerText();
        return held === "" || held?.startsWith("Ask Codex") ? true : undefined;
      },
      30_000
    );
  }
  private async waitForComposer(): Promise<void> {
    let answeredModel = false;
    let last = "";
    await until(
      "the real Codex terminal prompt",
      async () => {
        const dead = (
          await this.runTmux([
            "display-message",
            "-p",
            "-t",
            "codex",
            "#{pane_dead} #{pane_dead_status}",
          ])
        ).trim();
        last = await this.screen();
        if (dead.startsWith("1"))
          throw new Error(`Codex exited before its prompt (${dead}):\n${last}`);
        if (last.includes("Use existing model") && !answeredModel) {
          const line = last.split("\n").find((entry) => entry.includes("Use existing model"));
          const choice = /(\d+)\./.exec(line ?? "")?.[1] ?? "2";
          await this.sendKeys(choice);
          answeredModel = true;
          return undefined;
        }
        return last.includes("Ask Codex") && !/model:\s+loading/.test(last) ? true : undefined;
      },
      90_000
    ).catch((error) => {
      throw new Error(`${error instanceof Error ? error.message : error}\nScreen:\n${last}`);
    });
  }
  private async launchTerminal(args: string[]): Promise<void> {
    this.generation += 1;
    if (this.mode === "custom") {
      this.remoteSocket = join(this.root, `ep-${this.generation}.sock`);
      await this.serve(`unix://${this.remoteSocket}`, this.remoteSocket);
    } else if (this.mode === "shared" && (this.podSession !== undefined || this.layout !== undefined)) {
      const socket = join(this.codexHome, "app-server-control", "app-server-control.sock");
      await this.serve("unix://", socket);
    }
    const modeArgs =
      this.mode === "no-daemon"
        ? ["--no-daemon"]
        : this.mode === "custom"
          ? ["--remote", `unix://${this.remoteSocket}`]
          : [];
    const codex = [this.install.binary, ...args, ...modeArgs];
    const argv = this.mode === "no-daemon" ? this.launched(codex) : codex;
    writeFileSync(
      join(this.dir, `launch-${this.generation}-argv.json`),
      JSON.stringify({ mode: this.mode, argv }, null, 2)
    );
    await command(
      [
        "tmux",
        "-S",
        this.tmux,
        "-f",
        "/dev/null",
        "new-session",
        "-d",
        "-s",
        "codex",
        "-x",
        "200",
        "-y",
        "50",
        "-c",
        this.cwd,
        "python3",
        "-c",
        PANE,
        ...argv,
      ],
      this.cwd,
      this.env()
    );
    await this.runTmux(["set-option", "-w", "-t", "codex", "remain-on-exit", "on"]);
    this.active = true;
    this.group.add(this);
    await this.waitForComposer();
  }
  private async serve(listen: string, socket: string): Promise<void> {
    rmSync(socket, { force: true });
    const server = new Process(
      this.launched([this.install.binary, "app-server", "--listen", listen]),
      join(this.dir, `app-server-${this.generation}`),
      this.env(),
      this.cwd
    );
    this.appServer = server;
    await until(
      `the Codex app server on ${socket}`,
      () => {
        if (server.child.exitCode !== null)
          throw new Error(`The Codex app server exited ${server.child.exitCode}`);
        return existsSync(socket) ? true : undefined;
      },
      30_000
    );
  }
  private launched(argv: string[]): string[] {
    return this.podSession === undefined
      ? argv
      : ["/bin/sh", "-c", 'export CODEX_ENVOY_POD_REGISTRATION_PID=$$; exec "$@"', "sh", ...argv];
  }
  async type(words: string): Promise<void> {
    await this.sendKeys("-l", "--", words);
    await Bun.sleep(700);
    await this.sendKeys("Enter");
  }
  async interrupt(): Promise<void> {
    const aborted = () =>
      this.rollouts().reduce(
        (sum, { rows }) =>
          sum + rows.filter(({ row }) => row.payload?.type === "turn_aborted").length,
        0
      );
    const before = aborted();
    await this.sendKeys("Escape");
    await until("Codex to interrupt its turn", () => (aborted() > before ? true : undefined));
  }
  async start(pack: CodexPack = this.install.head, waitForRegistration = true): Promise<void> {
    if (this.ownRoot && this.market === "") await this.installPlugin(pack, "first");
    const known = rolloutThreads(this.codexHome);
    const ended = await this.registeredBefore();
    await this.launchTerminal([]);
    await this.begin(known, waitForRegistration, ended);
  }
  private async registeredBefore(): Promise<string | undefined> {
    return this.podSession === undefined
      ? undefined
      : registeredProcess(this.rig.listener, this.podSession);
  }
  async fork(from: string, waitForRegistration = true): Promise<void> {
    const known = rolloutThreads(this.codexHome);
    await this.launchTerminal(["fork", from]);
    await this.begin(known, waitForRegistration);
  }
  async resume(waitForRegistration = true, between?: () => void): Promise<void> {
    assert(this.thread !== "", "Cannot resume before a thread id exists");
    const ended = waitForRegistration
      ? await registeredProcess(this.rig.listener, this.id)
      : undefined;
    await this.launchTerminal(["resume", this.thread]);
    if (between !== undefined) {
      await until("the resumed conversation on the terminal", async () =>
        (await this.screen()).includes("HOST-RECORDS-MODEL-ACK") ? true : undefined
      );
      between();
    }
    const marker = `HOST-RECORDS-CODEX-RESUME-${this.generation}-${randomUUID().slice(0, 8)}`;
    await this.prompt(marker);
    if (waitForRegistration) await this.awaitRegistered(ended);
  }
  private async begin(
    known: ReadonlySet<string>,
    waitForRegistration: boolean,
    ended?: string
  ): Promise<void> {
    const marker = `HOST-RECORDS-CODEX-START-${this.generation}-${randomUUID().slice(0, 8)}`;
    await this.type(marker);
    const rollout = await until(
      "the new Codex thread rollout",
      () =>
        readRollouts(this.codexHome, (thread) => !known.has(thread)).find(
          (each) =>
            each.meta.thread_source !== "thread_title" && shownRows([each], marker).length > 0
        ),
      90_000
    );
    this.thread = rollout.thread;
    await until(
      "the first turn to complete",
      () => (turnEnded(this.rollouts(), this.thread) ? true : undefined),
      60_000
    );
    if (waitForRegistration) await this.awaitRegistered(ended);
  }
  async awaitRegistered(ended?: string): Promise<void> {
    await newRegistration(
      this.rig.listener,
      this.id,
      ended,
      `Codex plugin registration for ${this.id}`,
      90_000
    );
    const plugin = await until(
      `the live plugin server for ${this.id}`,
      () => this.pluginProcesses()[0],
      30_000
    );
    const engine = inspect(plugin.parent);
    assert(engine, `The Codex process ${plugin.parent} of the plugin ended`);
    const served: CodexMode = !engine.argv.includes("app-server")
      ? "no-daemon"
      : engine.argv.includes(`unix://${this.remoteSocket}`)
        ? "custom"
        : "shared";
    const sha256 = new Bun.CryptoHasher("sha256")
      .update(readFileSync(`/proc/${engine.pid}/exe`))
      .digest("hex");
    record(join(this.dir, "served-by.jsonl"), {
      at: Date.now(),
      generation: this.generation,
      thread: this.thread,
      mode: served,
      engine: { pid: engine.pid, exe: engine.exe, sha256, argv: engine.argv },
    });
    assert.equal(
      served,
      this.mode,
      `Codex served the thread in another mode: ${engine.argv.join(" ")}`
    );
    assert.equal(sha256, this.install.sha256, "The Codex process is not the pinned binary");
    await this.requireBrokerAuth();
  }
  private async requireBrokerAuth(): Promise<void> {
    assert(this.rig.natsMonitor, "The stack started no NATS auth service for Codex");
    const user = `session/${this.id}`;
    const connection = await until(
      `NATS to admit ${user}`,
      async () => {
        const answer = await fetch(`${this.rig.natsMonitor}/connz?auth=true&limit=1024`, {
          signal: AbortSignal.timeout(5_000),
        });
        assert(answer.ok, `The NATS monitor answered ${answer.status}`);
        return ((await answer.json()) as Json).connections?.find(
          (each: Json) => each.authorized_user === user
        );
      },
      60_000
    );
    const sessions = await new Kvm(this.relay.connection).open("envoy_sessions");
    const registration = await until(
      `the listener to record the broker token of ${this.id}`,
      async () => {
        const entry = await sessions.get(this.id);
        const stored = entry?.operation === "PUT" ? entry.json<Json>() : undefined;
        return stored?.broker_token === true ? stored : undefined;
      },
      60_000
    );
    record(join(this.dir, "broker-auth.jsonl"), {
      at: Date.now(),
      generation: this.generation,
      thread: this.thread,
      nats: { user, client: connection.name, since: connection.start },
      listener: { brokerToken: registration.broker_token, projects: registration.projects },
    });
  }
  async prompt(words: string, waitTurnEnd = true): Promise<void> {
    const before = shownRows(this.rollouts(), words).length;
    await this.type(words);
    await until(
      `typed prompt ${words}`,
      () => (shownRows(this.rollouts(), words).length > before ? true : undefined),
      60_000
    );
    if (waitTurnEnd)
      await until(
        `turn end after ${words}`,
        () => (turnEnded(this.rollouts(), this.thread) ? true : undefined),
        60_000
      );
  }
  async newSession(waitForRegistration = true, meanwhile?: () => Promise<void>): Promise<string> {
    const previous = this.thread;
    const known = rolloutThreads(this.codexHome);
    const ended = await this.registeredBefore();
    await this.type("/new");
    await Bun.sleep(1_000);
    let screen = "";
    await until(
      "Codex to take the /new",
      async () => {
        screen = await this.screen();
        const held = await this.composerText();
        return held === "" || held?.startsWith("Ask Codex") ? true : undefined;
      },
      30_000,
      () => screen
    );
    await meanwhile?.();
    await this.begin(known, waitForRegistration, ended);
    assert.notEqual(this.thread, previous, "/new did not start a distinct Codex thread");
    return this.thread;
  }
  async compact(): Promise<void> {
    const count = () =>
      this.rollouts().reduce(
        (sum, rollout) => sum + rollout.rows.filter(({ row }) => row.type === "compacted").length,
        0
      );
    const before = count();
    await this.type("/compact");
    await until(
      "a real Codex compacted rollout row",
      () => (count() > before ? true : undefined),
      60_000
    );
    await this.idle();
  }
  async goBack(anchor: string, words: string): Promise<Rollout> {
    const history = conversation(this.allRollouts(), this.thread);
    const at = history.findLastIndex((row) => row.text.includes(anchor));
    assert(at >= 0, `The conversation of ${this.thread} holds no ${anchor}`);
    const before = new Set(this.rollouts().map(({ path }) => path));
    let screen = "";
    for (let tries = 1; ; tries++) {
      await this.sendKeys("Escape");
      const offered = await until(
        "Codex to offer its earlier messages",
        async () => {
          screen = await this.screen();
          return /esc again to edit/i.test(screen) ? true : undefined;
        },
        2_000
      ).catch(() => false);
      if (offered) break;
      assert(tries < 4, `Codex did not offer its earlier messages:\n${screen}`);
    }
    await this.sendKeys("Escape");
    await Bun.sleep(1_500);
    for (let newer = history.length - 1 - at; newer > 0; newer--) {
      await this.sendKeys("Left");
      await Bun.sleep(400);
    }
    await this.sendKeys("Enter");
    await until(
      "the composer to hold the chosen message",
      async () => {
        screen = await this.screen();
        return (await this.composerText())?.includes(anchor) ? true : undefined;
      },
      15_000
    ).catch((error) => {
      throw new Error(`${error}\nScreen:\n${screen}`);
    });
    await this.sendKeys("C-u");
    await this.type(words);
    const created = await until(
      "the rollout that starts after the step back",
      () =>
        this.rollouts().find(
          (rollout) => !before.has(rollout.path) && shownRows([rollout], words).length > 0
        ),
      60_000
    );
    await until(
      "the turn after the step back to end",
      () => (turnEnded(this.rollouts(), this.thread) ? true : undefined),
      60_000
    );
    const kept = conversation(this.allRollouts(), this.thread);
    const places = (rows: readonly ShownRow[]) =>
      rows.map(({ rollout, start }) => `${rollout.path}:${start}`);
    assert.deepEqual(
      places(kept).slice(0, at),
      places(history).slice(0, at),
      "The step back changed the messages before it"
    );
    assert(
      !kept.some((row) => row.text.includes(anchor)),
      "The conversation still holds the message that the step back left"
    );
    record(join(this.dir, "go-back.jsonl"), {
      at: Date.now(),
      thread: this.thread,
      anchor,
      words,
      created: basename(created.path),
      base: created.base,
    });
    return created;
  }
  rollouts(): Rollout[] {
    return readRollouts(this.codexHome, (thread) => thread === this.thread).filter(
      (rollout) => rollout.thread === this.thread
    );
  }
  allRollouts(): Rollout[] {
    return readRollouts(this.codexHome);
  }
  async idle(): Promise<void> {
    await until(
      "the Codex turn to end",
      () => (turnEnded(this.rollouts(), this.thread) ? true : undefined),
      120_000
    );
  }
  async interests(): Promise<string[]> {
    const answer = await fetch(`${this.rig.listener}/v1/interests/${this.id}`, {
      signal: AbortSignal.timeout(5_000),
    });
    if (answer.status === 404) return [];
    assert(answer.ok, `The listener answered ${answer.status} for the interests of ${this.id}`);
    return ((await answer.json()) as Json).topics ?? [];
  }
  async follow(topic: string, leave = false): Promise<void> {
    await this.prompt(`HOST-RECORDS-${leave ? "UNFOLLOW" : "FOLLOW"}:${topic}`);
    await until(`the listener to ${leave ? "drop" : "take"} the follow of ${topic}`, async () =>
      (await this.interests()).includes(topic) !== leave ? true : undefined
    );
  }
  hideCard(eventId: string, rollouts: readonly Rollout[] = this.rollouts()): void {
    const digest = (line: string) =>
      new Bun.CryptoHasher("sha256").update(`${line}\n`).digest("hex");
    const kept = present(this.recordsPath);
    let records = kept;
    let hidden = 0;
    for (const { path } of rollouts) {
      const before = readFileSync(path, "utf8");
      const after = before
        .split("\n")
        .map((line) => {
          if (!line.includes(eventId)) return line;
          hidden += 1;
          const plain = withoutMarks(line.replaceAll(eventId, randomUUID()));
          records = records.replaceAll(digest(line), digest(plain));
          return plain;
        })
        .join("\n");
      assert.equal(Buffer.byteLength(after), Buffer.byteLength(before));
      if (after !== before) writeFileSync(path, after);
    }
    assert(hidden > 0, `No rollout row names ${eventId}`);
    if (records !== kept) writeFileSync(this.recordsPath, records);
    record(join(this.dir, "negative-controls.jsonl"), {
      at: Date.now(),
      control: "card-id-hidden",
      eventId,
      rows: hidden,
      files: rollouts.map(({ path }) => basename(path)),
    });
  }
  shown(words: string): ShownRow[] {
    return shownRows(this.rollouts(), words);
  }
  records(): Json[] {
    return hostRecords(present(this.recordsPath));
  }
  waitingItems(): string {
    const waiting = join(this.stateDir, "codex-inbox", encodeURIComponent(this.thread), "waiting");
    if (!existsSync(waiting)) return "";
    return readdirSync(waiting)
      .map((name) => present(join(waiting, name)))
      .join("\n");
  }
  events(): Json[] {
    return jsonl(present(join(this.proofDir, "events.jsonl"))).filter(
      (event) => event.binding.sessionId === this.id
    );
  }
  /** Refuses a schedule that needs a held or refused step, or the plugin's events, on a plugin that is built without them. */
  requireProofHook(): void {
    if (!this.install.head.namesProofVariable)
      throw new Refusal(
        "The packed plugin holds and refuses no step; apply the patch of its host in scripts/e2e/controls/host-records first"
      );
  }
  control(operation: string, action: "hold" | "unavailable" = "hold", eventId?: string): void {
    this.requireProofHook();
    const file = join(this.proofDir, "control.json");
    const tmp = `${file}.tmp`;
    writeFileSync(
      tmp,
      JSON.stringify({ operation, action, ...(eventId === undefined ? {} : { eventId }) }),
      { mode: 0o600 }
    );
    renameSync(tmp, file);
  }
  clearControl(): void {
    rmSync(join(this.proofDir, "control.json"), { force: true });
  }
  async queue(message: string): Promise<QueueExit> {
    const remote = this.remoteSocket ? ["--remote", `unix://${this.remoteSocket}`] : [];
    const child = Bun.spawn(
      [this.install.binary, "queue", ...remote, "--thread", this.thread, `--message=${message}`],
      {
        cwd: this.cwd,
        env: this.env(),
        stdin: "ignore",
        stdout: "pipe",
        stderr: "pipe",
        timeout: 60_000,
        killSignal: "SIGKILL",
      }
    );
    const [stdout, stderr] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);
    return { code: child.exitCode, signal: child.signalCode, stdout, stderr };
  }
  private matches(environment: readonly string[]): boolean {
    if (environment.includes(`HOST_RECORDS_CODEX_RUN=${this.run}`)) return true;
    return (
      [...this.group].every((host) => host === this) &&
      environment.includes(`CODEX_HOME=${this.codexHome}`)
    );
  }
  pluginProcesses(): ProcessInfo[] {
    return owned((environment) => this.matches(environment)).filter(
      ({ argv }) => argv[1]?.endsWith("envoy-channel.js") && argv.includes("--host")
    );
  }
  /** The Codex process that the plugin belongs to. */
  engine(): number {
    const plugin = this.pluginProcesses()[0];
    assert(plugin, "No plugin process names its Codex process");
    return plugin.parent;
  }
  async freezeEngine(): Promise<number> {
    const engine = this.engine();
    await freeze(engine);
    return engine;
  }
  /** What the plugin's servers of this Codex have on disk about roles and sessions, and their lines in Codex's own text logs. */
  pluginState(): Json {
    const below = (directory: string): string[] =>
      existsSync(directory)
        ? readdirSync(directory, { withFileTypes: true }).flatMap((entry) =>
            entry.isDirectory() ? below(join(directory, entry.name)) : entry.isFile() ? [join(directory, entry.name)] : []
          )
        : [];
    const files = below(this.stateDir).map((path) => path.slice(this.stateDir.length + 1));
    const logs = ["log", "logs"].flatMap((name) => below(join(this.codexHome, name)));
    return {
      at: Date.now(),
      files,
      told: Object.fromEntries(
        files
          .filter((name) => /(?:role|codex-sessions|codex-servers)/.test(name) && name.endsWith(".json"))
          .slice(0, 60)
          .map((name) => [name, present(join(this.stateDir, name)).slice(0, 1_000)])
      ),
      home: readdirSync(this.codexHome),
      logs: logs.map((path) => path.slice(this.codexHome.length + 1)),
      said: logs
        .flatMap((path) => present(path).split("\n"))
        .filter((line) => /envoy(?:-channel)?:/.test(line))
        .slice(-200)
        .map((line) => line.slice(0, 400)),
    };
  }
  async capture(label: string): Promise<void> {
    const target = join(this.dir, label);
    mkdirSync(target, { recursive: true, mode: 0o700 });
    if (this.active)
      writeFileSync(
        join(target, "screen.txt"),
        await this.screen().catch((error) => String(error)),
        { mode: 0o600 }
      );
    if (this.id !== "" && existsSync(this.recordsPath))
      copyFileSync(this.recordsPath, join(target, "records.jsonl"));
    const events = join(this.proofDir, "events.jsonl");
    if (existsSync(events)) copyFileSync(events, join(target, "events.jsonl"));
    writeFileSync(join(target, "plugin-state.json"), JSON.stringify(this.pluginState(), null, 2), { mode: 0o600 });
    for (const rollout of this.allRollouts())
      copyFileSync(rollout.path, join(target, basename(rollout.path)));
    record(join(this.dir, "captures.jsonl"), {
      at: Date.now(),
      label,
      thread: this.thread,
      mode: this.mode,
      rollouts: this.rollouts().map((rollout) => ({
        path: basename(rollout.path),
        size: rollout.size,
        base: rollout.base,
      })),
    });
  }
  async kill(): Promise<void> {
    await killOwned(
      (environment) => this.matches(environment),
      join(this.dir, "termination.jsonl")
    );
    await this.appServer?.exited;
    this.appServer = undefined;
    rmSync(this.tmux, { force: true });
    this.active = false;
    this.group.delete(this);
  }
  async dispose(): Promise<void> {
    if (this.active) await this.kill();
    if (this.ownRoot) {
      this.queues.stop();
      rmSync(this.root, { recursive: true, force: true });
    }
  }
}

export const marker = (name: string): string => `HOST-RECORDS-${name}-${randomUUID()}`;

export function dispatchDatabase(rig: Rig): NodeJS.ProcessEnv {
  assert(rig.dispatchDatabaseFile, "The stack names no scratch Dispatch database");
  const url = new URL(readFileSync(rig.dispatchDatabaseFile, "utf8").trim());
  return {
    PATH: process.env.PATH,
    PGHOST: url.hostname,
    PGPORT: url.port || "5432",
    PGUSER: decodeURIComponent(url.username),
    PGPASSWORD: decodeURIComponent(url.password),
    PGDATABASE: url.pathname.slice(1),
  };
}

export function deleteRecords(host: CodexHost): void {
  assert(!host.active, "The record file is deleted only while the host is down");
  rmSync(host.recordsPath);
}
