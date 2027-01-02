import type { ExtensionAgentsApi } from "@oh-my-pi/pi-coding-agent";

declare const journalBindingBrand: unique symbol;
declare const entryReferenceBrand: unique symbol;
declare const durableEntryBrand: unique symbol;

export interface JournalBinding {
  readonly sessionId: string;
  readonly journalId: string;
  readonly [journalBindingBrand]: true;
}

export interface EntryReference {
  readonly binding: JournalBinding;
  readonly entryId: string;
  readonly [entryReferenceBrand]: true;
}

export interface DurableEntry extends EntryReference {
  readonly [durableEntryBrand]: true;
}

export interface MessageReceipt {
  readonly admitted: Promise<void>;
  readonly durable: Promise<DurableEntry>;
}

export interface HostModel {
  readonly provider: string;
  readonly id: string;
  readonly identity?: { readonly class?: string };
  readonly api?: string;
  readonly maxTokens?: number;
  readonly reasoning?: boolean;
  readonly thinking?: { readonly prefixBinding?: boolean };
  readonly compat?: { readonly supportsDeveloperRole?: boolean; readonly [key: string]: unknown };
}

export interface HostSessionStorage {
  readonly readText: (path: string) => Promise<string>;
  readonly readTextFrom?: (
    path: string,
    offset: number,
    maxBytes?: number
  ) => Promise<{ readonly text: string; readonly size: number }>;
}

export interface SessionContext {
  readonly cwd: string;
  readonly hasUI: boolean;
  readonly taskDepth?: number;
  readonly agent?: { readonly kind: "main" | "sub"; readonly id?: string };
  readonly sessionManager: {
    readonly getSessionId: () => string;
    readonly getSessionName?: () => string | undefined;
    readonly getHeader?: () => {
      readonly title?: string;
      readonly titleSource?: "auto" | "user";
      readonly timestamp?: string;
      readonly parentSession?: string;
      readonly journalId?: string;
    } | null;
    readonly getSessionFile: () => string | undefined;
    readonly getSessionDir?: () => string;
    readonly ensureOnDisk: () => Promise<void>;
    readonly getBranch?: () => readonly unknown[];
    readonly getBranchView?: () => readonly unknown[];
    readonly getLeafId?: () => string | null;
    readonly getEntry?: (id: string) => unknown;
    readonly getEntries: () => readonly unknown[];
    readonly getEntriesView?: () => readonly unknown[];
    readonly loadedMalformedRecords?: number;
    readonly flushSyncThenConfirm?: () => Promise<void> | undefined;
    readonly getJournalBinding?: () => JournalBinding;
    readonly getEntryReference?: (binding: JournalBinding, entryId: string) => EntryReference;
    readonly confirmEntry?: (reference: EntryReference) => Promise<DurableEntry>;
    readonly getStorage?: () => HostSessionStorage;
  };
  readonly setInterval: (callback: () => void, intervalMs: number) => void;
  readonly setTimeout: (callback: () => void | Promise<void>, delayMs: number) => void;
  readonly mode?: "tui" | "rpc" | "json" | "print";
  readonly runEphemeralTurn?: (options: {
    readonly promptText: string;
    readonly signal?: AbortSignal;
  }) => Promise<{ readonly replyText: string }>;
  readonly isIdle?: () => boolean;
  readonly abort?: () => void | Promise<void>;
  readonly hasPendingMessages?: () => boolean;
  readonly withdrawQueued?: (
    tags: readonly string[],
    options?: { readonly forInterrupt?: boolean }
  ) => {
    readonly withdrawn: readonly { readonly tag: string }[];
    readonly taken: readonly string[];
  };
  readonly withdrawsQueuedCards?: true;
  readonly models?: {
    readonly list: () => readonly HostModel[];
    readonly current: () => HostModel | undefined;
    readonly resolve: (spec: string) => HostModel | undefined;
    readonly recordFailure?: (
      model: HostModel,
      failure: { readonly reason: string; readonly untilMs?: number }
    ) => number;
  };
  readonly compact?: (options: {
    readonly origin?: "outside" | "inside";
    readonly mode?: "soft" | "remote" | "snapcompact";
  }) => Promise<void>;
  readonly getAsyncJobSnapshot?: () => AsyncJobSnapshot | null;
  readonly getContextUsage?: () => ContextUsage | undefined;
  readonly ui: {
    readonly notify: (message: string, level: "info" | "warning") => void;
    readonly setWidget?: (key: string, lines: string[] | undefined) => void;
  };
}

export interface AsyncJobSnapshot {
  readonly running: readonly AsyncJob[];
  readonly recent: readonly AsyncJob[];
  readonly delivery: AsyncJobDelivery;
}

export interface AsyncJob {
  readonly id: string;
  readonly type: string;
  readonly status: "running" | "completed" | "failed" | "cancelled";
  readonly label: string;
  readonly command?: string;
  readonly startTime: number;
  readonly endTime?: number;
  readonly agentId?: string;
  readonly ownerId?: string;
}

export interface AsyncJobDelivery {
  readonly queued: number;
  readonly delivering: boolean;
  readonly nextRetryAt?: number;
  readonly pendingJobIds: readonly string[];
}

export interface ContextUsage {
  readonly tokens: number;
  readonly contextWindow: number;
  readonly percent: number | null;
}

export type SideTurn = (input: {
  readonly prompt: string;
  readonly signal?: AbortSignal;
}) => Promise<{ readonly replyText: string }>;

export type SessionSwitchReason = "new" | "resume" | "fork" | "handoff";

export interface SessionSwitchEvent {
  readonly reason: SessionSwitchReason;
}

export interface BeforeAgentStartEvent {
  readonly reason: "prompt" | "revive" | "wake";
  readonly prompt: string;
  readonly systemPrompt?: readonly string[];
}

export interface BeforeProviderRequestEvent {
  readonly payload?: unknown;
}

export interface ExtensionMessage {
  readonly customType: string;
  readonly content: string;
  readonly display: boolean;
  readonly attribution?: "user" | "agent";
  readonly details?: Readonly<Record<string, unknown>>;
}

export interface BeforeAgentStartResult {
  readonly message?: ExtensionMessage;
  readonly systemPrompt?: readonly string[];
  readonly replaceSystemPromptPrefix?: boolean;
}

export interface ToolCallEvent {
  readonly toolName: string;
  readonly toolCallId: string;
  readonly input: Record<string, unknown>;
}

export interface ToolResultEvent {
  readonly toolName: string;
  readonly toolCallId: string;
  readonly input: Record<string, unknown>;
  readonly details: unknown;
  readonly isError: boolean;
}

export interface AgentEndMessage {
  readonly role?: string;
  readonly provider?: string;
  readonly model?: string;
  readonly stopReason?: string;
  readonly stopDetails?: {
    readonly type?: string | null;
    readonly category?: string | null;
    readonly explanation?: string | null;
  } | null;
  readonly errorMessage?: string;
  readonly errorStatus?: number;
  readonly heldByModelCallGuard?: true;
  readonly timestamp?: number;
}

export interface AssistantMessageEvent {
  readonly message: AgentEndMessage;
}

export interface AgentEndEvent {
  readonly willContinue?: boolean;
  readonly awaitingAsyncWork?: boolean;
  readonly messages?: readonly AgentEndMessage[];
}

export interface RetryFallbackAppliedEvent {
  readonly from: string;
  readonly to: string;
  readonly role: string;
  readonly reason?: string;
}

export interface MessageStartEvent {
  readonly message: unknown;
}

export interface SessionStopEvent {
  readonly last_assistant_message?: unknown;
  readonly stop_hook_active?: boolean;
  readonly signal: AbortSignal;
}

export interface CompactionPreparation {
  firstKeptEntryId: string;
  messagesToSummarize: unknown[];
  turnPrefixMessages: unknown[];
  recentMessages: unknown[];
  recentEntryIds?: string[];
  isSplitTurn: boolean;
}

export interface SessionBeforeCompactEvent {
  readonly preparation: CompactionPreparation;
  readonly branchEntries: readonly unknown[];
}

export interface SessionStopEventResult {
  readonly continue: true;
  readonly additionalContext: string;
}

export interface ToolCallEventResult {
  readonly block?: boolean;
  readonly reason?: string;
  readonly input?: Record<string, unknown>;
  readonly deadlineMs?: number;
}

export interface ToolExecutionStartEvent {
  readonly toolCallId: string;
  readonly toolName: string;
  readonly args: unknown;
}

export interface ToolExecutionEndEvent {
  readonly toolCallId: string;
}

export interface TurnEndEvent {
  readonly message?: AgentEndMessage;
}

export interface ResourcesDiscoverResult {
  readonly skillPaths?: readonly string[];
}

export interface ContextEvent {
  readonly messages: readonly unknown[];
}

export interface ContextEventResult {
  readonly messages?: readonly unknown[];
}

export interface InputEvent {
  readonly text: string;
  readonly images?: readonly ImageContent[];
  readonly source: "interactive" | "rpc" | "extension";
}

export interface InputEventResult {
  readonly handled?: boolean;
  readonly text?: string;
  readonly images?: readonly ImageContent[];
}

export interface PiEventContract {
  readonly resources_discover: {
    readonly event: unknown;
    readonly result: ResourcesDiscoverResult;
  };
  readonly session_before_switch: {
    readonly event: SessionSwitchEvent;
    readonly result: undefined;
  };
  readonly session_before_branch: { readonly event: unknown; readonly result: undefined };
  readonly session_start: { readonly event: unknown; readonly result: undefined };
  readonly session_switch: { readonly event: SessionSwitchEvent; readonly result: undefined };
  readonly session_clear: { readonly event: unknown; readonly result: undefined };
  readonly session_branch: { readonly event: unknown; readonly result: undefined };
  readonly session_tree: { readonly event: unknown; readonly result: undefined };
  readonly session_shutdown: { readonly event: unknown; readonly result: undefined };
  readonly before_agent_start: {
    readonly event: BeforeAgentStartEvent;
    readonly result: BeforeAgentStartResult;
  };
  readonly agent_start: { readonly event: unknown; readonly result: undefined };
  readonly agent_end: { readonly event: AgentEndEvent; readonly result: undefined };
  readonly assistant_message: { readonly event: AssistantMessageEvent; readonly result: undefined };
  readonly message_start: { readonly event: MessageStartEvent; readonly result: undefined };
  readonly message_update: { readonly event: MessageStartEvent; readonly result: undefined };
  readonly message_end: { readonly event: MessageStartEvent; readonly result: undefined };
  readonly turn_start: { readonly event: unknown; readonly result: undefined };
  readonly turn_end: { readonly event: TurnEndEvent; readonly result: undefined };
  readonly retry_fallback_applied: {
    readonly event: RetryFallbackAppliedEvent;
    readonly result: undefined;
  };
  readonly session_compact: { readonly event: unknown; readonly result: undefined };
  readonly auto_compaction_end: { readonly event: unknown; readonly result: undefined };
  readonly context: { readonly event: ContextEvent; readonly result: ContextEventResult };
  readonly before_provider_request: {
    readonly event: BeforeProviderRequestEvent;
    readonly result: unknown;
  };
  readonly session_before_compact: {
    readonly event: SessionBeforeCompactEvent;
    readonly result: undefined;
  };
  readonly input: { readonly event: InputEvent; readonly result: InputEventResult };
  readonly session_stop: {
    readonly event: SessionStopEvent;
    readonly result: SessionStopEventResult;
  };
  readonly tool_call: { readonly event: ToolCallEvent; readonly result: ToolCallEventResult };
  readonly tool_result: { readonly event: ToolResultEvent; readonly result: undefined };
  readonly tool_execution_start: {
    readonly event: ToolExecutionStartEvent;
    readonly result: undefined;
  };
  readonly tool_execution_end: {
    readonly event: ToolExecutionEndEvent;
    readonly result: undefined;
  };
}

export interface CommandContext {
  readonly cwd: string;
  readonly sessionManager: Pick<
    SessionContext["sessionManager"],
    "getSessionId" | "getSessionFile" | "ensureOnDisk" | "getBranch"
  >;
  readonly ui: {
    readonly notify: (message: string, level: "info" | "warning") => void;
  };
  readonly isIdle: () => boolean;
}

export interface TextContent {
  readonly type: "text";
  readonly text: string;
}

export interface ImageContent {
  readonly type: "image";
  readonly data: string;
  readonly mimeType: string;
}

export type ContentBlock = TextContent | ImageContent;

export interface ToolResult {
  readonly content: readonly ContentBlock[];
  readonly details: Readonly<Record<string, unknown>>;
  readonly isError?: boolean;
}

export interface RegisteredTool {
  readonly name: string;
  readonly label: string;
  readonly description: string;
  readonly defaultInactive?: boolean;
  readonly lenientArgValidation?: boolean;
  readonly parameters: unknown;
  readonly execute: (
    id: string,
    parameters: Record<string, unknown>,
    signal: AbortSignal | undefined,
    onUpdate: unknown,
    context: SessionContext
  ) => Promise<ToolResult>;
}

export interface ZodProperty {
  readonly optional: () => ZodProperty;
  readonly nullable: () => ZodProperty;
  readonly describe: (description: string) => ZodProperty;
  readonly min?: (value: number) => ZodProperty;
  readonly max?: (value: number) => ZodProperty;
}

export interface ZodNumberProperty extends ZodProperty {
  readonly int: () => ZodProperty;
}

export interface ZodStringProperty extends ZodProperty {
  readonly regex: (pattern: RegExp) => ZodProperty;
}

export interface PiZod {
  readonly object: (shape: Readonly<Record<string, unknown>>) => unknown;
  readonly string: () => ZodStringProperty;
  readonly number: () => ZodNumberProperty;
  readonly boolean: () => ZodProperty;
  readonly array: (item: unknown) => ZodProperty;
  readonly enum: (values: readonly string[]) => ZodProperty;
  readonly unknown: () => ZodProperty;
}

export interface MessageRenderOptions {
  readonly expanded: boolean;
}

export interface CardGlyphs {
  readonly topLeft: string;
  readonly topRight: string;
  readonly bottomLeft: string;
  readonly bottomRight: string;
  readonly horizontal: string;
  readonly vertical: string;
}

export type MessageRendererTheme = {
  readonly fg: (
    color: "borderMuted" | "customMessageLabel" | "customMessageText",
    text: string
  ) => string;
  readonly bold: (text: string) => string;
} & ({ readonly boxRound: CardGlyphs } | { readonly symbols: { readonly box: CardGlyphs } });

export interface RenderedRows {
  readonly render: (width: number) => readonly string[];
}

export interface RenderableMessage {
  readonly customType: string;
  readonly content: string | readonly ContentBlock[];
}

export type MessageRenderer = (
  message: RenderableMessage,
  options: MessageRenderOptions,
  theme: MessageRendererTheme
) => RenderedRows | undefined;

export type { ExtensionAgentsApi };

export interface UserInputResult {
  readonly handled: "prompt" | "command" | "skill" | "terminal-only" | "unavailable" | "withdrawn";
  readonly output?: string;
  readonly agentInvoked?: boolean;
}

export interface HostSlashCommand {
  readonly name: string;
  readonly description?: string;
  readonly source: "extension" | "prompt" | "skill";
}

export interface HostSessionFiles {
  readonly findSessionFiles: (id: string, sessionsRoot?: string) => Promise<readonly string[]>;
}

export interface PiApi {
  readonly zod: PiZod;
  readonly pi?: Partial<HostSessionFiles>;
  readonly agents?: ExtensionAgentsApi;
  readonly events?: {
    readonly on: (channel: string, handler: (data: unknown) => void) => () => void;
  };
  readonly sendMessage: (
    message:
      | {
          readonly customType: string;
          readonly content: string | readonly ContentBlock[];
          readonly display: boolean;
          readonly details?: Readonly<Record<string, unknown>>;
          readonly tag?: string;
        }
      | { readonly type: string },
    options?: {
      readonly deliverAs: "steer" | "aside" | "nextTurn" | "followUp";
      readonly triggerTurn: boolean;
      readonly origin?: "outside" | "inside";
    }
  ) => void | Promise<void>;
  readonly sendMessageConfirmed?: <T = unknown>(
    message: {
      readonly customType: string;
      readonly content: string | readonly ContentBlock[];
      readonly display: boolean;
      readonly details?: T;
    },
    options: {
      readonly binding: JournalBinding;
      readonly deliverAs?: "steer" | "aside" | "nextTurn" | "followUp";
      readonly triggerTurn?: boolean;
      readonly origin?: "outside" | "inside";
    }
  ) => MessageReceipt;
  readonly appendEntryConfirmed?: <T = unknown>(
    binding: JournalBinding,
    customType: string,
    data?: T
  ) => Promise<DurableEntry>;
  readonly sendUserMessage: (
    content: string | readonly ContentBlock[],
    options?: {
      readonly deliverAs?: "aside" | "followUp";
      readonly origin?: "outside" | "inside";
    }
  ) => void | Promise<void>;
  readonly sendUserInput?: (
    text: string,
    options?: {
      readonly deliverAs?: "aside" | "followUp";
      readonly tag?: string;
      readonly origin?: "outside" | "inside";
    }
  ) => Promise<UserInputResult>;
  readonly getCommands?: () => readonly HostSlashCommand[];
  readonly appendEntry: <T = unknown>(customType: string, data?: T) => void;
  readonly setSessionName: (name: string) => Promise<void>;
  readonly getActiveTools: () => readonly string[];
  readonly setActiveTools: (tools: string[]) => Promise<void>;
  readonly on: <Event extends keyof PiEventContract>(
    event: Event,
    handler: (
      event: PiEventContract[Event]["event"],
      context: SessionContext
    ) => Promise<PiEventContract[Event]["result"] | undefined> | Promise<void>
  ) => void;
  readonly registerTool: (tool: RegisteredTool) => void;
  readonly registerCommand: (
    name: string,
    command: {
      readonly description: string;
      readonly handler: (args: string, context: CommandContext) => Promise<void>;
    }
  ) => void;
  readonly registerMessageRenderer: (customType: string, renderer: MessageRenderer) => void;
}
