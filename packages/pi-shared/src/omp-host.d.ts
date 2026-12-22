declare module "@oh-my-pi/pi-coding-agent" {
  export function copyToClipboard(text: string): Promise<void>;

  /** The fence of a session read from its newest compaction on (`session/session-history-error.ts`,
   *  exported from the root since session reducers): thrown by a read that needs entries before
   *  that compaction's cut the session has not loaded. Absent on an earlier build. */
  export class SessionHistoryNotLoadedError extends Error {
    constructor(operation: string);
  }

  /** Oh My Pi's lock-free read of a stored transcript, as its `loadSessionMessagesReadOnly`
   *  (`session/session-loader.ts`) reads one: it opens no writer and takes no claim. The load gives
   *  the file's raw records, the header first; the next three edit them in place as the host does
   *  after a load (`session-migrations.ts`, `tool-result-prunes.ts`, `entry-patches.ts`). */
  export function loadEntriesFromFile(
    filePath: string,
    storage: import("./pi-types").SessionTranscriptStorage
  ): Promise<unknown[]>;
  export function migrateToCurrentVersion(entries: unknown[]): boolean;
  export function applyToolResultPrunes(entries: readonly unknown[]): boolean;
  export function applyEntryPatches(entries: readonly unknown[]): boolean;
  /** The leaf a resume of the session opens at, from its entries in file order, the header
   *  excluded (`session/session-entries.ts`). */
  export function resolveSessionLeafId(entries: readonly unknown[]): string | null;
  /** Oh My Pi's session manager class, as far as a plugin reads it: its count, for the process, of
   *  whole reads by reason (`session/session-manager.ts`), where a history load for a read past a
   *  reducer's bound counts under the load's reason. */
  export const SessionManager: {
    new (...args: never[]): unknown;
    readonly historyFallbacks: Record<string, number>;
  };

  /** The host's process-wide roster of agent sessions (`packages/coding-agent/src/registry/agent-registry.ts`). */
  export type AgentKind = "main" | "sub" | "advisor";
  export interface AgentRef {
    readonly id: string;
    readonly kind: AgentKind;
    /** The agent that spawned this one; absent on a top-level session. */
    readonly parentId?: string;
    /** The ids above this agent, nearest first, as the registry knew them when it minted the
     *  entry; a subagent in between that ended since stays in them. Absent on an entry no
     *  registry minted. */
    readonly ancestors?: readonly string[];
    /** `rootSessionId`: the id of the main session whose subagent tree this agent joined,
     *  recorded at its spawn or restore. */
    readonly history?: { readonly rootSessionId?: string };
    /** Null exactly when parked or aborted. These are `AgentSession` getters, absent on a build
     *  older than them. The pin's file commands and prompt templates both require descriptions. */
    readonly session: {
      readonly sessionManager: {
        getSessionId(): string;
        /** Present on the local SessionManager, not on a cross-thread peer's manager handle
         *  (`session/agent-session-handle.ts`, `thread/peer-agent-session.ts` of Oh My Pi). */
        getBranch?(): readonly unknown[];
        /** Local reducer-capable manager's history status and pure prefix load. */
        isHistoryLoaded?(): boolean;
        loadHistory?(reason?: string): Promise<void>;
      } & (
        | { readonly readReducer?: undefined }
        | {
            /** Only a local manager exposes reducers and its fenced entry accessor. */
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

  /** The task agents the `task` tool resolves for `cwd` (`discoverAgents` in the agents module). */
  export function discoverAgents(
    cwd: string
  ): Promise<{ readonly agents: readonly { readonly name: string }[] }>;

  /** One web search through the configured provider (`runSearchQuery` in `web/search`). */
  export function runSearchQuery(
    args: { readonly query: string; readonly limit: number },
    options: { readonly sessionId?: string; readonly signal: AbortSignal }
  ): Promise<{
    readonly content?: readonly { readonly type: string; readonly text?: string }[];
    readonly details?: unknown;
  }>;

  /** The manager `discoverMCPServers` connects the configured servers through. */
  export interface MCPServerManager {
    waitForPendingConnections(): Promise<void>;
    getConnectionStatus(name: string): string;
    disconnectAll(): Promise<void>;
  }
  export function discoverMCPServers(
    cwd: string
  ): Promise<{ readonly manager: MCPServerManager; readonly errors: readonly unknown[] }>;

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

/** Upstream Oh My Pi's text measure (`packages/tui/src/text/width.ts` at v19.8.2); our fork has no
 * such module, so pi-envoy imports it only dynamically. */
declare module "@oh-my-pi/pi-tui/text/width" {
  export function visibleWidth(text: string): number;
}

/** The host's error classifiers (`packages/ai/src/error/` of cybermonklabs/oh-my-pi, the `./error`
 * subpath of its package). */
declare module "@oh-my-pi/pi-ai/error" {
  /** Whether `error` (an error, its causes, an assistant message or a message string) is OpenAI's
   * `cyber_policy` refusal (`flags.ts:1132` at the pinned tag); the reply of a call a model-call
   * guard held is none. The host sets a `prompt_result`'s `code: "cyber_policy"` from it. */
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
