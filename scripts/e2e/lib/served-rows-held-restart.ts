// c-held-status-view's served rows on four set-ups: a Stop, a crash, and the transcript restored
// without the stopped turn's rows (S5g's variants); Claude Code frozen past the Stop's bound, then
// a restart (S6-agent); a restart whose read of the transcript fails, which leaves a person's Send
// owed (Stop-owed, Stop-pending, Unread-written, Unread-absent, Legacy-unknown); and a store fault
// during a turn (E, H).
import {
  existsSync,
  mkdirSync,
  readdirSync,
  renameSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { dirname, join } from "node:path";
import { createInboxNotifier } from "../../../packages/claude-envoy/src/legion-inbox";
import type { Caller, DispatchExchange, Release } from "./served-rows-dispatch-proxy";
import { UNDECIDED_LINE } from "./served-rows-held";
import {
  armReplyKill,
  cutTranscript,
  handoverOf,
  openCard,
  type PluginKill,
  type PluginRestart,
  proxyOf,
  relayNotice,
  restartPlugin,
  type ShownSend,
  sendAgentMessage,
  type TranscriptCut,
} from "./served-rows-held-kit";
import type { Plan } from "./served-rows-provider";
import { RECORD_LINE } from "./served-rows-refusals";
import type { RowContext } from "./served-rows-run";
import { NOT_YET_KNOWN } from "./served-rows-seams";
import type { Session, SessionOptions } from "./served-rows-session";
import { check, field, RowFailure, sleep, token, waitFor } from "./served-rows-stack";
import type { Delivery, LiveView, RowState, SentMessage } from "./served-rows-view";
import type { OwnedProcess } from "./session-recovery-host";

type Rec = Record<string, unknown>;

/** The error the current plugin posts for a Send the bridge withdrew at a Stop that never named
 *  it (bridgeWithdrewReply, packages/claude-envoy): a withdrawal made late. */
const LATE_WITHDRAWAL =
  /^Claude Code did not run this message: the Legion bridge withdrew it \(withdrawn by a stop of turn \S+\)\. Send it again to run it\.$/;

/** The card's words of a Send a Stop's answer named (TargetedMessageCard), and the live row's. */
const WITHDRAWN_CARD = "A stop withdrew this message before it ran.";
const NOT_RUN = "Not run";

/** The card's headline of a Send whose write Dispatch holds (TargetedMessageCard, deliveryHeadline). */
const DELIVERED = "Delivered to";

/** The card's waiting line (attempt-outcome.ts, waitingText). */
const WAITING = "Waiting for the session to confirm a transcript write or store a reply.";

/** The user row Claude Code writes when a stop ends a turn before a model answers. */
const INTERRUPTED = "[Request interrupted by user]";

/** The session lines of one message held because its record cannot be saved, alone and beside
 *  output held (AgentConversationPage.tsx, sessionHeldLine). */
const ONE_RECORD_UNSAVED = [
  "1 message held: the session's record cannot be saved",
  "Output held: the session record cannot be saved yet. 1 message held.",
];

/** The session line of one undecided input held. */
const ONE_UNDECIDED = "1 message held: the session has not confirmed whether it arrived";

/** A frame the row hands over: a person's Send (`message`, Dispatch's id) or an agent's message,
 *  its run token, and the journal's record of its handover. */
interface Frame {
  name: string;
  token: string;
  // Dispatch's message id of a person's Send, the Envoy event id of an agent's message.
  id: string;
  message?: string;
  handover: Rec;
}

const uuidOf = (frame: Frame): string => String(frame.handover.uuid);
const rowOf = (frame: Frame): string => String(frame.handover.row_uuid ?? frame.handover.uuid);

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

/** The journal's handover records of the person's Send `message`. */
function handoversOf(session: Session, message: string): Rec[] {
  return session
    .journalFile()
    .filter((record) => record.kind === "handover" && record.message === message);
}

/** The journal's handover records of `frame`'s attempt made at or after `since`. */
function handoversSince(session: Session, frame: Frame, since: number): Rec[] {
  return session
    .journalFile()
    .filter(
      (record) =>
        record.kind === "handover" &&
        record.uuid === frame.handover.uuid &&
        Date.parse(String(record.at)) >= since
    );
}

/** The journal record `predicate` names, once both the local file and the store's row hold it. */
async function durable(
  session: Session,
  predicate: (record: Rec) => boolean
): Promise<Rec | undefined> {
  const inFile = session.journalFile().find(predicate);
  if (!inFile) return undefined;
  return (await session.journalStore()).some(predicate) ? inFile : undefined;
}

/** A person's Send from the live view, once the journal holds its handover. */
async function personSend(
  ctx: RowContext,
  session: Session,
  view: LiveView,
  name: string,
  words: string,
  plan?: Plan
): Promise<Frame> {
  const t = token(name);
  if (plan) ctx.provider.plan(t, plan);
  const sent = await view.send(`${words}: reply with ${t}.`);
  const handover = await waitFor(
    `${name}'s handover record`,
    () => handoversOf(session, sent.id)[0],
    90_000,
    50
  );
  return { name, token: t, id: sent.id, message: sent.id, handover };
}

/** Another agent's message to the session, once the journal holds its handover. */
async function agentFrame(
  ctx: RowContext,
  session: Session,
  name: string,
  words: string,
  plan?: Plan
): Promise<Frame> {
  const t = token(name);
  if (plan) ctx.provider.plan(t, plan);
  const message = await sendAgentMessage(ctx, session, `${words}: reply with ${t}.`);
  const handover = await waitFor(
    `${name}'s handover record`,
    () => handoverOf(session, message.eventId),
    90_000,
    50
  );
  return { name, token: t, id: message.eventId, handover };
}

/** Kills every process of the session, runs `between` (a restore, a read fault), and starts the
 *  next bridge on the session; gives when it started. */
async function crashAndStart(
  session: Session,
  between: () => void | Promise<void> = () => {}
): Promise<number> {
  await session.crash();
  await between();
  const at = Date.now();
  session.launch();
  await session.registered(120_000, at);
  return at;
}

/**
 * Fails each read of the transcript the bridge makes over the session's project directories, as
 * the crash rig's poison does: a directory where another project's transcript file would be. Claude
 * Code reads and writes its own transcript as before, and the repair's look for a frame's row,
 * which opens regular files alone, passes it over. claude-envoy's read of the transcript fails
 * too, so a restarted plugin offers no restored Send of its own again while the fault stands.
 * Gives the call that ends the fault.
 */
function blockReads(ctx: RowContext, session: Session): () => void {
  const project = join(session.config, "projects", "served-rows-unreadable");
  const path = join(project, `${session.id}.jsonl`);
  mkdirSync(path, { recursive: true });
  return faultEnds(ctx, session, project, path);
}

/**
 * Fails only a restart's read of the main and subagent transcript files, as the crash rig's poison
 * of a subagents directory does: a file where another project's subagents directory of the session
 * would be. The bridge's read that lets frames go on and claude-envoy's read open no subagents
 * directory, so both succeed: the plugin offers its restored Send again, and later Sends are
 * handed over. Gives the call that ends the fault.
 */
function blockRestartReads(ctx: RowContext, session: Session): () => void {
  const project = join(session.config, "projects", "served-rows-unreadable");
  const path = join(project, session.id, "subagents");
  mkdirSync(dirname(path), { recursive: true });
  writeFileSync(path, "not a directory\n");
  return faultEnds(ctx, session, project, path);
}

function faultEnds(ctx: RowContext, session: Session, project: string, path: string): () => void {
  ctx.record.emit({ kind: "transcript-reads-blocked", session: session.id, path });
  let open = true;
  return () => {
    if (!open) return;
    open = false;
    rmSync(project, { recursive: true, force: true });
    ctx.record.emit({ kind: "transcript-reads-unblocked", session: session.id, path });
  };
}

/** The bridge's answer to a Stop, from its own line: when the driver read it, the outcome, the
 *  bridge's time from the stop line to that answer, and what it withdrew. */
interface BridgeAnswer {
  at: number;
  outcome: string;
  ms: number;
  withdrew: string;
}

function bridgeAnswer(session: Session, since: number): BridgeAnswer | undefined {
  const found = session.lines(/stop \S+ of turn \S+: \S+ in \d+ ms, withdrew /, since)[0];
  const matched = found?.line.match(/: (\S+) in (\d+) ms, withdrew (.*)$/);
  return found && matched
    ? {
        at: found.at,
        outcome: matched[1] as string,
        ms: Number(matched[2]),
        withdrew: matched[3] as string,
      }
    : undefined;
}

/** A press of the live view's Stop (LiveView.stop): when, and Dispatch's answer. */
interface StopPress {
  pressedAt: number;
  answeredAt: number;
  status: number;
  body: unknown;
}

/** A Stop pressed on a stopped Claude Code: Dispatch's answer, the bridge's answer line, and what
 *  the view says of the press. */
interface FrozenStop {
  stop: StopPress;
  answer: BridgeAnswer | undefined;
  outcome: string | null;
}

/** A withdrawal reply a claude-envoy server posted through the session's Dispatch proxy. */
interface WithdrawalPost {
  caller: Caller;
  outcome: DispatchExchange["outcome"];
  status?: number;
  released?: Release;
}

/** What Dispatch, the live row and the card hold of the person's Send `id` now. */
interface Shown {
  attempt: Delivery | undefined;
  row: RowState | undefined;
  card: ShownSend | undefined;
}

async function shownOf(
  ctx: RowContext,
  session: Session,
  view: LiveView,
  id: string
): Promise<Shown> {
  const attempt = await ctx.dispatch.latest(id);
  const row = await view.rowOf(id);
  let card: ShownSend | undefined;
  const surface = await openCard(ctx, session, id).catch(() => undefined);
  if (surface) {
    card = await waitFor("the Send's card", () => surface.read(), 30_000, 500).catch(
      () => undefined
    );
    await surface.shot(`card-${id.slice(0, 8)}`).catch(() => undefined);
    await surface.page.close().catch(() => undefined);
  }
  return { attempt, row, card };
}

const retry = (controls: string[] | undefined): boolean =>
  (controls ?? []).some((control) => /retry/i.test(control));

/** The card and the live row show Dispatch's late withdrawal of the Send once, never Delivered. */
function showsLateWithdrawal(shown: Shown): boolean {
  const error = shown.attempt?.error ?? "";
  const failed = `Failed: ${error}`;
  return (
    shown.attempt?.state === "failed" &&
    LATE_WITHDRAWAL.test(error) &&
    (shown.row?.notices ?? []).filter((notice) => notice.includes(failed)).length === 1 &&
    (shown.card?.text ?? "").split(failed).length === 2 &&
    !(shown.row?.text ?? "").includes("Delivered")
  );
}

/** Dispatch holds the Send withdrawn and not failed, the card reads the Stop's withdrawal once and
 *  the live row "Not run". */
function showsStopWithdrawal(shown: Shown): boolean {
  const row = shown.row;
  return (
    shown.attempt?.withdrawn_at != null &&
    shown.attempt.state !== "failed" &&
    (shown.card?.text ?? "").split(WITHDRAWN_CARD).length === 2 &&
    row !== undefined &&
    (row.text.includes(NOT_RUN) || row.notices.some((notice) => notice.includes(NOT_RUN)))
  );
}

/** The card shows the written receipt, and neither surface reads the cannot-be-told text or a
 *  held line. The live row of a Send whose turn ran is drawn from that turn's frame, which carries
 *  no notice of the write (AgentRuntimeThread.tsx, STREAMED_ROW_OUTCOMES). */
function showsWritten(shown: Shown): boolean {
  const row = shown.row?.text ?? "";
  const card = shown.card?.text ?? "";
  return (
    shown.attempt?.write_receipt === "written" &&
    shown.row !== undefined &&
    !row.includes(NOT_YET_KNOWN) &&
    !row.includes("Held:") &&
    card.includes(DELIVERED) &&
    !card.includes(NOT_YET_KNOWN) &&
    !card.includes("Held:")
  );
}

/** The card and the live row keep the undecided input's held line, with no Retry. */
function showsUndecided(shown: Shown): boolean {
  return (
    shown.attempt?.held_reason === "undecided_input" &&
    shown.attempt.state !== "failed" &&
    shown.attempt.withdrawn_at == null &&
    (shown.row?.notices ?? []).some((notice) => notice.includes(UNDECIDED_LINE)) &&
    (shown.card?.text ?? "").includes(UNDECIDED_LINE) &&
    !retry(shown.row?.controls) &&
    !retry(shown.card?.controls)
  );
}

/** Waits until Dispatch fails the Send `id` with the late withdrawal's words, and gives when. */
function lateWithdrawn(ctx: RowContext, id: string, capMs = 120_000): Promise<number | undefined> {
  return waitFor(
    "Dispatch to fail the Send with the late withdrawal's words",
    async () => {
      const attempt = await ctx.dispatch.latest(id);
      return attempt?.state === "failed" && LATE_WITHDRAWAL.test(attempt.error ?? "")
        ? Date.now()
        : undefined;
    },
    capMs,
    500
  ).catch(() => undefined);
}

/** Waits until Dispatch holds the Send `id` withdrawn and not failed, and gives when. */
function stopWithdrawn(ctx: RowContext, id: string, capMs = 30_000): Promise<number | undefined> {
  return waitFor(
    "Dispatch to hold the Send withdrawn",
    async () => {
      const attempt = await ctx.dispatch.latest(id);
      return attempt?.withdrawn_at != null && attempt.state !== "failed" ? Date.now() : undefined;
    },
    capMs,
    500
  ).catch(() => undefined);
}

/** Waits until Dispatch holds the Send `id` written, and gives when. */
function written(ctx: RowContext, id: string, capMs = 180_000): Promise<number | undefined> {
  return waitFor(
    "Dispatch to hold the Send written",
    async () =>
      (await ctx.dispatch.latest(id))?.write_receipt === "written" ? Date.now() : undefined,
    capMs,
    500
  ).catch(() => undefined);
}

/** Waits until Dispatch stores the Send's cannot-be-told reply (reason transcript_unread). */
function untold(ctx: RowContext, id: string, capMs: number): Promise<number | undefined> {
  return waitFor(
    "Dispatch to store the Send's cannot-be-told reply",
    async () =>
      (await ctx.dispatch.latest(id))?.reply_reason === "transcript_unread"
        ? Date.now()
        : undefined,
    capMs,
    500
  ).catch(() => undefined);
}

/** The withdrawal replies the session's claude-envoy servers posted for the Send `id`: each reply
 *  post through the Dispatch proxy whose body holds the late withdrawal's words. */
function withdrawalPosts(session: Session, id: string): WithdrawalPost[] {
  return proxyOf(session)
    .exchanges.filter(
      (exchange) =>
        exchange.method === "POST" &&
        exchange.path === `/api/v1/messages/${id}/reply` &&
        (exchange.body ?? "").includes("the Legion bridge withdrew it")
    )
    .map((exchange) => ({
      caller: exchange.caller,
      outcome: exchange.outcome,
      status: exchange.status,
      released: exchange.released,
    }));
}

/** A written receipt posted for a Send that Dispatch took: when, and by which process. */
interface WrittenPost {
  at: number;
  caller: Caller;
  status?: number;
}

/** Whether a write-receipts post's body is a taken receipt (`taken`), which the plugin posts for a
 *  take its host answered before the Send's written receipt replaces it. */
function takenReceipt(body: string | undefined): boolean {
  try {
    return field(JSON.parse(body ?? "{}"), "taken") !== undefined;
  } catch {
    return false;
  }
}

/** The written receipts posted for the Send `id` that Dispatch took. */
function writtenPosts(session: Session, id: string): WrittenPost[] {
  return proxyOf(session)
    .exchanges.filter(
      (exchange) =>
        exchange.method === "POST" &&
        new RegExp(`^/api/v2/messages/${id}/deliveries/\\d+/write-receipts$`).test(exchange.path) &&
        (exchange.status ?? 0) >= 200 &&
        (exchange.status ?? 0) < 300 &&
        !takenReceipt(exchange.body)
    )
    .map((exchange) => ({ at: exchange.at, caller: exchange.caller, status: exchange.status }));
}

/** The index in the transcript of the first user row whose text holds `token`, or -1. */
function rowIndex(session: Session, token: string): number {
  return session
    .transcript()
    .findIndex((row) => row.type === "user" && !row.isMeta && JSON.stringify(row).includes(token));
}

/** The bridge's lines of the restart's decision of `frame`'s attempt, read at or after `since`. */
function restartLines(session: Session, frame: Frame, since: number): string[] {
  return session
    .lines(new RegExp(`the restart [a-z ]*attempt ${uuidOf(frame)}`), since)
    .map((line) => line.line);
}

// ---- S5g: a Stop, a crash, and the transcript restored without the stopped turn's rows ---------

/**
 * The set-up S5g's variants share up to the press: an anchored session, the transcript cut back
 * to now (H6), and the frame handed over to a stopped Claude Code (SIGSTOP of its own pid), where
 * every read of the transcript the bridge makes fails from before Claude Code starts the frame. So
 * no read takes it from its row once its model request comes (seekRow), and only its echo, which
 * Claude Code writes after a model answer or a stop's abort, takes it. Claude Code is then let go,
 * and the stand-in holds the frame's model answer.
 */
async function stoppedTurnAhead(
  ctx: RowContext,
  kind: "send" | "agent",
  name: string,
  plan: Plan,
  options: Omit<SessionOptions, "pin"> = {}
): Promise<{
  session: Session;
  view: LiveView;
  cut: TranscriptCut;
  frame: Frame;
  unblock: () => void;
}> {
  const { session, view } = await ctx.anchored(options);
  await sleep(3000);
  const cut = cutTranscript(ctx, session);
  const claude = session.freeze();
  let unblock: () => void = () => {};
  try {
    const frame =
      kind === "send"
        ? await personSend(ctx, session, view, name, `S5g row ${name}`, plan)
        : await agentFrame(ctx, session, name, `S5g row ${name}, another agent's message`, plan);
    unblock = blockReads(ctx, session);
    session.thaw(claude);
    return { session, view, cut, frame, unblock };
  } catch (error) {
    session.thaw(claude);
    unblock();
    throw error;
  }
}

/** The capture's model responses after `frame`'s handover, of the capture its handover names. */
function responsesAfter(session: Session, frame: Frame): Rec[] {
  return session
    .journalFile()
    .filter(
      (record) =>
        record.kind === "response" &&
        record.capture_id === frame.handover.capture_id &&
        Number(record.seq) > Number(frame.handover.seq) &&
        record.auxiliary !== true
    );
}

/**
 * S5g's taken variant, for a person's Send and for
 * an agent's message: a Stop before the model answers, so the frame is taken from its echo while
 * the Stop is pending and the capture records no response; then a crash, the transcript restored
 * without the stopped turn's rows, and a restart. The start writes the frame's exact row and then
 * the turn's "[Request interrupted by user]" row before Claude Code starts, the restart takes the
 * frame on them, and nothing is replayed: the transcript holds one own row of the frame, followed
 * by that interrupt row. The row records what the resumed session's next model request, the live
 * view, a reload, Dispatch's transcript read and the card show.
 */
async function takenRepairPart(ctx: RowContext, kind: "send" | "agent", facts: Rec): Promise<void> {
  const part = kind === "send" ? "a person's Send" : "an agent's message";
  const name = kind === "send" ? "F" : "A";
  const { session, view, cut, frame, unblock } = await stoppedTurnAhead(ctx, kind, name, {
    kind: "hold",
  });
  let restartedAt: number;
  try {
    await waitFor(
      `the stand-in to hold ${name}'s answer`,
      () => ctx.provider.holding(frame.token),
      90_000
    );
    await view.until("the view to offer Stop", () => view.stopOffered(), 30_000);
    const stop = await view.stop();
    const take = await waitFor(
      `${name}'s take`,
      () =>
        session
          .journalFile()
          .find((record) => record.kind === "take" && record.uuid === frame.handover.uuid),
      30_000,
      100
    ).catch(() => undefined);
    const answer = await waitFor(
      "the bridge's answer to the Stop",
      () => bridgeAnswer(session, stop.pressedAt),
      30_000,
      100
    ).catch(() => undefined);
    const recoveryRow = await waitFor(
      `the recovery_row record of ${name} in the journal's file and the store's row`,
      () =>
        durable(
          session,
          (record) => record.kind === "recovery_row" && record.uuid === frame.handover.uuid
        ),
      30_000,
      200
    ).catch(() => undefined);
    Object.assign(facts, {
      frame,
      cutLeaf: cut.leaf,
      stop,
      answer,
      take,
      recoveryRow,
      responses: responsesAfter(session, frame),
      noStoppedTurn: session
        .lines(/no start can write the stopped turn of attempt/)
        .map((l) => l.line),
    });
    check(
      take?.evidence === "echo" &&
        responsesAfter(session, frame).length === 0 &&
        recoveryRow !== undefined,
      `${part}: the Stop came before the model answered: ${name} is taken from its echo while the Stop is pending, its recovery_row record is durable, and the capture records no response after its handoff`,
      { take, recoveryRow, responses: facts.responses, noStoppedTurn: facts.noStoppedTurn }
    );
    restartedAt = await crashAndStart(session, () => {
      cut.restore();
      unblock();
    });
  } finally {
    unblock();
    ctx.provider.release(frame.token);
  }
  const decided = await waitFor(
    `the restart's decision of ${name}`,
    () => restartLines(session, frame, restartedAt)[0],
    90_000,
    200
  ).catch(() => undefined);
  const repairLines = session
    .lines(
      /the start writes (no )?the stopped turn|the stopped turn of attempt \S+ is repaired/,
      restartedAt
    )
    .map((line) => line.line);
  const n = token("N");
  const histories = await view.historyReads();
  await view.reload();
  await view.send(`S5g row N, after the restart: reply with ${n}.`);
  await ctx.answeredAndDrawn(view, n).catch(() => undefined);
  await sleep(10_000);
  const liveRows = await view.rows(frame.token);
  await view.shot(`taken-repair-${kind}`);
  await view.reload();
  await view
    .until("the reloaded page to draw N", () => view.drawn(n), 30_000)
    .catch(() => undefined);
  const reloadedRows = await view.rows(frame.token);
  await histories.stop();
  const rows = session.transcript();
  const frameRows = rows.filter((row) => row.uuid === rowOf(frame));
  const frameRow = frameRows[0];
  const interruptRow = rows.find(
    (row) => row.parentUuid === rowOf(frame) && field(row.legion, "row") === "interrupt"
  );
  const nRow = rows.find(
    (row) => row.type === "user" && !row.isMeta && JSON.stringify(row).includes(n)
  );
  const chain: string[] = [];
  for (let at = nRow?.parentUuid; typeof at === "string" && chain.length < 200; ) {
    chain.push(at);
    at = rows.find((row) => row.uuid === at)?.parentUuid;
  }
  const nRequest = ctx.provider.carrying(n).find((request) => !request.toolResult);
  const card = kind === "send" ? (await shownOf(ctx, session, view, frame.id)).card : undefined;
  Object.assign(facts, {
    restartedAt,
    decided,
    repairLines,
    frameRows: frameRows.map((row) => ({
      uuid: row.uuid,
      parentUuid: row.parentUuid,
      legion: row.legion,
    })),
    interruptRow: interruptRow && {
      uuid: interruptRow.uuid,
      parentUuid: interruptRow.parentUuid,
      legion: interruptRow.legion,
    },
    handoversAfter: handoversSince(session, frame, restartedAt).length,
    requests: ctx.provider.carrying(frame.token).length,
    ownRows: session.userRows(frame.token).length,
    nativeResume: { request: nRequest?.seq, frameInContext: nRequest?.context[frame.token] ?? 0 },
    live: liveRows,
    reloaded: reloadedRows,
    history: {
      reads: histories.bodies.length,
      failures: histories.failures,
      holds: histories.bodies.some((body) => body.includes(frame.token)),
    },
    card,
  });
  check(
    decided?.includes("the restored transcript holds the stopped turn the start wrote of it") ===
      true && repairLines.some((line) => line.includes("is repaired")),
    `${part}: the start writes ${name}'s stopped turn, and the restart takes ${name} on it`,
    { decided, repairLines }
  );
  check(
    frameRows.length === 1 &&
      field(frameRow?.legion, "repair") === "stopped_turn" &&
      interruptRow !== undefined &&
      JSON.stringify(interruptRow.message).includes(INTERRUPTED) &&
      field(interruptRow.legion, "repair") === "stopped_turn",
    `${part}: the transcript holds one own row of ${name}, followed by the turn's "[Request interrupted by user]" row, both labelled as Legion's`,
    { frameRows: facts.frameRows, interruptRow: facts.interruptRow }
  );
  check(
    interruptRow !== undefined && chain.includes(String(interruptRow.uuid)),
    `${part}: the rows are written before the resume: the resumed session's next row descends from the interrupt row`,
    { chain: chain.slice(0, 10), interruptRow: facts.interruptRow }
  );
  check(
    facts.handoversAfter === 0 && facts.requests === 1 && facts.ownRows === 1,
    `${part}: nothing is replayed: no handover of ${name} after the restart, one model request and one own row of it`,
    { handoversAfter: facts.handoversAfter, requests: facts.requests, ownRows: facts.ownRows }
  );
}

export async function stopTakenRepair(ctx: RowContext): Promise<void> {
  await parts(ctx, [
    ["send", (facts) => takenRepairPart(ctx, "send", facts)],
    ["agent", (facts) => takenRepairPart(ctx, "agent", facts)],
  ]);
}

/**
 * S5g's tool variant, its no-replay assertion: the stopped turn received a model response with a
 * tool_use before the Stop, so its take is outside the stopped-turn repair. After the crash, the
 * restored transcript and the restart, F is taken and not handed over again: its tool runs once
 * and one model request carries it. The bridge's repair of the rows it observed may put F's rows
 * back before that decision, so the row records which take the restart names. Its R2 part, the
 * Send in the resumed agent's context, is not checked: the row records the card's words for it.
 */
export async function stopTakenTool(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  await sleep(3000);
  const cut = cutTranscript(ctx, session);
  const f = token("F");
  const marker = join(ctx.dir, `tool-runs-${f}`);
  ctx.provider.plan(f, { kind: "tool", command: `echo ran >> ${marker}; sleep 120 # ${f}` });
  const sent = await view.send(`S5g tool row F, whose turn runs a tool: reply with ${f}.`);
  const frame: Frame = {
    name: "F",
    token: f,
    id: sent.id,
    message: sent.id,
    handover: await waitFor(
      "F's handover record",
      () => handoversOf(session, sent.id)[0],
      60_000,
      50
    ),
  };
  await waitFor("F's tool to run", () => existsSync(marker), 90_000, 100);
  const toolUse = responsesAfter(session, frame).find((record) => record.tool_use === true);
  await view.until("the view to offer Stop", () => view.stopOffered(), 30_000);
  const stop = await view.stop();
  const answer = await waitFor(
    "the bridge's answer to the Stop",
    () => bridgeAnswer(session, stop.pressedAt),
    30_000,
    100
  ).catch(() => undefined);
  const take = await waitFor(
    "F's take in the journal's file and the store's row",
    () =>
      durable(session, (record) => record.kind === "take" && record.uuid === frame.handover.uuid),
    30_000,
    200
  ).catch(() => undefined);
  const restartedAt = await crashAndStart(session, () => cut.restore());
  const decided = await waitFor(
    "the restart's decision of F",
    () => restartLines(session, frame, restartedAt)[0],
    90_000,
    200
  ).catch(() => undefined);
  await view.reload();
  await sleep(30_000);
  const runs = existsSync(marker) ? Bun.file(marker).size : 0;
  const shown = await shownOf(ctx, session, view, sent.id);
  await view.shot("taken-tool");
  Object.assign(ctx.facts, {
    frame,
    toolUse,
    stop,
    answer,
    take,
    restartedAt,
    decided,
    handoversAfter: handoversSince(session, frame, restartedAt).length,
    toolRuns: runs / "ran\n".length,
    requests: ctx.provider.carrying(f).filter((request) => !request.toolResult).length,
    shown,
  });
  check(
    toolUse !== undefined && take !== undefined,
    "the stopped turn received a model response with a tool_use before the Stop, and F's take is durable",
    { toolUse, take }
  );
  check(
    decided?.includes(`the restart takes attempt ${uuidOf(frame)}`) === true &&
      ctx.facts.handoversAfter === 0 &&
      ctx.facts.toolRuns === 1 &&
      ctx.facts.requests === 1,
    "F is taken and not replayed: no handover after the restart, its tool runs once, one model request carries it",
    {
      decided,
      handoversAfter: ctx.facts.handoversAfter,
      toolRuns: ctx.facts.toolRuns,
      requests: ctx.facts.requests,
    }
  );
}

/**
 * S5g's fault variant: the crash comes before
 * the Stop's records are durable, once with the journal not writable (each sync of the journal
 * fails, on the seam bridge) and once with the store stalled past the Stop's 1 s wait. The Stop
 * answers stopped within its bound with its records pending, and after the restart, with the
 * transcript restored without the stopped turn's rows, the stopped frame is replayed once at most,
 * with one own row where it is.
 */
async function faultPart(ctx: RowContext, fault: "journal" | "store", facts: Rec): Promise<void> {
  const part = fault === "journal" ? "the journal not writable" : "the store stalled";
  const { session, view } = await ctx.anchored(
    fault === "journal"
      ? { seam: { name: "journal: each sync of the journal fails from the press to the crash" } }
      : {}
  );
  await sleep(3000);
  const cut = cutTranscript(ctx, session);
  const frame = await personSend(ctx, session, view, "F", `S5g fault row F (${part})`, {
    kind: "hold",
  });
  let restartedAt: number;
  try {
    await waitFor(
      "the stand-in to hold F's answer",
      () => ctx.provider.holding(frame.token),
      90_000
    );
    await view.until("the view to offer Stop", () => view.stopOffered(), 30_000);
    if (fault === "journal") await session.seamMode("journal", "fail");
    else ctx.store.set("stall");
    const stop = await view.stop();
    const pending = session.lines(
      /stop \S+ presses with the records of its turn pending/,
      stop.pressedAt
    )[0];
    const intentDurable = (await session.journalStore()).some(
      (record) => record.kind === "stop_target" && record.message === frame.id
    );
    Object.assign(facts, {
      frame,
      stop,
      pending: pending?.line,
      intentInStoreAtCrash: intentDurable,
    });
    check(
      pending !== undefined && !intentDurable,
      `${part}: the Stop presses with its records pending, and they are not durable at the crash`,
      { pending: pending?.line, intentDurable }
    );
    check(
      stop.status === 200 &&
        field(stop.body, "outcome") === "stopped" &&
        stop.answeredAt - stop.pressedAt <= 4_000,
      `${part}: the Stop answers stopped within its bound with its records pending`,
      stop
    );
    restartedAt = await crashAndStart(session, async () => {
      cut.restore();
      if (fault === "journal") await session.seamMode("journal", "pass");
      else ctx.store.set("pass");
    });
  } finally {
    if (fault === "store") ctx.store.set("pass");
    ctx.provider.release(frame.token);
  }
  const decided = await waitFor(
    "the restart's decision of F",
    () => restartLines(session, frame, restartedAt)[0],
    90_000,
    200
  ).catch(() => undefined);
  await sleep(10_000);
  const replays = handoversSince(session, frame, restartedAt).length;
  if (replays > 0)
    await waitFor(
      "F's replayed turn to write its row",
      () => session.userRows(frame.token).length > 0,
      90_000,
      200
    ).catch(() => undefined);
  await sleep(5_000);
  Object.assign(facts, {
    restartedAt,
    decided,
    replays,
    ownRows: session.userRows(frame.token).length,
    requests: ctx.provider.carrying(frame.token).filter((request) => !request.toolResult).length,
  });
  check(
    replays <= 1 && (replays === 0 || facts.ownRows === 1),
    `${part}: after the restart F is replayed once at most, with one own row where it is`,
    { decided, replays, ownRows: facts.ownRows, requests: facts.requests }
  );
}

export async function stopFault(ctx: RowContext): Promise<void> {
  await parts(ctx, [
    ["journal", (facts) => faultPart(ctx, "journal", facts)],
    ["store", (facts) => faultPart(ctx, "store", facts)],
  ]);
}

/**
 * The press of a Stop on a stopped Claude Code (SIGSTOP of its own pid) and a crash before the
 * Stop's bound, once the records of its turn, its target record of the frame among them, are
 * durable in the journal's file and the store's row. That record is the frame's by its attempt,
 * not by the message it names: the message is the Stop's intent to withdraw a Send, by which the
 * restart withdraws it (stopIntent), so a record that names none must reach the restart's
 * decision, which each part judges after the crash.
 */
async function crashBeforeBound(
  session: Session,
  view: LiveView,
  frame: Frame,
  facts: Rec
): Promise<{ pressedAt: number; held: boolean }> {
  await view.until("the view to offer Stop", () => view.stopOffered(), 30_000);
  void view.stop().catch(() => undefined);
  const pressedAt = Date.now();
  const recordedAt = await waitFor(
    "the Stop's records of its turn durable",
    () => session.lines(/stop \S+ holds the records of its turn durable/, pressedAt)[0]?.at,
    3_000,
    20
  ).catch(() => undefined);
  const target = await waitFor(
    `the Stop's target record of ${frame.name} in the journal's file and the store's row`,
    () =>
      durable(
        session,
        (record) => record.kind === "stop_target" && record.uuid === frame.handover.uuid
      ),
    1_500,
    50
  ).catch(() => undefined);
  const answered = bridgeAnswer(session, pressedAt);
  const take = session
    .journalFile()
    .find((record) => record.kind === "take" && record.uuid === frame.handover.uuid);
  Object.assign(facts, {
    pressedAt,
    recordedAt,
    target,
    answeredBeforeCrash: answered,
    takeBeforeCrash: take,
    crashAt: Date.now(),
  });
  const held =
    recordedAt !== undefined &&
    target !== undefined &&
    answered === undefined &&
    take === undefined &&
    Date.now() - pressedAt <= 3_500;
  return { pressedAt, held };
}

/**
 * S5g-started: Claude Code starts F, its model answer held, and is stopped (SIGSTOP) before the
 * press, so the crash comes after the interrupt is sent and before any echo of F: no take is
 * recorded, and no capture response follows F's handoff. With the transcript restored without the
 * turn's rows, recovery withdraws the started Send late and unnamed: its card reads "Failed: Claude
 * Code did not run this message: the Legion bridge withdrew it (…). Send it again to run it.", and
 * it is not handed over.
 */
async function startedPart(ctx: RowContext, facts: Rec): Promise<void> {
  const { session, view, cut, frame, unblock } = await stoppedTurnAhead(ctx, "send", "F", {
    kind: "hold",
  });
  let claude: OwnedProcess | undefined;
  let restartedAt: number;
  try {
    await waitFor(
      "the stand-in to hold F's answer",
      () => ctx.provider.holding(frame.token),
      90_000
    );
    claude = session.freeze();
    const { held } = await crashBeforeBound(session, view, frame, facts);
    check(
      held,
      "the crash comes before the Stop's bound, once the Stop's record for F's attempt is durable, with no take of F and no answer of the bridge",
      facts
    );
    claude = undefined;
    restartedAt = await crashAndStart(session, () => {
      cut.restore();
      unblock();
    });
  } finally {
    if (claude) session.thaw(claude);
    unblock();
    ctx.provider.release(frame.token);
  }
  await judgeLateWithdrawal(ctx, session, view, frame, restartedAt, "S5g-started", facts);
}

/** After the restart at `restartedAt`, the Send `frame` is withdrawn late and unnamed: the
 *  journal holds the bridge's withdrawal, its card and row read the late withdrawal's words once,
 *  and it is not handed over and never runs. */
async function judgeLateWithdrawal(
  ctx: RowContext,
  session: Session,
  view: LiveView,
  frame: Frame,
  restartedAt: number,
  part: string,
  facts: Rec
): Promise<void> {
  const decided = await waitFor(
    "the restart's decision of F",
    () => restartLines(session, frame, restartedAt)[0],
    90_000,
    200
  ).catch(() => undefined);
  const withdrawnAt = await lateWithdrawn(ctx, String(frame.message));
  await view.reload();
  await sleep(5_000);
  const shown = await shownOf(ctx, session, view, String(frame.message));
  await view.shot(`late-withdrawal-${part}`);
  const withdrawal = session
    .journalFile()
    .find(
      (record) =>
        record.kind === "withdrawn" &&
        record.message === frame.message &&
        record.provisional !== true
    );
  Object.assign(facts, {
    restartedAt,
    decided,
    withdrawnAt,
    withdrawal,
    shown,
    handoversAfter: handoversSince(session, frame, restartedAt).length,
    ownRows: session.userRows(frame.token).length,
  });
  check(
    decided?.includes("which a stop targeted") === true && withdrawal !== undefined,
    `${part}: recovery withdraws the Send late, with the Stop's words`,
    { decided, withdrawal }
  );
  check(
    showsLateWithdrawal(shown),
    `${part}: the Send's card and row read "Failed: Claude Code did not run this message: the Legion bridge withdrew it (…). Send it again to run it." once, never Delivered`,
    shown
  );
  check(
    facts.handoversAfter === 0 && facts.ownRows === 0,
    `${part}: the Send is not handed over after the restart and never runs`,
    { handoversAfter: facts.handoversAfter, ownRows: facts.ownRows }
  );
}

/**
 * S5g-started's no-take companion and its two variants: Claude Code is stopped (SIGSTOP) before the
 * handoff, so no take is recorded and the transcript lacks the frame; a Stop, and a crash before
 * its bound. A person's Send is withdrawn late and unnamed. With the capture not started, from
 * managed settings that set ANTHROPIC_BASE_URL, it is not withdrawn: it stays undecided and owned,
 * its card shows the undecided input's held line with no Retry, and it is not handed over. An
 * agent's message is never withdrawn and reaches the session once, by replay under C1.
 */
async function companionPart(
  ctx: RowContext,
  variant: "send" | "capture-off" | "agent",
  facts: Rec
): Promise<void> {
  const { session, view } = await ctx.anchored(
    variant === "capture-off" ? { capture: "managed" } : {}
  );
  const claude = session.freeze();
  let frozen: OwnedProcess | undefined = claude;
  let restartedAt: number;
  let frame: Frame;
  try {
    frame =
      variant === "agent"
        ? await agentFrame(ctx, session, "A", "S5g companion A, another agent's message")
        : await personSend(ctx, session, view, "F", `S5g companion F (${variant})`);
    const { held } = await crashBeforeBound(session, view, frame, facts);
    check(
      held,
      `${variant}: the crash comes before the Stop's bound, once its records of the stopped Claude Code's frame are durable, with no take of it and no answer of the bridge`,
      facts
    );
    frozen = undefined;
    restartedAt = await crashAndStart(session);
  } finally {
    if (frozen) session.thaw(frozen);
  }
  if (variant === "send") {
    await judgeLateWithdrawal(
      ctx,
      session,
      view,
      frame,
      restartedAt,
      "the no-take companion",
      facts
    );
    return;
  }
  const decided = await waitFor(
    "the restart's decision of the frame",
    () => restartLines(session, frame, restartedAt)[0],
    90_000,
    200
  ).catch(() => undefined);
  if (variant === "agent") {
    await waitFor(
      "A to reach the session",
      () => session.userRows(frame.token).length > 0,
      120_000,
      500
    ).catch(() => undefined);
    await sleep(10_000);
    const withdrawn = session
      .journalFile()
      .filter((record) => record.kind === "withdrawn" && record.id === frame.id);
    Object.assign(facts, {
      restartedAt,
      decided,
      withdrawn,
      replays: handoversSince(session, frame, restartedAt).length,
      ownRows: session.userRows(frame.token).length,
      requests: ctx.provider.carrying(frame.token).filter((request) => !request.toolResult).length,
    });
    check(
      withdrawn.length === 0 && decided?.includes("over once more") === true,
      "the agent-message variant: A is never withdrawn, and the restart replays it under C1",
      { decided, withdrawn }
    );
    check(
      facts.replays === 1 && facts.ownRows === 1 && facts.requests === 1,
      "the agent-message variant: A reaches the session once",
      { replays: facts.replays, ownRows: facts.ownRows, requests: facts.requests }
    );
    return;
  }
  await view.reload();
  await sleep(45_000);
  const shown = await shownOf(ctx, session, view, String(frame.message));
  await view.shot("companion-capture-off");
  const withdrawn = session
    .journalFile()
    .filter((record) => record.kind === "withdrawn" && record.message === frame.message);
  Object.assign(facts, {
    restartedAt,
    decided,
    shown,
    withdrawn,
    handoversAfter: handoversSince(session, frame, restartedAt).length,
    ownRows: session.userRows(frame.token).length,
  });
  check(
    decided?.includes("without the capture's witness") === true && withdrawn.length === 0,
    "the capture-off variant: F is not withdrawn, since its absence proves nothing without the capture's witness",
    { decided, withdrawn }
  );
  check(
    showsUndecided(shown) && facts.handoversAfter === 0 && facts.ownRows === 0,
    "the capture-off variant: F stays undecided and owned, its card shows the undecided input's held line with no Retry, and it is not handed over",
    { shown, handoversAfter: facts.handoversAfter, ownRows: facts.ownRows }
  );
}

export async function stopStartedCrash(ctx: RowContext): Promise<void> {
  await parts(ctx, [
    ["started", (facts) => startedPart(ctx, facts)],
    ["companion", (facts) => companionPart(ctx, "send", facts)],
    ["capture-off", (facts) => companionPart(ctx, "capture-off", facts)],
    ["agent-message", (facts) => companionPart(ctx, "agent", facts)],
  ]);
}

// ---- S6-agent: Claude Code frozen past the Stop's bound, then a restart ---------------------------

/** A Stop pressed on a stopped Claude Code (SIGSTOP of its own pid), which gets no result by its
 *  4 s bound: Dispatch's answer, the bridge's answer line and the view's words. */
async function frozenStop(session: Session, view: LiveView, name: string): Promise<FrozenStop> {
  await view.until("the view to offer Stop", () => view.stopOffered(), 30_000);
  const stop = await view.stop();
  const answer = await waitFor(
    "the bridge's answer to the Stop",
    () => bridgeAnswer(session, stop.pressedAt),
    30_000,
    100
  ).catch(() => undefined);
  await sleep(2_000);
  const outcome = await view.stopOutcome();
  await view.shot(name);
  return { stop, answer, outcome };
}

function checkNotTaken(part: string, frozen: FrozenStop): void {
  check(
    frozen.answer?.outcome === "not_taken" &&
      frozen.answer.withdrew === "[]" &&
      frozen.answer.ms >= 3_500 &&
      frozen.answer.ms <= 4_500 &&
      frozen.stop.status === 200 &&
      field(frozen.stop.body, "outcome") === "cannot_stop" &&
      !(frozen.outcome ?? "").includes("The turn stopped."),
    `${part}: the Stop gets no result by its bound: the bridge answers not_taken at 4 s naming nothing, Dispatch says it could not stop, and the view never shows "The turn stopped."`,
    frozen
  );
}

/**
 * One frame handed over to a stopped Claude Code, a Stop answered not_taken at its bound, and
 * a restart, which the row drives once the Stop's released record of the frame is
 * durable: with the transcript readable, or with every read of it failing (`failedRead`).
 */
async function frozenThenRestart(
  ctx: RowContext,
  session: Session,
  view: LiveView,
  frame: Frame,
  facts: Rec,
  part: string,
  failedRead: boolean
): Promise<{ restartedAt: number; unblock: () => void }> {
  const frozen = await frozenStop(session, view, `frozen-${part}`);
  const released = await waitFor(
    `the Stop's released record of ${frame.name} in the journal's file and the store's row`,
    () =>
      durable(
        session,
        (record) => record.kind === "released" && record.uuid === frame.handover.uuid
      ),
    15_000,
    200
  ).catch(() => undefined);
  const cancel = session.lines(
    new RegExp(`stop \\S+ cancels ${uuidOf(frame)}`),
    frozen.stop.pressedAt
  )[0]?.line;
  Object.assign(facts, { frame, frozen, released, cancel });
  checkNotTaken(part, frozen);
  check(
    released !== undefined,
    `${part}: the not_taken answer drops what the Stop took: its released record of ${frame.name} is durable`,
    {
      released,
    }
  );
  let unblock: () => void = () => {};
  const restartedAt = await crashAndStart(session, () => {
    if (failedRead) unblock = blockReads(ctx, session);
  });
  return { restartedAt, unblock };
}

/** S6-agent's agent message or notice: never withdrawn, decided by its own evidence, and it
 *  reaches the session once. */
async function frozenAgentPart(
  ctx: RowContext,
  kind: "agent" | "notice",
  facts: Rec
): Promise<void> {
  const part = kind === "agent" ? "an agent's message" : "a notice";
  const { session, view } = await ctx.anchored(kind === "notice" ? { promptHook: true } : {});
  let frozen: OwnedProcess | undefined;
  try {
    let frame: Frame;
    // The transcript's user rows of the frame: the agent's message by its token, the notice by its
    // words and the event of the message it gives up.
    let rows: () => number;
    if (kind === "agent") {
      frozen = session.freeze();
      const agent = await agentFrame(ctx, session, "A", "S6-agent row A, another agent's message");
      frame = agent;
      rows = () => session.userRows(agent.token).length;
    } else {
      const notice = await relayNotice(ctx, session);
      const event = notice.message.eventId;
      await waitFor(
        "the bridge to answer the message's third refused offer not taken",
        () => session.lines(new RegExp(`Envoy delivery ${event} is not taken`)).length >= 3,
        180_000,
        20
      );
      frozen = session.freeze();
      const frozenAt = Date.now();
      const handover = await waitFor(
        "the relay's notice's handover",
        () => notice.handovers()[0],
        90_000,
        100
      );
      frame = { name: "the notice", token: notice.words, id: String(handover.id), handover };
      rows = () =>
        session.userRows(notice.words).filter((row) => {
          const text = JSON.stringify(row);
          return text.includes("message not shown") && text.includes(event);
        }).length;
      Object.assign(facts, { event, refusals: notice.refusals(), frozenAt });
      check(
        Date.parse(String(handover.at)) >= frozenAt - 1_000 &&
          !session
            .journalFile()
            .some((record) => record.kind === "take" && record.uuid === handover.uuid),
        "the relay's notice is handed over to the stopped Claude Code, which takes nothing of it",
        { frozenAt, handover }
      );
    }
    const { restartedAt } = await frozenThenRestart(ctx, session, view, frame, facts, part, false);
    frozen = undefined;
    const decided = await waitFor(
      "the restart's decision of the frame",
      () => restartLines(session, frame, restartedAt)[0],
      90_000,
      200
    ).catch(() => undefined);
    await waitFor("the frame to reach the session", () => rows() > 0, 120_000, 500).catch(
      () => undefined
    );
    await sleep(10_000);
    const withdrawn = session
      .journalFile()
      .filter((record) => record.kind === "withdrawn" && record.id === frame.id);
    const answeredWithdrawn = session
      .lines(new RegExp(`Envoy delivery ${frame.id} .*answered withdrawn`))
      .map((l) => l.line);
    const reached = rows();
    Object.assign(facts, { restartedAt, decided, withdrawn, answeredWithdrawn, reached });
    check(
      withdrawn.length === 0 && answeredWithdrawn.length === 0,
      `${part}: it is never withdrawn`,
      {
        withdrawn,
        answeredWithdrawn,
      }
    );
    check(
      decided !== undefined && reached === 1,
      `${part}: the restart decides it by its own evidence, and it reaches the session once`,
      { decided, reached }
    );
  } finally {
    if (frozen) session.thaw(frozen);
  }
}

/**
 * S6-agent's person's Send: F handed over to the stopped Claude Code, whose cancel gets no answer;
 * the not_taken answer drops the intent the Stop recorded, so the restart decides F by its
 * ordinary rule: with C1's witness it replays it once and the card shows the written receipt;
 * with a failed read it stays undecided and owned, the card keeping the undecided input's held line
 * with no Retry. With `undecided`, F was answered undecided before the Stop (past its 30 s bound,
 * which a G sent after it then went past, so a turn ran to stop): the plugin gets no refused line,
 * no offer of F is answered withdrawn, and no withdrawal reply is posted. In no case is F
 * withdrawn late or named in a withdrawal reply.
 */
async function frozenSendPart(
  ctx: RowContext,
  undecided: boolean,
  failedRead: boolean,
  facts: Rec
): Promise<void> {
  const part = `a person's Send${undecided ? " answered undecided" : ""}, ${failedRead ? "a failed read" : "C1's witness"}`;
  const { session, view } = await ctx.anchored();
  let frozen: OwnedProcess | undefined = session.freeze();
  let unblock: () => void = () => {};
  try {
    const f = await personSend(ctx, session, view, "F", `S6-agent row F (${part})`);
    if (undecided) {
      await sleep(1_000);
      await view.send(`S6-agent row G, behind F: reply with ${token("G")}.`);
      const undecidedMark = await waitFor(
        "F's undecided mark",
        () =>
          session
            .journalFile()
            .find((record) => record.kind === "undecided" && record.uuid === f.handover.uuid),
        60_000,
        200
      ).catch(() => undefined);
      const coded = await untold(ctx, f.id, 60_000);
      Object.assign(facts, { undecidedMark, codedAt: coded });
      check(
        undecidedMark !== undefined && coded !== undefined,
        `${part}: the bridge answers F undecided past its 30 s bound, before the Stop`,
        { undecidedMark, codedAt: coded }
      );
    }
    const restart = await frozenThenRestart(ctx, session, view, f, facts, part, failedRead);
    frozen = undefined;
    unblock = restart.unblock;
    if (!undecided)
      check(
        facts.cancel !== undefined,
        `${part}: the Stop sends F a cancel, which gets no answer`,
        { cancel: facts.cancel }
      );
    const decided = await waitFor(
      "the restart's decision of F",
      () => restartLines(session, f, restart.restartedAt)[0],
      90_000,
      200
    ).catch(() => undefined);
    if (failedRead) await sleep(45_000);
    else await written(ctx, f.id);
    await view.reload();
    await sleep(5_000);
    const shown = await shownOf(ctx, session, view, f.id);
    await view.shot(
      `frozen-send-${undecided ? "undecided-" : ""}${failedRead ? "failed-read" : "c1"}`
    );
    const refused = session
      .journalFile()
      .filter((record) => record.kind === "refused" && record.uuid === f.handover.uuid);
    const withdrawn = session
      .journalFile()
      .filter((record) => record.kind === "withdrawn" && record.message === f.id);
    const answeredWithdrawn = session
      .lines(new RegExp(`Dispatch message ${f.id}, which a stop withdrew`))
      .map((l) => l.line);
    const posts = withdrawalPosts(session, f.id);
    Object.assign(facts, {
      restartedAt: restart.restartedAt,
      decided,
      shown,
      refused,
      withdrawn,
      answeredWithdrawn,
      withdrawalPosts: posts,
      replays: handoversSince(session, f, restart.restartedAt).length,
      ownRows: session.userRows(f.token).length,
    });
    check(
      withdrawn.length === 0 &&
        refused.length === 0 &&
        answeredWithdrawn.length === 0 &&
        posts.length === 0 &&
        !LATE_WITHDRAWAL.test(shown.attempt?.error ?? ""),
      `${part}: F is never withdrawn late or named in a withdrawal reply: no refused line, no offer answered withdrawn`,
      { withdrawn, refused, answeredWithdrawn, posts, attempt: shown.attempt }
    );
    if (failedRead)
      check(
        decided?.includes("read of the restored transcript failed") === true &&
          facts.replays === 0 &&
          showsUndecided(shown),
        `${part}: F stays undecided and owned, its card keeping the undecided input's held line with no Retry`,
        { decided, replays: facts.replays, shown }
      );
    else
      check(
        decided?.includes("over once more") === true &&
          facts.replays === 1 &&
          facts.ownRows === 1 &&
          showsWritten(shown),
        `${part}: the restart replays F once by C1, F is written once, and its card shows the written receipt`,
        { decided, replays: facts.replays, ownRows: facts.ownRows, shown }
      );
  } finally {
    if (frozen) session.thaw(frozen);
    unblock();
  }
}

export async function stopFrozenRestart(ctx: RowContext): Promise<void> {
  await parts(ctx, [
    ["agent", (facts) => frozenAgentPart(ctx, "agent", facts)],
    ["notice", (facts) => frozenAgentPart(ctx, "notice", facts)],
    ["send-c1", (facts) => frozenSendPart(ctx, false, false, facts)],
    ["send-failed-read", (facts) => frozenSendPart(ctx, false, true, facts)],
    ["undecided-c1", (facts) => frozenSendPart(ctx, true, false, facts)],
    ["undecided-failed-read", (facts) => frozenSendPart(ctx, true, true, facts)],
  ]);
}

// ---- A restart whose read fails, which leaves a person's Send owed -------------------------------

interface Owed {
  session: Session;
  view: LiveView;
  f: Frame;
  restartedAt: number;
  unblock: () => void;
}

/**
 * A person's Send F handed over to a stopped Claude Code (SIGSTOP), then a crash and a restart
 * whose every read of the main and subagent transcript files fails: the restart keeps F owed, and
 * the restarted plugin, whose own read succeeds and finds no row of F, posts F's cannot-be-told
 * reply (reason transcript_unread). The bridge's read that lets frames go on succeeds.
 */
async function owedSend(
  ctx: RowContext,
  part: string,
  facts: Rec,
  options: Omit<SessionOptions, "pin"> = {}
): Promise<Owed> {
  const { session, view } = await ctx.anchored(options);
  const claude = session.freeze();
  let f: Frame;
  try {
    f = await personSend(ctx, session, view, "F", `${part} row F, handed to a stopped Claude Code`);
    await sleep(1_000);
  } catch (error) {
    session.thaw(claude);
    throw error;
  }
  let unblock: () => void = () => {};
  const restartedAt = await crashAndStart(session, () => {
    unblock = blockRestartReads(ctx, session);
  });
  const owedLine = await waitFor(
    "the restart to keep F owed on its failed read",
    () =>
      session.lines(
        new RegExp(
          `the restart keeps attempt ${uuidOf(f)} owed: the read of the restored transcript failed`
        ),
        restartedAt
      )[0],
    90_000,
    200
  ).catch(() => undefined);
  const unreadAt = await untold(ctx, f.id, 120_000);
  Object.assign(facts, { f, restartedAt, owedLine: owedLine?.line, unreadAt });
  check(
    owedLine !== undefined && unreadAt !== undefined,
    `${part}: a restart whose read fails leaves F owed, and the plugin posts F's cannot-be-told reply`,
    { owedLine: owedLine?.line, unreadAt, attempt: await ctx.dispatch.latest(f.id) }
  );
  await view.reload();
  return { session, view, f, restartedAt, unblock };
}

/**
 * Sends G, a later Send that Dispatch dates after the restart, so the journal proves it new, and
 * checks that it goes past the owed F within F's bound: a Send the journal proves new goes past F
 * at the latest 30 s (unreadBound) after the restart's failed read, while F stays owed (decisions
 * 165 and 170). The bridge arms that bound only while a later delivery waits in its queue
 * (queueBound), so G is sent before anything waits for it. Gives G's id and its handoff's line.
 */
async function sendPastOwed(
  owed: Owed,
  part: string,
  facts: Rec,
  words: string,
  t: string
): Promise<string> {
  const { session, view, f } = owed;
  const sent = await view.send(`${words}: reply with ${t}.`);
  const handoff = await waitFor(
    "G's handoff past the owed F",
    () =>
      session.lines(
        new RegExp(`the handoff of Envoy delivery ${sent.id} is recorded in Dispatch`),
        owed.restartedAt
      )[0],
    45_000,
    100
  ).catch(() => undefined);
  const decidedF = session
    .journalFile()
    .find(
      (record) =>
        record.uuid === f.handover.uuid &&
        ["take", "decided", "withdrawn"].includes(String(record.kind)) &&
        Date.parse(String(record.at)) >= owed.restartedAt
    );
  const passLine = session.lines(
    new RegExp(`the restart keeps attempt ${uuidOf(f)} owed \\S+ after its failed read`),
    owed.restartedAt
  )[0]?.line;
  const afterRestartMs = handoff ? handoff.at - owed.restartedAt : undefined;
  facts.pastOwed = { id: sent.id, handoff: handoff?.line, afterRestartMs, passLine, decidedF };
  check(
    handoff !== undefined && (afterRestartMs ?? Infinity) <= 35_000 && decidedF === undefined,
    `${part}: G, which the journal proves new, goes past the owed F within F's 30 s bound, and F stays owed`,
    facts.pastOwed
  );
  return sent.id;
}

/** sendPastOwed, then the journal's handover record of G. */
async function framePastOwed(
  ctx: RowContext,
  owed: Owed,
  part: string,
  facts: Rec,
  words: string,
  plan?: Plan
): Promise<Frame> {
  const t = token("G");
  if (plan) ctx.provider.plan(t, plan);
  const id = await sendPastOwed(owed, part, facts, words, t);
  const handover = await waitFor(
    "G's handover record",
    () => handoversOf(owed.session, id)[0],
    30_000,
    50
  );
  return { name: "G", token: t, id, message: id, handover };
}

/**
 * G, a later Send the restart hands over past the owed F, its turn held by `plan` (its answer held
 * by default), and a Stop during G's turn, after `during`: the Stop records an intent for F, with no
 * cancel, and names F nowhere.
 */
async function stopDuringG(
  ctx: RowContext,
  owed: Owed,
  part: string,
  facts: Rec,
  plan: Plan = { kind: "hold" },
  during?: () => Promise<void>
): Promise<void> {
  const { session, view, f } = owed;
  const g = await framePastOwed(ctx, owed, part, facts, `${part} row G, past the owed F`, plan);
  const holds =
    plan.kind === "hold" ||
    ((plan.kind === "tool" || plan.kind === "agent") && plan.next?.kind === "hold");
  if (holds)
    await waitFor("the stand-in to hold G's answer", () => ctx.provider.holding(g.token), 90_000);
  await during?.();
  await view.until("the view to offer Stop", () => view.stopOffered(), 30_000);
  const stop = await view.stop();
  const answer = await waitFor(
    "the bridge's answer to the Stop",
    () => bridgeAnswer(session, stop.pressedAt),
    30_000,
    100
  ).catch(() => undefined);
  const intent = await waitFor(
    "the Stop's intent for F in the journal's file and the store's row",
    () =>
      durable(
        session,
        (record) =>
          record.kind === "stop_target" &&
          record.message === f.id &&
          Date.parse(String(record.at)) >= stop.pressedAt - 1_000
      ),
    30_000,
    200
  ).catch(() => undefined);
  const cancel = session.lines(new RegExp(`stop \\S+ cancels ${uuidOf(f)}`), stop.pressedAt)[0]
    ?.line;
  const listed = field(stop.body, "withdrawn");
  ctx.provider.release(g.token);
  Object.assign(facts, { g, stop, answer, intent, cancel });
  check(
    intent !== undefined &&
      cancel === undefined &&
      !(Array.isArray(listed) && listed.includes(f.id)),
    `${part}: a Stop during G's turn records an intent for F with no cancel, and names F nowhere`,
    { intent, cancel, stop }
  );
}

/** The reads return, with no further restart, after `armed` (a reply kill, armed before): the
 *  first that succeeds finds F absent, with C1's witness, and F is withdrawn late and unnamed,
 *  never replayed. Gives the withdrawal replies posted for F. */
async function readsReturnAndWithdraw(
  ctx: RowContext,
  owed: Owed,
  part: string,
  facts: Rec,
  armed?: () => Promise<PluginKill>
): Promise<WithdrawalPost[]> {
  const { session, view, f } = owed;
  const unblockedAt = Date.now();
  owed.unblock();
  if (armed) facts.killed = await armed();
  await judgeLateWithdrawal(ctx, session, view, f, unblockedAt, part, facts);
  const posts = withdrawalPosts(session, f.id);
  Object.assign(facts, {
    unblockedAt,
    readSucceeded: session.lines(/a read of the restored transcript succeeded/, unblockedAt)[0]
      ?.line,
    withdrawalPosts: posts,
  });
  return posts;
}

/** Reads the reads' return with the claude-envoy server killed while F's withdrawal reply posts,
 *  `at` the request or after Dispatch took it: the restarted server posts that reply once. */
async function withdrawnAcrossReplyKill(
  ctx: RowContext,
  owed: Owed,
  part: string,
  facts: Rec,
  at: "request" | "response"
): Promise<void> {
  const reply = armReplyKill(ctx, owed.session, at, owed.f.id);
  let fresh: number | undefined;
  const posts = await readsReturnAndWithdraw(ctx, owed, part, facts, async () => {
    const killed = await reply.kill(180_000);
    fresh = killed.fresh.pid;
    return killed;
  });
  const accepted = posts.filter(
    (post) => post.caller.pid === fresh && (post.status ?? 0) >= 200 && (post.status ?? 0) < 300
  );
  check(
    at === "request"
      ? accepted.length === 1
      : accepted.length <= 1 && posts.some((post) => post.status !== undefined),
    `${part}: the restarted plugin posts the withdrawal reply once`,
    { posts, fresh }
  );
}

type OwedVariant =
  | "base"
  | "plugin-restart"
  | "kill-request"
  | "kill-response"
  | "subagent"
  | "recording"
  | "deferred";

async function owedPart(ctx: RowContext, variant: OwedVariant, facts: Rec): Promise<void> {
  const part = `Stop-owed (${variant})`;
  const owed = await owedSend(
    ctx,
    part,
    facts,
    variant === "deferred" ? { pausableShim: true } : {}
  );
  try {
    let restart: PluginRestart | undefined;
    if (variant === "plugin-restart" || variant === "kill-request" || variant === "kill-response") {
      restart = await restartPlugin(ctx, owed.session);
      facts.pluginRestart = restart;
    }
    switch (variant) {
      case "deferred":
        await deferredStop(ctx, owed, part, facts);
        return;
      case "recording": {
        const g = await stopWhileRecording(ctx, owed, part, facts);
        await readsReturnAndWithdraw(ctx, owed, part, facts);
        check(
          owed.session.userRows(g).length === 0,
          `${part}: G, withdrawn before its handover record was durable, never runs`,
          {
            rows: owed.session.userRows(g).length,
          }
        );
        return;
      }
      case "subagent": {
        // On 2.1.310 and 2.1.311 the Agent tool runs the subagent in the background and answers
        // at once, so G's answer after it is held to keep G's turn open; the subagent's own
        // request is answered, so it ends and its rows reach its file.
        const child = token("CHILD");
        ctx.provider.plan(child, { kind: "text" });
        await stopDuringG(
          ctx,
          owed,
          part,
          facts,
          { kind: "agent", prompt: `Subagent work: reply with ${child}.`, next: { kind: "hold" } },
          async () => {
            await waitFor(
              "the stand-in to answer the subagent",
              () =>
                ctx.provider.carrying(child).some((request) => request.answeredAt !== undefined),
              90_000
            ).catch(() => undefined);
            const files = await waitFor(
              "the subagent's rows in a subagent file",
              () => {
                const found = subagentFiles(owed.session).filter((file) => file.bytes > 0);
                return found.length > 0 ? found : undefined;
              },
              60_000,
              500
            ).catch(() => []);
            facts.subagentFiles = files;
            check(
              files.length > 0,
              `${part}: G's turn starts a subagent, whose rows are in a subagent file, before the reads return`,
              {
                files,
                childRequests: ctx.provider.carrying(child).length,
              }
            );
          }
        );
        await readsReturnAndWithdraw(ctx, owed, part, facts);
        return;
      }
      case "kill-request":
      case "kill-response":
        await stopDuringG(ctx, owed, part, facts);
        await withdrawnAcrossReplyKill(
          ctx,
          owed,
          part,
          facts,
          variant === "kill-request" ? "request" : "response"
        );
        return;
      default: {
        await stopDuringG(ctx, owed, part, facts);
        const posts = await readsReturnAndWithdraw(ctx, owed, part, facts);
        if (restart) {
          const fresh = restart.fresh.pid;
          check(
            posts.some((post) => post.caller.pid === fresh),
            `${part}: the restarted plugin, which kept its receipts-only watch in its saved state, posts the withdrawal reply`,
            { posts, fresh }
          );
        }
      }
    }
  } finally {
    owed.unblock();
  }
}

/** The session's subagent files, with their sizes. */
function subagentFiles(session: Session): { file: string; bytes: number }[] {
  const projects = join(session.config, "projects");
  const found: { file: string; bytes: number }[] = [];
  for (const project of existsSync(projects) ? readdirSync(projects) : []) {
    const subagents = join(projects, project, session.id, "subagents");
    if (!existsSync(subagents) || !statSync(subagents).isDirectory()) continue;
    for (const name of readdirSync(subagents).filter((entry) => entry.endsWith(".jsonl")))
      found.push({ file: join(subagents, name), bytes: statSync(join(subagents, name)).size });
  }
  return found;
}

/**
 * Stop-owed's stopRecording repeat: G0, past the owed F, is written first, so the stalled store
 * cannot hold back the pass itself; then the store stalls as G is handed over, so G's handover
 * record waits for its sync, and the Stop comes then: it withdraws G, whose record is not durable,
 * and records an intent for F, held from the press. Gives G's token.
 */
async function stopWhileRecording(
  ctx: RowContext,
  owed: Owed,
  part: string,
  facts: Rec
): Promise<string> {
  const { session, view, f } = owed;
  const g0 = await framePastOwed(ctx, owed, part, facts, `${part} row G0, past the owed F`);
  facts.g0Written = await written(ctx, g0.id);
  const g = token("G");
  ctx.store.set("stall");
  try {
    const sentG = await view.send(`${part} row G, its handover record waiting: reply with ${g}.`);
    await view.until("the view to offer Stop", () => view.stopOffered(), 8_000);
    const pressed = view.stop();
    const recording = await waitFor(
      "the Stop to withdraw G, whose handover record is not durable",
      () =>
        session.lines(
          /stop \S+ withdraws Envoy delivery \S+, whose handover record the journal has not made durable/
        )[0],
      10_000,
      50
    ).catch(() => undefined);
    ctx.store.set("pass");
    const stop: StopPress = await pressed;
    Object.assign(facts, { g: { token: g, id: sentG.id }, recording: recording?.line, stop });
    check(
      recording !== undefined,
      `${part}: the Stop comes while G's handover record is being saved`,
      { recording: recording?.line }
    );
  } finally {
    ctx.store.set("pass");
  }
  const intent = await waitFor(
    "the Stop's intent for F in the journal's file and the store's row",
    () => durable(session, (record) => record.kind === "stop_target" && record.message === f.id),
    30_000,
    200
  ).catch(() => undefined);
  facts.intent = intent;
  check(intent !== undefined, `${part}: the Stop records an intent for F, held from the press`, {
    intent,
  });
  return g;
}

/**
 * Stop-owed's deferred repeat: G's turn, a chain of tool calls, runs while the shim reads none of
 * the bridge's stdout, so its frames back up unread and the bridge reads no more of Claude Code's
 * output. A Stop then waits for Claude Code's output; once the shim reads again, G's own result,
 * which Claude Code wrote before the press, ends G's turn: that Stop did not take, so it withdraws
 * nothing, no intent for F stands, and F is handed over once, in order, after G. The bridge may
 * press first, recording F's intent, where G's result still waits in Claude Code's own write
 * buffer, which an empty pipe does not show; the result then drops that intent.
 */
async function deferredStop(ctx: RowContext, owed: Owed, part: string, facts: Rec): Promise<void> {
  const { session, view, f } = owed;
  const g = token("G");
  // The shim reads only the bridge's own frames, and each step's frame (tool_execution_start)
  // carries the step's command: a 4 KiB comment in each fills a 64 KiB pipe in about 16 steps,
  // and puts framesHighWater (64) frames in the bridge's queue some 32 steps later.
  const steps = 100;
  const pad = "x".repeat(4096);
  let plan: Plan = { kind: "text" };
  for (let step = steps; step > 0; step--)
    plan = { kind: "tool", command: `true # ${g} step ${step} ${pad}`, next: plan };
  ctx.provider.plan(g, plan);
  const results = () =>
    ctx.provider.requests.filter(
      (request) => request.main && request.toolResult && (request.context[g] ?? 0) > 0
    ).length;
  session.pauseShim();
  let pressed: Promise<StopPress>;
  try {
    await sendPastOwed(owed, part, facts, `${part} row G, a long turn of tool calls`, g);
    const behind = await waitFor(
      "the shim to fall behind the bridge's frames",
      () => session.lines(/the shim has \d+ frames unread/, owed.restartedAt)[0],
      120_000,
      100
    ).catch(() => undefined);
    await waitFor(
      "the stand-in to answer G's last request",
      () => results() >= steps,
      120_000,
      200
    ).catch(() => undefined);
    await sleep(3_000);
    const offered = await view.stopOffered();
    Object.assign(facts, { behind: behind?.line, results: results(), offered });
    check(
      behind !== undefined && offered,
      `${part}: the shim falls behind the bridge's frames, so Claude Code's output waits unread, and the view still offers Stop in G's turn`,
      { behind: behind?.line, results: results(), offered }
    );
    pressed = view.stop();
    const deferred = await waitFor(
      "the Stop to wait for Claude Code's output",
      () => session.lines(/stop \S+ waits for Claude Code's output/)[0],
      10_000,
      50
    ).catch(() => undefined);
    facts.deferred = deferred?.line;
  } finally {
    session.resumeShim();
  }
  const stop = await pressed;
  const answer = await waitFor(
    "the bridge's answer to the Stop",
    () => bridgeAnswer(session, stop.pressedAt),
    30_000,
    100
  ).catch(() => undefined);
  const pressedLines = session
    .lines(
      /stop \S+ (holds the records of its turn durable|presses with the records of its turn pending)/,
      stop.pressedAt
    )
    .map((line) => line.line);
  const fRecords = () =>
    session
      .journalFile()
      .filter(
        (record) =>
          record.uuid === f.handover.uuid && Date.parse(String(record.at)) >= stop.pressedAt - 1_000
      );
  const standing = () => {
    const records = fRecords();
    return records.filter(
      (record) =>
        record.kind === "stop_target" &&
        !records.some(
          (other) =>
            other.kind === "released" &&
            other.stop === record.stop &&
            Number(other.seq) > Number(record.seq)
        )
    );
  };
  await waitFor(
    "each intent the Stop recorded for F to be released",
    () => standing().length === 0,
    10_000,
    100
  ).catch(() => undefined);
  const records = fRecords();
  const kept = standing();
  const withdrawals = records.filter((record) => record.kind === "withdrawn");
  Object.assign(facts, {
    stop,
    answer,
    pressedLines,
    intents: records.filter((record) => record.kind === "stop_target"),
    released: records.filter((record) => record.kind === "released"),
    standing: kept,
    withdrawals,
  });
  check(
    facts.behind !== undefined && facts.deferred !== undefined,
    `${part}: the Stop waits behind Claude Code's unread output`,
    { behind: facts.behind, deferred: facts.deferred, pressedLines }
  );
  check(
    answer?.outcome === "nothing" &&
      answer.withdrew === "[]" &&
      field(stop.body, "outcome") === "nothing_to_stop" &&
      kept.length === 0 &&
      withdrawals.length === 0,
    `${part}: G's own result settles that Stop, which did not take: it withdraws nothing, and no intent for F stands`,
    { answer, stop: stop.body, standing: kept, withdrawals, records }
  );
  const unblockedAt = Date.now();
  owed.unblock();
  const decided = await waitFor(
    "the owed read's decision of F",
    () => restartLines(session, f, unblockedAt)[0],
    120_000,
    200
  ).catch(() => undefined);
  await written(ctx, f.id);
  await sleep(5_000);
  const order = [rowIndex(session, g), rowIndex(session, f.token)];
  Object.assign(facts, {
    decided,
    order,
    ownRows: session.userRows(f.token).length,
    replays: handoversSince(session, f, unblockedAt).length,
  });
  check(
    decided?.includes("over once more") === true &&
      facts.replays === 1 &&
      facts.ownRows === 1 &&
      (order[0] as number) >= 0 &&
      (order[1] as number) > (order[0] as number),
    `${part}: F is handed over once, in order, after G`,
    { decided, replays: facts.replays, ownRows: facts.ownRows, order }
  );
}

export async function stopOwed(ctx: RowContext): Promise<void> {
  await parts(ctx, [
    ["base", (facts) => owedPart(ctx, "base", facts)],
    ["plugin-restart", (facts) => owedPart(ctx, "plugin-restart", facts)],
    ["kill-request", (facts) => owedPart(ctx, "kill-request", facts)],
    ["kill-response", (facts) => owedPart(ctx, "kill-response", facts)],
    ["subagent", (facts) => owedPart(ctx, "subagent", facts)],
    ["recording", (facts) => owedPart(ctx, "recording", facts)],
    ["deferred", (facts) => owedPart(ctx, "deferred", facts)],
  ]);
}

/**
 * Stop-pending: as Stop-owed, but the store stalls from the press past the Stop's 1 s wait, so F's
 * intent is not yet durable when the reads return and a read that succeeds decides F. The bridge,
 * which holds the intent from the press, neither hands F over nor replays it; once the store
 * returns, F is withdrawn late and unnamed, and it never runs.
 */
export async function stopPending(ctx: RowContext): Promise<void> {
  const facts = ctx.facts;
  const owed = await owedSend(ctx, "Stop-pending", facts);
  const { session, view, f } = owed;
  try {
    const g = await framePastOwed(
      ctx,
      owed,
      "Stop-pending",
      facts,
      "Stop-pending row G, past the owed F",
      {
        kind: "hold",
      }
    );
    await waitFor("the stand-in to hold G's answer", () => ctx.provider.holding(g.token), 90_000);
    await view.until("the view to offer Stop", () => view.stopOffered(), 30_000);
    ctx.store.set("stall");
    const stop = await view.stop();
    ctx.provider.release(g.token);
    const pending = session.lines(
      /stop \S+ presses with the records of its turn pending/,
      stop.pressedAt
    )[0]?.line;
    const unblockedAt = Date.now();
    owed.unblock();
    const read = await waitFor(
      "a read of the restored transcript that succeeds",
      () => session.lines(/a read of the restored transcript succeeded/, unblockedAt)[0],
      60_000,
      100
    ).catch(() => undefined);
    const intentInStore = (await session.journalStore()).some(
      (record) => record.kind === "stop_target" && record.message === f.id
    );
    await sleep(5_000);
    const whileStalled = {
      handovers: handoversSince(session, f, unblockedAt).length,
      ownRows: session.userRows(f.token).length,
      decided: restartLines(session, f, unblockedAt),
    };
    ctx.store.set("pass");
    Object.assign(facts, {
      g,
      stop,
      pending,
      read: read?.line,
      intentInStoreAtRead: intentInStore,
      whileStalled,
    });
    check(
      pending !== undefined && read !== undefined && !intentInStore,
      "the store stalls past the Stop's 1 s wait, so F's intent is not durable when a read that succeeds decides F",
      { pending, read: read?.line, intentInStore }
    );
    check(
      whileStalled.handovers === 0 && whileStalled.ownRows === 0,
      "the bridge, which holds the intent from the press, neither hands F over nor replays it",
      whileStalled
    );
    await judgeLateWithdrawal(ctx, session, view, f, unblockedAt, "Stop-pending", facts);
    await sleep(30_000);
    check(session.userRows(f.token).length === 0, "F never runs", {
      ownRows: session.userRows(f.token).length,
    });
  } finally {
    ctx.store.set("pass");
    owed.unblock();
  }
}

// ---- Unread-written and Unread-absent -------------------------------------------------------------

/**
 * A live Send answered transcript_unread: F handed over to a stopped Claude Code (SIGSTOP) that
 * reports no state of it, so at its 30 s bound F is undecided, later frames go past it, and the
 * bridge sends its transcript_unread receipts line: the plugin posts the cannot-be-told reply and
 * keeps a receipts-only watch on F, with no accept hold. Claude Code stays stopped.
 */
async function liveUntold(
  ctx: RowContext,
  part: string,
  facts: Rec,
  plan?: Plan,
  options: Omit<SessionOptions, "pin"> = {}
) {
  const { session, view } = await ctx.anchored(options);
  const claude = session.freeze();
  try {
    const f = await personSend(
      ctx,
      session,
      view,
      "F",
      `${part} row F, handed to a stopped Claude Code`,
      plan
    );
    const line = await waitFor(
      "the bridge's transcript_unread line of F",
      () =>
        session.lines(
          new RegExp(
            `Envoy delivery ${String(f.handover.id)} stays undecided past \\S+: a receipts connection`
          )
        )[0],
      60_000,
      100
    ).catch(() => undefined);
    const unreadAt = await untold(ctx, f.id, 60_000);
    Object.assign(facts, { f, untoldLine: line?.line, unreadAt });
    check(
      line !== undefined && unreadAt !== undefined,
      `${part}: F, undecided at its 30 s bound, is answered transcript_unread, and the plugin posts the cannot-be-told reply`,
      { line: line?.line, attempt: await ctx.dispatch.latest(f.id) }
    );
    return { session, view, f, claude };
  } catch (error) {
    session.thaw(claude);
    throw error;
  }
}

/** Once F's take is durable, the bridge's settled line goes, the plugin posts written once, and
 *  the card and row show the written receipt in place of the cannot-be-told text. Gives the
 *  written receipts posted for F. */
async function judgeWritten(
  ctx: RowContext,
  session: Session,
  view: LiveView,
  f: Frame,
  part: string,
  facts: Rec
): Promise<WrittenPost[]> {
  const writtenAt = await written(ctx, f.id);
  const take = await durable(
    session,
    (record) => record.kind === "take" && record.uuid === f.handover.uuid
  );
  await view.reload();
  await sleep(5_000);
  const shown = await shownOf(ctx, session, view, f.id);
  await view.shot(`unread-written-${part.replace(/\W+/g, "-")}`);
  const posts = writtenPosts(session, f.id);
  Object.assign(facts, {
    writtenAt,
    take,
    shown,
    writtenPosts: posts,
    held: await ctx.dispatch.held(session.id),
  });
  check(
    take !== undefined && writtenAt !== undefined && posts.length === 1,
    `${part}: once F's take is durable, the plugin posts written once`,
    { take, writtenAt, posts }
  );
  check(
    showsWritten(shown) && shown.attempt?.held_reason == null,
    `${part}: the card shows the written receipt, and neither the card nor the row reads the cannot-be-told text or a held line, with no hold left`,
    shown
  );
  return posts;
}

/**
 * Unread-written, taken by a restart's replay: the live F answered transcript_unread, then a
 * crash (Claude Code still stopped) and a restart whose read finds F absent, with C1's witness, so
 * it hands F over once more. The restart also restarts the plugin between the transcript_unread
 * answer and the take, which keeps its watch in its saved state.
 */
async function writtenByReplay(ctx: RowContext, facts: Rec): Promise<void> {
  const part = "Unread-written (a restart's replay)";
  const { session, view, f } = await liveUntold(ctx, part, facts);
  const restartedAt = await crashAndStart(session);
  const decided = await waitFor(
    "the restart's decision of F",
    () => restartLines(session, f, restartedAt)[0],
    90_000,
    200
  ).catch(() => undefined);
  Object.assign(facts, { restartedAt, decided });
  check(
    decided?.includes("over once more") === true,
    `${part}: the restart hands F over once more`,
    { decided }
  );
  await judgeWritten(ctx, session, view, f, part, facts);
  check(session.userRows(f.token).length === 1, `${part}: F runs once`, {
    ownRows: session.userRows(f.token).length,
  });
}

/**
 * Unread-written, taken by a later read: the live F answered transcript_unread, its model answer
 * held; every read of the transcript fails while Claude Code is let go and starts F, so Claude Code
 * writes F's row and no echo; then reads return. In the base part a later Send G starts the read
 * that finds F's row; with `own`, no other Send comes, and the bridge's own read, on its clock
 * backing off to 30 s, finds it. `pluginRestart` restarts the plugin between the transcript_unread
 * answer and the take. `kill` kills it after the bridge's settled line and before its ack: from
 * before the take, a regular file stands in the place of the plugin's turn-state directory, so a
 * plugin that saves the take before its ack acknowledges nothing; the server is stopped, the
 * directory put back, and the server killed and restarted, and the bridge sends the line again.
 */
async function writtenByRead(
  ctx: RowContext,
  facts: Rec,
  variant: { own?: boolean; pluginRestart?: boolean; kill?: boolean }
): Promise<void> {
  const part = `Unread-written (a later read${variant.own ? ", the bridge's own" : ""}${variant.pluginRestart ? ", a plugin restart" : ""}${variant.kill ? ", the plugin killed before its ack" : ""})`;
  const { session, view, f, claude } = await liveUntold(ctx, part, facts, { kind: "hold" });
  const unblock = blockReads(ctx, session);
  // The claude-envoy server keeps its turn state under CLAUDE_PLUGIN_DATA/turns, through a
  // temporary file beside the state file; a file at that path fails each save, also as root,
  // which a read-only directory would not.
  const turns = join(session.pluginData, "turns");
  const turnsAside = `${turns}.aside`;
  let blocked = false;
  const putBack = () => {
    if (!blocked) return;
    rmSync(turns);
    renameSync(turnsAside, turns);
    blocked = false;
  };
  try {
    session.thaw(claude);
    await waitFor("the stand-in to hold F's answer", () => ctx.provider.holding(f.token), 90_000);
    await waitFor(
      "F's row in the transcript",
      () => session.userRows(f.token).length > 0,
      30_000,
      200
    );
    const premise = {
      rows: session.userRows(f.token).length,
      take: session
        .journalFile()
        .find((record) => record.kind === "take" && record.uuid === f.handover.uuid),
    };
    facts.premise = premise;
    check(
      premise.take === undefined,
      `${part}: Claude Code writes F's row while every read fails, and nothing takes F yet`,
      premise
    );
    const restart = variant.pluginRestart ? await restartPlugin(ctx, session) : undefined;
    facts.pluginRestart = restart;
    if (variant.kill) {
      renameSync(turns, turnsAside);
      writeFileSync(turns, "");
      blocked = true;
      ctx.record.emit({ kind: "plugin-state-unwritable", session: session.id, path: turns });
    }
    const unblockedAt = Date.now();
    unblock();
    if (!variant.own) await view.send(`${part} row G, a later Send: reply with ${token("G")}.`);
    const take = await waitFor(
      "the read's take of F",
      () =>
        session
          .journalFile()
          .find((record) => record.kind === "take" && record.uuid === f.handover.uuid),
      60_000,
      100
    ).catch(() => undefined);
    const takeAfterMs = take ? Date.parse(String(take.at)) - unblockedAt : undefined;
    Object.assign(facts, { unblockedAt, readTake: take, takeAfterMs });
    check(
      take?.evidence === "row" && (!variant.own || (takeAfterMs ?? Infinity) <= 35_000),
      `${part}: a later read finds F's row and takes F${variant.own ? ", the bridge's own read within its 30 s back-off" : ""}`,
      { take, takeAfterMs }
    );
    let killed: PluginRestart | undefined;
    if (variant.kill) {
      await waitFor(
        "F's take in the journal's file and the store's row",
        () =>
          durable(session, (record) => record.kind === "take" && record.uuid === f.handover.uuid),
        30_000,
        200
      ).catch(() => undefined);
      // The settled line goes once the take is durable; the server reads it, and its receipts
      // connection reopens and reads it again while the save fails.
      await sleep(10_000);
      const acked = session
        .lines(
          new RegExp(`the settled line of Envoy delivery ${String(f.handover.id)} is acknowledged`)
        )
        .map((line) => line.line);
      session.signal(session.plugin(), "SIGSTOP", "claude-envoy");
      putBack();
      killed = await restartPlugin(ctx, session, { kill: true });
      Object.assign(facts, { ackedWhileUnsaved: acked, killed });
      check(
        acked.length === 0,
        `${part}: the plugin acknowledges no settled line of F while it cannot save the take`,
        { acked }
      );
    }
    ctx.provider.release(f.token);
    const posts = await judgeWritten(ctx, session, view, f, part, facts);
    if (killed) {
      const fresh = killed.fresh.pid;
      check(
        posts.every((post) => post.caller.pid === fresh),
        `${part}: the restarted plugin still posts written`,
        { posts, fresh }
      );
    }
    if (restart)
      check(
        posts.every((post) => post.caller.pid === restart.fresh.pid),
        `${part}: the restarted plugin, which kept its watch in its saved state, posts written`,
        { posts, fresh: restart.fresh }
      );
  } finally {
    putBack();
    unblock();
    ctx.provider.release(f.token);
  }
}

/** Unread-written's later withdrawal by a Stop: F answered transcript_unread by a restart whose
 *  read failed, a Stop during G's turn, and the reads returning: the bridge sends its refused line
 *  with withdrawn: true once the withdrawal and refusal records are durable, and the plugin posts
 *  the withdrawal reply with the bridge's reason in place of the cannot-be-told text; with `kill`,
 *  the plugin is killed while that reply's post runs, at the request or after Dispatch took it. */
async function writtenWithdrawn(
  ctx: RowContext,
  facts: Rec,
  kill?: "request" | "response"
): Promise<void> {
  const part = `Unread-written (a later withdrawal by a Stop${kill ? `, the plugin killed at the reply's ${kill}` : ""})`;
  const owed = await owedSend(ctx, part, facts);
  try {
    await stopDuringG(ctx, owed, part, facts);
    if (kill) await withdrawnAcrossReplyKill(ctx, owed, part, facts, kill);
    else await readsReturnAndWithdraw(ctx, owed, part, facts);
    const records = (await owed.session.journalStore()).filter(
      (record) =>
        (record.kind === "withdrawn" || record.kind === "refused") &&
        record.uuid === owed.f.handover.uuid
    );
    facts.storeRecords = records;
    check(
      records.some((record) => record.kind === "withdrawn") &&
        records.some((record) => record.kind === "refused"),
      `${part}: the store's row holds F's withdrawal and its refusal, which the refused line follows`,
      { records }
    );
  } finally {
    owed.unblock();
  }
}

export async function unreadWritten(ctx: RowContext): Promise<void> {
  await parts(ctx, [
    ["replay", (facts) => writtenByReplay(ctx, facts)],
    ["later-read", (facts) => writtenByRead(ctx, facts, {})],
    ["own-read", (facts) => writtenByRead(ctx, facts, { own: true })],
    ["plugin-restart", (facts) => writtenByRead(ctx, facts, { pluginRestart: true })],
    ["kill-before-ack", (facts) => writtenByRead(ctx, facts, { own: true, kill: true })],
    ["withdrawal", (facts) => writtenWithdrawn(ctx, facts)],
    ["withdrawal-kill-request", (facts) => writtenWithdrawn(ctx, facts, "request")],
    ["withdrawal-kill-response", (facts) => writtenWithdrawn(ctx, facts, "response")],
  ]);
}

/**
 * Unread-absent: the live F answered transcript_unread, Claude Code still stopped, so each later
 * read that succeeds finds no row of it: F stays owed, the bridge sends no refused line, and the
 * card keeps the cannot-be-told text. With the capture's witness that no model answered after its
 * handoff, the next restart decides F by C1 and replays it once.
 */
async function absentStaysOwed(ctx: RowContext, facts: Rec): Promise<void> {
  const part = "Unread-absent (no row)";
  const { session, view, f, claude } = await liveUntold(ctx, part, facts);
  let frozen: OwnedProcess | undefined = claude;
  try {
    const answeredAt = Number(facts.unreadAt);
    await sleep(45_000);
    const reads = session.lines(
      /the native transcript is read again for a Send an owed mark keeps/,
      answeredAt
    ).length;
    const refused = session
      .journalFile()
      .filter((record) => record.kind === "refused" && record.uuid === f.handover.uuid);
    await view.reload();
    await sleep(3_000);
    const shown = await shownOf(ctx, session, view, f.id);
    Object.assign(facts, { reads, refused, shown });
    check(reads > 0, `${part}: later reads of the transcript run and succeed`, { reads });
    check(
      refused.length === 0 &&
        shown.attempt?.reply_reason === "transcript_unread" &&
        shown.attempt.state !== "failed" &&
        (shown.row?.text ?? "").includes(NOT_YET_KNOWN) &&
        (shown.card?.text ?? "").includes(NOT_YET_KNOWN),
      `${part}: F stays owed: no refused line, and the card and row keep the cannot-be-told text`,
      { refused, shown }
    );
    frozen = undefined;
    const restartedAt = await crashAndStart(session);
    const decided = await waitFor(
      "the restart's decision of F",
      () => restartLines(session, f, restartedAt)[0],
      90_000,
      200
    ).catch(() => undefined);
    await written(ctx, f.id);
    await sleep(5_000);
    Object.assign(facts, {
      restartedAt,
      decided,
      replays: handoversSince(session, f, restartedAt).length,
      ownRows: session.userRows(f.token).length,
    });
    check(
      decided?.includes("over once more") === true && facts.replays === 1 && facts.ownRows === 1,
      `${part}: with the capture's witness, the next restart decides F by C1 and replays it once`,
      { decided, replays: facts.replays, ownRows: facts.ownRows }
    );
  } finally {
    if (frozen) session.thaw(frozen);
  }
}

/**
 * Unread-absent's cancel drop: a Stop pressed 28 s after F's handover, Claude Code still stopped,
 * so the bridge sends F's transcript_unread line at F's 30 s bound while the Stop waits; Claude
 * Code is let go then, within the Stop's bound, and reads F's line, the cancel and the interrupt,
 * and drops F at the cancel. The bridge records F's withdrawal and its refusal with the Stop's
 * words and sends one refused line with withdrawn: true. F's watched attempt is the plugin's one
 * candidate for that withdrawal, so the Stop's answer names F once: Dispatch holds F withdrawn and
 * not failed, the card reads the Stop's withdrawal once and the row "Not run", no process posts a
 * withdrawal reply, and a restart does not hand F over. With `kill`, the plugin is killed while
 * the post of its one reply, the cannot-tell reply, runs, at the request or after Dispatch took
 * it, which is after the Stop's answer: the Stop's naming stands, and the restarted plugin posts
 * no withdrawal reply.
 */
async function absentCancelDrop(
  ctx: RowContext,
  facts: Rec,
  kill?: "request" | "response"
): Promise<void> {
  const part = `Unread-absent (a Stop's cancel drop${kill ? `, the plugin killed at the reply's ${kill}` : ""})`;
  const { session, view } = await ctx.anchored();
  let frozen: OwnedProcess | undefined = session.freeze();
  try {
    const f = await personSend(
      ctx,
      session,
      view,
      "F",
      `${part} row F, handed to a stopped Claude Code`
    );
    const handedAt = Date.parse(String(f.handover.at));
    await view.until("the view to offer Stop", () => view.stopOffered(), 25_000);
    await sleep(Math.max(0, handedAt + 28_000 - Date.now()));
    const reply = kill ? armReplyKill(ctx, session, kill, f.id) : undefined;
    const pressed = view.stop();
    const pressedAt = Date.now();
    const untoldLine = await waitFor(
      "the bridge's transcript_unread line of F",
      () =>
        session.lines(
          new RegExp(
            `Envoy delivery ${String(f.handover.id)} stays undecided past \\S+: a receipts connection`
          )
        )[0],
      6_000,
      20
    ).catch(() => undefined);
    session.thaw(frozen);
    frozen = undefined;
    const thawedAt = Date.now();
    const stop = await pressed;
    const cancel = session.lines(new RegExp(`stop \\S+ cancels ${uuidOf(f)}`), pressedAt)[0]?.line;
    const killed = reply ? await reply.kill(180_000) : undefined;
    const withdrawnAt = await stopWithdrawn(ctx, f.id);
    const records = (await session.journalStore()).filter(
      (record) =>
        (record.kind === "withdrawn" || record.kind === "refused") &&
        record.uuid === f.handover.uuid
    );
    const dropped = session
      .lines(
        new RegExp(
          `Envoy delivery ${String(f.handover.id)}, answered transcript_unread, was dropped unrun at a stop's cancel, so Claude Code did not take it: the stop's outcome decides it$`
        ),
        pressedAt
      )
      .map(({ line }) => line);
    const refusedAcks = session.lines(
      new RegExp(`the refused line of Envoy delivery ${String(f.handover.id)} is acknowledged`)
    ).length;
    await view.reload();
    await sleep(3_000);
    const shown = await shownOf(ctx, session, view, f.id);
    const posts = withdrawalPosts(session, f.id);
    const listed = field(stop.body, "withdrawn");
    const named = Array.isArray(listed) ? listed.filter((id) => id === f.id).length : 0;
    Object.assign(facts, {
      f,
      pressedAt,
      untoldLine: untoldLine?.line,
      thawedAt,
      stop,
      cancel,
      dropped,
      killed,
      withdrawnAt,
      records,
      refusedAcks,
      shown,
      withdrawalPosts: posts,
    });
    // The drop is read from the bridge's own line of it (lateDropped), once, not from the
    // withdrawal record it leads to, which is the next check's claim.
    check(
      untoldLine !== undefined &&
        untoldLine.at <= thawedAt &&
        cancel !== undefined &&
        dropped.length === 1,
      `${part}: F, answered transcript_unread while the Stop waits, is dropped at the Stop's cancel`,
      { untoldLine: untoldLine?.line, thawedAt, cancel, dropped }
    );
    check(
      records.some((record) => record.kind === "withdrawn") &&
        records.some(
          (record) =>
            record.kind === "refused" &&
            String(record.reason ?? "").startsWith("withdrawn by a stop of turn")
        ) &&
        refusedAcks <= 1,
      `${part}: the bridge records F's withdrawal and its refusal with the Stop's words, and sends one refused line`,
      { records, refusedAcks }
    );
    check(
      named === 1 && withdrawnAt !== undefined && showsStopWithdrawal(shown) && posts.length === 0,
      `${part}: the Stop's answer names F once; Dispatch holds F withdrawn and not failed, the card reads "${WITHDRAWN_CARD}" once and the row "${NOT_RUN}"; and no process posts a withdrawal reply`,
      { stop, withdrawnAt, shown, posts }
    );
    if (kill) {
      check(
        killed !== undefined &&
          showsStopWithdrawal(shown) &&
          !posts.some((post) => post.caller.pid === killed.fresh.pid),
        `${part}: across the kill, the Stop's naming stands and the restarted plugin posts no withdrawal reply`,
        { killed, shown, posts }
      );
    }
    const restartedAt = await crashAndStart(session);
    const decided = await waitFor(
      "the restart's decision of F",
      () => restartLines(session, f, restartedAt)[0],
      90_000,
      200
    ).catch(() => undefined);
    await sleep(20_000);
    Object.assign(facts, {
      restartedAt,
      decided,
      handoversAfter: handoversSince(session, f, restartedAt).length,
      ownRows: session.userRows(f.token).length,
    });
    check(
      facts.handoversAfter === 0 && facts.ownRows === 0,
      `${part}: a restart does not hand F over, and F never runs`,
      { decided, handoversAfter: facts.handoversAfter, ownRows: facts.ownRows }
    );
  } finally {
    if (frozen) session.thaw(frozen);
  }
}

export async function unreadAbsent(ctx: RowContext): Promise<void> {
  await parts(ctx, [
    ["no-row", (facts) => absentStaysOwed(ctx, facts)],
    ["cancel-drop", (facts) => absentCancelDrop(ctx, facts)],
    ["cancel-drop-kill-request", (facts) => absentCancelDrop(ctx, facts, "request")],
    ["cancel-drop-kill-response", (facts) => absentCancelDrop(ctx, facts, "response")],
  ]);
}

// ---- Legacy-unknown ---------------------------------------------------------------------------------

/** The coded reply's surfaces: the waiting line and the cannot-tell text, from the stored code
 *  alone, with no held line, no "Failed:" headline and no Retry. */
function showsCannotTell(shown: Shown): boolean {
  const lines = [shown.row?.text ?? "", shown.card?.text ?? ""];
  return (
    shown.attempt?.reply_reason === "transcript_unread" &&
    shown.attempt.state !== "failed" &&
    lines.every(
      (text) =>
        text.includes(WAITING) &&
        text.includes(NOT_YET_KNOWN) &&
        !text.includes("Failed:") &&
        !text.includes("Held:")
    ) &&
    !retry(shown.row?.controls) &&
    !retry(shown.card?.controls)
  );
}

/**
 * Legacy-unknown: an earlier release's line of the person's Send M, under M's tag with no
 * legacy_uuid, is written to a stopped Claude Code, which writes no row of it; then the current
 * plugin's line of M's attempt, which names that tag, comes. The bridge answers it legacy_unknown,
 * since which attempt was written cannot be told, and holds no line of it; the plugin's reply
 * carries the code transcript_unread, and from that code alone the card and row show the waiting
 * line and the cannot-tell text, with no held line, no change of the session's count, no "Failed:"
 * headline and no Retry. No claude-envoy release at the head's contract runs here, so the earlier
 * release's line comes from claude-envoy's own inbox notifier, written as it writes on a bridge
 * that guards no attempt rows (rows "message"), a stand-in for that release.
 */
async function legacyUnknownPart(ctx: RowContext, facts: Rec): Promise<void> {
  const part = "legacy_unknown";
  const { session, view } = await ctx.anchored();
  const countBefore = await ctx.dispatch.held(session.id);
  const claude = session.freeze();
  try {
    const accept = proxyOf(session).rule(
      {
        method: "POST",
        path: /^\/api\/v1\/messages\/[^/]+\/deliveries\/\d+\/accept$/,
        caller: "plugin",
      },
      { kind: "hold", at: "request" }
    );
    const m = token("M");
    let sent: SentMessage;
    try {
      sent = await view.send(`Legacy-unknown row M: reply with ${m}.`);
      await waitFor(
        "the plugin's accept of M at the Dispatch proxy",
        () => accept.held()[0],
        60_000,
        100
      );
      const environ = Bun.file(`/proc/${claude.pid}/environ`);
      const socket = (await environ.text())
        .split("\0")
        .find((entry) => entry.startsWith("LEGION_CLAUDE_INBOX="))
        ?.slice("LEGION_CLAUDE_INBOX=".length);
      if (!socket) throw new Error("Claude Code's environment names no LEGION_CLAUDE_INBOX");
      const standIn = createInboxNotifier(socket, undefined);
      const eventId = crypto.randomUUID();
      void standIn
        .notification({
          eventId,
          content: `Legacy-unknown row M: reply with ${m}.`,
          messageId: sent.id,
          nativeAttempt: { messageId: sent.id, attempt: 1 },
          publishedAt: new Date().toISOString(),
        })
        .catch(() => undefined);
      ctx.record.emit({
        kind: "earlier-release-stand-in",
        session: session.id,
        message: sent.id,
        eventId,
        rows: standIn.rows,
      });
      const earlier = await waitFor(
        "the earlier release's line of M handed over",
        () =>
          session
            .journalFile()
            .find((record) => record.kind === "handover" && record.id === eventId),
        30_000,
        100
      );
      facts.earlierLine = { eventId, rows: standIn.rows, handover: earlier };
    } finally {
      accept.end();
    }
    const refusal = await waitFor(
      "the bridge's legacy_unknown answer to the current plugin's line of M",
      () =>
        session.lines(
          /is not written: the bridge wrote a line of legacy UUID \S+ to Claude Code, so which attempt was written is unknown/
        )[0],
      60_000,
      100
    ).catch(() => undefined);
    const coded = await untold(ctx, sent.id, 90_000);
    await view.reload();
    await sleep(5_000);
    const shown = await shownOf(ctx, session, view, sent.id);
    const countAfter = await ctx.dispatch.held(session.id);
    await view.shot("legacy-unknown");
    Object.assign(facts, {
      sent,
      refusal: refusal?.line,
      codedAt: coded,
      shown,
      countBefore,
      countAfter,
    });
    check(
      refusal !== undefined && coded !== undefined,
      `${part}: the bridge answers the current plugin's line of M legacy_unknown, and the plugin's reply carries the code transcript_unread`,
      { refusal: refusal?.line, attempt: shown.attempt }
    );
    check(
      showsCannotTell(shown) && Number(countAfter.count ?? 0) === Number(countBefore.count ?? 0),
      `${part}: the card and row show the waiting line and the cannot-tell text, with no hold and no count change, no Failed: headline and no Retry`,
      { shown, countBefore, countAfter }
    );
  } finally {
    session.thaw(claude);
  }
}

/**
 * Legacy-unknown's repeat: a Send queued before the bridge's first snapshot of the transcript,
 * which no read has decided 30 s after it came: the bridge answers it transcript_unread and never
 * writes it, and holds no line of it; the card and row show the waiting line and the cannot-tell
 * text, with no hold and no count change, no "Failed:" headline and no Retry. The restart's own
 * read succeeds and leaves nothing owed, and every read fails from then on: after a read that
 * leaves a Send owed, a Send the journal proves new goes past it at its bound and is written.
 */
async function queuedBeforeSnapshot(ctx: RowContext, facts: Rec): Promise<void> {
  const part = "a Send queued before the first snapshot";
  const { session, view } = await ctx.anchored();
  let unblock: () => void = () => {};
  try {
    const countBefore = await ctx.dispatch.held(session.id);
    const restartedAt = await crashAndStart(session);
    const decided = await waitFor(
      "the restart's decision of the anchor",
      () => session.lines(/the restart [a-z ]*attempt \S+/, restartedAt)[0],
      10_000,
      50
    ).catch(() => undefined);
    unblock = blockReads(ctx, session);
    const premise = {
      decided: decided?.line,
      owed: session.lines(/the restart keeps attempt \S+ owed/, restartedAt).map((l) => l.line),
      snapshots: session
        .lines(/read \d+ bytes of the native transcript/, restartedAt)
        .map((l) => l.line),
    };
    facts.premise = premise;
    check(
      premise.owed.length === 0 && premise.snapshots.length === 0,
      `${part}: the restart's read leaves nothing owed, and no read of the native transcript loads a snapshot before the reads fail`,
      premise
    );
    await view.reload();
    const s = token("S");
    const sent = await view.send(
      `Legacy-unknown row S, before the first snapshot: reply with ${s}.`
    );
    const coded = await untold(ctx, sent.id, 90_000);
    await view.reload();
    await sleep(5_000);
    const shown = await shownOf(ctx, session, view, sent.id);
    const countAfter = await ctx.dispatch.held(session.id);
    await view.shot("queued-before-snapshot");
    Object.assign(facts, {
      sent,
      codedAt: coded,
      shown,
      countBefore,
      countAfter,
      handovers: handoversOf(session, sent.id).length,
    });
    check(
      coded !== undefined && facts.handovers === 0,
      `${part}: the bridge answers S transcript_unread and never writes it`,
      { codedAt: coded, handovers: facts.handovers }
    );
    check(
      showsCannotTell(shown) &&
        shown.attempt?.held_reason == null &&
        Number(countAfter.count ?? 0) === Number(countBefore.count ?? 0),
      `${part}: the card and row show the waiting line and the cannot-tell text, with no hold and no count change, no Failed: headline and no Retry`,
      { shown, countBefore, countAfter }
    );
  } finally {
    unblock();
  }
}

export async function legacyUnknown(ctx: RowContext): Promise<void> {
  await parts(ctx, [
    ["legacy-unknown", (facts) => legacyUnknownPart(ctx, facts)],
    ["queued-before-snapshot", (facts) => queuedBeforeSnapshot(ctx, facts)],
  ]);
}

// ---- E and H: a store fault during a turn -------------------------------------------------------

/**
 * E: the store is cut after the final response's record. S is handed over to a stopped Claude
 * Code and every read of the transcript fails, so no read takes S from its row; Claude Code is let
 * go, sends S's model request, and is stopped again; the stand-in's answer then reaches the
 * capture, which makes each of its records durable, the final one among them, before Claude Code
 * gets it. The store stops, and Claude Code is let go: its echo of S comes, and S's take cannot be
 * recorded. Within 30 s S's row shows "Held: the session's record of this message cannot be saved
 * yet" and the session line counts it; a reload keeps both, with no Retry and no Delivered; and
 * written is posted only once S's take is in the store.
 */
export async function heldCutFinal(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  let frozen: OwnedProcess | undefined = session.freeze();
  let unblock: () => void = () => {};
  try {
    const s = await personSend(ctx, session, view, "S", "Held row E, S", { kind: "hold" });
    unblock = blockReads(ctx, session);
    session.thaw(frozen);
    frozen = undefined;
    await waitFor("the stand-in to hold S's answer", () => ctx.provider.holding(s.token), 90_000);
    frozen = session.freeze();
    const request = ctx.provider.carrying(s.token)[0];
    ctx.provider.release(s.token);
    const final = await waitFor(
      "the final response's record of S's answer in the store's row",
      () =>
        durable(
          session,
          (record) =>
            record.kind === "response" &&
            record.final === true &&
            record.message_id === `msg_sr_${request?.seq}` &&
            record.capture_id === s.handover.capture_id
        ),
      30_000,
      100
    ).catch(() => undefined);
    const takenBefore = session
      .journalFile()
      .find((record) => record.kind === "take" && record.uuid === s.handover.uuid);
    ctx.facts.premise = { final, takenBefore };
    check(
      final !== undefined && takenBefore === undefined,
      "the final response's record of S is durable, and S is not taken, before the cut",
      ctx.facts.premise
    );
    ctx.store.set("down");
    const cutAt = Date.now();
    session.thaw(frozen);
    frozen = undefined;
    const waits = await waitFor(
      "S's take to wait for the journal",
      () =>
        session.lines(
          new RegExp(`the take of Envoy delivery ${String(s.handover.id)} waits for the journal`),
          cutAt
        )[0],
      60_000,
      100
    ).catch(() => undefined);
    const seen: Record<string, number | undefined> = {};
    const writtenWhileDown: unknown[] = [];
    const from = waits?.at ?? cutAt;
    while (Date.now() < from + 40_000 && !(seen.row && seen.line)) {
      const row = await view.rowOf(s.id);
      if (
        seen.row === undefined &&
        (row?.notices ?? []).some((notice) => notice.includes(RECORD_LINE))
      )
        seen.row = Date.now();
      const line = await view.sessionLine();
      if (seen.line === undefined && line !== null && ONE_RECORD_UNSAVED.includes(line))
        seen.line = Date.now();
      const attempt = await ctx.dispatch.latest(s.id);
      if (attempt?.write_receipt === "written") writtenWhileDown.push(attempt);
      await sleep(500);
    }
    await view.shot("held-e");
    await view.reload();
    const reloaded = await view
      .until(
        "S's row to show its held line after the reload",
        async () => {
          const row = await view.rowOf(s.id);
          return (row?.notices ?? []).some((notice) => notice.includes(RECORD_LINE))
            ? row
            : undefined;
        },
        30_000
      )
      .catch(() => view.rowOf(s.id));
    const reloadedLine = await view.sessionLine();
    Object.assign(ctx.facts, {
      s,
      cutAt,
      waits: waits?.line,
      seen,
      reloaded,
      reloadedLine,
      writtenWhileDown,
    });
    check(
      waits !== undefined && seen.row !== undefined && seen.row <= from + 30_000,
      "E: S's row shows that its record cannot be saved yet within 30 s of its take's wait",
      { waits: waits?.line, seen }
    );
    check(
      seen.line !== undefined && seen.line <= from + 30_000,
      "E: the session line counts S, held because its record cannot be saved, within 30 s",
      { seen, line: await view.sessionLine(), stored: await ctx.dispatch.held(session.id) }
    );
    check(
      (reloaded?.notices ?? []).some((notice) => notice.includes(RECORD_LINE)) &&
        reloadedLine !== null &&
        ONE_RECORD_UNSAVED.includes(reloadedLine) &&
        !retry(reloaded?.controls) &&
        !(reloaded?.text ?? "").includes("Delivered"),
      "E: a reload keeps the held line and the session line, with no Retry and no Delivered",
      { reloaded, reloadedLine }
    );
    unblock();
    ctx.store.set("pass");
    const restoredAt = Date.now();
    let takeInStore: number | undefined;
    const writtenAt = await waitFor(
      "S to read written once the store returns",
      async () => {
        if (
          takeInStore === undefined &&
          (await session.journalStore()).some(
            (record) => record.kind === "take" && record.uuid === s.handover.uuid
          )
        )
          takeInStore = Date.now();
        return (await ctx.dispatch.latest(s.id))?.write_receipt === "written"
          ? Date.now()
          : undefined;
      },
      180_000,
      250
    ).catch(() => undefined);
    const posts = writtenPosts(session, s.id);
    Object.assign(ctx.facts, { restoredAt, takeInStore, writtenAt, posts });
    check(
      writtenWhileDown.length === 0 &&
        takeInStore !== undefined &&
        writtenAt !== undefined &&
        posts.length >= 1 &&
        posts.every((post) => post.at >= (takeInStore as number) - 1_000),
      "E: written is posted only once S's take is in the store",
      { writtenWhileDown, takeInStore, writtenAt, posts }
    );
  } finally {
    if (frozen) session.thaw(frozen);
    unblock();
    ctx.store.set("pass");
  }
}

/**
 * H: a drain leaves an unresolved hold and its line in place. F stays undecided and owned after a
 * restart whose read of the main and subagent files fails (held undecided_input, beside the
 * cannot-be-told text of its owed line); G, past it, has its first answer held at the capture
 * while the store is stopped, so the session line reads output held beside F. Once the store
 * returns, G's output drains and G is written, while F's hold and its held line stay: the session
 * line reads "1 message held: the session has not confirmed whether it arrived".
 */
export async function heldDrainKeeps(ctx: RowContext): Promise<void> {
  const facts = ctx.facts;
  const owed = await owedSend(ctx, "H", facts);
  const { session, view, f } = owed;
  try {
    const g = await framePastOwed(ctx, owed, "H", facts, "Held row H, G past the owed F", {
      kind: "hold",
    });
    await waitFor("the stand-in to hold G's answer", () => ctx.provider.holding(g.token), 90_000);
    ctx.store.set("down");
    ctx.provider.release(g.token);
    const outputLine = await view
      .until(
        "the session line of output held",
        async () => {
          const line = await view.sessionLine();
          return line?.startsWith("Output held:") ? line : undefined;
        },
        45_000
      )
      .catch(() => undefined);
    await view.shot("held-h-output");
    ctx.store.set("pass");
    const writtenAt = await written(ctx, g.id);
    const drained = await view
      .until(
        "the session line to drop its output hold",
        async () => {
          const line = await view.sessionLine();
          return line !== null && !line.startsWith("Output held:") ? line : undefined;
        },
        60_000
      )
      .catch(() => undefined);
    await sleep(5_000);
    await view.reload();
    await sleep(5_000);
    const shown = await shownOf(ctx, session, view, f.id);
    const line = await view.sessionLine();
    const stored = await ctx.dispatch.held(session.id);
    await view.shot("held-h-drained");
    Object.assign(facts, { g, outputLine, writtenAt, drained, shown, line, stored });
    check(
      outputLine !== undefined,
      "H: G's output is held while the store is stopped, beside F's hold",
      { outputLine }
    );
    check(
      writtenAt !== undefined,
      "H: once the store returns, G's output drains and G is written",
      { writtenAt }
    );
    check(
      showsUndecided(shown) && line === ONE_UNDECIDED && Number(stored.count) === 1,
      "H: the drain leaves F's unresolved hold and its line in place: F's card and row keep the undecided input's held line, and the session line counts it",
      { shown, line, stored }
    );
  } finally {
    ctx.store.set("pass");
    owed.unblock();
  }
}
