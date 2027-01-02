// Judges the edits that are no letters, from the texts alone: it imports nothing of the rules and reads no counter of theirs.
import type { Node as PmNode } from "@milkdown/kit/prose/model";

export interface Seen { letters: Map<string, { block: number; chain: string[]; marks: Set<string>; at: number; name: string; path: string[] }>; order: string[]; blocks: Map<string, { type: string; attrs: string; parent: string; index: number; size: number }>; children: Map<string, string[]>; twice: string[]; without: number; lines: number }
const DERIVED = new Set(["blockId", "id", "label", "listType", "alignment", "spread", "order"]);
/** What stands in a text: each letter with its block, each block with its parent. Each letter of a run is there once. */
export function look(doc: PmNode): Seen {
  const out: Seen = { letters: new Map(), order: [], blocks: new Map(), children: new Map(), twice: [], without: 0, lines: 0 }; let block = 0;
  const walk = (node: PmNode, chain: string[], path: string[]) => { const parent = path.at(-1) ?? ""; node.forEach((child, _offset, index) => {
    if (child.isText) { for (const c of child.text!) { out.letters.set(c, { block, chain, marks: new Set(child.marks.map((m) => m.type.name)), at: out.order.length, name: parent, path }); out.order.push(c); } return; }
    if (child.isInline) return;
    if (child.isTextblock) { block++; out.lines++; }
    let name = `${parent}/${child.type.name}${index}`;
    if (child.type.spec.attrs && "blockId" in child.type.spec.attrs) {
      const id = child.attrs.blockId as string | null;
      if (!id) out.without++; else { if (out.blocks.has(id)) out.twice.push(id); name = id; }
    }
    const attrs = Object.fromEntries(Object.entries(child.attrs).filter(([key]) => !DERIVED.has(key)));
    if (!out.blocks.has(name)) out.blocks.set(name, { type: child.type.name, attrs: JSON.stringify(attrs), parent, index, size: child.content.size });
    out.children.set(parent, [...(out.children.get(parent) ?? []), name]);
    walk(child, [...chain, child.type.name], [...path, name]);
  }); };
  walk(doc, [], []); return out;
}
/** A block by its id and its words. An id can stay behind on an empty line when its words go on, so either one finds the block. */
interface Block { id: string; letters: string[] }
const blockOf = (s: Seen, id: string): Block => ({ id, letters: s.order.filter((c) => s.letters.get(c)!.path.includes(id)) });
export type Fact =
  | { is: "together" | "apart"; left: string[]; right: string[] }
  | { is: "one item" | "two items"; left: string[]; right: string[]; /** The item that one of the two lines went into, and which of them. */ into?: string; went?: "left" | "right" }
  | { is: "there" | "gone"; block: string; lines: number; letters: string[]; /** A line, and not a block that holds lines. */ line?: boolean; /** All blocks that its writer saw: a list stands on for what others put or split into it. */ known?: ReadonlySet<string>; /** The ask whose first line this is, without a word in it. The editor puts it there only because an ask has to begin with a line. */ first?: string }
  | { is: "erased"; letters: string[] }
  | { is: "type"; letters: string[]; type: string; attrs: string }
  /** A list or another block that holds blocks is of another type now. What others took out of it since is none of its concern. */
  | { is: "kind"; block: string; type: string; letters: string[] }
  | { is: "in" | "out"; letters: string[]; /** The line that they are in. */ line: string; type: string; count: number; /** The other words of the blocks that they are in now. */ beside: string[] }
  | { is: "marked" | "unmarked"; letter: string; mark: string }
  | { is: "attrs"; block: string; attrs: string; letters: string[] }
  | { is: "beside"; block: string; letters: string[]; before: Block[]; after: Block[]; parent: string; known: Set<string>; /** What stood inside the moved block: others can have taken it out to its side. */ inside?: ReadonlySet<string>; /** An undo gives a block back to the end of its parent that it had. */ undo: boolean; empty?: boolean; /** What the writer moved the block past, where it stayed in its parent. Others can have taken the rest to its other side. */ passed?: ReadonlySet<string> };
const count = (chain: readonly string[], type: string) => chain.slice(0, -1).filter((t) => t === type).length;
/** What an edit changed on its writer's page, besides letters. `moved` names the blocks that the writer moved. */
export function factsOf(a: Seen, b: Seen, moved: readonly string[] = [], undo = false): Fact[] {
  const facts: Fact[] = [], run = (s: Seen, c: string) => { const { at, block } = s.letters.get(c)!; const left: string[] = [], right: string[] = []; for (let i = at; i >= 0 && s.letters.get(s.order[i]!)!.block === block; i--) left.push(s.order[i]!); for (let i = at; i < s.order.length && s.letters.get(s.order[i]!)!.block === block; i++) right.push(s.order[i]!); return { left, right }; };
  const common = b.order.filter((c) => a.letters.has(c));
  for (let i = 0; i + 1 < common.length; i++) {
    const [x, y] = [common[i]!, common[i + 1]!], was = a.letters.get(x)!.block === a.letters.get(y)!.block, is = b.letters.get(x)!.block === b.letters.get(y)!.block;
    if (was !== is) facts.push({ is: is ? "together" : "apart", left: run(b, x).left.filter((c) => a.letters.has(c)), right: run(b, y).right.filter((c) => a.letters.has(c)) });
  }
  const home = (s: Seen, c: string) => s.letters.get(c)!.path.at(-2) ?? "";
  for (let i = 0; i + 1 < common.length; i++) { const [x, y] = [common[i]!, common[i + 1]!]; if (a.letters.get(x)!.block === a.letters.get(y)!.block || b.letters.get(x)!.block === b.letters.get(y)!.block) continue; const was = home(a, x) === home(a, y), is = home(b, x) === home(b, y), item = (s: Seen) => [x, y].some((c) => s.blocks.get(home(s, c))?.type === "list_item"); if (was !== is && item(a) && item(b)) facts.push({ is: is ? "one item" : "two items", ...(is ? { into: home(b, x), went: home(a, y) === home(b, y) ? "left" as const : "right" as const } : {}), left: run(b, x).left.filter((c) => a.letters.has(c)), right: run(b, y).right.filter((c) => a.letters.has(c)) }); }
  // A cell that the editor makes again in the place of an empty one is no effect.
  const remade = (id: string) => { if (a.lines !== b.lines || blockOf(b, id).letters.length) return false; for (let at = id; at; at = b.blocks.get(at)!.parent) if (b.blocks.get(at)!.type === "table") return true; return false; };
  for (const id of b.blocks.keys()) if (!a.blocks.has(id) && !id.includes("/") && !remade(id)) facts.push({ is: "there", block: id, lines: b.lines - a.lines, line: !b.children.has(id), letters: blockOf(b, id).letters.filter((c) => a.letters.has(c)), ...(b.blocks.get(id)!.size === 0 && b.blocks.get(id)!.index === 0 && b.blocks.get(b.blocks.get(id)!.parent)?.type === "ask" && !b.blocks.has(a.children.get(b.blocks.get(id)!.parent)?.[0] ?? "") ? { first: b.blocks.get(id)!.parent } : {}) });
  // A line that got another id with its words in it, as where its type changed, is the same line for its writer.
  const line = (s: Seen, id: string, t: Seen) => blockOf(s, id).letters.filter((c) => t.letters.has(c)).join(""), renamed = new Set<string>();
  if (a.lines === b.lines) for (const id of a.blocks.keys()) if (!b.blocks.has(id) && !a.children.has(id)) { const words = line(a, id, b), other = words && [...b.blocks.keys()].find((x) => !a.blocks.has(x) && !b.children.has(x) && line(b, x, a) === words); if (other) renamed.add(id).add(other); }
  for (const [i, fact] of [...facts.entries()].reverse()) if (fact.is === "there" && renamed.has(fact.block)) facts.splice(i, 1);
  for (const id of a.blocks.keys()) if (!b.blocks.has(id) && !id.includes("/") && !renamed.has(id)) facts.push({ is: "gone", block: id, ...(a.children.has(id) ? { known: new Set(a.blocks.keys()) } : {}), lines: b.lines - a.lines, letters: blockOf(a, id).letters.filter((c) => b.letters.has(c)) });
  for (const id of b.blocks.keys()) { const is = b.blocks.get(id)!; if (a.blocks.has(id) || id.includes("/") || remade(id) || is.size || b.lines <= a.lines || b.children.has(id) || !["paragraph", "heading", "code_block"].includes(is.type)) continue; const row = b.children.get(is.parent)!, i = row.indexOf(id); facts.push({ is: "beside", block: id, letters: [], before: row.slice(0, i).reverse().map((x) => blockOf(b, x)), after: row.slice(i + 1).map((x) => blockOf(b, x)), parent: is.parent, known: new Set(b.blocks.keys()), undo, empty: true }); }
  const erased = a.order.filter((c) => !b.letters.has(c)); if (erased.length) facts.push({ is: "erased", letters: erased });
  const done = new Set<number>();
  for (const c of common) {
    const was = a.letters.get(c)!, is = b.letters.get(c)!;
    for (const mark of is.marks) if (!was.marks.has(mark)) facts.push({ is: "marked", letter: c, mark });
    for (const mark of was.marks) if (!is.marks.has(mark)) facts.push({ is: "unmarked", letter: c, mark });
    // Words that were joined to a line are in the blocks of that line.
    if (done.has(is.block)) continue; done.add(is.block); if (was.chain.join() === is.chain.join()) continue;
    if (was.path.slice(0, -1).join() === is.path.slice(0, -1).join() && was.chain.at(-1) === is.chain.at(-1)) continue;
    const letters = [...new Set([c, ...run(b, c).right, ...run(b, c).left])].filter((x) => a.letters.get(x)?.chain.join() === was.chain.join());
    if (was.chain.at(-1) !== is.chain.at(-1)) facts.push({ is: "type", letters, type: is.chain.at(-1)!, attrs: b.blocks.get(is.name)!.attrs });
    for (const type of new Set([...was.chain.slice(0, -1), ...is.chain.slice(0, -1)])) { const d = count(is.chain, type) - count(was.chain, type); if (d) facts.push({ is: d > 0 ? "in" : "out", letters, line: is.name, type, count: count(is.chain, type), beside: d > 0 ? b.order.filter((x) => a.letters.has(x) && !letters.includes(x) && is.path.slice(0, -1).some((id) => b.blocks.get(id)!.type === type && b.letters.get(x)!.path.includes(id))) : [] }); }
  }
  for (const [id, is] of b.blocks) { const was = a.blocks.get(id); if (was && !id.includes("/") && was.type !== is.type && (b.children.has(id) || (is.size === 0 && was.size === 0))) facts.push({ is: "kind", block: id, type: is.type, letters: blockOf(b, id).letters }); if (was && !id.includes("/") && was.type === is.type && was.attrs !== is.attrs) facts.push({ is: "attrs", block: id, attrs: is.attrs, letters: blockOf(b, id).letters }); }
  for (const name of moved) { if (!b.blocks.has(name)) continue; const id = mover(a, b, name), is = b.blocks.get(id)!; const row = b.children.get(is.parent)!, i = row.indexOf(id); facts.push({ is: "beside", block: id, letters: blockOf(b, id).letters, before: row.slice(0, i).reverse().map((x) => blockOf(b, x)), after: row.slice(i + 1).map((x) => blockOf(b, x)), parent: is.parent, known: new Set(b.blocks.keys()), inside: new Set([...b.blocks.keys()].filter((one) => { for (let at = b.blocks.get(one)?.parent; at !== undefined; at = b.blocks.get(at)?.parent) if (at === id) return true; return false; })), undo, ...(a.blocks.get(id)?.parent === is.parent ? { passed: passedBy(a.children.get(is.parent)!, row, id) } : {}) }); }
  return facts;
}
/** `ok`, `gone` where what the fact speaks of is no longer there, `idle` where others deleted the same letters before, `unclear` where an empty line has the id of a line whose words others deleted (it can be that line, or one that Enter put before it), or `no`. `before` is the text just before the edit landed, `now` just after. */
export function holds(fact: Fact, before: Seen, now: Seen): "ok" | "gone" | "no" | "open" | "idle" | "unclear" {
  // Others gave the block that the words went into another type meanwhile: the words are in it where its other words are, and those were there before.
  const withOthers = (others: readonly string[], c: string): boolean => { const mine = now.letters.get(c)!.path.slice(0, -1), old = before.letters.get(c)?.path ?? []; return others.some((x) => now.letters.has(x) && before.letters.has(x) && now.letters.get(x)!.path.some((id) => mine.includes(id) && now.blocks.get(id)!.type !== (fact as { type: string }).type && !old.includes(id) && before.blocks.has(id) && before.letters.get(x)!.path.includes(id))); };
  const nearest = (list: readonly string[]) => list.find((c) => now.letters.has(c));
  switch (fact.is) {
    case "together": case "apart": { const l = nearest(fact.left), r = nearest(fact.right); if (l === undefined || r === undefined) return "open"; return (now.letters.get(l)!.block === now.letters.get(r)!.block) === (fact.is === "together") ? "ok" : "no"; }
    case "one item": case "two items": { const l = nearest(fact.left), r = nearest(fact.right); if (l === undefined || r === undefined) return "open"; const [p, q] = [now.letters.get(l)!, now.letters.get(r)!]; if (p.block === q.block) return "open"; /* Others can have taken the line that was there out of that item. */ if (fact.into && (fact.went === "left" ? p : q).path.at(-2) === fact.into) return "ok"; return (p.path.at(-2) === q.path.at(-2)) === (fact.is === "one item") ? "ok" : "no"; }
    // The id of a line can go to its neighbour when two writers press Enter at one place. Then the number of lines says it.
    case "gone": if (fact.letters.length && nearest(fact.letters) !== undefined && !fact.letters.some((c) => now.letters.get(c)?.path.includes(fact.block))) return "ok"; if (fact.known && now.children.get(fact.block)?.every((id) => !fact.known!.has(id))) return "ok"; // It stays for the words of others only.
    // falls through
    case "there": if (fact.is === "there" && fact.first && now.blocks.get(now.children.get(fact.first)?.[0] ?? "")?.type === "paragraph") return "ok"; // Another line is the first one by now.
      return now.blocks.has(fact.block) === (fact.is === "there") || (fact.lines !== 0 && now.lines - before.lines === fact.lines) ? "ok" : fact.is === "there" && fact.letters.length ? (nearest(fact.letters) === undefined ? "gone" : fact.lines > 0 && fact.line && now.lines <= before.lines ? "no" : "open") : "no"; // What holds words is judged by its words.
    case "erased": return fact.letters.some((c) => now.letters.has(c)) ? "no" : fact.letters.some((c) => before.letters.has(c)) ? "ok" : "idle";
    case "type": { const c = nearest(fact.letters); return c === undefined ? "gone" : now.letters.get(c)!.chain.at(-1) === fact.type && (fact.type !== "heading" || now.blocks.get(now.letters.get(c)!.name)!.attrs === fact.attrs) ? "ok" : "no"; }
    case "kind": { const b = now.blocks.get(fact.block), c = nearest(fact.letters); return b ? (b.type === fact.type ? "ok" : "no") : c === undefined ? "gone" : now.letters.get(c)!.chain.includes(fact.type) ? "ok" : "no"; }
    case "in": case "out": { const c = nearest(fact.letters);
      // Others can have taken all its words: then the line itself says it.
      if (c === undefined) { const around = (s: Seen) => { let n = 0; for (let at = s.blocks.get(fact.line)?.parent; at !== undefined; at = s.blocks.get(at)?.parent) if (s.blocks.get(at)?.type === fact.type) n++; return n; }, n = around(now), was = around(before); return now.blocks.has(fact.line) && (fact.is === "in" ? n >= fact.count || n > was : n <= fact.count || (before.blocks.has(fact.line) && n < was)) ? "ok" : "gone"; }
      const n = count(now.letters.get(c)!.chain, fact.type), was = before.letters.has(c) ? count(before.letters.get(c)!.chain, fact.type) : n; return (fact.is === "in" ? n >= fact.count || n > was || withOthers(fact.beside, c) : n <= fact.count || n < was) ? "ok" : "no"; }
    case "marked": case "unmarked": { const c = now.letters.get(fact.letter); return !c ? "gone" : c.marks.has(fact.mark) === (fact.is === "marked") ? "ok" : "no"; }
    case "attrs": { const c = nearest(fact.letters), b = now.blocks.get(fact.block) ?? now.blocks.get(c === undefined ? "" : now.letters.get(c)!.name); // A block that became another type and back has a new id, and the same words.
      return !b ? "gone" : b.attrs === fact.attrs ? "ok" : "no"; }
    case "beside": { // A block is the one that holds its words: its id can stay behind on an empty line.
      const c = nearest(fact.letters), names = [...new Set([...(c === undefined ? [] : now.letters.get(c)!.path), ...(now.blocks.has(fact.block) && (c === undefined || fact.letters.some((one) => now.letters.get(one)?.path.includes(fact.block))) ? [fact.block] : [])])];
      // An empty block can have got another id. Then it is there if an empty line stands between the two neighbours now and none did before.
      const empty = (s: Seen) => {
        const at = (list: Block[], end: boolean) => { for (const { id, letters } of list) { const c = (end ? [...letters].reverse() : letters).find((one) => s.letters.has(one)), is = c === undefined ? id : s.letters.get(c)!.path.find((one) => s.blocks.get(one)?.parent === fact.parent); if (is !== undefined && s.blocks.get(is)?.parent === fact.parent) return s.blocks.get(is)!.index; } return end ? -1 : Number.POSITIVE_INFINITY; }, from = at(fact.before, true), to = at(fact.after, false);
        return (s.children.get(fact.parent) ?? []).some((id, i) => i > from && i < to && s.blocks.get(id)!.size === 0 && !s.children.has(id));
      };
      if (!names.length) return fact.letters.length ? "gone" : fact.empty ? "open" : empty(now) && !empty(before) ? "ok" : "unclear";
      const each = names.map((name) => {
        const b = now.blocks.get(name)!, row = now.children.get(b.parent)!, i = row.indexOf(name);
        // A neighbour stands where its nearest letter stands. Where others took that letter elsewhere, any other part of it counts, but not with the nearest letter on the other side: between two halves of a neighbour is no place beside it. Its id says it only where no letter is left.
        const places = (x: Block, end: boolean) => { const at = x.letters.filter((c) => now.letters.has(c)); if (end) at.reverse(); return [...new Set((at.length ? at.flatMap((c) => now.letters.get(c)!.path) : [x.id]).filter((id) => now.blocks.get(id)?.parent === b.parent && id !== name).map((id) => row.indexOf(id)))]; }, 
          // The nearest neighbour counts. Where others took it to the far side of the next one, the next one counts too.
          near = (list: Block[], end: boolean) => { const all = list.map((x) => ({ at: places(x, end), id: x.id })).filter(({ at }) => at.length), out = all.slice(0, 1); for (const one of all.slice(1)) { if (!out.every(({ at: [p] }) => (end ? p! < one.at[0]! : p! > one.at[0]!))) break; out.push(one); } return out; }, l = near(fact.before, true), r = near(fact.after, false);
        if (!l.length && !r.length) return b.parent === fact.parent ? "ok" : fact.before.length + fact.after.length ? "gone" : "no";
        if (!fact.undo && before.blocks.get(name)?.parent === b.parent && before.children.get(b.parent)!.filter((id) => now.blocks.has(id)).join() === row.filter((id) => before.blocks.has(id)).join()) { const at = (x: Block) => (now.blocks.get(x.id)?.parent === b.parent && blockOf(now, x.id).letters.some((c) => x.letters.includes(c)) ? row.indexOf(x.id) : -1); const mine = (x: Block) => !fact.passed || fact.passed.has(x.id); if (fact.before.some((x) => mine(x) && at(x) > i) || fact.after.some((x) => mine(x) && at(x) >= 0 && at(x) < i)) return "no"; }
        // A line that somebody began with Enter at the start of the neighbour has its id, and is a part of it.
        const clean = (from: number, to: number, own: string) => from < to && !row.slice(from + 1, to).some((id) => fact.known.has(id) && id !== own && !fact.inside?.has(id));
        if (fact.undo && b.parent === fact.parent && ((!fact.before.length && i === 0) || (!fact.after.length && i === row.length - 1))) return "ok";
        return l.some(({ at, id }) => at.some((p) => clean(p, i, id)) && !clean(i, at[0]!, id)) || r.some(({ at, id }) => at.some((p) => clean(i, p, id)) && !clean(at[0]!, i, id)) ? "ok" : "no";
      });
      return each.includes("ok") ? "ok" : each.includes("no") ? "no" : "gone";
    }
  }
}
/** The words of a line. Its id can have gone to its neighbour, where somebody pressed Enter at its start. */
const wordsOf = (s: Seen, line: string): string[] => s.order.filter((c) => s.letters.get(c)!.name === line);
/** The letters that an edit moved: all but the longest run that kept its order. */
function displaced(from: readonly string[], to: readonly string[]): Set<string> {
  const at = new Map(from.map((c, i) => [c, i])), common = to.filter((c) => at.has(c)), best: number[] = [], back: number[] = [], ends: number[] = [];
  common.forEach((c, i) => { const v = at.get(c)!; let lo = 0, hi = best.length; while (lo < hi) { const m = (lo + hi) >> 1; if (best[m]! < v) lo = m + 1; else hi = m; } best[lo] = v; ends[lo] = i; back[i] = lo ? ends[lo - 1]! : -1; });
  const stays = new Set<string>(); for (let i = ends.at(-1) ?? -1; i >= 0; i = back[i]!) stays.add(common[i]!); return new Set(common.filter((c) => !stays.has(c)));
}
/** All letters that an edit carried past others, and the ones that they went past: from the texts alone one cannot tell which of them moved. */
function crossed(from: readonly string[], to: readonly string[]): Set<string> {
  const at = new Map(from.map((c, i) => [c, i])), common = to.filter((c) => at.has(c)), out = new Set<string>(); let high = -1, low = Number.POSITIVE_INFINITY;
  for (const c of common) { const v = at.get(c)!; if (v < high) out.add(c); high = Math.max(high, v); } for (const c of [...common].reverse()) { const v = at.get(c)!; if (v > low) out.add(c); low = Math.min(low, v); } return out;
}
/** The blocks of a row that changed sides with one of them. */
const passedBy = (from: readonly string[], to: readonly string[], id: string): Set<string> => new Set(to.filter((x) => x !== id && from.includes(x) && from.indexOf(x) < from.indexOf(id) !== to.indexOf(x) < to.indexOf(id)));
/** The caret is in a line, and the block that moved can be one around it. */
function mover(a: Seen, b: Seen, id: string): string {
  const same = (id: string): boolean => a.blocks.has(id) && a.blocks.get(id)!.parent === b.blocks.get(id)!.parent && a.children.get(b.blocks.get(id)!.parent)!.join() === b.children.get(b.blocks.get(id)!.parent)!.join();
  let at = id; while (at && b.blocks.has(at) && same(at)) at = b.blocks.get(at)!.parent; return at || id;
}
/**
 * What an edit did to the server's text (`before` to `now`) and not on its writer's page (`a` to `b`): letters that stood before and are in another order, in other lines, in a block of another type or with other marks.
 * Letters that the writer did not see go with the block that they stand in.
 */
export function sideEffect(a: Seen, b: Seen, by: readonly string[], before: Seen, now: Seen, merge = false, /** Each line that an Enter or a paste began, and the line that it began in. */ born?: ReadonlyMap<string, string>): string | null {
  const moved = by.map((id) => mover(a, b, id)), from = (id: string, home: (x: string) => boolean): boolean => { if (!born) return true; for (let x = born.get(id), n = 0; x !== undefined && n < 50; x = born.get(x), n++) if (home(x)) return true; return false; };
  { const put = (s: Seen) => s.order.filter((c) => b.letters.has(c) && !a.letters.has(c) && now.letters.has(c) && !before.letters.has(c)), [x, y] = [put(b), put(now)]; if (x.join("") !== y.join("")) return `order of the new letters: ${y.join("")}`; for (let i = 1; i < x.length; i++) if ((b.letters.get(x[i - 1]!)!.block === b.letters.get(x[i]!)!.block) !== (now.letters.get(x[i - 1]!)!.block === now.letters.get(x[i]!)!.block)) return `lines of the new letters: ${x[i - 1]}|${x[i]}`; }
  // A block that goes into a list or out of it follows that list, where others moved it.
  // Where the writer moved a block, only that block is his: what it passed is not.
  const own = moved.some((id) => a.blocks.has(id) || b.blocks.has(id)) ? new Set<string>() : crossed(a.order, b.order), retyped = a.order.filter((c) => b.letters.has(c) && a.letters.get(c)!.chain.join() !== b.letters.get(c)!.chain.join()); for (const c of retyped) own.add(c);
  const inMoved = (s: Seen, c: string) => s.letters.get(c)?.path.some((id) => moved.includes(id)) === true, in0 = new Map<number, string[]>(), in1 = new Map<number, string[]>();
  for (const c of a.order) if (b.letters.has(c) && (inMoved(a, c) || inMoved(b, c))) own.add(c);
  for (const c of before.order) { const { block } = before.letters.get(c)!; in0.set(block, [...(in0.get(block) ?? []), c]); } for (const c of now.order) { const { block } = now.letters.get(c)!; in1.set(block, [...(in1.get(block) ?? []), c]); }
  const mates0 = (c: string) => in0.get(before.letters.get(c)!.block)!, mates1 = (c: string) => in1.get(now.letters.get(c)!.block)!, seen = (c: string) => a.letters.has(c) && b.letters.has(c);
  const whole = (some: (c: string) => boolean) => { const units = new Map<string, boolean>(); for (const c of a.order) for (const id of a.letters.get(c)!.path) units.set(id, units.get(id) !== false && (!b.letters.has(c) || some(c))); return new Set([...units].flatMap(([id, all]) => (all ? [id] : []))); }, ownUnits = whole((c) => own.has(c));
  // What somebody wrote between two parts of a moved block goes along.
  const between = new Set<string>(); { let run: string[] = [], last: string | null = null; for (const c of before.order) if (!a.letters.has(c)) run.push(c); else { if (last && own.has(last) && own.has(c)) for (const x of run) between.add(x); run = []; last = c; } }
  // A line that somebody began with Enter in a moved line is a part of it.
  const begun = (c: string): boolean => { const { name } = before.letters.get(c)!, is = before.blocks.get(name)!; if (a.blocks.has(name)) return false; const row = before.children.get(is.parent)!, up = row[is.index - 1]; return up !== undefined && moved.includes(up) && from(name, (x) => x === up) && before.blocks.get(up)!.type === is.type && now.blocks.get(name)?.index === (now.blocks.get(up)?.index ?? -2) + 1; };
  const went = new Set(before.order.filter((c) => now.letters.has(c) && (own.has(c) || between.has(c) || inMoved(before, c) || begun(c) || (!a.letters.has(c) && (mates0(c).some((x) => own.has(x)) || before.letters.get(c)!.path.some((id) => ownUnits.has(id))))))), stay0 = before.order.filter((c) => now.letters.has(c) && !went.has(c)), stay1 = now.order.filter((c) => before.letters.has(c) && !went.has(c));
  if (stay0.join("") !== stay1.join("")) return `order: ${[...displaced(stay0, stay1)].join("")}`;
  for (const id of moved) { const of = (s: Seen, t: Seen) => s.order.filter((c) => s.letters.get(c)!.path.includes(id) && t.letters.has(c) && t.letters.get(c)!.path.includes(id)).join(""); if (of(before, now) !== of(now, before)) return `order in the moved block: ${of(now, before)}`; }
  // The settings of a block, as the level of a heading or a tick.
  for (const [id, x] of before.blocks) { const y = now.blocks.get(id), p = a.blocks.get(id), q = b.blocks.get(id); if (!id.includes("/") && y && y.type === x.type && y.attrs !== x.attrs && (!p || (q && q.type === p.type && q.attrs === p.attrs)) && !wordsOf(before, id).some((c) => { const [o, w] = [a, b].map((s) => s.blocks.get(s.letters.get(c)?.name ?? "")); return o && w && o.type === w.type && o.attrs !== w.attrs; })) return `settings: ${x.type} ${x.attrs} to ${y.attrs}`; }
  // Lines without a word. A merge itself can add some, as the cells of a table.
  if (!merge) {
    const empty = (s: Seen, id: string) => { const x = s.blocks.get(id); return x !== undefined && !id.includes("/") && x.size === 0 && (x.type === "paragraph" || x.type === "heading" || x.type === "code_block"); }, lack = (s: Seen, t: Seen, any: boolean) => [...s.blocks.keys()].filter((id) => (any || empty(s, id)) && !t.blocks.has(id)).length;
    const gone = lack(before, now, false) - lack(a, b, true), more = lack(now, before, false) - lack(b, a, true); if (gone > 0) return `empty lines gone: ${gone}`; if (more > 0) return `empty lines more: ${more}`;
  }
  const common = now.order.filter((c) => before.letters.has(c)), touched = new Set<number>(), newId = (s: Seen, c: string) => { const { name } = s.letters.get(c)!; return !a.blocks.has(name) !== !b.blocks.has(name); };
  for (let i = 0; i + 1 < common.length; i++) {
    const [x, y] = [common[i]!, common[i + 1]!], was = before.letters.get(x)!.block === before.letters.get(y)!.block, is = now.letters.get(x)!.block === now.letters.get(y)!.block; if (was === is) continue;
    touched.add(now.letters.get(x)!.block).add(now.letters.get(y)!.block); const [left, right, s] = is ? [mates0(x), mates0(y), before] : [mates1(x), mates1(y), now];
    const pair = left.some((p) => seen(p) && right.some((q) => seen(q) && (a.letters.get(p)!.block === a.letters.get(q)!.block) === was && (b.letters.get(p)!.block === b.letters.get(q)!.block) === is));
    if (!pair && !newId(s, x) && !newId(s, y)) return `${is ? "joined" : "split"}: ${x}|${y}`;
  }
  const around = whole((c) => retyped.includes(c)), types = (s: Seen, id: string): string => { const one = s.blocks.get(id); return one ? `${types(s, one.parent)}/${one.type}` : ""; };
  // The blocks that changed as a whole. What others wrote into them goes along, and what stands beside them does not.
  for (const id of a.blocks.keys()) if (b.blocks.has(id) && types(a, id) !== types(b, id)) around.add(id);
  // A block that moved is in other blocks now. What it holds is as it was.
  const inside = (c: string): boolean => moved.some((id) => { const at = (s: Seen) => { const { path, chain } = s.letters.get(c)!, i = path.indexOf(id); return i < 0 ? null : chain.slice(i).join(); }; return at(before) !== null && at(before) === at(now); });
  const changed = (id: string): boolean => before.order.some((x) => retyped.includes(x) && before.letters.get(x)!.path.includes(id));
  for (const c of common) {
    const was = before.letters.get(c)!, is = now.letters.get(c)!;
    // What stands between two blocks that the writer wrapped goes into the wrap. Where a block that holds others is parted, all behind the place goes into the second half.
    const along = (): boolean => was.path.some((id) => { const row = before.children.get(before.blocks.get(id)!.parent)!, i = row.indexOf(id), before1 = row.slice(0, i).some(changed); return before1 && (row.slice(i + 1).some(changed) || (was.chain.length === is.chain.length && was.chain.at(-1) === is.chain.at(-1) && changed(row[i - 1]!))); });
    // A new line that somebody wrote right behind or before such a block can be a part of it, as the second line of a paste at its end.
    const part = (): boolean => { if (a.letters.has(c) || a.blocks.has(was.name) || !from(was.name, (x) => around.has(x))) return false; const row = before.children.get(before.blocks.get(was.name)!.parent)!, i = row.indexOf(was.name); return [row[i - 1], row[i + 1]].some((id) => id !== undefined && around.has(id)); };
    // Words behind the caret go along with the last line of a paste, also where its writer saw none.
    const behind = (): boolean => !a.letters.has(c) && b.blocks.has(is.name) && !a.blocks.has(is.name);
    const kept = (): boolean => seen(c) && a.letters.get(c)!.chain.join() === b.letters.get(c)!.chain.join() && a.letters.get(c)!.chain.join() === was.chain.join();
    // It stands in the block that its writer put it into, and others had changed what was around it before.
    const put = (): boolean => { if (!seen(c)) return false; const [o, w, n] = [a, b, now].map((s) => s.blocks.get(s.letters.get(c)!.name)!.parent); return o !== w && n === w && b.blocks.has(w!); };
    if ((!touched.has(is.block) || kept()) && !(went.has(c) && (retyped.length > 0 || !moved.length || inside(c))) && !newId(before, c) && was.chain.join() !== is.chain.join() && !was.path.some((id) => around.has(id)) && !mates0(c).some((x) => retyped.includes(x) && !(kept() && a.letters.get(x)!.block === a.letters.get(c)!.block)) && !part() && !behind() && !along() && !put()) return `type: ${c} ${was.chain.join("/")} to ${is.chain.join("/")}`;
    for (const mark of new Set([...was.marks, ...is.marks])) if (was.marks.has(mark) !== is.marks.has(mark)) { const did = (x: string) => seen(x) && a.letters.get(x)!.marks.has(mark) === was.marks.has(mark) && b.letters.get(x)!.marks.has(mark) === is.marks.has(mark); if (!did(c) && (a.letters.has(c) || !mates0(c).some(did))) return `mark: ${c} ${mark}`; }
  }
  return null;
}
/** Keeps of each new line in which line it began: with an Enter or a paste, or where words of that line went into it. */
export function begin(born: Map<string, string>, before: Seen, now: Seen, kind: string): void {
  for (const id of now.blocks.keys()) {
    if (before.blocks.has(id) || now.children.has(id) || id.includes("/")) continue; const { parent, index } = now.blocks.get(id)!, up = now.children.get(parent)![index - 1]; if (!up) continue;
    if (/enter|paste/.test(kind) || now.order.some((c) => now.letters.get(c)!.name === id && before.letters.get(c)?.name === up)) born.set(id, up);
  }
}
/** Null where the whole effect of an edit stands in the text, else what is missing. */
export function missing(facts: readonly Fact[], before: Seen, now: Seen): string | null {
  const held = facts.map((fact) => [fact, holds(fact, before, now)] as const), blockOfFirst = (letters: readonly string[]) => now.letters.get(letters.find((c) => now.letters.has(c)) ?? "")?.block;
  // Two lines that are one line now: which of the two ids it has says nothing.
  const joined = new Set(held.flatMap(([fact, h]) => (fact.is === "together" && h === "ok" ? [blockOfFirst(fact.left)] : []))), all = held.map(([fact, h]) => [fact, fact.is === "gone" && h === "no" && fact.letters.length && joined.has(blockOfFirst(fact.letters)) ? "ok" : h] as const), bad = all.filter(([, h]) => h === "no" || h === "gone" || h === "unclear");
  const brief = (fact: Fact) => Object.entries(fact).map(([, v]) => (v instanceof Set ? "" : Array.isArray(v) ? v.slice(0, 3).map((x) => (typeof x === "string" ? x : `${x.id.slice(0, 8)}:${x.letters.slice(0, 3).join("")}`)).join(",") : String(v).slice(0, 40))).join(" ");
  // Where others deleted a part of what the edit was about, and the rest shows its effect, nothing is missing.
  const left = all.some(([, h]) => h === "ok") ? bad.filter(([, h]) => h === "no" || h === "unclear") : bad;
  left.sort(([, a], [, b]) => Number(a === "unclear") - Number(b === "unclear"));
  return left.length ? left.slice(0, 3).map(([fact, h]) => `${h}: ${brief(fact)}`).join(" | ") : null;
}
/** Tables without a header row or without a row below it, or with rows of different lengths. */
export function oddTables(doc: PmNode): number {
  let n = 0; doc.descendants((node) => { if (node.type.name !== "table") return !node.isTextblock; const rows = node.children; if (rows.length < 2 || rows[0]!.type.name !== "table_header_row" || !rows[0]!.childCount || rows.some((row) => row.childCount !== rows[0]!.childCount)) n++; return true; }); return n;
}
/** A letter that its writer saw between two others. */
export interface Typed { ch: string; left: string[]; right: string[]; known: Set<string>; block: string | null; /** All blocks that its writer saw. */ blocks: ReadonlySet<string>; /** The gesture that put it in, where it was a paste, an undo or a redo: its writer can have been told of the place. */ group?: number }
/**
 * Where a letter stands when it lands. `ok`: in one block with the nearest letter before or after it that is left, and with nothing that its writer knew in between.
 * In a line without letters it is the line, or an empty part that somebody else broke off from it at the same time: nothing tells two empty halves apart.
 * `free`: none of the letters is left, and neither is their block, so no place is better than another. `wrong`: one of them is there, and the letter stands elsewhere.
 */
export function placeOf(now: Seen, t: Typed, /** The text just before the letter landed. */ before: Seen): "ok" | "wrong" | "free" | "away" {
  const x = now.letters.get(t.ch); if (!x) return "away";
  const l = t.left.find((c) => now.letters.has(c)), r = t.right.find((c) => now.letters.has(c));
  const clean = (a: number, b: number) => a < b && !now.order.slice(a + 1, b).some((c) => t.known.has(c));
  if (l !== undefined || r !== undefined) { const beside = (c: string | undefined, before: boolean) => { if (c === undefined) return false; const o = now.letters.get(c)!; return o.block === x.block && (before ? clean(o.at, x.at) : clean(x.at, o.at)); }; return beside(l, true) || beside(r, false) ? "ok" : "wrong"; }
  const line = t.block && now.blocks.get(t.block), is = now.blocks.get(x.name); if (!line || line.type === "list_item") return "free";
  const row = now.children.get(line.parent) ?? [], ends = [row.indexOf(t.block!), row.indexOf(x.name)], half = is?.parent === line.parent && !before.blocks.get(x.name)?.size && row.slice(Math.min(...ends), Math.max(...ends) + 1).every((id) => id === t.block || (!t.blocks.has(id) && !id.includes("/")));
  return x.name === t.block || half ? "ok" : "wrong";
}
