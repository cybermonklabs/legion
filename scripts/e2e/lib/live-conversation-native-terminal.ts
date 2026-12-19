import { randomUUID } from "node:crypto";
import { access, mkdir, mkdtemp, readFile, realpath, rm, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { stripVTControlCharacters } from "node:util";
import {
  nativeMentionEntries,
  nativeMentionNames,
  nativeMentionWords,
} from "./live-conversation-native-inputs";
import { fields, fixturePng, Journal, text, waitFor } from "./live-conversation-runtime";

const resourceServer = "nativefixture";
const resourceUri = "test://conversation/readme";
export const nativeResourcePrompt = `Please review @${resourceServer}:${resourceUri}`;
export const nativeResourceMarker = "CONVERSATION-CENSUS-MCP";
export const nativeResourceReply = "NATIVE-RESOURCE-ACK";
export const nativeInstructionsMarker = "CONVERSATION-TTY-ROOT-MEMORY";

/**
 * A loopback model for a terminal whose turns need an answer but no script: every Messages
 * request is answered `reply`, streamed where it asks for a stream, and any other request 404.
 * `requests` counts the Messages requests, so a caller can show that an input asked the model
 * nothing.
 */
export function startStandInModel(reply: string): {
  url: string;
  requests(): number;
  stop(): void;
} {
  let requests = 0;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      if (request.method !== "POST" || new URL(request.url).pathname !== "/v1/messages") {
        return new Response("Not a Messages request", { status: 404 });
      }
      const data = fields(await request.json());
      const id = `msg_stand_in_${++requests}`;
      const message = {
        id,
        type: "message",
        role: "assistant",
        model: text(data.model),
        stop_sequence: null,
        usage: { input_tokens: 5, output_tokens: 1 },
      };
      if (data.stream !== true) {
        return Response.json({
          ...message,
          content: [{ type: "text", text: reply }],
          stop_reason: "end_turn",
        });
      }
      const events = [
        { type: "message_start", message: { ...message, content: [], stop_reason: null } },
        { type: "content_block_start", index: 0, content_block: { type: "text", text: "" } },
        { type: "content_block_delta", index: 0, delta: { type: "text_delta", text: reply } },
        { type: "content_block_stop", index: 0 },
        {
          type: "message_delta",
          delta: { stop_reason: "end_turn", stop_sequence: null },
          usage: { output_tokens: 1 },
        },
        { type: "message_stop" },
      ];
      return new Response(
        events.map((event) => `event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`).join(""),
        { headers: { "content-type": "text/event-stream" } }
      );
    },
  });
  return {
    url: `http://127.0.0.1:${server.port}`,
    requests: () => requests,
    stop: () => void server.stop(true),
  };
}

/**
 * The model the served stack's sessions run on, as `envoy-session-delivery.sh` hands it to them:
 * the caller's `ANTHROPIC_BASE_URL`, the key in `SESSION_DELIVERY_MODEL_KEY_FILE` (by default the
 * model gateway's key every role pod mounts) and `SESSION_DELIVERY_MODEL`, `claude-haiku-4-5` by
 * default.
 */
export type ModelProvider = { url: string; key: string; model: string };

/** `ModelProvider` from `env`, refused where it names no base URL or its key file is empty. */
export async function servedModelProvider(
  env: Record<string, string | undefined>
): Promise<ModelProvider> {
  const url = env.ANTHROPIC_BASE_URL;
  if (!url) throw new Error("A terminal on the served model needs ANTHROPIC_BASE_URL");
  const file = env.SESSION_DELIVERY_MODEL_KEY_FILE || "/var/run/model-gateway-key/key";
  const key = (await readFile(file, "utf8")).trim();
  if (key === "") throw new Error(`The model key file ${file} is empty`);
  return { url, key, model: env.SESSION_DELIVERY_MODEL || "claude-haiku-4-5" };
}

/** What a person does at a terminal (`personInputs`). */
export type PersonInputs = {
  /** Types `prompt` and, once the terminal shows it, presses Return. */
  submit(prompt: string): Promise<void>;
  /** Pastes `text` as a terminal pastes it, in one bracketed paste, and presses Return once the
   *  composer holds it. */
  paste(text: string): Promise<void>;
  /** Writes `sequence` to the terminal, as a person presses those keys. */
  keys(sequence: string): void;
  /** The words the terminal drew of late, without its control sequences. */
  screen(): string;
};

/** A started Claude Code terminal (`startNativeTerminal`). */
export type NativeTerminal = PersonInputs & {
  id: string;
  cwd: string;
  journal: Journal;
  stop(): Promise<void>;
};

/** A pseudo-terminal a program draws in (`drawnTerminal`). */
export type DrawnTerminal = {
  tty: Bun.Terminal;
  /** The last 10,000 characters the program drew, without control sequences. */
  drawn(): string;
  /** Forgets what was drawn so far. */
  clear(): void;
  /** Whether the program has drawn what `ready` waits for, at any time since it started. */
  ready(): boolean;
};

/** A pseudo-terminal of 120 columns by 44 rows, which keeps what the program draws, and notes
 *  once the words it drew, white space left out, pass `ready`. */
export function drawnTerminal(ready: (visible: string) => boolean): DrawnTerminal {
  let output = "";
  let seen = false;
  const decoder = new TextDecoder();
  const tty = new Bun.Terminal({
    cols: 120,
    rows: 44,
    data(_terminal, bytes) {
      output = (output + decoder.decode(bytes, { stream: true })).slice(-10_000);
      seen ||= ready(stripVTControlCharacters(output).replaceAll(/\s/g, ""));
    },
  });
  return {
    tty,
    drawn: () => stripVTControlCharacters(output),
    clear: () => {
      output = "";
    },
    ready: () => seen,
  };
}

/**
 * What a person does at `terminal` (`what` names it in a wait), where `check` throws once the
 * program stopped. A program can leave a combined text and Return write in its composer, so each
 * input waits for the terminal to show it before Return goes on its own; each input is made once.
 */
export function personInputs(
  terminal: DrawnTerminal,
  check: () => void,
  what: string,
  signal: AbortSignal
): PersonInputs {
  const made = new Set<string>();
  const once = (input: string) => {
    check();
    if (made.has(input)) throw new Error(`${what} was already given this input`);
    made.add(input);
    terminal.clear();
  };
  const enter = async (shown: string, holds: (visible: string) => boolean) => {
    await waitFor(
      `${what} to show ${shown}`,
      async () => {
        check();
        return holds(terminal.drawn().replaceAll(/\s/g, "")) ? true : undefined;
      },
      35_000,
      signal
    );
    check();
    terminal.tty.write("\r");
  };
  return {
    async submit(prompt) {
      once(prompt);
      const expected = prompt.replaceAll(/\s/g, "");
      terminal.tty.write(prompt);
      await enter("the typed line", (visible) => visible.includes(expected));
    },
    async paste(text) {
      once(text);
      const expected = text.replaceAll(/\s/g, "");
      terminal.tty.write(`\x1b[200~${text}\x1b[201~`);
      // A long paste stands in the composer as its placeholder until it is sent.
      await enter(
        "the pasted block",
        (visible) => visible.includes(expected) || /\[Pasted|\[paste/i.test(visible)
      );
    },
    keys(sequence) {
      check();
      terminal.tty.write(sequence);
    },
    screen: () => terminal.drawn(),
  };
}

/**
 * Start the rig's already installed Claude Code pin without the caller's HOME or credentials but
 * `provider`'s key. Every fixture runs a person's `!` command without a model turn after it
 * (`respondToBashCommands`). The model is a loopback stand-in at `modelUrl`, or, with
 * `provider`, the served stack's model at `modelUrl`, under that provider's key and model.
 */
export async function startNativeTerminal(options: {
  scratch: string;
  cli: string;
  plugin: string;
  envoyConfig: string;
  modelUrl: string;
  provider?: Omit<ModelProvider, "url">;
  fixture: "resource" | "mentions" | "history";
  signal: AbortSignal;
}): Promise<NativeTerminal> {
  const { scratch, cli, plugin, envoyConfig, modelUrl, provider, fixture, signal } = options;
  const url = new URL(modelUrl);
  if (
    (url.protocol !== "http:" && url.protocol !== "https:") ||
    (provider === undefined &&
      url.hostname !== "[::1]" &&
      !/^127\.(?:\d{1,3}\.){2}\d{1,3}$/.test(url.hostname)) ||
    url.username ||
    url.password
  ) {
    throw new Error(
      provider === undefined
        ? "The native terminal's stand-in model must use a credential-free HTTP(S) loopback URL"
        : "The native terminal's model must use a credential-free HTTP(S) URL"
    );
  }
  signal.throwIfAborted();
  const root = await mkdtemp(join(await realpath(scratch), `cc-${fixture}.`));
  let terminal: Bun.Terminal | undefined;
  let child: Bun.Subprocess | undefined;
  let stopping: Promise<void> | undefined;

  const onAbort = () => {
    // Startup or the caller's finally awaits this same cleanup promise.
    void stop().catch(() => undefined);
  };
  function stop(): Promise<void> {
    stopping ??= cleanup();
    return stopping;
  }
  async function cleanup(): Promise<void> {
    signal.removeEventListener("abort", onAbort);
    try {
      if (child) {
        // The stdio MCP processes can outlive Claude briefly. Kill the whole isolated group.
        try {
          process.kill(-child.pid, "SIGKILL");
        } catch (error) {
          if ((error as NodeJS.ErrnoException).code !== "ESRCH") throw error;
          if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL");
        }
        await child.exited;
      }
    } finally {
      terminal?.close();
      await rm(root, { recursive: true, force: true });
    }
  }

  try {
    const id = randomUUID();
    const cwd = join(root, "cwd");
    const config = join(root, "config");
    const memory = join(root, "memory");
    const mcp = join(config, "mcp.json");
    const listed = join(root, "resources-listed");
    const pluginDir = resolve(plugin);
    // Match the pin's journal directory encoding, using its physical cwd (no symlink aliases).
    const journal = new Journal(
      join(config, "projects", cwd.replaceAll(/[^a-zA-Z0-9]/g, "-"), `${id}.jsonl`)
    );
    // Claude Code asks nothing of a custom key whose last 20 characters it holds as approved.
    const key = provider?.key ?? "synthetic-test-key-local-no-credential";
    const state = JSON.stringify({
      hasCompletedOnboarding: true,
      numStartups: 3,
      projects: { [cwd]: { hasTrustDialogAccepted: true } },
      customApiKeyResponses: { approved: [key.slice(-20)], rejected: [] },
    });
    const envoy = await readFile(envoyConfig, { signal });
    await mkdir(cwd);
    await mkdir(config);
    if (fixture === "resource") await mkdir(memory);
    if (fixture === "mentions") {
      const directory = resolve(cwd, nativeMentionNames.directory);
      await mkdir(directory, { recursive: true });
      await Promise.all([
        writeFile(resolve(cwd, nativeMentionNames.fit), nativeMentionWords.fit),
        writeFile(resolve(cwd, nativeMentionNames.long), nativeMentionWords.long),
        writeFile(resolve(cwd, nativeMentionNames.image), Buffer.from(fixturePng, "base64")),
        ...nativeMentionEntries.map((name) => writeFile(join(directory, name), "")),
      ]);
    }
    const privateFile = { mode: 0o600 };
    await Promise.all([
      writeFile(join(root, ".claude.json"), state, privateFile),
      writeFile(join(config, ".claude.json"), state, privateFile),
      writeFile(join(config, "envoy.json"), envoy, privateFile),
      writeFile(
        join(config, "settings.json"),
        JSON.stringify({
          // Each phase's earlier turns pad its history with `!` commands that ask no model.
          respondToBashCommands: false,
          ...(fixture === "resource"
            ? { autoMemoryEnabled: true, autoMemoryDirectory: memory }
            : { autoMemoryEnabled: false }),
        }),
        privateFile
      ),
      ...(fixture === "resource"
        ? [
            writeFile(
              join(memory, "MEMORY.md"),
              `Use ${nativeInstructionsMarker} in this fixture.\n`
            ),
          ]
        : []),
      writeFile(
        mcp,
        JSON.stringify({
          mcpServers: {
            legion: {
              command: process.execPath,
              args: [join(pluginDir, "dist/envoy-channel.js")],
              env: { CLAUDE_PLUGIN_DATA: join(config, "envoy-plugin-data") },
            },
            ...(fixture === "resource" && {
              [resourceServer]: {
                command: process.execPath,
                args: [
                  join(import.meta.dir, "live-conversation-native-mcp.ts"),
                  resourceUri,
                  nativeResourceMarker,
                  listed,
                ],
              },
            }),
          },
        }),
        privateFile
      ),
    ]);
    signal.throwIfAborted();

    const drawn = drawnTerminal((visible) => /forshortcuts|shift\+tab/.test(visible));
    const tty = drawn.tty;
    terminal = tty;
    const running = Bun.spawn(
      [
        resolve(cli),
        "--session-id",
        id,
        "--strict-mcp-config",
        "--mcp-config",
        mcp,
        "--plugin-dir",
        pluginDir,
        "--model",
        provider?.model ?? "claude-sonnet-4-6",
        ...(fixture === "mentions" ? ["--add-dir", join(root, "outside")] : []),
      ],
      {
        cwd,
        detached: true,
        terminal: tty,
        env: {
          PATH: process.env.PATH,
          HOME: root,
          TMPDIR: root,
          CLAUDE_CONFIG_DIR: config,
          CLAUDE_PROJECT_DIR: cwd,
          TERM: "xterm-256color",
          ENVOY_SESSION_TITLE: `Native terminal ${fixture} fixture`,
          ENVOY_HEARTBEAT_MS: "1000",
          ANTHROPIC_BASE_URL: url.href,
          ANTHROPIC_API_KEY: key,
          DISABLE_AUTOUPDATER: "1",
          DISABLE_TELEMETRY: "1",
          DISABLE_ERROR_REPORTING: "1",
          DISABLE_NON_ESSENTIAL_MODEL_CALLS: "1",
          // A rig that runs Claude Code through bunx keeps its package cache where the run put it.
          ...(process.env.BUN_INSTALL_CACHE_DIR === undefined
            ? {}
            : { BUN_INSTALL_CACHE_DIR: process.env.BUN_INSTALL_CACHE_DIR }),
        },
      }
    );
    child = running;
    signal.addEventListener("abort", onAbort, { once: true });

    await waitFor(
      fixture === "resource"
        ? "the Claude Code terminal prompt and the MCP resource catalogue"
        : "the Claude Code terminal prompt",
      async () => {
        const exit = running.exitCode ?? running.signalCode;
        if (exit !== null || tty.closed) {
          throw new Error(
            `Claude Code closed its terminal during startup (${exit ?? "no status"})`
          );
        }
        if (!drawn.ready()) return undefined;
        if (fixture !== "resource") return true;
        try {
          await access(listed);
          return true;
        } catch (error) {
          if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
          return undefined;
        }
      },
      35_000,
      signal
    );

    function assertRunning(): void {
      signal.throwIfAborted();
      if (stopping || tty.closed || running.exitCode !== null || running.signalCode !== null) {
        throw new Error("The native terminal has stopped");
      }
    }

    return {
      id,
      cwd,
      journal,
      ...personInputs(drawn, assertRunning, "the Claude Code terminal", signal),
      stop,
    };
  } catch (error) {
    await stop();
    throw error;
  }
}
