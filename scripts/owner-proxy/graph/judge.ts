import {
  accessSync,
  closeSync,
  constants,
  openSync,
  readSync,
  realpathSync,
  statSync,
} from "node:fs";
import { copyFile, mkdir, writeFile } from "node:fs/promises";
import { basename, delimiter, isAbsolute, join } from "node:path";
import { captureCommand } from "./commands.ts";
import { asObject, field, isStrings, listField, stringField } from "./json.ts";

/**
 * Every judge runs under this profile, in a home of its own that holds the operator's models file,
 * the judge's own settings overlay and the marker that keeps an operator's launcher from mirroring
 * its shared setup into the profile. The judge has no tools: its packet is in its message. An
 * operator's launcher that adds a settings overlay of its own can turn on an advisor (a second model
 * with tools of its own) and MCP servers, so the judge runs the omp binary itself, never a launcher
 * script, and each run's stream must show an empty tool list and no advisor.
 */
export const JUDGE_PROFILE = "owner-proxy-judge";

/** The judge's settings overlay: it wins over the profile's own settings. */
export const JUDGE_SETTINGS = "advisor:\n  enabled: false\nmemory:\n  backend: off\n";

export interface JudgeRequest {
  omp: string;
  /** The packet directory, the judge's working directory. */
  dir: string;
  home: string;
  /** The judge's settings overlay, which `prepareJudgeHome` writes. */
  settings: string;
  model: string;
}

interface JudgeCommand {
  cmd: string[];
  env: Record<string, string>;
  cwd: string;
}

function judgeEnv(home: string): Record<string, string> {
  const env: Record<string, string> = { HOME: home, PATH: process.env.PATH ?? "/usr/bin:/bin" };
  for (const name of ["TMPDIR", "ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY"]) {
    const value = process.env[name];
    if (value !== undefined) env[name] = value;
  }
  return env;
}

function profileFlags(request: Pick<JudgeRequest, "settings">): string[] {
  return ["--profile", JUDGE_PROFILE, "--config", request.settings];
}

export function judgeCommand(request: JudgeRequest): JudgeCommand {
  return {
    cmd: [
      request.omp,
      ...profileFlags(request),
      "--cwd",
      request.dir,
      "--model",
      request.model,
      "--no-tools",
      "--no-extensions",
      "--no-skills",
      "--no-rules",
      "--no-lsp",
      "--no-context-files",
      "--no-session",
      "--no-title",
      "--mode",
      "json",
      "-p",
    ],
    env: judgeEnv(request.home),
    cwd: request.dir,
  };
}

/** The judge's home, under the runner's state directory. */
export function judgeHomeOf(state: string): string {
  return join(state, "judge-home");
}

/**
 * Where each judgement's packet directory is made, and where the settings check runs: under the
 * judge's home. omp's upward walk for a project's SYSTEM.md, RULES.md and .omp/AGENTS.md stops at
 * the nearest non-empty `.omp`, which above a packet here is the home's own, never the operator's
 * `~/.omp`. The packets still stay in the state directory, the one place a reader of the runner
 * needs, and `report`, which reads only that directory, still runs with no omp on PATH.
 */
export function packetsRootOf(state: string): string {
  return join(judgeHomeOf(state), "packets");
}

/**
 * Writes the judge's home: the profile's directory with the operator's models file and the marker
 * a launcher reads as "no shared setup here", and the settings overlay. Returns the overlay's path.
 */
export async function prepareJudgeHome(home: string, modelsFile: string | null): Promise<string> {
  const profile = join(home, ".omp", "profiles", JUDGE_PROFILE);
  await mkdir(join(profile, "agent"), { recursive: true });
  await writeFile(join(profile, ".no-shared-setup"), "");
  if (modelsFile !== null) await copyFile(modelsFile, join(profile, "agent", "models.yml"));
  const settings = join(home, "judge-settings.yml");
  await writeFile(settings, JUDGE_SETTINGS);
  return settings;
}

/** The models file of the operator's own profile, which a judge's home gets a copy of; null when none. */
export async function modelsFileOf(omp: string): Promise<string | null> {
  const printed = await captureCommand([omp, "config", "path"], { timeoutMs: 60_000 });
  if (printed.timedOut || printed.code !== 0) return null;
  const models = join(printed.stdout.trim(), "models.yml");
  return (await Bun.file(models).exists()) ? models : null;
}

export class JudgeBinaryError extends Error {}

/** A launcher script starts `#!`; the omp release is a compiled binary. */
function isScript(path: string): boolean {
  const fd = openSync(path, "r");
  try {
    const head = Buffer.alloc(2);
    return readSync(fd, head, 0, 2, 0) === 2 && head.toString("latin1") === "#!";
  } finally {
    closeSync(fd);
  }
}

function isExecutableFile(path: string): boolean {
  try {
    accessSync(path, constants.X_OK);
    return statSync(path).isFile();
  } catch {
    return false;
  }
}

/**
 * The real file behind `path` when it is the omp release itself: an executable file named `omp`
 * that is not a script. A launcher script, or a version manager's shim (a link to the manager's
 * own binary, which starts whatever launcher it finds), is null: either adds settings and setup
 * the judge must not have.
 */
function ompBinary(path: string): string | null {
  let real: string;
  try {
    real = realpathSync(path);
  } catch {
    return null;
  }
  if (basename(real) !== "omp" || !isExecutableFile(real) || isScript(real)) return null;
  return real;
}

/**
 * The omp the judge runs: `explicit` when given, else the first `omp` on `pathEnv` whose real file
 * is the omp release itself (`ompBinary`).
 */
export function resolveJudgeOmp(explicit: string | undefined, pathEnv: string): string {
  if (explicit !== undefined) {
    const path = isAbsolute(explicit) ? explicit : join(process.cwd(), explicit);
    if (!isExecutableFile(path))
      throw new JudgeBinaryError(`${explicit} is not an executable file`);
    const real = ompBinary(path);
    if (real === null) {
      throw new JudgeBinaryError(
        `${explicit} is a launcher or a shim, not the omp binary itself; give the binary`
      );
    }
    return real;
  }
  for (const dir of pathEnv.split(delimiter)) {
    if (dir === "") continue;
    const real = ompBinary(join(dir, "omp"));
    if (real !== null) return real;
  }
  throw new JudgeBinaryError("no omp on PATH is the binary itself; give it with --omp");
}

/**
 * The judge's effective settings, read through the judge's own binary, home, profile and overlay,
 * in `dir`: omp reads project settings from the working directory, so the check runs where the
 * judges do. Returns why the judge is not isolated, or null when the advisor is off and memory is
 * off.
 */
export async function checkJudge(request: Omit<JudgeRequest, "model">): Promise<string | null> {
  const values: Record<string, unknown> = {};
  for (const key of ["advisor.enabled", "memory.backend"]) {
    const r = await captureCommand(
      [request.omp, ...profileFlags(request), "config", "get", key, "--json"],
      { cwd: request.dir, env: judgeEnv(request.home), timeoutMs: 60_000 }
    );
    if (r.timedOut || r.code !== 0) return `omp config get ${key} exited ${r.code}`;
    try {
      values[key] = field(JSON.parse(r.stdout), "value");
    } catch {
      return `omp config get ${key} printed no JSON`;
    }
  }
  if (values["advisor.enabled"] !== false) {
    return `the judge's advisor.enabled is ${JSON.stringify(values["advisor.enabled"])}, not false`;
  }
  if (values["memory.backend"] !== "off") {
    return `the judge's memory.backend is ${JSON.stringify(values["memory.backend"])}, not off`;
  }
  return null;
}

interface JudgeStream {
  session: string | null;
  /** Each tool the judge called, in order. */
  tools: string[];
  /**
   * Every tool any of the judge's model calls was offered, from the stream's request controls;
   * null when no model call showed its tool list, so the list cannot be read.
   */
  declared: string[] | null;
  /** Events of an advisor: a second model the judge should not have. */
  advisor: number;
  /** Each model that answered. */
  models: string[];
  /** The text of the judge's last message. */
  text: string;
  /** The priced cost of the judge's model calls. */
  cost: number;
  /** Model calls that carried no price, so `cost` leaves them out. */
  unpriced: number;
}

/** What one `omp --mode json` run printed, read event by event. */
export function readJudgeStream(stdout: string): JudgeStream {
  const stream: JudgeStream = {
    session: null,
    tools: [],
    declared: null,
    advisor: 0,
    models: [],
    text: "",
    cost: 0,
    unpriced: 0,
  };
  for (const line of stdout.split("\n")) {
    if (line.trim() === "") continue;
    let event: unknown;
    try {
      event = JSON.parse(line);
    } catch {
      continue;
    }
    const type = stringField(event, "type");
    if (type === "session") stream.session = stringField(event, "id") || null;
    if (type.includes("advisor")) stream.advisor += 1;
    if (type !== "message_end") continue;
    const message = field(event, "message");
    if (stringField(message, "customType") === "advisor") stream.advisor += 1;
    if (field(message, "role") !== "assistant") continue;
    const cost = field(field(field(message, "usage"), "cost"), "total");
    if (typeof cost === "number") stream.cost += cost;
    else stream.unpriced += 1;
    const model = stringField(message, "model");
    if (model !== "" && !stream.models.includes(model)) stream.models.push(model);
    const declared = field(field(field(message, "requestControls"), "tools"), "declared");
    if (isStrings(declared)) {
      stream.declared = [...new Set([...(stream.declared ?? []), ...declared])];
    }
    const texts: string[] = [];
    for (const part of listField(message, "content")) {
      if (field(part, "type") === "toolCall") stream.tools.push(stringField(part, "name"));
      if (field(part, "type") === "text") texts.push(stringField(part, "text"));
    }
    if (texts.length > 0) stream.text = texts.join("\n");
  }
  return stream;
}

/** Why the run's answer cannot be used as a read-only judgement, or null when it can. */
export function isolationFault(stream: JudgeStream): string | null {
  if (stream.tools.length > 0) {
    return `the judge called ${[...new Set(stream.tools)].join(", ")}; a judge has no tools, so its answer is not used`;
  }
  if (stream.declared === null)
    return "the judge's stream shows no tool list, so its tools are unknown";
  if (stream.declared.length > 0) {
    return `the judge was offered ${stream.declared.join(", ")}; a judge has no tools, so its answer is not used`;
  }
  if (stream.advisor > 0) return "an advisor ran beside the judge, so its answer is not used";
  if (stream.unpriced > 0) return `${stream.unpriced} of the judge's model calls carried no price`;
  return null;
}

/** The judge's answer: the last fenced JSON object of its text, or the whole text as JSON. */
export function answerOf(text: string): Record<string, unknown> | null {
  const blocks = [...text.matchAll(/```json\s*\n([\s\S]*?)\n```/g)].map((m) => m[1] as string);
  for (const candidate of [...blocks.reverse(), text.trim()]) {
    try {
      const parsed = asObject(JSON.parse(candidate));
      if (parsed !== null) return parsed;
    } catch {}
  }
  return null;
}

export interface JudgeRun extends JudgeStream {
  failure: string | null;
}

/** The judge's message goes on standard input: a packet can be longer than an argument may be. */
export async function runJudge(
  request: JudgeRequest,
  prompt: string,
  timeoutMs: number
): Promise<JudgeRun> {
  const command = judgeCommand(request);
  const result = await captureCommand(command.cmd, {
    cwd: command.cwd,
    env: command.env,
    stdin: prompt,
    timeoutMs,
  });
  const failure = result.timedOut
    ? `the judge ran past ${timeoutMs} ms`
    : result.code === 0
      ? null
      : `the judge exited ${result.code}: ${result.stderr.trim().split("\n").slice(-3).join(" ")}`;
  return { ...readJudgeStream(result.stdout), failure };
}

interface JudgeIsolation {
  /** Why the effective settings are not isolated, or null. */
  settings: string | null;
  /** Why a probe run's stream is not isolated, or null. */
  run: string | null;
  /** The tools the probe's model calls were offered; null when the stream shows no list. */
  offered: string[] | null;
  advisor: number;
}

/**
 * Reads the judge's effective settings and runs one probe through the same command a judgement
 * uses, so the tool list and advisor a judge gets are read, not assumed.
 */
export async function judgeIsolation(
  request: JudgeRequest,
  timeoutMs: number
): Promise<JudgeIsolation> {
  const settings = await checkJudge(request);
  const probe = await runJudge(request, "Reply with the single word ready.", timeoutMs);
  return {
    settings,
    run: probe.failure ?? isolationFault(probe),
    offered: probe.declared,
    advisor: probe.advisor,
  };
}
