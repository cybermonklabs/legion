import { readFileSync } from "node:fs";

const KEPT_LINES = 200;

export function withNamedLogs(output: string, kept = KEPT_LINES): string {
  const logs = new Set(
    Array.from(output.matchAll(/\bsee (\/\S+?\.log)(?=[\s;:,)]|$)/g), (m) => m[1])
  );
  let added = output;
  for (const log of logs) {
    let text: string;
    try {
      text = readFileSync(log, "utf8");
    } catch (error) {
      added += `--- ${log}: ${error instanceof Error ? error.message : String(error)} ---\n`;
      continue;
    }
    const lines = text.split("\n");
    if (lines.at(-1) === "") lines.pop();
    const tail = lines.slice(-kept);
    const count = lines.length === 1 ? "1 line" : `${lines.length} lines`;
    const heading = tail.length < lines.length ? `the last ${kept} of ${count}` : count;
    added += `--- ${log} (${heading}) ---\n${tail.map((line) => `${line}\n`).join("")}`;
  }
  return added;
}
