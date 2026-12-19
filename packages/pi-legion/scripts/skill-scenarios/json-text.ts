/** The JSON value `raw` holds, or undefined for text that is no JSON. */
export function parsedJson(raw: string): unknown {
  try {
    return JSON.parse(raw);
  } catch {
    return undefined;
  }
}

/** The own member `key` of `value` where `value` is a JSON object, or undefined. */
export function memberOf(value: unknown, key: string): unknown {
  return typeof value === "object" &&
    value !== null &&
    !Array.isArray(value) &&
    Object.hasOwn(value, key)
    ? Reflect.get(value, key)
    : undefined;
}
