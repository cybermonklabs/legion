import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { existsSync, statSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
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
/** Dispatch marks an attempt that a Stop took back and writes no sentence of its own. Any sentence beside the mark has to say the same. */
const SAYS_TAKEN_BACK = /withdr[ae]wn?|t(?:ook|aken) back/i;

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

/** The plugin's own line under a card that it writes while no turn runs. The agent's turn then starts with this line, and not with the card. */
const NO_TURN_TO_READ_IT = "arrived with no turn to read";
/** A Stop is over within a second or two. A person who waits longer takes it for lost. */
const ANSWERED_WITHIN_MS = 10_000;

/** What Oh My Pi says on its output about the starts and the ends of its runs, in order. */
async function runsOf(host: PiHost): Promise<Json[]> {
  const rows: Json[] = [];
  let parts: Json[] = [];
  for (const line of (await host.file("output")).split("\n").slice(0, -1)) {
    if (!line.startsWith("{")) continue;
    const row = JSON.parse(line) as Json;
    if (row.type !== "rpc_chunk") {
      rows.push(row);
      continue;
    }
    parts.push(row);
    if (parts.length < row.count) continue;
    rows.push(JSON.parse(Buffer.concat(parts.map(({ data }) => Buffer.from(data, "base64"))).toString("utf8")) as Json);
    parts = [];
  }
  return rows
    .filter(({ type }) => type === "agent_start" || type === "agent_end")
    .map((row) =>
      row.type === "agent_start"
        ? { starts: true }
        : {
            starts: false,
            goesOn: row.willContinue === true,
            waitsForAJob: row.awaitingAsyncWork === true,
            stopReason: row.messages?.findLast((each: Json) => each.role === "assistant")?.stopReason ?? null,
          }
    );
}

interface RunningJob {
  /** Ends the job, whose whole output is `words`. */
  readonly release: (words: string) => void;
  readonly hasEnded: () => boolean;
  /** The job itself says so, several times a second. */
  readonly runs: () => boolean;
}

/** The agent starts a background job, and ends its turn, which Oh My Pi reports as one that waits for the job. The job runs until `release`. */
async function startsAJob(scenarios: PiScenarios, host: PiHost, dir: string): Promise<RunningJob> {
  const file = resolve(dir, `job-${randomUUID()}`);
  const calls = scenarios.door.calls.length;
  const release = (words: string): void => {
    if (!existsSync(file)) writeFileSync(file, `${words}\n`);
  };
  const command = `: > '${file}.started'; until [ -s '${file}' ]; do : > '${file}.beat'; sleep 0.2; done; cat '${file}'; : > '${file}.ended'`;
  try {
    await scenarios.tool(host, "bash", { command, async: true }, piTag("starts-a-job"));
    await orRefuse("The agent started no background job", () => scenarios.door.calls.length > calls && existsSync(`${file}.started`));
    await orRefuse(
      "Oh My Pi reported no end that waits for the job",
      async () => {
        const last = (await runsOf(host)).at(-1);
        return last?.starts === false && last.waitsForAJob;
      },
      TOLD_MS
    );
  } catch (error) {
    release("late");
    throw error;
  }
  return {
    release,
    hasEnded: () => existsSync(`${file}.ended`),
    runs: () => existsSync(`${file}.beat`) && Date.now() - statSync(`${file}.beat`).mtimeMs < JOB_IS_SILENT_MS,
  };
}
/** A turn of the agent while its job runs. Dispatch must show it, and that no turn began is no verdict. */
async function busyTurnBesideAJob(scenarios: PiScenarios, host: PiHost): Promise<{ busy: string; turnId: string }> {
  return scenarios.busyTurn(host).catch((error: unknown) => {
    if (String(error).includes("the reply that holds the agent busy")) throw new Refusal(`No turn began beside the job: ${String(error)}`);
    throw error;
  });
}
const JOB_IS_SILENT_MS = 3_000;
const WITH_JOBS = "async:\n  enabled: true\n";

interface WaitingCard {
  /** How many takes Dispatch refused. A message of an agent needs none. */
  readonly refusedTakes: number | null;
  readonly personsId: string | undefined;
  readonly queuedMore: number;
  readonly rowsBefore: number;
  readonly requestsBefore: number;
}
/** A message that waits as a card behind the agent's turn. Dispatch answers again when this returns. */
async function aCardWaits(scenarios: PiScenarios, host: PiHost, gate: DispatchGate, from: "a-person" | "an-agent", words: string): Promise<WaitingCard> {
  const { door, relay } = scenarios;
  const queued = (await host.state()).queued as number;
  let refusedTakes: number | null = null;
  let personsId: string | undefined;
  if (from === "a-person") {
    gate.become("signed-out");
    const { id } = await scenarios.personMail(host, words);
    personsId = id;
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
  return { refusedTakes, personsId, queuedMore, rowsBefore, requestsBefore };
}

/**
 * The same card, and the agent works on it for a while. The Stop cuts off the turn that ran, and Oh My Pi starts a turn for the card. The Stop is
 * answered although that turn runs on, and a second Stop ends that turn. The card stands in the conversation once.
 */
async function stopMeetsACardThatWorksOn(scenarios: PiScenarios, dir: string, storage: "file" | "sql", from: "a-person" | "an-agent", besideAJob = false, pressesAgain = true): Promise<void> {
  const { door, model, relay, rig, selection } = scenarios;
  const at = join(dir, `${storage}-the-agent-works-on-the-card-of-${from}${pressesAgain ? "" : "-without-a-second-stop"}`);
  const gate: DispatchGate = await openDispatchGate(rig, selection.placement, at);
  const host: PiHost = scenarios.pi(at, { storage, ...(besideAJob ? { tools: ["bash"] } : {}) });
  if (besideAJob) host.files["agent/config.yml"] = WITH_JOBS;
  let job: RunningJob | undefined;
  host.reachDispatchBy(gate);
  const unwatch = relay.watchTurns(host.id);
  const words = piTag("works-on-a-card");
  let held: string | undefined;
  try {
    await host.start();
    if (besideAJob) job = await startsAJob(scenarios, host, dir);
    const { busy, turnId } = await (besideAJob ? busyTurnBesideAJob(scenarios, host) : scenarios.busyTurn(host));
    held = busy;
    const ofTheBusyTurn = door.requests(busy).at(-1)!;
    const { refusedTakes, personsId, queuedMore, rowsBefore, requestsBefore } = await aCardWaits(scenarios, host, gate, from, words);
    for (const each of [words, NO_TURN_TO_READ_IT]) model.hold(each);
    const presses = async (turn: string) => {
      const pressedAt = Date.now();
      const answer = await relay.interrupt(host.id, turn).catch((error: unknown): Json => ({ unanswered: String(error).slice(0, 300) }));
      return { turn, answer, pressedAt, answeredAfterMs: Date.now() - pressedAt };
    };
    const runsBefore = (await runsOf(host)).length;
    const jobRuns = job === undefined ? null : job.runs();
    const stoppedAt = Date.now();
    const pressed = presses(turnId);
    const ofTheCard = (): Json | undefined => door.requests(words)[0];
    const hasItsTurn = await soon(() => ofTheCard() !== undefined, TOLD_MS);
    const first = await pressed;
    // The turn that Dispatch shows the person now. Its request is held, so it still runs.
    const shown = await relay.heldTurn(host).then(({ frame }) => frame.turnId as string, () => null);
    const second = shown === null || !pressesAgain ? null : await presses(shown);
    const running = second === null ? undefined : door.requests(words).findLast((each) => each.at <= second.pressedAt);
    const isCut = second !== null && (await soon(() => (running?.abortedAt ?? 0) >= second.pressedAt, ANSWERED_WITHIN_MS));
    // A second copy of the card can wait behind the turn, so nothing holds the agent while the row looks for one.
    for (const each of [words, NO_TURN_TO_READ_IT]) model.release(each);
    await Bun.sleep(QUIET_MS);
    const rowsOfTheCard = await scenarios.rows(host, words);
    const rowsAtTheEnd = rowsOfTheCard.length;
    const seen = {
      storage,
      from,
      rowsAtTheEnd,
      rowsSaid: rowsOfTheCard.map((each) => ({ isCard: each.card, said: rowText(each).slice(0, 120) })),
      pressesAgain,
      jobRuns,
      jobRunsAfterwards: job === undefined ? null : job.runs(),
      runs: (await runsOf(host)).slice(runsBefore),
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
    if (jobRuns === false) throw new Refusal(`The job did not run at the Stop: ${said}`);
    if (refusedTakes === 0) throw new Refusal(`Dispatch refused no take: ${said}`);
    if (rowsBefore > 0 || requestsBefore > 0) throw new Refusal(`The Stop came too late: ${said}`);
    const faults: string[] = [];
    if (first.answer.outcome !== "stopped" || first.answeredAfterMs > ANSWERED_WITHIN_MS) faults.push("The Stop has no answer in time");
    if (rowsAtTheEnd > 1) faults.push(`The card stands in the conversation ${rowsAtTheEnd} times`);
    const isTakenBack = personsId !== undefined && first.answer.withdrawn?.includes(personsId) === true;
    if (rowsAtTheEnd === 0 && seen.busyTurnCutAfterMs !== null && !isTakenBack) faults.push("The card is not in the conversation");
    if (first.answer.outcome === "stopped" && seen.busyTurnCutAfterMs === null && !hasItsTurn) faults.push("The Stop says stopped, and the turn that it met runs on");
    const isHeld = text(ofTheCard()?.input.messages.findLast((each: Json) => each.role === "user")?.content);
    const isDriven = seen.busyTurnCutAfterMs !== null && hasItsTurn && [words, NO_TURN_TO_READ_IT].some((each) => isHeld.includes(each));
    if (isDriven && shown === null) faults.push("Dispatch shows no turn to stop while the agent works on the card");
    if (isDriven && second !== null && (second.answer.outcome !== "stopped" || seen.cardTurnCutAfterMs === null || second.answeredAfterMs > ANSWERED_WITHIN_MS))
      faults.push("A second Stop does not end the card's turn");
    assert(faults.length === 0, `${faults.join("; ")}: ${said}`);
    if (seen.busyTurnCutAfterMs === null) throw new Refusal(`The stand-in saw no end of the turn that the Stop met: ${said}`);
    if (!hasItsTurn) throw new Refusal(`The card started no turn: ${said}`);
    if (!isDriven) throw new Refusal(`The stand-in did not hold the card's turn: ${said}`);
  } finally {
    job?.release("late");
    for (const each of [words, NO_TURN_TO_READ_IT, ...(held === undefined ? [] : [held])]) model.release(each);
    unwatch();
    gate.close();
  }
}

async function eachCardThatWorksOn(scenarios: PiScenarios, dir: string, storages: readonly ("file" | "sql")[], besideAJob: boolean): Promise<void> {
  const errors: unknown[] = [];
  const each = (["a-person", "an-agent"] as const).flatMap((from) => storages.map((storage) => ({ from, storage, pressesAgain: true })));
  // A second Stop could take a waiting copy away, so one case ends with the card's own turn.
  for (const { from, storage, pressesAgain } of [...each, { from: "an-agent", storage: storages[0]!, pressesAgain: false }] as const)
      try {
        await stopMeetsACardThatWorksOn(scenarios, dir, storage, from, besideAJob, pressesAgain);
      } catch (error) {
        errors.push(new (error instanceof Refusal ? Refusal : Error)(`${storage}, ${from}${pressesAgain ? "" : ", no second Stop"}: ${error instanceof Error ? error.message : String(error)}`));
      }
  const failures = errors.filter((error) => !(error instanceof Refusal));
  if (failures.length > 0) assert.fail([...failures, ...errors.filter((each) => !failures.includes(each))].map(String).join("\n"));
  if (errors.length > 0) throw new Refusal(errors.map(String).join("\n"));
}

export const piStopMeetsACardThatWorksOn = (scenarios: PiScenarios, dir: string): Promise<void> =>
  eachCardThatWorksOn(scenarios, dir, ["file", "sql"], false);
/** The same while a background job of the agent runs. */
export const piStopMeetsACardBesideAJob = (scenarios: PiScenarios, dir: string): Promise<void> =>
  eachCardThatWorksOn(scenarios, dir, ["file"], true);

/** Long enough that no heartbeat of the plugin falls between an Escape and the /clear right after it. */
const LATE_HEARTBEAT_MS = 10_000;

/**
 * The person presses Escape while a card waits behind the agent's turn. The card comes once. With `clears`, a /clear right after the Escape makes
 * Oh My Pi throw away the card that it holds. Only the plugin can bring it then, and it comes once all the same.
 */
async function escapeMeetsACard(scenarios: PiScenarios, dir: string, storage: "file" | "sql", from: "a-person" | "an-agent", clears: boolean): Promise<void> {
  const { door, model, relay, rig, selection } = scenarios;
  const at = join(dir, `${storage}-${from}`);
  const gate: DispatchGate = await openDispatchGate(rig, selection.placement, at);
  const host: PiHost = scenarios.pi(at, { storage, ...(clears ? { environment: { ENVOY_HEARTBEAT_MS: String(LATE_HEARTBEAT_MS) } } : {}) });
  host.reachDispatchBy(gate);
  const unwatch = relay.watchTurns(host.id);
  const words = piTag("escape-meets-a-card");
  let held: string | undefined;
  try {
    await host.start();
    const { busy } = await scenarios.busyTurn(host);
    held = busy;
    const ofTheBusyTurn = door.requests(busy).at(-1)!;
    const waits = await aCardWaits(scenarios, host, gate, from, words);
    const asks = async (type: string) => {
      const at = Date.now();
      const refused = await host.omp({ type }).then(() => null, (error: unknown) => String(error).slice(0, 300));
      return { type, refused, afterMs: at - pressedAt, answeredAfterMs: Date.now() - pressedAt };
    };
    const pressedAt = Date.now();
    const escape = await asks("abort");
    const clear = clears ? await asks("clear_context") : null;
    const rowsAtTheClear = clears ? (await scenarios.rows(host, words)).length : null;
    const requestsAtTheClear = clears ? door.requests(words).length : null;
    await soon(async () => (await scenarios.rows(host, words)).length > 0 && door.requests(words).length > 0, TOLD_MS);
    await Bun.sleep(clears ? LATE_HEARTBEAT_MS + QUIET_MS : QUIET_MS);
    const rowsOfTheCard = await scenarios.rows(host, words);
    const rowsAtTheEnd = rowsOfTheCard.length;
    const seen = {
      storage,
      from,
      clears,
      rowsAtTheEnd,
      rowsSaid: rowsOfTheCard.map((each) => ({ isCard: each.card, handOver: each.entry.details?.handOver ?? null, said: rowText(each).slice(0, 120) })),
      ...waits,
      busyTurnCutAfterMs: ofTheBusyTurn.abortedAt === undefined ? null : ofTheBusyTurn.abortedAt - pressedAt,
      escape,
      clear,
      rowsAtTheClear,
      requestsAtTheClear,
      requests: door.requests(words).map((each) => ({
        afterMs: each.at - pressedAt,
        last: text(each.input.messages.findLast((message: Json) => message.role === "user")?.content).slice(-160),
      })),
    };
    record(join(dir, "escape-meets-a-card.jsonl"), { at: Date.now(), words, ...seen });
    await host.capture("final").catch(() => undefined);
    const said = JSON.stringify(seen);
    if (waits.refusedTakes === 0) throw new Refusal(`Dispatch refused no take: ${said}`);
    if (waits.rowsBefore > 0 || waits.requestsBefore > 0) throw new Refusal(`The Escape came too late: ${said}`);
    if (seen.busyTurnCutAfterMs === null || escape.refused !== null) throw new Refusal(`The Escape did not cut the turn: ${said}`);
    if (clear !== null) {
      if (clear.refused !== null) throw new Refusal(`Oh My Pi refused the clear: ${said}`);
      if (seen.requests.some(({ afterMs }) => afterMs < clear.afterMs)) throw new Refusal(`The card came before the clear: ${said}`);
      // The plugin notes on the line whether a turn ran when it handed the card over. A copy of that time is the one that Oh My Pi held.
      if (rowsOfTheCard.some((each) => each.entry.details?.handOver === "run-active")) throw new Refusal(`Oh My Pi did not drop its own copy: ${said}`);
    }
    const faults: string[] = [];
    if (rowsAtTheEnd > 1) faults.push(`The card stands in the conversation ${rowsAtTheEnd} times`);
    if (rowsAtTheEnd === 0) faults.push("The card is lost");
    if (rowsAtTheEnd > 0 && seen.requests.length === 0) faults.push("The card stands in the conversation, and the agent did not get it");
    assert(faults.length === 0, `${faults.join("; ")}: ${said}`);
  } finally {
    model.release(words);
    if (held !== undefined) model.release(held);
    unwatch();
    gate.close();
  }
}

async function eachEscape(scenarios: PiScenarios, dir: string, clears: boolean): Promise<void> {
  const errors: unknown[] = [];
  for (const from of ["a-person", "an-agent"] as const)
    for (const storage of ["file", "sql"] as const)
      try {
        await escapeMeetsACard(scenarios, dir, storage, from, clears);
      } catch (error) {
        errors.push(new (error instanceof Refusal ? Refusal : Error)(`${storage}, ${from}: ${error instanceof Error ? error.message : String(error)}`));
      }
  const failures = errors.filter((error) => !(error instanceof Refusal));
  if (failures.length > 0) assert.fail([...failures, ...errors.filter((each) => !failures.includes(each))].map(String).join("\n"));
  if (errors.length > 0) throw new Refusal(errors.map(String).join("\n"));
}

export const piEscapeMeetsACard = (scenarios: PiScenarios, dir: string): Promise<void> => eachEscape(scenarios, dir, false);
/** Oh My Pi throws the waiting card away. */
export const piClearDropsACard = (scenarios: PiScenarios, dir: string): Promise<void> => eachEscape(scenarios, dir, true);

/**
 * A person's message and another agent's message both wait as cards behind the agent's turn, and the person presses Stop. The Stop takes back the
 * person's message alone: Dispatch says so, and the message never shows, also not after a restart or when it comes again. With `dies`, Oh My Pi is
 * killed right after the Stop's answer. The agent's message still comes.
 */
async function stopTakesACardBack(scenarios: PiScenarios, dir: string, storage: "file" | "sql", dies: boolean): Promise<void> {
  const { door, model, relay, rig, selection } = scenarios;
  const at = join(dir, `${storage}-${dies ? "killed-right-after-the-stop" : "the-agent-goes-on"}`);
  const gate: DispatchGate = await openDispatchGate(rig, selection.placement, at);
  const host: PiHost = scenarios.pi(at, { storage });
  host.reachDispatchBy(gate);
  const unwatch = relay.watchTurns(host.id);
  const words = piTag("of-a-person-taken-back");
  const agents = piTag("of-an-agent-that-stays");
  let held: string | undefined;
  try {
    await host.start();
    const { busy, turnId } = await scenarios.busyTurn(host);
    held = busy;
    const ofTheAgent = await aCardWaits(scenarios, host, gate, "an-agent", agents);
    const waits = await aCardWaits(scenarios, host, gate, "a-person", words);
    const id = waits.personsId!;
    const delivery = relay.deliveries.findLast(({ data }) => String(data).includes(words));
    if (delivery === undefined) throw new Refusal("The row has no copy of the person's message");
    const told = async (): Promise<{ isWithdrawn: boolean; all: string[] }> => {
      const { attempts, replies } = await scenarios.told(host, id);
      return {
        isWithdrawn: attempts.some(({ withdrawn }) => withdrawn === true),
        all: [...new Set([...replies, ...attempts.map(({ error }) => error)].filter((each): each is string => !!each))],
      };
    };
    const now = async () => ({
      ...(await told()),
      rows: (await scenarios.rows(host, words)).length,
      requests: door.requests(words).length,
      rowsOfTheAgent: (await scenarios.rows(host, agents)).length,
    });
    const kinds = async (): Promise<string[]> =>
      (await scenarios.records(host, "completion")).filter(({ payload }) => payload.identity.person?.id === id).map(({ payload }) => payload.outcome.kind);
    const before = await now();
    // The plugin saves this just before it gives the card to Oh My Pi. Until then only the plugin itself holds the message.
    const isHanded = (await scenarios.records(host, "hand-over")).some(({ payload }) => payload.identity.person?.id === id);
    const atTheKill: { kinds: string[] | null } = { kinds: null };
    const pressedAt = Date.now();
    const stopped = await relay.interrupt(host.id, turnId).catch((error: unknown): Json => ({ unanswered: String(error).slice(0, 300) }));
    const answeredAfterMs = Date.now() - pressedAt;
    if (dies)
      await scenarios.restart(host, async () => {
        atTheKill.kinds = await kinds();
      });
    model.release(busy);
    held = undefined;
    const isTold = await soon(async () => (await told()).isWithdrawn, TOLD_MS);
    // After a kill Envoy sends the agent's message again. Its card can stand in the conversation already, and then no turn need follow.
    const isTheAgentsShown = await soon(
      async () => (await scenarios.rows(host, agents)).length > 0 && (dies || door.requests(agents).length > 0),
      dies ? STEP_MS : TOLD_MS
    );
    await Bun.sleep(QUIET_MS);
    await host.capture("after-the-stop");
    const afterTheStop = await now();
    await scenarios.restart(host);
    const copy = await relay.deliverDirectly(host.id, delivery.data);
    const isCopyDone = await soon(() => relay.answers(copy).some(({ data }) => data === "done"), STEP_MS);
    await Bun.sleep(QUIET_MS);
    const afterARestart = await now();
    const seen = {
      storage,
      dies,
      id,
      ofTheAgent,
      waits,
      before,
      isHanded,
      atTheKill,
      stopped,
      answeredAfterMs,
      isTold,
      isTheAgentsShown,
      afterTheStop,
      isCopyDone,
      afterARestart,
      kinds: await kinds(),
    };
    record(join(dir, "stop-takes-a-card-back.jsonl"), { at: Date.now(), words, agents, ...seen });
    await host.capture("final");
    const said = JSON.stringify(seen);
    if (waits.refusedTakes === 0) throw new Refusal(`Dispatch refused no take: ${said}`);
    if (before.rows > 0 || before.requests > 0 || before.rowsOfTheAgent > 0 || before.isWithdrawn) throw new Refusal(`The Stop came too late: ${said}`);
    if (!isHanded) throw new Refusal(`The person's card did not wait in Oh My Pi's queue: ${said}`);
    const faults: string[] = [];
    if (stopped.outcome !== "stopped" || answeredAfterMs > ANSWERED_WITHIN_MS) faults.push("The Stop has no answer in time");
    if (stopped.withdrawn?.includes(id) !== true) faults.push("The Stop does not take the person's waiting card back");
    else {
      if (!isTold) faults.push("The person does not read that the message was taken back");
      if (atTheKill.kinds !== null && !atTheKill.kinds.includes("withdrawn")) faults.push("The Stop named the message before its withdrawal was saved");
      for (const [name, each] of Object.entries({ "after the Stop": afterTheStop, "after a restart": afterARestart })) {
        if (each.rows > 0 || each.requests > 0) faults.push(`The message that was taken back shows ${name}`);
        if (isTold && !each.isWithdrawn) faults.push(`Dispatch no longer says ${name} that it was taken back`);
        if (each.all.some((text) => !SAYS_TAKEN_BACK.test(text))) faults.push(`The person reads something else ${name}`);
      }
    }
    if (!isTheAgentsShown) faults.push("The other agent's message is lost at the Stop");
    if (!isCopyDone) faults.push("The session gave the message's copy no answer");
    assert(faults.length === 0, `${faults.join("; ")}: ${said}`);
  } finally {
    if (held !== undefined) model.release(held);
    unwatch();
    gate.close();
  }
}

export async function piStopTakesACardBack(scenarios: PiScenarios, dir: string): Promise<void> {
  const errors: unknown[] = [];
  for (const storage of ["file", "sql"] as const)
    for (const dies of [false, true])
      try {
        await stopTakesACardBack(scenarios, dir, storage, dies);
      } catch (error) {
        errors.push(new (error instanceof Refusal ? Refusal : Error)(`${storage}, ${dies ? "killed right after" : "goes on"}: ${error instanceof Error ? error.message : String(error)}`));
      }
  const failures = errors.filter((error) => !(error instanceof Refusal));
  if (failures.length > 0) assert.fail([...failures, ...errors.filter((each) => !failures.includes(each))].map(String).join("\n"));
  if (errors.length > 0) throw new Refusal(errors.map(String).join("\n"));
}

/**
 * The agent starts a background job, and a Stop meets its next turn while the job still runs. The Stop is answered. Where the job's result
 * starts a turn later, a second Stop ends that turn.
 */
async function stopWhileAJobRuns(scenarios: PiScenarios, dir: string, storage: "file" | "sql"): Promise<void> {
  const { door, model, relay } = scenarios;
  const host: PiHost = scenarios.pi(join(dir, `${storage}-a-job-runs`), { storage, tools: ["bash"] });
  host.files["agent/config.yml"] = WITH_JOBS;
  const unwatch = relay.watchTurns(host.id);
  const words = piTag("the-job-is-done");
  let job: RunningJob | undefined;
  let held: string | undefined;
  const turn = (): Json | undefined => relay.turns.findLast((row) => row.session === host.id && row.frame.kind === "turn")?.frame;
  const presses = async (turnId: string) => {
    const pressedAt = Date.now();
    const answer = await relay.interrupt(host.id, turnId).catch((error: unknown): Json => ({ unanswered: String(error).slice(0, 300) }));
    return { turnId, answer, pressedAt, answeredAfterMs: Date.now() - pressedAt };
  };
  const isAnswered = (press: Awaited<ReturnType<typeof presses>>): boolean =>
    press.answer.outcome === "stopped" && press.answeredAfterMs <= ANSWERED_WITHIN_MS;
  const isTheLastWord = (each: Json): boolean =>
    text(each.input.messages.findLast(({ role }: Json) => role === "user")?.content).includes(words);
  try {
    await host.start();
    job = await startsAJob(scenarios, host, dir);
    await soon(() => turn()?.running === false, TOLD_MS);
    const whileItWaits = { runs: await runsOf(host), running: turn()?.running ?? null, turnId: turn()?.turnId ?? null };
    const ofTheWait = whileItWaits.running === true ? await presses(whileItWaits.turnId) : null;
    const { busy, turnId } = await busyTurnBesideAJob(scenarios, host);
    held = busy;
    const ofTheBusyTurn = door.requests(busy).at(-1)!;
    const runsBefore = (await runsOf(host)).length;
    const jobRuns = job.runs();
    model.hold(words);
    const first = await presses(turnId);
    const isBusyCut = await soon(() => ofTheBusyTurn.abortedAt !== undefined, ANSWERED_WITHIN_MS);
    await soon(async () => (await runsOf(host)).slice(runsBefore).some(({ starts }) => !starts), ANSWERED_WITHIN_MS);
    await Bun.sleep(CARD_WAITS_MS);
    const runsOfTheStop = (await runsOf(host)).slice(runsBefore);
    const jobRunsAfterTheStop = job.runs();
    job.release(words);
    const releasedAt = Date.now();
    const ofTheJob = (): Json | undefined => door.requests(words).find(isTheLastWord);
    const hasItsTurn = await soon(() => ofTheJob() !== undefined, TOLD_MS);
    const shown = hasItsTurn ? await relay.heldTurn(host).then(({ frame }) => frame.turnId as string, () => null) : null;
    const second = shown === null ? null : await presses(shown);
    const running = second === null ? undefined : door.requests(words).findLast((each) => each.at <= second.pressedAt && isTheLastWord(each));
    const isCut = second !== null && (await soon(() => (running?.abortedAt ?? 0) >= second.pressedAt, ANSWERED_WITHIN_MS));
    const seen = {
      storage,
      whileItWaits,
      ofTheWait,
      turnId,
      jobRuns,
      first,
      busyTurnCutAfterMs: isBusyCut ? ofTheBusyTurn.abortedAt - first.pressedAt : null,
      runsOfTheStop,
      jobRunsAfterTheStop,
      hasJobEnded: job.hasEnded(),
      jobTurnAfterMs: hasItsTurn ? ofTheJob()!.at - releasedAt : null,
      shown,
      second,
      jobTurnCutAfterMs: isCut ? running!.abortedAt - second!.pressedAt : null,
      turns: relay.turns
        .filter((row) => row.session === host.id && row.frame.kind === "turn" && row.at >= first.pressedAt - 1_000)
        .map((row) => ({ afterMs: row.at - first.pressedAt, running: row.frame.running, turnId: row.frame.turnId })),
    };
    record(join(dir, "stop-while-a-job-runs.jsonl"), { at: Date.now(), words, ...seen });
    await host.capture("final").catch(() => undefined);
    const said = JSON.stringify(seen);
    if (!jobRuns) throw new Refusal(`The job did not run at the Stop: ${said}`);
    assert(ofTheWait === null || isAnswered(ofTheWait), `A Stop has no answer while the agent only waits for its job: ${said}`);
    assert(isAnswered(first), `The Stop has no answer in time while a job runs: ${said}`);
    if (!isBusyCut) throw new Refusal(`The stand-in saw no end of the turn that the Stop met: ${said}`);
    if (hasItsTurn) {
      assert(shown !== null, `Dispatch shows no turn to stop while the agent reads the job's result: ${said}`);
      assert(isAnswered(second!) && isCut, `A second Stop does not end the turn of the job's result: ${said}`);
    } else if (door.requests(words).length > 0) throw new Refusal(`The stand-in did not hold the request with the job's result: ${said}`);
  } finally {
    job?.release("late");
    for (const each of [words, ...(held === undefined ? [] : [held])]) model.release(each);
    unwatch();
  }
}

export async function piStopWhileAJobRuns(scenarios: PiScenarios, dir: string): Promise<void> {
  const errors: unknown[] = [];
  for (const storage of ["file", "sql"] as const)
    try {
      await stopWhileAJobRuns(scenarios, dir, storage);
    } catch (error) {
      errors.push(new (error instanceof Refusal ? Refusal : Error)(`${storage}: ${error instanceof Error ? error.message : String(error)}`));
    }
  const failures = errors.filter((error) => !(error instanceof Refusal));
  if (failures.length > 0) assert.fail([...failures, ...errors.filter((each) => !failures.includes(each))].map(String).join("\n"));
  if (errors.length > 0) throw new Refusal(errors.map(String).join("\n"));
}
