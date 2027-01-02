import { afterEach, expect, spyOn, test } from "bun:test";
import { settled, span, until } from "@legion/test-fixtures/wait";
import type { EditorView } from "@milkdown/kit/prose/view";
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
import { before, composeOnThePage, typeOnThePage } from "./page-input";
import { clipboardPasteEvent, placeCaret, withDomGlobals } from "./paste";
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

function textsOf(entries: readonly { text: string | undefined }[]): (string | undefined)[] {
  return entries.map((entry) => entry.text);
}

interface UnreadInput {
  base: Uint8Array;
  session: EditingSession;
  sync: PendingSync;
  view: { readonly isDestroyed: boolean };
}

function typing(text: string): (view: EditorView) => void {
  return (view) => typeOnThePage(view, text);
}

async function withUnreadInput(
  artifact: string,
  enter: (view: EditorView) => void,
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
      closeLinkBox: () => {},
      destroy: () => handle.destroy(),
      saveInputBeforeTeardown: (saved) => saveInputBeforeTeardown(view, saved),
    });
    view.focus();
    placeCaret(view, before(view.state.doc, "Bravo"));
    enter(view);
    try {
      await run({ base, session, sync, view });
    } finally {
      session.close();
    }
  });
}

function textWith(base: Uint8Array, updates: readonly Uint8Array[]): string {
  const saved = new Y.Doc();
  Y.applyUpdate(saved, base);
  for (const update of updates) Y.applyUpdate(saved, update);
  return paragraphText(saved)
    .toDelta()
    .map((op: { insert: unknown }) => op.insert)
    .join("");
}

async function closeWithUnreadInput(
  artifact: string,
  enter: (view: EditorView) => void,
  wrapStore: (store: PendingEdits) => PendingEdits = (store) => store
): Promise<{ base: Uint8Array; closed: Promise<void>; viewDestroyed: boolean }> {
  let result: { base: Uint8Array; closed: Promise<void>; viewDestroyed: boolean } | undefined;
  await withUnreadInput(
    artifact,
    enter,
    ({ base, session, sync, view }) => {
      withDomGlobals(["getComputedStyle"], () => session.close());
      result = { base, closed: sync.saved().then(() => {}), viewDestroyed: view.isDestroyed };
    },
    wrapStore
  );
  if (result === undefined) throw new Error("the editor ran");
  return result;
}

test("a view its session closes leaves the input it had not read a saved row", async () => {
  const artifact = artifactId();

  const { base, closed, viewDestroyed } = await closeWithUnreadInput(artifact, typing("typed "));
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

test("a view its session closes during a composition leaves the paste put off for it a saved row", async () => {
  const artifact = artifactId();

  const { base, closed, viewDestroyed } = await closeWithUnreadInput(artifact, (view) => {
    composeOnThePage(view, "compositionstart");
    typeOnThePage(view, "Zed ");
    view.dom.addEventListener("blur", () => composeOnThePage(view, "compositionend", "Zed "));
    const paste = clipboardPasteEvent({ text: "pasted" });
    view.dispatchEvent(paste);
    expect(paste.defaultPrevented, "the editor puts the paste off").toBe(true);
    expect(view.state.doc.textContent, "the paste waits for the composition").not.toContain(
      "pasted"
    );
  });
  await closed;

  expect(viewDestroyed).toBe(true);
  const rows = await readKeptRows(artifact, undefined);
  expect(
    textWith(
      base,
      rows.map((row) => row.update)
    )
  ).toBe("Alpha Zed pastedBravo");
  expect(unsavedInputOf(artifact)).toEqual([]);
});

test("a view its session closes while the store refuses its input leaves that input unsaved input of the document", async () => {
  const artifact = artifactId();
  const quota = new DOMException("The quota has been exceeded.", "QuotaExceededError");
  const logged = spyOn(console, "error").mockImplementation(() => {});
  cleanups.push(() => logged.mockRestore());
  const changed: string[] = [];
  cleanups.push(onUnsavedInput(() => changed.push(artifact)));

  const { closed } = await closeWithUnreadInput(artifact, typing("lost "), (store) => ({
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

test("saveBeforeUnload settles with what the store answered of the view's unread input, once it answers", async () => {
  const artifact = artifactId();
  const logged = spyOn(console, "error").mockImplementation(() => {});
  cleanups.push(() => logged.mockRestore());
  const answer = Promise.withResolvers<void>();
  const store = refusingOnceAnswered(answer.promise);

  await withUnreadInput(
    artifact,
    typing("lost "),
    async ({ session }) => {
      let outcome: SaveOutcome | undefined;
      const saving = withDomGlobals(["getComputedStyle"], () => session.saveBeforeUnload()).then(
        (answered) => {
          outcome = answered;
        }
      );
      await settled("the unread input's write reaching its hold", store.reached);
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

function keptUnloadKeys(): string[] {
  const storage = window.localStorage;
  const keys: string[] = [];
  for (let index = 0; index < storage.length; index += 1) {
    const key = storage.key(index);
    if (key?.startsWith(UNLOAD_FALLBACK_PREFIX)) keys.push(key);
  }
  return keys;
}

function setPageSwitch(name: "__dispatchAbortPagehideWrite" | "__dispatchUnloadFallbackOff"): void {
  const page = window;
  page[name] = true;
  cleanups.push(() => {
    Reflect.deleteProperty(page, name);
  });
}

test("on pagehide the view's unread input is kept in localStorage at once, and the next load makes it a saved row", async () => {
  const artifact = artifactId();
  const logged = spyOn(console, "error").mockImplementation(() => {});
  cleanups.push(() => logged.mockRestore());
  cleanups.push(() => setPageHiding(false));

  await withUnreadInput(artifact, typing("typed "), async ({ base, sync }) => {
    setPageSwitch("__dispatchAbortPagehideWrite");

    withDomGlobals(["getComputedStyle"], () => saveOnPagehide());
    const kept = keptUnloadKeys();

    expect(kept, "the input is kept in the task of the pagehide").toHaveLength(1);
    expect(textsOf((await sync.saved()).unsaved), "the write started in pagehide").toEqual([
      "typed ",
    ]);
    expect(await readKeptRows(artifact, undefined), "IndexedDB holds no row").toEqual([]);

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

test("on pagehide with the localStorage copy off the session still starts the write of its unread input", async () => {
  const artifact = artifactId();
  cleanups.push(() => setPageHiding(false));

  await withUnreadInput(artifact, typing("typed "), async ({ base, sync }) => {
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

test("on pagehide the input a closed connection left as not saved is kept in localStorage", async () => {
  const artifact = artifactId();
  const logged = spyOn(console, "error").mockImplementation(() => {});
  cleanups.push(() => logged.mockRestore());
  cleanups.push(() => setPageHiding(false));
  const store = refusingOnceAnswered(Promise.resolve());

  await withUnreadInput(
    artifact,
    typing("lost "),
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

test("a held session closes its Link box at once, and itself once its last hold is let go", () => {
  const connection = heldConnection();
  const session = createEditingSession(artifactId());
  session.open(connection);
  const ended: string[] = [];
  session.mount({
    closeLinkBox: () => ended.push("the Link box"),
    destroy: () => ended.push("the view"),
    saveInputBeforeTeardown: (saved) => saved(),
  });
  const letGo = [session.hold(), session.hold()];

  session.close();
  expect(ended).toEqual(["the Link box"]);
  letGo[0]();
  letGo[0]();
  expect(ended).toEqual(["the Link box"]);
  expect(connection.destroyed).toBe(false);
  letGo[1]();
  expect(ended).toEqual(["the Link box", "the view"]);
  expect(connection.destroyed).toBe(true);
});

test("a new connection ends a close that waits, and the hold let go later leaves it open", () => {
  const refused = heldConnection();
  const next = heldConnection();
  const session = createEditingSession(artifactId());
  session.open(refused);
  const letGo = session.hold();
  session.close();
  expect(refused.destroyed).toBe(false);

  session.open(next);
  expect(refused.destroyed).toBe(true);
  letGo();
  expect(next.destroyed).toBe(false);
  session.close();
  expect(next.destroyed).toBe(true);
});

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

  connection.changed();
  await until("the session reads the connection's answer again", () => connection.asked === 2);
  connection.answer({ unsaved: [] });

  await until(
    "the entry goes with the acknowledgement",
    () => unsavedInputOf(artifact).length === 0
  );
});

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
