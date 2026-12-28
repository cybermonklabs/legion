import { procmgr } from "@oh-my-pi/pi-utils";
import type { ShellConfig } from "@legion/envoy-client/typed-shell";
import {
  runShellCommand as sharedRunShellCommand,
  type ShellCommandResult,
  type ShellCommandRecord,
  SHELL_RECORD_FILE,
  shellCommandReport,
  shellCommandWithheldReport,
  shellCommandMessage,
  shellCommandBusyReport,
  shellCommandShutdownReport,
  shellCommandMovedReport,
  shellCommandStaleReport,
  SHELL_COMMAND_LATE_REPLY,
} from "@legion/envoy-client/typed-shell";

export type { ShellCommandResult, ShellCommandRecord, ShellConfig };

export {
  SHELL_RECORD_FILE,
  shellCommandReport,
  shellCommandWithheldReport,
  shellCommandMessage,
  shellCommandBusyReport,
  shellCommandShutdownReport,
  shellCommandMovedReport,
  shellCommandStaleReport,
  SHELL_COMMAND_LATE_REPLY,
};

function ompShellConfig(): ShellConfig {
  const { shell, env, prefix } = procmgr.getShellConfig();
  return { shell, env, prefix };
}

export async function runShellCommand(
  command: string,
  options: {
    readonly cwd: string;
    readonly limitMs: number;
    readonly started?: (stop: () => void) => void;
  },
): Promise<ShellCommandResult> {
  return sharedRunShellCommand(command, {
    ...options,
    shellConfig: ompShellConfig(),
  });
}

function printable(output: string): string {
  return output.replace(/\p{Cc}/gu, (control) =>
    control === "\n" || control === "\t" ? control : ""
  );
}

function statusOf(
  child: ShellSubprocess,
  ended: "limit" | "stop" | undefined,
  limitMs: number
): string | undefined {
  if (ended === "limit") return SHELL_COMMAND_REPORT_TEXT.timeout(limitMs);
  if (ended === "stop") return SHELL_COMMAND_REPORT_TEXT.stopped;
  if (child.signalCode !== null) return SHELL_COMMAND_REPORT_TEXT.signal(String(child.signalCode));
  if (child.exitCode !== 0) return SHELL_COMMAND_REPORT_TEXT.exitStatus(child.exitCode);
  return undefined;
}

function fenced(output: string): string {
  let longest = 0;
  for (const run of output.match(/`+/g) ?? []) longest = Math.max(longest, run.length);
  const fence = "`".repeat(Math.max(3, longest + 1));
  return `${fence}\n${output}\n${fence}`;
}

export function shellCommandReport(line: string, result: ShellCommandResult): string {
  const output = result.output === "" ? SHELL_COMMAND_REPORT_TEXT.empty : fenced(result.output);
  const parts = [line, output];
  if (result.cut) parts.push(SHELL_COMMAND_REPORT_TEXT.cut);
  if (result.status !== undefined) parts.push(result.status);
  return parts.join(SHELL_COMMAND_REPORT_SEPARATOR);
}

export function shellCommandWithheldReport(report: string): string {
  return `${report}${SHELL_COMMAND_REPORT_SEPARATOR}${SHELL_COMMAND_REPORT_TEXT.withheld}`;
}

export function shellCommandMessage(report: string): string {
  return `${SHELL_COMMAND_HEADING}${SHELL_COMMAND_REPORT_SEPARATOR}${report}`;
}

function shellCommandRefusal(line: string, why: string): string {
  return `${line}${SHELL_COMMAND_REPORT_SEPARATOR}The command was not run: ${why}`;
}

export function shellCommandBusyReport(line: string, running: string): string {
  return shellCommandRefusal(line, `this session is still running !${running}.`);
}

export function shellCommandShutdownReport(line: string): string {
  return shellCommandRefusal(line, "this session is shutting down.");
}

export function shellCommandMovedReport(line: string): string {
  return shellCommandRefusal(line, MOVED_SESSION_REASON);
}

export const SHELL_COMMAND_LATE_REPLY =
  "The command was not run: it did not return to this session before the 60-second deadline.";
