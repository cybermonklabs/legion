/** A session file's contents: one JSON entry per line. */
export const jsonl = (entries: readonly unknown[]): string =>
  `${entries.map((entry) => JSON.stringify(entry)).join("\n")}\n`;
