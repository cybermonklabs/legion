import { randomUUID } from "node:crypto";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { cp, mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { bunCacheOff, runningBunFirst } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { socketRoot } from "@legion/test-fixtures/socket-root";
import { completeLines } from "@legion/test-fixtures/transcript-lines";
import { resolveModSocketPath } from "../../../packages/claude-envoy/hooks/mod-protocol";
import { transcriptReader } from "../../../packages/claude-envoy/src/codex/codex-transcript";
import { SESSION_ANSWERS_MARKER } from "../../../packages/envoy-client/src/session-answers";
import {
  ompRoot,
  resumeId,
  spawnRpc,
  writeStandinProfile,
} from "../../../packages/pi-shared/test/omp-harness";

export type Cleanup = (() => Promise<void>)[];

interface Life {
  readonly prompt: string;
  readonly resume: string | undefined;
  readonly env: Readonly<Record<string, string>>;
}

export interface Running {
  readonly pid: number;
  readonly exited: Promise<number>;
}

interface Program {
  start(life: Life): Promise<Running>;
  session(): Promise<string | undefined>;
  shown(): Promise<string[]>;
  output(): string;
}

interface Inputs {
  readonly binary: string;
  readonly plugin: string;
  readonly model: string;
  readonly cleanup: Cleanup;
}

const KEPT_OUTPUT = 16_384;

class Tail {
  #text = "";

  add(text: string): void {
    this.#text = (this.#text + text).slice(-KEPT_OUTPUT);
  }

  async follow(stream: ReadableStream<Uint8Array>): Promise<void> {
    for await (const text of stream.pipeThrough(new TextDecoderStream())) this.add(text);
  }

  toString(): string {
    return this.#text;
  }
}

function textOf(content: unknown): string {
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return "";
  return content
    .flatMap((block) => (typeof block?.text === "string" ? [block.text] : []))
    .join("\n");
}

function isShown(text: string): boolean {
  return text !== "" && !text.includes(SESSION_ANSWERS_MARKER);
}

async function rowsOf(files: Iterable<string>): Promise<string[]> {
  const rows: string[] = [];
  for (const file of files) rows.push(...completeLines(await readFile(file, "utf8")));
  return rows.filter((line) => line.trim() !== "");
}

function filesUnder(directory: string, pattern: string): string[] {
  try {
    return [...new Bun.Glob(pattern).scanSync({ cwd: directory, absolute: true })].sort();
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return [];
    throw error;
  }
}

async function scratch(prefix: string, parent: string, cleanup: Cleanup): Promise<string> {
  const root = await mkdtemp(join(parent, prefix));
  cleanup.push(() => rm(root, { recursive: true, force: true }));
  return root;
}

async function omp({ binary, plugin, model, cleanup }: Inputs): Promise<Program> {
  const { home, workspace, sessions } = await ompRoot(binary, "released-omp-", cleanup);
  await writeStandinProfile(home, model);
  const output = new Tail();
  return {
    async start({ prompt, resume, env }) {
      const rpc = spawnRpc(
        binary,
        {
          extensions: [join(plugin, "dist", "envoy.js")],
          home,
          workspace,
          sessions,
          env: { PATH: runningBunFirst(), ...env },
          args: resume === undefined ? [] : ["--resume", resume],
          onFrame(frame) {
            output.add(`${JSON.stringify(frame).slice(0, 512)}\n`);
            if ("type" in frame && frame.type === "ready") {
              rpc.send({ id: randomUUID(), type: "prompt", message: prompt });
            }
          },
        },
        cleanup
      );
      rpc.closed.catch((error: unknown) => output.add(`${String(error)}\n`));
      return rpc;
    },
    session: () => resumeId(sessions).catch(() => undefined),
    async shown() {
      return (await rowsOf(filesUnder(sessions, "**/*.jsonl"))).flatMap((line) => {
        const row = JSON.parse(line);
        const card = row.type === "custom_message" && row.customType === "envoy-message";
        const said = row.type === "message" && row.message?.role === "user";
        const text = card ? textOf(row.content) : said ? textOf(row.message.content) : "";
        return isShown(text) ? [text] : [];
      });
    },
    output: () => output.toString(),
  };
}

const CLAUDE_PREFIX = "released-claude-";
const CLAUDE_QUOTE = "The claude-envoy plugin is quoting ";

async function claude({ binary, plugin, model, cleanup }: Inputs): Promise<Program> {
  const parent = socketRoot("the released claude-envoy's mod socket", (root) => {
    const config = join(root, `${CLAUDE_PREFIX}XXXXXX`, "config");
    return resolveModSocketPath("scratch", { CLAUDE_CONFIG_DIR: config }).refusal;
  });
  const root = await scratch(CLAUDE_PREFIX, parent, cleanup);
  const [home, config, work] = ["home", "config", "work"].map((name) => join(root, name)) as [
    string,
    string,
    string,
  ];
  for (const directory of [home, config, work]) await mkdir(directory);
  const session = randomUUID();
  const output = new Tail();
  return {
    async start({ prompt, resume, env }) {
      const child = Bun.spawn(
        [
          binary,
          "--plugin-dir",
          plugin,
          "--permission-mode",
          "bypassPermissions",
          "-p",
          "--input-format",
          "stream-json",
          "--output-format",
          "stream-json",
          "--verbose",
          ...(resume === undefined ? ["--session-id", session] : ["--resume", resume]),
        ],
        {
          cwd: work,
          env: {
            ...bunCacheOff,
            PATH: runningBunFirst(),
            HOME: home,
            CLAUDE_CONFIG_DIR: config,
            ANTHROPIC_BASE_URL: model,
            ANTHROPIC_API_KEY: `sk-ant-${fixtureSecret("api")}`,
            CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC: "1",
            ENABLE_TOOL_SEARCH: "false",
            ...(process.getuid?.() === 0 ? { IS_SANDBOX: "1" } : {}),
            ...env,
          },
          stdin: "pipe",
          stdout: "pipe",
          stderr: "pipe",
        }
      );
      cleanup.push(async () => {
        child.kill("SIGKILL");
        await child.exited;
      });
      void output.follow(child.stdout);
      void output.follow(child.stderr);
      const message = { role: "user", content: [{ type: "text", text: prompt }] };
      child.stdin.write(`${JSON.stringify({ type: "user", uuid: randomUUID(), message })}\n`);
      child.stdin.flush();
      return child;
    },
    session: async () => session,
    async shown() {
      const files = filesUnder(join(config, "projects"), `**/${session}.jsonl`);
      return (await rowsOf(files)).flatMap((line) => {
        const row = JSON.parse(line);
        const queued = row.type === "attachment" && row.attachment?.type === "queued_command";
        const said = row.type === "user" ? row.message?.content : undefined;
        const text = textOf(queued ? row.attachment.prompt : said);
        return isShown(text) && !text.includes(CLAUDE_QUOTE) ? [text] : [];
      });
    },
    output: () => output.toString(),
  };
}

const CODEX_MARKET = "released";

async function codex({ binary, plugin, model, cleanup }: Inputs): Promise<Program> {
  const root = await scratch("released-codex-", tmpdir(), cleanup);
  const [home, codexHome, work, market] = ["home", "codex-home", "work", "market"].map((name) =>
    join(root, name)
  ) as [string, string, string, string];
  for (const directory of [home, codexHome, work]) await mkdir(directory);
  await mkdir(join(market, ".agents", "plugins"), { recursive: true });
  await cp(plugin, join(market, "plugins", "codex-envoy"), { recursive: true });
  await writeFile(
    join(market, ".agents", "plugins", "marketplace.json"),
    JSON.stringify({
      name: CODEX_MARKET,
      plugins: [
        {
          category: "Productivity",
          name: "codex-envoy",
          policy: { authentication: "ON_INSTALL", installation: "AVAILABLE" },
          source: { path: "./plugins/codex-envoy", source: "local" },
        },
      ],
    })
  );
  await writeFile(
    join(codexHome, "config.toml"),
    [
      'model = "standin-model"',
      'model_provider = "standin"',
      'approval_policy = "never"',
      'sandbox_mode = "danger-full-access"',
      "check_for_update_on_startup = false",
      "[model_providers.standin]",
      'name = "standin"',
      `base_url = "${model}/v1"`,
      'wire_api = "responses"',
      "requires_openai_auth = false",
      `[projects."${work}"]`,
      'trust_level = "trusted"',
      "",
    ].join("\n")
  );
  const environment = {
    ...bunCacheOff,
    PATH: runningBunFirst(),
    HOME: home,
    CODEX_HOME: codexHome,
    XDG_CONFIG_HOME: join(home, ".config"),
    XDG_STATE_HOME: join(home, ".local", "state"),
  };
  for (const argv of [
    ["plugin", "marketplace", "add", market],
    ["plugin", "add", `codex-envoy@${CODEX_MARKET}`],
  ]) {
    const ran = Bun.spawnSync([binary, ...argv], { env: environment, cwd: work });
    if (ran.exitCode !== 0) throw new Error(`codex ${argv.join(" ")}: ${ran.stderr.toString()}`);
  }
  const records = join(codexHome, "plugins", "data", `codex-envoy-${CODEX_MARKET}`);
  const record = (): { session_id: string; transcript_path: string | null } | undefined => {
    const newest = filesUnder(records, "codex-sessions/*.json")
      .map((file) => ({ file, at: statSync(file).mtimeMs }))
      .sort((a, b) => a.at - b.at)
      .at(-1);
    return newest === undefined ? undefined : JSON.parse(readFileSync(newest.file, "utf8"));
  };
  const output = new Tail();
  return {
    async start({ prompt, resume, env }) {
      const decoder = new TextDecoder();
      const terminal = new Bun.Terminal({
        cols: 110,
        rows: 32,
        data(pty, bytes) {
          const text = decoder.decode(bytes, { stream: true });
          output.add(text);
          if (text.includes("\u001b[6n")) pty.write("\u001b[1;1R");
          if (text.includes("\u001b[c")) pty.write("\u001b[?1;2c");
        },
      });
      const child = Bun.spawn(
        [
          binary,
          "--no-daemon",
          "-m",
          "standin-model",
          "--dangerously-bypass-hook-trust",
          "--dangerously-bypass-approvals-and-sandbox",
          "-C",
          work,
          ...(resume === undefined ? [] : ["resume", resume]),
          prompt,
        ],
        { cwd: work, env: { ...environment, TERM: "xterm-256color", ...env }, terminal }
      );
      cleanup.push(async () => {
        child.kill("SIGKILL");
        await child.exited;
        terminal.close();
      });
      return child;
    },
    session: async () => record()?.session_id,
    async shown() {
      const transcript = record()?.transcript_path;
      if (transcript === undefined || transcript === null) return [];
      const read = transcriptReader();
      const shown = new Map<string, string>();
      for (const event of (await rowsOf([transcript])).flatMap(read)) {
        if (event.kind === "user") shown.set(event.id, event.text);
        if (event.kind === "event" && event.origin === "Codex hook") {
          shown.set(event.id, event.content ?? "");
        }
      }
      return [...shown.values()].filter(isShown);
    },
    output: () => output.toString(),
  };
}

export const programs = { omp, claude, codex } as const;

function processes(): Map<number, { readonly parent: number; readonly ended: boolean }> {
  const found = new Map<number, { readonly parent: number; readonly ended: boolean }>();
  for (const name of readdirSync("/proc")) {
    if (!/^\d+$/.test(name)) continue;
    let stat: string;
    try {
      stat = readFileSync(`/proc/${name}/stat`, "utf8");
    } catch {
      continue;
    }
    const [state, parent] = stat.slice(stat.lastIndexOf(")") + 2).split(" ");
    found.set(Number(name), { parent: Number(parent), ended: state === "Z" || state === "X" });
  }
  return found;
}

export function processTree(root: number): number[] {
  const table = processes();
  const tree = [root];
  for (const pid of tree) {
    for (const [child, { parent }] of table) if (parent === pid) tree.push(child);
  }
  return tree;
}

export function stillRunning(pids: readonly number[]): number[] {
  const table = processes();
  return pids.filter((pid) => table.get(pid)?.ended === false);
}
