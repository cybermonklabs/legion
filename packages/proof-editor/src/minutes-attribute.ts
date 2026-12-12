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
 * keeps it where nothing sets the attribute. The counts outside the bound exist for documents build
 * 6cece6d2 stored, which took any whole count; #6231's raise converts those documents and removes
 * them.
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
 * followed by exactly one `m`, so a sign, any other unit, a fraction or a space is refused. The
 * read of `<digits>m` exists for documents build 6cece6d2 stored, which wrote a size as its total
 * minutes followed by one `m`; #6231's raise converts those documents and removes it. The editor
 * writes the plain count (`minutesText`), never that form.
 */
export function parseMinutesAttribute(typeName: string, name: string, raw: string): number {
  const digits = /^[0-9]+m?$/.test(raw) ? raw.replace(/m$/, "") : "";
  return heldMinutesValue(typeName, name, digits === "" ? Number.NaN : Number(digits));
}
