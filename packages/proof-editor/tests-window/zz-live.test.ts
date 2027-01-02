import { test } from "bun:test";
import { setBlockType, wrapIn } from "@milkdown/kit/prose/commands";
import { Fragment, type Node as PmNode, Slice } from "@milkdown/kit/prose/model";
import { wrapInList } from "@milkdown/kit/prose/schema-list";
import { TextSelection } from "@milkdown/kit/prose/state";
import { Mapping, ReplaceStep, Step, Transform } from "@milkdown/kit/prose/transform";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import { createProofEditor, type ProofEditorHandle } from "../src/lib";
import { createProofDoc } from "../src/proof-doc";
import { relaxTableContentCheck } from "../src/table-repair";
import { serverBlockSchema } from "../tests/block-schema-fixture";
import { withDomWindow } from "../tests/dom-window";
import { press, typeText } from "../tests/marks-editor";
import { follow, mapOf, MoveStep, type Rule, sizePut, sound } from "./zzlive/carry";
import { begin as beginLines, type Fact, factsOf, look, missing, placeOf, sideEffect, type Seen, type Typed, oddTables } from "./zzlive/check";
import { type Options, Page, peersKey, type Saved } from "./zzlive/page";
import { Server, type Verdict } from "./zzlive/server";
import { compared as comparedWindows, isPad, padded, story } from "./window";
import { type Hands, Hostile, hostile, moved as asEditor } from "./zzlive/hostile";
import { STOCK, StockPage } from "./zzlive/stock";
import { tableItems, tableItemTransaction } from "../src/table-commands";
import { columnFault, gridFault, harm, secondOpinion } from "./zzlive/watch";
import { type Commit, editOf, type SavedSide, Side, type Wire } from "./zzlive/side";
// @ts-ignore
import { Chars, rng, startDoc, textOf } from "./zzreal/common.js";

const SHOW = !!process.env.SHOW, desksOf = (n: number) => Array.from({ length: n }, (_, i) => i);
/** Each table has its header row and no other. */
const strict = (doc: PmNode) => { let ok = true; doc.descendants((n) => { if (!n.type.contentMatch.matchFragment(n.content)?.validEnd) ok = false; return !n.isTextblock; }); return ok; };
const sums = () => ({ /** A table whose grid is neither as the gesture left it on its page nor as it was before the landing. */ gridWrong: 0, /** Landings that did something to others, told or not. */ harm: 0, /** Cells that stood in one column and do not any more, or the other way round. */ columnWrong: 0, /** Gestures on the grid of a table that were not done, as somebody else had changed it. */ gridDropped: 0, gridActs: 0, /** Landings to which only the stricter comparison objects, and nobody is told. */ stricter: 0, runs: 0, errors: 0, diverged: 0, letters: 0, lost: 0, shown: 0, doubled: 0, placeWrong: 0, /** Letters of a paste or an undo at another place, and their writer was told. */ placeTold: 0, placeFree: 0, placeOk: 0, untold: 0, unclear: 0, refused: 0, threw: 0, drew: 0, anew: 0, byDifference: 0, merged: 0, waitingBytes: 0, stepBytes: 0, unjudged: 0, /** Keys that left no letter on their own page. Only a plugin that refuses changes may do that. */ unwritten: 0, /** Gestures of structure: landed with nothing newer before them, by their own steps, by the rules, and by the rules because a step did not fit. */ atOnce: 0, byOwn: 0, byRules: 0, fell: 0, /** Landed by their own steps, and the comparison found a difference. */ ownUnequal: 0, /** A name that belongs to another sign than before, or a sign to another name. */ nameWrong: 0, /** Letters typed at rest, after all the others, and not in the text of each page and of the server in the end. */ notAtRest: 0, atRest: 0, oddTable: 0, sideEffect: 0, sideTold: 0, repairInUndo: 0, judged: 0, noEffectTold: 0, toldThough: 0, /** The same, where the gesture was of structure and not of words. */ toldThoughStructure: 0, /** Gestures of words, and of structure. */ wordActs: 0, structureActs: 0, /** Gestures that were not done because they would have changed others too. */ dropped: 0, /** Told because something of others stands elsewhere now. */ thrown: 0, /** Only the question at the end said it. */ asked: 0, told: 0, undos: 0, undoWrong: 0, undoSilent: 0, caretMoves: 0, caretWrong: 0, peerCarets: 0, peerWrong: 0, peerDom: 0, marksLost: 0, agentEdits: 0, agentRefused: 0, sameIdTwice: 0, withoutId: 0, unsound: 0, repairs: 0, rescued: 0, rulesBroke: 0, commits: 0, stale: 0, steps: 0, mapBytes: 0, closed: 0, late: 0 });
type Sum = ReturnType<typeof sums>;
const WORDS = new Set(["type", "enter", "join", "delete", "delete over", "paste", "bold"]), isWords = (kind: string) => WORDS.has(kind.replace(/^(undo )+/, ""));
interface Opt { N: number; /** Nine of ten edits in the writer's own part of the text, and 85 of 100 are typing. */ calm?: boolean; /** In the calm mode, the part of the gestures that are of structure. */ structure?: number; edits?: number; agent?: boolean; /** Three of ten gestures change the rows or the columns of a table. */ table?: boolean; away?: "steps" | "maps" | "closed"; stock?: boolean; off?: Rule[]; /** The chance that a plugin refuses a change, throws on it, or throws when it draws. */ hostile?: number; /** The server puts late batches on its newest text itself. */ merge?: boolean }
interface Act { group: number; kind: string; facts: Fact[]; moved: string[]; docs: [PmNode, PmNode] }
/** The lines of a text that an edit was about, short enough to read. */
/** The whole text, each block with its words. */
const short = (doc: PmNode): string => { const of = (n: PmNode): string => n.isText ? n.text! : `${n.type.name.slice(0, 6)}${n.textContent && n.isTextblock ? "" : `#${String(n.attrs.blockId).slice(0, 4)}`}${n.isTextblock ? "[" : "("}${n.children.map(of).join(n.isTextblock ? "" : " ")}${n.isTextblock ? "]" : ")"}`; return doc.children.map(of).join(" "); };
const lines = (doc: PmNode, facts: readonly Fact[]): string => { const words = new Set(facts.flatMap((f) => ("left" in f ? [...f.left.slice(0, 2), ...f.right.slice(0, 2)] : "letters" in f ? f.letters.slice(0, 2) : "letter" in f ? [f.letter] : []))), ids = new Set(facts.flatMap((f) => ("block" in f ? [f.block] : []))), out: string[] = []; doc.descendants((n, pos) => { if (!n.isTextblock) return true; const $p = doc.resolve(pos), path = [...Array.from({ length: $p.depth }, (_, i) => $p.node(i + 1)), n]; if ([...n.textContent].some((c) => words.has(c)) || path.some((x) => ids.has(x.attrs.blockId as string))) out.push(`${path.map((x) => `${x.type.name}#${String(x.attrs.blockId).slice(0, 4)}`).join(">")} ${n.textContent}`); return false; });
  const row = (id: string): string => { const s = look(doc), b = s.blocks.get(id); return b ? (s.children.get(b.parent) ?? []).map((x) => `${x === id ? "**" : ""}${x.slice(0, 4)}:${s.order.filter((c) => s.letters.get(c)!.path.includes(x)).slice(0, 3).join("")}`).join(" ") : "not there"; };
  for (const f of facts) if (f.is === "beside") out.unshift(`row: ${row(f.block)}`);
  return out.slice(0, 8).join("\n      "); };
interface Desk { id: number; page: Page; handle: ProofEditorHandle; typed: Typed[]; acts: Map<number, Act>; sending: boolean; offline: boolean; closed: boolean; saved: Saved | null; waiting: Caret[]; open: number }
interface Caret { from: number; v: number; pos: number; left: boolean }

/** Gestures that left the text as it was, by kind: a kind that never does anything is not tested. */
const idle: Record<string, number> = {};
async function run(seed: number, o: Opt, sum: Sum, kinds: Record<string, number>, why: Map<string, number>) { story.of = `live ${JSON.stringify(o)} ${seed}`;
  const r = rng(seed), chars = new Chars(), EDITS = o.edits ?? 40, off = o.stock ? STOCK : new Set(o.off ?? []); let start = padded(startDoc(chars, 0) as PmNode, chars, Number(process.env.PADS ?? 0)), t = 0, ord = 0;
  const q: [number, number, () => unknown][] = [], at = (d: number, f: () => unknown) => { q.push([t + d, ord++, f]); }, lat = () => 20 + r.int(180), note = (x: string) => why.set(x, (why.get(x) ?? 0) + 1), say = (...x: unknown[]) => { if (SHOW) console.log(seed, ...x); };
  relaxTableContentCheck(start.type.schema); const empty = start.type.schema.node("doc", null, [start.type.schema.nodes.paragraph!.create()]), text = (doc: PmNode) => JSON.stringify(doc.toJSON());
  const comment = start.type.schema.marks.proofComment!;
  { const tr = new Transform(start); let i = 0, b = 0; start.descendants((n, pos) => { if (n.isTextblock && n.content.size > 4) tr.addMark(pos + 2, pos + 4, comment.create({ id: `c${i++}`, by: "human:a" })); return !n.isTextblock; }); start.descendants((n, pos) => { if (n.isBlock && n.type.spec.attrs && "blockId" in n.type.spec.attrs && !n.attrs.blockId) tr.setNodeAttribute(pos, "blockId", `s${b++}`); return !n.isTextblock; }); start = tr.doc; }
  const marked = (d: PmNode) => { const m = new Map<string, string>(); d.descendants((n) => { const c = n.isText && n.marks.find((x) => x.type.name === "proofComment"); if (c) for (const x of n.text!) m.set(x, c.attrs.id); }); return m; };
  await withDomWindow(async (window) => {
    const open = async (i: number) => {
      const d = createProofDoc(); d.clientID = 10 + i; prosemirrorToYXmlFragment(empty, d.getXmlFragment("prosemirror"));
      const root = window.document.body.appendChild(window.document.createElement("div"));
      return createProofEditor(root as never, { access: "edit", blockSchema: serverBlockSchema, heatMapMode: "hidden", onMarkClick: () => {}, onMarkHover: () => {}, user: { color: "#0369a1", name: `u${i}` }, ydoc: d } as never);
    };
    const stricter: { page: string; group: number; says: string; texts: PmNode[] }[] = [], compared: NonNullable<Options["compared"]> = (page, group, x, about) => {
      const says = about ? null : secondOpinion(...(x.slice(0, 6) as Parameters<typeof secondOpinion>)), fault = gridFault(...x); if (says) stricter.push({ page: String(page).split(".")[0]!, group, says, texts: x.slice(0, 4).map((text) => (text as { doc: PmNode }).doc) }); const done = harm(...(x.slice(0, 4).map((text) => (text as { doc: PmNode }).doc.toJSON()) as Parameters<typeof harm>)); if (done.length) stricter.push({ page: String(page).split(".")[0]!, group, says: `harm ${done.join("; ")}`, texts: x.slice(0, 4).map((text) => (text as { doc: PmNode }).doc) }); if (fault) { sum.gridWrong++; say("GRID", page, group, fault); }
    };
    const answers = new Map<string, { way?: string; about: string | null }>(), answered = (page: string | number, group: number, structure: boolean, way: string | undefined, about: string | null) => {
      answers.set(`${String(page).split(".")[0]}/${group}`, { way, about }); if (!structure) return; sum[way === "own" ? "byOwn" : way === "rules" ? "byRules" : way === "fell" ? "fell" : "atOnce"]++; if (way === "fell") say("FELL", page, group); if (way !== "rules" && way !== "fell" && about) { sum.ownUnequal++; say("OWN STEPS AND UNEQUAL", page, group, way ?? "at once", about); }
    };
    // All rules trust the names, and the comparison does too. So each name is held against what is no name of theirs: the letter, of which there is one each, and for every token, ends of blocks too, the count that the test keeps of its own from the server's log.
    // Two pages that stand at the same version hold the same text, so they agree on the id of each block that has the same number there.
    const counted: number[][] = [], tookBy = new Map<string, number[]>(); let lastNumber = 0;
    const numbersAt = (version: number): number[] => { if (!counted.length) { lastNumber = first.content.size; counted.push(desksOf(lastNumber).map((i) => i + 1)); } while (counted.length <= version) { const { key, map, put } = server.log[counted.length - 1]!, size = sizePut(map), was = counted.at(-1)!, { took } = follow(was, map, new Array(size).fill(0)); tookBy.set(key, took); counted.push(follow(was, map, (put ?? [[size] as [number]]).flatMap(([n, from, at]) => desksOf(n).map((i) => (typeof from === "string" ? tookBy.get(from)![at! + i]! : ++lastNumber)))).ids); } return counted[version]!; };
    const signs = desksOf(o.N).map(() => ({ sign: new Map<number, string>(), name: new Map<string, number>(), number: new Map<number, number>(), of: new Map<number, number>() })), held = (who: number, t: { doc: PmNode; ids: readonly number[] }, where: string, version?: number, last = Number.POSITIVE_INFINITY) => {
      const { sign, name, number, of } = signs[who]!, wrong = (...x: unknown[]) => { sum.nameWrong++; say("NAME WRONG", who, where, ...x); }; if (new Set(t.ids).size !== t.ids.length) wrong("a name stands twice");
      const pair = (id: number, what: string) => { const old = sign.get(id), was = name.get(what); if (id > last) return; if ((old !== undefined && old !== what) || (was !== undefined && was !== id)) wrong(what, "has the name", id, "and had", was, "; that name had", old); sign.set(id, what); name.set(what, id); };
      t.doc.descendants((n, pos) => { if (n.isText) [...n.text!].forEach((c, i) => pair(t.ids[pos + i]!, c)); return true; });
      if (version !== undefined) numbersAt(version).forEach((n, i) => { const id = t.ids[i]!, old = number.get(id), was = of.get(n); if (id > last) return; if ((old !== undefined && old !== n) || (was !== undefined && was !== id)) wrong("token", n, "of version", version, "has the name", id, "and had", was, "; that name had", old); number.set(id, n); of.set(n, id); });
    };
    let ids = 0; const options = { off, answered, compared, blockId: () => `r${seed}-${ids++}`, ...(process.env.TRACE || process.env.ASKED ? { trace: (line: string) => { if (process.env.TRACE || line.startsWith("question")) console.log("  ", seed, line.slice(0, 20000)); } } : {}) };
    const hands: Hands = { armed: false, refused: 0, threw: 0, drew: 0 }, odds = rng(seed + 7_000_000);
    /** The editor of a page, with the plugin of the test in it. */
    const meet = ({ view }: ProofEditorHandle) => { /* The pages share one window, and the list plugin takes its keys only in an editor that has the focus. */ Object.assign(view, { hasFocus: () => true }); /* Milkdown's list order plugin takes places inside a list for places in the document. Dispatch leaves it out since f8b7841f. */ view.updateState(view.state.reconfigure({ plugins: [...view.state.plugins.filter((plugin) => !(plugin as never as { key: string }).key.startsWith("MILKDOWN_KEEP_LIST_ORDER")), hostile(() => odds(), o.hostile ?? 0, hands)] })); return view; };
    /** The writer does something. What a plugin does not let through has not happened. */
    const go = (f: () => void) => { hands.armed = true; try { f(); } catch (error) { if (!(error instanceof Hostile)) throw error; } finally { hands.armed = false; } };
    const desks: Desk[] = []; const handles: ProofEditorHandle[] = [];
    for (let i = 0; i < o.N; i++) handles.push(await open(i));
    await new Promise((f) => setTimeout(f, 5));
    const first = start, { schema } = first.type;
    handles.forEach((handle, id) => desks.push({ id, handle, page: new (o.stock ? StockPage : Page)(`${id}`, meet(handle), first, options), typed: [], acts: new Map(), sending: false, offline: false, closed: false, saved: null, waiting: [], open: 0 }));
    let merges = 0; const server = new Server(first), expected = new Set<string>(textOf(first)), deletedBy = new Map<string, Set<number>>(), marks0 = marked(first), needs: { desk: Desk; group: number; kind: string; missing: string; texts: PmNode[]; story: string }[] = [], fine: { desk: Desk; group: number; kind: string }[] = [], born = new Map<string, string>(), misplaced: { desk: Desk; group: number; ch: string; story: string }[] = [], sides: { desk?: Desk; /** The agent was told in the answer to its edit. */ answered: boolean; group: number; kind: string; side: string; texts: PmNode[]; story: string }[] = [];
    /** Reads what one batch did to the server's text: the place of each new letter, and the effect of each gesture. */
    const landed = (before: PmNode, commits: Commit[], typed: Typed[], groups: { group: number; steps: number }[], desk?: Desk, own?: [PmNode, PmNode], answered = false) => {
      const slid = columnFault(before, server.doc); if (slid && !groups.some(({ group }) => { const own = desk?.acts.get(group)?.docs; return own && columnFault(own[0]!, own[1]!); })) { sum.columnWrong++; say("COLUMN", desk?.id ?? "agent", groups.map(({ group }) => group).join(), slid); }
      let doc = before, seen = look(doc), i = 0;
      const judge = (group: number, was: Seen, now: Seen, from: PmNode) => { const act = desk?.acts.get(group); if (!act) return; desk!.acts.delete(group); if (!act.facts.length) return; sum.judged++; const m = missing(act.facts, was, now); if (m) needs.push({ desk: desk!, group, kind: act.kind, missing: m, texts: [...act.docs, from, doc], story: `\n   page before\n      ${lines(act.docs[0], act.facts)}\n   page after\n      ${lines(act.docs[1], act.facts)}\n   server before\n      ${lines(from, act.facts)}\n   server after\n      ${lines(doc, act.facts)}` }); else fine.push({ desk: desk!, group, kind: act.kind }); };
      for (let g = 0; g < groups.length;) {
        const { group } = groups[g]!, was = seen, from = doc;
        for (; g < groups.length && groups[g]!.group === group; g++) for (let n = 0; n < groups[g]!.steps; n++, i++) {
          doc = Step.fromJSON(schema, commits[i]!.step as never).apply(doc).doc!; const now = look(doc);
          for (const x of typed) if (now.letters.has(x.ch) && !seen.letters.has(x.ch)) { const v = placeOf(now, x, seen); if (v === "ok") sum.placeOk++; else if (v === "free") sum.placeFree++; else if (x.group !== undefined) misplaced.push({ desk: desk!, group: x.group, ch: x.ch, story: `after ${x.left.slice(0, 4).join("")} before ${x.right.slice(0, 4).join("")}\n   server before\n      ${short(from)}\n   server after\n      ${short(doc)}` }); else { sum.placeWrong++; say("WRONG PLACE", x.ch, "after", x.left.slice(0, 4).join(""), "before", x.right.slice(0, 4).join(""), "in", now.order.join(""), "was", seen.order.join("")); } x.ch = ""; }
          seen = now; sum.steps++; sum.mapBytes += JSON.stringify(commits[i]!.map).length + JSON.stringify(commits[i]!.put ?? "").length;
        }
        const act = desk?.acts.get(group), docs = act?.docs ?? own, [a, b] = docs ? [look(docs[0]), look(docs[1])] : [was, was], side = sideEffect(a, b, act?.moved ?? [], was, seen, !docs, born); beginLines(born, was, seen, act?.kind ?? "");
        if (side) sides.push({ desk, answered, group, kind: act?.kind ?? (desk ? "none" : "agent"), side, texts: [...(docs ?? [from, from]), from, doc], story: `\n   page before\n      ${a.order.join("")}\n   page after\n      ${b.order.join("")}\n   server before\n      ${short(from)}\n   server after\n      ${short(doc)}` });
        judge(group, was, seen, from);
      }
      if (!doc.eq(server.doc)) throw new Error("the judge lost count");
    };
    const peer = (x: Desk, m: Caret) => { const { page } = x; if (page.version < m.v || x.sending) { x.waiting = x.waiting.filter((w) => w.from !== m.from); x.waiting.push(m); return; } let { pos } = m; for (const c of server.log.slice(m.v, page.version)) pos = mapOf(c.map).map(pos, m.left ? -1 : 1); for (const e of page.edits) for (const d of e.done) pos = d.step.getMap().map(pos, m.left ? -1 : 1); if (pos > page.doc.content.size) return; page.view.dispatch(page.view.state.tr.setMeta(peersKey, new Map(peersKey.getState(page.view.state)!).set(m.from, pos))); };
    const cursor = (x: Desk) => { const { page } = x; if (page.edits.length || x.offline || x.sending || x.closed) return; const $h = page.view.state.selection.$head, m = { from: x.id, v: page.version, pos: $h.pos, left: $h.parent.inlineContent && $h.parentOffset > 0 }; for (const y of desks) if (y !== x) at(lat(), () => { if (!y.offline && !y.closed) peer(y, m); }); };
    const pull = (x: Desk, mode: Opt["away"] = "steps", verdicts: Verdict[] = []) => {
      const { page } = x, $h = page.view.state.selection.$head, lc = $h.parent.inlineContent && $h.parentOffset > 0 ? page.doc.textBetween($h.pos - 1, $h.pos) : null, was = page.doc;
      hands.armed = true; try { if (mode === "steps") page.receive(server.since(page.version), undefined, verdicts); else page.receive(server.mapsSince(page.version, new Set(page.edits.map(({ key }) => key))), server.doc, verdicts); } finally { hands.armed = false; }
      if (lc && !page.doc.eq(was) && textOf(page.doc).includes(lc)) { sum.caretMoves++; const $n = page.view.state.selection.$head; if (!($n.parentOffset > 0 && page.doc.textBetween($n.pos - 1, $n.pos) === lc)) sum.caretWrong++; }
      if (!o.stock) check(x); const w = x.waiting; x.waiting = []; for (const m of w) peer(x, m);
    };
    const check = ({ id, page }: Desk) => { if (process.env.SPOIL_NAMES && t > 3000 && !spoilt) { spoilt = true; const at = page.side.text.ids as number[], i = process.env.SPOIL_NAMES === "block" ? 0 : page.side.text.doc.content.size - 4, j = process.env.SPOIL_NAMES === "block" ? page.side.text.doc.firstChild!.nodeSize : i - 1; [at[i], at[j]] = [at[j]!, at[i]!]; } held(id, page.side.text, "the server's text", page.version); held(id, page.text, "the page"); }; let spoilt = false;
    const news = (not?: Desk) => { for (const x of desks) if (x !== not) at(lat(), () => { if (!x.offline && !x.sending && !x.closed) { pull(x); send(x); } }); };
    const send = (x: Desk) => {
      if (x.sending || x.offline || x.closed) return; const { page } = x, all = page.edits.map((e) => ({ key: e.key, group: e.group, steps: e.done.length })), batch = page.batch();
      if (!batch) { if (all.length) { const same = page.side.text.doc; for (const { group } of all) { const act = x.acts.get(group); if (!act) continue; x.acts.delete(group); if (!act.facts.length) continue; sum.judged++; const s = look(same), m = missing(act.facts, s, s); if (m) needs.push({ desk: x, group, kind: act.kind, missing: m, texts: [...act.docs, same, same], story: `\n   page before\n      ${lines(act.docs[0], act.facts)}\n   page after\n      ${lines(act.docs[1], act.facts)}\n   server\n      ${lines(same, act.facts)}` }); else fine.push({ desk: x, group, kind: act.kind }); } } cursor(x); return; }
      x.sending = true; const born = x.open;
      at(lat(), () => {
        const before = server.doc, waiting = JSON.stringify(batch.waiting); let verdicts: Verdict[] = [], groups = all, commits = server.offer(batch.version, batch.steps.map((s) => JSON.parse(JSON.stringify(s)))); sum.waitingBytes += waiting.length; sum.stepBytes += JSON.stringify(batch.steps).length;
        if (!commits && o.merge) { { const { side } = JSON.parse(waiting) as { side: SavedSide }; held(x.id, Side.restore(side, server.mapsSince(side.version), server.doc, () => undefined).side.text, "the server", server.log.length, side.last); } const out = server.merge(JSON.parse(waiting), () => `server${++merges}`), made = ({ commits, verdicts } = out).commits; sum.merged++; groups = all.map((e) => ({ ...e, steps: made.filter((c) => editOf(c.key) === e.key).length })); groups.push({ key: "", group: -1, steps: made.length - groups.reduce((n, e) => n + e.steps, 0) }); }
        if (commits) { sum.commits++; landed(before, commits, x.typed, groups, x); x.typed = x.typed.filter((l) => l.ch); news(x); } else sum.stale++;
        at(lat(), () => { if (x.open !== born) return; x.sending = false; if (x.offline || x.closed) return; pull(x, "steps", verdicts); send(x); });
      });
    };
    const blocks = (d: PmNode) => { const b: { n: PmNode; pos: number }[] = []; d.descendants((n, pos) => { if (isPad(n)) return false; if (n.isTextblock) b.push({ n, pos }); return !n.isTextblock; }); return b; };
    const context = (doc: PmNode, a: number, b = a): Omit<Typed, "ch"> => { const $a = doc.resolve(a), $b = doc.resolve(b); return { left: [...doc.textBetween($a.start(), a, "", "\u0001")].reverse(), right: [...doc.textBetween(b, $b.end(), "", "\u0001")], known: new Set(textOf(doc) as string), blocks: new Set(look(doc).blocks.keys()), block: ($a.parent.attrs.blockId as string | null) ?? null }; };
    const write = (x: Desk, s: string) => { x.typed.push({ ch: s, ...context(x.page.doc, x.page.view.state.selection.from) }); go(() => typeText(x.page.view, s)); if ((textOf(x.page.doc) as string).includes(s)) expected.add(s); else { x.typed.pop(); sum.unwritten++; } };
    const put = (p: Page, a: number, b = a) => p.view.dispatch(p.view.state.tr.setSelection(TextSelection.create(p.doc, a, b)));
    const structural = () => { const u = r(); return u < 0.2 ? 0.01 : u < 0.33 ? 0.04 : u < 0.45 ? 0.06 : u < 0.55 ? 0.075 : u < 0.75 ? 0.75 : u < 0.9 ? 0.98 : 0.8; };
    const calm = () => { if (o.structure && r() < o.structure) return structural(); const u = r(); return u < 0.85 ? 0.08 + r() * 0.37 : u < 0.9 ? 0.63 + r() * 0.06 : u < 0.95 ? 0.45 + r() * 0.09 : u < 0.97 ? 0.79 + r() * 0.08 : r(); };
    const act = (x: Desk, left: number): void => {
      if (left <= 0) return; if (x.closed) { at(200, () => act(x, left)); return; }
      const { page: p } = x, { view } = p, doc = p.doc, bs = blocks(doc), b = (o.calm && r() < 0.9 ? bs[Math.floor(((x.id + r()) / o.N) * bs.length)] : r.pick(bs)) as { n: PmNode; pos: number }, k = o.calm ? calm() : r(), inside = b.pos + 1 + r.int(b.n.content.size + 1), was: string = textOf(doc), before = look(doc); let pause = 30 + r.int(250), kind = "", moved: string[] = [];
      const begin = (name: string) => { kind = name; kinds[name] = (kinds[name] ?? 0) + 1; p.begin(name); };
      const gone = () => { const now = new Set(textOf(p.doc)); for (const c of was) if (!now.has(c)) takes(x.id, c); };
      const mine = o.structure ? r() < 0.9 : false, home = (pos: number) => { if (!mine) return true; const i = bs.findIndex((one) => one.pos >= pos); return i >= (x.id / o.N) * bs.length && i < ((x.id + 1) / o.N) * bs.length; };
      /* Only blocks on which such a gesture can do something: an item with one before it for Tab, one in the list of another item for Shift+Tab, no first line of a cell for a join. */
      const pick = (kind: "list" | "later" | "inner" | "top" | "joins") => { const all = bs.filter(({ pos }) => { if (!home(pos)) return false; const $p = doc.resolve(pos), item = $p.depth > 1 && $p.parent.type.name === "list_item"; return kind === "list" ? item : kind === "later" ? item && $p.index(-1) > 0 && $p.index() === 0 : kind === "inner" ? item && $p.depth > 3 && $p.node(-2).type.name === "list_item" : kind === "joins" ? pos > 0 && ($p.index() > 0 || !$p.parent.type.name.startsWith("table")) : $p.depth === 0; }); return all.length ? (r.pick(all) as { n: PmNode; pos: number }) : null; };
      const inner = k >= 0.03 && k < 0.055 ? pick("inner") : null;
      const cells = o.table && r() < 0.3 ? bs.filter(({ pos }) => doc.resolve(pos).parent.type.name.startsWith("table")) : [];
      if (cells.length) { put(p, (r.pick(cells) as { pos: number }).pos + 1); const item = r.pick(tableItems(view.state) as never[]) as Parameters<typeof tableItemTransaction>[2], tr = tableItemTransaction({ get: () => view.state.schema } as never, view.state, item); begin(item); if (tr) { sum.gridActs++; go(() => view.dispatch(tr)); gone(); } }
      else if (k < 0.03 || (k < 0.055 && !inner)) { const one = pick("later"); if (one) { begin("tab"); put(p, one.pos + 1); go(() => press(view, "Tab", { keyCode: 9 } as never)); } }
      else if (k < 0.055) { if (inner) { begin("shift-tab"); put(p, inner.pos + 1); go(() => press(view, "Tab", { keyCode: 9, shiftKey: true } as never)); } }
      else if (k < 0.07) { const one = pick("top"); if (one) { begin("wrap"); put(p, one.pos + 1); const { blockquote, bullet_list } = view.state.schema.nodes; go(() => (r() < 0.5 ? wrapIn(blockquote!) : wrapInList(bullet_list!))(view.state, view.dispatch)); } }
      else if (k < 0.08) { const one = pick("list"); /* An ask takes a bullet list only. */ if (one && doc.resolve(one.pos).node(1).type.name !== "ask") { begin("list type"); const $i = doc.resolve(one.pos), at0 = $i.before($i.depth - 1), list = doc.nodeAt(at0)!, { nodes } = view.state.schema, to = list.type.name === "bullet_list" ? nodes.ordered_list! : nodes.bullet_list!, tr = view.state.tr.setNodeMarkup(at0, to, { blockId: list.attrs.blockId, spread: list.attrs.spread }); list.forEach((item, offset, i) => { tr.setNodeMarkup(at0 + 1 + offset, undefined, { ...item.attrs, listType: to === nodes.ordered_list ? "ordered" : "bullet", label: to === nodes.ordered_list ? `${i + 1}.` : "•" }); }); go(() => view.dispatch(tr)); } }
      else if (k < 0.45) { begin("type"); put(p, inside); const n = 1 + r.int(4); let when = 0; for (let i = 0; i < n; i++) { const c = chars.take(1) as string; if (i === 0) write(x, c); else { when += 60 + r.int(90); const born = x.open; at(when, () => { if (x.closed || x.open !== born) return; p.kind = "type"; write(x, c); send(x); }); } } pause += when; }
      else if (k < 0.54) { begin("enter"); put(p, inside); go(() => press(view, "Enter", { keyCode: 13 } as never)); }
      else if (k < 0.63) { const one = pick("joins"); if (one) { begin("join"); put(p, one.pos + 1); go(() => press(view, "Backspace", { keyCode: 8 } as never)); } }
      else if (k < 0.69) { begin("delete"); if (b.n.content.size > 3) { const a = b.pos + 1 + r.int(b.n.content.size - 2); put(p, a, a + 1 + r.int(2)); go(() => view.dispatch(view.state.tr.deleteSelection())); gone(); } }
      else if (k < 0.72) { begin("delete over"); const i = r.int(bs.length - 1), a = bs[i]!, c = bs[i + 1]!; put(p, a.pos + 1 + Math.max(0, a.n.content.size - 2), c.pos + 1 + Math.min(2, c.n.content.size)); go(() => view.dispatch(view.state.tr.deleteSelection())); gone(); }
      else if (k < 0.79) { begin("move"); const all: { from: number; to: number; at: number[] }[] = []; const walk = (n: PmNode, s: number) => { if (n.childCount > 1 && (n.type.name === "doc" || n.type.name.endsWith("list"))) { const e: number[] = [s]; n.forEach((c, d) => e.push(s + d + c.nodeSize)); n.forEach((c, d) => all.push({ from: s + d, to: s + d + c.nodeSize, at: e.filter((z) => z < s + d || z > s + d + c.nodeSize) })); } n.forEach((c, d) => { if (!c.isTextblock && !c.isLeaf) walk(c, s + d + 1); }); }; walk(doc, 0); if (mine) for (const z of all) z.at = home(z.from) ? z.at.filter(home) : []; const m = r.pick(all.filter((z) => z.at.length)) as (typeof all)[number]; if (m) { const s = new MoveStep(m.from, m.to, r.pick(m.at)); if (!s.apply(doc).failed) { const id = doc.nodeAt(m.from)!.attrs.blockId as string; if (id) moved = [id]; go(() => view.dispatch(asEditor(view.state, s))); } } }
      else if (k < 0.87) { if (p.done.length > 1) { kind = "undo"; kinds.undo = (kinds.undo ?? 0) + 1; moved = undo(x, p.done, p.undone); } }
      else if (k < 0.9) { if (p.undone.length) { kind = "redo"; kinds.redo = (kinds.redo ?? 0) + 1; moved = undo(x, p.undone, p.done); } }
      else if (k < 0.93) { begin("paste"); put(p, inside); const a = chars.take(3) as string, c = chars.take(3) as string, own = p.view.state.schema, pn = own.nodes.paragraph!, s = new Slice(Fragment.from([pn.create(null, own.text(a)), pn.create(null, own.text(c))]), 1, 1), ctx = context(p.doc, inside); go(() => view.dispatch(view.state.tr.replaceSelection(s).setMeta("paste", true))); const now: string = textOf(p.doc), had = new Set(was); for (const l of now) if (!had.has(l)) expected.add(l); if (ctx.left.length && now.includes(a)) x.typed.push({ ch: a[0]!, ...ctx, right: [], group: p.group }); }
      else if (k < 0.97) { begin("bold"); if (b.n.content.size > 2 && b.n.type.name !== "code_block") go(() => view.dispatch(view.state.tr.addMark(b.pos + 1, b.pos + 1 + 1 + r.int(b.n.content.size - 1), p.view.state.schema.marks.strong!.create()))); }
      else { const one = pick("top"), { nodes } = view.state.schema; if (one) { begin("heading"); put(p, one.pos + 1); go(() => setBlockType(one.n.type.name === "heading" ? nodes.paragraph! : nodes.heading!)(view.state, view.dispatch)); } }
      if (kind && p.doc.eq(doc)) { idle[kind] = (idle[kind] ?? 0) + 1; }
      if (kind) { const facts = p.doc.eq(doc) ? [] : factsOf(before, look(p.doc), moved, kind === "undo" || kind === "redo"); x.acts.set(p.group, { group: p.group, kind, facts, moved, docs: [doc, p.doc] }); moves.set(`${x.id}/${p.group}`, moved); kindOf.set(`${x.id}/${p.group}`, kind); }
      if (process.env.ACTS) console.log("ACT", t, x.id, p.id, kind, p.group, JSON.stringify(was), "=>", JSON.stringify(textOf(p.doc)));
      if (["paste", "undo", "redo"].includes(kind)) { const had = new Set(was), now = p.doc; now.descendants((n, pos) => { if (!n.isText) return true; [...n.text!].forEach((ch, i) => { if (had.has(ch) || x.typed.some((one) => one.ch === ch)) return; const c = context(now, pos + i, pos + i + 1); x.typed.push({ ch, ...c, known: had, group: p.group }); }); return false; }); }
      send(x); at(pause, () => act(x, left - 1));
    };
    /** A letter may go as long as one writer who deleted it has not taken that back. */
    const takes = (who: number, c: string) => { deletedBy.set(c, (deletedBy.get(c) ?? new Set()).add(who)); };
    const moves = new Map<string, string[]>(), kindOf = new Map<string, string>();
    const undo = (x: Desk, a: Page["done"], b: Page["done"]): string[] => {
      const { page: p } = x; while (a.length && !a.at(-1)!.some((e) => e.done.length)) a.pop(); const event = a.at(-1); if (!event) { p.begin("undo"); p.done.pop(); return []; }
      const was = [...(textOf(p.doc) as string)], own = new Set<string>(), old = p.doc, told = p.told.length;
      for (const e of event) for (const d of e.done) for (const s of [d.step, d.inverse]) { const { slice } = s as never as { slice?: Slice }; slice?.content.descendants((n) => { if (n.isText) for (const c of n.text!) own.add(c); return true; }); }
      const moved = moves.get(`${x.id}/${event[0]!.group}`) ?? [];
      go(() => p.back(a, b)); sum.undos++; const now = new Set<string>(textOf(p.doc)), had = new Set(was);
      if (p.doc.eq(old) && !p.edits.some((e) => e.group === p.group && (e.why || e.words)) && told === p.told.length) { sum.undoSilent++; }
      if ([...textOf(p.doc)].length !== now.size && was.length === had.size) { sum.undoWrong++; note("undo doubled"); }
      for (const c of had) if (!now.has(c)) { if (own.has(c)) takes(x.id, c); else { sum.undoWrong++; note("undo took a letter of somebody else"); say("UNDO TOOK", c, event.map((e) => e.kind)); } }
      for (const c of now) if (!had.has(c)) { deletedBy.get(c)?.delete(x.id); if (!own.has(c)) { sum.undoWrong++; note("undo brought a letter that was not its own"); say("UNDO BROUGHT", x.id, c, event.map((e) => e.kind), short(old), short(p.doc)); } }
      return moved;
    };
    const stockEdit = (key: string, v: number, steps: readonly Step[]): { words?: string; why?: string } => {
      const mapping = new Mapping(steps.map((s) => s.getMap()).reverse().map((m) => m.invert())), wire: Wire[] = []; let { doc } = server; for (const c of server.log.slice(v)) mapping.appendMap(mapOf(c.map));
      steps.forEach((s, i) => { const m = s.map(mapping.slice(steps.length - i)), next = m?.apply(doc).doc; if (!m || !next) return; doc = next; mapping.appendMap(m.getMap(), steps.length - 1 - i); wire.push({ key: `${key}.${i}/0`, kind: "agent", step: m.toJSON() }); });
      if (wire.length) server.offer(server.log.length, wire); return {};
    };
    desks.forEach((x) => at(30 + r.int(250), () => act(x, EDITS)));
    if (o.agent) for (let i = 0; i < 12; i++) at(300 + i * 500 + r.int(300), () => { // an agent reads, thinks, and sends an edit that was made on what it read
      const base = server.doc, v = server.log.length; at(200 + r.int(1500), () => {
        const bs = blocks(base).filter((b) => b.n.content.size > 4), b = r.pick(bs) as { n: PmNode; pos: number }, k = r(), tr = new Transform(base); sum.agentEdits++; const a = b.pos + 1 + r.int(b.n.content.size - 3), typed: Typed[] = []; let s = "", must = "";
        if (k < 0.5) { must = base.textBetween(a, a + 3); s = chars.take(4); typed.push({ ch: s[0]!, ...context(base, a, a + 3) }); tr.step(new ReplaceStep(a, a + 3, Slice.empty)); tr.step(new ReplaceStep(a, a, new Slice(Fragment.from(schema.text(s)), 0, 0))); }
        else if (k < 0.75) { s = chars.take(5); const end = b.pos + 1 + b.n.content.size; typed.push({ ch: s[0]!, ...context(base, end) }); tr.step(new ReplaceStep(end, end, new Slice(Fragment.from(schema.text(s)), 0, 0))); }
        else { s = chars.take(5); const top = base.resolve(b.pos).depth ? base.resolve(b.pos).after(1) : b.pos + b.n.nodeSize; tr.step(new ReplaceStep(top, top, new Slice(Fragment.from(schema.nodes.paragraph!.create({ blockId: `agent${seed}-${i}` }, schema.text(s))), 0, 0))); }
        if (must && !(textOf(server.doc) as string).includes(must)) { sum.agentRefused++; return; } // refused only if the words that it replaces changed
        for (const c of must) takes(-1, c); for (const c of s) expected.add(c);
        const before = server.doc, from = server.log.length, out = o.stock ? stockEdit(`agent${i}`, v, tr.steps) : server.edit(`agent${i}`, "agent", v, base, tr.steps, options.blockId), commits = server.since(from); if (out.words) { sum.shown += out.words.length; for (const c of out.words) expected.delete(c); }
        // The answer names the paragraph that holds words whose cell or line is gone.
        if ("rescued" in out && out.rescued) { sum.placeTold += typed.length; typed.length = 0; }
        landed(before, commits, typed, [{ group: 0, steps: commits.length }], undefined, [base, tr.doc], !!out.why || !!out.words); sum.commits++; news();
      });
    });
    const close = (x: Desk) => { x.closed = true; x.open++; x.saved = JSON.parse(JSON.stringify(x.page.save())); x.sending = false; sum.closed++; sum.late += x.page.edits.length; return x.handle.destroy(); };
    const reopen = async (x: Desk) => { x.handle = await open(x.id); x.page = new Page(`${x.id}.${x.open}`, meet(x.handle), server.doc, { ...options, version: server.log.length }); hands.armed = true; try { x.page.restore(x.saved!, server.mapsSince(x.saved!.side.version, new Set(x.saved!.edits.map(({ key }) => key))), x.saved!.edits.flatMap(({ key }) => server.verdicts.get(key) ?? [])); } finally { hands.armed = false; } x.saved = null; x.closed = false; x.offline = false; send(x); };
    if (o.away) { const x = desks[0]!; at(600, () => { x.offline = true; }); if (o.away === "closed") { const gone = 2000 + r.int(3000); at(gone, () => close(x)); if (seed % 2) at(gone + 500 + r.int(3500), () => reopen(x)); } }
    const spin = async () => { while (q.length) { let m = 0; for (let i = 1; i < q.length; i++) if (q[i]![0] < q[m]![0] || (q[i]![0] === q[m]![0] && q[i]![1] < q[m]![1])) m = i; const [w, , f] = q.splice(m, 1)[0]!; t = w; await f(); await null; await null; for (const { page, closed } of desks) if (!closed && page.text.doc !== page.doc && !page.text.doc.eq(page.doc)) throw new Error("the page and its editor have two texts"); } }; // A plugin of the tables mends in a microtask.
    // A page that is away for good would wait for its next act for ever, so it comes back once the others are done.
    const back = async () => { const x = desks[0]!; if (x.closed) await reopen(x); else if (x.offline) { x.offline = false; x.sending = false; pull(x, o.away); send(x); } };
    if (o.away) at(EDITS * 400, back);
    await spin();
    for (let g = 0; g < 60 && !desks.every(({ page }) => !page.edits.length && page.version === server.log.length); g++) { for (const x of desks) { x.sending = false; pull(x); send(x); } await spin(); }
    // A page that has stopped would show in no count above: so each one types a letter at rest.
    const calls: string[] = []; for (const x of desks) { const b = r.pick(blocks(x.page.doc)) as { n: PmNode; pos: number }, c = chars.take(1) as string; x.page.begin("type"); put(x.page, b.pos + 1 + r.int(b.n.content.size + 1)); write(x, c); if (expected.has(c)) calls.push(c); send(x); }
    await spin(); for (let g = 0; g < 60 && !desks.every(({ page }) => !page.edits.length && page.version === server.log.length); g++) { for (const x of desks) { x.sending = false; pull(x); send(x); } await spin(); }
    for (const c of calls) { sum.atRest++; if (![server.doc, ...desks.map(({ page }) => page.doc)].every((doc) => textOf(doc).split(c).length === 2)) { sum.notAtRest++; say("NOT AT REST", c); } }
    if (!desks.every(({ page }) => text(page.doc) === text(server.doc) && !page.edits.length)) { sum.diverged++; say("DIVERGED"); }
    const f = textOf(server.doc) as string, n = new Map<string, number>(); for (const c of f) n.set(c, (n.get(c) ?? 0) + 1); const told = new Set(desks.flatMap(({ page }) => page.told.flatMap((x) => [...(x.words ?? "")])));
    for (const c of expected) { const x = n.get(c) ?? 0; if (x === 0 && !deletedBy.get(c)?.size) { if (told.has(c)) { sum.shown++; say("SHOWN", c); } else { sum.lost++; say("LOST", c); } } if (x > 1) { sum.doubled++; say("DOUBLED", c); } }
    // For a reader: each entry of the judge with its four texts, and what the comparison said of the same gesture.
    const entry = (what: string, says: string, who: number | string, group: number, kind: string, texts: PmNode[]) => { const answer = answers.get(`${who}/${group}`); console.log("E", JSON.stringify({ seed, options: o, page: who, gesture: group, kind, entry: what, says, way: answer?.way ?? "at once", moved: (moves.get(`${who}/${group}`) ?? []).map((id) => id.slice(0, 4)), comparison: answer ? (answer.about ?? "equal") : who === "agent" ? "equal" : "not asked", pageBefore: short(texts[0]!), pageAfter: short(texts[1]!), serverBefore: short(texts[2]!), serverAfter: short(texts[3]!) })); };
    for (const { desk, group, kind, missing, texts, story } of needs) { if (desk.page.told.some((x) => x.group === group && x.why !== "elsewhere")) { sum.noEffectTold++; note(`told ${kind}: ${missing.split(" ")[0]} ${missing.split(" ")[1]}`); } else if (missing.startsWith("unclear")) { sum.unclear++; note(`unclear ${kind}`); say("UNCLEAR", desk.id, kind, missing, story); entry("unclear", missing, desk.id, group, kind, texts); } else { sum.untold++; note(`UNTOLD ${kind}: ${missing.split(" ")[0]} ${missing.split(" ")[1]}`); say("UNTOLD", desk.id, kind, missing, story); entry("untold", missing, desk.id, group, kind, texts); } }
    for (const { desk, answered, group, kind, side, texts, story } of sides) { if (answered || desk?.page.told.some((x) => x.group === group && x.why !== "elsewhere")) { sum.sideTold++; note(`side effect told ${kind}: ${side.split(" ")[0]}`); } else { sum.sideEffect++; note(`SIDE EFFECT ${kind}: ${side.split(" ")[0]}`); say("SIDE EFFECT", desk?.id, kind, side, story); entry("side effect", side, desk?.id ?? "agent", group, kind, texts); } }
    for (const { desk, group, ch, story } of misplaced) if (desk.page.told.some((x) => x.group === group)) sum.placeTold++; else { sum.placeWrong++; say("WRONG PLACE", desk.id, desk.page.done.concat(desk.page.undone).find((x) => x[0]?.group === group)?.[0]?.kind, ch, story); }
    for (const { page, group, says, texts } of stricter) { const desk = desks.find(({ id }) => `${id}` === page); if (!says.startsWith("harm") && desk?.page.told.some((x) => x.group === group && x.why !== "elsewhere")) continue; sum[says.startsWith("harm") ? "harm" : "stricter"]++; say("STRICTER", page, group, says); entry(says.startsWith("harm") ? "harm" : "stricter", says, page, group, kindOf.get(`${page}/${group}`) ?? "", texts); }
    const wrong = new Set([...needs, ...sides, ...misplaced].map(({ desk, group }) => `${desk?.id}/${group}`));
    for (const { id, page: { told } } of desks) for (const group of new Set(told.map((x) => x.group))) {
      const mine = told.filter((x) => x.group === group && x.why !== "elsewhere"), x = mine[0]; if (!x) continue; if (x.why === "others") sum.dropped++; if (x.why === "grid") sum.gridDropped++; if (x.why === "otherwise") { sum.asked++; if (/others/.test(x.about!)) sum.thrown++; note(`asked ${x.kind}: ${x.about}`); }
      if (wrong.has(`${id}/${group}`) || mine.some(({ words }) => words)) continue; sum.toldThough++; if (!isWords(x.kind)) sum.toldThoughStructure++; note(`told though it stands: ${x.kind} ${x.why} ${x.about ?? ""}`); say("TOLD THOUGH", id, x.kind, x.why, x.about ?? "", group);
    }
    sum.letters += expected.size; const end = look(server.doc), marks1 = marked(server.doc); sum.sameIdTwice += end.twice.length; sum.withoutId += end.without; if (end.without && process.env.SHOW) server.doc.descendants((node, pos) => { if (!node.isText && node.type.spec.attrs && "blockId" in node.type.spec.attrs && !node.attrs.blockId) console.log(`${seed} WITHOUT ID ${node.type.name} at ${pos}: ${node.textContent.slice(0, 20)}`); return !node.isTextblock; }); if (!sound(server.doc) || !strict(server.doc)) sum.unsound++; sum.oddTable += oddTables(server.doc);
    for (const [c, id] of marks0) if (n.has(c) && marks1.get(c) !== id) sum.marksLost++;
    for (const { page } of desks) { sum.told += page.told.length; sum.rescued += page.told.filter((x) => x.why === "elsewhere").length; sum.rulesBroke += page.broke.length; for (const e of page.broke) say("BROKE", e); sum.repairs += page.repaired; for (const [who, pos] of peersKey.getState(page.view.state)!) { sum.peerCarets++; if (pos !== desks[who]!.page.view.state.selection.head) sum.peerWrong++; const e = page.view.dom.querySelector(`.peer-${who}`); if (!e || page.view.posAtDOM(e as never, 0) !== pos) sum.peerDom++; } sum.repairInUndo += [...page.done, ...page.undone].flat().filter((edit) => edit.repair).length; }
    for (const x of desks) for (const { facts, kind } of x.acts.values()) if (facts.length) { sum.unjudged++; note(`unjudged ${kind}`); }
    sum.runs++; for (const { page } of desks) for (const event of new Set([...page.done, ...page.undone])) if (event.length) { if (isWords(event[0]!.kind)) sum.wordActs++; else sum.structureActs++; } sum.refused += hands.refused; sum.threw += hands.threw; sum.drew += hands.drew; for (const { page } of desks) { sum.anew += page.anew; sum.byDifference += page.byDifference; }
    for (const { handle } of desks) await handle.destroy();
  });
}
test("live", async () => {
  const seeds = process.env.SEEDS ? (JSON.parse(process.env.SEEDS) as number[]) : Array.from({ length: Number(process.env.RUNS ?? 20) }, (_, i) => Number(process.env.FROM ?? 1) + i);
  for (const o of JSON.parse(process.env.OPTS ?? '[{"N":1},{"N":3,"agent":true}]') as Opt[]) {
    const sum = sums(), kinds: Record<string, number> = {}, why = new Map<string, number>(), errs: string[] = [], bad: Record<string, number[]> = {};
    for (const s of seeds) {
      const was = { ...sum }; try { await run(s, o, sum, kinds, why); } catch (e) { sum.errors++; errs.push(`${s}: ${String((e as Error).stack).slice(0, 2500)}`); }
      for (const key of [...(o.hostile ? [] : ["unwritten"] as const), "notAtRest", "nameWrong", "ownUnequal", "gridWrong", "columnWrong", "stricter", "harm", "fell", "errors", "diverged", "lost", "doubled", "placeWrong", "untold", "undoWrong", "unsound", "rulesBroke", "sameIdTwice", "withoutId", "marksLost", "repairInUndo", "unclear", "unjudged", "oddTable", "sideEffect", "caretWrong"] as const) if (sum[key] > was[key]) (bad[key] ??= []).push(s);
    }
    console.log(JSON.stringify(o), JSON.stringify(sum), JSON.stringify(kinds), JSON.stringify([...why].sort((a, b) => b[1] - a[1]))); console.log("seeds", JSON.stringify(bad)); comparedWindows(); console.log("without effect on the own page", Object.keys(kinds).map((kind) => `${kind} ${idle[kind] ?? 0}/${kinds[kind]}`).join(", ")); for (const kind in idle) delete idle[kind]; for (const e of errs.slice(0, Number(process.env.ERRS ?? 3))) console.log(e);
  }
}, 30_000_000);
