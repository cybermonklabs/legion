import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { EditorState, TextSelection, type Transaction } from "@milkdown/kit/prose/state";
import { Transform } from "@milkdown/kit/prose/transform";
import { EditorView } from "@milkdown/kit/prose/view";
import {
  prosemirrorToYXmlFragment,
  redo as yRedo,
  ySyncPlugin,
  undo as yUndo,
  yUndoPlugin,
  yUndoPluginKey,
  yXmlFragmentToProseMirrorRootNode,
} from "y-prosemirror";
import * as Y from "yjs";
import type { CreateProofEditorOptions, DocumentJSON, DocumentMarkJSON } from "../src/lib";
import { BLOCK_ID_ATTR, createHeadlessProof } from "../src/lib-headless.js";
import { EditorUndoManager } from "../src/shared-undo";
import { typedEmailLinksKey } from "../src/typed-email-links";
import { serverBlockSchema as blockSchema } from "./block-schema-fixture";
import { type MarksEditor, microtasks, texts, typeKeys, withMarksEditor } from "./marks-editor";
import {
  cellPositions,
  parseFromClipboard,
  pasteHtml,
  pastePlainText,
  placeCaret,
  withHTMLElementGlobal,
} from "./paste";
import { REVIEW_SHAPES } from "./review-shapes";

const engine = createHeadlessProof({ blockSchema });

function inEditor(
  markdown: string,
  run: (editor: MarksEditor) => void | Promise<void>,
  options: Partial<CreateProofEditorOptions> = {}
) {
  return withMarksEditor(markdown, run, { blockSchema, ...options });
}

const SHARED: Partial<CreateProofEditorOptions> = { undo: "shared" };

function closeSharedStep(view: EditorView): void {
  const manager = yUndoPluginKey.getState(view.state)?.undoManager;
  if (!(manager instanceof EditorUndoManager)) throw new Error("the editor has no shared undo");
  manager.closeStep();
}

type Linked = [text: string, href: string];

function linksOf(doc: ProseMirrorNode): Linked[] {
  const links: Linked[] = [];
  let end = -1;
  doc.descendants((node, pos) => {
    if (!node.isInline) return true;
    const link = node.marks.find((mark) => mark.type.name === "link");
    if (link === undefined || !node.isText) {
      end = -1;
      return false;
    }
    const href = String(link.attrs.href);
    const last = links.at(-1);
    if (last !== undefined && end === pos && last[1] === href) last[0] += node.text ?? "";
    else links.push([node.text ?? "", href]);
    end = pos + node.nodeSize;
    return false;
  });
  return links;
}

function at(doc: ProseMirrorNode, needle: string, offset = 0, nth = 0): number {
  let found = -1;
  let seen = 0;
  doc.descendants((node, pos) => {
    if (found >= 0) return false;
    if (!node.isTextblock) return true;
    let text = "";
    node.forEach((child) => {
      text += child.isText ? (child.text ?? "") : "\ufffc";
    });
    for (let index = text.indexOf(needle); index >= 0; index = text.indexOf(needle, index + 1)) {
      if (seen++ === nth) {
        found = pos + 1 + index + offset;
        return false;
      }
    }
    return false;
  });
  if (found < 0) throw new Error(`the document holds no ${JSON.stringify(needle)}`);
  return found;
}

function select(view: EditorView, from: number, to: number): void {
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));
}

function dropText(view: EditorView, text: string, pos: number): void {
  const slice = parseFromClipboard(view, text, null, false, view.state.doc.resolve(pos));
  if (slice === null) throw new Error("the view read no slice of the dropped text");
  view.dispatch(view.state.tr.replaceRange(pos, pos, slice).setMeta("uiEvent", "drop"));
}

function dragText(view: EditorView, from: number, to: number, target: number): void {
  const slice = view.state.doc.slice(from, to);
  const tr = view.state.tr.deleteRange(from, to);
  const pos = tr.mapping.map(target);
  view.dispatch(tr.replaceRange(pos, pos, slice).setMeta("uiEvent", "drop"));
}

function peerEdit(ydoc: Y.Doc, edit: (fragment: Y.XmlFragment) => void): void {
  const peer = new Y.Doc();
  Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
  edit(peer.getXmlFragment("prosemirror"));
  Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer, Y.encodeStateVector(ydoc)));
}

function blockText(fragment: Y.XmlFragment, index: number): Y.XmlText {
  const block = fragment.get(index);
  if (!(block instanceof Y.XmlElement)) throw new Error(`block ${index} is no element`);
  const text = block.get(0);
  if (!(text instanceof Y.XmlText)) throw new Error(`block ${index} holds no text first`);
  return text;
}

async function unlinkedDoc(markdown: string, unlinked: string): Promise<ProseMirrorNode> {
  const doc = (await engine).parseMarkdown(markdown);
  const transform = new Transform(doc);
  doc.descendants((node, pos) => {
    if (!node.isTextblock) return true;
    if (node.textContent.includes(unlinked)) {
      transform.removeMark(pos, pos + node.nodeSize, doc.type.schema.marks.link);
    }
    return false;
  });
  return transform.doc;
}

function roomDoc(view: EditorView, ydoc: Y.Doc): ProseMirrorNode {
  return yXmlFragmentToProseMirrorRootNode(ydoc.getXmlFragment("prosemirror"), view.state.schema);
}

type NodeJson = { type: string; attrs?: Record<string, unknown>; content?: NodeJson[] };

function tree(doc: ProseMirrorNode): NodeJson {
  const strip = (node: NodeJson): NodeJson => {
    const attrs = { ...node.attrs };
    delete attrs[BLOCK_ID_ATTR];
    return { ...node, attrs, content: node.content?.map(strip) };
  };
  return strip(doc.toJSON() as NodeJson);
}

const ADDRESS = "alice@example.com";
const LINKED_ADDRESS: Linked = [ADDRESS, `mailto:${ADDRESS}`];
const SERVICE_ACCOUNT = "hosts@example-project.iam.gserviceaccount.com";
const PATH = "projects/example-project/serviceAccounts/agent-";
const STORED_PATH_LINK = `${PATH}[${SERVICE_ACCOUNT}](mailto:${SERVICE_ACCOUNT})`;

async function typedAtEnd(markdown: string, text: string): Promise<[Linked[], string[]]> {
  let result: [Linked[], string[]] = [[], []];
  await inEditor(markdown, ({ view }) => {
    placeCaret(view, TextSelection.atEnd(view.state.doc).from);
    typeKeys(view, text);
    result = [linksOf(view.state.doc), texts(view.state.doc)];
  });
  return result;
}

test("row 1: an address before a dot, in brackets and before a path, each typed with a space after it, is linked on the address alone", async () => {
  for (const typed of [`${ADDRESS}. `, `(${ADDRESS}) `, `${ADDRESS}/x `]) {
    const [links, lines] = await typedAtEnd("Write to:", ` ${typed}`);
    expect(lines, typed).toEqual([`Write to: ${typed}`]);
    expect(links, typed).toEqual([LINKED_ADDRESS]);
  }
});

test("row 2: typing past a dot after a linked address moves the link onto the whole address", async () => {
  const cases: [string, string, string, string][] = [
    ["bob@example.co", ".uk", "", "bob@example.co.uk"],
    [ADDRESS, ".au", "", "alice@example.com.au"],
    ["bob@example.co", ".uk", "\n\nNext.", "bob@example.co.uk"],
    [ADDRESS, ".au", "\n\nNext.", "alice@example.com.au"],
    ["bob@example.co", ".uk", " today", "bob@example.co.uk"],
    [ADDRESS, ".au", " today", "alice@example.com.au"],
  ];
  for (const [address, typed, after, whole] of cases) {
    await inEditor(`Write to [${address}](mailto:${address})${after}`, ({ view }) => {
      placeCaret(view, at(view.state.doc, address, address.length));
      typeKeys(view, typed);
      expect(linksOf(view.state.doc), `${typed} after ${address}${JSON.stringify(after)}`).toEqual([
        [whole, `mailto:${whole}`],
      ]);
    });
  }
});

test("row 3: an address pasted as HTML, pasted with Shift held over HTML and dropped, each followed by a space, is linked; a service account pasted as HTML after its path is not", async () => {
  const text = `${ADDRESS} today`;
  const html = `<p>${ADDRESS} today</p>`;
  const ways: [string, (view: EditorView) => void][] = [
    ["pasted as HTML", (view) => withHTMLElementGlobal(() => pasteHtml(view, html, text))],
    [
      "pasted with Shift held",
      (view) => withHTMLElementGlobal(() => pasteHtml(view, html, text, true)),
    ],
    ["dropped", (view) => dropText(view, text, view.state.selection.from)],
  ];
  for (const [way, put] of ways) {
    await inEditor("Write to:", ({ view }) => {
      placeCaret(view, TextSelection.atEnd(view.state.doc).from);
      typeKeys(view, " ");
      put(view);
      expect(texts(view.state.doc), way).toEqual([`Write to: ${ADDRESS} today`]);
      expect(linksOf(view.state.doc), way).toEqual([LINKED_ADDRESS]);
    });
  }
  for (const [way, put] of ways.slice(0, 2)) {
    await inEditor("Old text here.\n\nAnd more.", ({ press, view }) => {
      press("Mod-a");
      put(view);
      expect(texts(view.state.doc), `${way} after Mod-a`).toEqual([text]);
      expect(linksOf(view.state.doc), `${way} after Mod-a`).toEqual([LINKED_ADDRESS]);
    });
  }
  await inEditor(PATH, ({ view }) => {
    placeCaret(view, TextSelection.atEnd(view.state.doc).from);
    withHTMLElementGlobal(() =>
      pasteHtml(view, `<a href="mailto:${SERVICE_ACCOUNT}">${SERVICE_ACCOUNT}</a>`, SERVICE_ACCOUNT)
    );
    expect(texts(view.state.doc)).toEqual([`${PATH}${SERVICE_ACCOUNT}`]);
    expect(linksOf(view.state.doc)).toEqual([]);
  });
});

test("row 4: the code mark toggled over part of a linked address takes the link off the rest, and toggled off again links the ended address whole", async () => {
  await inEditor(`Write to [${ADDRESS}](mailto:${ADDRESS}) today`, ({ press, view }) => {
    const alice = at(view.state.doc, ADDRESS);
    select(view, alice, alice + "alice".length);
    press("Mod-e");
    expect(view.state.doc.rangeHasMark(alice, alice + 5, view.state.schema.marks.inlineCode)).toBe(
      true
    );
    expect(linksOf(view.state.doc), "the code mark toggled on").toEqual([]);
    select(view, alice, alice + "alice".length);
    press("Mod-e");
    expect(view.state.doc.rangeHasMark(alice, alice + 5, view.state.schema.marks.inlineCode)).toBe(
      false
    );
    expect(linksOf(view.state.doc), "the code mark toggled off").toEqual([LINKED_ADDRESS]);
  });
});

test("row 5: a stored link on part of an address in a heading stays when the document opens and when a peer edits the heading, and comes off when a person's edit touches its word", async () => {
  const markdown = `# ${STORED_PATH_LINK} here\n\nNext.`;
  await inEditor(markdown, ({ view, ydoc }) => {
    expect(linksOf(view.state.doc), "opened").toEqual([
      [SERVICE_ACCOUNT, `mailto:${SERVICE_ACCOUNT}`],
    ]);
    peerEdit(ydoc, (fragment) => {
      const text = blockText(fragment, 0);
      text.insert(text.length, " there");
    });
    expect(texts(view.state.doc)[0], "the peer's edit").toBe(
      `${PATH}${SERVICE_ACCOUNT} here there`
    );
    expect(linksOf(view.state.doc), "the peer's edit").toEqual([
      [SERVICE_ACCOUNT, `mailto:${SERVICE_ACCOUNT}`],
    ]);
    placeCaret(view, at(view.state.doc, "agent-", "agent-".length));
    typeKeys(view, "x");
    expect(linksOf(view.state.doc), "a person's edit of the word").toEqual([]);
  });
});

test("row 6: text typed after, into and before a linked address, and a deletion inside it, keep the link on the whole address", async () => {
  const [andBob, andBobText] = await typedAtEnd(
    `Write to [${ADDRESS}](mailto:${ADDRESS})`,
    " and Bob"
  );
  expect(andBobText).toEqual([`Write to ${ADDRESS} and Bob`]);
  expect(andBob, "' and Bob' after the link").toEqual([LINKED_ADDRESS]);
  const [om] = await typedAtEnd("Write to [alice@example.c](mailto:alice@example.c)", "om");
  expect(om, "'om' after alice@example.c").toEqual([LINKED_ADDRESS]);
  await inEditor("Write to [alice@exmple.com](mailto:alice@exmple.com)", ({ view }) => {
    placeCaret(view, at(view.state.doc, "alice@ex", "alice@ex".length));
    typeKeys(view, "a");
    expect(linksOf(view.state.doc), "an a typed into alice@exmple.com").toEqual([LINKED_ADDRESS]);
  });
  await inEditor(`Write to [${ADDRESS}](mailto:${ADDRESS})`, ({ view }) => {
    placeCaret(view, at(view.state.doc, ADDRESS));
    typeKeys(view, "x");
    expect(linksOf(view.state.doc), "an x typed before the address").toEqual([
      [`x${ADDRESS}`, `mailto:x${ADDRESS}`],
    ]);
  });
  await inEditor(`Write to [${ADDRESS}](mailto:${ADDRESS})`, ({ press, view }) => {
    const end = at(view.state.doc, ADDRESS, ADDRESS.length);
    select(view, end - 1, end);
    press("Backspace");
    expect(linksOf(view.state.doc), "a deletion that leaves alice@example.co").toEqual([
      ["alice@example.co", "mailto:alice@example.co"],
    ]);
  });
  await inEditor(`Write to [${ADDRESS}](mailto:${ADDRESS})`, ({ press, view }) => {
    const domain = at(view.state.doc, "example.com");
    select(view, domain, domain + "example.com".length);
    press("Backspace");
    expect(texts(view.state.doc)).toEqual(["Write to alice@"]);
    expect(linksOf(view.state.doc), "a deletion that leaves alice@").toEqual([]);
  });
});

test("row 7: a plain-text paste at an address's edge is linked on the whole run, or not at all", async () => {
  await inEditor("x-", ({ view }) => {
    placeCaret(view, TextSelection.atEnd(view.state.doc).from);
    pastePlainText(view, ADDRESS);
    expect(texts(view.state.doc)).toEqual([`x-${ADDRESS}`]);
    expect(linksOf(view.state.doc), "an address pasted after x-").toEqual([
      [`x-${ADDRESS}`, `mailto:x-${ADDRESS}`],
    ]);
  });
  await inEditor(PATH, ({ view }) => {
    placeCaret(view, TextSelection.atEnd(view.state.doc).from);
    pastePlainText(view, SERVICE_ACCOUNT);
    expect(texts(view.state.doc)).toEqual([`${PATH}${SERVICE_ACCOUNT}`]);
    expect(linksOf(view.state.doc), "a service account pasted after its path").toEqual([]);
  });
  await inEditor("om today", ({ view }) => {
    placeCaret(view, at(view.state.doc, "om"));
    pastePlainText(view, "alice@example.c");
    expect(texts(view.state.doc)).toEqual([`${ADDRESS} today`]);
    expect(linksOf(view.state.doc), "alice@example.c pasted before om").toEqual([LINKED_ADDRESS]);
  });
});

test("row 8: text dragged away from between an address and the space after it links the address", async () => {
  await inEditor(`Write to ${ADDRESS}_ today`, ({ view }) => {
    expect(linksOf(view.state.doc), "before the drag").toEqual([]);
    const underscore = at(view.state.doc, "_");
    dragText(view, underscore, underscore + 1, TextSelection.atEnd(view.state.doc).from);
    expect(texts(view.state.doc)).toEqual([`Write to ${ADDRESS} today_`]);
    expect(linksOf(view.state.doc), "after the drag").toEqual([LINKED_ADDRESS]);
  });
});

test("row 9: a link whose text was not its target's whole address keeps text typed at its end and inside it, and an edit of another block leaves it", async () => {
  const markdown = "[write to us](mailto:a@b.co) and [x@y.co](mailto:z@y.co) here\n\nOther block";
  await inEditor(markdown, ({ view }) => {
    placeCaret(view, at(view.state.doc, "write to us", "write to us".length));
    typeKeys(view, "!");
    placeCaret(view, at(view.state.doc, "write", "write".length));
    typeKeys(view, "X");
    placeCaret(view, at(view.state.doc, "x@y.co", "x@y.co".length));
    typeKeys(view, "m");
    placeCaret(view, at(view.state.doc, "x@y.com", "x@".length));
    typeKeys(view, "q");
    expect(linksOf(view.state.doc), "typed at their ends and inside them").toEqual([
      ["writeX to us!", "mailto:a@b.co"],
      ["x@qy.com", "mailto:z@y.co"],
    ]);
    placeCaret(view, TextSelection.atEnd(view.state.doc).from);
    typeKeys(view, ` ${ADDRESS} and more`);
    expect(texts(view.state.doc)[1]).toBe(`Other block ${ADDRESS} and more`);
    expect(linksOf(view.state.doc), "an edit of another block").toEqual([
      ["writeX to us!", "mailto:a@b.co"],
      ["x@qy.com", "mailto:z@y.co"],
      LINKED_ADDRESS,
    ]);
  });
});

test("row 10: an address typed at the end of the document is plain until a line end ends it; one in a code span or after a path takes no link", async () => {
  await inEditor("Write to:", ({ press, view }) => {
    placeCaret(view, TextSelection.atEnd(view.state.doc).from);
    typeKeys(view, ` ${ADDRESS}`);
    expect(linksOf(view.state.doc), "at the end of the document").toEqual([]);
    press("Enter");
    expect(texts(view.state.doc)).toEqual([`Write to: ${ADDRESS}`, ""]);
    expect(linksOf(view.state.doc), "then Enter").toEqual([LINKED_ADDRESS]);
  });
  const [code] = await typedAtEnd(`Write \`${ADDRESS}\``, " ");
  expect(code, "an address in a code span").toEqual([]);
  const [path] = await typedAtEnd("Write to:", " a/b.c@example.com ");
  expect(path, "a/b.c@example.com").toEqual([]);
});

test("row 11: a link taken off a whole address by hand, with a space after it, is back after the same transaction", async () => {
  await inEditor(`Write to [${ADDRESS}](mailto:${ADDRESS}) today`, ({ view }) => {
    const from = at(view.state.doc, ADDRESS);
    view.dispatch(
      view.state.tr.removeMark(from, from + ADDRESS.length, view.state.schema.marks.link)
    );
    expect(linksOf(view.state.doc)).toEqual([LINKED_ADDRESS]);
  });
});

const UNENDED = `Write to ${ADDRESS}`;

async function undoOfTheX({ handle, view, ydoc }: MarksEditor): Promise<void> {
  handle.setDocumentJSON((await unlinkedDoc(UNENDED, ADDRESS)).toJSON());
  expect(linksOf(view.state.doc), "the person's unended address").toEqual([]);
  peerEdit(ydoc, (fragment) => {
    const text = blockText(fragment, 0);
    text.insert(text.length, " today");
  });
  expect(texts(view.state.doc), "the peer's today").toEqual([`${UNENDED} today`]);
  expect(linksOf(view.state.doc), "the peer's today").toEqual([]);
  closeSharedStep(view);
  placeCaret(view, at(view.state.doc, ADDRESS));
  typeKeys(view, "x");
  expect(linksOf(view.state.doc), "the person's x").toEqual([
    [`x${ADDRESS}`, `mailto:x${ADDRESS}`],
  ]);
  expect(yUndo(view.state)).toBe(true);
}

test("row 12: an undo and a redo give back the address with its links as they stood, through prosemirror-history and through y-prosemirror, whose undo the plugin fixes in the room", async () => {
  await inEditor("Write to:", ({ press, view }) => {
    placeCaret(view, TextSelection.atEnd(view.state.doc).from);
    const start = Date.now();
    typeKeys(view, ` ${ADDRESS}`, start);
    typeKeys(view, " ", start + 1000);
    expect(linksOf(view.state.doc), "the space typed").toEqual([LINKED_ADDRESS]);
    press("Mod-z");
    expect(texts(view.state.doc), "undo").toEqual([`Write to: ${ADDRESS}`]);
    expect(linksOf(view.state.doc), "undo").toEqual([]);
    press("Mod-Shift-z");
    expect(texts(view.state.doc), "redo").toEqual([`Write to: ${ADDRESS} `]);
    expect(linksOf(view.state.doc), "redo").toEqual([LINKED_ADDRESS]);
  });
  await inEditor(
    "Write to:",
    async ({ view, ydoc }) => {
      placeCaret(view, TextSelection.atEnd(view.state.doc).from);
      typeKeys(view, ` ${ADDRESS}`);
      closeSharedStep(view);
      typeKeys(view, " ");
      expect(linksOf(view.state.doc), "the space typed").toEqual([LINKED_ADDRESS]);
      expect(yUndo(view.state)).toBe(true);
      expect(texts(view.state.doc), "a y-prosemirror undo").toEqual([`Write to: ${ADDRESS}`]);
      expect(linksOf(view.state.doc), "a y-prosemirror undo").toEqual([]);
      expect(yRedo(view.state)).toBe(true);
      expect(texts(view.state.doc), "a y-prosemirror redo").toEqual([`Write to: ${ADDRESS} `]);
      expect(linksOf(view.state.doc), "a y-prosemirror redo").toEqual([LINKED_ADDRESS]);
      await microtasks();
      expect(linksOf(roomDoc(view, ydoc)), "the room after the redo").toEqual([LINKED_ADDRESS]);
    },
    SHARED
  );
  await inEditor("", async ({ view }) => {
    const room = new Y.Doc();
    prosemirrorToYXmlFragment(
      await unlinkedDoc(UNENDED, ADDRESS),
      room.getXmlFragment("prosemirror")
    );
    const place = document.createElement("div");
    const bare = new EditorView(place, {
      state: EditorState.create({
        schema: view.state.schema,
        plugins: [ySyncPlugin(room.getXmlFragment("prosemirror")), yUndoPlugin()],
      }),
    });
    try {
      peerEdit(room, (fragment) => {
        const text = blockText(fragment, 0);
        text.insert(text.length, " today");
      });
      yUndoPluginKey.getState(bare.state)?.undoManager.stopCapturing();
      const from = at(bare.state.doc, ADDRESS);
      const tr: Transaction = bare.state.tr.insertText("x", from);
      tr.addMark(
        from,
        from + 1 + ADDRESS.length,
        bare.state.schema.marks.link.create({ href: `mailto:x${ADDRESS}` })
      );
      bare.dispatch(tr);
      expect(linksOf(bare.state.doc)).toEqual([[`x${ADDRESS}`, `mailto:x${ADDRESS}`]]);
      expect(yUndo(bare.state)).toBe(true);
      expect(texts(bare.state.doc), "the undo with no plugin").toEqual([`${UNENDED} today`]);
      expect(linksOf(bare.state.doc), "the undo with no plugin").toEqual([]);
    } finally {
      bare.destroy();
    }
  });
  await inEditor(
    "",
    async (editor) => {
      const { redoDepths, depths, view, ydoc } = editor;
      await undoOfTheX(editor);
      const left = { undo: depths(), redo: redoDepths() };
      expect(texts(view.state.doc), "the undo the plugin fixes").toEqual([`${UNENDED} today`]);
      expect(linksOf(view.state.doc), "the editor after the undo").toEqual([LINKED_ADDRESS]);
      await microtasks();
      expect(linksOf(roomDoc(view, ydoc)), "the room after the plugin's microtask").toEqual([
        LINKED_ADDRESS,
      ]);
      expect(
        roomDoc(view, ydoc).eq(view.state.doc),
        "the room reads as the editor's document"
      ).toBe(true);
      expect({ undo: depths(), redo: redoDepths() }, "the depths the undo left").toEqual(left);
      expect(yRedo(view.state)).toBe(true);
      expect(texts(view.state.doc), "the redo gives back the x").toEqual([
        `Write to x${ADDRESS} today`,
      ]);
    },
    SHARED
  );
  await inEditor(
    "",
    async (editor) => {
      const { handle, view } = editor;
      await undoOfTheX(editor);
      let dispatched = 0;
      const dispatch = view.dispatch.bind(view);
      view.dispatch = (tr) => {
        dispatched += 1;
        dispatch(tr);
      };
      await handle.destroy();
      await microtasks();
      expect(dispatched, "no dispatch once the editor is destroyed").toBe(0);
    },
    SHARED
  );
  await inEditor(
    "",
    async (editor) => {
      const { depths, handle, redoDepths, view, ydoc } = editor;
      await undoOfTheX(editor);
      handle.setMarkdown("Loaded.");
      const left = { undo: depths(), redo: redoDepths() };
      await microtasks();
      expect(texts(roomDoc(view, ydoc)), "the room holds the load").toEqual(["Loaded."]);
      expect({ undo: depths(), redo: redoDepths() }, "the depths the load left").toEqual(left);
    },
    SHARED
  );
});

test("row 13: a load and a peer's change of a document with an ended plain address and a stored link on part of an address change no word, and a person's edit there does", async () => {
  const markdown = `${UNENDED} today\n\n${STORED_PATH_LINK} here`;
  const stored: Linked = [SERVICE_ACCOUNT, `mailto:${SERVICE_ACCOUNT}`];
  const document = await unlinkedDoc(markdown, ADDRESS);
  await inEditor("Before.", ({ handle, view }) => {
    handle.setDocumentJSON(document.toJSON());
    expect(texts(view.state.doc), "setDocumentJSON").toEqual([
      `${UNENDED} today`,
      `${PATH}${SERVICE_ACCOUNT} here`,
    ]);
    expect(linksOf(view.state.doc), "setDocumentJSON").toEqual([stored]);
    handle.setMarkdown(`${STORED_PATH_LINK} here`);
    expect(linksOf(view.state.doc), "setMarkdown").toEqual([stored]);
  });
  await inEditor("", ({ view, ydoc }) => {
    peerEdit(ydoc, (fragment) => {
      fragment.delete(0, fragment.length);
      prosemirrorToYXmlFragment(document, fragment);
    });
    expect(texts(view.state.doc), "a peer's change").toEqual([
      `${UNENDED} today`,
      `${PATH}${SERVICE_ACCOUNT} here`,
    ]);
    expect(linksOf(view.state.doc), "a peer's change").toEqual([stored]);
    placeCaret(view, at(view.state.doc, ADDRESS, ADDRESS.length));
    typeKeys(view, " ");
    expect(linksOf(view.state.doc), "a person's space after the address").toEqual([
      LINKED_ADDRESS,
      stored,
    ]);
  });
});

const TESTER_SHAPES = [
  "b-_www.@example.com./bob-smith@example.com",
  "`c`&period;.@x_y.com/bob-smith@example.com",
];

test("row 14: a plain-text paste of each tester shape and of a Dispatch link puts in the engine's reading, with the plugin installed", async () => {
  for (const text of [...TESTER_SHAPES, "[a](dispatch://CORE-1/spec)"]) {
    const reading = (await engine).parseMarkdown(text);
    await inEditor("", ({ press, view, ydoc }) => {
      pastePlainText(view, text);
      expect(tree(view.state.doc), text).toEqual(tree(reading));
      expect(tree(roomDoc(view, ydoc)), `the room, ${text}`).toEqual(tree(reading));
      placeCaret(view, TextSelection.atEnd(view.state.doc).from);
      press("Enter");
      typeKeys(view, ADDRESS);
      press("Enter");
      expect(linksOf(view.state.doc).at(-1), `a typed address after ${text}`).toEqual(
        LINKED_ADDRESS
      );
    });
  }
});

const SHAPE_1190 = "- _/[x@y.co](mailto:x@y.co)$?@ex-ample.co.uk&#45;c@d.co_*.-^@a.b.c.test]*";

async function pastedLinks(
  markdown: string,
  place: (view: EditorView) => void,
  text: string
): Promise<[Linked[], string[]]> {
  let result: [Linked[], string[]] = [[], []];
  await inEditor(markdown, ({ view }) => {
    place(view);
    pastePlainText(view, text);
    result = [linksOf(view.state.doc), texts(view.state.doc)];
  });
  return result;
}

test("row 15: inside a plain-text paste each link is the engine's reading, and the words at its edges keep the property", async () => {
  for (const text of [SHAPE_1190, STORED_PATH_LINK]) {
    const reading = linksOf((await engine).parseMarkdown(text));
    expect(reading.length, `the engine links ${text}`).toBeGreaterThan(0);
    for (const [way, put] of [
      ["pasted as plain text", (view: EditorView) => pastePlainText(view, text)],
      [
        "pasted with Shift held and no HTML",
        (view: EditorView) => withHTMLElementGlobal(() => pasteHtml(view, "", text, true)),
      ],
    ] as const) {
      await inEditor("", ({ view }) => {
        put(view);
        expect(linksOf(view.state.doc), `${text} ${way}`).toEqual(reading);
      });
    }
  }
  await inEditor("", ({ view }) => {
    pastePlainText(view, SHAPE_1190);
    placeCaret(view, at(view.state.doc, "x@y.co"));
    typeKeys(view, "/");
    expect(
      linksOf(view.state.doc).filter(([linked]) => linked.includes("x@y.co")),
      "a / typed in front of the linked x@y.co"
    ).toEqual([]);
  });
  await inEditor("| a | b |\n| --- | --- |\n|  | d |", ({ view }) => {
    const cell = cellPositions(view).find((candidate) => candidate.text === "");
    if (cell === undefined) throw new Error("the table holds no empty cell");
    placeCaret(view, cell.pos + 2);
    pastePlainText(view, "a/[x@y.co](mailto:x@y.co) b");
    expect(linksOf(view.state.doc), "a paste at a caret in a table cell").toEqual([
      ["x@y.co", "mailto:x@y.co"],
    ]);
  });
  const atEnd = (view: EditorView) => placeCaret(view, TextSelection.atEnd(view.state.doc).from);
  expect(
    (await pastedLinks("a/", atEnd, "[x@y.co](mailto:x@y.co)"))[0],
    "a written address pasted after a/"
  ).toEqual([]);
  expect(
    (await pastedLinks("a", atEnd, "[docs](https://example.com)"))[0],
    "a web link pasted after a"
  ).toEqual([["docs", "https://example.com"]]);
  const [afterAt, afterAtText] = await pastedLinks(
    "x@ z",
    (view) => placeCaret(view, at(view.state.doc, "x@", 2)),
    "[y.co](mailto:x@y.co)"
  );
  expect(afterAtText).toEqual(["x@y.co z"]);
  expect(afterAt, "[y.co](mailto:x@y.co) pasted after x@").toEqual([["y.co", "mailto:x@y.co"]]);
  const linkedXY = "[x@y.co](mailto:x@y.co) z";
  const [slashDocs, slashDocsText] = await pastedLinks(
    linkedXY,
    (view) => placeCaret(view, at(view.state.doc, "x@y.co", 6)),
    "/[docs](mailto:x@y.co)"
  );
  expect(slashDocsText).toEqual(["x@y.co/docs z"]);
  expect(slashDocs, "/[docs](mailto:x@y.co) pasted after a linked x@y.co").toEqual([
    ["x@y.co", "mailto:x@y.co"],
    ["docs", "mailto:x@y.co"],
  ]);
  const [joined, joinedText] = await pastedLinks(
    linkedXY,
    (view) => select(view, at(view.state.doc, "y.co"), at(view.state.doc, "y.co", 4)),
    "[y.c](mailto:x@y.co)"
  );
  expect(joinedText).toEqual(["x@y.c z"]);
  expect(joined, "[y.c](mailto:x@y.co) pasted over y.co of a linked x@y.co").toEqual([
    ["x@y.c", "mailto:x@y.c"],
  ]);
  const linkedAlice = `[${ADDRESS}](mailto:${ADDRESS}) today`;
  const afterAlice = (view: EditorView) =>
    placeCaret(view, at(view.state.doc, ADDRESS, "alice".length));
  const [words, wordsText] = await pastedLinks(linkedAlice, afterAlice, "foo bar baz");
  expect(wordsText).toEqual(["alicefoo bar baz@example.com today"]);
  expect(words, "foo bar baz pasted inside a linked address").toEqual([
    ["baz@example.com", "mailto:baz@example.com"],
  ]);
  const [writeFoo, writeFooText] = await pastedLinks(
    "[write to us](mailto:a@b.co)",
    (view) => placeCaret(view, at(view.state.doc, "write", 5)),
    "foo"
  );
  expect(writeFooText).toEqual(["writefoo to us"]);
  expect(writeFoo, "foo pasted inside [write to us](mailto:a@b.co)").toEqual([
    ["write", "mailto:a@b.co"],
    [" to us", "mailto:a@b.co"],
  ]);
  const [blocks, blocksText] = await pastedLinks(linkedAlice, afterAlice, "one\n\n- two");
  expect(blocksText).toEqual(["aliceone", "two@example.com today"]);
  expect(blocks, "one, then a list item two, pasted inside a linked address").toEqual([
    ["two@example.com", "mailto:two@example.com"],
  ]);
});

test("row 16: an undo of typing whose fix took a link off throws nowhere and gives the link back", async () => {
  for (const proofMarks of [false, true]) {
    await withMarksEditor(
      `Write: [${ADDRESS}](mailto:${ADDRESS})`,
      ({ press, view }) => {
        placeCaret(view, at(view.state.doc, ADDRESS));
        typeKeys(view, "a/");
        expect(linksOf(view.state.doc), "the typed a/ takes the link off").toEqual([]);
        expect(() => press("Mod-z"), `an undo, proofMarks ${proofMarks}`).not.toThrow();
        expect(texts(view.state.doc)).toEqual([`Write: ${ADDRESS}`]);
        expect(linksOf(view.state.doc), "the undo gives the link back").toEqual([LINKED_ADDRESS]);
      },
      { blockSchema, proofMarks }
    );
  }
});

function linksIn(doc: ProseMirrorNode, text: string): Linked[] {
  let found: Linked[] | undefined;
  doc.descendants((node) => {
    if (found !== undefined) return false;
    if (!node.isTextblock) return true;
    if (node.textContent === text) found = linksOf(node);
    return false;
  });
  if (found === undefined)
    throw new Error(`the document holds no textblock ${JSON.stringify(text)}`);
  return found;
}

test("row 17: a word a transaction another plugin appends to a person's ends is linked in that transaction's document (the generated test's sequence 13973)", async () => {
  await inEditor(REVIEW_SHAPES[13973].markdown, ({ press, view }) => {
    dragText(view, 4, 5, 4);
    select(view, 5, 34);
    press("Backspace");
    expect(linksIn(view.state.doc, "a@example.com'c@d.co")).toEqual([
      ["a@example.com", "mailto:a@example.com"],
    ]);
  });
});

test("row 18: a plain-text paste whose link ProseMirror joins with a rule-shaped one leaves the words wholly inside it as the engine read them (the generated test's sequence 5355)", async () => {
  await inEditor("Say [a@b.co](mailto:a@b.co) now", ({ view }) => {
    placeCaret(view, at(view.state.doc, "a@b.co"));
    pastePlainText(view, "[write to us](mailto:a@b.co)");
    expect(texts(view.state.doc)).toEqual(["Say write to usa@b.co now"]);
    expect(linksOf(view.state.doc)).toEqual([
      ["write to ", "mailto:a@b.co"],
      ["usa@b.co", "mailto:usa@b.co"],
    ]);
  });
});

test("row 19: a y-prosemirror undo whose own later syncs render the room over the fix keeps the fix, in the editor and in the room (the generated test's sequence 10208)", async () => {
  const block = "~x@y.co;-9é@b..";
  await inEditor(
    REVIEW_SHAPES[10208].markdown,
    async ({ press, view, ydoc }) => {
      expect(linksIn(view.state.doc, block), "the stored link").toEqual([
        ["x@y.co", "mailto:x@y.co"],
      ]);
      placeCaret(view, 3);
      press("Shift-Enter");
      closeSharedStep(view);
      dropText(view, "www.a.bZ@x", 12);
      closeSharedStep(view);
      dropText(view, "one\n\n- two@example.com", 4);
      closeSharedStep(view);
      placeCaret(view, 7);
      typeKeys(view, "]");
      for (let undo = 0; undo < 5; undo += 1) {
        press("Mod-z");
        await microtasks();
        expect(roomDoc(view, ydoc).eq(view.state.doc), `the room after undo ${undo}`).toBe(true);
      }
      expect(texts(view.state.doc), "every edit taken back").toEqual([block]);
      expect(linksIn(view.state.doc, block), "the editor").toEqual([]);
      expect(linksIn(roomDoc(view, ydoc), block), "the room").toEqual([]);
    },
    SHARED
  );
});

test("row 20: a link the fix would put on that joins a link beside it with the same target is read with the joined link, as Go's reader reads it, and is not put on", async () => {
  const markdown = "Write to [a@b.co](mailto:a@b.co)[!](mailto:a@b.com) or www.example.com now";
  const parsed = (await engine).parseMarkdown(markdown);
  const unlinked = new Transform(parsed);
  const web = at(parsed, "www.example.com");
  unlinked.removeMark(web, web + "www.example.com".length, parsed.type.schema.marks.link);
  await inEditor("Before.", ({ handle, view }) => {
    handle.setDocumentJSON(unlinked.doc.toJSON());
    expect(linksOf(view.state.doc), "the load").toEqual([
      ["a@b.co", "mailto:a@b.co"],
      ["!", "mailto:a@b.com"],
    ]);
    placeCaret(view, at(view.state.doc, "!"));
    typeKeys(view, "m");
    const text = "Write to a@b.com! or www.example.com now";
    expect(texts(view.state.doc)).toEqual([text]);
    expect(linksIn(view.state.doc, text)).toEqual([["!", "mailto:a@b.com"]]);
  });
});

function typeKeyByKey(editor: MarksEditor, markdown: string): void {
  const { view, press } = editor;
  view.dispatch(
    view.state.tr.replaceWith(
      0,
      view.state.doc.content.size,
      view.state.schema.nodes.paragraph.create()
    )
  );
  placeCaret(view, 1);
  for (const character of markdown.endsWith("\n") ? markdown : `${markdown}\n`) {
    if (character === "\n") press("Enter");
    else typeKeys(view, character);
  }
}

const TYPED_SHAPE_ROWS: readonly [shape: number, textblock: string, links: Linked[]][] = [
  [
    11,
    "| ***$www.a.b@e.co_:x<b>[**hosts^x@y.co@e.co-c@d.co y |",
    [
      ["www.a.b@e.co", "mailto:www.a.b@e.co"],
      ["e.co-c@d.co", "mailto:e.co-c@d.co"],
    ],
  ],
  [477, "<b>a#&@b)&#x2D;\\.-@b..[\\.@e.co_/www.q.r](http://l.k)", [[".@e.co", "mailto:.@e.co"]]],
  [566, "  - q's&period;@e.c_o&#64;e.co__e_+www.a.b@e.co_,c@d.co_", [["c@d.co", "mailto:c@d.co"]]],
  [
    769,
    "&lowbar;&lowbar;!@a.b.c.test/xx x@y.co\\-&amp;@www.e.co/x_a@b.co+^http://`@e.co and y@z.co_",
    [
      ["x@y.co", "mailto:x@y.co"],
      ["y@z.co", "mailto:y@z.co"],
    ],
  ],
  [
    825,
    "x -%@e.co-&#45;c@d.co_<x@y.co>b^$@www.e.co~_mailto:.#@e.co:x",
    [
      ["c@d.co", "mailto:c@d.co"],
      ["x@y.co", "mailto:x@y.co"],
    ],
  ],
  [
    195,
    "| * Z^&#45;@e.c_o&amp;c@d.co y[&lowbar;9@b@d.co](http://l.k) |",
    [
      ["c@d.co", "mailto:c@d.co"],
      ["b@d.co", "mailto:b@d.co"],
    ],
  ],
  [
    982,
    "x@y.co/&#x2D;http://a.b/!$@e.c_o-?@ex-ample.co.uk and y@z.co",
    [
      ["x@y.co", "mailto:x@y.co"],
      ["y@z.co", "mailto:y@z.co"],
    ],
  ],
  [
    365,
    "**a@b.co+a\\@xy.com,c@d.co<x@y.co>,9@ex-ample.co.uk_c@d.co*",
    [
      ["c@d.co", "mailto:c@d.co"],
      ["x@y.co", "mailto:x@y.co"],
      ["ex-ample.co.uk_c@d.co", "mailto:ex-ample.co.uk_c@d.co"],
    ],
  ],
];

for (const [shape, textblock, links] of TYPED_SHAPE_ROWS) {
  test(`row 21: the deep review's shape ${shape} typed key by key holds each address both readers link whole linked`, async () => {
    await inEditor("First.", (editor) => {
      typeKeyByKey(editor, REVIEW_SHAPES[shape].markdown);
      expect(linksIn(editor.view.state.doc, textblock)).toEqual(links);
    });
  });
}

test("row 22: an ended address the rule links once text typed in another word of its textblock keeps every spelling of Go's writer from reading back is linked then", async () => {
  const [before] = await typedAtEnd("", "mail a@b.co_ ");
  expect(before).toEqual([]);
  const [after] = await typedAtEnd("", "mail a@b.co_ or www.example.com now ");
  expect(after).toEqual([["a@b.co", "mailto:a@b.co"]]);
});

type LoadedRun =
  | { readonly text: string; readonly marks?: readonly string[]; readonly link?: string }
  | { readonly node: "hardbreak" }
  | { readonly node: "html"; readonly value: string };

function paragraphOf(runs: readonly LoadedRun[]): DocumentJSON {
  const content = runs.map((run) => {
    if ("node" in run) {
      return run.node === "html"
        ? { type: "html", attrs: { value: run.value } }
        : { type: run.node };
    }
    const marks: DocumentMarkJSON[] = (run.marks ?? []).map((type) => ({ type }));
    if (run.link !== undefined)
      marks.push({ type: "link", attrs: { href: run.link, title: null } });
    return { type: "text", text: run.text, marks };
  });
  return { type: "doc", content: [{ type: "paragraph", content }] };
}

function emailLinksOf(doc: ProseMirrorNode): Linked[] {
  return linksOf(doc).filter(([, href]) => href.startsWith("mailto:"));
}

test("row 23: a link the rule makes once the links stand makes it link another run, which is linked in the same transaction (the generated test's sequence 782)", async () => {
  await inEditor("Before.", ({ handle, view }) => {
    handle.setDocumentJSON(
      paragraphOf([
        { text: "x" },
        { node: "hardbreak" },
        { node: "html", value: "</b>" },
        { text: "@" },
        { text: "example.comple.com-c@d.co", link: "mailto:example.comple.com-c@d.co" },
        { text: "x", marks: ["inlineCode"] },
        { text: " #_" },
        { text: "www.http://m@e.", link: "http://www.http://@e.co&" },
        { text: "x@y.co/[/-@a_", marks: ["emphasis"] },
        { text: "b.c/b" },
        { text: "ob-smith@e5", marks: ["emphasis"] },
        { text: "+^@e.co-." },
        { text: "http://a.b/'?_@a@", link: "http://a.b/'?_@a_b.c" },
        { text: "co&", link: "http://www.http://@e.co&" },
      ])
    );
    dropText(view, "@a.b.c.test'c@d.co**{x@y.co/", 23);
    expect(texts(view.state.doc)).toEqual([
      "x\n@example.comple.com@a.b.c.test'c@d.co**{x@y.co/-c@d.cox #_www.http://m@e.x@y.co/[/-@a_b.c/bob-smith@e5+^@e.co-.http://a.b/'?_@a@co&",
    ]);
    expect(emailLinksOf(view.state.doc)).toEqual([
      ["example.comple.com@a.b.c.test", "mailto:example.comple.com@a.b.c.test"],
      ["c@d.co", "mailto:c@d.co"],
      ["x@y.co", "mailto:x@y.co"],
      ["c@d.co", "mailto:c@d.co"],
    ]);
  });
});

test("row 24: a link the rule made once the links stood comes off where a link it then made takes that reading away (the generated test's sequence 4274)", async () => {
  await inEditor("Before.", ({ handle, view }) => {
    handle.setDocumentJSON(
      paragraphOf([
        { text: "e", marks: ["emphasis"] },
        { text: "x@" },
        { text: "y.co-@www.e.c", link: "mailto:y.co-@www.e.c" },
        { text: "o@" },
        { text: "d.coa@b.co", link: "mailto:d.coa@b.co" },
        { text: "+-@e.co_/x" },
        { text: "e", marks: ["emphasis"] },
        { text: "*#.!.@a_b.c-c@d.co " },
        { text: "y", marks: ["inlineCode"] },
      ])
    );
    placeCaret(view, 17);
    pastePlainText(view, "@a.b/x");
    expect(texts(view.state.doc)).toEqual([
      "ex@y.co-@www.e.c@a.b/xo@d.coa@b.co+-@e.co_/xe*#.!.@a_b.c-c@d.co y",
    ]);
    expect(emailLinksOf(view.state.doc)).toEqual([
      ["y.co-@www.e.c", "mailto:y.co-@www.e.c"],
      ["d.coa@b.co", "mailto:d.coa@b.co"],
      [".@a_b.c-c", "mailto:.@a_b.c-c"],
    ]);
  });
});

test("row 25: a plain-text paste inside a link takes the link off each pasted character, past an astral character", async () => {
  const [links, text] = await pastedLinks(
    "[write to us](mailto:a@b.co)",
    (view) => placeCaret(view, at(view.state.doc, "write", 5)),
    "😀 hello"
  );
  expect(text).toEqual(["write😀 hello to us"]);
  expect(links, "😀 hello pasted inside [write to us](mailto:a@b.co)").toEqual([
    ["write", "mailto:a@b.co"],
    [" to us", "mailto:a@b.co"],
  ]);
});

test("row 26: the fix of a y-prosemirror undo reaches the room with no other plugin to write it", async () => {
  await inEditor("", async ({ view }) => {
    const plugin = view.state.plugins.find(
      (candidate) => candidate.spec.key === typedEmailLinksKey
    );
    if (plugin === undefined) throw new Error("the editor has no typed-email-links plugin");
    const room = new Y.Doc();
    prosemirrorToYXmlFragment(
      await unlinkedDoc(UNENDED, ADDRESS),
      room.getXmlFragment("prosemirror")
    );
    const bare = new EditorView(document.createElement("div"), {
      state: EditorState.create({
        schema: view.state.schema,
        plugins: [ySyncPlugin(room.getXmlFragment("prosemirror")), yUndoPlugin(), plugin],
      }),
    });
    try {
      peerEdit(room, (fragment) => {
        const text = blockText(fragment, 0);
        text.insert(text.length, " today");
      });
      yUndoPluginKey.getState(bare.state)?.undoManager.stopCapturing();
      placeCaret(bare, at(bare.state.doc, ADDRESS));
      typeKeys(bare, "x");
      expect(linksOf(bare.state.doc), "the person's x").toEqual([
        [`x${ADDRESS}`, `mailto:x${ADDRESS}`],
      ]);
      expect(yUndo(bare.state)).toBe(true);
      expect(texts(bare.state.doc), "the undo").toEqual([`${UNENDED} today`]);
      expect(linksOf(bare.state.doc), "the editor after the undo").toEqual([LINKED_ADDRESS]);
      await microtasks();
      expect(linksOf(roomDoc(bare, room)), "the room after the plugin's microtask").toEqual([
        LINKED_ADDRESS,
      ]);
    } finally {
      bare.destroy();
    }
  });
});

test("row 27: an ended word outside a paste that the paste's text changes the block's reading of gets the rule's link, though no step touched it (the generated test's sequence 14771)", async () => {
  await inEditor(REVIEW_SHAPES[14771].markdown, ({ press, view }) => {
    dropText(view, "co*http://a-b.c@ex-ample.co.u", 43);
    placeCaret(view, 21);
    withHTMLElementGlobal(() => pasteHtml(view, "", "&amp;@e.co_:x `y`*~www", true));
    select(view, 25, 48);
    press("Mod-b");
    placeCaret(view, 60);
    typeKeys(view, "a");
    placeCaret(view, 42);
    typeKeys(view, "#");
    select(view, 41, 59);
    pasteHtml(view, "", ADDRESS);
    placeCaret(view, 56);
    typeKeys(view, " ");
    const block = "**_www./_@e.co ya@b&@e.co_:x y*~www.co+alice@example.c";
    expect(linksIn(view.state.doc, `${block} om.cao*http://a-b.c@ex-ample.co.uco`)).toEqual([
      ["www./_@e.co", "http://www./_@e.co"],
    ]);
    select(view, 57, 67);
    withHTMLElementGlobal(() =>
      pasteHtml(view, "", "- a\n  - `x` -q/<http://a.b>\\_@e.co-&&/'{@e.co/x `y`", true)
    );
    expect(linksIn(view.state.doc, `${block} a`)).toEqual([
      ["www./_@e.co", "http://www./_@e.co"],
      ["www.co+alice@example.c", "mailto:www.co+alice@example.c"],
    ]);
  });
});
