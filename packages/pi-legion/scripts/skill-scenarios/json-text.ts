/** The JSON value `raw` holds, or undefined for text that is no JSON. */
export function parsedJson(raw: string): unknown {
  try {
    return JSON.parse(raw);
  } catch {
    return undefined;
  }
}
