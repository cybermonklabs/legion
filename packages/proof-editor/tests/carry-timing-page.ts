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
import { type CarryPlan, planCarry } from "../src/structural-carry";
import {
  ALIGNMENT_BOUND,
  alignTokens,
  alignTokensBanded,
  type TargetToken,
  type UnitToken,
} from "../src/structural-carry-alignment";
import { DeliberateDeleteLog, PendingMoveStore } from "../src/structural-carry-log";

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

/**
 * The fallback's whole `planCarry` on an item of `characters` letters: the page types KEPT in its
 * middle, and another writer that never saw it replaces the item with a copy whose first and last
 * characters differ, so the band's first width already takes more cells than `ALIGNMENT_BOUND`.
 * Each run builds the documents anew and times the one `planCarry` the replacement's apply runs;
 * no run goes untimed. Answers the unit's and the target's tokens and each run's time, and throws
 * unless the plan took the fallback once and carried KEPT.
 */
function fallback(
  characters: number,
  runs: number
): { readonly tokens: readonly [number, number]; readonly times: number[] } {
  const text = Array.from({ length: characters }, letters(11)).join("");
  const copy = `#${text.slice(1, characters - 1)}#`;
  let tokens: readonly [number, number] = [0, 0];
  const times: number[] = [];
  for (let run = 0; run < runs; run++) {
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
    const typed = firstList(page).get(0);
    const paragraph = typed instanceof Y.XmlElement ? typed.get(0) : undefined;
    const content = paragraph instanceof Y.XmlElement ? paragraph.get(0) : undefined;
    if (!(content instanceof Y.XmlText)) throw new Error("the page's item holds no text");
    content.insert(Math.floor(characters / 2), "KEPT");
    const peerList = firstList(peer);
    peer.transact(() => {
      peerList.delete(0, 1);
      peerList.insert(0, [serverItem(copy)]);
    });
    const own = new Set([page.clientID]);
    const log = new DeliberateDeleteLog(() => Date.now());
    const pending = new PendingMoveStore(() => Date.now());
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
    const fallbacks = plan?.fallbacks ?? [];
    if (elapsed === undefined || fallbacks.length !== 1) {
      throw new Error(`run ${run}: the plan took the fallback ${fallbacks.length} times, not once`);
    }
    const carried = (plan?.units ?? [])
      .flatMap((unit) => unit.runs)
      .flatMap((placed) => placed.content)
      .map((node) => (node.kind === "text" ? node.text : `<${node.nodeName}>`))
      .join("");
    if (carried !== "KEPT") throw new Error(`run ${run}: the plan carried "${carried}", not KEPT`);
    tokens = fallbacks[0];
    times.push(elapsed);
  }
  return { times, tokens };
}

/** What the page puts on `globalThis`. */
export interface CarryTimingPage {
  readonly carryTiming: {
    readonly band: typeof band;
    readonly fallback: typeof fallback;
    readonly full: typeof full;
  };
}

const page: CarryTimingPage = { carryTiming: { band, fallback, full } };
Object.assign(globalThis, page);
