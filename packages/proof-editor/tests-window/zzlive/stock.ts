import { Selection } from "@milkdown/kit/prose/state";
import { Mapping, type Step } from "@milkdown/kit/prose/transform";
import { type Done, doStep, mapOf, namesFor, RULES, type Rule, Text } from "./carry";
import { Page } from "./page";
import { type Commit, type Edit, editOf } from "./side";

/** The library keeps this to itself. */
const mirrorOf = (mapping: Mapping) => (mapping as unknown as { mirror?: number[] }).mirror;
/** What the library does not have: every rule but the one that knows a page's own steps when they come back. */
export const STOCK: ReadonlySet<Rule> = new Set(RULES.filter((rule) => rule !== "twice"));
/**
 * The library's own method, for comparison. A waiting step goes through the position maps of the steps before it, as in prosemirror-collab, and is dropped where it does not fit.
 * Undo takes the inverse of a step through the maps of all that came after it, as in prosemirror-history. A move is a deletion and an insertion.
 */
export class StockPage extends Page {
  // A plugin can already add a step while the page's own constructor runs, so no field may be set again after it.
  declare private _trail?: Mapping; declare private _places?: Map<Done, number>;
  private get trail(): Mapping { return (this._trail ??= new Mapping()); }
  private set trail(to: Mapping) { this._trail = to; }
  private get places(): Map<Done, number> { return (this._places ??= new Map()); }
  private set places(to: Map<Done, number>) { this._places = to; }
  protected override add(...args: Parameters<Page["add"]>): void {
    super.add(...args); const done = this.edits.at(-1)!.done[0]!;
    this.trail.appendMap(done.step.getMap()); this.places.set(done, this.trail.maps.length - 1);
  }
  protected override replay(server: Text, edits: readonly Edit[], old: readonly Edit[], commits: readonly Commit[]): ReturnType<Page["replay"]> {
    const steps = old.flatMap((edit) => edit.done), n = steps.length, base = this.trail.maps.length, inverse = (i: number) => base + n - 1 - i, trail = new Mapping(this.trail.maps.slice(), mirrorOf(this.trail)?.slice()), places = new Map(this.places);
    for (let i = n - 1; i >= 0; i--) trail.appendMap(steps[i]!.inverse.getMap(), this.places.get(steps[i]!));
    for (const commit of commits) {
      const own = old.find((edit) => edit.key === editOf(commit.key))?.done[Number(commit.key.slice(commit.key.lastIndexOf("/") + 1))], i = own ? steps.indexOf(own) : -1;
      trail.appendMap(mapOf(commit.map), i < 0 ? undefined : inverse(i)); if (own) places.set(own, trail.maps.length - 1);
    }
    let text = server; const all: Step[] = [], keep: (() => void)[] = [];
    for (const edit of edits) {
      const done: Done[] = [];
      for (const one of edit.done) {
        const i = steps.indexOf(one), step = one.step.map(trail.slice(inverse(i) + 1)), next = step && doStep(step, text, namesFor(step, text, this.tools()), this.side.next); places.delete(one); if (!next) continue;
        trail.appendMap(next.done.step.getMap(), inverse(i)); places.set(next.done, trail.maps.length - 1); text = next.text; done.push(next.done); all.push(next.done.step);
      }
      keep.push(() => { edit.done = done; });
    }
    return { text, steps: all, keep: () => { this.trail = trail; this.places = places; for (const one of keep) one(); } };
  }
  override back(from: Edit[][], to: Edit[][]): boolean {
    let event: Edit[] | undefined; do event = from.pop(); while (event && !event.some((edit) => edit.done.some((one) => this.places.has(one)))); if (!event) return false;
    const tr = this.view.state.tr, kind = this.kind, { undone } = this; this.begin(`undo ${event[0]!.kind}`); this.done.pop();
    for (const edit of [...event].reverse()) for (const one of [...edit.done].reverse()) {
      const at = this.places.get(one); if (at === undefined) continue;
      const map = new Mapping(this.trail.maps.concat(tr.mapping.maps), mirrorOf(this.trail)), step = one.inverse.map(map.slice(at + 1)); if (step) tr.maybeStep(step);
    }
    const made = this.edits.length; if (tr.steps.length) this.view.dispatch(tr.setSelection(Selection.near(tr.doc.resolve(Math.min(tr.doc.content.size, this.view.state.selection.head)))));
    to.push(this.edits.slice(made)); this.undone = undone; this.kind = kind; return true;
  }
}
