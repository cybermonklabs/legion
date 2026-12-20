import { copyFile, mkdir, mkdtemp, readdir, realpath, rm, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import {
  drawnTerminal,
  type ModelProvider,
  type PersonInputs,
  personInputs,
} from "./live-conversation-native-terminal";
import { Journal, waitFor } from "./live-conversation-runtime";

/** A started interactive Oh My Pi (`startPiTerminal`). */
export type PiTerminal = PersonInputs & {
  /** The session's id, which its file's name ends in, and the file the TUI writes. */
  session(): Promise<{ id: string; journal: Journal }>;
  stop(): Promise<void>;
};

/**
 * The words of a model's id that Oh My Pi's status line shows of it once the terminal is ready:
 * `claude-haiku-4-5` shows as Haiku.
 */
export function modelWords(model: string): string[] {
  return model
    .split("-")
    .filter((word) => /^[a-z]+$/.test(word) && word !== "claude")
    .map((word) => word.toLowerCase());
}

/**
 * Oh My Pi as a person runs it, its own terminal UI in a pseudo-terminal, with this run's pi-envoy
 * (`plugin`) and the conversation test extension, on the served stack's model (`provider`), in a
 * HOME of its own whose `.config/legion/envoy.json` is the stack's Oh My Pi's (`envoyConfig`), so
 * it registers with the served stack as that session does. Its first-run setup is recorded as done
 * (`setupVersion`, Oh My Pi's current setup version 3), so the terminal opens at its prompt, ready
 * once its status line names the model. It runs no rules, skills or thinking, and no tools unless
 * `tools` asks for Oh My Pi's built-in ones, so each turn asks the model little. The TUI writes its
 * session file at its first message, which `session` waits for.
 */
export async function startPiTerminal(options: {
  scratch: string;
  omp: string;
  plugin: string;
  envoyConfig: string;
  provider: ModelProvider;
  signal: AbortSignal;
  /** Oh My Pi's built-in tools, `ask` among them, which the terminal otherwise runs without. */
  tools?: boolean;
}): Promise<PiTerminal> {
  const { scratch, omp, plugin, envoyConfig, provider, signal } = options;
  signal.throwIfAborted();
  const root = await mkdtemp(join(await realpath(scratch), "pi-terminal."));
  let child: Bun.Subprocess | undefined;
  let tty: Bun.Terminal | undefined;
  let stopping: Promise<void> | undefined;
  const onAbort = () => {
    void stop().catch(() => undefined);
  };
  function stop(): Promise<void> {
    stopping ??= (async () => {
      signal.removeEventListener("abort", onAbort);
      try {
        if (child) {
          try {
            process.kill(-child.pid, "SIGKILL");
          } catch (error) {
            if ((error as NodeJS.ErrnoException).code !== "ESRCH") throw error;
            if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL");
          }
          await child.exited;
        }
      } finally {
        tty?.close();
        await rm(root, { recursive: true, force: true });
      }
    })();
    return stopping;
  }
  try {
    const home = join(root, "home");
    const cwd = join(root, "cwd");
    const sessions = join(root, "sessions");
    const overlay = join(root, "settings.yaml");
    await mkdir(join(home, ".config", "legion"), { recursive: true });
    await Promise.all([mkdir(cwd), mkdir(sessions), mkdir(join(root, "tmp"))]);
    await copyFile(envoyConfig, join(home, ".config", "legion", "envoy.json"));
    await writeFile(overlay, "setupVersion: 3\n", { mode: 0o600 });
    const words = modelWords(provider.model);
    const drawn = drawnTerminal((visible) => {
      const shown = visible.toLowerCase();
      return words.length > 0 && words.every((word) => shown.includes(word));
    });
    tty = drawn.tty;
    const running = Bun.spawn(
      [
        resolve(omp),
        "--model",
        `anthropic/${provider.model}`,
        "--cwd",
        cwd,
        "--session-dir",
        sessions,
        "--config",
        overlay,
        "--thinking",
        "off",
        "--no-extensions",
        "--no-rules",
        "--no-skills",
        "--no-lsp",
        ...(options.tools ? [] : ["--no-tools"]),
        "--no-title",
        "-e",
        resolve(plugin),
        "-e",
        join(import.meta.dir, "live-conversation-pi.ts"),
      ],
      {
        cwd,
        detached: true,
        terminal: tty,
        env: {
          PATH: process.env.PATH,
          HOME: home,
          TMPDIR: join(root, "tmp"),
          LANG: "C.UTF-8",
          TERM: "xterm-256color",
          OMP_SESSION_STORAGE: "file",
          ENVOY_HEARTBEAT_MS: "1000",
          ANTHROPIC_BASE_URL: provider.url,
          ANTHROPIC_API_KEY: provider.key,
        },
      }
    );
    child = running;
    signal.addEventListener("abort", onAbort, { once: true });
    const check = () => {
      signal.throwIfAborted();
      if (
        stopping ||
        drawn.tty.closed ||
        running.exitCode !== null ||
        running.signalCode !== null
      ) {
        throw new Error("The Oh My Pi terminal has stopped");
      }
    };
    await waitFor(
      "the Oh My Pi terminal to name its model",
      async () => {
        check();
        return drawn.ready() ? true : undefined;
      },
      60_000,
      signal
    );
    let opened: { id: string; journal: Journal } | undefined;
    return {
      ...personInputs(drawn, check, "the Oh My Pi terminal", signal),
      async session() {
        opened ??= await waitFor(
          "the Oh My Pi terminal's session file",
          async () => {
            check();
            const [name, ...more] = (await readdir(sessions)).filter((file) =>
              file.endsWith(".jsonl")
            );
            if (name === undefined) return undefined;
            if (more.length > 0) throw new Error(`${sessions} holds more than one session file`);
            const id = /_([0-9a-f-]{36})\.jsonl$/.exec(name)?.[1];
            if (id === undefined) throw new Error(`${name} names no session id`);
            return { id, journal: new Journal(join(sessions, name)) };
          },
          120_000,
          signal
        );
        return opened;
      },
      stop,
    };
  } catch (error) {
    await stop();
    throw error;
  }
}
