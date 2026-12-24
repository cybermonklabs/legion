import { messageFor } from "@legion/envoy-client/errors";

/**
 * Tell a host that writes a resume record at each compaction (one that offers
 * `registerCarryRule`) to copy into the record none of the entries of `kinds`, and do nothing on
 * a host without it. A host that writes such records reads the whole session before the plugin's
 * hooks run, because the plugin registers no session reducer, so no reader of the plugin's takes
 * the record's copies (`ARCHITECTURE.md`, "Invariants"). A rule the host refuses is left
 * undeclared, and `warn` is told why: the host then copies that kind whole, as with no rule.
 */
export function declareNoCarry(
  host: object,
  kinds: readonly string[],
  warn: (message: string, detail: Readonly<Record<string, unknown>>) => void
): void {
  const register: unknown = Reflect.get(host, "registerCarryRule");
  if (typeof register !== "function") return;
  for (const name of kinds) {
    try {
      Reflect.apply(register, host, [name, "none"]);
    } catch (error) {
      warn("envoy: the host refused a carry rule; its resume records copy that kind whole", {
        name,
        error: messageFor(error),
      });
    }
  }
}
