// The Stop rows: c-output-durability's, with a person's Send waiting in Claude Code's own queue
// under each of its variants, and c-held-status-view's S6, with Claude Code frozen.
import { join } from "node:path";
import type { RowContext } from "./served-rows-run";
import type { Session } from "./served-rows-session";
import { check, field, jsonLines, sleep, token, waitFor } from "./served-rows-stack";
import type { LiveView } from "./served-rows-view";

/** How the Stop meets the journal: writable; the store blocked at the press; a rewrite of the
 *  journal in progress at the press (one the seam bridge starts as the row holds its rewrite
 *  seam); or the bridge killed once its cancel is sent, and restarted. */
export type StopVariant = "writable" | "stall" | "rewrite" | "restart";

const STOP_HOOK_SECONDS = 8;

/** The bridge's answer to a Stop, from its own line: when the driver read it, the outcome, the
 *  bridge's time from the stop line to that answer, and what it withdrew. */
interface BridgeAnswer {
  at: number;
  outcome: string;
  ms: number;
  withdrew: string;
}

/** The bridge's answer to the Stop pressed at `since`, once its line has been read. */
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

/**
 * Stop, with F queued in Claude Code: Claude Code runs a Stop hook of 8 s after each turn and reads
 * no input meanwhile, so F, a person's Send the bridge writes once W's turn ends, waits in Claude
 * Code's own queue; the row checks that premise (no take of F, no row of F) before it presses Stop.
 *
 * - writable: the Stop's turn record, its intents and F's withdrawal record are durable before
 *   the cancel and the interrupt go out, and they go out within 1 s of the press; Dispatch answers
 *   stopped within 4 s and names F, F's row says Not run.
 * - stall and rewrite: the cancel and the interrupt go out 1 s after the press with the records
 *   pending; Dispatch answers within 4 s and names F only where its withdrawal record is durable.
 * - restart: the bridge is killed once the cancel is sent and restarted; F is not handed over
 *   again.
 *
 * In each, Claude Code's turn ends within 2 s of the press, the view shows "The turn stopped.", F
 * never runs, and the next message works in the same session. With F handed over, the bridge
 * answers stopped only on Claude Code's own lines that end the step it stopped, held or acted on,
 * so its answer line, read as S6 reads it, shows that end; so does its turns watch, but a stalled
 * store or a held rewrite keeps the bridge's loop, and with it that watch, from the end until the
 * row ends the fault, so a report after that shows the row's release, not Claude Code's turn.
 */
async function stopQueued(ctx: RowContext, variant: StopVariant): Promise<void> {
  const { session, view } = await ctx.anchored({
    stopHookSeconds: STOP_HOOK_SECONDS,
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
      "the bridge's cancel of F",
      () =>
        session.lines(/stop \S+ cancels \S+, a frame Claude Code has not started/, pressedAt)[0],
      10_000,
      20
    );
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
    check(ran.handovers === 1, "after the restart F is not handed over again", ran);
  }
  const shown = [answer?.outcome === "stopped" ? answer.at : undefined, turnEnded].filter(
    (at): at is number => at !== undefined
  );
  const claudeEnded = shown.length > 0 ? Math.min(...shown) : undefined;
  // The restart variant's bridge, and Claude Code's turn with it, ends at the kill.
  const endedAt = variant === "restart" ? (restartedAt ?? claudeEnded) : claudeEnded;
  check(
    endedAt !== undefined && endedAt - pressedAt <= 2_000,
    "Claude Code's turn ends within 2 s of the press",
    { pressedAt, answer, turnEnded, faultEndedAt, restartedAt }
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

/** What one frozen Stop of S6 gave: Dispatch's answer, the bridge's answer line and give-back
 *  line, and what the view says of the press. */
interface FrozenStop {
  stop: Awaited<ReturnType<LiveView["stop"]>>;
  answer: BridgeAnswer | undefined;
  gaveBack: string | undefined;
  outcome: string | null;
}

/** Presses Stop while a turn's answer is held at the stand-in and Claude Code is frozen (SIGSTOP of
 *  its own pid, checked by its start), keeps it frozen 4 s past the bridge's answer, and thaws it. */
async function frozenStop(session: Session, view: LiveView, name: string): Promise<FrozenStop> {
  await view.until("the view to offer Stop", () => view.stopOffered(), 30_000);
  const claude = session.freeze();
  try {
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
  } finally {
    session.thaw(claude);
  }
}

/** The checks every frozen Stop of S6 shares, with or without Sends held. */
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

/**
 * S6, decision 13(b): Stop while F's answer is held at the stand-in, so F's turn runs, with Claude
 * Code frozen past the Stop's bound (4 s on the current plugin: its stated wait less 0.5 s). With G
 * and H held in the bridge's queue, and again with nothing held, the bridge answers not_taken at
 * that bound, naming nothing, and gives back the lines it took out, so G and H are never
 * withdrawn and, once Claude Code runs again and F's answer ends, run once each, G before H.
 */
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
  const order = [g, h].map((t) =>
    session
      .transcript()
      .findIndex((row) => row.type === "user" && !row.isMeta && JSON.stringify(row).includes(t))
  );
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
