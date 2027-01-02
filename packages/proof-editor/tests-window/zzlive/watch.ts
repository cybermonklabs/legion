import type { Node as PmNode } from "@milkdown/kit/prose/model";
import type { Text } from "./carry";
import { gridOf, gridsOf } from "./own";
import { view } from "./question";
export { strict as secondOpinion } from "./closed";
export { harm } from "./harm";

const ALL = { has: () => true } as unknown as ReadonlySet<number>;
/** A gesture that changes the grid of a table leaves the grid that it left on its writer's page, or the one that was there. */
export function gridFault(from: Text, to: Text, before: Text, now: Text, ..._: unknown[]): string | null {
  const [a, b, s, n] = [from, to, before, now].map((text) => view(text, ALL)) as [ReturnType<typeof view>, ReturnType<typeof view>, ReturnType<typeof view>, ReturnType<typeof view>];
  for (const [id] of gridsOf(a, b)) if (n.blocks.has(id) && ![gridOf(b, id), gridOf(s, id)].includes(gridOf(n, id))) return `from ${gridOf(a, id)} to ${gridOf(b, id)} on the page, from ${gridOf(s, id)} to ${gridOf(n, id)} here`;
  return null;
}

/** Cells that stood in one column and do not any more, or that stand in one now and did not, in a table that is there in both texts. */
export function columnFault(before: PmNode, now: PmNode): string | null {
  const tables = (doc: PmNode) => { const out = new Map<string, { at: Map<string, number>; wide: Set<number> }>(); doc.descendants((node) => { if (node.type.name !== "table" || !node.attrs.blockId) return !node.isTextblock; const at = new Map<string, number>(), twice = new Set<string>(), wide = new Set<number>(); node.forEach((row) => { wide.add(row.childCount); row.forEach((cell, _, i) => { const id = cell.attrs.blockId as string | null; if (id && at.has(id)) twice.add(id); else if (id) at.set(id, i); }); }); for (const id of twice) at.delete(id); out.set(node.attrs.blockId as string, { at, wide }); return true; }); return out; };
  const old = tables(before); for (const [id, { at, wide }] of tables(now)) {
    const was = old.get(id); if (!was || was.wide.size > 1) continue; if (wide.size > 1) return `the rows of ${id.slice(0, 4)} have ${[...wide].join(" and ")} cells`; const to = new Map<number, number>(), from = new Map<number, number>();
    for (const [cell, i] of at) { const j = was.at.get(cell); if (j === undefined) continue; if ((to.get(j) ?? i) !== i || (from.get(i) ?? j) !== j) return `cell ${cell.slice(0, 4)} of ${id.slice(0, 4)} went from column ${j} to ${i}`; to.set(j, i); from.set(i, j); }
  }
  return null;
}
