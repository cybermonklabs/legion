// c-output-durability's served rows whose fault is the bridge's own sync, on the seam bridge.
import type { RowContext } from "./served-rows-run";
import { check, sleep, token } from "./served-rows-stack";

export const TAKEN_UNSAVED =
  "Taken by the session; its transcript record is not saved yet. It was not sent again.";
export const NOT_YET_KNOWN =
  "Claude Code cannot tell whether this message reached the session. It may already have arrived, so it was not sent again. If you send it again, it may run twice.";

/**
 * Transcript-sync's display part, a merge gate: every fsync the bridge makes of the transcript
 * fails, from before F is sent and across a restart. F is taken by its echo, so F's row reads
 * "Taken by the session; its transcript record is not saved yet. It was not sent again." (else the
 * not-yet-known text), before and after the restart, never Delivered (Dispatch never holds a
 * written receipt), and F runs once.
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
  const watch = async (capMs: number, what: string) =>
    view
      .until(
        what,
        async () => {
          const attempt = await ctx.dispatch.latest(sent.id);
          receipts.add(String(attempt?.write_receipt ?? "none"));
          const row = await view.rowOf(sent.id);
          return (row?.notices ?? []).some(
            (n) => n.includes(TAKEN_UNSAVED) || n.includes(NOT_YET_KNOWN)
          )
            ? row
            : undefined;
        },
        capMs
      )
      .catch(() => undefined);
  const before = await watch(90_000, "F's row to read taken, its record not saved");
  await view.shot("taken-unsaved");
  await session.crash();
  session.launch();
  await session.registered();
  await view.reload();
  await sleep(5000);
  const after = await watch(90_000, "F's row to read taken after the restart");
  await sleep(10_000);
  receipts.add(String((await ctx.dispatch.latest(sent.id))?.write_receipt ?? "none"));
  await view.shot("taken-unsaved-restarted");
  const requests = ctx.provider
    .carrying(f)
    .filter((request) => request.main && !request.toolResult).length;
  ctx.facts.before = before;
  ctx.facts.after = after;
  ctx.facts.receipts = [...receipts];
  ctx.facts.requests = requests;
  ctx.facts.userRows = session.userRows(f).length;
  check(before !== undefined, "F's row reads taken, its transcript record not saved", { before });
  check(after !== undefined, "after the restart F's row still reads taken, its record not saved", {
    after,
  });
  check(!receipts.has("written"), "F never reads Delivered: Dispatch holds no written receipt", {
    receipts: [...receipts],
  });
  check(
    requests === 1 && session.userRows(f).length === 1,
    "F runs once, before and after the restart",
    { requests, userRows: session.userRows(f).length }
  );
}
