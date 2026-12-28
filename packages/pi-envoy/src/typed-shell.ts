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
