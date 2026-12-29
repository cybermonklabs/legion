import { readFile } from "node:fs/promises";
import { homedir } from "node:os";
import { join } from "node:path";
import {
  captureCommand,
  captureText,
  type DispatchGet,
  dispatchApiAnswer,
  dispatchDocInsert,
  ghAnswer,
} from "../../lib/commands.ts";
import type { ProxyConfig } from "../../lib/config.ts";
import {
  checkJudge,
  type JudgeRun,
  judgeHomeOf,
  modelsFileOf,
  prepareJudgeHome,
  resolveJudgeOmp,
  runJudge,
} from "../../lib/graph-judge.ts";
import { asObject } from "../../lib/json.ts";
import type { RecordDeps } from "../../lib/record-doc.ts";
import type { GhGet } from "./coverage.ts";
import { CTX_READ_TIMEOUT_MS, type RunCtx, spawnCtx } from "./ctx.ts";
import { GRAPH_JUDGE_LIMIT_MS } from "./listing.ts";
import { type MetricsGet, monitoringGet, monitoringToken } from "./metrics.ts";
import type { DispatchSearch } from "./needs.ts";

export interface GraphDeps extends RecordDeps {
  state: string;
  run: RunCtx;
  dispatchGet: DispatchGet;
  dispatchRead: (key: string) => Promise<{ ok: boolean; text: string }>;
  dispatchSearch: DispatchSearch;
  whoami: () => Promise<{ ok: boolean; text: string }>;
  gh: GhGet;
  metrics: MetricsGet;
  judge: (request: { dir: string; prompt: string }) => Promise<JudgeRun>;
  checkJudge: (dir: string) => Promise<string | null>;
  reference: () => Promise<string>;
  dispatch: (argv: string[], stdin?: string) => Promise<{ code: number; stdout: string }>;
  graphCommand: (argv: string[]) => Promise<{ code: number; json: Record<string, unknown> }>;
  now: () => Date;
  newId: () => string;
}

export function graphStateDir(): string {
  const base = process.env.XDG_STATE_HOME || join(homedir(), ".local", "state");
  return join(base, "legion", "owner-proxy", "graph-items");
}

export function graphReference(): Promise<string> {
  return readFile(join(import.meta.dir, "..", "..", "..", "references", "graph-items.md"), "utf8");
}

const COMMAND_MS = 5 * 60_000;
const text = (cmd: string[]) => captureText(cmd, CTX_READ_TIMEOUT_MS);

export function graphDeps(config: ProxyConfig, state = graphStateDir()): GraphDeps {
  const home = judgeHomeOf(state);
  let omp: string | undefined;
  let settings: Promise<string> | undefined;
  const judgeAt = async () => {
    omp ??= resolveJudgeOmp(undefined, process.env.PATH ?? "");
    settings ??= modelsFileOf(omp).then((models) => prepareJudgeHome(home, models));
    return { omp, home, settings: await settings };
  };
  return {
    state,
    run: spawnCtx(config.graph.server),
    dispatchGet: async (path) => {
      const r = await captureCommand(["dispatch", "api", "--path", path], {
        timeoutMs: CTX_READ_TIMEOUT_MS,
      });
      return dispatchApiAnswer(r.code, r.stdout, r.stderr);
    },
    dispatchRead: (key) => text(["dispatch", "read", "--issue", key, "--events", "10"]),
    dispatchSearch: (query, project) =>
      text([
        "dispatch",
        "search",
        "--query",
        query,
        ...(project === null ? [] : ["--project", project]),
      ]),
    whoami: () => text(["dispatch", "whoami"]),
    dispatchArtifact: (project, name, content) =>
      text(["dispatch", "artifact", "--project", project, "--name", name, "--content", content]),
    dispatchDocEdit: (edit) => dispatchDocInsert(edit, CTX_READ_TIMEOUT_MS),
    gh: async (path) => {
      const r = await captureCommand(["gh", "api", "--include", path], {
        timeoutMs: CTX_READ_TIMEOUT_MS,
      });
      return ghAnswer(r.stdout, r.code);
    },
    metrics: monitoringGet(() => monitoringToken(fetch, captureCommand), fetch),
    judge: async ({ dir, prompt }) =>
      runJudge({ ...(await judgeAt()), dir, model: config.model }, prompt, GRAPH_JUDGE_LIMIT_MS),
    checkJudge: async (dir) => checkJudge({ ...(await judgeAt()), dir }),
    reference: graphReference,
    dispatch: async (argv, stdin) => {
      const r = await captureCommand(["dispatch", ...argv], { timeoutMs: COMMAND_MS, stdin });
      return { code: r.code ?? 1, stdout: r.code === 0 ? r.stdout : `${r.stdout}\n${r.stderr}` };
    },
    graphCommand: async (argv) => {
      const script = join(import.meta.dir, "..", "..", "graph.ts");
      const cmd = [process.execPath, script, "--config", config.path, ...argv];
      const r = await captureCommand(cmd, { timeoutMs: COMMAND_MS });
      const last = r.stdout.trim().split("\n").at(-1) ?? "";
      let json: Record<string, unknown> = { error: (r.stderr || r.stdout).trim() };
      try {
        json = asObject(JSON.parse(last)) ?? json;
      } catch {}
      return { code: r.code ?? 1, json };
    },
    now: () => new Date(),
    newId: () => Bun.randomUUIDv7(),
  };
}
