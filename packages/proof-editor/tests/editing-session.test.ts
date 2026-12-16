/**
 * The editing session holds a document's connection and the editor view drawn over it, and the
 * document's input that no store holds. A view goes only through the session: the session first
 * has it take the input its page holds that it has not read, so the input is a saved row, or, where
 * the store refuses it, unsaved input of the document that outlives the view and the connection.
 */
import { afterEach, expect, spyOn, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";

import {
  createEditingSession,
  onUnsavedInput,
  type SessionConnection,
  unsavedInputOf,
} from "../src/editing-session";
import { saveInputBeforeTeardown } from "../src/flush-input";
import { keptEntries } from "../src/kept-text";
import { type PendingEdits, readKeptRows } from "../src/pending-edits";
import { type SaveOutcome, startPendingSync } from "../src/pending-sync";
import { withFakeIndexedDB } from "./fake-indexeddb";
import { withMarksEditor } from "./marks-editor";
import { before, typeOnThePage } from "./page-input";
import { placeCaret, withDomGlobals } from "./paste";
import { artifactId, closeStores, SERVER, storeFor } from "./pending-fixture";

withFakeIndexedDB();

const cleanups: (() => void)[] = [];
afterEach(() => {
  for (const cleanup of cleanups.splice(0)) cleanup();
  closeStores();
});

/** The text runs of every entry of `entries`, in order. */
function runsOf(entries: readonly { runs: string[] }[]): string[] {
  return entries.flatMap((entry) => entry.runs);
}

/**
 * Opens a session of a fresh document's editor over a real pending sync, types `text` into the
 * page before "Bravo" where the editor has not read it yet, and closes the session in the same
 * task, as a page that unmounts does. `wrapStore` stands in for the document's store.
 */
async function closeWithUnreadInput(
  artifact: string,
  text: string,
  wrapStore: (store: PendingEdits) => PendingEdits = (store) => store
): Promise<{ viewDestroyed: boolean; closed: Promise<void> }> {
  let result: { viewDestroyed: boolean; closed: Promise<void> } | undefined;
  await withMarksEditor("Alpha Bravo", async ({ handle, view, ydoc }) => {
    const store = wrapStore(await storeFor(artifact, ydoc.clientID));
    const sync = startPendingSync({
      doc: ydoc,
      onChange() {},
      remoteOrigin: SERVER,
      store: Promise.resolve(store),
    });
    // The store is open, as it is long before a page tears down.
    await sync.saved();
    const session = createEditingSession(artifact);
    session.open({ destroy: () => sync.destroy(), saved: () => sync.saved() });
    session.mount({
      destroy: () => handle.destroy(),
      saveInputBeforeTeardown: (saved) => saveInputBeforeTeardown(view, saved),
    });
    view.focus();
    placeCaret(view, before(view.state.doc, "Bravo"));
    typeOnThePage(view, text);

    // The first read of a view's DOM change calls `getComputedStyle` bare (`checkCSS`).
    withDomGlobals(["getComputedStyle"], () => session.close());

    result = { closed: sync.saved().then(() => {}), viewDestroyed: view.isDestroyed };
  });
  if (result === undefined) throw new Error("the editor ran");
  return result;
}

// A page that unmounts closes its session in that task and waits for nothing. The view goes, and
// the input its page held that the editor had not read is a saved row of the document all the
// same: the session had the editor take it first.
test("a view its session closes leaves the input it had not read a saved row", async () => {
  const artifact = artifactId();

  const { closed, viewDestroyed } = await closeWithUnreadInput(artifact, "typed ");
  await closed;

  expect(viewDestroyed).toBe(true);
  expect(runsOf(keptEntries(await readKeptRows(artifact, undefined)))).toEqual(["typed "]);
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

  expect(runsOf(unsavedInputOf(artifact))).toEqual(["lost "]);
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
  };
  return connection;
}

const entry = (text: string) => ({ from: 1, runs: [text], to: 1 });

// A socket close waits for the editor's input to be saved before the page tears the editor down:
// the session's save settles only once the store has answered.
test("saveUnreadInput settles once the connection says what the store holds", async () => {
  const artifact = artifactId();
  const connection = heldConnection();
  const session = createEditingSession(artifact);
  session.open(connection);
  let settled = false;

  const saving = session.saveUnreadInput().then(() => {
    settled = true;
  });
  await Promise.resolve();
  expect(connection.asked).toBe(1);
  expect(settled).toBe(false);
  connection.answer({ unsaved: [entry("refused")] });
  await saving;

  expect(runsOf(unsavedInputOf(artifact))).toEqual(["refused"]);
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
  expect(runsOf(unsavedInputOf(artifact))).toEqual(["kept"]);

  const second = heldConnection();
  session.open(second);
  const again = session.saveUnreadInput();
  second.answer({ unsaved: [entry("fresh copy")] });
  await again;

  expect(runsOf(unsavedInputOf(artifact))).toEqual(["kept", "fresh copy"]);
  expect(unsavedInputOf(artifactId())).toEqual([]);
});
