import { existsSync, readFileSync } from "node:fs";

export function readNotes(path: string | null): string[] {
  if (path === null) throw new TypeError("readNotes needs the path of a notes file");
  if (!existsSync(path)) return [];
  const lines = readFileSync(path, "utf8").split("\n");
  while (lines.length > 0 && lines[lines.length - 1].trim() === "") lines.pop();
  return lines;
}

export function formatNotes(notes: string[]): string {
  return [notes[0].trim(), ...notes.slice(1)].join("\n");
}
