#!/usr/bin/env bun
// The graph_items kind in shadow: `bun graph-shadow.ts wake` reads the owner's graph, judges at
// most two items with a judge that can only read their evidence, and appends what it would do to
// its log; `bun graph-shadow.ts report` prints the log. It reads Dispatch, GitHub and the graph
// with the caller's own commands and writes only under --state.
import { readFile } from "node:fs/promises";
import { homedir } from "node:os";
import { join } from "node:path";
import { captureCommand, dispatchApiAnswer, ghAnswer } from "./graph/commands.ts";
import { CTX_READ_TIMEOUT_MS, spawnCtx } from "./graph/ctx.ts";
import { asObject } from "./graph/json.ts";
import { prepareJudgeHome, runJudge } from "./graph/judge.ts";
import { GRAPH_JUDGE_LIMIT_MS } from "./graph/listing.ts";
import { flag, main } from "./graph/shadow.ts";

const DEFAULT_MODEL = "anthropic/claude-opus-5-5";

/** A command's output as a reader's text: its stdout when it exited 0, else its error, trimmed. */
async function captureText(cmd: string[]): Promise<{ ok: boolean; text: string }> {
  const r = await captureCommand(cmd, { timeoutMs: CTX_READ_TIMEOUT_MS });
  return {
    ok: !r.timedOut && r.code === 0,
    text: r.timedOut
      ? `error: the read command ran past ${CTX_READ_TIMEOUT_MS / 1000} s`
      : r.code === 0
        ? r.stdout
        : (r.stderr || r.stdout).trim(),
  };
}

const argv = process.argv.slice(2);
const xdgState = process.env.XDG_STATE_HOME ?? join(homedir(), ".local", "state");
const xdgConfig = process.env.XDG_CONFIG_HOME ?? join(homedir(), ".config");
const state = flag(argv, "--state") ?? join(xdgState, "legion", "owner-proxy", "graph-items");
if (flag(argv, "--state") === undefined) argv.push("--state", state);
if (argv[0] === "wake" && flag(argv, "--config") === undefined) {
  argv.push("--config", join(xdgConfig, "legion", "owner-proxy.yaml"));
}
const omp = flag(argv, "--omp") ?? "omp";
const model = flag(argv, "--model") ?? DEFAULT_MODEL;
const home = join(state, "judge-home");
let homeReady: Promise<void> | null = null;

const code = await main(argv, {
  readConfig: async (path) => {
    const parsed = asObject(Bun.YAML.parse(await readFile(path, "utf8")));
    if (parsed === null) throw new Error(`${path} is not a YAML mapping`);
    return parsed;
  },
  ctx: (server) => spawnCtx(server),
  dispatchGet: async (path) => {
    const r = await captureCommand(["dispatch", "api", "--path", path], {
      timeoutMs: CTX_READ_TIMEOUT_MS,
    });
    return dispatchApiAnswer(r.code, r.stdout, r.stderr);
  },
  dispatchRead: (key) => captureText(["dispatch", "read", "--issue", key, "--events", "10"]),
  dispatchSearch: (query) => captureText(["dispatch", "search", "--query", query]),
  gh: async (path) => {
    const r = await captureCommand(["gh", "api", "--include", path], {
      timeoutMs: CTX_READ_TIMEOUT_MS,
    });
    return ghAnswer(r.stdout, r.code);
  },
  judge: async ({ dir, prompt }) => {
    homeReady ??= (async () => {
      const printed = await captureCommand([omp, "config", "path"], {
        timeoutMs: CTX_READ_TIMEOUT_MS,
      });
      const models = join(printed.stdout.trim(), "models.yml");
      await prepareJudgeHome(
        home,
        printed.code === 0 && (await Bun.file(models).exists()) ? models : null
      );
    })();
    await homeReady;
    return runJudge({ omp, dir, home, model }, prompt, GRAPH_JUDGE_LIMIT_MS);
  },
  reference: () => readFile(join(import.meta.dir, "graph-items.md"), "utf8"),
  now: () => new Date(),
  newId: () => Bun.randomUUIDv7(),
  out: (line) => console.log(line),
});
process.exit(code);
