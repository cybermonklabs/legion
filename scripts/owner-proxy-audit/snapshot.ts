// The snapshot file `snapshot` writes and check-shadow reads: each open record's path and hash.
import { readFile } from "node:fs/promises";
import { asObject, field } from "../owner-proxy/graph/json.ts";
import { Unreadable } from "../owner-proxy/graph/source.ts";
import { message } from "./findings.ts";

const HASH = /^[0-9a-f]{64}$/;

interface Snapshot {
  at: string;
  items: Record<string, string>;
}

export async function readSnapshot(file: string): Promise<Snapshot> {
  let raw: unknown;
  try {
    raw = JSON.parse(await readFile(file, "utf8"));
  } catch (error) {
    throw new Unreadable(`the snapshot ${file} cannot be read: ${message(error)}`);
  }
  const at = field(raw, "at");
  const items = asObject(field(raw, "items"));
  if (
    typeof at !== "string" ||
    Number.isNaN(Date.parse(at)) ||
    items === null ||
    Object.values(items).some((sha) => typeof sha !== "string" || !HASH.test(sha))
  ) {
    throw new Unreadable(`${file} is not a snapshot: {at, items: {<path>: <sha256>}}`);
  }
  return { at, items: items as Record<string, string> };
}
