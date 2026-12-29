export interface TestSessionCommand {
  readonly name: string;
  readonly description: string;
}

export interface TestAgentRef {
  readonly id: string;
  readonly kind: "main" | "sub" | "advisor";
  readonly parentId?: string;
  readonly ancestors?: readonly string[];
  readonly history?: { readonly rootSessionId?: string };
  readonly session: {
    readonly sessionManager: { getSessionId(): string };
    readonly slashCommands?: readonly TestSessionCommand[];
    readonly promptTemplates?: readonly TestSessionCommand[];
    readonly model?: { readonly provider: string; readonly id: string };
    configuredThinkingLevel?(): string | undefined;
    getAvailableModels?(): readonly { readonly provider: string; readonly id: string }[];
    getAvailableEffortSelectors?(): readonly string[];
  } | null;
  readonly sessionFile: string | null;
}

const ROSTER = Symbol.for("legion.pi-envoy.test-agent-roster");

interface GlobalRoster {
  [ROSTER]?: TestAgentRef[];
}

export function testAgentRoster(): TestAgentRef[] {
  const store = globalThis as unknown as GlobalRoster;
  store[ROSTER] ??= [];
  return store[ROSTER];
}

/**
 * The host's fence of a session read from its newest compaction on (`SessionHistoryNotLoadedError`,
 * which `@legion/pi-shared/session-history` reads from the host's own module): one class for the
 * whole test process, since every suite mocks that module with `hostSessionHistoryErrorMock`, so a
 * fence a stand-in manager throws is the one the plugin under test recognizes, whichever mock won.
 */
export class TestSessionHistoryNotLoadedError extends Error {
  readonly pastBound: boolean;

  constructor(operation: string, pastBound = false) {
    super(`Cannot ${operation}: the session's older entries are not loaded`);
    this.name = "SessionHistoryNotLoadedError";
    this.pastBound = pastBound;
  }
}

export const hostAgentRegistryMock = {
  AgentRegistry: { global: () => ({ list: () => testAgentRoster() }) },
};

export const hostSessionHistoryErrorMock = {
  SessionHistoryNotLoadedError: TestSessionHistoryNotLoadedError,
};
