import { startEverySessionSave } from "./editing-session";
import { openPendingEdits, readKeptRows, setPageHiding } from "./pending-edits";
import { keepUnloadRowInMemory } from "./pending-memory";
import { keyTaken, type PendingEdits, type RowDocument, sameBytes } from "./pending-rows";

declare global {
  interface Window {
    __dispatchUnloadFallbackOff?: boolean;
  }
}

export const UNLOAD_FALLBACK_PREFIX = "dispatch.pending-edits.unload.v1:";

export interface UnloadRow {
  artifactId: string;
  at: number;
  clientId: number;
  deletes: number | undefined;
  document: RowDocument | undefined;
  login: string | undefined;
  update: Uint8Array;
}

const TAB_ID = Array.from(crypto.getRandomValues(new Uint8Array(8)), (byte) =>
  byte.toString(16).padStart(2, "0")
).join("");

let lastKeyTime = 0;

function base64Of(bytes: Uint8Array): string {
  let binary = "";
  for (const byte of bytes) binary += String.fromCharCode(byte);
  return btoa(binary);
}

function runOf(row: Omit<UnloadRow, "update">): string {
  return JSON.stringify([row.artifactId, row.clientId, row.deletes, row.login, row.document]);
}

export function writeUnloadFallback(
  rows: readonly UnloadRow[],
  storage: Storage,
  tabId: string = TAB_ID
): void {
  const refused = new Set<string>();
  for (const { update, ...row } of rows) {
    const run = runOf(row);
    if (refused.has(run)) continue;
    lastKeyTime = Math.max(Date.now(), lastKeyTime + 1);
    try {
      storage.setItem(
        `${UNLOAD_FALLBACK_PREFIX}${tabId}:${row.artifactId}:${lastKeyTime}`,
        JSON.stringify({ ...row, update: base64Of(update) })
      );
    } catch (error) {
      refused.add(run);
      console.error(
        "Could not keep a document edit in localStorage as the page went, nor its later edits",
        row.artifactId,
        error
      );
    }
  }
}

function rowOf(value: string | null): UnloadRow | undefined {
  try {
    const parsed: unknown = JSON.parse(value ?? "");
    if (typeof parsed !== "object" || parsed === null) {
      return undefined;
    }
    const row = parsed as Record<string, unknown>;
    const document = row.document;
    if (
      typeof row.artifactId !== "string" ||
      typeof row.at !== "number" ||
      typeof row.clientId !== "number" ||
      typeof row.update !== "string" ||
      !(row.deletes === undefined || typeof row.deletes === "number") ||
      !(row.login === undefined || typeof row.login === "string") ||
      !(
        document === undefined ||
        (typeof document === "object" &&
          document !== null &&
          "issue" in document &&
          (document.issue === null || typeof document.issue === "string") &&
          "name" in document &&
          typeof document.name === "string" &&
          "slug" in document &&
          typeof document.slug === "string")
      )
    ) {
      return undefined;
    }
    return {
      artifactId: row.artifactId,
      at: row.at,
      clientId: row.clientId,
      deletes: row.deletes,
      document: document as RowDocument | undefined,
      login: row.login,
      update: Uint8Array.from(atob(row.update), (character) => character.charCodeAt(0)),
    };
  } catch {
    return undefined;
  }
}

export interface MoveOutcome {
  inMemory: number;
  recorded: number;
  unrecorded: UnloadRow[];
}

async function documentHolds(row: UnloadRow): Promise<boolean> {
  const kept = await readKeptRows(row.artifactId, row.login);
  return kept.some(({ update }) => sameBytes(update, row.update));
}

export async function moveUnloadFallback(
  storage: Storage = window.localStorage
): Promise<MoveOutcome> {
  const locks = globalThis.navigator?.locks;
  if (locks == null) {
    return await moveListedKeys(storage);
  }
  return await locks.request(MOVE_LOCK, () => moveListedKeys(storage));
}

const MOVE_LOCK = "legion-proof-editor-kept-input-move";

async function moveListedKeys(storage: Storage): Promise<MoveOutcome> {
  const runs = new Map<string, { key: string; row: UnloadRow; time: number }[]>();
  for (let index = 0; index < storage.length; index += 1) {
    const key = storage.key(index);
    if (key === null || !key.startsWith(UNLOAD_FALLBACK_PREFIX)) continue;
    const row = rowOf(storage.getItem(key));
    if (row === undefined) {
      console.error("A kept document edit could not be read, and stays where it is", key);
      continue;
    }
    const run = runOf(row);
    const kept = { key, row, time: Number(key.slice(key.lastIndexOf(":") + 1)) };
    const listed = runs.get(run);
    if (listed === undefined) runs.set(run, [kept]);
    else listed.push(kept);
  }
  const recorded: string[] = [];
  const unrecorded: UnloadRow[] = [];
  let inMemory = 0;
  for (const run of runs.values()) {
    run.sort((left, right) => left.time - right.time);
    const first = run[0]?.row;
    if (first === undefined) continue;
    const writer = { document: first.document, login: first.login };
    const open = () => openPendingEdits(first.artifactId, first.clientId, first.deletes, writer);
    let store: PendingEdits | undefined;
    try {
      store = await open();
    } catch (error) {
      console.error(
        "Could not open the store of a kept document edit; it stays for the next load",
        error
      );
      unrecorded.push(...run.map(({ row }) => row));
      continue;
    }
    if (store === undefined) {
      for (const { key, row } of run) keepUnloadRowInMemory(row, { key, storage });
      inMemory += run.length;
      continue;
    }
    const held = (
      await readKeptRows(first.artifactId, first.login).catch((error: unknown) => {
        console.error("Could not read the document's rows before moving kept edits into it", error);
        return [];
      })
    ).map(({ update }) => update);
    let taken = 0;
    try {
      for (const { key, row } of run) {
        if (held.some((update) => sameBytes(update, row.update))) {
          recorded.push(key);
          taken += 1;
          continue;
        }
        try {
          await store.record(row.update, row.at).written;
        } catch (error) {
          if (!keyTaken(error)) throw error;
          if (!(await documentHolds(row))) {
            store.close();
            const fresh = await open();
            if (fresh === undefined) throw error;
            store = fresh;
            await store.record(row.update, row.at).written;
          }
        }
        recorded.push(key);
        taken += 1;
      }
    } catch (error) {
      console.error("Could not record a kept document edit; it stays for the next load", error);
    } finally {
      store.close();
    }
    unrecorded.push(...run.slice(taken).map(({ row }) => row));
  }
  await new Promise((resolve) => setTimeout(resolve, 5_000));
  for (const key of recorded) storage.removeItem(key);
  return { inMemory, recorded: recorded.length, unrecorded };
}

let pageMove: Promise<readonly UnloadRow[]> | undefined;

export function keptInputMoved(): Promise<readonly UnloadRow[]> {
  pageMove ??= moveUnloadFallback().then(
    (outcome) => outcome.unrecorded,
    (error: unknown) => {
      console.error("Could not move the input a page kept as it went into the store", error);
      return [];
    }
  );
  return pageMove;
}

export function forgetKeptInputMove(): void {
  pageMove = undefined;
}

export function saveOnPagehide(): void {
  setPageHiding(true);
  const rows = startEverySessionSave();
  if (rows.length === 0 || window.__dispatchUnloadFallbackOff === true) return;
  try {
    writeUnloadFallback(rows, window.localStorage);
  } catch (error) {
    console.error("Could not keep unsaved document input in localStorage as the page went", error);
  }
}

let installed = false;

export function installPagehideSave(): void {
  if (installed) return;
  installed = true;
  window.addEventListener("pagehide", saveOnPagehide);
  window.addEventListener("pageshow", () => setPageHiding(false));
}
