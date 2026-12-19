declare module "@oh-my-pi/pi-coding-agent" {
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
}

/** The host's process-wide roster of agent sessions (`packages/coding-agent/src/registry/agent-registry.ts`). */
declare module "@oh-my-pi/pi-coding-agent/registry/agent-registry" {
  export type AgentKind = "main" | "sub" | "advisor";
  export interface AgentRef {
    readonly id: string;
    readonly kind: AgentKind;
    /** Null exactly when parked or aborted. These are `AgentSession` getters, absent on a build
     *  older than them. The pin's file commands and prompt templates both require descriptions. */
    readonly session: {
      readonly sessionManager: {
        getSessionId(): string;
        /** The live branch, read when a subagent inherits its parent's answers list. */
        getBranch?(): readonly unknown[];
      };
      readonly slashCommands?: readonly { readonly name: string; readonly description: string }[];
      readonly promptTemplates?: readonly { readonly name: string; readonly description: string }[];
      /** The current model; undefined when the session has none selected. */
      readonly model?: { readonly provider: string; readonly id: string };
      /** The configured thinking level `/effort` reports; undefined when the model's default
       *  applies. */
      configuredThinkingLevel?(): string | undefined;
      /** Every model the session can switch to, in the host's order. */
      getAvailableModels?(): readonly { readonly provider: string; readonly id: string }[];
      /** The effort selectors `/effort` offers for the current model; empty when it has no
       *  adjustable thinking. */
      getAvailableEffortSelectors?(): readonly string[];
    } | null;
    readonly sessionFile: string | null;
  }

  export class AgentRegistry {
    static global(): AgentRegistry;
    list(): AgentRef[];
  }
}

declare module "@oh-my-pi/pi-coding-agent/utils/clipboard" {
  export function copyToClipboard(text: string): Promise<void>;
}

declare module "@oh-my-pi/pi-coding-agent/task/discovery" {
  /** The task agents the `task` tool resolves for `cwd`. */
  export function discoverAgents(
    cwd: string
  ): Promise<{ readonly agents: readonly { readonly name: string }[] }>;
}

declare module "@oh-my-pi/pi-coding-agent/web/search/index" {
  /** One web search through the configured provider. */
  export function runSearchQuery(
    args: { readonly query: string; readonly limit: number },
    options: { readonly sessionId?: string; readonly signal: AbortSignal }
  ): Promise<{
    readonly content?: readonly { readonly type: string; readonly text?: string }[];
    readonly details?: unknown;
  }>;
}

declare module "@oh-my-pi/pi-coding-agent/mcp/loader" {
  /** The manager `discoverAndLoadMCPTools` connects the configured servers through. */
  export interface MCPServerManager {
    waitForPendingConnections(): Promise<void>;
    getConnectionStatus(name: string): string;
    disconnectAll(): Promise<void>;
  }
  /** Every configured MCP server for `cwd`, connected through a manager of its own, and the
   *  errors the connections raised: what the package index's `discoverMCPServers(cwd)` answers,
   *  since it makes this call. */
  export function discoverAndLoadMCPTools(
    cwd: string
  ): Promise<{ readonly manager: MCPServerManager; readonly errors: readonly unknown[] }>;
}

declare module "@oh-my-pi/pi-coding-agent/extensibility/skills" {
  /** Every skill loaded for `cwd` under the skills settings (`cfgSkills.get(settings)`). */
  export function loadSkills(options: {
    readonly cwd: string;
    readonly disabledExtensions: readonly string[];
    readonly [setting: string]: unknown;
  }): Promise<{ readonly skills: readonly { readonly filePath: string }[] }>;
}

declare module "@oh-my-pi/pi-coding-agent/config/settings" {
  /** The host's live settings object; the `cfg*` accessors read it. */
  export class Settings {}
  export const settings: Settings;
}

declare module "@oh-my-pi/pi-coding-agent/extensibility/settings" {
  import type { Settings } from "@oh-my-pi/pi-coding-agent/config/settings";
  export const cfgDisabledExtensions: { get(settings: Settings): string[] };
  export const cfgSkills: { get(settings: Settings): Record<string, unknown> };
}

/** The host's error classifiers (`packages/ai/src/error/` of cybermonklabs/oh-my-pi, the `./error`
 * subpath of its package). */
declare module "@oh-my-pi/pi-ai/error" {
  /** Whether `error` (an error, its causes, an assistant message or a message string) is OpenAI's
   * `cyber_policy` refusal (`flags.ts:1044` at the pinned tag). The host sets a `prompt_result`'s
   * `code: "cyber_policy"` from it. */
  export function isCyberPolicyRefusal(error: unknown): boolean;
}

declare module "@oh-my-pi/pi-coding-agent/extensibility/extensions/loader" {
  /** Where discovery found an extension: a project's own, the user's, an explicit or configured
   * path, or a host's inline factory. Oh My Pi declares it in `extensibility/extensions/types.ts`
   * (`ExtensionScope`, line 2687 at v18.18.6-sami.20261130-161159); it is a type alone, so
   * declaring it here beside its one reader changes nothing at run time. */
  export type ExtensionScope = "project" | "user" | "explicit" | "inline";
  /** One extension discovery found: its module path and the scope it was found at
   * (`ExtensionPathEntry`, `extensibility/extensions/types.ts:2690-2693` at
   * v18.18.6-sami.20261130-161159). */
  export interface ExtensionPathEntry {
    readonly path: string;
    readonly scope: ExtensionScope;
  }
  /** Every extension loaded for `cwd`, each found once: the native modules, the hooks and the
   * installed plugins' modules, then the explicit paths, less the disabled
   * (`extensibility/extensions/loader.ts:804-883` at v18.18.6-sami.20261130-161159). Each is an
   * entry; v18.18.6-sami.20261123-024918 returns the bare paths. */
  export function discoverExtensionPaths(
    explicit: readonly string[],
    cwd: string,
    disabled: readonly string[]
  ): Promise<ExtensionPathEntry[]>;
}

declare module "@oh-my-pi/pi-coding-agent/mcp/config" {
  /** Every configured MCP server by name, and the file each configuration came from. */
  export function loadAllMCPConfigs(cwd: string): Promise<{
    readonly configs: Record<string, unknown>;
    readonly sources: Record<string, { readonly path: string }>;
  }>;
}

declare module "@oh-my-pi/pi-coding-agent/task/settings" {
  import type { Settings } from "@oh-my-pi/pi-coding-agent/config/settings";
  export const cfgTaskDisabledAgents: { get(settings: Settings): string[] };
}

/** Our fork's typed-input module; a host without it fails the import. */
declare module "@oh-my-pi/pi-coding-agent/extensibility/extensions/send-user-input-handler" {
  export interface UserInputBuiltinCommand {
    readonly name: string;
    /** The other names the host runs it by (`/models` for `/model`). */
    readonly aliases: readonly string[];
    readonly description: string;
    /** True when only the interactive terminal runs it, so `sendUserInput` answers `terminal-only`. */
    readonly terminalOnly: boolean;
  }
  export function listUserInputBuiltinCommands(): UserInputBuiltinCommand[];
}
