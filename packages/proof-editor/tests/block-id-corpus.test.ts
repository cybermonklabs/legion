// The browser side of the shared block-id corpus of dispatch://INFRA-7439 R1: one duplicated-id
// rule in Go and in the browser editor, read from the one case file both suites read
// (packages/envoy/internal/dispatch/pmdoc/testdata/block-id-corpus.json, whose "about" says what
// each field holds). Each case gives the document before a change, with each block's id, and the
// id every block holds after it; each side makes that change with its own edits and reads the
// same answer, and neither side reads the other's output. The Go side is
// packages/envoy/internal/dispatch/docs/block_id_corpus_test.go.
//
// A browser form is data: its steps name blocks by the labels the case gives them, and this
// runner drives them through real transactions over an `EditorState` carrying
// `createBlockIdsPlugin()`, as src/tests/block-ids.test.ts drives one. The forms whose edit is a
// paste or a cut need the editor's cut record and the plugin's clipboard props, which another
// part of this change builds; AWAITING_THE_PASTE_RULE names each of them, and the last row of
// this file holds every browser form of the corpus to being run here or named there.
import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { splitBlock } from "@milkdown/kit/prose/commands";
import { Fragment, type Node as ProseMirrorNode, Slice } from "@milkdown/kit/prose/model";
import { EditorState, TextSelection, type Transaction } from "@milkdown/kit/prose/state";
import {
  BLOCK_ID_ATTR,
  blockIdOf,
  isIdentifiedBlock,
  setBlockIdGenerator,
} from "../src/editor/schema/block-ids.js";
import { createBlockIdsPlugin } from "../src/editor/schema/block-ids-plugin.js";
import { createHeadlessProof } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";

/** The case file both sides read. */
const CORPUS_PATH = new URL(
  "../../envoy/internal/dispatch/pmdoc/testdata/block-id-corpus.json",
  import.meta.url
);

/** The kinds of change the spec's Design names for the shared corpus, each of which at least one
 *  case stands for, as packages/envoy/internal/dispatch/docs/block_id_corpus_test.go holds them
 *  on its side: a corpus that lost a kind would still pass every case it kept, so the inventory
 *  is asserted beside the cases. The one-side cases name kinds of their own (an upload, a
 *  settlement, a paste), which are no part of this list. */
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

/**
 * The browser forms this runner does not drive yet, `<case>/<form>` each.
 *
 * Every one of them is a paste or a cut: its answer rests on the editor's open cut and on the
 * block-id plugin's `clipboardSerializer`, `transformPastedHTML` and `transformPasted` props,
 * which another part of this change builds, and on a harness that drives a paste through a view
 * (`editor-view`) or through the real editor (`marks-editor`). That part drives them here, with
 * the harness each form names, and empties this list; the accounting row below then reads "every
 * browser form of the corpus ran". No form is left out in silence: a name here the corpus does
 * not hold, a form named here that needs no paste harness, and a form this runner neither ran nor
 * named all fail that row.
 */
const AWAITING_THE_PASTE_RULE: readonly string[] = [
  "paste-from-another-document/paste from another document",
  "cut-and-paste/cut and paste",
  "second-paste-of-a-cut/second paste of a cut",
  "paste-of-a-typed-block-from-another-document/paste of a typed block from another document",
  "paste-of-another-block-under-a-cut-id/paste of another block under a cut id",
  "paste-of-a-cut-after-the-first-paste-is-deleted/paste of a cut after the first paste is deleted",
  "cut-and-plain-text-paste-of-a-typed-block/cut and plain-text paste of a typed block",
  "plain-text-paste-of-a-copy-of-a-typed-block/plain-text paste of a copy of a typed block",
  "cut-then-another-paste-then-the-cut/cut, another paste, then the cut",
  "cut-undo-redo-then-paste/cut, undo, redo, then paste",
  "cut-of-two-with-one-id-taken/cut of two with one id taken",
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
 * before the change, or, for `new`, a non-empty id that is no label's. A block of the document
 * the list does not name fails here too, since the two lists are compared whole. After a change,
 * `distinct` also holds every id of the document to naming one block, which is the rule itself.
 */
function readsAs(
  doc: ProseMirrorNode,
  want: readonly CorpusWant[],
  ids: Map<string, string>,
  where: string,
  distinct: boolean
): void {
  const found = everyBlock(doc);
  expect(found.map(shapeOf), `${where}: the blocks of the document`).toEqual(want.map(shapeOf));
  const labelled = new Set(ids.values());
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
      expect(labelled.has(id), `${at} holds ${id}, an id the case names`).toBe(false);
      return;
    }
    const kept = ids.get(wanted.id);
    if (kept === undefined) throw new Error(`${at}: the case names no label ${wanted.id}`);
    expect(id, `${at} does not keep the id of ${wanted.id}`).toBe(kept);
  });
}

/** A case's `before` block read as its `after` list reads one: before the change each block holds
 *  the id of its own label. */
function wantOfLabel(block: CorpusLabel): CorpusWant {
  return { id: block.label, path: block.path, text: block.text, type: block.type };
}

/**
 * Runs one browser form over the case's document and holds what it made to the case's answer:
 * each step in a transaction of its own unless it names `one_transaction`, which joins it to the
 * step before, and every transaction applied through the state, so the block-id plugin's
 * `appendTransaction` reads it as it reads a reader's own edit.
 */
function runTheForm(oneCase: CorpusCase, form: CorpusForm): void {
  const ids = idsByLabel(oneCase);
  const idOf = (label: string | undefined): string => {
    const id = label === undefined ? undefined : ids.get(label);
    if (id === undefined) throw new Error(`the form names no block of the case: ${label}`);
    return id;
  };
  let state = EditorState.create({
    schema,
    doc: documentOf(oneCase),
    plugins: [createBlockIdsPlugin()],
  });
  readsAs(
    state.doc,
    oneCase.before.blocks.map(wantOfLabel),
    ids,
    `${oneCase.name}: the document before the change`,
    false
  );

  let open: Transaction | null = null;
  const close = (): void => {
    if (open === null) return;
    state = state.apply(open);
    open = null;
  };
  /** The transaction this step writes into: the one still open where it joins the step before. */
  const writing = (step: CorpusStep): Transaction => {
    if (step.one_transaction !== true) close();
    if (open === null) open = state.tr;
    return open;
  };
  /** A step that is a whole edit of its own, which no step of the corpus joins to another. */
  const alone = (step: CorpusStep): void => {
    if (step.one_transaction === true) {
      throw new Error(`the step ${step.op} cannot join the transaction before it`);
    }
    close();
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
        const { node, pos } = blockOfId(state.doc, idOf(step.block));
        const after = step.after;
        const offset =
          after === undefined ? (step.offset ?? 0) : node.textContent.indexOf(after) + after.length;
        if (after !== undefined && node.textContent.indexOf(after) < 0) {
          throw new Error(`the block ${idOf(step.block)} does not hold ${after}`);
        }
        const selected = state.apply(
          state.tr.setSelection(TextSelection.create(state.doc, pos + 1 + offset))
        );
        let split: EditorState | undefined;
        splitBlock(selected, (tr) => {
          split = selected.apply(tr);
        });
        if (split === undefined) throw new Error("splitBlock dispatched nothing");
        state = split;
        break;
      }
      case "paste-blocks": {
        alone(step);
        if (step.nodes === undefined) throw new Error("a paste-blocks step carries no nodes");
        if (step.over?.block === undefined || step.over.text === undefined) {
          throw new Error("a paste-blocks step names no text to write over");
        }
        const { from, to } = rangeOfText(state.doc, idOf(step.over.block), step.over.text);
        const selected = state.apply(
          state.tr.setSelection(TextSelection.create(state.doc, from, to))
        );
        state = selected.apply(
          selected.tr.replaceSelection(new Slice(Fragment.from(step.nodes.map(nodeOf)), 0, 0))
        );
        break;
      }
      default:
        throw new Error(`this runner has no browser step ${step.op}`);
    }
    if (step.after_step !== undefined) {
      close();
      readsAs(
        state.doc,
        step.after_step,
        ids,
        `${oneCase.name}: right after the ${step.op} step`,
        true
      );
    }
  }
  close();
  readsAs(state.doc, oneCase.after, ids, `${oneCase.name}: after the change`, true);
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

const awaiting = new Set(AWAITING_THE_PASTE_RULE);
const everyForm = corpus.cases.flatMap((oneCase) =>
  oneCase.browser.map((form) => nameOf(oneCase, form))
);
const driven = everyForm.filter((named) => !awaiting.has(named));

describe("each case of the shared block-id corpus keeps each id on the block it names", () => {
  test("the corpus holds a case of each kind of change the rule names", () => {
    const kinds = new Set(corpus.cases.flatMap((oneCase) => oneCase.kinds));
    expect(
      KINDS.filter((kind) => !kinds.has(kind)),
      "the kinds of change no case of the corpus stands for"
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
      if (awaiting.has(named)) continue;
      test(`${named}: ${form.says}`, () => {
        setBlockIdGenerator(minting());
        try {
          runTheForm(oneCase, form);
        } finally {
          setBlockIdGenerator(null);
        }
      });
    }
  }

  test("every browser form of the corpus ran here or is named as the paste rule's", () => {
    expect([...driven, ...awaiting].sort(), "the browser forms this file accounts for").toEqual(
      [...everyForm].sort()
    );
    const formNamed = (named: string): CorpusForm | undefined => {
      const cut = named.indexOf("/");
      return corpus.cases
        .find((oneCase) => oneCase.name === named.slice(0, cut))
        ?.browser.find((form) => form.name === named.slice(cut + 1));
    };
    for (const named of awaiting) {
      // Every form left to the paste rule's part is a paste or a cut, which is what its harness
      // says: a form the bare state can drive belongs in this runner.
      expect(formNamed(named)?.harness, `the harness of the form ${named}`).not.toBeUndefined();
    }
    for (const named of driven) {
      expect(formNamed(named)?.harness, `the harness of the form ${named}`).toBeUndefined();
    }
    console.log(
      `  the corpus holds ${corpus.cases.length} cases and ${everyForm.length} browser forms;` +
        ` this runner ran ${driven.length}, and ${awaiting.size} await the paste rule`
    );
  });
});
