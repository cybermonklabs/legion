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

export const JUDGE_PROFILE = "owner-proxy-judge";

export const JUDGE_SETTINGS = "advisor:\n  enabled: false\nmemory:\n  backend: off\n";

export interface JudgeRequest {
  omp: string;
  dir: string;
  home: string;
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

export function judgeHomeOf(state: string): string {
  return join(state, "judge-home");
}

export function packetsRootOf(state: string): string {
  return join(judgeHomeOf(state), "packets");
}

export async function prepareJudgeHome(home: string, modelsFile: string | null): Promise<string> {
  const profile = join(home, ".omp", "profiles", JUDGE_PROFILE);
  await mkdir(join(profile, "agent"), { recursive: true });
  await writeFile(join(profile, ".no-shared-setup"), "");
  if (modelsFile !== null) await copyFile(modelsFile, join(profile, "agent", "models.yml"));
  const settings = join(home, "judge-settings.yml");
  await writeFile(settings, JUDGE_SETTINGS);
  return settings;
}

export async function modelsFileOf(omp: string): Promise<string | null> {
  const printed = await captureCommand([omp, "config", "path"], { timeoutMs: 60_000 });
  if (printed.timedOut || printed.code !== 0) return null;
  const models = join(printed.stdout.trim(), "models.yml");
  return (await Bun.file(models).exists()) ? models : null;
}

export class JudgeBinaryError extends Error {}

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
  tools: string[];
  declared: string[] | null;
  advisor: number;
  models: string[];
  text: string;
  cost: number;
  unpriced: number;
}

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
  settings: string | null;
  run: string | null;
  offered: string[] | null;
  advisor: number;
}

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
