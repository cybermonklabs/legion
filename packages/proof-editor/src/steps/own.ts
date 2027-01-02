// An edit of structure by its own steps. Where nobody has changed what it stood in, its steps, found by names, do to the newest text what they did on its writer's page, and no rule is asked.
import { Fragment, Node, type Node as PmNode, type Schema, Slice } from "@milkdown/kit/prose/model";
import { AddMarkStep, AttrStep, RemoveMarkStep, ReplaceAroundStep, ReplaceStep, Step } from "@milkdown/kit/prose/transform";
import { belowTable, type Done, doStep, follow, manyLines, MoveStep, type Op, runs, Text, unrun, wentBy, withLooks } from "./carry";
import { clipped, crossed, holder, kept, movedBy, type View, view, witness } from "./question";

/** What an edit stood in, by names: the blocks that it changes, all that is around them, and what stands beside them, before and after it. Letters that others type into lines are no part of it. */
export interface Near {
  /** How many edits the gesture has. */ of: number;
  /** Each of these blocks with its type, its settings, the block around it, and its end: where somebody parted it, another block has that. */ looks: [number, string, string, number, number][];
  /** The block ids of the blocks that it changes: its steps would put an older one back. */ ids: [number, unknown][];
  /** A block between its two neighbours, 0 for none. */ rows: [number, number, number][];
  /** A place between two blocks in a third one, and what the gesture leaves or takes there. */ gaps: [number, number, number, number[]][];
  /** The lines before and behind such a place, 0 for none, and those in between. */ lines: [number, number, number[]][];
  /** The first line of the block behind such a place, and the last one of the block before it. */ rims: [number, number, "first" | "last"][];
  /** Blocks that the gesture makes. */ made: number[];
  /** What a step takes out and writes anew, and how that looked: the step would bring all of it back as its writer knew it. */ again: [number[], string];
  /** Of a gesture that only moves or changes blocks, what it makes of each of them: type and settings, the types around it, the block that it is in or -1 for a new one, the blocks before and behind it there, the lines before and behind it, and the old neighbours that it leaves. */ then: [number, string, string, number, number[], number[], number, number, number[]][];
  /** New blocks that are a half of one that stood there, or a list around an item of one: the start and the end of each, a letter or a block that it has from that one, and how that one looked. */ copies: [number, number, number, string][];
  /** What its writer saw around it before and after, as documents with their names. */ seen: [unknown, number[], unknown, number[]];
  /** Tables that get other rows or columns or another header: what they had, and what they have then. */ grids: [number, string, string][];
  /** The letters that its writer saw in these tables: all others in what goes are of somebody else. */ saw: number[];
  /** All that the gesture takes out for good, and all that it puts in, as runs. */ gone: number[]; came: number[];
  /** The letters that the gesture puts in, by lines, as runs. */ words: number[][];
  /** Letters at the ends of what a step goes around: without them it has no place. */ stand: number[];
  /** Two lines that the gesture joins or takes out together follow each other. */ next: [number, number][];
  /** The words that a block held, as runs. */ holds: [number, number[]][];
  /** Lines that go away with their words. */ ends: number[];
  /** What is taken out in one piece, with the ends of lines that stay in it, as runs. */ cuts: number[][];
}
/** A step and the names of the tokens at its ends. `lead` and `tail` are what it takes out; of a move, what its target stands between. `soft` are the letters in it: others can have deleted them. `left`, for a place in a line: all that stands before it there, the nearest first, and last the line itself. */
export interface Named { step: Record<string, unknown>; put: number[]; lead: number[]; tail: number[]; soft: number[]; left?: number[]; l: number; r: number }

/** All names that these two hold: where one of them comes back by somebody's undo, it has to be known. */
export const namesOf = (near: Near | undefined, steps: readonly Named[] | undefined): number[] => [
  ...(near ? [...near.looks.flatMap(([id, , , up, end]) => [id, up, end]), ...near.rows.flat(), ...near.gaps.flatMap(([up, l, r, was]) => [up, l, r, ...was]), ...near.lines.flatMap(([x, y, was]) => [x, y, ...was]), ...near.rims.flatMap(([id, line]) => [id, line]), ...near.made, ...near.stand, ...unrun(near.again[0]), ...unrun(near.saw), ...unrun(near.gone), ...unrun(near.came), ...near.then.flatMap(([id, , , ...around]) => [id, ...around.flat()]), ...near.copies.flatMap(([id, end, from]) => [id, end, from]), ...near.words.flatMap(unrun), ...near.grids.flatMap(([id, was, is]) => [id, ...(`${was} ${is}`.match(/\d+/g) ?? []).map(Number)]), ...near.next.flat(), ...near.holds.flatMap(([id, held]) => [id, ...unrun(held)]), ...near.ends, ...near.cuts.flatMap(unrun)] : []),
  ...(steps ?? []).flatMap(({ put, lead, tail, left, l, r }) => [...unrun(put), ...unrun(lead), ...unrun(tail), ...unrun(left ?? []), l, r]),
];

const ALL = { has: () => true } as unknown as ReadonlySet<number>;
/** A step that stays within one line, or changes only marks. */
const inLine = (step: Step, doc: PmNode): boolean => {
  if (step instanceof AddMarkStep || step instanceof RemoveMarkStep) return true; if (!(step instanceof ReplaceStep)) return false;
  const $from = doc.resolve(step.from); return $from.parent.inlineContent && $from.sameParent(doc.resolve(step.to)) && !step.slice.openStart && !step.slice.openEnd && step.slice.content.content.every((node) => node.isInline);
};

/** What a gesture stood in, or null where all its steps stay within one line: letters have rules of their own. */
export function nearOf(edits: readonly { op: Op; auto: boolean; on: { from: Text; to: Text; steps: readonly Pick<Done, "step" | "put">[] } }[]): Near | null {
  if (edits.every(({ auto, on }) => { let text: Text | undefined = on.from; return auto || on.steps.every(({ step, put }) => { const fine = !!text && inLine(step, text.doc); text = text?.put(step, put)?.text; return fine; }); })) return null;
  const a = view(edits[0]!.on.from, ALL), b = view(edits.at(-1)!.on.to, ALL), moved = movedBy(edits.map(({ op }) => op)), mine = new Set<number>(), shifted = new Set<number>(moved), near: Near = { of: edits.length, looks: [], ids: [], rows: [], gaps: [], lines: [], rims: [], made: [], again: [[], ""], then: [], copies: [], seen: clipped(edits[0]!.on.from, edits.at(-1)!.on.to).flatMap((t) => [t.doc.toJSON(), runs([...t.ids])]) as Near["seen"], grids: [], saw: [], gone: [], came: [], words: [], stand: [], next: [], holds: [], ends: [], cuts: [] }, known = new Set<number>();
  for (const id of new Set([...a.blocks.keys(), ...b.blocks.keys()])) if (lookOf(a, id) !== lookOf(b, id)) mine.add(id);
  for (const [c, { line, marks }] of a.letters) { const is = b.letters.get(c); if (is?.line !== line || is.marks.size !== marks.size || [...marks].some((mark) => !is.marks.has(mark))) { mine.add(line); if (is) mine.add(is.line); } }
  for (const [c, { line }] of b.letters) if (!a.letters.has(c)) mine.add(line);
  for (const [up, row] of b.rows) { const past = crossed(a.rows.get(up) ?? [], row), own = [...past].filter((id) => moved.has(id)); for (const id of own.length ? own : past) { mine.add(id); shifted.add(id); } }
  const look = (id: number | undefined) => { const block = id ? a.blocks.get(id) : undefined; if (block && !known.has(id!)) { known.add(id!); near.looks.push([id!, block.type, kept(block), block.up, block.end]); } }, upwards = (v: View, id: number) => { for (let up = v.blocks.get(id)!.up; up; up = v.blocks.get(up)!.up) look(up); };
  const comes = (id: number): boolean => !a.blocks.has(id) || a.blocks.get(id)!.up !== b.blocks.get(id)?.up || shifted.has(id);
  const held = (id: number): boolean => { for (let at = id; at; at = b.blocks.get(at)!.up) if (comes(at)) return true; return false; }, free = (line: number) => a.blocks.has(line) && !held(line);
  for (const id of mine) {
    const was = a.blocks.get(id), is = b.blocks.get(id);
    if (was) {
      const row = a.rows.get(was.up)!, i = row.indexOf(id), words = a.order.slice(was.from, was.to); look(id); near.ids.push([id, was.attrs.blockId ?? null]); upwards(a, id); look(row[i - 1]); look(row[i + 1]); near.rows.push([id, row[i - 1] ?? 0, row[i + 1] ?? 0]); near.holds.push([id, runs(words)]);
      if (!is && a.words.has(id) && !words.some((c) => b.letters.has(c))) near.ends.push(id);
    }
    if (!is || !comes(id) || (is.up && !a.blocks.has(is.up))) continue; upwards(b, id);
    const row = b.rows.get(is.up)!, i = row.indexOf(id), l = row.slice(0, i).reverse().find((one) => !comes(one)), r = row.slice(i + 1).find((one) => !comes(one)); look(l); look(r); near.gaps.push([is.up, l ?? 0, r ?? 0, gapIn(a, is.up, l ?? 0, r ?? 0)!]); if (!was) near.made.push(id); if (l) near.rims.push([l, rim(a, l, "last"), "last"]); if (r) near.rims.push([r, rim(a, r, "first"), "first"]);
    const first = b.lines.findIndex((line) => under(b, line, id)), x = b.lines.slice(0, Math.max(0, first)).reverse().find(free) ?? 0, y = b.lines.slice(first + 1).find(free) ?? 0; if (first >= 0) near.lines.push([x, y, linesIn(a, x, y) ?? []]);
  }
  a.lines.forEach((x, i) => { const y = a.lines[i + 1]; if (y !== undefined && mine.has(x) && mine.has(y) && !(b.blocks.has(x) && b.blocks.has(y))) near.next.push([x, y]); });
  let cut: number[] = []; const { from } = edits[0]!.on, { to } = edits.at(-1)!.on, close = () => { while (cut.length && to.has(cut.at(-1)!)) cut.pop(); if (cut.length > 1) near.cuts.push(runs(cut)); cut = []; }; for (const id of from.ids) if (!to.has(id) || (cut.length && !a.letters.has(id))) cut.push(id); else close(); close();
  const again = new Set(edits.flatMap(({ on }) => on.steps.flatMap(({ put }) => put.filter((id) => from.has(id))))); if (again.size) near.again = [runs([...again]), signsOf(a, [...again])];
  near.grids = gridsOf(a, b); if (near.grids.length) near.grids.push(...[...b.blocks].flatMap(([id, { type }]): Near["grids"] => (type === "table" && !a.blocks.has(id) ? [[id, "", gridOf(b, id)]] : []))); if (near.grids.length) near.saw = runs(a.order.filter((c) => near.grids.some(([id]) => under(a, a.letters.get(c)!.line, id)))); for (const line of b.lines) { const fresh = (b.words.get(line) ?? []).filter((c) => !a.letters.has(c)); if (fresh.length) near.words.push(runs(fresh)); }
  const stood = (id: number): boolean => a.blocks.has(id) || (b.rows.get(id) ?? []).some(stood), still = a.letters.size === b.letters.size && [...a.letters].every(([c, { line, marks }]) => { const is = b.letters.get(c); return is?.line === line && is.marks.size === marks.size && [...marks].every((mark) => is.marks.has(mark)); });
  if (still && !near.grids.length && a.lines.every((line) => b.blocks.has(line)) && [...b.blocks.keys()].every(stood)) for (const [id, is] of b.blocks) {
    const was = a.blocks.get(id); if (!was || (was.type === is.type && kept(was) === kept(is) && was.up === is.up && !shifted.has(id) && typesAround(a, id) === typesAround(b, id))) continue; const row = b.rows.get(is.up)!, i = row.indexOf(id), old = a.rows.get(was.up)!, knew = (one: number) => a.blocks.has(one), at = b.lines.findIndex((line) => under(b, line, id)), free = (line: number) => a.blocks.has(line) && !under(b, line, id);
    near.then.push([id, `${is.type} ${kept(is)}`, typesAround(b, id), !is.up || a.blocks.has(is.up) ? is.up : -1, row.slice(0, i).filter(knew), row.slice(i + 1).filter(knew), b.lines.slice(0, at).reverse().find(free) ?? 0, b.lines.slice(at).find(free) ?? 0, was.up === is.up ? [] : [old[old.indexOf(id) - 1], old[old.indexOf(id) + 1]].filter((one) => one !== undefined && !row.includes(one))]);
  }
  for (const [id, is] of b.blocks) if (!a.blocks.has(id)) { const from = witness(a, b, id); if (from) near.copies.push([id, is.end, from, `${is.type} ${kept(is)}`]); }
  near.gone = runs(from.ids.filter((id) => !to.has(id))); near.came = runs(to.ids.filter((id) => !from.has(id)));
  // A step can also take a line out and put it back elsewhere with the same names.
  for (const { on } of edits) { let now = on.from; for (const { step, put } of on.steps) { const ranges = step instanceof ReplaceStep ? [[step.from, step.to]] : step instanceof ReplaceAroundStep ? [[step.from, step.gapFrom], [step.gapTo, step.to]] : []; for (const [x, y] of ranges) { const all = now.ids.slice(x, y).filter((id) => from.has(id)); if (all.length > 1 && whole(all, from, a)) near.cuts.push(runs(all)); } if (step instanceof ReplaceAroundStep && step.gapTo > step.gapFrom) near.stand.push(...[now.ids[step.gapFrom]!, now.ids[step.gapTo - 1]!].filter((id) => a.letters.has(id))); now = now.put(step, put)!.text; } }
  return near;
}
const lookOf = (v: View, id: number): string => { const block = v.blocks.get(id); return block ? `${block.type} ${kept(block)} ${block.up} ${block.end}` : ""; };
/** What stands between two blocks in a third one, or null where one of them is not in it or they stand the other way round. */
function gapIn(v: View, up: number, l: number, r: number): number[] | null { const row = v.rows.get(up), from = l && row ? row.indexOf(l) : -1, to = r && row ? row.indexOf(r) : (row?.length ?? 0); return !row || (l && from < 0) || to <= from ? null : row.slice(from + 1, to); }
const under = (v: View, line: number, id: number): boolean => { for (let at = line; at; at = v.blocks.get(at)!.up) if (at === id) return true; return false; };
const rim = (v: View, id: number, side: "first" | "last"): number => (side === "first" ? v.lines.find((line) => under(v, line, id)) : v.lines.filter((line) => under(v, line, id)).at(-1)) ?? 0;
/** The lines between two others, or null where these two do not follow in this order. */
function linesIn(v: View, x: number, y: number): number[] | null { const from = x ? v.lines.indexOf(x) : -1, to = y ? v.lines.indexOf(y) : v.lines.length; return (x && from < 0) || to <= from ? null : v.lines.slice(from + 1, to); }
/** What stands under these names, with marks, types and settings. */
const signsOf = (v: View, ids: readonly number[]): string => ids.map((id) => { const letter = v.letters.get(id), block = v.blocks.get(id); return letter ? `${letter.what}${[...letter.marks].sort().join()}` : block ? `${block.type} ${kept(block)}` : ""; }).join("\u0001");
/** The rows of a table and the cells in each, by their names, and which row is the header. */
export const gridOf = (v: View, table: number): string => (v.rows.get(table) ?? []).map((row) => `${v.blocks.get(row)!.type} ${row}: ${(v.rows.get(row) ?? []).join()}`).join("; ");
/** The tables that have another grid in the second text, or are gone there, and both grids. */
export const gridsOf = (a: View, b: View): Near["grids"] => [...a.blocks].flatMap(([id, { type }]): Near["grids"] => { if (type !== "table") return []; const was = gridOf(a, id), is = gridOf(b, id); return was === is ? [] : [[id, was, is]]; });
/** The first of these tables whose grid is not the one that the writer saw before the gesture, or after it. A table that is gone has none. */
export const rebuilt = (grids: Near["grids"], text: Text, after = false): number | undefined => { if (!grids.length) return undefined; const v = view(text, ALL); return grids.find(([id, was, is]) => gridOf(v, id) !== (after ? is : was))?.[0]; };
/** The same for the way back. */
export const gridsBack = (from: Text, to: Text): Near["grids"] => gridsOf(view(to, ALL), view(from, ALL));
/** The words of a gesture that does not come, in paragraphs behind the table or the block that they were for, or null where none can stand there. */
export function beside(lines: readonly (readonly [number, PmNode])[][], table: number, text: Text, next: number, name: () => number, blockId: () => string | null): { done: Done; text: Text; block: string | null } | null {
  const { paragraph } = text.doc.type.schema.nodes, block = blockId(), nodes = lines.map((line, i) => paragraph!.create({ blockId: i ? blockId() : block }, Fragment.fromArray(line.map(([, node]) => node))));
  const ids = lines.flatMap((line) => [name(), ...line.map(([id]) => id), name()]); for (const at of belowTable(text, table)) { const out = doStep(new ReplaceStep(at, at, new Slice(Fragment.from(nodes), 0, 0)), text, ids, next); if (out) return { ...out, block }; } return null;
}
/** What others typed in rows, columns or tables that go now, in one paragraph below each table, or null where nothing of theirs is in them. A letter keeps no cell: alone in its row it would stand under another heading. */
export function saveLetters(grids: Near["grids"], saw: ReadonlySet<number>, start: Text, next: number, name: () => number, blockId: () => string | null): { done: Done[]; text: Text } | null {
  const done: Done[] = [], take = (out: { done: Done; text: Text } | null) => { if (out) { done.push(out.done); ({ text } = out); } return out !== null; }, names = (grid: string) => (grid.match(/\d+/g) ?? []).map(Number), stay = new Set(grids.flatMap(([, , is]) => names(is))); let text = start;
  for (const [table, was] of grids) {
    const v = view(text, ALL), goes = new Set(names(was).filter((id) => !stay.has(id))); if (!v.blocks.has(table)) continue;
    const ids = v.lines.filter((line) => { for (let at = line; at; at = v.blocks.get(at)!.up) if (goes.has(at)) return true; return false; }).flatMap((line) => v.words.get(line)!).filter((id) => !saw.has(id)); if (!ids.length) continue;
    const nodes = ids.map((id) => { const at = text.find(id); return text.doc.slice(at, at + 1).content.firstChild!; }), paragraph = text.doc.type.schema.nodes.paragraph!.create({ blockId: blockId() }, Fragment.fromArray(nodes)), held = text;
    for (const id of [...ids].reverse()) { const at = text.find(id); take(doStep(new ReplaceStep(at, at + 1, Slice.empty), text, [], next)); }
    const put = [name(), ...ids, name()]; if (!belowTable(text, table).some((at) => take(doStep(new ReplaceStep(at, at, new Slice(Fragment.from(paragraph), 0, 0)), text, put, next)))) { done.splice(-ids.length); text = held; }
  }
  return done.length ? { done, text } : null;
}
const typesAround = (v: View, id: number): string => { const out: string[] = []; for (let at = v.blocks.get(id)!.up; at; at = v.blocks.get(at)!.up) out.push(v.blocks.get(at)!.type); return out.join(); };
/** Whether somebody else has done the same since, so that the text stands as the gesture wants it. */
export function already(near: Near, text: Text): boolean {
  // The same row can be gone by somebody else, or an undo can find it there, because its deletion did not take effect.
  if (near.grids.length) { const gone = unrun(near.gone), came = unrun(near.came); return gone.length + came.length > 0 && !gone.some((id) => text.has(id)) && came.every((id) => text.has(id)); }
  if (!near.then.length) return false; const s = view(text, ALL);
  return near.then.every(([id, look, types, up, l, r, x, y, left]) => { const is = s.blocks.get(id); if (!is || `${is.type} ${kept(is)}` !== look || typesAround(s, id) !== types || (up >= 0 && is.up !== up)) return false; const row = s.rows.get(is.up)!, i = row.indexOf(id), at = s.lines.findIndex((line) => under(s, line, id)), before = s.lines.slice(0, at), behind = s.lines.slice(at); return !left.some((one) => row.includes(one)) && (x ? before.includes(x) : !at) && (!y || behind.includes(y)) && l.every((one) => row.indexOf(one) < i) && r.every((one) => !row.includes(one) || row.indexOf(one) > i) && (!l.length || row.includes(l.at(-1)!)) && (!r.length || row.includes(r[0]!)); });
}
/** The edits of a gesture, with the newest type and settings for each block that is a copy of one that stood there. Not for an undo: a line that it makes again is as it was on its writer's page. */
export function renewed<E extends { op: Op }>(near: Near | undefined, edits: readonly E[], text: Text): readonly E[] {
  const fresh = new Map<number, PmNode>(); if (near?.copies.length) { const s = view(text, ALL); for (const [id, end, from, look] of near.copies) { const up = holder(s, from), is = s.blocks.get(up); if (!is || `${is.type} ${kept(is)}` === look) continue; const node = text.doc.nodeAt(text.find(up))!; fresh.set(id, node); fresh.set(end, node); } }
  return !fresh.size ? edits : edits.map((edit) => ({ ...edit, op: withLooks(edit.op, fresh) }));
}
/** Whether no letter of others stands among these names. */
function whole(all: readonly number[], text: Text, v: View): boolean { const own = new Set(all), at = all.filter((id) => text.has(id)).map((id) => text.find(id)).sort((x, y) => x - y); return !at.length || text.ids.slice(at[0], at.at(-1)).every((id) => own.has(id) || !v.letters.has(id)); }
/** The two texts that the writer saw. */
export const seenBy = ({ seen: [from, held, to, now] }: Near, schema: Schema): [Text, Text] => [new Text(Node.fromJSON(schema, from), unrun(held)), new Text(Node.fromJSON(schema, to), unrun(now))];
/** Whether all that the gesture stood in is the same in this text. */
export function unchanged(near: Near, text: Text): boolean {
  const s = view(text, ALL), lineAt = new Map(s.lines.map((id, i) => [id, i])), words = new Map(near.holds.map(([id, held]) => [id, unrun(held)]));
  return near.looks.every(([id, type, attrs, up, end]) => lookOf(s, id) === `${type} ${attrs} ${up} ${end}`)
    && near.ids.every(([id, is]) => (s.blocks.get(id)!.attrs.blockId ?? null) === is)
    && near.rows.every(([id, l, r]) => { const row = s.rows.get(s.blocks.get(id)!.up)!, i = row.indexOf(id); return (row[i - 1] ?? 0) === l && (row[i + 1] ?? 0) === r; })
    && near.gaps.every(([up, l, r, was]) => gapIn(s, up, l, r)?.join() === was.join())
    && near.lines.every(([x, y, was]) => linesIn(s, x, y)?.join() === was.join())
    && near.rims.every(([id, line, side]) => rim(s, id, side) === line)
    && !near.made.some((id) => text.has(id))
    && near.stand.every((id) => text.has(id))
    && unrun(near.again[0]).every((id) => text.has(id)) && signsOf(s, unrun(near.again[0])) === near.again[1]
    && near.next.every(([x, y]) => s.lines[lineAt.get(x)! + 1] === y)
    && near.holds.every(([id]) => { const { from, to } = s.blocks.get(id)!; return words.get(id)!.every((c) => { const at = s.letters.get(c)?.at; return at === undefined || (at >= from && at < to); }); })
    && near.ends.every((id) => { const own = new Set(words.get(id)); return s.words.get(id)!.every((c) => own.has(c)); })
    && near.cuts.every((all) => whole(unrun(all), text, s));
}

/** A step by the names at its ends, or null for one that changes only marks. */
export function named(step: Step, put: readonly number[], { ids, doc }: Text): Named | null {
  const json = step.toJSON() as Record<string, unknown>, at = (pos: number) => ids[pos] ?? 0, all = (lead: readonly number[], tail: readonly number[], l: number, r: number): Named => ({ step: json, put: runs(put), lead: runs(lead), tail: runs(tail), soft: runs([...lead, ...tail].filter((id) => letters.has(id))), l, r }), letters = new Set<number>(); if (step instanceof ReplaceStep || step instanceof ReplaceAroundStep) doc.nodesBetween(step.from, step.to, (node, pos) => { if (node.isInline) for (let i = 0; i < node.nodeSize; i++) letters.add(ids[pos + i]!); return true; });
  if (step instanceof ReplaceStep) { const $at = step.from === step.to ? doc.resolve(step.from) : null; return { ...all(ids.slice(step.from, step.to), [], at(step.from - 1), at(step.to)), ...($at?.parent.inlineContent ? { left: runs(ids.slice($at.before(), step.from).reverse()) } : {}) }; }
  if (step instanceof ReplaceAroundStep) return all(ids.slice(step.from, step.gapFrom), ids.slice(step.gapTo, step.to), at(step.gapFrom), at(step.gapTo - 1));
  if (step instanceof MoveStep) return all([at(step.target - 1)], [at(step.target)], at(step.from), at(step.to - 1));
  return step instanceof AttrStep ? all([], [], at(step.pos), 0) : null;
}
/** The step where its names stand now, or null where they do not stand together. */
function placed({ step, lead: first, tail: last, soft, left: line, l: beside, r }: Named, text: Text, schema: Schema, next: number): Step | null {
  const letters = new Set(unrun(soft)), l = line ? (unrun(line).find((id) => text.has(id)) ?? beside) : beside, still = (all: readonly number[]) => unrun(all).filter((id) => text.has(id) || !letters.has(id)), lead = still(first), tail = still(last), { ids } = text, stand = (own: readonly number[], at: number) => at >= 0 && own.every((id, i) => ids[at + i] === id), behind = (id: number) => (id ? text.find(id) + 1 || -1 : 0), before = (id: number) => (id ? text.find(id) : ids.length), make = (places: Record<string, number>) => (Object.values(places).some((pos) => pos < 0) ? null : Step.fromJSON(schema, { ...step, ...places }));
  if (step.stepType === "replace") {
    if (lead.length) { const from = text.find(lead[0]!); return stand(lead, from) ? make({ from, to: from + lead.length }) : null; }
    const left = behind(l), right = before(r), from = left < 0 ? right : left; if (from < 0) return null;
    // Letters that others typed at the place itself may stand on either side of it.
    if (left >= 0 && right >= 0 && left !== right) { const $from = text.doc.resolve(left); if (right < left || !$from.parent.inlineContent || !$from.sameParent(text.doc.resolve(right))) return null; }
    const at = right > from && ids.slice(from, right).every((id) => id >= next) && Step.fromJSON(schema, step as never) instanceof ReplaceStep && manyLines(Slice.fromJSON(schema, step.slice as never)) ? right : from; return make({ from: at, to: at });
  }
  if (step.stepType === "replaceAround") {
    const from = lead.length ? text.find(lead[0]!) : text.find(l), gapFrom = from + lead.length, gapTo = tail.length ? text.find(tail[0]!) : text.find(r) + 1; return from >= 0 && gapTo >= gapFrom && stand(lead, from) && stand(tail, gapTo) ? make({ from, gapFrom, gapTo, to: gapTo + tail.length }) : null;
  }
  if (step.stepType === "attr") return make({ pos: text.find(l) });
  const target = behind(lead[0] ?? 0); return target === before(tail[0] ?? 0) ? make({ from: text.find(l), to: text.find(r) + 1, target }) : null;
}
/** Whether the second text is the first one, but for ids that the page gave to blocks in between. */
export const follows = (a: Text, b: Text): boolean => a.ids === b.ids || (a.ids.length === b.ids.length && a.ids.every((id, i) => id === b.ids[i]));
type Made = { on: { from: Text; to: Text; steps: readonly Pick<Done, "step" | "put">[] } };
/** The steps of a gesture the other way round, from the last to the first, each on the text that it was made on. */
export const turned = (edits: readonly Made[]): Made["on"][] => edits.flatMap(({ on }) => {
  let text = on.from; return on.steps.map(({ step, put }): Made["on"] => { const from = text, { took } = follow(from.ids, wentBy(step), put); text = from.put(step, put)!.text; return { from: text, to: from, steps: [{ step: step.invert(from.doc), put: took }] }; });
}).reverse();
/** What these steps took away, each token as it looked before the first of them. */
function taken(steps: readonly { inverse: Step; took: readonly number[] }[]): string {
  const looks = new Map<number, string>(), values: unknown[] = [];
  for (const { inverse, took } of steps) {
    if (inverse instanceof AttrStep) { values.push([inverse.attr, inverse.value]); continue; }
    if (!(inverse instanceof ReplaceStep || inverse instanceof ReplaceAroundStep)) continue;
    const { content, openStart, openEnd } = inverse.slice, tokens: string[] = [];
    const each = (node: PmNode): void => {
      if (node.isText) { const marks = JSON.stringify(node.marks.map((mark) => mark.toJSON() as unknown)); tokens.push(...node.text!.split("").map((unit) => unit + marks)); return; }
      tokens.push(`${node.type.name} ${kept({ type: node.type.name, attrs: node.attrs })}`); node.forEach(each); if (!node.isLeaf) tokens.push(node.type.name);
    };
    content.forEach(each);
    tokens.slice(openStart, tokens.length - openEnd).forEach((look, i) => { const id = took[i]!; if (!looks.has(id)) looks.set(id, look); });
  }
  return JSON.stringify([[...looks].sort(([x], [y]) => x - y), values]);
}
/** Whether the gesture took from the text in its order just what it took on its writer's page. Else its own steps would bring back what somebody else had deleted or changed before it landed. */
export const tookSame = (turns: readonly Made["on"][], landed: readonly Done[]): boolean => taken(turns.map(({ steps: [one] }) => ({ inverse: one!.step, took: one!.put })).reverse()) === taken(landed);
/** Whether the gesture put into the text in its order just what it put in on its writer's page. The landing can have brought back a block for its words, and that goes with them. */
export function madeSame(steps: readonly Pick<Done, "put">[], turns: readonly Made["on"][], landed: readonly Done[]): boolean {
  const made = (all: readonly Pick<Done, "put" | "took">[]) => [...new Set(all.flatMap(({ put, took }) => { const old = new Set(took); return put.filter((id) => !old.has(id)); }))].sort((x, y) => x - y).join(); return made(steps.map(({ put }, i) => ({ put: [...put], took: turns.at(-1 - i)!.steps[0]!.put }))) === made(landed);
}
/** An edit on this text by its own steps, or null where one of them does not fit. */
export function byNames(steps: readonly Named[], start: Text, next: number): { done: Done[]; text: Text } | null {
  const done: Done[] = []; let text = start;
  for (const one of steps) {
    const step = placed(one, text, text.doc.type.schema, next), put = unrun(one.put), took = new Set([...unrun(one.lead), ...unrun(one.tail)]); if (!step || put.some((id) => text.has(id) && !took.has(id))) return null;
    const out = doStep(step, text, put, next); if (!out) return null; done.push(out.done); ({ text } = out);
  }
  return { done, text };
}
