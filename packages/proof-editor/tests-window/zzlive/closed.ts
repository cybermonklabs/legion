// strict.ts with its holes closed (JudgeReview). Null where the landing is the writer's change and nothing else, else the first difference. Linear in the texts, but for each moved block once more.
import type { Node as PmNode } from "@milkdown/kit/prose/model";
import type { Text } from "./carry";

/** What plugins work out themselves. `order` and `alignment` count where a writer sets them: on the list, and on the header cell. */
const DERIVED = new Set(["id", "label", "listType", "spread"]), derived = (type: string, key: string) => DERIVED.has(key) || (key === "order" && type !== "ordered_list") || (key === "alignment" && type !== "table_header");
interface V { up: Map<number, number>; look: Map<number, string>; id: Map<number, unknown>; seq: number[]; at: Map<number, number>; letter: Set<number>; words: Map<number, number[]> }
function read(t: Text): V {
  const v: V = { up: new Map(), look: new Map(), id: new Map(), seq: [], at: new Map(), letter: new Set(), words: new Map() }, put = (x: number) => { v.at.set(x, v.seq.length); v.seq.push(x); };
  const walk = (node: PmNode, start: number, up: number): void => node.forEach((child, offset) => {
    const at = start + offset, name = t.ids[at]!, { type } = child;
    if (child.isInline) { const marks = child.marks.map((m) => `${m.type.name}${JSON.stringify(m.attrs)}`).sort().join(); for (let i = 0; i < child.nodeSize; i++) { const id = t.ids[at + i]!; v.up.set(id, up); v.look.set(id, `${child.isText ? child.text![i] : `${type.name}${JSON.stringify(child.attrs)}`}|${marks}`); put(id); v.letter.add(id); v.words.get(up)!.push(id); } return; }
    v.up.set(name, up); v.id.set(name, child.attrs.blockId); v.look.set(name, `${type.name}|${JSON.stringify(Object.entries(child.attrs).filter(([k]) => k !== "blockId" && !derived(type.name, k)))}`); v.words.set(name, []);
    if (child.isTextblock || child.isLeaf) put(name); if (!child.isLeaf) walk(child, at + 1, name);
  });
  walk(t.doc, 0, 0); return v;
}
/** Letters and lines that changed places with others between two orders. */
function crossed(from: readonly number[], to: readonly number[]): Set<number> {
  const at = new Map(from.map((x, i) => [x, i])), both = to.filter((x) => at.has(x)), out = new Set<number>(); let high = -1, low = Number.POSITIVE_INFINITY;
  for (const x of both) { const i = at.get(x)!; if (i < high) out.add(x); high = Math.max(high, i); } for (let k = both.length - 1; k >= 0; k--) { const i = at.get(both[k]!)!; if (i > low) out.add(both[k]!); low = Math.min(low, i); } return out;
}
const equal = (x: readonly number[], y: readonly number[]) => x.length === y.length && x.every((id, i) => id === y[i]);
export function strict(from: Text, to: Text, before: Text, now: Text, moved: ReadonlySet<number> = new Set(), /** Its words stand in a paragraph of their own, and that was said. */ rescued = false): string | null {
  if (new Set(now.ids).size !== now.ids.length) return "a name stands twice";
  const a = read(from), b = read(to), s = read(before), n = read(now), all = new Set([...b.up.keys(), ...s.up.keys(), ...n.up.keys()]), old = (x: number) => a.up.has(x), line = (v: V, x: number, by: 1 | -1, fit: (y: number) => boolean) => { const row = v.words.get(v.up.get(x)!)!; for (let i = row.indexOf(x) + by; i >= 0 && i < row.length; i += by) if (fit(row[i]!)) return row[i]; return undefined; };
  let held = 0, gone = 0;
  // All below trusts the names. A letter keeps its name for good, so a name that stands for another letter on the page than on the server is a wrong one.
  const what = (v: V, x: number) => v.look.get(x)!.split("|")[0]!.slice(0, 1); const first = new Map<number, string>(); for (const v of [a, b, s, n]) for (const x of v.up.keys()) { const is = v.letter.has(x) ? what(v, x) : ""; if (!first.has(x)) first.set(x, is); else if (first.get(x) !== is) return "a name stands for another letter"; }
  for (const x of a.up.keys()) if (!b.up.has(x)) { if (s.up.has(x) && !n.up.has(x)) held++; else if (!s.up.has(x)) gone++; }
  for (const x of all) {
    const A = old(x), B = b.up.has(x), S = s.up.has(x), N = n.up.has(x), made = B && !A, want = made || (A && !B ? false : S), letter = (N ? n : S ? s : b).letter.has(x);
    if (N !== want) { if (rescued && ((N && !letter) || (made && !letter))) continue; return N ? (A ? "stands though taken" : "nobody made it") : made ? "made and not there" : letter ? "a letter gone" : "a block gone"; }
    if (!N) { if (A && B && (a.up.get(x) !== b.up.get(x) || a.look.get(x) !== b.look.get(x))) gone++; continue; }
    for (const r of ["up", "look"] as const) {
      const did = made || (A && B && a[r].get(x) !== b[r].get(x)), is = n[r].get(x); if (did ? is === b[r].get(x) : is === s[r].get(x)) { if (did) held++; continue; }
      // A letter that its writer had not seen goes with the seen letter beside it, and a new one stands in the line of the letter that its writer put it beside.
      if (r === "up" && letter && ((!A && !made) || made)) { if (rescued && made) continue; const v = made ? b : s, fit = (y: number) => old(y) && n.up.has(y), near = [line(v, x, -1, fit), line(v, x, 1, fit)]; if (near.some((y) => y !== undefined && n.up.get(y) === is)) { if (did) held++; continue; } }
      return `${did ? "own" : "others"}: ${r === "up" ? (letter ? "line" : "parent") : letter ? "letter or mark" : "type or setting"}`;
    }
    // A half of a line that somebody broke gets what its writer did to the whole line.
    if (letter && A && B && !b.up.has(n.up.get(x)!)) { const was = a.look.get(a.up.get(x)!), is = b.look.get(b.up.get(x)!); if (was !== is && a.up.get(x) === b.up.get(x) && n.look.get(n.up.get(x)!) !== is) return "own: type of a part"; }
    if (!letter && N && (A || S) && n.id.get(x) !== (A && B && a.id.get(x) !== b.id.get(x) ? b : S ? s : n).id.get(x)) return "another block id";
  }
  const ids = [...n.id.values()].filter((id) => typeof id === "string" && id), had = [...s.id.values()].filter((id) => typeof id === "string" && id); if (new Set(ids).size !== ids.length && new Set(had).size === had.length) return "two blocks with one id";
  if (!held && gone) return "all that it was about is gone";
  // The order. What the gesture moved is judged by itself. All else, seen or not, follows one another as just before.
  const cross = moved.size ? new Set<number>() : crossed(a.seq, b.seq), host = (v: V, x: number): number => { for (let y: number | undefined = x; y; y = v.up.get(y)) if (moved.has(y)) return y; return cross.has(x) ? -1 : 0; }, /** Moved blocks that still hold something that the writer saw in them. What others had taken out of such a block before it moved stays where they put it. */ whole = new Set(a.seq.filter((x) => s.at.has(x)).map((x) => host(s, x))), of = (x: number) => { const was = host(s, x), is = host(b, x); return was || (is > 0 && whole.has(is) && s.up.has(x) && a.up.has(x) ? 0 : is) || host(n, x); };
  const hosts = new Map(n.seq.map((x) => [x, of(x)])), rest = (v: V, w: V) => v.seq.filter((x) => w.at.has(x) && !(hosts.get(x) ?? of(x)) && s.at.has(x) && n.at.has(x)); if (!equal(rest(s, n), rest(n, s))) return "others: order";
  for (const m of new Set(hosts.values())) {
    if (!m) continue; const mine = n.seq.filter((x) => hosts.get(x) === m), v = m < 0 ? b : s; if (!equal(mine.filter((x) => v.at.has(x)), v.seq.filter((x) => hosts.get(x) === m))) return "the order inside what moved";
    const seen = mine.filter((x) => a.at.has(x) && b.at.has(x)); if (!seen.length) continue; if (m < 0) { const one = (w: V) => w.seq.filter((x) => a.at.has(x) && b.at.has(x) && n.at.has(x)); if (!equal(one(b), one(n)) && equal(one(a), one(s))) return "own: order"; continue; }
    // Right at once where it stands between the same two as on its writer's page, whatever else others moved. Else beside one of these two, between them where others left them in their order, and past all that the gesture had passed.
    const beside = (v: V, from: number, by: 1 | -1) => { for (let i = v.at.get(from)! + by; i >= 0 && i < v.seq.length; i += by) { const y = v.seq[i]!; if (!((hosts.get(y) ?? of(y)) > 0) && a.at.has(y) && b.at.has(y) && n.at.has(y)) return y; } return 0; };
    const [x, z] = [seen[0]!, seen.at(-1)!], l = beside(b, x, -1), r = beside(b, z, 1), [fitL, fitR] = [beside(n, x, -1) === l, beside(n, z, 1) === r], [nl, nr] = [n.at.get(l) ?? -1, n.at.get(r) ?? n.seq.length]; if (fitL && fitR) continue;
    if ((!fitL && !fitR) || (nl < nr && (n.at.get(x)! < nl || n.at.get(z)! > nr))) return "own: place of what moved";
    for (const y of n.seq) if (!(hosts.get(y)! > 0) && a.at.has(y) && b.at.has(y)) { const is = b.at.get(x)! < b.at.get(y)!; if (is !== a.at.get(x)! < a.at.get(y)! && (is ? n.at.get(z)! > n.at.get(y)! : n.at.get(x)! < n.at.get(y)!)) return "own: place of what moved"; }
  }
  const went = (v: V) => v.seq.filter((x) => hosts.get(x)! > 0 && a.at.has(x) && b.at.has(x)); if (equal(went(a), went(s)) && !equal(went(b), went(n))) return "own: order of what moved";
  // New things: among themselves as on the page, and between the nearest two that its writer saw there, where others left these two in their order.
  const fresh = b.seq.filter((x) => !a.at.has(x)); if (!equal(fresh.filter((x) => n.at.has(x)), n.seq.filter((x) => b.at.has(x) && !a.at.has(x)))) return "own: order of what is new";
  // What is new and hangs together on the page hangs together here too: nothing that stood on the server before gets in between.
  for (let i = 1; i < b.seq.length; i++) { const [x, y] = [b.seq[i - 1]!, b.seq[i]!]; if (a.at.has(x) || a.at.has(y) || !n.at.has(x) || !n.at.has(y)) continue; for (let k = n.at.get(x)! + 1; k < n.at.get(y)!; k++) if (s.at.has(n.seq[k]!)) return "own: what is new is torn apart"; }
  if (rescued) return null;
  let l: number | undefined; const left = new Map<number, number | undefined>(), right = new Map<number, number | undefined>(); for (const x of b.seq) { if (!a.at.has(x)) left.set(x, l); else if (n.at.has(x)) l = x; } let r: number | undefined; for (let i = b.seq.length - 1; i >= 0; i--) { const x = b.seq[i]!; if (!a.at.has(x)) right.set(x, r); else if (n.at.has(x)) r = x; }
  for (const x of fresh) { const here = n.at.get(x), p = left.get(x), q = right.get(x); if (here === undefined) continue; const ok = [p === undefined || n.at.get(p)! < here, q === undefined || n.at.get(q)! > here], turned = p !== undefined && q !== undefined && n.at.get(p)! > n.at.get(q)!; if (turned ? !ok.includes(true) : ok.includes(false)) return "own: place of what is new";
    // Letters stand beside one of these two, and not in the middle of letters that their writer never saw.
    if (!n.letter.has(x) || turned) continue; const next = (by: 1 | -1) => { for (let i = here + by; i >= 0 && i < n.seq.length; i += by) { const y = n.seq[i]!; if (!b.at.has(y) || a.at.has(y)) return y; } return undefined; }; if (next(-1) !== p && next(1) !== q) return "own: in the middle of letters that its writer never saw"; }
  return null;
}
