import { copyFile, mkdir } from "node:fs/promises";
import { join } from "node:path";
import { asObject, field, listField, stringField } from "./json.ts";

/**
 * The profile every judge runs under, in a home of its own: it holds the operator's models file
 * and nothing else, so the judge loads no extension, MCP server or skill of the operator's profile.
 * In the operator's own profile `--tools read` still gives `write` (MCP servers are reached
 * through it) and `--no-tools` gives every MCP tool, so the profile is what holds a judge to reads.
 */
export const JUDGE_PROFILE = "owner-proxy-judge";

export interface JudgeRequest {
  omp: string;
  /** The packet directory, the judge's working directory. */
  dir: string;
  home: string;
  model: string;
}

export interface JudgeCommand {
  cmd: string[];
  env: Record<string, string>;
  cwd: string;
}

export function judgeCommand(request: JudgeRequest): JudgeCommand {
  const env: Record<string, string> = {
    HOME: request.home,
    PATH: process.env.PATH ?? "/usr/bin:/bin",
  };
  for (const name of ["TMPDIR", "ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY"]) {
    const value = process.env[name];
    if (value !== undefined) env[name] = value;
  }
  return {
    cmd: [
      request.omp,
      "--profile",
      JUDGE_PROFILE,
      "--cwd",
      request.dir,
      "--model",
      request.model,
      "--tools",
      "read",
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
    env,
    cwd: request.dir,
  };
}

/** Writes the judge's home: the profile directory, holding only the operator's models file. */
export async function prepareJudgeHome(home: string, modelsFile: string | null): Promise<void> {
  const agent = join(home, ".omp", "profiles", JUDGE_PROFILE, "agent");
  await mkdir(agent, { recursive: true });
  if (modelsFile !== null) await copyFile(modelsFile, join(agent, "models.yml"));
}

export interface JudgeStream {
  session: string | null;
  /** Each tool the judge called, in order. */
  tools: string[];
  /** The path or URL of each read. */
  reads: string[];
  /** The text of the judge's last message. */
  text: string;
  cost: number;
}

/** What one `omp --mode json` run printed, read event by event. */
export function readJudgeStream(stdout: string): JudgeStream {
  const stream: JudgeStream = { session: null, tools: [], reads: [], text: "", cost: 0 };
  for (const line of stdout.split("\n")) {
    if (line.trim() === "") continue;
    let event: unknown;
    try {
      event = JSON.parse(line);
    } catch {
      continue;
    }
    if (field(event, "type") === "session") stream.session = stringField(event, "id") || null;
    if (field(event, "type") !== "message_end") continue;
    const message = field(event, "message");
    if (field(message, "role") !== "assistant") continue;
    const cost = field(field(field(message, "usage"), "cost"), "total");
    if (typeof cost === "number") stream.cost += cost;
    const texts: string[] = [];
    for (const part of listField(message, "content")) {
      if (field(part, "type") === "toolCall") {
        const name = stringField(part, "name");
        stream.tools.push(name);
        if (name === "read") stream.reads.push(stringField(field(part, "arguments"), "path"));
      }
      if (field(part, "type") === "text") texts.push(stringField(part, "text"));
    }
    if (texts.length > 0) stream.text = texts.join("\n");
  }
  return stream;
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

/** The judge's message goes on standard input: a packet's prompt can be longer than an argument may be. */
export async function runJudge(
  request: JudgeRequest,
  prompt: string,
  timeoutMs: number
): Promise<JudgeRun> {
  const command = judgeCommand(request);
  const child = Bun.spawn({
    cmd: command.cmd,
    cwd: command.cwd,
    env: command.env,
    stdin: new Blob([prompt]),
    stdout: "pipe",
    stderr: "pipe",
  });
  const timer = setTimeout(() => child.kill("SIGKILL"), timeoutMs);
  try {
    const [stdout, stderr, code] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);
    const stream = readJudgeStream(stdout);
    const failure =
      code === 0
        ? null
        : `the judge exited ${code}: ${stderr.trim().split("\n").slice(-3).join(" ")}`;
    return { ...stream, failure };
  } finally {
    clearTimeout(timer);
  }
}
