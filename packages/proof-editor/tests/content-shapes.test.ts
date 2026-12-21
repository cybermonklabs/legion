/**
 * A block holding a content shape the manifest reads and does not create (a requirement, check,
 * plan task or reading holding a list) in the reader editor: built from the shared document rather
 * than deleted from it, edited, and never created by a write.
 */

import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { NodeSelection, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as Y from "yjs";
import { type BlockSchema, creatable } from "../src/block-schema.js";
import type { ContentShape } from "../src/content-shape-entries";
import { holdsWidenedContent } from "../src/content-shapes";
import { BLOCK_ID_ATTR, createHeadlessProof } from "../src/lib-headless.js";
import { UncreatableShapeError } from "../src/uncreatable-shape-error";
import { serverBlockSchema } from "./block-schema-fixture";
import {
  CONTENT_SHAPE_SINCE,
  CONTENT_SHAPES_CORPUS,
  corpusFile,
  corpusFiles,
  readerBlockSchema,
  widenedYDoc,
} from "./content-shapes-fixture";
import { type MarksEditor, typeText, withMarksEditor } from "./marks-editor";
import { HOST, labels } from "./menu-dom";
import { DOM_GLOBALS, drag, pasteClipboard, withDomGlobals } from "./paste";

/** The corpus's requirement holding a paragraph and then a list. */
const REQUIREMENT = corpusFile("requirement", "paragraph-then-list");
const REQUIREMENT_ID = "r-paragraph-then-list";

/** A requirement holding a paragraph and a three-item list whose last item is empty, between two
 *  paragraphs, for the keys a person presses in a list. */
const KEYS_DOC = [
  "Before words.",
  "",
  ":::requirement{#r-keys}",
  "The opening paragraph of the requirement.",
  "",
  "- First item words",
  "- Second item words",
  "-",
  ":::",
  "",
  "After words.",
  "",
].join("\n");

/** Runs `run` against a reader editor of the release's manifest (or `blockSchema`) over a shared
 *  document a writer of the widened shape stored from `seed`, or over the document `seed`. */
async function withReader(
  seed: string | Y.Doc,
  run: (reader: MarksEditor) => void | Promise<void>,
  options: Parameters<typeof withMarksEditor>[2] = {}
): Promise<void> {
  await withMarksEditor(typeof seed === "string" ? await widenedYDoc(seed) : seed, run, {
    blockSchema: readerBlockSchema,
    undo: "shared",
    ...options,
  });
}

function yText(ydoc: Y.Doc): string {
  return ydoc.getXmlFragment("prosemirror").toString();
}

/** The block of `doc` whose id is `id`, with its position. */
function blockWithId(doc: ProseMirrorNode, id: string): { node: ProseMirrorNode; pos: number } {
  let found: { node: ProseMirrorNode; pos: number } | undefined;
  doc.descendants((node, pos) => {
    if (found === undefined && node.attrs[BLOCK_ID_ATTR] === id) found = { node, pos };
    return found === undefined;
  });
  if (found === undefined) throw new Error(`no block ${id}`);
  return found;
}

/** The position of the start of the text block whose text starts with `text`. */
function textStart(doc: ProseMirrorNode, text: string): number {
  let at = -1;
  doc.descendants((node, pos) => {
    if (at === -1 && node.isTextblock && node.textContent.startsWith(text)) at = pos + 1;
    return at === -1;
  });
  if (at === -1) throw new Error(`no text block reads ${JSON.stringify(text)}`);
  return at;
}

/** The position inside the first empty text block of the block whose id is `id`. */
function emptyTextIn(doc: ProseMirrorNode, id: string): number {
  const { node, pos } = blockWithId(doc, id);
  let at = -1;
  node.descendants((child, offset) => {
    if (at === -1 && child.isTextblock && child.content.size === 0) at = pos + 1 + offset + 1;
    return at === -1;
  });
  if (at === -1) throw new Error(`${id} holds no empty text block`);
  return at;
}

function caretAt(view: EditorView, pos: number): void {
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, pos)));
}

for (const file of corpusFiles()) {
  test(`${file.name}: a block received from Yjs survives in the view and in Yjs`, async () => {
    const widened = await widenedYDoc(`Before words.\n\n${file.markdown}\nAfter words.\n`);
    const late = /late-[a-z_]+-\d+/.exec(file.markdown)?.[0];
    if (late === undefined) throw new Error(`${file.name} holds no late word`);
    await withMarksEditor(
      new Y.Doc(),
      ({ view, ydoc }) => {
        Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(widened));
        for (const id of file.widened) {
          const { node } = blockWithId(view.state.doc, id);
          expect(node.type.name).toBe(file.type);
          expect(node.type.contentMatch.matchFragment(node.content)?.validEnd).not.toBe(true);
        }
        expect(view.state.doc.textContent).toContain(late);
        expect(yText(ydoc)).toContain(late);
        for (const id of file.widened) expect(yText(ydoc)).toContain(id);
      },
      { blockSchema: readerBlockSchema }
    );
  });
}

test("typing inside an item, and a paste of inline text inside one item, apply", async () => {
  await withReader(KEYS_DOC, ({ view, ydoc }) => {
    caretAt(view, textStart(view.state.doc, "First item words") + "First item words".length);
    typeText(view, "!");
    expect(view.state.doc.textContent).toContain("First item words!");
    expect(yText(ydoc)).toContain("!");
    caretAt(view, textStart(view.state.doc, "Second item words") + "Second".length);
    withDomGlobals(DOM_GLOBALS, () => pasteClipboard(view, { text: "pasted" }));
    expect(view.state.doc.textContent).toContain("Secondpasted item words");
    expect(yText(ydoc)).toContain("pasted");
  });
});

test("an edit in a neighbouring paragraph applies and leaves the widened block's Yjs bytes as they were", async () => {
  await withReader(`Before words.\n\n${REQUIREMENT.markdown}\nAfter words.\n`, ({ view, ydoc }) => {
    const element = () =>
      ydoc
        .getXmlFragment("prosemirror")
        .toArray()
        .find((child) => child instanceof Y.XmlElement && child.nodeName === "requirement");
    const before = element()?.toString();
    expect(before).toContain("late-requirement-1");
    caretAt(view, textStart(view.state.doc, "Before words.") + "Before words.".length);
    typeText(view, " More.");
    expect(view.state.doc.child(0).textContent).toBe("Before words. More.");
    expect(element()?.toString()).toBe(before);
  });
});

/**
 * Drops `dataTransfer` on the top or bottom edge of the block at `pos`, where the editor's drop
 * indicator (prosemirror-drop-indicator), which reads every block's box, puts it. happy-dom lays
 * nothing out, so that block alone is given a box below every other, and the pointer stands on
 * its edge; the position the view reads off the pointer is inside the block.
 */
function dropAtEdge(
  view: EditorView,
  dataTransfer: DataTransfer,
  pos: number,
  edge: "top" | "bottom"
): void {
  const dom = view.nodeDOM(pos) as HTMLElement;
  dom.getBoundingClientRect = () => new window.DOMRect(0, 100, 100, 20) as unknown as DOMRect;
  withDomGlobals(DOM_GLOBALS, () =>
    drag(view, "drop", dataTransfer, { inside: -1, pos: pos + 1 }, edge === "top" ? 100 : 120)
  );
}

/** The text of `ydoc`'s shared document, without the marks the editor writes around it. */
function yWords(ydoc: Y.Doc): string {
  const words = (node: Y.XmlFragment | Y.XmlElement | Y.XmlText): string =>
    node instanceof Y.XmlText
      ? (node.toDelta() as { insert: unknown }[])
          .map(({ insert }) => (typeof insert === "string" ? insert : ""))
          .join("")
      : node
          .toArray()
          .map((child) => words(child as Y.XmlElement | Y.XmlText))
          .join("");
  return words(ydoc.getXmlFragment("prosemirror"));
}
test("a native drop of a selection that holds the whole block keeps it, its id and every word, at the drop point", async () => {
  await withReader(`Before words.\n\n${REQUIREMENT.markdown}\nAfter words.\n`, ({ view, ydoc }) => {
    const { node, pos } = blockWithId(view.state.doc, REQUIREMENT_ID);
    const words = node.textContent;
    view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, pos)));
    const dataTransfer = new window.DataTransfer();
    withDomGlobals(DOM_GLOBALS, () => drag(view, "dragstart", dataTransfer, { inside: pos, pos }));
    expect(view.dragging).not.toBeNull();
    dropAtEdge(view, dataTransfer, textStart(view.state.doc, "After words.") - 1, "bottom");
    expect(view.state.doc.child(1).textContent).toBe("After words.");
    const moved = view.state.doc.child(2);
    expect(moved.type.name).toBe("requirement");
    expect(moved.attrs[BLOCK_ID_ATTR]).toBe(REQUIREMENT_ID);
    expect(moved.textContent).toBe(words);
    expect(yText(ydoc)).toContain("late-requirement-1");
  });
});

/** The release's manifest whose requirement also reads `paragraph+ bullet_list?`, which an editor
 *  of it creates, keyed after `block+` as the server writes an entry's keys. */
const NARROWER_CREATED: BlockSchema = {
  ...readerBlockSchema,
  types: readerBlockSchema.types.map((type) =>
    type.name === "requirement"
      ? {
          ...type,
          content_versions: {
            ...type.content_versions,
            "paragraph+ bullet_list?": {
              since: CONTENT_SHAPE_SINCE,
              creatable_since: CONTENT_SHAPE_SINCE,
            },
          },
        }
      : type
  ),
};

test("where a requirement's children keep two wider rules the narrower decides the editor's writes: a list after a paragraph, which the manifest creates, is written, and a heading, which it does not, is refused", async () => {
  const heading = corpusFile("requirement", "heading-quote-code");
  await withReader(
    `Before words.\n\n${REQUIREMENT.markdown}\n${heading.markdown}\nAfter words.\n`,
    ({ handle, view }) => {
      expect(() => handle.setMarkdown(heading.markdown)).toThrow(UncreatableShapeError);
      handle.setMarkdown(REQUIREMENT.markdown);
      expect(blockWithId(view.state.doc, REQUIREMENT_ID).node.child(1).type.name).toBe(
        "bullet_list"
      );
    },
    { blockSchema: NARROWER_CREATED }
  );
});

for (const marker of ["- ", "1. ", "# ", "> "]) {
  test(`typing ${JSON.stringify(marker)} at an item's start inserts that text`, async () => {
    await withReader(KEYS_DOC, ({ view, ydoc }) => {
      caretAt(view, textStart(view.state.doc, "Second item words"));
      for (const character of marker) typeText(view, character);
      expect(view.state.selection.$from.parent.textContent).toBe(`${marker}Second item words`);
      expect(blockWithId(view.state.doc, "r-keys").node.child(1).childCount).toBe(3);
      expect(yWords(ydoc)).toContain(`${marker}Second item words`);
    });
  });
}

/** The shared document of `KEYS_DOC` with an empty paragraph after the requirement's list. */
async function keysWithEmptyParagraph(): Promise<Y.Doc> {
  const ydoc = await widenedYDoc(KEYS_DOC);
  const requirement = ydoc
    .getXmlFragment("prosemirror")
    .toArray()
    .find(
      (child): child is Y.XmlElement =>
        child instanceof Y.XmlElement && child.nodeName === "requirement"
    );
  if (requirement === undefined) throw new Error("the document holds no requirement");
  const paragraph = new Y.XmlElement("paragraph");
  paragraph.setAttribute(BLOCK_ID_ATTR, "p-empty-in-requirement");
  requirement.insert(requirement.length, [paragraph]);
  return ydoc;
}

for (const where of ["an empty item", "an empty paragraph after the list"] as const) {
  test(`with the caret in ${where} of the block, the insert menu offers Image and Link and no block`, async () => {
    await withMarksEditor(
      await keysWithEmptyParagraph(),
      ({ handle, view }) => {
        const line =
          where === "an empty item"
            ? emptyTextIn(view.state.doc, "r-keys")
            : blockWithId(view.state.doc, "p-empty-in-requirement").pos + 1;
        caretAt(view, line);
        expect(view.state.selection.$from.parent.content.size).toBe(0);
        view.focus();
        handle.setInsertHost(HOST);
        typeText(view, "/");
        expect(labels(view)).toEqual(["Image", "Link"]);
        expect(() => view.dispatch(view.state.tr)).not.toThrow();
        expect(() => typeText(view, "i")).not.toThrow();
        expect(labels(view)).toEqual(["Image"]);
      },
      { blockSchema: readerBlockSchema }
    );
  });
}

test("an editable setMarkdown of a requirement holding a list throws an UncreatableShapeError, and of a block it may not create yet a plain Error", async () => {
  // The shipped manifest creates every type it declares, so the row stages plan_role a version
  // above it: a block of a type the editor may not create yet.
  const stagedRole: BlockSchema = {
    ...readerBlockSchema,
    types: readerBlockSchema.types.map((type) =>
      type.name === "plan_role" ? { ...type, creatable_since: readerBlockSchema.version + 1 } : type
    ),
  };
  await withReader(
    "Before words.\n",
    ({ handle, view }) => {
      expect(() => handle.setMarkdown(REQUIREMENT.markdown)).toThrow(UncreatableShapeError);
      expect(view.state.doc.textContent).toBe("Before words.");
      let refusal: unknown;
      try {
        handle.setMarkdown(':::plan_role{#p-role type="implementer"}\nA role.\n:::\n');
      } catch (error) {
        refusal = error;
      }
      expect(refusal).toBeInstanceOf(Error);
      expect(refusal).not.toBeInstanceOf(UncreatableShapeError);
      expect((refusal as Error).name).toBe("Error");
    },
    { blockSchema: stagedRole }
  );
});

test("a read-only setMarkdown of a requirement holding a list draws it typed", async () => {
  await withReader(
    "Before words.\n",
    ({ handle, view }) => {
      handle.setMarkdown(REQUIREMENT.markdown);
      const { node } = blockWithId(view.state.doc, REQUIREMENT_ID);
      expect(node.type.name).toBe("requirement");
      expect(node.child(1).type.name).toBe("bullet_list");
      expect(node.textContent).toContain("late-requirement-1");
    },
    { access: "read" }
  );
});

test("a content shape is no element's numbers", () => {
  const shape: ContentShape = {
    node: "requirement",
    rule: "block+",
    readFrom: 20,
    createFrom: null,
  };
  // @ts-expect-error A content shape shares no member with an element's numbers, whose absent
  // creatable_since `creatable` reads as 1.
  expect(creatable(20, shape)).toBe(true);
});

/** What pmdoc's `ContentSince` answers for each file of the corpus
 *  (`TestTheContentSinceGoldenIsCurrent` writes it). */
const CONTENT_SINCE = JSON.parse(
  readFileSync(new URL("content-since.json", CONTENT_SHAPES_CORPUS), "utf8")
) as { file: string; content_since: number }[];

/** Each block of the corpus's types holding paragraphs alone, and a decision, whose own rule is
 *  `block+`, holding a list: content no `content_versions` entry declares, which `ContentSince`
 *  reads as 0. The golden holds no such file, so this is the other side of the row. */
const PARAGRAPHS_ONLY = [
  ":::requirement{#r-paragraphs}\nThe first paragraph.\n\nThe second paragraph.\n:::",
  ":::check{#c-paragraphs}\nThe check's paragraph.\n:::",
  ":::plan_task{#t-paragraphs}\nThe task's paragraph.\n:::",
  "::::decision{#d-paragraphs}\nThe decision.\n\n- An option the decision lists.\n\n:::reading{#rd-paragraphs-decision}\nThe reading's paragraph.\n:::\n::::",
  "::::ask{#q-paragraphs}\nWhich one?\n\n- One\n- Two\n\n:::reading{#rd-paragraphs-ask}\nThe reading's paragraph.\n:::\n::::",
].join("\n\n");

test("holdsWidenedContent agrees with pmdoc.ContentSince over the content-versions corpus", async () => {
  const { parseMarkdown } = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const files = new Map(corpusFiles().map((file) => [file.name, file.markdown]));
  expect(CONTENT_SINCE.map((entry) => entry.file).sort()).toEqual([...files.keys()]);
  const judged = CONTENT_SINCE.map((entry) => [
    entry.file,
    holdsWidenedContent(serverBlockSchema, parseMarkdown(files.get(entry.file) ?? "")),
  ]);
  expect(judged).toEqual(CONTENT_SINCE.map((entry) => [entry.file, entry.content_since > 0]));
  expect(holdsWidenedContent(serverBlockSchema, parseMarkdown(PARAGRAPHS_ONLY))).toBe(false);
});
