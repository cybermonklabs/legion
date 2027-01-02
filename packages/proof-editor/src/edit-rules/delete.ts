import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import { blockIdOf } from "../editor/schema/block-ids.js";
import { codePipeProblem } from "./cells.js";
import { refuseCrossing } from "./crossing.js";
import type { AgentChange, Step } from "./messages.js";
import { quoted } from "./quoted.js";
import { blockIdAround, blockNotFound, type FoundQuote, findQuote } from "./quotes.js";
import { EditRefused, invalidOp, type Rule, type Run } from "./run.js";
import { idsIn, LISTS, removalRoot, removed, withInstead } from "./removal.js";
import { outsideSchema, shapeRefusal } from "./shape.js";

const CELLS: ReadonlySet<string> = new Set(["table_cell", "table_header"]);

function stepTo(
  run: Run,
  next: ProseMirrorNode,
  field: string,
  deleted?: Step["deleted"]
): Step {
  const refusal = shapeRefusal(run.doc, next);
  if (refusal !== undefined) throw invalidOp(field, refusal.message);
  return run.step(next, deleted);
}

function deleteBlock(run: Run, change: AgentChange, field: string, id: string): Step {
  const block = run.block(id);
  if (block === undefined) throw blockNotFound(run, change, field, id);
  const { node, pos } = block;
  if (run.seatsAt(pos) !== undefined) throw run.lacksBlockAt(pos);
  const held = idsIn(node).filter((each) => !run.wrote.has(each) || run.wrote.has(id));
  const root = removalRoot(run, pos);
  run.guard = { ...run.guard, removes: run.pathTo(root) };
  return stepTo(run, removed(run, root), field, { block: id, held });
}

interface TextblockRemoval {
  readonly removes: number;
  readonly next: ProseMirrorNode;
}

function textblockRemoval(run: Run, { block, start }: FoundQuote): TextblockRemoval | undefined {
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
      return stepTo(run, removal.next, "find");
    }
  }
  const before = block.content.cut(0, from - start);
  const shortened = block.copy(before.append(block.content.cut(to - start)));
  const next = withInstead(run, start - 1, [shortened]);
  const refusal = shapeRefusal(run.doc, next);
  if (refusal !== undefined) throw invalidOp("find", refusal.message);
  const index = run.doc.resolve(from).index(0);
  const problem = codePipeProblem([run.doc.child(index)], [next.child(index)], {
    opening: "deleting find",
    value: change.find ?? "",
  });
  if (problem !== undefined) {
    const top = run.doc.resolve(from).before(1);
    throw run.seatsAt(top) === undefined ? invalidOp("find", problem) : run.lacksBlockAt(top);
  }
  return run.step(next);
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
