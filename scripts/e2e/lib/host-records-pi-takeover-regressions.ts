import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { jetstreamManager } from "@nats-io/jetstream";
import { renderInbound } from "../../../packages/envoy-client/src/delivery";
import { readInboundCard } from "../../../packages/envoy-client/src/inbound-card";
import type { PiHost } from "./host-records-pi-host";
import { piEntries, piRecords, piTag, teamTopic } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { type Json, Refusal, record, rowText, until } from "./host-records-runtime";

const STREAM = "ENVOY_NOTIFICATIONS";
const ATTEMPT = "envoy-dispatch-handled-attempt";
const BASE = "e513b78e3ce5e4e8634d380a7c1c4c6afdd88197";
const CONTROL = "a284c746e1291d489bf8e5fdcd6be17253790366";
type Source = "github" | "slack";
type Storage = "file" | "sql";

function note(host: PiHost, value: Json): void {
  record(join(host.dir, "takeover-regression.jsonl"), {
    at: Date.now(),
    session: host.id,
    generation: host.generation,
    storage: host.storage,
    ...value,
  });
}

function requireBase(scenarios: PiScenarios): void {
  if (!scenarios.rig.basePlugin || scenarios.selection.base !== BASE)
    throw new Refusal(`Pi takeover regressions need --base ${BASE}, packed from actual main`);
}

async function idle(host: PiHost): Promise<void> {
  await until("the actual Pi process to settle between takeover stages", async () => {
    const state = await host.state();
    return state.streaming === false && state.settled === true && state.queued === 0
      ? true
      : undefined;
  }, 120_000);
}

function envelope(delivery: Json): Json {
  return JSON.parse(delivery.data) as Json;
}

function cardSource(row: Json, source: string, id: string): Json {
  assert.equal(row.card, true, "The event did not enter Pi as a real stored Envoy card");
  const header = readInboundCard(rowText(row));
  assert(header, "The stored Pi card has no parseable Envoy header");
  assert.equal(header.id, id, "The stored Pi card names another event");
  assert.equal(header.dispatch, false, "The source event was rendered as Dispatch's card");
  assert.equal(header.from, source, "The stored Pi card names another source or sender");
  return { entry: row.entry.id, timestamp: row.entry.timestamp, header, details: row.entry.details };
}

async function shownAndDone(
  scenarios: PiScenarios,
  host: PiHost,
  delivery: Json,
  words: string,
  expected: number,
  reason: string
): Promise<Json[]> {
  await scenarios.relay.done(delivery);
  const rows = await scenarios.rows(host, words);
  note(host, {
    stage: "settled-effect",
    words,
    envelope: envelope(delivery),
    reply: delivery.reply,
    answers: scenarios.relay.answers(delivery),
    entries: rows.map(({ entry }) => ({ id: entry.id, timestamp: entry.timestamp })),
    expected,
  });
  assert.equal(rows.length, expected, reason);
  return rows;
}

export async function piExternalSourceTakeover(
  scenarios: PiScenarios,
  dir: string,
  source: Source,
  storage: Storage
): Promise<void> {
  requireBase(scenarios);
  const { relay } = scenarios;
  const host = scenarios.pi(dir, { storage });
  await host.start(false, scenarios.rig.basePlugin);
  const topic = source === "github"
    ? `notifications.github.hostrecords.takeover${randomUUID().replaceAll("-", "")}.pr.7`
    : `notifications.slack.Thostrecords.C${randomUUID().replaceAll("-", "")}.message`;
  await scenarios.follow(host, topic);
  const words = piTag(`${source}-handled-by-main`);
  const sourceEvent = randomUUID();
  const floor = relay.deliveries.length;
  await relay.publish(host.id, words, {
    source,
    source_session: undefined,
    source_event_id: sourceEvent,
    dedupe_key: `${source}.${sourceEvent}`,
  }, topic);
  const first = await relay.delivery(host.id, words, floor);
  const firstEnvelope = envelope(first);
  assert.equal(firstEnvelope.source, source);
  assert.equal(firstEnvelope.source_event_id, sourceEvent);
  assert.equal(firstEnvelope.dedupe_key, `${source}.${sourceEvent}`);
  assert.equal(Object.hasOwn(firstEnvelope, "source_session"), false);
  const [firstRow] = await scenarios.shown(host, words);
  await shownAndDone(scenarios, host, first, words, 1, "Main did not handle the external event once");
  const mainCard = cardSource(firstRow!, source, firstEnvelope.event_id);
  const legacy = piEntries(await host.journal()).filter((entry) =>
    entry.type === "custom" && entry.customType === "envoy-replay-delivered" &&
    entry.data?.event_id === firstEnvelope.event_id
  );
  assert(legacy.length > 0, "Main wrote no authentic saved key for the external event");
  assert.equal(piRecords(await host.journal()).length, 0, "The baseline is not the legacy main plugin");
  note(host, { stage: "main-handled", source, topic, mainCard, legacy, firstEnvelope });
  await host.capture("main-external-source");
  await idle(host);
  await scenarios.changeBuild(host, "head");

  const freshWords = piTag(`${source}-fresh-after-upgrade`);
  const freshSourceEvent = randomUUID();
  const freshFloor = relay.deliveries.length;
  await relay.publish(host.id, freshWords, {
    source,
    source_session: undefined,
    source_event_id: freshSourceEvent,
    dedupe_key: `${source}.${freshSourceEvent}`,
  }, topic);
  const fresh = await relay.delivery(host.id, freshWords, freshFloor);
  const [freshRow] = await scenarios.shown(host, freshWords);
  await shownAndDone(scenarios, host, fresh, freshWords, 1, "The fresh external source companion did not show once");
  await scenarios.committed(host, fresh);
  note(host, { stage: "positive-companion", card: cardSource(freshRow!, source, envelope(fresh).event_id) });
  const freshEnvelope = envelope(fresh);
  const freshRepeated = { ...freshEnvelope, event_id: randomUUID() };
  const freshReplayFloor = relay.deliveries.length;
  const freshPublication = await relay.publish(host.id, freshWords, {
    ...freshRepeated,
    source_session: undefined,
  }, topic);
  const freshCopy = await relay.copyAt(host.id, freshPublication.ack.seq, freshReplayFloor);
  const freshCopyEnvelope = envelope(freshCopy);
  assert.notEqual(freshCopyEnvelope.event_id, freshEnvelope.event_id);
  assert.deepEqual(
    { ...freshCopyEnvelope, event_id: freshEnvelope.event_id },
    freshEnvelope,
    "The candidate-handled external replay changed a field other than event_id"
  );
  await shownAndDone(scenarios, host, freshCopy, freshWords, 1, "The candidate-handled external replay companion did not stay at one row");
  note(host, {
    stage: "positive-replay-companion",
    original: freshEnvelope,
    repeated: freshCopyEnvelope,
    publication: freshPublication,
    reply: freshCopy.reply,
    answers: relay.answers(freshCopy),
  });

  const repeated = { ...firstEnvelope, event_id: randomUUID() };
  assert.notEqual(repeated.event_id, firstEnvelope.event_id);
  const replayFloor = relay.deliveries.length;
  const publication = await relay.publish(host.id, words, {
    ...repeated,
    source_session: undefined,
  }, topic);
  const copy = await relay.copyAt(host.id, publication.ack.seq, replayFloor);
  const copyEnvelope = envelope(copy);
  assert.equal(copyEnvelope.event_id, repeated.event_id);
  assert.deepEqual(
    { ...copyEnvelope, event_id: firstEnvelope.event_id },
    firstEnvelope,
    "The main-handled external replay changed a field other than event_id"
  );
  assert.notEqual(Number([copy.headers["Envoy-Stream-Seq"]].flat()[0]), Number([first.headers["Envoy-Stream-Seq"]].flat()[0]));
  const imported = (await scenarios.records(host, "completion")).filter(({ payload }) =>
    payload.identity?.source === source && payload.identity?.eventId === firstEnvelope.event_id
  );
  note(host, {
    stage: "replayed-external-source",
    source,
    original: firstEnvelope,
    repeated,
    publication,
    positiveCompanion: envelope(fresh),
    imported,
  });
  assert(imported.some(({ payload }) =>
    payload.outcome?.kind === "legacy-unknown" &&
    payload.outcome.evidence?.kind === "conversation" &&
    payload.outcome.evidence.effect?.row?.location?.entryId === firstRow!.entry.id
  ), "The external target has no imported completion tied to main's original stored card");
  await shownAndDone(
    scenarios,
    host,
    copy,
    words,
    1,
    "An external source event handled by main showed again after takeover under a new event_id"
  );
  await idle(host);
  assert.equal((await scenarios.rows(host, freshWords)).length, 1);
  assert.equal((await scenarios.rows(host, words)).length, 1);
  await host.capture("upgraded-external-source");
  note(host, { stage: "pass", case: "external-source-takeover", source, controlProduct: CONTROL });
}

async function pausedMail(scenarios: PiScenarios, host: PiHost): Promise<{
  readonly check: (stage: string) => Promise<void>;
  readonly release: () => Promise<void>;
}> {
  const { consumers } = await jetstreamManager(scenarios.relay.connection);
  const names = async (): Promise<string[]> => {
    const found: string[] = [];
    for await (const { name, config } of consumers.list(STREAM)) {
      const subjects = config.filter_subjects ?? [config.filter_subject];
      if (config.ack_policy !== "none" && subjects.includes(`notifications.agent.${host.id}`)) found.push(name);
    }
    return found.sort();
  };
  const original = await names();
  if (original.length === 0) throw new Refusal("No actual session consumer can be paused for the takeover adversary");
  const before = await until("the real session consumer to have no pending acknowledgements before pausing", async () => {
    const information = await Promise.all(original.map((name) => consumers.info(STREAM, name)));
    return information.every((info) => info.num_ack_pending === 0) ? information : undefined;
  }, 30_000);
  note(host, { stage: "consumer-before-pause", consumers: before });
  assert(before.every((info) => info.num_ack_pending === 0), "The actual session consumer still had a pending acknowledgement before the takeover pause");
  const release = await scenarios.relay.holdMail(host.id);
  const check = async (stage: string): Promise<void> => {
    const current = await names();
    if (JSON.stringify(current) !== JSON.stringify(original))
      throw new Refusal(`The session consumer changed during ${stage}; the original mail pause is not preserved`);
    const information = await Promise.all(current.map((name) => consumers.info(STREAM, name)));
    note(host, { stage: "consumer-pause", atStage: stage, consumers: information });
    if (information.some((info) => info.paused !== true ||
      !Number.isFinite(Date.parse(info.config.pause_until ?? "")) ||
      Date.parse(info.config.pause_until ?? "") <= Date.now()))
      throw new Refusal(`The actual session consumer did not stay paused at ${stage}`);
  };
  try {
    await check("main-before-person-publication");
  } catch (error) {
    try {
      await release();
    } catch (cleanupError) {
      try {
        note(host, { stage: "cleanup-error", operation: "release-after-initial-pause-check", error: String(cleanupError) });
      } catch (recordError) {
        console.error("The takeover fixture could not record its initial pause cleanup error", cleanupError, recordError);
      }
    }
    throw error;
  }
  return { check, release };
}

async function stored(
  scenarios: PiScenarios,
  host: PiHost,
  topic: string,
  words: string
): Promise<{ raw: string; envelope: Json; sequence: number }> {
  const { streams } = await jetstreamManager(scenarios.relay.connection);
  return until("the real publisher's exact envelope in JetStream", async () => {
    const message = await streams.getMessage(STREAM, { last_by_subj: topic });
    if (message === null || !message.string().includes(words)) return undefined;
    return { raw: message.string(), envelope: message.json<Json>(), sequence: message.seq };
  }, 30_000);
}

async function personAbsent(
  scenarios: PiScenarios,
  host: PiHost,
  id: string,
  words: string,
  stage: string
): Promise<void> {
  const entries = piEntries(await host.journal());
  const visible = await scenarios.rows(host, words);
  const typed = entries.filter((entry) => entry.type === "message" && entry.message?.role === "user" && JSON.stringify(entry.message).includes(id));
  const attributed = entries.filter((entry) =>
    entry.type === "custom_message" && entry.customType === "envoy-message" &&
    (entry.details?.dispatchMessageId === id || entry.details?.envoyIdentity?.person?.id === id)
  );
  const taken = entries.filter((entry) => entry.type === "custom" &&
    ["envoy-dispatch-message-taken", "envoy-dispatch-command-receipt"].includes(entry.customType) &&
    entry.data?.message_id === id
  );
  const requests = scenarios.door.requests(words).length;
  note(host, { stage: "no-earlier-person-effect", atStage: stage, person: id, visible, typed, attributed, taken, modelRequests: requests });
  if (visible.length !== 0 || typed.length !== 0 || attributed.length !== 0 || taken.length !== 0 || requests !== 0)
    throw new Refusal(`The intended unseen person's message already had an effect at ${stage}`);
}

function noUncontrolledCopies(scenarios: PiScenarios, host: PiHost, floor: number): void {
  const unexpected = scenarios.relay.deliveries.slice(floor).filter((delivery) =>
    delivery.session === host.id &&
    !(delivery.data === "" && [delivery.headers["Envoy-Probe"]].flat().includes("1")) &&
    !String(delivery.reply).startsWith(`_INBOX.hostrecords.${host.id}.`)
  );
  note(host, { stage: "uncontrolled-relay-copies", copies: unexpected });
  if (unexpected.length !== 0)
    throw new Refusal("A natural relay frame bypassed the consumer pause; the takeover adversary setup is not isolated");
}

export async function piAgentKeyAtSecondTakeover(
  scenarios: PiScenarios,
  dir: string,
  storage: Storage
): Promise<void> {
  requireBase(scenarios);
  const { model, relay } = scenarios;
  const host = scenarios.pi(dir, { storage });
  await host.start(false, scenarios.rig.basePlugin);
  const topic = teamTopic("takeover-person-key");
  await scenarios.follow(host, topic);
  await scenarios.take(host, piTag("main-before-recorded-only-attempt"));
  await idle(host);
  const pause = await pausedMail(scenarios, host);
  const floor = relay.deliveries.length;
  const busy = piTag("main-holding-real-person-attempt");
  const words = piTag("person-unseen-through-the-second-upgrade");
  let busyHeld = false;
  let failed = false;
  let firstFailure: unknown;
  try {
    model.hold(busy);
    busyHeld = true;
    await host.prompt(busy);
    await until("the real Pi model request to hold the old session busy", () =>
      scenarios.door.requests(busy).length > 0 ? true : undefined
    );
    const sent = await relay.person(host.id, words, "steer");
    assert.match(sent.id, /^[0-9a-f-]{36}$/);
    await relay.storedMail(host.id, words);
    noUncontrolledCopies(scenarios, host, floor);
    const original = await stored(scenarios, host, `notifications.agent.${host.id}`, words);
    assert.equal(original.envelope.source, "dispatch");
    const renderedPerson = renderInbound(original.raw, host.id, `notifications.agent.${host.id}`);
    assert.equal(renderedPerson.delivery?.resource, "message");
    assert.equal(renderedPerson.delivery?.id, sent.id);
    assert.equal(renderedPerson.delivery?.attempt, 1);
    assert.equal(renderedPerson.delivery?.mode, "steer");
    assert.equal(original.envelope.dedupe_key, `agent.${host.id}.${sent.id}:steer`);
    const first = await relay.deliverDirectly(host.id, original.raw);
    const attempt = await until("main's authentic saved recorded-only person attempt", async () =>
      piEntries(await host.journal()).find((entry) => entry.type === "custom" && entry.customType === ATTEMPT && entry.data?.message_id === sent.id && entry.data.attempt === 1)
    );
    await personAbsent(scenarios, host, sent.id, words, "main-recorded-only");
    relay.assertHeld(first);
    assert.equal(piRecords(await host.journal()).length, 0, "Main already had candidate host records");
    note(host, { stage: "authentic-legacy-attempt", person: sent.id, original, attempt, fabricatedSavedState: false });
    await host.capture("main-recorded-only-person");
    await pause.check("main-before-first-upgrade");
    noUncontrolledCopies(scenarios, host, floor);
    await scenarios.changeBuild(host, "head", async () => {
      model.release(busy);
      busyHeld = false;
    });
    await pause.check("first-upgrade");
    await personAbsent(scenarios, host, sent.id, words, "first-upgrade");
    noUncontrolledCopies(scenarios, host, floor);
    assert.equal(await scenarios.outcome(host, sent.id), undefined, "The first upgrade treated a recorded attempt alone as a handled message");
    assert((await scenarios.records(host, "initialization")).length > 0, "The first upgrade never initialized the real records");

    const attacker = randomUUID();
    const maliciousWords = piTag("agent-topic-card-with-person-key");
    const key = `agent.${host.id}.${sent.id}:steer`;
    const response = await relay.post(scenarios.rig.listener, "/v1/messages/publish", {
      source: "agent",
      source_session: attacker,
      topic,
      dedupe_key: key,
      message: maliciousWords,
    });
    const malicious = await stored(scenarios, host, topic, maliciousWords);
    assert.equal(response.event_id, malicious.envelope.event_id);
    assert.equal(malicious.envelope.source, "agent");
    assert.equal(malicious.envelope.source_session, attacker);
    await pause.check("before-agent-key-card-handoff");
    noUncontrolledCopies(scenarios, host, floor);
    assert.equal(malicious.envelope.dedupe_key, key);
    const attackDelivery = await relay.deliverDirectly(host.id, malicious.raw, { subject: topic });
    const [attackRow] = await scenarios.shown(host, maliciousWords);
    await shownAndDone(scenarios, host, attackDelivery, maliciousWords, 1, "The real agent topic post did not become one durable card on the first candidate");
    await scenarios.committed(host, attackDelivery);
    const attackCard = cardSource(attackRow!, attacker, malicious.envelope.event_id);
    assert.equal(attackRow!.entry.details?.envoyIdentity?.source, "agent", "The stored collision card did not retain its actual agent source");
    assert.equal(attackRow!.entry.details?.envoyIdentity?.dedupeKey, key, "The real candidate card did not retain the attacker-chosen person key");
    assert.equal(attackRow!.entry.details?.envoyIdentity?.person, undefined, "The stored collision identity already claimed a person");
    assert.equal(attackRow!.entry.details?.dispatchMessageId, undefined, "The malicious card already claimed a person's saved attribution");
    const afterAttack = piEntries(await host.journal());
    assert(afterAttack.findIndex((entry) => entry.id === attempt.id) < afterAttack.findIndex((entry) => entry.id === attackRow!.entry.id), "The malicious card did not follow the actual legacy attempt");
    note(host, { stage: "authentic-agent-key-collision", person: sent.id, attacker, key, publicationResponse: response, malicious, attackCard });
    await idle(host);
    await personAbsent(scenarios, host, sent.id, words, "first-candidate-after-agent-card");
    await pause.check("first-candidate-after-agent-card");
    noUncontrolledCopies(scenarios, host, floor);
    await host.capture("first-candidate-with-agent-key-collision");
    await scenarios.changeBuild(host, "base");
    await pause.check("rollback-to-main");
    await personAbsent(scenarios, host, sent.id, words, "rollback-to-main");
    noUncontrolledCopies(scenarios, host, floor);
    const rollbackWords = piTag("main-normal-card-for-second-takeover");
    await relay.agent(host.id, rollbackWords);
    const rollback = await stored(scenarios, host, `notifications.agent.${host.id}`, rollbackWords);
    await pause.check("rollback-before-fresh-legacy-card");
    noUncontrolledCopies(scenarios, host, floor);
    const rollbackDelivery = await relay.deliverDirectly(host.id, rollback.raw);
    await scenarios.shown(host, rollbackWords);
    await shownAndDone(scenarios, host, rollbackDelivery, rollbackWords, 1, "Rolled-back main did not write the fresh legacy state needed for second takeover");
    const rollbackKeys = piEntries(await host.journal()).filter((entry) =>
      entry.type === "custom" && entry.customType === "envoy-replay-delivered" &&
      entry.data?.event_id === rollback.envelope.event_id
    );
    assert(rollbackKeys.length > 0, "The rollback wrote no authentic legacy delivered entry");
    note(host, { stage: "rollback-fresh-legacy-state", rollback, rollbackKeys });
    await idle(host);
    await personAbsent(scenarios, host, sent.id, words, "rollback-after-fresh-legacy-card");
    await pause.check("rollback-after-fresh-legacy-card");
    noUncontrolledCopies(scenarios, host, floor);
    await host.capture("rollback-with-authentic-new-legacy-state");
    await scenarios.changeBuild(host, "head");
    await pause.check("second-upgrade");
    await personAbsent(scenarios, host, sent.id, words, "second-upgrade-before-real-person-frame");
    noUncontrolledCopies(scenarios, host, floor);
    const completions = await scenarios.records(host, "completion");
    const prematurePerson = completions.filter(({ payload }) =>
      payload.identity?.source === "dispatch" && payload.identity?.person?.id === sent.id
    );
    const attributedPerson = prematurePerson.filter(({ payload }) =>
      payload.identity.person.resource === "message" &&
      payload.identity.person.attempt === 1 &&
      payload.identity.person.mode === "steer" &&
      payload.identity.person.target === `session:${host.id}` &&
      payload.outcome?.kind === "legacy-unknown" &&
      payload.outcome.evidence?.kind === "conversation" &&
      payload.outcome.evidence.effect?.row?.location?.kind === "entry" &&
      payload.outcome.evidence.effect.row.location.entryId === attackCard.entry
    );
    note(host, {
      stage: "second-upgrade-imports",
      person: sent.id,
      attackCardEntry: attackCard.entry,
      prematurePerson,
      attributedPerson,
      completions,
    });

    const companionWords = piTag("fresh-real-person-after-second-upgrade");
    const companionSent = await relay.person(host.id, companionWords, "steer");
    await relay.storedMail(host.id, companionWords);
    const companion = await stored(scenarios, host, `notifications.agent.${host.id}`, companionWords);
    assert.equal(companion.envelope.source, "dispatch");
    const renderedCompanion = renderInbound(companion.raw, host.id, `notifications.agent.${host.id}`);
    assert.equal(renderedCompanion.delivery?.id, companionSent.id);
    assert.equal(renderedCompanion.delivery?.attempt, 1);
    const companionDelivery = await relay.deliverDirectly(host.id, companion.raw);
    await scenarios.shown(host, companionWords);
    await shownAndDone(scenarios, host, companionDelivery, companionWords, 1, "The genuine fresh person's positive companion did not show once");
    await scenarios.committed(host, companionDelivery);
    note(host, { stage: "positive-companion", person: companionSent.id, envelope: companion.envelope });
    await idle(host);
    await personAbsent(scenarios, host, sent.id, words, "immediately-before-replaying-real-person");
    await pause.check("before-real-person-replay");
    noUncontrolledCopies(scenarios, host, floor);
    const retriedOriginal = await relay.deliverDirectly(host.id, original.raw);
    await relay.done(retriedOriginal);
    const personRows = await scenarios.rows(host, words);
    note(host, {
      stage: "settled-effect",
      words,
      envelope: envelope(retriedOriginal),
      reply: retriedOriginal.reply,
      answers: relay.answers(retriedOriginal),
      entries: personRows.map(({ entry }) => ({ id: entry.id, timestamp: entry.timestamp })),
      expected: 1,
      attributedPerson,
    });
    if (personRows.length === 0 && attributedPerson.length === 0)
      throw new Refusal("The person stayed hidden without an imported legacy-unknown completion tied to the real agent card; this is not the requested control failure");
    if (personRows.length > 0)
      assert.equal(prematurePerson.length, 0, "The repaired second takeover still imported the unseen person as handled");
    assert.equal(personRows.length, 1, "Agent-topic card hid an unseen person's message at the second upgrade");
    const [personRow] = personRows;
    assert.equal(personRow!.card, true, "A legacy recorded-only attempt did not show as a card");
    const personHeader = readInboundCard(rowText(personRow!));
    assert.equal(personHeader?.dispatch, true, "The genuine person did not keep Dispatch attribution");
    note(host, { stage: "genuine-person-shown", person: sent.id, entry: personRow!.entry.id, header: personHeader, details: personRow!.entry.details });
    await scenarios.committed(host, retriedOriginal);
    await idle(host);
    assert.equal((await scenarios.rows(host, maliciousWords)).length, 1);
    assert.equal((await scenarios.rows(host, companionWords)).length, 1);
    assert.equal((await scenarios.rows(host, words)).length, 1);
    await pause.check("all-visible-effects-committed");
    noUncontrolledCopies(scenarios, host, floor);
    await host.capture("second-upgrade-real-person-visible");
    writeFileSync(join(host.dir, "takeover-person-dispatch.json"), JSON.stringify(await relay.messageThread(sent.id), null, 2), { mode: 0o600 });
    note(host, { stage: "pass", case: "agent-key-at-second-takeover", person: sent.id, controlProduct: CONTROL });
  } catch (error) {
    failed = true;
    firstFailure = error;
  } finally {
    const cleanup = async (operation: string, work: () => Promise<void>): Promise<void> => {
      try {
        await work();
      } catch (error) {
        if (!failed) {
          failed = true;
          firstFailure = error;
        }
        try {
          note(host, { stage: "cleanup-error", operation, error: String(error) });
        } catch (recordError) {
          console.error("The takeover fixture could not record its cleanup error", operation, error, recordError);
        }
      }
    };
    if (busyHeld) await cleanup("release-held-model", async () => { model.release(busy); });
    await cleanup("final-capture", () => host.capture("takeover-person-final"));
    await cleanup("kill-host", () => host.kill());
    await cleanup("release-consumer-pause", () => pause.release());
  }
  if (failed) throw firstFailure;
}
