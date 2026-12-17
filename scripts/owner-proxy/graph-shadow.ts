#!/usr/bin/env bun
// The graph_items kind in shadow: `bun graph-shadow.ts wake` reads the owner's graph, judges at
// most two items with a judge that has no tools and reads only its packet, and appends what it
// would do to its log and to the day's record document of the records project; `report` prints
// the log, with the day's ctx agent cost per item the owner acted on and the entries the record
// still lacks; `check-judge` prints the judge's effective settings, offered tools and advisor,
// through the omp it is given. It reads Dispatch, GitHub, Cloud Monitoring and the graph with the
// caller's own commands and credentials, and writes only under --state and to its own section of
// the day's record document.
import { readFile } from "node:fs/promises";
import { homedir } from "node:os";
import { isAbsolute, join } from "node:path";
import { captureCommand, captureText, dispatchApiAnswer, ghAnswer } from "./graph/commands.ts";
import { monitoringGet, monitoringToken } from "./graph/cost.ts";
import { CTX_READ_TIMEOUT_MS, spawnCtx } from "./graph/ctx.ts";
import { asObject } from "./graph/json.ts";
import {
  checkJudge,
  JudgeBinaryError,
  judgeHomeOf,
  judgeIsolation,
  modelsFileOf,
  prepareJudgeHome,
  resolveJudgeOmp,
  runJudge,
} from "./graph/judge.ts";
import { GRAPH_JUDGE_LIMIT_MS } from "./graph/listing.ts";
import { DEFAULT_JUDGE_MODEL, flag, main } from "./graph/shadow.ts";

const argv = process.argv.slice(2);
const xdgState = process.env.XDG_STATE_HOME ?? join(homedir(), ".local", "state");
const xdgConfig = process.env.XDG_CONFIG_HOME ?? join(homedir(), ".config");
const state = flag(argv, "--state") ?? join(xdgState, "legion", "owner-proxy", "graph-items");
if (flag(argv, "--state") === undefined) argv.push("--state", state);
if (
  ["wake", "report", "check-judge"].includes(argv[0] ?? "") &&
  flag(argv, "--config") === undefined
) {
  argv.push("--config", join(xdgConfig, "legion", "owner-proxy.yaml"));
}
const modelFlag = flag(argv, "--model");
const home = judgeHomeOf(state);

/** The judge's home and settings, made once from the models file of the operator's profile. */
async function judgeHome(omp: string): Promise<string> {
  return prepareJudgeHome(home, await modelsFileOf(omp));
}

async function readConfigFile(path: string): Promise<Record<string, unknown>> {
  let text: string;
  try {
    text = await readFile(path, "utf8");
  } catch (error) {
    throw new Error(
      `the config ${path} cannot be read: ${error instanceof Error ? error.message : String(error)}`
    );
  }
  const parsed = asObject(Bun.YAML.parse(text));
  if (parsed === null) throw new Error(`${path} is not a YAML mapping`);
  return parsed;
}

if (argv[0] === "check-judge") {
  // A diagnostic: it reads whatever omp it is given, a launcher script included, so the wrapped
  // form can be shown beside the binary itself.
  const given = flag(argv, "--omp");
  const omp =
    given === undefined
      ? resolveJudgeOmp(undefined, process.env.PATH ?? "")
      : isAbsolute(given)
        ? given
        : join(process.cwd(), given);
  const settings = await judgeHome(omp);
  // Under the judge's home, as a judgement's packet is, so the probe reads what a judge reads.
  const dir = join(home, "check-judge");
  await Bun.write(join(dir, ".keep"), "");
  const configPath = flag(argv, "--config");
  let configModel: unknown;
  try {
    configModel = configPath === undefined ? undefined : (await readConfigFile(configPath)).model;
  } catch (error) {
    console.log(`graph_items: ${error instanceof Error ? error.message : String(error)}`);
    process.exit(2);
  }
  const model = modelFlag ?? (typeof configModel === "string" ? configModel : DEFAULT_JUDGE_MODEL);
  const found = await judgeIsolation({ omp, dir, home, settings, model }, GRAPH_JUDGE_LIMIT_MS);
  console.log(`omp: ${omp}`);
  console.log(`model: ${model}`);
  console.log(`settings: ${found.settings ?? "advisor.enabled false, memory.backend off"}`);
  console.log(
    `offered tools: ${found.offered === null ? "unknown" : JSON.stringify(found.offered)}`
  );
  console.log(`advisor events: ${found.advisor}`);
  console.log(`probe: ${found.run ?? "no tool, no offered tool, no advisor"}`);
  process.exit(found.settings === null && found.run === null ? 0 : 1);
}

// Only a wake runs a judge; `report` must work on a box with no omp binary on PATH.
let omp = "";
if (argv[0] === "wake") {
  try {
    omp = resolveJudgeOmp(flag(argv, "--omp"), process.env.PATH ?? "");
  } catch (error) {
    if (!(error instanceof JudgeBinaryError)) throw error;
    console.log(`graph_items: ${error.message}`);
    process.exit(2);
  }
}
let settingsReady: Promise<string> | null = null;
const settings = () => (settingsReady ??= judgeHome(omp));

const code = await main(argv, {
  readConfig: readConfigFile,
  ctx: (server) => spawnCtx(server),
  dispatchGet: async (path) => {
    const r = await captureCommand(["dispatch", "api", "--path", path], {
      timeoutMs: CTX_READ_TIMEOUT_MS,
    });
    return dispatchApiAnswer(r.code, r.stdout, r.stderr);
  },
  dispatchWhoami: () => captureText(["dispatch", "whoami"], CTX_READ_TIMEOUT_MS),
  dispatchRead: (key) =>
    captureText(["dispatch", "read", "--issue", key, "--events", "10"], CTX_READ_TIMEOUT_MS),
  dispatchSearch: (query, project) =>
    captureText(
      ["dispatch", "search", "--query", query, ...(project === null ? [] : ["--project", project])],
      CTX_READ_TIMEOUT_MS
    ),
  dispatchArtifact: (project, name, content) =>
    captureText(
      ["dispatch", "artifact", "--project", project, "--name", name, "--content", content],
      CTX_READ_TIMEOUT_MS
    ),
  dispatchDocEdit: async ({ project, slug, after, markdown, token }) => {
    // An entry can be longer than one command-line argument may be, so its insert goes on stdin.
    const r = await captureCommand(
      [
        "dispatch",
        "doc-edit",
        "--project",
        project,
        "--artifact",
        slug,
        "--ops-json-file",
        "-",
        "--precondition-json",
        JSON.stringify({ document: token }),
      ],
      {
        timeoutMs: CTX_READ_TIMEOUT_MS,
        stdin: JSON.stringify([{ op: "insert", after, markdown }]),
      }
    );
    if (r.timedOut) {
      return { ok: false, text: `dispatch doc-edit ran past ${CTX_READ_TIMEOUT_MS / 1000} s` };
    }
    // dispatch prints Dispatch's refusal on stdout; a warning on stderr must not hide it.
    return { ok: r.code === 0, text: r.code === 0 ? r.stdout : `${r.stdout}\n${r.stderr}`.trim() };
  },
  gh: async (path) => {
    const r = await captureCommand(["gh", "api", "--include", path], {
      timeoutMs: CTX_READ_TIMEOUT_MS,
    });
    return ghAnswer(r.stdout, r.code);
  },
  metrics: monitoringGet(() => monitoringToken(fetch, captureCommand), fetch),
  judge: async ({ dir, prompt, model }) =>
    runJudge(
      { omp, dir, home, settings: await settings(), model: modelFlag ?? model },
      prompt,
      GRAPH_JUDGE_LIMIT_MS
    ),
  checkJudge: async (dir) => checkJudge({ omp, dir, home, settings: await settings() }),
  reference: () => readFile(join(import.meta.dir, "graph-items.md"), "utf8"),
  now: () => new Date(),
  newId: () => Bun.randomUUIDv7(),
  out: (line) => console.log(line),
});
process.exit(code);
