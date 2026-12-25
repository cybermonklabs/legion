const LOG_METHODS = new Set<string | symbol>(["trace", "debug", "info", "warn", "error", "log"]);

export function gatedLogger<T extends object>(stopping: () => boolean, logger: T): T {
  return new Proxy(logger, {
    get(object, key) {
      const value = Reflect.get(object, key, object) as unknown;
      if (typeof value !== "function") return value;
      if (!LOG_METHODS.has(key)) return value.bind(object);
      return (...args: unknown[]) => (stopping() ? undefined : value.apply(object, args));
    },
  });
}
