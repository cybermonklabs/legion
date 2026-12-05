import type { CarryEntry, CarryRuleSpec, PiApi } from "./pi-types";

/**
 * The carry rule of one name a plugin writes (`pi.appendEntry`'s or `pi.sendMessage`'s
 * `customType`): what a compaction's resume record carries of its entries before the cut
 * (`PiApi.registerCarryRule`). Each is written beside the name, with why its readers need what it
 * carries; the plugin's factory declares all of them at load (`declareCarryRules`).
 */
export interface CarryRuleDeclaration {
  readonly name: string;
  readonly spec: CarryRuleSpec;
}

/**
 * Declares each rule of `declarations` on the host, once per name. An Oh My Pi build without the
 * resume record has no `registerCarryRule`, and is left as it is: nothing else reads the rules.
 */
export function declareCarryRules(
  pi: Pick<PiApi, "registerCarryRule">,
  declarations: readonly CarryRuleDeclaration[]
): void {
  for (const { name, spec } of declarations) pi.registerCarryRule?.(name, spec);
}

/** Whether `value` is a plain object, not an array. */
function isPlainObject(value: unknown): value is Readonly<Record<string, unknown>> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

/** What a reader or a carry rule reads of `entry`: a `custom` entry's `data`, or a
 *  `custom_message`'s `details`, when it is an object. */
export function entryPayload(entry: unknown): Readonly<Record<string, unknown>> | undefined {
  if (!isPlainObject(entry)) return undefined;
  const { type, data, details } = entry;
  const payload = type === "custom" ? data : details;
  return type === "custom" || type === "custom_message"
    ? isPlainObject(payload)
      ? payload
      : undefined
    : undefined;
}

/** `entry` holding `payload` in place of its own, as a fold's result: the record frames it as the
 *  newest entry it folded, and a `custom_message`'s text, which no reader reads there, is left out. */
export function withPayload(entry: CarryEntry, payload: object): CarryEntry {
  const { type } = entry;
  return type === "custom_message"
    ? { ...entry, content: "", details: payload }
    : { ...entry, data: payload };
}
