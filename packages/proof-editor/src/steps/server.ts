import type { Node as PmNode } from "@milkdown/kit/prose/model";
import { Step } from "@milkdown/kit/prose/transform";
import { mend, namesFor, opOf, type Rescued, sound, type Why, wentBy } from "./carry";
import { differs, movedBy } from "./question";
import { carryAll, type Commit, type Edit, editOf, FORM, readEdits, Side, type Waiting, type Way, type Wire, wordsIn } from "./side";

/** What a server says of an edit that it put on a newer text itself. */
export interface Verdict { key: string; way?: Way; why?: Why; words?: string; rescued?: Rescued; aside?: number }

/**
 * Puts waiting edits on the newest text `doc`. Each one is made again from what its writer did, as its own page would do it. `since` are the steps after the version of `waiting`; their position maps are enough.
 * `known` gives what was said of an edit that came before, so that a batch that comes twice is put in once.
 */
export function mergeLate({ form, side: saved, edits: sent }: Waiting, since: readonly Commit[], doc: PmNode, known: (key: string) => Verdict | undefined, blockId?: () => string): { wire: Wire[]; verdicts: Verdict[] } {
  if (form !== FORM) return { wire: [], verdicts: sent.map(({ key, op }) => known(key) ?? { key, why: "no place", ...(wordsIn(op) ? { words: wordsIn(op) } : {}) }) };
  const all = readEdits(doc.type.schema, sent), own = new Map(all.map((edit) => [edit.key, edit])), there = new Set(since.map(({ key }) => editOf(key)));
  const { side } = Side.restore(saved, since, doc, (key) => own.get(key)), edits = all.filter(({ key }) => !known(key) && !there.has(key)), { outs, text } = carryAll(edits, side.text, side, side.tools({ blockId })), said = new Map<string, Verdict>();
  outs.forEach(({ done, why, words, rescued, aside, way }, i) => { const edit = edits[i]!; edit.done = done; said.set(edit.key, { key: edit.key, ...(way ? { way } : {}), ...(why ? { why } : {}), ...(words ? { words } : {}), ...(rescued ? { rescued } : {}), ...(aside ? { aside } : {}) }); });
  const mended = mend(edits, text, side.tools({ blockId })); if (mended.done.length) edits.push({ ...edits[0]!, key: `${edits[0]!.key}.ids`, done: mended.done });
  return { wire: side.wire(edits), verdicts: all.map(({ key }) => said.get(key) ?? known(key) ?? { key }) };
}

/** One text, and all its steps in one order. */
export class Server {
  log: Commit[] = [];
  /** What takes each step back. */
  private undone: Step[] = [];
  /** What became of each edit that the server merged, for a page that did not get the answer. */
  verdicts = new Map<string, Verdict>();
  constructor(public doc: PmNode) {}
  /** Takes all steps or none. They count only if they were made on the newest text. */
  offer(version: number, steps: readonly Wire[]): Commit[] | null {
    if (version !== this.log.length) return null;
    let doc = this.doc; const commits: Commit[] = [], undone: Step[] = [];
    for (const wire of steps) {
      const step = Step.fromJSON(doc.type.schema, wire.step as never), next = step.apply(doc);
      if (!next.doc) throw new Error(`The server refuses ${wire.key}: ${next.failed}`);
      undone.push(step.invert(doc)); doc = next.doc; if (!sound(doc)) throw new Error(`The server refuses ${wire.key}: the text would break the schema`);
      commits.push({ ...wire, map: wentBy(step) });
    }
    this.doc = doc; this.log.push(...commits); this.undone.push(...undone); return commits;
  }
  /** Edits that were made on an older text, on the newest one. None is sent back. */
  merge(waiting: Waiting, blockId?: () => string): { commits: Commit[]; verdicts: Verdict[] } {
    const { wire, verdicts } = mergeLate(waiting, this.mapsSince(waiting.side.version), this.doc, (key) => this.verdicts.get(key), blockId);
    for (const verdict of verdicts) this.verdicts.set(verdict.key, verdict); return { commits: wire.length ? this.offer(this.log.length, wire)! : [], verdicts };
  }
  since(version: number): Commit[] { return this.log.slice(version); }
  /** Without the text of the steps: only where each token went. The edits in `own` are those of the page that asks, and it does not know what became of them: their steps come too, with the text that they were put on. */
  mapsSince(version: number, own: ReadonlySet<string> = new Set()): Commit[] {
    const mine = (at: number) => at >= version && at < this.log.length && own.has(editOf(this.log[at]!.key)), before = new Map<number, unknown>(); let { doc } = this;
    for (let at = this.log.length - 1; at >= version && own.size; at--) { doc = this.undone[at]!.apply(doc).doc!; if (mine(at) && !mine(at - 1)) before.set(at, doc.toJSON()); }
    return this.log.slice(version).map(({ key, map, put, step }, i) => ({ key, map, ...(put ? { put } : {}), ...(mine(version + i) ? { step } : {}), ...(before.has(version + i) ? { before: before.get(version + i) } : {}) }));
  }
  /** An edit that was made on the text of an older version, as an agent's is. */
  edit(key: string, kind: string, version: number, base: PmNode, steps: readonly Step[], blockId?: () => string): { why?: Why; words?: string; rescued?: Rescued; /** How it came into the newest text, and what the comparison found. */ way?: Way; about?: string } {
    const side = Side.open(base, version), edits: Edit[] = []; let text = side.text;
    steps.forEach((step, i) => { const put = namesFor(step, text, side.tools()), from = text; text = from.put(step, put)!.text; edits.push({ key: `${key}.${i}`, kind, group: 0, op: opOf(step, from, put, side.next), done: [], auto: false, repair: false, on: { from, to: text, steps: [{ step, put }] } }); });
    const asked = [side.text, text] as const; side.take(this.since(version), () => undefined); let why: Why | undefined, words = "", rescued: Rescued | undefined;
    const all = carryAll(edits, side.text, side, side.tools({ blockId })); ({ text } = all); all.outs.forEach((out, i) => { edits[i]!.done = out.done; why ??= out.why; words += out.words ?? ""; rescued ??= out.rescued; });
    const about = differs(...asked, side.text, text, movedBy(edits.map(({ op }) => op)), !!rescued), { way } = all.outs[0]!; if (!words && (!why || why === "between" || why === "changed")) why = about ? (why ?? "otherwise") : undefined;
    const mended = mend(edits, text, side.tools({ blockId })); if (mended.done.length) edits.push({ ...edits[0]!, key: `${key}.ids`, done: mended.done });
    const wire = side.wire(edits); if (wire.length) this.offer(this.log.length, wire);
    return { ...(why ? { why } : {}), ...(words ? { words } : {}), ...(rescued ? { rescued } : {}), ...(way ? { way } : {}), ...(about ? { about } : {}) };
  }
}
