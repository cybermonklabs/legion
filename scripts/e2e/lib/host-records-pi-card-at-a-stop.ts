import assert from "node:assert/strict";
import { join } from "node:path";
import { type DispatchGate, openDispatchGate } from "./host-records-dispatch-gate";
import type { PiHost } from "./host-records-pi-host";
import { piTag } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { type Json, record, Refusal, rowText, text } from "./host-records-runtime";

const STEP_MS = 120_000;
const TOLD_MS = 30_000;
const QUIET_MS = 10_000;
const CARD_WAITS_MS = 3_000;
const SENDS_AGAIN_MS = 30_000;

async function soon(read: () => boolean | Promise<boolean>, ms: number): Promise<boolean> {
  for (const end = Date.now() + ms; Date.now() < end; await Bun.sleep(200)) if (await read()) return true;
  return read();
}
async function orRefuse(what: string, read: () => boolean | Promise<boolean>, ms = STEP_MS): Promise<void> {
  if (!(await soon(read, ms))) throw new Refusal(what);
}

type Then = "the-agent-goes-on" | "a-kill-with-its-notice-on-the-way";

/**
 * Dispatch refuses the take of a person's message while the agent works, so the message waits as a card, which Oh My Pi gives back to no
 * plugin. Dispatch answers again, and the person presses Stop. They read once that the outcome is not known. The agent may read the card
 * after the Stop, and it reads it once.
 */
async function stopMeetsACard(scenarios: PiScenarios, dir: string, storage: "file" | "sql", then: Then): Promise<void> {
  const { door, model, relay, rig, selection } = scenarios;
  const at = join(dir, `${storage}-${then}`);
  const gate: DispatchGate = await openDispatchGate(rig, selection.placement, at);
  const host: PiHost = scenarios.pi(at, { storage });
  host.reachDispatchBy(gate);
  const unwatch = relay.watchTurns(host.id);
  let held: string | undefined;
  try {
    await host.start();
    const { busy, turnId } = await scenarios.busyTurn(host);
    held = busy;
    const queued = (await host.state()).queued as number;
    gate.become("signed-out");
    const words = piTag("waits-as-a-card");
    const { id, delivery } = await scenarios.personMail(host, words);
    // The plugin's own word on the refused take decides, whether or not Oh My Pi counts the card as queued.
    await orRefuse("The refused take made no card", () =>
      host.programLog().split("\n").some((line) => line.includes("it arrives as a card") && line.includes(id))
    );
    await Bun.sleep(CARD_WAITS_MS);
    const queuedMore = ((await host.state()).queued as number) - queued;
    const refusedTakes = gate.acceptReads.filter(({ message }) => message === id).length;
    const rowsBefore = (await scenarios.rows(host, words)).length;
    gate.become(then === "the-agent-goes-on" ? "open" : "holds");
    const told = async (): Promise<{ notKnown: number; all: string[]; isWithdrawn: boolean }> => {
      const { attempts, replies } = await scenarios.told(host, id);
      // Dispatch can show one report beside the attempt and as a reply.
      const all = [...new Set([...replies, ...attempts.map(({ error }) => error)].filter((each): each is string => !!each))];
      return {
        notKnown: all.filter((each) => /not known|unknown/i.test(each)).length,
        all,
        isWithdrawn: attempts.some(({ withdrawn }) => withdrawn === true),
      };
    };
    const kinds = async (): Promise<string[]> =>
      (await scenarios.records(host, "completion"))
        .filter(({ payload }) => payload.identity.person?.id === id)
        .map(({ payload }) => payload.outcome.kind);
    const kindsBefore = await kinds();
    const saidBefore = await told();
    const stoppedAt = Date.now();
    const stopped = await relay.interrupt(host.id, turnId).catch((error: unknown): Json => ({ unanswered: String(error).slice(0, 300) }));
    model.release(busy);
    held = undefined;
    let toldAfterMs: number | null = null;
    let isOnItsWay: boolean | null = null;
    let isSentAgain: boolean | null = null;
    let withoutTheNotice: Json | null = null;
    const atTheKill: { rows: number | null } = { rows: null };
    if (then === "the-agent-goes-on") {
      if (await soon(async () => (await told()).notKnown > 0, TOLD_MS)) toldAfterMs = Date.now() - stoppedAt;
    } else {
      isOnItsWay = await soon(() => gate.triesOf(id).length > 0, TOLD_MS);
      // The dead process's notice reaches Dispatch only once the next process has sent its own.
      await scenarios.restart(host, async () => {
        atTheKill.rows = (await scenarios.rows(host, words)).length;
      });
      await relay.deliverDirectly(host.id, delivery.data);
      isSentAgain = await soon(() => gate.triesOf(id).length > 1, SENDS_AGAIN_MS);
      // What the person sees when the dead process's notice never arrives.
      const { message } = await relay.messageThread(id);
      withoutTheNotice = {
        ...(await told()),
        kinds: await kinds(),
        rows: (await scenarios.rows(host, words)).length,
        deliveries: (message.deliveries as Json[]).map(({ attempt, state, error, accepted_at, delivered_at, reply_id }) => ({
          attempt,
          state,
          error,
          accepted_at,
          delivered_at,
          reply_id,
        })),
      };
      gate.become("open");
      if (await soon(async () => (await told()).notKnown > 0, TOLD_MS)) toldAfterMs = Date.now() - stoppedAt;
    }
    await Bun.sleep(QUIET_MS);
    await host.capture("after-the-stop");
    const kindsAfterTheStop = await kinds();
    const afterTheStop = { ...(await told()), rows: (await scenarios.rows(host, words)).length, requests: door.requests(words).length };
    // The person goes on in the session, stops it once more, and the session starts again and gets the message once more.
    const next = await scenarios.busyTurn(host);
    held = next.busy;
    const second = await relay.interrupt(host.id, next.turnId).catch((error: unknown): Json => ({ unanswered: String(error).slice(0, 300) }));
    model.release(next.busy);
    held = undefined;
    await Bun.sleep(QUIET_MS);
    const afterASecondStop = { ...(await told()), rows: (await scenarios.rows(host, words)).length };
    await scenarios.restart(host);
    const copy = await relay.deliverDirectly(host.id, delivery.data);
    const isCopyDone = await soon(() => relay.answers(copy).some(({ data }) => data === "done"), STEP_MS);
    await Bun.sleep(QUIET_MS);
    const rows = await scenarios.rows(host, words);
    const afterARestart = { ...(await told()), rows: rows.length };
    const seen = {
      storage,
      then,
      id,
      placedIn: host.storage,
      refusedTakes,
      queuedMore,
      rowsBefore,
      saidBefore,
      kindsBefore,
      isOnItsWay,
      isSentAgain,
      withoutTheNotice,
      rowsAtTheKill: atTheKill.rows,
      requestsAtTheEnd: door.requests(words).length,
      kindsAfterTheStop,
      kindsAtTheEnd: await kinds(),
      stopped,
      toldAfterMs,
      afterTheStop,
      second,
      afterASecondStop,
      isCopyDone,
      afterARestart,
      tries: gate.triesOf(id).map(({ sent, key, end }) => ({ sent, key, end })),
      row: rows.map((each) => rowText(each).slice(0, 200)),
    };
    record(join(dir, "stop-meets-a-card.jsonl"), { at: Date.now(), words, ...seen });
    await host.capture("final");
    const said = JSON.stringify(seen);
    if (refusedTakes === 0) throw new Refusal(`Dispatch refused no take: ${said}`);
    if (rowsBefore > 0 || saidBefore.all.length > 0 || kindsBefore.length > 0) throw new Refusal(`The Stop came too late: ${said}`);
    assert.equal(stopped.outcome, "stopped", `The Stop ended no turn: ${said}`);
    assert(!stopped.withdrawn?.includes(id), `The Stop names a card as taken back that the agent can still read: ${said}`);
    assert(toldAfterMs !== null && isOnItsWay !== false, `The Stop says nothing of a message that waits as a card: ${said}`);
    for (const each of [afterTheStop, afterASecondStop, afterARestart]) {
      assert.equal(each.notKnown, 1, `The person does not read the notice once: ${said}`);
      assert(
        !each.isWithdrawn && !each.all.some((text) => /not run|withdr[ae]w/i.test(text)),
        `The person reads that the message did not run: ${said}`
      );
      assert(each.rows <= 1, `The message shows twice: ${said}`);
    }
    assert(!second.withdrawn?.includes(id), `The second Stop names the message as taken back: ${said}`);
    assert(isCopyDone, `The session gave the message's copy no answer: ${said}`);
    assert.equal(afterARestart.rows, afterASecondStop.rows, `The message shows again by itself: ${said}`);
    assert.equal(new Set(seen.tries.map(({ key, sent }) => JSON.stringify([key, sent.error]))).size, 1, `Two notices have two keys: ${said}`);
    if (then === "the-agent-goes-on") {
      assert.deepEqual([...new Set(kindsAfterTheStop)], ["stop-not-known"], `The Stop saved no word of what the person was told: ${said}`);
      assert.equal(seen.tries.length, 1, `The notice was sent more than once: ${said}`);
      assert.deepEqual([...new Set(seen.kindsAtTheEnd)], ["stop-not-known"], `The record does not say what the person was told: ${said}`);
    } else {
      if (withoutTheNotice!.kinds.length === 0) throw new Refusal(`The next process had not ended the message in time: ${said}`);
      if (atTheKill.rows === 1)
        assert.equal(afterARestart.rows, 1, `The agent had read the card before the kill, and it is gone or shows twice: ${said}`);
      if (isSentAgain)
        assert.deepEqual([...new Set(seen.kindsAtTheEnd)], ["stop-not-known"], `The record does not say what the person was told: ${said}`);
      else {
        // The agent had read the card before the kill. The next process then finds it in the conversation and counts it as read.
        assert.equal(atTheKill.rows, 1, `The next process counts a message as read that it showed itself: ${said}`);
        assert.deepEqual([...new Set(withoutTheNotice!.kinds)], ["conversation"], `The message has no true end: ${said}`);
        assert(seen.requestsAtTheEnd > 0, `The message counts as read and no request had it: ${said}`);
      }
    }
    if (second.outcome !== "stopped") throw new Refusal(`The second Stop ended no turn: ${said}`);
  } finally {
    if (held !== undefined) model.release(held);
    unwatch();
    gate.close();
  }
}

export async function piStopMeetsACard(scenarios: PiScenarios, dir: string): Promise<void> {
  const errors: unknown[] = [];
  for (const storage of ["file", "sql"] as const)
    for (const then of ["the-agent-goes-on", "a-kill-with-its-notice-on-the-way"] as const)
      try {
        await stopMeetsACard(scenarios, dir, storage, then);
      } catch (error) {
        errors.push(new (error instanceof Refusal ? Refusal : Error)(`${storage}, ${then}: ${error instanceof Error ? error.message : String(error)}`));
      }
  const failures = errors.filter((error) => !(error instanceof Refusal));
  if (failures.length > 0) assert.fail([...failures, ...errors.filter((each) => !failures.includes(each))].map(String).join("\n"));
  if (errors.length > 0) throw new Refusal(errors.map(String).join("\n"));
}

/** A Stop is over within a second or two. A person who waits longer takes it for lost. */
const ANSWERED_WITHIN_MS = 10_000;

/**
 * The same card, and the agent works on it for a while. The Stop cuts off the turn that ran, and Oh My Pi starts a turn for the card. The Stop is
 * answered although that turn runs on, and a second Stop ends that turn.
 */
async function stopMeetsACardThatWorksOn(scenarios: PiScenarios, dir: string, storage: "file" | "sql", from: "a-person" | "an-agent"): Promise<void> {
  const { door, model, relay, rig, selection } = scenarios;
  const at = join(dir, `${storage}-the-agent-works-on-the-card-of-${from}`);
  const gate: DispatchGate = await openDispatchGate(rig, selection.placement, at);
  const host: PiHost = scenarios.pi(at, { storage });
  host.reachDispatchBy(gate);
  const unwatch = relay.watchTurns(host.id);
  const words = piTag("works-on-a-card");
  let held: string | undefined;
  try {
    await host.start();
    const { busy, turnId } = await scenarios.busyTurn(host);
    held = busy;
    const queued = (await host.state()).queued as number;
    const ofTheBusyTurn = door.requests(busy).at(-1)!;
    let refusedTakes: number | null = null;
    if (from === "a-person") {
      gate.become("signed-out");
      const { id } = await scenarios.personMail(host, words);
      await orRefuse("The refused take made no card", () =>
        host.programLog().split("\n").some((line) => line.includes("it arrives as a card") && line.includes(id))
      );
      refusedTakes = gate.acceptReads.filter(({ message }) => message === id).length;
    } else {
      // A message of an agent is a card from the start, and waits while the agent works.
      await relay.publish(host.id, words);
      await orRefuse("The agent's message did not reach the session", () => relay.deliveries.some(({ data }) => String(data).includes(words)));
    }
    await Bun.sleep(CARD_WAITS_MS);
    const queuedMore = ((await host.state()).queued as number) - queued;
    const rowsBefore = (await scenarios.rows(host, words)).length;
    const requestsBefore = door.requests(words).length;
    if (from === "a-person") gate.become("open");
    model.hold(words);
    const presses = async (turn: string) => {
      const pressedAt = Date.now();
      const answer = await relay.interrupt(host.id, turn).catch((error: unknown): Json => ({ unanswered: String(error).slice(0, 300) }));
      return { turn, answer, pressedAt, answeredAfterMs: Date.now() - pressedAt };
    };
    const stoppedAt = Date.now();
    const pressed = presses(turnId);
    const ofTheCard = (): Json | undefined => door.requests(words)[0];
    const hasItsTurn = await soon(() => ofTheCard() !== undefined, TOLD_MS);
    const first = await pressed;
    // The turn that Dispatch shows the person now. Its request is held, so it still runs.
    const shown = await relay.heldTurn(host).then(({ frame }) => frame.turnId as string, () => null);
    const second = shown === null ? null : await presses(shown);
    const running = second === null ? undefined : door.requests(words).findLast((each) => each.at <= second.pressedAt);
    const isCut = second !== null && (await soon(() => (running?.abortedAt ?? 0) >= second.pressedAt, ANSWERED_WITHIN_MS));
    const seen = {
      storage,
      from,
      turnId,
      refusedTakes,
      queuedMore,
      rowsBefore,
      requestsBefore,
      busyTurnCutAfterMs: ofTheBusyTurn.abortedAt === undefined ? null : ofTheBusyTurn.abortedAt - stoppedAt,
      cardTurnAfterMs: hasItsTurn ? ofTheCard()!.at - stoppedAt : null,
      first,
      shown,
      second,
      cardTurnCutAfterMs: isCut ? running!.abortedAt - second!.pressedAt : null,
      turns: relay.turns
        .filter((row) => row.session === host.id && row.frame.kind === "turn" && row.at >= stoppedAt - 1_000)
        .map((row) => ({ afterMs: row.at - stoppedAt, running: row.frame.running, turnId: row.frame.turnId })),
      requests: door.requests(words).map((each) => ({ afterMs: each.at - stoppedAt, abortedAfterMs: each.abortedAt === undefined ? null : each.abortedAt - stoppedAt })),
    };
    record(join(dir, "stop-meets-a-card-that-works-on.jsonl"), { at: Date.now(), words, ...seen });
    await host.capture("final").catch(() => undefined);
    const said = JSON.stringify(seen);
    if (refusedTakes === 0) throw new Refusal(`Dispatch refused no take: ${said}`);
    if (rowsBefore > 0 || requestsBefore > 0) throw new Refusal(`The Stop came too late: ${said}`);
    assert(
      first.answer.outcome === "stopped" && first.answeredAfterMs <= ANSWERED_WITHIN_MS,
      `The Stop has no answer in time: ${said}`
    );
    if (seen.busyTurnCutAfterMs === null) throw new Refusal(`The stand-in saw no end of the turn that the Stop met: ${said}`);
    if (!hasItsTurn) throw new Refusal(`The card started no turn: ${said}`);
    const lastUser = ofTheCard()!.input.messages.findLast((each: Json) => each.role === "user");
    if (!text(lastUser?.content).includes(words)) throw new Refusal(`The stand-in did not hold the card's request: ${said}`);
    assert(shown !== null, `Dispatch shows no turn to stop while the agent works on the card: ${said}`);
    assert(
      second!.answer.outcome === "stopped" && seen.cardTurnCutAfterMs !== null && second!.answeredAfterMs <= ANSWERED_WITHIN_MS,
      `A second Stop does not end the card's turn: ${said}`
    );
  } finally {
    for (const each of [words, ...(held === undefined ? [] : [held])]) model.release(each);
    unwatch();
    gate.close();
  }
}

export async function piStopMeetsACardThatWorksOn(scenarios: PiScenarios, dir: string): Promise<void> {
  const errors: unknown[] = [];
  for (const from of ["a-person", "an-agent"] as const)
    for (const storage of ["file", "sql"] as const)
      try {
        await stopMeetsACardThatWorksOn(scenarios, dir, storage, from);
      } catch (error) {
        errors.push(new (error instanceof Refusal ? Refusal : Error)(`${storage}, ${from}: ${error instanceof Error ? error.message : String(error)}`));
      }
  const failures = errors.filter((error) => !(error instanceof Refusal));
  if (failures.length > 0) assert.fail([...failures, ...errors.filter((each) => !failures.includes(each))].map(String).join("\n"));
  if (errors.length > 0) throw new Refusal(errors.map(String).join("\n"));
}
