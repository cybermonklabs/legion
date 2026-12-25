import { join } from "node:path";
import { AGENT_STREAM_INTERRUPT_ANSWER_MS } from "../../../packages/contracts/src/agent-stream";
import { openCard } from "./served-rows-held-kit";
import { killAndRestart } from "./served-rows-held-stop";
import type { RowContext } from "./served-rows-run";
import type { Session } from "./served-rows-session";
import { check, field, jsonLines, sleep, token, waitFor } from "./served-rows-stack";
import type { Delivery, LiveView, RowState, SentMessage } from "./served-rows-view";
import type { OwnedProcess } from "./session-recovery-host";

export type StopVariant = "writable" | "stall" | "rewrite" | "restart";

const STOP_HOOK_SECONDS = 8;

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

async function queueBehindStopHook(
  ctx: RowContext,
  session: Session,
  view: LiveView
): Promise<{ f: string; sentF: SentMessage; handover: Record<string, unknown> }> {
  const [w, f] = [token("W"), token("F")];
  await view.send(`Stop row W: reply with ${w}.`);
  await ctx.answeredAndDrawn(view, w);
  const sentF = await view.send(`Stop row F, queued in Claude Code: reply with ${f}.`);
  const handover = await waitFor(
    "F's handover record",
    () =>
      session
        .journalFile()
        .find((record) => record.kind === "handover" && record.message === sentF.id),
    60_000,
    100
  );
  await sleep(500);
  const premise = {
    taken: session.lines(new RegExp(`Envoy delivery ${String(handover.id)} is taken`)).length,
    userRows: session.userRows(f).length,
    requests: ctx.provider.carrying(f).length,
  };
  ctx.facts.premise = premise;
  check(
    premise.taken === 0 && premise.userRows === 0 && premise.requests === 0,
    "F waits in Claude Code's own queue at the press: handed over, not taken, no row, no model request",
    premise
  );
  return { f, sentF, handover };
}

async function stopQueued(ctx: RowContext, variant: StopVariant): Promise<void> {
  const { session, view } = await ctx.anchored({
    stopHookSeconds: STOP_HOOK_SECONDS,
    ...(variant === "stall" ? { claudeStdout: true } : {}),
    ...(variant === "rewrite"
      ? {
          seam: {
            name: "rewrite: a rewrite of the journal the seam bridge starts just before the press, its sync held until after the Stop's answer",
          },
        }
      : {}),
  });
  const turns = await session.watchTurns();
  const claudeBefore = session.claude();
  const { f, sentF } = await queueBehindStopHook(ctx, session, view);
  if (variant === "stall") ctx.store.set("stall");
  if (variant === "rewrite") {
    const asked = Date.now();
    const seamsFile = join(session.seamDir, "seams.jsonl");
    await session.seamMode("rewrite", "hold");
    const rewriting = await waitFor(
      "the rewrite of the journal to reach its held sync",
      () =>
        jsonLines(seamsFile).find(
          (event) =>
            event.event === "sync_held" && event.seam === "rewrite" && Number(event.at_ms) >= asked
        ),
      10_000
    ).catch(() => undefined);
    ctx.facts.rewriting = rewriting;
    if (!rewriting) await session.seamMode("rewrite", "pass");
    check(
      rewriting !== undefined,
      "a rewrite of the journal is in progress at the press, its sync held",
      jsonLines(seamsFile).filter((event) => Number(event.at_ms) >= asked)
    );
  }
  await view.until("the view to offer Stop", () => view.stopOffered(), 10_000);
  const stopPromise = view.stop();
  const pressedAt = Date.now();
  let restartedAt: number | undefined;
  if (variant === "restart") {
    await waitFor(
      "the bridge's answer to the Stop",
      () => bridgeAnswer(session, pressedAt),
      10_000,
      20
    );
    await stopPromise;
    restartedAt = await session.relaunch("bridge");
  }
  const stop = await stopPromise;
  const outcomeText = await view
    .until(
      'the view to show "The turn stopped."',
      async () =>
        (await view.stopOutcome())?.includes("The turn stopped.") ? Date.now() : undefined,
      10_000
    )
    .catch(() => undefined);
  const log = {
    durable: session.lines(/stop \S+ holds the records of its turn durable/, pressedAt)[0]?.at,
    pending: session.lines(/stop \S+ presses with the records of its turn pending/, pressedAt)[0]
      ?.at,
    cancel: session.lines(/stop \S+ cancels \S+, a frame Claude Code has not started/, pressedAt)[0]
      ?.at,
    settled: session.lines(
      /stop \S+ answers once the lines it settled from are acted on/,
      pressedAt
    )[0]?.at,
  };
  const faultEndedAt = variant === "stall" || variant === "rewrite" ? Date.now() : undefined;
  if (variant === "stall") ctx.store.set("pass");
  if (variant === "rewrite") await session.seamMode("rewrite", "pass");
  await sleep(30_000);
  const answer = bridgeAnswer(session, pressedAt);
  const turnEnded = turns.find(
    (report) =>
      !report.running &&
      report.at >= pressedAt &&
      (faultEndedAt === undefined || report.at < faultEndedAt)
  )?.at;
  const attempt = await ctx.dispatch.latest(sentF.id);
  const row = await view.rowOf(sentF.id);
  const ran = {
    requests: ctx.provider.reaching(f).length,
    userRows: session.userRows(f).length,
    handovers: session
      .journalFile()
      .filter((record) => record.kind === "handover" && record.message === sentF.id).length,
  };
  const n = token("N");
  await view.send(`Stop row N, the next message: reply with ${n}.`);
  const next = await ctx.answeredAndDrawn(view, n).catch(() => undefined);
  const claudeAfter = session.claude();
  await view.shot(`stop-${variant}`);
  const listed = field(stop.body, "withdrawn");
  const named = Array.isArray(listed) && listed.includes(sentF.id);
  ctx.facts.stop = stop;
  ctx.facts.log = log;
  ctx.facts.answer = answer;
  ctx.facts.pressedAt = pressedAt;
  ctx.facts.restartedAt = restartedAt;
  ctx.facts.faultEndedAt = faultEndedAt;
  ctx.facts.turnEnded = turnEnded;
  ctx.facts.outcomeText = outcomeText;
  ctx.facts.attempt = attempt;
  ctx.facts.row = row;
  ctx.facts.ran = ran;
  ctx.facts.next = next;
  ctx.facts.process = { before: claudeBefore, after: claudeAfter };
  check(
    stop.status === 200 &&
      field(stop.body, "outcome") === "stopped" &&
      stop.answeredAt - stop.pressedAt <= 4_000,
    "Dispatch gets the Stop's answer, stopped, within 4 s",
    stop
  );
  if (variant === "writable") {
    check(
      log.durable !== undefined && log.cancel !== undefined && log.durable <= log.cancel,
      "the Stop's records are durable before its cancel and interrupt go out",
      log
    );
    check(
      log.cancel !== undefined && log.cancel - pressedAt <= 1_000,
      "the cancel and the interrupt go out within 1 s of the press",
      { pressedAt, log }
    );
    check(
      named && attempt?.withdrawn_at != null && (row?.text ?? "").includes("Not run"),
      "the Stop names F, Dispatch sets its withdrawn_at, and its row says Not run",
      { named, attempt, row }
    );
  }
  if (variant === "stall" || variant === "rewrite") {
    check(
      log.pending !== undefined &&
        log.cancel !== undefined &&
        log.cancel - pressedAt >= 800 &&
        log.cancel - pressedAt <= 1_500,
      "the cancel and the interrupt go out 1 s after the press, with the Stop's records pending",
      { pressedAt, log }
    );
  }
  if (variant === "restart") {
    check(
      log.durable !== undefined && log.cancel !== undefined && log.durable <= log.cancel,
      "the Stop's records are durable before its cancel and interrupt go out",
      log
    );
    check(ran.handovers === 1, "after the restart F is not handed over again", ran);
  }
  const shown = [log.settled, turnEnded].filter((at): at is number => at !== undefined);
  const claudeEnded = shown.length > 0 ? Math.min(...shown) : undefined;
  const endedAt = variant === "restart" ? (restartedAt ?? claudeEnded) : claudeEnded;
  check(
    endedAt !== undefined && endedAt - pressedAt <= 2_000,
    "Claude Code's turn ends within 2 s of the press",
    { pressedAt, settled: log.settled, answer, turnEnded, faultEndedAt, restartedAt }
  );
  check(outcomeText !== undefined, 'the view shows "The turn stopped."', {
    shown: await view.stopOutcome(),
  });
  check(ran.requests === 0 && ran.userRows === 0, "F never runs", ran);
  check(
    next !== undefined && (variant === "restart" || claudeAfter?.pid === claudeBefore?.pid),
    "the next message works in the same session",
    { next, before: claudeBefore, after: claudeAfter }
  );
}

export async function stopWritable(ctx: RowContext): Promise<void> {
  await stopQueued(ctx, "writable");
}

export async function stopStall(ctx: RowContext): Promise<void> {
  await stopQueued(ctx, "stall");
}

export async function stopRewrite(ctx: RowContext): Promise<void> {
  await stopQueued(ctx, "rewrite");
}

export async function stopRestart(ctx: RowContext): Promise<void> {
  await stopQueued(ctx, "restart");
}

const ANSWER_HELD = {
  name: "answer: a stop's answer held as the bridge comes to give it, so the kill lands between the stop's cancel and its answer",
};

export async function stopRestartBeforeAnswer(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored({
    stopHookSeconds: STOP_HOOK_SECONDS,
    seam: ANSWER_HELD,
  });
  const { f, sentF, handover } = await queueBehindStopHook(ctx, session, view);
  await session.seamMode("answer", "hold");
  await view.until("the view to offer Stop", () => view.stopOffered(), 10_000);
  const answered = view.stop();
  const pressedAt = Date.now();
  const seams = join(session.seamDir, "seams.jsonl");
  const heldAt = await waitFor(
    "the seam bridge to hold the bridge's answer to the Stop",
    () =>
      jsonLines(seams).find(
        (event) =>
          event.event === "held" && event.seam === "answer" && Number(event.at_ms) >= pressedAt
      )?.at_ms,
    10_000,
    20
  ).catch(() => undefined);
  const log = {
    durable: session.lines(/stop \S+ holds the records of its turn durable/, pressedAt)[0]?.at,
    cancel: session.lines(/stop \S+ cancels \S+, a frame Claude Code has not started/, pressedAt)[0]
      ?.at,
    held: heldAt === undefined ? undefined : Number(heldAt),
    answer: bridgeAnswer(session, pressedAt),
  };
  const restartedAt = await killAndRestart(session, () => session.seamMode("answer", "pass"));
  const stop = await answered;
  const outcome = await view
    .until("the view to say what came of the Stop", () => view.stopOutcome(), 10_000)
    .catch(() => null);
  await view.reload();
  const lateAt = await view
    .until(
      "F's card to show the late withdrawal",
      async () =>
        (await view.rowOf(sentF.id))?.notices.some((notice) =>
          notice.includes("the Legion bridge withdrew it")
        )
          ? Date.now()
          : undefined,
      120_000
    )
    .catch(() => undefined);
  await view.shot("stop-restart-before-answer");
  const decision = new RegExp(
    `the restart (takes|withdraws|keeps|leaves|hands) attempt ${String(handover.uuid)}`
  );
  const restart = await waitFor(
    "the restart's decision of F",
    () => {
      const lines = session.lines(decision, restartedAt).map((line) => line.line);
      return lines.length > 0 ? lines : undefined;
    },
    120_000,
    200
  ).catch((): string[] => []);
  const withdrawal = session
    .journalFile()
    .find(
      (record) =>
        record.kind === "withdrawn" && record.message === sentF.id && record.provisional !== true
    );
  const attempt = await ctx.dispatch.latest(sentF.id);
  const row = await view.rowOf(sentF.id);
  const error = attempt?.error ?? "";
  const shown = (row?.notices ?? []).filter(
    (notice) => error !== "" && notice.includes(`Failed: ${error}`)
  ).length;
  const ran = {
    requests: ctx.provider.reaching(f).length,
    userRows: session.userRows(f).length,
    handovers: session
      .journalFile()
      .filter((record) => record.kind === "handover" && record.message === sentF.id).length,
  };
  const crash = crashAnswer(stop);
  Object.assign(ctx.facts, {
    pressedAt,
    log,
    restartedAt,
    stop,
    answeredBy: crash?.by,
    outcome,
    lateAt,
    restart,
    withdrawal,
    attempt,
    row,
    shown,
    ran,
  });
  check(
    log.durable !== undefined &&
      log.cancel !== undefined &&
      log.held !== undefined &&
      log.durable <= log.cancel &&
      log.cancel <= log.held &&
      log.answer === undefined,
    "the bridge dies between the Stop's cancel and its answer: its records are durable before its cancel, and the seam holds its answer, which no line of the bridge gives before the kill",
    log
  );
  const words = crash?.by === "route-wait-end" ? [crash.shown, TURN_ENDED_SHOWN] : [crash?.shown];
  check(
    crash !== undefined && outcome !== null && words.includes(outcome),
    `Dispatch answers the Stop as one it could not confirm: cannot_stop where the plugin's rejection on the bridge's socket closing came before claude-envoy ended with the killed bridge, or 409 AGENT_NO_ANSWER with cause timeout at the end of its ${AGENT_STREAM_INTERRUPT_ANSWER_MS / 1000} s route wait; the view shows that answer's words, or "${TURN_ENDED_SHOWN}" for the no-answer once it has seen the restarted session's turn, never "The turn stopped."`,
    { stop, answeredBy: crash?.by, outcome }
  );
  check(
    restart.some((line) =>
      /hands attempt \S+ over no more: the journal holds that a stop withdrew its Send|withdraws attempt \S+, which a stop targeted/.test(
        line
      )
    ) && withdrawal !== undefined,
    "the restarted bridge withdraws F for good: the journal holds the Stop's withdrawal of F",
    { restart, withdrawal }
  );
  check(
    attempt?.state === "failed" &&
      LATE_WITHDRAWAL.test(error) &&
      shown === 1 &&
      !(row?.text ?? "").includes("Delivered"),
    `F's card shows "Failed: Claude Code did not run this message: the Legion bridge withdrew it (…). Send it again to run it." once and never Delivered`,
    { attempt, row }
  );
  check(
    ran.requests === 0 && ran.userRows === 0 && ran.handovers === 1,
    "F is not handed over again after the restart and never runs",
    ran
  );
}

interface FrozenStop {
  stop: Awaited<ReturnType<LiveView["stop"]>>;
  answer: BridgeAnswer | undefined;
  gaveBack: string | undefined;
  outcome: string | null;
}

async function frozenStop(session: Session, view: LiveView, name: string): Promise<FrozenStop> {
  await view.until("the view to offer Stop", () => view.stopOffered(), 30_000);
  const claude = session.freeze();
  try {
    return await pressFrozen(session, view, name);
  } finally {
    session.thaw(claude);
  }
}

async function pressFrozen(session: Session, view: LiveView, name: string): Promise<FrozenStop> {
  const stop = await view.stop();
  const answer = await waitFor(
    "the bridge's answer to the Stop",
    () => bridgeAnswer(session, stop.pressedAt),
    30_000,
    100
  ).catch(() => undefined);
  await sleep(4000);
  const outcome = await view.stopOutcome();
  await view.shot(name);
  const gaveBack = session.lines(
    /stop \S+ did not take: it gives back the \d+ lines/,
    stop.pressedAt
  )[0]?.line;
  return { stop, answer, gaveBack, outcome };
}

function checkFrozenStop(part: string, frozen: FrozenStop): void {
  check(
    frozen.answer?.outcome === "not_taken" &&
      frozen.answer.withdrew === "[]" &&
      frozen.answer.ms >= 3_500 &&
      frozen.answer.ms <= 4_500,
    `${part}: the bridge answers not_taken at the Stop's 4 s bound, naming nothing`,
    frozen.answer
  );
  check(
    frozen.stop.status === 200 && field(frozen.stop.body, "outcome") === "cannot_stop",
    `${part}: Dispatch's answer to the Stop is that it could not stop the turn`,
    frozen.stop
  );
  check(
    frozen.outcome !== null && !frozen.outcome.includes("The turn stopped."),
    `${part}: the view shows the Stop as one that could not stop, never "The turn stopped."`,
    { outcome: frozen.outcome }
  );
}

export async function stopFrozen(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const [f, g, h] = [token("F"), token("G"), token("H")];
  ctx.provider.plan(f, { kind: "hold" });
  const sentF = await view.send(`Stop row S6 F: reply with ${f}.`);
  await waitFor("the stand-in to hold F's answer", () => ctx.provider.holding(f), 90_000);
  const sentG = await view.send(`Stop row S6 G: reply with ${g}.`);
  await sleep(1000);
  const sentH = await view.send(`Stop row S6 H: reply with ${h}.`);
  await sleep(2000);
  const held = await frozenStop(session, view, "stop-frozen-held");
  await ctx.capture(view, "stop-could-not-stop", {
    stop: String(field(held.stop.body, "reason") ?? "This session could not stop the turn."),
  });
  const heldAttempts = await Promise.all([sentG, sentH].map((s) => ctx.dispatch.latest(s.id)));
  ctx.provider.release(f);
  await waitFor(
    "G and H to run",
    () => [g, h].every((t) => session.userRows(t).length > 0),
    180_000,
    500
  ).catch(() => {});
  await sleep(5000);
  const rows = [g, h].map((t) => session.userRows(t).length);
  const order = [g, h].map((t) => rowIndex(session, t));
  const ranAttempts = await Promise.all([sentG, sentH].map((s) => ctx.dispatch.latest(s.id)));

  const n = token("N");
  ctx.provider.plan(n, { kind: "hold" });
  await view.send(`Stop row S6 N, with nothing held: reply with ${n}.`);
  await waitFor("the stand-in to hold N's answer", () => ctx.provider.holding(n), 90_000);
  const alone = await frozenStop(session, view, "stop-frozen-alone");
  ctx.provider.release(n);

  ctx.facts.sentF = sentF;
  ctx.facts.held = held;
  ctx.facts.heldAttempts = heldAttempts;
  ctx.facts.rows = rows;
  ctx.facts.order = order;
  ctx.facts.ranAttempts = ranAttempts;
  ctx.facts.alone = alone;
  checkFrozenStop("with G and H held", held);
  check(
    [...heldAttempts, ...ranAttempts].every((attempt) => attempt?.withdrawn_at == null),
    "G and H are never withdrawn",
    { heldAttempts, ranAttempts }
  );
  check(
    rows.every((count) => count === 1),
    "once Claude Code runs again, G and H run once each",
    {
      rows,
    }
  );
  check(
    (order[0] as number) >= 0 && (order[0] as number) < (order[1] as number),
    "G and H run in their order",
    { order }
  );
  checkFrozenStop("with nothing held", alone);
}

interface RowSend {
  name: string;
  id: string;
  token: string;
}

interface HeldAtPress {
  target: RowSend;
  handover: Record<string, unknown> | undefined;
  behind: RowSend[];
  premise: { holds: boolean; assertion: string; facts: Record<string, unknown> };
  claude: OwnedProcess;
  restore: () => void;
}

const SAVED_LINE_ROWS = [
  "TestAStopWhileAFrameWithNoStateIsUndecidedGivesBackTheSendSavedBehindIt",
  "TestABoundDurableStopGivesBackEveryKindOfLineInItsQueue",
  "TestALineOfASendAStopHoldsWaitsForTheStopsOutcome",
  "TestARewriteDuringAStopsWaitKeepsTheSendItGivesBack",
  "TestARestartAfterACrashDuringAStopsWaitConfirmsItsWithdrawals",
];

const WITHDRAWN = /Not run|withdrew/;

const LATE_WITHDRAWAL =
  /^Claude Code did not run this message: the Legion bridge withdrew it \(withdrawn by a stop of turn \S+\)\. Send it again to run it\.$/;

const LATE_WORDS = "the Legion bridge withdrew it";

const NO_ANSWER_SHOWN = "The session did not answer. The turn may still stop.";
const TURN_ENDED_SHOWN = "The turn has ended.";

const SOCKET_CLOSED = /closed before it answered/;

interface CrashAnswer {
  by: "route-wait-end" | "socket-close";
  shown: string;
}

function crashAnswer(
  stop: FrozenStop["stop"] | { error: string } | undefined
): CrashAnswer | undefined {
  if (stop === undefined || !("status" in stop)) return undefined;
  const ms = stop.answeredAt - stop.pressedAt;
  if (
    stop.status === 409 &&
    field(stop.body, "code") === "AGENT_NO_ANSWER" &&
    field(stop.body, "cause") === "timeout" &&
    ms >= AGENT_STREAM_INTERRUPT_ANSWER_MS - 50 &&
    ms <= AGENT_STREAM_INTERRUPT_ANSWER_MS + 2_000
  )
    return { by: "route-wait-end", shown: NO_ANSWER_SHOWN };
  const reason = field(stop.body, "reason");
  if (
    stop.status === 200 &&
    field(stop.body, "outcome") === "cannot_stop" &&
    typeof reason === "string" &&
    SOCKET_CLOSED.test(reason)
  )
    return { by: "socket-close", shown: reason };
  return undefined;
}

function names(sends: RowSend[]): string {
  const all = sends.map((send) => send.name);
  return all.length < 2 ? all.join("") : `${all.slice(0, -1).join(", ")} and ${all.at(-1)}`;
}

function rowIndex(session: Session, token: string): number {
  return session
    .transcript()
    .findIndex((row) => row.type === "user" && !row.isMeta && JSON.stringify(row).includes(token));
}

interface WithdrawnReads {
  reads: number;
  withdrawn: { at: number; send: string; text: string }[];
}

function watchWithdrawn(view: LiveView, sends: RowSend[]): { end: () => Promise<WithdrawnReads> } {
  const withdrawn: WithdrawnReads["withdrawn"] = [];
  let reads = 0;
  let open = true;
  const loop = (async () => {
    while (open) {
      for (const send of sends) {
        const row = await view.rowOf(send.id).catch(() => undefined);
        if (row && WITHDRAWN.test(row.text))
          withdrawn.push({ at: Date.now(), send: send.name, text: row.text });
      }
      reads++;
      await sleep(500);
    }
  })();
  return {
    end: async () => {
      open = false;
      await loop;
      return { reads, withdrawn };
    },
  };
}

interface OutcomeRead {
  at: number;
  text: string | null;
}

function watchStopOutcome(view: LiveView): { end: () => Promise<OutcomeRead[]> } {
  const reads: OutcomeRead[] = [];
  let open = true;
  const read = async () => {
    const text = await view.stopOutcome().catch(() => undefined);
    if (text !== undefined && (reads.length === 0 || reads.at(-1)?.text !== text))
      reads.push({ at: Date.now(), text });
  };
  const loop = (async () => {
    while (open) {
      await read();
      await sleep(100);
    }
  })();
  return {
    end: async () => {
      open = false;
      await loop;
      await read();
      return reads;
    },
  };
}

async function undecidedAhead(
  view: LiveView,
  session: Session,
  suffix: string
): Promise<HeldAtPress> {
  const restore = session.unreadableTranscript();
  const claude = session.freeze();
  try {
    const [f, g, h] = [token(`F${suffix}`), token(`G${suffix}`), token(`H${suffix}`)];
    const sentF = await view.send(`Stop row bound-durable F${suffix}: reply with ${f}.`);
    await sleep(Math.max(0, sentF.answeredAt + 1000 - Date.now()));
    const sentG = await view.send(`Stop row bound-durable G${suffix}: reply with ${g}.`);
    await sleep(Math.max(0, sentF.answeredAt + 4000 - Date.now()));
    const sentH = await view.send(`Stop row bound-durable H${suffix}: reply with ${h}.`);
    await sleep(Math.max(0, sentH.answeredAt + 3000 - Date.now()));
    await view.until("the view to offer Stop", () => view.stopOffered(), 10_000);
    const journal = session.journalFile();
    const handover = journal.find(
      (record) => record.kind === "handover" && record.message === sentF.id
    );
    const behind = [
      { name: `G${suffix}`, id: sentG.id, token: g },
      { name: `H${suffix}`, id: sentH.id, token: h },
    ];
    const read = new Set(
      session
        .lines(/Envoy delivery \S+ waits/, sentG.clickedAt)
        .map((line) => line.line.match(/Envoy delivery (\S+) waits/)?.[1])
        .filter((id) => id !== undefined && id !== handover?.id)
    );
    const facts = {
      handover,
      taken:
        handover === undefined
          ? 0
          : session.lines(new RegExp(`Envoy delivery ${String(handover.id)} is taken`)).length,
      readBehind: [...read],
      behindRecords: journal.filter((record) => behind.some((send) => record.message === send.id)),
    };
    return {
      target: { name: `F${suffix}`, id: sentF.id, token: f },
      handover,
      behind,
      premise: {
        holds:
          handover !== undefined &&
          facts.taken === 0 &&
          read.size >= 2 &&
          facts.behindRecords.length === 0,
        assertion: `at the press F${suffix}, handed over to the frozen Claude Code, has no take, and G${suffix} and H${suffix} wait behind it in the bridge's queue, neither handed over nor saved`,
        facts,
      },
      claude,
      restore,
    };
  } catch (error) {
    session.thaw(claude);
    restore();
    throw error;
  }
}

async function queuedInClaude(
  ctx: RowContext,
  view: LiveView,
  session: Session,
  suffix: string
): Promise<HeldAtPress> {
  const [w, g, h] = [token(`W${suffix}`), token(`G${suffix}`), token(`H${suffix}`)];
  await view.send(`Stop row bound-durable-intent W${suffix}: reply with ${w}.`);
  await ctx.answeredAndDrawn(view, w);
  const sentG = await view.send(
    `Stop row bound-durable-intent G${suffix}, queued in Claude Code: reply with ${g}.`
  );
  const sentH = await view.send(
    `Stop row bound-durable-intent H${suffix}, sent behind G${suffix}: reply with ${h}.`
  );
  const handover = await waitFor(
    `G${suffix}'s handover record`,
    () =>
      session
        .journalFile()
        .find((record) => record.kind === "handover" && record.message === sentG.id),
    60_000,
    100
  );
  await sleep(500);
  const claude = session.freeze();
  try {
    const facts = {
      handover,
      taken: session.lines(new RegExp(`Envoy delivery ${String(handover.id)} is taken`)).length,
      userRows: session.userRows(g).length,
      requests: ctx.provider.carrying(g).length,
      behindRecords: session.journalFile().filter((record) => record.message === sentH.id),
    };
    await view.until("the view to offer Stop", () => view.stopOffered(), 10_000);
    return {
      target: { name: `G${suffix}`, id: sentG.id, token: g },
      handover,
      behind: [{ name: `H${suffix}`, id: sentH.id, token: h }],
      premise: {
        holds:
          facts.taken === 0 &&
          facts.userRows === 0 &&
          facts.requests === 0 &&
          facts.behindRecords.length === 0,
        assertion: `at the press G${suffix} waits in Claude Code's own queue, handed over, not taken, with no row and no model request, and H${suffix} waits behind it, not handed over`,
        facts,
      },
      claude,
      restore: () => {},
    };
  } catch (error) {
    session.thaw(claude);
    throw error;
  }
}

async function killOnceReleased(
  ctx: RowContext,
  session: Session,
  view: LiveView,
  held: HeldAtPress,
  name: string
): Promise<void> {
  const facts: Record<string, unknown> = { premise: held.premise.facts };
  ctx.facts.kill = facts;
  const all = [held.target, ...held.behind];
  const before = watchWithdrawn(view, all);
  let frozen: OwnedProcess | undefined = held.claude;
  let restored = false;
  try {
    const pressed = await pressFrozen(session, view, `${name}-not-taken`);
    const durableAt = session.lines(
      /stop \S+ holds the records of its turn durable/,
      pressed.stop.pressedAt
    )[0]?.at;
    const isReleased = (record: Record<string, unknown>) =>
      record.kind === "released" &&
      record.id === held.handover?.id &&
      record.uuid === held.handover?.uuid;
    const intent = session
      .journalFile()
      .find((record) => record.kind === "stop_target" && record.message === held.target.id);
    const released = await waitFor(
      `the released record of ${held.target.name}'s attempt in the journal's file and the store's row`,
      async () =>
        (await session.journalStore()).some(isReleased)
          ? session.journalFile().find(isReleased)
          : undefined,
      15_000,
      200
    ).catch(() => undefined);
    await sleep(3_000);
    const cards = await before.end();
    const journal = session.journalFile();
    const heldBack = Object.fromEntries(
      held.behind.map((send) => [
        send.name,
        journal.filter(
          (record) =>
            record.message === send.id &&
            (record.kind === "handover" || record.kind === "withdrawn")
        ),
      ])
    );
    const attempts = await Promise.all(all.map((send) => ctx.dispatch.latest(send.id)));
    const gave = pressed.gaveBack?.match(
      /gives back the (\d+) lines it took out of the queue and drops its (\d+) intents/
    );
    Object.assign(facts, { pressed, durableAt, intent, released, heldBack, cards, attempts });
    check(held.premise.holds, held.premise.assertion, held.premise.facts);
    checkFrozenStop("the Stop", pressed);
    check(
      gave?.[1] === "0" &&
        gave[2] === "1" &&
        durableAt !== undefined &&
        intent !== undefined &&
        released !== undefined,
      `the Stop took ${held.target.name} out by its intent, durable before its press, and gave it back at its bound: its give-back line reads 0 lines and 1 intents, and the journal's file and the store's row hold the released record of ${held.target.name}'s attempt`,
      { gaveBack: pressed.gaveBack, durableAt, intent, released }
    );
    check(
      Object.values(heldBack).every((records) => records.length === 0),
      `the pending Stop holds ${names(held.behind)} back: the journal holds no handover and no withdrawal of ${names(held.behind)} before the kill`,
      heldBack
    );
    check(
      cards.withdrawn.length === 0 &&
        attempts.every((a) => a?.withdrawn_at == null && !WITHDRAWN.test(a?.error ?? "")),
      `while the Stop waits and after its not_taken answer, no card of ${names(all)} reads withdrawn`,
      { cards, attempts }
    );
    held.restore();
    restored = true;
    facts.killedAt = Date.now();
    await session.relaunch("crash");
    frozen = undefined;
  } finally {
    await before.end();
    if (frozen) session.thaw(frozen);
    if (!restored) held.restore();
  }
  await view.reload();
  const after = watchWithdrawn(view, all);
  let cards: WithdrawnReads;
  try {
    await waitFor(
      `${names(all)} to run after the restart`,
      () => all.every((send) => session.userRows(send.token).length > 0),
      180_000,
      500
    ).catch(() => {});
    await sleep(5_000);
  } finally {
    cards = await after.end();
  }
  await view.shot(`${name}-after-kill`);
  const rows = all.map((send) => session.userRows(send.token).length);
  const order = all.map((send) => rowIndex(session, send.token));
  const attempts = await Promise.all(all.map((send) => ctx.dispatch.latest(send.id)));
  Object.assign(facts, { rows, order, cardsAfter: cards, attemptsAfter: attempts });
  check(
    rows.every((count) => count === 1) &&
      order.every((at, i) => at >= 0 && (i === 0 || at > (order[i - 1] as number))),
    `after a kill once the released record is durable, ${names(all)} each run once, in their order`,
    { rows, order }
  );
  check(
    cards.withdrawn.length === 0 &&
      attempts.every((a) => a?.withdrawn_at == null && !WITHDRAWN.test(a?.error ?? "")),
    `after the restart no card of ${names(all)} reads withdrawn`,
    { cards, attempts }
  );
}

async function crashBeforeOutcome(
  ctx: RowContext,
  session: Session,
  view: LiveView,
  held: HeldAtPress,
  name: string
): Promise<void> {
  const facts: Record<string, unknown> = { premise: held.premise.facts };
  ctx.facts.crash = facts;
  const target = held.target;
  let frozen: OwnedProcess | undefined = held.claude;
  let restored = false;
  let stop: FrozenStop["stop"] | { error: string } | undefined;
  let answerShown: string | null = null;
  const answer = view.stop().catch((error: unknown) => ({ error: String(error) }));
  const pressedAt = Date.now();
  const outcomes = watchStopOutcome(view);
  let shownReads: OutcomeRead[];
  try {
    try {
      const recordedAt = await waitFor(
        "the Stop's records of its turn durable",
        () => session.lines(/stop \S+ holds the records of its turn durable/, pressedAt)[0]?.at,
        3_000,
        20
      ).catch(() => undefined);
      const intentDurable = await waitFor(
        `the Stop's intent for ${target.name} in the journal's file and the store's row`,
        async () => {
          const isIntent = (record: Record<string, unknown>) =>
            record.kind === "stop_target" && record.message === target.id;
          return (
            session.journalFile().some(isIntent) && (await session.journalStore()).some(isIntent)
          );
        },
        1_000,
        50
      ).catch(() => false);
      const crashAt = Date.now();
      const bridge = {
        answer: bridgeAnswer(session, pressedAt),
        gaveBack: session.lines(/stop \S+ did not take: it gives back/, pressedAt)[0]?.line,
      };
      Object.assign(facts, { pressedAt, recordedAt, intentDurable, crashAt, bridge });
      check(held.premise.holds, held.premise.assertion, held.premise.facts);
      check(
        recordedAt !== undefined &&
          intentDurable &&
          crashAt - pressedAt <= 3_500 &&
          bridge.answer === undefined &&
          bridge.gaveBack === undefined,
        `the crash comes before the Stop's bound, once the records of its turn, its intent for ${target.name} among them, are durable in the journal's file and the store's row, and before any answer of the bridge`,
        { pressedAt, recordedAt, intentDurable, crashAt, bridge }
      );
      held.restore();
      restored = true;
      await session.crash();
      frozen = undefined;
      stop = await answer;
      answerShown = await view
        .until("the view to show Dispatch's answer to the Stop", () => view.stopOutcome(), 10_000)
        .catch(() => null);
    } finally {
      if (frozen) session.thaw(frozen);
      if (!restored) held.restore();
    }
    const restartedAt = Date.now();
    facts.restartedAt = restartedAt;
    session.launch();
    await session.registered(120_000, restartedAt);
    await waitFor(
      `${names(held.behind)} to run after the restart`,
      () => held.behind.every((send) => session.userRows(send.token).length > 0),
      180_000,
      500
    ).catch(() => {});
    if (crashAnswer(stop)?.by === "route-wait-end")
      await view
        .until(
          `the view to read "${TURN_ENDED_SHOWN}" once it has seen a later turn`,
          async () => (await view.stopOutcome()) === TURN_ENDED_SHOWN,
          30_000
        )
        .catch(() => {});
  } finally {
    shownReads = await outcomes.end();
  }
  await view.shot(`${name}-crashed`);
  await view.reload();
  const lateAt = await view
    .until(
      `${target.name}'s card to show the late withdrawal`,
      async () =>
        (await view.rowOf(target.id))?.notices.some((notice) => notice.includes(LATE_WORDS))
          ? Date.now()
          : undefined,
      120_000
    )
    .catch(() => undefined);
  await sleep(5_000);
  await view.shot(`${name}-after-crash`);
  const withdrawal = session
    .journalFile()
    .find(
      (record) =>
        record.kind === "withdrawn" && record.message === target.id && record.provisional !== true
    );
  const attempt = await ctx.dispatch.latest(target.id);
  const row = await view.rowOf(target.id);
  const error = attempt?.error ?? "";
  const shown = (row?.notices ?? []).filter(
    (notice) => error !== "" && notice.includes(`Failed: ${error}`)
  ).length;
  const lateShown = (await view.rows(target.token)).reduce(
    (count, each) => count + each.text.split(LATE_WORDS).length - 1,
    0
  );
  const ran = {
    requests: ctx.provider.reaching(target.token).length,
    userRows: session.userRows(target.token).length,
    handovers: session
      .journalFile()
      .filter((record) => record.kind === "handover" && record.message === target.id).length,
  };
  const rows = held.behind.map((send) => session.userRows(send.token).length);
  const order = held.behind.map((send) => rowIndex(session, send.token));
  const crash = crashAnswer(stop);
  const texts = shownReads
    .map((read) => read.text)
    .filter((text): text is string => text !== null)
    .filter((text, i, all) => i === 0 || text !== all[i - 1]);
  const expected =
    crash?.by === "socket-close" ? [crash.shown] : [NO_ANSWER_SHOWN, TURN_ENDED_SHOWN];
  Object.assign(facts, {
    stop,
    answeredBy: crash?.by,
    answerShown,
    shownReads,
    lateAt,
    withdrawal,
    restart: session.lines(/the restart (withdraws|hands|leaves|keeps) attempt/).map((l) => l.line),
    attempt,
    row,
    shown,
    lateShown,
    ran,
    rows,
    order,
  });
  check(
    crash !== undefined,
    `Dispatch answers the Stop as one it could not confirm: 409 AGENT_NO_ANSWER with cause timeout at the end of its ${AGENT_STREAM_INTERRUPT_ANSWER_MS / 1000} s route wait, or cannot_stop where the plugin's rejection on the bridge's socket closing came before its own kill`,
    { stop }
  );
  check(
    answerShown === crash?.shown &&
      texts.length === expected.length &&
      texts.every((text, i) => text === expected[i]),
    `the view shows Dispatch's answer, "${NO_ANSWER_SHOWN}" or the plugin's reason, never "The turn stopped.", and once it has seen a later turn the no-answer words read "${TURN_ENDED_SHOWN}"`,
    { answeredBy: crash?.by, answerShown, shownReads }
  );
  check(
    withdrawal !== undefined,
    `after the restart the Stop's withdrawal stands: the journal holds the bridge's withdrawal of ${target.name}, made for good`,
    { withdrawal, restart: facts.restart }
  );
  check(
    attempt?.state === "failed" &&
      LATE_WITHDRAWAL.test(error) &&
      shown === 1 &&
      lateShown === 1 &&
      !(row?.text ?? "").includes("Delivered"),
    `${target.name}'s card shows "Failed: Claude Code did not run this message: the Legion bridge withdrew it (…). Send it again to run it." once, the view shows those words nowhere else, the card never reads Delivered, and Dispatch fails its attempt with those words`,
    { attempt, row, lateShown }
  );
  check(
    ran.requests === 0 && ran.userRows === 0 && ran.handovers === 1,
    `${target.name} is not handed over again after the restart and never runs`,
    ran
  );
  check(
    rows.every((count) => count === 1) &&
      order.every((at, i) => at >= 0 && (i === 0 || at > (order[i - 1] as number))),
    `after the restart ${names(held.behind)} each run once, in their order`,
    { rows, order }
  );
}

export async function stopBoundDurable(ctx: RowContext): Promise<void> {
  ctx.facts.savedLineRows = SAVED_LINE_ROWS;
  ctx.record.emit({
    kind: "row-elsewhere",
    row: ctx.row,
    pin: ctx.pin,
    clause:
      "a Stop with no result by its bound gives back the lines saved behind an undecided input that it took out, across a kill once its released record is durable and a crash before its outcome",
    tests: "packages/daemon/internal/claudebridge",
    rows: SAVED_LINE_ROWS,
  });
  const { session, view } = await ctx.anchored();
  await killOnceReleased(
    ctx,
    session,
    view,
    await undecidedAhead(view, session, ""),
    "bound-durable"
  );
  await crashBeforeOutcome(
    ctx,
    session,
    view,
    await undecidedAhead(view, session, "2"),
    "bound-durable"
  );
}

export async function stopBoundDurableIntent(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored({ stopHookSeconds: STOP_HOOK_SECONDS });
  await killOnceReleased(
    ctx,
    session,
    view,
    await queuedInClaude(ctx, view, session, ""),
    "bound-durable-intent"
  );
  await crashBeforeOutcome(
    ctx,
    session,
    view,
    await queuedInClaude(ctx, view, session, "2"),
    "bound-durable-intent"
  );
}

const CANCEL_ANSWERED =
  /Claude Code answered legion-cancel-\d+ of (\S+): \S+, cancelled (true|false)/;

const WITHDRAWN_CARD = "A stop withdrew this message before it ran.";

interface StoppedSend {
  uuid: string | undefined;
  named: boolean;
  intent: Record<string, unknown> | undefined;
  cancel: number | undefined;
  answer: boolean | undefined;
  withdrawal: Record<string, unknown> | undefined;
  take: Record<string, unknown> | undefined;
  attempt: Delivery | undefined;
  row: RowState | undefined;
  card: string | undefined;
  rows: number;
  requests: number;
}

function namedWithdrawn(send: StoppedSend): boolean {
  return (
    send.named &&
    send.withdrawal !== undefined &&
    send.attempt?.withdrawn_at != null &&
    (send.card ?? "").split(WITHDRAWN_CARD).length === 2 &&
    (send.row?.text ?? "").includes("Not run")
  );
}

export async function stopPastUndecided(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const turns = await session.watchTurns();
  const claudeBefore = session.claude();
  const [f, g, h] = [token("F"), token("G"), token("H")];
  const restore = session.unreadableTranscript();
  let frozen: OwnedProcess | undefined;
  let readable = false;
  const thaw = () => {
    if (!readable) {
      restore();
      readable = true;
    }
    if (frozen) session.thaw(frozen);
    frozen = undefined;
  };
  try {
    frozen = session.freeze();
    const sentF = await view.send(`Stop row past-undecided F: reply with ${f}.`);
    await sleep(Math.max(0, sentF.answeredAt + 1000 - Date.now()));
    const sentG = await view.send(`Stop row past-undecided G: reply with ${g}.`);
    await sleep(Math.max(0, sentF.answeredAt + 4000 - Date.now()));
    const sentH = await view.send(`Stop row past-undecided H: reply with ${h}.`);
    const handoverOf = (send: SentMessage) =>
      session
        .journalFile()
        .find((record) => record.kind === "handover" && record.message === send.id);
    const passed = await waitFor(
      "F's undecided record, and G's handover past F",
      () => {
        const handoverF = handoverOf(sentF);
        const undecidedF = session
          .journalFile()
          .find((record) => record.kind === "undecided" && record.uuid === handoverF?.uuid);
        const handoverG = handoverOf(sentG);
        return handoverF && undecidedF && handoverG
          ? { handoverF, undecidedF, handoverG }
          : undefined;
      },
      90_000,
      200
    ).catch(() => undefined);
    const at = (record: Record<string, unknown> | undefined) =>
      record === undefined ? undefined : Date.parse(String(record.at));
    const handedAt = at(passed?.handoverF);
    const gHandedAt = at(passed?.handoverG);
    const pressAt =
      handedAt !== undefined && gHandedAt !== undefined
        ? Math.max(handedAt + 32_000, gHandedAt + 1_000)
        : undefined;
    const premise = {
      handedAt,
      undecidedAt: at(passed?.undecidedF),
      gHandedAt,
      pressAt,
      takes: [passed?.handoverF, passed?.handoverG].map((record) =>
        record === undefined
          ? undefined
          : session.lines(new RegExp(`Envoy delivery ${String(record.id)} is taken`)).length
      ),
      hHandedOver: handoverOf(sentH) !== undefined,
    };
    ctx.facts.premise = premise;
    check(
      handedAt !== undefined &&
        gHandedAt !== undefined &&
        pressAt !== undefined &&
        premise.undecidedAt !== undefined &&
        gHandedAt >= premise.undecidedAt &&
        pressAt - handedAt <= 36_000 &&
        premise.takes.every((taken) => taken === 0) &&
        !premise.hHandedOver,
      "at the press F, handed over to the frozen Claude Code, is undecided at its bound, G is handed over past it, neither has a take, and H waits behind G in the bridge's queue",
      premise
    );
    const uuidF = String(passed?.handoverF.uuid);
    const uuidG = String(passed?.handoverG.uuid);
    await sleep(Math.max(0, (pressAt as number) - Date.now()));
    await view.until("the view to offer Stop", () => view.stopOffered(), 10_000);
    const stopPromise = view.stop();
    const pressedAt = Date.now();
    await sleep(Math.max(0, pressedAt + 500 - Date.now()));
    const thawedAt = Date.now();
    thaw();
    const stop = await stopPromise;
    const outcomeText = await view
      .until(
        'the view to show "The turn stopped."',
        async () =>
          (await view.stopOutcome())?.includes("The turn stopped.") ? Date.now() : undefined,
        10_000
      )
      .catch(() => undefined);
    await sleep(Math.max(0, thawedAt + 60_000 - Date.now()));
    await view.shot("stop-past-undecided");

    const log = {
      durable: session.lines(/stop \S+ holds the records of its turn durable/, pressedAt)[0]?.at,
      cancels: session
        .lines(/stop \S+ cancels \S+, a frame Claude Code has not started/, pressedAt)
        .map((line) => ({ at: line.at, uuid: line.line.match(/ cancels (\S+),/)?.[1] })),
      answers: session.lines(CANCEL_ANSWERED, pressedAt).map((line) => {
        const parts = line.line.match(CANCEL_ANSWERED);
        return { at: line.at, uuid: parts?.[1], cancelled: parts?.[2] === "true" };
      }),
    };
    const answer = bridgeAnswer(session, pressedAt);
    const turnEnded = turns.find((report) => !report.running && report.at >= pressedAt)?.at;
    const listed = field(stop.body, "withdrawn");
    const journal = session.journalFile();
    const cardText = async (id: string): Promise<string | undefined> => {
      const card = await openCard(ctx, session, id);
      const drawn = await waitFor("the Send's card", () => card.read(), 30_000, 500).catch(
        () => undefined
      );
      return drawn?.text;
    };
    const shown = async (
      send: SentMessage,
      runToken: string,
      uuid: string | undefined
    ): Promise<StoppedSend> => ({
      uuid,
      named: Array.isArray(listed) && listed.includes(send.id),
      intent: journal.find((record) => record.kind === "stop_target" && record.message === send.id),
      cancel: log.cancels.find((cancel) => uuid !== undefined && cancel.uuid === uuid)?.at,
      answer: log.answers.find((given) => uuid !== undefined && given.uuid === uuid)?.cancelled,
      withdrawal: journal.find(
        (record) =>
          record.kind === "withdrawn" && record.message === send.id && record.provisional !== true
      ),
      take: journal.find(
        (record) => record.kind === "take" && uuid !== undefined && record.uuid === uuid
      ),
      attempt: await ctx.dispatch.latest(send.id),
      row: await view.rowOf(send.id),
      card: await cardText(send.id),
      rows: session.userRows(runToken).length,
      requests: ctx.provider.reaching(runToken).length,
    });
    const sends = {
      f: await shown(sentF, f, uuidF),
      g: await shown(sentG, g, uuidG),
      h: await shown(sentH, h, undefined),
    };
    const n = token("N");
    await view.send(`Stop row past-undecided N, the next message: reply with ${n}.`);
    const next = await ctx.answeredAndDrawn(view, n).catch(() => undefined);
    const claudeAfter = session.claude();
    Object.assign(ctx.facts, {
      pressedAt,
      thawedAt,
      stop,
      outcomeText,
      log,
      answer,
      turnEnded,
      sends,
      next,
      process: { before: claudeBefore, after: claudeAfter },
    });

    check(
      log.durable !== undefined &&
        log.cancels.length === 2 &&
        sends.f.cancel !== undefined &&
        sends.g.cancel !== undefined &&
        log.durable <= sends.f.cancel &&
        log.durable <= sends.g.cancel &&
        sends.f.intent !== undefined &&
        sends.g.intent !== undefined,
      "the Stop sends a cancel_async_message for F and one for G, each once the records of its turn, its intent for each of them among them, are durable",
      { log, intents: { f: sends.f.intent, g: sends.g.intent } }
    );
    check(
      sends.g.rows === 0 && sends.g.requests === 0,
      "G never runs: no user row of G and no model request carrying it in the 60 s after Claude Code is continued",
      sends.g
    );
    check(
      sends.f.answer !== undefined && sends.g.answer !== undefined,
      "Claude Code answers the cancel of F and the cancel of G",
      log.answers
    );
    const gLate =
      sends.g.withdrawal !== undefined &&
      !sends.g.named &&
      LATE_WITHDRAWAL.test(sends.g.attempt?.error ?? "");
    const gUntouched =
      sends.g.withdrawal === undefined &&
      sends.g.attempt?.withdrawn_at == null &&
      !WITHDRAWN.test(sends.g.row?.text ?? "") &&
      !WITHDRAWN.test(sends.g.card ?? "");
    check(
      sends.g.answer === true
        ? namedWithdrawn(sends.g)
        : namedWithdrawn(sends.g) || gLate || gUntouched,
      "G's card follows Claude Code's answer to its cancel: cancelled true, the Stop names G, the journal holds its withdrawal, its card reads “A stop withdrew this message before it ran.” once and its row “Not run”; any other answer leaves G to its own evidence, and G reads withdrawn only where the journal holds its withdrawal",
      sends.g
    );
    check(
      (namedWithdrawn(sends.f) && sends.f.rows === 0 && sends.f.requests === 0) ||
        (sends.f.answer === false &&
          sends.f.take !== undefined &&
          sends.f.withdrawal === undefined &&
          sends.f.rows === 1),
      "F has one of S1 to S4's two outcomes: the Stop names F, the journal holds its withdrawal, its card reads withdrawn and it is never written; or its cancel is answered false, its own evidence takes it and it is written once",
      sends.f
    );
    check(
      namedWithdrawn(sends.h) && sends.h.rows === 0 && sends.h.requests === 0,
      "the Stop names H, which waited in the bridge's queue: the journal holds its withdrawal, its card reads “A stop withdrew this message before it ran.” once, its row “Not run”, and it never runs",
      sends.h
    );
    check(
      stop.status === 200 &&
        field(stop.body, "outcome") === "stopped" &&
        stop.answeredAt - stop.pressedAt <= 4_000,
      "Dispatch gets the Stop's answer, stopped, within 4 s",
      stop
    );
    const ended = [answer?.outcome === "stopped" ? answer.at : undefined, turnEnded].filter(
      (endedAt): endedAt is number => endedAt !== undefined
    );
    check(
      ended.length > 0 && Math.min(...ended) - pressedAt <= 2_000,
      "Claude Code's turn ends within 2 s of the press",
      { pressedAt, answer, turnEnded }
    );
    check(outcomeText !== undefined, 'the view shows "The turn stopped."', {
      shown: await view.stopOutcome(),
    });
    check(
      next !== undefined && claudeAfter?.pid === claudeBefore?.pid,
      "the next message works in the same session",
      { next, before: claudeBefore, after: claudeAfter }
    );
  } finally {
    thaw();
  }
}
