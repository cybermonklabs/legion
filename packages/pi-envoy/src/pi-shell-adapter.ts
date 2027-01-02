import type { ShellHostAdapter, ShellSessionState } from "@legion/envoy-client/shell-host";
import { ompShellConfig } from "./typed-shell";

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
    shellConfig: ompShellConfig,
    beforeExecute: callbacks?.beforeExecute,
    onCommandStarted: (sessionId, claim) => {
      callbacks?.onCommandStarted?.(sessionId, claim.command);
    },
    onCommandFinished: (sessionId, command) => {
      callbacks?.onCommandFinished?.(sessionId, command);
    },
    onContextInject: callbacks?.onContextInject,
    onReport: callbacks?.onReport,
    ...(callbacks?.warn === undefined ? {} : { warn: callbacks.warn }),
  };
}
