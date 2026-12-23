import { expect, test } from "bun:test";
import {
  DOMSerializer,
  type DocumentJSON,
  documentFromJSON,
  drawDisplayTree,
  isTaskFormCommentParagraph,
  type ProseMirrorNode,
} from "@legion/proof-editor/display";
import { Fragment } from "@milkdown/kit/prose/model";
import {
  AllSelection,
  NodeSelection,
  type Selection,
  TextSelection,
} from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import type { Window } from "happy-dom";
import { prosemirrorToYXmlFragment, yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import * as Y from "yjs";
import { changesOnlyDerived } from "../src/sync-wire";
import {
  TASK_FORM_COMMENT_CLASS,
  TASK_FORM_COMMENT_SELECTED_CLASS,
  taskFormCommentKey,
} from "../src/task-form-comment-plugin";
import { withDomWindow } from "./dom-window";
import { typeText, withMarksEditor } from "./marks-editor";
import { placeCaret } from "./paste";
import {
  type Fixture,
  fixtureSchema,
  fixtures,
  nearFixtures,
  parseFixture,
} from "./task-form-fixtures";
import { withTwoEditors } from "./two-editors";

const COMMENT = "<!-- -->";

function fixtureNamed(name: string): Fixture {
  const found =
    fixtures.find((fixture) => fixture.name === name) ??
    nearFixtures.find((fixture) => fixture.name === name);
  if (found === undefined || !("pm_json" in found)) {
    throw new Error(`pmdoc's generator records no tree named ${name}: run gen/gen.ts`);
  }
  return found;
}

const trees = new Map<string, ProseMirrorNode>();

function tree(name: string): ProseMirrorNode {
  const read = trees.get(name) ?? parseFixture(fixtureNamed(name).markdown);
  trees.set(name, read);
  return read;
}

const FIXTURES = [
  "task-form-checked-heading",
  "task-form-checked-quote",
  "task-form-unchecked-heading",
  "task-form-unchecked-quote",
  "task-form-nested-task-checked",
  "task-form-nested-task-unchecked",
  "inline-drawing-other-checked",
  "inline-drawing-other-unchecked",
  "inline-drawing-before-checked",
  "inline-drawing-before-unchecked",
  "inline-drawing-after-checked",
  "inline-drawing-after-unchecked",
  "inline-two-spaces",
  "inline-drawing-later-checked",
  "inline-drawing-later-unchecked",
  "inline-drawing-plain-item",
  "inline-drawing-plain-paragraph",
  "hard-break-before-inline-html-then-a-paragraph",
];

function checkedTask() {
  const doc = tree("task-form-checked-heading");
  const list = doc.child(0);
  const task = list.child(0);
  return { doc, list, task, comment: task.child(0), heading: task.child(1) };
}

function inTaskList(item: ProseMirrorNode): ProseMirrorNode {
  const { doc, list } = checkedTask();
  return doc.copy(Fragment.from(list.copy(Fragment.from(item))));
}

function words(): ProseMirrorNode {
  return tree("inline-drawing-later-checked").child(0).child(0).child(0);
}

function ownParagraphInPlainItem(): ProseMirrorNode {
  const { task } = checkedTask();
  return inTaskList(task.type.create({ ...task.attrs, checked: null }, task.content, task.marks));
}

function ownParagraphLater(): ProseMirrorNode {
  const { task, comment, heading } = checkedTask();
  return inTaskList(task.copy(Fragment.from([words(), comment, heading])));
}

function ownParagraphCut(): ProseMirrorNode {
  const { doc, comment } = checkedTask();
  return doc.copy(Fragment.from(comment));
}

const html = (value: string) => `html ${JSON.stringify(value)}`;
const text = (value: string) => `text ${JSON.stringify(value)}`;

interface Occurrence {
  readonly parent: string;
  readonly checked?: boolean | null;
  readonly index: number;
  readonly inline: readonly string[];
  readonly taken: boolean;
}

function inItem(
  checked: boolean | null,
  index: number,
  inline: readonly string[],
  taken: boolean
): Occurrence {
  return { parent: "list_item", checked, index, inline, taken };
}

interface Case {
  readonly name: string;
  readonly build: () => ProseMirrorNode;
  readonly occurrences: readonly Occurrence[];
}

const STATES = [
  ["checked", true],
  ["unchecked", false],
] as const;

const CASES: readonly Case[] = [
  ...STATES.flatMap(([state, checked]) =>
    ["heading", "quote"].map(
      (block): Case => ({
        name: `exact sole atom, ${state}, before a ${block}`,
        build: () => tree(`task-form-${state}-${block}`),
        occurrences: [inItem(checked, 0, [html(COMMENT)], true)],
      })
    )
  ),
  ...STATES.map(
    ([state, checked]): Case => ({
      name: `exact sole atom, nested task, outer task ${state}`,
      build: () => tree(`task-form-nested-task-${state}`),
      occurrences: [
        inItem(checked, 0, [html(COMMENT)], true),
        inItem(!checked, 0, [html(COMMENT)], true),
      ],
    })
  ),
  ...STATES.flatMap(([state, checked]): Case[] => [
    {
      name: `different value, ${state}`,
      build: () => tree(`inline-drawing-other-${state}`),
      occurrences: [inItem(checked, 0, [html("<!-- c -->")], false)],
    },
    {
      name: `text before, ${state}`,
      build: () => tree(`inline-drawing-before-${state}`),
      occurrences: [inItem(checked, 0, [text("BEFORE "), html(COMMENT)], false)],
    },
    {
      name: `text after, ${state}`,
      build: () => tree(`inline-drawing-after-${state}`),
      occurrences: [inItem(checked, 0, [html(COMMENT), text(" AFTER")], false)],
    },
    {
      name: `later paragraph, ${state}`,
      build: () => tree(`inline-drawing-later-${state}`),
      occurrences: [inItem(checked, 1, [html(COMMENT)], false)],
    },
  ]),
  {
    name: "whitespace sibling",
    build: () => tree("inline-two-spaces"),
    occurrences: [inItem(true, 0, [text(" "), html(COMMENT)], false)],
  },
  {
    name: "hardbreak sibling",
    build: () => {
      const { task, comment } = checkedTask();
      const hardbreak = tree("hard-break-before-inline-html-then-a-paragraph").child(0).child(1);
      const paragraph = comment.copy(Fragment.from([comment.child(0), hardbreak]));
      return inTaskList(task.copy(task.content.replaceChild(0, paragraph)));
    },
    occurrences: [inItem(true, 0, [html(COMMENT), "hardbreak"], false)],
  },
  {
    name: "ordinary list item",
    build: () => tree("inline-drawing-plain-item"),
    occurrences: [inItem(null, 0, [html(COMMENT)], false)],
  },
  {
    name: "ordinary list item, the task's own paragraph",
    build: ownParagraphInPlainItem,
    occurrences: [inItem(null, 0, [html(COMMENT)], false)],
  },
  {
    name: "later paragraph, the task's own paragraph",
    build: ownParagraphLater,
    occurrences: [inItem(true, 1, [html(COMMENT)], false)],
  },
  {
    name: "plain paragraph",
    build: () => tree("inline-drawing-plain-paragraph"),
    occurrences: [{ parent: "doc", index: 0, inline: [html(COMMENT)], taken: false }],
  },
  {
    name: "plain item inside task",
    build: () => {
      const { task } = checkedTask();
      const plainList = tree("inline-drawing-plain-item").child(0);
      return inTaskList(task.copy(Fragment.from([words(), plainList])));
    },
    occurrences: [inItem(null, 0, [html(COMMENT)], false)],
  },
  {
    name: "context-free extracted fragment, the task's own paragraph",
    build: ownParagraphCut,
    occurrences: [{ parent: "doc", index: 0, inline: [html(COMMENT)], taken: false }],
  },
];

function inlineName(node: ProseMirrorNode): string {
  if (node.isText) return text(node.text ?? "");
  if (node.type.name === "html") return html(String(node.attrs.value));
  return node.type.name;
}

function occurrencesOf(doc: ProseMirrorNode): Occurrence[] {
  const found: Occurrence[] = [];
  doc.descendants((node, _pos, parent, index) => {
    if (node.type.name !== "paragraph") return true;
    const inline: string[] = [];
    node.forEach((child) => {
      inline.push(inlineName(child));
    });
    const taken = isTaskFormCommentParagraph(node, parent, index);
    if (taken || inline.some((name) => name.startsWith("html "))) {
      const checked = parent?.attrs.checked;
      found.push({ parent: parent?.type.name ?? "none", checked, index, inline, taken });
    }
    return false;
  });
  return found;
}

function takenContentPaths(node: ProseMirrorNode, path = "$"): string[] {
  const paths: string[] = [];
  node.forEach((child, _offset, index) => {
    const at = `${path}.content.${index}`;
    if (isTaskFormCommentParagraph(child, node, index)) paths.push(`${at}.content`);
    paths.push(...takenContentPaths(child, at));
  });
  return paths;
}

function opensWithFormComment(item: DocumentJSON): boolean {
  const [first] = item.content ?? [];
  return (
    item.type === "list_item" &&
    typeof item.attrs?.checked === "boolean" &&
    first?.type === "paragraph" &&
    first.content?.length === 1 &&
    first.content[0]?.type === "html" &&
    first.content[0].attrs?.value === COMMENT
  );
}

function withoutFormComments(json: DocumentJSON): DocumentJSON {
  if (json.content === undefined) return json;
  const content = json.content.map(withoutFormComments);
  if (opensWithFormComment(json)) {
    const [first, ...rest] = content;
    return { ...json, content: [{ type: first.type, attrs: first.attrs }, ...rest] };
  }
  return { ...json, content };
}

function differences(a: unknown, b: unknown, path = "$"): string[] {
  if (Bun.deepEquals(a, b, true)) return [];
  if (
    typeof a !== "object" ||
    typeof b !== "object" ||
    a === null ||
    b === null ||
    Array.isArray(a) !== Array.isArray(b) ||
    (Array.isArray(a) && Array.isArray(b) && a.length !== b.length)
  ) {
    return [path];
  }
  const left = a as Record<string, unknown>;
  const right = b as Record<string, unknown>;
  const keys = new Set([...Object.keys(left), ...Object.keys(right)]);
  return [...keys].flatMap((key) => differences(left[key], right[key], `${path}.${key}`));
}

function isNode(input: ProseMirrorNode | DocumentJSON): input is ProseMirrorNode {
  return typeof input.type !== "string";
}

type Draw = typeof drawDisplayTree;

function drawKeeping(
  window: Window,
  input: ProseMirrorNode | DocumentJSON,
  draw: Draw = drawDisplayTree,
  serializer?: DOMSerializer
): { html: string; text: string; kept: boolean } {
  const document = window.document as unknown as Document;
  const read = () => (isNode(input) ? input.toJSON() : structuredClone(input));
  const before = read();
  const host = document.createElement("div");
  host.appendChild(draw(input, { document, schema: fixtureSchema, serializer }));
  return {
    html: host.innerHTML,
    text: host.textContent ?? "",
    kept: Bun.deepEquals(read(), before, true),
  };
}

function referenceHTML(window: Window, json: DocumentJSON): string {
  const document = window.document as unknown as Document;
  const host = document.createElement("div");
  const doc = documentFromJSON(fixtureSchema, json);
  host.appendChild(
    DOMSerializer.fromSchema(fixtureSchema).serializeFragment(doc.content, { document })
  );
  return host.innerHTML;
}

const deletingFromJSON: Draw = (input, options) => {
  const take = (json: DocumentJSON) => {
    const [first] = json.content ?? [];
    if (first !== undefined && opensWithFormComment(json)) {
      Reflect.deleteProperty(first, "content");
    }
    for (const child of json.content ?? []) take(child);
  };
  if (!isNode(input)) take(input);
  return drawDisplayTree(input, options);
};

const deletingFromNode: Draw = (input, options) => {
  if (isNode(input)) {
    const paragraphs: ProseMirrorNode[] = [];
    input.descendants((node, _pos, parent, index) => {
      if (isTaskFormCommentParagraph(node, parent, index)) paragraphs.push(node);
    });
    for (const paragraph of paragraphs) {
      (paragraph.content.content as ProseMirrorNode[]).splice(0);
    }
  }
  return drawDisplayTree(input, options);
};

for (const name of FIXTURES) {
  test(`task form comment/fixture/${name}: the engine reads it as the generator recorded it`, () => {
    expect(tree(name).toJSON()).toEqual(fixtureNamed(name).pm_json);
  });
}

for (const { name, build, occurrences } of CASES) {
  test(`task form comment/predicate/${name}`, () => {
    expect(occurrencesOf(build())).toEqual([...occurrences]);
  });
}

test("task form comment/predicate/reads the nodes it is handed and changes none", () => {
  for (const { name, build } of CASES) {
    const doc = build();
    const before = doc.toJSON();
    const properties = () => {
      const names = [Object.getOwnPropertyNames(doc)];
      doc.descendants((node) => {
        names.push(Object.getOwnPropertyNames(node));
      });
      return names;
    };
    const own = properties();
    doc.descendants((node, _pos, parent, index) => {
      isTaskFormCommentParagraph(node, parent, index);
    });
    expect(doc.toJSON(), name).toEqual(before);
    expect(properties(), name).toEqual(own);
  }
});

test("task form comment/predicate/context-free extracted fragment: the task's own paragraph with no parent, or with one that does not hold it, is not taken", () => {
  const { comment, task } = checkedTask();
  expect(isTaskFormCommentParagraph(comment, task, 0), "in its own task").toBe(true);
  expect(isTaskFormCommentParagraph(comment, null, 0), "with no parent").toBe(false);
  const cut: boolean[] = [];
  Fragment.from(comment).forEach((node, _offset, index) => {
    cut.push(isTaskFormCommentParagraph(node, null, index));
  });
  expect(cut, "as a fragment of its own").toEqual([false]);
  const other = tree("task-form-unchecked-heading").child(0).child(0);
  expect(isTaskFormCommentParagraph(comment, other, 0), "under another task").toBe(false);
  expect(isTaskFormCommentParagraph(comment, task, 1), "at another index").toBe(false);
});

for (const { name, build } of CASES) {
  test(`task form comment/expected copy/${name}: differs from the tree by the comment of each paragraph the predicate takes alone`, () => {
    const doc = build();
    const json = doc.toJSON() as DocumentJSON;
    expect(differences(json, withoutFormComments(json))).toEqual(takenContentPaths(doc));
  });

  test(`task form comment/drawDisplayTree/${name}: the tree it is handed, JSON or a node, reads the same after the draw`, async () => {
    await withDomWindow((window) => {
      const doc = build();
      expect(drawKeeping(window, doc.toJSON() as DocumentJSON).kept, "JSON").toBe(true);
      expect(drawKeeping(window, doc).kept, "node").toBe(true);
    });
  });
}

for (const { name, build, occurrences } of CASES) {
  const hides = occurrences.some(({ taken }) => taken);
  const drawing = hides ? "the task with its comment hidden" : "the tree with its comments kept";
  test(`task form comment/drawDisplayTree/${name}: draws ${drawing}`, async () => {
    await withDomWindow((window) => {
      const doc = build();
      const json = doc.toJSON() as DocumentJSON;
      const want = referenceHTML(window, withoutFormComments(json));
      for (const [form, input] of [
        ["JSON", json],
        ["node", doc],
      ] as const) {
        const drawn = drawKeeping(window, input);
        expect(drawn.html, form).toBe(want);
        if (hides) continue;
        for (const entry of occurrences.flatMap(({ inline }) => inline)) {
          if (!entry.startsWith("html ")) continue;
          const value = JSON.parse(entry.slice("html ".length));
          expect(drawn.text, `${form} shows ${entry}`).toContain(value);
        }
      }
    });
  });
}

for (const [form, draw] of [
  ["JSON", deletingFromJSON],
  ["node", deletingFromNode],
] as const) {
  test(`task form comment/drawDisplayTree/mutant: a draw that deletes the comment from the ${form} it is handed draws the expected tree and fails the keeping check`, async () => {
    await withDomWindow((window) => {
      const read = parseFixture(fixtureNamed("task-form-checked-heading").markdown);
      const json = read.toJSON() as DocumentJSON;
      const want = referenceHTML(window, withoutFormComments(json));
      expect(want, "the expected drawing is not the tree's own").not.toBe(
        referenceHTML(window, json)
      );
      const drawn = drawKeeping(window, form === "JSON" ? structuredClone(json) : read, draw);
      expect(drawn.html, "what the mutant draws").toBe(want);
      expect(drawn.kept, "the keeping check").toBe(false);
    });
  });
}

const SHARING = [
  ["ordinary list item", ownParagraphInPlainItem],
  ["later paragraph", ownParagraphLater],
  ["context-free extracted fragment", ownParagraphCut],
] as const;

function judged(doc: ProseMirrorNode, paragraph: ProseMirrorNode): boolean[] {
  const answers: boolean[] = [];
  doc.descendants((node, _pos, parent, index) => {
    if (node === paragraph) answers.push(isTaskFormCommentParagraph(node, parent, index));
  });
  return answers;
}

for (const [place, build] of SHARING) {
  for (const qualifyingFirst of [true, false]) {
    const order = qualifyingFirst ? "the task first" : `the ${place} first`;
    const documents = (): [ProseMirrorNode, boolean][] => {
      const pair: [ProseMirrorNode, boolean][] = [
        [checkedTask().doc, true],
        [build(), false],
      ];
      return qualifyingFirst ? pair : pair.reverse();
    };

    test(`task form comment/reuse/${place}, ${order}: the predicate judges the one paragraph node by where it stands`, () => {
      const { comment } = checkedTask();
      for (const [doc, form] of documents()) {
        expect(judged(doc, comment)).toEqual([form]);
      }
    });

    test(`task form comment/reuse/${place}, ${order}: drawDisplayTree with one serializer keeps both trees`, async () => {
      await withDomWindow((window) => {
        const serializer = DOMSerializer.fromSchema(fixtureSchema);
        for (const [doc] of documents()) {
          expect(drawKeeping(window, doc, drawDisplayTree, serializer).kept).toBe(true);
        }
      });
    });

    test(`task form comment/reuse/${place}, ${order}: drawDisplayTree with one serializer draws each tree by where the paragraph stands`, async () => {
      await withDomWindow((window) => {
        const serializer = DOMSerializer.fromSchema(fixtureSchema);
        for (const [doc, form] of documents()) {
          const want = referenceHTML(window, withoutFormComments(doc.toJSON() as DocumentJSON));
          const drawn = drawKeeping(window, doc, drawDisplayTree, serializer);
          expect(drawn.html, form ? "the task" : `the ${place}`).toBe(want);
        }
      });
    });
  }
}

function commentElements(view: EditorView): Element[] {
  return Array.from(view.dom.querySelectorAll('span[data-type="html"]'));
}

function hiddenElements(view: EditorView): Element[] {
  return Array.from(view.dom.querySelectorAll(`.${TASK_FORM_COMMENT_CLASS}`));
}

function selectedElements(view: EditorView): Element[] {
  return Array.from(view.dom.querySelectorAll(`.${TASK_FORM_COMMENT_SELECTED_CLASS}`));
}

function sharedDocument(doc: ProseMirrorNode): Y.Doc {
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(doc, ydoc.getXmlFragment("prosemirror"));
  return ydoc;
}

function formParagraph(doc: ProseMirrorNode): { item: number; paragraph: number } {
  let found: { item: number; paragraph: number } | undefined;
  doc.descendants((node, position, parent, index) => {
    if (found === undefined && isTaskFormCommentParagraph(node, parent, index)) {
      found = { item: position - 1, paragraph: position };
    }
    return found === undefined && !node.isTextblock;
  });
  if (found === undefined) throw new Error("the document holds no paragraph of the task form");
  return found;
}

const FORMS = [
  "task-form-checked-heading",
  "task-form-unchecked-heading",
  "task-form-checked-quote",
  "task-form-unchecked-quote",
  "task-form-nested-task-checked",
  "task-form-nested-task-unchecked",
] as const;

const SINGLE_FORMS = FORMS.slice(0, 4);

for (const { name, build, occurrences } of CASES) {
  test(`task form comment/live/${name}: the editor hides the comment of each paragraph the predicate takes, and draws every other comment`, async () => {
    await withMarksEditor(sharedDocument(build()), ({ view }) => {
      expect(occurrencesOf(view.state.doc), "the paragraphs the editor holds").toEqual([
        ...occurrences,
      ]);
      const hidden = hiddenElements(view);
      expect(hidden).toHaveLength(occurrences.filter(({ taken }) => taken).length);
      for (const element of hidden) {
        expect(element.getAttribute("data-type")).toBe("html");
        expect(element.getAttribute("data-value")).toBe(COMMENT);
        expect(element.textContent).toBe(COMMENT);
      }
      const values = occurrences
        .flatMap(({ inline }) => inline)
        .filter((entry) => entry.startsWith("html "))
        .map((entry) => JSON.parse(entry.slice("html ".length)));
      expect(commentElements(view).map((element) => element.getAttribute("data-value"))).toEqual(
        values
      );
    });
  });
}

function blockShape(doc: ProseMirrorNode): string[] {
  const shape: string[] = [];
  doc.descendants((node) => {
    if (node.isInline) return false;
    const checked = node.type.name === "list_item" ? ` ${String(node.attrs.checked)}` : "";
    shape.push(`${node.type.name}${checked}`);
    return true;
  });
  return shape;
}

for (const name of FORMS) {
  test(`task form comment/live/${name}: installing the plugin and drawing it changes neither the document, its Yjs fragment nor its Markdown`, async () => {
    const ydoc = sharedDocument(tree(name));
    const fragment = ydoc.getXmlFragment("prosemirror");
    const written: Y.Transaction[] = [];
    ydoc.on("afterTransaction", (transaction: Y.Transaction) => {
      if (transaction.changed.size > 0) written.push(transaction);
    });
    await withMarksEditor(ydoc, ({ handle, view }) => {
      expect(hiddenElements(view).length).toBeGreaterThan(0);
      view.dispatch(view.state.tr.setSelection(TextSelection.atStart(view.state.doc)));
      expect(written.every(changesOnlyDerived), "the editor's writes as it loaded").toBe(true);
      const doc = view.state.doc.toJSON();
      const shared = yXmlFragmentToProseMirrorRootNode(fragment, view.state.schema).toJSON();
      expect(doc, "the editor's document is the shared one").toEqual(shared);
      expect(blockShape(view.state.doc), "the blocks and task states it was seeded with").toEqual(
        blockShape(tree(name))
      );
      expect(occurrencesOf(view.state.doc)).toEqual(occurrencesOf(tree(name)));
      const stored = fragment.toString();
      const markdown = handle.getMarkdown();
      view.dispatch(view.state.tr.setSelection(TextSelection.atEnd(view.state.doc)));
      expect(hiddenElements(view).length).toBeGreaterThan(0);
      expect(view.state.doc.toJSON()).toEqual(doc);
      expect(handle.getMarkdown()).toBe(markdown);
      expect(fragment.toString()).toBe(stored);
    });
  });
}

for (const name of SINGLE_FORMS) {
  for (const side of ["before", "after"] as const) {
    test(`task form comment/live/${name}: words typed ${side} the comment show it, and taking them out hides it again, with the document and the Markdown as they were`, async () => {
      await withMarksEditor(sharedDocument(tree(name)), ({ handle, view }) => {
        const doc = view.state.doc.toJSON();
        const markdown = handle.getMarkdown();
        const { paragraph } = formParagraph(view.state.doc);
        const at = paragraph + (side === "before" ? 1 : 2);
        placeCaret(view, at);
        typeText(view, "WORD");
        const words = view.state.doc.nodeAt(paragraph)?.textContent;
        expect(words, "the paragraph holds the words").toBe("WORD");
        expect(hiddenElements(view), "the comment is no longer alone").toHaveLength(0);
        expect(commentElements(view).map((element) => element.textContent)).toEqual([COMMENT]);

        view.dispatch(view.state.tr.delete(at, at + "WORD".length));
        expect(hiddenElements(view), "the comment is alone again").toHaveLength(1);
        expect(view.state.doc.toJSON()).toEqual(doc);
        expect(handle.getMarkdown()).toBe(markdown);
      });
    });

    test(`task form comment/live/${name}: words another editor types ${side} the comment show it, and taking them out hides it again`, async () => {
      await withTwoEditors(fixtureNamed(name).markdown, ({ alice, bob, sync }) => {
        const doc = alice.state.doc.toJSON();
        expect(hiddenElements(alice)).toHaveLength(1);
        const { paragraph } = formParagraph(bob.state.doc);
        const at = paragraph + (side === "before" ? 1 : 2);
        bob.dispatch(bob.state.tr.insertText("WORD", at));
        sync();
        expect(alice.state.doc.nodeAt(paragraph)?.textContent, "the words reached alice").toBe(
          "WORD"
        );
        expect(hiddenElements(alice)).toHaveLength(0);
        bob.dispatch(bob.state.tr.delete(at, at + "WORD".length));
        sync();
        expect(hiddenElements(alice)).toHaveLength(1);
        expect(alice.state.doc.toJSON()).toEqual(doc);
      });
    });
  }

  test(`task form comment/live/${name}: the comment shows while its item is no task, and hides again in either state`, async () => {
    await withMarksEditor(sharedDocument(tree(name)), ({ handle, view }) => {
      const markdown = handle.getMarkdown();
      const { item } = formParagraph(view.state.doc);
      const checked = view.state.doc.nodeAt(item)?.attrs.checked;
      expect(typeof checked).toBe("boolean");
      const shown: number[] = [];
      for (const state of [null, !checked, checked]) {
        view.dispatch(view.state.tr.setNodeAttribute(item, "checked", state));
        shown.push(hiddenElements(view).length);
        expect(commentElements(view)).toHaveLength(1);
      }
      expect(shown, "hidden while a plain item, then a task each way").toEqual([0, 1, 1]);
      expect(handle.getMarkdown()).toBe(markdown);
    });
  });
}

for (const name of ["task-form-nested-task-checked", "task-form-nested-task-unchecked"]) {
  test(`task form comment/live/${name}: each task's paragraph is judged by its own item, whatever the other's state`, async () => {
    await withMarksEditor(sharedDocument(tree(name)), ({ view }) => {
      expect(hiddenElements(view)).toHaveLength(2);
      const items: number[] = [];
      view.state.doc.descendants((node, position) => {
        if (node.type.name === "list_item") items.push(position);
      });
      const [outer, inner] = items;
      if (outer === undefined || inner === undefined)
        throw new Error(`${name} holds no inner task`);
      const outerChecked = view.state.doc.nodeAt(outer)?.attrs.checked;
      view.dispatch(view.state.tr.setNodeAttribute(inner, "checked", null));
      expect(hiddenElements(view), "the inner item is plain").toHaveLength(1);
      view.dispatch(view.state.tr.setNodeAttribute(outer, "checked", !outerChecked));
      expect(hiddenElements(view), "the outer task's state changed").toHaveLength(1);
      view.dispatch(view.state.tr.setNodeAttribute(outer, "checked", null));
      expect(hiddenElements(view), "both items are plain").toHaveLength(0);
      view.dispatch(view.state.tr.setNodeAttribute(inner, "checked", true));
      expect(hiddenElements(view), "the inner item is a task in a plain item").toHaveLength(1);
    });
  });
}

test("task form comment/live/a transaction that changes no document keeps the set, and each change of the document builds it again", async () => {
  await withMarksEditor(sharedDocument(tree("task-form-checked-heading")), ({ view }) => {
    const drawn = taskFormCommentKey.getState(view.state);
    const where = drawn?.find().map(({ from, to }) => [from, to]);
    expect(where).toHaveLength(1);
    view.dispatch(view.state.tr.setSelection(TextSelection.atEnd(view.state.doc)));
    expect(taskFormCommentKey.getState(view.state), "a move of the selection").toBe(drawn);
    view.dispatch(view.state.tr.insertText("!", view.state.selection.from));
    const rebuilt = taskFormCommentKey.getState(view.state);
    expect(rebuilt, "a change of the heading").not.toBe(drawn);
    expect(rebuilt?.find().map(({ from, to }) => [from, to])).toEqual(where);
  });
});

function firstNode(
  doc: ProseMirrorNode,
  wanted: (node: ProseMirrorNode) => boolean,
  past = -1
): { from: number; to: number } {
  let found: { from: number; to: number } | undefined;
  doc.descendants((node, position) => {
    if (found === undefined && position > past && wanted(node)) {
      found = { from: position, to: position + node.nodeSize };
    }
    return found === undefined;
  });
  if (found === undefined) throw new Error("the document holds no node the row looks for");
  return found;
}

for (const name of SINGLE_FORMS) {
  test(`task form comment/live/${name}: a node or text selection that covers the hidden comment marks its element as selected, and an empty caret or a selection elsewhere marks none`, async () => {
    await withMarksEditor(sharedDocument(tree(name)), ({ handle, view }) => {
      const doc = view.state.doc.toJSON();
      const markdown = handle.getMarkdown();
      const drawn = taskFormCommentKey.getState(view.state);
      const { paragraph } = formParagraph(view.state.doc);
      const before = paragraph + 1;
      const after = paragraph + 2;
      const words = firstNode(view.state.doc, (node) => node.isText, after);
      const at = view.state.doc;
      const selections: [what: string, selection: Selection, marked: boolean][] = [
        ["the caret before the comment", TextSelection.create(at, before), false],
        ["the caret after the comment", TextSelection.create(at, after), false],
        ["a node selection of the comment", NodeSelection.create(at, before), true],
        ["a text selection over the comment", TextSelection.create(at, before, after), true],
        [
          "a text selection from before the comment into the block after it",
          TextSelection.create(at, before, words.to),
          true,
        ],
        [
          "a text selection in the block after it",
          TextSelection.create(at, words.from, words.to),
          false,
        ],
      ];
      for (const [what, selection, marked] of selections) {
        view.dispatch(view.state.tr.setSelection(selection));
        expect(
          selectedElements(view).map((element) =>
            element.classList.contains(TASK_FORM_COMMENT_CLASS)
          ),
          what
        ).toEqual(marked ? [true] : []);
        expect(hiddenElements(view), `${what}: the comment stays hidden`).toHaveLength(1);
        expect(taskFormCommentKey.getState(view.state), `${what}: the hidden set`).toBe(drawn);
      }
      expect(view.state.doc.toJSON()).toEqual(doc);
      expect(handle.getMarkdown()).toBe(markdown);
    });
  });
}

for (const name of ["task-form-nested-task-checked", "task-form-nested-task-unchecked"]) {
  test(`task form comment/live/${name}: a selection of the whole document marks both hidden comments as selected`, async () => {
    await withMarksEditor(sharedDocument(tree(name)), ({ view }) => {
      view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
      expect(
        selectedElements(view).map((element) => element.classList.contains(TASK_FORM_COMMENT_CLASS))
      ).toEqual([true, true]);
    });
  });
}

for (const name of ["inline-drawing-before-checked", "inline-drawing-after-checked"]) {
  test(`task form comment/live/${name}: a node selection of a comment the editor draws marks no element as selected`, async () => {
    await withMarksEditor(sharedDocument(tree(name)), ({ view }) => {
      const comment = firstNode(view.state.doc, (node) => node.type.name === "html");
      view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, comment.from)));
      expect(hiddenElements(view), "the comment is drawn").toHaveLength(0);
      expect(selectedElements(view)).toHaveLength(0);
    });
  });
}
