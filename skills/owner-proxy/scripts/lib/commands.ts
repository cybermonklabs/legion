import { type CommandResult, collectProcess, type ProcessOptions } from "./command-process.ts";
import { createDispatchKeyedRuntime } from "./dispatch-keyed-command.ts";
import {
  checkProcessCommand,
  DispatchDestinationRefused,
  dispatchVisibleDestination,
  withVisibleDispatchWrite,
} from "./dispatch-visible-write.ts";
import { admitEnvoyCommand } from "./envoy-command.ts";
import type { CommandText, DocumentInsert } from "./record-doc.ts";
import { checkWakeDeadline, remainingWakeMs, WakeDeadlineExceeded } from "./wake-deadline.ts";

export {
  asOfNotice,
  type DispatchAnswer,
  type DispatchGet,
  dispatchApiAnswer,
  getOk,
  ghAnswer,
  listOk,
  omittedMember,
  requireHistoricalMembers,
  Unreadable,
} from "./command-answers.ts";
export type { CommandResult } from "./command-process.ts";
export { dispatchCreateKey } from "./dispatch-create-journal.ts";
export { dispatchCreateStore } from "./run-report-file.ts";

export const dispatchKeyedRuntime = createDispatchKeyedRuntime({
  collectProcess,
  withVisibleWrite: withVisibleDispatchWrite,
  checkDeadline: checkWakeDeadline,
  remainingMs: remainingWakeMs,
});

interface CaptureOptions extends ProcessOptions {
  beforeSpawn?(): Promise<void>;
}

export function captureCommand(cmd: string[], options: CaptureOptions): Promise<CommandResult> {
  return captureProcess(cmd, options);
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
  });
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
    const destination = dispatchVisibleDestination(cmd, options.stdin);
    if (!destination || ledger) return await spawn();
    const result = await withVisibleDispatchWrite(destination, spawn, env);
    checkWakeDeadline();
    return result;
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
