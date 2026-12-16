/** A plain JSON object, or null for anything else. */
export function asObject(value: unknown): Record<string, unknown> | null {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : null;
}

/** The field `key` of `value` when `value` is an object, else undefined. */
export function field(value: unknown, key: string): unknown {
  return asObject(value)?.[key];
}

/** The field as a string, or `fallback` when it is not one. */
export function stringField(value: unknown, key: string, fallback = ""): string {
  const v = field(value, key);
  return typeof v === "string" ? v : fallback;
}

/** The field as a list, or an empty list when it is not one. */
export function listField(value: unknown, key: string): unknown[] {
  const v = field(value, key);
  return Array.isArray(v) ? v : [];
}

/** The strings of the field when it is a list. */
export function stringsField(value: unknown, key: string): string[] {
  return listField(value, key).filter((v): v is string => typeof v === "string");
}

/** True when `value` is a list of strings. */
export function isStrings(value: unknown): value is string[] {
  return Array.isArray(value) && value.every((v) => typeof v === "string");
}

/** The field as a number, or `fallback` when it is not one. */
export function numberField(value: unknown, key: string, fallback = 0): number {
  const v = field(value, key);
  return typeof v === "number" ? v : fallback;
}
