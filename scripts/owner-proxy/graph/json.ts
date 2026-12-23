export function asObject(value: unknown): Record<string, unknown> | null {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : null;
}

export function field(value: unknown, key: string): unknown {
  return asObject(value)?.[key];
}

export function stringField(value: unknown, key: string, fallback = ""): string {
  const v = field(value, key);
  return typeof v === "string" ? v : fallback;
}

export function listField(value: unknown, key: string): unknown[] {
  const v = field(value, key);
  return Array.isArray(v) ? v : [];
}

export function stringsField(value: unknown, key: string): string[] {
  return listField(value, key).filter((v): v is string => typeof v === "string");
}

export function isStrings(value: unknown): value is string[] {
  return Array.isArray(value) && value.every((v) => typeof v === "string");
}
