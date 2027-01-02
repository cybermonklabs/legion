import { startEverySessionSave } from "./editing-session";
import { openPendingEdits, readKeptRows, setPageHiding } from "./pending-edits";
import { keepUnloadRowInMemory } from "./pending-memory";
import { bytesReplacer, bytesReviver } from "./pending-move-store";
import {
  keyTaken,
  type PendingEdits,
  type PendingKey,
  type PendingMove,
  type PendingUndoStamp,
  type RowDocument,
  sameBytes,
} from "./pending-rows";

declare global {
  interface Window {
    __dispatchUnloadFallbackOff?: boolean;
  }
}

export const UNLOAD_FALLBACK_PREFIX = "dispatch.pending-edits.unload.v1:";

export const PROTECTED_UNLOAD_PREFIX = "dispatch.pending-edits.unload-move.v1:";

export interface UnloadUndo extends PendingUndoStamp {
  history?: unknown;
}

export interface UnloadRow {
  artifactId: string;
  at: number;
  clientId: number;
  deletes: number | undefined;
  document: RowDocument | undefined;
  login: string | undefined;
  update: Uint8Array;
  key?: PendingKey;
  protected?: true;
  move?: PendingMove;
  undo?: UnloadUndo;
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

function runOf(
  row: Pick<UnloadRow, "artifactId" | "clientId" | "deletes" | "login" | "document">
): string {
  return JSON.stringify([row.artifactId, row.clientId, row.deletes, row.login, row.document]);
}

interface CheckpointCandidate {
  key: string;
  raw: string;
  undo: UnloadUndo;
}

export function writeUnloadFallback(
  rows: readonly UnloadRow[],
  storage: Storage,
  tabId: string = TAB_ID
): void {
  const refused = new Set<string>();
  const checkpoints = new Map<string, Map<number, CheckpointCandidate | undefined>>();
  for (const { update, undo, ...row } of rows) {
    const run = runOf(row);
    let revisions: Map<number, CheckpointCandidate | undefined> | undefined;
    if (undo !== undefined && "history" in undo) {
      const historyKey = JSON.stringify([run, undo.scope]);
      revisions = checkpoints.get(historyKey) ?? new Map();
      checkpoints.set(historyKey, revisions);
      revisions.set(undo.revision, undefined);
    }
    if (refused.has(run)) continue;
    lastKeyTime = Math.max(Date.now(), lastKeyTime + 1);
    const prefix = row.protected === true ? PROTECTED_UNLOAD_PREFIX : UNLOAD_FALLBACK_PREFIX;
    const key = `${prefix}${tabId}:${row.artifactId}:${lastKeyTime}`;
    try {
      const raw = JSON.stringify({
        ...row,
        update: base64Of(update),
        ...(undo === undefined
          ? {}
          : { undoStamp: { scope: undo.scope, revision: undo.revision } }),
      });
      storage.setItem(key, raw);
      if (undo !== undefined) revisions?.set(undo.revision, { key, raw, undo });
    } catch (error) {
      refused.add(run);
      console.error(
        "Could not keep a document edit in localStorage as the page went, nor its later edits",
        row.artifactId,
        error
      );
    }
  }
  for (const revisions of checkpoints.values()) {
    const candidates = [...revisions.entries()]
      .sort(([left], [right]) => right - left)
      .flatMap(([, entry]) => (entry === undefined ? [] : [entry]));
    let error: unknown;
    for (const { key, raw, undo } of candidates) {
      try {
        storage.setItem(key, `${raw.slice(0, -1)},"undo":${JSON.stringify(undo, bytesReplacer)}}`);
        error = undefined;
        break;
      } catch (refusal) {
        error = refusal;
      }
    }
    if (error !== undefined) {
      console.error("Could not keep a document Undo checkpoint in localStorage", error);
    }
  }
}

function isKey(value: unknown): value is PendingKey {
  return (
    Array.isArray(value) &&
    value.length === 3 &&
    typeof value[0] === "string" &&
    Number.isSafeInteger(value[1]) &&
    Number.isSafeInteger(value[2])
  );
}

function isMove(value: unknown): value is PendingMove {
  if (typeof value !== "object" || value === null) return false;
  if (!("item" in value) || !("record" in value)) return false;
  const { item, record } = value;
  return (
    typeof item === "object" &&
    item !== null &&
    "client" in item &&
    "clock" in item &&
    Number.isSafeInteger(item.client) &&
    Number.isSafeInteger(item.clock) &&
    typeof record === "object" &&
    record !== null &&
    "source" in record &&
    "destination" in record &&
    Array.isArray(record.source) &&
    Array.isArray(record.destination)
  );
}

function isUndoStamp(value: unknown): value is PendingUndoStamp {
  if (typeof value !== "object" || value === null) return false;
  if (!("scope" in value) || !("revision" in value)) return false;
  const { scope, revision } = value;
  return (
    Array.isArray(scope) &&
    scope.length === 4 &&
    scope.every((part) => typeof part === "string") &&
    Number.isSafeInteger(revision)
  );
}

function rowOf(value: string | null): UnloadRow | undefined {
  try {
    const parsed: unknown = JSON.parse(value ?? "", bytesReviver);
    if (typeof parsed !== "object" || parsed === null) {
      return undefined;
    }
    const row = parsed as Record<string, unknown>;
    const document = row.document;
    const undo = row.undo ?? row.undoStamp;
    if (
      typeof row.artifactId !== "string" ||
      typeof row.at !== "number" ||
      typeof row.clientId !== "number" ||
      typeof row.update !== "string" ||
      !(row.deletes === undefined || typeof row.deletes === "number") ||
      !(row.login === undefined || typeof row.login === "string") ||
      !(row.key === undefined || isKey(row.key)) ||
      !(row.protected === undefined || row.protected === true) ||
      !(row.move === undefined || isMove(row.move)) ||
      !(undo === undefined || isUndoStamp(undo)) ||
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
      ...(row.key === undefined ? {} : { key: row.key }),
      ...(row.protected === true ? { protected: true as const } : {}),
      ...(row.move === undefined ? {} : { move: row.move }),
      ...(undo === undefined ? {} : { undo }),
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

interface ListedRow {
  key: string;
  value: string | null;
  row: UnloadRow;
  time: number;
}

async function moveListedKeys(storage: Storage): Promise<MoveOutcome> {
  const runs = new Map<string, ListedRow[]>();
  for (let index = 0; index < storage.length; index += 1) {
    const key = storage.key(index);
    if (
      key === null ||
      !(key.startsWith(UNLOAD_FALLBACK_PREFIX) || key.startsWith(PROTECTED_UNLOAD_PREFIX))
    ) {
      continue;
    }
    const value = storage.getItem(key);
    const row = rowOf(value);
    if (row === undefined) {
      console.error("A kept document edit could not be read, and stays where it is", key);
      continue;
    }
    const run = runOf(row);
    const kept = { key, row, value, time: Number(key.slice(key.lastIndexOf(":") + 1)) };
    const listed = runs.get(run);
    if (listed === undefined) runs.set(run, [kept]);
    else listed.push(kept);
  }
  const remove: ListedRow[] = [];
  const unrecorded: UnloadRow[] = [];
  let recorded = 0;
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
      for (const listed of run) {
        const { row } = listed;
        const guarded = row.protected === true || row.move !== undefined || row.undo !== undefined;
        if (!guarded && held.some((update) => sameBytes(update, row.update))) {
          remove.push(listed);
          taken += 1;
          continue;
        }
        const { undo } = row;
        const checkpoint =
          undo === undefined
            ? undefined
            : {
                frozen: { history: undo.history, revision: undo.revision },
                scope: undo.scope,
                ...("history" in undo ? {} : { checkpoint: false as const }),
              };
        const options = {
          move: row.move,
          protect: guarded,
          recover: guarded ? (row.key ?? (true as const)) : undefined,
          undo: checkpoint,
        };
        try {
          await store.record(row.update, row.at, options).written;
        } catch (error) {
          if (
            checkpoint !== undefined &&
            checkpoint.checkpoint !== false &&
            typeof error === "object" &&
            error !== null &&
            "name" in error &&
            error.name === "QuotaExceededError"
          ) {
            await store.record(row.update, row.at, {
              ...options,
              undo: { ...checkpoint, checkpoint: false },
            }).written;
            console.error(
              "Could not move a document Undo checkpoint into IndexedDB; it stays in localStorage",
              error
            );
            taken += 1;
            continue;
          }
          if (guarded || !keyTaken(error)) throw error;
          if (!(await documentHolds(row))) {
            store.close();
            const fresh = await open();
            if (fresh === undefined) throw error;
            store = fresh;
            await store.record(row.update, row.at, options).written;
          }
        }
        remove.push(listed);
        taken += 1;
      }
    } catch (error) {
      console.error("Could not record a kept document edit; it stays for the next load", error);
    } finally {
      store.close();
    }
    recorded += taken;
    unrecorded.push(...run.slice(taken).map(({ row }) => row));
  }
  for (const { key, value } of remove) {
    if (storage.getItem(key) === value) storage.removeItem(key);
  }
  return { inMemory, recorded, unrecorded };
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
