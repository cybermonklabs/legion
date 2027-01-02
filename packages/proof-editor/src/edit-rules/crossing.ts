import type { Mark, Node as ProseMirrorNode } from "@milkdown/prose/model";
import { type Range, type Spelling, spellsAnotherLink, spellsMark } from "./matches.js";
import type { AgentChange, Crossing, CutSpan, NamedFind } from "./messages.js";
import { type FoundQuote, findQuote, markerOf, occurrenceOf, textOf } from "./quotes.js";
import { EditRefused, type Run } from "./run.js";

const ADDRESS = /^[A-Za-z][A-Za-z0-9+.-]{1,32}:[^\x00-\x20<>]*$/;
const WEB_ADDRESS = /^www\..+$/is;
const MAIL_ADDRESS =
  /^[\w.!#$%&'*+/=?^`{|}~-]+@[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$/;
const BARE_MAIL_ADDRESS = /^[\w.+-]+@[\w-]+(?:\.[\w-]+)*\.[\w-]*[A-Za-z]$/;

interface LinkSpan extends Range {
  readonly mark: Mark;
  readonly runs: readonly ProseMirrorNode[];
}

interface Crossed {
  readonly link: LinkSpan;
  readonly crossing: Crossing;
}

type Place = Pick<FoundQuote, "block" | "start">;

function covers(outer: Range, inner: Range): boolean {
  return outer.from <= inner.from && inner.to <= outer.to;
}

function around(range: Range, links: readonly Range[]): Range {
  return {
    from: Math.min(range.from, ...links.map(({ from }) => from)),
    to: Math.max(range.to, ...links.map(({ to }) => to)),
  };
}

function linksOver({ block, start }: Place, range: Range): readonly LinkSpan[] {
  const links: (Range & { to: number; mark: Mark; runs: ProseMirrorNode[] })[] = [];
  let pos = start;
  for (const run of block.children) {
    const from = pos;
    pos += run.nodeSize;
    const mark = run.marks.find(({ type }) => type.name === "link");
    if (mark === undefined) continue;
    const last = links.at(-1);
    if (last !== undefined && last.to === from && last.mark.eq(mark)) {
      last.to = pos;
      last.runs.push(run);
    } else {
      links.push({ from, to: pos, mark, runs: [run] });
    }
  }
  return links.filter(({ from, to }) => range.from < to && from < range.to);
}

function writtenAsItsText({ mark, runs }: LinkSpan): boolean {
  const { href, title } = mark.attrs as { readonly href: string; readonly title?: string | null };
  if (title || !runs.every((run) => run.isText)) return false;
  const text = runs.map((run) => run.text).join("");
  if (href === text) return ADDRESS.test(text);
  if (href === `http://${text}`) return WEB_ADDRESS.test(text);
  return href === `mailto:${text}` && (MAIL_ADDRESS.test(text) || BARE_MAIL_ADDRESS.test(text));
}

function crossedLink(
  place: Place,
  named: Range,
  removed: Range,
  spelled: Spelling
): Crossed | undefined {
  for (const link of linksOver(place, named)) {
    const whole = covers(removed, link);
    if (!whole && writtenAsItsText(link)) return { link, crossing: "link written as its text" };
    if (!whole || !spellsAnotherLink(spelled, link.mark, link)) continue;
    if (!covers(named, link)) return { link, crossing: "removed link" };
    return { link, crossing: covers(link, named) ? "another link alone" : "another link" };
  }
  return undefined;
}

function inlineIn({ block, start }: Place, { from, to }: Range): readonly ProseMirrorNode[] {
  return block.cut(from - start, to - start).children;
}

function markdownOver(run: Run, place: Place, range: Range, found: FoundQuote): string {
  let runs = inlineIn(place, range);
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

function spanOf(run: Run, { mark, runs, from, to }: LinkSpan): CutSpan {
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
  { occurrence }: AgentChange,
  { named, removed, byMarker }: { named: Range; removed: Range; byMarker: boolean }
): { readonly own?: NamedFind; readonly blocked?: Crossed } {
  const at = quote === "" ? undefined : occurrenceOf(run, quote, named, byMarker);
  if (at === undefined) return {};
  const counted = occurrence !== undefined || at.matches > 1;
  const own = { quote, ...(counted && { occurrence: at.occurrence }) };
  const found = resolvedFind(run, own, named, byMarker);
  if (found === undefined) return {};
  const blocked = crossedLink(found, named, removed, found.spelled);
  return blocked === undefined ? { own } : { blocked };
}

export function refuseCrossing(run: Run, change: AgentChange, found: FoundQuote): void {
  const { block, start, byMarker, spelled } = found;
  const removed = byMarker ? { from: start, to: start + block.content.size } : found;
  const crossed = crossedLink(found, found, removed, spelled);
  if (crossed === undefined) return;
  const links = linksOver(found, found);
  const cut = links.filter((link) => !covers(removed, link) && writtenAsItsText(link));
  const another =
    cut.length === 0
      ? undefined
      : links.find((link) => covers(removed, link) && spellsAnotherLink(spelled, link.mark, link));
  const { link, crossing }: Crossed =
    cut.length === 0 ? crossed : { link: cut[0], crossing: "link written as its text" };
  const whole = { named: around(found, cut), removed: around(removed, cut), byMarker };
  const markdown = markdownOver(run, found, whole.named, found);
  const text = textOf(inlineIn(found, whole.named));
  const asText = cut.length > 0 && another === undefined && text !== markdown;
  const quote = change.find ?? "";
  const refusal = {
    kind: "find crosses span",
    quote,
    span: spanOf(run, link),
    crossing,
    cut: cut.map((each) => spanOf(run, each)),
    ...(another && { another: spanOf(run, another) }),
    kept: [],
    writes: false,
  } as const;
  let blocked: Crossed | undefined;
  for (const [index, words] of (asText ? [text, markdown] : [markdown]).entries()) {
    const proposed = byMarker && words !== "" ? markerOf(quote) + words : words;
    const kept = findKeeping(run, proposed, change, whole);
    if (kept.own !== undefined) {
      const ownSpellsMarkup = index > 0 || another !== undefined;
      throw new EditRefused({ ...refusal, own: kept.own, ownSpellsMarkup });
    }
    blocked = kept.blocked;
  }
  blocked ??= { link, crossing };
  throw new EditRefused({
    ...refusal,
    ownSpellsMarkup: false,
    blocked: spanOf(run, blocked.link),
    blocking: blocked.crossing,
  });
}
