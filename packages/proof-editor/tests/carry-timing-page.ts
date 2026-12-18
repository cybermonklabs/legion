/**
 * The browser side of the structural carry's timing rows. Dispatch's `e2e/tools/carry-timing.ts`
 * takes this file's path (`CARRY_TIMING_PAGE`) and `CarryTimingPage` from
 * `@legion/proof-editor/testing`, bundles it with `Bun.build` and runs it in headless Chromium,
 * where it puts `carryTiming` on `globalThis`. Each of its functions builds one case's input, times
 * the carry's work on it with `performance.now()`, and answers each timed run's time in
 * milliseconds; each throws where its case did not run as the row needs. It is no row of
 * `bun test`; Dispatch's `e2e/__tests__/carry-timing.test.ts` imports it to count the runs it times.
 */

import * as Y from "yjs";
import type { ItemId } from "../src/item-ranges";
import { planCarry } from "../src/structural-carry";
import {
  ALIGNMENT_BOUND,
  alignTokens,
  alignTokensBanded,
  explainLogged,
  type Member,
  type TargetToken,
  type UnitToken,
} from "../src/structural-carry-alignment";
import { DeliberateDeleteLog } from "../src/structural-carry-log";
import { PendingMoveStore } from "../src/structural-carry-pending";
import type { LoggedPlace } from "../src/structural-carry-place";
import { marksKey } from "../src/structural-carry-read";
import type { CarryPlan } from "../src/structural-carry-types";

/** An alignment's input: the unit's tokens and the target's. */
interface Pair {
  readonly unit: UnitToken[];
  readonly target: TargetToken[];
}

/** The client of the unit's tokens, and the replacer, the client of the target's. */
const UNIT_CLIENT = 1;
const REPLACER = 2;

/** Lower-case letters from a linear congruential generator started at `seed`. */
function letters(seed: number): () => string {
  let state = seed;
  return () => {
    state = (state * 1_103_515_245 + 12_345) & 0x7fffffff;
    return String.fromCharCode(97 + (state % 26));
  };
}

/** Each of `runs` timed runs of `work`, after one run it does not time, whose answer it answers. */
export function timed<T>(
  runs: number,
  work: () => T
): { readonly answer: T; readonly times: number[] } {
  const answer = work();
  const times: number[] = [];
  for (let run = 0; run < runs; run++) {
    const start = performance.now();
    work();
    times.push(performance.now() - start);
  }
  return { answer, times };
}

/**
 * `m` unit tokens against `n` target tokens of one random text: the target is the text with every
 * 50th character and its last one changed, and the unit's first character is changed, so nothing
 * is common at either end. Every 7th unit token is the page's own.
 */
function fewDifferences(m: number, n: number): Pair {
  const text = Array.from({ length: Math.max(m, n) }, letters(7));
  return {
    target: text.slice(0, n).map((key, j) => ({
      client: REPLACER,
      clock: j,
      fresh: true,
      key: j % 50 === 0 || j === n - 1 ? "#" : key,
      length: 1,
      live: true,
      offset: j,
    })),
    unit: text.slice(0, m).map((key, i) => ({
      client: UNIT_CLIENT,
      clock: i,
      key: i === 0 ? "!" : key,
      length: 1,
      own: i % 7 === 0,
    })),
  };
}

/** `m` unit tokens and `n` target tokens of two independent random texts. */
function independent(m: number, n: number): Pair {
  const unitLetter = letters(11);
  const targetLetter = letters(29);
  return {
    target: Array.from({ length: n }, (_, j) => ({
      client: REPLACER,
      clock: j,
      fresh: true,
      key: targetLetter(),
      length: 1,
      live: true,
      offset: j,
    })),
    unit: Array.from({ length: m }, (_, i) => ({
      client: UNIT_CLIENT,
      clock: i,
      key: unitLetter(),
      length: 1,
      own: i % 7 === 0,
    })),
  };
}

/**
 * One alignment by the whole table (`alignTokens`) of `m` by `n` tokens that differ in a few
 * places, which the planner runs on an element whose (m + 1)·(n + 1) entries are within
 * `ALIGNMENT_BOUND`.
 */
function full(m: number, n: number, runs: number): number[] {
  if ((m + 1) * (n + 1) > ALIGNMENT_BOUND) {
    throw new Error(`${m} by ${n} tokens is above the bound, where the planner runs the band`);
  }
  const { target, unit } = fewDifferences(m, n);
  return timed(runs, () => alignTokens(unit, target, REPLACER)).times;
}

/**
 * The band's attempts (`alignTokensBanded`) on `m` by `n` tokens of two independent random texts,
 * above `ALIGNMENT_BOUND`: no band can align them, so the band widens until its cells would pass
 * the bound and answers undefined, and the planner takes the fallback.
 */
function band(m: number, n: number, runs: number): number[] {
  if ((m + 1) * (n + 1) <= ALIGNMENT_BOUND) {
    throw new Error(`${m} by ${n} tokens is within the bound, where the planner runs the table`);
  }
  const { target, unit } = independent(m, n);
  const { answer, times } = timed(runs, () =>
    alignTokensBanded(unit, target, REPLACER, ALIGNMENT_BOUND)
  );
  if (answer !== undefined) throw new Error(`the band aligned ${m} by ${n} tokens`);
  return times;
}

/** A list item `I` holding a paragraph `P` that reads `text`, as the server writes one. */
function serverItem(text: string): Y.XmlElement {
  const item = new Y.XmlElement("list_item");
  item.setAttribute("blockId", "I");
  const paragraph = new Y.XmlElement("paragraph");
  paragraph.setAttribute("blockId", "P");
  const content = new Y.XmlText();
  content.insert(0, text);
  paragraph.insert(0, [content]);
  item.insert(0, [paragraph]);
  return item;
}

/** The first list of `doc`. */
function firstList(doc: Y.Doc): Y.XmlElement {
  const list = doc.getXmlFragment("prosemirror").get(0);
  if (!(list instanceof Y.XmlElement)) throw new Error("the document holds no list");
  return list;
}

/** The text of `item`, a list item as `serverItem` writes one. */
function itemText(item: unknown): Y.XmlText {
  const paragraph = item instanceof Y.XmlElement ? item.get(0) : undefined;
  const content = paragraph instanceof Y.XmlElement ? paragraph.get(0) : undefined;
  if (!(content instanceof Y.XmlText)) throw new Error("the item holds no text");
  return content;
}

/** The item id of the character at `index` of `text`'s visible content. */
function characterId(text: Y.XmlText, index: number): ItemId {
  let at = index;
  for (let item = text._start; item !== null; item = item.right) {
    if (item.deleted || !(item.content instanceof Y.ContentString)) continue;
    if (at < item.length) return { client: item.id.client, clock: item.id.clock + at };
    at -= item.length;
  }
  throw new Error(`the text holds no character at ${index}`);
}

/** One replacement as `replaced` answers it. */
interface Replacement {
  readonly plan: CarryPlan | undefined;
  readonly elapsed: number;
  /** The replacing writer's text of its copy. */
  readonly copy: Y.XmlText;
}

/**
 * One replacement, its documents built anew: a server writes a list whose item reads `text`; the
 * page makes `edit` on its copy of the item's text in one local transaction, which its log of
 * deliberate deletes reads as the page's carry has it read; and another writer that never saw the
 * edit replaces the item with one that reads `copy`. Answers the one `planCarry` the
 * replacement's apply runs on the page, and its time.
 */
function replaced(text: string, copy: string, edit: (content: Y.XmlText) => void): Replacement {
  const server = new Y.Doc();
  server.clientID = 3;
  const list = new Y.XmlElement("bullet_list");
  list.setAttribute("blockId", "L");
  list.insert(0, [serverItem(text)]);
  server.getXmlFragment("prosemirror").insert(0, [list]);
  const seeded = Y.encodeStateAsUpdate(server);
  const page = new Y.Doc();
  page.clientID = 1;
  Y.applyUpdate(page, seeded);
  const peer = new Y.Doc();
  peer.clientID = 2;
  Y.applyUpdate(peer, seeded);
  const log = new DeliberateDeleteLog(() => Date.now());
  const pending = new PendingMoveStore(() => Date.now());
  const record = (transaction: Y.Transaction) => log.record(transaction, [], []);
  page.on("afterTransaction", record);
  page.transact(() => edit(itemText(firstList(page).get(0))));
  page.off("afterTransaction", record);
  const peerList = firstList(peer);
  peer.transact(() => {
    peerList.delete(0, 1);
    peerList.insert(0, [serverItem(copy)]);
  });
  const own = new Set([page.clientID]);
  let plan: CarryPlan | undefined;
  let elapsed: number | undefined;
  const listen = (transaction: Y.Transaction) => {
    if (transaction.local) return;
    const start = performance.now();
    plan = planCarry(transaction, own, log, pending);
    elapsed = performance.now() - start;
  };
  page.on("afterTransaction", listen);
  Y.applyUpdate(page, Y.encodeStateAsUpdate(peer, Y.encodeStateVector(page)));
  page.off("afterTransaction", listen);
  if (elapsed === undefined) throw new Error("the replacement's apply ran no planCarry");
  return { copy: itemText(peerList.get(0)), elapsed, plan };
}

/**
 * `count` letters of one random text with a `z` beside an equal one at its middle, and the index
 * of the second `z`, the one the page deletes. The equal `z` before it leaves its place among the
 * copy's letters to their order alone, so only `explainLogged`'s unique embedding of the copy into
 * the item's members, deleted letters included, explains the copy's second `z`.
 */
function twinned(count: number): { readonly text: readonly string[]; readonly deleted: number } {
  if ((count + 1) * (count + 1) > ALIGNMENT_BOUND) {
    throw new Error(`${count} by ${count} members is above the bound, where no embedding runs`);
  }
  const text = Array.from({ length: count }, letters(13));
  const deleted = Math.floor(count / 2);
  text[deleted - 1] = "z";
  text[deleted] = "z";
  return { deleted, text };
}

/**
 * `explainLogged` alone on an item of `count` letters (`twinned`) whose second `z` the page
 * deleted deliberately, against a copy of the item from a writer that never saw the delete, as
 * the planner reads them: `count - 1` unit tokens, `count` target tokens and `count` members, the
 * deleted `z` among them, so the embedding's table holds (count + 1)² entries. Timed as `full`
 * times the whole table, after the alignment's matches are read once. Throws unless it explains
 * the copy's second `z` alone, and explains nothing without the members.
 */
function embedding(count: number, runs: number): number[] {
  const { deleted, text } = twinned(count);
  const look = marksKey({});
  const members: Member[] = text.map((key, clock) => ({
    client: UNIT_CLIENT,
    clock,
    key,
    marks: look,
  }));
  const unit: UnitToken[] = members
    .filter(({ clock }) => clock !== deleted)
    .map(({ client, clock, key }) => ({ client, clock, key, length: 1, marks: look, own: false }));
  const target: TargetToken[] = text.map((key, clock) => ({
    client: REPLACER,
    clock,
    copyMarks: look,
    fresh: true,
    key,
    later: false,
    length: 1,
    live: true,
    marks: look,
    offset: clock,
  }));
  const id = (clock: number): ItemId => ({ client: UNIT_CLIENT, clock });
  const logged: LoggedPlace[] = [
    { after: id(deleted + 1), before: id(deleted - 1), content: "z", id: id(deleted), marks: look },
  ];
  const order = { children: [], hidden: [], origins: [] };
  const matches = alignTokens(unit, target, REPLACER);
  const explain = (known: readonly Member[] | undefined) =>
    explainLogged(unit, target, matches, REPLACER, logged, order, known, () => -1);
  const without = explain(undefined).map(({ at }) => at);
  if (without.length > 0) throw new Error(`without the members it explained [${without}]`);
  const { answer, times } = timed(runs, () => explain(members));
  const explained = answer.map(({ at }) => at);
  if (explained.length !== 1 || explained[0] !== deleted) {
    throw new Error(`it explained [${explained}], not the copy's second z at ${deleted}`);
  }
  return times;
}

/**
 * The whole `planCarry` on an item of `count` letters (`twinned`) whose second `z` the page
 * deleted deliberately, replaced by another writer that never saw the delete with a copy of the
 * item as it stood before it: the planner aligns the item by its whole table, (count) by
 * (count + 1) entries, and its evidence path places the deleted `z` by the embedding, (count + 1)²
 * entries. Each run builds the documents anew and times the one `planCarry` the replacement's
 * apply runs; no run goes untimed. Throws unless the plan took no fallback and deleted the copy's
 * second `z` alone.
 */
function evidence(count: number, runs: number): number[] {
  const { deleted, text } = twinned(count);
  const joined = text.join("");
  const times: number[] = [];
  for (let run = 0; run < runs; run++) {
    const { copy, elapsed, plan } = replaced(joined, joined, (content) =>
      content.delete(deleted, 1)
    );
    const fallbacks = plan?.fallbacks ?? [];
    if (fallbacks.length > 0) throw new Error(`run ${run}: the plan took the fallback`);
    const deletes = plan?.deletes ?? [];
    const want = characterId(copy, deleted);
    const [only] = deletes;
    if (
      deletes.length !== 1 ||
      only.kind !== "fresh-character" ||
      only.length !== 1 ||
      only.id.client !== want.client ||
      only.id.clock !== want.clock
    ) {
      throw new Error(`run ${run}: the plan deleted ${JSON.stringify(deletes)}, not the second z`);
    }
    times.push(elapsed);
  }
  return times;
}

/** The authorship mark the editor writes on what its person types, as Yjs holds its text. */
const AUTHORED = { proofAuthored: { by: "human:page", id: null } };

/**
 * The fallback's whole `planCarry` on an item of `characters` letters: the page types KEPT in its
 * middle, or, given `authored`, that many letters under the authorship mark, each of which the
 * plan looks for among the update's spare characters before it carries it; another writer that
 * never saw them replaces the item with a copy whose first and last characters differ, so the
 * band's first width already takes more cells than `ALIGNMENT_BOUND`. Each run builds the
 * documents anew and times the one `planCarry` the replacement's apply runs; no run goes untimed.
 * Answers the unit's and the target's tokens and each run's time, and throws unless the plan took
 * the fallback once and carried what the page typed, an authored letter with its mark.
 */
function fallback(
  characters: number,
  runs: number,
  authored?: number
): { readonly tokens: readonly [number, number]; readonly times: number[] } {
  const text = Array.from({ length: characters }, letters(11)).join("");
  const copy = `#${text.slice(1, characters - 1)}#`;
  const typed =
    authored === undefined ? "KEPT" : Array.from({ length: authored }, letters(17)).join("");
  const marks = authored === undefined ? undefined : AUTHORED;
  let tokens: readonly [number, number] = [0, 0];
  const times: number[] = [];
  for (let run = 0; run < runs; run++) {
    const { elapsed, plan } = replaced(text, copy, (content) =>
      content.insert(Math.floor(characters / 2), typed, marks)
    );
    const fallbacks = plan?.fallbacks ?? [];
    if (fallbacks.length !== 1) {
      throw new Error(`run ${run}: the plan took the fallback ${fallbacks.length} times, not once`);
    }
    const nodes = (plan?.units ?? [])
      .flatMap((unit) => unit.runs)
      .flatMap((placed) => placed.content);
    const carried = nodes
      .map((node) => (node.kind === "text" ? node.text : `<${node.nodeName}>`))
      .join("");
    if (carried !== typed) throw new Error(`run ${run}: the plan carried "${carried}"`);
    const unmarked = nodes.some((node) => node.kind !== "text" || !("proofAuthored" in node.marks));
    if (authored !== undefined && unmarked) {
      throw new Error(`run ${run}: the plan carried a letter without the authorship mark`);
    }
    tokens = fallbacks[0];
    times.push(elapsed);
  }
  return { times, tokens };
}

/** What the page puts on `globalThis`. */
export interface CarryTimingPage {
  readonly carryTiming: {
    readonly band: typeof band;
    readonly embedding: typeof embedding;
    readonly evidence: typeof evidence;
    readonly fallback: typeof fallback;
    readonly full: typeof full;
  };
}

const page: CarryTimingPage = { carryTiming: { band, embedding, evidence, fallback, full } };
Object.assign(globalThis, page);
