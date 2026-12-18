// c-not-lost-local's served rows: step (12)'s L2 and step (13)'s gone-session group, under its
// named test "a gone session preserves an unresolved or taken-but-unsaved handoff without Retry".
import { loadEarlier } from "./served-rows-answer";
import { UNDECIDED_LINE } from "./served-rows-held";
import { heldReports as heldReportsOf } from "./served-rows-held-kit";
import type { RowContext } from "./served-rows-run";
import { NOT_YET_KNOWN, TAKEN_UNSAVED } from "./served-rows-seams";
import { check, field, PERSON, sleep, token, waitFor } from "./served-rows-stack";
import { Dispatch, type LiveView } from "./served-rows-view";
import type { OwnedProcess } from "./session-recovery-host";

export const NOT_DELIVERED =
  "Not delivered: the session ended without confirming a transcript write or storing a reply.";

/** Waits past the run's gone horizon for the live view's row of `id` to show `text`, reading
 *  each 2 s, and gives what the row and Dispatch held then. */
async function pastHorizon(
  ctx: RowContext,
  view: LiveView,
  id: string,
  text: string,
  capMs: number
) {
  const started = Date.now();
  const shown = await view
    .until(
      "the row's text past the gone horizon",
      async () => ((await view.rowOf(id))?.notices ?? []).some((n) => n.includes(text)),
      capMs
    )
    .catch(() => false);
  return {
    shown,
    afterMs: Date.now() - started,
    row: await view.rowOf(id),
    attempt: await ctx.dispatch.latest(id),
  };
}

/** Waits past the listener's gone horizon and Dispatch's gone deadline that follows it, with the
 *  open view kept, and gives what the row and Dispatch hold then. */
async function afterDeadline(ctx: RowContext, view: LiveView, id: string) {
  await sleep(Number(ctx.stack.goneHorizon.replace(/s$/, "")) * 1000 * 2 + 15_000);
  return { row: await view.rowOf(id), attempt: await ctx.dispatch.latest(id) };
}

/**
 * The first no-resume kill of step (13): F is handed over to a Claude Code that is frozen, so it
 * holds no take evidence, after Dispatch read F's handoff record and the stdin
 * handoff; the bridge is killed and nothing resumes it. Beyond the gone horizon F stays not yet
 * known: its row reads the undecided input's held line, never "Not delivered", with no Retry, and
 * a reload keeps it.
 */
export async function goneUndecided(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  session.freeze();
  const f = token("F");
  const sent = await view.send(`Gone row F: reply with ${f}.`);
  const handover = await waitFor(
    "F's handover record",
    () =>
      session
        .journalFile()
        .find((record) => record.kind === "handover" && record.message === sent.id),
    30_000
  );
  const recorded = await waitFor(
    "Dispatch to read F's handoff record",
    async () => (await ctx.dispatch.latest(sent.id))?.handed_over_at ?? undefined,
    30_000,
    200
  ).catch(() => undefined);
  ctx.facts.handover = handover;
  ctx.facts.handedOverAt = recorded;
  check(
    recorded !== undefined,
    "Dispatch reads F's handoff record before the bridge hands F over",
    await ctx.dispatch.latest(sent.id)
  );
  await sleep(1000);
  await session.crash();
  const killedAt = Date.now();
  const past = await pastHorizon(ctx, view, sent.id, UNDECIDED_LINE, 150_000);
  await sleep(30_000);
  await view.reload();
  await view.shot("gone-undecided");
  const reloaded = await view.rowOf(sent.id);
  ctx.facts.killedAt = killedAt;
  ctx.facts.past = past;
  ctx.facts.reloaded = reloaded;
  check(
    past.shown,
    "beyond the gone horizon F's row reads that the session has not confirmed it",
    past
  );
  check(
    reloaded !== undefined &&
      reloaded.notices.some((n) => n.includes(UNDECIDED_LINE)) &&
      !reloaded.notices.some((n) => n.includes("Not delivered")) &&
      !reloaded.controls.some((c) => /retry/i.test(c)),
    "F never becomes not delivered and offers no Retry, also after a reload",
    reloaded
  );
  check(session.userRows(f).length === 0, "F reached no transcript row of the frozen Claude Code", {
    rows: session.userRows(f).length,
  });
}

/**
 * The no-resume G row of step (13): a later Send G that the bridge held behind a running turn and
 * never handed to Claude Code; the bridge is killed and nothing resumes it. Beyond the gone
 * horizon G reads "Not delivered …" as never handed over, not kept not yet known by a mark
 * written before the bridge's handoff, and the Send of the running turn, which
 * Claude Code took, is not.
 */
export async function goneNeverHanded(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const f = token("F");
  // F's model answer starts and stalls: its first bytes make Claude Code echo F, so F is taken and
  // the plugin hands G to the bridge, while F's step has not ended, so the bridge holds G for the
  // next step. (Past a tool call's answer the step ends, and the bridge hands G over mid-turn.)
  ctx.provider.plan(f, { kind: "stall" });
  const sentF = await view.send(`Gone row F, a running turn: reply with ${f}.`);
  await waitFor("the stand-in to stall F's answer", () => ctx.provider.holding(f), 60_000);
  await waitFor(
    "the bridge to take F by its echo or its transcript row",
    () => session.lines(/Envoy delivery \S+ is taken: its (echo|row)/, sentF.clickedAt).length > 0,
    60_000,
    200
  );
  const g = token("G");
  const sentG = await view.send(`Gone row G, behind the running turn: reply with ${g}.`);
  await waitFor(
    "the bridge to queue G behind the running turn",
    () => session.lines(/Envoy delivery \S+ waits for the next step/, sentG.clickedAt).length > 0,
    30_000
  );
  await sleep(2000);
  const beforeKill = {
    f: await ctx.dispatch.latest(sentF.id),
    g: await ctx.dispatch.latest(sentG.id),
  };
  await session.crash();
  const killedAt = Date.now();
  const past = await pastHorizon(ctx, view, sentG.id, NOT_DELIVERED, 150_000);
  await view.reload();
  await view.shot("gone-never-handed");
  const reloaded = { g: await view.rowOf(sentG.id), f: await view.rowOf(sentF.id) };
  const handoverG = session
    .journalFile()
    .find((record) => record.kind === "handover" && record.message === sentG.id);
  ctx.facts.beforeKill = beforeKill;
  ctx.facts.killedAt = killedAt;
  ctx.facts.past = past;
  ctx.facts.reloaded = reloaded;
  check(
    handoverG === undefined && beforeKill.g?.handed_over_at == null,
    "G was never handed over and Dispatch holds no handoff record of it",
    {
      handoverG,
      g: beforeKill.g,
    }
  );
  check(past.shown, "beyond the gone horizon G reads Not delivered, as never handed over", past);
  check(
    reloaded.g !== undefined && !reloaded.g.notices.some((n) => n.includes(UNDECIDED_LINE)),
    "G is not kept not yet known past the gone horizon",
    reloaded.g
  );
  check(session.userRows(g).length === 0, "G reached no transcript row", {
    rows: session.userRows(g).length,
  });
}

/** Whether a row offers Retry. */
function offersRetry(row: { controls: string[] } | undefined): boolean {
  return (row?.controls ?? []).some((control) => /retry/i.test(control));
}

/**
 * Step (12), L2, with the A3 fixture as the served stack gives it: Claude Code frozen with its
 * transcript unreadable, so no take or non-take evidence decides F. At F's 30 s evidence bound the
 * live view shows the undecided input's held line in place of the waiting line, offers no Retry,
 * and shows F neither delivered, refused, nor withdrawn; a reload and a fetch of earlier history
 * keep it; and past Dispatch's deadline for an accepted Send (this stack's gone horizon, an hour in
 * production), with the session still live, F is still undecided, never not delivered, no Retry.
 */
export async function undecidedLive(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const readable = session.unreadableTranscript();
  let claude: OwnedProcess | undefined;
  try {
    claude = session.freeze();
    const f = token("F");
    const sent = await view.send(`Undecided row F: reply with ${f}.`);
    const held = await view
      .until(
        "F's row to show the undecided input's held line",
        async () => {
          const row = await view.rowOf(sent.id);
          return (row?.notices ?? []).some((n) => n.includes(UNDECIDED_LINE)) ? row : undefined;
        },
        60_000
      )
      .catch(() => undefined);
    const heldAttempt = await ctx.dispatch.latest(sent.id);
    // Layout: at F's bound the bridge also answers F transcript_unread, and the plugin posts the
    // cannot-be-told reply with that reason code; F keeps its held line in the waiting line's
    // place, the reply shows under it with no "Failed:" headline, and the hold stays.
    const replied = await view
      .until(
        "F's row to show the cannot-be-told reply",
        async () => {
          const row = await view.rowOf(sent.id);
          return row?.text.includes(NOT_YET_KNOWN) ? row : undefined;
        },
        45_000
      )
      .catch(() => undefined);
    const repliedAttempt = await ctx.dispatch.latest(sent.id);
    ctx.facts.replied = replied;
    ctx.facts.repliedAttempt = repliedAttempt;
    check(
      replied !== undefined &&
        replied.notices.some((n) => n.includes(UNDECIDED_LINE)) &&
        !replied.notices.some((n) => /waiting for the session to confirm/i.test(n)) &&
        !replied.text.includes("Failed:") &&
        !offersRetry(replied),
      "Layout: F's row keeps the undecided held line in the waiting line's place, and shows the cannot-be-told reply with no Failed: headline and no Retry",
      { replied }
    );
    check(
      repliedAttempt?.reply_reason === "transcript_unread" &&
        repliedAttempt.held_reason === "undecided_input" &&
        repliedAttempt.state !== "failed",
      "Layout: Dispatch stores the reply's transcript_unread code and keeps F's undecided_input hold, never failing F",
      repliedAttempt
    );
    await view.shot("undecided");
    await view.reload();
    const presses = await loadEarlier(view, ["SRANCHOR"]);
    const reloaded = await view.rowOf(sent.id);
    await sleep(Number(ctx.stack.goneHorizon.replace(/s$/, "")) * 1000 + 30_000);
    const past = { row: await view.rowOf(sent.id), attempt: await ctx.dispatch.latest(sent.id) };
    await view.shot("undecided-past-deadline");
    ctx.facts.held = held;
    ctx.facts.heldAttempt = heldAttempt;
    ctx.facts.presses = presses;
    ctx.facts.reloaded = reloaded;
    ctx.facts.past = past;
    const undecided = (row: typeof held) =>
      row !== undefined &&
      row.notices.some((n) => n.includes(UNDECIDED_LINE)) &&
      !row.notices.some((n) => /waiting for the session to confirm/i.test(n)) &&
      !offersRetry(row);
    check(
      undecided(held),
      "at its bound F shows the undecided held line in place of the waiting line, and no Retry",
      { held }
    );
    check(
      heldAttempt?.held_reason === "undecided_input" &&
        heldAttempt.write_receipt !== "written" &&
        heldAttempt.withdrawn_at == null &&
        heldAttempt.state !== "failed",
      "Dispatch holds F undecided: not delivered, refused, failed or withdrawn",
      heldAttempt
    );
    check(
      undecided(reloaded),
      "a reload and a fetch of earlier history keep F undecided, with no Retry",
      {
        reloaded,
        presses,
      }
    );
    check(
      undecided(past.row) &&
        !(past.row?.notices ?? []).some((n) => n.startsWith("Not delivered")) &&
        past.attempt?.state !== "failed",
      "past the deadline for an accepted Send F is still undecided, never not delivered, with no Retry",
      past
    );
  } finally {
    readable();
    if (claude) session.thaw(claude);
  }
}

/**
 * Reply-gone: F is handed over to a frozen Claude Code whose transcript cannot be read, so at its
 * 30 s bound F is undecided and its client posts the cannot-be-told reply with the reason code
 * transcript_unread; then the session is killed whole and nothing resumes it. Past Dispatch's
 * gone deadline F's row keeps the not-yet-known text, never "Not delivered", with no Retry, also
 * after a reload.
 */
export async function goneReplied(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  session.unreadableTranscript();
  session.freeze();
  const f = token("F");
  const sent = await view.send(`Reply-gone row F: reply with ${f}.`);
  const coded = await waitFor(
    "Dispatch to store F's cannot-be-told reply",
    async () => {
      const attempt = await ctx.dispatch.latest(sent.id);
      return attempt?.reply_reason === "transcript_unread" ? attempt : undefined;
    },
    75_000,
    500
  ).catch(() => undefined);
  ctx.facts.coded = coded;
  check(coded !== undefined, "F's client posts the cannot-be-told reply with its reason code", {
    attempt: await ctx.dispatch.latest(sent.id),
  });
  await session.crash();
  const past = await afterDeadline(ctx, view, sent.id);
  await view.reload();
  await view.shot("gone-replied");
  const reloaded = await view.rowOf(sent.id);
  ctx.facts.past = past;
  ctx.facts.reloaded = reloaded;
  const keeps = (row: typeof reloaded) =>
    row !== undefined &&
    row.text.includes(NOT_YET_KNOWN) &&
    !row.text.includes("Not delivered") &&
    !offersRetry(row);
  check(
    keeps(past.row),
    "past the gone deadline F's row keeps the not-yet-known text, never Not delivered, with no Retry",
    past
  );
  check(keeps(reloaded), "a reload keeps it so", reloaded);
  check(past.attempt?.state !== "failed", "Dispatch never sets F failed", past.attempt);
}

/**
 * The second no-resume kill of step (13): every append Claude Code makes to its transcript fails,
 * so F's take rests on its echo alone, durable in the journal, with no native row; the bridge
 * answers the take take_unrecorded and the plugin records the taken state's reason. Then the
 * session is killed whole and nothing resumes it. Past the gone horizon F's row reads "Taken by
 * the session; its transcript record is not saved yet. It was not sent again.", never "Not
 * delivered", with no Retry, also after a reload.
 */
export async function goneTakenUnsaved(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const f = token("F");
  const kept = session.failTranscriptWrites();
  let sent: { id: string };
  try {
    sent = await view.send(`Taken-unsaved gone row F: reply with ${f}.`);
    const take = await waitFor(
      "the journal to hold F's take",
      () => {
        const journal = session.journalFile();
        const handover = journal.find(
          (record) => record.kind === "handover" && record.message === sent.id
        );
        return journal.find((record) => record.kind === "take" && record.uuid === handover?.uuid);
      },
      60_000,
      200
    ).catch(() => undefined);
    const taken = await waitFor(
      "Dispatch to hold F's taken state",
      async () => {
        const attempt = await ctx.dispatch.latest(sent.id);
        return attempt?.write_receipt === "taken" ? attempt : undefined;
      },
      60_000,
      250
    ).catch(() => undefined);
    ctx.facts.take = take;
    ctx.facts.taken = taken;
    check(
      take !== undefined && taken !== undefined && session.userRows(f).length === 0,
      "F's take is durable in the journal with no native row, and Dispatch holds its taken state",
      { take, taken, rows: session.userRows(f).length }
    );
    await session.crash();
  } finally {
    kept();
  }
  const past = await afterDeadline(ctx, view, sent.id);
  await view.reload();
  await view.shot("gone-taken-unsaved");
  const reloaded = await view.rowOf(sent.id);
  ctx.facts.past = past;
  ctx.facts.reloaded = reloaded;
  const keeps = (row: typeof reloaded) =>
    row !== undefined &&
    row.text.includes(TAKEN_UNSAVED) &&
    !row.text.includes("Not delivered") &&
    !offersRetry(row);
  check(
    keeps(past.row),
    "past the gone horizon F's row keeps the taken-but-not-saved text, never Not delivered, with no Retry",
    past
  );
  check(keeps(reloaded), "a reload keeps it so", reloaded);
}

/** A Send's handoff record, which main's Dispatch serves no route for. */
const HANDOFF_ROUTE = /^\/api\/v2\/messages\/[^/]+\/deliveries\/\d+\/handoffs$/;

/** The claude-envoy server's line that Dispatch serves no route for a Send's handoff record. */
const HANDOFF_FALLBACK = /has no route for a Send's handoff record/;

/** The bridge's line that its client acknowledged the handoff line of a Send it then writes. */
const HANDOFF_MARK =
  /the handoff of Envoy delivery \S+ is recorded in Dispatch \S+ after the bridge asked/;

/** Posts the person's Send `body` to `session` on the Dispatch at `url`, as the Agents page posts
 *  it, and gives the stored message's id. */
async function postSend(url: string, session: string, body: string): Promise<string> {
  const answer = await fetch(`${url}/api/v1/agents/${encodeURIComponent(session)}/messages`, {
    method: "POST",
    headers: { "content-type": "application/json", "X-Dispatch-User": PERSON },
    body: JSON.stringify({ body, delivery: "steer" }),
    signal: AbortSignal.timeout(20_000),
  });
  const text = await answer.text();
  let parsed: unknown = text;
  try {
    parsed = JSON.parse(text);
  } catch {}
  const id = field(parsed, "id") ?? field(field(parsed, "message"), "id");
  if (!answer.ok || typeof id !== "string")
    throw new Error(`Dispatch at ${url} answered the Send ${answer.status}: ${text.slice(0, 500)}`);
  return id;
}

/**
 * The rollout in the other order: this checkout's claude-envoy and bridge behind main's Dispatch,
 * whose router answers a Send's handoff record 404 NO_ROUTE. Three Sends posted to main's Dispatch
 * as the person, back to back, so the later two wait behind the first's handoff: each reaches
 * Claude Code once and in order, none is held, the bridge asks for each one's handoff and gets its
 * acknowledgement, and the plugin asks main's Dispatch for one record and logs once that it has no
 * route for it.
 */
export async function handoffMainDispatch(ctx: RowContext): Promise<void> {
  const url = ctx.stack.mainDispatch;
  check(url !== "", "the stack started main's Dispatch", { mainDispatch: url });
  const main = new Dispatch({ ...ctx.stack, dispatch: url });
  const session = await ctx.session({ dispatch: url, pluginStderr: true });
  const proxy = session.dispatchProxy;
  check(proxy !== undefined, "the session reaches main's Dispatch through its Dispatch proxy", {
    viaDispatchProxy: ctx.viaDispatchProxy,
  });
  await waitFor(
    `main's Dispatch to list session ${session.id}`,
    () => main.lists(session.id),
    120_000,
    500
  );
  const sends: { token: string; id: string; postedAt: number }[] = [];
  for (let i = 1; i <= 3; i++) {
    const t = token(`main${i}`);
    const postedAt = Date.now();
    const id = await postSend(url, session.id, `Main's Dispatch Send ${i}: reply with ${t}.`);
    sends.push({ token: t, id, postedAt });
  }
  const answered = await waitFor(
    "the stand-in's answer to each Send",
    () =>
      sends.every((sent) =>
        ctx.provider.carrying(sent.token).some((request) => request.answeredAt !== undefined)
      ),
    120_000,
    200
  ).catch(() => false);
  const exchanges = proxy?.exchanges ?? [];
  const records = exchanges.filter(
    (exchange) => exchange.method === "POST" && HANDOFF_ROUTE.test(exchange.path)
  );
  const reportsOf = (id: string) =>
    heldReportsOf(session).filter((exchange) => exchange.path.includes(`/messages/${id}/`));
  const lastHeld = () => sends.map((sent) => reportsOf(sent.id).at(-1)?.report.held);
  await waitFor(
    "the bridge's last held report of each Send",
    () => lastHeld().every((held) => held !== true),
    30_000,
    200
  ).catch(() => false);
  const heldReports = sends.flatMap((sent) => reportsOf(sent.id));
  const requests = sends.map((sent) => ctx.provider.carrying(sent.token));
  const fallback = session.pluginLines(HANDOFF_FALLBACK);
  ctx.facts.sends = sends;
  ctx.facts.requests = requests.map((carrying) =>
    carrying.map(({ seq, at, answeredAt }) => ({ seq, at, answeredAt }))
  );
  ctx.facts.rows = sends.map((sent) => session.userRows(sent.token).length);
  ctx.facts.records = records;
  ctx.facts.heldReports = heldReports;
  ctx.facts.marks = session.lines(HANDOFF_MARK).map((mark) => mark.line);
  ctx.facts.fallback = fallback;
  ctx.facts.attempts = await Promise.all(sends.map((sent) => main.latest(sent.id)));
  check(answered, "each Send reaches Claude Code and is answered, none held", ctx.facts.requests);
  check(
    requests.every((carrying) => carrying.length === 1) &&
      sends.every((sent) => session.userRows(sent.token).length === 1),
    "each Send reaches Claude Code once: one model request and one transcript row",
    { requests: ctx.facts.requests, rows: ctx.facts.rows }
  );
  const order = requests.map((carrying) => carrying[0]?.seq ?? 0);
  check(
    order.every((seq, at) => at === 0 || seq >= (order[at - 1] ?? 0)),
    "the Sends reach Claude Code in the order they were posted",
    order
  );
  // A handed-over Send is held awaiting_take until its durable take's row is synced, on any
  // Dispatch; a Send held for its handoff record would carry another reason, or stay held.
  const lastReports = lastHeld();
  check(
    heldReports.every(({ report }) => report.held !== true || report.reason === "awaiting_take") &&
      lastReports.every((held) => held !== true),
    "the bridge holds no Send for its handoff: each hold it reports awaits the take's row, and each Send's last report clears it",
    { heldReports, lastReports }
  );
  check(
    session.lines(HANDOFF_MARK).length === sends.length,
    "the bridge asks for each Send's handoff and gets its acknowledgement",
    ctx.facts.marks
  );
  check(
    records.length === 1 &&
      records[0]?.caller.role === "plugin" &&
      records[0]?.status === 404 &&
      records[0]?.code === "NO_ROUTE",
    "the plugin asks main's Dispatch for one handoff record, which its router answers 404 NO_ROUTE",
    records
  );
  check(
    fallback.length === 1,
    "the plugin logs once that Dispatch has no route for a Send's handoff record",
    fallback
  );
}
