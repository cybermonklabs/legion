import { shellCommandFrom } from "@legion/contracts/agent-stream";
import {
  type CommandScope,
  type RunningShellCommand,
  checkShellRefusal,
  createCommandScope,
  executeShellCommand,
  getRunningCommand,
  SHELL_COMMAND_LIMIT_MS,
  type ShellCommandOutcome,
  type ShellHostAdapter,
  type ShellSessionState,
  stopAllCommands,
  stopSessionCommands,
} from "@legion/envoy-client/shell-host";
import type { ShellConfig } from "@legion/envoy-client/typed-shell";
import {
  shellCommandMessage,
  shellCommandMovedReport,
  shellCommandShutdownReport,
} from "@legion/envoy-client/typed-shell";
import { procmgr } from "@oh-my-pi/pi-utils";

export interface PiShellState {
  sessionId(): string;
  isShuttingDown(): boolean;
  isSessionOpen(sessionId: string): boolean;
  isSessionCurrent(sessionId: string): boolean;
  workingDirectory(): string;
}

export interface PiShellCallbacks {
  beforeExecute?(sessionId: string, line: string): Promise<void>;
  onContextInject?(sessionId: string, report: string, messageId: string): Promise<void>;
  onReport?(sessionId: string, report: string, messageId: string): void;
  onCommandStarted?(sessionId: string, command: string): void;
  onCommandFinished?(sessionId: string, command: string): void;
  warn?(text: string): void;
}

export interface PiShellHandlerDeps {
  sendMessage(
    message: {
      readonly content: string;
      readonly customType: string;
      readonly details: Readonly<Record<string, unknown>>;
      readonly display: boolean;
    },
    options: {
      readonly deliverAs: "nextTurn";
      readonly triggerTurn: false;
    }
  ): void | Promise<void>;
  recordAgentStream(sessionId: string, report: string, messageId: string): void;
  warn(text: string): void;
}

export function piShellHandlerCallbacks(deps: PiShellHandlerDeps): PiShellCallbacks {
  return {
    onContextInject: async (_sid, report, mid) => {
      const text = shellCommandMessage(report);
      await deps.sendMessage(
        {
          content: text,
          customType: "envoy-message",
          details: { dispatchMessageId: mid },
          display: true,
        },
        { deliverAs: "nextTurn", triggerTurn: false }
      );
    },
    onReport: (sid, report, mid) => {
      deps.recordAgentStream(sid, report, mid);
    },
    warn: (text) => deps.warn(text),
  };
}

export function createPiShellAdapter(
  state: PiShellState,
  callbacks?: PiShellCallbacks
): ShellHostAdapter {
  const session: ShellSessionState = {
    sessionId: state.sessionId(),
    isShuttingDown: () => state.isShuttingDown(),
    isSessionOpen: (sid) => state.isSessionOpen(sid),
    isSessionCurrent: (sid) => state.isSessionCurrent(sid),
    getWorkingDirectory: () => state.workingDirectory(),
  };
  return {
    session,
    shellConfig: () => ompShellConfig(),
    beforeExecute: callbacks?.beforeExecute,
    onCommandStarted: (sessionId, claim) => {
      callbacks?.onCommandStarted?.(sessionId, claim.command);
    },
    onCommandFinished: (sessionId, command) => {
      callbacks?.onCommandFinished?.(sessionId, command);
    },
    onContextInject: callbacks?.onContextInject,
    onReport: callbacks?.onReport,
  };
}

function ompShellConfig(): ShellConfig {
  const { shell, env, prefix } = procmgr.getShellConfig();
  return { shell, env, prefix };
}

export async function runPiShellCommand(
  adapter: ShellHostAdapter,
  sessionId: string,
  body: string,
  options?: {
    readonly messageId?: string;
    readonly limitMs?: number;
  }
): Promise<ShellCommandOutcome | undefined> {
  const command = shellCommandFrom(body);
  if (command === undefined) return undefined;
  return executeShellCommand(adapter, sessionId, command, body, {
    limitMs: options?.limitMs ?? SHELL_COMMAND_LIMIT_MS,
    messageId: options?.messageId,
  });
}

export function refusePiShellOnClose(shuttingDown: boolean, body: string): string {
  return shuttingDown ? shellCommandShutdownReport(body) : shellCommandMovedReport(body);
}

export function piShellCommandScope(
  commands?: Map<string, RunningShellCommand>,
): CommandScope {
  return commands !== undefined ? createCommandScope(commands) : createCommandScope();
}

export {
  type CommandScope,
  type RunningShellCommand,
  checkShellRefusal,
  createCommandScope,
  executeShellCommand,
  getRunningCommand,
  SHELL_COMMAND_LIMIT_MS,
  type ShellCommandOutcome,
  type ShellHostAdapter,
  shellCommandFrom,
  shellCommandMessage,
  stopAllCommands,
  stopSessionCommands,
};
