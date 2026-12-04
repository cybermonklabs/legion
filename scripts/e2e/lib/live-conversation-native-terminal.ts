import { randomUUID } from "node:crypto";
import { access, mkdir, mkdtemp, readFile, realpath, rm, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { stripVTControlCharacters } from "node:util";
import { Journal, waitFor } from "./live-conversation-runtime";

const resourceServer = "nativefixture";
const resourceUri = "test://conversation/readme";
export const nativeResourcePrompt = `Please review @${resourceServer}:${resourceUri}`;
export const nativeResourceMarker = "CONVERSATION-CENSUS-MCP";
export const nativeResourceReply = "NATIVE-RESOURCE-ACK";
export const nativeInstructionsMarker = "CONVERSATION-TTY-ROOT-MEMORY";

/** Start the rig's already installed Claude Code pin without the caller's HOME or credentials. */
export async function startNativeResourceTerminal(options: {
  scratch: string;
  cli: string;
  plugin: string;
  envoyConfig: string;
  modelUrl: string;
  signal: AbortSignal;
}): Promise<{ id: string; journal: Journal; submitResource(): void; stop(): Promise<void> }> {
  const { scratch, cli, plugin, envoyConfig, modelUrl, signal } = options;
  const url = new URL(modelUrl);
  if (
    (url.protocol !== "http:" && url.protocol !== "https:") ||
    (url.hostname !== "[::1]" && !/^127\.(?:\d{1,3}\.){2}\d{1,3}$/.test(url.hostname)) ||
    url.username ||
    url.password
  ) {
    throw new Error("The native resource model must use a credential-free HTTP(S) loopback URL");
  }
  signal.throwIfAborted();
  const root = await mkdtemp(join(await realpath(scratch), "cc-resource."));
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
        // Both stdio MCP processes can outlive Claude briefly. Kill the whole isolated group.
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
    const key = "synthetic-test-key-local-no-credential";
    const state = JSON.stringify({
      hasCompletedOnboarding: true,
      numStartups: 3,
      projects: { [cwd]: { hasTrustDialogAccepted: true } },
      customApiKeyResponses: { approved: [key.slice(-20)], rejected: [] },
    });
    const envoy = await readFile(envoyConfig, { signal });
    await mkdir(cwd);
    await mkdir(config);
    await mkdir(memory);
    const privateFile = { mode: 0o600 };
    await Promise.all([
      writeFile(join(root, ".claude.json"), state, privateFile),
      writeFile(join(config, ".claude.json"), state, privateFile),
      writeFile(join(config, "envoy.json"), envoy, privateFile),
      writeFile(
        join(config, "settings.json"),
        JSON.stringify({ autoMemoryEnabled: true, autoMemoryDirectory: memory }),
        privateFile
      ),
      writeFile(join(memory, "MEMORY.md"), `Use ${nativeInstructionsMarker} in this fixture.\n`),
      writeFile(
        mcp,
        JSON.stringify({
          mcpServers: {
            legion: {
              command: process.execPath,
              args: [join(pluginDir, "dist/envoy-channel.js")],
              env: { CLAUDE_PLUGIN_DATA: join(config, "envoy-plugin-data") },
            },
            [resourceServer]: {
              command: process.execPath,
              args: [
                join(import.meta.dir, "live-conversation-native-mcp.ts"),
                resourceUri,
                nativeResourceMarker,
                listed,
              ],
            },
          },
        }),
        privateFile
      ),
    ]);
    signal.throwIfAborted();

    let atPrompt = false;
    let output = "";
    const decoder = new TextDecoder();
    const tty = new Bun.Terminal({
      cols: 120,
      rows: 44,
      data(_terminal, bytes) {
        if (atPrompt) return;
        output = (output + decoder.decode(bytes, { stream: true })).slice(-10_000);
        const visible = stripVTControlCharacters(output).replaceAll(/\s/g, "");
        atPrompt = /forshortcuts|shift\+tab/.test(visible);
      },
    });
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
        "claude-sonnet-4-6",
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
          ENVOY_SESSION_TITLE: "Native terminal resource fixture",
          ENVOY_HEARTBEAT_MS: "1000",
          ANTHROPIC_BASE_URL: url.href,
          ANTHROPIC_API_KEY: key,
          DISABLE_AUTOUPDATER: "1",
          DISABLE_TELEMETRY: "1",
          DISABLE_ERROR_REPORTING: "1",
          DISABLE_NON_ESSENTIAL_MODEL_CALLS: "1",
        },
      }
    );
    child = running;
    signal.addEventListener("abort", onAbort, { once: true });

    await waitFor(
      "the Claude Code terminal prompt and the MCP resource catalogue",
      async () => {
        const exit = running.exitCode ?? running.signalCode;
        if (exit !== null || tty.closed) {
          throw new Error(
            `Claude Code closed its terminal during startup (${exit ?? "no status"})`
          );
        }
        if (!atPrompt) return undefined;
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

    let submitted = false;
    return {
      id,
      journal,
      submitResource() {
        signal.throwIfAborted();
        if (stopping || tty.closed || running.exitCode !== null || running.signalCode !== null) {
          throw new Error("The native resource terminal has stopped");
        }
        if (submitted) throw new Error("The native resource prompt was already submitted");
        submitted = true;
        tty.write(`${nativeResourcePrompt}\r`);
      },
      stop,
    };
  } catch (error) {
    await stop();
    throw error;
  }
}
