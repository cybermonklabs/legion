// c-not-lost-local's served rows: step (12)'s L2 and step (13)'s gone-session group, under its
// named test "a gone session preserves an unresolved or taken-but-unsaved handoff without Retry";
// a pane whose inbox connection never opens, whose Send waits with the waiting line; and
// c-crash-context-recovery's (c-take) and C3, the report of a take a restart finds with its turn
// incomplete, as the person sees it.
import { existsSync, readFileSync, rmSync } from "node:fs";
import { join } from "node:path";
import { ROW_SYNC_WAIT_MS } from "../../../packages/claude-envoy/src/claude-transcript";
import { loadEarlier } from "./served-rows-answer";
import { UNDECIDED_LINE, WAITING_LINE } from "./served-rows-held";
import {
  heldReports as heldReportsOf,
  openCard,
  openInboxThread,
  proxyOf,
  type SendSurface,
  type ShownSend,
} from "./served-rows-held-kit";
import type { RowContext } from "./served-rows-run";
import { NOT_YET_KNOWN, TAKEN_UNSAVED } from "./served-rows-seams";
import type { Session } from "./served-rows-session";
import {
  check,
  field,
  jsonLines,
  PERSON,
  RowFailure,
  sleep,
  token,
  waitFor,
} from "./served-rows-stack";
import { type Delivery, Dispatch, type LiveView } from "./served-rows-view";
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

/** The rises of the bytes waiting in Claude Code's stdin that `Session.sampleStdin`'s file
 *  records, each a write of the bridge's. */
function stdinRises(path: string): { at: number; queued: number }[] {
  const readings = jsonLines(path).map((reading) => ({
    at: Number(reading.at),
    queued: Number(reading.queued),
  }));
  return readings.filter(
    (reading, at) => at > 0 && reading.queued > (readings[at - 1]?.queued ?? 0)
  );
}

/**
 * The first no-resume kill of step (13): F is handed over to a Claude Code that is frozen, so it
 * holds no take evidence, after Dispatch read F's handoff record and the stdin
 * handoff; the bridge is killed and nothing resumes it. Beyond the gone horizon F stays not yet
 * known: its row reads the undecided input's held line, never "Not delivered", with no Retry, and
 * a reload keeps it; past Dispatch's gone deadline its stored attempt is still pending.
 */
export async function goneUndecided(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const stdin = session.sampleStdin();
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
  // The frozen Claude Code reads nothing, so F's line stays in its stdin pipe, and the bridge
  // writes it only once its handover record is durable: the first rise from that record's time
  // on is F's write.
  const handoverAt = Date.parse(String(handover.at));
  const write = await waitFor(
    "the bridge's write of F's line to Claude Code's stdin",
    () => stdinRises(stdin).find((rise) => rise.at >= handoverAt),
    10_000,
    100
  ).catch(() => undefined);
  ctx.facts.handover = handover;
  ctx.facts.handedOverAt = recorded;
  ctx.facts.stdinWrite = write;
  check(
    recorded !== undefined && write !== undefined && Date.parse(recorded) < write.at,
    "Dispatch reads F's handoff record before the bridge hands F over: its stored handoff time is earlier than the bridge's write of F's line to Claude Code's stdin",
    {
      handedOverAt: recorded ?? null,
      stdinWriteAt: write === undefined ? null : new Date(write.at).toISOString(),
      attempt: await ctx.dispatch.latest(sent.id),
    }
  );
  await sleep(1000);
  await session.crash();
  const killedAt = Date.now();
  const past = await pastHorizon(ctx, view, sent.id, UNDECIDED_LINE, 150_000);
  await sleep(30_000);
  await view.reload();
  await view.shot("gone-undecided");
  const reloaded = await view.rowOf(sent.id);
  // Dispatch's gone-deadline pass reaches F within seconds of the gone horizon, so this read
  // comes well after the pass, whatever it did.
  const horizonMs = Number(ctx.stack.goneHorizon.replace(/s$/, "")) * 1000;
  await sleep(Math.max(0, killedAt + horizonMs * 2 + 15_000 - Date.now()));
  const stored = await ctx.dispatch.latest(sent.id);
  ctx.facts.killedAt = killedAt;
  ctx.facts.past = past;
  ctx.facts.reloaded = reloaded;
  ctx.facts.stored = stored;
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
  check(
    stored?.write_receipt === "pending" &&
      stored.write_receipt_expired_at == null &&
      stored.state !== "failed",
    "past Dispatch's gone deadline F's stored attempt is still pending, with no expiry recorded and not failed",
    stored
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
  await ctx.capture(view, "session-gone", { send: sentG.id, words: NOT_DELIVERED });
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
    await ctx.capture(view, "cannot-tell", { send: sent.id, words: NOT_YET_KNOWN });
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
 *  it, in the thread of `inReplyTo` where given, and gives the stored message's id. */
async function postSend(
  url: string,
  session: string,
  body: string,
  inReplyTo?: string
): Promise<string> {
  const answer = await fetch(`${url}/api/v1/agents/${encodeURIComponent(session)}/messages`, {
    method: "POST",
    headers: { "content-type": "application/json", "X-Dispatch-User": PERSON },
    body: JSON.stringify({
      body,
      delivery: "steer",
      ...(inReplyTo === undefined ? {} : { in_reply_to: inReplyTo }),
    }),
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
  const fallback = session.pluginLines(HANDOFF_FALLBACK);
  /** Each Send's model requests and transcript rows as they stand now, kept in the facts. */
  const runs = () => {
    const requests = sends.map((sent) => ctx.provider.carrying(sent.token));
    const rows = sends.map((sent) => session.userRows(sent.token).length);
    ctx.facts.requests = requests.map((carrying) =>
      carrying.map(({ seq, at, answeredAt }) => ({ seq, at, answeredAt }))
    );
    ctx.facts.rows = rows;
    return { requests, rows };
  };
  ctx.facts.sends = sends;
  runs();
  ctx.facts.records = records;
  ctx.facts.heldReports = heldReports;
  ctx.facts.marks = session.lines(HANDOFF_MARK).map((mark) => mark.line);
  ctx.facts.fallback = fallback;
  ctx.facts.attempts = await Promise.all(sends.map((sent) => main.latest(sent.id)));
  check(answered, "each Send reaches Claude Code and is answered, none held", ctx.facts.requests);
  // Claude Code can append a Send's row after the model request it makes for it, so each row is
  // read for as long as the plugin's own sync of that row waits, and a second row or model request
  // of a Send is watched for as long again before either is counted.
  const once = "each Send reaches Claude Code once: one model request and one transcript row";
  for (const [index, sent] of sends.entries())
    await waitFor(
      `Send ${index + 1}'s row in Claude Code's transcript (${sent.token})`,
      () => session.userRows(sent.token).length,
      ROW_SYNC_WAIT_MS,
      100
    ).catch((thrown: unknown) => {
      const { rows } = runs();
      throw new RowFailure(once, { requests: ctx.facts.requests, rows, wait: String(thrown) });
    });
  await waitFor(
    "a second transcript row or model request of a Send",
    () => {
      const { requests, rows } = runs();
      return requests.some((carrying) => carrying.length > 1) || rows.some((count) => count > 1);
    },
    ROW_SYNC_WAIT_MS,
    200
  ).catch(() => false);
  const { requests, rows } = runs();
  check(
    requests.every((carrying) => carrying.length === 1) && rows.every((count) => count === 1),
    once,
    { requests: ctx.facts.requests, rows }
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

// ---- c-crash-context-recovery: (c-take) and C3, a take a restart finds with its turn incomplete --

type Rec = Record<string, unknown>;

/** Which turn of F's take the kill leaves: cut mid-answer (c-take), or ended by its own result
 *  after a Bash call (C3). */
type IncompleteTurn = "stopped" | "ended";

/** The words Dispatch shows of each part's report (attempt-outcome.ts, takenText): the turn the kill cut,
 *  whose model answer had only begun, so no tool is recorded and a response reached Claude Code;
 *  and the turn whose own result the journal holds, whose output record names Bash. */
const TAKEN_TEXT: Record<IncompleteTurn, string> = {
  stopped:
    "Taken by the session; the session stopped before this turn finished. The session may have started tools that Legion could not record. The restarted session's history does not hold this message.",
  ended:
    "Taken by the session; its transcript record was not saved. It may have started these tools: Bash. The restarted session's history does not hold this message.",
};

/** The opening each part's text must never read: the other part's. */
const OTHER_OPENING: Record<IncompleteTurn, string> = {
  stopped: "its transcript record was not saved",
  ended: "the session stopped before this turn finished",
};

/** takenText's words for a turn the capture proved reached no model, which neither part's is. */
const NO_TOOL_USE = "It recorded no tool use.";

/**
 * Runs each part of a row on sessions of its own and keeps its facts under its name. A part that
 * fails ends only itself, so every part leaves its evidence; the row then fails on the first
 * part's failure.
 */
async function parts(
  ctx: RowContext,
  list: [string, (facts: Rec) => Promise<void>][]
): Promise<void> {
  const outcomes: Rec = {};
  ctx.facts.parts = outcomes;
  let first: unknown;
  for (const [name, run] of list) {
    const facts: Rec = {};
    ctx.facts[name] = facts;
    try {
      await run(facts);
      outcomes[name] = "pass";
    } catch (error) {
      first ??= error;
      outcomes[name] =
        error instanceof RowFailure
          ? `fail: ${error.assertion}`
          : `error: ${String(error).split("\n")[0]}`;
    }
    ctx.record.emit({
      kind: "row-part",
      row: ctx.row,
      pin: ctx.pin,
      part: name,
      outcome: outcomes[name],
    });
  }
  if (first !== undefined) throw first;
}

/** The newest attempt of message `id`, found among its thread's entries: Dispatch's read of a
 *  message in a thread answers the whole thread, the root as `message`. */
async function threadAttempt(ctx: RowContext, id: string): Promise<Delivery | undefined> {
  const answer = await fetch(`${ctx.stack.dispatch}/api/v1/messages/${id}`, {
    headers: { "X-Dispatch-User": PERSON },
    signal: AbortSignal.timeout(10_000),
  });
  if (!answer.ok) throw new Error(`Dispatch answered ${answer.status} to the read of ${id}`);
  const thread: unknown = await answer.json();
  const replies = field(thread, "replies");
  const entry = [field(thread, "message"), ...(Array.isArray(replies) ? replies : [])].find(
    (each) => field(each, "id") === id
  );
  const deliveries = field(entry, "deliveries");
  return Array.isArray(deliveries) ? (deliveries.at(-1) as Delivery | undefined) : undefined;
}

/** The journal record `predicate` names, once both the local file and the store's row hold it. */
async function durableRecord(
  session: Session,
  predicate: (record: Rec) => boolean
): Promise<Rec | undefined> {
  const inFile = session.journalFile().find(predicate);
  if (!inFile) return undefined;
  return (await session.journalStore()).some(predicate) ? inFile : undefined;
}

/**
 * M0, the root of F's Inbox thread, as coded-gone makes it: the Inbox lists a thread only under a
 * root no session accepted as its turn, once a session replied in it, and a Send from the live
 * view is accepted. So M0 is a message an agent sends for the person under the person's own
 * token, whose accept is refused ACCEPT_WRITTEN_BY_AGENT, so it stays the session's card; the
 * session's reply is then posted as an agent's reply is. Gives M0's id once the turn of its card,
 * where Claude Code runs one, has ended, so F starts a turn of its own.
 */
async function inboxRoot(ctx: RowContext, session: Session, facts: Rec): Promise<string> {
  const turns = session.turnsEnded();
  const minted = await fetch(`${ctx.stack.dispatch}/api/v1/me/agent-tokens`, {
    method: "POST",
    headers: { "X-Dispatch-User": PERSON, "content-type": "application/json" },
    body: JSON.stringify({ name: token("taken-incomplete-agent") }),
    signal: AbortSignal.timeout(10_000),
  });
  const personal = field(await minted.json().catch(() => undefined), "token");
  const m0Token = token("M0");
  const sent = await fetch(`${ctx.stack.dispatch}/api/v1/agents/${session.id}/messages`, {
    method: "POST",
    headers: { authorization: `Bearer ${String(personal)}`, "content-type": "application/json" },
    body: JSON.stringify({
      body: `Taken-incomplete row M0, which an agent sends for the person: reply with ${m0Token}.`,
      delivery: "aside",
    }),
    signal: AbortSignal.timeout(30_000),
  });
  const stored: unknown = await sent.json().catch(() => undefined);
  const m0 = String(field(stored, "id"));
  const acceptRoute = new RegExp(`^/api/v1/messages/${m0}/deliveries/\\d+/accept$`);
  const accept = await waitFor(
    "the session's accept of M0",
    () =>
      proxyOf(session).exchanges.find(
        (exchange) =>
          exchange.method === "POST" &&
          acceptRoute.test(exchange.path) &&
          exchange.status !== undefined
      ),
    60_000,
    500
  ).catch(() => undefined);
  const attempt = await threadAttempt(ctx, m0);
  const replied = await fetch(`${ctx.stack.dispatch}/api/v1/messages/${m0}/reply`, {
    method: "POST",
    headers: {
      authorization: `Bearer ${readFileSync(ctx.stack.agentTokenFile, "utf8").trim()}`,
      "content-type": "application/json",
    },
    body: JSON.stringify({
      actor: { kind: "session", id: session.id },
      attempt: attempt?.attempt ?? 1,
      body: "Served rows: the session's reply to M0.",
    }),
    signal: AbortSignal.timeout(10_000),
  });
  const cardTurn = await waitFor(
    "the turn of M0's card to end",
    () =>
      ctx.provider.carrying(m0Token).some((request) => request.endedAt !== undefined) &&
      session.turnsEnded() > turns,
    60_000,
    200
  ).catch(() => false);
  facts.m0 = {
    id: m0,
    mintStatus: minted.status,
    sendStatus: sent.status,
    stored,
    accept,
    attempt,
    replyStatus: replied.status,
    cardTurn,
  };
  check(
    minted.ok &&
      sent.ok &&
      typeof field(stored, "id") === "string" &&
      accept?.status === 409 &&
      accept.code === "ACCEPT_WRITTEN_BY_AGENT" &&
      attempt !== undefined &&
      attempt.accepted_as == null &&
      replied.ok,
    "M0, sent under the person's own agent token, stays the session's card, its accept refused ACCEPT_WRITTEN_BY_AGENT, and the session's reply gives the person's Inbox its thread",
    facts.m0
  );
  return m0;
}

/** Reads `surface` every half second until it shows `text` or 30 s passed, keeps a screenshot,
 *  closes its page, and gives what it showed last. */
async function readSurface(
  surface: SendSurface,
  text: string,
  shot: string
): Promise<ShownSend | undefined> {
  const shown = await waitFor(
    `the surface to show ${text}`,
    async () => {
      const read = await surface.read();
      return read?.text.includes(text) ? read : undefined;
    },
    30_000,
    500
  ).catch(() => surface.read());
  await surface.shot(shot).catch(() => undefined);
  await surface.page.close().catch(() => undefined);
  return shown;
}

/** How many times the tool `marker` counts ran: each run appends one line. */
function toolRuns(marker: string): number {
  return existsSync(marker) ? Bun.file(marker).size / "ran\n".length : 0;
}

/**
 * One part of taken-incomplete: F, the person's Send in M0's Inbox thread, is taken from its echo
 * or its result while every append Claude Code makes to its transcript fails, so no row of it is
 * written and the bridge answers it take_unrecorded, and the plugin posts nothing of it. The whole
 * session is killed within the take's 30 s sync bound, with F's turn cut mid-answer once the
 * answer's first content block has ended (stopped) or ended by its own result after a Bash call
 * (ended), and started again with the transcript still unwritable, a storage fault that outlasts
 * the restart: otherwise the start's lost-row repair writes F's turn back from the rows Claude
 * Code showed on its stdout, and the restart takes F whole from them, so a restart finds a take
 * with its turn incomplete only where that repair cannot write. The repair stays owed, the restart
 * takes F with its turn incomplete, nothing replays, the restart's report reaches the restarted
 * plugin on F's transcript_unread line, the plugin posts it once, and F's live row, card and
 * Inbox thread read its words.
 */
async function takenIncompletePart(
  ctx: RowContext,
  turn: IncompleteTurn,
  facts: Rec
): Promise<void> {
  const expected = TAKEN_TEXT[turn];
  const { session, view } = await ctx.anchored();
  const root = await inboxRoot(ctx, session, facts);
  const f = token("F");
  const marker = join(ctx.dir, `tool-runs-${f}`);
  // Claude Code shows F's echo only with the answer's first assistant line, once that block has
  // ended, and the unwritable transcript leaves no row to take F by: an answer stalled inside its
  // first block would leave F with no take before the kill.
  ctx.provider.plan(
    f,
    turn === "stopped"
      ? { kind: "stall", blockEnded: true }
      : { kind: "tool", command: `echo ran >> ${marker} # ${f}` }
  );
  const kept = session.failTranscriptWrites();
  try {
    const id = await postSend(
      ctx.stack.dispatch,
      session.id,
      `Taken-incomplete row F (${turn}), in M0's thread: reply with ${f}.`,
      root
    );
    const receiptRoute = new RegExp(`^/api/v2/messages/${id}/deliveries/\\d+/write-receipts$`);
    const replyRoute = new RegExp(`^/api/v1/messages/${id}/reply$`);
    const postsTo = (route: RegExp) =>
      proxyOf(session).exchanges.filter(
        (exchange) => exchange.method === "POST" && route.test(exchange.path)
      );
    const handover = await waitFor(
      "F's handover record",
      () =>
        session.journalFile().find((record) => record.kind === "handover" && record.message === id),
      90_000,
      50
    );
    const uuid = String(handover.uuid);
    const take = await waitFor(
      "F's take in the journal's file and the store's row",
      () => durableRecord(session, (record) => record.kind === "take" && record.uuid === uuid),
      60_000,
      200
    ).catch(() => undefined);
    const unrecorded = await waitFor(
      "the bridge's take_unrecorded answer of F",
      () =>
        session.lines(
          new RegExp(
            `Envoy delivery ${String(handover.id)} is taken, and is answered take_unrecorded`
          )
        )[0],
      30_000,
      100
    ).catch(() => undefined);
    const sealed = (record: Rec) =>
      record.kind === "sealed" &&
      record.cause === undefined &&
      Array.isArray(record.handovers) &&
      record.handovers.some((attempt) => field(attempt, "uuid") === uuid);
    const reached =
      turn === "stopped"
        ? await waitFor(
            "the stand-in to hold F's answer",
            () => ctx.provider.holding(f),
            30_000,
            100
          )
            .then(() => true)
            .catch(() => false)
        : await waitFor(
            "F's turn to reach its own result, its seal durable",
            () => durableRecord(session, sealed),
            25_000,
            200
          )
            .then(() => true)
            .catch(() => false);
    const journal = session.journalFile();
    const beforeKill = {
      attempt: await threadAttempt(ctx, id),
      receipts: postsTo(receiptRoute),
      replies: postsTo(replyRoute),
      unsynced: session
        .lines(new RegExp(`Envoy delivery ${String(handover.id)} is taken, but`))
        .map((line) => line.line),
      rows: session.userRows(f).length,
      outputs: journal
        .filter(
          (record) =>
            record.kind === "output" &&
            Array.isArray(record.handovers) &&
            record.handovers.some((attempt) => field(attempt, "uuid") === uuid)
        )
        .map((record) => record.tool_names ?? []),
      sealed: journal.filter(sealed),
      toolRuns: toolRuns(marker),
    };
    await session.crash();
    const killedAt = Date.now();
    Object.assign(facts, {
      id,
      handover,
      take,
      unrecorded,
      reached,
      beforeKill,
      killedAt,
      killAfterAnswerMs: unrecorded === undefined ? null : killedAt - unrecorded.at,
    });
    check(
      take !== undefined &&
        (take.evidence === "echo" || take.evidence === "result") &&
        beforeKill.rows === 0 &&
        unrecorded !== undefined,
      "before the kill F's take is durable from its echo or its result, with no transcript row, and the bridge answers it take_unrecorded",
      { take, rows: beforeKill.rows, unrecorded }
    );
    check(
      beforeKill.receipts.length === 0 &&
        beforeKill.replies.length === 0 &&
        beforeKill.unsynced.length === 0 &&
        beforeKill.attempt?.write_receipt === "pending" &&
        beforeKill.attempt.taken == null &&
        beforeKill.attempt.reply_id == null,
      "before the kill no write receipt or reply of F is posted and no transcript_unread line of it goes out: Dispatch holds F pending, so its taken text can come only from the restart's report",
      beforeKill
    );
    if (turn === "stopped")
      check(
        reached && beforeKill.sealed.length === 0,
        "the kill cuts F's turn mid-answer: the stand-in holds the rest of F's answer, and the journal holds no seal of F's turn",
        { reached, sealed: beforeKill.sealed }
      );
    else
      check(
        reached &&
          beforeKill.toolRuns === 1 &&
          beforeKill.outputs.some((names) => Array.isArray(names) && names.includes("Bash")),
        "F's turn ran Bash once and reached its own result before the kill: an output record names Bash, and the turn's seal, with no cause, is durable",
        { reached, toolRuns: beforeKill.toolRuns, outputs: beforeKill.outputs }
      );
    const restartedAt = Date.now();
    session.launch();
    await session.registered(120_000, restartedAt);
    const repairLine = await waitFor(
      "the start's repair of F's turn to fail its write",
      () =>
        session.lines(
          /the start's lost rows could not be written and synced, and the repair stays owed/,
          restartedAt
        )[0],
      60_000,
      200
    ).catch(() => undefined);
    const decided = await waitFor(
      "the restart's decision of F",
      () => session.lines(new RegExp(`the restart [a-z ]*attempt ${uuid}`), restartedAt)[0],
      90_000,
      200
    ).catch(() => undefined);
    const owed = await durableRecord(
      session,
      (record) => record.kind === "repair_owed" && Date.parse(String(record.at)) >= restartedAt
    );
    const repaired = session
      .journalFile()
      .filter((record) => record.kind === "repair_done" && Number(record.seq) > Number(owed?.seq));
    const stored = await waitFor(
      "Dispatch to store F's taken report",
      async () => {
        const attempt = await threadAttempt(ctx, id);
        return attempt?.write_receipt === "taken" ? attempt : undefined;
      },
      120_000,
      500
    ).catch(() => threadAttempt(ctx, id));
    await view.reload();
    const row = await view
      .until(
        "F's live row to read its taken text",
        async () => {
          const shown = await view.rowOf(id);
          return shown?.text.includes(expected) ? shown : undefined;
        },
        30_000
      )
      .catch(() => view.rowOf(id));
    await view.shot(`taken-incomplete-${turn}`);
    const card = await readSurface(await openCard(ctx, session, id), expected, `card-${turn}`);
    const thread = await readSurface(await openInboxThread(ctx, root), expected, `thread-${turn}`);
    const posts = postsTo(receiptRoute).map((exchange) => {
      let taken: unknown;
      try {
        taken = field(JSON.parse(exchange.body ?? ""), "taken");
      } catch {}
      return { ...exchange, taken };
    });
    const plugin = session.processes().plugin;
    const handoversAfter = session
      .journalFile()
      .filter(
        (record) =>
          record.kind === "handover" &&
          record.uuid === uuid &&
          Date.parse(String(record.at)) >= restartedAt
      ).length;
    const requests = ctx.provider.carrying(f).filter((request) => !request.toolResult).length;
    Object.assign(facts, {
      restartedAt,
      repairLine: repairLine?.line,
      owed,
      repaired,
      decided: decided?.line,
      stored,
      row,
      card,
      thread,
      posts,
      plugin,
      handoversAfter,
      requests,
      toolRuns: toolRuns(marker),
      rowsAfter: session.userRows(f).length,
    });
    check(
      repairLine !== undefined && owed !== undefined && repaired.length === 0,
      "the start's repair of F's turn cannot write into the unwritable transcript and stays owed: the journal holds this start's repair_owed and no repair_done after it",
      { repairLine: repairLine?.line, owed, repaired }
    );
    check(
      decided?.line.includes(`the restart takes attempt ${uuid}, with its turn incomplete`) ===
        true,
      "the restart takes F with its turn incomplete",
      { decided: decided?.line }
    );
    const reads = (shown: { text: string; controls: string[] } | undefined) =>
      shown !== undefined &&
      shown.text.split(expected).length === 2 &&
      !shown.text.includes(OTHER_OPENING[turn]) &&
      !shown.text.includes(NO_TOOL_USE) &&
      !shown.controls.some((control) => /retry/i.test(control));
    check(
      reads(row) && reads(card),
      `F's live row and card read "${expected}" once, never "${OTHER_OPENING[turn]}" or "${NO_TOOL_USE}", with no Retry`,
      { row, card }
    );
    // The ended part's words are the state's own: "its transcript record was not saved".
    if (turn === "ended")
      await ctx.capture(view, "take-record-not-saved", { send: id, words: expected });
    check(
      reads(thread),
      `F's Inbox thread reads "${expected}" once, never "${OTHER_OPENING[turn]}" or "${NO_TOOL_USE}", with no Retry`,
      thread
    );
    const [post] = posts;
    check(
      posts.length === 1 &&
        post !== undefined &&
        post.outcome === "forwarded" &&
        (post.status ?? 0) >= 200 &&
        (post.status ?? 0) < 300 &&
        post.caller.role === "plugin" &&
        post.caller.pid === plugin?.pid &&
        post.at >= restartedAt &&
        field(post.taken, "reason") === "turn_incomplete" &&
        (field(post.taken, "turn_ended") === true) === (turn === "ended") &&
        field(stored?.taken, "reason") === "turn_incomplete" &&
        (field(stored?.taken, "turn_ended") === true) === (turn === "ended"),
      `the restarted plugin posts exactly one taken receipt of F, with turn_incomplete and ${turn === "ended" ? "" : "no "}turn_ended, and Dispatch stores it`,
      { posts, plugin, stored }
    );
    check(
      handoversAfter === 0 &&
        requests === 1 &&
        session.userRows(f).length === 0 &&
        (turn === "stopped" || toolRuns(marker) === 1),
      `nothing replays: no handover of F after the restart, one model request carries F, no transcript row of it${turn === "ended" ? ", and Bash ran once" : ""}`,
      { handoversAfter, requests, rows: session.userRows(f).length, toolRuns: toolRuns(marker) }
    );
  } finally {
    kept();
    ctx.provider.release(f);
  }
}

/**
 * c-crash-context-recovery's (c-take) and C3 on the served stack, each in a part of its own
 * (takenIncompletePart): the turn the kill cut (stopped) and the turn that reached its own result
 * after a Bash call (ended).
 */
export async function takenIncomplete(ctx: RowContext): Promise<void> {
  await parts(ctx, [
    ["stopped", (facts) => takenIncompletePart(ctx, "stopped", facts)],
    ["ended", (facts) => takenIncompletePart(ctx, "ended", facts)],
  ]);
}

/** The bridge's inbox socket, as Claude Code's environment names it (LEGION_CLAUDE_INBOX), which
 *  the claude-envoy server it starts reads. */
function inboxSocket(session: Session): string {
  const claude = session.claude();
  if (!claude) throw new Error("no Claude Code of the session runs");
  const prefix = "LEGION_CLAUDE_INBOX=";
  const entry = readFileSync(`/proc/${claude.pid}/environ`, "utf8")
    .split("\0")
    .find((each) => each.startsWith(prefix));
  if (!entry) throw new Error("Claude Code's environment names no LEGION_CLAUDE_INBOX");
  return entry.slice(prefix.length);
}

interface ConnectTry {
  at: number;
  errors: { at: number; code: string | null; message: string }[];
}

/** The claude-envoy server's tries to reach the inbox socket `socket`, from the errors its
 *  sockets met: errors less than 500 ms apart are one try's, whose line connection and receipts
 *  connection it opens together. */
function connectTries(session: Session, socket: string): ConnectTry[] {
  const tries: ConnectTry[] = [];
  for (const error of session.socketErrors().filter((each) => each.message.includes(socket))) {
    const last = tries.at(-1);
    const lastAt = last?.errors.at(-1)?.at;
    if (last && lastAt !== undefined && error.at - lastAt < 500) last.errors.push(error);
    else tries.push({ at: error.at, errors: [error] });
  }
  return tries;
}

/** Whether an attempt's stored fields read as one waiting for its write receipt: `pending`, with
 *  no expiry, hold, reply, withdrawal or reply reason, not failed, and its handoff none or
 *  pending, as the accept asked, never recorded. */
function waiting(attempt: Delivery | undefined): boolean {
  return (
    attempt !== undefined &&
    attempt.write_receipt === "pending" &&
    attempt.write_receipt_expired_at == null &&
    attempt.held_reason == null &&
    attempt.reply_id == null &&
    attempt.withdrawn_at == null &&
    attempt.reply_reason == null &&
    attempt.state !== "failed" &&
    (attempt.handoff == null || attempt.handoff === "none" || attempt.handoff === "pending")
  );
}

/**
 * A pane whose inbox connection never opens while the session reads live: once the session is up,
 * before its first Send, the bridge's inbox socket is removed, so each connection the claude-envoy
 * server opens for F's line fails before it opens, and the server gives the frame back for Envoy
 * to offer again. The server logs nothing of such a failure, so the session runs it under the
 * preload that keeps each socket error (`pluginSocketErrors`), and a line that reached the bridge
 * on an older connection would leave a handover record. Over at least two offers F's stored
 * attempt reads as waiting, and its card shows the waiting line.
 */
export async function inboxNeverOpens(ctx: RowContext): Promise<void> {
  const session = await ctx.session({ pluginSocketErrors: true });
  const view = await ctx.view(session);
  const plugin = session.plugin();
  const socket = inboxSocket(session);
  rmSync(socket);
  ctx.record.emit({ kind: "inbox-socket-removed", session: session.id, socket });
  const f = token("F");
  const sent = await view.send(`Inbox never opens F: reply with ${f}.`);
  const offers: (ConnectTry & { socketPresent: boolean; attempt: Delivery | undefined })[] = [];
  await waitFor(
    "two tries of the claude-envoy server to hand F's line over",
    async () => {
      const tries = connectTries(session, socket);
      // A try is read once the next has begun or 1 s has passed, so its errors are all in.
      for (const [at, each] of tries.entries()) {
        if (at < offers.length) continue;
        if (tries[at + 1] === undefined && Date.now() - each.at < 1_000) break;
        offers.push({
          ...each,
          socketPresent: existsSync(socket),
          attempt: await ctx.dispatch.latest(sent.id),
        });
      }
      return offers.length >= 2 ? true : undefined;
    },
    90_000,
    200
  ).catch(() => undefined);
  const card = await openCard(ctx, session, sent.id);
  const shown = await waitFor(
    "F's card to show the waiting line",
    async () => {
      const read = await card.read();
      return read?.text.includes(WAITING_LINE) ? read : undefined;
    },
    30_000,
    500
  ).catch(() => card.read());
  await card.shot("card-F");
  // Past the relay's third failed offer, about 3 s after its first, at which a give-up would
  // settle F.
  await sleep(10_000);
  const after = await ctx.dispatch.latest(sent.id);
  const handed = session
    .journalFile()
    .filter((record) => record.kind === "handover" && record.message === sent.id);
  const pluginAfter = session.plugin();
  Object.assign(ctx.facts, {
    socket,
    sent,
    offers,
    tries: connectTries(session, socket).length,
    card: shown ?? null,
    after,
    handed,
    plugin: { before: plugin ?? null, after: pluginAfter ?? null },
  });
  check(
    offers.every((offer) => waiting(offer.attempt)) && waiting(after),
    "at each offer and after them F's stored attempt waits: write receipt pending, no expiry, hold, reply, withdrawal or reply reason, not failed, handoff none or pending",
    { offers: offers.map((offer) => offer.attempt), after }
  );
  check(
    shown?.text.includes(WAITING_LINE) === true,
    `past those offers F's card shows the waiting line, "${WAITING_LINE}"`,
    shown ?? null
  );
  check(
    offers.length >= 2 && offers.every((offer) => !offer.socketPresent),
    "the bridge's inbox socket stays removed through at least two offers of F",
    { socket, offers }
  );
  check(
    offers.every((offer) =>
      offer.errors.some((error) => error.code === "ENOENT" || error.code === "ECONNREFUSED")
    ),
    "at each offer the claude-envoy server's connection to the inbox fails before it opens",
    offers.map((offer) => ({ at: offer.at, errors: offer.errors }))
  );
  check(
    handed.length === 0,
    "no line of F reaches the bridge: its journal holds no handover of F",
    handed
  );
  check(
    plugin !== undefined && pluginAfter?.pid === plugin.pid,
    "the claude-envoy server lives through the offers",
    { before: plugin, after: pluginAfter }
  );
}
