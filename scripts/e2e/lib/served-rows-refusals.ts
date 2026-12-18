// c-unrecorded-refusals' served rows, under its named test "a Send refused unrecorded counts no
// failure, gets no notice, and a Stop withdraws it".
import type { RowContext } from "./served-rows-run";
import type { Session, SessionOptions } from "./served-rows-session";
import { check, field, sleep, token, waitFor } from "./served-rows-stack";
import type { LiveView } from "./served-rows-view";

export const RECORD_LINE = "Held: the session's record of this message cannot be saved yet";

export const REFUSED = /Envoy delivery \S+ is refused unwritten/;

/** A session whose store is down at its bridge's start: an anchor answered first, then the store
 *  stopped and the bridge restarted on the same session, whose journal cannot be opened. */
export async function storeDownAtStart(
  ctx: RowContext,
  options: Omit<SessionOptions, "pin"> = {}
): Promise<{ session: Session; view: LiveView }> {
  const { session, view } = await ctx.anchored(options);
  ctx.store.set("down");
  const restartedAt = await session.relaunch("bridge");
  await waitFor(
    "the restarted bridge to say its journal cannot be opened",
    () => session.lines(/the journal cannot be opened/, restartedAt).length > 0,
    60_000
  );
  await view.reload();
  return { session, view };
}

/** Whether any record of the session holds a notice that a message was not shown. */
function notices(session: Session): string[] {
  return session
    .transcript()
    .map((row) => JSON.stringify(row))
    .filter((row) => row.includes("was not shown") || row.includes("its words are not shown here"));
}

/**
 * With the current plugin and the session store down, a person's Send is refused frame_unrecorded
 * more than three times; its live row shows "Held: the session's record of this message cannot be
 * saved yet"; it counts no failure (Dispatch never sets it failed) and no notice names it; once
 * the store returns it reaches Claude Code once.
 */
export async function unrecordedRefused(ctx: RowContext): Promise<void> {
  const { session, view } = await storeDownAtStart(ctx);
  const s = token("S");
  const sent = await view.send(`Unrecorded Send S: reply with ${s}.`);
  await waitFor(
    "the Send to be refused unrecorded four times",
    () => session.lines(REFUSED, sent.clickedAt).length >= 4,
    180_000,
    250
  ).catch(() => {});
  const refusals = session.lines(REFUSED, sent.clickedAt).length;
  const held = await view
    .until(
      "the Send's row to show its held line",
      async () => ((await view.rowOf(sent.id))?.notices ?? []).some((n) => n.includes(RECORD_LINE)),
      30_000
    )
    .catch(() => false);
  await view.shot("refused-held");
  const whileDown = await ctx.dispatch.latest(sent.id);
  ctx.facts.refusals = refusals;
  ctx.facts.whileDown = whileDown;
  ctx.facts.rowWhileDown = await view.rowOf(sent.id);
  check(refusals >= 4, "the Send is refused frame_unrecorded more than three times", { refusals });
  check(
    held === true,
    "the Send's live row shows that its record cannot be saved yet",
    ctx.facts.rowWhileDown
  );
  check(
    whileDown?.held_reason === "record_unsaved" &&
      whileDown.state !== "failed" &&
      !whileDown.reply_id,
    "Dispatch holds the Send record_unsaved, with no failure and no reply",
    whileDown
  );
  ctx.store.set("pass");
  const restoredAt = Date.now();
  await waitFor(
    "the Send to read written once the store returns",
    async () => (await ctx.dispatch.latest(sent.id))?.write_receipt === "written",
    180_000,
    500
  ).catch(() => {});
  await sleep(10_000);
  await view.shot("written");
  const after = await ctx.dispatch.latest(sent.id);
  const rows = session.userRows(s).length;
  const requests = ctx.provider.carrying(s).length;
  ctx.facts.restoredAt = restoredAt;
  ctx.facts.after = {
    attempt: after,
    rows,
    requests,
    notices: notices(session),
    refusals: session.lines(REFUSED, sent.clickedAt).length,
  };
  check(rows === 1 && requests === 1, "once the store returns the Send reaches Claude Code once", {
    rows,
    requests,
  });
  check(
    after?.write_receipt === "written" && after.state !== "failed",
    "Dispatch reads the Send written, never failed",
    after
  );
  check(notices(session).length === 0, "no notice says the Send was not shown", notices(session));
}

/**
 * The same, with a Stop between: the Stop withdraws the Send, whose record never reached the
 * journal's local file, so it names it at once and Dispatch sets withdrawn_at; the bridge journals
 * the withdrawal once the store returns; later offers are refused withdrawn, and the Send never
 * runs, after the store returns or after a restart.
 */
export async function unrecordedStopped(ctx: RowContext): Promise<void> {
  const { session, view } = await storeDownAtStart(ctx);
  // A turn that runs while the store is down: the daemon's own prompt, which names no native UUID
  // and so needs no record, with its model answer held.
  const p = token("P");
  ctx.provider.plan(p, { kind: "hold" });
  session.rpc({
    type: "prompt",
    id: `served-rows-${p}`,
    message: `Unrecorded row turn: reply with ${p}.`,
  });
  await waitFor("the stand-in to hold the turn's answer", () => ctx.provider.holding(p), 90_000);
  await view.until("the view to offer Stop", () => view.stopOffered(), 30_000);
  const s = token("S");
  const sent = await view.send(`Unrecorded Send S, stopped: reply with ${s}.`);
  await waitFor(
    "the Send to be refused unrecorded four times",
    () => session.lines(REFUSED, sent.clickedAt).length >= 4,
    180_000,
    250
  ).catch(() => {});
  await view.shot("refused-before-stop");
  const stop = await view.stop();
  const withdrawnAt = await waitFor(
    "Dispatch to hold the Send withdrawn",
    async () => (await ctx.dispatch.latest(sent.id))?.withdrawn_at ?? undefined,
    10_000,
    100
  ).catch(() => undefined);
  const notRun = await view
    .until(
      "the Send's row to say Not run",
      async () => ((await view.rowOf(sent.id))?.text ?? "").includes("Not run"),
      10_000
    )
    .catch(() => false);
  await view.shot("stopped");
  ctx.provider.release(p);
  const listed = field(stop.body, "withdrawn");
  const named: unknown[] = Array.isArray(listed) ? listed : [];
  const refusals = session.lines(REFUSED, sent.clickedAt).length;
  ctx.facts.refusals = refusals;
  ctx.facts.stop = stop;
  ctx.facts.withdrawnAt = withdrawnAt;
  check(
    refusals >= 4,
    "the Send is refused frame_unrecorded more than three times before the Stop",
    { refusals }
  );
  check(
    stop.status === 200 &&
      field(stop.body, "outcome") === "stopped" &&
      named.includes(sent.id) &&
      stop.answeredAt - stop.pressedAt <= 5_000,
    "the Stop answers stopped and names the Send at once",
    stop
  );
  check(
    withdrawnAt !== undefined,
    "Dispatch sets the Send's withdrawn_at",
    await ctx.dispatch.latest(sent.id)
  );
  check(notRun === true, "the Send's live row says Not run", await view.rowOf(sent.id));
  ctx.store.set("pass");
  const restoredAt = Date.now();
  const withdrawal = await waitFor(
    "the journal to hold the Send's withdrawal once the store returns",
    async () =>
      (await session.journalStore()).find(
        (record) => record.kind === "withdrawn" && record.message === sent.id
      ),
    90_000,
    500
  ).catch(() => undefined);
  await sleep(60_000);
  const afterStore = {
    rows: session.userRows(s).length,
    requests: ctx.provider.reaching(s).length,
    attempt: await ctx.dispatch.latest(sent.id),
  };
  const restartedAt = await session.relaunch("bridge");
  await sleep(30_000);
  await view.reload();
  await view.shot("after-restart");
  const afterRestart = {
    rows: session.userRows(s).length,
    requests: ctx.provider.reaching(s).length,
    attempt: await ctx.dispatch.latest(sent.id),
    row: await view.rowOf(sent.id),
  };
  ctx.facts.restoredAt = restoredAt;
  ctx.facts.restartedAt = restartedAt;
  ctx.facts.withdrawal = withdrawal;
  ctx.facts.afterStore = afterStore;
  ctx.facts.afterRestart = afterRestart;
  check(
    withdrawal !== undefined,
    "the bridge journals the Send's withdrawal once the store returns",
    {}
  );
  check(
    afterStore.rows === 0 &&
      afterStore.requests === 0 &&
      afterRestart.rows === 0 &&
      afterRestart.requests === 0,
    "the withdrawn Send never runs, after the store returns or after a restart",
    { afterStore, afterRestart }
  );
  check(
    afterRestart.attempt?.withdrawn_at != null && afterRestart.attempt.write_receipt !== "written",
    "no Send is shown withdrawn and then run",
    afterRestart.attempt
  );
}

/**
 * Rows 5 and 6: the store goes down after the bridge opened its journal, and with no turn running
 * and no append made since, so the bridge does not know: a person's Send S starts a turn, its
 * handover record reaches the journal's local file, only the store append fails, and S is refused
 * unrecorded. The bridge holds S's record as filed and keeps refusing its offers. A turn of the
 * daemon's own prompt, which needs no record, then runs with its answer held, and Stop is pressed:
 * it names S only once S's withdrawal record is durable, which it cannot be while the store is
 * down. The session then restarts with the store still down, where S, stopped before any output,
 * may run, and the store returns. A Send the Stop named never runs,
 * and no Send is shown withdrawn (Dispatch's withdrawn_at, which the view reads) and then run.
 */
export async function unrecordedLocalStop(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  ctx.store.set("down");
  const s = token("S");
  const sent = await view.send(`Local stop row S: reply with ${s}.`);
  await waitFor(
    "S to be refused unrecorded",
    () => session.lines(REFUSED, sent.clickedAt).length > 0,
    90_000,
    250
  );
  const local = session
    .journalFile()
    .filter((record) => record.kind === "handover" && record.message === sent.id);
  const inStore = (await session.journalStore()).filter(
    (record) => record.kind === "handover" && record.message === sent.id
  );
  const p = token("P");
  ctx.provider.plan(p, { kind: "hold" });
  session.rpc({
    type: "prompt",
    id: `served-rows-${p}`,
    message: `Local stop row turn: reply with ${p}.`,
  });
  await waitFor("the stand-in to hold the turn's answer", () => ctx.provider.holding(p), 90_000);
  await view.until("the view to offer Stop", () => view.stopOffered(), 30_000);
  const withdrawnSeen: number[] = [];
  const poll = async () => {
    const attempt = await ctx.dispatch.latest(sent.id);
    if (attempt?.withdrawn_at) withdrawnSeen.push(Date.now());
    return attempt;
  };
  const stop = await view.stop();
  const listed = field(stop.body, "withdrawn");
  const named = Array.isArray(listed) && listed.includes(sent.id);
  for (let i = 0; i < 10; i++) {
    await poll();
    await sleep(500);
  }
  const atStop = await poll();
  await view.shot("local-stop");
  ctx.provider.release(p);
  const restartedAt = await session.relaunch("crash");
  await waitFor(
    "the restarted bridge to say its journal cannot be opened",
    () => session.lines(/the journal cannot be opened/, restartedAt).length > 0,
    60_000
  ).catch(() => undefined);
  await view.reload();
  for (let i = 0; i < 40; i++) {
    await poll();
    await sleep(500);
  }
  await view.shot("restarted-store-down");
  ctx.store.set("pass");
  for (let i = 0; i < 120; i++) {
    await poll();
    await sleep(500);
  }
  await view.shot("store-returned");
  const final = await poll();
  const ran = session.userRows(s).length > 0 || ctx.provider.reaching(s).length > 0;
  ctx.facts.local = local.map((record) => ({ kind: record.kind, seq: record.seq }));
  ctx.facts.inStore = inStore.length;
  ctx.facts.stop = stop;
  ctx.facts.named = named;
  ctx.facts.atStop = atStop;
  ctx.facts.withdrawnSeen = withdrawnSeen.length;
  ctx.facts.ran = ran;
  ctx.facts.final = final;
  check(
    local.length > 0 && inStore.length === 0,
    "S's handover record reached the journal's local file, and the store did not take it",
    { local: ctx.facts.local, inStore: inStore.length }
  );
  check(
    !named && atStop?.withdrawn_at == null,
    "with S's withdrawal record not durable, the Stop does not name S and Dispatch sets no withdrawn_at",
    { stop, atStop }
  );
  check(!(named && ran), "a Send the Stop named never runs", { named, ran });
  check(!(withdrawnSeen.length > 0 && ran), "no Send is shown withdrawn and then run", {
    withdrawnSeen: withdrawnSeen.length,
    ran,
    final,
  });
}
