import assert from "node:assert/strict";
import { appendStopped, rewriteStopped } from "./host-records-pi-stopped-journal";
import { createHash, randomUUID } from "node:crypto";
import { rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { backUpStream, restoreStream } from "./host-records-codex-nats";
import { watchForPiRow } from "./host-records-pi-sql-row-watch";
import { killedAtTheRow } from "./host-records-kill-at-the-row";
import type { PiHost } from "./host-records-pi-host";
import { keptNotices, piRows, piTag, teamTopic } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { aged, type Json, jsonl, Refusal, rowText, until, withoutMarks } from "./host-records-runtime";
import { silentRecords } from "./host-records-unanswered-records";

const digestOfWords = (words: string): string => createHash("sha256").update(words).digest("hex");

const STALL_MS = 35_000;

const RECORD_ENTRY = "envoy-host-record";
const boundaries = [
  { name: "before-effect", topicHold: "findRow", rows: 0, completed: false },
  { name: "after-confirmRow", topicHold: "after-confirmRow", rows: 1, completed: false },
  { name: "after-append", topicHold: "after-confirmRow", rows: 1, completed: true },
] as const;

export async function messageKinds(scenarios: PiScenarios, dir: string): Promise<void> {
  const { relay } = scenarios;
  const host = scenarios.pi(dir);
  await host.start();
  const topic = teamTopic("kinds");
  await scenarios.follow(host, topic);
  for (const boundary of boundaries)
    for (const kind of ["topic", "steer", "aside"]) {
      const words = piTag(`${boundary.name}-${kind}`);
      let from = await scenarios.eventCount(host);
      const floor = relay.deliveries.length;
      let eventId: string | undefined;
      if (kind === "topic") {
        eventId = randomUUID();
        await host.control(boundary.topicHold, "hold", eventId);
        await relay.publish(host.id, words, { event_id: eventId }, topic);
      } else {
        await host.control("before-hand");
        await relay.person(host.id, words, kind);
        eventId = (await scenarios.boundary(host, "before-hand", from)).identity.eventId;
        from = await scenarios.eventCount(host);
        if (boundary.name !== "before-effect") await host.control(boundary.name, "hold", eventId);
      }
      const delivery = await relay.delivery(host.id, words, floor);
      if (kind === "topic") {
        await scenarios.boundary(host, boundary.topicHold, from, eventId);
        if (boundary.name === "after-append") {
          await host.control("after-append", "hold", eventId);
          const { id: completion } = await scenarios.committed(host, delivery);
          await until("the hold after the append of the post's completion", async () =>
            jsonl(await host.file("events"))
              .slice(from)
              .find(
                (event) =>
                  event.operation === "after-append" && event.recordIds?.includes(completion)
              )
          );
        }
      } else if (boundary.name !== "before-effect")
        await scenarios.boundary(host, boundary.name, from, eventId);
      assert.equal(
        (await scenarios.rows(host, words)).length,
        boundary.rows,
        `The ${kind} kill was not at ${boundary.name}`
      );
      const completed = (await scenarios.records(host, "completion")).some(
        (row) => row.payload.identity.eventId === eventId
      );
      assert.equal(completed, boundary.completed, `The ${kind} kill was not at ${boundary.name}`);
      relay.assertHeld(delivery);
      await host.capture(`${boundary.name}-${kind}-before-kill`);
      const restarted = relay.deliveries.length;
      await scenarios.restart(host);
      await scenarios.shown(host, words);
      await scenarios.committed(host, delivery);
      await relay.settled(host.id, words, restarted);
      await scenarios.again(host, delivery, words);
    }
}

export async function sideQuestion(scenarios: PiScenarios, dir: string): Promise<void> {
  const { model, relay, door } = scenarios;
  const host = scenarios.pi(dir);
  await host.start();

  const answered = piTag("side-answered");
  const first = await scenarios.personMail(host, answered, "btw");
  await relay.done(first.delivery);
  assert.equal(
    (await scenarios.outcome(host, first.id))?.payload.outcome.kind,
    "answered-side-question"
  );
  await scenarios.restart(host);
  await scenarios.again(host, first.delivery, answered, 0);
  assert.equal(door.requests(answered).length, 1, "An answered side question ran again");
  assert.equal((await scenarios.told(host, first.id)).replies.length, 1);

  const late = piTag("side-late");
  model.hold(late);
  const second = await scenarios.personMail(host, late, "btw");
  await until("the side question to reach the provider", () =>
    door.requests(late).length > 0 ? true : undefined
  );
  relay.assertHeld(second.delivery);
  await scenarios.restart(host, async () => model.release(late));
  const [card] = await scenarios.shown(host, late);
  assert.equal(card!.card, true, "A side question made late by a kill was not shown as a card");
  await scenarios.again(host, second.delivery, late);
  assert.equal(
    door
      .requests(late)
      .filter((request) => JSON.stringify(request.input.messages).includes("<btw>")).length,
    1,
    "A late side question ran again"
  );

  const unrecorded = piTag("side-unrecorded");
  model.hold(unrecorded);
  const third = await scenarios.personMail(host, unrecorded, "btw");
  await until("the side question to reach the provider", () =>
    door.requests(unrecorded).length > 0 ? true : undefined
  );
  const from = await scenarios.eventCount(host);
  await host.control("append", "hold", JSON.parse(third.delivery.data).event_id);
  model.release(unrecorded);
  await scenarios.boundary(host, "append", from, JSON.parse(third.delivery.data).event_id);
  assert.equal(
    (await scenarios.told(host, third.id)).replies.length,
    1,
    "The record was reached before Dispatch had the answer"
  );
  assert.equal(await scenarios.outcome(host, third.id), undefined);
  await host.capture("side-unrecorded-before-kill");
  await scenarios.restart(host);
  await until(
    "the answered side question to be settled",
    async () => ((await scenarios.outcome(host, third.id)) ? true : undefined),
    120_000
  );
  assert.equal(
    (await scenarios.told(host, third.id)).replies.length,
    1,
    "A side question was answered twice"
  );
  assert.equal(
    door
      .requests(unrecorded)
      .filter((request) => JSON.stringify(request.input.messages).includes("<btw>")).length,
    1,
    "A side question whose answer Dispatch holds ran again"
  );
  scenarios.note(host, "side-questions", {
    answered: first.id,
    late: second.id,
    unrecorded: third.id,
    cardsAfterAnswer: (await scenarios.rows(host, unrecorded)).length,
  });
}

export async function burstNextStep(scenarios: PiScenarios, dir: string): Promise<void> {
  const { model, relay, door } = scenarios;
  const host = scenarios.pi(dir);
  await host.start();
  if (!(await host.state()).proofControls.includes("findRow"))
    throw new Refusal("The packed pi-envoy has no findRow observation for burst admission");
  const busy = piTag("busy");
  model.hold(busy);
  await host.prompt(busy);
  await until("the reply that holds the agent busy", () =>
    door.requests(busy).length > 0 ? true : undefined
  );
  const messages = Array.from({ length: 16 }, (_, index) =>
    piTag(`burst-${String(index).padStart(2, "0")}`)
  );
  const deliveries: Json[] = [];
  for (const words of messages) deliveries.push(await scenarios.send(host, words));
  for (const delivery of deliveries) relay.assertHeld(delivery);
  await until("the plugin to look for each message of the burst", async () => {
    const looked = new Set(
      jsonl(await host.file("events")).flatMap((event) =>
        event.operation === "findRow" ? [event.identity.eventId] : []
      )
    );
    return deliveries.every((delivery) => looked.has(JSON.parse(delivery.data).event_id))
      ? true
      : undefined;
  });
  await Bun.sleep(1_000);
  const before = model.requests.length;
  const releasedAt = Date.now();
  model.release(busy);
  for (const [index, words] of messages.entries()) {
    const [row] = await scenarios.shown(host, words);
    assert(
      Date.parse(row!.entry.timestamp) < releasedAt,
      "The harness got a message of the burst only after the reply had ended, so this is no burst behind a busy reply"
    );
    await relay.done(deliveries[index]!);
  }
  const next = model.requests
    .slice(before)
    .map((request) => JSON.stringify(request.input.messages))
    .find((sent) => messages.some((words) => sent.includes(words)));
  assert(next, "No request carried the burst");
  const places = messages.map((words) => next.indexOf(words));
  assert(
    places.every((place, index) => place >= 0 && (index === 0 || place > places[index - 1]!)),
    `The next step did not take the whole burst in order: ${JSON.stringify(places)}`
  );
  const raw = await host.journal();
  const lines = messages.map((words) => raw.indexOf(words));
  assert(
    lines.every((line, index) => index === 0 || line > lines[index - 1]!),
    "The journal holds the burst in another order"
  );
}

export async function manyRecords(scenarios: PiScenarios, dir: string): Promise<void> {
  const host = scenarios.pi(dir);
  await host.start();
  const words = piTag("oldest");
  const delivery = await scenarios.send(host, words);
  await scenarios.shown(host, words);
  const { journalId } = await scenarios.committed(host, delivery);
  await scenarios.relay.done(delivery);
  const { event_id: oldest, source_event_id: source, dedupe_key: key } = JSON.parse(delivery.data);
  const others = new Map<string, string>(
    [oldest, source, key]
      .filter((name) => name !== undefined)
      .map((name) => [name, name.replace(/[^.]+$/, randomUUID())])
  );
  await scenarios.restart(host, async () => {
    let hidden = 0;
    await rewriteStopped(host, (entry) => {
      let line = JSON.stringify(entry);
      if (entry.customType === RECORD_ENTRY || !line.includes(oldest)) return entry;
      if (line.includes(words)) hidden += 1;
      for (const [name, other] of others) line = line.replaceAll(name, other);
      return JSON.parse(withoutMarks(line));
    });
    assert.equal(hidden, 1, "The journal does not hold the one card to hide");
    const recordedAt = Date.now();
    const load = Array.from({ length: 20_001 }, (_, index) => {
      const eventId = randomUUID();
      return {
        format: 1,
        required: true,
        sessionId: host.id,
        journalId,
        id: randomUUID(),
        recordedAt,
        kind: "completion",
        payload: {
          identity: {
            sessionId: host.id,
            source: "agent",
            sessionMail: true,
            eventId,
            sender: "host-records-load",
            wordsDigest: digestOfWords(`load ${index}`),
          },
          confirmation: "confirmed",
          outcome: { kind: "refused", shown: false, reason: "host-records-load" },
        },
      };
    });
    await appendStopped(host,
      Array.from({ length: Math.ceil(load.length / 100) }, (_, batch) => ({
        customType: RECORD_ENTRY,
        data: { records: load.slice(batch * 100, (batch + 1) * 100) },
      }))
    );
  });
  await scenarios.again(host, delivery, words);
  await scenarios.relay.done(await scenarios.relay.deliverDirectly(host.id, delivery.data));
  await scenarios.shown(host, words);
  const fresh = piTag("after-load");
  const next = await scenarios.send(host, fresh);
  await scenarios.shown(host, fresh);
  await scenarios.committed(host, next);
  await scenarios.relay.done(next);
  const kept = (await scenarios.records(host, "completion")).length;
  assert(kept > 20_000, `The session kept ${kept} completions`);

  await scenarios.restart(host, async () => {
    await rewriteStopped(host, (entry) =>
      entry.customType === RECORD_ENTRY && JSON.stringify(entry).includes(oldest)
        ? {
            ...entry,
            data: {
              ...entry.data,
              records: entry.data.records.filter(
                (row: Json) => !JSON.stringify(row).includes(oldest)
              ),
            },
          }
        : entry
    );
  });
  await scenarios.relay.done(await scenarios.relay.deliverDirectly(host.id, delivery.data));
  await scenarios.shown(host, words, 2);
}

export async function twoRoutes(scenarios: PiScenarios, dir: string): Promise<void> {
  const { model, relay, door } = scenarios;
  const host = scenarios.pi(dir);
  await host.start();
  const topic = teamTopic("routes");
  await scenarios.follow(host, topic);
  const direct = `notifications.agent.${host.id}`;
  for (const [order, routes] of [
    ["topic-first", [topic, direct]],
    ["direct-first", [direct, topic]],
    ["while-handled", [topic, direct]],
  ] as const) {
    const words = piTag(order);
    const id = randomUUID();
    const same = { event_id: id, source_event_id: id, dedupe_key: `host-records-${id}` };
    const busy = order === "while-handled" ? piTag("busy") : undefined;
    if (busy) {
      model.hold(busy);
      await host.prompt(busy);
      await until("the reply that holds the agent busy", () =>
        door.requests(busy).length > 0 ? true : undefined
      );
    }
    const copies: Json[] = [];
    for (const route of routes) {
      const floor = relay.deliveries.length;
      await relay.publish(host.id, words, same, route);
      copies.push(await relay.delivery(host.id, words, floor));
      if (!busy) {
        await scenarios.shown(host, words);
        await relay.done(copies.at(-1)!);
      }
    }
    if (busy) {
      for (const copy of copies) relay.assertHeld(copy);
      model.release(busy);
      for (const copy of copies) await relay.done(copy);
    }
    assert.equal(
      (await scenarios.rows(host, words)).length,
      1,
      `One event showed again by its other route (${order})`
    );
  }
}

export const HOUR_MS = 3_600_000;
/** A message that shows in a session, and how much older the driver makes what the journal holds of it. */
export interface AgedMessage {
  /** The person's message, or the event of a session's or a topic's message. */
  readonly id: string;
  readonly words: string;
  readonly ms: number;
}
/** Moves the times that a stopped session's journal holds of each message back, in its lines and in its records. No clock changes. */
export async function age(host: PiHost, messages: readonly AgedMessage[]): Promise<void> {
  const older = messages.map(() => ({ rows: 0, records: 0 }));
  const moved = (value: Json, kind: "rows" | "records"): Json => {
    const line = JSON.stringify(value);
    const index = messages.findIndex(({ id, words }) =>
      line.includes(kind === "records" ? id : words)
    );
    if (index < 0) return value;
    older[index]![kind] += 1;
    return JSON.parse(aged(line, messages[index]!.ms));
  };
  await rewriteStopped(host, (entry) => {
    if (entry.type !== "custom" || entry.customType !== RECORD_ENTRY) return moved(entry, "rows");
    const before: Json[] = entry.data.records;
    const records = before.map((row) => moved(row, "records"));
    return records.every((row, index) => row === before[index])
      ? entry
      : { ...entry, data: { ...entry.data, records } };
  });
  assert(
    older.every(({ rows, records }) => rows > 0 && records > 0),
    "A message to make older has no row or no record"
  );
}

export async function laterAttempts(scenarios: PiScenarios, dir: string): Promise<void> {
  const { relay } = scenarios;
  const host = scenarios.pi(dir);
  await host.start();
  const words = piTag("later-attempts");
  const { id, delivery } = await scenarios.personMail(host, words);
  await scenarios.shown(host, words);
  await scenarios.committed(host, delivery);
  await relay.done(delivery);
  await scenarios.restart(host, () => age(host, [{ id, words, ms: 71 * HOUR_MS }]));
  await relay.done(await scenarios.laterAttempt(host, delivery, id, 2));
  assert.equal(
    (await scenarios.rows(host, words)).length,
    1,
    "A later attempt showed again within 72 hours"
  );
  await scenarios.restart(host, () => age(host, [{ id, words, ms: 2 * HOUR_MS }]));
  await relay.done(await scenarios.laterAttempt(host, delivery, id, 3));
  await scenarios.shown(host, words, 2);

  const own = piTag("retry-under-its-own-key");
  const first = await scenarios.personMail(host, own);
  await scenarios.shown(host, own);
  await scenarios.committed(host, first.delivery);
  await relay.done(first.delivery);
  const { attempt } = await relay.retryPerson(first.id);
  const retry = await relay.deliverDirectly(
    host.id,
    JSON.stringify({
      ...JSON.parse(relay.laterAttempt(first.delivery.data, attempt)),
      dedupe_key: `host-records-retry-${randomUUID()}`,
    })
  );
  await relay.done(retry);
  const shown = await scenarios.shown(host, own, 2);
  assert.equal(
    shown.filter(({ card }) => card === true).length,
    1,
    "A Retry under a key of its own did not come as one card"
  );
  await scenarios.restart(host);
  await relay.done(await relay.redeliver(retry));
  await scenarios.shown(host, own, 2);
}

/** The store gives no answer from the save of a first message on. Two more come before it answers again. */
export async function databaseAnswersAgain(scenarios: PiScenarios, dir: string): Promise<void> {
  const { relay, door } = scenarios;
  const host = scenarios.pi(dir, { storage: "sql" });
  await host.start();
  const sent: { words: string; delivery: Json; isPerson: boolean }[] = [];
  const send = async (label: string, isPerson = false): Promise<string> => {
    const words = piTag(label);
    sent.push({ words, delivery: await scenarios.send(host, words, isPerson), isPerson });
    return words;
  };
  const hold = await host.holdSave(["HOST-RECORDS-PI-read-as-the-stall-began-"]);
  try {
    const read = await send("read-as-the-stall-began");
    await until("PostgreSQL to hold the save of the first message", async () =>
      (await hold.isHeld()) ? true : undefined
    );
    await until("the agent to read the first message", () =>
      door.requests(read).length > 0 ? true : undefined
    );
    const waiting = [
      await send("during-the-stall-session"),
      await send("during-the-stall-person", true),
    ];
    const nothingEnds = (): void => {
      for (const { delivery } of sent) relay.assertHeld(delivery);
      for (const words of waiting)
        assert.equal(
          door.requests(words).length,
          0,
          "The agent got a message while the store gave no answer"
        );
    };
    const limit = await until(
      "the plugin to give up its first wait for the save",
      () => {
        nothingEnds();
        return host.savesGivenUp()[0];
      },
      120_000
    );
    for (const end = Date.now() + limit + STALL_MS; Date.now() < end; await Bun.sleep(500))
      nothingEnds();
    for (const { words, delivery, isPerson } of sent) {
      assert.equal(
        (await scenarios.rows(host, words)).length,
        0,
        "PostgreSQL saved a message in the stall, so nothing was stalled"
      );
      if (isPerson) {
        assert(delivery.headers["Envoy-First-Handling"], "The Send has no first-handling proof");
        assert.equal(
          relay.answers(delivery).length,
          0,
          "The pending first-handling Send was acknowledged before it was claimed"
        );
        assert(
          relay.deliveries.filter((copy) => copy.reply === delivery.reply).length >= 2,
          "The listener did not retain and resend the pending Send during the stall"
        );
      } else {
        assert(
          relay.answers(delivery).some(({ data }) => data === "progress"),
          "Envoy did not hear that a message still waits"
        );
      }
    }
  } finally {
    await hold.release();
  }
  for (const { words, delivery } of sent) {
    await scenarios.shown(host, words);
    await scenarios.committed(host, delivery);
    await relay.done(delivery);
    assert.equal(
      relay.answers(delivery).filter(({ data }) => data === "done").length,
      1,
      "Envoy got the answer to a message from the stall more than once"
    );
  }
  for (const { words, delivery } of sent) await scenarios.again(host, delivery, words);
  await scenarios.restart(host);
  for (const { delivery } of sent) await relay.replay(delivery, host.id);
  const last = piTag("after-the-repeats");
  const delivery = await scenarios.send(host, last);
  await scenarios.shown(host, last);
  await scenarios.committed(host, delivery);
  for (const { words } of sent)
    assert.equal(
      (await scenarios.rows(host, words)).length,
      1,
      "A message from the stall showed again after the restart"
    );
}

/** The control lets the store refuse: with no message waiting, with two waiting, and at a start. */
export async function storeGivesNoAnswer(scenarios: PiScenarios, dir: string): Promise<void> {
  const { relay } = scenarios;
  const host = scenarios.pi(dir);
  host.requireProofHook();
  await host.start();
  const journal = host.journalFile();
  assert(journal !== undefined, "The session has no journal file");
  const control = join(host.root, "proof", "control.json");
  await silentRecords({
    relay,
    id: host.id,
    dir,
    recordsFile: journal,
    tag: piTag,
    async handle(label) {
      const words = piTag(label);
      const delivery = await scenarios.send(host, words);
      await scenarios.shown(host, words);
      await relay.done(delivery);
      return { words, delivery };
    },
    rows: async () => piRows(await host.journal(), host.id).map(rowText),
    queued: async () => keptNotices(await host.journal()),
    agentReads: async () => {
      await host.prompt(piTag("the-agent-reads"));
    },
    asked: async (operation) =>
      jsonl(await host.file("events")).filter((event) => event.operation === operation).length,
    silence(operation) {
      if (operation === undefined) rmSync(control);
      else writeFileSync(control, JSON.stringify({ operation, action: "unavailable" }));
    },
    askToFollow: (topic) => host.prompt(`HOST-RECORDS-FOLLOW:${topic}`),
    follows: async (topic) => (await scenarios.topics(host.id)).includes(topic),
    stop: () => host.kill(),
    start: () => host.start(true, scenarios.rig.plugin, false),
    capture: (label) => host.capture(label),
  });
}

export async function streamRestored(scenarios: PiScenarios, dir: string): Promise<void> {
  const { relay } = scenarios;
  const host = scenarios.pi(dir);
  await host.start();
  const handled: { words: string; delivery: Json }[] = [];
  const handle = async (name: string): Promise<number> => {
    const words = piTag(name);
    const delivery = await scenarios.send(host, words);
    await scenarios.shown(host, words);
    await relay.done(delivery);
    handled.push({ words, delivery });
    return Number([delivery.headers["Envoy-Stream-Seq"]].flat()[0]);
  };
  await handle("kept-in-copy");
  const backup = await backUpStream(relay.connection, "ENVOY_NOTIFICATIONS");
  const lost = await handle("lost-first");
  await handle("lost-second");
  await scenarios.restart(host, async () => {
    await restoreStream(relay.connection, backup);
  });
  const reused = await handle("after-restore");
  assert(
    reused <= lost + 1,
    `The restored stream did not go back: it stored ${reused} after ${lost}`
  );
  for (const { words, delivery } of handled) await scenarios.again(host, delivery, words);
  scenarios.note(host, "restored-stream", { lost, reused });
}

/** The plugin runs inside Oh My Pi, so the whole program is stopped as soon as the row is in its journal. */
export async function killAtTheRow(scenarios: PiScenarios, dir: string): Promise<void> {
  const host = scenarios.pi(dir);
  await host.start();
  const first = piTag("before-the-kills");
  const delivery = await scenarios.send(host, first);
  await scenarios.shown(host, first);
  const completion = await scenarios.committed(host, delivery);
  await scenarios.relay.done(delivery);
  scenarios.relay.assertRecordedFirst(delivery, completion.id);
  await killedAtTheRow({
    relay: scenarios.relay,
    id: host.id,
    dir,
    tries: 12,
    stopAtTheRow: async (words, sort) => {
      const { pid } = await host.state();
      const stopped = await watchForPiRow({
        host,
        words,
        pid,
        evidence: join(dir, `row-watch-${randomUUID()}`),
      });
      const sent = await scenarios.send(host, words, sort === "person");
      await stopped();
      return sent;
    },
    rows: async (words) => (await scenarios.rows(host, words)).length,
    isRecorded: async (sent) => {
      const { event_id: eventId } = JSON.parse(sent.data);
      return (await scenarios.records(host, "completion")).some(
        ({ payload }) => payload.identity.eventId === eventId
      );
    },
    kill: () => host.kill(),
    start: () => host.start(true),
    capture: (label) => host.capture(label),
  });
}
