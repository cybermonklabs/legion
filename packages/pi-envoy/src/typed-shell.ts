import type { ShellConfig } from "@legion/envoy-client/typed-shell";
import {
  SHELL_COMMAND_LATE_REPLY,
  SHELL_RECORD_FILE,
  type ShellCommandRecord,
  type ShellCommandResult,
  runShellCommand as sharedRunShellCommand,
  shellCommandBusyReport,
  shellCommandMessage,
  shellCommandMovedReport,
  shellCommandReport,
  shellCommandShutdownReport,
  shellCommandStaleReport,
  shellCommandStoppedReport,
  shellCommandWithheldReport,
} from "@legion/envoy-client/typed-shell";
import { procmgr } from "@oh-my-pi/pi-utils";

export type { ShellCommandRecord, ShellCommandResult, ShellConfig };

export {
  SHELL_COMMAND_LATE_REPLY,
  SHELL_RECORD_FILE,
  shellCommandBusyReport,
  shellCommandMessage,
  shellCommandMovedReport,
  shellCommandReport,
  shellCommandShutdownReport,
  shellCommandStaleReport,
  shellCommandStoppedReport,
  shellCommandWithheldReport,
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
  }
): Promise<ShellCommandResult> {
  return sharedRunShellCommand(command, {
    ...options,
    shellConfig: ompShellConfig(),
  });
}
