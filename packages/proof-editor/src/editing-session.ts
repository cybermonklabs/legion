import type { SaveOutcome, UnsavedEntry } from "./pending-sync";
import type { UnloadRow } from "./unload-fallback";

export type { UnsavedEntry };

export interface SessionConnection {
  saved(): Promise<SaveOutcome>;
  unsavedRows(): readonly UnloadRow[];
  onUnsavedChanged?(listener: () => void): () => void;
  destroy(): void;
}

export interface SessionView {
  saveInputBeforeTeardown(saved: () => Promise<void>): Promise<void>;
  closeLinkBox(): void;
  destroy(): unknown;
}

export interface EditingSession {
  open(connection: SessionConnection): void;
  mount(view: SessionView): void;
  takeUnreadInput(): void;
  saveUnreadInput(): Promise<void>;
  saveBeforeUnload(): Promise<SaveOutcome>;
  hold(): () => void;
  close(): void;
}

const NONE: readonly UnsavedEntry[] = Object.freeze([]);
const answers = new Map<string, Map<number, readonly UnsavedEntry[]>>();
const shown = new Map<string, readonly UnsavedEntry[]>();
const listeners = new Set<() => void>();
let connectionsOpened = 0;
const NO_DOCUMENTS: readonly string[] = Object.freeze([]);
let documentsShown: readonly string[] = NO_DOCUMENTS;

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

export function unsavedInputOf(artifactId: string): readonly UnsavedEntry[] {
  return shown.get(artifactId) ?? NONE;
}

export function showUnsavedInput(artifactId: string, entries: readonly UnsavedEntry[]): void {
  answered(artifactId, 0, entries);
}

export function documentsWithUnsavedInput(): readonly string[] {
  return documentsShown;
}

export function onUnsavedInput(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function anyUnsavedInput(): boolean {
  return shown.size > 0;
}

export function resetUnsavedInput(): void {
  answers.clear();
  shown.clear();
  closedConnections.clear();
  listDocumentsShown();
  for (const listener of listeners) listener();
}

interface OpenSession {
  save(): Promise<SaveOutcome>;
  unsavedRows(): readonly UnloadRow[];
}

const openSessions = new Set<OpenSession>();

const closedConnections = new Map<number, SessionConnection>();

export function saveEverySessionBeforeUnload(): Promise<SaveOutcome[]> | undefined {
  if (openSessions.size === 0) return undefined;
  return Promise.all(Array.from(openSessions, (session) => session.save()));
}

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

export function createEditingSession(artifactId: string): EditingSession {
  let connection: { id: number; open: SessionConnection } | undefined;
  let view: SessionView | undefined;
  let saves = 0;
  const recordedSave = new Map<number, number>();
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
  let stopReading: (() => void) | undefined;
  const holds = new Set<object>();
  let waiting = false;
  const registered: OpenSession = {
    save: take,
    unsavedRows: () => connection?.open.unsavedRows() ?? [],
  };
  const session: EditingSession = {
    open(next) {
      if (waiting) {
        holds.clear();
        session.close();
      }
      stopReading?.();
      connectionsOpened += 1;
      const current = { id: connectionsOpened, open: next };
      connection = current;
      openSessions.add(registered);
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
    hold() {
      const held = {};
      holds.add(held);
      return () => {
        if (holds.delete(held) && holds.size === 0 && waiting) session.close();
      };
    },
    close() {
      waiting = holds.size > 0;
      if (waiting) {
        view?.closeLinkBox();
        return;
      }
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
  return session;
}
