import { type ChildProcess, spawn, spawnSync } from "node:child_process";
import { createHash, randomUUID } from "node:crypto";
import {
  appendFileSync,
  chmodSync,
  closeSync,
  existsSync,
  fstatSync,
  openSync,
  readSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  writeFileSync,
} from "node:fs";
import { createServer, connect as netConnect } from "node:net";
import { createRequire } from "node:module";
import { dirname, join } from "node:path";
import type { Readable } from "node:stream";
import { jetstreamManager } from "@nats-io/jetstream";
import { connect, type NatsConnection } from "@nats-io/transport-node";
import type { Browser, BrowserType, Page } from "@playwright/test";
import { Services } from "./session-settings-services";

interface Rig {
  work: string;
  evidence: string;
  chromium: string;
  dispatchUrl: string;
  envoyUrl: string;
  natsUrl: string;
  envoyTokenFile: string;
  dispatchTokenFile: string;
  legion: string;
  bun: string;
  tmux: string;
  claude: string;
  claudePin: string;
  plugins: Record<string, string>;
  daemonDsns: Record<string, string>;
  omp: string;
  hostBin: string;
  versions: string[];
  only: string;
  piPlugins: string[];
  brokerEnv: Record<string, string>;
  ompNatives: string;
  steps?: string[];
}

type Json = any;

const sleep = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms));
const q = (value: string) => `'${value.replaceAll("'", `'\\''`)}'`;
const sha256 = (path: string) => createHash("sha256").update(readFileSync(path)).digest("hex");
const iso = (ms: number) => new Date(ms).toISOString();

function readLines(stream: Readable, onLine: (text: string, newline: string) => void) {
  let pending = "";
  stream.setEncoding("utf8");
  stream.on("data", (chunk: string) => {
    pending += chunk;
    for (let end = pending.indexOf("\n"); end !== -1; end = pending.indexOf("\n")) {
      const line = pending.slice(0, end);
      pending = pending.slice(end + 1);
      onLine(line, "\n");
    }
  });
  stream.on("end", () => {
    if (pending !== "") onLine(pending, "");
  });
}

function traceRecord(path: string, channel: string, line: string, pid?: number) {
  appendFileSync(path, `${JSON.stringify({ ms: Date.now(), channel, pid, line })}\n`);
}

async function tap() {
  const [trace, native, ...args] = process.argv.slice(3);
  traceRecord(
    trace,
    "tap",
    JSON.stringify({
      inbox: process.env.LEGION_CLAUDE_INBOX ?? null,
      bootTokenFile: process.env.LEGION_BOOT_TOKEN_FILE ?? null,
      daemonUrl: process.env.LEGION_DAEMON_URL ?? null,
      argv: [native, ...args],
    })
  );
  const env = { ...process.env };
  const inbox = process.env.LEGION_CLAUDE_INBOX;
  if (process.env.OLD73_TURNS === "idle" && inbox) {
    const path = join(process.env.TMPDIR ?? "/tmp", `inbox-filter-${process.pid}.sock`);
    const filter = inboxFilter(inbox, path, trace);
    await new Promise<void>((resolve) => filter.listen(path, resolve));
    filter.unref();
    env.LEGION_CLAUDE_INBOX = path;
    if (process.env.LEGION_CLAUDE_INBOX_STOP === inbox) env.LEGION_CLAUDE_INBOX_STOP = path;
  }
  traceRecord(
    trace,
    "tap",
    JSON.stringify({
      turnsFilter: env.LEGION_CLAUDE_INBOX !== inbox ? env.LEGION_CLAUDE_INBOX : null,
      stopSocket: process.env.LEGION_CLAUDE_INBOX_STOP ?? null,
      stopSocketGiven: env.LEGION_CLAUDE_INBOX_STOP ?? null,
      turnsEnv: process.env.OLD73_TURNS ?? null,
    })
  );
  const child = spawn(native, args, { env, stdio: ["pipe", "pipe", "pipe"] });
  traceRecord(trace, "tap", JSON.stringify({ nativePid: child.pid }));
  readLines(child.stdout, (line, newline) => {
    traceRecord(trace, "claude.out", line, child.pid);
    if (!process.stdout.write(line + newline)) child.stdout.pause();
  });
  process.stdout.on("drain", () => child.stdout.resume());
  readLines(child.stderr, (line, newline) => {
    traceRecord(trace, "claude.err", line, child.pid);
    process.stderr.write(line + newline);
  });
  readLines(process.stdin, (line, newline) => {
    traceRecord(trace, "claude.in", line, child.pid);
    if (!child.stdin.write(line + newline)) process.stdin.pause();
  });
  child.stdin.on("drain", () => process.stdin.resume());
  child.stdin.on("error", (error: NodeJS.ErrnoException) => {
    if (error.code !== "EPIPE") throw error;
  });
  process.stdin.on("end", () => child.stdin.end());
  for (const signal of ["SIGINT", "SIGTERM", "SIGHUP"] as const) {
    process.on(signal, () => child.kill(signal));
  }
  const { promise, resolve } = Promise.withResolvers<void>();
  child.once("close", (code, signal) => {
    traceRecord(trace, "tap", JSON.stringify({ exit: code, signal }));
    process.exitCode = code ?? 1;
    process.stdin.destroy();
    resolve();
  });
  await promise;
}

function inboxFilter(real: string, path: string, trace: string) {
  return createServer((client) => {
    const bridge = netConnect(real);
    const watches = new Set<string>();
    readLines(client, (line, newline) => {
      try {
        const value = JSON.parse(line);
        if (value?.kind === "turns" && typeof value.id === "string") {
          watches.add(value.id);
          traceRecord(trace, "inbox-watch", JSON.stringify({ watch: value.id }));
        }
      } catch {}
      bridge.write(line + newline);
    });
    readLines(bridge, (line, newline) => {
      let out = line;
      try {
        const value = JSON.parse(line);
        if (watches.has(value?.id) && value.running === true) {
          out = JSON.stringify({ id: value.id, running: false });
          traceRecord(trace, "inbox-filter", JSON.stringify({ rewrote: line }));
        }
      } catch {}
      client.write(out + newline);
    });
    const end = () => {
      client.destroy();
      bridge.destroy();
    };
    for (const socket of [client, bridge]) {
      socket.on("close", end);
      socket.on("error", end);
    }
  });
}

function textOf(content: Json): string {
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return "";
  return content
    .map((part: Json) =>
      part?.type === "text"
        ? part.text
        : part?.type === "tool_result"
          ? textOf(part.content)
          : ""
    )
    .join("\n");
}

class Model {
  readonly url: string;
  readonly shells = new Map<string, number[]>();
  readonly held = new Map<string, PromiseWithResolvers<void>>();
  readonly server;
  constructor(readonly file: string) {
    this.server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      idleTimeout: 0,
      fetch: async (request) => {
        const { pathname } = new URL(request.url);
        const shell = /^\/shell\/([0-9a-f-]{36})$/.exec(pathname)?.[1];
        if (shell !== undefined) {
          const runs = this.shells.get(shell) ?? [];
          runs.push(Date.now());
          this.shells.set(shell, runs);
          this.log({ kind: "shell-start", mark: shell });
          await this.held.get(shell)?.promise;
          this.log({ kind: "shell-end", mark: shell });
          return new Response(`SHELL-RAN ${shell}\n`);
        }
        if (request.method !== "POST") return new Response("no", { status: 404 });
        if (pathname.endsWith("/count_tokens")) return Response.json({ input_tokens: 10 });
        if (!pathname.endsWith("/messages")) return new Response("no", { status: 404 });
        const input = (await request.json()) as Json;
        const messages: Json[] = input.messages ?? [];
        const isToolResult = (message: Json) =>
          Array.isArray(message?.content) &&
          message.content.some((part: Json) => part?.type === "tool_result");
        const last = messages.at(-1);
        const prompt = [...messages]
          .reverse()
          .find((message: Json) => message.role === "user" && !isToolResult(message));
        const asked = textOf(prompt?.content);
        const tools: Json[] = input.tools ?? [];
        const bash = tools.find((tool: Json) => tool.name === "Bash");
        const busy = /BUSY:([0-9a-f-]{36})/.exec(asked)?.[1];
        const result = isToolResult(last);
        const callShell = busy !== undefined && bash !== undefined && !result;
        const tokens = [...asked.matchAll(/(?:TOKEN|FRAME):([A-Za-z0-9._-]+)/g)].map((m) => m[1]);
        const reply = callShell
          ? undefined
          : busy !== undefined && result
            ? `BUSY-DONE ${busy}`
            : tokens.length > 0
              ? `ACK ${tokens.join(" ")}`
              : "ACK";
        this.log({
          kind: "request",
          model: input.model,
          stream: input.stream === true,
          tools: tools.length,
          asked: asked.slice(-400),
          toolResult: result,
          decision: callShell ? `shell ${busy}` : reply,
        });
        const message = {
          id: `msg_${randomUUID()}`,
          type: "message",
          role: "assistant",
          model: input.model,
          stop_sequence: null,
          usage: { input_tokens: 10, output_tokens: 5 },
        };
        const block = callShell
          ? {
              type: "tool_use",
              id: `toolu_${randomUUID()}`,
              name: bash.name,
              input: {
                command: `curl -fsS ${this.url}/shell/${busy}`,
                description: "The busy turn's call",
                timeout: 600000,
              },
            }
          : { type: "text", text: reply };
        const stop = callShell ? "tool_use" : "end_turn";
        if (input.stream !== true) {
          return Response.json({ ...message, content: [block], stop_reason: stop });
        }
        const encoder = new TextEncoder();
        const stream = new ReadableStream<Uint8Array>({
          start: (controller) => {
            const emit = (event: Json) =>
              controller.enqueue(
                encoder.encode(`event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`)
              );
            emit({ type: "message_start", message: { ...message, content: [], stop_reason: null } });
            emit({
              type: "content_block_start",
              index: 0,
              content_block: callShell ? { ...block, input: {} } : { type: "text", text: "" },
            });
            emit({
              type: "content_block_delta",
              index: 0,
              delta: callShell
                ? { type: "input_json_delta", partial_json: JSON.stringify((block as Json).input) }
                : { type: "text_delta", text: reply },
            });
            emit({ type: "content_block_stop", index: 0 });
            emit({
              type: "message_delta",
              delta: { stop_reason: stop, stop_sequence: null },
              usage: { output_tokens: 5 },
            });
            emit({ type: "message_stop" });
            controller.close();
          },
        });
        return new Response(stream, { headers: { "content-type": "text/event-stream" } });
      },
    });
    this.url = `http://127.0.0.1:${this.server.port}`;
  }
  log(value: object) {
    appendFileSync(this.file, `${JSON.stringify({ at: Date.now(), ...value })}\n`);
  }
  hold(mark: string) {
    this.held.set(mark, Promise.withResolvers<void>());
  }
  release(mark: string) {
    this.held.get(mark)?.resolve();
  }
  started(mark: string): number | undefined {
    return this.shells.get(mark)?.[0];
  }
}

function allPids(): number[] {
  return readdirSync("/proc")
    .filter((name) => /^\d+$/.test(name))
    .map(Number);
}
function ppidOf(pid: number): number | undefined {
  try {
    const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
    return Number(stat.slice(stat.lastIndexOf(")") + 2).split(" ")[1]);
  } catch {
    return undefined;
  }
}
function argvOf(pid: number): string[] {
  try {
    return readFileSync(`/proc/${pid}/cmdline`, "utf8").split("\0").filter(Boolean);
  } catch {
    return [];
  }
}
function exeOf(pid: number): string {
  try {
    return readlinkSync(`/proc/${pid}/exe`);
  } catch {
    return "";
  }
}
function environOf(pid: number): Record<string, string> {
  try {
    return Object.fromEntries(
      readFileSync(`/proc/${pid}/environ`, "utf8")
        .split("\0")
        .filter(Boolean)
        .map((entry) => [entry.slice(0, entry.indexOf("=")), entry.slice(entry.indexOf("=") + 1)])
    );
  } catch {
    return {};
  }
}
function descendants(root: number): number[] {
  if (root <= 1) return [];
  const parents = new Map<number, number[]>();
  for (const pid of allPids()) {
    const ppid = ppidOf(pid);
    if (ppid === undefined) continue;
    parents.set(ppid, [...(parents.get(ppid) ?? []), pid]);
  }
  const found: number[] = [];
  const walk = (pid: number) => {
    for (const child of parents.get(pid) ?? []) {
      found.push(child);
      walk(child);
    }
  };
  walk(root);
  return found;
}
function ancestors(pid: number, depth = 4): number[] {
  const chain: number[] = [];
  let current: number | undefined = pid;
  for (let i = 0; i < depth && current !== undefined && current > 1; i++) {
    current = ppidOf(current);
    if (current !== undefined) chain.push(current);
  }
  return chain;
}
function describe(pid: number): Json {
  return {
    pid,
    ppid: ppidOf(pid),
    exe: exeOf(pid),
    argv: argvOf(pid).map((arg) => (arg.length > 160 ? `${arg.slice(0, 160)}…` : arg)),
  };
}

const ENV_SHOWN = [
  "LEGION_CLAUDE_INBOX",
  "LEGION_CLAUDE_INBOX_STOP",
  "LEGION_BOOT_TOKEN_FILE",
  "LEGION_DAEMON_URL",
  "LEGION_ROLE",
  "LEGION_ISSUE",
  "LEGION_GENERATION",
  "DISPATCH_URL",
  "DISPATCH_TOKEN_FILE",
  "ENVOY_URL",
  "ENVOY_NATS_URL",
  "CLAUDE_CONFIG_DIR",
  "CLAUDE_PLUGIN_DATA",
];

function pluginProof(root: number): Json {
  const found = descendants(root)
    .map((pid) => ({ pid, argv: argvOf(pid) }))
    .filter(({ argv }) => argv.some((arg) => arg.endsWith("/dist/envoy-channel.js")));
  return found.map(({ pid, argv }) => {
    const file = argv.find((arg) => arg.endsWith("/dist/envoy-channel.js")) as string;
    const pkgFile = join(dirname(dirname(file)), "package.json");
    const pkg = JSON.parse(readFileSync(pkgFile, "utf8"));
    const env = environOf(pid);
    return {
      pid,
      exe: exeOf(pid),
      file,
      fileSha256: sha256(file),
      packageJson: pkgFile,
      name: pkg.name,
      version: pkg.version,
      daemonApiVersion: pkg.legion?.daemonApiVersion ?? null,
      env: Object.fromEntries(ENV_SHOWN.map((name) => [name, env[name] ?? null])),
    };
  });
}

function freePort(): Promise<number> {
  const { promise, resolve, reject } = Promise.withResolvers<number>();
  const server = createServer();
  server.once("error", reject);
  server.listen(0, "127.0.0.1", () => {
    const address = server.address();
    const port = typeof address === "object" && address ? address.port : 0;
    server.close(() => resolve(port));
  });
  return promise;
}

const rig: Rig = process.argv[2] === "run" ? JSON.parse(readFileSync(process.argv[3], "utf8")) : ({} as Rig);
const E = rig.evidence;
const parts = new Set(String(rig.only ?? "").split(/[ ,]+/).filter(Boolean));
const steps = new Set(rig.steps ?? ["a", "b", "resume"]);
const results: Json = { startedAt: 0, versions: {}, daemon: {} };
const note = (text: string) => process.stdout.write(`[${new Date().toISOString()}] ${text}\n`);
const rec = (file: string, value: object) =>
  appendFileSync(join(E, file), `${JSON.stringify({ at: Date.now(), ...value })}\n`);
const save = () => writeFileSync(join(E, "results.json"), JSON.stringify(results, null, 2));

async function until<T>(
  what: string,
  limitMs: number,
  probe: () => Promise<T | undefined> | T | undefined,
  everyMs = 250
): Promise<T> {
  const deadline = Date.now() + limitMs;
  for (;;) {
    const value = await probe();
    if (value !== undefined) return value;
    if (Date.now() > deadline) throw new Error(`timed out after ${limitMs / 1000}s waiting for ${what}`);
    await sleep(everyMs);
  }
}

async function step(out: Json, name: string, body: () => Promise<Json>): Promise<boolean> {
  const began = Date.now();
  note(`== ${name}`);
  try {
    out[name] = { began, ...(await body()) };
    out[name].ok = true;
    note(`ok ${name} (${Math.round((Date.now() - began) / 1000)}s)`);
    return true;
  } catch (error) {
    out[name] = {
      ...(out[name] ?? {}),
      ...((error as Json)?.partial ?? {}),
      began,
      ok: false,
      error: String(error),
      stack: (error as Error)?.stack?.split("\n").slice(0, 6),
    };
    note(`FAIL ${name}: ${String(error)}`);
    return false;
  } finally {
    out[name].ended = Date.now();
    save();
  }
}

function traceRows(trace: string): Json[] {
  if (!existsSync(trace)) return [];
  return readFileSync(trace, "utf8")
    .split("\n")
    .filter(Boolean)
    .map((line) => {
      try {
        return JSON.parse(line);
      } catch {
        return undefined;
      }
    })
    .filter(Boolean);
}
function takes(trace: string, token: string): { ms: number; line: string }[] {
  return traceRows(trace)
    .filter((row) => row.channel === "claude.in" && String(row.line).includes(token))
    .map((row) => ({ ms: row.ms, line: String(row.line).slice(0, 600) }));
}
function replays(trace: string, token: string): number[] {
  return traceRows(trace)
    .filter((row) => {
      if (row.channel !== "claude.out" || !String(row.line).includes(token)) return false;
      try {
        return JSON.parse(row.line).type === "user";
      } catch {
        return false;
      }
    })
    .map((row) => row.ms);
}
function resultsAfter(trace: string, after: number): number[] {
  return traceRows(trace)
    .filter((row) => row.channel === "claude.out" && row.ms >= after)
    .filter((row) => {
      try {
        return JSON.parse(row.line).type === "result";
      } catch {
        return false;
      }
    })
    .map((row) => row.ms);
}

function findTranscript(config: string, id: string): string | undefined {
  const projects = join(config, "projects");
  if (!existsSync(projects)) return undefined;
  for (const dir of readdirSync(projects)) {
    const file = join(projects, dir, `${id}.jsonl`);
    if (existsSync(file)) return file;
  }
  return undefined;
}
function transcriptUserRows(file: string | undefined, token: string): Json[] {
  if (!file || !existsSync(file)) return [];
  return readFileSync(file, "utf8")
    .split("\n")
    .filter((line) => line.includes(token))
    .map((line) => {
      try {
        const row = JSON.parse(line);
        return { type: row.type, uuid: row.uuid, timestamp: row.timestamp };
      } catch {
        return { type: "unparsed" };
      }
    })
    .filter((row) => row.type === "user");
}

const SNAPSHOT = (token: string) => {
  const rows = [
    ...document.querySelectorAll(
      '[data-testid="agent-message-user"],[data-testid="agent-send-held"],[data-testid="agent-message-other"]'
    ),
  ] as HTMLElement[];
  const mine = rows
    .filter((row) => row.innerText.includes(token))
    .map((row) => ({ testid: row.dataset.testid ?? "", text: row.innerText }));
  const holds = document.querySelector('[data-testid="agent-holds-messages"]') as HTMLElement | null;
  const body = document.body.innerText;
  const delivered = [...body.matchAll(/.{0,80}Delivered.{0,80}/g)].map((m) => m[0]);
  const textarea = document.querySelector('[data-testid="agent-composer"] textarea');
  const sendError = document.querySelector('[data-testid="agent-send-error"]') as HTMLElement | null;
  const presence = [...document.querySelectorAll("[title^=\"Connection to the session's conversation\"]")].map(
    (el) => el.getAttribute("title")
  );
  return {
    rows: mine,
    holds: holds ? holds.innerText : null,
    delivered,
    placeholder: textarea?.getAttribute("placeholder") ?? null,
    sendError: sendError ? sendError.innerText : null,
    presence,
  };
};

class PageWatch {
  readonly snaps: Json[] = [];
  #stop = false;
  #done: Promise<void> | undefined;
  #last = "";
  constructor(
    readonly page: Page,
    readonly token: string,
    readonly file: string,
    readonly everyMs = 500
  ) {}
  start() {
    this.#done = (async () => {
      while (!this.#stop) {
        try {
          const snap = await this.page.evaluate(SNAPSHOT, this.token);
          const at = Date.now();
          this.snaps.push({ at, ...snap });
          const key = JSON.stringify(snap);
          if (key !== this.#last) {
            this.#last = key;
            rec(this.file, snap);
          }
        } catch (error) {
          rec(this.file, { error: String(error) });
        }
        await sleep(this.everyMs);
      }
    })();
    return this;
  }
  async stop() {
    this.#stop = true;
    await this.#done;
  }
  has(snap: Json): boolean {
    return (snap.rows?.length ?? 0) > 0;
  }
  words(snap: Json): string {
    const row = snap.rows?.[0];
    if (!row) return "";
    return row.text
      .split("\n")
      .map((line: string) => line.trim())
      .filter((line: string) => line && !line.includes(this.token))
      .join(" | ");
  }
}

async function shot(page: Page, name: string): Promise<string> {
  const path = join(E, "checks", `${name}.png`);
  try {
    await page.screenshot({ path });
  } catch (error) {
    rec("screenshot-errors.jsonl", { name, error: String(error) });
  }
  return path;
}

class Pane {
  readonly root: string;
  readonly home: string;
  readonly config: string;
  readonly cwd: string;
  readonly tmp: string;
  readonly trace: string;
  readonly sock: string;
  serverPid = 0;
  panePid = 0;
  runs = 0;
  constructor(
    readonly label: string,
    readonly pkg: string,
    readonly id: string,
    readonly modelUrl: string,
    readonly opts: { dispatchUrl?: string; turnsIdle?: boolean } = {}
  ) {
    this.root = join(rig.work, label);
    this.home = join(this.root, "home");
    this.config = join(this.root, "config");
    this.cwd = join(this.root, "cwd");
    this.tmp = join(this.root, "t");
    this.trace = join(E, "panes", `${label}.trace.jsonl`);
    this.sock = join(this.root, "tmux.sock");
    for (const dir of [this.home, this.config, this.cwd, this.tmp, join(this.root, "rt"), join(E, "panes")])
      mkdirSync(dir, { recursive: true, mode: 0o700 });
    writeFileSync(
      join(this.root, "mcp.json"),
      JSON.stringify({
        mcpServers: {
          legion: {
            command: rig.bun,
            args: [join(pkg, "dist", "envoy-channel.js")],
            env: { CLAUDE_PLUGIN_DATA: join(this.config, "envoy-plugin-data") },
          },
        },
      })
    );
    writeFileSync(
      join(this.config, "envoy.json"),
      JSON.stringify({
        envoy: { url: rig.envoyUrl, natsUrls: [rig.natsUrl] },
        dispatch: { enabled: true, serverUrl: opts.dispatchUrl ?? rig.dispatchUrl },
      })
    );
    writeFileSync(
      join(this.config, "settings.json"),
      JSON.stringify({ skipDangerousModePermissionPrompt: true })
    );
    writeFileSync(
      join(this.home, ".claude.json"),
      JSON.stringify({
        hasCompletedOnboarding: true,
        projects: { [this.cwd]: { hasTrustDialogAccepted: true } },
      })
    );
    writeFileSync(join(this.root, "tmux.conf"), "set-option -g remain-on-exit on\n");
    writeFileSync(
      join(this.root, "prompt.txt"),
      "This is a local measurement. Follow each request literally and call no tool unless asked.\n"
    );
  }
  tmuxCmd(...args: string[]): string {
    const out = spawnSync(
      "env",
      ["-i", `PATH=${dirname(rig.tmux)}:/usr/bin:/bin`, rig.tmux, "-S", this.sock, "-f", join(this.root, "tmux.conf"), ...args],
      { encoding: "utf8" }
    );
    if (out.status !== 0) throw new Error(`tmux ${args[0]} failed: ${out.stderr}`);
    return out.stdout.trim();
  }
  argv(resume: boolean): string[] {
    const role = join(this.pkg, "legion", "roles", "implementer");
    return [
      rig.claude,
      "-p",
      "--input-format",
      "stream-json",
      "--output-format",
      "stream-json",
      "--verbose",
      "--replay-user-messages",
      "--thinking-display",
      "summarized",
      "--permission-mode",
      "bypassPermissions",
      "--system-prompt-snapshot",
      "off",
      "--strict-mcp-config",
      "--mcp-config",
      join(this.root, "mcp.json"),
      "--plugin-dir",
      this.pkg,
      "--plugin-dir",
      join(role, "legion"),
      "--plugin-dir",
      join(role, "superpowers"),
      "--plugin-dir",
      join(role, "compound-engineering"),
      "--model",
      "claude-haiku-4-5",
      resume ? "--resume" : "--session-id",
      this.id,
      "--append-system-prompt-file",
      join(this.root, "prompt.txt"),
    ];
  }
  env(): Record<string, string> {
    return {
      PATH: `${rig.hostBin}:/usr/local/bin:/usr/bin:/bin`,
      HOME: this.home,
      TMPDIR: this.tmp,
      XDG_RUNTIME_DIR: join(this.root, "rt"),
      CLAUDE_CONFIG_DIR: this.config,
      CLAUDE_CODE_DISABLE_CRON: "1",
      ANTHROPIC_BASE_URL: this.modelUrl,
      ANTHROPIC_API_KEY: "fixture-not-a-secret",
      ENVOY_URL: rig.envoyUrl,
      ENVOY_TOKEN_FILE: rig.envoyTokenFile,
      ENVOY_NATS_URL: rig.natsUrl,
      DISPATCH_URL: this.opts.dispatchUrl ?? rig.dispatchUrl,
      DISPATCH_TOKEN_FILE: rig.dispatchTokenFile,
      ...(this.opts.turnsIdle ? { OLD73_TURNS: "idle" } : {}),
      LEGION_ROLE: "implementer",
      LEGION_ISSUE: "OLD-1",
      LEGION_E2E_RUN: rig.work,
    };
  }
  start(resume: boolean) {
    this.runs += 1;
    const n = this.runs;
    const fifo = join(this.root, `bridge-${n}.in`);
    spawnSync("mkfifo", [fifo]);
    const out = join(E, "panes", `${this.label}.bridge-${n}.out`);
    const err = join(E, "panes", `${this.label}.bridge-${n}.err`);
    const command = [rig.legion, "claude-bridge", "--", rig.bun, import.meta.path, "tap", this.trace, ...this.argv(resume)];
    const script = join(this.root, `pane-${n}.sh`);
    writeFileSync(
      script,
      `#!/bin/sh\nexec 3<>${q(fifo)}\nexec 9</dev/tty\nexec ${command.map(q).join(" ")} <&3 >>${q(out)} 2>>${q(err)}\n`,
      { mode: 0o700 }
    );
    writeFileSync(join(E, "panes", `${this.label}.pane-${n}.sh`), readFileSync(script));
    const envFlags = Object.entries(this.env()).flatMap(([k, v]) => ["-e", `${k}=${v}`]);
    this.tmuxCmd("new-session", "-d", "-s", "pane", "-x", "200", "-y", "50", "-c", this.cwd, ...envFlags, "/bin/sh", script);
    this.tmuxCmd("set-option", "-t", "pane", "remain-on-exit", "on");
    this.serverPid = Number(this.tmuxCmd("display-message", "-p", "-t", "pane", "#{pid}"));
    this.panePid = Number(this.tmuxCmd("display-message", "-p", "-t", "pane", "#{pane_pid}"));
    return { serverPid: this.serverPid, panePid: this.panePid, script, command: command.map((a) => (a.length > 200 ? `${a.slice(0, 200)}…` : a)) };
  }
  tree(): Json[] {
    return [describe(this.panePid), ...descendants(this.panePid).map(describe)];
  }
  nativeClaude(): number | undefined {
    return descendants(this.panePid).find((pid) => exeOf(pid) === rig.claude || exeOf(pid).endsWith("/claude"));
  }
  async stop() {
    if (this.serverPid <= 1) return;
    const all = [this.serverPid, this.panePid, ...descendants(this.serverPid)].filter(
      (pid) => pid > 1 && pid !== process.pid && pid !== process.ppid
    );
    try {
      this.tmuxCmd("kill-server");
    } catch {}
    await sleep(1000);
    for (const pid of all) {
      if (existsSync(`/proc/${pid}`)) {
        try {
          process.kill(pid, "SIGKILL");
        } catch {}
      }
    }
    await until("the pane's processes to end", 30_000, () =>
      all.every((pid) => {
        try {
          const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
          return stat.slice(stat.lastIndexOf(")") + 2, stat.lastIndexOf(")") + 3) === "Z";
        } catch {
          return true;
        }
      })
        ? true
        : undefined
    );
  }
}

class Stack {
  nc!: NatsConnection;
  browser!: Browser;
  page!: Page;
  services = new Services({
    dispatchTokenFile: rig.dispatchTokenFile,
    dispatchUrl: rig.dispatchUrl,
    envoyTokenFile: rig.envoyTokenFile,
    envoyUrl: rig.envoyUrl,
    natsUrl: rig.natsUrl,
    work: rig.work,
  });
  deliveries: Json[] = [];
  model = new Model(join(E, "model-requests.jsonl"));
  proxy = new DispatchProxy(rig.dispatchUrl, join(E, "dispatch-proxy.jsonl"));
  async open() {
    this.nc = await connect({ servers: rig.natsUrl });
    this.nc.subscribe("notifications.envoy.deliver.*", {
      callback: (error, message) => {
        if (error) return;
        const seen = {
          at: Date.now(),
          session: message.subject.slice("notifications.envoy.deliver.".length),
          data: message.string().slice(0, 4000),
        };
        this.deliveries.push(seen);
        appendFileSync(join(E, "deliveries.jsonl"), `${JSON.stringify(seen)}\n`);
      },
    });
    await this.nc.flush();
    const require = createRequire(new URL("../../../packages/dispatch/package.json", import.meta.url));
    const { chromium }: { chromium: BrowserType } = require("@playwright/test");
    this.browser = await chromium.launch({ executablePath: rig.chromium, args: ["--no-sandbox"] });
    const context = await this.browser.newContext({
      extraHTTPHeaders: { "X-Dispatch-User": "alice" },
      viewport: { height: 1000, width: 1280 },
    });
    this.page = await context.newPage();
  }
  async message(id: string): Promise<Json> {
    const response = await fetch(`${rig.dispatchUrl}/api/v1/messages/${id}`, {
      headers: { "X-Dispatch-User": "alice" },
    });
    return { status: response.status, body: await response.json().catch(() => null) };
  }
  async live(id: string) {
    const url = `${rig.dispatchUrl}/agents/${id}/live`;
    if (this.page.url() !== url) await this.page.goto(url, { waitUntil: "domcontentloaded" });
    await this.page.getByTestId("agent-thread").waitFor({ timeout: 60_000 });
  }
  async browserSend(session: string, body: string): Promise<Json> {
    const response = this.page.waitForResponse(
      (reply) =>
        reply.request().method() === "POST" && reply.url().includes(`/agents/${session}/messages`),
      { timeout: 30_000 }
    );
    const control = this.page.getByRole("combobox", { name: "Delivery mode" });
    try {
      if ((await control.evaluate((element) => element.tagName)) === "SELECT") await control.selectOption("steer");
      else {
        await control.click();
        await this.page.getByRole("option", { exact: true, name: "Send" }).click();
      }
    } catch (error) {
      rec("browser-errors.jsonl", { what: "delivery mode", error: String(error) });
    }
    const composer = this.page.getByTestId("agent-composer");
    await composer.locator("textarea").fill(body);
    const clicked = Date.now();
    await composer.getByRole("button", { exact: true, name: "Send" }).click();
    const reply = await response;
    const saved = await reply.json().catch(() => null);
    return { clicked, status: reply.status(), answeredAt: Date.now(), message: saved };
  }
  async consumer(session: string): Promise<Json> {
    const jsm = await jetstreamManager(this.nc);
    const names: string[] = [];
    for await (const info of jsm.consumers.list("ENVOY_NOTIFICATIONS")) {
      names.push(info.name);
    }
    const name = names.find((each) => each === `s-${session}`) ?? names.find((each) => each.includes(session));
    if (!name) return { names };
    const info = await jsm.consumers.info("ENVOY_NOTIFICATIONS", name);
    return {
      name,
      maxAckPending: info.config.max_ack_pending,
      numAckPending: info.num_ack_pending,
      numPending: info.num_pending,
      numWaiting: info.num_waiting,
      delivered: info.delivered?.consumer_seq,
      ackFloor: info.ack_floor?.consumer_seq,
      filters: info.config.filter_subjects ?? info.config.filter_subject,
    };
  }
  async setMaxAckPending(name: string, value: number): Promise<Json> {
    const jsm = await jetstreamManager(this.nc);
    const updated = await jsm.consumers.update("ENVOY_NOTIFICATIONS", name, { max_ack_pending: value });
    return { maxAckPending: updated.config.max_ack_pending };
  }
  async patchHeld(session: string, body: Json, headers: Record<string, string>): Promise<Json> {
    const at = Date.now();
    const response = await fetch(`${rig.dispatchUrl}/api/v2/agents/${session}`, {
      method: "PATCH",
      headers: { "Content-Type": "application/json", ...headers },
      body: JSON.stringify(body),
    });
    const text = await response.text();
    let parsed: Json = text;
    try {
      parsed = JSON.parse(text);
    } catch {}
    return { at, status: response.status, body: parsed, sent: body };
  }
  async agents(): Promise<Json> {
    const response = await fetch(`${rig.dispatchUrl}/api/v1/agents`, { headers: { "X-Dispatch-User": "alice" } });
    return response.json().catch(() => null);
  }
}

function paneToken(): Record<string, string> {
  return { Authorization: `Bearer ${readFileSync(rig.dispatchTokenFile, "utf8").trim()}` };
}

async function startPane(stack: Stack, pane: Pane, resume: boolean, since: number): Promise<Json> {
  const launched = pane.start(resume);
  const registeredAt = await until(`${pane.label} to register at the listener`, 180_000, async () =>
    (await stack.services.registered(pane.id, since)) ? Date.now() : undefined
  , 500).catch((error) => ({ error: String(error) }));
  const native = await until("the native claude", 30_000, () => pane.nativeClaude()).catch(() => undefined);
  const proof = await until("the plugin process", 60_000, () => {
    const found = pluginProof(pane.panePid);
    return found.length > 0 ? found : undefined;
  }).catch((error) => ({ error: String(error) }));
  return {
    launched,
    registeredAt,
    native: native ? describe(native) : null,
    tree: pane.tree(),
    plugin: proof,
  };
}

async function warmSend(stack: Stack, pane: Pane, token: string): Promise<Json> {
  const sent = await stack.services.send(pane.id, `TOKEN:${token}`, "alice");
  const take = await until(`the take of ${token}`, 120_000, () => takes(pane.trace, token)[0]);
  const stored = await until(`the accept of ${token}`, 60_000, async () => {
    const read = await stack.message(sent.id);
    const row = read.body?.message?.deliveries?.find((d: Json) => d.accepted_as === "user_turn");
    return row ? read.body.message.deliveries : undefined;
  }).catch((error) => String(error));
  const done = await until(`the result after ${token}`, 60_000, () => resultsAfter(pane.trace, take.ms)[0]).catch(
    (error) => String(error)
  );
  return { id: sent.id, createdAt: sent.created_at, take: take.ms, stored, resultAt: done };
}

async function busyTurn(stack: Stack, pane: Pane): Promise<Json> {
  const mark = randomUUID();
  stack.model.hold(mark);
  const sent = await stack.services.send(pane.id, `BUSY:${mark} run the one shell call`, "alice");
  const shellAt = await until("the busy turn's shell call", 120_000, () => stack.model.started(mark));
  return { mark, id: sent.id, shellAt };
}

async function attemptWatch(stack: Stack, id: string, file: string, stopAt: () => boolean): Promise<Json[]> {
  const seen: Json[] = [];
  let last = "";
  while (!stopAt()) {
    const read = await stack.message(id).catch((error) => ({ error: String(error) }));
    const deliveries = read.body?.message?.deliveries ?? read;
    const key = JSON.stringify(deliveries);
    if (key !== last) {
      last = key;
      const row = { at: Date.now(), deliveries };
      seen.push(row);
      rec(file, row);
    }
    await sleep(1000);
  }
  return seen;
}

function summarizeWords(watch: PageWatch, start: number): Json {
  const firstWords = watch.snaps.find((snap) => watch.words(snap) !== "");
  const changes: Json[] = [];
  let last: string | undefined;
  for (const snap of watch.snaps) {
    const words = watch.words(snap);
    const testid = snap.rows?.[0]?.testid ?? null;
    const holds = snap.holds;
    const key = JSON.stringify([words, testid, holds]);
    if (key !== last) {
      last = key;
      changes.push({ at: snap.at, afterStartS: (snap.at - start) / 1000, testid, words, holds });
    }
  }
  return {
    firstWordsAt: firstWords?.at ?? null,
    firstWordsAfterS: firstWords ? (firstWords.at - start) / 1000 : null,
    firstWords: firstWords ? watch.words(firstWords) : null,
    changes,
  };
}

function deliveredBefore(watch: PageWatch, takeMs: number | undefined): Json {
  const before = watch.snaps.filter((snap) => takeMs === undefined || snap.at < takeMs);
  const inBody = before.filter((snap) => snap.delivered.length > 0);
  const inRow = before.filter((snap) => (snap.rows ?? []).some((row: Json) => /Delivered/.test(row.text)));
  const placeholder = before.filter((snap) => /Delivered/.test(snap.placeholder ?? ""));
  return {
    snapshotsBeforeTake: before.length,
    bodyTextHits: inBody.length,
    bodyTextSamples: [...new Set(inBody.flatMap((snap) => snap.delivered))].slice(0, 5),
    rowHits: inRow.length,
    composerPlaceholderHits: placeholder.length,
    composerPlaceholderSample: placeholder[0]?.placeholder ?? null,
  };
}

async function waitA(stack: Stack, pane: Pane, v: string): Promise<Json> {
  await stack.live(pane.id);
  const busy = await busyTurn(stack, pane);
  const token = `qa-${v}`;
  const watch = new PageWatch(stack.page, token, `page-${v}-wait-a.jsonl`).start();
  const sent = await stack.browserSend(pane.id, `TOKEN:${token}`);
  const id = sent.message?.id;
  let stopAttempts = false;
  const attempts = attemptWatch(stack, id, `attempts-${v}-wait-a.jsonl`, () => stopAttempts);
  const shots: Json = {};
  shots.afterSend = await shot(stack.page, `${v}-a-1-after-send`);
  const accepted: Json = await until("the plugin's accept of the Send", 60_000, async () => {
    const read = await stack.message(id);
    const row = read.body?.message?.deliveries?.find((d: Json) => d.accepted_as === "user_turn");
    return row ? { row, seenAt: Date.now() } : undefined;
  }, 250).catch((error) => ({ error: String(error) }));
  const start = accepted.row?.accepted_at ? Date.parse(accepted.row.accepted_at) : sent.answeredAt;
  await until("first words at the Send", 45_000, () =>
    watch.snaps.some((snap) => snap.at > start && watch.words(snap) !== "") ? true : undefined
  ).catch(() => undefined);
  shots.firstWords = await shot(stack.page, `${v}-a-2-first-words`);
  while (Date.now() < start + 31_000) await sleep(250);
  shots.at30s = await shot(stack.page, `${v}-a-3-at-30s`);
  while (Date.now() < start + 36_000) await sleep(250);
  shots.beforeRelease = await shot(stack.page, `${v}-a-4-before-release`);
  const takeBefore = takes(pane.trace, token);
  const releasedAt = Date.now();
  stack.model.release(busy.mark);
  const take = await until("the take of the held Send", 120_000, () => takes(pane.trace, token)[0]);
  const replay = await until("Claude Code's echo of the Send", 60_000, () => replays(pane.trace, token)[0]).catch(
    () => null
  );
  shots.afterTake = await shot(stack.page, `${v}-a-5-after-take`);
  const cleared = await until("the Send's words to clear", 90_000, () => {
    const snap = watch.snaps.at(-1);
    return snap && snap.at > take.ms && watch.words(snap) === "" ? snap.at : undefined;
  }).catch(() => null);
  await sleep(1500);
  shots.afterClear = await shot(stack.page, `${v}-a-6-after-clear`);
  await watch.stop();
  stopAttempts = true;
  const attemptRows = await attempts;
  const transcript = findTranscript(pane.config, pane.id);
  const allTakes = takes(pane.trace, token);
  const busyTake = takes(pane.trace, busy.mark)[0];
  return {
    busy,
    token,
    send: sent,
    accepted,
    waitStart: start,
    waitStartIso: iso(start),
    words: summarizeWords(watch, start),
    reason: reasonSummary(watch, start, sent.message?.created_at ? Date.parse(sent.message.created_at) : undefined),
    heldReports: stack.proxy.reports(pane.id, start - 2000),
    delivered: deliveredBefore(watch, take.ms),
    takesBeforeRelease: takeBefore.length,
    releasedAt,
    take: take.ms,
    takeAfterStartS: (take.ms - start) / 1000,
    replay,
    clearedAt: cleared,
    clearedAfterTakeS: cleared ? (cleared - take.ms) / 1000 : null,
    clearedAfterStartS: cleared ? (cleared - start) / 1000 : null,
    once: { claudeIn: allTakes.length, transcriptRows: transcriptUserRows(transcript, token).length },
    order: { busyIn: busyTake?.ms ?? null, sendIn: take.ms, inOrder: busyTake ? busyTake.ms < take.ms : null },
    attempts: attemptRows,
    shots,
    transcript,
    lastSnapshot: watch.snaps.at(-1) ?? null,
  };
}

const TOKEN_RE = /(?:TOKEN|FRAME):([A-Za-z0-9._-]+)/g;
const REASON = /The agent is busy in a turn|\bmessages? held\b/;

class TraceIndex {
  #offset = 0;
  #rest = Buffer.alloc(0);
  readonly takes = new Map<string, number[]>();
  constructor(readonly path: string) {}
  update(): this {
    if (!existsSync(this.path)) return this;
    const fd = openSync(this.path, "r");
    try {
      const size = fstatSync(fd).size;
      if (size <= this.#offset) return this;
      const fresh = Buffer.alloc(size - this.#offset);
      readSync(fd, fresh, 0, fresh.length, this.#offset);
      this.#offset = size;
      const bytes = Buffer.concat([this.#rest, fresh]);
      const end = bytes.lastIndexOf(10);
      if (end === -1) {
        this.#rest = bytes;
        return this;
      }
      this.#rest = bytes.subarray(end + 1);
      for (const line of bytes.subarray(0, end).toString("utf8").split("\n")) {
        if (!line.includes('"claude.in"')) continue;
        let row: Json;
        try {
          row = JSON.parse(line);
        } catch {
          continue;
        }
        if (row.channel !== "claude.in") continue;
        for (const token of new Set([...String(row.line).matchAll(TOKEN_RE)].map((m) => m[1]))) {
          const list = this.takes.get(token) ?? [];
          list.push(row.ms);
          this.takes.set(token, list);
        }
      }
    } finally {
      closeSync(fd);
    }
    return this;
  }
  first(token: string): number | undefined {
    return this.update().takes.get(token)?.[0];
  }
}

function transcriptCounts(file: string | undefined): Map<string, number> {
  const counts = new Map<string, number>();
  if (!file || !existsSync(file)) return counts;
  for (const line of readFileSync(file, "utf8").split("\n")) {
    if (!line) continue;
    let row: Json;
    try {
      row = JSON.parse(line);
    } catch {
      continue;
    }
    if (row.type !== "user") continue;
    for (const token of new Set([...line.matchAll(TOKEN_RE)].map((m) => m[1]))) {
      counts.set(token, (counts.get(token) ?? 0) + 1);
    }
  }
  return counts;
}

function orderOf(pane: Pane, tokens: string[]): Json {
  const index = new TraceIndex(pane.trace).update();
  const transcript = findTranscript(pane.config, pane.id);
  const counts = transcriptCounts(transcript);
  const rows = tokens.map((token) => ({
    token,
    claudeIn: index.takes.get(token) ?? [],
    transcriptRows: counts.get(token) ?? 0,
  }));
  const firsts = rows.map((row) => row.claudeIn[0] ?? Number.POSITIVE_INFINITY);
  const missing = rows.filter((row) => row.claudeIn.length === 0).map((row) => row.token);
  const twice = rows.filter((row) => row.claudeIn.length > 1).map((row) => row.token);
  const notInTranscriptOnce = rows.filter((row) => row.transcriptRows !== 1).map((row) => row.token);
  return {
    count: rows.length,
    once: missing.length === 0 && twice.length === 0,
    inOrder: firsts.every((value, index) => index === 0 || value >= firsts[index - 1]),
    missing: missing.slice(0, 20),
    twice: twice.slice(0, 20),
    transcriptOnce: notInTranscriptOnce.length === 0,
    notInTranscriptOnce: notInTranscriptOnce.slice(0, 20),
    rows: rows.length <= 40 ? rows : [...rows.slice(0, 5), ...rows.slice(-5)],
    transcript,
  };
}

class DispatchProxy {
  readonly url: string;
  readonly server;
  readonly refuseHeld = new Set<string>();
  readonly rows: Json[] = [];
  constructor(
    readonly target: string,
    readonly file: string
  ) {
    this.server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      idleTimeout: 0,
      fetch: async (request) => {
        const url = new URL(request.url);
        const held =
          request.method === "PATCH" ? /^\/api\/v2\/agents\/([^/]+)$/.exec(url.pathname)?.[1] : undefined;
        const body =
          request.method === "GET" || request.method === "HEAD" ? undefined : await request.arrayBuffer();
        const session = held === undefined ? undefined : decodeURIComponent(held);
        const sent = body === undefined ? "" : new TextDecoder().decode(body);
        if (session !== undefined && this.refuseHeld.has(session)) {
          this.log({ kind: "held-report", session, sent, status: 405, refused: true });
          return Response.json(
            { error: { code: "METHOD_NOT_ALLOWED", message: "rig control: the held report is turned off" } },
            { status: 405 }
          );
        }
        const headers = new Headers(request.headers);
        for (const name of ["host", "content-length", "accept-encoding", "connection"]) headers.delete(name);
        const upstream = await fetch(`${this.target}${url.pathname}${url.search}`, {
          method: request.method,
          headers,
          body,
          redirect: "manual",
          signal: request.signal,
        });
        const out = new Headers(upstream.headers);
        for (const name of ["content-encoding", "content-length", "transfer-encoding", "connection"]) out.delete(name);
        if (session !== undefined) {
          const answer = await upstream.text();
          this.log({ kind: "held-report", session, sent, status: upstream.status, answer: answer.slice(0, 400) });
          return new Response(answer, { status: upstream.status, headers: out });
        }
        return new Response(upstream.body, { status: upstream.status, statusText: upstream.statusText, headers: out });
      },
    });
    this.url = `http://127.0.0.1:${this.server.port}`;
  }
  log(value: Json) {
    const row = { at: Date.now(), ...value };
    this.rows.push(row);
    appendFileSync(this.file, `${JSON.stringify(row)}\n`);
  }
  reports(session: string, since: number): Json[] {
    return this.rows.filter((row) => row.session === session && row.at >= since);
  }
}

async function lockFile(path: string): Promise<{ pid: number; path: string; at: number; release: () => Promise<number> }> {
  const child = spawn(
    "python3",
    [
      "-I",
      "-c",
      "import fcntl,sys,time\nf=open(sys.argv[1],'a+')\nfcntl.flock(f,fcntl.LOCK_EX)\nprint('locked',flush=True)\ntime.sleep(86400)\n",
      path,
    ],
    { stdio: ["ignore", "pipe", "pipe"] }
  );
  let err = "";
  child.stderr?.on("data", (chunk) => {
    err += String(chunk);
  });
  const locked = Promise.withResolvers<number>();
  child.stdout?.on("data", (chunk) => {
    if (String(chunk).includes("locked")) locked.resolve(Date.now());
  });
  child.once("exit", (code, signal) => locked.reject(new Error(`the lock holder ended (${code ?? signal}): ${err}`)));
  const at = await Promise.race([
    locked.promise,
    sleep(20_000).then(() => {
      throw new Error("the lock holder did not take the lock in 20 s");
    }),
  ]);
  const pid = child.pid as number;
  return {
    pid,
    path,
    at,
    release: async () => {
      const releasedAt = Date.now();
      if (pid > 1 && child.exitCode === null && child.signalCode === null) process.kill(pid, "SIGKILL");
      await until("the lock holder to end", 10_000, () =>
        child.exitCode !== null || child.signalCode !== null ? true : undefined
      );
      return releasedAt;
    },
  };
}

function reasonSummary(watch: PageWatch, start: number, created: number | undefined): Json {
  const rel = (ms: number | undefined) => (ms === undefined ? null : (ms - start) / 1000);
  const relCreated = (ms: number | undefined) =>
    ms === undefined || created === undefined ? null : (ms - created) / 1000;
  const after = watch.snaps.filter((snap) => snap.at >= start - 2000);
  const label = after.find((snap) => REASON.test(watch.words(snap)));
  const labelGone = label
    ? after.find((snap) => snap.at > label.at && watch.has(snap) && !REASON.test(watch.words(snap)))
    : undefined;
  const line = after.find((snap) => snap.holds);
  const lineGone = line ? after.find((snap) => snap.at > line.at && !snap.holds) : undefined;
  const firstAt = label?.at ?? line?.at;
  return {
    lineAtStart: after[0]?.holds ?? null,
    labelAt: label?.at ?? null,
    labelAfterS: rel(label?.at),
    labelAfterCreatedS: relCreated(label?.at),
    labelWords: label ? watch.words(label) : null,
    labelGoneAt: labelGone?.at ?? null,
    labelGoneAfterS: rel(labelGone?.at),
    lineAt: line?.at ?? null,
    lineAfterS: rel(line?.at),
    lineAfterCreatedS: relCreated(line?.at),
    lineText: line?.holds ?? null,
    lineGoneAt: lineGone?.at ?? null,
    lineGoneAfterS: rel(lineGone?.at),
    within30s: firstAt !== undefined && firstAt - start <= 30_000,
    rowMissingSnaps: watch.snaps.filter((snap) => !watch.has(snap)).length,
  };
}

async function waitQueue(
  stack: Stack,
  pane: Pane,
  v: string,
  { tag, n, limit }: { tag: string; n: number; limit: number }
): Promise<Json> {
  const big = n > 64;
  const out: Json = {
    capacityLabel: `test capacity: the session consumer's MaxAckPending read back as ${limit} on the isolated stack only`,
    n,
    limit,
  };
  const index = new TraceIndex(pane.trace);
  await stack.live(pane.id);
  out.consumerBefore = await stack.consumer(pane.id);
  out.busy = await busyTurn(stack, pane);
  const name = out.consumerBefore.name;
  if (!name) throw new Error(`no session consumer found: ${JSON.stringify(out.consumerBefore)}`);
  out.set =
    out.consumerBefore.maxAckPending === limit ? { unchanged: limit } : await stack.setMaxAckPending(name, limit);
  out.readBackAfterSet = await stack.consumer(pane.id);
  const sender = `1${randomUUID().slice(1)}`;
  await stack.services.registerClient(sender);
  out.sender = sender;
  const width = String(n).length;
  const frames: string[] = [];
  out.frameSends = [];
  const framesBegan = Date.now();
  for (let i = 1; i <= n; i++) {
    const token = `f${String(i).padStart(width, "0")}-${v}`;
    frames.push(token);
    await stack.services.envoyMessage(sender, pane.id, `FRAME:${token}`, randomUUID());
    if (!big || i === 1 || i === n) out.frameSends.push({ token, at: Date.now() });
  }
  out.framesSentInS = (Date.now() - framesBegan) / 1000;
  let consumerStop = false;
  const consumerWatch = (async () => {
    while (!consumerStop) {
      const info = await stack.consumer(pane.id).catch((error) => ({ error: String(error) }));
      rec(`consumer-${v}-wait-${tag}.jsonl`, info);
      await sleep(big ? 5000 : 1000);
    }
  })();
  out.filled = await until(
    `${n} frames pending at the session consumer`,
    big ? 900_000 : 30_000,
    async () => {
      const info = await stack.consumer(pane.id);
      return info.numAckPending >= n ? { at: Date.now(), ...info } : undefined;
    },
    big ? 2000 : 500
  ).catch(async (error) => ({ error: String(error), last: await stack.consumer(pane.id).catch(() => null) }));
  out.readBackBeforeSend = await stack.consumer(pane.id);
  if (out.readBackBeforeSend.maxAckPending !== limit) {
    out.reappliedBeforeSend = await stack.setMaxAckPending(name, limit);
    out.readBackBeforeSend2 = await stack.consumer(pane.id);
  }
  const token = `q${tag}-${v}`;
  const watch = new PageWatch(stack.page, token, `page-${v}-wait-${tag}.jsonl`, big ? 1000 : 500).start();
  const sent = await stack.browserSend(pane.id, `TOKEN:${token}`);
  const id = sent.message?.id;
  out.send = sent;
  const start = sent.message?.created_at ? Date.parse(sent.message.created_at) : sent.answeredAt;
  out.waitStart = start;
  out.waitStartIso = iso(start);
  let stopAttempts = false;
  const attempts = attemptWatch(stack, id, `attempts-${v}-wait-${tag}.jsonl`, () => stopAttempts);
  const shots: Json = {};
  shots.afterSend = await shot(stack.page, `${v}-${tag}-1-after-send`);
  while (Date.now() < start + 12_000) await sleep(250);
  shots.at12s = await shot(stack.page, `${v}-${tag}-2-at-12s`);
  while (Date.now() < start + 31_000) await sleep(250);
  shots.at30s = await shot(stack.page, `${v}-${tag}-3-at-30s`);
  const forSend = (row: Json) => row.session === pane.id && (row.data.includes(token) || (id && row.data.includes(id)));
  out.at30s = {
    consumer: await stack.consumer(pane.id),
    deliveredToPlugin: stack.deliveries.filter(forSend).length,
    claudeIn: index.first(token) === undefined ? 0 : 1,
    snapshot: watch.snaps.at(-1) ?? null,
    agents: await stack.agents().catch(() => null),
    heldReports: stack.proxy.reports(pane.id, start),
  };
  out.releasedAt = Date.now();
  stack.model.release(out.busy.mark);
  const takeMs = await until(
    "the take of the queued Send",
    300_000 + n * 10_000,
    () => index.first(token),
    big ? 5000 : 250
  ).catch(() => undefined);
  out.take = takeMs ?? null;
  out.takeAfterStartS = takeMs ? (takeMs - start) / 1000 : null;
  out.deliveredToPluginAt = stack.deliveries.find(forSend)?.at ?? null;
  shots.afterTake = await shot(stack.page, `${v}-${tag}-4-after-take`);
  out.cleared = await until("the queued Send's words to clear", 90_000, () => {
    const snap = watch.snaps.at(-1);
    return snap && takeMs && snap.at > takeMs && watch.has(snap) && watch.words(snap) === "" ? snap.at : undefined;
  }).catch(() => null);
  out.clearedAfterTakeS = out.cleared && takeMs ? (out.cleared - takeMs) / 1000 : null;
  await sleep(1500);
  shots.afterClear = await shot(stack.page, `${v}-${tag}-5-after-clear`);
  await watch.stop();
  stopAttempts = true;
  consumerStop = true;
  await consumerWatch;
  out.attempts = await attempts;
  out.words = summarizeWords(watch, start);
  out.reason = reasonSummary(watch, start, start);
  out.delivered = deliveredBefore(watch, takeMs);
  out.order = orderOf(pane, [...frames, token]);
  out.heldReports = stack.proxy.reports(pane.id, start);
  out.consumerAfter = await stack.consumer(pane.id);
  out.shots = shots;
  out.lastSnapshot = watch.snaps.at(-1) ?? null;
  return out;
}

async function recordsCase(stack: Stack, pane: Pane, v: string, tag: string, count: number, restart: boolean): Promise<Json> {
  const out: Json = { tag, count, restart };
  const index = new TraceIndex(pane.trace);
  await stack.live(pane.id);
  const file = join(pane.config, `envoy-host-records-${pane.id}.ndjson`);
  out.recordsFile = file;
  out.recordsFiles = readdirSync(pane.config).filter((name) => name.startsWith("envoy-host-records"));
  if (!existsSync(file)) throw new Error(`no host records file at ${file}; the config holds ${JSON.stringify(out.recordsFiles)}`);
  const lock = await lockFile(`${file}.lock`);
  out.lock = { pid: lock.pid, path: lock.path, lockedAt: lock.at };
  const tokens = Array.from({ length: count }, (_, i) => `${tag}${i + 1}-${v}`);
  const watches = tokens.map((token) => new PageWatch(stack.page, token, `page-${v}-${tag}-${token}.jsonl`).start());
  const sends: Json[] = [];
  for (const token of tokens) {
    sends.push(await stack.browserSend(pane.id, `TOKEN:${token}`));
    await sleep(300);
  }
  out.sends = sends;
  const created = sends.map((sent) => (sent.message?.created_at ? Date.parse(sent.message.created_at) : sent.answeredAt));
  const start = created[0];
  out.waitStart = start;
  out.waitStartIso = iso(start);
  let stopAttempts = false;
  const attempts = sends.map((sent, i) =>
    attemptWatch(stack, sent.message?.id, `attempts-${v}-${tag}-${tokens[i]}.jsonl`, () => stopAttempts)
  );
  const shots: Json = {};
  shots.afterSends = await shot(stack.page, `${v}-${tag}-1-after-sends`);
  while (Date.now() < start + 12_000) await sleep(250);
  shots.at12s = await shot(stack.page, `${v}-${tag}-2-at-12s`);
  while (Date.now() < start + 31_000) await sleep(250);
  shots.at30s = await shot(stack.page, `${v}-${tag}-3-at-30s`);
  out.at30s = {
    snapshots: watches.map((watch) => watch.snaps.at(-1) ?? null),
    claudeIn: tokens.map((token) => (index.first(token) === undefined ? 0 : 1)),
    agents: await stack.agents().catch(() => null),
    heldReports: stack.proxy.reports(pane.id, start),
  };
  if (restart) {
    out.beforeRestart = pane.tree();
    await pane.stop();
    out.stoppedAt = Date.now();
    await sleep(2000);
    const starting = startPane(stack, pane, true, out.stoppedAt);
    await sleep(15_000);
    out.releasedAt = await lock.release();
    out.restart = await starting;
    await stack.live(pane.id).catch((error) => {
      out.liveError = String(error);
    });
  } else {
    while (Date.now() < start + 40_000) await sleep(250);
    out.releasedAt = await lock.release();
  }
  out.takes = {};
  for (const token of tokens) {
    out.takes[token] = await until(`the take of ${token}`, 180_000, () => index.first(token)).catch(() => null);
  }
  const lastTake = Math.max(...Object.values(out.takes).map((ms) => Number(ms ?? 0)));
  shots.afterTakes = await shot(stack.page, `${v}-${tag}-4-after-takes`);
  out.lineGone = await until("the session line to go", 90_000, () => {
    const snap = watches[0].snaps.at(-1);
    return snap && snap.at > out.releasedAt && !snap.holds ? snap.at : undefined;
  }).catch(() => null);
  out.lineGoneAfterReleaseS = out.lineGone ? (out.lineGone - out.releasedAt) / 1000 : null;
  out.cleared = await until("the Sends' words to clear", 90_000, () =>
    watches.every((watch) => {
      const snap = watch.snaps.at(-1);
      return snap && snap.at > lastTake && watch.has(snap) && watch.words(snap) === "";
    })
      ? Date.now()
      : undefined
  ).catch(() => null);
  await sleep(1500);
  shots.afterClear = await shot(stack.page, `${v}-${tag}-5-after-clear`);
  for (const watch of watches) await watch.stop();
  stopAttempts = true;
  out.attempts = await Promise.all(attempts);
  out.perSend = tokens.map((token, i) => ({
    token,
    created: created[i],
    take: out.takes[token],
    takeAfterCreatedS: out.takes[token] ? (out.takes[token] - created[i]) / 1000 : null,
    words: summarizeWords(watches[i], created[i]),
    reason: reasonSummary(watches[i], created[i], created[i]),
    delivered: deliveredBefore(watches[i], out.takes[token] ?? undefined),
  }));
  out.order = orderOf(pane, tokens);
  out.heldReports = stack.proxy.reports(pane.id, start - 1000);
  out.bridgeErr = bridgeLines(pane, pane.runs);
  out.shots = shots;
  return out;
}

async function restartHeld(stack: Stack, pane: Pane, v: string): Promise<Json> {
  const out: Json = { capacityLabel: "test capacity: the session consumer's MaxAckPending read back as 16 on the isolated stack only" };
  const index = new TraceIndex(pane.trace);
  await stack.live(pane.id);
  out.consumerBefore = await stack.consumer(pane.id);
  out.busy = await busyTurn(stack, pane);
  const name = out.consumerBefore.name;
  if (!name) throw new Error(`no session consumer found: ${JSON.stringify(out.consumerBefore)}`);
  out.set = out.consumerBefore.maxAckPending === 16 ? { unchanged: 16 } : await stack.setMaxAckPending(name, 16);
  out.readBackAfterSet = await stack.consumer(pane.id);
  const sender = `1${randomUUID().slice(1)}`;
  await stack.services.registerClient(sender);
  const frames: string[] = [];
  for (let i = 1; i <= 16; i++) {
    const token = `rf${String(i).padStart(2, "0")}-${v}`;
    frames.push(token);
    await stack.services.envoyMessage(sender, pane.id, `FRAME:${token}`, randomUUID());
  }
  out.filled = await until("16 frames pending at the session consumer", 30_000, async () => {
    const info = await stack.consumer(pane.id);
    return info.numAckPending >= 16 ? info : undefined;
  }, 500).catch((error) => ({ error: String(error) }));
  const token = `rs-${v}`;
  const watch = new PageWatch(stack.page, token, `page-${v}-restart.jsonl`).start();
  const sent = await stack.browserSend(pane.id, `TOKEN:${token}`);
  out.send = sent;
  const start = sent.message?.created_at ? Date.parse(sent.message.created_at) : sent.answeredAt;
  out.waitStart = start;
  out.waitStartIso = iso(start);
  let stopAttempts = false;
  const attempts = attemptWatch(stack, sent.message?.id, `attempts-${v}-restart.jsonl`, () => stopAttempts);
  while (Date.now() < start + 20_000) await sleep(250);
  await shot(stack.page, `${v}-r-1-before-restart`);
  out.atRestart = {
    consumer: await stack.consumer(pane.id),
    snapshot: watch.snaps.at(-1) ?? null,
    claudeIn: [...frames, token].filter((each) => index.first(each) !== undefined).length,
  };
  out.beforeTree = pane.tree();
  await pane.stop();
  out.stoppedAt = Date.now();
  stack.model.release(out.busy.mark);
  await sleep(2000);
  out.restart = await startPane(stack, pane, true, out.stoppedAt);
  out.consumerAfterRestart = await stack.consumer(pane.id);
  const takeMs = await until("the take of the Send after the restart", 480_000, () => index.first(token)).catch(
    () => undefined
  );
  out.take = takeMs ?? null;
  out.takeAfterStartS = takeMs ? (takeMs - start) / 1000 : null;
  out.takeAfterRestartS = takeMs ? (takeMs - out.stoppedAt) / 1000 : null;
  await shot(stack.page, `${v}-r-2-after-take`);
  out.cleared = await until("the Send's words to clear", 90_000, () => {
    const snap = watch.snaps.at(-1);
    return snap && takeMs && snap.at > takeMs && watch.has(snap) && watch.words(snap) === "" ? snap.at : undefined;
  }).catch(() => null);
  out.clearedAfterTakeS = out.cleared && takeMs ? (out.cleared - takeMs) / 1000 : null;
  await sleep(1500);
  await watch.stop();
  stopAttempts = true;
  out.attempts = await attempts;
  out.words = summarizeWords(watch, start);
  out.reason = reasonSummary(watch, start, start);
  out.delivered = deliveredBefore(watch, takeMs);
  out.order = orderOf(pane, [...frames, token]);
  out.heldReports = stack.proxy.reports(pane.id, start);
  out.consumerAfter = await stack.consumer(pane.id);
  out.bridgeErr = bridgeLines(pane, pane.runs);
  return out;
}

async function controlPass(stack: Stack, v: string): Promise<Json> {
  const out: Json = {};
  const id = randomUUID();
  out.session = id;
  stack.proxy.refuseHeld.add(id);
  const label = `${v}-ctl`;
  const pane = new Pane(`pane-${label}`, rig.plugins[v], id, stack.model.url, {
    dispatchUrl: stack.proxy.url,
    turnsIdle: true,
  });
  const ok = await step(out, "start", async () => {
    const started = await startPane(stack, pane, false, Date.now());
    await stack.live(id);
    return { ...started, bridgeErr: bridgeLines(pane, 1) };
  });
  if (ok && typeof out.start.registeredAt === "number") {
    await step(out, "warm", async () => warmSend(stack, pane, `warm-${label}`));
    await step(out, "waitA", async () => waitA(stack, pane, label));
    await step(out, "waitB", async () => waitQueue(stack, pane, label, { tag: "b", n: 16, limit: 16 }));
    await step(out, "records", async () => recordsCase(stack, pane, label, "rec", 3, false));
  }
  out.filter = {
    tap: traceRows(pane.trace).filter((row) => row.channel === "tap").map((row) => row.line),
    watches: traceRows(pane.trace).filter((row) => row.channel === "inbox-watch").length,
    rewrites: traceRows(pane.trace).filter((row) => row.channel === "inbox-filter").length,
    firstRewrites: traceRows(pane.trace)
      .filter((row) => row.channel === "inbox-filter")
      .slice(0, 3)
      .map((row) => row.line),
    heldReports: stack.proxy.reports(id, 0),
  };
  await pane.stop().catch(() => undefined);
  return out;
}

function bridgeLines(pane: Pane, n: number): string[] {
  const file = join(E, "panes", `${pane.label}.bridge-${n}.err`);
  if (!existsSync(file)) return [];
  return readFileSync(file, "utf8").split("\n").filter(Boolean).slice(0, 80);
}

async function runVersion(stack: Stack, v: string) {
  const out: Json = {};
  results.versions[v] = out;
  const pkg = rig.plugins[v];
  const id = randomUUID();
  out.session = id;
  const pane = new Pane(`pane-${v}`, pkg, id, stack.model.url, v === "main" ? { dispatchUrl: stack.proxy.url } : {});
  await step(out, "start", async () => {
    const since = Date.now();
    const started = await startPane(stack, pane, false, since);
    const liveError = await stack.live(id).then(
      () => null,
      (error) => String(error)
    );
    await shot(stack.page, `${v}-0-start`);
    return { ...started, liveError, bridgeErr: bridgeLines(pane, 1), pageUrl: stack.page.url() };
  });
  if (!out.start.ok || typeof out.start.registeredAt !== "number") {
    await pane.stop().catch(() => undefined);
    return;
  }
  await step(out, "warm", async () => warmSend(stack, pane, `warm-${v}`));
  if (steps.has("a")) await step(out, "waitA", async () => waitA(stack, pane, v));
  if (steps.has("b")) await step(out, "waitB", async () => waitQueue(stack, pane, v, { tag: "b", n: 16, limit: 16 }));
  if (steps.has("c")) await step(out, "waitC", async () => waitQueue(stack, pane, v, { tag: "c", n: 1024, limit: 1024 }));
  if (steps.has("records")) await step(out, "records", async () => recordsCase(stack, pane, v, "rec", 3, false));
  if (steps.has("restart-records"))
    await step(out, "restartRecords", async () => recordsCase(stack, pane, v, "rr", 2, true));
  if (steps.has("restart")) await step(out, "restartHeld", async () => restartHeld(stack, pane, v));
  if (steps.has("resume")) await step(out, "resume", async () => {
    const before = pane.tree();
    await pane.stop();
    const stoppedAt = Date.now();
    await sleep(2000);
    const started = await startPane(stack, pane, true, stoppedAt);
    const warm = await warmSend(stack, pane, `resume-${v}`);
    return { before, stoppedAt, ...started, warm, bridgeErr: bridgeLines(pane, 2) };
  });
  await pane.stop().catch(() => undefined);
  out.bridgeErr1 = bridgeLines(pane, 1);
  if (steps.has("control")) {
    const control: Json = {};
    out.control = control;
    await step(control, "pass", async () => controlPass(stack, v));
  }
}

function legionEnv(root: string): Record<string, string> {
  return {
    PATH: `${join(root, "state", "bin")}:${dirname(rig.tmux)}:${rig.hostBin}:/usr/local/bin:/usr/bin:/bin`,
    HOME: join(root, "home"),
    TMPDIR: join(root, "tmp"),
    XDG_STATE_HOME: join(root, "xdg"),
    TMUX_TMPDIR: join(root, "tmux"),
    LEGION_E2E_RUN: rig.work,
  };
}

function legionCli(root: string, ...args: string[]): Json {
  const out = spawnSync(
    rig.legion,
    [...args, "--config", join(root, "legion.yaml"), "--operator-token-file", join(root, "operator-token")],
    { env: legionEnv(root), encoding: "utf8", timeout: 60_000 }
  );
  let json: Json = null;
  try {
    json = JSON.parse(out.stdout);
  } catch {}
  return { status: out.status, stdout: out.stdout.slice(0, 4000), stderr: out.stderr.slice(0, 4000), json };
}

function daemonLog(file: string, patterns: RegExp[]): string[] {
  if (!existsSync(file)) return [];
  return readFileSync(file, "utf8")
    .split("\n")
    .filter((line) => patterns.some((pattern) => pattern.test(line)))
    .map((line) => (line.length > 700 ? `${line.slice(0, 700)}…` : line))
    .slice(0, 60);
}

const DAEMON_PATTERNS = [
  /resolved Claude Code/,
  /claim registered/,
  /[Pp]lugin ?[Cc]ontract/,
  /plugin versions/,
  /another plugin contract/,
  /[Rr]efus/,
  /[Ii]nvalid[Bb]oot/,
  /boot token/,
  /stale/,
  /relaunch/,
  /--resume/,
  /claude-bridge/,
  /panic/,
  /level":"ERROR"|level=ERROR/,
];

function findBridge(session: string): number | undefined {
  return allPids().find((pid) => {
    const argv = argvOf(pid);
    return argv[1] === "claude-bridge" && argv.includes(session);
  });
}

async function daemonPass(stack: Stack, v: string, withDispatch: boolean): Promise<Json> {
  const out: Json = { withDispatch };
  const root = join(rig.work, `daemon-${v}-${withDispatch ? "d" : "n"}`);
  const state = join(root, "state");
  for (const dir of ["home", "tmp", "xdg", "tmux", "state"]) mkdirSync(join(root, dir), { recursive: true, mode: 0o700 });
  chmodSync(join(root, "tmux"), 0o700);
  writeFileSync(join(root, "operator-token"), `${randomUUID().replaceAll("-", "")}\n`, { mode: 0o600 });
  writeFileSync(join(root, "instructions.md"), "Local measurement run.\n");
  const port = await freePort();
  const project = "OLDP";
  const token = "legion-oldp-oldp-2-implementer";
  const claimDir = join(state, "claude", token);
  mkdirSync(claimDir, { recursive: true, mode: 0o700 });
  writeFileSync(join(root, "key-command"), "#!/bin/sh\necho fixture-not-a-secret\n", { mode: 0o700 });
  writeFileSync(
    join(claimDir, "settings.json"),
    JSON.stringify({ apiKeyHelper: join(root, "key-command"), model: "claude-haiku-4-5" })
  );
  const yaml = [
    `project: ${project}`,
    `port: ${port}`,
    `postgres_dsn: '${rig.daemonDsns[`${v}-${withDispatch ? "d" : "n"}`].replaceAll("'", "''")}'`,
    `state_dir: ${state}`,
    `operator_token_file: ${join(root, "operator-token")}`,
    `envoy_url: ${rig.envoyUrl}`,
    `envoy_token_file: ${rig.envoyTokenFile}`,
    "nats_urls:",
    `  - ${rig.natsUrl}`,
    ...(withDispatch
      ? [
          `dispatch_url: ${rig.dispatchUrl}`,
          `dispatch_token_file: ${rig.dispatchTokenFile}`,
          "dispatch_token_broker: true",
          "projects:",
          `  ${project}: {}`,
          "github_apps:",
          "  implement:",
          '    app_id: "1"',
          "    private_key: implement-test-key",
          "  review:",
          '    app_id: "2"',
          "    private_key: review-test-key",
        ]
      : []),
    "probe_interval_seconds: 5",
    `instructions: ${join(root, "instructions.md")}`,
    "worker_backends:",
    "  implementer: claude",
    "runtime:",
    "  tmux:",
    "    pane_env:",
    `      ANTHROPIC_BASE_URL: "${stack.model.url}"`,
    `      LEGION_E2E_RUN: "${rig.work}"`,
    `      XDG_CONFIG_HOME: "${state}/home/.config"`,
    `      XDG_CACHE_HOME: "${state}/home/.cache"`,
    `      XDG_DATA_HOME: "${state}/home/.local/share"`,
    `      XDG_STATE_HOME: "${state}/home/.local/state"`,
    "",
  ].join("\n");
  writeFileSync(join(root, "legion.yaml"), yaml);
  writeFileSync(join(E, "daemon", `legion-${v}-${withDispatch ? "d" : "n"}.yaml`), yaml.replace(/postgres_dsn: .*/, "postgres_dsn: <run database>"));
  const logFile = join(E, "daemon", `daemon-${v}-${withDispatch ? "d" : "n"}.log`);
  const env = {
    ...legionEnv(root),
    LEGION_OMP_PATH: rig.omp,
    LEGION_CLAUDE_PATH: rig.claude,
    LEGION_BUN_PATH: rig.bun,
    LEGION_CLAUDE_PLUGIN_DIR: rig.plugins[v],
    LEGION_GH_PATH: join(root, "gh"),
    ...(withDispatch ? rig.brokerEnv : {}),
  };
  out.env = { ...env };
  mkdirSync(join(root, "home", ".omp", "agent"), { recursive: true });
  writeFileSync(
    join(root, "home", ".omp", "agent", "models.yml"),
    [
      "providers:",
      "  anthropic:",
      `    baseUrl: ${stack.model.url}`,
      "    auth: apiKey",
      "    api: anthropic-messages",
      "    apiKey: fixture-not-a-secret",
      "    models:",
      "      - {id: claude-haiku-4-5, name: claude-haiku-4-5, reasoning: true, input: [text], contextWindow: 200000, maxTokens: 8192}",
      "",
    ].join("\n")
  );
  writeFileSync(
    join(root, "home", ".omp", "agent", "config.yml"),
    [
      "defaultThinkingLevel: off",
      "modelRoles:",
      ...["default", "smol", "slow", "vision", "plan", "commit", "tiny", "task", "advisor", "review", "oracle", "deep"].map(
        (role) => `  ${role}: anthropic/claude-haiku-4-5`
      ),
      "",
    ].join("\n")
  );
  writeFileSync(join(root, "gh"), "#!/bin/sh\necho 'fixture gh: no GitHub in this run' >&2\nexit 1\n", { mode: 0o700 });
  if (rig.ompNatives && existsSync(rig.ompNatives)) {
    spawnSync("ln", ["-sfT", rig.ompNatives, join(root, "home", ".omp", "natives")]);
  }
  out.piInstalls = (rig.piPlugins ?? []).map((dir) => {
    const done = spawnSync(rig.omp, ["plugin", "install", dir], {
      env: legionEnv(root),
      encoding: "utf8",
      timeout: 180_000,
    });
    return { dir, status: done.status, stdout: done.stdout?.slice(-1500), stderr: done.stderr?.slice(-1500) };
  });
  const daemon: ChildProcess = spawn(rig.legion, ["start", "--config", join(root, "legion.yaml")], {
    env,
    detached: true,
    stdio: ["ignore", "pipe", "pipe"],
  });
  daemon.stdout?.on("data", (chunk) => appendFileSync(logFile, chunk));
  daemon.stderr?.on("data", (chunk) => appendFileSync(logFile, chunk));
  out.daemonPid = daemon.pid;
  const stopDaemon = async () => {
    try {
      if (daemon.pid) process.kill(daemon.pid, "SIGTERM");
    } catch {}
    await sleep(5000);
    try {
      if (daemon.pid && existsSync(`/proc/${daemon.pid}`)) process.kill(daemon.pid, "SIGKILL");
    } catch {}
    spawnSync(rig.tmux, ["-L", `legion-${project.toLowerCase()}`, "kill-server"], { env: legionEnv(root) });
    await sleep(2000);
  };
  try {
    out.healthy = await until("the daemon to answer /healthz", 240_000, async () => {
      if (daemon.exitCode !== null) {
        const refused = new Error(`the daemon exited with ${daemon.exitCode}`) as Error & { partial?: Json };
        refused.partial = { ...out, daemonLines: daemonLog(logFile, [/legion start:/, ...DAEMON_PATTERNS]) };
        throw refused;
      }
      const ok = await fetch(`http://127.0.0.1:${port}/healthz`).then((r) => r.ok).catch(() => false);
      return ok ? Date.now() : undefined;
    }, 1000);
    out.resolved = daemonLog(logFile, [/resolved Claude Code/]);
    out.spawn = legionCli(root, "claims", "spawn", "--json", "--tree", "OLDP-1", "--issue", "OLDP-2", "--role", "implementer");
    if (out.spawn.status !== 0) {
      out.rootSpawn = legionCli(root, "claims", "spawn", "--json", "--tree", "OLDP-1", "--issue", "OLDP-1", "--role", "architect");
      out.spawnAgain = legionCli(root, "claims", "spawn", "--json", "--tree", "OLDP-1", "--issue", "OLDP-2", "--role", "implementer");
    }
    const states: Json[] = [];
    out.states = states;
    const running = await until("the claim to run", 300_000, () => {
      const list = legionCli(root, "claims", "list", "--json");
      const claim = list.json?.claims?.find((c: Json) => c.token === token);
      const key = JSON.stringify([claim?.state, claim?.session, claim?.sessionFile, claim?.error ?? claim?.refusal]);
      if (states.at(-1)?.key !== key) states.push({ at: Date.now(), key, claim });
      return claim?.state === "running" && claim?.session ? claim : undefined;
    }, 2000).catch((error) => ({ error: String(error) }));
    out.claim = running;
    const session: string | undefined = running.session;
    out.session = session;
    if (!session) {
      out.daemonLines = daemonLog(logFile, DAEMON_PATTERNS);
      return out;
    }
    const since0 = out.healthy;
    out.registered = await until("the daemon's pane to register at the listener", 120_000, async () =>
      (await stack.services.registered(session, since0)) ? Date.now() : undefined
    , 1000).catch((error) => String(error));
    const bridge = await until("the pane's claude-bridge", 60_000, () => findBridge(session)).catch(() => undefined);
    out.chain = bridge ? [...ancestors(bridge, 4).reverse().map(describe), describe(bridge), ...descendants(bridge).map(describe)] : null;
    out.plugin = bridge ? pluginProof(bridge) : null;
    out.bridgeEnv = bridge
      ? Object.fromEntries(ENV_SHOWN.map((name) => [name, environOf(bridge)[name] ?? null]))
      : null;
    out.firstSend = await (async () => {
      const sent = await stack.services.send(session, `TOKEN:daemon-${v}`, "alice");
      const accepted = await until("the accept", 90_000, async () => {
        const read = await stack.message(sent.id);
        const row = read.body?.message?.deliveries?.find((d: Json) => d.accepted_as === "user_turn");
        return row ? read.body.message.deliveries : undefined;
      }, 1000).catch(async (error) => ({ error: String(error), last: (await stack.message(sent.id)).body }));
      return { id: sent.id, accepted };
    })().catch((error) => ({ error: String(error) }));
    const native = bridge ? descendants(bridge).find((pid) => exeOf(pid).endsWith("/claude")) : undefined;
    out.killed = native ? describe(native) : null;
    if (native) {
      const killedAt = Date.now();
      process.kill(native, "SIGKILL");
      out.killedAt = killedAt;
      const again = await until("a relaunched claude-bridge with --resume", 240_000, () => {
        const pid = findBridge(session);
        return pid && pid !== bridge && argvOf(pid).includes("--resume") ? pid : undefined;
      }, 1000).catch((error) => String(error));
      out.relaunched = typeof again === "number" ? describe(again) : again;
      if (typeof again === "number") {
        out.relaunchAfterS = (Date.now() - killedAt) / 1000;
        out.reRegistered = await until("the re-registration", 120_000, async () =>
          (await stack.services.registered(session, killedAt)) ? Date.now() : undefined
        , 1000).catch((error) => String(error));
        out.pluginAfterResume = pluginProof(again);
        const sent = await stack.services.send(session, `TOKEN:daemon-resume-${v}`, "alice");
        out.resumeSend = await until("the accept after resume", 90_000, async () => {
          const read = await stack.message(sent.id);
          const row = read.body?.message?.deliveries?.find((d: Json) => d.accepted_as === "user_turn");
          return row ? read.body.message.deliveries : undefined;
        }, 1000).catch(async (error) => ({ error: String(error), last: (await stack.message(sent.id)).body }));
      }
    }
    out.claimAfter = legionCli(root, "claims", "list", "--json").json?.claims?.find((c: Json) => c.token === token) ?? null;
    out.daemonLines = daemonLog(logFile, DAEMON_PATTERNS);
    return out;
  } finally {
    out.daemonLines = out.daemonLines ?? daemonLog(logFile, DAEMON_PATTERNS);
    await stopDaemon();
  }
}

async function main() {
  results.startedAt = Date.now();
  mkdirSync(join(E, "checks"), { recursive: true });
  mkdirSync(join(E, "daemon"), { recursive: true });
  const stack = new Stack();
  await stack.open();
  results.modelUrl = stack.model.url;
  results.plugins = Object.fromEntries(
    Object.entries(rig.plugins).map(([v, dir]) => {
      const pkg = JSON.parse(readFileSync(join(dir, "package.json"), "utf8"));
      return [v, { dir, version: pkg.version, daemonApiVersion: pkg.legion?.daemonApiVersion ?? null, channelSha256: sha256(join(dir, "dist", "envoy-channel.js")) }];
    })
  );
  save();
  for (const v of rig.versions) {
    if (parts.has("nodaemon") || !parts.has("daemon")) await runVersion(stack, v);
  }
  for (const v of rig.versions) {
    if (!(parts.has("daemon") || !parts.has("nodaemon"))) continue;
    const out: Json = {};
    results.daemon[v] = out;
    await step(out, "withDispatch", async () => daemonPass(stack, v, true));
    if (!out.withDispatch?.session) await step(out, "withoutDispatch", async () => daemonPass(stack, v, false));
  }
  results.endedAt = Date.now();
  save();
  await stack.browser.close().catch(() => undefined);
  await stack.nc.close().catch(() => undefined);
  stack.model.server.stop(true);
  stack.proxy.server.stop(true);
  note("driver done");
}

if (import.meta.main) {
  if (process.argv[2] === "tap") await tap();
  else if (process.argv[2] === "run") await main();
  else throw new Error("expected tap or run");
}
