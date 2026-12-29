import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { field } from "../../../skills/owner-proxy/scripts/lib/json.ts";
import { type GraphEntry, parseGraphEntry } from "./entry.ts";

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

export async function readStateEntries(state: string): Promise<GraphEntry[]> {
  return (await readLines(join(state, "entries.jsonl"))).map(parseGraphEntry);
}
