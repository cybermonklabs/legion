/**
 * `@legion/proof-editor/unload-fallback`: the input a page keeps in `localStorage` as it is left,
 * and the move of that input into the store of saved rows at the next load.
 *
 * A page being left (`pagehide`: a reload, a navigation away, a tab close) cannot wait. Its
 * sessions start the write of their input there (`startEverySessionSave`), but nothing promises
 * that a browser commits an IndexedDB write started then. So the page also writes each edit no
 * store is known to hold to `localStorage`, which has written it when the call returns: one key
 * per edit, under a tab id the page makes once, so no tab reads or rewrites a key another tab
 * wrote. The next load moves the kept edits into the store as saved rows before any document
 * opens (`moveUnloadFallback`) and removes only the keys it read and recorded, so a key a tab
 * writes while the move runs stays for the move after. An edit both kept here and committed by
 * IndexedDB is two rows, and a restore applies it once: the second copy changes nothing and goes.
 * A browser with no IndexedDB holds each kept edit in the page's memory instead, as it holds the
 * edits it types, and keeps its key until the server answers 1 to a frame that carried it or the
 * person discards it (`keepUnloadRowInMemory`).
 */

import { startEverySessionSave } from "./editing-session";
import { openPendingEdits, readKeptRows, setPageHiding } from "./pending-edits";
import { keepUnloadRowInMemory } from "./pending-memory";
import { keyTaken, type PendingEdits, type RowDocument, sameBytes } from "./pending-rows";

declare global {
  interface Window {
    /** A browser check sets this to learn whether the browser commits an IndexedDB write started
     *  in `pagehide` on its own: the page then keeps nothing in `localStorage` as it goes. The
     *  page never sets it. */
    __dispatchUnloadFallbackOff?: boolean;
  }
}

/** What every key of a kept edit starts with; the tab's id, the document's id and the time the
 *  key names follow it, each after a colon. */
export const UNLOAD_FALLBACK_PREFIX = "dispatch.pending-edits.unload.v1:";

/** One edit a page being left keeps: the row its store would have held. */
export interface UnloadRow {
  artifactId: string;
  /** When the edit was recorded, in milliseconds since the epoch. */
  at: number;
  /** The tab's Yjs client, whose rows of the document the edit follows (`PendingKey`). */
  clientId: number;
  /** The count of the document's deletes the tab's connection carried. */
  deletes: number | undefined;
  document: RowDocument | undefined;
  login: string | undefined;
  update: Uint8Array;
}

/** This page's tab id, made once as the page loads. `crypto.randomUUID` is left alone: a page
 *  served over plain HTTP from a name other than localhost has none. */
const TAB_ID = Array.from(crypto.getRandomValues(new Uint8Array(8)), (byte) =>
  byte.toString(16).padStart(2, "0")
).join("");

/** The time the last key this page wrote names: each key names a later one, so two edits kept in
 *  one millisecond take two keys, and a tab's keys sort in the order it made its edits. */
let lastKeyTime = 0;

function base64Of(bytes: Uint8Array): string {
  let binary = "";
  for (const byte of bytes) binary += String.fromCharCode(byte);
  return btoa(binary);
}

/** The run a kept edit is part of: the edits one connection of one tab kept of one document, at
 *  one count of its deletes and for one login, each of which builds on the one before it. */
function runOf(row: Omit<UnloadRow, "update">): string {
  return JSON.stringify([row.artifactId, row.clientId, row.deletes, row.login, row.document]);
}

/**
 * Writes each of `rows` to `storage` under a key of its own, in this task, in their order. A write
 * the storage refuses - a full quota - is logged, and keeps nothing more of that edit's run, since
 * each later edit of it builds on the one refused; the edits of every other run are still written.
 */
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

/** The row a kept value holds, or `undefined` where it holds no row of this form. */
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

/** What a move did: how many kept edits it recorded; how many it holds in the page's memory, with
 *  their keys, for a browser with no IndexedDB; and the kept edits it could not record, whose keys
 *  stay for a later move. */
export interface MoveOutcome {
  inMemory: number;
  recorded: number;
  unrecorded: UnloadRow[];
}

/** Whether a row of `row`'s document that `row`'s login reads holds `row`'s edit, byte for byte. */
async function documentHolds(row: UnloadRow): Promise<boolean> {
  const kept = await readKeptRows(row.artifactId, row.login);
  return kept.some(({ update }) => sameBytes(update, row.update));
}

/**
 * Moves every edit a page kept in `storage` as it went into the store, each as a saved row of its
 * document with what the going page's store would have held, and removes the key of each it
 * recorded. One tab of a browser moves at a time (`MOVE_LOCK`, the Web Locks API), so two tabs
 * that load together cannot each record the same kept edit; where the browser has no Web Locks,
 * an edit the document already holds, byte for byte, is counted as recorded and written no second
 * time. It lists the keys in the task that holds the lock, before it waits for anything, and
 * removes no key it did not list: a key a tab writes after that stays. One tab's edits of a
 * document are recorded in
 * the order it made them, after the rows its store already holds; a refused record, or a store
 * that fails to open, keeps its key and every later key of that run, each of which builds on it,
 * for the next move, and answers them as unrecorded, while every other run is still moved. A
 * record that meets a row under its key - another tab that loaded at the same time moves the same
 * edits under the same client - counts as recorded where a row of the document holds the edit,
 * which that tab stored, and is made again on a store opened afresh where none does. Where the
 * browser opens no IndexedDB, it holds each edit of the run in the page's memory as a row of its
 * document, in the same order, and keeps its key: the key goes as that row does
 * (`keepUnloadRowInMemory`). A key whose value it cannot read stays as it is.
 */
export async function moveUnloadFallback(
  storage: Storage = window.localStorage
): Promise<MoveOutcome> {
  // A browser without the Web Locks API has no `locks` (undefined), and some page environments
  // answer null: either moves without the lock, and the byte check keeps a second copy out.
  const locks = globalThis.navigator?.locks;
  if (locks == null) {
    return await moveListedKeys(storage);
  }
  return await locks.request(MOVE_LOCK, () => moveListedKeys(storage));
}

/** The name every tab of a browser moves kept input under, so one moves at a time. */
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
    // A store that fails to open - a read of the client's last row the browser refuses - leaves
    // this run's keys for the next move and answers its edits as unrecorded; the other runs go on,
    // and the keys of those recorded before it go.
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
    // What the document already holds, read once for the run: another tab that loaded at the same
    // time may have moved these very edits, and its rows took no key of this store's
    // (`PendingEdits.record`), so nothing would refuse a second copy of them.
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
  for (const key of recorded) storage.removeItem(key);
  return { inMemory, recorded: recorded.length, unrecorded };
}

/** The page's one move of the input a page kept as it went (`moveUnloadFallback`), made at its
 *  first reader's ask. Every reader of saved rows, and every document's admission, waits for it,
 *  so what a page that went left is a saved row, a row held in the page's memory, or shown as not
 *  saved, before any of them reads. */
let pageMove: Promise<readonly UnloadRow[]> | undefined;

/** Settles once the page's move of the kept input has run, with the kept edits it could not
 *  record. It moves once per page load and never rejects. */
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

/** Has the next `keptInputMoved` move again, as a new page load would: for a test that writes
 *  kept input after an earlier row's move. */
export function forgetKeptInputMove(): void {
  pageMove = undefined;
}

/**
 * What the page does as it is left (`pagehide`): every session's view takes its unread input and
 * its write starts, and each edit no store is known to hold is kept in `localStorage` in this task,
 * unless a browser check turned that copy off (`window.__dispatchUnloadFallbackOff`).
 */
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

/** Has the page run `saveOnPagehide` as it is left, once per page however many documents open. */
export function installPagehideSave(): void {
  if (installed) return;
  installed = true;
  window.addEventListener("pagehide", saveOnPagehide);
  window.addEventListener("pageshow", () => setPageHiding(false));
}
