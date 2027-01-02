import { describe, expect, test } from "bun:test";
import { readFile } from "node:fs/promises";
import { relative, resolve } from "node:path";
import { dispatchToolSpecs } from "@legion/contracts";
import {
  COMMANDS_OUTSIDE_THE_SPECS,
  commandFlags,
  commandName,
  parseCommand,
  retiredCommand,
  toolForCommand,
} from "@legion/envoy-client/dispatch-command";
import { shellWords } from "@legion/envoy-client/test/shell-words";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { NO_TRANSPILER_CACHE } from "../../../packages/claude-envoy/tests/transpiler-cache";
import { dispatchBundle, packageRoot } from "../test/command-rig";
import {
  DISPATCH_TOOL_COMMANDS,
  dispatchCommandAllowed,
  dispatchToolRefusal,
} from "@legion/envoy-client/codex-dispatch-tool";

function parseHelpSubcommands(help: string): string[] {
  const lines = help.split("\n");
  const headerIndex = lines.findIndex((line) => line.startsWith("Usage: dispatch "));
  if (headerIndex === -1) throw new Error(`dispatch --help had no Usage line:\n${help}`);
  const names: string[] = [];
  for (const line of lines.slice(headerIndex + 1)) {
    if (line.trim() === "") break;
    const match = /^ {2}([a-z][a-z0-9-]*(?: [a-z][a-z0-9-]*)*)\s{2,}/.exec(line);
    if (match?.[1] === undefined) throw new Error(`unexpected dispatch --help line: ${line}`);
    names.push(match[1]);
  }
  return names;
}

async function readBundledDispatchSubcommands(scratch: string): Promise<string[]> {
  const proc = Bun.spawn([process.execPath, dispatchBundle, "--help"], {
    cwd: scratch,
    env: {
      HOME: scratch,
      PATH: process.env["PATH"] ?? "",
      ...NO_TRANSPILER_CACHE,
    },
    stderr: "pipe",
    stdout: "pipe",
  });
  const [exitCode, stdout, stderr] = await settled(
    "dispatch --help's exit and output",
    Promise.all([proc.exited, new Response(proc.stdout).text(), new Response(proc.stderr).text()])
  );
  if (exitCode !== 0) {
    throw new Error(`dispatch --help exited ${exitCode}: ${stderr || stdout}`);
  }
  return parseHelpSubcommands(stdout);
}

describe("Codex dispatch tool subcommand classification", () => {
  const scratch = temporaryDirectory("codex-dispatch-classify");

  // If this test fails because it is brittle, delete it.
  test("classifies every subcommand of bundled dispatch.js under process, sign-in, host-file and secret rules", async () => {
    const cliSubcommands = await readBundledDispatchSubcommands(scratch);
    const specSubcommands = [
      ...dispatchToolSpecs.map((spec) => commandName(spec.name)),
      ...COMMANDS_OUTSIDE_THE_SPECS.map((command) => command.name),
    ];
    expect([...cliSubcommands].sort()).toEqual([...specSubcommands].sort());
    expect(Object.keys(DISPATCH_TOOL_COMMANDS).sort()).toEqual([...cliSubcommands].sort());

    for (const [name, entry] of Object.entries(DISPATCH_TOOL_COMMANDS)) {
      const argv = name.split(" ");
      expect(dispatchToolRefusal(argv) === undefined).toBe(dispatchCommandAllowed(entry));
      if (entry.refusedOptions === undefined) continue;
      const tool = toolForCommand(name);
      expect(tool).toBeDefined();
      if (tool === undefined) continue;
      const flags = new Set(commandFlags(tool));
      for (const flag of Object.keys(entry.refusedOptions)) {
        expect(flags.has(flag)).toBe(true);
        expect(dispatchToolRefusal([...argv, flag, "x"])).toContain(flag);
        expect(dispatchToolRefusal([...argv, `${flag}=x`])).toContain(flag);
      }
    }

    expect(
      dispatchToolRefusal(["envoy-credential", "--method", "GET", "--url", "http://x.test/"])
    ).toContain("prints this machine's live Envoy credential");
  });

  const BEHAVIORAL_LAUNCHER_COVERAGE: Record<string, true> = {
    agent: true,
    report: true,
    "task start": true,
    "declare-wait": true,
  };
  const nonSpecAllowed = new Set(
    COMMANDS_OUTSIDE_THE_SPECS.filter((cmd) => {
      const entry = Object.hasOwn(DISPATCH_TOOL_COMMANDS, cmd.name)
        ? DISPATCH_TOOL_COMMANDS[cmd.name]
        : undefined;
      return entry !== undefined && dispatchCommandAllowed(entry);
    }).map((cmd) => cmd.name)
  );

  test("every non-spec allowed command has behavioral launcher coverage", () => {
    const uncovered = [...nonSpecAllowed].filter(
      (name) => !Object.hasOwn(BEHAVIORAL_LAUNCHER_COVERAGE, name)
    );
    expect(uncovered).toEqual([]);
  });

  test("a command that went is refused with what a Codex session can run in its place, and a write with none says so", () => {
    const reads = ["constraints", "lenses", "proposed"];
    const texts = ["constraint", "finding", "lens", "risk"];
    const changes = ["pointer", "premortem-convert", "settle", "state"];
    for (const name of [...reads, ...texts, ...changes]) {
      const method = retiredCommand(name)?.method;
      expect({ name, read: method === undefined }).toEqual({ name, read: reads.includes(name) });
      const refusal = dispatchToolRefusal([name, "--issue", "DSP-1"]) ?? "";
      expect(dispatchToolRefusal([name, "--help"])).toBe(refusal);
      expect(refusal.split("\n")).toHaveLength(1);
      expect(refusal).not.toContain(`run \`dispatch ${name}\` again`);
      const calls = [...refusal.matchAll(/: (dispatch .*)$/g)].map((match) =>
        shellWords(match[1] ?? "").slice(1)
      );
      expect({ name, calls: calls.map(([command]) => command) }).toEqual({
        name,
        calls: reads.includes(name) ? ["api"] : texts.includes(name) ? ["comment"] : [],
      });
      expect(refusal.includes("a Codex session cannot do its job")).toBe(!reads.includes(name));
      for (const call of calls) {
        expect(dispatchToolRefusal(call)).toBeUndefined();
        const readText = (path: string): string => {
          throw new Error(`unexpected read ${path}`);
        };
        expect(parseCommand(call, { readText }).kind).toBe("call");
      }
    }
  });

  test("no allowed spec command exposes a flag that writes to a caller-named host path", () => {
    const hostWriteFlagPattern =
      /^--(output|out|save|download|dest|destination|write|export|target-file|to-file)(?:-|$)/;
    for (const [name, entry] of Object.entries(DISPATCH_TOOL_COMMANDS)) {
      if (!dispatchCommandAllowed(entry)) continue;
      if (nonSpecAllowed.has(name)) continue;
      const tool = toolForCommand(name);
      expect(tool).toBeDefined();
      if (tool === undefined) continue;
      const refused = new Set(Object.keys(entry.refusedOptions ?? {}));
      const suspicious = commandFlags(tool)
        .filter((flag) => hostWriteFlagPattern.test(flag) && !refused.has(flag))
        .filter((flag) => {
          const input = "/test-only/dispatch-input";
          const paths: string[] = [];
          parseCommand([...name.split(" "), flag, input], {
            readText(path) {
              paths.push(path);
              return "input";
            },
          });
          return paths.length !== 1 || paths[0] !== input;
        });
      expect({ command: name, suspicious }).toEqual({ command: name, suspicious: [] });
    }
  });

  test("no allowed spec command takes an unreviewed flag that could pick its credential or session", () => {
    const identityFlagPattern = /token|credential|session|actor|bearer|identity|author|impersonat/i;
    const reviewed: Readonly<Record<string, readonly string[]>> = {
      "send-to-agent": ["--session", "--session-file"],
      comment: ["--session", "--session-file"],
    };
    for (const [name, entry] of Object.entries(DISPATCH_TOOL_COMMANDS)) {
      if (!dispatchCommandAllowed(entry)) continue;
      if (nonSpecAllowed.has(name)) continue;
      const tool = toolForCommand(name);
      expect(tool).toBeDefined();
      if (tool === undefined) continue;
      const refused = new Set(Object.keys(entry.refusedOptions ?? {}));
      const unreviewed = commandFlags(tool).filter(
        (flag) =>
          identityFlagPattern.test(flag) &&
          !refused.has(flag) &&
          !(reviewed[name] ?? []).includes(flag)
      );
      expect({ command: name, unreviewed }).toEqual({ command: name, unreviewed: [] });
    }
  });

  const processStartBaseNames = [
    "execFile",
    "execFileSync",
    "execFileAsync",
    "execSync",
    "spawnSync",
    "spawn",
    "exec",
  ];

  function scanBundle(text: string): {
    sites: string[];
    execCalls: string[];
    watchedSpawns: string[];
    childProcessImporters: string[];
  } {
    const lines = text.split("\n");

    const aliasToOriginal = new Map<string, string>();
    for (const line of lines) {
      if (/from "(?:node:)?child_process"/.test(line)) {
        for (const m of line.matchAll(/\b(\w+)\s+as\s+(\w+)/g)) {
          const original = m[1];
          const alias = m[2];
          if (
            original !== undefined &&
            alias !== undefined &&
            processStartBaseNames.includes(original)
          ) {
            aliasToOriginal.set(alias, original);
          }
        }
      }
    }

    const basePattern =
      /\bBun\.spawn(?:Sync)?\(|\b(?:execFile|execFileSync|execFileAsync|execSync|spawnSync)\(|(?<![.\w])(?:spawn|exec)\(/;
    let processStart: RegExp;
    if (aliasToOriginal.size > 0) {
      const aliasAlternation = [...aliasToOriginal.keys()]
        .map((a) => a.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"))
        .join("|");
      processStart = new RegExp(`${basePattern.source}|\\b(?:${aliasAlternation})\\(`);
    } else {
      processStart = basePattern;
    }
    let normalizeAlias: (s: string) => string;
    if (aliasToOriginal.size > 0) {
      const aliasCallRe = new RegExp(
        `\\b(${[...aliasToOriginal.keys()].map((a) => a.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")).join("|")})\\(`,
        "g"
      );
      normalizeAlias = (s) =>
        s.replace(aliasCallRe, (match, alias: string) => {
          const orig = aliasToOriginal.get(alias);
          return orig !== undefined ? `${orig}(` : match;
        });
    } else {
      normalizeAlias = (s) => s;
    }

    const sites: string[] = [];
    const execCalls: string[] = [];
    const watchedSpawns: string[] = [];
    const childProcessImporters: string[] = [];
    let module = "";
    for (const line of lines) {
      const marker = /^\/\/ (\S+\.(?:ts|js|mjs|cjs|json))$/.exec(line);
      const markerModule = marker?.[1];
      if (markerModule !== undefined)
        module = relative(packageRoot, resolve(process.cwd(), markerModule));
      const source = line.trim();
      if (/from "(?:node:)?child_process"/.test(source)) childProcessImporters.push(module);
      if (processStart.test(source)) sites.push(`${module}: ${normalizeAlias(source)}`);
      if (/\bawait tryExec\(exec, /.test(source)) execCalls.push(source);
      if (/\bspawnWatched\(\[/.test(source)) watchedSpawns.push(source);
    }
    return { sites, execCalls, watchedSpawns, childProcessImporters };
  }

  // If this test fails because it is brittle, delete it.
  test("the bundled dispatch.js starts processes only at reviewed fixed helpers that no tool argument reaches", async () => {
    const reviewedSites: Readonly<Record<string, string>> = {
      "../envoy-client/src/process-group.ts: const child = Bun.spawn(groupWatchedBy(argv), {":
        "spawnWatched, whose one caller runs a `!` token command of the session's own envoy.json (the file ENVOY_CONFIG_FILE names, which this server sets) under /bin/sh in that file's directory; a checkout's `!` token is refused (dispatch-config.ts)",
      "../envoy-client/src/dispatch-cwd.ts: const call = execFileAsync(file, args, { cwd, signal });":
        "defaultExec, whose callers fix every argv (the tmux pane lookup and the git remote lookups below) and run it in the command's own working directory",
      "../envoy-client/src/dispatch-cwd.ts: exec(file, args, { cwd, signal: controller.signal }),":
        "tryExec's call of that exec, bounded in time; its only callers are the three fixed-argv lookups below",
      "../envoy-client/src/dispatch-proxy.ts: started = Bun.spawn([...run.command], {":
        "dispatch proxy's caller-named command, which the tool refuses (`proxy.process`)",
    };
    const reviewedExecCalls = [
      'const remoteList = await tryExec(exec, "jj", ["git", "remote", "list"], cwd, REMOTE_LOOKUP_MS);',
      'const originRemote = await tryExec(exec, "git", ["remote", "get-url", "origin"], cwd, REMOTE_LOOKUP_MS);',
      'const answer = await tryExec(exec, "tmux", ["display-message", "-p", "-t", pane, "#S:#I.#P #{pane_id}"], cwd, TMUX_PANE_LOOKUP_MS);',
    ];
    const reviewedWatchedSpawns = ['watched = spawnWatched(["/bin/sh", "-c", command], {'];

    const bundleText = await readFile(dispatchBundle, "utf8");
    const { sites, execCalls, watchedSpawns, childProcessImporters } = scanBundle(bundleText);

    expect(sites.sort()).toEqual(Object.keys(reviewedSites).sort());
    expect(execCalls.sort()).toEqual([...reviewedExecCalls].sort());
    expect(watchedSpawns).toEqual(reviewedWatchedSpawns);
    expect(childProcessImporters.sort()).toEqual(["../envoy-client/src/dispatch-cwd.ts"].sort());

    const steeringFlag =
      /^--(?:cwd|chdir|dir|directory|working-directory|workdir|env|environment|shell|command|program|exec)(?:-|$)/;
    const reviewedSteering = ["--program", "--program-file"];
    for (const [name, entry] of Object.entries(DISPATCH_TOOL_COMMANDS)) {
      if (!dispatchCommandAllowed(entry)) continue;
      const tool = toolForCommand(name);
      if (tool === undefined) continue;
      const steering = commandFlags(tool).filter(
        (flag) =>
          steeringFlag.test(flag) &&
          !(["check", "deploy", "deploys"].includes(name) && reviewedSteering.includes(flag))
      );
      expect({ command: name, steering }).toEqual({ command: name, steering: [] });
    }
  });

  test("control: an additional unreviewed aliased call is detected by scanBundle", async () => {
    const bundleText = await readFile(dispatchBundle, "utf8");
    const baseline = scanBundle(bundleText);

    const syntheticAlias = "execFile_control";
    const importLine = `import { execFile as ${syntheticAlias} } from "child_process";`;
    const callLine = `    const injectedChild = ${syntheticAlias}("node", ["--version"], {`;
    const source = resolve(packageRoot, "../envoy-client/src/dispatch-cwd.ts");
    const sourceMarker = `// ${relative(process.cwd(), source)}\n`;
    const markerIdx = bundleText.indexOf(sourceMarker);
    expect(markerIdx).toBeGreaterThan(0);
    const afterMarker = bundleText.indexOf("\n", markerIdx) + 1;
    const injectedBundle =
      bundleText.slice(0, afterMarker) +
      importLine +
      "\n" +
      callLine +
      "\n" +
      bundleText.slice(afterMarker);

    const injectedScan = scanBundle(injectedBundle);
    expect(injectedScan.sites.length).toBe(baseline.sites.length + 1);
    const extraSites = injectedScan.sites.filter((s) => !baseline.sites.includes(s));
    expect(extraSites).toHaveLength(1);
    expect(extraSites[0]).toContain(
      '../envoy-client/src/dispatch-cwd.ts: const injectedChild = execFile("node"'
    );
  });
});
