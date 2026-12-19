/**
 * What the suites of the structural carry and the promotion yield share: the readers of a
 * ProseMirror document and of a Yjs document, the write of a change as the editor's binding
 * writes it, the capture of what a room emits while it applies an update, the texts of the
 * items above the alignment's size bound, and the watch of the alignments a run calls. Each suite
 * keeps its own writers, rooms and delivery schedules.
 */

import { spyOn } from "bun:test";
import type { Node, Schema } from "@milkdown/kit/prose/model";
import { EditorState } from "@milkdown/kit/prose/state";
import { initProseMirrorDoc, updateYFragment, ySyncPluginKey } from "y-prosemirror";
import * as Y from "yjs";
import { withBlockIds } from "../src/lib-headless";
import * as alignment from "../src/structural-carry-alignment";

// ---------------------------------------------------------------------------------------------
// The items above the alignment's size bound, and the alignments a run calls.

const SENTENCES = "Each change keeps the build green, ".repeat(33);

/** The reader's list item of 1,200 characters, which ends "…the unit tests.". */
export const UNIT_TESTS_ITEM = `${SENTENCES}and so every release rechecks the unit tests.`;

/** A list item of 1,193 characters, which ends "…the docs.". */
export const DOCS_ITEM = `${SENTENCES}and so every release rereads the docs.`;

/**
 * Runs `run` with both alignments watched, and answers the lengths, the unit's and the target's,
 * each was called with: the whole table (`alignTokens`) and the band (`alignTokensBanded`), in
 * order. An element whose band's first width alone passes the bound (`fallsBackBySize`) counts as
 * the band's: the planner then takes the fallback the band would answer, without running it.
 */
export function alignmentsOf(run: () => void): { band: number[][]; whole: number[][] } {
  const whole = spyOn(alignment, "alignTokens");
  const banded = alignment.alignTokensBanded;
  const bySize = alignment.fallsBackBySize;
  const band: number[][] = [];
  const bandSpy = spyOn(alignment, "alignTokensBanded").mockImplementation(
    (unit, target, ...rest) => {
      band.push([unit.length, target.length]);
      return banded(unit, target, ...rest);
    }
  );
  const sizeSpy = spyOn(alignment, "fallsBackBySize").mockImplementation((m, n) => {
    const fallsBack = bySize(m, n);
    if (fallsBack) band.push([m, n]);
    return fallsBack;
  });
  try {
    run();
    return {
      band,
      whole: whole.mock.calls.map(([unit, target]) => [unit.length, target.length]),
    };
  } finally {
    whole.mockRestore();
    bandSpy.mockRestore();
    sizeSpy.mockRestore();
  }
}

// ---------------------------------------------------------------------------------------------
// A ProseMirror document.

/** The block id of the textblock of `doc` that reads `text`. */
export function textblockId(doc: Node, text: string): string {
  let found: string | undefined;
  doc.descendants((node) => {
    if (found === undefined && node.isTextblock && node.textContent === text) {
      found = node.attrs.blockId;
    }
    return found === undefined;
  });
  if (found === undefined) throw new Error(`no textblock reads ${text}`);
  return found;
}

/** The first node of `doc` that holds `blockId`, and where it starts. */
export function nodeById(doc: Node, blockId: string): { node: Node; pos: number } {
  let found: { node: Node; pos: number } | undefined;
  doc.descendants((node, pos) => {
    if (found === undefined && node.attrs.blockId === blockId) found = { node, pos };
    return found === undefined;
  });
  if (found === undefined) throw new Error(`no node holds ${blockId}`);
  return found;
}

/** The position in the textblock with `blockId` at content offset `offset`, its end by default. */
export function positionIn(doc: Node, blockId: string, offset?: number): number {
  const { node, pos } = nodeById(doc, blockId);
  return pos + 1 + (offset ?? node.content.size);
}

/** The list item of `doc` that holds the node with `blockId`, and where it starts. */
export function itemOf(doc: Node, blockId: string): { node: Node; pos: number } {
  const $pos = doc.resolve(nodeById(doc, blockId).pos);
  for (let depth = $pos.depth; depth > 0; depth -= 1) {
    const node = $pos.node(depth);
    if (node.type.name === "list_item") return { node, pos: $pos.before(depth) };
  }
  throw new Error(`no list item holds ${blockId}`);
}

// ---------------------------------------------------------------------------------------------
// A Yjs document.

/** A run of text with its marks, as Yjs formats it, or an inline node by its name. */
export type Piece =
  | { readonly text: string; readonly marks: Record<string, unknown> }
  | { node: string };

/** `marks` as one string, its keys sorted, so two equal sets of marks read the same. */
export function marksKey(marks: Record<string, unknown>): string {
  return JSON.stringify(Object.entries(marks).sort(([a], [b]) => (a < b ? -1 : 1)));
}

/** A textblock's content: its text in runs of equal marks, and its inline nodes by name. */
export function contentOf(element: Y.XmlElement): Piece[] {
  const pieces: Piece[] = [];
  for (const child of element.toArray()) {
    if (child instanceof Y.XmlElement) {
      pieces.push({ node: child.nodeName });
      continue;
    }
    if (!(child instanceof Y.XmlText)) continue;
    for (const op of child.toDelta() as {
      insert: unknown;
      attributes?: Record<string, unknown>;
    }[]) {
      if (typeof op.insert !== "string") throw new Error("a text holds an embed");
      const marks = op.attributes ?? {};
      const last = pieces.at(-1);
      if (last !== undefined && "text" in last && marksKey(last.marks) === marksKey(marks)) {
        pieces[pieces.length - 1] = { marks, text: last.text + op.insert };
      } else {
        pieces.push({ marks, text: op.insert });
      }
    }
  }
  return pieces;
}

/** A textblock's text, each inline node written as its name in angle brackets. */
export function textOf(element: Y.XmlElement): string {
  return contentOf(element)
    .map((piece) => ("text" in piece ? piece.text : `<${piece.node}>`))
    .join("");
}

/** The live element of `doc` that holds `blockId`, the first in document order, if any. */
export function findElement(doc: Y.Doc, blockId: string): Y.XmlElement | undefined {
  const find = (parent: Y.XmlFragment): Y.XmlElement | undefined => {
    for (const child of parent.toArray()) {
      if (!(child instanceof Y.XmlElement)) continue;
      if (child.getAttribute("blockId") === blockId) return child;
      const inner = find(child);
      if (inner !== undefined) return inner;
    }
  };
  return find(doc.getXmlFragment("prosemirror"));
}

/** The live element of `doc` that holds `blockId`, the first in document order. */
export function elementById(doc: Y.Doc, blockId: string): Y.XmlElement {
  const element = findElement(doc, blockId);
  if (element === undefined) throw new Error(`no live element holds ${blockId}`);
  return element;
}

// ---------------------------------------------------------------------------------------------
// Writing a document as the binding does, and a room's apply.

/** What a command or an edit makes of the document `state` holds. */
export type Change = (state: EditorState) => Node;

/** The first list as an ordered list whose items and descendants keep their block ids. */
export const retypeList: Change = (state) => {
  const list = state.doc.child(0);
  const ordered = state.schema.nodes.ordered_list.create(
    { ...list.attrs, blockId: "a-new-list" },
    list.content
  );
  return state.doc.copy(state.doc.content.replaceChild(0, ordered));
};

/**
 * Writes `change` of `doc` as the editor's binding writes a ProseMirror transaction: a diff of the
 * document the change makes, after the block-id plugin has given a block a command made without
 * one (a Tab's new list) its id, with y-prosemirror's origin. `around` runs inside that Yjs
 * transaction and calls the diff it is handed, so a write can carry meta of its own.
 */
export function writeAsBinding(
  doc: Y.Doc,
  schema: Schema,
  change: Change,
  around: (transaction: Y.Transaction, diff: () => void) => void = (_transaction, diff) => diff()
): void {
  const fragment = doc.getXmlFragment("prosemirror");
  const { doc: current, meta } = initProseMirrorDoc(fragment, schema);
  const next = withBlockIds(change(EditorState.create({ doc: current, schema })));
  doc.transact(
    (transaction) => around(transaction, () => updateYFragment(doc, fragment, next, meta)),
    ySyncPluginKey
  );
}

/**
 * Applies `update` to `room` with `origin`, and hands `keep` the bytes of each `update` event the
 * room emits meanwhile, with that event's origin: what a room re-encodes of what it applies, its
 * delete set naming every item the apply deleted in the room, the children it held under a
 * deleted element included, and what the room writes of its own while it applies (Yjs's format
 * cleanup).
 */
export function applyInRoom(
  room: Y.Doc,
  update: Uint8Array,
  origin: unknown,
  keep: (bytes: Uint8Array, origin: unknown) => void
): void {
  room.on("update", keep);
  try {
    Y.applyUpdate(room, update, origin);
  } finally {
    room.off("update", keep);
  }
}
