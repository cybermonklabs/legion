import { AsyncLocalStorage } from "node:async_hooks";
import { createHash } from "node:crypto";
import { appendFileSync, readFileSync } from "node:fs";
import { isPerRequestMessage, messageKey } from "@legion/pi-shared/context-request";
import type { PiApi, SessionReducer } from "@legion/pi-shared/pi-types";

const OBSERVER_ID = "fixture.controller-partial-host";
const CONTROLLER_ID = "pi-legion.controller-records";
const REREAD_ENTRY = "legion-controller-records-reread";
const REREAD_MARKER = "Legion runtime: your job and your open records";
const INSTALLED = Symbol.for("legion.test.controller-partial-host.instrumentation");

interface EntryCount {
  entries: number;
  compaction?: string;
}

const entryCount: SessionReducer<EntryCount, EntryCount> = {
  id: OBSERVER_ID,
  version: 1,
  scope: "file",
  retains: "the file entry count and newest compaction id for passive controller observations",
  init: () => ({ entries: 0 }),
  step(state, entry) {
    state.entries++;
    if (entry.type === "compaction" && typeof entry.id === "string") state.compaction = entry.id;
  },
  read: (state) => ({ ...state }),
  validate: (state): state is EntryCount =>
    typeof state === "object" &&
    state !== null &&
    Number.isSafeInteger(Reflect.get(state, "entries")) &&
    (Reflect.get(state, "compaction") === undefined ||
      typeof Reflect.get(state, "compaction") === "string"),
};

export interface ControllerContextObservation {
  readonly keys: readonly string[];
  readonly sha256: string;
  readonly rereads: readonly {
    readonly index: number;
    readonly after: string;
    readonly text: string;
  }[];
}

export interface ControllerHostObservation {
  readonly phase: string;
  readonly arm: string;
  readonly pid: number;
  readonly session?: string;
  readonly agent?: { readonly kind: string; readonly id?: string };
  readonly loaded?: boolean;
  readonly loads?: {
    readonly partial: number;
    readonly full: number;
    readonly history: number;
    readonly recovery: number;
  };
  readonly fences?: number;
  readonly fenceOperations?: Readonly<Record<string, number>>;
  readonly fallbacks?: Readonly<Record<string, number>>;
  readonly extension?: string;
  readonly hook?: string;
  readonly handler?: number;
  readonly input?: ControllerContextObservation;
  readonly output?: ControllerContextObservation;
  readonly query?: ControllerContextObservation;
  readonly answer?: unknown;
  readonly canonical?: boolean;
  readonly data?: unknown;
  readonly url?: string;
  readonly messagesSha256?: string;
  readonly error?: string;
  readonly observer?: {
    readonly file: string;
    readonly sha256: string;
    readonly reducer: string;
    readonly settings: null;
  };
}

interface HistoryHost {
  new (...args: never[]): Manager;
  readonly prototype: object;
  readonly transcriptLoads: { partial: number; full: number; history: number; recovery: number };
  readonly historyFenceHits: { total: number; byOperation: Record<string, number> };
  readonly historyFallbacks: Record<string, number>;
}

interface Manager {
  readonly constructor: HistoryHost;
  getSessionId(): string;
  isHistoryLoaded(): boolean;
  flush(): Promise<void>;
}

interface Context {
  readonly sessionManager: Manager;
  readonly agent?: { readonly kind: string; readonly id?: string };
}

const managerAgents = new WeakMap<Manager, Context["agent"]>();

type Method = (this: unknown, ...args: unknown[]) => unknown;

function object(value: unknown): value is object {
  return (typeof value === "object" && value !== null) || typeof value === "function";
}

function member(value: unknown, key: PropertyKey): unknown {
  return object(value) ? Reflect.get(value, key) : undefined;
}

function method(value: unknown, key: string): Method {
  const found = member(value, key);
  if (typeof found !== "function") throw new Error(`the actual host is missing ${key}()`);
  return found as Method;
}

function digest(value: string): string {
  return createHash("sha256").update(value).digest("hex");
}

function messages(value: unknown): readonly unknown[] {
  if (!Array.isArray(value)) throw new Error("the actual host supplied no messages array");
  return value;
}

function contextObservation(value: unknown): ControllerContextObservation {
  const list = messages(value);
  let after = "";
  const rereads: { index: number; after: string; text: string }[] = [];
  for (const [index, message] of list.entries()) {
    const content = member(message, "content");
    const text =
      typeof content === "string"
        ? content
        : member(Array.isArray(content) ? content[0] : undefined, "text");
    if (typeof text === "string" && text.startsWith(REREAD_MARKER))
      rereads.push({ index, after, text });
    if (!isPerRequestMessage(message)) after = messageKey(message);
  }
  return { keys: list.map(messageKey), sha256: digest(JSON.stringify(list)), rereads };
}

function requireContext(value: unknown): Context {
  const manager = member(value, "sessionManager");
  method(manager, "getSessionId");
  method(manager, "isHistoryLoaded");
  const agent = member(value, "agent");
  if (member(agent, "kind") !== "main" && member(agent, "kind") !== "sub") {
    throw new Error("the actual host supplied no main/sub agent identity");
  }
  const context = value as Context;
  managerAgents.set(context.sessionManager, context.agent);
  return context;
}

function managerContext(manager: unknown): Context {
  method(manager, "getSessionId");
  method(manager, "isHistoryLoaded");
  const sessionManager = manager as Manager;
  return { sessionManager, agent: managerAgents.get(sessionManager) };
}

function runnerContext(runner: unknown): Context {
  return requireContext({
    sessionManager: member(runner, "sessionManager"),
    agent: member(runner, "agent"),
  });
}

function replace(target: object, name: string, replacement: (original: Method) => Method): void {
  Reflect.set(target, name, replacement(method(target, name)));
}

// Startup ordering must not gain a microtask for a synchronous plugin handler.
function delegated(
  original: Method,
  receiver: unknown,
  args: unknown[],
  complete: (result: unknown) => void,
  failed: (error: unknown) => void
): unknown {
  let result: unknown;
  try {
    result = Reflect.apply(original, receiver, args);
  } catch (error) {
    failed(error);
    throw error;
  }
  if (result instanceof Promise) {
    return result.then(
      (answer) => {
        complete(answer);
        return answer;
      },
      (error: unknown) => {
        failed(error);
        throw error;
      }
    );
  }
  complete(result);
  return result;
}

export default function controllerPartialHostObserver(pi: PiApi): void {
  const output = process.env.LEGION_TEST_CONTROLLER_RUNTIME_RECORD;
  if (!output)
    throw new Error("LEGION_TEST_CONTROLLER_RUNTIME_RECORD must name an owned JSONL file");
  if (!pi.registerSessionReducer)
    throw new Error("this proof requires the actual session-reducer host");
  // Each task binding needs its own owning extension marked, even after instrumentation is installed.
  pi.registerSessionReducer(entryCount);

  const namespace = member(pi, "pi");
  const managerClass = member(namespace, "SessionManager");
  const runnerClass = member(namespace, "ExtensionRunner");
  const managerPrototype = member(managerClass, "prototype");
  const runnerPrototype = member(runnerClass, "prototype");
  if (
    typeof managerClass !== "function" ||
    typeof runnerClass !== "function" ||
    !object(managerPrototype) ||
    !object(runnerPrototype)
  ) {
    throw new Error(
      "the injected pi.pi namespace must expose the actual SessionManager and ExtensionRunner"
    );
  }

  const write = (
    phase: string,
    context?: Context,
    fields: Partial<ControllerHostObservation> = {}
  ): void => {
    let counts: Partial<ControllerHostObservation> = {};
    if (context) {
      const manager = context.sessionManager;
      if (manager.constructor !== managerClass)
        throw new Error("the observed manager is not the injected host's SessionManager");
      const host = manager.constructor;
      for (const key of ["partial", "full", "history", "recovery"] as const) {
        if (!Number.isSafeInteger(host.transcriptLoads?.[key]) || host.transcriptLoads[key] < 0) {
          throw new Error(`the actual manager constructor supplies no ${key} transcript counter`);
        }
      }
      if (
        !Number.isSafeInteger(host.historyFenceHits?.total) ||
        !object(host.historyFenceHits.byOperation) ||
        !object(host.historyFallbacks)
      )
        throw new Error("the actual manager constructor supplies no fence/fallback counters");
      counts = {
        session: manager.getSessionId(),
        agent: context.agent,
        loaded: manager.isHistoryLoaded(),
        loads: { ...host.transcriptLoads },
        fences: host.historyFenceHits.total,
        fenceOperations: { ...host.historyFenceHits.byOperation },
        fallbacks: { ...host.historyFallbacks },
      };
    }
    appendFileSync(
      output,
      `${JSON.stringify({ phase, arm: process.env.LEGION_TEST_CONTROLLER_ARM ?? "generation", pid: process.pid, ...counts, ...fields })}\n`
    );
  };
  pi.on("session_start", async (_event, context) => {
    write("observer.start", requireContext(context));
  });
  pi.on("agent_end", async (_event, context) => {
    write("observer.end", requireContext(context));
  });
  pi.registerCommand("controller-proof-flush", {
    description: "Flush the isolated controller proof's actual session writer",
    handler: async (_args, context) => {
      const observed = requireContext(context);
      method(observed.sessionManager, "flush");
      await observed.sessionManager.flush();
      write("flush", observed);
    },
  });
  write("bind", undefined, {
    observer: {
      file: import.meta.path,
      sha256: digest(readFileSync(import.meta.path, "utf8")),
      reducer: OBSERVER_ID,
      settings: null,
    },
  });
  if (Reflect.get(globalThis, INSTALLED)) return;
  Reflect.set(globalThis, INSTALLED, true);

  const clock = process.env.LEGION_TEST_CONTROLLER_CLOCK;
  if (clock) {
    const now = Number(clock);
    if (!Number.isSafeInteger(now))
      throw new Error("LEGION_TEST_CONTROLLER_CLOCK must be epoch milliseconds");
    const NativeDate = Date;
    // Equal wall times preserve re-read bytes and anchors without freezing network timers.
    globalThis.Date = new Proxy(NativeDate, {
      construct: (target, args, newTarget) =>
        Reflect.construct(target, args.length === 0 ? [now] : args, newTarget),
      apply: () => new NativeDate(now).toString(),
      get: (target, key, receiver) =>
        key === "now" ? () => now : Reflect.get(target, key, receiver),
    });
  }

  const active = new AsyncLocalStorage<Context>();
  const hostFetch = globalThis.fetch;
  globalThis.fetch = Object.assign(
    function (this: unknown, ...args: Parameters<typeof fetch>): Promise<Response> {
      const context = active.getStore();
      const input = args[0];
      const address =
        typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
      const url = URL.canParse(address) ? new URL(address) : undefined;
      if (
        context &&
        url?.pathname === "/api/v1/issues" &&
        url.searchParams.get("label") === "person-request"
      ) {
        write("controller.dispatch.read", context, { url: `${url.pathname}${url.search}` });
      }
      return Reflect.apply(hostFetch, this, args);
    },
    { preconnect: hostFetch.preconnect }
  );

  replace(
    managerPrototype,
    "admitHistory",
    (original) =>
      function (...args) {
        const context = managerContext(this);
        write("admission.begin", context);
        return delegated(
          original,
          this,
          args,
          () => write("admission.end", context),
          (error) => write("admission.error", context, { error: String(error) })
        );
      }
  );
  replace(
    managerPrototype,
    "readReducer",
    (original) =>
      function (...args) {
        if (member(args[0], "id") !== CONTROLLER_ID) return Reflect.apply(original, this, args);
        const context = active.getStore() ?? managerContext(this);
        if (context.sessionManager !== this)
          throw new Error("a controller reducer read escaped its hook's manager");
        const reducers = member(
          Reflect.get(globalThis, Symbol.for("legion.pi-shared.envoy-plugin-interface")),
          "sessionReducers"
        );
        if (!(reducers instanceof Map))
          throw new Error("the real plugins published no canonical reducer map");
        const fields = {
          query: contextObservation(args[1]),
          canonical: reducers.get(CONTROLLER_ID) === args[0],
        };
        return delegated(
          original,
          this,
          args,
          (answer) => write("controller.read", context, { ...fields, answer }),
          (error) => write("controller.read.error", context, { ...fields, error: String(error) })
        );
      }
  );

  const wrappedWrites = new WeakSet<Method>();
  replace(
    runnerPrototype,
    "initialize",
    (original) =>
      function (...args) {
        const result = Reflect.apply(original, this, args);
        const runtime = member(this, "runtime");
        if (!object(runtime)) throw new Error("the actual runner exposes no initialized runtime");
        const append = method(runtime, "appendEntry");
        if (!wrappedWrites.has(append)) {
          const context = runnerContext(this);
          const wrapped: Method = function (...values) {
            if (values[0] !== REREAD_ENTRY) return Reflect.apply(append, this, values);
            return delegated(
              append,
              this,
              values,
              () => write("reread.append", context, { data: values[1] }),
              (error) => write("reread.append.error", context, { error: String(error) })
            );
          };
          wrappedWrites.add(wrapped);
          Reflect.set(runtime, "appendEntry", wrapped);
        }
        return result;
      }
  );

  const entries: unknown = JSON.parse(process.env.LEGION_TEST_CONTROLLER_PLUGIN_ENTRIES ?? "null");
  if (
    !Array.isArray(entries) ||
    entries.length !== 2 ||
    !entries.every((entry) => typeof entry === "string")
  ) {
    throw new Error("LEGION_TEST_CONTROLLER_PLUGIN_ENTRIES must name both actual plugin entries");
  }
  const pluginEntries = new Set(entries);
  const wrappedHandlers = new WeakSet<Method>();
  const hooks = ["session_start", "resources_discover", "before_agent_start", "context"];
  const installHandlers = (runner: unknown): void => {
    const extensions = member(runner, "extensions");
    if (!Array.isArray(extensions)) throw new Error("the actual runner exposes no extension list");
    for (const extension of extensions) {
      const file = member(extension, "resolvedPath") ?? member(extension, "path");
      if (typeof file !== "string" || !pluginEntries.has(file)) continue;
      const handlers = member(extension, "handlers");
      if (!(handlers instanceof Map))
        throw new Error(`the actual plugin ${String(file)} exposes no handler map`);
      for (const hook of hooks) {
        const list = handlers.get(hook);
        if (list === undefined) continue;
        if (!Array.isArray(list))
          throw new Error(`the actual plugin ${String(file)} exposes no ${hook} handler array`);
        for (let index = 0; index < list.length; index++) {
          const handler: unknown = list[index];
          if (typeof handler !== "function")
            throw new Error("the actual plugin registered a non-function handler");
          if (wrappedHandlers.has(handler as Method)) continue;
          const handlerIndex = index;
          const wrapped: Method = function (...args) {
            const context = requireContext(args[1]);
            const fields = { extension: String(file), hook, handler: handlerIndex };
            write("hook.begin", context, {
              ...fields,
              ...(hook === "context"
                ? { input: contextObservation(member(args[0], "messages")) }
                : {}),
            });
            return active.run(context, () =>
              delegated(
                handler as Method,
                this,
                args,
                (result) =>
                  write("hook.end", context, {
                    ...fields,
                    ...(hook === "context"
                      ? {
                          output: contextObservation(
                            member(result, "messages") ?? member(args[0], "messages")
                          ),
                        }
                      : {}),
                  }),
                (error) => write("hook.error", context, { ...fields, error: String(error) })
              )
            );
          };
          wrappedHandlers.add(wrapped);
          list[index] = wrapped;
        }
      }
    }
  };
  for (const name of [
    "emit",
    "emitResourcesDiscover",
    "emitBeforeAgentStart",
    "emitContext",
    "emitBeforeProviderRequest",
  ]) {
    replace(
      runnerPrototype,
      name,
      (original) =>
        function (...args) {
          installHandlers(this);
          const context = runnerContext(this);
          return delegated(
            original,
            this,
            args,
            (result) => {
              if (name === "emitBeforeProviderRequest") {
                write("provider.request", context, {
                  messagesSha256: digest(JSON.stringify(messages(member(result, "messages")))),
                });
              }
            },
            (error) => write("runner.error", context, { error: String(error) })
          );
        }
    );
  }
  replace(
    runnerPrototype,
    "emitError",
    (original) =>
      function (...args) {
        write("extension.error", runnerContext(this), { data: args[0] });
        return Reflect.apply(original, this, args);
      }
  );
}
