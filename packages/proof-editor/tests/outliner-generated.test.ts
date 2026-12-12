/**
 * Key moves and drops in generated documents with the reader's folds. Each case builds a document
 * of headings of levels 1 to 3, paragraphs and bullet lists whose items may hold nested lists,
 * folds some of its headings and list items, and types blocks into some folded sections, where no
 * fold hides them. It then moves one block the reader sees by key, or drops one before or after
 * another, through the command the editor runs, and holds:
 *
 * - The move skips no visible block. In the reader's order of the unit's siblings (the siblings no
 *   fold hides), a key move passes exactly one visible unit: moving down, the first visible sibling
 *   below with the visible blocks of its section; moving up, the visible sibling above, or for a
 *   heading, the visible blocks of the section of its own level it crosses. A drop lands directly
 *   before its target, or after it with no visible block between them. With no visible sibling in
 *   the direction of a key move, nothing moves and nothing is recorded.
 * - It lands among no hidden block: the sibling below the moved blocks is one the reader sees, or
 *   the sibling above them is one the reader sees that is not folded.
 * - Every block ID is in the document exactly once, less the ID of a list the move emptied.
 * - Undo restores the document exactly.
 *
 * The generator is seeded and does no shrinking: a failure names the seed, the case, the move and
 * the document it ran on, each block marked where a fold hides it or it is folded.
 */
import { expect, test } from "bun:test";
import type { Node } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yUndoPluginKey } from "y-prosemirror";
import { createHeadlessProof } from "../src/lib-headless";
import { dropAfter } from "../src/outliner-controls";
import { outlineFoldsKey, toggleFold, visibleSiblings } from "../src/outliner-folds";
import {
  itemAt,
  moveOutlineRange,
  moveSelectedOutline,
  type OutlineNode,
  sectionEnd,
} from "../src/outliner-structure";
import { dispatchAsOwnUndoStep } from "../src/shared-undo";
import { type MarksEditor, press, withMarksEditor } from "./marks-editor";

/** Seeds of the generator, each with `casesPerSeed` cases. */
const seedGroups = [
  [1, 2, 3, 4, 5, 6, 7, 8, 9, 10],
  [11, 12, 13, 14, 15, 16, 17, 18, 19, 20],
  [21, 22, 23, 24, 25, 26, 27, 28, 29, 30],
];
const casesPerSeed = 10;

/** mulberry32: a 32-bit seeded generator of numbers in [0, 1). */
function generator(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let mixed = Math.imul(state ^ (state >>> 15), state | 1);
    mixed ^= mixed + Math.imul(mixed ^ (mixed >>> 7), mixed | 61);
    return ((mixed ^ (mixed >>> 14)) >>> 0) / 4294967296;
  };
}

function pick<T>(random: () => number, items: readonly T[]): T {
  return items[Math.floor(random() * items.length)];
}

/** A document of 5 to 12 top-level blocks, each with a text no other block has. */
function generateMarkdown(random: () => number): string {
  let label = 0;
  const list = (depth: number): string => {
    const lines: string[] = [];
    const items = 1 + Math.floor(random() * 3);
    for (let index = 0; index < items; index++) {
      lines.push(`${"  ".repeat(depth)}- I${++label}`);
      if (depth < 2 && random() < 0.4) lines.push(list(depth + 1));
    }
    return lines.join("\n");
  };
  const blocks: string[] = [];
  const count = 5 + Math.floor(random() * 8);
  for (let index = 0; index < count; index++) {
    const roll = random();
    if (roll < 0.35) blocks.push(`${"#".repeat(1 + Math.floor(random() * 3))} H${++label}`);
    else if (roll < 0.75) blocks.push(`P${++label}`);
    else blocks.push(list(0));
  }
  return `${blocks.join("\n\n")}\n`;
}

function blockId(node: Node): string {
  const id = node.attrs.blockId;
  if (typeof id !== "string") throw new Error(`A ${node.type.name} has no block ID`);
  return id;
}

/** Whether the reader sees the block at `pos`: no fold draws it, or a block around it, hidden. */
function drawn(view: EditorView, pos: number): boolean {
  const dom = view.nodeDOM(pos);
  return dom instanceof window.Element && dom.closest("[data-outline-hidden]") === null;
}

/** The blocks a key move or a drop can take: each top-level paragraph and heading, and each list
 *  item, in document order. */
function units(doc: Node): OutlineNode[] {
  const result: OutlineNode[] = [];
  doc.descendants((node, pos, parent) => {
    if (node.type.name === "list_item") result.push({ node, pos });
    else if (parent === doc && (node.type.name === "paragraph" || node.type.name === "heading")) {
      result.push({ node, pos });
    }
    return node.type.name === "bullet_list" || node.type.name === "list_item";
  });
  return result;
}

/** The children of the parent of the block at `pos`, with their positions and IDs. */
function siblingsAt(doc: Node, pos: number): (OutlineNode & { id: string })[] {
  const $pos = doc.resolve(pos);
  const result: (OutlineNode & { id: string })[] = [];
  $pos.parent.forEach((node, offset) => {
    result.push({ node, pos: $pos.start() + offset, id: blockId(node) });
  });
  return result;
}

function positionOf(doc: Node, id: string): number {
  let found: number | undefined;
  doc.descendants((node, pos) => {
    if (found !== undefined) return false;
    if (node.attrs.blockId === id) found = pos;
    return found === undefined;
  });
  if (found === undefined) throw new Error(`Missing block ${id}`);
  return found;
}

function blockIds(doc: Node): string[] {
  const ids: string[] = [];
  doc.descendants((node) => {
    if (node.isBlock) ids.push(blockId(node));
  });
  return ids;
}

/** What the reader saw before the move, by block ID: the blocks drawn, and the folded ones. */
interface ReaderView {
  seen: ReadonlySet<string>;
  folded: ReadonlySet<string>;
}

function readerView(view: EditorView): ReaderView {
  const folds = outlineFoldsKey.getState(view.state)?.folds;
  const seen = new Set<string>();
  const folded = new Set<string>();
  view.state.doc.descendants((node, pos) => {
    if (!node.isBlock) return false;
    if (drawn(view, pos)) seen.add(blockId(node));
    if (folds?.has(pos)) folded.add(blockId(node));
    return true;
  });
  return { seen, folded };
}

/** The document as the reader had it, one line per block, for a failure to name. */
function outline(doc: Node, reader: ReaderView): string {
  const lines: string[] = [];
  const line = (depth: number, node: Node, text: string) => {
    const id = blockId(node);
    const marks = `${reader.seen.has(id) ? "" : " [hidden]"}${reader.folded.has(id) ? " [folded]" : ""}`;
    lines.push(`${"  ".repeat(depth)}${text}${marks}`);
  };
  const visit = (nodes: readonly Node[], depth: number) => {
    for (const node of nodes) {
      if (node.type.name === "bullet_list") visit(node.children, depth);
      else if (node.type.name === "list_item") {
        line(depth, node, `- ${node.firstChild?.textContent}`);
        visit(node.children.slice(1), depth + 1);
      } else if (node.type.name === "heading") {
        line(depth, node, `${"#".repeat(node.attrs.level)} ${node.textContent}`);
      } else line(depth, node, node.textContent);
    }
  };
  visit(doc.children, 0);
  return lines.join("\n");
}

function text(unit: OutlineNode): string {
  return (
    (unit.node.type.name === "list_item" ? unit.node.firstChild : unit.node)?.textContent ?? ""
  );
}

/** The visible blocks a key move of the unit spanning siblings `first` to `last` (exclusive)
 *  passes, as the rule says, or undefined where it has no visible sibling in that direction. */
function passedByKey(
  doc: Node,
  siblings: readonly (OutlineNode & { id: string })[],
  first: number,
  last: number,
  direction: -1 | 1,
  reader: ReaderView
): string[] | undefined {
  const visible = (from: number, to: number) =>
    siblings
      .slice(from, to)
      .filter(({ id }) => reader.seen.has(id))
      .map(({ id }) => id);
  if (direction === 1) {
    const next = siblings.findIndex(({ id }, index) => index >= last && reader.seen.has(id));
    if (next < 0) return undefined;
    const end = sectionEnd(doc, siblings[next].pos);
    const after = siblings.findIndex(({ pos }) => pos >= end);
    return visible(next, after < 0 ? siblings.length : after);
  }
  const above = visible(0, first);
  if (above.length === 0) return undefined;
  const unit = siblings[first].node;
  if (unit.type.name === "heading") {
    for (let index = first - 1; index >= 0; index--) {
      const node = siblings[index].node;
      if (node.type.name !== "heading" || node.attrs.level > unit.attrs.level) continue;
      if (node.attrs.level === unit.attrs.level && visible(index, first).length > 0) {
        return visible(index, first);
      }
      break;
    }
  }
  return above.slice(-1);
}

/** Where the moved blocks stand among their new siblings, and whether that is among hidden ones. */
function landing(doc: Node, moved: readonly string[], reader: ReaderView) {
  const siblings = siblingsAt(doc, positionOf(doc, moved[0]));
  const at = siblings.findIndex(({ id }) => id === moved[0]);
  expect(siblings.slice(at, at + moved.length).map(({ id }) => id)).toEqual([...moved]);
  const above = siblings[at - 1];
  const below = siblings[at + moved.length];
  const amongHidden =
    below !== undefined &&
    !reader.seen.has(below.id) &&
    (above === undefined || !reader.seen.has(above.id) || reader.folded.has(above.id));
  expect(amongHidden).toBe(false);
  return { siblings, at };
}

interface CaseTally {
  moves: number;
  stays: number;
  drops: number;
  refusals: number;
}

function undoStackLength(view: EditorView): number {
  return yUndoPluginKey.getState(view.state)?.undoManager.undoStack.length ?? -1;
}

/** Undo puts back the document exactly and leaves no step to undo. */
function undoRestores(editor: MarksEditor, before: Node): void {
  expect(undoStackLength(editor.view)).toBe(1);
  editor.press("Mod-z");
  expect(editor.view.state.doc.toJSON()).toEqual(before.toJSON());
  expect(undoStackLength(editor.view)).toBe(0);
}

/** A key move of `unit`, as Alt+Shift+Up or Down runs it, and the rule's checks. */
function keyMove(
  editor: MarksEditor,
  unit: OutlineNode,
  direction: -1 | 1,
  reader: ReaderView,
  tally: CaseTally
): void {
  const { view } = editor;
  const before = view.state.doc;
  const siblings = siblingsAt(before, unit.pos);
  const first = siblings.findIndex(({ pos }) => pos === unit.pos);
  const end = sectionEnd(before, unit.pos);
  const after = siblings.findIndex(({ pos }) => pos >= end);
  const last = after < 0 ? siblings.length : after;
  const moved = siblings.slice(first, last).map(({ id }) => id);
  const passed = passedByKey(before, siblings, first, last, direction, reader);
  const tr = moveSelectedOutline(view.state, direction, visibleSiblings(view.state));
  if (passed === undefined) {
    expect(tr).toBeUndefined();
    // The key itself: the editor takes it, and it moves nothing and records nothing.
    const depth = undoStackLength(view);
    view.focus();
    const key = direction === 1 ? "ArrowDown" : "ArrowUp";
    expect(press(view, key, { altKey: true, shiftKey: true })).toBe(true);
    expect(view.state.doc.toJSON()).toEqual(before.toJSON());
    expect(undoStackLength(view)).toBe(depth);
    tally.stays++;
    return;
  }
  if (!tr) throw new Error("The key move moved nothing");
  dispatchAsOwnUndoStep(view, tr);
  tally.moves++;
  const ids = blockIds(view.state.doc);
  expect(new Set(ids).size).toBe(ids.length);
  expect([...ids].sort()).toEqual(blockIds(before).sort());
  const { siblings: now, at } = landing(view.state.doc, moved, reader);
  const others = (list: readonly { id: string }[]) =>
    list.map(({ id }) => id).filter((id) => !moved.includes(id));
  expect(others(now)).toEqual(others(siblings));
  const order = others(siblings).filter((id) => reader.seen.has(id));
  const from = others(siblings.slice(0, first)).filter((id) => reader.seen.has(id)).length;
  const to = others(now.slice(0, at)).filter((id) => reader.seen.has(id)).length;
  expect(to - from).toBe(direction * passed.length);
  expect(order.slice(Math.min(from, to), Math.max(from, to))).toEqual(passed);
  undoRestores(editor, before);
}

/** A drop of `source` before or after `target`, through the destination the controls compute
 *  (`dropAfter` and `moveOutlineRange`), and the rule's checks. */
function drop(
  editor: MarksEditor,
  source: OutlineNode,
  pointed: OutlineNode,
  after: boolean,
  reader: ReaderView,
  tally: CaseTally
): void {
  const { view } = editor;
  const before = view.state.doc;
  // A dragged list item lands among list items, as the controls' destination resolves it.
  const target =
    source.node.type.name === "list_item"
      ? (itemAt(before.resolve(pointed.pos + 1)) ?? pointed)
      : pointed;
  const from = source.pos;
  const to = sectionEnd(before, from);
  const pos = after ? dropAfter(view.state, target).pos : target.pos;
  const tr = view.state.tr;
  if (!moveOutlineRange(tr, from, to, pos)) {
    tally.refusals++;
    return;
  }
  dispatchAsOwnUndoStep(view, tr.scrollIntoView());
  tally.drops++;
  const $from = before.resolve(from);
  const moved: string[] = [];
  for (let index = $from.index(); index < before.resolve(to).index(); index++) {
    moved.push(blockId($from.parent.child(index)));
  }
  const emptied =
    $from.parent.type.name === "bullet_list" && $from.parent.childCount === moved.length
      ? blockId($from.parent)
      : undefined;
  const ids = blockIds(view.state.doc);
  expect(new Set(ids).size).toBe(ids.length);
  expect([...ids].sort()).toEqual(
    blockIds(before)
      .filter((id) => id !== emptied)
      .sort()
  );
  const { siblings, at } = landing(view.state.doc, moved, reader);
  const targetId = blockId(target.node);
  if (after) {
    const above = siblings
      .slice(0, at)
      .filter(({ id }) => reader.seen.has(id))
      .at(-1);
    expect(above?.id).toBe(targetId);
  } else expect(siblings[at + moved.length]?.id).toBe(targetId);
  undoRestores(editor, before);
}

/** One generated case: the document, its folds, the blocks typed into folded sections, and one
 *  key move or drop with its checks. */
function runCase(
  editor: MarksEditor,
  parseMarkdown: (markdown: string) => Node,
  random: () => number,
  name: string,
  tally: CaseTally
): void {
  const { view } = editor;
  const doc = view.state.schema.nodeFromJSON(parseMarkdown(generateMarkdown(random)).toJSON());
  const reset = view.state.tr.replaceWith(0, view.state.doc.content.size, doc.content);
  // The caret at the document's start is in its first block, which no fold can hide.
  view.dispatch(
    reset.setSelection(TextSelection.atStart(reset.doc)).setMeta("addToHistory", false)
  );
  expect(outlineFoldsKey.getState(view.state)?.folds.size ?? 0).toBe(0);
  expect(undoStackLength(view)).toBe(0);
  for (const unit of units(view.state.doc)) {
    if ((unit.node.type.name === "heading" || unit.node.childCount > 1) && random() < 0.45)
      toggleFold(view, unit.pos);
  }
  // A block typed into a folded section after the fold is one the fold does not hide.
  let typed = 0;
  const foldedHeadings = [...(outlineFoldsKey.getState(view.state)?.folds.keys() ?? [])]
    .map((pos) => view.state.doc.nodeAt(pos))
    .filter((node): node is Node => node?.type.name === "heading")
    .map((node) => ({ id: blockId(node), level: node.attrs.level as number }));
  for (const heading of foldedHeadings) {
    if (random() >= 0.7) continue;
    for (let count = 1 + Math.floor(random() * 3); count > 0; count--) {
      const pos = positionOf(view.state.doc, heading.id);
      const node = view.state.doc.nodeAt(pos);
      if (!node || !outlineFoldsKey.getState(view.state)?.folds.has(pos)) break;
      const places = [pos + node.nodeSize];
      for (const sibling of siblingsAt(view.state.doc, pos)) {
        if (sibling.pos > pos && sibling.pos < sectionEnd(view.state.doc, pos))
          places.push(sibling.pos + sibling.node.nodeSize);
      }
      const { schema } = view.state;
      const label = `T${++typed}`;
      const block =
        heading.level < 3 && random() < 0.5
          ? schema.nodes.heading.create(
              { level: heading.level + 1 + Math.floor(random() * (3 - heading.level)) },
              schema.text(label)
            )
          : schema.nodes.paragraph.create(null, schema.text(label));
      view.dispatch(
        view.state.tr.insert(pick(random, places), block).setMeta("addToHistory", false)
      );
    }
  }
  const reader = readerView(view);
  const shown = view.state.doc;
  const visible = units(shown).filter(({ node }) => reader.seen.has(blockId(node)));
  // Most units and targets are taken from the blocks directly above or below a hidden one, where
  // the rule has its cases.
  const besideHidden = visible.filter(({ pos }) => {
    const siblings = siblingsAt(shown, pos);
    const at = siblings.findIndex((sibling) => sibling.pos === pos);
    return [siblings[at - 1], siblings[at + 1]].some(
      (sibling) => sibling !== undefined && !reader.seen.has(sibling.id)
    );
  });
  const choose = (pool: readonly OutlineNode[]) => {
    const beside = besideHidden.filter((block) => pool.includes(block));
    return pick(random, beside.length > 0 && random() < 0.7 ? beside : pool);
  };
  const unit = choose(visible);
  const byKey = random() < 0.5;
  const direction = random() < 0.5 ? -1 : 1;
  // A target of the unit's kind, where a drop can land: a list item among list items, any other
  // block among the top-level blocks.
  const item = unit.node.type.name === "list_item";
  const target = choose(visible.filter(({ node }) => (node.type.name === "list_item") === item));
  const after = random() < 0.5;
  try {
    if (byKey) {
      // The caret in the unit's first line, which no fold hides.
      const caret = unit.pos + (item ? 2 : 1);
      const folds = outlineFoldsKey.getState(view.state)?.folds;
      view.dispatch(view.state.tr.setSelection(TextSelection.create(shown, caret)));
      expect(outlineFoldsKey.getState(view.state)?.folds).toBe(folds);
      keyMove(editor, unit, direction, reader, tally);
    } else drop(editor, unit, target, after, reader, tally);
  } catch (error) {
    const move = byKey
      ? `key move ${direction === 1 ? "down" : "up"} of "${text(unit)}"`
      : `drop of "${text(unit)}" ${after ? "after" : "before"} "${text(target)}"`;
    const reason = error instanceof Error ? error.message : String(error);
    throw new Error(`${name}: ${move}, in this document:\n${outline(shown, reader)}\n\n${reason}`);
  }
}

for (const seeds of seedGroups) {
  test(`generated key moves and drops among random folds skip no visible block and Undo puts each back (seeds ${seeds[0]} to ${seeds.at(-1)})`, async () => {
    const { parseMarkdown } = await createHeadlessProof();
    const tally: CaseTally = { moves: 0, stays: 0, drops: 0, refusals: 0 };
    await withMarksEditor(
      "Start\n",
      (editor) => {
        for (const seed of seeds) {
          const random = generator(seed);
          for (let index = 0; index < casesPerSeed; index++) {
            runCase(editor, parseMarkdown, random, `seed ${seed}, case ${index}`, tally);
          }
        }
      },
      { undo: "shared" }
    );
    // Every kind of operation ran.
    expect(tally.moves).toBeGreaterThan(0);
    expect(tally.stays).toBeGreaterThan(0);
    expect(tally.drops).toBeGreaterThan(0);
    expect(tally.refusals).toBeGreaterThan(0);
  });
}
