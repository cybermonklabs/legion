/**
 * What a kept entry changes, read from the document itself (`../src/document-diff.ts`): the current
 * document and the document after the entry, each rendered to blocks of text with their marks and
 * attributes and compared. Each edit is made in the editor Dispatch builds (`withMarksEditor`),
 * whose authorship marks, block ids, attribute stamps and rewrites of a block are the updates a
 * page keeps; so no expected byte comes from the code under test.
 */

import { expect, test } from "bun:test";
import { liftListItem, sinkListItem } from "@milkdown/kit/prose/schema-list";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as Y from "yjs";

import { type DocumentChange, diffDocuments, renderDocument } from "../src/document-diff";
import { type MarksEditor, typeText, withMarksEditor } from "./marks-editor";
import { pasteHtml, withHTMLElementGlobal } from "./paste";
import { paragraphText, serverWith } from "./pending-fixture";

/** What the editor's edit `act` over `seed` changes: the document before it against the document
 *  with the updates it wrote applied, as a page holds the current document and applies an entry. */
async function editorChange(
  seed: string | Y.Doc,
  act: (editor: MarksEditor) => void,
  heldBefore = false
): Promise<DocumentChange | undefined> {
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
  const { before, updates } = captured;
  // A stored edit whose receipt never came back: the document already holds it.
  if (heldBefore) for (const update of updates) Y.applyUpdate(before, update);
  return changeOf(before, applied(before, updates));
}

/** What `after` changes against `before`, each rendered as the panel renders it. */
function changeOf(before: Y.Doc, after: Y.Doc): DocumentChange | undefined {
  return diffDocuments(renderDocument(before), renderDocument(after));
}

/** A copy of `doc` with `updates` applied in turn. */
function applied(doc: Y.Doc, updates: readonly Uint8Array[]): Y.Doc {
  const after = new Y.Doc();
  Y.applyUpdate(after, Y.encodeStateAsUpdate(doc));
  for (const update of updates) Y.applyUpdate(after, update);
  return after;
}

/** The position `offset` characters into the text of top-level block `index`. */
function inBlock(view: EditorView, index: number, offset: number): number {
  return view.state.doc.resolve(0).posAtIndex(index) + 1 + offset;
}

/** The position just after the first `needle` in the document's text, or at its start. */
function posOf(view: EditorView, needle: string, atStart = false): number {
  let found = -1;
  view.state.doc.descendants((node, pos) => {
    if (found >= 0 || !node.isText) return found < 0;
    const at = (node.text ?? "").indexOf(needle);
    if (at >= 0) found = pos + at + (atStart ? 0 : needle.length);
    return false;
  });
  if (found < 0) throw new Error(`no ${needle}`);
  return found;
}

function select(view: EditorView, from: number, to = from): void {
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));
}

/** Markdown of `text` typed by `author`, as a page's authorship mark writes it. */
const authored = (author: string, text: string) =>
  `<span data-proof="authored" data-by="human:${author}">${text}</span>`;

const none: DocumentChange = {
  changesFormatting: false,
  deletesText: false,
  insertedText: "",
  insertsText: false,
  unchanged: false,
};

const inserts = (text: string): DocumentChange => ({
  ...none,
  insertedText: text,
  insertsText: true,
});

// Yjs deletes the formats around text it deletes, the authorship mark's among them: the document
// after holds no formatting the person changed.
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
] as const)("deleting %s deletes text and changes no formatting", async (_name, seed, from, to) => {
  const change = await editorChange(seed, ({ press, view }) => {
    select(view, inBlock(view, 0, from), inBlock(view, 0, to));
    press("Backspace");
  });

  expect(change).toEqual({ ...none, deletesText: true });
});

test("joining two paragraphs changes no text and no formatting", async () => {
  const change = await editorChange("One\n\nTwo\n", ({ press, view }) => {
    select(view, inBlock(view, 1, 0));
    press("Backspace");
  });

  expect(change).toEqual(none);
});

// y-prosemirror writes Enter inside a block in a different shape in each container: a new
// paragraph, a new list item, a new nested list item. The document after holds the typed "x" alone.
test.each([
  ["a paragraph", "First paragraph text\n", "First "],
  ["a blockquote", "> one two\n", "one "],
  ["a list item", "- one two\n", "one "],
  ["a nested list item", "- a\n  - b c\n", "b "],
] as const)(
  "Enter inside %s, then typing, inserts the typed text alone",
  async (_name, seed, at) => {
    const change = await editorChange(seed, ({ press, view }) => {
      select(view, posOf(view, at));
      press("Enter");
      typeText(view, "x");
    });

    expect(change).toEqual(inserts("x"));
  }
);

test("making a paragraph a heading changes formatting alone", async () => {
  const change = await editorChange("One\n", ({ view }) => {
    const heading = view.state.schema.nodes.heading;
    if (heading === undefined) throw new Error("the schema has headings");
    view.dispatch(view.state.tr.setBlockType(1, 1, heading, { level: 2 }));
  });

  expect(change).toEqual({ ...none, changesFormatting: true });
});

test("bolding existing text changes formatting alone", async () => {
  const change = await editorChange("One two\n", ({ view }) => {
    const strong = view.state.schema.marks.strong;
    if (strong === undefined) throw new Error("the schema has strong");
    view.dispatch(view.state.tr.addMark(1, 4, strong.create()));
  });

  expect(change).toEqual({ ...none, changesFormatting: true });
});

// Backspace at the start of the second item puts its paragraph into the first item: the text and
// each block's type stay, and the second bullet goes.
test("merging two list items changes formatting", async () => {
  const change = await editorChange("- one\n- two\n", ({ press, view }) => {
    select(view, posOf(view, "two", true));
    press("Backspace");
  });

  expect(change).toEqual({ ...none, changesFormatting: true });
});

// Two blocks hold the same text and differ in marks or type: the deleted one is the one that went,
// not the one beside it with other formatting.
test.each([
  ["a plain paragraph before a bold one of the same text", "Notes\n\n**Notes**\n\nEnd\n"],
  ["a heading before a paragraph of the same text", "# Notes\n\nNotes\n\nEnd\n"],
] as const)("deleting %s deletes text alone", async (_name, seed) => {
  const change = await editorChange(seed, ({ view }) => {
    view.dispatch(view.state.tr.delete(0, view.state.doc.child(0).nodeSize));
  });

  expect(change).toEqual({ ...none, deletesText: true });
});

test.each([
  ["indenting a list item", "- a\n- b\n", sinkListItem],
  ["lifting a nested list item", "- a\n  - b\n", liftListItem],
] as const)("%s changes formatting alone", async (_name, seed, command) => {
  const change = await editorChange(seed, ({ view }) => {
    select(view, posOf(view, "b"));
    const item = view.state.schema.nodes.list_item;
    if (item === undefined) throw new Error("the schema has list items");
    if (!command(item)(view.state, view.dispatch)) throw new Error("the command did not apply");
  });

  expect(change).toEqual({ ...none, changesFormatting: true });
});

// A delete in one block and new text typed elsewhere are two edits, however much text they share.
test.each([
  [
    "a character in the first paragraph, then typing a new paragraph after the last",
    "First paragraph\n\nSecond paragraph\n",
    ["Firs", "First"],
    "Second paragraph",
    "that is it",
  ],
  [
    "a word in the first paragraph, then typing it in a new paragraph after the last",
    "Keep the word here\n\nSecond paragraph\n",
    ["Keep ", "Keep the "],
    "Second paragraph",
    "the end",
  ],
] as const)(
  "deleting %s deletes text and inserts the whole typed text",
  async (_name, seed, [from, to], last, typed) => {
    const change = await editorChange(seed, ({ press, view }) => {
      select(view, posOf(view, from), posOf(view, to));
      press("Backspace");
      select(view, posOf(view, last));
      press("Enter");
      for (const character of typed) typeText(view, character);
    });

    expect(change).toEqual({ ...inserts(typed), deletesText: true });
  }
);

// The deleted list is the first block, its one item's paragraph has no sibling, and the new
// paragraph is the document's last.
test.each([
  ["- gone\n\nMiddle\n\nEnd\n", "gone again"],
  ["- a\n\nMiddle\n\nEnd\n", "that was all"],
] as const)(
  "deleting the list of %j and typing a new last paragraph deletes text and inserts the whole typed text",
  async (seed, typed) => {
    const change = await editorChange(seed, ({ press, view }) => {
      view.dispatch(view.state.tr.delete(0, view.state.doc.child(0).nodeSize));
      select(view, posOf(view, "End"));
      press("Enter");
      for (const character of typed) typeText(view, character);
    });

    expect(change).toEqual({ ...inserts(typed), deletesText: true });
  }
);

test("pasting two paragraphs inside a paragraph inserts the pasted text alone", async () => {
  const change = await editorChange("one two\n", ({ view }) => {
    select(view, posOf(view, "one "));
    withHTMLElementGlobal(() => pasteHtml(view, "<p>Alpha</p><p>Beta</p>", "Alpha\n\nBeta"));
  });

  expect(change).toEqual(inserts("Alpha\nBeta"));
});

// The editor writes `alignment="none"` on the cell and on its column's header cell, which the
// table stored with no alignment: the schema's default, which no person set.
test("typing in a table cell inserts the typed text alone", async () => {
  const change = await editorChange("| a | b |\n| - | - |\n| c d | e |\n", ({ view }) => {
    select(view, posOf(view, "c "));
    typeText(view, "x");
  });

  expect(change).toEqual(inserts("x"));
});

// The editor stamps a block id on a block the server wrote with none, as the person types in it.
test("typing in a block with no block id inserts the typed text alone", async () => {
  const server = new Y.Doc();
  server.clientID = 100;
  const paragraph = new Y.XmlElement("paragraph");
  paragraph.insert(0, [new Y.XmlText("Plain")]);
  server.getXmlFragment("prosemirror").insert(0, [paragraph]);
  const browser = new Y.Doc();
  Y.applyUpdate(browser, Y.encodeStateAsUpdate(server));

  const change = await editorChange(browser, ({ view }) => {
    select(view, inBlock(view, 0, "Plain".length));
    typeText(view, "!");
  });

  expect(change).toEqual(inserts("!"));
});

// The server stored the entry's edit and its receipt never reached the page; a restore brings it
// back. The document after the entry is the document as it is.
test("an edit the document already holds leaves it unchanged", async () => {
  const change = await editorChange(
    "One\n",
    ({ view }) => {
      select(view, inBlock(view, 0, "One".length));
      typeText(view, " stored");
    },
    true
  );

  expect(change).toEqual({ ...none, unchanged: true });
});

/** A server document whose one paragraph holds `text`, and the update a browser writes for
 *  `change` to it. */
function editOf(text: string, change: (browser: Y.Doc) => void): { before: Y.Doc; after: Y.Doc } {
  const before = serverWith(text, 100);
  const after = new Y.Doc();
  after.clientID = 7;
  Y.applyUpdate(after, Y.encodeStateAsUpdate(before));
  change(after);
  return { after, before };
}

// The margin's records are part of the document: an entry that writes one is not one the document
// already holds, though it changes no text and no formatting.
test("writing a margin record changes the document", () => {
  const { after, before } = editOf("shared", (browser) =>
    browser.getMap("marks").set("c-1", { by: "human:alice", kind: "comment", text: "a note" })
  );

  expect(changeOf(before, after)).toEqual(none);
});

// The common start and end are set aside before the alignment, so an edit in one place of a long
// document is compared on what it changed, within the size limit.
test("typing in the middle of a long paragraph inserts the typed text alone", () => {
  const long = "A sentence of the person's own. ".repeat(1_000);
  const { after, before } = editOf(long, (browser) =>
    paragraphText(browser).insert(long.length / 2, "x")
  );

  expect(changeOf(before, after)).toEqual(inserts("x"));
});

// Past the size limit, the alignment would cost too much: the panel reads the saved edits instead.
test("a change past the size limit is not read from the document", () => {
  const { after, before } = editOf("a".repeat(12_000), (browser) => {
    const text = paragraphText(browser);
    text.delete(0, 12_000);
    text.insert(0, "b".repeat(12_000));
  });

  expect(changeOf(before, after)).toBeUndefined();
});
