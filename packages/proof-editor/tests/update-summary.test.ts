/**
 * What a kept row's Yjs update changes (`../src/update-summary.ts`): the text it inserts, whether
 * it deletes text, and whether it changes formatting. Updates are captured from real Yjs documents,
 * as a page records them, and the editor's rows from the editor Dispatch builds
 * (`withMarksEditor`), whose authorship marks, block ids and rewrites of a block are the updates a
 * page keeps; so no expected byte comes from the code under test.
 */

import { expect, test } from "bun:test";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as Y from "yjs";

import { summarizeUpdate, summarizeUpdates } from "../src/update-summary";
import { type MarksEditor, typeText, withMarksEditor } from "./marks-editor";
import {
  paragraphText,
  serverWith,
  serverWithHeading,
  stampHeadingId,
  typeInto,
} from "./pending-fixture";

/** A browser that applied `server`, as a page's document does once it has synced. */
function browserOf(server: Y.Doc, clientId = 7): Y.Doc {
  const browser = new Y.Doc();
  browser.clientID = clientId;
  Y.applyUpdate(browser, Y.encodeStateAsUpdate(server));
  return browser;
}

/** The one update `browser` emits for `change`. */
function updateOf(browser: Y.Doc, change: (browser: Y.Doc) => void): Uint8Array {
  let update: Uint8Array | undefined;
  const capture = (emitted: Uint8Array) => {
    update = emitted;
  };
  browser.on("update", capture);
  browser.transact(() => change(browser));
  browser.off("update", capture);
  if (update === undefined) {
    throw new Error("a change emits an update");
  }
  return update;
}

/** The updates the editor writes for `act` over `seed`, and a copy of its document as it stood
 *  before them: the document a later page holds where none of them was stored. */
async function editorUpdates(
  seed: string | Y.Doc,
  act: (editor: MarksEditor) => void
): Promise<{ before: Y.Doc; updates: Uint8Array[] }> {
  let captured: { before: Y.Doc; updates: Uint8Array[] } | undefined;
  await withMarksEditor(seed, (editor) => {
    const before = new Y.Doc();
    Y.applyUpdate(before, Y.encodeStateAsUpdate(editor.ydoc));
    const updates: Uint8Array[] = [];
    const capture = (update: Uint8Array) => updates.push(update);
    editor.ydoc.on("update", capture);
    act(editor);
    editor.ydoc.off("update", capture);
    captured = { before, updates };
  });
  if (captured === undefined || captured.updates.length === 0) {
    throw new Error("the edit wrote no update");
  }
  return captured;
}

/** The position `offset` characters into the text of top-level block `index`. */
function inBlock(view: EditorView, index: number, offset: number): number {
  return view.state.doc.resolve(0).posAtIndex(index) + 1 + offset;
}

function select(view: EditorView, from: number, to = from): void {
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));
}

/** Markdown of `text` typed by `author`, as a page's authorship mark writes it. */
const authored = (author: string, text: string) =>
  `<span data-proof="authored" data-by="human:${author}">${text}</span>`;

const nothing = {
  alreadyHeld: false,
  changesFormatting: false,
  deletesText: false,
  exact: true,
  insertedText: "",
  insertsText: false,
};

// Yjs deletes the formats around text it deletes, the authorship mark's among them, and a block's
// attributes with the block: neither is the person's formatting.
test.each([
  [
    "a whole run of another author's text",
    `Before ${authored("bob", "Bob words")} after\n`,
    "Before ".length,
    "Before Bob words".length,
  ],
  [
    "text across two authors' runs",
    `${authored("bob", "Bob words")}${authored("carol", " carol words")}\n`,
    "Bob ".length,
    "Bob words carol".length,
  ],
  ["a bold word", "Before **bold** after\n", "Before ".length, "Before bold".length],
] as const)(
  "deleting %s in the editor deletes text and changes no formatting",
  async (_name, seed, from, to) => {
    const { before, updates } = await editorUpdates(seed, ({ press, view }) => {
      select(view, inBlock(view, 0, from), inBlock(view, 0, to));
      press("Backspace");
    });

    expect(summarizeUpdates(updates, before)).toEqual({ ...nothing, deletesText: true });
  }
);

// y-prosemirror writes a join, a split and a change of a block's type as a delete of the block's
// text and an insert of the same text beside it: read against the document, that text moved.
test("joining two paragraphs in the editor changes no text and no formatting", async () => {
  const { before, updates } = await editorUpdates("One\n\nTwo\n", ({ press, view }) => {
    select(view, inBlock(view, 1, 0));
    press("Backspace");
  });

  expect(summarizeUpdates(updates, before)).toEqual(nothing);
});

test("splitting a paragraph in the editor and typing inserts only the typed text", async () => {
  const { before, updates } = await editorUpdates("First paragraph text\n", ({ press, view }) => {
    select(view, inBlock(view, 0, "First ".length));
    press("Enter");
    typeText(view, "x");
  });

  expect(summarizeUpdates(updates, before)).toEqual({
    ...nothing,
    insertedText: "x",
    insertsText: true,
  });
});

test("making a paragraph a heading in the editor changes formatting alone", async () => {
  const { before, updates } = await editorUpdates("One\n", ({ view }) => {
    const heading = view.state.schema.nodes.heading;
    if (heading === undefined) throw new Error("the schema has headings");
    view.dispatch(view.state.tr.setBlockType(1, 1, heading, { level: 2 }));
  });

  expect(summarizeUpdates(updates, before)).toEqual({ ...nothing, changesFormatting: true });
});

// A delete in one block and new text typed in another are two edits, however much text they
// share: only the three shapes above, each beside the deleted text's own block, are moves.
test.each([
  [
    "a character in the first paragraph, then typing a new paragraph after the last",
    "First paragraph\n\nSecond paragraph\n",
    ["Firs".length, "First".length],
    "that is it",
  ],
  [
    "a word in the first paragraph, then typing it in a new paragraph after the last",
    "Keep the word here\n\nSecond paragraph\n",
    ["Keep ".length, "Keep the ".length],
    "the end",
  ],
] as const)(
  "deleting %s deletes text and inserts the whole typed text",
  async (_name, seed, [from, to], typed) => {
    const { before, updates } = await editorUpdates(seed, ({ press, view }) => {
      select(view, inBlock(view, 0, from), inBlock(view, 0, to));
      press("Backspace");
      select(view, inBlock(view, 1, "Second paragraph".length));
      press("Enter");
      for (const character of typed) typeText(view, character);
    });

    expect(summarizeUpdates(updates, before)).toEqual({
      ...nothing,
      deletesText: true,
      insertedText: typed,
      insertsText: true,
    });
  }
);

test("bolding existing text in the editor changes formatting alone", async () => {
  const { before, updates } = await editorUpdates("One two\n", ({ view }) => {
    const strong = view.state.schema.marks.strong;
    if (strong === undefined) throw new Error("the schema has strong");
    view.dispatch(view.state.tr.addMark(1, 4, strong.create()));
  });

  expect(summarizeUpdates(updates, before)).toEqual({ ...nothing, changesFormatting: true });
});

// The editor stamps a block id on a block the server wrote with none, as the person types in it.
test("typing in a block with no block id inserts the typed text alone, with or without the document", async () => {
  const server = new Y.Doc();
  server.clientID = 100;
  const paragraph = new Y.XmlElement("paragraph");
  paragraph.insert(0, [new Y.XmlText("Plain")]);
  server.getXmlFragment("prosemirror").insert(0, [paragraph]);
  const { before, updates } = await editorUpdates(browserOf(server), ({ view }) => {
    select(view, inBlock(view, 0, "Plain".length));
    typeText(view, "!");
  });
  const typed = { ...nothing, insertedText: "!", insertsText: true };

  expect(summarizeUpdates(updates, before)).toEqual(typed);
  expect(summarizeUpdates(updates)).toEqual(typed);
});

// The server stored the row's edit and its receipt never reached the page; a restore brings it
// back. The document holds the text, so the entry inserts none of it again.
test("an edit the document already holds changes nothing, and says so", async () => {
  const { before, updates } = await editorUpdates("One\n", ({ view }) => {
    select(view, inBlock(view, 0, "One".length));
    typeText(view, " stored");
  });
  for (const update of updates) Y.applyUpdate(before, update);

  expect(summarizeUpdates(updates, before)).toEqual({ ...nothing, alreadyHeld: true });
});

// A row that parks: it deletes text of a history the document was rebuilt from, which the document
// never held. That is no edit the document holds.
test("a delete of text the document never held is not one the document already holds", async () => {
  const { updates } = await editorUpdates("shared text\n", ({ press, view }) => {
    select(view, inBlock(view, 0, "shared".length), inBlock(view, 0, "shared text".length));
    press("Backspace");
  });
  const rebuilt = serverWith("shared text", 200);

  expect(summarizeUpdates(updates, rebuilt)).toEqual({
    ...nothing,
    deletesText: true,
    exact: false,
  });
});

/** The first block of `doc`, an element. */
function firstBlock(doc: Y.Doc): Y.XmlElement {
  const block = doc.getXmlFragment("prosemirror").get(0);
  if (!(block instanceof Y.XmlElement)) throw new Error("the first block is an element");
  return block;
}

test("an update that types text inserts that text and deletes nothing", () => {
  const browser = browserOf(serverWith("shared", 100));

  expect(summarizeUpdate(updateOf(browser, (doc) => typeInto(doc, " typed")))).toEqual({
    ...nothing,
    insertedText: " typed",
    insertsText: true,
  });
});

// A delete names the items it removes, not what they held: without the document, a delete of an
// item the update does not carry reads as deleted text, and the summary says it is not exact.
test("an update that only deletes text deletes text and inserts none, not exactly without the document", () => {
  const server = serverWith("shared text", 100);
  const browser = browserOf(server);
  const deleting = updateOf(browser, (doc) => paragraphText(doc).delete("shared".length, 5));

  expect(summarizeUpdate(deleting)).toEqual({ ...nothing, deletesText: true, exact: false });
  expect(summarizeUpdates([deleting], server)).toEqual({ ...nothing, deletesText: true });
});

// The editor types with its authorship mark: a pair of formats around each run it types.
test("text typed with a mark inserts that text and changes no formatting", () => {
  const browser = browserOf(serverWith("shared", 100));
  const typed = updateOf(browser, (doc) =>
    paragraphText(doc).insert("shared".length, " typed", { proofAuthored: { by: "human:ada" } })
  );

  expect(summarizeUpdate(typed)).toEqual({ ...nothing, insertedText: " typed", insertsText: true });
});

test("a new block, with the attributes the editor stamps on it, inserts its text and changes no formatting", () => {
  const browser = browserOf(serverWith("shared", 100));
  const added = updateOf(browser, (doc) => {
    const paragraph = new Y.XmlElement("paragraph");
    paragraph.setAttribute("blockId", "a-new-block");
    paragraph.insert(0, [new Y.XmlText("A new paragraph.")]);
    doc.getXmlFragment("prosemirror").insert(1, [paragraph]);
  });

  expect(summarizeUpdate(added)).toEqual({
    ...nothing,
    insertedText: "A new paragraph.",
    insertsText: true,
  });
});

test("an update that only formats text changes formatting, and inserts and deletes no text", () => {
  const browser = browserOf(serverWith("shared text", 100));

  expect(
    summarizeUpdate(updateOf(browser, (doc) => paragraphText(doc).format(0, 6, { bold: true })))
  ).toEqual({ ...nothing, changesFormatting: true });
});

test("an update that sets an attribute an existing block had none of changes formatting", () => {
  const browser = browserOf(serverWith("shared", 100));

  expect(
    summarizeUpdate(updateOf(browser, (doc) => firstBlock(doc).setAttribute("level", "2")))
  ).toEqual({ ...nothing, changesFormatting: true });
});

// A new value of an attribute names the value it replaces and not its key, so only the document
// says which attribute of which block it is.
test("replacing an attribute's value changes formatting read against the document, and is named nowhere without it", () => {
  const server = serverWith("shared", 100);
  firstBlock(server).setAttribute("level", "1");
  const browser = browserOf(server);
  const setLevel = updateOf(browser, (doc) => firstBlock(doc).setAttribute("level", "2"));

  expect(summarizeUpdates([setLevel], server)).toEqual({ ...nothing, changesFormatting: true });
  expect(summarizeUpdate(setLevel)).toEqual({ ...nothing, exact: false });
});

// The editor stamps a heading's id from its text as it loads the document (`derivesAttribute`).
test("a heading id the editor stamps again changes nothing, read against the document", () => {
  const server = serverWithHeading(100);
  const browser = browserOf(server);
  const stamped = updateOf(browser, stampHeadingId);

  expect(summarizeUpdates([stamped], server)).toEqual(nothing);
  expect(summarizeUpdate(stamped)).toEqual({ ...nothing, exact: false });
});

test("text an update types and deletes again is neither inserted nor deleted", () => {
  const browser = browserOf(serverWith("shared", 100));

  expect(
    summarizeUpdate(
      updateOf(browser, (doc) => {
        typeInto(doc, " typo");
        paragraphText(doc).delete("shared".length, " typo".length);
      })
    )
  ).toEqual(nothing);
});

// A delete names the items it removes, not what they held: where the page holds the document
// they are in, a removed format reads as a change of formatting, not as deleted text.
test("removing a format the document holds changes formatting and deletes no text, read against that document", () => {
  const server = serverWith("shared text", 100);
  paragraphText(server).format(0, 6, { bold: true });
  const browser = browserOf(server);
  const unbold = updateOf(browser, (doc) => paragraphText(doc).format(0, 6, { bold: null }));

  expect(summarizeUpdates([unbold], server)).toEqual({ ...nothing, changesFormatting: true });
  expect(
    summarizeUpdates([updateOf(browser, (doc) => paragraphText(doc).delete(0, 2))], server)
  ).toEqual({ ...nothing, deletesText: true });
});

test("updates applied in turn are summed: text one types and a later one deletes is neither", () => {
  const browser = browserOf(serverWith("shared", 100));
  const typed = updateOf(browser, (doc) => typeInto(doc, " keep typo"));
  const deleted = updateOf(browser, (doc) =>
    paragraphText(doc).delete("shared keep".length, " typo".length)
  );

  expect(summarizeUpdates([typed, deleted])).toEqual({
    ...nothing,
    insertedText: " keep",
    insertsText: true,
  });
});
