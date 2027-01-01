import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { mkdirSync } from "node:fs";
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { asSetup, premise, reached } from "./host-records-codex-code-mode";
import { type DispatchGate, openDispatchGate } from "./host-records-dispatch-gate";
import type { PiHost } from "./host-records-pi-host";
import { piEntries, piRecords, piRows } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { type Json, jsonl, record, rowText, until } from "./host-records-runtime";

export type PiDeadlineEdge = "hung" | "slow-refusal";

const WARNING = "Envoy cannot use this session's message records";
const RESTORED = "Envoy can use this session's message records again";
const LIMIT_MS = 60_000;
const SHORT_MS = 2_000;
const NEAR_UNDER_MS = 57_000;
const FIRST_REFUSAL_MS = 4_000;
const FIRST_REFUSAL_LATEST_MS = 4_500;
const SLOW_WARNING_LATEST_MS = 62_000;
const RELEASE_MS = { hung: 61_250, "slow-refusal": 62_250 } as const;
const RELEASE_DRIFT_MS = 500;
const AFTER_RELEASE_MS = 30_000;
const NO_START = "Pi deadline edge: an accepted command whose store question exceeded one minute must have shell count 0";
const DEADLINE_REPLY = "The command was not run: this session could not start it within 60 seconds. Send it as a new message to run it.";

interface Accepted {
  readonly id: string;
  readonly eventId: string;
  readonly floor: number;
  readonly mark: string;
  readonly storedAt: number;
  readonly receivedAt: number;
  readonly command: string;
  readonly acceptedAt: number;
}

interface Warning {
  readonly id: string;
  readonly at: number;
  readonly observedAt: number;
  readonly text: string;
}

async function proof(host: PiHost): Promise<Json[]> {
  return jsonl(await host.file("events"));
}

function sameBatch(event: Json, first: Json): boolean {
  return event.identity?.eventId === first.identity.eventId &&
    event.binding?.sessionId === first.binding.sessionId &&
    JSON.stringify(event.recordIds) === JSON.stringify(first.recordIds);
}

function proofIdentity(identity: Json): Json {
  const { sessionId, source, eventId, sourceEventId, dedupeKey, person } = identity;
  return {
    sessionId, source,
    ...(eventId === undefined ? {} : { eventId }),
    ...(sourceEventId === undefined ? {} : { sourceEventId }),
    ...(dedupeKey === undefined ? {} : { dedupeKey }),
    ...(person === undefined ? {} : {
      person: {
        resource: person.resource, id: person.id, target: person.target,
        mode: person.mode, attempt: person.attempt,
      },
    }),
  };
}

function warnings(raw: string): Warning[] {
  const held = piEntries(raw).flatMap((entry): Warning[] =>
    entry.type === "custom" && entry.customType === "envoy-replay-notice" &&
      typeof entry.data?.content === "string" && entry.data.content.includes(WARNING)
      ? [{ id: entry.data.id, at: Date.parse(entry.timestamp), observedAt: Date.now(), text: entry.data.content }]
      : []
  );
  const shown = piRows(raw, "").flatMap((row): Warning[] => {
    const text = rowText(row);
    return text.includes(WARNING)
      ? [{ id: row.uuid, at: Date.parse(row.entry.timestamp), observedAt: Date.now(), text }]
      : [];
  });
  return shown.length > 0 ? shown.map((warning) => {
    const kept = held.find((entry) => entry.text === warning.text && entry.at < warning.at);
    return kept === undefined ? warning : { ...warning, at: kept.at };
  }) : held;
}

async function accepted(
  scenarios: PiScenarios,
  host: PiHost,
  gate: DispatchGate,
  dir: string,
): Promise<Accepted> {
  const floor = scenarios.relay.deliveries.length;
  const mark = randomUUID();
  gate.become("answers-accepts-late");
  const command = scenarios.door.command(mark);
  const sent = await asSetup(scenarios.relay.person(host.id, command, "steer"));
  const delivery = await asSetup(scenarios.relay.delivery(host.id, sent.id, floor));
  const envelope = JSON.parse(delivery.data) as Json;
  const storedAt = Date.parse([delivery.headers["Envoy-Stored-At"]].flat()[0]);
  premise(Number.isFinite(storedAt), "The relay frame does not say when Envoy stored the command");
  const acceptedAt = await reached("Dispatch to accept the actual Pi deadline command", async () => {
    const thread = await asSetup(scenarios.relay.messageThread(sent.id));
    const attempts = thread.message.deliveries as Json[];
    assert.equal(scenarios.door.ran(mark), 0, "The command ran while its real Dispatch acceptance reply was held");
    premise(attempts.length === 1, "The boundary setup changed the command's attempt count");
    return attempts[0]?.accepted_at == null ? undefined : Date.parse(attempts[0].accepted_at);
  }, 8_000);
  premise(Number.isFinite(acceptedAt), "Dispatch's acceptance has no timestamp");
  const value = {
    id: sent.id as string, eventId: envelope.event_id as string, floor, mark, acceptedAt,
    storedAt: Math.min(storedAt, delivery.at), receivedAt: delivery.at as number, command,
  };
  record(join(dir, "deadline-edge.jsonl"), { step: "accepted-before-store", ...value, at: Date.now() });
  return value;
}

async function holdQueued(
  scenarios: PiScenarios,
  host: PiHost,
  gate: DispatchGate,
  sent: Accepted,
  dir: string,
): Promise<Json> {
  const from = (await asSetup(proof(host))).length;
  await asSetup(host.control("append", "hold", sent.eventId));
  const openedAt = Date.now();
  gate.become("open");
  const held = await reached("the genuine accepted command's queued-save hold", async () => {
    const events = (await asSetup(proof(host))).slice(from);
    assert.equal(scenarios.door.ran(sent.mark), 0, "The command ran before the queued save returned");
    premise(!events.some((event) => event.operation === "append" &&
      event.identity?.eventId === sent.eventId && event.phase === undefined),
      "The deadline schedule requires its source-guarded proof observation patch");
    return events.find((event) => event.operation === "append" &&
      event.phase === "held" && event.identity?.eventId === sent.eventId);
  }, 8_000);
  const entered = (await asSetup(proof(host))).slice(from).find((event) =>
    event.operation === "append" && event.phase === "entered" && sameBatch(event, held));
  premise(entered !== undefined, "The proof did not record the first unanswered save call");
  const taken = JSON.stringify([entered.recordKinds, entered.commandStates]);
  premise(taken === '[["command-state"],["queued"]]',
    `The hold took another save than the accepted command's queued state: ${taken}`);
  assert.deepEqual(entered.commands, [sent.command], "The held call saved another shell command");
  assert.equal(entered.identity.person?.id, sent.id, "The held save named another Dispatch message");
  assert.equal(entered.identity.person?.attempt, 1, "The held save named another attempt");
  assert.equal(entered.identity.source, "dispatch", "The held save named another source");
  assert.equal(entered.identity.person?.resource, "message", "The held save named another person resource");
  assert.equal(entered.identity.person?.target, `session:${host.id}`, "The held save named another target");
  assert.equal(entered.identity.person?.mode, "steer", "The held save named another delivery mode");
  assert.equal(entered.identity.sessionId, host.id, "The held save named another Pi session");
  assert.equal(entered.binding.sessionId, host.id, "The held save had another binding");
  premise(entered.at >= sent.acceptedAt, "The save was held before Dispatch accepted the command");
  premise(entered.at >= openedAt && entered.at - openedAt < 2_000,
    "The queued-save entry did not follow this gate's acceptance-answer release");
  premise(entered.at - sent.acceptedAt < 2_000, "The acceptance-to-save setup drifted by two seconds");
  premise(held.at - entered.at >= 0 && held.at - entered.at <= 100,
    "Proof logging delayed entry into the save hold by over 100 ms");
  record(join(dir, "deadline-edge.jsonl"), { step: "first-unanswered-store-call", sent, openedAt, entered, held, observedAt: Date.now() });
  return { ...entered, openedAt };
}

async function holdUntil(
  scenarios: PiScenarios,
  host: PiHost,
  sent: Accepted,
  first: Json,
  duration: number,
  observed: Map<string, Warning>,
): Promise<void> {
  const end = first.at + duration;
  while (Date.now() + 400 < end) {
    assert.equal(scenarios.door.ran(sent.mark), 0, "The shell ran while its queued save still had no answer");
    const raw = await host.journal();
    for (const warning of warnings(raw)) {
      const previous = observed.get(warning.text);
      if (previous === undefined || warning.at < previous.at) observed.set(warning.text, warning);
    }
    assert.equal(piRows(raw, host.id).filter((row) => rowText(row).includes(sent.mark)).length, 0,
      "The accepted waiting command showed as a card");
    const deliveries = scenarios.relay.deliveries.slice(sent.floor).filter((row) =>
      row.session === host.id && row.data.includes(sent.id));
    premise(deliveries.length > 0, "The waiting command has no actual relay frame");
    for (const delivery of deliveries) scenarios.relay.assertHeld(delivery);
    await Bun.sleep(Math.min(250, Math.max(0, end - Date.now() - 400)));
  }
  await Bun.sleep(Math.max(0, end - Date.now()));
}

async function outcome(
  scenarios: PiScenarios,
  host: PiHost,
  sent: Accepted,
  first: Json,
  expected: 0 | 1,
  gate: DispatchGate,
  dir: string,
): Promise<void> {
  await scenarios.relay.settled(host.id, sent.id, sent.floor, 120_000);
  const commandOutcome = await until("Dispatch to hold the deadline command result", () =>
    scenarios.relay.commandOutcome(host.id, sent.id), 60_000);
  const thread = await scenarios.relay.messageThread(sent.id);
  const attempts = thread.message.deliveries as Json[];
  const replies = (thread.replies ?? []) as Json[];
  const rows = await scenarios.rows(host, sent.mark);
  const records = piRecords(await host.journal());
  const heldRecords = records.filter((entry) => first.recordIds.includes(entry.id));
  const refusal = gate.triesOf(sent.id).find((entry) => entry.sent.body === DEADLINE_REPLY);
  record(join(dir, "deadline-edge.jsonl"), {
    step: "behavior", sent, first, ran: scenarios.door.ran(sent.mark), commandOutcome,
    refusedAt: refusal?.at, attempts, replies, cards: rows, heldRecords, at: Date.now(),
  });
  const refusalMayBeDue = refusal !== undefined && refusal.at >= sent.storedAt + LIMIT_MS &&
    commandOutcome === "not_sent" && scenarios.door.ran(sent.mark) === 0 && rows.length === 0;
  premise(expected === 0 || !refusalMayBeDue,
    "The command was refused so late that its store can have been silent for 60 seconds in all");
  assert.equal(scenarios.door.ran(sent.mark), expected, expected === 0 ? NO_START :
    "Pi deadline edge: a command whose store answered within 60 seconds must have shell count 1");
  assert.equal(commandOutcome, expected === 0 ? "not_sent" : "ran",
    "Dispatch reported the wrong command outcome at the store deadline");
  assert.equal(attempts.length, 1, "The deadline changed the command's Dispatch attempt count");
  assert.equal(replies.length, 1, "The sender did not receive exactly one command result");
  if (expected === 0) {
    assert.equal(rows.length, 0, "The accepted-late command was incorrectly delivered as a card");
    assert.equal(replies[0]?.body, DEADLINE_REPLY,
      "Pi deadline edge: not_sent must be caused by the actual 60-second command deadline");
    const sentReplies = gate.triesOf(sent.id);
    assert(sentReplies.length > 0 && sentReplies.every((entry) =>
      entry.sent.body === DEADLINE_REPLY && entry.sent.command_outcome === "not_sent" &&
      entry.sent.actor?.kind === "session" && entry.sent.actor.id === host.id && entry.sent.attempt === 1),
      "Pi deadline edge: the actual command reply POST did not carry the deadline cause and exact attempt");
    assert(!replies.some(({ body }) => /HOST-RECORDS-SHELL-RAN|\bis still running\b/i.test(body ?? "")),
      "Dispatch falsely reported that an expired command was running or ran");
  } else {
    assert(replies[0]?.body.includes(`HOST-RECORDS-SHELL-RAN ${sent.mark}`),
      "The command whose store answered within 60 seconds did not return the actual shell output");
  }
  assert.equal(heldRecords.length, 1, "The released save did not commit its actual queued record once");
  assert.equal(heldRecords[0]?.kind, "command-state");
  assert.equal(heldRecords[0]?.payload.state, "queued");
  const queued = records.filter((entry) => entry.kind === "command-state" &&
    entry.payload.identity?.person?.id === sent.id && entry.payload.identity.person.attempt === 1 &&
    entry.payload.state === "queued");
  assert.equal(queued.length, 1, "The journal has more than one queued record for the actual command attempt");
  assert.equal(heldRecords[0]?.payload.command, sent.command, "The queued record contains another command");
  assert.deepEqual(proofIdentity(heldRecords[0]?.payload.identity), first.identity,
    "The queued record changed its publication/person identity");
  assert.equal(heldRecords[0]?.sessionId, host.id, "The queued record belongs to another session");
  assert.equal(heldRecords[0]?.journalId, first.binding.journalId, "The queued record belongs to another journal");
  const snapshot = replies.map(({ id, body }) => ({ id, body }));
  await scenarios.restart(host);
  const delivery = scenarios.relay.deliveries.slice(sent.floor).find((row) =>
    row.session === host.id && row.data.includes(sent.id));
  premise(delivery !== undefined, "No actual command envelope was captured for replay");
  await scenarios.relay.done(await scenarios.relay.deliverDirectly(host.id, delivery.data));
  await Bun.sleep(1_000);
  assert.equal(scenarios.door.ran(sent.mark), expected, "A restart or replay launched the deadline command again");
  const replayed = await scenarios.relay.messageThread(sent.id);
  assert.deepEqual((replayed.replies ?? []).map(({ id, body }: Json) => ({ id, body })), snapshot,
    "A restart or replay sent a false second command reply");
  if (expected === 0)
    assert.equal((await scenarios.rows(host, sent.mark)).length, 0, "The expired command became a card after replay");
  record(join(dir, "deadline-edge.jsonl"), { step: "replay-stable", sent, expected, replies: snapshot, at: Date.now() });
}

async function one(scenarios: PiScenarios, dir: string, kind: PiDeadlineEdge, late: boolean, holdMs?: number): Promise<void> {
  mkdirSync(dir, { recursive: true });
  const storage = process.env.HOST_RECORDS_PI_STORAGE;
  premise(storage === "file" || storage === "sql",
    "Set HOST_RECORDS_PI_STORAGE explicitly to file or sql for each deadline run");
  const host = scenarios.pi(dir, { storage });
  premise(host.storage === storage, "PiHost chose another deadline-proof store");
  const stored = await asSetup(readFile(join(dir, "actual-storage.jsonl"), "utf8").then(jsonl));
  premise(stored.length === 1, "The fixture did not record exactly one actual storage selection");
  premise(stored[0]?.storage === storage, "The actual Pi storage selection differs from the requested store");
  const gate = await asSetup(openDispatchGate(scenarios.rig, scenarios.selection.placement, dir));
  host.reachDispatchBy(gate);
  host.requireProofHook();
  const stopWatching = scenarios.relay.watchTurns(host.id);
  try {
    await asSetup(host.start());
    const sent = await accepted(scenarios, host, gate, dir);
    const first = await holdQueued(scenarios, host, gate, sent, dir);
    record(join(dir, "deadline-edge.jsonl"), { step: "hold-observed", kind, late, first, at: Date.now() });
    const observed = new Map<string, Warning>();
    let firstRefusal: Json | undefined;
    if (late && kind === "slow-refusal") {
      await holdUntil(scenarios, host, sent, first, FIRST_REFUSAL_MS, observed);
      premise(Date.now() - first.at <= FIRST_REFUSAL_LATEST_MS,
        "Timing drift prevented the first refusal from preceding the five-second silence check");
      await asSetup(host.control("append", "unavailable", sent.eventId));
      firstRefusal = await asSetup(until("the queued save's actual first refusal", async () =>
        (await proof(host)).find((event) => event.operation === "append" &&
          sameBatch(event, first) && event.phase === "refused"), 1_000));
      premise(firstRefusal.at - first.at >= FIRST_REFUSAL_MS &&
        firstRefusal.at - first.at <= FIRST_REFUSAL_LATEST_MS,
        "The real first refusal was outside the 4.0–4.5 second window");
    }
    const requestedMs = holdMs ?? (late ? RELEASE_MS[kind] : SHORT_MS);
    await holdUntil(scenarios, host, sent, first, requestedMs, observed);
    const clearingAt = Date.now();
    premise(clearingAt - first.at >= requestedMs && clearingAt - first.at <= requestedMs + RELEASE_DRIFT_MS,
      "Timing drift moved the store release outside the deadline discrimination window");
    assert.equal(scenarios.door.ran(sent.mark), 0, "The shell ran before the held save was released");
    for (const delivery of scenarios.relay.deliveries.slice(sent.floor).filter((row) =>
      row.session === host.id && row.data.includes(sent.id))) scenarios.relay.assertHeld(delivery);
    await asSetup(host.clearControl());
    const events = await until(firstRefusal === undefined
      ? "the held queued save to go on after its release"
      : "the product to ask the store again after its release", async () => {
      const rows = (await proof(host)).filter((event) => sameBatch(event, first));
      premise(firstRefusal !== undefined || !rows.some((event) => event.phase === "refused"),
        "The proof refused the hung save instead of leaving it unanswered");
      return rows.some((event) => event.operation === "after-append" || (firstRefusal === undefined
        ? event.phase === "released"
        : event.phase === "entered" && event.at >= clearingAt)) ? rows : undefined;
    }, AFTER_RELEASE_MS);
    const saved = await until("the actual held recordIds to finish their real append", async () =>
      (await proof(host)).find((event) => event.operation === "after-append" &&
        event.phase === "entered" && sameBatch(event, first)), AFTER_RELEASE_MS);
    const savedSeenAt = Date.now();
    if (firstRefusal === undefined) {
      const released = events.find((event) => event.phase === "released");
      premise(released !== undefined && released.at - first.at <= requestedMs + RELEASE_DRIFT_MS,
        "The actual held-save release drifted outside the deadline window");
    } else {
      assert(events.filter((event) => event.phase === "refused").length >= 2,
        "The slow first refusal was not followed by a genuine retry");
    }
    const answerBefore = late
      ? kind === "hung" ? first.openedAt + 65_000 : Math.min(first.openedAt + 64_000, firstRefusal!.at + LIMIT_MS)
      : sent.storedAt + LIMIT_MS - RELEASE_DRIFT_MS;
    premise(saved.at >= clearingAt && saved.at < answerBefore && savedSeenAt < answerBefore,
      "The actual save answered too late to decide this side of the 60-second deadline");
    record(join(dir, "deadline-edge.jsonl"), {
      step: "released-and-saved", kind, late, first, firstRefusal, clearingAt, requestedMs, saved, answerBefore,
      elapsedMs: clearingAt - first.at, actualSaveMs: saved.at - first.at, events, warnings: [...observed.values()],
    });
    for (const warning of warnings(await host.journal())) {
      const previous = observed.get(warning.text);
      if (previous === undefined || warning.at < previous.at) observed.set(warning.text, warning);
    }
    await host.capture("released");
    await outcome(scenarios, host, sent, first, late ? 0 : 1, gate, dir);
    if (late) {
      const notices = [...observed.values()];
      record(join(dir, "deadline-edge.jsonl"), {
        step: "warning-cause", kind, first, firstRefusal, receivedAt: sent.receivedAt,
        notices, scope: kind === "hung" ? "no early or repeated warning; five-second boundary tick may fall after recovery" : "first-question origin",
      });
      assert(notices.length <= 1, "Pi warning cause: the outage produced repeated warnings before release");
      for (const warning of notices)
        assert(Number.isFinite(warning.at) && warning.at - sent.receivedAt > LIMIT_MS,
          "Pi warning cause: a warning was produced before the actual message waited more than 60 seconds");
      if (kind === "slow-refusal") {
        assert.equal(notices.length, 1, "Pi warning cause: the slow-refusal outage produced no warning before recovery");
        assert(notices[0]!.at - first.at <= SLOW_WARNING_LATEST_MS &&
          notices[0]!.observedAt - first.at <= SLOW_WARNING_LATEST_MS,
          "Pi warning cause: the warning used the delayed first refusal rather than the unanswered question");
      }
      await host.prompt(`HOST-RECORDS-PI-deadline-warning-read-${randomUUID()}`);
      await until("the actual conversation to retain exactly the notices produced before recovery", async () => {
        const rows = piRows(await host.journal(), host.id).map(rowText);
        return rows.filter((text) => text.includes(WARNING)).length === notices.length &&
          rows.filter((text) => text.includes(RESTORED)).length === notices.length ? true : undefined;
      }, 30_000);
    } else assert.equal(observed.size, 0, "A store that answered within 60 seconds caused an outage warning");
    await host.capture("after-replay");
    await host.kill();
  } finally {
    try {
      if (host.active) await host.clearControl().catch((error: unknown) =>
        console.error(`Pi deadline edge: failed to clear the proof control after failure: ${error}`));
    } finally {
      gate.become("open");
      stopWatching();
      gate.close();
    }
  }
}

export async function piDeadlineEdge(scenarios: PiScenarios, dir: string, kind: PiDeadlineEdge): Promise<void> {
  premise(scenarios.selection.placement === "local", "The deadline fixture uses the existing local real-Pi driver");
  await one(scenarios, join(dir, "within-minute"), kind, false, SHORT_MS);
  if (kind === "hung") await one(scenarios, join(dir, "near-under-minute"), kind, false, NEAR_UNDER_MS);
  await one(scenarios, join(dir, kind), kind, true);
}
