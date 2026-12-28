// The browser side of the shared block-id corpus: one duplicated-id rule in Go and in the browser
// editor, read from the one case file both suites read
// (packages/envoy/internal/dispatch/pmdoc/testdata/block-id-corpus.json, whose "about" says what
// each field holds). Each case gives the document before a change, with each block's id, and the
// id every block holds after it; each side makes that change with its own edits and reads the
// same answer, and neither side reads the other's output. The Go side is
// packages/envoy/internal/dispatch/docs/block_id_corpus_test.go.
//
// A browser form is data: its steps name blocks by the labels the case gives them, and this
// runner drives them through real transactions in the harness the form names: an `EditorState`
// carrying `createBlockIdsPlugin()`, as src/tests/block-ids.test.ts drives one, unless the form
// names `editor-view` - an `EditorView` over the case's state in happy-dom, with the transfer
// classifier beside the block-id plugin, since a paste reaches the plugin only through the
// view's clipboard props and a cut only through the classifier's - or `marks-editor`, the real
// editor (`withMarksEditor`), whose copy writes its plain text as Markdown and whose paste parses
// it, and which runs prosemirror-history. The last row holds the runner to having run every
// browser form of the corpus.
import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { splitBlock } from "@milkdown/kit/prose/commands";
import { GapCursor } from "@milkdown/kit/prose/gapcursor";
import { closeHistory } from "@milkdown/kit/prose/history";
import { Fragment, type Node as ProseMirrorNode, Slice } from "@milkdown/kit/prose/model";
import {
  EditorState,
  NodeSelection,
  type Selection,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import { EditorView } from "@milkdown/kit/prose/view";
import {
  BLOCK_ID_ATTR,
  blockIdOf,
  isIdentifiedBlock,
  setBlockIdGenerator,
} from "../src/editor/schema/block-ids.js";
import { createBlockIdsPlugin } from "../src/editor/schema/block-ids-plugin.js";
import { createHeadlessProof } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { withDomWindow } from "./dom-window";
import { withMarksEditor } from "./marks-editor";
import { type Clipboard, copySelection, pasteEvent, withHTMLElementGlobal } from "./paste";

/** The case file both sides read. */
const CORPUS_PATH = new URL(
  "../../envoy/internal/dispatch/pmdoc/testdata/block-id-corpus.json",
  import.meta.url
);

/** The transfer classifier the editor runs before the block-id plugin (src/transfers.ts), for the
 *  `editor-view` harness. It is imported where it loads, not statically: the Verification document
 *  runs this file unchanged against a base whose editor has no such module, and there the
 *  block-id plugin runs alone, as that editor runs it. */
const createTransfersPlugin = await import("../src/transfers.js").then(
  (module) => module.createTransfersPlugin,
  () => undefined
);

/** The kinds of change the spec's Design names for the shared corpus, each of which at least one
 *  browser form stands for, as packages/envoy/internal/dispatch/docs/block_id_corpus_test.go
 *  holds the Go forms to: a corpus that lost a kind on one side would still pass every case it
 *  kept, so the inventory is asserted beside the cases. The one-side cases name kinds of their own
 *  (an upload, a settlement, a paste), which are no part of this list. */
const KINDS: readonly string[] = [
  "copy-above",
  "copy-below",
  "copy-far",
  "copy-equal",
  "copy-with-a-difference",
  "split-start",
  "split-middle",
  "split-end",
  "split-by-blocks",
  "split-by-split-block",
  "move",
  "two-equal-edit-one",
  "two-equal-delete-one",
  "two-equal-copy-between",
  "delete-reinsert-typed",
  "delete-reinsert-ordinary",
  "list-item-copy",
  "list-item-move",
  "batch",
];

/** A block of the document before the change: where it stands, what it holds, and the label the
 *  forms address it by, which is also its id unless it names one of its own. */
interface CorpusLabel {
  attrs?: Record<string, unknown>;
  id?: string;
  label: string;
  path: number[];
  text: string;
  type: string;
}

/** A block of the document after the change: where it stands, what it holds, and the label whose
 *  id it keeps, or "new" for an id of its own. */
interface CorpusWant {
  id: string;
  path: number[];
  text: string;
  type: string;
}

/** A node a step carries: a block it inserts, pastes or loads. */
interface CorpusNode {
  attrs?: Record<string, unknown>;
  children?: CorpusNode[];
  text?: string;
  type: string;
}

/** Where a step puts what it carries. */
type CorpusWhere = { after: string } | { before: string } | { at: "end" | "start" };

interface CorpusStep {
  /** The text a `split-block` splits after. */
  after?: string;
  /** The blocks the document holds right after this step. */
  after_step?: CorpusWant[];
  /** A block named by its place, for one whose id the change minted. */
  at?: { path: number[] };
  /** Where a `cut-text` or `copy-text` selection starts: a block's label and an offset into its
   *  text. */
  from?: { block: string; offset: number };
  /** Where a `cut-text` or `copy-text` selection ends. */
  to?: { block: string; offset: number };
  block?: string;
  blocks?: string[];
  keys?: string;
  node?: CorpusNode;
  nodes?: CorpusNode[];
  /** The offset a `split-block` splits at. */
  offset?: number;
  one_transaction?: boolean;
  op: string;
  /** What a paste is written over. */
  over?: { block?: string; path?: number[]; text?: string };
  /** The text an `insert-text` writes over, at its place. */
  replaces?: string;
  text?: string;
  where?: CorpusWhere;
}

interface CorpusForm {
  harness?: "editor-view" | "marks-editor";
  name: string;
  says: string;
  steps: CorpusStep[];
}

interface CorpusCase {
  after: CorpusWant[];
  before: { blocks: CorpusLabel[]; markdown: string };
  browser: CorpusForm[];
  change: string;
  go: unknown[];
  kinds: string[];
  name: string;
  only?: "browser" | "go";
}

interface Corpus {
  about: string[];
  cases: CorpusCase[];
}

const corpus: Corpus = JSON.parse(readFileSync(CORPUS_PATH, "utf8"));

const { schema } = await createHeadlessProof({ blockSchema: serverBlockSchema });

/** The id each label stands for: the label itself, unless the case gives that block an id of its
 *  own, which is how a case about a repeat puts one id on two blocks. */
function idsByLabel(oneCase: CorpusCase): Map<string, string> {
  const ids = new Map<string, string>();
  for (const block of oneCase.before.blocks) ids.set(block.label, block.id ?? block.label);
  return ids;
}

/** The node a case's `before` block stands for, with the blocks the case nests under it. */
function nodeOfLabel(oneCase: CorpusCase, block: CorpusLabel): ProseMirrorNode {
  const children = oneCase.before.blocks.filter(
    (other) =>
      other.path.length === block.path.length + 1 &&
      block.path.every((step, index) => other.path[index] === step)
  );
  const attrs = { ...(block.attrs ?? {}), [BLOCK_ID_ATTR]: block.id ?? block.label };
  if (children.length > 0) {
    return schema.nodes[block.type].create(
      attrs,
      children.map((child) => nodeOfLabel(oneCase, child))
    );
  }
  return schema.nodes[block.type].create(attrs, block.text === "" ? null : schema.text(block.text));
}

/** The document before the change, built from the case's blocks so that each block's id is the
 *  label the forms address it by. */
function documentOf(oneCase: CorpusCase): ProseMirrorNode {
  const top = oneCase.before.blocks.filter((block) => block.path.length === 1);
  return schema.nodes.doc.create(
    null,
    top.map((block) => nodeOfLabel(oneCase, block))
  );
}

/** The node a step carries. */
function nodeOf(spec: CorpusNode): ProseMirrorNode {
  const attrs = spec.attrs ?? {};
  if (spec.children !== undefined) {
    return schema.nodes[spec.type].create(attrs, spec.children.map(nodeOf));
  }
  return schema.nodes[spec.type].create(
    attrs,
    spec.text === undefined || spec.text === "" ? null : schema.text(spec.text)
  );
}

/** One block of the document the runner read: where it stands, its type, the text a textblock
 *  holds with the whitespace at its ends trimmed, and its id. A block whose content is blocks
 *  holds no text of its own here, as the case file writes it. */
interface FoundBlock {
  id: string | null;
  path: number[];
  text: string;
  type: string;
}

/** Every identified block of `doc`, in document order. */
function everyBlock(doc: ProseMirrorNode): FoundBlock[] {
  const found: FoundBlock[] = [];
  const walk = (node: ProseMirrorNode, path: readonly number[]): void => {
    node.forEach((child, _offset, index) => {
      if (!isIdentifiedBlock(child)) return;
      const at = [...path, index];
      found.push({
        id: blockIdOf(child),
        path: at,
        text: child.isTextblock ? child.textContent.trim() : "",
        type: child.type.name,
      });
      if (!child.isTextblock) walk(child, at);
    });
  };
  walk(doc, []);
  return found;
}

/** A block as a failure prints it: where it stands, what it is and what it holds. */
function shapeOf(block: { path: readonly number[]; text: string; type: string }): string {
  return `${block.path.join(".")} ${block.type} ${JSON.stringify(block.text.trim())}`;
}

/** Where the block at `path` stands, and the node there. The document itself stands at no
 *  position and its content starts at 0, which is what the -1 below spells. */
function blockAt(
  doc: ProseMirrorNode,
  path: readonly number[]
): { node: ProseMirrorNode; pos: number } {
  let node = doc;
  let pos = -1;
  for (const index of path) {
    if (index >= node.childCount) throw new Error(`no block at ${path.join(".")} of the document`);
    let at = pos + 1;
    for (let before = 0; before < index; before += 1) at += node.child(before).nodeSize;
    node = node.child(index);
    pos = at;
  }
  return { node, pos };
}

/** Where the block holding `id` stands, and the node there: its first holder in document order,
 *  which is the block a case addresses by that label. */
function blockOfId(doc: ProseMirrorNode, id: string): { node: ProseMirrorNode; pos: number } {
  let found: { node: ProseMirrorNode; pos: number } | undefined;
  doc.descendants((node, pos) => {
    if (found !== undefined) return false;
    if (isIdentifiedBlock(node) && blockIdOf(node) === id) found = { node, pos };
    return true;
  });
  if (found === undefined) throw new Error(`no block of the document holds the id ${id}`);
  return found;
}

/** Where a step's text stands inside the block holding `id`. */
function rangeOfText(doc: ProseMirrorNode, id: string, text: string): { from: number; to: number } {
  const { node, pos } = blockOfId(doc, id);
  const offset = node.textContent.indexOf(text);
  if (offset < 0) throw new Error(`the block ${id} does not hold the text ${JSON.stringify(text)}`);
  return { from: pos + 1 + offset, to: pos + 1 + offset + text.length };
}

/** Where a step puts what it carries, in `doc`. */
function placeOf(doc: ProseMirrorNode, where: CorpusWhere, ids: Map<string, string>): number {
  const idOf = (label: string): string => {
    const id = ids.get(label);
    if (id === undefined) throw new Error(`the case names no block ${label}`);
    return id;
  };
  if ("after" in where) {
    const { node, pos } = blockOfId(doc, idOf(where.after));
    return pos + node.nodeSize;
  }
  if ("before" in where) return blockOfId(doc, idOf(where.before)).pos;
  return where.at === "start" ? 0 : doc.content.size;
}

/**
 * Holds `doc` to the blocks `want` names: every one of them, in document order, with its path,
 * its type and its trimmed text, and with the id its case names - the id the named label held
 * before the change, or, for `new`, a non-empty id that is not in `named`, which holds each id a
 * label held and each id the form's steps carry (carriedIds). A block of the document
 * the list does not name fails here too, since the two lists are compared whole. After a change,
 * `distinct` also holds every id of the document to naming one block, which is the rule itself.
 */
function readsAs(
  doc: ProseMirrorNode,
  want: readonly CorpusWant[],
  ids: Map<string, string>,
  named: ReadonlySet<string>,
  where: string,
  distinct: boolean
): void {
  const found = everyBlock(doc);
  expect(found.map(shapeOf), `${where}: the blocks of the document`).toEqual(want.map(shapeOf));
  const held = new Set<string>();
  found.forEach((block, index) => {
    const wanted = want[index];
    const at = `${where}: the block ${shapeOf(block)}`;
    const id = block.id ?? "";
    expect(id, `${at} holds no id`).not.toBe("");
    if (distinct) {
      expect(held.has(id), `${at} holds ${id}, which another block holds too`).toBe(false);
    }
    held.add(id);
    if (wanted.id === "new") {
      expect(named.has(id), `${at} holds ${id}, an id the case names`).toBe(false);
      return;
    }
    const kept = ids.get(wanted.id);
    if (kept === undefined) throw new Error(`${at}: the case names no label ${wanted.id}`);
    expect(id, `${at} does not keep the id of ${wanted.id}`).toBe(kept);
  });
}

/** Every id the nodes a form's steps insert, paste or load carry: a block that keeps one keeps an
 *  id the case wrote, as surely as a label's, so it is no `new` block. */
function carriedIds(form: CorpusForm): Set<string> {
  const carried = new Set<string>();
  const read = (node: CorpusNode): void => {
    const id = node.attrs?.[BLOCK_ID_ATTR];
    if (typeof id === "string" && id !== "") carried.add(id);
    node.children?.forEach(read);
  };
  for (const step of form.steps) {
    if (step.node !== undefined) read(step.node);
    step.nodes?.forEach(read);
  }
  return carried;
}

/** A case's `before` block read as its `after` list reads one: before the change each block holds
 *  the id of its own label. */
function wantOfLabel(block: CorpusLabel): CorpusWant {
  return { id: block.label, path: block.path, text: block.text, type: block.type };
}

/** The editor a form runs in: its state, the way a transaction reaches it, and, in a harness with
 *  a view, the view and the keys the real editor reads. */
interface FormEditor {
  readonly state: EditorState;
  apply(tr: Transaction): void;
  readonly view: EditorView | null;
  press(keys: string): void;
}

/**
 * Runs `run` in the harness `form` names, over the case's document: the bare state of the
 * block-id plugin, an `EditorView` over it in happy-dom, or the real editor, into which the
 * case's document is loaded with `setDocumentJSON`, which keeps each block's id.
 */
async function inTheHarness(
  oneCase: CorpusCase,
  form: CorpusForm,
  run: (editor: FormEditor) => void
): Promise<void> {
  const doc = documentOf(oneCase);
  const noKeys = (): void => {
    throw new Error(`the form ${form.name} presses a key in a harness with no keymap`);
  };
  if (form.harness === undefined) {
    let state = EditorState.create({ schema, doc, plugins: [createBlockIdsPlugin()] });
    run({
      get state() {
        return state;
      },
      apply: (tr) => {
        state = state.apply(tr);
      },
      view: null,
      press: noKeys,
    });
    return;
  }
  if (form.harness === "editor-view") {
    await withDomWindow((window) => {
      const host = window.document.body.appendChild(window.document.createElement("div"));
      const view = new EditorView(host as unknown as HTMLElement, {
        state: EditorState.create({
          schema,
          doc,
          plugins: [
            ...(createTransfersPlugin === undefined ? [] : [createTransfersPlugin()]),
            createBlockIdsPlugin(),
          ],
        }),
      });
      try {
        run({
          get state() {
            return view.state;
          },
          apply: (tr) => view.dispatch(tr),
          view,
          press: noKeys,
        });
      } finally {
        view.destroy();
      }
    });
    return;
  }
  await withMarksEditor(
    "",
    ({ handle, press, view }) => {
      handle.setDocumentJSON(doc.toJSON() as Parameters<typeof handle.setDocumentJSON>[0]);
      run({
        get state() {
          return view.state;
        },
        apply: (tr) => view.dispatch(tr),
        view,
        press: (keys) => press(keys as Parameters<typeof press>[0]),
      });
    },
    { blockSchema: serverBlockSchema }
  );
}

/** Where a paste of a step goes: over the block at its `over` path, selected whole, at its
 *  place - the start or the end of the named block's text, or after the document's last block,
 *  at the end of its text or at a gap after it where it holds no text of its own - or, where it
 *  names neither, at the selection the step before left. */
function pasteSelection(
  doc: ProseMirrorNode,
  step: CorpusStep,
  ids: Map<string, string>,
  selection: Selection
): Selection {
  if (step.over?.path !== undefined) {
    return NodeSelection.create(doc, blockAt(doc, step.over.path).pos);
  }
  const where = step.where;
  if (where === undefined) return selection;
  if ("after" in where || "before" in where) {
    const label = "after" in where ? where.after : where.before;
    const id = ids.get(label);
    if (id === undefined) throw new Error(`the case names no block ${label}`);
    const { node, pos } = blockOfId(doc, id);
    if (!node.isTextblock) throw new Error(`a paste beside ${label}, which holds no text`);
    return TextSelection.create(doc, "after" in where ? pos + node.nodeSize - 1 : pos + 1);
  }
  if (where.at === "end") {
    return doc.lastChild?.isTextblock
      ? TextSelection.atEnd(doc)
      : new GapCursor(doc.resolve(doc.content.size));
  }
  throw new Error(`a paste at ${JSON.stringify(where)}`);
}

/**
 * Runs one browser form over the case's document and holds what it made to the case's answer:
 * each step in a transaction of its own unless it names `one_transaction`, which joins it to the
 * step before, and every transaction applied through the harness, so the block-id plugin's
 * `appendTransaction` reads it as it reads a reader's own edit. A cut is the editor's own cut, as
 * prosemirror-view makes one: its blocks serialized for the clipboard through the view, then
 * deleted by a transaction with `uiEvent` `cut`; a copy of selected text is a reader's copy event
 * (`copySelection`); a paste of that clipboard is a reader's paste event (`pasteEvent`); and
 * another document's paste is the HTML a second view over that document serializes, pasted
 * through the view's own `pasteHTML`.
 */
async function runTheForm(oneCase: CorpusCase, form: CorpusForm): Promise<void> {
  const ids = idsByLabel(oneCase);
  const named = new Set([...ids.values(), ...carriedIds(form)]);
  const idOf = (label: string | undefined): string => {
    const id = label === undefined ? undefined : ids.get(label);
    if (id === undefined) throw new Error(`the form names no block of the case: ${label}`);
    return id;
  };
  await inTheHarness(oneCase, form, (editor) => {
    readsAs(
      editor.state.doc,
      oneCase.before.blocks.map(wantOfLabel),
      ids,
      named,
      `${oneCase.name}: the document before the change`,
      false
    );

    let open: Transaction | null = null;
    let clipboard: Required<Clipboard> | null = null;
    const close = (): void => {
      if (open === null) return;
      editor.apply(open);
      open = null;
    };
    /** The transaction this step writes into: the one still open where it joins the step before. */
    const writing = (step: CorpusStep): Transaction => {
      if (step.one_transaction !== true) close();
      if (open === null) open = editor.state.tr;
      return open;
    };
    /** A step that is a whole edit of its own, which no step of the corpus joins to another. */
    const alone = (step: CorpusStep): EditorView | null => {
      if (step.one_transaction === true) {
        throw new Error(`the step ${step.op} cannot join the transaction before it`);
      }
      close();
      return editor.view;
    };
    /** The view a step of the clipboard runs in, which the bare state has none of. */
    const viewFor = (step: CorpusStep): EditorView => {
      const view = alone(step);
      if (view === null) throw new Error(`the step ${step.op} needs a harness with a view`);
      return view;
    };
    const copied = (step: CorpusStep): Required<Clipboard> => {
      if (clipboard === null) throw new Error(`a ${step.op} step with nothing cut or copied`);
      return clipboard;
    };

    for (const step of form.steps) {
      switch (step.op) {
        case "copy-block": {
          const tr = writing(step);
          const { node } = blockOfId(tr.doc, idOf(step.block));
          const copy =
            step.text === undefined
              ? node.copy(node.content)
              : node.type.create(node.attrs, schema.text(step.text), node.marks);
          if (step.where === undefined) throw new Error("a copy-block step names no place");
          tr.insert(placeOf(tr.doc, step.where, ids), copy);
          break;
        }
        case "insert-block": {
          const tr = writing(step);
          if (step.node === undefined) throw new Error("an insert-block step carries no node");
          if (step.where === undefined) throw new Error("an insert-block step names no place");
          tr.insert(placeOf(tr.doc, step.where, ids), nodeOf(step.node));
          break;
        }
        case "delete-block": {
          const tr = writing(step);
          const { node, pos } =
            step.at === undefined
              ? blockOfId(tr.doc, idOf(step.block))
              : blockAt(tr.doc, step.at.path);
          tr.delete(pos, pos + node.nodeSize);
          break;
        }
        case "move-block": {
          const tr = writing(step);
          const { node, pos } = blockOfId(tr.doc, idOf(step.block));
          if (step.where === undefined) throw new Error("a move-block step names no place");
          const to = placeOf(tr.doc, step.where, ids);
          const written = tr.steps.length;
          tr.delete(pos, pos + node.nodeSize);
          tr.insert(tr.mapping.slice(written).map(to), node);
          break;
        }
        case "insert-text": {
          const tr = writing(step);
          if (step.text === undefined) throw new Error("an insert-text step carries no text");
          if (step.where === undefined) throw new Error("an insert-text step names no place");
          const { node, pos } = blockOfId(tr.doc, idOf(step.block));
          const replaces = step.replaces ?? "";
          const start = pos + 1;
          const end = start + node.content.size;
          const from =
            "at" in step.where && step.where.at === "start" ? start : end - replaces.length;
          const to = from + replaces.length;
          if (tr.doc.textBetween(from, to) !== replaces) {
            throw new Error(
              `the block ${idOf(step.block)} does not hold ${JSON.stringify(replaces)} there`
            );
          }
          tr.insertText(step.text, from, to);
          break;
        }
        case "load-document": {
          const tr = writing(step);
          if (step.nodes === undefined) throw new Error("a load-document step carries no nodes");
          tr.replaceWith(0, tr.doc.content.size, Fragment.from(step.nodes.map(nodeOf)));
          break;
        }
        case "split-block": {
          alone(step);
          const { node, pos } = blockOfId(editor.state.doc, idOf(step.block));
          const after = step.after;
          const offset =
            after === undefined
              ? (step.offset ?? 0)
              : node.textContent.indexOf(after) + after.length;
          if (after !== undefined && node.textContent.indexOf(after) < 0) {
            throw new Error(`the block ${idOf(step.block)} does not hold ${after}`);
          }
          editor.apply(
            editor.state.tr.setSelection(TextSelection.create(editor.state.doc, pos + 1 + offset))
          );
          let dispatched = false;
          splitBlock(editor.state, (tr) => {
            editor.apply(tr);
            dispatched = true;
          });
          if (!dispatched) throw new Error("splitBlock dispatched nothing");
          break;
        }
        case "paste-blocks": {
          alone(step);
          if (step.nodes === undefined) throw new Error("a paste-blocks step carries no nodes");
          if (step.over?.block === undefined || step.over.text === undefined) {
            throw new Error("a paste-blocks step names no text to write over");
          }
          const { from, to } = rangeOfText(editor.state.doc, idOf(step.over.block), step.over.text);
          editor.apply(
            editor.state.tr.setSelection(TextSelection.create(editor.state.doc, from, to))
          );
          editor.apply(
            editor.state.tr.replaceSelection(new Slice(Fragment.from(step.nodes.map(nodeOf)), 0, 0))
          );
          break;
        }
        case "cut-blocks":
        case "copy-blocks": {
          const view = viewFor(step);
          const labels = step.blocks ?? [];
          if (labels.length === 0) throw new Error(`a ${step.op} step names no block`);
          const { doc } = view.state;
          const from = blockOfId(doc, idOf(labels[0])).pos;
          const last = blockOfId(doc, idOf(labels[labels.length - 1]));
          const to = last.pos + last.node.nodeSize;
          const { dom, text } = view.serializeForClipboard(doc.slice(from, to));
          clipboard = { html: dom.innerHTML, text };
          if (step.op === "cut-blocks") {
            view.dispatch(view.state.tr.delete(from, to).setMeta("uiEvent", "cut"));
          }
          break;
        }
        case "cut-text":
        case "copy-text": {
          const view = viewFor(step);
          if (step.from === undefined || step.to === undefined) {
            throw new Error(`a ${step.op} step names no text to select`);
          }
          const { doc } = view.state;
          const from = blockOfId(doc, idOf(step.from.block)).pos + 1 + step.from.offset;
          const to = blockOfId(doc, idOf(step.to.block)).pos + 1 + step.to.offset;
          view.dispatch(view.state.tr.setSelection(TextSelection.create(doc, from, to)));
          if (step.op === "copy-text") {
            clipboard = copySelection(view);
            break;
          }
          const { dom, text } = view.serializeForClipboard(view.state.selection.content());
          clipboard = { html: dom.innerHTML, text };
          view.dispatch(view.state.tr.deleteSelection().setMeta("uiEvent", "cut"));
          break;
        }
        case "paste-cut":
        case "paste-cut-text": {
          const view = viewFor(step);
          const pasted = copied(step);
          view.dispatch(
            view.state.tr.setSelection(
              pasteSelection(view.state.doc, step, ids, view.state.selection)
            )
          );
          // Milkdown's list schemas parse a pasted list through the global `HTMLElement`.
          withHTMLElementGlobal(() =>
            pasteEvent(view, step.op === "paste-cut" ? pasted : { text: pasted.text })
          );
          break;
        }
        case "paste-foreign": {
          const view = viewFor(step);
          if (step.nodes === undefined) throw new Error("a paste-foreign step carries no nodes");
          const nodes = step.nodes.map(nodeOf);
          const host = view.dom.ownerDocument.createElement("div");
          const other = new EditorView(host, {
            state: EditorState.create({
              schema,
              doc: schema.nodes.doc.create(null, nodes),
              plugins: [createBlockIdsPlugin()],
            }),
          });
          const { dom } = other.serializeForClipboard(new Slice(Fragment.from(nodes), 0, 0));
          other.destroy();
          view.dispatch(
            view.state.tr.setSelection(
              pasteSelection(view.state.doc, step, ids, view.state.selection)
            )
          );
          const clipboardData = new window.DataTransfer();
          clipboardData.setData("text/html", dom.innerHTML);
          view.pasteHTML(dom.innerHTML, new window.ClipboardEvent("paste", { clipboardData }));
          break;
        }
        case "press": {
          alone(step);
          if (step.keys === undefined) throw new Error("a press step names no key");
          editor.press(step.keys);
          break;
        }
        case "close-history": {
          const view = viewFor(step);
          view.dispatch(closeHistory(view.state.tr));
          break;
        }
        default:
          throw new Error(`this runner has no browser step ${step.op}`);
      }
      if (step.after_step !== undefined) {
        close();
        readsAs(
          editor.state.doc,
          step.after_step,
          ids,
          named,
          `${oneCase.name}: right after the ${step.op} step`,
          true
        );
      }
    }
    close();
    readsAs(editor.state.doc, oneCase.after, ids, named, `${oneCase.name}: after the change`, true);
  });
}

/** Counts the ids one form's run mints, so a failure names the pass that minted one and no answer
 *  turns on a uuid. */
function minting(): () => string {
  let minted = 0;
  return () => {
    minted += 1;
    return `minted-${minted}`;
  };
}

/** A form by the name the accounting row below reads it under. */
function nameOf(oneCase: CorpusCase, form: CorpusForm): string {
  return `${oneCase.name}/${form.name}`;
}

const everyForm = corpus.cases.flatMap((oneCase) =>
  oneCase.browser.map((form) => nameOf(oneCase, form))
);
const ran = new Set<string>();

describe("each case of the shared block-id corpus keeps each id on the block it names", () => {
  test("the corpus holds a browser form of each kind of change the rule names", () => {
    // Counted over the cases this side runs: a kind held by Go's forms alone would otherwise
    // pass here with no browser form of it.
    const kinds = new Set(
      corpus.cases
        .filter((oneCase) => oneCase.browser.length > 0)
        .flatMap((oneCase) => oneCase.kinds)
    );
    expect(
      KINDS.filter((kind) => !kinds.has(kind)),
      "the kinds of change no browser form of the corpus stands for"
    ).toEqual([]);
    for (const oneCase of corpus.cases) {
      expect(oneCase.kinds, `the case ${oneCase.name} names no kind`).not.toEqual([]);
      // A case with forms on one side alone is a case of that side alone and says so, since a
      // case that lost a side's forms would otherwise pass as the other side's own.
      const side = oneCase.browser.length === 0 ? "go" : "browser";
      const bothSides = oneCase.browser.length > 0 && oneCase.go.length > 0;
      expect(oneCase.only, `the side the case ${oneCase.name} names`).toBe(
        bothSides ? undefined : side
      );
    }
  });

  for (const oneCase of corpus.cases) {
    for (const form of oneCase.browser) {
      const named = nameOf(oneCase, form);
      test(`${named}: ${form.says}`, async () => {
        ran.add(named);
        setBlockIdGenerator(minting());
        try {
          await runTheForm(oneCase, form);
        } finally {
          setBlockIdGenerator(null);
        }
      });
    }
  }

  test("every browser form of the corpus ran", () => {
    expect([...ran].sort(), "the browser forms this runner ran").toEqual([...everyForm].sort());
    console.log(
      `  the corpus holds ${corpus.cases.length} cases and ${everyForm.length} browser forms;` +
        ` this runner ran ${ran.size}`
    );
  });
});
