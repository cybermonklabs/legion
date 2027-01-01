import { hasProxyAttribution, LEGACY_ATTRIBUTION } from "./judge-verdict.ts";

export { ATTRIBUTION, LEGACY_ATTRIBUTION } from "./judge-verdict.ts";

export function withoutAttributionLines(text: string): string {
  const lines = text.split(/\r\n?|\n/);
  return lines
    .filter((line, index) => {
      const value = line.trim();
      if (value === LEGACY_ATTRIBUTION || hasProxyAttribution(value)) return false;
      return !(index >= 2 && hasProxyAttribution(lines.slice(index - 2, index + 1).join("\n")));
    })
    .join("\n")
    .trim();
}
