/**
 * The generic `minutes` attribute kind: a whole number of minutes from 1 to
 * `MINUTES_ATTRIBUTE_MAX`, the bound pmdoc holds as `contracts.MinutesAttributeMax`
 * (packages/envoy/internal/dispatch/pmdoc/schema.go). The copied `block-schema.ts` and
 * `typed-block-commands.ts` read, check and write the kind through this module.
 */
import { MINUTES_ATTRIBUTE_MAX } from "@legion/contracts/dispatch-api-limits";

/**
 * `value` as a `minutes` attribute holds it: a whole number of minutes from 1 to
 * `MINUTES_ATTRIBUTE_MAX`, as pmdoc's validateAttributeValue holds it; any other value is refused
 * in the words pmdoc refuses it with.
 */
export function minutesValue(typeName: string, name: string, value: unknown): number {
  if (
    typeof value !== "number" ||
    !Number.isInteger(value) ||
    value < 1 ||
    value > MINUTES_ATTRIBUTE_MAX
  ) {
    throw new Error(
      `typed block ${JSON.stringify(typeName)} attribute ${JSON.stringify(name)} must be a whole number of minutes from 1 to ${MINUTES_ATTRIBUTE_MAX}`
    );
  }
  return value;
}

/**
 * The written value `raw` of a `minutes` attribute as the minutes it holds: a base-10 integer,
 * digits alone, as pmdoc reads it with strconv.ParseUint, so a sign, a unit, a fraction or a space
 * is refused, then held to `minutesValue`.
 */
export function parseMinutesAttribute(typeName: string, name: string, raw: string): number {
  return minutesValue(typeName, name, /^[0-9]+$/.test(raw) ? Number(raw) : Number.NaN);
}
