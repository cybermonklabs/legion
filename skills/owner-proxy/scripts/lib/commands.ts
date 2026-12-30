import { createHash } from "node:crypto";
import {
  checkProcessCommand,
  DispatchDestinationRefused,
  type DispatchRefusal,
  dispatchVisibleDestination,
  withVisibleDispatchWrite,
} from "./dispatch-visible-write.ts";
import { field } from "./json.ts";
import type { CommandText, DocumentInsert } from "./record-doc.ts";
import { appendRunReport } from "./run-report-file.ts";
import { sendWakeReportPost } from "./wake-report-limit.ts";

export interface CommandResult {
  code: number | null;
  stdout: string;
  stderr: string;
  timedOut: boolean;
  dispatchPostOmitted?: boolean;
  dispatchRefusal?: DispatchRefusal;
}

interface CaptureOptions {
  timeoutMs: number;
  cwd?: string;
  env?: Record<string, string | undefined>;
  stdin?: string;
  summarizeDispatchOmissions?: (count: number) => Promise<void>;
}

export function captureCommand(cmd: string[], options: CaptureOptions): Promise<CommandResult> {
  return captureProcess(cmd, options);
}

export function dispatchCreateKey(...identity: string[]): string {
  return `owner-proxy:${createHash("sha256").update(JSON.stringify(identity)).digest("hex")}`;
}

export function captureKeyedDispatchCreate(
  path: string,
  key: string,
  body: Record<string, unknown>,
  { keyedOutcome, ...options }: Omit<CaptureOptions, "stdin"> & { keyedOutcome?: boolean }
): Promise<CommandResult> {
  return captureCommand(
    [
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
    ],
    { ...options, stdin: JSON.stringify(body) }
  );
}

export function captureDispatchNoticeCommand(
  cmd: ["dispatch", "proxy" | "api" | "comment", ...string[]],
  destination: string,
  options: CaptureOptions
): Promise<CommandResult> {
  const command = [...cmd];
  checkProcessCommand(command);
  const env = { ...(options.env ?? process.env) };
  return withVisibleDispatchWrite(
    destination,
    () => collectProcess(command, { ...options, env }),
    env
  );
}

async function captureProcess(
  command: string[],
  options: CaptureOptions,
  ledger = false
): Promise<CommandResult> {
  const cmd = [...command];
  const env = { ...(options.env ?? process.env) };
  const spawn = () => collectProcess(cmd, { ...options, env });
  try {
    checkProcessCommand(cmd);
    const destination = dispatchVisibleDestination(cmd);
    if (!destination || ledger) return await spawn();
    return await withVisibleDispatchWrite(
      destination,
      async () => {
        let result: CommandResult | undefined;
        await sendWakeReportPost(
          async () => {
            result = await spawn();
          },
          options.summarizeDispatchOmissions ??
            ((count) =>
              appendRunReport({
                type: "report_posts_omitted",
                at: new Date().toISOString(),
                destination,
                count,
              }))
        );
        return (
          result ?? {
            code: 78,
            stdout: "",
            stderr: "Dispatch post omitted by the wake limit",
            timedOut: false,
            dispatchPostOmitted: true,
          }
        );
      },
      env
    );
  } catch (error) {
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
  cmd: ["dispatch", "artifact" | "doc-edit", ...string[]],
  options: CaptureOptions
): Promise<CommandResult> {
  if (cmd[0] !== "dispatch" || (cmd[1] !== "artifact" && cmd[1] !== "doc-edit"))
    throw new Error("Unknown Dispatch ledger operation");
  return captureProcess(cmd, options, true);
}

async function collectProcess(cmd: string[], options: CaptureOptions): Promise<CommandResult> {
  const spawn = () =>
    Bun.spawn({
      cmd,
      cwd: options.cwd,
      env: options.env,
      stdin: options.stdin === undefined ? "ignore" : new Blob([options.stdin]),
      stdout: "pipe",
      stderr: "pipe",
    });
  let child: ReturnType<typeof spawn>;
  try {
    child = spawn();
  } catch (error) {
    const why = error instanceof Error ? error.message : String(error);
    return { code: 127, stdout: "", stderr: `${cmd[0]} could not start: ${why}`, timedOut: false };
  }
  const stdoutReader = child.stdout.getReader();
  const stderrReader = child.stderr.getReader();
  const stdout: Uint8Array[] = [];
  const stderr: Uint8Array[] = [];
  const drain = async (reader: ReadableStreamDefaultReader<Uint8Array>, chunks: Uint8Array[]) => {
    while (true) {
      const part = await reader.read();
      if (part.done) return;
      chunks.push(part.value);
    }
  };
  const finished = Promise.all([
    drain(stdoutReader, stdout),
    drain(stderrReader, stderr),
    child.exited,
  ]);
  const limit = Promise.withResolvers<null>();
  const timer = setTimeout(() => limit.resolve(null), options.timeoutMs);
  try {
    const done = await Promise.race([finished, limit.promise]);
    if (done === null) {
      child.kill("SIGKILL");
      await Promise.all([stdoutReader.cancel(), stderrReader.cancel(), child.exited]);
    }
    return {
      code: done === null ? null : done[2],
      stdout: Buffer.concat(stdout).toString("utf8"),
      stderr: Buffer.concat(stderr).toString("utf8"),
      timedOut: done === null,
    };
  } finally {
    clearTimeout(timer);
  }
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
