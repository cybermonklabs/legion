/**
 * `@legion/proof-editor/editing-session`: a document's editing session, which holds the document's
 * live connection and the editor view drawn over it, and the input of the document that no store
 * holds, above the view, so a view can close while the input stays.
 *
 * A view goes only through its session (`close`), and the session first has it take the input its
 * page holds that it has not read, an open composition's text among it (`./flush-input.ts`), so
 * that input is a saved row of the connection's store. An edit the store refused is the document's
 * unsaved input: kept for the life of the page, after the view, the connection and the session
 * that held it, and read with its text (`unsavedInputOf`). The page leaves through the sessions
 * too: a reload it starts waits for every open session's save (`saveEverySessionBeforeUnload`),
 * and its `pagehide`, which cannot wait, starts each save and keeps the input no store is known to
 * hold elsewhere (`startEverySessionSave`, `./unload-fallback.ts`). The entry loads no library, so
 * a host imports it with its first screen.
 */

import type { SaveOutcome, UnsavedEntry } from "./pending-sync";
import type { UnloadRow } from "./unload-fallback";

export type { UnsavedEntry };

/** What a session needs of a document's live connection (`DocumentConnection`). */
export interface SessionConnection {
  saved(): Promise<SaveOutcome>;
  /** The edits of the connection no store is known to hold, as a page being left keeps them. */
  unsavedRows(): readonly UnloadRow[];
  /** Calls `listener` whenever what the store holds of this connection's edits changes - a write
   *  the store took or refused, an acknowledgement that cleared a row - and answers a function
   *  that stops it. The session reads the connection's answer again at each call, so the input it
   *  shows as not saved follows those changes (`answered`) and no save has to be asked for it. A
   *  connection without it is read only when a save is asked. */
  onUnsavedChanged?(listener: () => void): () => void;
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
  /** Has the view take its unread input into the document, and settles once the store has
   *  answered of it, with what it answered: for a reload the page starts. */
  saveBeforeUnload(): Promise<SaveOutcome>;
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
const NO_DOCUMENTS: readonly string[] = Object.freeze([]);
/** The documents `shown` holds, in the order each first showed input, as one array that changes
 *  only with them. */
let documentsShown: readonly string[] = NO_DOCUMENTS;

/** Has `documentsShown` name the documents `shown` holds now, as a new array only where they
 *  changed. */
function listDocumentsShown(): void {
  const documents = [...shown.keys()];
  if (
    documents.length !== documentsShown.length ||
    documents.some((artifactId, index) => artifactId !== documentsShown[index])
  ) {
    documentsShown = documents.length === 0 ? NO_DOCUMENTS : documents;
  }
}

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
  listDocumentsShown();
  for (const listener of listeners) listener();
}

/** The input of document `artifactId` this page holds and no store holds, oldest connection's
 *  first: the same array until it changes. */
export function unsavedInputOf(artifactId: string): readonly UnsavedEntry[] {
  return shown.get(artifactId) ?? NONE;
}

/** Shows `entries` as unsaved input of document `artifactId`: the input a page kept as it went that
 *  the store would not take at this load, ahead of every connection's own. */
export function showUnsavedInput(artifactId: string, entries: readonly UnsavedEntry[]): void {
  answered(artifactId, 0, entries);
}

/** The documents whose unsaved input the page shows (`unsavedInputOf`), the same array until they
 *  change: for a host that shows that input where the document's own page cannot, as a boundary
 *  over a page that failed does. */
export function documentsWithUnsavedInput(): readonly string[] {
  return documentsShown;
}

/** Calls `listener` whenever any document's unsaved input changes; answers the call that stops it. */
export function onUnsavedInput(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/** Whether the page shows unsaved input of any document: what a reload a person asks for holds
 *  for, since the reload would end the only place that input shows. */
export function anyUnsavedInput(): boolean {
  return shown.size > 0;
}

/** Forgets every document's unsaved input and every closed connection that held some, as a new
 *  page load starts with none: for a test row, which draws a page of its own. */
export function resetUnsavedInput(): void {
  answers.clear();
  shown.clear();
  closedConnections.clear();
  listDocumentsShown();
  for (const listener of listeners) listener();
}

/** What the page's reload and its `pagehide` ask of each session with an open connection. */
interface OpenSession {
  save(): Promise<SaveOutcome>;
  unsavedRows(): readonly UnloadRow[];
}

const openSessions = new Set<OpenSession>();

/** Each connection a session closed, by its number, until an answer for it holds no unsaved
 *  input: a socket close or the switch to the deleted page can leave input the store refused,
 *  which only the closed connection's edits hold, and the page's `pagehide` keeps it too. */
const closedConnections = new Map<number, SessionConnection>();

/** Has the view of every session with an open connection take its unread input, and settles once
 *  each store has answered of it, with what each answered: what a reload the page starts waits
 *  for. Answers `undefined` where no session has an open connection: there is nothing to wait for. */
export function saveEverySessionBeforeUnload(): Promise<SaveOutcome[]> | undefined {
  if (openSessions.size === 0) return undefined;
  return Promise.all(Array.from(openSessions, (session) => session.save()));
}

/** Has the view of every session with an open connection take its unread input and starts its
 *  write, which nothing waits for, and answers in this task each edit no store is known to hold,
 *  of those sessions and of each closed connection that left unsaved input: what a page being
 *  left keeps elsewhere (`./unload-fallback.ts`). */
export function startEverySessionSave(): UnloadRow[] {
  const open = Array.from(openSessions).flatMap((session) => {
    void session.save();
    return session.unsavedRows();
  });
  return [
    ...open,
    ...Array.from(closedConnections.values()).flatMap((closed) => closed.unsavedRows()),
  ];
}

/** A session of document `artifactId`, holding no connection and no view yet. */
export function createEditingSession(artifactId: string): EditingSession {
  let connection: { id: number; open: SessionConnection } | undefined;
  let view: SessionView | undefined;
  // Each save is numbered as it is asked: an answer of a connection older than one already
  // recorded for it is stale, since a later save waited for every write the earlier one did.
  let saves = 0;
  const recordedSave = new Map<number, number>();
  /** Records what `current` answers of its edits, under the save number `save`: an answer of a
   *  save older than one already recorded for the connection is stale and is dropped. */
  const record = async (current: { id: number; open: SessionConnection }, save: number) => {
    const outcome = await current.open.saved();
    if ((recordedSave.get(current.id) ?? 0) > save) return outcome;
    recordedSave.set(current.id, save);
    answered(artifactId, current.id, outcome.unsaved);
    if (outcome.unsaved.length === 0) closedConnections.delete(current.id);
    return outcome;
  };
  const take = (): Promise<SaveOutcome> => {
    const current = connection;
    if (current === undefined) return Promise.resolve({ unsaved: [] });
    saves += 1;
    const save = saves;
    let outcome: SaveOutcome = { unsaved: [] };
    const taken = async () => {
      outcome = await record(current, save);
    };
    return (view === undefined ? taken() : view.saveInputBeforeTeardown(taken)).then(
      () => outcome,
      (error: unknown) => {
        console.error("Could not save the editor's unread input before its teardown", error);
        return outcome;
      }
    );
  };
  // Stops this session's reading of the open connection's changes (`SessionConnection`).
  let stopReading: (() => void) | undefined;
  const registered: OpenSession = {
    save: take,
    unsavedRows: () => connection?.open.unsavedRows() ?? [],
  };
  return {
    open(next) {
      stopReading?.();
      connectionsOpened += 1;
      const current = { id: connectionsOpened, open: next };
      connection = current;
      openSessions.add(registered);
      // What the store holds changes without a save being asked: a write it took or refused, and
      // an acknowledgement that cleared a row. The input shown as not saved follows those, so an
      // edit Dispatch acknowledged stops showing and nothing has to ask a save for it. The view's
      // unread input is the save's own business and is not taken here.
      stopReading = next.onUnsavedChanged?.(() => {
        if (connection !== current) return;
        saves += 1;
        void record(current, saves).catch((error: unknown) => {
          console.error("Could not read what the store holds of the document's edits", error);
        });
      });
    },
    mount(next) {
      view = next;
    },
    takeUnreadInput() {
      void take();
    },
    saveUnreadInput: () => take().then(() => {}),
    saveBeforeUnload: take,
    close() {
      void take();
      stopReading?.();
      stopReading = undefined;
      openSessions.delete(registered);
      const closing = { connection, view };
      connection = undefined;
      view = undefined;
      if (closing.connection !== undefined) {
        closedConnections.set(closing.connection.id, closing.connection.open);
      }
      void closing.view?.destroy();
      closing.connection?.open.destroy();
    },
  };
}
