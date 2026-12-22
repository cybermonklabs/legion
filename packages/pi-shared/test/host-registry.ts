/**
 * Test double for the host's `AgentRegistry` (`@oh-my-pi/pi-coding-agent`), shared by every
 * plugin's suites. `bun test` runs the suites in one process, and a module evaluated
 * under one suite's `mock.module` keeps that binding for the rest of the run, so every suite's
 * mock of the host package spreads this in and the roster itself lives on `globalThis`: whichever
 * mock won, the subagent check (`registeredSubagent`) reads the roster the running test filled.
 */

/** A file command or prompt template as the host's `AgentSession` getters list it. */
export interface TestSessionCommand {
  readonly name: string;
  readonly description: string;
}

export interface TestAgentRef {
  readonly id: string;
  readonly kind: "main" | "sub" | "advisor";
  readonly parentId?: string;
  readonly ancestors?: readonly string[];
  /** The id of the main session whose subagent tree the agent joined. */
  readonly history?: { readonly rootSessionId?: string };
  readonly session: {
    readonly sessionManager: { getSessionId(): string };
    /** The live session's `slashCommands` and `promptTemplates`, which pi-envoy's commands
     *  frame lists. */
    readonly slashCommands?: readonly TestSessionCommand[];
    readonly promptTemplates?: readonly TestSessionCommand[];
    /** The live session's model and thinking-level getters, which pi-envoy's settings frame
     *  reads. */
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
 * which `@legion/pi-shared/session-history` reads from the host package): one class for the whole
 * test process, since every suite's mock spreads this object in, so a fence a stand-in manager
 * throws is the one the plugin under test recognizes, whichever mock won.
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
  SessionHistoryNotLoadedError: TestSessionHistoryNotLoadedError,
};
