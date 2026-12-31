export const ATTRIBUTION = "Written by the owner's proxy, an agent that acts for the owner.";
export const LEGACY_ATTRIBUTION = "The owner's proxy wrote this.";

function attributionLine(text: string): boolean {
  return text === ATTRIBUTION || text === LEGACY_ATTRIBUTION;
}

export function withoutAttributionLines(text: string): string {
  return text
    .split(/\r\n?|\n/)
    .filter((line) => !attributionLine(line.trim()))
    .join("\n")
    .trim();
}
