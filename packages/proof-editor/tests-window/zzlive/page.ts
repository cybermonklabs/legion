import { Fragment, type Mark, Node, type Node as PmNode, type Schema, Slice } from "@milkdown/kit/prose/model";
import { EditorState, Plugin, PluginKey, Selection, TextSelection, type Transaction } from "@milkdown/kit/prose/state";
import { ReplaceAroundStep, ReplaceStep, Step } from "@milkdown/kit/prose/transform";
import { Decoration, DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { yCursorPluginKey, ySyncPluginKey, yUndoPluginKey } from "y-prosemirror";
import { carry, type Carried, type Done, finer, inOrder, mend, MoveStep, namesFor, type Op, opOf, placeIn, type Rescued, type Rule, runs, sameWords, Text, type Tools, unrun, type Why } from "./carry";
import { differs, harms, movedBy } from "./question";
import type { Verdict } from "./server";
import { byNames, follows, gridsBack, madeSame, named, nearOf, rebuilt, saveLetters, tookSame, turned, unchanged } from "./own";
import { carryAll, type Commit, derived, type Edit, editOf, FORM, readEdits, Side, type Waiting, type Way, type Wire, wordsIn } from "./side";

/** An edit that did not take effect, or only in part, or whose words found no place: what the page shows to its writer. */
export interface Told { key: string; group: number; kind: string; why: Why | "elsewhere" | "refused"; words?: string; /** The paragraph that holds the words, where `why` is `elsewhere`. */ block?: string | null; /** What the question at the end found. */ about?: string; sentence: string }
/** What a page that closes keeps, as plain JSON. */
export interface Saved extends Waiting { told: Told[]; group: number; /** For each edit, how its writer made it: the steps, and the text that they were made on where it is not the one that the edit before gave. */ on: { doc?: unknown; names?: number[]; steps: { step: unknown; put: number[] }[] }[] }
export type { Verdict };
export interface Options { version?: number; off?: ReadonlySet<Rule>; trace?: (line: string) => void; blockId?: () => string; /** For tests: how each gesture came into the text, and what the comparison found. `structure` is false where it changed letters alone. */ compared?: (page: string | number, group: number, asked: Parameters<typeof differs>, about: string | null) => void; answered?: (page: string | number, group: number, structure: boolean, way: Way | undefined, about: string | null) => void }

export const peersKey = new PluginKey<Map<number, number>>("peers");
const keyOf = (plugin: unknown) => (plugin as { key: string }).key;
const yjs = [ySyncPluginKey, yUndoPluginKey, yCursorPluginKey].map(keyOf);
const MERGE = "zzlive-merge";
const SENTENCES: Record<Why, string> = {
  gone: "what it changed is no longer in the text",
  between: "somebody else changed the same place",
  changed: "somebody else has changed the same thing since",
  "no place": "its place cannot take it any more",
  others: "by now it would also change what you did not mean to change",
  grid: "somebody else has changed this table since",
  otherwise: "somebody else changed the same place at the same time",
};

/** What the question at the end says of one part of a gesture. */
interface Answer { own: readonly Edit[]; about: string | null; /** The gesture changed the newest text. */ did: boolean }
/** A change that does not come from the writer's hands: what the server put in order, or an undo. `keep` takes it over in the page. */
interface Change { from: Text; to: Text; keep(): void; /** The server has put it in order, so the page shows it, whatever a plugin says. */ ordered: boolean }

/**
 * The steps that the editor gets for a step. Plugins and ProseMirror's own view carry their marks through a step's position map and expect one that only replaces:
 * through the map of a move they lose their places or throw. So the editor sees the block come in at its new place and go out at the old one.
 */
function shown(step: Step, doc: PmNode): Step[] {
  if (!(step instanceof MoveStep)) return [step];
  const { from, to, target } = step, by = target <= from ? to - from : 0;
  return [new ReplaceStep(target, target, doc.slice(from, to)), new ReplaceStep(from + by, to + by, Slice.empty)];
}
/** One step that turns a text into another by what differs. */
function difference(doc: PmNode, to: PmNode): Step | null {
  const start = doc.content.findDiffStart(to.content), end = doc.content.findDiffEnd(to.content); if (start === null || !end) return null;
  const more = Math.max(0, start - Math.min(end.a, end.b)), step = new ReplaceStep(start, end.a + more, to.slice(start, end.b + more));
  let same = false; try { same = step.apply(doc).doc?.eq(to) === true; } catch { /* The two places can be at different depths. */ }
  return same ? step : new ReplaceStep(0, doc.content.size, to.slice(0, to.content.size));
}

/** Says of a gesture that takes blocks along whether all letters kept their order. */
const markStill = (edits: Edit[], from: Text, to: Text): void => { const still = edits.some(({ op }) => op.do === "around" || (op.do === "replace" && op.again !== undefined)) && inOrder(from, to); for (const edit of edits) if (still) edit.still = true; else delete edit.still; };
/** The edits of a gesture, parted where something of others came in between: what changed there is not its own. */
function runsOf(edits: readonly Edit[]): Edit[][] {
  const out: Edit[][] = []; for (const edit of edits) { const last = out.at(-1)?.at(-1); if (last && follows(last.on!.to, edit.on!.from)) out.at(-1)!.push(edit); else out.push([edit]); } return out;
}
/** The way back of a gesture, step by step. What one step takes out and a later one puts in again is the same block there too: where somebody else deleted it since, it stays away. */
function backOf(event: readonly Edit[]): { edit: Edit; op: Op }[] {
  const all = [...event].reverse().flatMap((edit) => [...edit.done].reverse().map((one) => ({ edit, op: one.back })));
  return all.map(({ edit, op }, i) => {
    if (op.do !== "replace") return { edit, op };
    const names = (part: typeof all, of: "took" | "made") => new Set(part.flatMap(({ op }) => (op.do === "replace" ? op[of] : []))), before = names(all.slice(0, i), "took"), after = names(all.slice(i + 1), "made"), again = op.made.filter((id) => before.has(id) && !op.took.includes(id)), stays = op.took.some((id) => after.has(id)) && op.letters.every((id) => after.has(id));
    return { edit, op: { ...op, ...(again.length ? { again } : {}), ...(stays ? { stays } : {}) } };
  });
}
/** Each editor has a schema of its own, so a text of another one is made again in it. */
const inSchema = (doc: PmNode, schema: Schema): PmNode => (doc.type.schema === schema ? doc : Node.fromJSON(schema, doc.toJSON()));

/** One open page: its editor, the server's text as it knows it, and its edits that wait. */
export class Page {
  side: Side; text: Text; edits: Edit[] = []; told: Told[] = []; done: Edit[][] = []; undone: Edit[][] = [];
  kind = ""; group = 0; merging = false; mending = false; private starting = false; rescued = 0; repaired = 0; /** How often the editor did not take the server's text as a transaction, and how often the steps did not give it. */ anew = 0; byDifference = 0; broke: string[] = [];
  private event: Edit[] = []; private taken: { node: PmNode; ids: number[]; edit: Edit }[] = []; protected made = 0; private last: { edit: Edit; before: Text; after: Edit[] } | null = null; private going: Edit[] = []; private begun: Text | null = null;
  /** `doc` is the server's text at `options.version`. */
  constructor(readonly id: string | number, readonly view: EditorView, doc: PmNode, readonly options: Options = {}) {
    doc = inSchema(doc, view.state.schema); this.side = Side.open(doc, options.version ?? 0); this.text = this.side.text;
    const plugins = view.state.plugins.filter((plugin) => !yjs.includes(keyOf(plugin)) && !/^(history|peers)\$/.test(keyOf(plugin)));
    view.setProps({ dispatchTransaction: (tr) => this.dispatch(tr) });
    this.merging = true; view.updateState(EditorState.create({ doc, plugins: [...plugins, this.peers()] })); this.merging = false;
  }
  get doc(): PmNode { return this.view.state.doc; }
  get version(): number { return this.side.version; }
  protected off(rule: Rule): boolean { return this.options.off?.has(rule) === true; }
  protected tools(): Tools { return this.side.tools({ off: this.options.off, trace: this.options.trace, blockId: this.options.blockId, broke: (error) => { this.broke.push(String((error as Error).stack)); } }); }

  /** The carets of the others. The plugin also holds back what a plugin adds to a merge on a page that has no edit of its own in it. */
  private peers(): Plugin {
    return new Plugin<Map<number, number>>({
      key: peersKey,
      state: {
        init: () => new Map(),
        apply: (tr, carets) => {
          const set = tr.getMeta(peersKey) as Map<number, number> | undefined; if (set) return set;
          if (!tr.docChanged || !carets.size) return carets;
          const texts = tr.getMeta(MERGE) as { from: Text; to: Text } | undefined;
          return new Map([...carets].map(([who, pos]) => [who, texts ? placeIn(pos, texts.from, texts.to) : tr.mapping.map(pos, -1)]));
        },
      },
      filterTransaction: (tr) => !((this.merging || this.mending) && tr.docChanged && !tr.getMeta(MERGE) && !this.repairs()),
      props: { decorations: (state) => DecorationSet.create(state.doc, [...peersKey.getState(state)!].map(([who, pos]) => Decoration.widget(pos, () => { const mark = window.document.createElement("span"); mark.className = `peer peer-${who}`; return mark; }, { side: 10, key: `peer-${who}` }))) },
    });
  }
  /** After a merge, only a page whose own edits stand on the new text mends it: what comes from the server was mended by its writer. */
  private repairs(): boolean { return this.edits.length > 0 || this.off("repair"); }

  /** A new gesture of the writer. */
  begin(kind: string): void { this.begun = this.text; this.kind = kind; this.group++; this.event = []; this.done.push(this.event); this.last = null; this.taken = []; }

  dispatch(tr: Transaction): void { this.show(tr); }
  /**
   * The only place where the text of the page and the text of the editor change, and they change together or not at all.
   * A writer's edit or an undo that a plugin refuses, or throws on, changes nothing. What the server put in order has to stand: if the editor does not take it as a change, it starts anew on that text.
   */
  private show(tr: Transaction, change?: Change): boolean {
    if (!change && this.merging && tr.docChanged && !this.repairs()) return false;
    // While the editor starts anew, a plugin can change the text as it makes its view. An error then must not stop the other plugins from making theirs.
    const failed = (error: unknown, state?: EditorState): boolean => { if (this.starting) return state !== undefined; if (!ordered) throw error; return this.startAnew(state ?? tr); };
    const ordered = change?.ordered === true, take = () => { this.text = new Text(tr.doc, change!.to.ids); change!.keep(); }; if (ordered) take();
    // A plugin that mends the text after a merge can do so a moment later, in a transaction that itself changes nothing.
    this.mending = !tr.docChanged; let result: ReturnType<EditorState["applyTransaction"]> | null = null;
    try {
      try { result = this.view.state.applyTransaction(tr); } catch (error) { if (!ordered) return failed(error); }
      // With plugins that begin anew on the old text, the change can pass, and then they also add what it needs, such as the ids of blocks.
      if (ordered && !result?.transactions.length) { this.anew++; result = EditorState.create({ doc: tr.before, plugins: this.view.state.plugins }).applyTransaction(tr); }
    } catch (error) { return failed(error); } finally { this.mending = false; }
    const { state, transactions } = result!, mends = this.merging || !tr.docChanged; if (!transactions.length) return ordered && this.startAnew(tr);
    const undo = this.keepsake();
    try {
      if (change && !ordered) take();
      for (const one of transactions) {
        if (one.getMeta(MERGE)) continue;
        const auto = one !== transactions[0] || mends || one.getMeta("addToHistory") === false, silent = one.getMeta("addToHistory") === false;
        for (const step of one.steps) this.record(step, auto, mends && !this.off("repair"), silent);
      }
      if (!this.text.doc.eq(state.doc)) throw new Error("The page lost count of its own text");
      if (!change && !mends && this.begun) markStill(this.edits.filter((edit) => edit.group === this.group), this.begun, this.text);
    } catch (error) { undo(); if (ordered) this.broke.push(String((error as Error).stack)); return failed(error); }
    this.text = new Text(state.doc, this.text.ids);
    // The view has the new state before it draws, so an error here leaves the two texts equal.
    try { this.view.updateState(state); } catch (error) { return failed(error, state); }
    return true;
  }
  /** Everything that a change touches in the page, to put it back. */
  private keepsake(): () => void {
    const { last, text, event, undone } = this, lists = [this.edits, event, this.done, undone].map((list): [unknown[], unknown[]] => [list, list.slice()]), stays = this.taken.map(({ edit: { op } }) => [op, op.do === "replace" && op.stays === true] as const);
    return () => { for (const [list, was] of lists) { list.length = 0; for (const one of was) list.push(one); } for (const [op, was] of stays) if (op.do === "replace") op.stays = was; Object.assign(this, { last, text, event, undone }); };
  }
  /** The editor on the page's text, with its plugins as they are when a document opens, and with the caret where `as` has it. */
  private startAnew(as: { doc: PmNode; selection: Selection; storedMarks?: readonly Mark[] | null }): true {
    this.anew++; const { doc } = this.text; this.starting = true;
    try { this.view.updateState(EditorState.create({ doc, plugins: this.view.state.plugins, selection: Selection.fromJSON(doc, as.selection.toJSON()), storedMarks: as.storedMarks ?? null })); } finally { this.starting = false; }
    return true;
  }
  /** The transaction that brings the editor to a text: by these steps, so that plugins can follow what stands, or by what differs where the steps do not give it. */
  private towards(to: PmNode, steps: readonly Step[] | null): Transaction {
    if (steps) { const tr = this.view.state.tr; try { for (const step of steps) for (const one of shown(step, tr.doc)) tr.step(one); } catch { /* The inverse of a step does not always fit. */ } if (tr.doc.eq(to)) return tr; this.byDifference++; }
    const { tr } = this.view.state, step = difference(tr.doc, to); return step ? tr.step(step) : tr;
  }
  private record(step: Step, auto: boolean, repair: boolean, silent: boolean): void {
    if (step instanceof MoveStep && this.off("move")) {
      const put = this.text.doc.slice(step.from, step.to), at = step.target >= step.to ? step.target - (step.to - step.from) : step.target;
      this.add(new ReplaceStep(step.from, step.to, Slice.empty), auto, repair, silent); this.add(new ReplaceStep(at, at, put), auto, repair, silent); return;
    }
    if (this.text.put(step, namesFor(step, this.text, this.tools()))?.text.doc.eq(this.text.doc)) return;
    if (!auto && this.asMove(step)) return;
    for (const one of this.off("block") ? [step] : finer(step, this.text.doc)) this.add(one, auto, repair, silent);
  }
  protected add(step: Step, auto: boolean, repair: boolean, silent: boolean, before = this.text): void {
    const tools = this.tools(), next = this.side.next, put = this.again(step, before, namesFor(step, before, tools)), op = opOf(step, before, put, next, auto), old = op.do === "replace" ? op.made.filter((id) => id < next && !op.took.includes(id)) : [], after = before.put(step, put);
    if (!after) throw new Error(`The editor made a text that the schema refuses: ${JSON.stringify(step.toJSON())}`);
    const inverse = step.invert(before.doc), one: Done = { step, inverse, put, took: after.took, back: opOf(inverse, after.text, after.took, next, true) };
    if (op.do === "replace" && old.length) op.again = old;
    const edit: Edit = { key: `${this.id}:${++this.made}`, kind: this.kind, group: repair ? -1 : this.group, op, done: [one], auto, repair, on: { from: before, to: after.text, steps: [one] } };
    if (repair) this.repaired++;
    this.edits.push(edit); this.text = after.text; if (repair) this.options.trace?.(`repair ${JSON.stringify(step.toJSON()).slice(0, 400)}`); this.last = repair ? null : !auto && op.do === "replace" && !op.slice.size && !op.spot.inline ? { edit, before, after: [] } : this.last && { ...this.last, after: [...this.last.after, edit] };
    if (op.do === "replace" && op.took.length && !this.off("block")) before.doc.nodesBetween(step.toJSON().from as number, step.toJSON().to as number, (node, pos) => { const end = pos + node.nodeSize; if (node.attrs.blockId && op.took.includes(before.ids[pos]!) && op.took.includes(before.ids[end - 1]!)) this.taken.push({ node, ids: before.ids.slice(pos, end), edit }); return !node.isTextblock; });
    if (!repair && (!silent || (auto && (op.do === "replace" || op.do === "around")))) { this.event.push(edit); this.undone = []; }
  }
  /** A block that a gesture takes out and puts in again is the same block, and no copy: its words keep their names. */
  private again(step: Step, before: Text, put: number[]): number[] {
    if (!this.taken.length || !(step instanceof ReplaceStep) || step.slice.openStart || step.slice.openEnd) return put;
    const names = put.slice(), known: (typeof this.taken)[number][] = [], walk = (content: Fragment, start: number): void => content.forEach((node, offset) => {
      const at = start + offset, old = node.attrs.blockId ? this.taken.find((one) => one.node.attrs.blockId === node.attrs.blockId && sameWords(one.node, node) && !before.has(one.ids[0]!)) : undefined;
      if (old) { names.splice(at, node.nodeSize, ...old.ids); known.push(old); } else if (!node.isTextblock && !node.isLeaf) walk(node.content, at + 1);
    });
    walk(step.slice.content, 0);
    for (const { edit: { op } } of known) if (op.do === "replace") op.stays = op.letters.every((id) => names.includes(id));
    return names;
  }
  /**
   * The editor moves a block with a deletion and an insertion, and can change other things in between, as where Shift-Tab takes the lines behind a list along.
   * What it changes in between goes first, then the block moves, and then comes what the new place changes in the block, as where an item goes into a list of another kind.
   */
  private asMove(step: Step): boolean {
    const last = this.last; if (this.off("move") || !last || !(step instanceof ReplaceStep) || step.from !== step.to || !step.slice.size || step.slice.openStart || step.slice.openEnd) return false;
    const made = [last.edit, ...last.after], cut = last.edit.done[0]!.step as ReplaceStep; if (cut.to - cut.from !== step.slice.size || made.some((edit, i) => this.edits.at(i - made.length) !== edit)) return false;
    const was = last.before.doc.slice(cut.from, cut.to).content, is = step.slice.content, want = step.apply(this.text.doc).doc;
    if (!want || was.childCount !== is.childCount || !was.content.every((node, i) => sameWords(node, is.child(i)) && node.attrs.blockId === is.child(i).attrs.blockId)) return false;
    let text = last.before; const steps: [Step, boolean][] = [], on = (next: Step) => { const put = text.put(next, namesFor(next, text, this.tools())); if (put) { ({ text } = put); steps.push([next, false]); } return put !== null; };
    for (const edit of last.after) { const out = carry(edit.op, text, this.tools()); if (out.why && !edit.auto) return false; steps.push(...out.done.map((one): [Step, boolean] => [one.step, edit.auto])); ({ text } = out); }
    const name = last.before.ids[cut.from]!, from = text.find(name), target = placeIn(step.from, this.text, text); if (from < 0) return false;
    if ((target < from || target > from + step.slice.size) && !on(new MoveStep(from, from + step.slice.size, target))) return false;
    const sets: Step[] = [], walk = (a: PmNode, b: PmNode, pos: number) => {
      if (a.isText || a.isLeaf) return; if (!a.hasMarkup(b.type, b.attrs, b.marks)) sets.push(new ReplaceAroundStep(pos, pos + a.nodeSize, pos + 1, pos + a.nodeSize - 1, new Slice(Fragment.from(b.copy(Fragment.empty)), 0, 0), 1, true));
      if (!a.inlineContent) a.forEach((child, offset, i) => walk(child, b.child(i), pos + 1 + offset));
    };
    let pos = text.find(name); was.forEach((_node, _offset, i) => { const node = text.doc.nodeAt(pos)!; if (sameWords(node, is.child(i))) walk(node, is.child(i), pos); pos += node.nodeSize; });
    if (!sets.every(on) || !text.doc.eq(want)) return false;
    this.edits.splice(-made.length); for (const edit of made) { const at = this.event.indexOf(edit); if (at >= 0) this.event.splice(at, 1); }
    steps.forEach(([one, auto], i) => this.add(one, auto, false, false, i ? this.text : last.before)); this.last = null; return true;
  }

  /** The waiting edits for the server, or null where there is nothing to send. `steps` are for a server whose text is still that of `version`. One that has newer steps merges `waiting`: a bare step no longer says what it stood beside before the page carried it. */
  batch(): { version: number; steps: Wire[]; waiting: Waiting } | null {
    this.last = null;
    const steps = this.side.wire(this.edits);
    if (!steps.length) { this.settle(this.edits, this.ask(this.edits, this.side.text)); this.edits = []; return null; }
    this.going = this.edits.slice(); return { version: this.version, steps, waiting: this.side.waiting(this.edits) };
  }
  /** Says to the writer that words which stood in a row or a column have another place now, because somebody else took that away. */
  private moved(before: Text, commits: readonly Commit[], own: ReadonlySet<string>): void {
    if (this.off("tell") || !commits.some(({ key, map }) => !own.has(editOf(key)) && "r" in map && (map.r as number[]).some((size, i) => i % 3 === 1 && size > 3))) return;
    const cells = (text: Text) => { const out = new Map<number, number>(); text.doc.descendants((node, pos) => { if (node.type.name !== "table") return !node.isTextblock; node.descendants((cell, at) => { if (cell.type.spec.tableRole !== "cell" && cell.type.spec.tableRole !== "header_cell") return true; for (let i = 0; i < cell.nodeSize; i++) out.set(text.ids[pos + 1 + at + i]!, text.ids[pos + 1 + at]!); return false; }); return false; }); return out; };
    const was = cells(before); if (!was.size) return; const now = this.text, is = cells(now), left = new Set([...was].filter(([id, cell]) => !now.has(cell) && now.has(id) && !is.has(id)).map(([id]) => id)); if (!left.size) return;
    for (const event of [...this.done, ...this.undone]) for (const { key, group, kind, on, auto } of event) {
      const mine = auto || !on ? [] : on.to.ids.filter((id) => left.has(id) && !on.from.has(id)); if (!mine.length) continue; const at = now.doc.resolve(now.find(mine[0]!)), words = mine.map((id) => now.doc.nodeAt(now.find(id))?.text?.[now.doc.resolve(now.find(id)).textOffset] ?? "").join("");
      const block = (at.parent.attrs.blockId as string | null) ?? null; if (this.told.some((one) => one.group === group && one.why === "elsewhere" && one.block === block)) continue;
      this.told.push({ key, group, kind, why: "elsewhere", words, block, sentence: `Somebody deleted the row or the column of these words. They stand in a paragraph below the table: ${words}` });
    }
  }
  /** Says to the writer what had no effect. Where others deleted a part of what a gesture was about, and it took effect on the rest, there is nothing to say, but an undo gives back all or says so. */
  private settle(edits: readonly Edit[], answers: readonly Answer[] = []): void {
    if (this.off("tell")) return; const fine = new Set(answers.flatMap(({ own, about, did }) => (about || !did ? [] : own)));
    for (const edit of edits) {
      const { key, group, kind, words, rescued, why, auto, done } = edit; if (auto) continue;
      if (edits.some((one) => one.group === group && one.aside)) this.told.push({ key, group, kind, why: "otherwise", about: "words of others below the table", sentence: `Somebody typed in the rows or columns that your edit (${kind}) took away. These words stand in a paragraph below the table.` });
      if (rescued) this.told.push({ key, group, kind, why: "elsewhere", words: rescued.words, block: rescued.block, sentence: `Somebody deleted the paragraph of these words. They stand at its place, in a paragraph that holds only them: ${rescued.words}` });
      // A rule says "between" or "changed" from the newest text alone. The question has the writer's own text too, so it decides about all that did something.
      if ((!why && !words) || ((why === "between" || why === "changed") && !words && fine.has(edit)) || (why === "gone" && !words && !kind.startsWith("undo ") && edits.some((one) => one.group === group && one.key !== key && !one.auto && one.done.length && !one.why))) continue;
      this.told.push({ key, group, kind, why: why ?? "no place", ...(words ? { words } : {}), sentence: words ? `These words found no place in the newer text: ${words}` : `Your edit (${kind}) had ${done.length ? "only a part of its effect" : "no effect"}, because ${SENTENCES[why!]}.` });
    }
    for (const { own, about } of answers) {
      const { key, group, kind } = own.find(({ auto }) => !auto)!; if (!about || this.told.some((one) => one.group === group && one.why !== "elsewhere")) continue;
      this.told.push({ key, group, kind, why: "otherwise", about, sentence: `Your edit (${kind}) does not stand in the text as you made it (${about}), because ${SENTENCES.otherwise}.` });
    }
  }
  /**
   * The question at the end, for each gesture: does it stand in the newest text as its writer made it, and did it change nothing else? `about` is null where it does.
   * `spans` are the server's text before and after each edit. An edit in `unknown` landed, and the server did not say how: nobody can answer for it.
   */
  private ask(edits: readonly Edit[], now: Text, spans: ReadonlyMap<string, [Text, Text]> = new Map(), unknown: ReadonlySet<string> = new Set()): Answer[] {
    if (this.off("ask")) return []; let [at] = [...spans.values()][0] ?? [now];
    // Where something of others came in between two parts of a gesture, as between two letters, each part is asked about alone.
    const parts: Edit[][] = []; for (const edit of edits) { if (edit.repair) continue; const part = parts.at(-1), last = part?.at(-1); if (last && last.group === edit.group && last.on && edit.on && follows(last.on.to, edit.on.from)) part!.push(edit); else parts.push([edit]); }
    return parts.flatMap((own) => {
      const places = own.flatMap(({ key }) => spans.get(key) ?? []), before = places[0] ?? at, after = places.at(-1) ?? at, from = own[0]!.on?.from, to = own.at(-1)!.on?.to; at = after;
      if (!from || !to || own.some(({ key }) => unknown.has(key)) || own.every(({ auto }) => auto)) return [];
      // Where somebody else had done the same, the text stands as its writer wants it, though the new blocks in it have other names.
      const about = own.some(({ way }) => way === "already") ? null : differs(from, to, before, after, movedBy(own.map(({ op }) => op)), own.some(({ rescued }) => rescued), own[0]!.kind.startsWith("undo ") ? new Set() : null); if (about) this.options.trace?.(`question ${about}${[from, to, before, after].map(({ doc }) => `\n      ${String(doc)}`).join("")}`);
      const one = own.find(({ auto }) => !auto)!; if (one.way !== "already") this.options.compared?.(this.id, one.group, [from, to, before, after, movedBy(own.map(({ op }) => op)), own.some(({ rescued }) => rescued)], about); this.options.answered?.(this.id, one.group, own.some(({ near }) => near), one.way, about); return [{ own, about, did: places.length > 0 }];
    });
  }
  /**
   * What the server put in order after `version`, this page's own steps among them. A page that was away for long gets the newest text as `doc`, and no steps.
   * `verdicts` names edits that the server itself put on a newer text: they wait no longer, and what had no effect is told from there.
   */
  receive(commits: readonly Commit[], doc?: PmNode, verdicts: readonly Verdict[] = []): void {
    if (!commits.length && !verdicts.length) return;
    if (doc) doc = inSchema(doc, this.view.state.schema);
    const own = new Map((this.off("twice") ? this.going : this.edits).map((edit) => [edit.key, edit])), ruled = new Map(verdicts.map((verdict) => [verdict.key, verdict]));
    const sent = new Set([...commits.map((commit) => editOf(commit.key)), ...ruled.keys()].filter((key) => own.has(key)));
    // An edit without a step that went with the others is through with them.
    const from = this.text, old = this.edits, went = sent.size ? new Set([...sent, ...this.going.map(({ key }) => key)]) : sent, until = Math.max(-1, ...old.map((edit, i) => (went.has(edit.key) ? i : -1))), through = (edit: Edit, i: number) => sent.has(edit.key) || (i <= until && !edit.done.length);
    const back = old.flatMap((edit) => edit.done.map((one) => one.inverse)).reverse();
    const side = this.side.plan(commits, (key) => own.get(key), doc, this.options.off, (key) => ruled.has(key), (key) => (ruled.get(key) ?? own.get(key))?.aside ?? 0), rest = old.filter((edit, i) => !through(edit, i));
    const quiet = commits.every((commit) => sent.has(editOf(commit.key))) && this.stands(side.text, rest), waiting = quiet ? rest : rest.filter((edit) => !edit.repair);
    const replay = quiet ? null : this.replay(side.text, waiting, old, commits), tr = replay && this.towards(replay.text.doc, doc ? null : [...back, ...commits.map((commit) => Step.fromJSON(from.doc.type.schema, commit.step as never)), ...replay.steps]);
    // Nothing of the page has changed up to here, so an error leaves it as it was.
    const keep = () => {
      side.keep();
      for (const edit of old) {
        const verdict = ruled.get(edit.key); if (!verdict) continue;
        // Undo takes back what stands in the text, and not what the page made of the edit on its own older text. Without the steps of a long absence the page has only the latter.
        const done = side.made.get(edit.key) ?? (commits.some(({ key }) => editOf(key) === edit.key) ? edit.done : []);
        Object.assign(edit, { done, why: verdict.why, words: verdict.words, rescued: verdict.rescued, aside: verdict.aside, way: verdict.way });
      }
      const over = old.filter(through); this.settle(over, this.ask(over, side.text, side.spans, new Set(commits.map(({ key }) => editOf(key)).filter((key) => !side.spans.has(key)))));
      this.edits = waiting; this.last = null; replay?.keep();
    };
    if (replay) this.merge(tr!, { from, to: replay.text, keep, ordered: true }); else keep(); this.moved(from, commits, sent);
  }
  /** The server's text with these edits is what the page shows already. */
  private stands(server: Text, edits: readonly Edit[]): boolean {
    let text: Text | undefined = server;
    for (const edit of edits) for (const one of edit.done) text = text?.put(one.step, one.put)?.text;
    return text !== undefined && text.ids.length === this.text.ids.length && text.ids.every((id, i) => id === this.text.ids[i]) && text.doc.eq(this.text.doc);
  }
  /** The waiting edits, on the newest text that the server has. They change with `keep()`. */
  protected replay(server: Text, edits: readonly Edit[], _old: readonly Edit[] = [], _commits: readonly Commit[] = []): { text: Text; steps: Step[]; keep(): void } {
    const keep: (() => void)[] = [], { outs, text: last } = carryAll(edits, server, this.side, this.tools()), steps = outs.flatMap(({ done }) => done.map((one) => one.step)), all: { done: readonly Done[] }[] = outs; let text = last;
    outs.forEach(({ done, why, words, rescued, aside, before, next, way }, i) => {
      const edit = edits[i]!, op = this.off("neighbours") && done.length === 1 ? opOf(done[0]!.step, before, done[0]!.put, next, edit.op.do === "set" && edit.op.careful) : edit.op;
      keep.push(() => { Object.assign(edit, { op, done, why, words, rescued, aside, way }); if (rescued) this.rescued++; });
    });
    const mended = this.off("repair") ? null : mend(all, text, this.tools());
    if (mended?.done.length) {
      const [{ back }] = mended.done as [Done]; ({ text } = mended); steps.push(...mended.done.map((one) => one.step));
      keep.push(() => { this.edits.push({ key: `${this.id}:${++this.made}`, kind: this.kind, group: -1, op: back, done: mended.done, auto: true, repair: true }); });
    }
    return { text, steps, keep: () => { for (const one of keep) one(); } };
  }
  private merge(tr: Transaction, change: Change): void {
    const { selection, storedMarks } = this.view.state, text = new Text(tr.doc, change.to.ids), at = (pos: number) => tr.doc.resolve(placeIn(pos, change.from, text));
    tr.setSelection(selection instanceof TextSelection ? TextSelection.between(at(selection.anchor), at(selection.head)) : Selection.near(at(selection.from)));
    tr.setStoredMarks(storedMarks); this.merging = true;
    try { this.show(tr.setMeta("addToHistory", false).setMeta(ySyncPluginKey, { isChangeOrigin: true }).setMeta(MERGE, { from: change.from, to: text }), change); } finally { this.merging = false; }
  }

  /** Undo is back(done, undone), and redo is back(undone, done). It takes back the last gesture that did something, and nothing of anybody else's. */
  back(from: Edit[][], to: Edit[][]): boolean {
    let event: Edit[] | undefined; do event = from.pop(); while (event && !event.some((edit) => edit.done.length)); if (!event) return false;
    const before = this.text, made: Edit[] = [], steps: Step[] = [], group = ++this.group, name = `undo ${event[0]!.kind}`; let text = before;
    const kept = event.filter(({ on, repair }) => on && !repair), dropped = event.some(({ why }) => why === "grid"), grids = !dropped && !this.off("grid") ? runsOf(kept).flatMap((run) => gridsBack(run[0]!.on!.from, run.at(-1)!.on!.to)).filter(([table, was]) => !was || before.has(table)) : [], drop = (why: Why = "grid") => { this.told.push({ key: event[0]!.key, group, kind: name, why, sentence: `Your edit (${name}) had no effect, because ${SENTENCES[why]}.` }); return true; };
    if (rebuilt(grids, before) !== undefined) return drop();
    const taken = new Set<number>(), shed = new Map<number, PmNode>();
    const mine = kept[0]?.on?.from, theirs = grids.length ? saveLetters(grids, new Set([...mine!.ids, ...kept.at(-1)!.on!.to.ids]), text, this.side.next, () => this.side.name(), () => this.options.blockId?.() ?? null) : null; if (theirs) { ({ text } = theirs); steps.push(...theirs.done.map(({ step }) => step)); }
    const order = backOf(event), whole = kept.length > 0 && kept.every(({ on }, i) => !i || follows(kept[i - 1]!.on!.to, on!.from)), ons = whole && !this.off("own") ? turned(kept as (Edit & { on: NonNullable<Edit["on"]> })[]) : [], near = ons.length === order.length ? nearOf(order.map(({ edit, op }, i) => ({ op, auto: edit.auto, on: ons[i]! }))) : null;
    // Where the gesture stands as its writer left it, its own steps take it back. The ids that the page gave to its new blocks since are no change.
    if (near) near.ids = near.ids.filter(([, id]) => id !== null);
    const exact = (at: Text, i: number): Carried | null => { const { edit, op } = order[i]!, { from, steps } = ons[i]!, one = derived({ op, auto: edit.auto }) ? null : named(steps[0]!.step, steps[0]!.put, from); return derived({ op, auto: edit.auto }) ? carry(op, at, { ...this.tools(), taken, shed }) : one && byNames([one], at, this.side.next); };
    const shown = (_: unknown, i: number) => !derived({ op: order[i]!.op, auto: order[i]!.edit.auto });
    let own = near !== null && tookSame(ons.filter(shown), event.flatMap(({ done }) => done).reverse().filter(shown).reverse()) && madeSame(kept.flatMap(({ on }) => on!.steps), ons, event.flatMap(({ done }) => done)) && unchanged(near, text); if (own) { let at: Text | undefined = text; for (const i of order.keys()) at = at && exact(at, i)?.text; own = at !== undefined; }
    for (const [i, { edit, op }] of order.entries()) {
      const from = text, out: Carried = (own && exact(text, i)) || carry(op, text, { ...this.tools(), taken, shed }); steps.push(...out.done.map(({ step }) => step)); text = out.text;
      for (const one of out.done) { for (const id of one.took) taken.add(id); for (const id of one.put) taken.delete(id); }
      made.push({ key: `${this.id}:${++this.made}`, kind: `undo ${edit.kind}`, group, op, done: out.done, auto: edit.auto, repair: false, on: { from, to: text, steps: out.done }, why: out.why, words: out.words, rescued: out.rescued });
    }
    if (theirs && made[0]) { made[0].done = [...theirs.done, ...made[0].done]; made[0].on = { from: before, to: made[0].on!.to, steps: made[0].done }; }
    markStill(made, before, text); if (rebuilt(grids, text, true) !== undefined || (dropped && gridsBack(before, text).length)) return drop();
    const landed = new Set(event.flatMap(({ done }) => done.flatMap(({ put, took }) => put.filter((id) => !took.includes(id)))));
    // An undo does nothing to what others did since. Where it would, it is not done.
    const harm = near && !own && !theirs && steps.length && !this.off("small") ? harms(kept.at(-1)!.on!.to, kept[0]!.on!.from, before, text, movedBy(event.map(({ op }) => op)), made.some(({ rescued }) => rescued), landed) : null;
    if (harm && !text.ids.some((id) => !before.has(id) && text.doc.nodeAt(text.find(id))?.isText)) { this.options.trace?.(`held back ${name} ${harm}`); return drop("others"); }
    // The page after an undo is the work of these rules, so the question at the landing cannot doubt it. What the gesture itself had changed, the other way round, can.
    const doubt = () => {
      const one = made.find(({ auto }) => !auto), soft = (why?: string) => why === "between" || why === "changed"; if (!one || this.off("ask") || this.off("tell") || made.some(({ why, words, rescued }) => (why && !(soft(why) && steps.length)) || words || rescued)) return;
      // As at the landing, each part is asked about alone where something of others came in between two parts of the gesture. Undo goes through them from the last to the first.
      const settled = () => { for (const edit of made) if (soft(edit.why)) delete edit.why; }, parts: { edits: Edit[]; own: Edit[] }[] = [];
      order.forEach(({ edit }, i) => { const undo = made[i]!; if (!edit.on || edit.repair) return; const part = parts.at(-1), last = part?.edits.at(-1); if (last === edit) part!.own.push(undo); else if (last && follows(edit.on.to, last.on!.from)) { part!.edits.push(edit); part!.own.push(undo); } else parts.push({ edits: [edit], own: [undo] }); });
      for (const { edits, own } of parts) {
        const about = differs(edits[0]!.on!.to, edits.at(-1)!.on!.from, own[0]!.on!.from, own.at(-1)!.on!.to, movedBy(edits.map(({ op }) => op)), false, landed, true); if (!about) continue;
        this.told.push({ key: one.key, group, kind: name, why: "otherwise", about, sentence: `Your edit (${name}) does not stand in the text as you made it (${about}), because ${SENTENCES.otherwise}.` }); settled(); return;
      }
      settled();
    };
    const keep = () => { this.edits.push(...made); to.push(made); this.last = null; this.event = made; }; if (!steps.length) { keep(); doubt(); this.event = []; return true; }
    const { kind, undone } = this, tr = this.towards(text.doc, steps), now = new Text(tr.doc, text.ids); this.kind = name;
    // Plugins that hold the writer's hand let a change pass which has this mark, as they do with an undo of Yjs.
    tr.setSelection(Selection.near(tr.doc.resolve(placeIn(this.view.state.selection.head, before, now)))).setMeta("addToHistory", false).setMeta(ySyncPluginKey, { isChangeOrigin: true, isUndoRedoOperation: true }).setMeta(MERGE, { from: before, to: now });
    try {
      if (!this.show(tr, { from: before, to: text, keep, ordered: false })) return false; doubt();
      // With that mark the plugin for block ids does not look at all that another plugin adds to an undo.
      const ids = mend(this.edits.filter((edit) => edit.group === group), this.text, this.tools()).done; if (ids.length) { const more = this.view.state.tr; for (const { step } of ids) more.step(step); this.show(more.setMeta("addToHistory", false)); }
      return true;
    } finally {
      this.kind = kind;
      if (this.edits.includes(made[0]!)) { this.undone = undone; this.event = []; } else this.told.push({ key: made[0]!.key, group, kind: name, why: "refused", sentence: `Your edit (${name}) had no effect, because the editor does not allow it here.` });
    }
  }

  save(): Saved {
    const edits = this.edits.filter((edit) => !edit.repair); let last: Text | undefined;
    const on = edits.map(({ on }) => { const { from, to, steps } = on!, goesOn = last?.ids === from.ids; last = to; return { ...(goesOn ? {} : { doc: from.doc.toJSON() as unknown, names: runs(from.ids) }), steps: steps.map(({ step, put }) => ({ step: step.toJSON() as unknown, put: runs(put) })) }; });
    return { ...this.side.waiting(edits, true), told: this.told, group: this.group, on };
  }
  /**
   * In a new page that holds the newest text: the edits of `saved` go on it. `commits` are the server's since then, with or without their steps, and `verdicts` what it said of edits that it merged itself.
   * What another version of these rules saved is not read, because its names could mean something else: its writer is told the words.
   */
  restore(saved: Saved, commits: readonly Commit[], verdicts: readonly Verdict[] = []): void {
    this.told = [...saved.told]; this.group = saved.group;
    if (saved.form !== FORM) { const words = wordsIn(saved.edits.map(({ op }) => op)); if (saved.edits.length) this.told.push({ key: saved.edits[0]!.key, group: saved.edits[0]!.group, kind: "saved", why: "no place", ...(words ? { words } : {}), sentence: `An older version of the editor kept ${saved.edits.length} edits of yours that were not saved, and they cannot be put into the text any more.${words ? ` Their words: ${words}` : ""}` }); return; }
    const { doc } = this, edits = readEdits(doc.type.schema, JSON.parse(JSON.stringify(saved.edits)) as Saved["edits"]);
    let at: Text | undefined; edits.forEach((edit, i) => {
      const { doc: old, names, steps } = saved.on[i]!; if (old && names) at = new Text(Node.fromJSON(doc.type.schema, old), unrun(names));
      const from = at, all = steps.map(({ step, put }) => ({ step: Step.fromJSON(doc.type.schema, step as never), put: unrun(put) })); for (const { step, put } of all) at = at?.put(step, put)?.text; if (from && at) edit.on = { from, to: at, steps: all };
    });
    const own = new Map(edits.map((edit) => [edit.key, edit])), sent = new Set([...commits.map((commit) => editOf(commit.key)), ...verdicts.map(({ key }) => key)]);
    for (const verdict of verdicts) { const edit = own.get(verdict.key); if (edit) Object.assign(edit, verdict); }
    const { side, spans } = Side.restore(saved.side, commits, doc, (key) => (this.off("twice") ? undefined : own.get(key)), this.options.off), landed = edits.filter((edit) => sent.has(edit.key)); this.side = side;
    this.settle(landed, this.ask(landed, side.text, spans, new Set(commits.map(({ key }) => editOf(key)).filter((key) => !spans.has(key)))));
    this.edits = edits.filter((edit) => this.off("twice") || !sent.has(edit.key)); const from = this.side.text, replay = this.replay(from, this.edits); this.text = from;
    if (this.edits.length) this.merge(this.towards(replay.text.doc, replay.steps), { from, to: replay.text, keep: replay.keep, ordered: true });
  }
}
