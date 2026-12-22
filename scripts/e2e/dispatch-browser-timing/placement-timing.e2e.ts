/** @stack real two readers share one document's live room: one types while the other's page times
 *  every callback of the margin's placement work */
// The block-place timing's timed rows, run by the dispatch-browser-timing driver alone:
// job-browser.sh copies this file into the measured checkout's packages/dispatch/e2e/ and runs it
// there, so its imports are that directory's. It is not a row of the browser suite and asserts no
// bound: analyze.mjs reads each row's `OBS timed.<mode>` line.
// Each row opens the 1804-block document of `selection-in-view-cost.e2e.ts` and
// `block-places.e2e.ts` in two readers, holds a caret or Mod+A in one, and times, for each of the
// twenty characters the other types, every placement callback the page runs, both card-stack
// passes included on a timed dashboard (time-card-stack.cjs).
import { createIssue, createProject } from "./api";
import { bigDocument, FIRST, LAST, TYPED } from "./big-document";
import { documentEditor, openSpec, placeCaret } from "./editor";
import { frameAndTask } from "./focus";
import { median } from "./shard-split";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

/** Times, with `performance.now`, every callback of the margin's placement work as the page runs
 *  it, whichever build: a ResizeObserver or MutationObserver callback whose source calls
 *  `.changed()` (block-places.ts's size and DOM watchers, whose size callback runs `publish`, and
 *  with it the card stacks' report pass), and an animation-frame callback whose source calls
 *  `.settle()` (block-places.ts's frame) or `withdrawPlacements` (a frame that reads the placements:
 *  the older frame, which reads every block, and the editor reader's frame in `LiveDocumentBody`,
 *  which calls `readPlacements()` and publishes or reports what it read, whose own ResizeObserver
 *  and fragment observer only schedule that frame). Minifying keeps property names, so the source
 *  text names them in any of these builds.
 *  While one runs, `__placementTimedDepth` is above zero, so a card-stack pass that a timed dashboard
 *  records inside it (`__cardStackWork`, time-card-stack.cjs) is marked nested and counted once. */
function timePlacementWork(): void {
  type Timed = { kind: string; ms: number };
  const times: Timed[] = [];
  const w = window as unknown as { placementWork: Timed[]; __placementTimedDepth?: number };
  w.placementWork = times;
  const wrap = <F extends (...args: never[]) => unknown>(kind: string, callback: F): F =>
    ((...args: never[]) => {
      w.__placementTimedDepth = (w.__placementTimedDepth ?? 0) + 1;
      const start = performance.now();
      try {
        return callback(...args);
      } finally {
        times.push({ kind, ms: performance.now() - start });
        w.__placementTimedDepth = (w.__placementTimedDepth ?? 1) - 1;
      }
    }) as F;
  const OriginalResize = window.ResizeObserver;
  window.ResizeObserver = class extends OriginalResize {
    constructor(callback: ResizeObserverCallback) {
      super(String(callback).includes(".changed()") ? wrap("resize", callback) : callback);
    }
  };
  const OriginalMutation = window.MutationObserver;
  window.MutationObserver = class extends OriginalMutation {
    constructor(callback: MutationCallback) {
      super(String(callback).includes(".changed()") ? wrap("mutation", callback) : callback);
    }
  };
  const frame = window.requestAnimationFrame.bind(window);
  window.requestAnimationFrame = (callback: FrameRequestCallback) => {
    const text = String(callback);
    if (text.includes(".settle()")) return frame(wrap("frame-settle", callback));
    if (text.includes("withdrawPlacements")) return frame(wrap("frame-read", callback));
    return frame(callback);
  };
}

type Work = { kind: string; ms: number; nested?: boolean };
type PerChar = { total: number; kinds: Record<string, number>; nestedCard: Record<string, number> };

/** Every timed callback so far: the observers and frames, then each card-stack pass of a timed
 *  build, its kind prefixed `card-`. */
function readWork(page: Page): Promise<{ placement: Work[]; card: Work[] }> {
  return page.evaluate(() => {
    const w = window as unknown as {
      placementWork: Work[];
      __cardStackWork?: Work[];
    };
    return { placement: w.placementWork.slice(), card: (w.__cardStackWork ?? []).slice() };
  });
}

/** One remote character's placement work: the timed callbacks, plus each card-stack pass that ran
 *  outside them, which nothing else counted. A nested pass is already inside a callback's time,
 *  and is listed apart, by kind, so the report shows what the two card-stack passes cost. */
function charWork(placement: Work[], card: Work[]): PerChar {
  const kinds: Record<string, number> = {};
  const nestedCard: Record<string, number> = {};
  let total = 0;
  for (const item of placement) {
    kinds[item.kind] = (kinds[item.kind] ?? 0) + item.ms;
    total += item.ms;
  }
  for (const item of card) {
    const kind = `card-${item.kind}`;
    if (item.nested) {
      nestedCard[kind] = (nestedCard[kind] ?? 0) + item.ms;
    } else {
      kinds[kind] = (kinds[kind] ?? 0) + item.ms;
      total += item.ms;
    }
  }
  return { total, kinds, nestedCard };
}

/** Lets the page go quiet before a row times it: its fonts load, then thirty frames pass, each
 *  with the task after it, so the first character's work is its own. The task is a message posted
 *  on a MessageChannel from the frame's callback, which the page runs after the frame, as it would
 *  a timer's, with no timer and no duration. */
async function settleFrames(page: Page): Promise<void> {
  await page.evaluate(async () => {
    await document.fonts.ready;
    const channel = new MessageChannel();
    try {
      for (let frame = 0; frame < 30; frame += 1) {
        const { promise, resolve } = Promise.withResolvers<void>();
        channel.port1.onmessage = () => resolve();
        requestAnimationFrame(() => channel.port2.postMessage(undefined));
        await promise;
      }
    } finally {
      channel.port1.close();
    }
  });
}

/** Types TYPED one character at a time in `other`, waits for each to reach `page` and settle,
 *  and answers each character's placement work. */
async function timeCharacters(
  page: Page,
  other: Page,
  expected: (typed: string) => string
): Promise<PerChar[]> {
  const editor = documentEditor(page);
  const perChar: PerChar[] = [];
  let typed = "";
  for (const character of TYPED) {
    const before = await readWork(page);
    await other.keyboard.type(character);
    typed += character;
    await expect(editor).toContainText(expected(typed), { timeout: 60_000 });
    await frameAndTask(page);
    await frameAndTask(page);
    await frameAndTask(page);
    const after = await readWork(page);
    perChar.push(
      charWork(after.placement.slice(before.placement.length), after.card.slice(before.card.length))
    );
  }
  return perChar;
}

function summary(perChar: PerChar[]) {
  const totals = perChar.map((c) => c.total);
  return {
    medianMs: median(totals),
    maxMs: Math.max(...totals),
    meanMs: totals.reduce((a, b) => a + b, 0) / totals.length,
    perChar,
  };
}

for (const mode of ["caret", "select-all"] as const) {
  // SLOW(>=2s): two readers open a 1804-block document; twenty remote characters, each timed.
  test(`timed ${mode}`, async ({ browser, page }) => {
    test.setTimeout(240_000);
    await page.addInitScript(timePlacementWork);
    await createProject({ key: "CORE", name: "CORE" });
    const issue = await createIssue({ project: "CORE", spec: bigDocument(), title: "Timed" });
    const editor = documentEditor(page);
    const bob = await asUser(browser, "bob");
    try {
      const other = await bob.newPage();
      await Promise.all([openSpec(page, issue.key, LAST), openSpec(other, issue.key, LAST)]);
      await placeCaret(other, "after", LAST);
      await placeCaret(page, "after", FIRST);
      if (mode === "select-all") await page.keyboard.press("ControlOrMeta+a");
      await expect(editor).toBeFocused();
      await settleFrames(page);
      const perChar = await timeCharacters(page, other, (typed) => `${LAST}${typed}`);
      console.log(`OBS timed.${mode} ${JSON.stringify(summary(perChar))}`);
      // A build whose observer and frame callbacks no longer match the source text above would be
      // timed as its card-stack passes alone, so each character must have timed one of them.
      expect(
        perChar.every((c) =>
          Object.keys(c.kinds).some((kind) => /^(resize|mutation|frame-)/.test(kind))
        ),
        "each character timed an observer or frame callback of the placement work"
      ).toBe(true);
    } finally {
      await bob.close();
    }
  });
}
