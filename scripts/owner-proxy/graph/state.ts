// The entries log of a graph_items state directory, `entries.jsonl`, whose verdicts the audit's
// `outcome` and `labels` readings score.
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { type GraphEntry, parseGraphEntry } from "./entry.ts";
import { field } from "./json.ts";

/** True for a read that failed only because the file or directory does not exist yet. */
function absent(error: unknown): boolean {
  return field(error, "code") === "ENOENT";
}

async function readLines(path: string): Promise<unknown[]> {
  let text: string;
  try {
    text = await readFile(path, "utf8");
  } catch (error) {
    if (absent(error)) return [];
    throw error;
  }
  return text
    .split("\n")
    .filter((line) => line.trim() !== "")
    .map((line) => JSON.parse(line));
}

/** The runner's entries, one JSON line each in `entries.jsonl`; none when the file is absent. */
export async function readStateEntries(state: string): Promise<GraphEntry[]> {
  return (await readLines(join(state, "entries.jsonl"))).map(parseGraphEntry);
}
