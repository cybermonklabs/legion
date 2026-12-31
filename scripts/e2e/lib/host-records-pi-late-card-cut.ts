import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { jetstreamManager } from "@nats-io/jetstream";
import { asSetup, premise, reached } from "./host-records-codex-code-mode";
import { type DispatchGate, openDispatchGate } from "./host-records-dispatch-gate";
import type { PiHost } from "./host-records-pi-host";
import { piRecords, piRows, piTag, saysItMayBeARepeat } from "./host-records-pi-rows";
import type { PiScenarios, Told } from "./host-records-pi-scenarios";
import { type Json, jsonl, rowText } from "./host-records-runtime";

/** Where the host dies. */
interface Cut {
  readonly name: string;
  /** The only failure that a control on an older product may end with. */
  readonly red: string;
  /** Whether the session has saved the hand-over when it is killed. */
  readonly isHandedOver: boolean;
}
const BEFORE_THE_HAND_OVER: Cut = {
  name: "late-command-killed-after-refusal",
  red: "A command that Dispatch never accepted must return as one card after a kill between Dispatch's refusal and its saved hand-over",
  isHandedOver: false,
};
const AFTER_THE_HAND_OVER: Cut = {
  name: "late-command-killed-after-handover",
  red: "A command that Dispatch never accepted must return as one card after a kill between its saved hand-over and its card",
  isHandedOver: true,
};
/** Stops the session between Dispatch's answer and the save of the hand-over. */
const REFUSED = "before-hand";
/** Stops the session after it has saved a record. */
const SAVED = "after-append";
const STREAM = "ENVOY_NOTIFICATIONS";
/** The listener puts it on a frame to say that Dispatch may still take an old attempt from this process. */
const FIRST_HANDLING = "envoy-first-handling";
const STEP_MS = 60_000;
const CUT_MS = 120_000;
/** Longer than a returned command needs to start, so that a late start or a second card is still seen. */
const QUIET_MS = 5_000;

type AcceptRead = DispatchGate["acceptReads"][number];
type Step = readonly [name: string, work: () => unknown];

/** The person's command. Its first attempt is the only one. */
interface Late {
  readonly id: string;
  readonly eventId: string;
  readonly mark: string;
}
interface Run {
  readonly cut: Cut;
  readonly scenarios: PiScenarios;
  readonly host: PiHost;
  readonly gate: DispatchGate;
  readonly dir: string;
  readonly late: Late;
  /** The words of an ordinary message that waits behind the command. */
  readonly companion: string;
  /** How many deliveries the relay had seen before the command was sent. */
  readonly sentFrom: number;
  readonly verdict: Json;
}
/** What each part of the run holds of the command at one moment. */
interface Seen extends Late {
  readonly at: number;
  readonly stage: string;
  readonly session: string;
  readonly storage: string;
  /** How often its shell command ran. */
  readonly ran: number;
  /** How many of the model's requests have its text. */
  readonly requests: number;
  readonly rows: Json[];
  readonly saysItMayBeARepeat: boolean[];
  readonly records: Json[];
  readonly completions: Json[];
  /** Dispatch's own rows of its attempts. */
  readonly attempts: Json[];
  readonly told: Told;
  readonly accepts: AcceptRead[];
  readonly copies: Json[];
  readonly companionRows: Json[];
}
/** The one card and the one completion of the command, by their ids in the journal. */
interface Saved {
  readonly card: string;
  readonly completion: string;
}

function writeJson(path: string, value: unknown): void {
  writeFileSync(path, `${JSON.stringify(value, null, 2)}\n`, { mode: 0o600 });
}

function rowsWith(journal: string, host: PiHost, words: string): Json[] {
  return piRows(journal, host.id).filter((row) => rowText(row).includes(words));
}

/** The records of the command's attempt. A record that a retried save wrote twice counts once. */
function recordsOf(journal: string, { id }: Late): Json[] {
  const own = piRecords(journal).filter(({ payload }) => {
    const person = payload?.identity?.person;
    return person?.id === id && person.attempt === 1;
  });
  return [...new Map(own.map((row) => [row.id as string, row])).values()];
}

/**
 * Each time that the host asked Dispatch to take a message. The gate keeps `POST …/accept` and `PUT …/state`,
 * and for a message the second takes no other state than `accepted`.
 */
function asksOf(gate: DispatchGate, message: string): AcceptRead[] {
  return gate.acceptReads.filter((row) => row.message === message);
}

/** Whether Dispatch refused the first attempt because it is older than a minute. */
function isTooOld({ attempt, status, answer }: AcceptRead): boolean {
  return (
    attempt === 1 &&
    status === 409 &&
    answer?.code === "ACCEPT_STALE" &&
    typeof answer.error === "string"
  );
}

function copiesOf({ scenarios, host, late, sentFrom }: Run): Json[] {
  return scenarios.relay.deliveries
    .slice(sentFrom)
    .filter((row) => row.session === host.id && row.data.includes(late.mark));
}

/** The consumers that `relay.holdMail` pauses, as the server lists them now. */
async function mailConsumers({ relay }: PiScenarios, session: string): Promise<Json[]> {
  const { consumers } = await jetstreamManager(relay.connection);
  const found: Json[] = [];
  for await (const each of consumers.list(STREAM)) {
    const { name, created, config, paused, num_ack_pending, num_pending, num_waiting } = each;
    const subjects = config.filter_subjects ?? [config.filter_subject];
    if (config.ack_policy === "none" || !subjects.includes(`notifications.agent.${session}`))
      continue;
    found.push({
      name,
      created,
      isPaused: paused === true,
      unanswered: num_ack_pending,
      pending: num_pending,
      waiting: num_waiting,
    });
  }
  return found;
}

/** The envelope of the newest message to a session, which has to be the one with `mark`. */
async function storedEnvelope(
  { relay }: PiScenarios,
  session: string,
  mark: string
): Promise<string> {
  await relay.storedMail(session, mark);
  const { streams } = await jetstreamManager(relay.connection);
  const last = await streams.getMessage(STREAM, {
    last_by_subj: `notifications.agent.${session}`,
  });
  const raw = last?.string() ?? "";
  premise(raw.includes(mark), "Another message came behind the late command");
  return raw;
}

/** Saves and returns what the session's store, Dispatch, the relay and the shell each hold of the command. */
async function snapshot(run: Run, stage: string): Promise<Seen> {
  const { scenarios, host, gate, dir, late, companion, verdict } = run;
  const { relay, door } = scenarios;
  await host.capture(`late-cut-${stage}`);
  const journal = await host.journal();
  const [attempts, told] = await Promise.all([
    host.dispatchSql(
      `select row_to_json(t) from (select attempt,created_at,accepted_at,state,error,command_outcome from public.message_deliveries where message_id='${late.id}' order by attempt) t`
    ),
    scenarios.told(host, late.id),
  ]);
  const records = recordsOf(journal, late);
  const rows = rowsWith(journal, host, late.mark);
  const seen: Seen = {
    at: Date.now(),
    stage,
    session: host.id,
    storage: host.storage,
    ...late,
    ran: door.ran(late.mark),
    requests: door.requests(late.mark).length,
    rows,
    saysItMayBeARepeat: rows.map((row) => saysItMayBeARepeat(rowText(row))),
    records,
    completions: records.filter(({ kind }) => kind === "completion"),
    attempts,
    told,
    accepts: asksOf(gate, late.id),
    copies: copiesOf(run).map((row) => ({ ...row, answers: relay.answers(row) })),
    companionRows: rowsWith(journal, host, companion),
  };
  writeJson(join(dir, `late-cut-${stage}.json`), seen);
  verdict.stages.push({
    stage,
    at: seen.at,
    ran: seen.ran,
    cards: rows.map(({ uuid, card }) => ({ uuid, card })),
    saysItMayBeARepeat: seen.saysItMayBeARepeat,
    records: records.map(({ kind, payload }) => ({ kind, outcome: payload.outcome?.kind })),
    accepts: seen.accepts.map(({ at, status, answer }) => ({ at, status, code: answer?.code })),
    companions: seen.companionRows.length,
  });
  return seen;
}

/** Refuses the run where Dispatch did take the attempt, since the command may then run. */
function assertNeverAccepted({ attempts, accepts }: Seen, when: string): void {
  const [only] = attempts;
  premise(
    attempts.length === 1 && only?.attempt === 1 && only.accepted_at === null,
    `${when} the message is not one attempt that Dispatch never accepted: ${JSON.stringify(attempts)}`
  );
  premise(
    accepts.every(({ status }) => status === undefined || status >= 300),
    `${when} Dispatch has accepted the attempt: ${JSON.stringify(accepts)}`
  );
}

function assertNotRun({ ran, told }: Seen, when: string): void {
  assert.equal(ran, 0, `${when} a command that Dispatch never accepted has run`);
  assert(
    !told.attempts.some(({ command_outcome: outcome }) => outcome === "ran"),
    `${when} Dispatch says that a command which it never accepted has run`
  );
}

/** Fails unless the command waits exactly at the run's cut, with nothing of its end saved. A stop at another place refuses the run. */
function assertAtTheCut({ cut }: Run, seen: Seen, when: string): void {
  assertNeverAccepted(seen, when);
  assertNotRun(seen, when);
  premise(seen.rows.length === 0, `${when} the card is already saved`);
  premise(
    seen.records.some(({ kind }) => kind === "hand-over") === cut.isHandedOver,
    `${when} the hand-over is ${cut.isHandedOver ? "not saved" : "already saved"}, which is not the cut of ${cut.name}`
  );
  assert.deepEqual(
    seen.completions,
    [],
    `${when} the message has a completion although its card is not saved`
  );
}

/** Fails unless the command is one card with one completion for that card, and never ran. */
function assertOneCard({ cut }: Run, seen: Seen, when: string): Saved {
  const { rows, completions } = seen;
  assertNeverAccepted(seen, when);
  assertNotRun(seen, when);
  assert.equal(
    seen.companionRows.length,
    1,
    `${when} the ordinary message behind the command does not show once`
  );
  const outcomes = completions.map(({ payload }) => payload.outcome);
  const [row] = rows;
  assert(
    row !== undefined,
    `${cut.red}. ${when} it has no card, and its completions are ${JSON.stringify(outcomes)}`
  );
  assert.equal(rows.length, 1, `${when} the command shows more than once`);
  assert.equal(row.card, true, `${when} the command shows as the person's own turn, not as a card`);
  assert.equal(completions.length, 1, `${when} the command does not have one completion`);
  const { id, payload } = completions[0]!;
  assert.equal(
    payload.confirmation,
    "confirmed",
    `${when} the completion does not say that the store holds the card`
  );
  assert.equal(
    payload.outcome.kind,
    "conversation",
    `${when} the completion does not say that the conversation shows the command`
  );
  assert.equal(
    payload.outcome.effect?.row.location.entryId,
    row.uuid,
    `${when} the completion does not name the command's card`
  );
  assert.deepEqual(
    seen.saysItMayBeARepeat,
    [cut.isHandedOver],
    cut.isHandedOver
      ? `${when} the card after a saved hand-over must carry the R10 repeat warning`
      : `${when} the card with no saved hand-over must not carry the R10 repeat warning`
  );
  return { card: row.uuid, completion: id };
}

/** Tells why the command settled without a stop at the hook. It always throws. */
async function endedBeforeTheCut(run: Run): Promise<never> {
  const when = "Before any kill,";
  const seen = await snapshot(run, "ended-before-the-cut");
  assertNeverAccepted(seen, when);
  assertNotRun(seen, when);
  premise(
    seen.accepts.some(isTooOld),
    `Dispatch did not refuse the command as too old: ${JSON.stringify(seen.accepts)}`
  );
  premise(
    seen.rows.length === 0,
    `The command's card was saved, and the product did not stop at "${REFUSED}" before it`
  );
  assert.fail(
    `${when} the command that Dispatch refused as too old settled without a card: ${JSON.stringify(seen.completions.map(({ payload }) => payload.outcome))}`
  );
}

/** Lets the session save the hand-over of the command, and stops it again before the card. */
async function passTheHandOver({ scenarios, host, late, verdict }: Run): Promise<void> {
  const from = await asSetup(scenarios.eventCount(host));
  await asSetup(host.control(SAVED, "hold", late.eventId));
  const stop = await reached(
    "Pi to stop after it has saved the command's hand-over",
    async () =>
      jsonl(await host.file("events"))
        .slice(from)
        .find((row) => row.operation === SAVED && row.identity?.eventId === late.eventId),
    CUT_MS
  );
  verdict.stopAfterTheHandOver = stop;
  const kinds = recordsOf(await asSetup(host.journal()), late)
    .filter(({ id }) => stop.recordIds?.includes(id))
    .map(({ kind }) => kind);
  premise(
    kinds.includes("hand-over"),
    `Pi stopped after it had saved another record than the hand-over: ${JSON.stringify(kinds)}`
  );
}

/** Lets the mail go and waits until the session, refused by Dispatch, stands at the run's cut. */
async function reachTheCut(run: Run, letMailGo: () => Promise<void>): Promise<Json> {
  const { scenarios, host, gate, late, sentFrom, verdict } = run;
  const { relay } = scenarios;
  const from = await asSetup(scenarios.eventCount(host));
  await asSetup(host.control(REFUSED, "hold", late.eventId));
  const consumers = await asSetup(mailConsumers(scenarios, host.id));
  verdict.consumersBeforeTheRelease = consumers;
  premise(
    consumers.length > 0 && consumers.every(({ isPaused }) => isPaused),
    `The restart ended the hold of the session's mail: ${JSON.stringify(consumers)}`
  );
  premise(copiesOf(run).length === 0, "The late command left Envoy while the mail was held");
  await asSetup(letMailGo());

  const delivery = await reached(
    "the late command to reach the second process",
    () => copiesOf(run)[0],
    STEP_MS
  );
  verdict.delivery = delivery;
  premise(
    JSON.parse(delivery.data).event_id === late.eventId,
    "The delivered command is not the stored message that the hold names"
  );
  premise(
    !Object.keys(delivery.headers).some((name) => name.toLowerCase() === FIRST_HANDLING),
    "The listener says that this process is the first to handle the message, so Dispatch may still accept it"
  );
  const stop = await reached(
    `Pi to stop at "${REFUSED}" for the late command`,
    async () => {
      const held = jsonl(await host.file("events"))
        .slice(from)
        .find((row) => row.operation === REFUSED && row.identity?.eventId === late.eventId);
      if (held !== undefined) return held;
      return relay.answered(host.id, late.mark, sentFrom) === undefined
        ? undefined
        : endedBeforeTheCut(run);
    },
    CUT_MS
  );
  verdict.stopBeforeTheHandOver = stop;
  const { binding, identity } = stop;
  premise(
    binding.sessionId === host.id &&
      identity.sessionId === host.id &&
      identity.person?.id === late.id &&
      identity.person.attempt === 1,
    `The stop is not for the first attempt of the late command: ${JSON.stringify(stop)}`
  );
  const refusal = await reached(
    "the gate to have the whole of Dispatch's answer",
    () => asksOf(gate, late.id).findLast(({ answer }) => answer !== undefined),
    STEP_MS
  );
  verdict.refusal = refusal;
  premise(
    isTooOld(refusal) && refusal.endedAt !== undefined && refusal.endedAt <= stop.at,
    `The session did not stop behind Dispatch's own refusal ACCEPT_STALE: ${JSON.stringify(refusal)}`
  );
  if (run.cut.isHandedOver) await passTheHandOver(run);
  assertAtTheCut(run, await asSetup(snapshot(run, "held")), "At the cut,");
  relay.assertHeld(delivery);
  return delivery;
}

/** Kills the session at the cut and judges what comes back, then twice restarts it and gives it two more copies. */
async function killAndReturn(run: Run, delivery: Json): Promise<void> {
  const { scenarios, host, gate, late, companion, sentFrom, verdict } = run;
  const { relay } = scenarios;
  let killedAt = 0;
  let copiesFrom = 0;
  await scenarios.restart(host, async () => {
    const killed = await snapshot(run, "killed");
    verdict.isAttemptSavedAtTheKill = killed.records.some(
      ({ kind }) => kind === "acceptance-attempt"
    );
    assertAtTheCut(run, killed, "After the kill,");
    relay.assertHeld(delivery);
    killedAt = Date.now();
    copiesFrom = relay.deliveries.length;
  });
  await relay.settled(host.id, late.mark, copiesFrom);
  await scenarios.shown(host, companion);
  await relay.settled(host.id, companion, sentFrom);
  await Bun.sleep(QUIET_MS);
  const returned = await snapshot(run, "returned");
  const asks = asksOf(gate, late.id).filter(({ at }) => at >= killedAt);
  verdict.asksAfterTheKill = asks;
  const saved = assertOneCard(run, returned, "After the return,");
  verdict.saved = saved;
  const { recordedAt } = returned.completions[0]!;
  if (!run.cut.isHandedOver) {
    assert(
      asks.some((ask) => isTooOld(ask) && ask.endedAt !== undefined && ask.endedAt <= recordedAt),
      `After the return, the command became a card without a new refusal from Dispatch: ${JSON.stringify(asks)}`
    );
  }

  for (const round of [1, 2]) {
    await scenarios.restart(host);
    await relay.done(await relay.redeliver(delivery));
    await relay.replay(delivery, host.id);
    await Bun.sleep(QUIET_MS);
    const when = `After replay ${round},`;
    assert.deepEqual(
      assertOneCard(run, await snapshot(run, `replayed-${round}`), when),
      saved,
      `${when} the command has another card or another completion`
    );
  }
}

/** Takes every step. After a finding, a step that fails is only printed, so that it hides nothing. */
async function cleanUp(name: string, hasFailed: boolean, steps: readonly Step[]): Promise<void> {
  const failures: unknown[] = [];
  for (const [step, work] of steps)
    try {
      await work();
    } catch (error) {
      console.error(`${name} could not ${step}: ${error}`);
      failures.push(error);
    }
  if (!hasFailed && failures.length > 0)
    throw new AggregateError(failures, `The cleanup failed: ${failures.map(String).join("; ")}`);
}

/** Shows that a command within its minute runs, and that the gate sees Dispatch accept it. */
async function runWarmCommand(
  scenarios: PiScenarios,
  host: PiHost,
  gate: DispatchGate
): Promise<Json> {
  const { door, relay } = scenarios;
  const mark = randomUUID();
  const { id, delivery } = await asSetup(
    scenarios.personMail(host, door.command(mark), "steer", mark)
  );
  await asSetup(relay.done(delivery));
  const { attempts } = await asSetup(scenarios.told(host, id));
  const seen = { id, mark, ran: door.ran(mark), attempts, accepts: asksOf(gate, id) };
  premise(
    seen.ran === 1 &&
      attempts.at(-1)?.command_outcome === "ran" &&
      seen.accepts.some(({ status }) => status === 200),
    `A command within its minute did not run once through this route: ${JSON.stringify(seen)}`
  );
  return seen;
}

/**
 * Dispatch refuses a person's command as too old, and the host dies at `cut`, before it saves the card.
 * The command must come back as one card with one completion, and must never run.
 *
 * The command is sent to the first process and handed to the second. Dispatch still accepts an old attempt
 * from the process that the message was sent to, so a wait or an older time alone gives no refusal.
 */
async function lateCommandKilled(scenarios: PiScenarios, dir: string, cut: Cut): Promise<void> {
  const { relay, door, rig, selection } = scenarios;
  premise(selection.placement === "local", `${cut.name} needs a local Pi host`);
  const storage = process.env.HOST_RECORDS_PI_STORAGE;
  premise(
    storage === "file" || storage === "sql",
    `${cut.name} needs HOST_RECORDS_PI_STORAGE=file or HOST_RECORDS_PI_STORAGE=sql`
  );
  const gate = await asSetup(openDispatchGate(rig, selection.placement, dir));
  const host = scenarios.pi(dir, { storage });
  host.reachDispatchBy(gate);
  const verdict: Json = { schedule: cut.name, storage, stages: [] };
  let release: (() => Promise<void>) | undefined;
  const letMailGo = async (): Promise<void> => {
    await release?.();
    release = undefined;
  };
  let hasFailed = true;
  try {
    await asSetup(host.start());
    const first = await asSetup(host.state());
    premise(
      [REFUSED, SAVED].every((hook) => first.proofControls.includes(hook)),
      `The packed plugin has the proof controls ${first.proofControls}, and not both "${REFUSED}" and "${SAVED}". Build the product with its own pi.patch`
    );
    const confirming = await asSetup(scenarios.send(host, piTag("late-cut-confirmed")));
    await asSetup(scenarios.committed(host, confirming));
    await asSetup(relay.done(confirming));
    verdict.warm = await runWarmCommand(scenarios, host, gate);

    const mark = randomUUID();
    const sentFrom = relay.deliveries.length;
    release = await asSetup(relay.holdMail(host.id));
    const { id } = await asSetup(relay.person(host.id, door.command(mark), "steer"));
    premise(/^[0-9a-f-]{36}$/.test(id), `Dispatch gave the message the id ${id}`);
    const envelope = await asSetup(storedEnvelope(scenarios, host.id, mark));
    const { event_id: eventId } = JSON.parse(envelope) as Json;
    premise(typeof eventId === "string", "The stored command has no event id");
    const [aged] = await asSetup(
      host.dispatchSql(
        `with aged as (update public.message_deliveries set created_at = created_at - interval '2 minutes' where message_id = '${id}' returning attempt, created_at, accepted_at) select row_to_json(aged) from aged`
      )
    );
    premise(
      aged?.attempt === 1 && aged.accepted_at === null,
      `The late command is not a first attempt that nobody has taken: ${JSON.stringify(aged)}`
    );
    const companion = piTag("late-cut-companion");
    await asSetup(relay.agent(host.id, companion));

    await asSetup(scenarios.restart(host));
    const second = await asSetup(host.state());
    premise(second.pid !== first.pid, "The restart kept the process that the command was sent to");
    const late: Late = { id, eventId, mark };
    Object.assign(verdict, { ...late, aged, companion, pids: [first.pid, second.pid] });
    const run: Run = { cut, scenarios, host, gate, dir, late, companion, sentFrom, verdict };
    await killAndReturn(run, await reachTheCut(run, letMailGo));
    hasFailed = false;
  } catch (error) {
    verdict.ended = String(error);
    throw error;
  } finally {
    await cleanUp(cut.name, hasFailed, [
      ["write the verdict", () => writeJson(join(dir, "late-cut-verdict.json"), verdict)],
      ["let the session's mail go", letMailGo],
      ["close the gate", () => gate.close()],
    ]);
  }
}

/** The host dies after Dispatch's refusal and before the hand-over is saved. */
export async function piLateCommandKilledAfterRefusal(
  scenarios: PiScenarios,
  dir: string
): Promise<void> {
  await lateCommandKilled(scenarios, dir, BEFORE_THE_HAND_OVER);
}

/** The host dies after the hand-over is saved and before the card is. */
export async function piLateCommandKilledAfterHandOver(
  scenarios: PiScenarios,
  dir: string
): Promise<void> {
  await lateCommandKilled(scenarios, dir, AFTER_THE_HAND_OVER);
}
