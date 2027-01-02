import { Node, type Node as PmNode, type Schema } from "@milkdown/kit/prose/model";
import { Step } from "@milkdown/kit/prose/transform";
import { already, beside, byNames, follows, type Named, named, namesOf, type Near, nearOf, rebuilt, renewed, saveLetters, seenBy, unchanged } from "./own";
import { harms, hasLetters, kept, movedBy, stands, strays } from "./question";
import { carry, type Carried, type Done, doStep, follow, inOrder, madeBy, namesIn, type Op, opFromJSON, opToJSON, type Rescued, type Rule, runs, sizePut, Text, type Tools, unrun, type Went, type Why, wentBy } from "./carry";

/** An edit that the server has not confirmed yet. `op` is what its writer did, on the text that they saw; `done` is what it is on the newest text. */
export interface Edit {
  key: string;
  kind: string;
  /** One gesture of the writer. Undo takes back a gesture. */
  group: number;
  op: Op;
  done: Done[];
  /** A plugin made it, and not the writer. */
  auto: boolean;
  /** The gesture takes blocks into others or out of them, and no letter of its writer's text went past another one. */
  still?: boolean;
  /** The text that its writer made it on and the one that it gave, whatever came from others since. */
  on?: { from: Text; to: Text; steps: readonly Pick<Done, "step" | "put">[] };
  /** On the first edit of a gesture of structure: what it stood in. And the steps of each edit by names, where they are to be done again as they are. */
  near?: Near; named?: Named[];
  /** How it came into a newer text. Not there where nobody had changed the text before it landed. */
  way?: Way;
  /** A plugin made it after a merge. It is thrown away at the next merge, and the plugin looks again. */
  repair: boolean;
  why?: Why;
  words?: string;
  rescued?: Rescued;
  aside?: number;
}
/** `own`: by its own steps, since nothing around it had changed. `rules`: made again by the rules. `fell`: nothing had changed, and yet a step did not fit, so the rules made it. */
export type Way = "own" | "rules" | "fell" | "already";
/**
 * Whose tokens a step puts in, run by run, where they are not simply the edit's own in order.
 * [n]: new ones. [n, j]: the edit's own, from number j. [n, key, j]: the ones that the step `key` took away, from number j.
 */
export type Ref = [number] | [number, number] | [number, string, number];
/** One step on its way to the server. `key` is the edit's key and the number of the step in it. */
export interface Wire { key: string; kind: string; step: unknown; put?: Ref[] }
/** What the server keeps of a step. A page that was away for long gets it without `step`. Only the steps of its own edits come with it, and the first of them in a row with the text `before` it, so that the page can ask what became of them. */
export interface Commit { key: string; kind?: string; step?: unknown; before?: unknown; map: Went; put?: Ref[] }

/**
 * Waiting edits as plain JSON, with what their writer did and what it stood beside. `side` says what the names in them mean: a place in the text of its version, or a token that a step took.
 * So whoever has the steps since that version can put them on the newest text: a page that comes back, or the server.
 * `form` changes with the meaning of anything in it. Another form is never read, because its names could mean something else.
 */
export interface Waiting { form: number; side: SavedSide; edits: { key: string; kind: string; group: number; op: unknown; auto: boolean; repair?: boolean; still?: boolean; near?: Near; named?: Named[] }[] }
export const FORM = 8;
/** The words that saved edits put in. */
export const wordsIn = (json: unknown): string => (Array.isArray(json) ? json.map(wordsIn).join("") : json && typeof json === "object" ? Object.entries(json).map(([key, value]) => (key === "text" && typeof value === "string" ? value : wordsIn(value))).join("") : "");
export const readEdits = (schema: Schema, edits: Waiting["edits"]): Edit[] => edits.map(({ key, kind, group, op, auto, repair, still, near, named }) => ({ key, kind, group, op: opFromJSON(schema, op), done: [], auto, repair: repair === true, ...(still ? { still } : {}), ...(near ? { near } : {}), ...(named ? { named } : {}) }));
type Ready = Pick<Edit, "key" | "kind" | "group" | "op" | "auto" | "still" | "repair" | "on" | "near" | "named">;
/** The number of an item and the like follow from the text, and can be about a block that others changed: nothing of it is in `near`, and no step of the page puts it into a newer text. */
export const derived = ({ op, auto }: { op: Op; auto: boolean }): boolean => op.do === "set" && (auto || (op.was.type === op.is.type && kept(op.was) === kept(op.is)));
/** Notes what each gesture of structure stood in, where the text that it was made on is at hand. */
function prepare(edits: readonly Ready[]): void {
  for (let i = 0, end = 0; i < edits.length; i = end) {
    for (end = i + 1; end < edits.length && edits[end]!.group === edits[i]!.group; end++); const mine = edits.slice(i, end), first = mine[0]!;
    if (first.repair || first.near?.of === mine.length || !mine.every(({ on }, j) => on && (!j || follows(mine[j - 1]!.on!.to, on.from)))) continue;
    const near = nearOf(mine as (Ready & { on: NonNullable<Edit["on"]> })[]); if (!near) continue; first.near = near;
    for (const edit of mine) {
      if (derived(edit)) continue; let text = edit.on!.from; const steps: Named[] = []; for (const { step, put } of edit.on!.steps) { const one = named(step, put, text); if (!one) break; steps.push(one); text = text.put(step, put)!.text; } if (steps.length === edit.on!.steps.length) edit.named = steps;
    }
  }
}
/** What the waiting edits are on this text, one after the other. `next` and `before` are what each one found. */
export function carryAll(edits: readonly Ready[], text: Text, side: { readonly next: number }, tools: Tools): { outs: (Carried & { before: Text; next: number; way?: Way })[]; text: Text } {
  /** What earlier gestures among these were to take out. Where it is gone and none of them took it, somebody else did. */
  const meant = new Set<number>(); prepare(edits); const taken = new Set<number>(), shed = new Map<number, PmNode>(), outs: (Carried & { before: Text; next: number; way?: Way })[] = [];
  const put = ({ key, kind, op, auto }: (typeof edits)[number]) => {
    const { trace } = tools, before = text, { next } = side, out = carry(op, before, { ...tools, taken, shed, auto, ...(trace ? { trace: (line: string) => trace(`${key} ${kind} ${line}`) } : {}) });
    add(out, before, next);
  }, add = (out: Carried, before: Text, next: number) => { for (const one of out.done) { for (const id of one.took) taken.add(id); for (const id of one.put) taken.delete(id); } ({ text } = out); outs.push({ ...out, before, next }); };
  for (let i = 0, end = 0; i < edits.length; i = end) {
    for (end = i + 1; end < edits.length && edits[end]!.group === edits[i]!.group; end++); const mine = edits.slice(i, end), start = text, was = new Set(taken), { near } = mine[0]!, reset = (to = start) => { text = to; taken.clear(); for (const id of was) taken.add(id); }; let way: Way | undefined = near && "rules"; if (near) for (const id of unrun(near.gone)) meant.add(id);
    // Who changes the rows, the columns or the header of a table knows only the ones that were there. Where somebody else has changed them since, or only a part of it could be done, nothing of it is done, and its words go behind the table.
    const grids = (!tools.off?.has("grid") && near?.grids) || [], drop = (because: Why = "grid") => {
      const table = (because === "grid" ? near?.grids.find(([id]) => start.has(id))?.[0] : [...(near?.ids ?? []), ...(near?.looks ?? [])].find(([id]) => start.has(id))?.[0]) ?? 0; if (!near) return; outs.length = i; reset();
      // An undo whose deletion had no effect brings back nothing: its words stand, or somebody else took them out.
      const lines = near.words.map((line) => unrun(line).filter((id) => !start.has(id) && (!meant.has(id) || taken.has(id)))).filter((line) => line.length), [, page] = seenBy(near, start.doc.type.schema), held = lines.map((line) => line.map((id) => { const at = page.find(id); return [id, page.doc.slice(at, at + 1).content.firstChild!] as const; }));
      const { next } = side, saved = held.length && table ? beside(held, table, start, next, tools.name, () => tools.blockId?.() ?? null) : null, words = held.flat().map(([, node]) => node.text ?? "").join(""), at = Math.max(0, mine.map(({ auto }) => auto).lastIndexOf(false));
      mine.forEach((_, j) => add(j !== at ? { done: [], text } : { done: saved ? [saved.done] : [], text: saved?.text ?? text, why: because, ...(saved ? { rescued: { block: saved.block, words, again: false } } : words ? { words } : {}) }, text, next)); for (const one of outs.slice(i)) one.way = "rules";
    }, home = grids.some(([id, was]) => was && start.has(id)) || !near?.words.length;
    if (near && !tools.off?.has("own") && already(near, start)) { for (const _ of mine) add({ done: [], text }, text, side.next); for (const one of outs.slice(i)) one.way = "already"; continue; }
    if (home && rebuilt(grids, start) !== undefined) { drop(); continue; }
    const first = side.next, saved = grids.length && near ? saveLetters(grids, new Set(unrun(near.saw)), start, first, tools.name, () => tools.blockId?.() ?? null) : null, base = saved?.text ?? start, through = () => { const one = outs[i]; if (saved && one) Object.assign(one, { done: [...saved.done, ...one.done], aside: saved.done.length, before: start, next: first, way: "rules" }); }; text = base;
    if (near?.of === mine.length && !tools.off?.has("own") && unchanged(near, base)) {
      way = mine.every((edit) => { if (!edit.named) { put(edit); return true; } const before = text, { next } = side, out = byNames(edit.named, before, edit.op.next); if (out) add(out, before, next); return out !== null; }) ? "own" : "fell";
      if (way === "own") { if (home && rebuilt(grids, text, true) !== undefined) drop(); else { for (const one of outs.slice(i)) one.way = way; through(); } continue; } tools.trace?.(`fell ${mine[0]!.key} ${mine[0]!.kind} ${JSON.stringify(mine[outs.length - i]?.named).slice(0, 900)}`); outs.length = i; reset(base);
    }
    for (const edit of mine[0]!.kind.startsWith("undo ") ? mine : renewed(near, mine, base)) put(edit); if (way) for (const one of outs.slice(i)) one.way = way; if (home && rebuilt(grids, text, true) !== undefined) { drop(); continue; }
    const own = outs.slice(i), still = mine.some((edit) => edit.still), ops = mine.map(({ op }) => op), last = own.filter((_, j) => !mine[j]!.auto).at(-1); if (!last || text === base) { through(); continue; }
    // Without letters in it, a gesture that reaches past its own blocks is better not done: its writer is told, and can do it on the text as it is now.
    if (near && !tools.off?.has("small")) { const harm = harms(...seenBy(near, text.doc.type.schema), base, text, movedBy(ops), own.some(({ rescued }) => rescued), mine[0]!.kind.startsWith("undo ") ? new Set() : null); if (harm && stands(...seenBy(near, text.doc.type.schema), start)) { outs.length = i; reset(); for (const _ of mine) add({ done: [], text }, text, side.next); for (const one of outs.slice(i)) one.way = "already"; continue; } if (harm) { tools.trace?.(`held back ${mine[0]!.key} ${mine[0]!.kind} ${harm}`); drop("others"); continue; } if (saved) { through(); continue; } }
    else if (!tools.off?.has("small") && !hasLetters(ops) && strays(ops, still, start, text)) { reset(); for (const one of own) Object.assign(one, { done: [], text, why: undefined }); last.why = "others"; continue; }
    // A lift or a Tab can have to carry its blocks past others that somebody put there meanwhile. Its writer never saw that.
    if (still && !last.why && !inOrder(start, text)) last.why = "between";
  }
  return { outs, text };
}

export const editOf = (key: string) => key.slice(0, key.lastIndexOf("/"));

/** The server's text as one page knows it, with the names that this page gave to its tokens. */
export class Side {
  /** What each step took away, so that a later step can bring it back under its old name. */
  took = new Map<string, readonly number[]>();
  private gone = new Map<number, [string, number]>();
  constructor(public text: Text, public version: number, private last: number) {}
  static open(doc: PmNode, version: number): Side { return new Side(new Text(doc, Array.from({ length: doc.content.size }, (_, i) => i + 1)), version, doc.content.size); }
  name(): number { return ++this.last; }
  get next(): number { return this.last + 1; }

  /** Takes in the steps after `version`. `doc` is the text after them, for a page that gets no steps. */
  take(commits: readonly Commit[], own: (key: string) => Edit | undefined, doc?: PmNode, off?: ReadonlySet<Rule>): ReadonlyMap<string, [Text, Text]> { const { keep, spans } = this.plan(commits, own, doc, off); keep(); return spans; }
  /** The same, and nothing changes before `keep()`. */
  plan(commits: readonly Commit[], own: (key: string) => Edit | undefined, doc?: PmNode, off?: ReadonlySet<Rule>, /** An edit that the server put on a newer text itself. */ ruled?: (key: string) => boolean, /** How many steps of an edit are not its own work. */ aside: (key: string) => number = () => 0): { text: Text; /** The text before and after the steps of each own edit, where `commits` have them. */ spans: Map<string, [Text, Text]>; /** What the server made of such an edit, where `commits` have their steps. */ made: Map<string, Done[]>; keep(): void } {
    let ids = this.text.ids, now: PmNode | null = doc ? null : this.text.doc; const schema = this.text.doc.type.schema, all = new Map<string, readonly number[]>(), put: number[][] = [], made = new Map<string, Done[]>(), spans = new Map<string, [Text, Text]>();
    for (const commit of commits) {
      if (commit.before) now = Node.fromJSON(schema, commit.before); else if (!commit.step) now = null; const was = now && new Text(now, ids), step = now && Step.fromJSON(schema, commit.step as never);
      const edit = own(editOf(commit.key)), part = edit?.done[Number(commit.key.slice(commit.key.lastIndexOf("/") + 1))], size = sizePut(commit.map);
      const took = follow(ids, commit.map, new Array(size).fill(0)).took, mine = edit ? madeBy(edit.op) : [], names: number[] = []; put.push(names);
      for (const [n, from, at] of commit.put ?? [[size, 0] as Ref]) for (let i = 0; i < n!; i++) {
        const old = typeof from === "string" ? (from === commit.key ? took : off?.has("back") ? undefined : (all.get(from) ?? this.took.get(from)))?.[at! + i] : typeof from === "number" ? mine[from + i] : part?.put.length === size && !ruled?.(edit!.key) ? part.put[names.length] : undefined;
        names.push(old ?? this.name());
      }
      if (was && step) {
        if (!doc && edit && ruled?.(edit.key)) made.set(edit.key, [...(made.get(edit.key) ?? []), doStep(step, was, names, edit.op.next)!.done]);
        now = step.apply(was.doc).doc!;
      }
      ids = follow(ids, commit.map, names).ids; all.set(commit.key, took);
      if (edit && was && now) { const after = new Text(now, ids); spans.set(edit.key, [Number(commit.key.slice(commit.key.lastIndexOf("/") + 1)) < aside(edit.key) ? after : (spans.get(edit.key)?.[0] ?? was), after]); }
    }
    const text = new Text(doc ?? now!, ids);
    return { text, made, spans, keep: () => {
      commits.forEach((commit, n) => { const took = all.get(commit.key)!; this.took.set(commit.key, took); took.forEach((id, i) => { this.gone.set(id, [commit.key, i]); }); for (const id of put[n]!) this.gone.delete(id); });
      this.text = text; this.version += commits.length;
    } };
  }

  /** The waiting edits as steps for the server. */
  wire(edits: readonly Edit[]): Wire[] {
    const gone = new Map(this.gone), out: Wire[] = [];
    for (const edit of edits) edit.done.forEach((one, i) => {
      const key = `${edit.key}/${i}`, own = new Map(madeBy(edit.op).map((id, j) => [id, j])), here = new Map(one.took.map((id, j) => [id, j])), put: Ref[] = [];
      for (const id of one.put) {
        const old = gone.get(id), last = put.at(-1);
        const ref: Ref = here.has(id) ? [1, key, here.get(id)!] : old ? [1, old[0], old[1]] : own.has(id) ? [1, own.get(id)!] : [1];
        const goesOn = last && last.length === ref.length && (last.length === 1 || (last.length === 2 ? last[1] + last[0] === ref[1] : last[1] === ref[1] && last[2]! + last[0] === ref[2]));
        if (goesOn) last[0]++; else put.push(ref);
      }
      one.took.forEach((id, j) => { gone.set(id, [key, j]); }); for (const id of one.put) gone.delete(id);
      const simple = !put.length || (put.length === 1 && put[0]!.length === 2 && put[0]![1] === 0);
      out.push({ key, kind: edit.kind, step: one.step.toJSON(), ...(simple ? {} : { put }) });
    });
    return out;
  }
  tools(more: Partial<Tools> = {}): Tools { return { name: () => this.name(), ...more }; }

  /** `all` for a page that closes: it has to give each token the name that it had. */
  waiting(edits: readonly Edit[], all = false): Waiting {
    prepare(edits); return { form: FORM, side: this.save(all ? null : edits.flatMap(({ op, near, named }) => [...namesIn(op), ...namesOf(near ?? undefined, named ?? undefined)])), edits: edits.map(({ key, kind, group, op, auto, repair, still, near, named }) => ({ key, kind, group, op: opToJSON(op), auto, ...(repair ? { repair } : {}), ...(still ? { still } : {}), ...(near ? { near } : {}), ...(named ? { named } : {}) })) };
  }
  /** What a page that closes must keep, so that `edits` find their places later. */
  private save(edits: readonly number[] | null): SavedSide {
    const names: [number, number][] = []; for (const id of this.text.ids) { const last = names.at(-1); if (last && last[0] + last[1] === id) last[1]++; else names.push([id, 1]); }
    const wanted = edits && new Set(edits);
    return { version: this.version, names, last: this.last, took: [...this.took].filter(([, ids]) => !wanted || ids.some((id) => wanted.has(id))).map(([key, ids]) => [key, [...ids]]) };
  }
  /** The side of a page that comes back, and what became of its own edits. `doc` is the newest text, and `commits` say where each token went since. */
  static restore(saved: SavedSide, commits: readonly Commit[], doc: PmNode, own: (key: string) => Edit | undefined, off?: ReadonlySet<Rule>): { side: Side; spans: ReadonlyMap<string, [Text, Text]> } {
    const ids = saved.names.flatMap(([from, n]) => Array.from({ length: n }, (_, i) => from + i)), side = Object.create(Side.prototype) as Side;
    side.took = new Map(saved.took); side.gone = new Map(saved.took.flatMap(([key, took]) => took.filter((id) => !ids.includes(id)).map((id): [number, [string, number]] => [id, [key, took.indexOf(id)]])));
    side.last = saved.last; side.version = saved.version; side.text = { ids, doc } as never;
    return { side, spans: side.take(commits, own, doc, off) };
  }
}
export interface SavedSide { version: number; names: [number, number][]; last: number; took: [string, number[]][] }
export type { Carried };
export { wentBy };
