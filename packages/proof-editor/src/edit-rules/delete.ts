import { Fragment, type Node as ProseMirrorNode } from "@milkdown/prose/model";
import { blockIdOf } from "../editor/schema/block-ids.js";
import { blockNoun } from "../typed-content.js";
import { requireWholeBlockAt } from "./anchors.js";
import { codePipeProblem } from "./cells.js";
import { withId } from "./copies.js";
import { refuseCrossing } from "./crossing.js";
import { admitsAfterContent, clauseOf, introducedBreak } from "./fits.js";
import type { AgentChange, Step } from "./messages.js";
import { quoted } from "./quoted.js";
import { blockIdAround, blockNotFound, type FoundQuote, findQuote } from "./quotes.js";
import { idsIn, LISTS, removalRoot, removed, withInstead } from "./removal.js";
import { EditRefused, type HeldBlock, invalidOp, type Rule, type Run } from "./run.js";
import { outsideSchema, shapeRefusal } from "./shape.js";

const CELLS: ReadonlySet<string> = new Set(["table_cell", "table_header"]);

interface Removal {
  readonly removes: number;
  readonly next: ProseMirrorNode;
}

function requireShape(run: Run, { removes, next }: Removal, field: string): void {
  const refusal = shapeRefusal(run.doc, next);
  if (refusal === undefined) return;
  requireWholeBlockAt(run, removes);
  throw invalidOp(field, refusal.message);
}

interface Kept {
  readonly kept: readonly ProseMirrorNode[];
  readonly standsInside: boolean;
}

function keptBlocks(run: Run, node: ProseMirrorNode, held: ReadonlySet<string>): Kept {
  if (node.isTextblock) return { kept: [], standsInside: false };
  const found = node.children.map((child): Kept => {
    const id = blockIdOf(child);
    return id !== null && !held.has(id)
      ? { kept: [child], standsInside: admitsAfterContent(node, child) }
      : keptBlocks(run, child, held);
  });
  const kept = found.flatMap((each) => each.kept);
  const standsInside = found.some((each) => each.standsInside);
  if (kept.length === 0) return { kept, standsInside };
  const isItem = node.type.name === "list_item";
  if (LISTS.has(node.type.name) || (isItem && kept[0].type.name === "paragraph")) {
    const shell = node.copy(Fragment.fromArray([...kept]));
    return { kept: [withId(shell, run.freshId())], standsInside };
  }
  const holdsListsAlone = isItem && kept.every(({ type }) => LISTS.has(type.name));
  return { kept: holdsListsAlone ? kept.flatMap(({ children }) => children) : kept, standsInside };
}

function keepingBlocks(
  run: Run,
  { pos }: HeldBlock,
  { kept, standsInside, field, id }: Kept & { readonly field: string; readonly id: string }
): ProseMirrorNode {
  const $pos = run.doc.resolve(pos);
  const { children } = $pos.parent;
  const [before, after] = [children.slice(0, $pos.index()), children.slice($pos.index() + 1)];
  const broken = introducedBreak($pos.parent, before, kept, after);
  const next = broken === undefined ? withInstead(run, pos, kept) : run.doc;
  const noun = blockNoun($pos.parent.type.name).replace(/^an? /, "");
  const refusal =
    broken === undefined
      ? shapeRefusal(run.doc, next)
      : outsideSchema(
          `they would stand in the ${noun} ${quoted(broken.holder.id)}, ${clauseOf(broken)}`
        );
  if (refusal === undefined) return next;
  const advice = standsInside ? "" : ", or write them outside that block";
  throw invalidOp(
    field,
    `block ${quoted(id)} holds blocks an earlier insert or move of this edit wrote inside it, which its delete keeps where it stood, and the blocks kept from the deleted block cannot stand where it stood: ${refusal.message}; delete those blocks by an operation of their own${advice}`
  );
}

function deleteBlock(run: Run, change: AgentChange, field: string, id: string): Step {
  const block = run.block(id);
  if (block === undefined) throw blockNotFound(run, change, field, id);
  const { node, pos } = block;
  if (run.seatsAt(pos) !== undefined) throw run.lacksBlockAt(pos);
  const held = idsIn(node).filter((each) => !run.wrote.has(each) || run.wrote.has(id));
  const { kept, standsInside } = keptBlocks(run, node, new Set(held));
  if (kept.length > 0) {
    requireWholeBlockAt(run, pos);
    run.guard = { ...run.guard, removes: run.pathTo(pos) };
    return run.step(keepingBlocks(run, block, { kept, standsInside, field, id }), {
      block: id,
      held,
    });
  }
  const root = removalRoot(run, pos);
  run.guard = { ...run.guard, removes: run.pathTo(root) };
  const next = removed(run, root);
  requireShape(run, { removes: root, next }, field);
  return run.step(next, { block: id, held });
}

function textblockRemoval(run: Run, { block, start }: FoundQuote): Removal | undefined {
  const pos = start - 1;
  const $pos = run.doc.resolve(pos);
  const { parent } = $pos;
  if (CELLS.has(parent.type.name)) return undefined;
  const alone = (at: number) => {
    const root = removalRoot(run, at);
    return { removes: root, next: removed(run, root) };
  };
  if (parent.type.name !== "list_item" || parent.firstChild !== block) return alone(pos);
  const item = $pos.before();
  if (parent.childCount === 1) return alone(item);
  const nested = parent.child(1);
  if (parent.childCount === 2 && LISTS.has(nested.type.name)) {
    return { removes: pos, next: withInstead(run, item, nested.children) };
  }
  throw invalidOp(
    "find",
    `outside Proof schema: list item has content besides its text; delete {block:${quoted(blockIdOf(parent) ?? "")}} removes the item with its content`
  );
}

function deleteText(run: Run, change: AgentChange, found: FoundQuote): Step {
  const { block, start, from, to } = found;
  if (from === start && to === start + block.content.size) {
    const removal = textblockRemoval(run, found);
    if (removal !== undefined) {
      run.guard = { ...run.guard, removes: run.pathTo(removal.removes) };
      requireShape(run, removal, "find");
      return run.step(removal.next, { held: [] });
    }
  }
  const before = block.content.cut(0, from - start);
  const shortened = block.copy(before.append(block.content.cut(to - start)));
  const next = withInstead(run, start - 1, [shortened]);
  requireShape(run, { removes: start - 1, next }, "find");
  const index = run.doc.resolve(from).index(0);
  const problem = codePipeProblem([run.doc.child(index)], [next.child(index)], {
    opening: "deleting find",
    value: change.find ?? "",
  });
  if (problem !== undefined) {
    const top = run.doc.resolve(from).before(1);
    throw run.seatsAt(top) === undefined ? invalidOp("find", problem) : run.lacksBlockAt(top);
  }
  return run.step(next, { held: [] });
}

function itemSelected(run: Run, { block, start, from }: FoundQuote): string {
  const { parent } = run.doc.resolve(start - 1);
  const id = parent.type.name === "list_item" && block === parent.firstChild && blockIdOf(parent);
  if (id) return id;
  throw new EditRefused({
    kind: "error",
    ...outsideSchema(
      `no list item carrying a block id holds the text a list marker selected at ${from}`
    ),
  });
}

export const deleteChange: Rule<AgentChange> = (run, change) => {
  const { block, find, occurrence } = change;
  if (block && find) throw invalidOp("find", "delete takes find or block, not both");
  if (block) return deleteBlock(run, change, "block", block);
  if (!find) throw invalidOp("find or block");
  const found = findQuote(run, "find", find, occurrence);
  const { start, block: textblock } = found;
  const whole = { from: start, to: start + textblock.content.size };
  refuseCrossing(run, change, found, { removed: found.byMarker ? whole : found });
  const quoteBlock = blockIdAround(run, found);
  run.guard = quoteBlock === undefined ? {} : { quoteBlock };
  return found.byMarker
    ? deleteBlock(run, change, "find", itemSelected(run, found))
    : deleteText(run, change, found);
};
