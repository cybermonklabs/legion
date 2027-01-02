// The question at the end: did a gesture do to the newest text what it did on its writer's page, and nothing else? It is asked from four texts, by the names of letters and blocks, and knows no kind of edit.
import { Fragment, type Node as PmNode } from "@milkdown/kit/prose/model";
import { type Op, Text } from "./carry";

interface Block { type: string; attrs: Record<string, unknown>; up: number; end: number; depth: number; /** Its letters in the order of the text: the first one, and the one behind the last. */ from: number; to: number }
export interface View { blocks: Map<number, Block>; rows: Map<number, number[]>; letters: Map<number, { line: number; marks: Set<string>; at: number; /** The letter itself, or a leaf with its settings. */ what: string }>; order: number[]; /** Lines and blocks without content, in the order of the text. */ lines: number[]; words: Map<number, number[]> }
/** What plugins work out themselves from the rest of the text. */
const DERIVED = new Set(["blockId", "id", "label", "listType", "alignment", "spread"]);
/** A text by its names. Of a block at the top whose name is not in `near`, only the block itself is in it. */
export function view(t: Text, near: ReadonlySet<number>): View {
  const out: View = { blocks: new Map(), rows: new Map(), letters: new Map(), order: [], lines: [], words: new Map() };
  const walk = (node: PmNode, start: number, up: number, depth: number): void => { const row: number[] = []; out.rows.set(up, row); node.forEach((child, offset) => {
    const at = start + offset, name = t.ids[at]!;
    if (child.isInline) { const marks = new Set(child.marks.map((mark) => `${mark.type.name} ${JSON.stringify(mark.attrs)}`)); for (let i = 0; i < child.nodeSize; i++) { const id = t.ids[at + i]!; out.letters.set(id, { line: up, marks, at: out.order.length, what: child.isText ? child.text![i]! : `${child.type.name} ${JSON.stringify(child.attrs)}` }); out.order.push(id); out.words.get(up)!.push(id); } return; }
    row.push(name); out.blocks.set(name, { type: child.type.name, attrs: child.attrs, up, end: child.isLeaf ? name : t.ids[at + child.nodeSize - 1]!, depth, from: out.order.length, to: 0 });
    if (child.isTextblock || child.isLeaf) { out.lines.push(name); out.words.set(name, []); } if (!child.isLeaf && (depth || near.has(name))) walk(child, at + 1, name, depth + 1); out.blocks.get(name)!.to = out.order.length;
  }); };
  walk(t.doc, 0, 0, 0); return out;
}
/** The blocks at the top of a text, each with its place. */
const topsOf = (t: Text): { node: PmNode; at: number }[] => { const out: { node: PmNode; at: number }[] = []; t.doc.forEach((node, at) => { out.push({ node, at }); }); return out; };
/** The names in all blocks at the top that one of these changes touches, in the next ones with words on each side, and in all that share a name with them in any of the texts. In a long text the question reads only these. */
function nearOf(...changes: (readonly [Text, Text])[]): Set<number> {
  const near = new Set<number>(), all = changes.flatMap(([x, y]) => [x, y].map((t) => ({ t, tops: topsOf(t) }))), take = (t: Text, { node, at }: { node: PmNode; at: number }) => { for (let i = at; i < at + node.nodeSize; i++) near.add(t.ids[i]!); };
  for (let c = 0; c < all.length; c += 2) {
    const [x, y] = [all[c]!, all[c + 1]!], same = (p: { node: PmNode; at: number } | undefined, q: { node: PmNode; at: number } | undefined) => { if (!p || !q || p.node !== q.node) return false; for (let i = 0; i < p.node.nodeSize; i++) if (x.t.ids[p.at + i] !== y.t.ids[q.at + i]) return false; return true; };
    let i = 0, j = 0; while (same(x.tops[i], y.tops[i])) i++; while (j < Math.min(x.tops.length, y.tops.length) - i && same(x.tops[x.tops.length - 1 - j], y.tops[y.tops.length - 1 - j])) j++;
    for (const { t, tops } of [x, y]) { let first = i, last = tops.length - j; while (first > 0 && !tops[--first]!.node.textContent); while (last < tops.length && !tops[last++]!.node.textContent); for (const one of tops.slice(first, last)) take(t, one); }
  }
  for (let grew = true; grew;) {
    grew = false;
    for (const one of all) one.tops = one.tops.filter((top) => { const size = near.size; for (let i = top.at; i < top.at + top.node.nodeSize; i++) if (near.has(one.t.ids[i]!)) { take(one.t, top); grew ||= near.size > size; return false; } return true; });
  }
  return near;
}
/** What stands at a place, as a word or a letter: all else here trusts the names. */
const signAt = ({ doc }: Text, at: number): string => { const node = at < 0 || at >= doc.content.size ? null : doc.nodeAt(at); if (!node) return ""; if (!node.isText) return node.isInline ? node.type.name : "block"; const $at = doc.resolve(at); return node.text![$at.textOffset]!; };
/** Both changes take out the same names and put in the same ones, between the same two neighbours, and change nothing else. */
function alike(from: Text, to: Text, before: Text, now: Text): boolean {
  const cut = (x: Text, y: Text) => {
    const [n, m] = [x.ids.length, y.ids.length], least = Math.min(n, m); let i = 0, j = 0; while (i < least && x.ids[i] === y.ids[i]) i++; while (j < least - i && x.ids[n - 1 - j] === y.ids[m - 1 - j]) j++;
    const start = x.doc.content.findDiffStart(y.doc.content), end = x.doc.content.findDiffEnd(y.doc.content); return start === null || !end || start < i || end.a > n - j ? null : { took: x.ids.slice(i, n - j), put: y.ids.slice(i, m - j), left: x.ids[i - 1], right: x.ids[n - j], signs: [signAt(x, i - 1), signAt(x, n - j), x.doc.textBetween(i, n - j, "|", "|")].join("/"), old: x.doc.slice(i, n - j), slice: y.doc.slice(i, m - j) };
  }, a = cut(from, to), b = a && cut(before, now), equal = (x: readonly number[], y: readonly number[]) => x.length === y.length && x.every((id, i) => id === y[i]);
  return !!a && !!b && a.left === b.left && a.right === b.right && a.signs === b.signs && equal(a.took, b.took) && equal(a.put, b.put) && a.old.eq(b.old) && a.slice.eq(b.slice);
}
const same = (a: unknown, b: unknown) => a === b || JSON.stringify(a) === JSON.stringify(b);
/** The settings of a block that its writer can have given it. */
export const kept = ({ type, attrs }: Pick<Block, "type" | "attrs">): string => JSON.stringify(Object.entries(attrs).filter(([key]) => !DERIVED.has(key) || (key === "alignment" && type === "table_header")));
/** What differs in the settings of two blocks. A column has the alignment of its header cell, and the cells below get it from there. */
const settings = (a: Block, b: Block): string[] => Object.keys(b.attrs).filter((key) => (!DERIVED.has(key) || (key === "alignment" && b.type === "table_header")) && key in a.attrs && !same(a.attrs[key], b.attrs[key]));
/** The line or the block that a letter or a block stands in, or 0. */
export const holder = (v: View, id: number): number => v.letters.get(id)?.line ?? v.blocks.get(id)?.up ?? 0;
/** A letter or a block in a new block that stood in one of the same type and settings before, or 0: a half of a line, or the list around an item that was moved. */
export const witness = (a: View, b: View, id: number): number => {
  const is = b.blocks.get(id)!; return [...(b.words.get(id) ?? []), ...(b.rows.get(id) ?? [])].find((one) => { const old = a.blocks.get(holder(a, one)); return old !== undefined && old.type === is.type && kept(old) === kept(is); }) ?? 0;
};
/** The blocks that somebody split off from one that the writer knew, each with that one: what stands between its start and its old end. */
function partsOf(v: View, ends: Iterable<readonly [number, number]>, known: (id: number) => boolean): Map<number, number> {
  const holder = new Map([...v.blocks].map(([id, { end }]) => [end, id])), out = new Map<number, number>();
  for (const [id, end] of ends) { const last = holder.get(end), is = v.blocks.get(id); if (last === undefined || last === id || known(last)) continue; if (!is || is.up !== v.blocks.get(last)!.up) { out.set(last, id); continue; } const row = v.rows.get(is.up)!; for (const one of row.slice(row.indexOf(id) + 1, row.indexOf(last) + 1)) if (!known(one)) out.set(one, id); }
  return out;
}
/** The types of a block and of all blocks around it. */
const around = (v: View, id: number): string => { const block = v.blocks.get(id); return block ? `${around(v, block.up)}/${block.type}` : ""; };
const upOf = (v: View, id: number) => v.blocks.get(id)?.up ?? v.letters.get(id)?.line;
const under = (v: View, id: number, some: (id: number) => boolean): boolean => { for (let at: number | undefined = id; at; at = upOf(v, at)) if (some(at)) return true; return false; };
/** All letters that changed places with others. */
export function crossed(from: readonly number[], to: readonly number[]): Set<number> {
  const at = new Map(from.map((id, i) => [id, i])), common = to.filter((id) => at.has(id)), out = new Set<number>(); let high = -1, low = Number.POSITIVE_INFINITY;
  for (const id of common) { const i = at.get(id)!; if (i < high) out.add(id); high = Math.max(high, i); } for (const id of [...common].reverse()) { const i = at.get(id)!; if (i > low) out.add(id); low = Math.min(low, i); } return out;
}
/** All letters in their order, and with them the lines that have none in either of two texts. */
const withEmpty = (x: View, y: View): [number[], number[]] => { const empty = (v: View, line: number) => v.words.get(line)?.length === 0, order = (v: View) => v.lines.flatMap((line) => (empty(x, line) && empty(y, line) ? [line] : v.words.get(line)!)); return [order(x), order(y)]; };
const sameOrder = (from: readonly number[], to: readonly number[], left: (id: number) => boolean, a: { has(id: number): boolean }, b: { has(id: number): boolean }): boolean => { const x = from.filter((id) => b.has(id) && !left(id)), y = to.filter((id) => a.has(id) && !left(id)); return x.length === y.length && x.every((id, i) => id === y[i]); };

const LETTER = "the place of a letter";
/** What the writer did, and does not stand in the text after the landing (`now`). `before` is the text just before it. */
function lacks(a: View, b: View, before: View, now: View, moved: ReadonlySet<number>, undone: boolean, sawBreaks: boolean): string | null {
  let held = 0, gone = 0; const bad: string[] = [], say = (ok: boolean, what: string) => { if (ok) held++; else bad.push(what); };
  const common = b.order.filter((id) => a.letters.has(id)), nearest = (list: readonly number[]) => list.find((id) => a.letters.has(id) && now.letters.has(id));
  for (const id of a.order) if (!b.letters.has(id)) { if (now.letters.has(id)) bad.push("a letter that was deleted stands"); else if (before.letters.has(id)) held++; }
  for (const id of a.blocks.keys()) if (!b.blocks.has(id)) { if (now.blocks.has(id)) bad.push("a block that was taken away stands"); else if (before.blocks.has(id)) held++; }
  for (const id of common) { const was = a.letters.get(id)!.marks, is = b.letters.get(id)!.marks; if (was === is) continue; for (const mark of new Set([...was, ...is])) if (was.has(mark) !== is.has(mark)) { const there = now.letters.get(id); if (there) say(there.marks.has(mark) === is.has(mark), "a mark"); else gone++; } }
  for (let i = 0; i + 1 < common.length; i++) {
    const x = common[i]!, y = common[i + 1]!, lx = b.letters.get(x)!, ly = b.letters.get(y)!, is = lx.line === ly.line; if ((a.letters.get(x)!.line === a.letters.get(y)!.line) === is) continue;
    const left = b.words.get(lx.line)!, right = b.words.get(ly.line)!, l = nearest(left.slice(0, left.indexOf(x) + 1).reverse()), r = nearest(right.slice(right.indexOf(y))); if (l !== undefined && r !== undefined) say((now.letters.get(l)!.line === now.letters.get(r)!.line) === is || (is && sawBreaks && before.letters.has(l) && before.letters.has(r) && breaks(now, l, r) === breaks(before, l, r) - breaks(a, l, r)), is ? "two lines that were joined" : "a line that was broken");
  }
  /** Whether a block stands beside the neighbour that its writer saw on one side at least, with nothing in between that the writer knew. */
  const placed = (id: number): boolean => {
    const is = now.blocks.get(id)!, want = b.blocks.get(id)!, row = b.rows.get(want.up)!, i = row.indexOf(id), near = [...row.slice(0, i).reverse(), ...row.slice(i + 1)].find((one) => before.blocks.has(one) && !moved.has(one));
    // Where others took its neighbour to another block, it goes there too.
    if (is.up !== want.up && (near === undefined || before.blocks.get(near)!.up !== is.up) && (now.blocks.has(want.up) || (want.up && around(now, is.up) !== around(b, want.up)))) return false;
    const there = now.rows.get(is.up)!, j = there.indexOf(id), stands = (one: number) => now.blocks.get(one)?.up === is.up && !moved.has(one), knew = (one: number) => b.blocks.has(one) && !moved.has(one);
    const l = row.slice(0, i).reverse().find(stands), r = row.slice(i + 1).find(stands), l1 = there.slice(0, j).reverse().find(knew), r1 = there.slice(j + 1).find(knew); return (l === undefined && r === undefined) || l === l1 || r === r1;
  };
  /** Whether a moved block is now on the far side of all that it passed on its writer's page, or went past something at least, where others moved some of these blocks. */
  const passed = (id: number): boolean => {
    const up = a.blocks.get(id)!.up; if (b.blocks.get(id)!.up !== up || now.blocks.get(id)!.up !== up || before.blocks.get(id)?.up !== up) return true;
    const turned = (x: View, y: View) => { const [p, q] = [x.rows.get(up)!, y.rows.get(up)!], i = p.indexOf(id), j = q.indexOf(id); return p.filter((one, k) => !moved.has(one) && q.includes(one) && k > i !== q.indexOf(one) > j); };
    const wrong = turned(b, now); return !turned(a, b).some((one) => wrong.includes(one)) || turned(before, now).length > 0;
  };
  /** Whether a moved block stands right behind or right before the letter that its writer saw there, and between these two where others left them in their order. Blocks alone do not say it: somebody can have broken or wrapped the neighbour, or taken a line out of it. */
  const between = (id: number): boolean => {
    const page = b.blocks.get(id)!, here = now.blocks.get(id)!, own = (v: View, one: number) => under(v, one, (x) => x === id || moved.has(x)), near = (v: View, from: number, by: 1 | -1, some: (one: number) => boolean) => { for (let i = from; i >= 0 && i < v.order.length; i += by) if (some(v.order[i]!)) return v.order[i]; return undefined; };
    const left = (one: number) => now.letters.has(one) && !own(b, one), stands = (one: number) => left(one) && !own(now, one), knew = (one: number) => b.letters.has(one) && !own(b, one) && !own(now, one), at = (v: View, one: number) => v.letters.get(one)?.at ?? -1;
    // Somebody can also have put a neighbour into the moved block: then the two are not beside each other any more.
    const old = (one: number) => left(one) && before.letters.has(one), l2 = near(b, page.from - 1, -1, old), r2 = near(b, page.to, 1, old), mine = b.order.slice(page.from, page.to).flatMap((one) => (under(now, one, (x) => x === id) ? [at(now, one)] : [])), [low, high] = mine.length ? [Math.min(...mine), Math.max(...mine)] : [here.from - 0.5, here.from - 0.5];
    if (!(l2 !== undefined && r2 !== undefined && at(before, l2) > at(before, r2)) && ((l2 !== undefined && at(now, l2) > low) || (r2 !== undefined && at(now, r2) < high))) return false;
    const l = near(b, page.from - 1, -1, stands), r = near(b, page.to, 1, stands); return (l === undefined && r === undefined) || (l !== undefined && l === near(now, here.from - 1, -1, knew)) || (r !== undefined && r === near(now, here.to, 1, knew));
  };
  /** What was there before says where such a block stands, and its order is asked about too. */
  const holdsOld = (id: number): boolean => (b.words.get(id) ?? []).some((one) => a.letters.has(one)) || (b.rows.get(id) ?? []).some((one) => a.blocks.has(one) || holdsOld(one));
  const chain = (v: View, id: number): string => { const out: number[] = []; for (let at = v.letters.get(id)?.line ?? id; at; at = v.blocks.get(at)?.up ?? 0) out.push(v.letters.has(id) && !out.length ? 0 : at); return out.join(); };
  /** Whether others left what such a block holds in the blocks where its writer saw it. */
  const atHome = (id: number): boolean => (b.words.get(id) ?? []).every((one) => !a.letters.has(one) || !before.letters.has(one) || chain(a, one) === chain(before, one)) && (b.rows.get(id) ?? []).every((one) => (a.blocks.has(one) ? before.blocks.has(one) && chain(a, one) === chain(before, one) : atHome(one)));
  for (const [id, is] of b.blocks) {
    const was = a.blocks.get(id), there = now.blocks.get(id);
    if (!was) { if (is.type === "table_cell" || is.type === "table_header") continue; if (!there) { bad.push("a new block"); continue; }
      // A half of a line or of a list that was there has the type that this one has now. All else, and what an undo makes again, is as on its writer's page.
      const half = undone ? is : before.blocks.get(holder(before, witness(a, b, id))) ?? is; if (!before.blocks.has(id)) say(there.type === half.type && !settings(half, there).length, "the type of a new block");
      if (!holdsOld(id) && (a.blocks.has(is.up) || is.up === 0)) say(placed(id) && between(id), "the place of a new block"); else if (holdsOld(id) && !before.blocks.has(id) && (is.up === 0 || now.blocks.has(is.up)) && atHome(id)) say(there.up === is.up, "the place of a new block"); continue; }
    if (moved.has(id)) { if (there) say(placed(id) && passed(id) && between(id), "the place of a moved block"); else gone++;
      // Others can have taken its words out of it and put others in: then it is not what its writer moved.
      const words = b.order.filter((one) => now.letters.has(one) && under(b, one, (x) => x === id)); if (there && words.length) say(words.some((one) => under(now, one, (x) => x === id)), "the words of a moved block"); }
    const keys = was.type === is.type ? settings(was, is) : Object.keys(is.attrs).filter((key) => !DERIVED.has(key)); if (was.type === is.type && !keys.length && was.up === is.up) continue;
    // Where others broke the line, each part of it has to follow.
    for (const one of new Set((b.words.get(id) ?? []).flatMap((c) => now.letters.get(c)?.line ?? []))) { const part = now.blocks.get(one)!; if (one !== id && before.blocks.get(one)?.type === part.type && ((was.type !== is.type && part.type !== is.type) || (part.type === is.type && keys.some((key) => key in part.attrs && !same(part.attrs[key], is.attrs[key]))))) bad.push("a type"); }
    if (!there) { const c = nearest(b.words.get(id) ?? []), line = c === undefined ? undefined : now.blocks.get(now.letters.get(c)!.line)!; if (!line) gone++; else { if (was.type !== is.type) say(line.type === is.type, "a type"); if (was.up !== is.up && !moved.has(id)) say(line.up === is.up, "a block around"); } continue; }
    if (was.type !== is.type) say(there.type === is.type, "a type"); for (const key of keys) say(!(key in there.attrs) || same(there.attrs[key], is.attrs[key]), "a setting");
    if (was.up !== is.up && !moved.has(id)) {
      // Where the block around it is gone by others, one of the same type and at the same depth does, with what its writer saw beside it in there. The old one that it never left does not.
      const kin = is.up && !now.blocks.has(is.up) ? b.rows.get(is.up)!.filter((one) => one !== id && now.blocks.has(one)) : [];
      say(there.up === is.up || (there.up !== was.up && is.up !== 0 && !now.blocks.has(is.up) && around(now, there.up) === around(b, is.up) && (!kin.length || kin.some((one) => now.blocks.get(one)!.up === there.up))), "a block around");
    }
  }
  b.order.forEach((id, i) => {
    if (a.letters.has(id)) return; const there = now.letters.get(id); if (!there) { bad.push("a new letter"); return; } const { line, marks } = b.letters.get(id)!, last = i ? b.order[i - 1]! : 0, beforeIt = last && !a.letters.has(last) ? now.letters.get(last) : undefined;
    // A code block takes no marks.
    if (now.blocks.get(there.line)!.type === b.blocks.get(line)!.type) say(marks.size === there.marks.size && [...marks].every((mark) => there.marks.has(mark)), "a mark on a new letter");
    if (beforeIt) { const one = b.letters.get(last)!.line === line; say(beforeIt.at < there.at && (beforeIt.line === there.line) === one && !now.order.slice(beforeIt.at + 1, there.at).some((x) => one && (a.letters.has(x) || before.letters.has(x))), "the order of new letters"); if (one) return; }
    const words = b.words.get(line)!, at = words.indexOf(id), l = nearest(words.slice(0, at).reverse()), r = nearest(words.slice(at)), clean = (from: number, to: number) => from < to && !now.order.slice(from + 1, to).some((one) => a.letters.has(one));
    const beside = (one: number | undefined, behind: boolean) => { if (one === undefined) return false; const o = now.letters.get(one)!; return o.line === there.line && (behind ? clean(o.at, there.at) : clean(there.at, o.at)); };
    say(l === undefined && r === undefined ? there.line === line || !now.blocks.has(line) : beside(l, true) || beside(r, false), LETTER);
  });
  return bad[0] ?? (!held && gone ? "all that it was about" : null);
}

/** What the landing did to the text and the writer did not do. What others did inside a block goes along with that block. */
/** How many line breaks stand between two letters. */
const breaks = (v: View, x: number, y: number): number => Math.abs(v.lines.indexOf(v.letters.get(y)!.line) - v.lines.indexOf(v.letters.get(x)!.line));
/** Whether somebody had broken a line inside the words that the gesture took out, and that line break went with them. */
function innerBreak(a: View, b: View, before: View, now: View): boolean {
  const { order } = before, kept = (id: number) => [a, b, now].every(({ letters }) => letters.has(id)), went = (id: number) => a.letters.has(id) && !b.letters.has(id);
  return order.slice(1).some((y, i) => {
    const x = order[i]!; if (!went(x) || !went(y) || a.letters.get(x)!.line !== a.letters.get(y)!.line || before.letters.get(x)!.line === before.letters.get(y)!.line) return false;
    const l = order.slice(0, i + 1).reverse().find(kept), r = order.slice(i + 1).find(kept);
    return l === undefined || r === undefined || breaks(now, l, r) < breaks(before, l, r) - breaks(a, l, r) + breaks(b, l, r);
  });
}
/** Whether two lines ran together that stood apart on the writer's page after the gesture, or one came apart that was one there. The letters say it and not the names of the lines, because others can have put the letters into the line that went. An undo may join what its own gesture had parted. No gesture takes away a line break that its writer never saw. */
function linesRun(a: View, b: View, before: View, now: View, undone: ReadonlySet<number> | null): string | null {
  const one = (v: View, x: number, y: number) => v.letters.get(x)!.line === v.letters.get(y)!.line, pairs = (v: View) => { const known = v.order.filter((id) => [b, before, now].every(({ letters }) => letters.has(id))); return known.slice(1).map((id, i) => [known[i]!, id] as const); };
  if (!undone && pairs(now).some(([x, y]) => one(now, x, y) && !one(before, x, y) && !one(b, x, y))) return "two lines that stood apart";
  if (pairs(now).some(([x, y]) => one(now, x, y) && !one(before, x, y) && a.letters.has(x) && a.letters.has(y) && breaks(before, x, y) > breaks(a, x, y))) return "a line break of others";
  return pairs(before).some(([x, y]) => one(before, x, y) && !one(now, x, y) && one(b, x, y)) ? "a line that was one" : null;
}
/** Whether the newest text already has the lines that a gesture without letters left on its page, as where two people take the same empty line out from its two sides. */
export function stands(from: Text, to: Text, before: Text): boolean {
  const near = nearOf([from, to], [before, before]), a = view(from, near), b = view(to, near), s = view(before, near); if (a.order.join() !== b.order.join()) return false;
  const shape = (v: View, other: View) => { const all = v.lines.map((id) => { const words = v.words.get(id)!; return words.length ? `${v.blocks.get(id)!.type} ${words.filter((c) => other.letters.has(c)).join()}` : ""; }), i = all.map(Boolean).indexOf(true), j = all.map(Boolean).lastIndexOf(true); return all.slice(i, j + 1).join("|"); };
  return shape(b, s) === shape(s, b) && shape(a, s) !== shape(b, s);
}
function spoils(a: View, b: View, before: View, now: View, moved: ReadonlySet<number>, rescued: boolean, undone: ReadonlySet<number> | null): string | null {
  // A block that its writer never saw, or that the landing of the undone gesture brought back, and that held nothing but words which the gesture takes, goes with them: the landing, or somebody's undo, had made it for these words.
  const only = (id: number): boolean => { const { from, to } = before.blocks.get(id)!, held = before.order.slice(from, to); return (!a.blocks.has(id) || undone?.has(id) === true) && held.length > 0 && held.every((one) => a.letters.has(one) && !b.letters.has(one)); };
  const parts = partsOf(before, [...a.blocks].map(([id, { end }]) => [id, end] as const), (id) => a.blocks.has(id)), took = (id: number) => a.blocks.has(id) && !b.blocks.has(id), went = (id: number) => { const was = a.blocks.get(id), is = b.blocks.get(id); return !!was && !!is && was.up !== is.up; };
  const beside = (id: number): { l?: number; r?: number } => { const row = before.rows.get(before.blocks.get(id)!.up)!, i = row.indexOf(id), knew = (one: number) => a.blocks.has(one) && a.blocks.get(one)!.up === before.blocks.get(one)!.up; return { l: row.slice(0, i).reverse().find(knew), r: row.slice(i + 1).find(knew) }; };
  for (const id of before.order) if (!now.letters.has(id) && (!a.letters.has(id) || b.letters.has(id))) return "a letter of others is gone";
  for (const id of before.blocks.keys()) if (!now.blocks.has(id) && !took(id) && !only(id) && (a.blocks.has(id) || !under(before, id, (one) => took(one) || took(parts.get(one) ?? 0)))) return "a block of others is gone";
  for (const id of now.blocks.keys()) if (!before.blocks.has(id) && !rescued) { if (!b.blocks.has(id)) return "a block that nobody made"; if (a.blocks.has(id)) return "a block that somebody had taken out"; }
  const run = linesRun(a, b, before, now, undone); if (run) return run;
  // What others write to a block goes by its id, so nothing but the gesture itself may change that.
  for (const [id, is] of now.blocks) { const was = before.blocks.get(id), old = a.blocks.get(id), then = b.blocks.get(id); if (was && was.attrs.blockId !== is.attrs.blockId && !(then && old?.attrs.blockId !== then.attrs.blockId)) return "the id of a block"; }
  if (now.letters.size !== now.order.length) return "a letter stands twice";
  for (const [id, { what }] of now.letters) {
    const was = before.letters.get(id)?.what, old = a.letters.get(id)?.what, then = b.letters.get(id)?.what; if (was === undefined && then === undefined) return "a letter that nobody made"; if (was === undefined && old !== undefined) return "a letter that somebody had taken out";
    if (what !== (then !== undefined && (was === undefined || old !== then) ? then : was)) return "another letter under the same name";
  }
  for (const [id, was] of before.letters) {
    const is = now.letters.get(id); if (!is) continue; /* Where others took a letter to another line, it goes with the words of that line. */ const seen = b.letters.has(id) && a.letters.get(id)?.line === was.line, mates = () => before.words.get(was.line)!.filter((one) => a.letters.has(one) && b.letters.has(one));
    if (was.line !== is.line && !(seen && a.letters.get(id)!.line !== b.letters.get(id)!.line) && !(!seen && ((b.blocks.has(is.line) && !a.blocks.has(is.line)) || took(was.line) || mates().some((one) => a.letters.get(one)!.line !== b.letters.get(one)!.line && now.letters.get(one)?.line === is.line)))) return "letters of others are in another line";
    if (was.marks !== is.marks) for (const mark of new Set([...was.marks, ...is.marks])) if (was.marks.has(mark) !== is.marks.has(mark)) { const did = (one: number) => a.letters.get(one)!.marks.has(mark) !== b.letters.get(one)!.marks.has(mark); if (a.letters.has(id) && b.letters.has(id) ? !did(id) : !mates().some(did)) return "a mark on letters of others"; }
  }
  for (const [id, was] of before.blocks) {
    const is = now.blocks.get(id); if (!is) continue; const whole = a.blocks.has(id) && b.blocks.has(id) ? id : (parts.get(id) ?? (a.blocks.has(id) ? undefined : holder(a, witness(a, before, id)) || undefined)), old = whole === undefined ? undefined : a.blocks.get(whole), then = whole === undefined ? undefined : b.blocks.get(whole);
    if (was.type !== is.type && !(old && then && old.type !== then.type)) return "the type of a block of others"; if (was.type === is.type && settings(was, is).some((key) => !old || !then || same(old.attrs[key], then.attrs[key]))) return "a setting of a block of others";
    if (was.up === is.up || took(was.up) || (whole !== undefined && went(whole) && (whole === id || now.blocks.get(whole)?.up === is.up))) continue;
    // What stands between two blocks that both went goes along. Where a block that holds others is parted, all behind the place goes into the second half.
    const { l, r } = beside(id), along = (one: number | undefined) => one !== undefined && went(one) && now.blocks.get(one)?.up === is.up; if (along(l) && (along(r) || (r === undefined && was.depth === is.depth))) continue;
    return "a block of others is in another block";
  }
  // A Shift+Tab takes the lines behind its item along, and puts them in again where they were. They went past nothing.
  const shifted = crossed(a.lines, b.lines), past = new Set(a.lines.length ? [...moved].filter((id) => a.lines.some((line) => shifted.has(line) && under(a, line, (x) => x === id))) : []);
  const own = (id: number): boolean => moved.size ? under(before, id, mine) || under(a, id, mine) : swapped.has(id), swapped = moved.size ? new Set<number>() : crossed(...withEmpty(a, b)), mine = (id: number): boolean => { if (past.has(id) || past.has(parts.get(id) ?? 0)) return true; if (a.blocks.has(id) || !before.blocks.has(id)) return false; const { l, r } = beside(id); return l !== undefined && r !== undefined && past.has(l) && past.has(r); };
  const [was, is] = withEmpty(before, now); if (!sameOrder(was, is, own, new Set(was), new Set(is))) return "letters of others are at another place";
  if (moved.size ? !sameOrder(before.lines, now.lines, own, before.blocks, now.blocks) : !swapped.size && sameOrder(a.lines, b.lines, () => false, a.blocks, b.blocks) && !sameOrder(before.lines, now.lines, () => false, before.blocks, now.blocks)) return "lines of others are at another place";
  if (moved.size) for (const id of moved) { const inside = (one: number) => !under(before, one, (x) => x === id) || !under(now, one, (x) => x === id); if (!sameOrder(before.order, now.order, inside, before.letters, now.letters)) return "the order inside a moved block"; }
  return null;
}

/** The blocks that a gesture moved as a whole. */
export function movedBy(ops: readonly Op[]): Set<number> { return new Set(ops.flatMap((op) => (op.do === "move" ? op.blocks : op.do === "replace" && op.again ? op.again : []))); }
/** In which way a gesture stands otherwise in the newest text than its writer made it, or null. `from` and `to` are the page before and after it, `before` and `now` the server's text. */
export function differs(from: Text, to: Text, before: Text, now: Text, moved: ReadonlySet<number>, /** Its words stand in a paragraph of their own, and that was said. */ rescued = false, /** For an undo or a redo: the blocks that the landing of the gesture made. */ undone: ReadonlySet<number> | null = null, /** An undo on the page itself: its writer saw each line break that stood there, so one of somebody else that stays is no surprise. */ sawBreaks = false): string | null {
  const equal = (x: Text, y: Text) => x.ids.length === y.ids.length && x.ids.every((id, i) => id === y.ids[i]) && x.doc.eq(y.doc); if ((equal(from, to) && equal(before, now)) || alike(from, to, before, now) || (equal(from, before) && equal(to, now))) return null;
  if (new Set(now.ids).size !== now.ids.length) return "a name stands twice";
  const near = nearOf([from, to], [before, now]), a = view(from, near), b = view(to, near), s = view(before, near), n = view(now, near), tops = new Set([...moved].filter((id) => b.blocks.has(id) && !moved.has(b.blocks.get(id)!.up))), signs = new Map<number, string>();
  for (const v of [a, b, s, n]) { for (const [id, { what }] of v.letters) { const sign = what.length === 1 ? what : "leaf", old = signs.get(id); if (old !== undefined && old !== sign) return "a name stands for another letter"; signs.set(id, sign); } for (const id of v.blocks.keys()) { const old = signs.get(id); if (old !== undefined && old !== "block") return "a name stands for another letter"; signs.set(id, "block"); } }
  const lack = lacks(a, b, s, n, tops, undone !== null, sawBreaks); return (rescued && lack === LETTER ? null : lack) ?? spoils(a, b, s, n, tops, rescued, undone) ?? (!sawBreaks && innerBreak(a, b, s, n) ? "a line break of others" : null);
}

/** What the landing did to others and the writer did not do on the page, whatever became of the gesture itself. */
export function harms(from: Text, to: Text, before: Text, now: Text, moved: ReadonlySet<number>, rescued = false, undone: ReadonlySet<number> | null = null): string | null {
  const near = nearOf([from, to], [before, now]), b = view(to, near); return spoils(view(from, near), b, view(before, near), view(now, near), new Set([...moved].filter((id) => b.blocks.has(id) && !moved.has(b.blocks.get(id)!.up))), rescued, undone);
}
/** The blocks at the top that differ between two texts, whole, and the ones between and around them as empty shells: enough to ask what a gesture did, and no whole document. */
export function clipped(from: Text, to: Text): [Text, Text] {
  const near = nearOf([from, to]); return [from, to].map((t) => {
    const all: { node: PmNode; at: number }[] = []; t.doc.forEach((node, at) => all.push({ node, at })); const hit = all.flatMap(({ at }, i) => (near.has(t.ids[at]!) ? [i] : [])), some = hit.length ? all.slice(Math.max(0, hit[0]! - 2), hit.at(-1)! + 3) : [];
    return new Text(t.doc.copy(Fragment.fromArray(some.map(({ node, at }) => (near.has(t.ids[at]!) || node.isLeaf ? node : node.copy(Fragment.empty))))), some.flatMap(({ node, at }) => (near.has(t.ids[at]!) ? t.ids.slice(at, at + node.nodeSize) : node.isLeaf ? [t.ids[at]!] : [t.ids[at]!, t.ids[at + node.nodeSize - 1]!])));
  }) as [Text, Text];
}

/** Whether a gesture that holds no letters did something to blocks or lines that are not its own: then a smaller form of it, which is nothing, is the better one. What others did inside its blocks is its own. */
export function strays(ops: readonly Op[], still: boolean, before: Text, now: Text): boolean {
  if (ops.every((op) => op.do === "mark")) return false; const near = nearOf([before, now]), s = view(before, near), n = view(now, near), own = new Set<number>(), ends: [number, number][] = [], lineOf = (ids: readonly number[]) => ids.flatMap((id) => s.letters.get(id)?.line ?? []);
  for (const op of ops) {
    if (op.do === "move") { for (const id of op.blocks) own.add(id); ends.push([op.blocks.at(-1)!, op.end]); }
    else if (op.do === "around") { const blocks = op.gap.filter((id) => s.blocks.has(id)); for (const id of [...blocks, ...lineOf(op.words), ...op.tookBefore, ...op.tookAfter, ...op.madeBefore, ...op.madeAfter]) own.add(id); if (blocks.length) ends.push([blocks.at(-1)!, op.end]); }
    else if (op.do === "set") for (const id of [op.node, ...lineOf(op.words)]) own.add(id);
    else if (op.do === "become") for (const { node } of op.sets) own.add(node);
    else if (op.do === "replace") for (const id of [...op.took, ...op.made]) own.add(id);
  }
  const parts = partsOf(s, ends, (id) => own.has(id)), mine = (id: number): boolean => { if (own.has(id) || own.has(parts.get(id) ?? 0)) return true; const row = s.rows.get(s.blocks.get(id)?.up ?? -1), i = row?.indexOf(id) ?? -1; return !!row && row.slice(0, i).some((one) => own.has(one)) && row.slice(i + 1).some((one) => own.has(one)); }, inside = (id: number) => under(s, id, mine);
  for (const [id, was] of s.blocks) {
    const is = n.blocks.get(id); if (!is) { if (!inside(id)) return true; continue; } if (inside(id)) continue;
    if (was.type !== is.type || settings(was, is).length) return true; if (was.up === is.up || !n.blocks.has(was.up)) continue;
    // Where a list or a quote is parted, what stands behind goes into its second half.
    if (!(was.depth === is.depth && s.blocks.get(was.up)?.type === n.blocks.get(is.up)?.type)) return true;
  }
  const left = still ? () => false : inside; return !sameOrder(s.order, n.order, left, s.letters, n.letters) || !sameOrder(s.lines, n.lines, still ? inside : left, s.blocks, n.blocks);
}
/** Whether a gesture puts letters in, or takes some out or elsewhere with a deletion and an insertion. */
export const hasLetters = (ops: readonly Op[]): boolean => ops.some((op) => (op.do === "replace" && (op.letters.length > 0 || op.slice.content.textBetween(0, op.slice.content.size, "", "\u0001").length > 0 || !!op.again || !!op.stays)) || (op.do === "around" && (op.letters.length > 0 || op.slice.content.textBetween(0, op.slice.content.size, "", "\u0001").length > 0)) || op.do === "other");
