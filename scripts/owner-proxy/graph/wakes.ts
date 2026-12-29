import { appendFile, mkdir, readFile } from "node:fs/promises";
import { join } from "node:path";
import { DAY_MS } from "./day.ts";
import { asObject, field, isStrings, stringField } from "../../../skills/owner-proxy/scripts/lib/json.ts";
import { Unreadable } from "../../../skills/owner-proxy/scripts/lib/commands.ts";
import type { GraphPrevious } from "./source.ts";

export interface DispatchActor {
  kind: string;
  id: string;
}

export type WakeRecord = {
  at: string;
  source: "graph_items";
  dispatch_actor: DispatchActor | null;
} & (
  | { ok: false; reason: string }
  | {
      ok: true;
      owner: string[];
      waiting_on: string[];
      items: number;
      listed: string[];
      running: number;
      waiting: number;
    }
);

export type ReadableWake = Extract<WakeRecord, { ok: true }>;

const WAKES = "wakes.jsonl";

function badWake(n: number, what: string): never {
  throw new Error(`${WAKES} record ${n}: ${what}`);
}

function parseWake(value: unknown, i: number): WakeRecord {
  const raw = asObject(value);
  if (raw === null) return badWake(i + 1, "not an object");
  const { at, source, ok, reason, owner, waiting_on, items, listed, running, waiting } = raw;
  if (typeof at !== "string" || source !== "graph_items") {
    return badWake(i + 1, "not a graph_items wake");
  }
  const actor = raw.dispatch_actor ?? null;
  const kind = stringField(actor, "kind");
  const id = stringField(actor, "id");
  if (actor !== null && (kind === "" || id === "")) {
    return badWake(i + 1, "a dispatch_actor without its kind and id");
  }
  const dispatch_actor = actor === null ? null : { kind, id };
  if (ok === false) {
    if (typeof reason !== "string") return badWake(i + 1, "an unreadable wake with no reason");
    return { at, source, ok, reason, dispatch_actor };
  }
  if (
    ok !== true ||
    !isStrings(owner) ||
    !isStrings(waiting_on) ||
    !isStrings(listed) ||
    typeof items !== "number" ||
    typeof running !== "number" ||
    typeof waiting !== "number"
  ) {
    return badWake(i + 1, "a readable wake without its paths and counts");
  }
  return { at, source, ok, owner, waiting_on, items, listed, running, waiting, dispatch_actor };
}

export async function readWakes(state: string): Promise<WakeRecord[]> {
  let text: string;
  try {
    text = await readFile(join(state, WAKES), "utf8");
  } catch (error) {
    if (field(error, "code") === "ENOENT") return [];
    throw error;
  }
  return text
    .split("\n")
    .filter((line) => line.trim() !== "")
    .map((line, i) => parseWake(JSON.parse(line), i));
}

export async function appendWake(state: string, record: WakeRecord): Promise<void> {
  await mkdir(state, { recursive: true });
  await appendFile(join(state, WAKES), `${JSON.stringify(record)}\n`);
}

export function lastReadable(wakes: readonly WakeRecord[]): ReadableWake | undefined {
  return wakes.filter((w): w is ReadableWake => w.ok).at(-1);
}

export function previousOf(wakes: readonly WakeRecord[]): GraphPrevious | null {
  const last = lastReadable(wakes);
  return last === undefined ? null : { owner: last.owner, waiting_on: last.waiting_on };
}

export function actorOf(whoami: string): DispatchActor | null {
  const id = /^Session (\S+) /.exec(whoami.trim())?.[1];
  return id === undefined ? null : { kind: "session", id };
}

export function pathsOpenOn(wakes: readonly WakeRecord[], day: string): string[] {
  const start = Date.parse(`${day}T00:00:00Z`);
  const readable = wakes.filter(
    (w): w is ReadableWake => w.ok && Date.parse(w.at) < start + DAY_MS
  );
  if (!readable.some((w) => Date.parse(w.at) <= start)) {
    throw new Unreadable(
      `no readable wake at or before ${day}T00:00:00Z, so the records open that day are not known`
    );
  }
  return [...new Set(readable.flatMap((w) => [...w.owner, ...w.waiting_on]))];
}
