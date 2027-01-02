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
  readonly status?: string;
  readonly createdAt?: number;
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
