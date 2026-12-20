/**
 * The editing session holds a document's connection and the editor view drawn over it, and the
 * document's input that no store holds. A view goes only through the session: the session first
 * has it take the input its page holds that it has not read, so the input is a saved row, or, where
 * the store refuses it, unsaved input of the document that outlives the view and the connection.
 */
import { afterEach, expect, spyOn, test } from "bun:test";
import { span, until } from "@legion/test-fixtures/wait";
import { IDBObjectStore } from "fake-indexeddb";
import * as Y from "yjs";

import {
  createEditingSession,
  type EditingSession,
  onUnsavedInput,
  resetUnsavedInput,
  type SessionConnection,
  unsavedInputOf,
} from "../src/editing-session";
import { saveInputBeforeTeardown } from "../src/flush-input";
import { readKeptRows, setPageHiding } from "../src/pending-edits";
import type { PendingEdits } from "../src/pending-rows";
import { type PendingSync, type SaveOutcome, startPendingSync } from "../src/pending-sync";
import { moveUnloadFallback, saveOnPagehide, UNLOAD_FALLBACK_PREFIX } from "../src/unload-fallback";
import { withFakeIndexedDB } from "./fake-indexeddb";
import { withMarksEditor } from "./marks-editor";
import { before, typeOnThePage } from "./page-input";
import { placeCaret, withDomGlobals } from "./paste";
import {
  artifactId,
  closeStores,
  paragraphText,
  SERVER,
  storeFor,
  syncStatusFrame,
  typeInto,
  updateFrame,
} from "./pending-fixture";

withFakeIndexedDB();

const cleanups: (() => void)[] = [];
afterEach(() => {
  for (const cleanup of cleanups.splice(0)) cleanup();
  closeStores();
  resetUnsavedInput();
});

/** The text of every entry of `entries`, in order. */
function textsOf(entries: readonly { text: string | undefined }[]): (string | undefined)[] {
  return entries.map((entry) => entry.text);
}

/** What a row of a session over unread input runs with. */
interface UnreadInput {
  /** The document as the editor drew it, before the typing: what a saved row applies to. */
  base: Uint8Array;
  session: EditingSession;
  sync: PendingSync;
  view: { readonly isDestroyed: boolean };
}

/**
 * Opens a session of a fresh document's editor over a real pending sync, types `text` into the
 * page before "Bravo" where the editor has not read it yet, and runs `run` while the editor
 * stands. `wrapStore` stands in for the document's store.
 */
async function withUnreadInput(
  artifact: string,
  text: string,
  run: (input: UnreadInput) => Promise<void> | void,
  wrapStore: (store: PendingEdits) => PendingEdits = (store) => store
): Promise<void> {
  await withMarksEditor("Alpha Bravo", async ({ handle, view, ydoc }) => {
    const base = Y.encodeStateAsUpdate(ydoc);
    const store = wrapStore(await storeFor(artifact, ydoc.clientID));
    const sync = startPendingSync({
      artifactId: artifact,
      doc: ydoc,
      onChange() {},
      remoteOrigin: SERVER,
      send() {},
      store: Promise.resolve(store),
    });
    // The store is open, as it is long before a page tears down.
    await sync.saved();
    const session = createEditingSession(artifact);
    session.open({
      destroy: () => sync.destroy(),
      saved: () => sync.saved(),
      unsavedRows: () =>
        sync.unconfirmed().map((edit) => ({
          ...edit,
          artifactId: artifact,
          clientId: ydoc.clientID,
          deletes: undefined,
          document: undefined,
          login: undefined,
        })),
    });
    session.mount({
      destroy: () => handle.destroy(),
      saveInputBeforeTeardown: (saved) => saveInputBeforeTeardown(view, saved),
    });
    view.focus();
    placeCaret(view, before(view.state.doc, "Bravo"));
    typeOnThePage(view, text);
    try {
      await run({ base, session, sync, view });
    } finally {
      session.close();
    }
  });
}

/** The text of `base` with each of `updates` applied, without the editor's marks. */
function textWith(base: Uint8Array, updates: readonly Uint8Array[]): string {
  const saved = new Y.Doc();
  Y.applyUpdate(saved, base);
  for (const update of updates) Y.applyUpdate(saved, update);
  // The editor marks typed text as its author's, so the text is read without its marks.
  return paragraphText(saved)
    .toDelta()
    .map((op: { insert: unknown }) => op.insert)
    .join("");
}

/**
 * Types `text` where the editor has not read it, and closes the session in the same task, as a
 * page that unmounts does.
 */
async function closeWithUnreadInput(
  artifact: string,
  text: string,
  wrapStore: (store: PendingEdits) => PendingEdits = (store) => store
): Promise<{ base: Uint8Array; closed: Promise<void>; viewDestroyed: boolean }> {
  let result: { base: Uint8Array; closed: Promise<void>; viewDestroyed: boolean } | undefined;
  await withUnreadInput(
    artifact,
    text,
    ({ base, session, sync, view }) => {
      // The first read of a view's DOM change calls `getComputedStyle` bare (`checkCSS`).
      withDomGlobals(["getComputedStyle"], () => session.close());
      result = { base, closed: sync.saved().then(() => {}), viewDestroyed: view.isDestroyed };
    },
    wrapStore
  );
  if (result === undefined) throw new Error("the editor ran");
  return result;
}

// A page that unmounts closes its session in that task and waits for nothing. The view goes, and
// the input its page held that the editor had not read is a saved row of the document all the
// same: the session had the editor take it first.
test("a view its session closes leaves the input it had not read a saved row", async () => {
  const artifact = artifactId();

  const { base, closed, viewDestroyed } = await closeWithUnreadInput(artifact, "typed ");
  await closed;

  expect(viewDestroyed).toBe(true);
  const rows = await readKeptRows(artifact, undefined);
  expect(
    textWith(
      base,
      rows.map((row) => row.update)
    )
  ).toBe("Alpha typed Bravo");
  expect(unsavedInputOf(artifact)).toEqual([]);
});

// Where the store refuses the write of that input - the browser's quota, say - nothing but the
// page holds it: the session keeps it as unsaved input of the document, with its text, after the
// view and the connection are gone.
test("a view its session closes while the store refuses its input leaves that input unsaved input of the document", async () => {
  const artifact = artifactId();
  const quota = new DOMException("The quota has been exceeded.", "QuotaExceededError");
  const logged = spyOn(console, "error").mockImplementation(() => {});
  cleanups.push(() => logged.mockRestore());
  const changed: string[] = [];
  cleanups.push(onUnsavedInput(() => changed.push(artifact)));

  const { closed } = await closeWithUnreadInput(artifact, "lost ", (store) => ({
    ...store,
    record(update) {
      const row = store.record(update);
      return { seq: row.seq, written: row.written.then(() => Promise.reject(quota)) };
    },
  }));
  await closed;
  await until(
    "the refused input is unsaved input of the document",
    () => unsavedInputOf(artifact).length > 0
  );

  expect(textsOf(unsavedInputOf(artifact))).toEqual(["lost "]);
  expect(changed.length).toBeGreaterThan(0);
});

/** A connection whose `saved` answers each outcome a test hands it, in order, once released. */
function heldConnection(): SessionConnection & {
  answer(outcome: SaveOutcome): void;
  asked: number;
  destroyed: boolean;
} {
  const answers: ((outcome: SaveOutcome) => void)[] = [];
  const connection = {
    answer(outcome: SaveOutcome) {
      answers.shift()?.(outcome);
    },
    asked: 0,
    destroy() {
      connection.destroyed = true;
    },
    destroyed: false,
    saved() {
      connection.asked += 1;
      const answer = Promise.withResolvers<SaveOutcome>();
      answers.push(answer.resolve);
      return answer.promise;
    },
    unsavedRows: () => [],
  };
  return connection;
}

/** `heldConnection` that also tells its session of each change of what the store holds, as a
 *  document's connection does (`DocumentConnection.onUnsavedChanged`): `changed()` tells it. */
function reportingConnection(): ReturnType<typeof heldConnection> & { changed(): void } {
  const held = heldConnection();
  const listeners = new Set<() => void>();
  return Object.assign(held, {
    changed() {
      for (const listener of [...listeners]) listener();
    },
    onUnsavedChanged(listener: () => void) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
  });
}

const entry = (text: string) => ({ from: 1, text, to: 1 });

// A socket close waits for the editor's input to be saved before the page tears the editor down:
// the session's save settles only once the store has answered.
test("saveUnreadInput settles once the connection says what the store holds", async () => {
  const artifact = artifactId();
  const connection = heldConnection();
  const session = createEditingSession(artifact);
  session.open(connection);
  cleanups.push(() => session.close());
  let settled = false;

  const saving = session.saveUnreadInput().then(() => {
    settled = true;
  });
  await until(
    "the session asked the connection what the store holds",
    () => connection.asked === 1
  );
  await span(
    50,
    "the save settles on the connection's answer alone, and this row has not answered yet"
  );
  expect(settled, "the save waits for the store's answer").toBe(false);
  connection.answer({ unsaved: [entry("refused")] });
  await saving;

  expect(textsOf(unsavedInputOf(artifact))).toEqual(["refused"]);
  expect(connection.destroyed, "a save closes nothing").toBe(false);
});

// The unsaved input of a document is what the latest answer of each of its connections says: an
// edit the server acknowledged since is gone from it, and the edits a closed connection left stay
// beside the next connection's, as after a socket closed with 4410 and the page opened a fresh copy.
test("unsaved input is each connection's latest answer, and a closed connection's stays", async () => {
  const artifact = artifactId();
  const first = heldConnection();
  const session = createEditingSession(artifact);
  session.open(first);
  cleanups.push(() => session.close());

  const saving = session.saveUnreadInput();
  first.answer({ unsaved: [entry("acknowledged later"), entry("kept")] });
  await saving;
  session.close();
  first.answer({ unsaved: [entry("kept")] });
  await until(
    "the closed connection's last answer is the document's unsaved input",
    () => unsavedInputOf(artifact).length === 1
  );
  expect(first.destroyed).toBe(true);
  expect(textsOf(unsavedInputOf(artifact))).toEqual(["kept"]);

  const second = heldConnection();
  session.open(second);
  const again = session.saveUnreadInput();
  second.answer({ unsaved: [entry("fresh copy")] });
  await again;

  expect(textsOf(unsavedInputOf(artifact))).toEqual(["kept", "fresh copy"]);
  expect(unsavedInputOf(artifactId())).toEqual([]);
});

/** A store whose write of each edit, once it is stored, waits for `answer` and then refuses it, as
 *  a browser over its quota does: `reached` settles as the first write waits. */
function refusingOnceAnswered(answer: Promise<void>): {
  reached: Promise<void>;
  wrap: (store: PendingEdits) => PendingEdits;
} {
  const quota = new DOMException("The quota has been exceeded.", "QuotaExceededError");
  const reached = Promise.withResolvers<void>();
  return {
    reached: reached.promise,
    wrap: (store) => ({
      ...store,
      record(update, at) {
        const row = store.record(update, at);
        const written = row.written.then(() => {
          reached.resolve();
          return answer;
        });
        return { seq: row.seq, written: written.then(() => Promise.reject(quota)) };
      },
    }),
  };
}

// A reload the page starts waits for the save before the unload (`reloadAfterSave`): the session
// has the view take its unread input, and settles only once the store has answered that write,
// with what it answered, a refusal included.
test("saveBeforeUnload settles with what the store answered of the view's unread input, once it answers", async () => {
  const artifact = artifactId();
  const logged = spyOn(console, "error").mockImplementation(() => {});
  cleanups.push(() => logged.mockRestore());
  const answer = Promise.withResolvers<void>();
  const store = refusingOnceAnswered(answer.promise);

  await withUnreadInput(
    artifact,
    "lost ",
    async ({ session }) => {
      let outcome: SaveOutcome | undefined;
      const saving = withDomGlobals(["getComputedStyle"], () => session.saveBeforeUnload()).then(
        (answered) => {
          outcome = answered;
        }
      );
      await store.reached;
      await Promise.resolve();
      expect(outcome, "the save settles before the store answers").toBeUndefined();

      answer.resolve();
      await saving;

      expect(textsOf(outcome?.unsaved ?? [])).toEqual(["lost "]);
      expect(textsOf(unsavedInputOf(artifact))).toEqual(["lost "]);
    },
    store.wrap
  );
});

/** The keys of the page's `localStorage` that hold input a going page kept. */
function keptUnloadKeys(): string[] {
  const storage = window.localStorage;
  const keys: string[] = [];
  for (let index = 0; index < storage.length; index += 1) {
    const key = storage.key(index);
    if (key?.startsWith(UNLOAD_FALLBACK_PREFIX)) keys.push(key);
  }
  return keys;
}

/** Sets a browser check's page switch on the page's window for the rest of the row. */
function setPageSwitch(name: "__dispatchAbortPagehideWrite" | "__dispatchUnloadFallbackOff"): void {
  const page = window;
  page[name] = true;
  cleanups.push(() => {
    Reflect.deleteProperty(page, name);
  });
}

// On `pagehide` the page cannot wait. The session has the view take its unread input and starts
// its write, and keeps the input in `localStorage` in the same task. A browser that never commits
// a write started there leaves IndexedDB without the row; the next load moves the kept input into
// the store, and the document's saved rows hold the typing.
test("on pagehide the view's unread input is kept in localStorage at once, and the next load makes it a saved row", async () => {
  const artifact = artifactId();
  const logged = spyOn(console, "error").mockImplementation(() => {});
  cleanups.push(() => logged.mockRestore());
  cleanups.push(() => setPageHiding(false));

  await withUnreadInput(artifact, "typed ", async ({ base, sync }) => {
    setPageSwitch("__dispatchAbortPagehideWrite");

    withDomGlobals(["getComputedStyle"], () => saveOnPagehide());
    const kept = keptUnloadKeys();

    expect(kept, "the input is kept in the task of the pagehide").toHaveLength(1);
    expect(textsOf((await sync.saved()).unsaved), "the write started in pagehide").toEqual([
      "typed ",
    ]);
    expect(await readKeptRows(artifact, undefined), "IndexedDB holds no row").toEqual([]);

    // The next load of the page.
    setPageHiding(false);
    expect((await moveUnloadFallback(window.localStorage as unknown as Storage)).recorded).toBe(1);
    const rows = await readKeptRows(artifact, undefined);
    expect(
      textWith(
        base,
        rows.map((row) => row.update)
      )
    ).toBe("Alpha typed Bravo");
    expect(keptUnloadKeys()).toEqual([]);
  });
});

// A browser check turns the `localStorage` copy off to learn whether the browser commits the write
// started in `pagehide` alone. Nothing is kept there, and the write still starts in the task of
// the pagehide: the store holds the typing as a saved row.
test("on pagehide with the localStorage copy off the session still starts the write of its unread input", async () => {
  const artifact = artifactId();
  cleanups.push(() => setPageHiding(false));

  await withUnreadInput(artifact, "typed ", async ({ base, sync }) => {
    setPageSwitch("__dispatchUnloadFallbackOff");

    withDomGlobals(["getComputedStyle"], () => saveOnPagehide());

    expect(keptUnloadKeys()).toEqual([]);
    expect((await sync.saved()).unsaved).toEqual([]);
    const rows = await readKeptRows(artifact, undefined);
    expect(
      textWith(
        base,
        rows.map((row) => row.update)
      )
    ).toBe("Alpha typed Bravo");
  });
});

// A socket close, or the switch to the deleted page, closes the connection while the store refuses
// its input: the page shows that input as not saved, and nothing but the page holds it. As the page
// goes, that input is kept in `localStorage` too, though its connection is closed.
test("on pagehide the input a closed connection left as not saved is kept in localStorage", async () => {
  const artifact = artifactId();
  const logged = spyOn(console, "error").mockImplementation(() => {});
  cleanups.push(() => logged.mockRestore());
  cleanups.push(() => setPageHiding(false));
  const store = refusingOnceAnswered(Promise.resolve());

  await withUnreadInput(
    artifact,
    "lost ",
    async ({ session }) => {
      withDomGlobals(["getComputedStyle"], () => session.close());
      await until(
        "the refused input shows as not saved",
        () => unsavedInputOf(artifact).length > 0
      );

      withDomGlobals(["getComputedStyle"], () => saveOnPagehide());

      expect(
        keptUnloadKeys(),
        "the input shown as not saved is kept as the page goes"
      ).toHaveLength(1);
    },
    store.wrap
  );
});

// An edit the store refused shows as not saved until Dispatch acknowledges it: the page then holds
// no copy of its own that anything could lose. The connection tells the session of each change of
// what the store holds, and the session reads the answer again, so the notice goes with the
// acknowledgement and no save has to be asked for it.
test("an entry stops showing once the connection reports the edit was acknowledged", async () => {
  const artifact = artifactId();
  const connection = reportingConnection();
  const session = createEditingSession(artifact);
  session.open(connection);
  cleanups.push(() => session.close());
  const saving = session.saveUnreadInput();
  connection.answer({ unsaved: [entry("refused, then acknowledged")] });
  await saving;
  expect(textsOf(unsavedInputOf(artifact))).toEqual(["refused, then acknowledged"]);

  // Dispatch acknowledges the edit: the store holds no edit of this page that is not saved.
  connection.changed();
  await until("the session reads the connection's answer again", () => connection.asked === 2);
  connection.answer({ unsaved: [] });

  await until(
    "the entry goes with the acknowledgement",
    () => unsavedInputOf(artifact).length === 0
  );
});

// A change that leaves the edit refused or unconfirmed changes nothing shown: the page still holds
// the only copy, and its words stay until the edit is acknowledged or discarded.
test("an entry stays while the connection reports the edit is still not saved", async () => {
  const artifact = artifactId();
  const connection = reportingConnection();
  const session = createEditingSession(artifact);
  session.open(connection);
  cleanups.push(() => session.close());
  const saving = session.saveUnreadInput();
  connection.answer({ unsaved: [entry("still refused")] });
  await saving;

  connection.changed();
  await until("the session reads the connection's answer again", () => connection.asked === 2);
  connection.answer({ unsaved: [entry("still refused")] });
  await span(
    50,
    "the session shows what the connection's answers say, and this row answers nothing else"
  );

  expect(textsOf(unsavedInputOf(artifact))).toEqual(["still refused"]);
});

// The main case of a stale notice: an edit IndexedDB refused shows as not saved, and Dispatch then
// acknowledges it. A refused write adds no row, so no count changes, and the acknowledgement
// clears no row either: the sync reports the change of what no store holds (`report`,
// `clearUpdate`), the connection tells the session, and the notice goes. Driven through a real
// `PendingSync` and a real session, joined as `createDocumentConnection` joins them.
test("an edit IndexedDB refused stops showing as not saved once Dispatch acknowledges it", async () => {
  const artifact = artifactId();
  const doc = new Y.Doc();
  const listeners = new Set<() => void>();
  const sync = startPendingSync({
    artifactId: artifact,
    doc,
    onChange: () => {
      for (const listener of [...listeners]) listener();
    },
    remoteOrigin: SERVER,
    send: () => {},
    store: storeFor(artifact, doc.clientID),
  });
  cleanups.push(() => sync.destroy());
  const session = createEditingSession(artifact);
  session.open({
    destroy() {},
    onUnsavedChanged(listener) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    saved: () => sync.saved(),
    unsavedRows: () => [],
  });
  cleanups.push(() => session.close());
  sync.socketOpened();
  const logged = spyOn(console, "error").mockImplementation(() => {});
  cleanups.push(() => logged.mockRestore());

  let update: Uint8Array | undefined;
  const capture = (emitted: Uint8Array) => {
    update = emitted;
  };
  const refusing = spyOn(IDBObjectStore.prototype, "add").mockImplementation(() => {
    throw new DOMException("The quota is spent.", "QuotaExceededError");
  });
  try {
    doc.on("update", capture);
    typeInto(doc, "typed, refused, then acknowledged");
    doc.off("update", capture);
    await session.saveUnreadInput();
  } finally {
    doc.off("update", capture);
    refusing.mockRestore();
  }
  if (update === undefined) throw new Error("typing emits an update");
  expect(textsOf(unsavedInputOf(artifact))).toEqual(["typed, refused, then acknowledged"]);

  sync.frameWritten(updateFrame(update));
  await sync.frameReceived(syncStatusFrame(true));

  await until(
    "the acknowledgement takes the notice away",
    () => unsavedInputOf(artifact).length === 0
  );
});
