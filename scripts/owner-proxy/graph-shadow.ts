#!/usr/bin/env bun
// The graph_items kind in shadow: `bun graph-shadow.ts wake` reads the owner's graph, judges at
// most two items with a judge that can only read their evidence, and appends what it would do to
// its log; `bun graph-shadow.ts report` prints the log. It reads Dispatch, GitHub and the graph
// with the caller's own commands and writes only under --state.
import { readFile } from "node:fs/promises";
import { homedir } from "node:os";
import { join } from "node:path";
import { dispatchApiAnswer, ghAnswer } from "./graph/commands.ts";
import { spawnCtx } from "./graph/ctx.ts";
import { prepareJudgeHome, runJudge } from "./graph/judge.ts";
import { GRAPH_JUDGE_LIMIT_MS } from "./graph/listing.ts";
import { main } from "./graph/shadow.ts";

const DEFAULT_MODEL = "anthropic/claude-opus-5-5";

async function capture(cmd: string[]): Promise<{ code: number; stdout: string; stderr: string }> {
  const child = Bun.spawn({ cmd, stdin: "ignore", stdout: "pipe", stderr: "pipe" });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { code, stdout, stderr };
}

function flag(argv: string[], name: string): string | undefined {
  const i = argv.indexOf(name);
  return i === -1 ? undefined : argv[i + 1];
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
    const parsed = Bun.YAML.parse(await readFile(path, "utf8"));
    if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) {
      throw new Error(`${path} is not a YAML mapping`);
    }
    return parsed as Record<string, unknown>;
  },
  ctx: (server) => spawnCtx(server),
  dispatchGet: async (path) => {
    const r = await capture(["dispatch", "api", "--path", path]);
    return dispatchApiAnswer(r.code, r.stdout, r.stderr);
  },
  dispatchRead: async (key) => {
    const r = await capture(["dispatch", "read", "--issue", key, "--events", "10"]);
    return { ok: r.code === 0, text: r.code === 0 ? r.stdout : (r.stderr || r.stdout).trim() };
  },
  dispatchSearch: async (query) => {
    const r = await capture(["dispatch", "search", "--query", query]);
    return { ok: r.code === 0, text: r.code === 0 ? r.stdout : (r.stderr || r.stdout).trim() };
  },
  gh: async (path) => ghAnswer((await capture(["gh", "api", "--include", path])).stdout),
  judge: async ({ dir, prompt }) => {
    homeReady ??= (async () => {
      const printed = await capture([omp, "config", "path"]);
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
