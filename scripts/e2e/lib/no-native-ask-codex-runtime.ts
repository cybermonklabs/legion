import { AsyncLocalStorage } from "node:async_hooks";
import {
  appendFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmdirSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { cp, mkdir, mkdtemp, rm } from "node:fs/promises";
import { basename, dirname, join } from "node:path";
import { stripVTControlCharacters } from "node:util";
import {
  type Budget,
  blocks,
  type Fields,
  fields,
  text,
  waitFor as waitForRuntime,
  within,
} from "./live-conversation-runtime";
import { type Control, compileControl } from "./no-native-ask-codex-control";
import { type HookAudit, nativeHookAbort, renderedHookAborts } from "./no-native-ask-codex-hooks";
import {
  liteModel,
  type ModelRead,
  modelFixture,
  shellLine,
  type Turn,
} from "./no-native-ask-codex-model";
import { managedCodexCommand } from "./no-native-ask-codex-overlay";
import { managedMount } from "./no-native-ask-codex-shards";
import { envValue, type Rig, requireCase, sessionEnv } from "./no-native-ask-common";

const caseContext = new AsyncLocalStorage<{ signal: AbortSignal; hookAudit?: HookAudit }>();

export function runCodexCase(
  name: string,
  run: () => Promise<string>,
  ms: number,
  hookAudit?: HookAudit
) {
  return within(name, ({ signal }) => caseContext.run({ signal, hookAudit }, run), ms);
}

export function waitFor<T>(
  what: string,
  read: (budget: Budget) => Promise<T | undefined>,
  ms: number
) {
  return waitForRuntime(what, read, ms, caseContext.getStore()?.signal);
}

export type WireRow = {
  route: "backend" | "terminal";
  direction: "client" | "server";
  sequence: number;
  connection: number;
  packet: Fields;
  forwarded: Fields;
};
export type CodexOptions = {
  dispatch?: boolean;
  signedOut?: boolean;
  model?: string;
  overlay?: boolean;
  trustHooks?: boolean;
  shareDefaultSqlite?: boolean;
  control?: Control;
  config?: string[];
  modify?: (row: WireRow) => Fields;
  pause?: (row: WireRow) => Promise<void> | undefined;
};
export type LaunchRecord = {
  pid: number;
  start: string;
  device: string;
  inode: string;
  marker: string;
  directory: string;
};

const socketPrefix = "ws+unix://";

async function tap(
  socket: string,
  target: string,
  nextConnection: () => number,
  record: (
    direction: WireRow["direction"],
    connection: number,
    packet: Fields
  ) => { data: Fields; barrier?: Promise<void> }
) {
  type Connection = { id: number; upstream: WebSocket };
  let connection = 0;
  let current: WebSocket | undefined;
  const server = Bun.serve<Connection>({
    unix: socket,
    async fetch(request, listener) {
      const upstream = await waitFor(
        `the native WebSocket at ${target}`,
        async ({ signal }) => {
          if (!existsSync(target)) return undefined;
          const { promise, resolve } = Promise.withResolvers<WebSocket | undefined>();
          const peer = new WebSocket(`${socketPrefix}${target}:/`);
          const abort = () => peer.close();
          signal.addEventListener("abort", abort, { once: true });
          peer.onopen = () => {
            signal.removeEventListener("abort", abort);
            resolve(peer);
          };
          peer.onclose = peer.onerror = () => {
            signal.removeEventListener("abort", abort);
            resolve(undefined);
          };
          return promise;
        },
        20_000
      );
      if (listener.upgrade(request, { data: { id: nextConnection(), upstream } })) return;
      upstream.close();
      return new Response(null, { status: 400 });
    },
    websocket: {
      open(client) {
        const { id, upstream } = client.data;
        connection = id;
        current = upstream;
        upstream.onmessage = ({ data }) => {
          const { data: packet } = record("server", id, fields(JSON.parse(String(data))));
          if (!text(packet.id).startsWith("proof:")) client.send(JSON.stringify(packet));
        };
        upstream.onclose = () => client.close();
        upstream.onerror = () => client.close();
      },
      async message(client, raw) {
        const { data, barrier } = record("client", client.data.id, fields(JSON.parse(String(raw))));
        if (barrier) await barrier;
        const { upstream } = client.data;
        if (upstream.readyState === WebSocket.OPEN) upstream.send(JSON.stringify(data));
      },
      close(client) {
        client.data.upstream?.close();
      },
    },
  });
  return {
    send(packet: Fields) {
      requireCase(current?.readyState === WebSocket.OPEN, `No active client for ${socket}`);
      current.send(JSON.stringify(record("client", connection, packet).data));
    },
    close: () => server.stop(true),
  };
}

type WireTap = Awaited<ReturnType<typeof tap>>;

type Pane = {
  requireAlive(): void;
  reviewStartup(rows?: string): boolean;
  requireCommandAccepted(): void;
  screen(): string;
  send(input: string): Promise<void>;
  key(key: string): void;
  close(): Promise<void>;
};

export async function codexRuntime(rig: Rig, label: string, options: CodexOptions = {}) {
  const evidence = join(rig.work, `codex-${label}`);
  await mkdir(evidence, { recursive: true });
  const directory = await mkdtemp(join(envValue("NO_NATIVE_ASK_CODEX_TMP"), "c"));
  const env: Record<string, string> = await sessionEnv(rig, directory, options.dispatch !== false);
  const cwd = join(directory, "cwd");
  const home = join(directory, "h");
  const shard = process.env.NO_NATIVE_ASK_CODEX_SHARD;
  const mounted = Boolean(shard && options.overlay);
  requireCase(
    !shard || (mounted ? shard === `codex-${label}` : shard === "unmanaged"),
    `Wrong Codex mount assignment for ${label} in ${shard}`
  );
  const managed = join(directory, "etc");
  const dispatch =
    options.control?.target === "launcher"
      ? join(directory, "bin/dispatch")
      : join(rig.work, "bin/dispatch");
  const wrapper = join(directory, "bin/codex");
  const codex = realpathSync(envValue("LEGION_TEST_CODEX"));
  const model = modelFixture(rig, evidence, dispatch);
  const wire: Record<"backend" | "terminal", WireRow[]> = { backend: [], terminal: [] };
  const taps = new Map<string, WireTap>();
  let terminalTap: WireTap | undefined;
  const panes: Pane[] = [];
  const planDrafts = new Set<string>();
  let servedPane: Pane | undefined;
  let daemon = false;
  const hookAudit = caseContext.getStore()?.hookAudit;
  const seenHookAborts = new Set<string>();
  function inspectHookConsole(
    source: "panes" | "execLogs",
    path: string,
    output: string,
    reads: readonly ModelRead[]
  ) {
    if (!hookAudit || !output.trim()) return;
    hookAudit[source].add(path);
    hookAudit.aborts.push(
      ...renderedHookAborts(
        output,
        reads.map(({ body }) => body)
      )
    );
  }
  let sequence = 0;
  const connections = { backend: 0, terminal: 0 };
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    idleTimeout: 0,
    async fetch(request) {
      if (new URL(request.url).pathname !== "/tap") return model.handle(request);
      const { route, socket, target } = fields(await request.json());
      requireCase(
        typeof socket === "string" &&
          typeof target === "string" &&
          socket.startsWith(`${directory}/`),
        "Invalid tap socket"
      );
      requireCase(route === "backend" || route === "terminal", "Unknown Codex wire");
      if (!taps.has(socket)) {
        if (route === "backend") {
          const launch = dirname(target);
          requireCase(
            dirname(launch) === directory &&
              basename(launch).startsWith("dispatch-codex-") &&
              basename(target) === "sock" &&
              socket === `${target}.tap`,
            "The backend tap must use a separate socket beside its native launcher socket"
          );
          if (options.shareDefaultSqlite) {
            const sqlite = join(launch, "sqlite");
            rmdirSync(sqlite);
            symlinkSync(home, sqlite, "dir");
          }
        }
        const observe = (direction: WireRow["direction"], connection: number, packet: Fields) => {
          const row: WireRow = {
            route,
            direction,
            connection,
            packet,
            sequence: ++sequence,
            forwarded: packet,
          };
          const forwarded = options.modify?.(row) ?? packet;
          wire[route].push({ ...row, forwarded });
          const wireFile = join(evidence, `${route}.wire.jsonl`);
          appendFileSync(wireFile, `${JSON.stringify({ ...row, forwarded })}\n`);
          if (hookAudit && route === "backend" && direction === "server") {
            hookAudit.wires.add(wireFile);
            const abort = nativeHookAbort(packet, seenHookAborts);
            if (abort) hookAudit.aborts.push(abort);
          }
          return { data: forwarded, barrier: options.pause?.(row) };
        };
        const recorder = await tap(socket, target, () => ++connections[route], observe);
        taps.set(socket, recorder);
        if (route === "terminal") terminalTap = recorder;
      }
      return new Response(null, { status: 204 });
    },
  });

  function run(argv: string[], patch: Record<string, string> = {}, allowance = false) {
    const out = Bun.spawnSync(argv, { cwd, env: { ...env, ...patch }, timeout: 25_000 });
    const stdout = out.stdout.toString();
    const stderr = out.stderr.toString();
    if (!allowance)
      requireCase(
        out.exitCode === 0,
        `${basename(argv[0] ?? "")} ${argv[1] ?? ""} exited ${out.exitCode}: ${stderr} ${stdout}`
      );
    return { status: out.exitCode, stdout, stderr };
  }
  function install(market: string) {
    const listing = fields(
      JSON.parse(readFileSync(join(market, ".agents/plugins/marketplace.json"), "utf8"))
    );
    requireCase(text(listing.name), "Codex fixture marketplace has no name");
    run([codex, "plugin", "marketplace", "add", market]);
    run([codex, "plugin", "add", `codex-envoy@${text(listing.name)}`]);
    return join(home, "plugins/data", `codex-envoy-${text(listing.name)}`);
  }
  function pane(
    name: string,
    argv: string[],
    paneOptions: { nested?: Pane; expectExit?: boolean } = {}
  ) {
    const socket = join(directory, `${name}.s`);
    const hosted = argv[0] === dispatch && argv[1] === "codex";
    const terminalLog = join(evidence, `${name}${hosted ? "" : ".untapped"}.tty`);
    const pipeStatus = join(evidence, `${name}.pipe-status`);
    const started = join(directory, `${name}.start`);
    const modelOffset = model.reads.length;
    const launcher =
      options.control?.target === "launcher" ? dispatch : join(rig.work, "cli/dispatch.js");
    const commandArgs = hosted
      ? [
          process.execPath,
          "--preload",
          join(import.meta.dir, "no-native-ask-codex-tap.ts"),
          launcher,
          ...argv.slice(1),
        ]
      : argv;
    const execution =
      options.overlay && !mounted
        ? managedCodexCommand(directory, managed, commandArgs)
        : commandArgs;
    let submitted: { slash: string; offset: number } | undefined;
    const tmux = ["tmux", "-S", socket, "-f", join(directory, "tmux.conf")];
    const command = [
      ...tmux,
      "new-session",
      "-d",
      "-s",
      "codex",
      "-x",
      "180",
      "-y",
      "50",
      "-c",
      cwd,
      `while [ ! -e ${shellLine([started])} ]; do sleep 0.02; done; exec ${shellLine(execution)}`,
    ];
    const execute = (args: string[], allowance = false) => run([...tmux, ...args], {}, allowance);
    const screen = () => execute(["capture-pane", "-p", "-t", "codex", "-S", "-100"], true).stdout;
    const visible = () => execute(["capture-pane", "-p", "-t", "codex"], true).stdout;
    const requireAlive = () => {
      const state = execute(
        ["display-message", "-p", "-t", "codex", "#{pane_dead}:#{pane_dead_status}"],
        true
      );
      if (state.status !== 0 || !state.stdout.startsWith("0:")) {
        const output = screen().trim();
        const explanation = output.includes(
          "the Codex app server's process could not be identified"
        )
          ? "The launcher refused to admit an app server it could not identify. "
          : "";
        throw new Error(
          `${name} Codex pane exited (${state.stdout.trim() || state.stderr.trim()}). ${explanation}${output} Terminal log: ${terminalLog}`
        );
      }
    };
    const key = (value: string) => {
      execute(["send-keys", "-t", "codex", value]);
    };
    const reviewStartup = (rows = visible()) => {
      const migration = rows.includes("Try new model") && rows.includes("Use existing model");
      const hooks =
        rows.includes("Hooks need review") && rows.includes("Continue without trusting");
      if (!migration && !hooks) return false;
      const selected = /^ *›\s*([123])\./mu.exec(rows)?.[1];
      if (selected && !rows.includes("Trusting hooks...")) {
        const choice = hooks && options.trustHooks === false ? "3" : "2";
        if (selected === choice) {
          writeFileSync(
            join(evidence, `${name}.${migration ? "model-migration" : "hook-review"}.txt`),
            rows
          );
          key("Enter");
        } else {
          key(Number(selected) < Number(choice) ? "Down" : "Up");
        }
      }
      return true;
    };
    const terminalOutput = () =>
      existsSync(terminalLog) ? readFileSync(terminalLog) : Buffer.alloc(0);
    const idle = (output: string) => {
      const state = output.split("\x1b]7501;state=").at(-1);
      return state?.startsWith("idle:app=codex") || state?.startsWith("done:app=codex");
    };
    const composer = (rows: string) =>
      rows
        .split("\n")
        .findLast((line) => line.trimStart().startsWith("›"))
        ?.trim();
    const emptyComposer = (row: string | undefined) => /^›(?:\s+Ask Codex.*)?\s*$/u.test(row ?? "");
    const foregroundMcpSettled = () => {
      const rows = wire.terminal;
      const request = rows.findLast(
        ({ direction, packet }) =>
          direction === "client" &&
          ["thread/start", "thread/resume", "thread/fork"].includes(text(packet.method)) &&
          !text(packet.id).startsWith("proof:") &&
          fields(packet.params).ephemeral !== true
      );
      if (!request) return false;
      const reply = rows.find(
        ({ direction, connection, packet }) =>
          direction === "server" &&
          connection === request.connection &&
          packet.method === undefined &&
          packet.id === request.packet.id
      );
      const thread = text(fields(fields(reply?.packet.result).thread).id);
      if (!thread) return false;
      const startup = new Map<string, string>();
      for (const { direction, connection, packet } of rows) {
        if (
          direction !== "server" ||
          connection !== request.connection ||
          packet.method !== "mcpServer/startupStatus/updated"
        )
          continue;
        const params = fields(packet.params);
        if (params.threadId === thread)
          startup.set(JSON.stringify([params.name, params.environmentId]), text(params.status));
      }
      return (
        startup.size > 0 &&
        [...startup.values()].every((state) => ["ready", "failed", "cancelled"].includes(state))
      );
    };
    const ready = () =>
      waitFor<true>(
        `${name} Codex composer`,
        async () => {
          requireAlive();
          const rows = visible();
          if (reviewStartup(rows)) return undefined;
          if (emptyComposer(composer(rows)) && idle(terminalOutput().toString("utf8"))) return true;
          return undefined;
        },
        30_000
      );
    const paste = (input: string) => {
      execute(["set-buffer", "-b", "codex-proof", "--", input]);
      execute(["paste-buffer", "-d", "-p", "-b", "codex-proof", "-t", "codex"]);
    };
    const requireCommandAccepted = () => {
      if (!submitted) return;
      const output = terminalOutput().subarray(submitted.offset).toString("utf8");
      requireCase(
        !output.includes(`'/${submitted.slash}' is disabled while a task is in progress.`),
        `${name} Codex rejected the single /${submitted.slash} submission.\n${screen().trim()}`
      );
    };
    const send = async (input: string) => {
      const slash = /^\/(plan|new|resume|fork|exit)(?:\s|$)/u.exec(input)?.[1];
      const shell = input.startsWith("!");
      let pasted = false;
      await waitFor(
        `${name} Codex composer to accept the draft`,
        async () => {
          requireAlive();
          requireCommandAccepted();
          const rows = visible();
          if (
            reviewStartup(rows) ||
            (hosted && !foregroundMcpSettled()) ||
            !idle(terminalOutput().toString("utf8"))
          )
            return undefined;
          if (!pasted) {
            if (!emptyComposer(composer(rows))) return undefined;
            if (shell) key("!");
            paste(shell ? input.slice(1) : input);
            pasted = true;
            if (slash) return undefined;
          } else if (composer(rows) !== `› ${input}`) {
            return undefined;
          }
          submitted = slash ? { slash, offset: terminalOutput().length } : undefined;
          if (slash === "plan")
            requireCase(!planDrafts.has(input), `Codex Plan draft already submitted: ${input}`);
          key("Enter");
          if (slash === "plan") planDrafts.add(input);
          return true;
        },
        30_000
      );
    };
    const pane: Pane = {
      requireAlive,
      reviewStartup,
      requireCommandAccepted,
      screen,
      send,
      key,
      async close() {
        try {
          const output = hosted
            ? screen()
            : execute(["capture-pane", "-p", "-t", "codex", "-S", "-"], true).stdout;
          writeFileSync(join(evidence, `${name}.screen.txt`), output);
          if (hosted || !hookAudit) return;
          const { status, stdout } = execute(
            ["display-message", "-p", "-t", "codex", "#{pane_dead}:#{pane_tty}"],
            true
          );
          const tty = /^0:(\/dev\/pts\/\d+)$/u.exec(stdout.trim())?.[1];
          if (status === 0 && tty) {
            const marker = `\x1b]1337;CodexProof=${crypto.randomUUID()}\x07`;
            writeFileSync(tty, marker, { flag: "a" });
            await waitFor(
              `the ${name} pane transcript to reach its end marker`,
              async () => terminalOutput().includes(marker) || undefined,
              5_000
            );
          }
          execute(["pipe-pane", "-t", "codex"], true);
          await waitFor(
            `the ${name} pane transcript to drain`,
            async () => {
              if (!existsSync(pipeStatus)) return undefined;
              const result = readFileSync(pipeStatus, "utf8");
              if (!result.endsWith("\n")) return undefined;
              requireCase(
                result === "0\n",
                `The ${name} pane transcript recorder exited with status ${JSON.stringify(result.trim())}`
              );
              return true;
            },
            5_000
          );
          const transcript = terminalOutput().toString();
          requireCase(
            stripVTControlCharacters(transcript).trim(),
            `The ${name} pane transcript was empty`
          );
          inspectHookConsole("panes", terminalLog, transcript, model.reads.slice(modelOffset));
        } finally {
          execute(["kill-session", "-t", "codex"], true);
        }
      },
    };
    panes.push(pane);
    const start = async () => {
      if (paneOptions.nested) await paneOptions.nested.send(`!${shellLine(command)}`);
      else run(command);
      await waitFor(`${name} tmux socket`, async () => existsSync(socket) || undefined, 25_000);
      execute([
        "pipe-pane",
        "-o",
        "-t",
        "codex",
        `cat >> ${shellLine([terminalLog])}; echo "$?" > ${shellLine([pipeStatus])}`,
      ]);
      writeFileSync(started, "");
      if (hosted) servedPane = pane;
      if (!paneOptions.expectExit) await ready();
      return pane;
    };
    return start();
  }
  function findReply(method: string, start = 0, route: "terminal" | "backend" = "terminal") {
    const rows = wire[route].slice(start);
    const request = rows.find(
      (row) =>
        row.direction === "client" &&
        row.packet.method === method &&
        fields(row.packet.params).ephemeral !== true
    );
    if (!request || request.packet.id === undefined) return undefined;
    const reply = rows.find(
      (row) =>
        row.direction === "server" &&
        row.connection === request.connection &&
        row.packet.id === request.packet.id &&
        row.packet.method === undefined
    );
    return reply ? { request, reply } : undefined;
  }
  async function thread(method: string, start = 0) {
    const pair = await waitFor(
      `${method} reply on the terminal socket`,
      async () => {
        const pair = findReply(method, start);
        if (!pair) {
          servedPane?.requireAlive();
          servedPane?.reviewStartup();
          servedPane?.requireCommandAccepted();
        }
        return pair;
      },
      30_000
    );
    const id = text(fields(fields(pair.reply.packet.result).thread).id);
    requireCase(
      id,
      `${method} did not return a thread: ${JSON.stringify(pair.reply.packet.error)}`
    );
    return id;
  }
  function turnThread(prompt: string) {
    const turns = wire.terminal.filter(
      ({ direction, packet }) =>
        direction === "client" &&
        packet.method === "turn/start" &&
        blocks(fields(packet.params).input).some(
          (item) => item.type === "text" && item.text === prompt
        )
    );
    const thread = text(fields(turns[0]?.packet.params).threadId);
    requireCase(
      turns.length === 1 && thread,
      `Expected one terminal turn/start for ${prompt}, got ${turns.length}`
    );
    return thread;
  }
  async function rpc(method: string, params: Fields = {}) {
    const id = `proof:${crypto.randomUUID()}`;
    requireCase(terminalTap, "The terminal has not attached through the wire recorder");
    terminalTap.send({ id, method, params });
    const row = await waitFor(
      `${method} host reply`,
      async () => {
        servedPane?.requireAlive();
        return wire.terminal.find(
          ({ packet, direction }) => direction === "server" && packet.id === id
        );
      },
      25_000
    );
    return row.packet;
  }
  async function trust() {
    const declared = async () =>
      blocks(fields((await rpc("hooks/list", { cwds: [cwd] })).result).data)
        .flatMap((root) => blocks(root.hooks))
        .filter((hook) => text(hook.pluginId).includes("codex-envoy"));
    const hooks = await declared();
    requireCase(
      hooks.length && hooks.every((hook) => hook.key && hook.currentHash),
      "No installed codex-envoy hooks with hashes"
    );
    const reply = await rpc("config/batchWrite", {
      edits: hooks.map((hook) => ({
        keyPath: `hooks.state.${JSON.stringify(hook.key)}.trusted_hash`,
        value: hook.currentHash,
        mergeStrategy: "upsert",
      })),
    });
    requireCase(
      reply.error === undefined &&
        (await declared()).every((hook) => hook.trustStatus === "trusted"),
      "Codex did not trust the listed plugin hooks"
    );
    writeFileSync(join(evidence, "trusted-hooks.json"), JSON.stringify(await declared()));
  }
  async function play(pane: Pane, turn: Turn, plan = true, shown = false) {
    await pane.send(`${plan ? "/plan " : ""}${turn.prompt}`);
    try {
      if (shown) {
        await waitFor(
          `${turn.prompt} native question on terminal`,
          async () => {
            pane.requireAlive();
            const rows = pane.screen();
            requireCase(
              !rows.includes(turn.finish),
              `${turn.prompt} finished before the native question appeared`
            );
            pane.requireCommandAccepted();
            if (rows.includes(turn.question)) return true;
          },
          25_000
        );
        writeFileSync(join(evidence, `${turn.finish.trim()}.question.txt`), pane.screen());
        if (turn.native === "request_user_input") pane.key("Enter");
      }
      await waitFor(
        `${turn.prompt} completed in tmux`,
        async () => {
          pane.requireAlive();
          pane.requireCommandAccepted();
          if (pane.screen().includes(turn.finish)) return true;
        },
        40_000
      );
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error);
      throw new Error(`${message}\n${pane.screen().trim()}`, { cause: error });
    }
    requireCase(
      shown || !pane.screen().includes(turn.question),
      `${turn.prompt}: unexpected terminal question state`
    );
  }
  function record() {
    const launches = join(env.HOME, ".local/state/claude-envoy/codex/launches");
    const files = readdirSync(launches).filter((name) => name.endsWith(".json"));
    requireCase(
      files.length === 1 && files[0],
      `Expected one Codex launch record in ${launches}, got ${files.length}`
    );
    const launch = JSON.parse(readFileSync(join(launches, files[0]), "utf8")) as LaunchRecord;
    writeFileSync(join(evidence, "launch.json"), JSON.stringify(launch));
    return launch;
  }
  function mark(thread: string, launch = record()) {
    const file = join(launch.directory, thread);
    return existsSync(file) ? readFileSync(file, "utf8") : undefined;
  }
  function rollout(thread: string) {
    const sessions = join(home, "sessions");
    const rows = existsSync(sessions)
      ? readdirSync(sessions, { recursive: true, encoding: "utf8" }).filter((path) =>
          path.endsWith(`-${thread}.jsonl`)
        )
      : [];
    requireCase(rows.length <= 1, `Multiple rollouts for ${thread}`);
    return rows[0] ? readFileSync(join(sessions, rows[0]), "utf8") : "";
  }
  function shared() {
    run([codex, "app-server", "daemon", "start"]);
    daemon = true;
  }
  async function close() {
    const failures: unknown[] = [];
    for (const pane of panes.toReversed()) {
      try {
        await pane.close();
      } catch (error) {
        failures.push(error);
      }
    }
    if (daemon) run([codex, "app-server", "daemon", "stop"], {}, true);
    await Promise.all([...taps.values()].map((item) => item.close()));
    await server.stop(true);
    await rm(directory, { recursive: true, force: true });
    if (failures.length) throw failures[0];
  }
  try {
    if (mounted) symlinkSync(managedMount, managed, "dir");
    else mkdirSync(managed);
    mkdirSync(dirname(wrapper));
    writeFileSync(join(directory, "tmux.conf"), "set -g remain-on-exit on\n");
    mkdirSync(join(home, "app-server-daemon"), { recursive: true });
    env.SHELL = "/bin/bash";
    env.PATH = `${dirname(wrapper)}:${dirname(dispatch)}:${env.PATH}`;
    env.CODEX_HOME = home;
    env.XDG_RUNTIME_DIR = directory;
    env.CODEX_PROOF_CAPTURE = `${server.url.origin}/tap`;
    env.CODEX_PROOF_BACKEND_LOG = join(evidence, "backend.stderr");
    if (label === "resume") env.CODEX_PROOF_SOCKET_TRACE = join(evidence, "launch-socket.jsonl");
    writeFileSync(
      wrapper,
      `#!/bin/bash
set -eu
codex=${shellLine([codex])}
capture() {
  local route=$1 socket=$2 peer=$3
  curl -fsS -H 'Content-Type: application/json' --data "{\\"route\\":\\"$route\\",\\"socket\\":\\"$socket\\",\\"target\\":\\"$peer\\"}" "$CODEX_PROOF_CAPTURE"
}
if [[ \${1:-} == --remote && \${2:-} == unix://*/relay.sock ]]; then
  target=\${2#unix://}
  capture terminal "$target.tap" "$target"
  shift 2
  exec "$codex" --remote "unix://$target.tap" "$@"
fi
if (( $# >= 3 )) && [[ \${*: -3: 2} == 'app-server --listen' && \${!#} == unix://*/sock ]]; then
  endpoint=\${!#}
  target=\${endpoint#unix://}
  capture backend "$target.tap" "$target"
  exec "$codex" "$@" 2>>"$CODEX_PROOF_BACKEND_LOG"
fi
exec "$codex" "$@"
`,
      { mode: 0o700 }
    );
    writeFileSync(
      join(home, "app-server-daemon/settings.json"),
      '{"updater":{"autoUpdateEnabled":false}}\n'
    );
    if (!options.signedOut)
      writeFileSync(join(home, "auth.json"), '{"OPENAI_API_KEY":"synthetic-local-only"}\n', {
        mode: 0o600,
      });
    writeFileSync(
      join(home, "config.toml"),
      [
        `model = ${JSON.stringify(options.model ?? liteModel)}`,
        'model_provider = "fixture"',
        'approval_policy = "never"',
        'sandbox_mode = "danger-full-access"',
        "check_for_update_on_startup = false",
        ...(options.config ?? []),
        "[analytics]",
        "enabled = false",
        "[model_providers.fixture]",
        'name = "Local Responses fixture"',
        `base_url = ${JSON.stringify(`${server.url.origin}/v1`)}`,
        'wire_api = "responses"',
        ...(options.signedOut ? [] : ['experimental_bearer_token = "synthetic-local-only"']),
        "requires_openai_auth = false",
        `[projects.${JSON.stringify(cwd)}]`,
        'trust_level = "trusted"',
        "",
      ].join("\n"),
      { mode: 0o600 }
    );
    const market = join(directory, "market");
    await cp(join(rig.work, "codex-market"), market, { recursive: true });
    const dist = join(market, "plugins/codex-envoy/dist");
    const control = options.control;
    if (control) {
      const bundle = {
        launcher: dispatch,
        channel: join(dist, "envoy-channel.js"),
        "session-hook": join(dist, "codex-hook.js"),
        "tool-hook": join(dist, "codex-tool-hook.js"),
      }[control.target];
      await compileControl(rig, control, bundle);
    }
    for (const [name, witness] of [
      ["dispatch", "mcp-dispatch"],
      ["codex-hook", "hook-runs"],
    ]) {
      const bundle = join(dist, `${name}.js`);
      writeFileSync(
        bundle,
        `import { appendFileSync as proofRecord } from "node:fs";\nproofRecord(${JSON.stringify(join(evidence, `${witness}.jsonl`))}, JSON.stringify({ pid: process.pid, ppid: process.ppid, args: ${name === "dispatch" ? "[]" : "process.argv.slice(2)"} }) + "\\n");\n${readFileSync(bundle, "utf8").replace(/^#![^\n]*\n/u, "")}`
      );
    }
    const pluginData = install(market);
    return {
      evidence,
      planDrafts,
      env,
      cwd,
      home,
      managed,
      codex,
      dispatch,
      market,
      pluginData,
      model,
      pane,
      wire,
      thread,
      rpc,
      trust,
      play,
      record,
      mark,
      rollout,
      inspectHookConsole,
      shared,
      turnThread,
      close,
      run,
    };
  } catch (error) {
    await close();
    throw error;
  }
}

export async function updateMarketplace(source: string, target: string) {
  await cp(source, target, { recursive: true });
  const manifest = join(target, "plugins/codex-envoy/.codex-plugin/plugin.json");
  const metadata = fields(JSON.parse(readFileSync(manifest, "utf8")));
  const previous = text(metadata.version);
  requireCase(/^\d+\.\d+\.\d+(?:[-+].*)?$/u.test(previous), `Invalid plugin version ${previous}`);
  const [major, minor, patch] = previous.split(/[.+-]/u);
  const version = `${major}.${minor}.${Number(patch) + 1}`;
  metadata.version = version;
  writeFileSync(manifest, JSON.stringify(metadata));
  const hooks = join(target, "plugins/codex-envoy/hooks/hooks.json");
  const contents = fields(JSON.parse(readFileSync(hooks, "utf8")));
  const entries = blocks(fields(contents.hooks).SessionStart);
  requireCase(
    entries.length && entries.every((entry) => blocks(entry.hooks).length),
    "Fixture plugin has no SessionStart command hook"
  );
  for (const entry of entries)
    for (const hook of blocks(entry.hooks)) hook.command = `${text(hook.command)} `;
  writeFileSync(hooks, JSON.stringify(contents));
  return { previous, version };
}
