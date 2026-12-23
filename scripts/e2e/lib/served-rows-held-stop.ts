// c-held-status-view's served rows on two set-ups, under its named test "held status reaches the
// live view and changes no delivery decision": Claude Code frozen with a person's Send F handed over
// and undecided, the Sends behind it waiting in the bridge's queue (S1 to S4, Unlisted, Stale and
// Stale-restart); and a Stop with F queued in Claude Code itself, behind Claude Code's own
// background-task turn or behind the Stop hooks of a person's turn (S5a to S5f, and Stop-check).
// Beside them, a Stop of two Sends of distinct words, the first started and the second behind it,
// beside a bridge that takes receipts and in a session whose plugin keeps records.
import { join } from "node:path";
import { BEHIND_LINE, poisonReads, UNDECIDED_LINE, WAITING_LINE } from "./served-rows-held";
import {
  type BackgroundTask,
  controlClaude,
  handedLine,
  handoverOf,
  openCard,
  ownTurnAhead,
  type PromptHook,
  promptHook,
  proxyOf,
  queuedInClaude,
  resume,
  type SendSurface,
  type ShownSend,
  sendAgentMessage,
  startBackgroundTask,
  stopCleanly,
  suspend,
  type Unlisted,
  unlist,
} from "./served-rows-held-kit";
import type { Plan } from "./served-rows-provider";
import type { RowContext } from "./served-rows-run";
import { pluginKind, pluginKindHolds, type Session, type StderrLine } from "./served-rows-session";
import { check, field, jsonLines, sleep, token, waitFor } from "./served-rows-stack";
import type { Delivery, LiveView, RowState, SentMessage } from "./served-rows-view";
import { alive, type OwnedProcess } from "./session-recovery-host";

// A Stop hook of this long keeps Claude Code from running the input it reads (stop-writable's).
const STOP_HOOK_SECONDS = 8;

/** The card's words of a Send a Stop named (TargetedMessageCard), and the live row's. */
const WITHDRAWN_CARD = "A stop withdrew this message before it ran.";
const NOT_RUN = "Not run";

/** The opening words of the text table's gone-session text (attempt-outcome.ts, nativeWriteNotice). */
const NOT_DELIVERED = "Not delivered";

/** The error the current plugin posts for a Send whose line the bridge answers withdrawn by a Stop
 *  that never named it (bridgeWithdrewReply, packages/claude-envoy): a withdrawal made late. */
const LATE_WITHDRAWAL =
  /^Claude Code did not run this message: the Legion bridge withdrew it \(withdrawn by a stop of turn \S+\)\. Send it again to run it\.$/;

/** The bridge's unit rows of claims no served row reaches on 2.1.310 and 2.1.311. */
const STALL_STAND_IN_ROW =
  "TestAStopWhoseStoreStallsWhileClaudeCodeStartsTheQueuedSendInterruptsIt";
// A line is saved behind an undecided input only for the instant between that input's undecided
// mark and its pass bound, which a frozen 2.1.310 or 2.1.311 makes one moment: the Sends behind it
// stay plain queued lines until then, and the first of them goes past it then.
const SAVED_LINE_ROW = "TestAStopRecordsTheSavedSendsItWithdrawsBeforeItsInterrupt";

/** `text` as a pattern that matches it alone. */
function literal(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/** A person's Send of a row: its name in the row, its run token, its words and the stored
 *  message. */
interface Sent {
  name: string;
  token: string;
  body: string;
  id: string;
  sent: SentMessage;
}

/** Sends the person's Send `name` of `row` from the composer, its answer planned as `plan` where
 *  given. */
async function sendNamed(
  ctx: RowContext,
  view: LiveView,
  row: string,
  name: string,
  plan?: Plan
): Promise<Sent> {
  const t = token(name);
  if (plan) ctx.provider.plan(t, plan);
  const body = `${row} ${name}: reply with ${t}.`;
  const sent = await view.send(body);
  return { name, token: t, body, id: sent.id, sent };
}

/** The journal's handover records of the person's Send `id`, in their order. */
function handovers(session: Session, id: string): Record<string, unknown>[] {
  return session.journalFile().filter((r) => r.kind === "handover" && r.message === id);
}

/** The journal's withdrawn records of the person's Send `id`, but those a Stop's pending outcome
 *  keeps provisional. */
function withdrawals(session: Session, id: string): Record<string, unknown>[] {
  return session
    .journalFile()
    .filter((r) => r.kind === "withdrawn" && r.message === id && r.provisional !== true);
}

/** Whether a journal record is a withdrawn record of the person's Send `id`, provisional or not: a
 *  Stop still waiting for its outcome records a withdrawal provisional, names the Send once that
 *  record is durable, and confirms it after its answer, and a restart finds a provisional one
 *  standing (claudebridge's withdrawalRecords, standingWithdrawals). */
function withdrawalOf(id: string): (r: Record<string, unknown>) => boolean {
  return (r) => r.kind === "withdrawn" && r.message === id;
}

/** The time a journal record names. */
function recordAt(record: Record<string, unknown> | undefined): number | undefined {
  const at = record === undefined ? Number.NaN : Date.parse(String(record.at));
  return Number.isNaN(at) ? undefined : at;
}

/** The bridge's lines since `since` that a Stop cancels the frame `uuid`. */
function cancelsOf(session: Session, uuid: string, since: number): StderrLine[] {
  return session.lines(
    new RegExp(`stop \\S+ cancels ${literal(uuid)}, a frame Claude Code has not started`),
    since
  );
}

interface CancelAnswer {
  at: number;
  cancelled: boolean;
}

/** Claude Code's answer to the first cancel of the frame `uuid` since `since`, from the bridge's
 *  line. */
function cancelAnswer(session: Session, uuid: string, since: number): CancelAnswer | undefined {
  const found = session.lines(
    new RegExp(`Claude Code answered legion-cancel-\\d+ of ${literal(uuid)}: `),
    since
  )[0];
  return found ? { at: found.at, cancelled: /cancelled true$/.test(found.line) } : undefined;
}

/** The bridge's answer to a Stop pressed at `since`, from its own line. */
interface BridgeAnswer {
  at: number;
  outcome: string;
  ms: number;
  withdrew: string;
}

function bridgeAnswer(session: Session, since: number): BridgeAnswer | undefined {
  const found = session.lines(/stop \S+ of turn \S+: \S+ in \d+ ms, withdrew /, since)[0];
  const parts = found?.line.match(/: (\S+) in (\d+) ms, withdrew (.*)$/);
  return found && parts
    ? {
        at: found.at,
        outcome: parts[1] as string,
        ms: Number(parts[2]),
        withdrew: parts[3] as string,
      }
    : undefined;
}

/** When the bridge said the delivery `id` is taken, at or after `since`. */
function takenAt(session: Session, id: string, since = 0): number | undefined {
  return session.lines(new RegExp(`Envoy delivery ${literal(id)} is taken`), since)[0]?.at;
}

/** The restart's decision of the attempt `uuid`, from the bridge's line, at or after `since`. */
function restartDecision(session: Session, uuid: string, since: number): string | undefined {
  return session.lines(
    new RegExp(`the restart (takes|withdraws|keeps|leaves|hands) attempt ${literal(uuid)}`),
    since
  )[0]?.line;
}

/** Dispatch's answer to a Stop press, or the press's failure. */
type StopReply =
  | { pressedAt: number; answeredAt: number; status: number; body: unknown }
  | { error: string };

/** Presses Stop on the live view, and gives when and the answer to come. */
function pressStop(view: LiveView): { pressedAt: number; reply: Promise<StopReply> } {
  const reply: Promise<StopReply> = view
    .stop()
    .catch((error: unknown) => ({ error: String(error) }));
  return { pressedAt: Date.now(), reply };
}

/** The Dispatch messages a Stop's answer names withdrawn. */
function namedBy(reply: StopReply): string[] {
  const listed = "body" in reply ? field(reply.body, "withdrawn") : undefined;
  return Array.isArray(listed) ? listed.map(String) : [];
}

function stoppedReply(reply: StopReply): boolean {
  return "status" in reply && reply.status === 200 && field(reply.body, "outcome") === "stopped";
}

function occurrences(text: string, part: string): number {
  return part === "" ? 0 : text.split(part).length - 1;
}

/** Whether a surface of a Send offers to send it again: a Retry or Send-again control, or the
 *  words that invite a new Send. */
function invites(shown: { text: string; controls: string[] } | undefined): boolean {
  return (
    shown !== undefined &&
    (shown.controls.some((control) => /retry|send again/i.test(control)) ||
      /send a new message/i.test(shown.text))
  );
}

/** Whether a live row holds `text` among its notices or its words. */
function rowShows(row: RowState | undefined, text: string): boolean {
  return (
    row !== undefined &&
    (row.notices.some((notice) => notice.includes(text)) || row.text.includes(text))
  );
}

/** Whether a card shows `text`. */
function cardShows(card: ShownSend | undefined, text: string): boolean {
  return card?.text.includes(text) ?? false;
}

/** The card of the Send `id`, read once, with a screenshot of it. */
async function readCard(
  ctx: RowContext,
  session: Session,
  id: string,
  name: string
): Promise<ShownSend | undefined> {
  const card = await openCard(ctx, session, id);
  const shown = await waitFor("the card to show", () => card.read(), 30_000, 500).catch(
    () => undefined
  );
  await card.shot(`card-${name}`);
  return shown;
}

/** Kills the bridge (SIGKILL; Claude Code and claude-envoy end with it), runs `between`, starts the
 *  next bridge on the same session and waits for its registration. Gives when it started. */
export async function killAndRestart(
  session: Session,
  between: () => void | Promise<void> = () => {}
): Promise<number> {
  const oldPlugin = session.plugin();
  await session.killBridge();
  await between();
  const at = Date.now();
  session.launch();
  await waitFor("the old claude-envoy to end", () => !oldPlugin || !alive(oldPlugin), 30_000, 100);
  await session.registered(120_000, at);
  return at;
}

/** The seam bridge's fault on the journal's syncs (claudebridge's servedrowsseams_test.go, journal
 *  seam). A sync that fails cuts the journal's file back to its last durable batch, so a failed
 *  record is in neither the file nor the store, where a stalled store would leave it in the file,
 *  which the next open joins to the store's copy (claudebridge's JournalSink). */
const JOURNAL_FAULT = {
  name: "journal: its syncs fail from a Stop's records on, so what the bridge records after them reaches neither the journal's file nor its store",
};

/** Kills the bridge while the journal fails, and starts the next with the journal passing. A
 *  failed append waits a second for its retry, and nothing else is appended meanwhile, so the seam
 *  goes back to pass at a failure, and the kill comes before that retry: nothing recorded after the
 *  fault began reaches the journal. `from` is the earliest failure to time this from. */
async function killWhileJournalFails(
  session: Session,
  from: number,
  between: () => void | Promise<void> = () => {}
): Promise<{ failedAt: number; restartedAt: number }> {
  const seams = join(session.seamDir, "seams.jsonl");
  const failedAt = await waitFor(
    "a failed sync of the journal",
    () =>
      jsonLines(seams).find(
        (event) =>
          event.event === "sync_failed" && event.seam === "journal" && Number(event.at_ms) >= from
      )?.at_ms,
    5_000,
    10
  );
  await session.seamMode("journal", "pass");
  return { failedAt: Number(failedAt), restartedAt: await killAndRestart(session, between) };
}

/** Claude Code frozen (SIGSTOP of its own pid, checked by its start) with every read of its
 *  transcript failing, and the call that gives both back. */
interface Frozen {
  claude: OwnedProcess | undefined;
  readable: (() => void) | undefined;
}

function freezeUnreadable(session: Session): Frozen {
  const readable = session.unreadableTranscript();
  try {
    return { claude: session.freeze(), readable };
  } catch (error) {
    readable();
    throw error;
  }
}

/** Makes the transcript readable again and continues the frozen Claude Code where it still runs. */
function unfreeze(session: Session, frozen: Frozen): void {
  frozen.readable?.();
  frozen.readable = undefined;
  if (frozen.claude && alive(frozen.claude)) session.thaw(frozen.claude);
  frozen.claude = undefined;
}

/** held-undecided-behind's Sends (served-rows-held.ts) on a frozen Claude Code: F handed over to
 *  it, G sent 1 s after F's wait start and H 4 s after, each planned as `plans` says. G and H reach
 *  the bridge on the plugin's pipelined lines and wait in its queue. */
async function sendsBehindFrozen(
  ctx: RowContext,
  view: LiveView,
  row: string,
  plans: { f?: Plan; g?: Plan; h?: Plan } = {}
): Promise<{ f: Sent; g: Sent; h: Sent }> {
  const f = await sendNamed(ctx, view, row, "F", plans.f);
  await sleep(Math.max(0, f.sent.answeredAt + 1000 - Date.now()));
  const g = await sendNamed(ctx, view, row, "G", plans.g);
  await sleep(Math.max(0, f.sent.answeredAt + 4000 - Date.now()));
  const h = await sendNamed(ctx, view, row, "H", plans.h);
  return { f, g, h };
}

/**
 * S1 to S4: a Stop while F is undecided, with Claude Code continued (SIGCONT) 0.5 s after the
 * press. F, handed over to the frozen Claude Code with every read of its transcript failing, has
 * no state and no take; G, sent 1 s after F, and H, 4 s after, wait behind it in the bridge's queue
 * as plain lines, each showing that it waits behind an unconfirmed message 20 s into its wait. The
 * press comes 26 s after F's handoff, before F's 30 s bound, past which G would go to Claude Code;
 * the transcript is readable again at the continue. F then has exactly one of two outcomes: named
 * in the Stop's answer, withdrawn once and never written; or its cancel answered false, taken by
 * its own evidence and written once. The Stop meets c-interrupt: the turn stops within 2 s of the
 * press, the view shows the stop, and the next message, sent after the continue, works in the same
 * session. The Stop answers stopped and names G and H, whose cards read "A stop withdrew this
 * message before it ran." once and rows "Not run", whose frames end withdrawn and never handed
 * over, and nothing of whom is written in the 60 s after the continue.
 */
export async function heldStopUndecided(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const claudeBefore = session.claude();
  const turns = await session.watchTurns();
  const frozen = freezeUnreadable(session);
  try {
    const row = "Held stop row";
    const { f, g, h } = await sendsBehindFrozen(ctx, view, row, { f: { kind: "hold" } });
    // At F's 30 s bound G goes past F to Claude Code and H is saved behind G, so a Stop after it
    // meets no plain queued G or H.
    const pressBy = f.sent.answeredAt + 26_000;
    const behindAt: Record<string, number> = {};
    while (Date.now() < pressBy && !(behindAt.G && behindAt.H)) {
      for (const send of [g, h])
        if (behindAt[send.name] === undefined && rowShows(await view.rowOf(send.id), BEHIND_LINE))
          behindAt[send.name] = Date.now();
      await sleep(500);
    }
    await view.until("the view to offer Stop", () => view.stopOffered(), 5_000).catch(() => {});
    const handover = handovers(session, f.id)[0];
    const uuid = String(handover?.uuid ?? "");
    const journal = session.journalFile();
    const premise = {
      handover,
      taken: takenAt(session, String(handover?.id ?? "")) ?? null,
      undecided: journal.filter((r) => r.kind === "undecided" && r.uuid === uuid).length,
      behindHandedOver: [g, h].map((send) => handovers(session, send.id).length),
      behindSaved: journal.filter(
        (r) => r.kind === "held" && (r.message === g.id || r.message === h.id)
      ).length,
      behindAt,
    };
    ctx.facts.premise = premise;
    await view.shot("held-stop-before");
    const { pressedAt, reply } = pressStop(view);
    await sleep(500);
    unfreeze(session, frozen);
    const continuedAt = Date.now();
    const stop = await reply;
    const shownAt = await view
      .until(
        'the view to show "The turn stopped."',
        async () =>
          (await view.stopOutcome())?.includes("The turn stopped.") ? Date.now() : undefined,
        10_000
      )
      .catch(() => undefined);
    await sleep(Math.max(0, continuedAt + 60_000 - Date.now()));
    ctx.provider.release(f.token);
    const answer = bridgeAnswer(session, pressedAt);
    const turnEnded = turns.find((report) => !report.running && report.at >= pressedAt)?.at;
    const fCancels = cancelsOf(session, uuid, pressedAt);
    const fAnswer = cancelAnswer(session, uuid, pressedAt);
    const fAttempt = await ctx.dispatch.latest(f.id);
    const fState = {
      named: namedBy(stop).includes(f.id),
      withdrawals: withdrawals(session, f.id).length,
      withdrawnAt: fAttempt?.withdrawn_at ?? null,
      taken: takenAt(session, String(handover?.id ?? ""), pressedAt) ?? null,
      rows: session.userRows(f.token).length,
      requests: ctx.provider.reaching(f.token).length,
    };
    const behind = [];
    for (const send of [g, h]) {
      const records = withdrawals(session, send.id);
      behind.push({
        name: send.name,
        handovers: handovers(session, send.id).length,
        withdrawals: records.length,
        withdrawnAt: recordAt(records[0]),
        rows: session.userRows(send.token).length,
        requests: ctx.provider.reaching(send.token).length,
        row: await view.rowOf(send.id),
        card: await readCard(ctx, session, send.id, send.name),
      });
    }
    await view.shot("held-stop-after");
    const n = await sendNamed(ctx, view, row, "N");
    const next = await ctx.answeredAndDrawn(view, n.token).catch(() => undefined);
    const claudeAfter = session.claude();
    Object.assign(ctx.facts, {
      pressedAt,
      continuedAt,
      stop,
      shownAt,
      answer,
      turnEnded,
      fCancels: fCancels.map((line) => line.at),
      fAnswer,
      fState,
      fAttempt,
      // The bridge's withdrawal of G and H, apart from the stop of Claude Code's turn.
      behind,
      next,
      process: { before: claudeBefore, after: claudeAfter },
    });
    check(
      premise.handover !== undefined &&
        premise.taken === null &&
        premise.undecided === 0 &&
        premise.behindHandedOver.every((count) => count === 0) &&
        premise.behindSaved === 0,
      "at the press F, handed over to the frozen Claude Code, has no take and is before its 30 s bound, and G and H wait behind it in the bridge's queue as plain lines, neither handed over nor saved",
      premise
    );
    check(
      fCancels.length >= 1 && fAnswer !== undefined,
      "the Stop cancels F, which Claude Code reported no state of, before its interrupt, and Claude Code answers that cancel once continued",
      { fCancels, fAnswer }
    );
    const withdrawnOutcome =
      fState.named &&
      fState.withdrawals === 1 &&
      fState.withdrawnAt !== null &&
      fState.rows === 0 &&
      fState.requests === 0;
    const ownEvidence =
      fAnswer?.cancelled === false &&
      !fState.named &&
      fState.withdrawals === 0 &&
      fState.taken !== null &&
      fState.rows === 1;
    check(
      withdrawnOutcome !== ownEvidence,
      "F has exactly one of its two outcomes: named in the Stop's answer, withdrawn once and never written; or its cancel answered false, taken by its own evidence and written once",
      { fAnswer, fState }
    );
    const shown = [answer?.outcome === "stopped" ? answer.at : undefined, turnEnded].filter(
      (at): at is number => at !== undefined
    );
    const endedAt = shown.length > 0 ? Math.min(...shown) : undefined;
    check(
      endedAt !== undefined && endedAt - pressedAt <= 2_000,
      "c-interrupt: Claude Code's turn stops within 2 s of the press",
      { pressedAt, answer, turnEnded }
    );
    check(shownAt !== undefined, 'c-interrupt: the view shows "The turn stopped."', {
      outcome: await view.stopOutcome(),
    });
    check(
      stoppedReply(stop) && namedBy(stop).includes(g.id) && namedBy(stop).includes(h.id),
      "the Stop answers stopped and names G and H",
      stop
    );
    for (const send of behind) {
      check(
        occurrences(send.card?.text ?? "", WITHDRAWN_CARD) === 1 && rowShows(send.row, NOT_RUN),
        `${send.name}'s card reads "${WITHDRAWN_CARD}" once and its row "${NOT_RUN}"`,
        send
      );
      check(
        send.withdrawals >= 1 && send.handovers === 0,
        `${send.name}'s frame ends withdrawn, never handed over`,
        send
      );
      check(
        send.rows === 0 && send.requests === 0,
        `nothing of ${send.name} is written in the 60 s after the continue`,
        send
      );
    }
    check(
      next !== undefined && claudeAfter?.pid === claudeBefore?.pid,
      "c-interrupt: the next message, sent after the continue, works in the same session",
      { next, before: claudeBefore, after: claudeAfter }
    );
  } finally {
    unfreeze(session, frozen);
  }
}

/** How a session leaves the live list in Unlisted. */
type Leave = "clean" | "suspended" | "unlisted";

/** What a read of F's, G's and H's live rows, cards and Dispatch holds gave. */
interface SendsRead {
  at: number;
  sends: Record<
    string,
    { row: RowState | undefined; card: ShownSend | undefined; reason: unknown }
  >;
}

async function readSends(
  ctx: RowContext,
  view: LiveView,
  cards: Record<string, SendSurface>,
  sends: Sent[]
): Promise<SendsRead> {
  const read: SendsRead = { at: Date.now(), sends: {} };
  for (const send of sends)
    read.sends[send.name] = {
      row: await view.rowOf(send.id),
      card: await cards[send.name]?.read().catch(() => undefined),
      reason: (await ctx.dispatch.latest(send.id))?.held_reason ?? null,
    };
  return read;
}

/**
 * Unlisted, with L-reason's card. On held-undecided-behind's set-up F becomes undecided at its 30 s
 * bound, where G goes past it to the frozen Claude Code and H, behind G, never handed over, keeps
 * its held line. The session then leaves the live list: stopped cleanly (the bridge's stdin closed),
 * suspended (the bridge sent SIGTERM, as the daemon's stop of a claim does), or only unlisted (its
 * claude-envoy server stopped while the bridge and Claude Code run on). Up to past Dispatch's gone
 * deadline, which the run's gone horizon stands for, and after each reload of the live view, F's
 * row keeps the undecided input's held line, never "Not delivered", and invites no new Send; G,
 * handed over, keeps its hold and never reads "Not delivered", and once its session is gone reads
 * the undecided input's held line; H, never handed over, keeps its held line under the
 * never-handed-over text a gone session may give it. A quick resume
 * then continues F's recovery: F is written once. The cards are read before the session leaves,
 * F's showing the undecided input's held line in place of the waiting line (L-reason): the Agents
 * page draws a Send's card only for a session in its live list (EndedAgentsWithReplies).
 */
export async function heldUnlisted(ctx: RowContext): Promise<void> {
  for (const leave of ["clean", "suspended", "unlisted"] as const) await leaveLiveList(ctx, leave);
}

async function leaveLiveList(ctx: RowContext, leave: Leave): Promise<void> {
  const facts: Record<string, unknown> = {};
  ctx.facts[leave] = facts;
  const { session, view } = await ctx.anchored();
  const frozen = freezeUnreadable(session);
  let unlisted: Unlisted | undefined;
  try {
    const { f, g, h } = await sendsBehindFrozen(ctx, view, `Unlisted row (${leave})`);
    const sends = [f, g, h];
    const handoverF = await waitFor(
      "F's handover record",
      () => handovers(session, f.id)[0],
      30_000,
      100
    );
    await waitFor(
      "F's undecided record, and G's hand-over past F at F's bound",
      () =>
        session.journalFile().some((r) => r.kind === "undecided" && r.uuid === handoverF.uuid) &&
        handovers(session, g.id).length > 0,
      60_000,
      250
    );
    await sleep(3_000);
    const cards: Record<string, SendSurface> = {};
    for (const send of sends) cards[send.name] = await openCard(ctx, session, send.id);
    const before = await readSends(ctx, view, cards, sends);
    await cards.F?.shot(`${leave}-card-F`);
    facts.premise = {
      handoverF,
      gHandedOver: handovers(session, g.id).length,
      hHandedOver: handovers(session, h.id).length,
      before,
    };
    let leftAt: number;
    if (leave === "clean") leftAt = await stopCleanly(session);
    else if (leave === "suspended") leftAt = await suspend(session);
    else {
      unlisted = unlist(session);
      leftAt = unlisted.at;
    }
    const deadlineMs = Number(ctx.stack.goneHorizon.replace(/s$/, "")) * 1000 * 2 + 15_000;
    const until = leftAt + deadlineMs;
    const reloadAt = leftAt + deadlineMs / 2;
    const reads: SendsRead[] = [];
    let reloads = 0;
    while (Date.now() < until) {
      if (reloads === 0 && Date.now() >= reloadAt) {
        await view.reload();
        reloads++;
      }
      reads.push(await readSends(ctx, view, {}, sends));
      await sleep(5_000);
    }
    await view.reload();
    reloads++;
    const last = await readSends(ctx, view, {}, sends);
    reads.push(last);
    const listedAfter = await ctx.dispatch.lists(session.id);
    await view.shot(`unlisted-${leave}`);
    const lapses = reads.flatMap((read) => {
      const found: { at: number; send: string; what: string }[] = [];
      const fRead = read.sends.F;
      const gRead = read.sends.G;
      const hRead = read.sends.H;
      if (
        !rowShows(fRead?.row, UNDECIDED_LINE) ||
        rowShows(fRead?.row, NOT_DELIVERED) ||
        invites(fRead?.row)
      )
        found.push({
          at: read.at,
          send: "F",
          what: "held line lost, Not delivered or a new Send invited",
        });
      if (gRead?.reason == null || rowShows(gRead?.row, NOT_DELIVERED) || invites(gRead?.row))
        found.push({
          at: read.at,
          send: "G",
          what: "hold lost, Not delivered or a new Send invited",
        });
      if (hRead?.reason === "behind_undecided" && !rowShows(hRead.row, BEHIND_LINE))
        found.push({ at: read.at, send: "H", what: "held behind_undecided without its held line" });
      return found;
    });
    const hNotDelivered = reads.find((read) => rowShows(read.sends.H?.row, NOT_DELIVERED))?.at;
    Object.assign(facts, { leftAt, until, reads, reloads, listedAfter, lapses, hNotDelivered });
    frozen.readable?.();
    frozen.readable = undefined;
    let resumedAt: number;
    if (unlisted) {
      resumedAt = await unlisted.relist();
      unlisted = undefined;
      unfreeze(session, frozen);
    } else resumedAt = await resume(session);
    await waitFor(
      "F to be written after the resume",
      () => session.userRows(f.token).length > 0,
      120_000,
      500
    ).catch(() => {});
    await sleep(10_000);
    const written = sends.map((send) => session.userRows(send.token).length);
    Object.assign(facts, { resumedAt, written });
    const beforeF = before.sends.F;
    check(
      rowShows(beforeF?.row, UNDECIDED_LINE) &&
        cardShows(beforeF?.card, UNDECIDED_LINE) &&
        !rowShows(beforeF?.row, WAITING_LINE) &&
        !cardShows(beforeF?.card, WAITING_LINE),
      `${leave}: L-reason: F's card and row show the undecided input's held line in place of the waiting line, with no waiting line beside it`,
      beforeF
    );
    check(
      reloads >= 2,
      `${leave}: the live view is reloaded twice before Dispatch's gone deadline is past`,
      { reloads }
    );
    check(
      !lapses.some((lapse) => lapse.send === "F"),
      `${leave}: up to past Dispatch's gone deadline and after each reload, F's row keeps the undecided input's held line, never reads "Not delivered" and invites no new Send`,
      lapses.filter((lapse) => lapse.send === "F")
    );
    check(
      !lapses.some((lapse) => lapse.send === "G") && rowShows(last.sends.G?.row, UNDECIDED_LINE),
      `${leave}: G, handed over, keeps its hold, never reads "Not delivered" and invites no new Send, and past the deadline its row reads the undecided input's held line`,
      { lapses: lapses.filter((lapse) => lapse.send === "G"), last: last.sends.G }
    );
    check(
      !lapses.some((lapse) => lapse.send === "H"),
      `${leave}: H, never handed over, shows its held line on its row while it is held behind_undecided, under the never-handed-over text once its session is gone`,
      { lapses: lapses.filter((lapse) => lapse.send === "H"), hNotDelivered }
    );
    check(
      written[0] === 1 && written.every((count) => count <= 1),
      `${leave}: a quick resume continues F's recovery: F is written once, and no Send twice`,
      { written }
    );
    // One picture of the state, from the suspension: it is how the daemon stops a claim that it
    // resumes later. The page was last loaded while the session was gone. A written Send drawn from
    // its own turn's row carries no delivery line, so F's own words, alone and once on the page,
    // show it.
    if (leave === "suspended") {
      await waitFor(
        "Dispatch to hold F's write receipt written, for the screenshot of send-once-after-resume",
        async () => (await ctx.dispatch.latest(f.id))?.write_receipt === "written",
        60_000,
        500
      );
      await view.reload();
      await ctx.capture(view, "send-once-after-resume", {
        send: f.id,
        words: f.body,
        once: f.token,
        alone: true,
      });
    }
  } finally {
    if (unlisted && alive(unlisted.plugin))
      session.signal(unlisted.plugin, "SIGCONT", "claude-envoy");
    unfreeze(session, frozen);
  }
}

/**
 * Stale: F, handed over to the frozen Claude Code, has no take, and G, sent 1 s after it, shows that
 * it waits behind an unconfirmed message 20 s into its wait. Claude Code is then continued with the
 * transcript readable and F's answer held at the stand-in, so F is taken while its turn runs and G
 * waits behind that turn. Within 30 s of F's take the bridge reports G again awaiting_take, G's card
 * and row show only the waiting line, with no line that it waits behind an unconfirmed message, G
 * leaves the session's held count and adds no session text, and the view shows the ordinary busy
 * turn, which it offers to stop.
 */
export async function heldStale(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const frozen = freezeUnreadable(session);
  try {
    const row = "Held stale row";
    const f = await sendNamed(ctx, view, row, "F", { kind: "hold" });
    await sleep(Math.max(0, f.sent.answeredAt + 1000 - Date.now()));
    const g = await sendNamed(ctx, view, row, "G");
    const behindAt = await view
      .until(
        "G's row to show that it waits behind an unconfirmed message",
        async () => (rowShows(await view.rowOf(g.id), BEHIND_LINE) ? Date.now() : undefined),
        Math.max(1_000, f.sent.answeredAt + 26_000 - Date.now())
      )
      .catch(() => undefined);
    const handover = handovers(session, f.id)[0];
    const premise = {
      behindAt,
      handover,
      taken: takenAt(session, String(handover?.id ?? "")) ?? null,
      undecided: session
        .journalFile()
        .filter((r) => r.kind === "undecided" && r.uuid === handover?.uuid).length,
      gHandedOver: handovers(session, g.id).length,
      gReason: (await ctx.dispatch.latest(g.id))?.held_reason ?? null,
    };
    ctx.facts.premise = premise;
    unfreeze(session, frozen);
    const continuedAt = Date.now();
    const fTaken = await waitFor(
      "F's take",
      () => takenAt(session, String(handover?.id ?? ""), continuedAt),
      30_000,
      100
    ).catch(() => undefined);
    const reads: {
      at: number;
      reason: unknown;
      notices: string[];
      count: unknown;
      line: string | null;
      busy: boolean;
    }[] = [];
    const watchFrom = fTaken ?? continuedAt;
    while (Date.now() < watchFrom + 30_000) {
      const gRow = await view.rowOf(g.id);
      reads.push({
        at: Date.now(),
        reason: (await ctx.dispatch.latest(g.id))?.held_reason ?? null,
        notices: gRow?.notices ?? [],
        count: (await ctx.dispatch.held(session.id)).count,
        line: await view.sessionLine(),
        busy: await view.stopOffered(),
      });
      await sleep(1_000);
    }
    const card = await readCard(ctx, session, g.id, "G");
    await view.shot("held-stale");
    ctx.provider.release(f.token);
    const ran = await ctx.answeredAndDrawn(view, g.token).catch(() => undefined);
    const stale = reads.find(
      (read) =>
        read.reason === "awaiting_take" &&
        read.notices.some((notice) => notice.includes(WAITING_LINE)) &&
        !read.notices.some((notice) => notice.includes(BEHIND_LINE))
    );
    const behindAfter = reads.filter(
      (read) =>
        stale !== undefined &&
        read.at > stale.at &&
        read.notices.some((n) => n.includes(BEHIND_LINE))
    );
    Object.assign(ctx.facts, { continuedAt, fTaken, reads, stale, behindAfter, card, ran });
    check(
      premise.behindAt !== undefined &&
        premise.handover !== undefined &&
        premise.taken === null &&
        premise.undecided === 0 &&
        premise.gHandedOver === 0 &&
        premise.gReason === "behind_undecided",
      "before F's take, G waits behind F, which has no take, held behind_undecided with its line on its row",
      premise
    );
    check(fTaken !== undefined, "once continued, Claude Code's take of F is durable", {
      continuedAt,
    });
    check(
      stale !== undefined && fTaken !== undefined && stale.at <= fTaken + 30_000,
      "within 30 s of F's take the bridge reports G again awaiting_take, and G's row shows the waiting line alone",
      { fTaken, reads }
    );
    check(
      behindAfter.length === 0 && cardShows(card, WAITING_LINE) && !cardShows(card, BEHIND_LINE),
      "G's card and row show only the existing waiting line, with no line that G waits behind an unconfirmed message",
      { behindAfter, card }
    );
    check(
      stale !== undefined && stale.count === 0 && stale.line === null,
      "G leaves the session's held count and adds no session text",
      stale ?? reads.at(-1)
    );
    check(
      stale?.busy === true,
      "the view shows the ordinary busy turn, which it offers to stop",
      stale ?? reads.at(-1)
    );
  } finally {
    unfreeze(session, frozen);
  }
}

/**
 * Stale-restart: on held-undecided-behind's set-up F becomes undecided at its 30 s bound, G goes
 * past it to the frozen Claude Code, and H, behind G, has its frame saved by the bridge. The whole
 * session is then killed and resumed with every read of the transcript failing, so the restart
 * leaves F and G owed and holds H as a restored frame, behind an input it left owed. The restart
 * hands H over once, H's answer held at the stand-in so nothing takes it yet: H is reported
 * awaiting_take, its row shows no line that it waits behind an unconfirmed message, and the
 * session's count leaves H out until its take clears its hold. H's answer goes while the reads
 * still fail, so its echo takes it and nothing else is decided then: the count is the same before
 * and after that take. A take no sync of the transcript covers is answered take_unrecorded and keeps
 * its attempt awaiting_take until its settled line goes out (claudebridge's holdUnsynced), so the
 * hold is judged after that line, once the reads work again. The plugin's own read of the
 * transcript fails too, so it cannot tell whether Claude Code has G or H: no relay's notice that
 * either was not shown reaches Claude Code, since the bridge owes G and hands H over itself.
 */
export async function heldStaleRestart(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const frozen = freezeUnreadable(session);
  let readable: (() => void) | undefined;
  try {
    const { f, g, h } = await sendsBehindFrozen(ctx, view, "Held stale-restart row", {
      h: { kind: "hold" },
    });
    const handoverF = await waitFor(
      "F's handover record",
      () => handovers(session, f.id)[0],
      30_000,
      100
    );
    await waitFor(
      "G's hand-over past F at F's bound, and H's frame saved behind G",
      () =>
        handovers(session, g.id).length > 0 &&
        session.journalFile().some((r) => r.kind === "held" && r.message === h.id),
      60_000,
      250
    ).catch(() => {});
    await sleep(2_000);
    const journal = session.journalFile();
    const hHeld = journal.find((r) => r.kind === "held" && r.message === h.id);
    const premise = {
      fUndecided: journal.some((r) => r.kind === "undecided" && r.uuid === handoverF.uuid),
      gHandedOver: handovers(session, g.id).length,
      hHeld: hHeld !== undefined,
      hHandedOver: handovers(session, h.id).length,
    };
    ctx.facts.premise = premise;
    await session.crash();
    frozen.claude = undefined;
    unfreeze(session, frozen);
    readable = poisonReads(session);
    const restartedAt = Date.now();
    session.launch();
    await session.registered(120_000, restartedAt);
    const reads: {
      at: number;
      reason: unknown;
      notices: string[];
      count: unknown;
      others: unknown[];
      handedOver: boolean;
    }[] = [];
    let releasedAt: number | undefined;
    let liftedAt: number | undefined;
    let hTaken: number | undefined;
    const hId = String(hHeld?.id ?? "");
    while (Date.now() < restartedAt + 240_000) {
      const hHanded = handovers(session, h.id).some((r) => (recordAt(r) ?? 0) >= restartedAt);
      reads.push({
        at: Date.now(),
        reason: (await ctx.dispatch.latest(h.id))?.held_reason ?? null,
        notices: (await view.rowOf(h.id))?.notices ?? [],
        count: (await ctx.dispatch.held(session.id)).count,
        others: [
          (await ctx.dispatch.latest(f.id))?.held_reason ?? null,
          (await ctx.dispatch.latest(g.id))?.held_reason ?? null,
        ],
        handedOver: hHanded,
      });
      const handedRead = reads.find((read) => read.handedOver);
      // H's answer goes while every read still fails, so its echo takes it and nothing else the
      // restart holds is decided around that take; the reads work again 15 s after it.
      if (releasedAt === undefined && handedRead && Date.now() >= handedRead.at + 10_000) {
        ctx.provider.release(h.token);
        releasedAt = Date.now();
      }
      hTaken ??= hId === "" ? undefined : takenAt(session, hId, restartedAt);
      if (liftedAt === undefined && hTaken !== undefined && Date.now() >= hTaken + 15_000) {
        readable?.();
        readable = undefined;
        liftedAt = Date.now();
      }
      if (liftedAt !== undefined && Date.now() >= liftedAt + 15_000) break;
      await sleep(1_000);
    }
    await view.shot("held-stale-restart");
    const settledAt =
      hId === "" || liftedAt === undefined
        ? undefined
        : session.lines(
            new RegExp(`the settled line of Envoy delivery ${literal(hId)} is acknowledged`),
            liftedAt
          )[0]?.at;
    // Dispatch keeps the earlier bridge's behind_undecided until the restart reports H again.
    const firstStale = reads.findIndex((read) => read.reason === "awaiting_take");
    const beforeTake =
      firstStale < 0
        ? []
        : reads.slice(firstStale).filter((read) => hTaken === undefined || read.at < hTaken);
    const atTake = reads.filter((read) => hTaken !== undefined && read.at < hTaken).at(-1);
    // Room for the take's reports to reach Dispatch.
    const afterTake = reads.filter(
      (read) =>
        hTaken !== undefined &&
        read.at >= hTaken + 3_000 &&
        (liftedAt === undefined || read.at < liftedAt)
    );
    const restored = session.lines(
      /the restart hands Envoy delivery \S+ over once: an earlier bridge saved its frame/,
      restartedAt
    );
    // Room for the settled line's report to reach Dispatch.
    const afterSettled = reads.filter(
      (read) => settledAt !== undefined && read.at >= settledAt + 2_000
    );
    // A notice names its Send's Dispatch message in its summary and, from the current plugin, in a
    // field of its own.
    const notices = session
      .journalFile()
      .filter(
        (record) =>
          record.kind === "handover" &&
          (recordAt(record) ?? 0) >= restartedAt &&
          handedLine(record).includes("message not shown") &&
          [g.id, h.id].some((id) => handedLine(record).includes(id))
      )
      .map((record) => ({ id: record.id, at: record.at, line: handedLine(record) }));
    Object.assign(ctx.facts, {
      restartedAt,
      restored,
      reads,
      releasedAt,
      hTaken,
      liftedAt,
      settledAt,
      notices,
    });
    check(
      premise.fUndecided && premise.gHandedOver > 0 && premise.hHeld && premise.hHandedOver === 0,
      "before the kill F is undecided, G went past it to Claude Code, and H's frame is saved behind G, never handed over",
      premise
    );
    check(
      restored.length > 0 && reads.some((read) => read.handedOver),
      "the restart holds H as a frame an earlier bridge saved, and hands it over once",
      { restored, handedOver: handovers(session, h.id).length }
    );
    check(
      beforeTake.length > 0 &&
        beforeTake.every(
          (read) =>
            read.reason === "awaiting_take" &&
            !read.notices.some((notice) => notice.includes(BEHIND_LINE))
        ),
      "after the restart H, behind an input the restart left owed, is reported awaiting_take, never behind_undecided, until its take",
      beforeTake
    );
    check(
      hTaken !== undefined &&
        atTake !== undefined &&
        afterTake.length >= 3 &&
        afterTake.every((read) => read.count === atTake.count),
      "H stays out of the session's held count until its take: the count is the same before and after it, with nothing else decided meanwhile",
      { hTaken, atTake, afterTake }
    );
    check(
      settledAt !== undefined &&
        afterSettled.length > 0 &&
        afterSettled.every((read) => read.reason === null),
      "H's take clears its hold: once its settled line goes out, after a read of the transcript covers its row, H is held no more",
      { hTaken, liftedAt, settledAt, afterSettled }
    );
    check(
      notices.length === 0,
      "no relay's notice that G or H was not shown reaches Claude Code after the restart: the bridge owes G and hands H over itself",
      notices
    );
  } finally {
    readable?.();
    unfreeze(session, frozen);
  }
}

/** A person's Send F a set-up left queued in Claude Code, with the handover record the bridge made
 *  of it, and what the set-up read of it before the press. */
interface QueuedF {
  f: Sent;
  g?: Sent;
  task?: BackgroundTask;
  handover: Record<string, unknown>;
  uuid: string;
  premise: { holds: boolean; facts: Record<string, unknown> };
}

/** What a queued F's premise reads: handed over, not taken, no row and no model request, every Send
 *  behind it still in the bridge's queue, and, behind Claude Code's own turn, in Claude Code's own
 *  queue. */
function queuedPremise(
  ctx: RowContext,
  session: Session,
  f: Sent,
  handover: Record<string, unknown>,
  behind: Sent[],
  inClaudesQueue: boolean
): { holds: boolean; facts: Record<string, unknown> } {
  const facts = {
    handover,
    taken: takenAt(session, String(handover.id)) ?? null,
    userRows: session.userRows(f.token).length,
    requests: ctx.provider.carrying(f.token).length,
    queuedInClaude: queuedInClaude(session),
    behindHandedOver: behind.map((send) => handovers(session, send.id).length),
  };
  return {
    holds:
      facts.taken === null &&
      facts.userRows === 0 &&
      facts.requests === 0 &&
      facts.behindHandedOver.every((count) => count === 0) &&
      (!inClaudesQueue || facts.queuedInClaude >= 1),
    facts,
  };
}

/** F queued behind Claude Code's own background-task turn, the kit's behind_own_turn arrangement
 *  (ownTurnAhead): F handed over at the result of the bridge's previous step, and G, where asked,
 *  behind it in the bridge's queue. The own turn's answer is `ownTurn`, held by default. */
async function queuedBehindOwnTurn(
  ctx: RowContext,
  session: Session,
  view: LiveView,
  row: string,
  options: { withG?: boolean; ownTurn?: Plan; plan?: Plan } = {}
): Promise<QueuedF> {
  const { task, ahead } = await ownTurnAhead(
    ctx,
    session,
    view,
    async () => {
      const f = await sendNamed(ctx, view, row, "F", options.plan);
      const g = options.withG ? await sendNamed(ctx, view, row, "G") : undefined;
      return { f, g };
    },
    options.ownTurn ? { ownTurn: options.ownTurn } : {}
  );
  const handover = await waitFor(
    "F's handover record",
    () => handovers(session, ahead.f.id)[0],
    60_000,
    100
  );
  await sleep(500);
  return {
    ...ahead,
    task,
    handover,
    uuid: String(handover.uuid),
    premise: queuedPremise(ctx, session, ahead.f, handover, ahead.g ? [ahead.g] : [], true),
  };
}

/** F queued behind the Stop hooks of a person's turn W, stop-writable's arrangement: F handed over
 *  at W's result while Claude Code runs its 8 s Stop hook, and G, where asked, behind it in the
 *  bridge's queue. The session must have `stopHookSeconds`. */
async function queuedBehindStopHook(
  ctx: RowContext,
  session: Session,
  view: LiveView,
  row: string,
  options: { withG?: boolean } = {}
): Promise<QueuedF> {
  const w = await sendNamed(ctx, view, row, "W");
  await ctx.answeredAndDrawn(view, w.token);
  const f = await sendNamed(ctx, view, row, "F");
  const g = options.withG ? await sendNamed(ctx, view, row, "G") : undefined;
  const handover = await waitFor(
    "F's handover record",
    () => handovers(session, f.id)[0],
    60_000,
    100
  );
  await sleep(500);
  return {
    f,
    ...(g ? { g } : {}),
    handover,
    uuid: String(handover.uuid),
    premise: queuedPremise(ctx, session, f, handover, g ? [g] : [], false),
  };
}

/**
 * S5a: with Claude Code responsive, F handed over and queued behind Claude Code's own
 * background-task turn, and G in the bridge's queue, a Stop sends cancel_async_message for F before
 * its interrupt, and Claude Code answers cancelled: true; the Stop answers stopped and names G and
 * F; the journal holds one withdrawal of F; F's card reads "A stop withdrew this message before it
 * ran." once and its row "Not run"; F gets no take, transcript row or model request; the next
 * message N, sent at the Stop's answer, is handed over within 1 s of reaching Dispatch and runs in
 * the same process. Repeated with F behind the Stop hooks of a person's turn.
 */
export async function stopQueuedCancel(ctx: RowContext): Promise<void> {
  await queuedCancel(ctx, "own-turn");
  await queuedCancel(ctx, "person-turn");
}

async function queuedCancel(ctx: RowContext, behind: "own-turn" | "person-turn"): Promise<void> {
  const facts: Record<string, unknown> = {};
  ctx.facts[behind] = facts;
  const own = behind === "own-turn";
  const { session, view } = await ctx.anchored(own ? {} : { stopHookSeconds: STOP_HOOK_SECONDS });
  const row = `Stop row S5a (${behind})`;
  const queued = own
    ? await queuedBehindOwnTurn(ctx, session, view, row, { withG: true })
    : await queuedBehindStopHook(ctx, session, view, row, { withG: true });
  const { f, uuid } = queued;
  const g = queued.g as Sent;
  const claudeBefore = session.claude();
  await view.until("the view to offer Stop", () => view.stopOffered(), 10_000);
  const { pressedAt, reply } = pressStop(view);
  const stop = await reply;
  const n = await sendNamed(ctx, view, row, "N");
  const nHandover = await waitFor(
    "N's handover record",
    () => handovers(session, n.id)[0],
    30_000,
    50
  ).catch(() => undefined);
  const next = await ctx.answeredAndDrawn(view, n.token).catch(() => undefined);
  const claudeAfter = session.claude();
  await sleep(5_000);
  queued.task?.release();
  const fCancel = cancelsOf(session, uuid, pressedAt)[0];
  const fAnswer = cancelAnswer(session, uuid, pressedAt);
  const fWithdrawals = withdrawals(session, f.id);
  const fRan = {
    taken: takenAt(session, String(queued.handover.id)) ?? null,
    userRows: session.userRows(f.token).length,
    requests: ctx.provider.reaching(f.token).length,
  };
  const card = await readCard(ctx, session, f.id, `F-${behind}`);
  const fRow = await view.rowOf(f.id);
  await view.shot(`stop-queued-cancel-${behind}`);
  const nAt = recordAt(nHandover);
  Object.assign(facts, {
    premise: queued.premise.facts,
    pressedAt,
    stop,
    fCancel,
    fAnswer,
    fWithdrawals,
    fRan,
    card,
    fRow,
    n: n.sent,
    nHandover,
    next,
    process: { before: claudeBefore, after: claudeAfter },
  });
  check(
    queued.premise.holds,
    `${behind}: at the press F waits in Claude Code's own queue, handed over, not taken, with no row and no model request, and G waits behind it in the bridge's queue`,
    queued.premise.facts
  );
  check(
    fCancel !== undefined,
    `${behind}: the Stop sends cancel_async_message for F before its interrupt`,
    { pressedAt }
  );
  check(fAnswer?.cancelled === true, `${behind}: Claude Code answers F's cancel cancelled: true`, {
    fAnswer,
  });
  check(
    stoppedReply(stop) && namedBy(stop).includes(g.id) && namedBy(stop).includes(f.id),
    `${behind}: the Stop answers stopped and names G and F`,
    stop
  );
  check(
    fWithdrawals.length === 1,
    `${behind}: F's line is withdrawn once, and the journal holds a withdrawn record of F`,
    fWithdrawals
  );
  check(
    occurrences(card?.text ?? "", WITHDRAWN_CARD) === 1 && rowShows(fRow, NOT_RUN),
    `${behind}: F's card reads "${WITHDRAWN_CARD}" once and its row "${NOT_RUN}"`,
    { card, fRow }
  );
  check(
    fRan.taken === null && fRan.userRows === 0 && fRan.requests === 0,
    `${behind}: F gets no take, no transcript row and no model request`,
    fRan
  );
  check(
    nAt !== undefined && nAt - n.sent.answeredAt <= 1_000,
    `${behind}: the next message N, sent at the Stop's answer, is handed over within 1 s of reaching Dispatch`,
    { stopAnsweredAt: "answeredAt" in stop ? stop.answeredAt : null, n: n.sent, nHandover }
  );
  check(
    next !== undefined && claudeAfter?.pid === claudeBefore?.pid,
    `${behind}: N runs in the same process`,
    { next, before: claudeBefore, after: claudeAfter }
  );
}

/**
 * S5a-stall: F queued behind Claude Code's own background-task turn, no G, and the store stalled on
 * the Stop's records for 2 s from the press. (real) The own turn's answer goes before the Stop, so
 * Claude Code starts F first: F gets no cancel, the interrupt aborts F's turn before any model
 * response reaches it, F is taken by its own evidence, the Stop answers stopped naming nothing and
 * the view shows "The turn stopped.". (stall first) The own turn's answer goes only once the stall
 * has begun, so Claude Code neither ends its own turn nor starts F during the wait: F's cancel is
 * answered cancelled: true, and the Stop answers stopped naming F. (capture off) As stall first, on
 * the seam bridge with managed settings that set ANTHROPIC_BASE_URL, so nothing holds that answer.
 * In each, F never runs after the Stop, and the row records F's model requests and responses, the
 * Stop's answer and the view's text. The stand-in arrangement is the bridge's named unit row, which
 * the run record names.
 */
export async function stopStallAhead(ctx: RowContext): Promise<void> {
  ctx.facts.standIn = STALL_STAND_IN_ROW;
  ctx.record.emit({
    kind: "row-elsewhere",
    row: ctx.row,
    pin: ctx.pin,
    clause:
      "S5a-stall's stand-in arrangement: Claude Code's own turn ends and F starts during the store's stall, F still reads as queued and its cancel is answered false, the interrupt aborts F's own turn, and the Stop answers stopped naming nothing",
    tests: "packages/daemon/internal/claudebridge",
    rows: [STALL_STAND_IN_ROW],
  });
  for (const arrangement of ["real", "stall-first", "capture-off"] as const)
    await stallAhead(ctx, arrangement);
}

async function stallAhead(
  ctx: RowContext,
  arrangement: "real" | "stall-first" | "capture-off"
): Promise<void> {
  const facts: Record<string, unknown> = {};
  ctx.facts[arrangement] = facts;
  const { session, view } = await ctx.anchored(
    arrangement === "capture-off" ? { capture: "managed" } : {}
  );
  const queued = await queuedBehindOwnTurn(
    ctx,
    session,
    view,
    `Stop row S5a-stall (${arrangement})`,
    {
      plan: { kind: "hold" },
    }
  );
  const { f, uuid } = queued;
  const task = queued.task as BackgroundTask;
  if (arrangement === "real") {
    task.release();
    await waitFor(
      "Claude Code to start F",
      () => ctx.provider.carrying(f.token).length > 0,
      30_000,
      20
    ).catch(() => {});
    // The bridge reads F's started state from Claude Code's output, which comes before the request.
    await sleep(300);
  }
  const startedAtPress = ctx.provider.carrying(f.token).length;
  await view.until("the view to offer Stop", () => view.stopOffered(), 10_000);
  ctx.store.set("stall");
  const { pressedAt, reply } = pressStop(view);
  if (arrangement !== "real") {
    await sleep(200);
    task.release();
  }
  await sleep(Math.max(0, pressedAt + 2_000 - Date.now()));
  ctx.store.set("pass");
  const stop = await reply;
  const shownAt = await view
    .until(
      'the view to show "The turn stopped."',
      async () =>
        (await view.stopOutcome())?.includes("The turn stopped.") ? Date.now() : undefined,
      10_000
    )
    .catch(() => undefined);
  await sleep(20_000);
  const requests = ctx.provider.carrying(f.token).map((r) => ({
    seq: r.seq,
    at: r.at,
    answeredAt: r.answeredAt ?? null,
    endedAt: r.endedAt ?? null,
  }));
  ctx.provider.release(f.token);
  const fCancels = cancelsOf(session, uuid, pressedAt);
  const fAnswer = cancelAnswer(session, uuid, pressedAt);
  const taken = takenAt(session, String(queued.handover.id));
  const takenBy = session.lines(
    new RegExp(`Envoy delivery ${literal(String(queued.handover.id))} is taken: .*`)
  )[0]?.line;
  const answeredAt = "answeredAt" in stop ? stop.answeredAt : pressedAt;
  await view.shot(`stop-stall-ahead-${arrangement}`);
  Object.assign(facts, {
    premise: queued.premise.facts,
    startedAtPress,
    pressedAt,
    stop,
    shownAt,
    viewText: await view.stopOutcome(),
    requests,
    fCancels: fCancels.map((line) => line.at),
    fAnswer,
    taken,
    takenBy,
    userRows: session.userRows(f.token).length,
  });
  check(
    queued.premise.holds,
    `${arrangement}: before the own turn's answer goes, F waits in Claude Code's own queue behind that turn, handed over, not taken, with no row and no model request`,
    queued.premise.facts
  );
  if (arrangement === "real") {
    check(
      startedAtPress >= 1 && fCancels.length === 0,
      "real: Claude Code starts F before the Stop arrives, so F gets no cancel",
      { startedAtPress, fCancels }
    );
    check(
      requests.length === 1 && requests[0]?.answeredAt === null,
      "real: the interrupt aborts F's turn before any model response reaches it",
      requests
    );
    check(taken !== undefined, "real: F is taken by its own evidence", { takenBy });
    check(
      stoppedReply(stop) && namedBy(stop).length === 0 && shownAt !== undefined,
      'real: the Stop answers stopped naming nothing, and the view shows "The turn stopped."',
      { stop, shownAt }
    );
    check(
      requests.every((r) => r.at < pressedAt),
      "real: F never runs after the Stop",
      requests
    );
    return;
  }
  if (arrangement === "stall-first") {
    check(
      fCancels.length >= 1 && fAnswer?.cancelled === true,
      "stall first: Claude Code neither ends its own turn nor starts F during the wait, and answers F's cancel cancelled: true",
      { fCancels, fAnswer }
    );
    check(
      stoppedReply(stop) && namedBy(stop).includes(f.id) && shownAt !== undefined,
      'stall first: the Stop answers stopped naming F, and the view shows "The turn stopped."',
      { stop, shownAt }
    );
    check(
      requests.length === 0 && session.userRows(f.token).length === 0,
      "stall first: F never runs after the Stop",
      { requests }
    );
    return;
  }
  check(
    requests.every((r) => r.at <= answeredAt),
    "capture off: F never runs after the Stop's answer",
    { answeredAt, requests }
  );
}

/**
 * S5b: a frame already started when the Stop comes gets no cancel. F's answer is held at the
 * stand-in, so its turn runs, and every read the bridge makes of the transcript fails from before
 * F's send until the Stop has answered (poisonReads): the bridge reads F's row about a second after
 * F starts, and takes it then, so without that the press finds F taken rather than started. The
 * Stop answers stopped without naming F, and once the reads work again F's own evidence decides it
 * taken.
 */
export async function stopStartedFrame(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  let lift: (() => void) | undefined = poisonReads(session);
  try {
    const f = await sendNamed(ctx, view, "Stop row S5b", "F", { kind: "hold" });
    await waitFor("the stand-in to hold F's answer", () => ctx.provider.holding(f.token), 60_000);
    const handover = handovers(session, f.id)[0];
    const uuid = String(handover?.uuid ?? "");
    const id = String(handover?.id ?? "");
    // The bridge reads F's started state, which Claude Code writes before its model request.
    await sleep(1_000);
    await view.until("the view to offer Stop", () => view.stopOffered(), 10_000);
    const takenBeforePress = takenAt(session, id) ?? null;
    const { pressedAt, reply } = pressStop(view);
    const stop = await reply;
    lift();
    lift = undefined;
    const taken = await waitFor("F's take", () => takenAt(session, id), 30_000, 200).catch(
      () => undefined
    );
    await sleep(3_000);
    ctx.provider.release(f.token);
    const fCancels = cancelsOf(session, uuid, pressedAt);
    const attempt = await ctx.dispatch.latest(f.id);
    Object.assign(ctx.facts, {
      handover,
      takenBeforePress,
      pressedAt,
      stop,
      fCancels,
      taken,
      attempt,
    });
    check(
      handover !== undefined &&
        ctx.provider.carrying(f.token).length === 1 &&
        takenBeforePress === null,
      "at the press F is started and not taken: handed over, its model request at the stand-in, and no take of it",
      { handover, requests: ctx.provider.carrying(f.token).length, takenBeforePress }
    );
    check(fCancels.length === 0, "the Stop sends F, started, no cancel", fCancels);
    check(
      stoppedReply(stop) && !namedBy(stop).includes(f.id),
      "the Stop answers stopped and does not name F",
      stop
    );
    check(
      taken !== undefined &&
        withdrawals(session, f.id).length === 0 &&
        attempt?.withdrawn_at == null,
      "F's own evidence decides it taken, and nothing withdraws it",
      { taken, attempt }
    );
  } finally {
    lift?.();
  }
}

/** The write-receipts posts of attempt `attempt` of the message `id` that reached the session's
 *  Dispatch proxy: the written receipt, or a taken one, of that attempt. */
function writeReceiptPosts(session: Session, id: string, attempt: number | undefined) {
  const path = `/api/v2/messages/${id}/deliveries/${attempt}/write-receipts`;
  return proxyOf(session).exchanges.filter(
    (exchange) => exchange.method === "POST" && exchange.path === path
  );
}

/**
 * Two Sends of distinct words and one Stop, beside a bridge that takes receipts: F's answer is
 * held at the stand-in, so F has started, and the bridge takes it from its own evidence; G, sent
 * then, waits behind it, in the bridge's queue or Claude Code's. The Stop removes G, by its cancel
 * or from the bridge's queue, and leaves F, which no cancel of a started frame can remove: its
 * answer names G alone, G never runs, and F gets one take and one receipt.
 */
export async function twoSendsStop(ctx: RowContext): Promise<void> {
  await twoSends(ctx, false);
}

/** `twoSendsStop` in a session whose plugin keeps records (`pluginRecords`), whose setup the row
 *  checks: the plugin's receiptBridge false, and no take_receipts mark on the bridge's lines. */
export async function twoSendsStopRecords(ctx: RowContext): Promise<void> {
  await twoSends(ctx, true);
}

async function twoSends(ctx: RowContext, records: boolean): Promise<void> {
  const { session, view } = await ctx.anchored(records ? { pluginRecords: true } : {});
  const row = `Two Sends, one Stop (${records ? "records" : "receipts"})`;
  const f = await sendNamed(ctx, view, row, "F", { kind: "hold" });
  try {
    await waitFor("the stand-in to hold F's answer", () => ctx.provider.holding(f.token), 60_000);
    const fHandover = await waitFor(
      "F's handover record",
      () => handovers(session, f.id)[0],
      30_000,
      100
    );
    const fId = String(fHandover.id);
    const fUuid = String(fHandover.uuid);
    const fTakenAt = await waitFor("F's take", () => takenAt(session, fId), 30_000, 100).catch(
      () => undefined
    );
    const g = await sendNamed(ctx, view, row, "G");
    await waitFor(
      "Dispatch to record G's accept",
      async () => ((await ctx.dispatch.latest(g.id))?.accepted_at ? true : undefined),
      30_000,
      200
    );
    // The accept comes before the plugin hands G's line to the bridge.
    await sleep(3_000);
    await view.until("the view to offer Stop", () => view.stopOffered(), 10_000);
    const gHandoverAtPress = handovers(session, g.id)[0];
    const queuedAtPress = queuedInClaude(session);
    const { pressedAt, reply } = pressStop(view);
    const stop = await reply;
    ctx.provider.release(f.token);
    const fAttempt = await waitFor(
      "F to read written",
      async () => {
        const attempt = await ctx.dispatch.latest(f.id);
        return attempt?.write_receipt === "written" ? attempt : undefined;
      },
      60_000,
      500
    ).catch(() => undefined);
    // Long enough for anything that runs after the stopped turn to reach the stand-in.
    await sleep(10_000);
    const fRequests = ctx.provider.carrying(f.token);
    const gHandover = handovers(session, g.id)[0];
    const gUuid = gHandover === undefined ? undefined : String(gHandover.uuid);
    const journal = session.journalFile();
    const attempts = {
      f: fAttempt ?? (await ctx.dispatch.latest(f.id)),
      g: await ctx.dispatch.latest(g.id),
    };
    const fReceipts = writeReceiptPosts(session, f.id, attempts.f?.attempt);
    const kind = pluginKind(session);
    const facts = {
      kind,
      f: {
        handovers: handovers(session, f.id).length,
        takes: journal.filter((record) => record.kind === "take" && record.uuid === fUuid).length,
        takenAt: fTakenAt ?? null,
        requests: fRequests.map((request) => ({ at: request.at, plan: request.plan ?? null })),
        userRows: session.userRows(f.token).length,
        receipts: fReceipts.map((post) => ({ at: post.at, status: post.status, body: post.body })),
        attempt: attempts.f,
      },
      g: {
        handoverAtPress: gHandoverAtPress ?? null,
        handover: gHandover ?? null,
        cancel: gUuid === undefined ? null : (cancelsOf(session, gUuid, pressedAt)[0] ?? null),
        cancelAnswer:
          gUuid === undefined ? null : (cancelAnswer(session, gUuid, pressedAt) ?? null),
        withdrawals: withdrawals(session, g.id),
        taken: gHandover === undefined ? null : (takenAt(session, String(gHandover.id)) ?? null),
        userRows: session.userRows(g.token).length,
        requests: ctx.provider.reaching(g.token).length,
        attempt: attempts.g,
      },
      queuedAtPress,
      pressedAt,
      stop,
      bridgeAnswer: bridgeAnswer(session, pressedAt) ?? null,
    };
    Object.assign(ctx.facts, facts);
    check(
      pluginKindHolds(kind, records),
      records
        ? "the session's plugin keeps records: its receiptBridge is false (no LEGION_CLAUDE_INBOX_RECEIPTS in its environment, while Claude Code's names the bridge's), it saves attempt records, and no line the bridge handed over carries take_receipts"
        : "the session's plugin takes receipts: its environment names the bridge's LEGION_CLAUDE_INBOX_RECEIPTS, it saves no attempt records, and each line the bridge handed over carries take_receipts",
      kind
    );
    check(
      fRequests[0] !== undefined && fRequests[0].at < pressedAt,
      "at the press F has started: the stand-in got F's model request before the Stop",
      facts.f
    );
    check(
      stoppedReply(stop) && namedBy(stop).length === 1 && namedBy(stop)[0] === g.id,
      "the Stop answers stopped and names G alone, the Send it removed",
      { stop, f: f.id, g: g.id }
    );
    check(
      attempts.g?.withdrawn_at != null &&
        facts.g.taken === null &&
        facts.g.userRows === 0 &&
        facts.g.requests === 0,
      "G is withdrawn and never runs: no take, no transcript row and no model request of it",
      facts.g
    );
    check(
      facts.f.handovers === 1 &&
        facts.f.takes === 1 &&
        fRequests.length === 1 &&
        facts.f.userRows === 1,
      "F gets one take: one handover and one take record in the journal, one model request and one transcript row",
      facts.f
    );
    check(
      fReceipts.length === 1 &&
        (fReceipts[0]?.status ?? 0) < 300 &&
        attempts.f?.write_receipt === "written" &&
        attempts.f.withdrawn_at == null,
      "F gets one receipt: one write-receipts post of its attempt, and Dispatch reads it written, not withdrawn",
      facts.f
    );
  } finally {
    ctx.provider.release(f.token);
  }
}

/**
 * S5c: a queued agent message gets no cancel. An agent's message A, handed over at the result of a
 * person's turn W, waits in Claude Code's queue behind W's 8 s Stop hook; the Stop sends A no
 * cancel and withdraws nothing of it, and A reaches the session once after the stopped turn.
 */
export async function stopAgentQueued(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored({ stopHookSeconds: STOP_HOOK_SECONDS });
  const w = await sendNamed(ctx, view, "Stop row S5c", "W");
  await ctx.answeredAndDrawn(view, w.token);
  const a = token("A");
  const message = await sendAgentMessage(
    ctx,
    session,
    `Stop row S5c, an agent's message A: reply with ${a}.`
  );
  const handover = await waitFor(
    "A's handover record",
    () => handoverOf(session, message.eventId),
    60_000,
    100
  );
  await sleep(500);
  const uuid = String(handover.uuid);
  const premise = {
    handover,
    userRows: session.userRows(a).length,
    requests: ctx.provider.carrying(a).length,
  };
  await view.until("the view to offer Stop", () => view.stopOffered(), 10_000);
  const { pressedAt, reply } = pressStop(view);
  const stop = await reply;
  await waitFor("A to reach the session", () => session.userRows(a).length > 0, 90_000, 500).catch(
    () => {}
  );
  await sleep(10_000);
  const aCancels = cancelsOf(session, uuid, pressedAt);
  const aWithdrawn = session.journalFile().filter((r) => r.kind === "withdrawn" && r.uuid === uuid);
  const aHandovers = session
    .journalFile()
    .filter((r) => r.kind === "handover" && r.id === message.eventId);
  const rows = session.userRows(a).length;
  Object.assign(ctx.facts, { message, premise, pressedAt, stop, aCancels, aWithdrawn, rows });
  check(
    premise.userRows === 0 && premise.requests === 0,
    "at the press the agent's message A waits in Claude Code's queue, handed over, with no row and no model request",
    premise
  );
  check(aCancels.length === 0, "the Stop sends the queued agent's message no cancel", aCancels);
  check(aWithdrawn.length === 0, "the Stop withdraws nothing of the agent's message", aWithdrawn);
  check(rows === 1 && aHandovers.length === 1, "the agent's message reaches the session once", {
    rows,
    handovers: aHandovers.length,
  });
}

/** A Stop pressed as F is handed over: what Claude Code did with F's line and the Stop's cancel. */
interface AtHandover {
  f: Sent;
  handover: Record<string, unknown>;
  uuid: string;
  pressedAt: number;
  continuedAt: number;
  stop: StopReply;
  cancels: number;
  answer: CancelAnswer | undefined;
  started: boolean;
  // Claude Code answered the cancel true; answered it false and dropped F unrun; answered it false
  // and started F; or the bridge sent no cancel, or none was answered.
  path: "cancelled" | "dropped" | "started" | "no-cancel" | "unanswered";
}

/** Claude Code frozen before F's hand-over, the Stop pressed once F's handover record is in the
 *  journal's file, and Claude Code continued 0.5 s after the press, so it reads F's line and the
 *  Stop's cancel together. */
async function stopAtHandover(
  ctx: RowContext,
  session: Session,
  view: LiveView,
  row: string
): Promise<AtHandover> {
  const claude = session.freeze();
  let continued = false;
  try {
    const f = await sendNamed(ctx, view, row, "F", { kind: "hold" });
    const handover = await waitFor(
      "F's handover record",
      () => handovers(session, f.id)[0],
      30_000,
      20
    );
    const uuid = String(handover.uuid);
    await view.until("the view to offer Stop", () => view.stopOffered(), 10_000);
    const { pressedAt, reply } = pressStop(view);
    await waitFor(
      "the Stop's cancel of F",
      () => cancelsOf(session, uuid, pressedAt)[0],
      3_000,
      20
    ).catch(() => {});
    await sleep(Math.max(0, pressedAt + 500 - Date.now()));
    session.thaw(claude);
    continued = true;
    const continuedAt = Date.now();
    const answer = await waitFor(
      "Claude Code's answer to the cancel of F",
      () => cancelAnswer(session, uuid, pressedAt),
      10_000,
      50
    ).catch(() => undefined);
    const started = await waitFor(
      "F's model request",
      () => ctx.provider.carrying(f.token).length > 0,
      5_000,
      50
    ).then(
      () => true,
      () => false
    );
    const cancels = cancelsOf(session, uuid, pressedAt).length;
    const stop = await reply;
    const path =
      cancels === 0
        ? "no-cancel"
        : answer === undefined
          ? "unanswered"
          : answer.cancelled
            ? "cancelled"
            : started
              ? "started"
              : "dropped";
    return { f, handover, uuid, pressedAt, continuedAt, stop, cancels, answer, started, path };
  } finally {
    if (!continued && alive(claude)) session.thaw(claude);
  }
}

/**
 * S5d: the Stop lands before Claude Code reads F's line, so its first cancel answers false: the
 * bridge sends no second cancel; Claude Code drops F at dequeue with no started state, the Stop
 * settles at F's cancelled row and names F, and F's card reads "A stop withdrew this message
 * before it ran."; named within the Stop's bound, F gets no late withdrawal reply; F never runs,
 * and a restart does not replay F. Claude Code is frozen before F's hand-over and continued 0.5 s
 * after the press (stopAtHandover); which way it takes F's line and the cancel is its own, so the
 * row tries three times for the drop at dequeue, and its run record keeps each try.
 */
export async function stopBeforeRead(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const tries: Record<string, unknown>[] = [];
  ctx.facts.tries = tries;
  let hit: AtHandover | undefined;
  for (let n = 1; n <= 3 && hit === undefined; n++) {
    const at = await stopAtHandover(ctx, session, view, `Stop row S5d try ${n}`);
    tries.push({
      f: at.f.sent,
      uuid: at.uuid,
      pressedAt: at.pressedAt,
      continuedAt: at.continuedAt,
      stop: at.stop,
      cancels: at.cancels,
      answer: at.answer,
      started: at.started,
      path: at.path,
    });
    check(
      at.cancels > 0,
      "the Stop cancels F, handed over and not started, before its interrupt",
      tries
    );
    if (at.path === "dropped") hit = at;
    else {
      ctx.provider.release(at.f.token);
      await sleep(10_000);
    }
  }
  check(
    hit !== undefined,
    "the Stop lands before Claude Code reads F's line: its first cancel answers false and Claude Code drops F at dequeue unrun, in one of three tries",
    tries
  );
  const at = hit as AtHandover;
  const f = at.f;
  await sleep(20_000);
  const card = await readCard(ctx, session, f.id, "F");
  const fRow = await view.rowOf(f.id);
  const attempt = await ctx.dispatch.latest(f.id);
  const before = {
    cancels: cancelsOf(session, at.uuid, at.pressedAt).length,
    withdrawals: withdrawals(session, f.id).length,
    handovers: handovers(session, f.id).length,
    userRows: session.userRows(f.token).length,
    requests: ctx.provider.reaching(f.token).length,
  };
  const restartedAt = await session.relaunch("crash");
  await sleep(60_000);
  const after = {
    handovers: handovers(session, f.id).length,
    userRows: session.userRows(f.token).length,
    requests: ctx.provider.reaching(f.token).length,
    decision: restartDecision(session, at.uuid, restartedAt),
  };
  ctx.provider.release(f.token);
  Object.assign(ctx.facts, {
    hit: tries.at(-1),
    card,
    fRow,
    attempt,
    before,
    restartedAt,
    after,
  });
  check(before.cancels === 1, "the bridge sends no second cancel of F", before);
  check(
    before.withdrawals >= 1 && namedBy(at.stop).includes(f.id),
    "the Stop settles at F's cancelled row, withdraws F, and its own answer names F",
    { before, stop: at.stop }
  );
  check(
    occurrences(card?.text ?? "", WITHDRAWN_CARD) === 1 && rowShows(fRow, NOT_RUN),
    `F's card reads "${WITHDRAWN_CARD}" once and its row "${NOT_RUN}"`,
    { card, fRow }
  );
  check(
    !LATE_WITHDRAWAL.test(attempt?.error ?? ""),
    "F, dropped within the Stop's bound, gets no late withdrawal reply",
    attempt
  );
  check(before.userRows === 0 && before.requests === 0, "F never runs", before);
  check(
    after.handovers === before.handovers && after.userRows === 0 && after.requests === 0,
    "a restart does not replay F",
    after
  );
}

/**
 * S5d-start: F has started when the Stop comes, and the bridge dies before F's take is durable.
 * Claude Code runs F's turn, F's answer held at the stand-in and every read the bridge makes of the
 * transcript failing (poisonReads), so nothing takes F yet. Claude Code is frozen for the press;
 * once the Stop's records, F's intent among them, are durable, the journal's syncs fail
 * (JOURNAL_FAULT), and only then does Claude Code read the interrupt, whose echo of F the bridge may
 * decide but cannot record. The bridge is killed and started again with the reads working: F is
 * taken from its row, once, and no withdrawal reply is posted. On 2.1.310 and 2.1.311 a Claude Code
 * that reads F's line and the Stop's cancel together takes the cancel first (stop-before-read), so
 * F starts before the Stop rather than between its cancel and Claude Code's drop.
 */
export async function stopBeforeReadStart(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored({ seam: JOURNAL_FAULT });
  let lift: (() => void) | undefined = poisonReads(session);
  let frozen: OwnedProcess | undefined;
  try {
    const f = await sendNamed(ctx, view, "Stop row S5d-start", "F", { kind: "hold" });
    await waitFor(
      "Claude Code to start F",
      () => ctx.provider.carrying(f.token).length > 0,
      60_000,
      50
    );
    const handover = await waitFor(
      "F's handover record",
      () => handovers(session, f.id)[0],
      10_000,
      50
    );
    const uuid = String(handover.uuid);
    // The bridge reads F's started state, which Claude Code writes before its model request.
    await sleep(500);
    await view.until("the view to offer Stop", () => view.stopOffered(), 10_000);
    const takenBeforePress = takenAt(session, String(handover.id)) ?? null;
    frozen = session.freeze();
    const { pressedAt, reply } = pressStop(view);
    const durableAt = await waitFor(
      "the Stop's records of its turn durable",
      () => session.lines(/stop \S+ holds the records of its turn durable/, pressedAt)[0]?.at,
      5_000,
      20
    ).catch(() => undefined);
    await session.seamMode("journal", "fail");
    session.thaw(frozen);
    frozen = undefined;
    const continuedAt = Date.now();
    const takenLine = await waitFor(
      "the bridge's take of F",
      () => takenAt(session, String(handover.id), continuedAt),
      5_000,
      50
    ).catch(() => undefined);
    const isIntent = (r: Record<string, unknown>) => r.kind === "stop_target" && r.message === f.id;
    const isTake = (r: Record<string, unknown>) => r.kind === "take" && r.uuid === uuid;
    const atKill: Record<string, unknown> = {};
    const { failedAt, restartedAt } = await killWhileJournalFails(
      session,
      Math.max(continuedAt, takenLine ?? 0) + 500,
      async () => {
        const store = await session.journalStore();
        Object.assign(atKill, {
          intent: { file: session.journalFile().some(isIntent), store: store.some(isIntent) },
          take: { file: session.journalFile().some(isTake), store: store.some(isTake) },
        });
        lift?.();
        lift = undefined;
      }
    );
    const stop = await reply;
    const decision = await waitFor(
      "the restart's decision of F",
      () => restartDecision(session, uuid, restartedAt),
      120_000,
      200
    ).catch(() => undefined);
    await sleep(30_000);
    ctx.provider.release(f.token);
    const attempt = await ctx.dispatch.latest(f.id);
    const after = {
      decision,
      userRows: session.userRows(f.token).length,
      handovers: handovers(session, f.id).length,
      withdrawals: withdrawals(session, f.id).length,
      attempt,
    };
    Object.assign(ctx.facts, {
      handover,
      takenBeforePress,
      pressedAt,
      durableAt,
      continuedAt,
      takenLine,
      cancels: cancelsOf(session, uuid, pressedAt).length,
      failedAt,
      atKill,
      restartedAt,
      stop,
      after,
    });
    check(
      takenBeforePress === null,
      "F started before the Stop, with no take: its model request came and nothing took it",
      { takenBeforePress }
    );
    check(
      durableAt !== undefined &&
        field(atKill.intent, "file") === true &&
        field(atKill.intent, "store") === true,
      "the Stop's records, F's intent among them, are durable before the journal fails",
      { durableAt, atKill }
    );
    check(
      field(atKill.take, "file") === false && field(atKill.take, "store") === false,
      "the bridge dies before F's take is durable: the journal holds no take of F at the kill",
      atKill
    );
    check(
      /the restart takes attempt/.test(decision ?? ""),
      "after the restart F is taken from its row",
      after
    );
    check(
      after.userRows === 1 && after.handovers === 1,
      "F is written once, and not handed over again",
      after
    );
    check(
      after.withdrawals === 0 &&
        attempt?.withdrawn_at == null &&
        !/withdrew/.test(attempt?.error ?? ""),
      "no withdrawal reply is posted for F",
      after
    );
  } finally {
    if (frozen && alive(frozen)) session.thaw(frozen);
    lift?.();
  }
}

/**
 * S5e: with the current plugin and a session store, F is handed over at the result of the bridge's
 * previous step and queued behind Claude Code's own turn, whose model response the stand-in holds
 * until after the kill; a Stop cancels F, which Claude Code drops unrun, its turn record and F's
 * intent durable before its cancel and interrupt. Killed after that drop and before F's withdrawal
 * record is durable (the journal failing from the Stop's records on, JOURNAL_FAULT), F, with its
 * intent, no take and C1's witness, is withdrawn late and unnamed, and its card reads "Failed:
 * Claude Code did not run this message: the Legion bridge withdrew it (withdrawn by a stop of turn
 * …). Send it again to run it."; killed once that record is durable, the Stop names F only then,
 * and nothing it named reaches Claude Code after the restart; killed before the record with the
 * restart's read failing, F stays owed, and its intent alone answers no line withdrawn and posts no
 * withdrawal reply. The saved line G's part is the bridge's unit row, which the run record names.
 */
export async function stopKillWithdrawal(ctx: RowContext): Promise<void> {
  ctx.facts.savedLineRow = SAVED_LINE_ROW;
  ctx.record.emit({
    kind: "row-elsewhere",
    row: ctx.row,
    pin: ctx.pin,
    clause:
      "S5e's saved line G: a Stop withdraws G, saved behind an undecided input, its withdrawal record in the Stop's first batch, durable before the cancel and the interrupt, and a restart after a kill once that record is durable does not hand G over",
    tests: "packages/daemon/internal/claudebridge",
    rows: [SAVED_LINE_ROW],
  });
  const { session, view } = await ctx.anchored({ seam: JOURNAL_FAULT });
  await killBeforeWithdrawal(ctx, session, view);
  await killAfterWithdrawal(ctx, session, view);
  await killWithFailedRead(ctx, session, view);
}

/** The press of an S5e kill, and Claude Code's drop of F at the Stop's cancel: its answer
 *  cancelled true, or the bridge's withdrawal of F, which F's cancelled state brings where that
 *  comes first. With `fault`, Claude Code is frozen across the press, and the journal fails
 *  (JOURNAL_FAULT) once the Stop's records are durable and before Claude Code reads its cancel, so
 *  F's withdrawal record never reaches the journal: the bridge acts on Claude Code's answer within
 *  milliseconds, sooner than anything the row could start after it. */
async function pressAndCancel(session: Session, view: LiveView, queued: QueuedF, fault: boolean) {
  await view.until("the view to offer Stop", () => view.stopOffered(), 10_000);
  const claude = fault ? session.freeze() : undefined;
  const { pressedAt, reply } = pressStop(view);
  let durableAt: number | undefined;
  let cancelAt: number | undefined;
  try {
    durableAt = await waitFor(
      "the Stop's records of its turn durable",
      () => session.lines(/stop \S+ holds the records of its turn durable/, pressedAt)[0]?.at,
      3_000,
      20
    ).catch(() => undefined);
    cancelAt = await waitFor(
      "the Stop's cancel of F",
      () => cancelsOf(session, queued.uuid, pressedAt)[0]?.at,
      3_000,
      20
    ).catch(() => undefined);
    if (fault) await session.seamMode("journal", "fail");
  } finally {
    if (claude && alive(claude)) session.thaw(claude);
  }
  const continuedAt = Date.now();
  const withdrawing = new RegExp(
    `stop \\S+ withdraws Envoy delivery ${literal(String(queued.handover.id))} once the journal holds that withdrawal durable`
  );
  const droppedAt = await waitFor(
    "Claude Code's drop of F at the Stop's cancel",
    () => {
      const answered = cancelAnswer(session, queued.uuid, pressedAt);
      return answered?.cancelled === true
        ? answered.at
        : session.lines(withdrawing, pressedAt)[0]?.at;
    },
    5_000,
    20
  ).catch(() => undefined);
  const answer = cancelAnswer(session, queued.uuid, pressedAt);
  const isIntent = (r: Record<string, unknown>) =>
    r.kind === "stop_target" && r.message === queued.f.id;
  const intent = {
    file: session.journalFile().some(isIntent),
    store: (await session.journalStore()).some(isIntent),
  };
  return { pressedAt, reply, durableAt, cancelAt, continuedAt, droppedAt, answer, intent };
}

async function killBeforeWithdrawal(
  ctx: RowContext,
  session: Session,
  view: LiveView
): Promise<void> {
  const facts: Record<string, unknown> = {};
  ctx.facts.killBefore = facts;
  const queued = await queuedBehindOwnTurn(
    ctx,
    session,
    view,
    "Stop row S5e, killed before the record"
  );
  const { f, uuid } = queued;
  const { reply, ...press } = await pressAndCancel(session, view, queued, true);
  const isWithdrawn = withdrawalOf(f.id);
  const atKill: { withdrawals?: { file: number; store: number }; attempt?: Delivery } = {};
  // Half a second at least, within the Stop's 4 s bound: a bridge that answers F's line withdrawn
  // before its record has its plugin post that meanwhile.
  const { failedAt, restartedAt } = await killWhileJournalFails(
    session,
    (press.droppedAt ?? press.continuedAt) + 500,
    async () => {
      atKill.withdrawals = {
        file: session.journalFile().filter(isWithdrawn).length,
        store: (await session.journalStore()).filter(isWithdrawn).length,
      };
      atKill.attempt = await ctx.dispatch.latest(f.id);
    }
  );
  const stop = await reply;
  queued.task?.release();
  const lateAt = await waitFor(
    "F's late withdrawal",
    async () =>
      LATE_WITHDRAWAL.test((await ctx.dispatch.latest(f.id))?.error ?? "") ? Date.now() : undefined,
    120_000,
    1_000
  ).catch(() => undefined);
  await view.reload();
  const attempt = await ctx.dispatch.latest(f.id);
  const error = attempt?.error ?? "";
  const card = await readCard(ctx, session, f.id, "F-killed-before");
  const fRow = await view.rowOf(f.id);
  const decision = restartDecision(session, uuid, restartedAt);
  const ran = {
    userRows: session.userRows(f.token).length,
    requests: ctx.provider.reaching(f.token).length,
  };
  Object.assign(facts, {
    premise: queued.premise.facts,
    ...press,
    failedAt,
    atKill,
    restartedAt,
    stop,
    lateAt,
    decision,
    withdrawals: withdrawals(session, f.id),
    attempt,
    card,
    fRow,
    ran,
  });
  check(
    queued.premise.holds,
    "kill before the record: at the press F waits in Claude Code's own queue behind its own turn, handed over, not taken, with no row and no model request",
    queued.premise.facts
  );
  check(
    press.durableAt !== undefined &&
      press.cancelAt !== undefined &&
      press.durableAt <= press.cancelAt &&
      press.intent.file &&
      press.intent.store,
    "the Stop's turn record and F's intent are durable before its cancel and interrupt are sent",
    press
  );
  check(
    press.droppedAt !== undefined,
    "Claude Code drops F unrun at the Stop's cancel: it answers cancelled: true, or reports F cancelled, and the bridge withdraws F",
    { answer: press.answer, droppedAt: press.droppedAt }
  );
  check(
    atKill.withdrawals?.file === 0 && atKill.withdrawals.store === 0,
    "the bridge is killed before F's withdrawal record is durable: the journal holds no withdrawal of F",
    atKill
  );
  check(
    !namedBy(stop).includes(f.id) &&
      atKill.attempt?.withdrawn_at == null &&
      !/withdr/.test(atKill.attempt?.error ?? ""),
    "the Stop names a Send only once its withdrawal record is durable: up to the kill neither its answer nor F's line says F was withdrawn",
    { stop, atKill }
  );
  check(
    /the restart withdraws attempt/.test(decision ?? "") &&
      withdrawals(session, f.id).length >= 1 &&
      attempt?.state === "failed" &&
      LATE_WITHDRAWAL.test(error),
    "after the kill before F's withdrawal record is durable, F, with its intent, no take and C1's witness, is withdrawn late and unnamed",
    { decision, attempt }
  );
  check(
    error !== "" &&
      occurrences(card?.text ?? "", `Failed: ${error}`) === 1 &&
      (fRow?.notices ?? []).filter((notice) => notice.includes(`Failed: ${error}`)).length === 1,
    `F's card and row read "Failed: Claude Code did not run this message: the Legion bridge withdrew it (…). Send it again to run it." once`,
    { card, fRow }
  );
  check(ran.userRows === 0 && ran.requests === 0, "F never runs", ran);
}

async function killAfterWithdrawal(
  ctx: RowContext,
  session: Session,
  view: LiveView
): Promise<void> {
  const facts: Record<string, unknown> = {};
  ctx.facts.killAfter = facts;
  const queued = await queuedBehindOwnTurn(
    ctx,
    session,
    view,
    "Stop row S5e, killed after the record"
  );
  const { f } = queued;
  const { reply, ...press } = await pressAndCancel(session, view, queued, false);
  const isWithdrawn = withdrawalOf(f.id);
  const recordedSeenAt = await waitFor(
    "F's withdrawal record in the journal's file and the store's row",
    async () =>
      session.journalFile().some(isWithdrawn) && (await session.journalStore()).some(isWithdrawn)
        ? Date.now()
        : undefined,
    10_000,
    50
  ).catch(() => undefined);
  const answer = await waitFor(
    "the bridge's answer to the Stop",
    () => bridgeAnswer(session, press.pressedAt),
    6_000,
    50
  ).catch(() => undefined);
  const record = session.journalFile().find(isWithdrawn);
  const restartedAt = await killAndRestart(session);
  const stop = await reply;
  queued.task?.release();
  await sleep(60_000);
  const reached = {
    handovers: handovers(session, f.id).length,
    userRows: session.userRows(f.token).length,
    requests: ctx.provider.reaching(f.token).length,
  };
  Object.assign(facts, {
    premise: queued.premise.facts,
    ...press,
    recordedSeenAt,
    record,
    answer,
    restartedAt,
    stop,
    reached,
  });
  check(
    queued.premise.holds,
    "kill after the record: at the press F waits in Claude Code's own queue behind its own turn, handed over, not taken, with no row and no model request",
    queued.premise.facts
  );
  check(
    press.droppedAt !== undefined,
    "Claude Code drops F unrun at the Stop's cancel: it answers cancelled: true, or reports F cancelled, and the bridge withdraws F",
    { answer: press.answer, droppedAt: press.droppedAt }
  );
  const recordedAt = recordAt(record);
  check(
    namedBy(stop).includes(f.id) &&
      recordedSeenAt !== undefined &&
      recordedAt !== undefined &&
      answer !== undefined &&
      recordedAt <= answer.at,
    "the Stop names F, and only once F's withdrawal record is durable",
    { stop, record, recordedSeenAt, answer }
  );
  check(
    reached.handovers === 1 && reached.userRows === 0 && reached.requests === 0,
    "after a kill once that record is durable, no Send the Stop named reaches Claude Code",
    reached
  );
}

async function killWithFailedRead(
  ctx: RowContext,
  session: Session,
  view: LiveView
): Promise<void> {
  const facts: Record<string, unknown> = {};
  ctx.facts.killFailedRead = facts;
  const queued = await queuedBehindOwnTurn(ctx, session, view, "Stop row S5e, a failed read");
  const { f, uuid } = queued;
  const { reply, ...press } = await pressAndCancel(session, view, queued, true);
  const atKill: { withdrawals?: number } = {};
  let readable: (() => void) | undefined;
  try {
    const { failedAt, restartedAt } = await killWhileJournalFails(
      session,
      (press.droppedAt ?? press.continuedAt) + 500,
      () => {
        atKill.withdrawals = session.journalFile().filter(withdrawalOf(f.id)).length;
        readable = poisonReads(session);
      }
    );
    const stop = await reply;
    queued.task?.release();
    await sleep(40_000);
    const attempt = await ctx.dispatch.latest(f.id);
    const owed = {
      decision: restartDecision(session, uuid, restartedAt),
      withdrawals: withdrawals(session, f.id).length,
      refusals: session.journalFile().filter((r) => r.kind === "refused" && r.uuid === uuid).length,
      handovers: handovers(session, f.id).length,
      attempt,
    };
    readable?.();
    readable = undefined;
    await sleep(60_000);
    const later = {
      decision: session.lines(new RegExp(literal(uuid)), restartedAt).map((line) => line.line),
      attempt: await ctx.dispatch.latest(f.id),
    };
    Object.assign(facts, {
      premise: queued.premise.facts,
      ...press,
      failedAt,
      atKill,
      restartedAt,
      stop,
      owed,
      later,
    });
    check(
      queued.premise.holds,
      "a failed read: at the press F waits in Claude Code's own queue behind its own turn, handed over, not taken, with no row and no model request",
      queued.premise.facts
    );
    check(
      press.droppedAt !== undefined && atKill.withdrawals === 0,
      "a failed read: Claude Code drops F at the Stop's cancel, and the bridge is killed before F's withdrawal record is durable",
      { droppedAt: press.droppedAt, atKill }
    );
    check(
      /the restart keeps attempt \S+ owed/.test(owed.decision ?? "") && owed.handovers === 1,
      "with the restart's read failing, F stays owed, not handed over",
      owed
    );
    check(
      owed.withdrawals === 0 &&
        owed.refusals === 0 &&
        attempt?.withdrawn_at == null &&
        attempt?.state !== "failed",
      "F's intent alone answers no line withdrawn and posts no withdrawal reply",
      owed
    );
  } finally {
    readable?.();
  }
}

/**
 * S5e-response: as S5e's first kill, but Claude Code's own turn's model response has begun before
 * the Stop (the stand-in sends its first bytes at once and holds the rest), so a capture response
 * record follows F's handoff: after the restart F is neither withdrawn nor handed over, it stays
 * undecided and owned, and its card and row show the undecided input's held line with no Retry.
 */
export async function stopKillResponse(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored({ seam: JOURNAL_FAULT });
  const queued = await queuedBehindOwnTurn(ctx, session, view, "Stop row S5e-response", {
    ownTurn: { kind: "stall" },
  });
  const { f, uuid } = queued;
  const responded = queued.task?.ownTurn()?.answeredAt;
  const { reply, ...press } = await pressAndCancel(session, view, queued, true);
  const atKill: { withdrawals?: number } = {};
  const { failedAt, restartedAt } = await killWhileJournalFails(
    session,
    (press.droppedAt ?? press.continuedAt) + 500,
    () => {
      atKill.withdrawals = session.journalFile().filter(withdrawalOf(f.id)).length;
    }
  );
  const stop = await reply;
  const decision = await waitFor(
    "the restart's decision of F",
    () => restartDecision(session, uuid, restartedAt),
    120_000,
    200
  ).catch(() => undefined);
  await sleep(30_000);
  queued.task?.release();
  await view.reload();
  const attempt = await ctx.dispatch.latest(f.id);
  const card = await readCard(ctx, session, f.id, "F");
  const fRow = await view.rowOf(f.id);
  const after = {
    decision,
    withdrawals: withdrawals(session, f.id).length,
    handovers: handovers(session, f.id).length,
    userRows: session.userRows(f.token).length,
    requests: ctx.provider.reaching(f.token).length,
  };
  Object.assign(ctx.facts, {
    premise: queued.premise.facts,
    responded,
    ...press,
    failedAt,
    atKill,
    restartedAt,
    stop,
    after,
    attempt,
    card,
    fRow,
  });
  check(
    queued.premise.holds && responded !== undefined && responded < press.pressedAt,
    "at the press F waits in Claude Code's own queue behind its own turn, whose model response has begun",
    { premise: queued.premise.facts, responded, pressedAt: press.pressedAt }
  );
  check(
    press.droppedAt !== undefined && atKill.withdrawals === 0,
    "Claude Code drops F at the Stop's cancel, and the bridge is killed before F's withdrawal record is durable",
    { answer: press.answer, droppedAt: press.droppedAt, atKill }
  );
  check(
    /the restart leaves attempt \S+ undecided/.test(decision ?? "") &&
      after.withdrawals === 0 &&
      after.handovers === 1 &&
      after.userRows === 0 &&
      after.requests === 0,
    "after the kill F is neither withdrawn nor handed over: it stays undecided and owned",
    after
  );
  check(
    attempt?.held_reason === "undecided_input" &&
      cardShows(card, UNDECIDED_LINE) &&
      rowShows(fRow, UNDECIDED_LINE) &&
      !invites(card) &&
      !invites(fRow),
    "F's card and row show the undecided input's held line, with no Retry",
    { attempt, card, fRow }
  );
}

/**
 * S5f: a person's Send F handed over and queued behind Claude Code's own turn, then an agent's
 * message A: the bridge does not hand A over while F is queued and unstarted, the Stop cancels F,
 * F is withdrawn on cancelled: true, and A is delivered once after the Stop. Then, the
 * coalesced part: F queued while Claude Code holds the notice of its own background task queued:
 * the bridge sends F's cancel; where Claude Code answers it true, F is withdrawn and the notice
 * reaches the agent once; either way the row records whether F runs after the Stop and whether the
 * notice reaches the agent. On 2.1.310 and 2.1.311 the bridge hands F over at a person's turn's
 * result, which follows that turn's Stop hook, and Claude Code starts a notice it holds at once
 * then, ahead of F; so F waits behind Claude Code's own turn for one task, and the notice that waits
 * beside it is that of a second task, which ends after F's hand-over.
 */
export async function stopAgentBehind(ctx: RowContext): Promise<void> {
  await agentBehindQueued(ctx);
  await agentBehindNotice(ctx);
}

async function agentBehindQueued(ctx: RowContext): Promise<void> {
  const facts: Record<string, unknown> = {};
  ctx.facts.agent = facts;
  const { session, view } = await ctx.anchored();
  const queued = await queuedBehindOwnTurn(ctx, session, view, "Stop row S5f");
  const { f, uuid } = queued;
  const a = token("A");
  const message = await sendAgentMessage(
    ctx,
    session,
    `Stop row S5f, an agent's message A: reply with ${a}.`
  );
  await waitFor(
    "the bridge to queue A",
    () => session.lines(new RegExp(`Envoy delivery ${literal(message.eventId)} waits`))[0],
    30_000,
    100
  ).catch(() => {});
  await sleep(1_000);
  const aHandedAtPress = handoverOf(session, message.eventId);
  await view.until("the view to offer Stop", () => view.stopOffered(), 10_000);
  const { pressedAt, reply } = pressStop(view);
  const stop = await reply;
  await waitFor("A to reach the session", () => session.userRows(a).length > 0, 90_000, 500).catch(
    () => {}
  );
  await sleep(5_000);
  queued.task?.release();
  const fAnswer = cancelAnswer(session, uuid, pressedAt);
  const fTakenAt = recordAt(
    session.journalFile().find((r) => r.kind === "take" && r.uuid === uuid)
  );
  const aHandover = handoverOf(session, message.eventId);
  const aHandovers = session
    .journalFile()
    .filter((r) => r.kind === "handover" && r.id === message.eventId).length;
  const rows = session.userRows(a).length;
  Object.assign(facts, {
    premise: queued.premise.facts,
    message,
    aHandedAtPress,
    pressedAt,
    stop,
    fAnswer,
    fTakenAt,
    fWithdrawals: withdrawals(session, f.id),
    aHandover,
    aHandovers,
    rows,
  });
  check(
    queued.premise.holds,
    "at the press F waits in Claude Code's own queue behind its own turn, handed over, not taken, with no row and no model request",
    queued.premise.facts
  );
  const aAt = recordAt(aHandover);
  // F is queued and unstarted until Claude Code answers its cancel or takes it, whichever comes
  // first: A's hold is judged against that end, not against the cancel's answer alone, since the
  // cancel is the next check's claim. F's take is read from its journal record, whose time is
  // the bridge's, as A's handover record's is.
  const fLeftAt = Math.min(
    fAnswer?.at ?? Number.POSITIVE_INFINITY,
    fTakenAt ?? Number.POSITIVE_INFINITY
  );
  check(
    aHandedAtPress === undefined && aAt !== undefined && Number.isFinite(fLeftAt) && aAt >= fLeftAt,
    "the bridge does not hand the agent's message A over while F is queued and unstarted",
    { aHandedAtPress, aHandover, fAnswer, fTakenAt }
  );
  check(
    fAnswer?.cancelled === true &&
      withdrawals(session, f.id).length >= 1 &&
      namedBy(stop).includes(f.id),
    "the Stop cancels F, and F is withdrawn on cancelled: true",
    { fAnswer, stop }
  );
  check(rows === 1 && aHandovers === 1, "A is delivered once after the Stop", { rows, aHandovers });
}

async function agentBehindNotice(ctx: RowContext): Promise<void> {
  const facts: Record<string, unknown> = {};
  ctx.facts.notice = facts;
  const { session, view } = await ctx.anchored();
  const ended = session.turnsEnded();
  // Started first and set to outlast the set-up of F behind the other task's turn.
  const noticed = await startBackgroundTask(ctx, view, {
    seconds: 45,
    ownTurn: { kind: "text" },
  });
  await waitFor(
    "the noticed task's starter turn to end",
    () => session.turnsEnded() > ended,
    60_000,
    100
  );
  const queued = await queuedBehindOwnTurn(ctx, session, view, "Stop row S5f, coalesced");
  const { f, uuid } = queued;
  const endedBeforeF = noticed.finished();
  await waitFor("the noticed task to end", () => noticed.finished(), 90_000, 100);
  // Claude Code queues the task's notice once it reads the task's end.
  await sleep(1_500);
  const premise = {
    ...queued.premise.facts,
    endedBeforeF,
    noticeTurn: noticed.ownTurn() ?? null,
    queuedInClaude: queuedInClaude(session),
  };
  await view.until("the view to offer Stop", () => view.stopOffered(), 10_000);
  const { pressedAt, reply } = pressStop(view);
  const stop = await reply;
  queued.task?.release();
  await sleep(40_000);
  const fCancels = cancelsOf(session, uuid, pressedAt);
  const fAnswer = cancelAnswer(session, uuid, pressedAt);
  const notices = ctx.provider.taskNotices().filter((r) => r.tokens.includes(noticed.token));
  const fRan = {
    userRows: session.userRows(f.token).length,
    requests: ctx.provider.reaching(f.token).length,
  };
  Object.assign(facts, {
    task: noticed.token,
    premise,
    pressedAt,
    stop,
    fCancels: fCancels.map((line) => line.at),
    fAnswer,
    coalesced: fAnswer?.cancelled === false,
    fRunsAfterStop: fRan.userRows > 0 || fRan.requests > 0,
    noticeReachesAgent: notices.length,
    fRan,
  });
  check(
    queued.premise.holds && !endedBeforeF && premise.noticeTurn === null,
    "at the press F waits in Claude Code's own queue behind its own turn, handed over, not taken, with no row and no model request, and the notice of a task that ended after F's hand-over waits there too, unrun",
    premise
  );
  check(
    fCancels.length >= 1,
    "the coalesced part: with Claude Code holding its own task notice queued, the bridge sends F's cancel",
    { fCancels }
  );
  if (fAnswer?.cancelled === true)
    check(
      withdrawals(session, f.id).length >= 1 && fRan.userRows === 0 && notices.length === 1,
      "where Claude Code does not coalesce F with its notice, F is cancelled and withdrawn and the notice is delivered once",
      { fAnswer, fRan, notices: notices.length }
    );
}

/**
 * Stop-check: a person's Send F handed over as the step's own frame, the prompt hook holding F's
 * prompt check, and a Stop pressed then, so Claude Code's result is a prompt_check one that names F:
 * F is not answered errNotTaken; the Stop's settlement withdraws it and names it once its
 * withdrawal record is durable, and it is never delivered again. Repeated with no Stop pending (an
 * interrupt written straight to Claude Code): F is answered errNotTaken, and Envoy delivers it once
 * more.
 */
export async function stopCheck(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored({ promptHook: true });
  const hook = promptHook(session);
  await checkWithStop(ctx, session, view, hook);
  await checkWithoutStop(ctx, session, view, hook);
}

async function checkWithStop(
  ctx: RowContext,
  session: Session,
  view: LiveView,
  hook: PromptHook
): Promise<void> {
  const facts: Record<string, unknown> = {};
  ctx.facts.stopPending = facts;
  const t = token("F");
  const release = hook.hold(t);
  const sent = await view.send(`Stop row Stop-check F: reply with ${t}.`);
  const hookStarted = await waitFor(
    "the prompt hook to start on F",
    () => hook.started(t),
    60_000,
    50
  ).catch(() => undefined);
  const requestsAtPress = ctx.provider.carrying(t).length;
  await view.until("the view to offer Stop", () => view.stopOffered(), 10_000);
  const { pressedAt, reply } = pressStop(view);
  const stop = await reply;
  const answer = bridgeAnswer(session, pressedAt);
  release();
  await sleep(30_000);
  const handover = handovers(session, sent.id)[0];
  const record = withdrawals(session, sent.id)[0];
  const notTaken = session.lines(
    new RegExp(
      `Envoy delivery ${literal(String(handover?.id ?? ""))} is not taken: a prompt_check result names it`
    )
  );
  const delivered = {
    handovers: handovers(session, sent.id).length,
    requests: ctx.provider.reaching(t).length,
  };
  Object.assign(facts, {
    sent,
    hookStarted,
    requestsAtPress,
    pressedAt,
    stop,
    answer,
    record,
    notTaken,
    delivered,
  });
  check(
    hookStarted !== undefined && hookStarted.at < pressedAt && requestsAtPress === 0,
    "at the press F, handed over as the step's own frame, is in its prompt check, with no model request",
    { hookStarted, requestsAtPress, pressedAt }
  );
  check(notTaken.length === 0, "with a Stop pending, F is not answered errNotTaken", notTaken);
  const recordedAt = recordAt(record);
  check(
    namedBy(stop).includes(sent.id) &&
      recordedAt !== undefined &&
      answer !== undefined &&
      recordedAt <= answer.at,
    "the Stop's settlement withdraws F and names it once its withdrawal record is durable",
    { stop, record, answer }
  );
  check(
    delivered.handovers === 1 && delivered.requests === 0,
    "F is never delivered again",
    delivered
  );
}

async function checkWithoutStop(
  ctx: RowContext,
  session: Session,
  view: LiveView,
  hook: PromptHook
): Promise<void> {
  const facts: Record<string, unknown> = {};
  ctx.facts.noStop = facts;
  const t = token("F2");
  const release = hook.hold(t);
  const sent = await view.send(`Stop row Stop-check F2, no Stop pending: reply with ${t}.`);
  const hookStarted = await waitFor(
    "the prompt hook to start on F2",
    () => hook.started(t),
    60_000,
    50
  ).catch(() => undefined);
  const interruptedAt = Date.now();
  const requestId = controlClaude(ctx, session, { subtype: "interrupt" });
  release();
  const first = handovers(session, sent.id)[0];
  const notTaken = await waitFor(
    "F2's not-taken answer",
    () =>
      session.lines(
        new RegExp(
          `Envoy delivery ${literal(String(first?.id ?? ""))} is not taken: a prompt_check result names it`
        ),
        interruptedAt
      )[0],
    30_000,
    100
  ).catch(() => undefined);
  const again = await waitFor(
    "F2's second hand-over",
    () => handovers(session, sent.id)[1],
    60_000,
    200
  ).catch(() => undefined);
  const ran = await ctx.answeredAndDrawn(view, t).catch(() => undefined);
  await sleep(5_000);
  const stops = session.lines(/stop \S+ of turn/, interruptedAt);
  Object.assign(facts, {
    sent,
    hookStarted,
    interruptedAt,
    requestId,
    notTaken,
    again,
    ran,
    handovers: handovers(session, sent.id).length,
    userRows: session.userRows(t).length,
    stops,
  });
  check(
    hookStarted !== undefined && stops.length === 0,
    "with no Stop pending, F2, handed over as the step's own frame, is in its prompt check at the interrupt",
    { hookStarted, stops }
  );
  check(notTaken !== undefined, "F2 is answered errNotTaken on the prompt_check result", {
    first,
  });
  check(
    again !== undefined &&
      handovers(session, sent.id).length === 2 &&
      session.userRows(t).length === 1,
    "Envoy delivers F2 once more, and it runs once",
    facts
  );
}
