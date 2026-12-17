// c-held-status-view's served rows, under its named test "held status reaches the live view and
// changes no delivery decision".
import type { RowContext } from "./served-rows-run";
import type { Session } from "./served-rows-session";
import { check, sleep, token, waitFor } from "./served-rows-stack";
import type { RowState } from "./served-rows-view";
import type { OwnedProcess } from "./session-recovery-host";

export const UNDECIDED_LINE =
  "Held: the session has not confirmed whether this message arrived. Sending it again may run it twice.";
export const BEHIND_LINE = "Held: waiting behind an earlier message the session has not confirmed";
export const WAITING_LINE =
  "Waiting for the session to confirm a transcript write or store a reply.";

/** Whether the live row `rows` holds `text` among its notices or its words. */
function shows(rows: RowState[], text: string): boolean {
  return rows.some(
    (row) => row.notices.some((notice) => notice.includes(text)) || row.text.includes(text)
  );
}

/** The index in the transcript of the user row of each token, or -1. */
function order(session: Session, tokens: string[]): number[] {
  const rows = session.transcript();
  return tokens.map((t) =>
    rows.findIndex((row) => row.type === "user" && !row.isMeta && JSON.stringify(row).includes(t))
  );
}

/**
 * Item 3's rows L0 to L4 with L-reason and L-count. Claude Code is frozen by SIGSTOP of its own
 * pid, checked by its start, with every read of its transcript failing (the file unreadable). F,
 * handed over, is undecided 30 s after its handoff (L0); G, sent 1 s after F, and H, 4 s after,
 * each show "Held: waiting behind an earlier message the session has not confirmed" on their live
 * row within 30 s of their own wait start (L1, L2), taken from the answer to their POST; F's row
 * shows the undecided input's held line in place of the waiting line, with no waiting line beside
 * it (L-reason); the session line reads "3 messages held, starting with one the session has not
 * confirmed" (L-count); a reload keeps them (L3). Then the transcript is readable again and
 * Claude Code continues: F, then G, then H, are written once each (L4).
 */
export async function heldUndecidedBehind(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const readable = session.unreadableTranscript();
  let claude: OwnedProcess | undefined;
  try {
    claude = session.freeze();
    const [f, g, h] = [token("F"), token("G"), token("H")];
    const sentF = await view.send(`Held row F: reply with ${f}.`);
    await sleep(Math.max(0, sentF.answeredAt + 1000 - Date.now()));
    const sentG = await view.send(`Held row G: reply with ${g}.`);
    await sleep(Math.max(0, sentF.answeredAt + 4000 - Date.now()));
    const sentH = await view.send(`Held row H: reply with ${h}.`);
    // The first time the page showed each line, read every half second until all have shown or
    // 45 s past F's handoff bound, before F's pass bound would hand G over to the frozen process.
    const seen: Record<string, number | undefined> = {};
    const mark = (name: string, holds: boolean) => {
      if (holds && seen[name] === undefined) seen[name] = Date.now();
    };
    const until = sentF.answeredAt + 50_000;
    let last: { f: RowState[]; g: RowState[]; h: RowState[]; line: string | null } | undefined;
    while (Date.now() < until) {
      last = {
        f: await view.rows(f),
        g: await view.rows(g),
        h: await view.rows(h),
        line: await view.sessionLine(),
      };
      mark("fUndecided", shows(last.f, UNDECIDED_LINE));
      mark("fWaitingBeside", shows(last.f, UNDECIDED_LINE) && shows(last.f, WAITING_LINE));
      mark("gBehind", shows(last.g, BEHIND_LINE));
      mark("hBehind", shows(last.h, BEHIND_LINE));
      mark(
        "count",
        last.line === "3 messages held, starting with one the session has not confirmed"
      );
      if (seen.fUndecided && seen.gBehind && seen.hBehind && seen.count) break;
      await sleep(500);
    }
    await view.shot("held");
    const journal = session.journalFile();
    const handoverF = journal.find(
      (record) => record.kind === "handover" && record.message === sentF.id
    );
    const undecidedF = journal.find(
      (record) => record.kind === "undecided" && record.uuid === handoverF?.uuid
    );
    const handedAt = handoverF ? Date.parse(String(handoverF.at)) : undefined;
    const undecidedAt = undecidedF ? Date.parse(String(undecidedF.at)) : undefined;
    const stored = {
      f: await ctx.dispatch.latest(sentF.id),
      g: await ctx.dispatch.latest(sentG.id),
      h: await ctx.dispatch.latest(sentH.id),
      session: await ctx.dispatch.held(session.id),
    };
    ctx.facts.sends = { f: sentF, g: sentG, h: sentH };
    ctx.facts.seen = seen;
    ctx.facts.lastRead = last;
    ctx.facts.journal = {
      handedAt,
      undecidedAt,
      undecidedAfterMs: handedAt && undecidedAt ? undecidedAt - handedAt : undefined,
    };
    ctx.facts.stored = stored;
    check(
      handedAt !== undefined &&
        undecidedAt !== undefined &&
        undecidedAt - handedAt >= 29_500 &&
        undecidedAt - handedAt <= 35_000,
      "L0: F, handed over to the frozen Claude Code, is undecided 30 s after its handoff",
      ctx.facts.journal
    );
    check(
      stored.f?.held_reason === "undecided_input",
      "L0: Dispatch holds F as the undecided input",
      stored.f
    );
    check(
      seen.gBehind !== undefined && seen.gBehind <= sentG.answeredAt + 30_000,
      "L1: G's row shows that it waits behind an unconfirmed message within 30 s of its wait start",
      { seen: seen.gBehind, deadline: sentG.answeredAt + 30_000, row: last?.g }
    );
    check(
      seen.hBehind !== undefined && seen.hBehind <= sentH.answeredAt + 30_000,
      "L2: H's row shows that it waits behind an unconfirmed message within 30 s of its wait start",
      { seen: seen.hBehind, deadline: sentH.answeredAt + 30_000, row: last?.h }
    );
    check(
      seen.fUndecided !== undefined && seen.fWaitingBeside === undefined,
      "L-reason: F's row shows the undecided input's held line in place of the waiting line",
      { seen: seen.fUndecided, waitingBeside: seen.fWaitingBeside, row: last?.f }
    );
    check(
      seen.count !== undefined,
      "L-count: the session line counts F, G and H, starting with the unconfirmed one",
      {
        line: last?.line,
        stored: stored.session,
      }
    );
    await view.reload();
    const reloaded = await view
      .until(
        "the reloaded view to show the held lines",
        async () => {
          const read = {
            f: await view.rows(f),
            g: await view.rows(g),
            h: await view.rows(h),
            line: await view.sessionLine(),
          };
          return shows(read.f, UNDECIDED_LINE) &&
            shows(read.g, BEHIND_LINE) &&
            shows(read.h, BEHIND_LINE)
            ? read
            : undefined;
        },
        20_000
      )
      .catch(() => undefined);
    await view.shot("reloaded");
    check(reloaded !== undefined, "L3: a reload keeps F's, G's and H's held lines", {
      f: await view.rows(f),
      g: await view.rows(g),
      h: await view.rows(h),
    });
    for (const sent of [sentF, sentG, sentH]) {
      const rows = await view.rowOf(sent.id);
      check(
        rows !== undefined &&
          !rows.controls.some((control) => /retry/i.test(control)) &&
          !rows.text.includes("Delivered"),
        "no held row offers Retry or reads Delivered",
        { id: sent.id, rows }
      );
    }
    readable();
    session.thaw(claude);
    claude = undefined;
    await waitFor(
      "F, G and H to be written",
      async () => {
        const written = await Promise.all(
          [sentF, sentG, sentH].map((sent) => ctx.dispatch.latest(sent.id))
        );
        return written.every((attempt) => attempt?.write_receipt === "written");
      },
      180_000,
      500
    ).catch(() => {});
    await view.shot("written");
    const rows = [f, g, h].map((t) => session.userRows(t).length);
    const indices = order(session, [f, g, h]);
    const receipts = await Promise.all(
      [sentF, sentG, sentH].map((sent) => ctx.dispatch.latest(sent.id))
    );
    ctx.facts.after = { rows, indices, receipts };
    check(
      rows.every((count) => count === 1),
      "L4: F, G and H are each written once",
      { rows }
    );
    check(
      (indices[0] as number) < (indices[1] as number) &&
        (indices[1] as number) < (indices[2] as number),
      "L4: F, then G, then H",
      { indices }
    );
    check(
      receipts.every((attempt) => attempt?.write_receipt === "written"),
      "L4: Dispatch reads each written",
      receipts
    );
  } finally {
    if (claude) session.thaw(claude);
    try {
      readable();
    } catch {}
  }
}

/** Z1: a started frame whose model answer the stand-in holds 40 s is never undecided or held. */
export async function heldStartedNoBound(ctx: RowContext): Promise<void> {
  const session = await ctx.session();
  const view = await ctx.view(session);
  const z = token("Z");
  ctx.provider.plan(z, { kind: "hold" });
  const sent = await view.send(`Held row Z1: reply with ${z}.`);
  await waitFor("the stand-in to hold Z's answer", () => ctx.provider.holding(z), 60_000);
  const heldAt = Date.now();
  const reads: { at: number; reason: unknown; notices: string[]; line: string | null }[] = [];
  while (Date.now() < heldAt + 40_000) {
    const attempt = await ctx.dispatch.latest(sent.id);
    const row = await view.rowOf(sent.id);
    reads.push({
      at: Date.now(),
      reason: attempt?.held_reason ?? null,
      notices: row?.notices ?? [],
      line: await view.sessionLine(),
    });
    await sleep(1000);
  }
  await view.shot("held-40s");
  ctx.provider.release(z);
  await ctx.answeredAndDrawn(view, z);
  const undecided = session.journalFile().filter((record) => record.kind === "undecided");
  ctx.facts.reads = reads;
  ctx.facts.undecided = undecided;
  check(undecided.length === 0, "Z1: the started frame is never undecided", undecided);
  check(
    reads.every(
      (read) =>
        read.reason === null &&
        read.line === null &&
        !read.notices.some((n) => n.startsWith("Held:"))
    ),
    "Z1: the started frame is never held",
    reads.filter((read) => read.reason !== null || read.line !== null)
  );
}
