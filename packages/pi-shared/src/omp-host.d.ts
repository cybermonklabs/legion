declare module "@oh-my-pi/pi-coding-agent" {
  export function copyToClipboard(text: string): Promise<void>;

  export class SessionHistoryNotLoadedError extends Error {
    constructor(operation: string);
  }

  export type AgentKind = "main" | "sub" | "advisor";
  export interface AgentRef {
    readonly id: string;
    readonly kind: AgentKind;
    readonly parentId?: string;
    readonly ancestors?: readonly string[];
    readonly history?: { readonly rootSessionId?: string };
    readonly session: {
      readonly sessionManager: {
        getSessionId(): string;
        getBranch?(): readonly unknown[];
        isHistoryLoaded?(): boolean;
        loadHistory?(reason?: string): Promise<void>;
      } & (
        | { readonly readReducer?: undefined }
        | {
            getEntries(): readonly unknown[];
            readonly readReducer: <State, Answer, Query>(
              reducer: import("./pi-types").SessionReducer<State, Answer, Query>,
              query: Query,
              now?: number
            ) => Answer;
          }
      );
      readonly slashCommands?: readonly { readonly name: string; readonly description: string }[];
      readonly promptTemplates?: readonly { readonly name: string; readonly description: string }[];
      readonly model?: { readonly provider: string; readonly id: string };
      configuredThinkingLevel?(): string | undefined;
      getAvailableModels?(): readonly { readonly provider: string; readonly id: string }[];
      getAvailableEffortSelectors?(): readonly string[];
    } | null;
    readonly sessionFile: string | null;
    readonly status?: string;
  }

  export class AgentRegistry {
    static global(): AgentRegistry;
    list(): AgentRef[];
    onChange?(listener: (event: { type: string; ref: AgentRef }) => void): () => void;
  }

  export interface ExtensionAgent {
    readonly id: string;
  }

  export interface ExtensionAgentsApi {
    list(): readonly ExtensionAgent[];
    get(agentId: string): ExtensionAgent | undefined;
    ensureLive(
      agentId: string,
      options: { readonly parentSessionFile: string }
    ): Promise<ExtensionAgent>;
    prompt(agentId: string, content: string): Promise<void>;
  }

  export function discoverAgents(
    cwd: string
  ): Promise<{ readonly agents: readonly { readonly name: string }[] }>;

  export function runSearchQuery(
    args: { readonly query: string; readonly limit: number },
    options: { readonly sessionId?: string; readonly signal: AbortSignal }
  ): Promise<{
    readonly content?: readonly { readonly type: string; readonly text?: string }[];
    readonly details?: unknown;
  }>;

  export interface MCPServerManager {
    waitForPendingConnections(): Promise<void>;
    getConnectionStatus(name: string): string;
    disconnectAll(): Promise<void>;
  }
  export function discoverMCPServers(
    cwd: string
  ): Promise<{ readonly manager: MCPServerManager; readonly errors: readonly unknown[] }>;

  export function loadSkills(options: {
    readonly cwd: string;
    readonly disabledExtensions: readonly string[];
    readonly [setting: string]: unknown;
  }): Promise<{ readonly skills: readonly { readonly filePath: string }[] }>;
}

declare module "@oh-my-pi/pi-coding-agent/config/settings" {
  export class Settings {}
  export const settings: Settings;
}

declare module "@oh-my-pi/pi-coding-agent/extensibility/settings" {
  import type { Settings } from "@oh-my-pi/pi-coding-agent/config/settings";
  export const cfgDisabledExtensions: { get(settings: Settings): string[] };
  export const cfgSkills: { get(settings: Settings): Record<string, unknown> };
}

declare module "@oh-my-pi/pi-tui/text/width" {
  export function visibleWidth(text: string): number;
}

declare module "@oh-my-pi/pi-ai/error" {
  export function isCyberPolicyRefusal(error: unknown): boolean;
}

declare module "@oh-my-pi/pi-coding-agent/extensibility/extensions/loader" {
  export type ExtensionScope = "project" | "user" | "explicit" | "inline";
  export interface ExtensionPathEntry {
    readonly path: string;
    readonly scope: ExtensionScope;
  }
  export function discoverExtensionPaths(
    explicit: readonly string[],
    cwd: string,
    disabled: readonly string[]
  ): Promise<ExtensionPathEntry[]>;
}

declare module "@oh-my-pi/pi-coding-agent/mcp/config" {
  export function loadAllMCPConfigs(cwd: string): Promise<{
    readonly configs: Record<string, unknown>;
    readonly sources: Record<string, { readonly path: string }>;
  }>;
}

declare module "@oh-my-pi/pi-coding-agent/task/settings" {
  import type { Settings } from "@oh-my-pi/pi-coding-agent/config/settings";
  export const cfgTaskDisabledAgents: { get(settings: Settings): string[] };
}

declare module "@oh-my-pi/pi-coding-agent/extensibility/extensions/send-user-input-handler" {
  export interface UserInputBuiltinCommand {
    readonly name: string;
    readonly aliases: readonly string[];
    readonly description: string;
    readonly terminalOnly: boolean;
  }
  export function listUserInputBuiltinCommands(): UserInputBuiltinCommand[];
}
