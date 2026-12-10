/**
 * Test double for the host's agent registry module
 * (`@oh-my-pi/pi-coding-agent/registry/agent-registry`), shared by every plugin's suites.
 * `@legion/pi-shared/subagent-session` imports that module once, as it loads, and `bun test` runs
 * a package's files in one process, where it loads once for all of them. So every suite that loads
 * it mocks the registry module with this object first, and the roster itself lives on
 * `globalThis`: whichever suite loaded it, the roster reads (`hostAgentRoster`) find what the
 * running test filled.
 */

/** A file command or prompt template as the host's `AgentSession` getters list it. */
export interface TestSessionCommand {
  readonly name: string;
  readonly description: string;
}

export interface TestAgentRef {
  readonly id: string;
  readonly kind: "main" | "sub" | "advisor";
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

export const hostAgentRegistryMock = {
  AgentRegistry: { global: () => ({ list: () => testAgentRoster() }) },
};
