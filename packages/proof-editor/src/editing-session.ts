/**
 * `@legion/proof-editor/editing-session`: a document's editing session, which holds the document's
 * live connection and the editor view drawn over it, and the input of the document that no store
 * holds, above the view, so a view can close while the input stays.
 *
 * A view goes only through its session (`close`), and the session first has it take the input its
 * page holds that it has not read, an open composition's text among it (`./flush-input.ts`), so
 * that input is a saved row of the connection's store. An edit the store refused is the document's
 * unsaved input: kept for the life of the page, after the view, the connection and the session
 * that held it, and read with its text (`unsavedInputOf`). The entry loads no library, so a host
 * imports it with its first screen.
 */

import type { SaveOutcome, UnsavedEntry } from "./pending-sync";

export type { UnsavedEntry };

/** What a session needs of a document's live connection (`DocumentConnection`). */
export interface SessionConnection {
  saved(): Promise<SaveOutcome>;
  destroy(): void;
}

/** What a session needs of an editor view drawn over its document (`ProofEditorConstruction`). */
export interface SessionView {
  saveInputBeforeTeardown(saved: () => Promise<void>): Promise<void>;
  destroy(): unknown;
}

export interface EditingSession {
  /** Opens `connection` as the document the session's views draw. */
  open(connection: SessionConnection): void;
  /** Mounts `view`, an editor drawn over the open connection's document. */
  mount(view: SessionView): void;
  /** Has the view take its unread input into the document in this task, and records what the
   *  store answers of it once it answers: for a teardown that cannot wait, as an unmount's. */
  takeUnreadInput(): void;
  /** Has the view take its unread input into the document, and settles once the store has
   *  answered of it: for a teardown that waits, as after a socket close. */
  saveUnreadInput(): Promise<void>;
  /** Has the view take its unread input, then destroys the view and the connection. The store's
   *  close is queued after the write of that input, which still lands (`PendingSync.destroy`). */
  close(): void;
}

const NONE: readonly UnsavedEntry[] = Object.freeze([]);
/** Each document's unsaved input, by the connection whose latest answer it is. */
const answers = new Map<string, Map<number, readonly UnsavedEntry[]>>();
/** Each document's unsaved input, its connections' in the order they opened, as one array that
 *  changes only with it, so a reader can compare two reads by reference. */
const shown = new Map<string, readonly UnsavedEntry[]>();
const listeners = new Set<() => void>();
let connectionsOpened = 0;

function answered(artifactId: string, connection: number, unsaved: readonly UnsavedEntry[]): void {
  const byConnection = answers.get(artifactId) ?? new Map<number, readonly UnsavedEntry[]>();
  if (unsaved.length === 0 && !byConnection.has(connection)) return;
  if (unsaved.length === 0) byConnection.delete(connection);
  else byConnection.set(connection, unsaved);
  if (byConnection.size === 0) {
    answers.delete(artifactId);
    shown.delete(artifactId);
  } else {
    answers.set(artifactId, byConnection);
    shown.set(
      artifactId,
      [...byConnection].sort(([left], [right]) => left - right).flatMap(([, entries]) => entries)
    );
  }
  for (const listener of listeners) listener();
}

/** The input of document `artifactId` this page holds and no store holds, oldest connection's
 *  first: the same array until it changes. */
export function unsavedInputOf(artifactId: string): readonly UnsavedEntry[] {
  return shown.get(artifactId) ?? NONE;
}

/** Calls `listener` whenever any document's unsaved input changes; answers the call that stops it. */
export function onUnsavedInput(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/** A session of document `artifactId`, holding no connection and no view yet. */
export function createEditingSession(artifactId: string): EditingSession {
  let connection: { id: number; open: SessionConnection } | undefined;
  let view: SessionView | undefined;
  // Each save is numbered as it is asked: an answer of a connection older than one already
  // recorded for it is stale, since a later save waited for every write the earlier one did.
  let saves = 0;
  const recordedSave = new Map<number, number>();
  const take = (): Promise<void> => {
    const current = connection;
    if (current === undefined) return Promise.resolve();
    saves += 1;
    const save = saves;
    const record = async () => {
      const { unsaved } = await current.open.saved();
      if ((recordedSave.get(current.id) ?? 0) > save) return;
      recordedSave.set(current.id, save);
      answered(artifactId, current.id, unsaved);
    };
    return (view === undefined ? record() : view.saveInputBeforeTeardown(record)).catch(
      (error: unknown) => {
        console.error("Could not save the editor's unread input before its teardown", error);
      }
    );
  };
  return {
    open(next) {
      connectionsOpened += 1;
      connection = { id: connectionsOpened, open: next };
    },
    mount(next) {
      view = next;
    },
    takeUnreadInput() {
      void take();
    },
    saveUnreadInput: take,
    close() {
      void take();
      const closing = { connection, view };
      connection = undefined;
      view = undefined;
      void closing.view?.destroy();
      closing.connection?.open.destroy();
    },
  };
}
