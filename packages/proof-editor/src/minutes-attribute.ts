/**
 * The generic `minutes` attribute kind: a whole number of minutes from 1 to
 * `MINUTES_ATTRIBUTE_MAX`, the bound pmdoc holds as `contracts.MinutesAttributeMax`
 * (packages/envoy/internal/dispatch/pmdoc/schema.go), wherever the editor sets a value. The copied
 * `block-schema.ts` and `typed-block-commands.ts` read, check and write the kind through this
 * module.
 */
import { MINUTES_ATTRIBUTE_MAX } from "@legion/contracts/dispatch-api-limits";

function refusal(typeName: string, name: string): Error {
  return new Error(
    `typed block ${JSON.stringify(typeName)} attribute ${JSON.stringify(name)} must be a whole number of minutes from 1 to ${MINUTES_ATTRIBUTE_MAX}`
  );
}

/**
 * `value` as the editor may set a `minutes` attribute: a whole number of minutes from 1 to
 * `MINUTES_ATTRIBUTE_MAX`, as pmdoc's minutesAttributeValue holds a value a write sets; any other
 * value is refused in the words pmdoc refuses it with.
 */
export function minutesValue(typeName: string, name: string, value: unknown): number {
  const held = heldMinutesValue(typeName, name, value);
  if (held < 1 || held > MINUTES_ATTRIBUTE_MAX) throw refusal(typeName, name);
  return held;
}

/**
 * `value` as a document may hold a `minutes` attribute: a whole number of minutes from 0 to
 * `Number.MAX_SAFE_INTEGER`, negative zero read as zero, as pmdoc's heldMinutesValue holds it. A
 * count outside 1..`MINUTES_ATTRIBUTE_MAX` reads and is written as that count, and the editor
 * keeps it where nothing sets the attribute. A stored document may hold such a count, as pmdoc's
 * parseStoredTypedAttributeValue says.
 */
function heldMinutesValue(typeName: string, name: string, value: unknown): number {
  if (typeof value !== "number" || !Number.isSafeInteger(value) || value < 0) {
    throw refusal(typeName, name);
  }
  return value === 0 ? 0 : value;
}

/** The text a `minutes` attribute holding `value` is written as: the plain count it holds. */
export function minutesText(typeName: string, name: string, value: unknown): string {
  return String(heldMinutesValue(typeName, name, value));
}

/**
 * The written value `raw` of a `minutes` attribute as the minutes it holds, any count a document
 * may hold: a base-10 integer, digits alone, as pmdoc reads it with strconv.ParseUint, or digits
 * followed by exactly one `m`, so a sign, any other unit, a fraction or a space is refused. A stored
 * document may hold `<digits>m`, as pmdoc's parseStoredTypedAttributeValue says, and never hours.
 * The editor writes the plain count (`minutesText`), never that form. A paste reads a value through
 * `parseWrittenMinutesAttribute` instead.
 */
export function parseMinutesAttribute(typeName: string, name: string, raw: string): number {
  const match = /^([0-9]+)m?$/.exec(raw);
  return heldMinutesValue(typeName, name, match === null ? Number.NaN : Number(match[1]));
}

/**
 * Whole hours, whole minutes or both, in that order (`45m`, `2h`, `1h30m`): the grammar
 * legion-envoy-v37.0.0 takes in a write, whose writers and pages send it.
 */
const WRITTEN_UNITS = /^(?:([0-9]+)h)?(?:([0-9]+)m)?$/;

/**
 * The written value `raw` of a `minutes` attribute as a write may set it: digits alone, or a
 * non-empty value in `WRITTEN_UNITS`, as hours times 60 plus minutes, as pmdoc's
 * parseWrittenMinutesAttribute reads a value of an attribute it creates, and a count from 1 to
 * `MINUTES_ATTRIBUTE_MAX` (`minutesValue`), as its refuseSetMinutes holds a value a write sets. A
 * paste brings a new block, so it sets every value it carries: a count outside the bound, which a
 * stored document may hold, is refused here in whichever spelling gives it.
 */
export function parseWrittenMinutesAttribute(typeName: string, name: string, raw: string): number {
  if (/^[0-9]+$/.test(raw)) return minutesValue(typeName, name, Number(raw));
  const units = raw === "" ? null : WRITTEN_UNITS.exec(raw);
  const minutes = units === null ? Number.NaN : Number(units[1] ?? 0) * 60 + Number(units[2] ?? 0);
  return minutesValue(typeName, name, minutes);
}
