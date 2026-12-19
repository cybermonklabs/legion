import { join } from "node:path";
import { handledAttemptKey } from "../../../packages/pi-shared/src/dispatch-user-turn";
import { span, until as waitFor } from "../../../packages/test-fixtures/src/wait";
import {
  ANSWER_HOLD_MS,
  type AnswerRelease,
  type HostProof,
  type HttpObservation,
  requireCondition,
  sendRowSelector,
} from "./session-recovery-host";

/** The model fixture's held steps, by the marker a prompt names (`hold-evidence-<marker>`). */
export interface ModelHolds {
  held: (marker: string) => boolean;
  release: (marker: string) => void;
}

/** The answer of the live view's Stop (`POST /api/v1/agents/{session}/interrupts`). */
interface StopAnswer {
  outcome?: string;
  turn_id?: string;
  withdrawn?: string[];
}

/**
 * The stop-open-accept step: a Stop from the live view while a person's Send's accept is open
 * withdraws that Send for good. It runs twice on a new session each time: the held accept's answer
 * is released once as Dispatch's own answer (`stop-open-accept-success`) and once as a 503 after
 * Dispatch committed the accept (`stop-open-accept-failure`).
 */
export async function stopOpenAccept(
  proof: HostProof,
  wire: readonly HttpObservation[],
  model: ModelHolds,
  heartbeatMs: number,
  boundMs: number
): Promise<void> {
  for (const release of ["answer", "fail"] as const)
    await stopOpenAcceptRun(proof, wire, model, heartbeatMs, boundMs, release);
}

/**
 * One run of the stop-open-accept step. A first Send's turn runs, its model step held, so the live
 * view offers Stop. The proxy holds the answer of a second Send's accept, which Dispatch has
 * committed. While it is held, a recovery pass comes (on Claude Code, the channel's line that the
 * pass's step for the attempt waits behind the accept; on Oh My Pi, whose pass leaves a Send whose
 * accept is open alone, a heartbeat, read from the listener's `last_seen`), and the person presses
 * Stop. Within `ANSWER_HOLD_MS` of the hold's start, with the answer still held, the Stop must
 * answer `stopped` naming the Send, Dispatch must hold the Send's withdrawal (`withdrawn_at`), the
 * session's own record must hold it (`withdrawalRecord`), and the live view must show the Send
 * `Not run`. Then the answer is released as `release`, and for `boundMs` and through a later
 * heartbeat, until the session's consumer has acknowledged every frame, the Send must never reach
 * the session (no user row, no card, nothing in Oh My Pi's queues) and Dispatch must keep it
 * withdrawn and unwritten. The run's record is `stop-open-accept`.
 */
async function stopOpenAcceptRun(
  proof: HostProof,
  wire: readonly HttpObservation[],
  model: ModelHolds,
  heartbeatMs: number,
  boundMs: number,
  release: AnswerRelease
): Promise<void> {
  const { host, page, emit, latest } = proof;
  const scenario = release === "answer" ? "stop-open-accept-success" : "stop-open-accept-failure";
  const sound = () =>
    requireCondition(
      proof.alive(proof.current),
      `the ${host} process ${proof.current.pid} exited during ${scenario}`
    );
  // A new session in a process this driver started, whose host log the run reads.
  await proof.fresh();
  await proof.open();
  const marker = `${scenario}-${crypto.randomUUID()}`;
  const running = await proof.send(`hold-evidence-${marker}. Reply ok.`);
  await waitFor("the running turn's held model step", () => {
    sound();
    return model.held(marker);
  });
  const stop = page.getByRole("button", { exact: true, name: "Stop" });
  await stop.waitFor();
  const hold = proof.holdAnswer("accept");
  const token = `${scenario}-${crypto.randomUUID()}`;
  const id = await proof.send(`${token}. Reply ok.`);
  const heldAt = await waitFor("the held answer of the Send's accept", () => {
    sound();
    return hold.heldAt;
  });
  const { attempt } = hold;
  if (hold.id !== id || attempt === undefined)
    throw new Error(`the proxy held the answer of ${hold.id}'s accept, not of ${id}'s`);
  const key = handledAttemptKey(id, attempt);
  const held = (what: string) =>
    requireCondition(
      Date.now() - heldAt <= ANSWER_HOLD_MS,
      `${what} did not come within ${ANSWER_HOLD_MS} ms of the hold's start, while the accept's answer of ${key} was held`
    );
  const beatAtHold = await proof.lastSeen();
  const recovery = await waitFor("a recovery pass while the accept's answer is held", async () => {
    sound();
    held("a recovery pass");
    if (host === "cc") {
      const said = proof.recoveryLines(key).queued;
      return said === undefined ? undefined : { seen: "queued-line", at: Date.now(), where: said };
    }
    return (await proof.lastSeen()) > beatAtHold
      ? { seen: "heartbeat", at: Date.now() }
      : undefined;
  });

  const stopped: { reply?: { at: number; status: number; answer: StopAnswer } } = {};
  const answered = page
    .waitForResponse(
      (reply) =>
        reply.request().method() === "POST" &&
        new URL(reply.url()).pathname === `/api/v1/agents/${proof.session}/interrupts`,
      // The run bounds this wait itself, by the hold.
      { timeout: 0 }
    )
    .then(async (reply) => {
      stopped.reply = { at: Date.now(), status: reply.status(), answer: await reply.json() };
    });
  void answered.catch(() => undefined);
  const clickedAt = Date.now();
  await stop.click();
  const word = page.locator(sendRowSelector(id)).getByText("Not run", { exact: true });
  const seen: { stop?: number; dispatch?: number; session?: number; word?: number } = {};
  await waitFor("the Stop's withdrawal of the Send while its accept's answer is held", async () => {
    sound();
    if (seen.stop === undefined && stopped.reply !== undefined) seen.stop = stopped.reply.at;
    if (seen.dispatch === undefined && (await latest(id)).withdrawn_at) seen.dispatch = Date.now();
    if (seen.session === undefined && proof.withdrawalRecord(key) !== undefined)
      seen.session = Date.now();
    if (seen.word === undefined && (await word.count()) > 0) seen.word = Date.now();
    const missing = [
      seen.stop === undefined ? "the Stop's answer" : undefined,
      seen.dispatch === undefined ? "Dispatch's withdrawal" : undefined,
      seen.session === undefined ? "the session's record of the withdrawal" : undefined,
      seen.word === undefined ? "the live view's Not run" : undefined,
    ].filter((what) => what !== undefined);
    if (missing.length === 0) return true;
    if (Date.now() - heldAt <= ANSWER_HOLD_MS) return false;
    throw new Error(
      `while the accept's answer of ${key} was held, ${ANSWER_HOLD_MS} ms from the hold's start, the Stop stored no withdrawal it should: ${missing.join(", ")} missing; Dispatch holds ${JSON.stringify(await latest(id))}, the session's record ${JSON.stringify(proof.withdrawalRecord(key) ?? null)}`
    );
  });
  const stopAnswer = stopped.reply;
  if (
    stopAnswer === undefined ||
    stopAnswer.status !== 200 ||
    stopAnswer.answer.outcome !== "stopped" ||
    !(stopAnswer.answer.withdrawn ?? []).includes(id)
  )
    throw new Error(
      `the browser Stop answered ${JSON.stringify(stopAnswer)}, not stopped with ${id} withdrawn`
    );
  const withdrawn = await latest(id);
  const sessionRecord = proof.withdrawalRecord(key);
  const heldScreenshot = join(proof.evidence, "screenshots", `${host}-${scenario}-${id}-held.png`);
  await page.screenshot({ path: heldScreenshot });
  held("the release of the accept's answer");

  const releasedAt = Date.now();
  hold.release.resolve(release);
  model.release(marker);
  // The Send may come back through the released answer, a redelivered frame, a recovery pass or
  // a heartbeat: each would make a user row, a card or a queued input, or a written receipt.
  const beatAtRelease = await proof.lastSeen();
  let checks = 0;
  let queued: number | undefined;
  for (;;) {
    sound();
    const native = proof.counts(token);
    // Claude Code's queued input is its transcript's `queued_command` attachment, which `counts`
    // reads as a card.
    queued = host === "pi" ? await proof.piQueued(token) : undefined;
    const now = await latest(id);
    checks++;
    requireCondition(
      native.users === 0 && native.cards === 0 && (queued ?? 0) === 0,
      `the withdrawn Send reached the session ${Date.now() - releasedAt} ms after its accept's answer was released as ${release}: ${native.users} user rows, ${native.cards} cards, ${queued ?? 0} queued inputs`
    );
    requireCondition(
      !!now.withdrawn_at && now.write_receipt !== "written" && !now.written_at,
      `Dispatch no longer holds the withdrawn Send withdrawn and unwritten after the release: ${JSON.stringify(now)}`
    );
    if (
      Date.now() - releasedAt >= boundMs &&
      (await proof.lastSeen()) > beatAtRelease &&
      (await proof.drained(proof.session))
    )
      break;
    await span(
      heartbeatMs,
      "a withdrawn Send that never comes back leaves no event to wait for; the run looks once a heartbeat"
    );
  }
  const receipt = await latest(id);
  const screenshot = join(proof.evidence, "screenshots", `${host}-${scenario}-${id}-after.png`);
  await page.screenshot({ path: screenshot });
  emit({
    kind: "stop-open-accept",
    host,
    scenario,
    session: proof.session,
    id,
    attempt,
    runningTurnSend: running,
    hold: {
      heldAt,
      releasedAt,
      heldMs: releasedAt - heldAt,
      dispatchStatus: hold.status,
      release,
      hostGot: wire.find(
        (row) => row.id === id && row.kind === "accept" && row.phase === "released"
      )?.status,
    },
    recovery: { ...recovery, afterHoldMs: recovery.at - heldAt },
    stop: {
      clickedAt,
      afterHoldMs: clickedAt - heldAt,
      answeredAt: stopAnswer.at,
      answer: stopAnswer.answer,
    },
    whileHeld: {
      dispatchAfterHoldMs: (seen.dispatch ?? 0) - heldAt,
      sessionAfterHoldMs: (seen.session ?? 0) - heldAt,
      liveWordAfterHoldMs: (seen.word ?? 0) - heldAt,
      withdrawnAt: withdrawn.withdrawn_at,
      sessionRecord,
      screenshot: heldScreenshot,
    },
    afterRelease: {
      boundMs,
      checks,
      heartbeatAfterRelease: true,
      native: proof.counts(token),
      piQueued: queued,
      receipt,
      accepts: wire
        .filter((row) => row.id === id && row.kind === "accept")
        .map(({ at, phase, status, code }) => ({ at, phase, status, code })),
      screenshot,
    },
  });
  await proof.stop("SIGTERM");
}
