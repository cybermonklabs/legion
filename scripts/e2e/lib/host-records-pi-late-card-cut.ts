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

const NAME = "late-command-killed-after-refusal";
/** The only failure that a control on an older product may end with. */
const RED =
  "A command that Dispatch never accepted must return as one card after a kill between Dispatch's refusal and its saved line";
const HOOK = "before-hand";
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

function acceptsOf(gate: DispatchGate, message: string): AcceptRead[] {
  return gate.acceptReads.filter((row) => row.message === message && row.path.endsWith("/accept"));
}

function isTooOld({ attempt, status, answer }: AcceptRead): boolean {
  return attempt === 1 && status === 409 && answer?.code === "ACCEPT_STALE";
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
    accepts: acceptsOf(gate, late.id),
    copies: copiesOf(run).map((row) => ({ ...row, answers: relay.answers(row) })),
    companionRows: rowsWith(journal, host, companion),
  };
  writeJson(join(dir, `late-cut-${stage}.json`), seen);
  verdict.stages.push({
    stage,
    at: seen.at,
    ran: seen.ran,
    cards: rows.map(({ uuid, card }) => ({ uuid, card })),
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

/** Fails unless the attempt is begun and nothing of its end is saved. A hold at another place refuses the run. */
function assertAtTheCut(seen: Seen, when: string): void {
  const kinds = seen.records.map(({ kind }) => kind);
  assertNeverAccepted(seen, when);
  assertNotRun(seen, when);
  premise(
    seen.rows.length === 0 && !kinds.includes("hand-over"),
    `${when} the card or its hand-over is already saved, so "${HOOK}" does not hold before them`
  );
  assert.deepEqual(
    seen.completions,
    [],
    `${when} the message has a completion although its card is not saved`
  );
  premise(
    kinds.includes("acceptance-attempt"),
    `${when} the session has not saved that it asked Dispatch for the message`
  );
}

/** Fails unless the command is one card with one completion for that card, and never ran. */
function assertOneCard(host: PiHost, seen: Seen, when: string): Saved {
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
    `${RED}. ${when} it has no card, and its completions are ${JSON.stringify(outcomes)}`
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
    `The command's card was saved, and the product did not stop at "${HOOK}" before it`
  );
  assert.fail(
    `${when} the command that Dispatch refused as too old settled without a card: ${JSON.stringify(seen.completions.map(({ payload }) => payload.outcome))}`
  );
}

/** Lets the mail go and waits until the session, refused by Dispatch, is about to save the hand-over. */
async function reachTheCut(run: Run, letMailGo: () => Promise<void>): Promise<Json> {
  const { scenarios, host, gate, late, sentFrom, verdict } = run;
  const { relay } = scenarios;
  const from = await scenarios.eventCount(host);
  await host.control(HOOK, "hold", late.eventId);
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
  const cut = await reached(
    `Pi to stop at "${HOOK}" for the late command`,
    async () => {
      const held = jsonl(await host.file("events"))
        .slice(from)
        .find((row) => row.operation === HOOK && row.identity?.eventId === late.eventId);
      if (held !== undefined) return held;
      return relay.answered(host.id, late.mark, sentFrom) === undefined
        ? undefined
        : endedBeforeTheCut(run);
    },
    CUT_MS
  );
  verdict.cut = cut;
  const { binding, identity } = cut;
  premise(
    binding.sessionId === host.id &&
      identity.sessionId === host.id &&
      identity.person?.id === late.id &&
      identity.person.attempt === 1,
    `The hold is not for the first attempt of the late command: ${JSON.stringify(cut)}`
  );
  const refusal = await reached(
    "the gate to have the whole of Dispatch's answer",
    () => acceptsOf(gate, late.id).findLast(({ answer }) => answer !== undefined),
    STEP_MS
  );
  verdict.refusal = refusal;
  premise(
    isTooOld(refusal) && refusal.at <= cut.at,
    `The session did not stop behind Dispatch's own refusal ACCEPT_STALE: ${JSON.stringify(refusal)}`
  );
  assertAtTheCut(await snapshot(run, "held"), "At the hold,");
  relay.assertHeld(delivery);
  return delivery;
}

/** Kills the held process and judges what comes back, then twice restarts the session and gives it two more copies. */
async function killAndReturn(run: Run, delivery: Json): Promise<void> {
  const { scenarios, host, gate, late, companion, sentFrom, verdict } = run;
  const { relay } = scenarios;
  let killedAt = 0;
  let copiesFrom = 0;
  await scenarios.restart(host, async () => {
    assertAtTheCut(await snapshot(run, "killed"), "After the kill,");
    relay.assertHeld(delivery);
    killedAt = Date.now();
    copiesFrom = relay.deliveries.length;
  });
  await relay.settled(host.id, late.mark, copiesFrom);
  await scenarios.shown(host, companion);
  await relay.settled(host.id, companion, sentFrom);
  await Bun.sleep(QUIET_MS);
  const saved = assertOneCard(host, await snapshot(run, "returned"), "After the return,");
  verdict.saved = saved;
  verdict.asksAfterTheKill = acceptsOf(gate, late.id).filter(({ at }) => at >= killedAt);

  for (const round of [1, 2]) {
    await scenarios.restart(host);
    await relay.done(await relay.redeliver(delivery));
    await relay.replay(delivery, host.id);
    await Bun.sleep(QUIET_MS);
    const when = `After replay ${round},`;
    assert.deepEqual(
      assertOneCard(host, await snapshot(run, `replayed-${round}`), when),
      saved,
      `${when} the command has another card or another completion`
    );
  }
}

/** Takes every step. After a finding, a step that fails is only printed, so that it hides nothing. */
async function cleanUp(hasFailed: boolean, steps: readonly Step[]): Promise<void> {
  const failures: unknown[] = [];
  for (const [name, work] of steps)
    try {
      await work();
    } catch (error) {
      console.error(`${NAME} could not ${name}: ${error}`);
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
  const { id, delivery } = await scenarios.personMail(host, door.command(mark), "steer", mark);
  await relay.done(delivery);
  const { attempts } = await scenarios.told(host, id);
  const seen = { id, mark, ran: door.ran(mark), attempts, accepts: acceptsOf(gate, id) };
  premise(
    seen.ran === 1 &&
      attempts.at(-1)?.command_outcome === "ran" &&
      seen.accepts.some(({ status }) => status === 200),
    `A command within its minute did not run once through this route: ${JSON.stringify(seen)}`
  );
  return seen;
}

/**
 * Dispatch refuses a person's command as too old, and the host dies before it saves the card.
 * The command must come back as one card with one completion, and must never run.
 *
 * The command is sent to the first process and handed to the second. Dispatch still accepts an old attempt
 * from the process that the message was sent to, so a wait or an older time alone gives no refusal.
 */
export async function piLateCommandKilledAfterRefusal(
  scenarios: PiScenarios,
  dir: string
): Promise<void> {
  const { relay, door, rig, selection } = scenarios;
  premise(selection.placement === "local", `${NAME} needs a local Pi host`);
  const storage = process.env.HOST_RECORDS_PI_STORAGE;
  premise(
    storage === "file" || storage === "sql",
    `${NAME} needs HOST_RECORDS_PI_STORAGE=file or HOST_RECORDS_PI_STORAGE=sql`
  );
  const gate = await openDispatchGate(rig, selection.placement, dir);
  const host = scenarios.pi(dir, { storage });
  host.reachDispatchBy(gate);
  const verdict: Json = { schedule: NAME, storage, stages: [] };
  let release: (() => Promise<void>) | undefined;
  const letMailGo = async (): Promise<void> => {
    await release?.();
    release = undefined;
  };
  let hasFailed = true;
  try {
    await host.start();
    const first = await host.state();
    premise(
      first.proofControls.includes(HOOK),
      `The packed plugin has no "${HOOK}" proof control. Build the product with its own pi.patch`
    );
    const confirming = await scenarios.send(host, piTag("late-cut-confirmed"));
    await scenarios.committed(host, confirming);
    await relay.done(confirming);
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

    await scenarios.restart(host);
    const second = await host.state();
    premise(second.pid !== first.pid, "The restart kept the process that the command was sent to");
    const late: Late = { id, eventId, mark };
    Object.assign(verdict, { ...late, aged, companion, pids: [first.pid, second.pid] });
    const run: Run = { scenarios, host, gate, dir, late, companion, sentFrom, verdict };
    await killAndReturn(run, await reachTheCut(run, letMailGo));
    hasFailed = false;
  } catch (error) {
    verdict.ended = String(error);
    throw error;
  } finally {
    await cleanUp(hasFailed, [
      ["write the verdict", () => writeJson(join(dir, "late-cut-verdict.json"), verdict)],
      ["let the session's mail go", letMailGo],
      ["close the gate", () => gate.close()],
    ]);
  }
}
