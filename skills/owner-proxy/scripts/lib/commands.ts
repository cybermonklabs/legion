import { createHash } from "node:crypto";
import {
  checkProcessCommand,
  DispatchDestinationRefused,
  type DispatchRefusal,
  dispatchVisibleDestination,
  withDispatchPostBudget,
  withVisibleDispatchWrite,
} from "./dispatch-visible-write.ts";
import { admitEnvoyCommand } from "./envoy-command.ts";
import type { CommandText, DocumentInsert } from "./record-doc.ts";

export {
  type DispatchGet,
  dispatchApiAnswer,
  getOk,
  ghAnswer,
  listOk,
  Unreadable,
} from "./command-answer.ts";

export interface CommandResult {
  code: number | null;
  stdout: string;
  stderr: string;
  timedOut: boolean;
  dispatchPostOmitted?: boolean;
  dispatchRefusal?: DispatchRefusal;
  envoyStubbed?: true;
}

interface CaptureOptions {
  timeoutMs: number;
  cwd?: string;
  env?: Record<string, string | undefined>;
  stdin?: string;
}

type KeyedCreateOptions = Omit<CaptureOptions, "stdin"> & { keyedOutcome?: boolean };
type WriteScope = "report" | "non-report" | "ledger";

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
  options: KeyedCreateOptions
): Promise<CommandResult> {
  return captureKeyedCreate(path, key, body, options, "report");
}

export function captureNonReportDispatchCreate(
  path: string,
  key: string,
  body: Record<string, unknown>,
  options: KeyedCreateOptions
): Promise<CommandResult> {
  return captureKeyedCreate(path, key, body, options, "non-report");
}

function captureKeyedCreate(
  path: string,
  key: string,
  body: Record<string, unknown>,
  { keyedOutcome, ...options }: KeyedCreateOptions,
  scope: "report" | "non-report"
): Promise<CommandResult> {
  return captureProcess(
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
    { ...options, stdin: JSON.stringify(body) },
    scope
  );
}

async function captureProcess(
  command: string[],
  options: CaptureOptions,
  scope: WriteScope = "report"
): Promise<CommandResult> {
  const cmd = [...command];
  const env = { ...(options.env ?? process.env) };
  const spawn = () => collectProcess(cmd, { ...options, env });
  try {
    checkProcessCommand(cmd);
    const envoy = await admitEnvoyCommand(cmd, env, options.timeoutMs, options.stdin);
    if (envoy) return envoy;
    const destination = dispatchVisibleDestination(cmd);
    if (!destination || scope === "ledger") return await spawn();
    if (scope === "non-report") return await withVisibleDispatchWrite(destination, spawn, env);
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
        )
    );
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
  return captureProcess(cmd, options, "ledger");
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
