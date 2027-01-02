import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import { type Range, type Spelling, spellsAnotherLink, spellsMark } from "./matches.js";
import type { AgentChange, Crossing, CutSpan, NamedFind } from "./messages.js";
import { type FoundQuote, findQuote, markerOf, occurrenceOf, textOf } from "./quotes.js";
import { EditRefused, type Run } from "./run.js";
import {
  covers,
  inlineIn,
  isInACell,
  keptOnSpace,
  type MarkedSpan,
  spansOver,
  type Textblock,
  type WrittenOver,
  writtenAsItsText,
} from "./spans.js";

const NOT_KNOWN: WrittenOver = { first: [], last: [], empty: false };
const ON_SPACE: ReadonlySet<Crossing> = new Set(["edge on space", "split on space"]);

export type Writes = (change: AgentChange, found: FoundQuote) => WrittenOver;

interface Place extends Textblock {
  readonly inACell: boolean;
}

interface Ranges {
  readonly named: Range;
  readonly removed: Range;
}

interface Crossed {
  readonly span: MarkedSpan;
  readonly crossing: Crossing;
  readonly written?: WrittenOver;
}

interface Kept {
  readonly own?: NamedFind;
  readonly blocked?: Crossed;
}

function around(range: Range, links: readonly Range[]): Range {
  return {
    from: Math.min(range.from, ...links.map(({ from }) => from)),
    to: Math.max(range.to, ...links.map(({ to }) => to)),
  };
}

function spanCrossed(
  place: Place,
  { named, removed }: Ranges,
  spelled: Spelling,
  written?: WrittenOver
): Crossed | undefined {
  for (const span of spansOver(place, named)) {
    const { mark } = span;
    const removesWhole = covers(removed, span);
    if (!removesWhole && writtenAsItsText(span)) {
      return { span, crossing: "link written as its text" };
    }
    const inside = covers(span, named);
    if (mark.type.name === "link" && removesWhole && spellsAnotherLink(spelled, mark, span)) {
      if (!covers(named, span)) return { span, crossing: "removed link" };
      return { span, crossing: inside ? "another link alone" : "another link" };
    }
    if (written === undefined) continue;
    const markup = spellsMark(spelled, mark.type.name, span);
    if (inside && !markup) continue;
    const onSpace = inside || markup;
    if (onSpace && keptOnSpace(place, span, named, written, textOf).length === 0) continue;
    if (covers(named, span) && writtenAsItsText(span)) continue;
    if (!onSpace) return { span, crossing: "edge" };
    return { span, crossing: inside ? "split on space" : "edge on space" };
  }
  return undefined;
}

function crossedSpan(
  place: Place,
  ranges: Ranges,
  spelled: Spelling,
  writes?: () => WrittenOver
): Crossed | undefined {
  if (writes === undefined) return spanCrossed(place, ranges, spelled);
  const crossed = spanCrossed(place, ranges, spelled, NOT_KNOWN);
  if (crossed === undefined) return undefined;
  const written = writes();
  if (!ON_SPACE.has(crossed.crossing)) return { ...crossed, written };
  const known = spanCrossed(place, ranges, spelled, written);
  return known && { ...known, written };
}

function markdownOver(run: Run, { mark }: MarkedSpan, range: Range, found: FoundQuote): string {
  if (mark.type.name === "strike_through") return "";
  let runs = inlineIn(found, range);
  for (const name of ["strong", "emphasis"]) {
    const type = run.schema.marks[name];
    const onAll = runs.every((each) => !each.isText || type.isInSet(each.marks) !== undefined);
    if (onAll && !spellsMark(found.spelled, name, found)) {
      runs = runs.map((each) => each.mark(type.removeFromSet(each.marks)));
    }
  }
  const [writing] = run.text.writeRuns([
    {
      blocks: [run.schema.nodes.paragraph.create(null, runs)],
      place: "inside",
      footnotes: run.request.footnotes,
    },
  ]);
  return writing.kind === "written" ? writing.markdown.replace(/\n$/, "") : "";
}

function spanOf(run: Run, { mark, runs, from, to }: MarkedSpan): CutSpan {
  return { mark: mark.toJSON(), text: textOf(runs), at: run.spanOf(from, to) };
}

function resolvedFind(
  run: Run,
  { quote, occurrence }: NamedFind,
  named: Range,
  byMarker: boolean
): FoundQuote | undefined {
  try {
    const found = findQuote(run, "find", quote, occurrence);
    const same = found.from === named.from && found.to === named.to;
    return same && found.byMarker === byMarker ? found : undefined;
  } catch (error) {
    if (error instanceof EditRefused) return undefined;
    throw error;
  }
}

function findKeeping(
  run: Run,
  quote: string,
  change: AgentChange,
  { named, removed, byMarker, place, writes }: Ranges & {
    readonly byMarker: boolean;
    readonly place: Place;
    readonly writes?: Writes;
  }
): Kept {
  const at = quote === "" ? undefined : occurrenceOf(run, quote, named, byMarker);
  if (at === undefined) return {};
  const counted = change.occurrence !== undefined || at.matches > 1;
  const own = { quote, ...(counted && { occurrence: at.occurrence }) };
  const found = resolvedFind(run, own, named, byMarker);
  if (found === undefined) return {};
  const asOwn = { ...change, find: quote, occurrence: own.occurrence };
  const written = writes && (() => writes(asOwn, found));
  const blocked = crossedSpan(place, { named, removed }, found.spelled, written);
  return blocked === undefined ? { own } : { blocked };
}

export function refuseCrossing(
  run: Run,
  change: AgentChange,
  found: FoundQuote,
  { removed, writes }: { readonly removed: Range; readonly writes?: Writes }
): void {
  const { byMarker, spelled } = found;
  const place = { ...found, inACell: isInACell(run, found.start) };
  const written = writes && (() => writes(change, found));
  const crossed = crossedSpan(place, { named: found, removed }, spelled, written);
  if (crossed === undefined) return;
  const links = spansOver(found, found).filter(({ mark }) => mark.type.name === "link");
  const cut = links.filter((link) => !covers(removed, link) && writtenAsItsText(link));
  const another =
    cut.length === 0
      ? undefined
      : links.find((link) => covers(removed, link) && spellsAnotherLink(spelled, link.mark, link));
  const first: Crossed =
    cut.length === 0
      ? crossed
      : { ...crossed, span: cut[0], crossing: "link written as its text" };
  const named = around(found, cut);
  const whole = { named, removed: around(removed, cut), byMarker, place, writes };
  const markdown = markdownOver(run, first.span, named, found);
  const text = textOf(inlineIn(found, named));
  const asText = cut.length > 0 && another === undefined && text !== markdown;
  const quote = change.find ?? "";
  const refusal = {
    kind: "find crosses span",
    quote,
    span: spanOf(run, first.span),
    crossing: first.crossing,
    cut: cut.map((each) => spanOf(run, each)),
    ...(another && { another: spanOf(run, another) }),
    writes: writes !== undefined,
  } as const;
  let blocked: Crossed | undefined;
  for (const [index, words] of (asText ? [text, markdown] : [markdown]).entries()) {
    const proposed = byMarker && words !== "" ? markerOf(quote) + words : words;
    const kept = findKeeping(run, proposed, change, whole);
    if (kept.own !== undefined) {
      const ownSpellsMarkup = index > 0 || another !== undefined;
      throw new EditRefused({ ...refusal, own: kept.own, ownSpellsMarkup, kept: [] });
    }
    blocked = kept.blocked;
  }
  const { span, crossing, written: over } = blocked ?? first;
  throw new EditRefused({
    ...refusal,
    ownSpellsMarkup: false,
    blocked: spanOf(run, span),
    blocking: crossing,
    kept: over === undefined ? [] : keptOnSpace(place, span, named, over, textOf),
  });
}
