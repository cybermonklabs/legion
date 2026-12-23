import { scrub, scrubError } from "@legion/contracts/held-secrets";
import type { PiApi, ToolResult } from "@legion/pi-shared/pi-types";

function scrubbedArgument(value: unknown): unknown {
  if (typeof value === "string") return scrub(value);
  if (value instanceof Error) return scrubError(value);
  if (Array.isArray(value))
    return value.map((item) => (typeof item === "string" ? scrub(item) : item));
  if (
    typeof value === "object" &&
    value !== null &&
    Object.getPrototypeOf(value) === Object.prototype
  ) {
    const out: Record<string, unknown> = {};
    for (const [key, item] of Object.entries(value)) {
      out[key] =
        typeof item === "string" ? scrub(item) : item instanceof Error ? scrubError(item) : item;
    }
    return out;
  }
  return value;
}

function scrubbingMethods<T extends object>(target: T, methods: ReadonlySet<string | symbol>): T {
  return new Proxy(target, {
    get(object, key) {
      const value = Reflect.get(object, key, object) as unknown;
      if (typeof value !== "function") return value;
      if (!methods.has(key)) return value.bind(object);
      return (...args: unknown[]) => value.apply(object, args.map(scrubbedArgument));
    },
  });
}

const LOG_METHODS = new Set<string | symbol>(["trace", "debug", "info", "warn", "error", "log"]);

export function scrubbedLogger<T extends object>(logger: T): T {
  return scrubbingMethods(logger, LOG_METHODS);
}

const VIEWS = new WeakMap<object, object>();

export function scrubbedContext<T>(context: T): T {
  if (typeof context !== "object" || context === null) return context;
  const kept = VIEWS.get(context);
  if (kept !== undefined) return kept as T;
  const view = new Proxy(context, {
    get(object, key) {
      const value = Reflect.get(object, key, object) as unknown;
      if (key === "ui" && typeof value === "object" && value !== null) {
        return scrubbingMethods(value, new Set(["notify", "setStatus"]));
      }
      return typeof value === "function" ? value.bind(object) : value;
    },
  });
  VIEWS.set(context, view);
  return view;
}

function scrubbedToolResult(result: ToolResult): ToolResult {
  return {
    ...result,
    content: result.content.map((part) =>
      part.type === "text" ? { ...part, text: scrub(part.text) } : part
    ),
  };
}

export function scrubbedHost(pi: PiApi): PiApi {
  const on: PiApi["on"] = (event, handler) =>
    pi.on(event, (hostEvent, context) => handler(hostEvent, scrubbedContext(context)));
  const registerTool: PiApi["registerTool"] = (tool) =>
    pi.registerTool({
      ...tool,
      execute: async (id, parameters, signal, onUpdate, context) => {
        try {
          return scrubbedToolResult(
            await tool.execute(id, parameters, signal, onUpdate, scrubbedContext(context))
          );
        } catch (error) {
          throw scrubError(error);
        }
      },
    });
  return new Proxy(pi, {
    get(object, key) {
      if (key === "on") return on;
      if (key === "registerTool") return registerTool;
      const value = Reflect.get(object, key, object) as unknown;
      return typeof value === "function" ? value.bind(object) : value;
    },
  });
}
