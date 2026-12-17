// c-output-durability's served rows whose fault is the bridge's own sync, on the seam bridge.
import { statSync } from "node:fs";
import type { RowContext } from "./served-rows-run";
import { check, sleep, token } from "./served-rows-stack";
import type { LiveView, RowState } from "./served-rows-view";

export const TAKEN_UNSAVED =
  "Taken by the session; its transcript record is not saved yet. It was not sent again.";
export const NOT_YET_KNOWN =
  "Claude Code cannot tell whether this message reached the session. It may already have arrived, so it was not sent again. If you send it again, it may run twice.";

/** Whether `text` reads as a Send whose take's row is not saved: taken but not yet saved where
 *  its echo proved the take, else not yet known. */
function unsaved(text: string): boolean {
  return text.includes(TAKEN_UNSAVED) || text.includes(NOT_YET_KNOWN);
}

/** The text of each element of Dispatch's Agents page that holds `t`, the cards of the Sends that
 *  name it among them, read in a page of its own. */
async function agentsCards(view: LiveView, t: string): Promise<string[]> {
  const page = await view.page.context().newPage();
  try {
    await page.goto(new URL("/agents", view.page.url()).toString(), {
      waitUntil: "domcontentloaded",
    });
    await page.waitForTimeout(5000);
    return await page.evaluate(
      (t) =>
        [...document.querySelectorAll("article, li, section")]
          .filter((element) => (element.textContent ?? "").includes(t))
          .map((element) => (element as HTMLElement).innerText),
      t
    );
  } finally {
    await page.close();
  }
}

/** Reads F's live row and Dispatch's attempt until the row reads unsaved or `capMs` passes,
 *  keeping every write receipt Dispatch showed meanwhile in `receipts`. */
async function watchUnsaved(
  ctx: RowContext,
  view: LiveView,
  id: string,
  receipts: Set<string>,
  capMs: number,
  what: string
): Promise<RowState | undefined> {
  return view
    .until(
      what,
      async () => {
        const attempt = await ctx.dispatch.latest(id);
        receipts.add(String(attempt?.write_receipt ?? "none"));
        const row = await view.rowOf(id);
        return row !== undefined && unsaved(row.text) ? row : undefined;
      },
      capMs
    )
    .catch(() => undefined);
}

/**
 * Transcript-sync's display part, a merge gate: every fsync the bridge makes of the transcript
 * fails, from before F is sent and across a restart. F is taken by its echo, so F's live row and
 * its card on the Agents page read "Taken by the session; its transcript record is not saved yet.
 * It was not sent again." (else the not-yet-known text), before and after the restart, never
 * Delivered (Dispatch never holds a written receipt), and F runs once.
 */
export async function transcriptSyncDisplay(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored({
    seam: { name: "transcript: each fsync of the transcript and its directories fails" },
  });
  await session.seamMode("transcript", "fail");
  const f = token("F");
  const sent = await view.send(`Transcript-sync row F: reply with ${f}.`);
  await ctx.answeredAndDrawn(view, f);
  const receipts = new Set<string>();
  const before = await watchUnsaved(
    ctx,
    view,
    sent.id,
    receipts,
    90_000,
    "F's row to read taken, its record not saved"
  );
  const cardsBefore = await agentsCards(view, f);
  await view.shot("taken-unsaved");
  await session.relaunch("crash");
  await view.reload();
  await sleep(5000);
  const after = await watchUnsaved(
    ctx,
    view,
    sent.id,
    receipts,
    90_000,
    "F's row to read taken after the restart"
  );
  const cardsAfter = await agentsCards(view, f);
  await sleep(10_000);
  receipts.add(String((await ctx.dispatch.latest(sent.id))?.write_receipt ?? "none"));
  await view.shot("taken-unsaved-restarted");
  const requests = ctx.provider.carrying(f).filter((request) => !request.toolResult).length;
  ctx.facts.before = before;
  ctx.facts.after = after;
  ctx.facts.cards = { before: cardsBefore, after: cardsAfter };
  ctx.facts.receipts = [...receipts];
  ctx.facts.requests = requests;
  ctx.facts.userRows = session.userRows(f).length;
  check(before !== undefined, "F's live row reads taken, its transcript record not saved", {
    before,
  });
  check(
    cardsBefore.some(unsaved),
    "F's card on the Agents page reads taken, its transcript record not saved",
    cardsBefore
  );
  check(
    after !== undefined && cardsAfter.some(unsaved),
    "after the restart F's row and card still read so",
    {
      after,
      cardsAfter,
    }
  );
  check(!receipts.has("written"), "F never reads Delivered: Dispatch holds no written receipt", {
    receipts: [...receipts],
  });
  check(
    requests === 1 && session.userRows(f).length === 1,
    "F runs once, before and after the restart",
    { requests, userRows: session.userRows(f).length }
  );
}

/**
 * Rewrite-sync's display part, a merge gate: every fsync the bridge makes of the transcript fails
 * and the seam bridge rewrites the journal every 16 appends. F is taken by its echo; later Sends
 * drive rewrites. Across each rewrite and a restart, the journal keeps F's take, F's row keeps the
 * taken-but-not-saved text (else the not-yet-known text), Dispatch never holds a written receipt
 * of F, and F runs once.
 */
export async function rewriteSyncDisplay(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored({
    seam: {
      name: "transcript: each fsync of the transcript fails; the journal rewrites itself every 16 appends",
      rewriteEvery: 16,
    },
  });
  await session.seamMode("transcript", "fail");
  const f = token("F");
  const sent = await view.send(`Rewrite-sync row F: reply with ${f}.`);
  await ctx.answeredAndDrawn(view, f);
  const receipts = new Set<string>();
  const shown = await watchUnsaved(
    ctx,
    view,
    sent.id,
    receipts,
    90_000,
    "F's row to read taken, its record not saved"
  );
  const takeOfF = () => {
    const journal = session.journalFile();
    const handover = journal.find(
      (record) => record.kind === "handover" && record.message === sent.id
    );
    return journal.some((record) => record.kind === "take" && record.uuid === handover?.uuid);
  };
  // Each rewrite replaces the journal's local file, so its inode changes.
  const inodeBefore = statSync(session.journalPath).ino;
  const kept: { inode: number; take: boolean; row: string | undefined }[] = [];
  for (let i = 1; i <= 6; i++) {
    const t = token(`later${i}`);
    await view.send(`Rewrite-sync row later Send ${i}: reply with ${t}.`);
    await ctx.answeredAndDrawn(view, t).catch(() => undefined);
    await sleep(2000);
    kept.push({
      inode: statSync(session.journalPath).ino,
      take: takeOfF(),
      row: (await view.rowOf(sent.id))?.text,
    });
  }
  const rewrote = kept.some((k) => k.inode !== inodeBefore);
  await session.relaunch("crash");
  await view.reload();
  await sleep(5000);
  const restarted = await watchUnsaved(
    ctx,
    view,
    sent.id,
    receipts,
    90_000,
    "F's row to read taken after the restart"
  );
  const takeAfter = takeOfF();
  receipts.add(String((await ctx.dispatch.latest(sent.id))?.write_receipt ?? "none"));
  await view.shot("rewrite-sync-restarted");
  const requests = ctx.provider.carrying(f).filter((request) => !request.toolResult).length;
  ctx.facts.shown = shown;
  ctx.facts.kept = kept;
  ctx.facts.rewrote = rewrote;
  ctx.facts.restarted = restarted;
  ctx.facts.takeAfter = takeAfter;
  ctx.facts.receipts = [...receipts];
  ctx.facts.requests = requests;
  check(shown !== undefined, "F's row reads taken, its transcript record not saved", { shown });
  check(rewrote, "the journal rewrote itself while F's take waited", { kept, inodeBefore });
  check(
    kept.every((k) => k.take && unsaved(k.row ?? "")) && takeAfter,
    "across each rewrite and the restart the journal keeps F's take and F's row keeps its text",
    { kept, takeAfter }
  );
  check(restarted !== undefined, "after the restart F's row still reads so", { restarted });
  check(!receipts.has("written"), "F never reads Delivered: Dispatch holds no written receipt", {
    receipts: [...receipts],
  });
  check(requests === 1 && session.userRows(f).length === 1, "F runs once", {
    requests,
    userRows: session.userRows(f).length,
  });
}
