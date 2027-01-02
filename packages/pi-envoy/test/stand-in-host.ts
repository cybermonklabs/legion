import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer";
import type {
  RegisteredTool as HostRegisteredTool,
  SessionContext as HostSessionContext,
  MessageRenderer,
  PiApi,
} from "@legion/pi-shared/pi-types";
import { z } from "zod";

export type ToolResult = {
  readonly content: readonly { readonly type: "text"; readonly text: string }[];
  readonly details: Readonly<Record<string, unknown>>;
  readonly isError?: boolean;
};

export type RegisteredTool = {
  readonly name: string;
  readonly description: string;
  readonly parameters: unknown;
  readonly lenientArgValidation?: HostRegisteredTool["lenientArgValidation"];
  readonly execute: (
    id: string,
    params: Record<string, unknown>,
    signal?: AbortSignal,
    onUpdate?: unknown,
    context?: SessionContext
  ) => Promise<ToolResult>;
};

export type RegisteredCommand = {
  readonly name: string;
  readonly description: string | undefined;
  readonly handler: (args: string, context: CommandContext) => Promise<void>;
};

export type SessionContext = {
  readonly cwd: string;
  readonly hasUI: boolean;
  readonly agent?: { readonly kind: "main" | "sub" };
  readonly sessionManager: {
    readonly getSessionId: () => string;
    readonly getSessionName?: () => string | undefined;
    readonly getHeader?: () => object | null;
    readonly getBranch?: () => readonly unknown[];
    readonly getEntries: () => readonly unknown[];
    readonly getSessionFile: () => string | undefined;
    readonly ensureOnDisk: () => Promise<void>;
  };
  readonly setInterval: (callback: () => void, intervalMs: number) => void;
  readonly setTimeout: (callback: () => void | Promise<void>, delayMs: number) => void;
  readonly isIdle?: () => boolean;
  readonly abort?: (this: SessionContext) => void | Promise<void>;
  readonly withdrawQueued?: HostSessionContext["withdrawQueued"];
  readonly runEphemeralTurn?: HostSessionContext["runEphemeralTurn"];
  readonly hasPendingMessages?: HostSessionContext["hasPendingMessages"];
  readonly ui: {
    readonly notify: (message: string, level: "info" | "warning") => void;
    readonly onTerminalInput: (handler: (input: unknown) => void) => () => void;
    readonly getEditorText: () => string;
  };
};

export type CommandContext = {
  readonly ui: {
    readonly notify: (message: string, level: "info" | "warning" | "error") => void;
  };
  readonly sessionManager?: SessionContext["sessionManager"];
};

export type TestPi = {
  readonly zod: typeof z;
  readonly registerTool: (tool: RegisteredTool) => void;
  readonly registerCommand: (name: string, command: Omit<RegisteredCommand, "name">) => void;
  readonly registerMessageRenderer: PiApi["registerMessageRenderer"];
  readonly on: (
    event:
      | "resources_discover"
      | "session_start"
      | "session_switch"
      | "session_branch"
      | "session_tree"
      | "session_shutdown"
      | "before_agent_start"
      | "context"
      | "agent_end"
      | "message_start"
      | "session_stop"
      | "input"
      | "tool_call"
      | "tool_result",
    handler: (event: unknown, context: SessionContext) => Promise<unknown>
  ) => void;
  readonly sendMessage: (
    message: { readonly content: string; readonly customType?: string; readonly display?: boolean },
    options: unknown
  ) => void;
  readonly sendUserMessage: (content: string, options?: unknown) => void;
  readonly appendEntry: PiApi["appendEntry"];
  readonly events: {
    readonly on: (channel: string, handler: (data: unknown) => void) => () => void;
    readonly emit: (channel: string, data: unknown) => void;
    readonly listeners: (channel: string) => number;
  };
};

export type Delivery = {
  readonly content: string;
  readonly customType?: string;
  readonly details?: unknown;
  readonly display?: boolean;
  readonly options: unknown;
};

export type EventHandler = (event: unknown, context: SessionContext) => Promise<unknown>;

function chainTransforms(first: EventHandler, second: EventHandler): EventHandler {
  return async (event, context) => {
    const earlier = await first(event, context);
    if (earlier === null || typeof earlier !== "object") return second(event, context);
    if ("handled" in earlier && earlier.handled) return earlier;
    const later = await second({ ...(event as object), ...earlier }, context);
    if (later === null || typeof later !== "object") return earlier;
    if ("handled" in later && later.handled) return later;
    return { ...earlier, ...later };
  };
}

export type BranchEntry = {
  readonly type: "custom";
  readonly customType: string;
  readonly data: unknown;
};

export function createStandInHost(options: { readonly zod?: typeof z } = {}) {
  const commands: RegisteredCommand[] = [];
  const tools: RegisteredTool[] = [];
  const handlers = new Map<string, EventHandler>();
  const renderers = new Map<string, MessageRenderer>();
  const messages: string[] = [];
  const deliveries: Delivery[] = [];
  const userMessages: { readonly content: string; readonly options: unknown }[] = [];
  const entries: BranchEntry[] = [];
  const listeners = new Map<string, Set<(data: unknown) => void>>();
  const pi: TestPi = {
    zod: options.zod ?? z,
    registerTool: (tool) => tools.push(tool),
    registerCommand: (name, command) => commands.push({ name, ...command }),
    registerMessageRenderer: (customType, renderer) => renderers.set(customType, renderer),
    on: (event, handler) => {
      const previous = handlers.get(event);
      handlers.set(
        event,
        previous !== undefined && (event === "input" || event === "context")
          ? chainTransforms(previous, handler)
          : handler
      );
    },
    sendMessage: (message, options) => {
      messages.push(message.content);
      deliveries.push({
        content: message.content,
        customType: message.customType,
        details: "details" in message ? message.details : undefined,
        display: message.display,
        options,
      });
    },
    sendUserMessage: (content, options) => {
      userMessages.push({ content, options });
    },
    appendEntry: (customType, data) => {
      entries.push({ type: "custom", customType, data });
    },
    events: {
      on: (channel, handler) => {
        const handlers = listeners.get(channel) ?? new Set();
        handlers.add(handler);
        listeners.set(channel, handlers);
        return () => handlers.delete(handler);
      },
      emit: (channel, data) => {
        for (const handler of listeners.get(channel) ?? []) handler(data);
      },
      listeners: (channel) => listeners.get(channel)?.size ?? 0,
    },
  };
  return {
    commands,
    deliveries,
    entries,
    handlers,
    messages,
    pi,
    renderers,
    tools,
    userMessages,
  };
}

export function createQueuedInputHost(
  answer: NonNullable<PiApi["sendUserInput"]> = async () => ({ handled: "prompt" })
) {
  const queued: { readonly tag: string; readonly queue: "steering" | "aside" }[] = [];
  const taken = new Set<string>();
  const calls: (
    | {
        readonly kind: "withdraw";
        readonly tags: readonly string[];
        readonly options: { readonly forInterrupt?: boolean } | undefined;
        readonly sessionID: string;
      }
    | { readonly kind: "abort" | "after-withdraw" }
  )[] = [];
  const sendUserInput: NonNullable<PiApi["sendUserInput"]> = (text, options) => {
    if (options?.tag !== undefined) {
      queued.push({
        tag: options.tag,
        queue: options.deliverAs === "aside" ? "aside" : "steering",
      });
    }
    return answer(text, options);
  };
  const withdrawQueued: NonNullable<SessionContext["withdrawQueued"]> = function (
    this: SessionContext,
    tags,
    options
  ) {
    calls.push({
      kind: "withdraw",
      tags: [...tags],
      options,
      sessionID: this.sessionManager.getSessionId(),
    });
    queueMicrotask(() => calls.push({ kind: "after-withdraw" }));
    const selected = new Set(tags);
    const withdrawn = queued
      .filter((input) => selected.has(input.tag))
      .map((input) => ({ ...input, state: "queued" as const, companions: [] }));
    for (let index = queued.length - 1; index >= 0; index -= 1) {
      const input = queued[index];
      if (input !== undefined && selected.has(input.tag)) queued.splice(index, 1);
    }
    return { withdrawn, taken: tags.filter((tag) => taken.has(tag)) };
  };
  return {
    queued,
    calls,
    sendUserInput,
    withdrawQueued,
    abort: () => {
      calls.push({ kind: "abort" });
    },
    take(tag: string) {
      const index = queued.findIndex((input) => input.tag === tag);
      if (index !== -1) queued.splice(index, 1);
      taken.add(tag);
    },
    write(tag: string) {
      const index = queued.findIndex((input) => input.tag === tag);
      if (index !== -1) queued.splice(index, 1);
      taken.delete(tag);
    },
  };
}

export function processSessionContext(options: {
  readonly sessionID: string;
  readonly cwd: string;
  readonly entries: readonly unknown[];
  readonly notify?: (message: string) => void;
}) {
  return {
    cwd: options.cwd,
    hasUI: true,
    agent: { kind: "main" as const },
    sessionManager: {
      getSessionId: () => options.sessionID,
      getSessionName: () => undefined,
      getBranch: (): readonly unknown[] => options.entries,
      getEntries: (): readonly unknown[] => options.entries,
      getSessionFile: () => undefined,
      ensureOnDisk: async (): Promise<void> => undefined,
    },
    isIdle: () => true,
    hasPendingMessages: () => false,
    setInterval: () => undefined,
    setTimeout: () => undefined,
    ui: {
      notify: (message: string) => options.notify?.(message),
      onTerminalInput: () => () => undefined,
      getEditorText: () => "",
    },
  };
}

export function standInListenerFetch(
  route: (
    pathname: string,
    body: Record<string, unknown>,
    input: Parameters<typeof fetch>[0],
    init: RequestInit | undefined
  ) => Response | Promise<Response> | undefined = () => undefined
): typeof fetch {
  return (async (input: Parameters<typeof fetch>[0], init?: RequestInit) => {
    const { pathname } = new URL(input instanceof Request ? input.url : input.toString());
    const body: Record<string, unknown> =
      typeof init?.body === "string" ? JSON.parse(init.body) : {};
    const routed = await route(pathname, body, input, init);
    if (routed !== undefined) return routed;
    if (pathname === "/v1/interests/subscribe") {
      return Response.json({
        session_id: body.session_id,
        machine_id: "test",
        dir: body.dir,
        topics: body.topics,
        delivery: consumerDelivery(String(body.session_id)),
      });
    }
    if (pathname.startsWith("/v1/roles/")) {
      return Response.json({ error: "no holder" }, { status: 404 });
    }
    return Response.json({});
  }) as typeof fetch;
}

interface ManagedTimer {
  readonly run: () => void;
  readonly delayMs: number;
  readonly repeats: boolean;
  dueAt: number;
}

/**
 * Oh My Pi's timers for extensions (`ctx.setInterval`, `ctx.setTimeout`, `ctx.clearTimer`) with
 * the host's `pendingWork()` answer: as in the host's managed-timers.ts, `earliestWakeup` is the
 * next deadline among these timers alone, and a plain timer never shows in it. Nothing runs until
 * `tick` runs the live ones, or `runTimeouts` the live one-shot ones.
 */
export function managedTimersStandIn(now: () => number = Date.now) {
  const timers = new Map<object, ManagedTimer>();
  const start = (run: () => void, delayMs: number, repeats: boolean): Timer => {
    const handle = {};
    timers.set(handle, { run, delayMs, repeats, dueAt: now() + delayMs });
    return handle as unknown as Timer;
  };
  const runLive = (which: (timer: ManagedTimer) => boolean): void => {
    for (const [handle, timer] of [...timers]) {
      if (!timers.has(handle) || !which(timer)) continue;
      if (timer.repeats) timer.dueAt = now() + timer.delayMs;
      else timers.delete(handle);
      timer.run();
    }
  };
  return {
    setInterval: (run: () => void, everyMs: number): Timer => start(run, everyMs, true),
    setTimeout: (run: () => void, delayMs: number): Timer => start(run, delayMs, false),
    clearTimer: (handle: Timer): void => void timers.delete(handle),
    pendingWork: () => {
      const dueAt = Math.min(...[...timers.values()].map((timer) => timer.dueAt));
      return {
        turnRunning: false,
        backgroundJobs: 0,
        earliestWakeup: Number.isFinite(dueAt) ? new Date(dueAt).toISOString() : null,
      };
    },
    /** Each live timer, as `every <ms> ms` or `once after <ms> ms`. */
    live: (): string[] =>
      [...timers.values()].map(({ repeats, delayMs }) =>
        repeats ? `every ${delayMs} ms` : `once after ${delayMs} ms`
      ),
    tick: (): void => runLive(() => true),
    runTimeouts: (): void => runLive((timer) => !timer.repeats),
  };
}
