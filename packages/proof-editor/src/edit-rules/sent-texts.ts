import { withBlockIds } from "../editor/schema/block-ids.js";
import { labelKey } from "../piece-reader.js";
import type { Reading } from "../server-text.js";
import { blockBoundary, findAnchor, requireWholeBlockAt } from "./anchors.js";
import { refusedIn } from "./fragment.js";
import type { AgentChange, Change, Need } from "./messages.js";
import { findQuote } from "./quotes.js";
import { EditRefused, Lacking, type Run } from "./run.js";
import { eachBlock } from "./writing.js";

function isAgentChange(change: Change): change is AgentChange {
  return change.op !== "accept" && change.op !== "reject";
}

function textsOf({ op, markdown, with: words }: AgentChange): readonly string[] {
  return [markdown, op === "replace" ? undefined : words].flatMap((text) => text || []);
}

function readAlone({ text }: Run, markdown: string): Reading {
  return text.readPieces([{ markdown, place: "opening", source: "sent" }])[0];
}

function labelsDefined({ blocks }: Reading): readonly string[] {
  const labels: string[] = [];
  for (const block of blocks) {
    eachBlock(block, ({ type, attrs }) => {
      if (type.name === "footnote_definition") labels.push(attrs.label);
    });
  }
  return labels;
}

function idsNamed({ block, after, before, into }: AgentChange): readonly string[] {
  const anchors = [after, before, into].flatMap((anchor) =>
    anchor?.startsWith("block:") ? anchor.slice("block:".length) : []
  );
  return [...anchors, block ?? ""].filter((id) => id !== "");
}

function needsOf(ask: () => unknown): readonly Need[] {
  try {
    ask();
    return [];
  } catch (error) {
    if (error instanceof Lacking) return error.needs;
    if (error instanceof EditRefused) return [];
    throw error;
  }
}

function wordsLacking(run: Run, { find, after, before, occurrence }: AgentChange) {
  return [find, after, before].flatMap((quote): readonly string[] => {
    if (!quote || quote === "start" || quote === "end" || quote.startsWith("block:")) return [];
    if (quote.startsWith("heading:")) {
      const title = quote.slice("heading:".length);
      return title === "" || run.request.words.includes(title) ? [] : [title];
    }
    const needs = needsOf(() => findQuote(run, "find", quote, occurrence));
    return needs.flatMap((need) => (need.is === "blocks with words" ? need.words : []));
  });
}

function requireHeldBlock(run: Run, id: string): void {
  const held = run.block(id);
  if (held !== undefined) requireWholeBlockAt(run, held.pos);
}

function requirePlaceBeside(run: Run, change: AgentChange): void {
  const anchor = findAnchor(run, change);
  if (anchor.edge) return;
  const { holder } = blockBoundary(run, anchor);
  if (holder !== undefined) {
    requireWholeBlockAt(run, holder);
    return;
  }
  const given = new Set<number>();
  run.doc.forEach((_, pos) => {
    given.add(run.pathTo(pos)[0]);
  });
  const seat = run.pathTo(anchor.from)[0] + (anchor.field === "after" ? 1 : -1);
  const isHeld = seat >= 0 && seat < run.request.blockCount;
  if (isHeld && !given.has(seat)) throw new Lacking({ is: "blocks", at: [seat] });
}

function placesLacking(run: Run, change: AgentChange): readonly Need[] {
  const { op, block, into } = change;
  const places = [
    ...(op === "move" && block ? [() => requireHeldBlock(run, block)] : []),
    ...(into ? [() => requireHeldBlock(run, into.slice("block:".length))] : []),
    ...(op === "move" || op === "insert" ? [() => requirePlaceBeside(run, change)] : []),
  ];
  return places.flatMap(needsOf).filter(({ is }) => is === "blocks");
}

function lacksTheDocument(run: Run, changes: readonly AgentChange[]): boolean {
  return changes
    .flatMap(idsNamed)
    .some((id) => needsOf(() => run.block(id)).some(({ is }) => is === "document"));
}

function lackingNeeds(
  run: Run,
  changes: readonly AgentChange[],
  written: readonly string[]
): readonly Need[] {
  if (lacksTheDocument(run, changes)) return [{ is: "document" }];
  const { heldIds } = run.request;
  const named = [...changes.flatMap(idsNamed), ...written];
  const ids = [...new Set(named)].filter((id) => !Object.hasOwn(heldIds, id));
  const words = [...new Set(changes.flatMap((change) => wordsLacking(run, change)))];
  const anchors = changes.flatMap(({ after, before }) => [after, before]);
  const places = [
    ...changes.flatMap((change) => placesLacking(run, change)),
    ...(["start", "end"] as const).flatMap((side) =>
      anchors.includes(side) ? needsOf(() => run.edge(side)) : []
    ),
  ];
  const seats = new Set(places.flatMap((need) => (need.is === "blocks" ? need.at : [])));
  const at = [...seats].sort((one, other) => one - other);
  return [
    ...(ids.length > 0 ? [{ is: "count of ids", ids } as const] : []),
    ...(words.length > 0 ? [{ is: "blocks with words", words } as const] : []),
    ...(at.length > 0 ? [{ is: "blocks", at } as const] : []),
  ];
}

function freshIdsLacking(run: Run, texts: readonly string[]): readonly Need[] {
  const { schema, request } = run;
  let count = 0;
  for (const text of texts) {
    const { blocks } = readAlone(run, text);
    withBlockIds(schema.topNodeType.create(null, blocks), () => `${count++}`);
  }
  return count > request.freshIds.length ? [{ is: "fresh ids", count }] : [];
}

export function readSentTexts(run: Run): void {
  const changes = run.request.changes.filter(isAgentChange);
  const texts = changes.flatMap(textsOf);
  const labels = new Map<string, string>();
  const ids: string[] = [];
  for (const text of texts) {
    const mayDefine = text.includes("[^");
    if (!mayDefine && (run.whole || !text.includes(":::"))) continue;
    const reading = readAlone(run, text);
    if (refusedIn(reading) !== undefined) continue;
    for (const label of labelsDefined(reading)) {
      if (!labels.has(labelKey(label))) labels.set(labelKey(label), label);
    }
    ids.push(...reading.source.flatMap(({ id }) => id ?? []));
  }
  run.labels = [...labels.values()];
  if (run.whole) return;
  const [first, ...others] = lackingNeeds(run, changes, ids);
  if (first !== undefined) throw new Lacking(first, ...others, ...freshIdsLacking(run, texts));
}
