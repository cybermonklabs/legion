import type { Program } from "./session-lists.ts";

export const PROGRAM_NAMES: Readonly<Record<Program, string>> = {
  omp: "Oh My Pi",
  claude: "Claude Code",
  codex: "Codex",
  other: "No plugin of ours",
  unknown: "Not known",
};

export function table(
  head: readonly string[],
  rows: readonly (readonly (string | number)[])[]
): string {
  return [head, head.map(() => "---"), ...rows].map((row) => `| ${row.join(" | ")} |`).join("\n");
}
