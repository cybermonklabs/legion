import { spawn } from "node:child_process";
import { appendFileSync } from "node:fs";
import { cp, mkdir, mkdtemp, rm } from "node:fs/promises";
import { join } from "node:path";
import { createInterface } from "node:readline";
import type { FileSink } from "bun";
import { fields, Journal, waitFor } from "./live-conversation-runtime";
import {
  askCommand,
  type Case,
  envValue,
  inbox,
  quote,
  type Rig,
  removeHook,
  requireCase,
  sessionEnv,
} from "./no-native-ask-common";
import { anthropicFixture, finished, options, question } from "./no-native-ask-model";

type Variant =
  | "bridge"
  | "bridge-control"
  | "bridge-off"
  | "tmux"
  | "tmux-control"
  | "pane"
  | "pane-control"
  | "pane-off";
const denial = "Dispatch is on in this session, so Claude Code's AskUserQuestion is off";

async function launcher(rig: Rig): Promise<string> {
  const daemon = join(rig.root, "packages/daemon");
  const temporary = await mkdtemp(join(daemon, "no-native-ask."));
  const output = join(rig.work, "claude-launch-argv");
  try {
    await Bun.write(
      join(temporary, "main.go"),
      `package main
import (
  "encoding/json"
  "os"
  "github.com/sjawhar/legion/daemon/internal/claudelaunch"
)
func main() {
  a := os.Args[1:]
  argv := claudelaunch.Argv(claudelaunch.Paths{Legion: a[0], Claude: a[1], PluginDir: a[2]}, claudelaunch.Args{Role: "implementer", MCPConfig: a[3], Session: a[4], PromptFile: a[5], Model: "claude-haiku-4-5"})
  if err := json.NewEncoder(os.Stdout).Encode(argv); err != nil { panic(err) }
}
`
    );
    const built = Bun.spawnSync(
      ["go", "build", "-o", output, `./${temporary.slice(daemon.length + 1)}`],
      { cwd: daemon }
    );
    requireCase(
      built.exitCode === 0,
      `Could not build the managed Claude launcher reader: ${built.stderr.toString()}`
    );
    return output;
  } finally {
    await rm(temporary, { recursive: true });
  }
}

async function tap(claude: string, trace: string, args: string[]): Promise<number> {
  const child = spawn(claude, args, { stdio: ["inherit", "pipe", "inherit"] });
  const exited = Promise.withResolvers<number>();
  child.once("error", exited.reject);
  child.once("close", (code) => exited.resolve(code ?? 1));
  for await (const line of createInterface({ input: child.stdout })) {
    appendFileSync(trace, `${line}\n`);
    if (!process.stdout.write(`${line}\n`)) {
      const drained = Promise.withResolvers<void>();
      process.stdout.once("drain", drained.resolve);
      await drained.promise;
    }
  }
  return exited.promise;
}

if (import.meta.main && process.argv[2] === "tap") {
  const [, , , claude, trace, ...args] = process.argv;
  requireCase(claude && trace, "Claude tap needs the executable and a trace file");
  process.exitCode = await tap(claude, trace, args);
}

export async function claudeCases(rig: Rig): Promise<Case[]> {
  const claude = envValue("LEGION_TEST_CLAUDE");
  const tmux = Bun.which("tmux");
  requireCase(tmux, "Claude pane cases need tmux");
  const argvCommand = await launcher(rig);
  const plugin = join(rig.work, "claude-envoy");
  const controlPlugin = join(rig.work, "claude-no-hook");
  await cp(plugin, controlPlugin, { recursive: true });
  await removeHook(join(controlPlugin, "hooks/hooks.json"), "AskUserQuestion");

  async function run(variant: Variant) {
    const label = `claude-${variant}`;
    const direct = variant.startsWith("pane");
    const inTmux = direct || variant.startsWith("tmux");
    const dispatch = !variant.endsWith("-off");
    const launcherControl = variant === "bridge-control" || variant === "tmux-control";
    const path = join(rig.work, label);
    const baseEnv = await sessionEnv(rig, path, dispatch);
    const config = join(path, "config");
    const cwd = join(path, "cwd");
    const evidence = join(path, "stream.jsonl");
    const tapBin = join(path, "claude-tap");
    const marker = `Dispatch rehearsal question ${label} ${crypto.randomUUID()}`;
    const prompt = `Run ${label}`;
    const id = crypto.randomUUID();
    const pickedPlugin = variant === "pane-control" ? controlPlugin : plugin;
    const mcp = join(path, "mcp.json");
    const instructions = join(path, "instructions.txt");
    await mkdir(config);
    await Bun.write(
      join(config, ".claude.json"),
      JSON.stringify({
        hasCompletedOnboarding: true,
        projects: { [cwd]: { hasTrustDialogAccepted: true } },
      })
    );
    await Bun.write(
      join(baseEnv.HOME, ".claude.json"),
      JSON.stringify({
        hasCompletedOnboarding: true,
        projects: { [cwd]: { hasTrustDialogAccepted: true } },
      })
    );
    await Bun.write(
      join(config, "settings.json"),
      JSON.stringify({ skipDangerousModePermissionPrompt: true })
    );
    await Bun.write(
      mcp,
      JSON.stringify({
        mcpServers: {
          legion: {
            command: process.execPath,
            args: [join(pickedPlugin, "dist/envoy-channel.js")],
            env: { CLAUDE_PLUGIN_DATA: join(config, "envoy-plugin-data") },
          },
        },
      })
    );
    await Bun.write(instructions, "This session runs a local rehearsal fixture.\n");
    await Bun.write(
      tapBin,
      `#!/bin/sh\nexec ${quote(process.execPath)} ${quote(import.meta.path)} tap ${quote(claude)} ${quote(evidence)} "$@"\n`
    );
    requireCase(
      Bun.spawnSync(["chmod", "700", tapBin]).exitCode === 0,
      "Cannot make the stream tap executable"
    );
    let argv: string[];
    if (direct) {
      argv = [
        claude,
        "--plugin-dir",
        pickedPlugin,
        "--permission-mode",
        "bypassPermissions",
        "--model",
        "claude-haiku-4-5",
        "--session-id",
        id,
        "--strict-mcp-config",
        "--mcp-config",
        mcp,
      ];
    } else {
      const out = Bun.spawnSync([
        argvCommand,
        join(rig.work, "bin/legion"),
        tapBin,
        pickedPlugin,
        mcp,
        id,
        instructions,
      ]);
      requireCase(
        out.exitCode === 0,
        `Managed launcher did not produce its command: ${out.stderr.toString()}`
      );
      argv = JSON.parse(out.stdout.toString());
      if (launcherControl || !dispatch) {
        const index = argv.indexOf("--disallowed-tools");
        requireCase(
          index >= 0 && argv[index + 1] === "AskUserQuestion",
          "Could not remove only the managed AskUserQuestion flag"
        );
        argv.splice(index, 2);
      }
    }
    await Bun.write(join(path, "argv.json"), JSON.stringify(argv));
    const model = anthropicFixture(
      {
        prompt,
        command: askCommand(rig, marker),
        tool: "AskUserQuestion",
        input: {
          questions: [{ question, header: "Rehearsal", options, multiSelect: false }],
        },
        log: join(path, "model.jsonl"),
      },
      "Bash"
    );
    const runtime = await mkdtemp("/tmp/nac.");
    const env = {
      ...baseEnv,
      CLAUDE_CONFIG_DIR: config,
      CLAUDE_PROJECT_DIR: cwd,
      XDG_RUNTIME_DIR: runtime,
      TMPDIR: runtime,
      ANTHROPIC_BASE_URL: model.url,
      ANTHROPIC_API_KEY: "synthetic-loopback",
      DISABLE_NON_ESSENTIAL_MODEL_CALLS: "1",
      DISABLE_AUTOUPDATER: "1",
      CLAUDE_CODE_DISABLE_CRON: "1",
      LEGION_ROLE: "implementer",
      LEGION_ISSUE: "LINUX-2501",
    };
    const socket = `native-ask-${id}`;
    const tmuxRun = (...args: string[]) => {
      const result = Bun.spawnSync([tmux, "-L", socket, "-f", "/dev/null", ...args], { env, cwd });
      requireCase(result.exitCode === 0, `tmux ${args[0]}: ${result.stderr.toString()}`);
      return result.stdout.toString();
    };
    let bridgeInput: FileSink | undefined;
    let stopBridge: (() => Promise<void>) | undefined;
    let paneStarted = false;
    async function submit(message: string) {
      if (inTmux) {
        tmuxRun("send-keys", "-t", "proof", "-l", message);
        tmuxRun("send-keys", "-t", "proof", "Enter");
      } else if (bridgeInput) {
        bridgeInput.write(`${message}\n`);
        await bridgeInput.flush();
      }
    }
    const journal = new Journal(evidence);
    try {
      if (inTmux) {
        tmuxRun(
          "new-session",
          "-d",
          "-s",
          "proof",
          "-x",
          "200",
          "-y",
          "45",
          "-c",
          cwd,
          argv.map(quote).join(" ")
        );
        paneStarted = true;
        if (direct) {
          await waitFor(
            `${label} prompt`,
            async () => {
              const screen = tmuxRun("capture-pane", "-p", "-t", "proof");
              if (screen.includes("Yes, I trust this folder"))
                tmuxRun("send-keys", "-t", "proof", "Down", "Enter");
              if (screen.includes("New MCP server found"))
                tmuxRun("send-keys", "-t", "proof", "Enter");
              if (screen.includes("Do you want to use this API key?"))
                tmuxRun("send-keys", "-t", "proof", "Up", "Enter");
              if (screen.includes("Yes, I accept") && screen.includes("Bypass Permissions"))
                tmuxRun("send-keys", "-t", "proof", "Down", "Enter");
              return (
                screen.includes("shift+tab to cycle") ||
                screen.includes("? for shortcuts") ||
                screen.includes("bypass permissions") ||
                undefined
              );
            },
            120_000
          );
        }
      } else {
        const child = Bun.spawn(argv, {
          cwd,
          env,
          stdin: "pipe",
          stdout: Bun.file(join(path, "bridge.log")),
          stderr: Bun.file(join(path, "stderr.log")),
        });
        bridgeInput = child.stdin;
        stopBridge = async () => {
          bridgeInput?.end();
          if (child.exitCode === null) child.kill();
          await child.exited;
        };
      }
      await submit(
        direct
          ? prompt
          : JSON.stringify({ type: "prompt", id: crypto.randomUUID(), message: prompt })
      );
      let dialog = false;
      const records = await waitFor(
        `${label} completed turn`,
        async () => {
          if (direct) {
            const screen = tmuxRun("capture-pane", "-p", "-t", "proof");
            if (
              !dialog &&
              screen.includes(question) &&
              screen.includes("Blue") &&
              screen.includes("Green")
            ) {
              await Bun.write(join(path, "dialog.txt"), screen);
              dialog = true;
              tmuxRun("send-keys", "-t", "proof", "Enter");
            } else if (dialog && screen.includes("Submit answers")) {
              tmuxRun("send-keys", "-t", "proof", "Enter");
            }
            return screen.includes(finished) ? [] : undefined;
          }
          const rows = await journal.read();
          const done = rows.findIndex(
            (row) => row.type === "assistant" && JSON.stringify(row).includes(finished)
          );
          return done >= 0 && rows.slice(done).some((row) => row.type === "result")
            ? rows
            : undefined;
        },
        120_000
      );
      const answered = model.requests.find((row) => row.nativeResult)?.nativeResult;
      requireCase(
        answered && model.requests.some((row) => row.dispatchResult),
        "Claude Code did not reach both scripted tool results"
      );
      const receipt = await inbox(rig, marker, dispatch);
      if (direct) {
        if (variant === "pane") {
          requireCase(
            !dialog && answered.includes(denial),
            `Expected a hook denial without a dialog, got ${answered}`
          );
          return `dialog=absent hook=denied ${receipt}`;
        }
        requireCase(dialog, "The interactive Claude Code pane did not show the question");
        return `${variant === "pane-control" ? "control=failed-on-native-dialog " : ""}dialog=seen ${receipt}`;
      }
      const init = records.find((row) => row.type === "system" && row.subtype === "init");
      requireCase(
        Array.isArray(init?.tools) && init.tools.includes("Bash"),
        "The native init message contains no tool list with Bash"
      );
      requireCase(
        init.tools.includes("AskUserQuestion") === (launcherControl || !dispatch),
        "Unexpected AskUserQuestion offer in Claude Code init"
      );
      requireCase(
        records.some((row) => row.type === "assistant" && JSON.stringify(row).includes(finished)),
        "Claude Code did not finish the scripted turn"
      );
      const native = records.some(
        (row) =>
          row.type === "control_request" &&
          fields(row.request).subtype === "can_use_tool" &&
          fields(row.request).tool_name === "AskUserQuestion" &&
          JSON.stringify(row).includes(question)
      );
      requireCase(
        native === !dispatch,
        `Expected native Claude control request=${!dispatch}, saw ${native}`
      );
      if (launcherControl)
        requireCase(
          answered.includes(denial),
          "The launcher control lost the independent hook denial"
        );
      return `${launcherControl ? "control=failed-on-offered-ask " : ""}offered=${launcherControl || !dispatch ? "AskUserQuestion" : "absent"} request=${native ? "seen" : "absent"} ${receipt}`;
    } finally {
      try {
        if (paneStarted) tmuxRun("kill-server");
        await stopBridge?.();
      } finally {
        await model.close();
        await rm(runtime, { recursive: true });
      }
    }
  }

  return (
    [
      "bridge-control",
      "tmux-control",
      "pane-control",
      "bridge-off",
      "pane-off",
      "bridge",
      "tmux",
      "pane",
    ] as const
  ).map((variant) => ({
    name: `claude-${variant}`,
    run: () => run(variant),
  }));
}
