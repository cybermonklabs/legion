// Every edit at every place of a tiny text, and every pair of them on two pages, in both orders of arrival.
import { test } from "bun:test";
import { hasLetters, strays } from "./zzlive/question";
import { setBlockType, wrapIn } from "@milkdown/kit/prose/commands";
import { Fragment, type Node as PmNode, Slice } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import { liftListItem, wrapInList } from "@milkdown/kit/prose/schema-list";
import { Step, Transform } from "@milkdown/kit/prose/transform";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import { createProofEditor, type ProofEditorHandle } from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless.js";
import { createProofDoc } from "../src/proof-doc";
import { moveOutlineRange, moveSelectedOutline } from "../src/outliner-structure";
import { tableItemTransaction } from "../src/table-commands";
import { columnFault, gridFault, harm } from "./zzlive/watch";
import { relaxTableContentCheck } from "../src/table-repair";
import { serverBlockSchema } from "../tests/block-schema-fixture";
import { withDomWindow } from "../tests/dom-window";
import { press, typeText } from "../tests/marks-editor";
import { MoveStep, type Rule, sound } from "./zzlive/carry";
import { begin as beginLines, type Fact, factsOf, look, missing, placeOf, sideEffect, type Typed, oddTables } from "./zzlive/check";
import { Page } from "./zzlive/page";
import { Server, type Verdict } from "./zzlive/server";
import { compared as comparedWindows, isPad, padded, story } from "./window";
import { Chars } from "./zzreal/common.js";
import { moved as asEditor } from "./zzlive/hostile";
import { STOCK, StockPage } from "./zzlive/stock";

/** The second text has what the first one lacks: a list in a list, and a line behind it in the same item. */
const STARTS: Record<string, string> = { three: "ab\n\n| A | B | C |\n| --- | --- | --- |\n| o | p | q |\n| r |  | s |\n\nkl\n", head: "## abcd\n\nef\n\n- gh\n- ij\n", inner: "- ab\n  - cd\n- ef\n- gh\n\nkl\n", nested: "- ab\n  - cd\n  - ef\n\n  gh\n- ij\n\nkl\n", asks: ":::requirement{#r1}\nab\n\ncd\n:::\n\n:::ask{#a1}\nef\n\n- gh\n- ij\n:::\n\nkl\n" };
const START = STARTS[process.env.DOC ?? ""] ?? "abc\n\ndef\n\n- gh\n- ij\n\n:::callout\nkl\n:::\n\n| m |\n| --- |\n| op |\n| q |\n";
const text = (doc: PmNode) => doc.textBetween(0, doc.content.size);
/** The text with its blocks, short enough to read. */
const draw = (doc: PmNode): string => { const of = (n: PmNode): string => n.isText ? (n.marks.some((m) => m.type.name === "strong") ? `*${n.text}*` : n.text!) : `${({ paragraph: "p", heading: "h", bullet_list: "ul", ordered_list: "ol", list_item: "li", table_row: "tr", table_header_row: "th", table_cell: "td", table_header: "td", blockquote: "q", code_block: "code" } as Record<string, string>)[n.type.name] ?? n.type.name}(${n.children.map(of).join(" ")})`; return doc.children.map(of).join(" "); };
/** Each table has its header row and no other. */
const strict = (doc: PmNode) => { let ok = true; doc.descendants((n) => { if (!n.type.contentMatch.matchFragment(n.content)?.validEnd) ok = false; return !n.isTextblock; }); return ok; };
interface Edit { kind: string; name: string; moved?: string[]; go(p: Page, who: string): void }
interface Did { facts: Fact[]; typed: Typed[]; added: string[]; gone: string[]; group: number; changed: boolean; docs: [PmNode, PmNode]; moved: readonly string[] }

function editsOf(doc: PmNode): Edit[] {
  const out: Edit[] = [], blocks: { n: PmNode; pos: number }[] = [], word = (pos: number) => { const $p = doc.resolve(pos); return `${$p.parent.textBetween(0, $p.parentOffset)}|${$p.parent.textBetween($p.parentOffset, $p.parent.content.size)}`; };
  doc.descendants((n, pos) => { if (isPad(n)) return false; if (n.isTextblock) blocks.push({ n, pos }); return !n.isTextblock; });
  const put = (p: Page, a: number, b = a) => p.view.dispatch(p.view.state.tr.setSelection(TextSelection.create(p.doc, a, b)));
  const add = (kind: string, name: string, go: Edit["go"], moved?: string[]) => out.push({ kind, name: `${kind} ${name}`, go, moved });
  const key = (p: Page, name: string, keyCode: number, held = {}) => { p.view.focus(); press(p.view, name, { keyCode, ...held } as never); };
  for (const { n, pos } of blocks) {
    for (let i = 0; i <= n.content.size; i++) {
      const at = pos + 1 + i;
      add("type", word(at), (p, who) => { put(p, at); typeText(p.view, who); });
      add("enter", word(at), (p) => { put(p, at); key(p, "Enter", 13); });
      // A table and a quote in the middle of a line, as a cut and a paste elsewhere bring them.
      if (word(at) === "k|l" || word(at) === "a|bc") add("paste table", word(at), (p, who) => { put(p, at); const { nodes, text: t } = { nodes: p.view.state.schema.nodes, text: (s: string) => p.view.state.schema.text(s) }, line = (s: string) => nodes.paragraph!.create(null, s ? t(s) : null); p.view.dispatch(p.view.state.tr.replaceSelection(new Slice(Fragment.from([nodes.table!.create(null, [nodes.table_header_row!.create(null, nodes.table_header!.create(null, line(""))), nodes.table_row!.create(null, nodes.table_cell!.create(null, line(who)))]), nodes.blockquote!.create(null, line(who.toLowerCase()))]), 0, 2)).setMeta("paste", true)); });
      add("paste", word(at), (p, who) => { put(p, at); const { nodes, text: t } = { nodes: p.view.state.schema.nodes, text: (s: string) => p.view.state.schema.text(s) }; p.view.dispatch(p.view.state.tr.replaceSelection(new Slice(Fragment.from([nodes.paragraph!.create(null, t(who)), nodes.paragraph!.create(null, t(who.toLowerCase()))]), 1, 1)).setMeta("paste", true)); });
      if (i < n.content.size) add("delete", `${word(at)} 1`, (p) => p.view.dispatch(p.view.state.tr.delete(at, at + 1)));
    }
    add("join", word(pos + 1), (p) => { put(p, pos + 1); key(p, "Backspace", 8); });
    add("bold", word(pos + 1), (p) => p.view.dispatch(p.view.state.tr.addMark(pos + 1, pos + 1 + n.content.size, p.view.state.schema.marks.strong!.create())));
  }
  blocks.slice(1).forEach((b, i) => { const a = blocks[i]!;
    add("over", `${a.n.textContent}-${b.n.textContent} inner`, (p) => { put(p, a.pos + a.n.content.size, b.pos + 2); p.view.dispatch(p.view.state.tr.deleteSelection()); });
    add("over", `${a.n.textContent}-${b.n.textContent} whole`, (p) => { put(p, a.pos + 1, b.pos + 1 + b.n.content.size); p.view.dispatch(p.view.state.tr.deleteSelection()); });
  });
  const gaps: { at: number; type: string; from: number; to: number; i: number }[] = [], parts: { n: PmNode; from: number; to: number; i: number; home: number }[] = [];
  const rows = (node: PmNode, start: number) => {
    let at = start; const type = node.type.name; gaps.push({ at, type, from: start, to: start + node.content.size, i: 0 });
    node.forEach((c, d, i) => { parts.push({ n: c, from: start + d, to: start + d + c.nodeSize, i, home: start }); at = start + d + c.nodeSize; gaps.push({ at, type, from: start, to: start + node.content.size, i: i + 1 }); });
  };
  rows(doc, 0); { const core = doc.children.flatMap((n, i) => (isPad(n) ? [] : [i])), [a, b] = [core[0]!, core.at(-1)!]; parts.splice(0, parts.length, ...parts.filter(({ n }) => !isPad(n))); gaps.splice(0, gaps.length, ...gaps.filter(({ i }) => i === 0 || i === doc.childCount || (i >= a && i <= b + 1))); } doc.descendants((n, pos) => { if (isPad(n)) return false; if (n.type.name === "bullet_list") rows(n, pos + 1); return !n.isTextblock; });
  // As the editor itself moves a block: with the keys, and with the mouse into another list or out of it.
  const key2 = (n: PmNode, pos: number, name: string, dir: -1 | 1) => add("step", `${n.textContent} ${name}`, (p) => { put(p, pos + 1); const tr = moveSelectedOutline(p.view.state, dir); if (tr) p.view.dispatch(tr); }, [n.attrs.blockId as string]);
  for (const { n, pos } of blocks) if (!doc.resolve(pos).parent.type.name.startsWith("table")) { key2(n, pos, "up", -1); key2(n, pos, "down", 1); }
  for (const { n, from, to } of parts) if (n.type.name === "list_item") for (const gap of gaps) {
    if (gap.at >= from && gap.at <= to) continue; const out = gap.type === "doc", into = doc.resolve(gap.at).parent; if (!out && into === doc.resolve(from).parent) continue;
    add("drag", `${n.textContent} to ${out ? "" : `${into.textContent}/`}${gap.i}`, (p) => { const { tr, schema } = p.view.state; if (moveOutlineRange(tr, from, to, gap.at, out ? { wrapper: schema.nodes.bullet_list!.create() } : {})) p.view.dispatch(tr); }, [n.attrs.blockId as string]);
  }
  for (const { n, from, to, i, home } of parts) {
    add("cut block", n.textContent, (p) => p.view.dispatch(p.view.state.tr.delete(from, to)));
    for (const gap of gaps) { if ((gap.at >= from && gap.at <= to) || gap.type !== doc.resolve(from).parent.type.name) continue; const same = gap.from === home; if ((same && (gap.i === i || gap.i === i + 1)) || !new MoveStep(from, to, gap.at).apply(doc).doc) continue; add("move", `${n.textContent} to ${same ? "" : `${doc.resolve(gap.at).parent.textContent}/`}${gap.i}`, (p) => p.view.dispatch(asEditor(p.view.state, new MoveStep(from, to, gap.at))), [n.attrs.blockId as string]); }
  }
  const command = (at: number, to: number, make: (p: Page) => (state: never, dispatch: never) => boolean) => (p: Page) => { put(p, at, to); make(p)(p.view.state as never, p.view.dispatch as never); };
  const inside = (pos: number, type: string) => { const $p = doc.resolve(pos); return Array.from({ length: $p.depth }, (_, i) => $p.node(i + 1).type.name).includes(type); }, top = blocks.filter(({ pos }) => doc.resolve(pos).depth === 0), items = blocks.filter(({ pos }) => doc.resolve(pos).parent.type.name === "list_item");
  for (const { n, pos } of items) {
    add("indent", n.textContent, (p) => { put(p, pos + 1); key(p, "Tab", 9); });
    add("outdent", n.textContent, (p) => { put(p, pos + 1); key(p, "Tab", 9, { shiftKey: true }); });
    add("lift", n.textContent, command(pos + 1, pos + 1, (p) => liftListItem(p.view.state.schema.nodes.list_item!) as never));
  }
  if (items.length > 1) add("lift", `${items[0]!.n.textContent} ${items[1]!.n.textContent}`, command(items[0]!.pos + 1, items[1]!.pos + 1, (p) => liftListItem(p.view.state.schema.nodes.list_item!) as never));
  for (const [a, b] of [...top.map((one) => [one, one] as const), ...top.slice(1).map((one, i) => [top[i]!, one] as const)]) {
    const [at, to, name] = [a.pos + 1, b.pos + 1, a === b ? a.n.textContent : `${a.n.textContent} ${b.n.textContent}`];
    add("wrap", `${name} quote`, command(at, to, (p) => wrapIn(p.view.state.schema.nodes.blockquote!) as never));
    add("wrap", `${name} list`, command(at, to, (p) => wrapInList(p.view.state.schema.nodes.bullet_list!) as never));
    add("type of", `${name} heading`, command(at, to, (p) => setBlockType(p.view.state.schema.nodes.heading!) as never));
  }
  if (top.length) add("type of", `${top[0]!.n.textContent} code`, command(top[0]!.pos + 1, top[0]!.pos + 1, (p) => setBlockType(p.view.state.schema.nodes.code_block!) as never));
  const lists: { n: PmNode; pos: number }[] = []; doc.descendants((n, pos) => { if (isPad(n)) return false; if (n.type.name === "bullet_list") lists.push({ n, pos }); return !n.isTextblock; });
  // The list of an ask is a bullet list, and the editor makes no other of it.
  for (const { n, pos } of lists) if (doc.resolve(pos).parent.type.name !== "ask") add("type of", `${n.textContent} ordered`, (p) => { const tr = p.view.state.tr.setNodeMarkup(pos, p.view.state.schema.nodes.ordered_list!, { blockId: n.attrs.blockId, spread: n.attrs.spread }); n.forEach((item, offset, i) => { tr.setNodeMarkup(pos + 1 + offset, undefined, { ...item.attrs, listType: "ordered", label: `${i + 1}.` }); }); p.view.dispatch(tr); });
  const cells = blocks.filter(({ pos }) => inside(pos, "table"));
  if (cells.length) for (const [cell, item, name] of [[cells[0]!, "delete-row", "header"], [cells[1]!, "delete-row", cells[1]!.n.textContent], [cells[1]!, "add-column-right", cells[1]!.n.textContent], [cells[0]!, "add-column-left", "header"], [cells[1]!, "delete-column", cells[1]!.n.textContent], [cells[1]!, "add-row-above", cells[1]!.n.textContent], [cells[1]!, "add-row-below", cells[1]!.n.textContent]] as const) add("table", `${item} ${name}`, (p) => { put(p, cell.pos + 1); const tr = tableItemTransaction({ get: () => p.view.state.schema } as never, p.view.state, item); if (tr) p.view.dispatch(tr); });
  if (doc.textContent.includes("op") === false) for (const [i, cell] of cells.entries()) for (const item of ["delete-row", "delete-column", "add-column-right", "add-row-below"] as const) add("grid", `${item} ${cell.n.textContent || i}`, (p) => { put(p, cell.pos + 1); const tr = tableItemTransaction({ get: () => p.view.state.schema } as never, p.view.state, item); if (tr) p.view.dispatch(tr); });
  for (const { n, pos } of top) if (n.type.name === "heading") add("level", n.textContent, (p) => p.view.dispatch(p.view.state.tr.setNodeMarkup(pos, undefined, { ...n.attrs, level: 3 })));
  if (cells.length) { const at = doc.resolve(cells[0]!.pos).before(); add("table", "align header", (p) => p.view.dispatch(p.view.state.tr.setNodeAttribute(at, "alignment", "right"))); }
  return out;
}
/** What stands in the new text and not in the one before, though the gesture did not put it in: a letter, a mark, the type or the settings of a block. And what went, though the gesture did not take it. Asked of the texts alone. */
function unasked(from: PmNode, to: PmNode, before: PmNode, now: PmNode): string[] {
  const [a, b, s, n] = [from, to, before, now].map(look) as [ReturnType<typeof look>, ReturnType<typeof look>, ReturnType<typeof look>, ReturnType<typeof look>], out: string[] = [];
  for (const c of n.letters.keys()) if (!s.letters.has(c) && !(b.letters.has(c) && !a.letters.has(c))) out.push(`letter back ${c}`); for (const c of s.letters.keys()) if (!n.letters.has(c) && !(a.letters.has(c) && !b.letters.has(c)) && a.letters.has(c)) out.push(`letter gone ${c}`);
  for (const [c, x] of n.letters) { const w = s.letters.get(c), p = a.letters.get(c), q = b.letters.get(c); if (!w || !p || !q) continue; for (const m of new Set([...x.marks, ...w.marks])) if (x.marks.has(m) !== w.marks.has(m) && p.marks.has(m) === q.marks.has(m)) out.push(`mark ${x.marks.has(m) ? "back" : "gone"} ${c}`); if (x.chain.at(-1) !== w.chain.at(-1) && p.chain.at(-1) === q.chain.at(-1)) out.push(`line type ${w.chain.at(-1)} to ${x.chain.at(-1)}`); const list = (v: { chain: string[] }) => v.chain.filter((y) => y.endsWith("_list")).at(-1); if (x.chain.length === w.chain.length && list(x) !== list(w) && list(p) === list(q)) out.push(`list type ${list(w)} to ${list(x)}`); }
  for (const [id, x] of n.blocks) { const w = s.blocks.get(id), p = a.blocks.get(id), q = b.blocks.get(id); if (w && p && q && w.type === x.type && w.attrs !== x.attrs && p.attrs === q.attrs) out.push(`settings ${w.attrs} to ${x.attrs}`); if (!w && p && q) out.push(`block back ${x.type}`); }
  return [...new Set(out)];
}
/** What two texts have to have in common after an undo: all but the names of blocks. */
const bare = (doc: PmNode) => JSON.stringify(doc.toJSON(), (key, value) => (["blockId", "id", "label", "by"].includes(key) ? undefined : value));

test("pairs", async () => {
  const H = await createHeadlessProof({ blockSchema: serverBlockSchema }), env = process.env, PAGES = env.TRIPLES ? 3 : 2, off = env.STOCK ? STOCK : new Set(JSON.parse(env.OFF ?? "[]") as Rule[]), Kind = env.STOCK ? StockPage : Page;
  let start = H.parseMarkdown(START) as PmNode; const { schema } = start.type; relaxTableContentCheck(schema);
  { const tr = new Transform(start); start.descendants((n, pos) => { if (n.type.spec.attrs && "blockId" in n.type.spec.attrs) tr.setNodeAttribute(pos, "blockId", `${n.type.name}-${n.textContent}`); return !n.isTextblock; }); start = tr.doc; } { const chars = new Chars(); start = padded(start, chars, Number(env.PADS ?? 0)); }
  const empty = schema.node("doc", null, [schema.nodes.paragraph!.create()]);
  await withDomWindow(async (window) => {
    const handles: ProofEditorHandle[] = [];
    for (let i = 0; i < PAGES; i++) { const d = createProofDoc(); d.clientID = 10 + i; prosemirrorToYXmlFragment(empty, d.getXmlFragment("prosemirror")); handles.push(await createProofEditor(window.document.body.appendChild(window.document.createElement("div")) as never, { access: "edit", blockSchema: serverBlockSchema, heatMapMode: "hidden", onMarkClick: () => {}, onMarkHover: () => {}, user: { color: "#0369a1", name: `u${i}` }, ydoc: d } as never)); }
    await new Promise((f) => setTimeout(f, 5));
    // Milkdown's list order plugin takes places inside a list for places in the document. Dispatch leaves it out since f8b7841f.
    for (const { view } of handles) view.updateState(view.state.reconfigure({ plugins: view.state.plugins.filter((plugin) => !(plugin as never as { key: string }).key.startsWith("MILKDOWN_KEEP_LIST_ORDER")) }));
    const faults: string[] = []; let ids = 0; const options = { off, compared: (_: unknown, __: number, x: Parameters<typeof gridFault>) => { const fault = gridFault(...x); if (fault) faults.push(fault); }, blockId: () => `new${ids++}`, ...(env.TRACE || env.ASKED ? { trace: (line: string) => { if (env.TRACE || line.startsWith("question")) console.log("  ", line); } } : {}) };
    const counts: Record<string, number> = {}, first = new Map<string, string>(), ways = new Map<string, number>(), note = (fault: string, acts: Edit[], detail: string) => {
      counts[fault] = (counts[fault] ?? 0) + 1; const way = `${fault}: ${acts.map(({ kind }) => kind).join(" + ")}`; ways.set(way, (ways.get(way) ?? 0) + 1); if (!first.has(way)) first.set(way, `${acts.map(({ name }) => name).join("  +  ")} : ${detail}`); if (env.ALL) console.log(way, "::", acts.map(({ name }) => name).join("  +  "), "::", detail);
    };
    const perform = (p: Page, edit: Edit, who: string): Did => {
      const before = look(p.doc), old = p.doc, was = new Set(text(old)), typed: Typed[] = []; if (edit.kind !== "undo") p.begin(edit.kind); edit.go(p, who);
      const now = look(p.doc), added = now.order.filter((c) => !was.has(c)), gone = [...was].filter((c) => !now.letters.has(c));
      const c = added[0]; if (c !== undefined) { const x = now.letters.get(c)!, line = now.order.filter((y) => now.letters.get(y)!.block === x.block), i = line.indexOf(c); typed.push({ ch: c, left: line.slice(0, i).reverse().filter((y) => was.has(y)), right: edit.kind === "paste" ? [] : line.slice(i + 1).filter((y) => was.has(y)), known: was, blocks: new Set(before.blocks.keys()), block: before.blocks.has(x.name) ? x.name : null }); if (edit.kind === "paste" && !typed[0]!.left.length) typed.pop(); }
      return { facts: p.doc.eq(old) ? [] : factsOf(before, now, edit.moved, edit.kind === "undo"), typed, added, gone, group: p.group, changed: !p.doc.eq(old), docs: [old, p.doc], moved: edit.moved ?? [] };
    };
    if (env.KEYS) console.log("KEYS", (handles[0]!.view.state.plugins as never as { key: string }[]).map((p) => p.key).filter((k) => !k.startsWith("plugin$")).join(" "));
    const all = editsOf(start); let pairs = 0, steps = 0, merged = 0;
    const turn = async () => { await null; await null; }; // A plugin of the tables mends in a microtask.
    /** With `UNDO`, the first page has made an edit that stands everywhere, and now takes it back while the second page makes another. */
    const undone = (first: Edit): Edit => ({ kind: "undo", name: `undo of ${first.name}`, moved: first.moved, go: (p) => { p.back(p.done, p.undone); } });
    const run = async (acts: Edit[], stands?: Edit) => {
      const born = new Map<string, string>(), server = new Server(start), pages = acts.map((_, i) => new Kind(`${i}`, handles[i]!.view, start, options)), bad = (fault: string, detail = "") => note(fault, acts, `${detail}${detail ? " : " : ""}${draw(server.doc)}`);
      const check = (p: Page) => { if (!sound(p.doc)) bad("page unsound"); };
      const send = async (i: number, judge?: Did) => {
        const p = pages[i]!; /* With `MERGE` the page sends what it has on its old text, and the server puts it on the newest one. */ if (!env.MERGE) { p.receive(server.since(p.version)); await turn(); check(p); }
        faults.length = 0; const batch = p.batch(), before = server.doc, was = look(before); let doc = before, verdicts: Verdict[] = [], commits = batch ? server.offer(batch.version, JSON.parse(JSON.stringify(batch.steps))) : [];
        if (!commits) { ({ commits, verdicts } = server.merge(JSON.parse(JSON.stringify(batch!.waiting)), options.blockId)); merged++; }
        for (const commit of commits) { doc = Step.fromJSON(schema, commit.step as never).apply(doc).doc!; steps++; if (!sound(doc)) bad("server unsound"); }
        for (const q of env.MERGE ? [p] : pages) { q.receive(server.since(q.version), undefined, q === p ? verdicts : []); await turn(); check(q); }
        if (faults.length) bad("grid", faults[0]!);
        const slid = columnFault(before, server.doc); if (judge?.changed) { const done = harm(...([judge.docs[0], judge.docs[1], before, server.doc].map((doc) => doc.toJSON()) as Parameters<typeof harm>)); if (done.length) note("harm", acts, done.join("; ")); } if (slid && judge && !columnFault(judge.docs[0], judge.docs[1])) bad("columns", `${slid} : ${draw(before)} =>`);
        if (judge) {
          const back = unasked(judge.docs[0], judge.docs[1], before, server.doc).filter((what) => !what.startsWith("block")); if (back.length && !p.told.some((x) => x.group === judge.group)) bad("unasked", back.join());
          const side = sideEffect(look(judge.docs[0]), look(judge.docs[1]), judge.moved, was, look(server.doc), false, born); beginLines(born, was, look(server.doc), acts[i]!.kind); if (side) { if (p.told.some((x) => x.group === judge.group)) note("(side effect, told)", acts, side); else bad("side effect", side); }
          const now = look(server.doc);
          for (const x of judge.typed) { const v = placeOf(now, x, was); if (v === "wrong") { if (p.told.some((one) => one.group === judge.group && one.why === "grid")) note("(another place, told)", acts, draw(server.doc)); else bad("wrong place", x.ch); } else if (v === "free") note("(free place)", acts, draw(server.doc)); }
          const m = missing(judge.facts, was, now), told = p.told.find((x) => x.group === judge.group && x.why !== "elsewhere"); for (const x of p.told) if (x.why === "elsewhere" && (!now.letters.get(x.words![0]!)?.path.includes(x.block!) || [...x.words!].some((c) => !now.letters.has(c)))) bad("told a wrong place", `${x.words} ${x.block}`); if (m && !told) bad(m.startsWith("unclear") ? "(unclear)" : "untold", m); else if (m) note("(told)", acts, `${told!.why}: ${m} : ${draw(server.doc)}`); else if (told && !side) note(told.why === "others" ? "(not done, told)" : "(told though it stands)", acts, `${told.why} ${told.about ?? ""} : ${draw(server.doc)}`);
        }
        return commits.length;
      };
      const settle = async () => { for (let n = 0, more = 1; n < 6 && more; n++) { more = 0; for (let i = 0; i < pages.length; i++) more += await send(i); if (n === 5 && more) bad("no end of repairs"); } for (const p of pages) if (!p.doc.eq(server.doc) && JSON.stringify(p.doc) !== JSON.stringify(server.doc)) bad("differs", draw(p.doc)); };
      const letters = (stage: string, gone: Set<string>, want: Set<string>) => {
        const now = text(server.doc); for (const c of want) { const n = now.split(c).length - 1; if (n > 1) bad(`doubled${stage}`, c); if (!n && !gone.has(c)) bad(pages.some((p) => p.told.some((x) => x.words?.includes(c) && x.why !== "elsewhere")) ? `shown${stage}` : `lost${stage}`, c); }
        const end = look(server.doc); if (end.twice.length) bad(`same id twice${stage}`, end.twice.join()); if (end.without) bad(`no id${stage}`); if (!strict(server.doc)) bad(`not strict${stage}`); else if (oddTables(server.doc)) bad(`odd table${stage}`);
        for (const p of pages) for (const e of p.broke.splice(0)) bad("rule broke", e.split("\n").slice(0, 3).join(" "));
      };
      if (stands) { perform(pages[0]!, stands, "X"); await turn(); await settle(); }
      // With `LATER` the second page changes the text after the edit of the first one stands, and then the first one takes its edit back: what the second one did has to stand, or the first one is told.
      if (stands && env.LATER) {
        const [p, q] = pages as [Page, Page], his = perform(q, acts[1]!, "Z"); pairs++; await turn(); if (!his.changed) return; await send(1, his); await settle(); const mid = server.doc, was = look(mid), before = p.told.length;
        perform(p, acts[0]!, "Y"); await turn(); check(p); await send(0); await settle(); const now = look(server.doc), lost = missing(his.facts, was, now), gone = his.added.filter((c) => now.letters.has(c) === false), slid = columnFault(mid, server.doc), told = p.told.length > before;
        if (lost || gone.length) { if (told) note("(undo over others, told)", acts, lost ?? gone.join()); else bad("undo over others", `${lost ?? ""} ${gone.join()} : ${draw(mid)} =>`); } else if (told) note("(undo told)", acts, `${p.told.at(-1)!.why} ${p.told.at(-1)!.about ?? ""} : ${draw(mid)} => ${draw(server.doc)}`); if (slid) bad("columns after undo", `${slid} : ${draw(mid)} =>`);
        for (const c of text(mid)) if (text(server.doc).split(c).length > 2) bad("doubled after undo", c); return;
      }
      const base = text(server.doc), did = pages.map((p, i) => perform(p, acts[i]!, stands ? "YZ"[i]! : "XYZ"[i]!)); pairs++; await turn();
      const turns = pages.map((_, i) => i); if (stands) turns.reverse(); for (const i of turns) await send(i, did[i]); await settle();
      const want = new Set([...base, ...did.flatMap((d) => d.added)]); letters("", new Set(did.flatMap((d) => d.gone)), want); if (stands) return;
      if (pages.some((p) => [...p.done, ...p.undone].flat().some((edit) => edit.repair))) bad("repair in an undo");
      if (env.NOUNDO) return;
      // Each page takes its edit back, the last one first. In the end the text is the first one again.
      for (let i = pages.length - 1; i >= 0; i--) {
        if (!did[i]!.changed) continue; const p = pages[i]!; if (env.TRACE) console.log("UNDO of page", i); p.back(p.done, p.undone); await turn(); check(p); if (env.TRACE) for (const e of p.edits) console.log("  waits", e.kind, e.auto ? "auto" : "", e.repair ? "repair" : "", JSON.stringify(e.done.map((d) => d.step)).slice(0, 330)); await send(i); await settle();
        const rest = did.slice(0, i); letters(" after undo", new Set([...rest.flatMap((d) => d.gone), ...did.slice(i).flatMap((d) => d.added)]), want);
        const now = new Set(text(server.doc)); for (const c of did[i]!.added) if (now.has(c)) bad("undo leaves a letter", c);
      }
      if (bare(server.doc) !== bare(start)) note("(undo of all is not the start)", acts, draw(server.doc));
    };
    const only = env.ONLY ? (JSON.parse(env.ONLY) as string[]) : null, began = Date.now(), [part, parts] = (env.PART ?? "0/1").split("/").map(Number) as [number, number];
    const guarded = async (acts: Edit[], stands?: Edit) => { story.of = `pairs ${env.DOC ?? "first"}${stands ? ` after ${stands.name}` : ""}: ${acts.map(({ name }) => name).join(" + ")}`; try { await run(acts, stands); } catch (error) { note("broke", acts, String((error as Error).stack).split("\n").slice(0, 4).join(" ").slice(0, 500)); } };
    if (env.LIST) { for (const x of all) { const p = new Page("0", handles[0]!.view, start, options), d = perform(p, x, "X"); if (env.STEPS) for (const e of p.edits) console.log("   ", e.auto ? "auto" : "", JSON.stringify(e.done[0]!.step)); console.log(x.name, "=>", d.changed ? draw(p.doc) : "nothing"); if (!hasLetters(p.edits.map(({ op }) => op)) && strays(p.edits.map(({ op }) => op), p.edits.some(({ still }) => still), p.side.text, p.text)) console.log("STRAYS ALONE", x.name); } return; }
    if (only) { const acts = only.map((name) => all.find((x) => x.name === name)!); console.log(acts.map((x) => x.name)); await guarded(acts); }
    else if (env.TRIPLES) { const few = all.filter((x, i) => i % Number(env.EVERY ?? 7) === 0); for (const [i, a] of few.entries()) if (i % parts === part) for (const b of few) for (const c of few) await guarded([a, b, c]); }
    else if (env.UNDO) for (const [i, a] of all.entries()) {
      if (i % parts !== part || (env.FIRST && a.name !== env.FIRST) || !new RegExp(env.A ?? "").test(a.name)) continue; const p = new Page("0", handles[0]!.view, start, options); perform(p, a, "X"); await turn(); if (p.doc.eq(start)) continue;
      const then = editsOf(p.doc); for (const [j, b] of then.entries()) if ((j + i) % Number(env.EVERY ?? 1) === 0 && (!env.SECOND || b.name === env.SECOND) && new RegExp(env.B ?? "").test(b.name)) await guarded([undone(a), b], a);
    }
    // `A` and `B` are patterns for the names of the first and the second edit.
    else for (const [i, a] of all.entries()) if (i % parts === part && new RegExp(env.A ?? "").test(a.name)) for (const [j, b] of all.entries()) if ((j + i) % Number(env.EVERY ?? 1) === 0 && new RegExp(env.B ?? "").test(b.name)) await guarded([a, b]);
    comparedWindows(); console.log(JSON.stringify({ edits: all.length, cases: pairs, steps, merged, seconds: (Date.now() - began) / 1000, counts })); for (const [way, n] of [...ways].sort((x, y) => y[1] - x[1])) console.log(n, way, "::", first.get(way));
    for (const handle of handles) await handle.destroy();
  });
}, 30_000_000);
