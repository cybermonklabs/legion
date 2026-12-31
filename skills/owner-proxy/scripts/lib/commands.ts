import { createHash } from "node:crypto";
import { type CommandResult, collectProcess, type ProcessOptions } from "./command-process.ts";
import {
  checkProcessCommand,
  DispatchDestinationRefused,
  dispatchVisibleDestination,
  requirePost,
  withDispatchPostBudget,
} from "./dispatch-visible-write.ts";
import { admitEnvoyCommand } from "./envoy-command.ts";
import { field } from "./json.ts";
import type { CommandText, DocumentInsert } from "./record-doc.ts";
import { checkWakeDeadline, remainingWakeMs, WakeDeadlineExceeded } from "./wake-deadline.ts";

export type { CommandResult } from "./command-process.ts";

interface CaptureOptions extends ProcessOptions {
  beforeSpawn?(): Promise<void>;
  summarizeOmissions?: boolean;
}

export function captureCommand(cmd: string[], options: CaptureOptions): Promise<CommandResult> {
  return captureProcess(cmd, options);
}

export function dispatchCreateKey(...identity: string[]): string {
  return `owner-proxy:${createHash("sha256").update(JSON.stringify(identity)).digest("hex")}`;
}

function keyedCreateCommand(path: string, key: string, keyedOutcome?: boolean): string[] {
  return [
    "dispatch",
    "api",
    "--path",
    path,
    "--method",
    "POST",
    "--idempotency-key",
    key,
    ...(keyedOutcome === true ? ["--keyed-outcome"] : []),
    "--body-file",
    "-",
  ];
}

export function captureKeyedDispatchCreate(
  path: string,
  key: string,
  body: Record<string, unknown>,
  { keyedOutcome, ...options }: Omit<CaptureOptions, "stdin"> & { keyedOutcome?: boolean }
): Promise<CommandResult> {
  return captureCommand(keyedCreateCommand(path, key, keyedOutcome), {
    ...options,
    stdin: JSON.stringify(body),
    summarizeOmissions: false,
  }).then(requirePost);
}

async function captureProcess(
  command: string[],
  options: CaptureOptions,
  ledger = false
): Promise<CommandResult> {
  checkWakeDeadline();
  const cmd = [...command];
  const env = { ...(options.env ?? process.env) };
  const spawn = async () => {
    checkWakeDeadline();
    if (options.beforeSpawn) await options.beforeSpawn();
    return collectProcess(cmd, { ...options, env });
  };
  try {
    checkProcessCommand(cmd);
    const envoy = await admitEnvoyCommand(
      cmd,
      env,
      Math.min(options.timeoutMs, Math.ceil(remainingWakeMs())),
      options.stdin
    );
    checkWakeDeadline();
    if (envoy) return envoy;
    const destination = dispatchVisibleDestination(cmd);
    if (!destination || ledger) return await spawn();
    const result = await withDispatchPostBudget(
      destination,
      env,
      options.stdin,
      spawn,
      (issue, body) =>
        collectProcess(
          ["dispatch", "comment", "--ref", `dispatch://${issue}`, "--body-file", "-"],
          {
            ...options,
            stdin: body,
            env,
          }
        ),
      options.summarizeOmissions
    );
    checkWakeDeadline();
    return (
      result ?? {
        code: 78,
        stdout: "",
        stderr: "Dispatch post omitted by the shared report budget",
        timedOut: false,
        dispatchPostOmitted: true,
      }
    );
  } catch (error) {
    if (error instanceof WakeDeadlineExceeded) throw error;
    checkWakeDeadline();
    return {
      code: 77,
      stdout: "",
      stderr: String(error),
      timedOut: false,
      ...(error instanceof DispatchDestinationRefused && { dispatchRefusal: error.refusal }),
    };
  }
}

export function captureDispatchLedgerCommand(
  cmd: ["dispatch", "doc-edit", ...string[]],
  options: CaptureOptions
): Promise<CommandResult> {
  if (cmd[0] !== "dispatch" || cmd[1] !== "doc-edit")
    throw new Error("Unknown Dispatch ledger operation");
  return captureProcess(cmd, options, true);
}

export function captureDispatchLedgerCreate(
  project: string,
  name: string,
  content: string,
  key: string,
  actor: { kind: "session"; id: string },
  options: Omit<CaptureOptions, "stdin">
): Promise<CommandResult> {
  const day = /^owner-proxy-record-(\d{4}-\d\d-\d\d)\.md$/.exec(name)?.[1];
  if (!/^[A-Z][A-Z0-9]*$/.test(project) || !day || content !== `# Owner proxy record ${day}\n`)
    throw new Error("Unknown Dispatch ledger document create");
  return captureProcess(
    keyedCreateCommand(`/api/v1/projects/${project}/artifacts`, key, true),
    { ...options, stdin: JSON.stringify({ name, content, actor }) },
    true
  );
}

export async function captureText(
  cmd: string[],
  timeoutMs: number
): Promise<{ ok: boolean; text: string }> {
  const r = await captureCommand(cmd, { timeoutMs });
  if (r.timedOut)
    return { ok: false, text: `error: ${cmd.join(" ")} ran past ${timeoutMs / 1000} s` };
  return { ok: r.code === 0, text: r.code === 0 ? r.stdout : (r.stderr || r.stdout).trim() };
}

export async function dispatchDocInsert(
  edit: DocumentInsert,
  timeoutMs: number,
  bin = "dispatch"
): Promise<CommandText> {
  const r = await captureCommand(
    [
      bin,
      "doc-edit",
      "--project",
      edit.project,
      "--artifact",
      edit.slug,
      "--ops-json-file",
      "-",
      "--precondition-json",
      JSON.stringify({ document: edit.token }),
    ],
    {
      timeoutMs,
      stdin: JSON.stringify([{ op: "insert", after: edit.after, markdown: edit.markdown }]),
    }
  );
  if (r.timedOut) return { ok: false, text: `dispatch doc-edit ran past ${timeoutMs / 1000} s` };
  return { ok: r.code === 0, text: r.code === 0 ? r.stdout : `${r.stdout}\n${r.stderr}`.trim() };
}

interface Answer {
  status: number;
  body: unknown;
}

export type DispatchGet = (path: string) => Promise<Answer>;

export class Unreadable extends Error {}

export async function getOk(get: DispatchGet, path: string): Promise<unknown> {
  let r: { status: number; body: unknown };
  try {
    r = await get(path);
  } catch (error) {
    throw new Unreadable(
      `${path} failed: ${error instanceof Error ? error.message : String(error)}`
    );
  }
  if (r.status !== 200) throw new Unreadable(`${path} answered ${r.status}`);
  return r.body;
}

export async function listOk(get: DispatchGet, path: string, key: string): Promise<unknown[]> {
  const list = field(await getOk(get, path), key);
  if (!Array.isArray(list)) throw new Unreadable(`${path} answered no ${key} list`);
  return list;
}

const STATUS_OF_CODE: Record<string, number> = {
  UNAUTHORIZED: 401,
  FORBIDDEN: 403,
  NOT_FOUND: 404,
};

export function ghAnswer(stdout: string, code: number | null): Answer {
  const lines = stdout.split(/\r?\n/);
  const start = lines.findIndex((line) => line.startsWith("HTTP/"));
  if (start === -1) return { status: 500, body: { error: stdout.slice(0, 500) } };
  const status = Number(lines[start]?.split(" ")[1]);
  if (
    code === null ||
    code >= 128 ||
    !Number.isInteger(status) ||
    status < 100 ||
    status > 599 ||
    (code !== 0 && status >= 200 && status < 300)
  ) {
    return { status: 500, body: { error: `gh api did not finish successfully (exit ${code})` } };
  }
  const blank = lines.indexOf("", start);
  const text = blank === -1 ? "" : lines.slice(blank + 1).join("\n");
  try {
    return { status, body: JSON.parse(text) };
  } catch {
    return { status, body: text };
  }
}

export function dispatchApiAnswer(code: number | null, stdout: string, stderr: string): Answer {
  if (code === 0) {
    try {
      return { status: 200, body: JSON.parse(stdout) };
    } catch {
      return {
        status: 500,
        body: { error: `dispatch api printed no JSON: ${stdout.slice(0, 200)}` },
      };
    }
  }
  const text = (stderr || stdout).trim();
  const native = /^dispatch: status: ([45]\d\d)(?:\r?\n|$)/.exec(text);
  if (native && code === 1) {
    const body = (stderr.trim() ? stdout.trim() : "") || text.slice(native[0].length);
    return { status: Number(native[1]), body: { error: body || text } };
  }
  return {
    status: STATUS_OF_CODE[/^([A-Z_]+):/.exec(text)?.[1] ?? ""] ?? 500,
    body: { error: text },
  };
}
