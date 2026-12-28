import { procmgr } from "@oh-my-pi/pi-utils";
import { shellCommandFrom } from "@legion/contracts/agent-stream";
import {
  type ShellCommandOutcome,
  type ShellHostAdapter,
  type ShellSessionState,
  checkShellRefusal,
  executeShellCommand,
  getRunningCommand,
  stopAllCommands,
  stopSessionCommands,
  SHELL_COMMAND_LIMIT_MS,
} from "@legion/envoy-client/shell-host";
import type { ShellConfig } from "@legion/envoy-client/typed-shell";
import {
  shellCommandMessage,
  shellCommandShutdownReport,
  shellCommandMovedReport,
} from "@legion/envoy-client/typed-shell";

export interface PiShellState {
  sessionId(): string;
  isShuttingDown(): boolean;
  isSessionOpen(sessionId: string): boolean;
  isSessionCurrent(sessionId: string): boolean;
  workingDirectory(): string;
}

export interface PiShellCallbacks {
  /**
   * Inject the report into the model's next-turn context without triggering
   * a new model turn.  Called when the command finishes and the session is
   * still open (the result was not withheld).
   * Pi calls `pi.sendMessage` with `deliverAs: "nextTurn", triggerTurn: false`.
   */
  onContextInject?(sessionId: string, report: string, messageId: string): Promise<void>;
  /**
   * Record the report to the agent stream so it appears in the live view
   * and conversation replay.  Called after the command finishes regardless
   * of whether the session is still open.
   */
  onReport?(sessionId: string, report: string, messageId: string): void;
  onCommandStarted?(sessionId: string, command: string): void;
  onCommandFinished?(sessionId: string, command: string): void;
  warn?(text: string): void;
}

/**
 * Dependencies for the production Pi shell handler as wired in envoy.ts
 * `runShellCommandTurn`. Extracting these lets the test exercise the same
 * callback construction the production code uses.
 */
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
    },
  ): void | Promise<void>;
  recordAgentStream(
    sessionId: string,
    report: string,
    messageId: string,
  ): void;
  warn(text: string): void;
}

/**
 * Build the `PiShellCallbacks` that the production handler uses.
 * `envoy.ts` calls this, and the test calls the same function with
 * mock dependencies, so removing any callback here breaks the test.
 */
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
        { deliverAs: "nextTurn", triggerTurn: false },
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
  callbacks?: PiShellCallbacks,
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
  },
): Promise<ShellCommandOutcome | undefined> {
  const command = shellCommandFrom(body);
  if (command === undefined) return undefined;
  return executeShellCommand(adapter, sessionId, command, body, {
    limitMs: options?.limitMs ?? SHELL_COMMAND_LIMIT_MS,
    messageId: options?.messageId,
  });
}

export function refusePiShellOnClose(
  shuttingDown: boolean,
  body: string,
): string {
  return shuttingDown
    ? shellCommandShutdownReport(body)
    : shellCommandMovedReport(body);
}

export {
  checkShellRefusal,
  executeShellCommand,
  getRunningCommand,
  stopAllCommands,
  stopSessionCommands,
  shellCommandMessage,
  shellCommandFrom,
  SHELL_COMMAND_LIMIT_MS,
  type ShellCommandOutcome,
  type ShellHostAdapter,
};
