import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { digestOfWords } from "../../../packages/envoy-client/src/host/identity";
import { backUpStream, restoreStream } from "./host-records-codex-nats";
import type { Host } from "./host-records-host";
import {
  agedRecords,
  agedRows,
  inputUuid,
  type Json,
  jsonl,
  matching,
  record,
  rowText,
  text,
  until,
  withoutMarks,
} from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

type Handled = { words: string; delivery: Json; completion: Json };

const HOUR_MS = 3_600_000;
const AWAY_QUIET_MS = 10_000;
/** A message of a person or an agent shows as a card with this header, and a side question's request holds its words alone. */
const CARD = /^envoy:$/m;
/** The last line of a message that the agent may have had before a crash. */
const MAY_BE_A_REPEAT =
  "This may be a repeat: the session ended before it could tell whether you had this message.";
export const tag = (name: string): string => `HOST-RECORDS-${name}-${randomUUID()}`;
const header = (delivery: Json, name: string): string => [delivery.headers[name]].flat()[0];

export async function interests(scenarios: Scenarios, host: Host): Promise<string[]> {
  return (
    (await scenarios.relay.get(scenarios.rig.listener, `/v1/interests/${host.id}`)).topics ?? []
  );
}

export async function follow(
  scenarios: Scenarios,
  host: Host,
  topic: string,
  leave = false
): Promise<void> {
  const done = await host.promptStarted(`HOST-RECORDS-${leave ? "UNFOLLOW" : "FOLLOW"}:${topic}`);
  await until(`the listener to ${leave ? "drop" : "take"} the follow of ${topic}`, async () =>
    (await interests(scenarios, host)).includes(topic) !== leave ? true : undefined
  );
  await done();
}

async function rows(host: Host, words: string): Promise<number> {
  return matching(await host.stored("transcript"), host.id, words).length;
}

async function settled(scenarios: Scenarios, host: Host, delivery: Json): Promise<Json> {
  const completion = await scenarios.committed(host, delivery);
  await scenarios.relay.done(delivery);
  scenarios.relay.assertRecordedFirst(delivery, completion.id);
  return completion;
}

export async function handled(scenarios: Scenarios, host: Host, name: string): Promise<Handled> {
  const words = tag(name);
  const delivery = await scenarios.send(host, words);
  await scenarios.shown(host, words);
  return { words, delivery, completion: await settled(scenarios, host, delivery) };
}

export async function repeated(
  scenarios: Scenarios,
  host: Host,
  { words, delivery }: Pick<Handled, "words" | "delivery">,
  expected = 1
): Promise<void> {
  await scenarios.relay.replay(delivery, host.id);
  assert.equal(
    await rows(host, words),
    expected,
    "A repeat at a new sequence changed the conversation"
  );
}

export async function handed(
  scenarios: Scenarios,
  host: Host,
  data: string,
  words: string,
  expected: number
): Promise<void> {
  await scenarios.relay.done(await scenarios.relay.deliverDirectly(host.id, data));
  assert.equal(
    await rows(host, words),
    expected,
    "The host's own decision on a frame changed the conversation"
  );
}

/** Kills the host, runs `between`, and resumes the session without a hold. */
export async function restart(
  host: Host,
  between: () => Promise<void> = async () => {}
): Promise<void> {
  await host.kill();
  rmSync(join(host.root, "proof", "control.json"), { force: true });
  await between();
  await host.start(true);
}

function control(host: Host, name: string, evidence: Json): void {
  record(join(host.dir, "negative-controls.jsonl"), { at: Date.now(), name, ...evidence });
}

export async function messageKinds(scenarios: Scenarios, host: Host): Promise<void> {
  const topic = `notifications.team.host-records-kinds-${randomUUID()}`;
  await follow(scenarios, host, topic);
  const kinds = [
    ["session", "session"],
    ["topic", { topic }],
    ["steer", "steer"],
    ["aside", "aside"],
  ] as const;
  for (const operation of ["findRow", "after-confirmRow", "after-append"])
    for (const [name, input] of host.placement === "pod" ? [kinds[1]] : kinds)
      await scenarios.crash(host, operation, input, false, `${operation}-${name}-`);
}

export async function sideQuestion(scenarios: Scenarios, host: Host): Promise<void> {
  const { model, relay } = scenarios;
  const asked = (words: string): number =>
    model.requests.filter(({ input }) => {
      const content = (input.messages as Json[]).findLast(
        (message) => message.role === "user"
      )?.content;
      const last = text(Array.isArray(content) ? content.slice(-1) : content);
      return last.includes(words) && !CARD.test(last);
    }).length;
  const cards = async (words: string): Promise<string[]> =>
    matching(await host.stored("transcript"), host.id, words).map(rowText);
  const wasHandedOver = async (id: string): Promise<boolean> =>
    jsonl(await host.stored("records")).some(
      (row) => row.kind === "hand-over" && row.payload.identity.person?.id === id
    );
  const answers = async (id: string): Promise<number> => (await relay.repliesTo(id)).length;
  const offered = (): Promise<void> => relay.offers(host.id, "btw");
  for (const cut of [
    {
      name: "before-question",
      holds: ["findRow"],
      asked: 0,
      answers: 0,
      recorded: 0,
      end: "conversation",
    },
    {
      name: "before-answer",
      holds: [],
      asked: 1,
      answers: 0,
      recorded: 0,
      end: "conversation",
    },
    {
      name: "answered-unrecorded",
      holds: ["append"],
      asked: 1,
      answers: 1,
      recorded: 0,
      end: "answered-side-question",
    },
    {
      name: "answered-and-owed",
      holds: ["after-append", "append"],
      asked: 1,
      answers: 1,
      recorded: 0,
      end: "answered-side-question",
    },
    {
      name: "recorded-unsettled",
      holds: ["after-append", "append", "after-append"],
      asked: 1,
      answers: 1,
      recorded: 1,
      end: "answered-side-question",
    },
  ]) {
    await handled(scenarios, host, `${cut.name}-link`);
    await offered();
    const words = tag(`side-${cut.name}`);
    let from = jsonl(await host.file("events")).length;
    const [firstHold] = cut.holds;
    if (cut.asked === 0 && firstHold !== undefined) await host.control(firstHold);
    else model.hold(words);
    const { id } = await relay.person(host.id, words, "btw");
    const delivery = await relay.delivery(host.id, words);
    const eventId = JSON.parse(delivery.data).event_id;
    if (cut.asked > 0)
      await until("the side question to reach the model", () =>
        asked(words) > 0 ? true : undefined
      );
    if (cut.asked > 0 && firstHold !== undefined) {
      from = jsonl(await host.file("events")).length;
      await host.control(firstHold, "hold", eventId);
      model.release(words);
    }
    for (const [index, operation] of cut.holds.entries()) {
      if (index > 0) {
        from = jsonl(await host.file("events")).length;
        await host.control(operation, "hold", eventId);
      }
      await scenarios.boundary(host, operation, from, eventId);
    }
    await until("the answer that the plugin sends before the cut", async () =>
      (await answers(id)) >= cut.answers ? true : undefined
    );
    const completed = async (): Promise<Json[]> =>
      jsonl(await host.stored("records")).filter(
        (row) => row.kind === "completion" && row.payload.identity.person?.id === id
      );
    assert.deepEqual(
      {
        asked: asked(words),
        answers: await answers(id),
        recorded: (await completed()).length,
        rows: await rows(host, words),
      },
      { asked: cut.asked, answers: cut.answers, recorded: cut.recorded, rows: 0 },
      `The kill was not at ${cut.name}`
    );
    relay.assertHeld(delivery);
    const handedOver = await wasHandedOver(id);
    await host.capture(`${cut.name}-before-kill`);
    await restart(host, async () => model.release(words));
    const [end] = await until(
      "the end of the cut side question",
      async () => {
        const found = await completed();
        return found.length > 0 ? found : undefined;
      },
      120_000
    );
    const after = await cards(words);
    record(join(host.dir, "side-question-ends.jsonl"), {
      cut: cut.name,
      outcome: end!.payload.outcome,
      handedOver,
      cards: after,
    });
    assert.equal(end!.payload.outcome.kind, cut.end);
    const shown = cut.end === "conversation" ? 1 : 0;
    assert.equal(after.length, shown, `The question of ${cut.name} shows not ${shown} times`);
    for (const card of after) {
      assert(CARD.test(card), `The question of ${cut.name} does not show as a card: ${card}`);
      assert.equal(
        card.includes(MAY_BE_A_REPEAT),
        cut.asked > 0,
        `The card of ${cut.name} says wrongly whether it may be a repeat: ${card}`
      );
    }
    await repeated(scenarios, host, { words, delivery }, shown);
    await handed(scenarios, host, delivery.data, words, shown);
    assert.deepEqual(
      { asked: asked(words), answers: await answers(id), recorded: (await completed()).length },
      { asked: cut.asked, answers: cut.answers, recorded: 1 },
      "A repeat ran, answered or recorded the side question again"
    );
    record(join(host.dir, "side-questions.jsonl"), {
      cut: cut.name,
      messageId: id,
      outcome: end!.payload.outcome,
      asked: cut.asked,
      answers: cut.answers,
    });
  }
  await handled(scenarios, host, "while-away-link");
  await offered();
  const away = tag("side-while-away");
  await host.kill();
  const sent = await relay.person(host.id, away, "btw");
  await host.start(true);
  await until("the question that came while the session was away to show", async () =>
    (await cards(away)).length > 0 ? true : undefined
  );
  await relay.settled(host.id, away);
  await Bun.sleep(AWAY_QUIET_MS);
  const awayCards = await cards(away);
  record(join(host.dir, "side-question-ends.jsonl"), {
    cut: "while-away",
    messageId: sent.id,
    cards: awayCards,
    asked: asked(away),
    answers: await answers(sent.id),
  });
  assert(
    awayCards.length === 1 && CARD.test(awayCards[0]!) && !awayCards[0]!.includes(MAY_BE_A_REPEAT),
    `A question that came while the session was away does not show once, as a plain card: ${JSON.stringify(awayCards)}`
  );
  assert.deepEqual([asked(away), await answers(sent.id)], [0, 0], "That question was asked");

  await handled(scenarios, host, "asked-twice-link");
  await offered();
  const again = tag("side-asked-twice");
  for (const expected of [1, 2]) {
    const { id } = await relay.person(host.id, again, "btw");
    await until("the answer to a side question of its own", async () =>
      (await answers(id)) === 1 ? true : undefined
    );
    assert.equal(
      asked(again),
      expected,
      "Two side questions with the same words did not both run, so a count of runs proves nothing"
    );
  }
  control(host, "same-words-new-question", { asked: asked(again) });
}

export async function twoRoutes(scenarios: Scenarios, host: Host): Promise<void> {
  const { model, relay } = scenarios;
  const topic = `notifications.team.host-records-routes-${randomUUID()}`;
  const direct = `notifications.agent.${host.id}`;
  await follow(scenarios, host, topic);
  for (const [order, routes] of [
    ["topic-first", [topic, direct]],
    ["direct-first", [direct, topic]],
    ["while-pending", [topic, direct]],
  ] as const) {
    const words = tag(order);
    const id = randomUUID();
    const event = { event_id: id, source_event_id: id, dedupe_key: `host-records-${id}` };
    const busy = order === "while-pending" ? tag("busy") : undefined;
    if (busy) {
      model.hold(busy);
      await host.prompt(busy);
      await until("the reply that holds the session busy", () =>
        model.requests.some(({ input }) => JSON.stringify(input.messages).includes(busy))
          ? true
          : undefined
      );
    }
    const copies: Json[] = [];
    for (const route of routes) {
      const floor = relay.deliveries.length;
      await relay.publish(host.id, words, event, route);
      const copy = await relay.delivery(host.id, words, floor);
      assert.equal(
        header(copy, "Envoy-Subject"),
        route,
        "The copy did not come by the route under test"
      );
      copies.push(copy);
      if (!busy) {
        await scenarios.shown(host, words);
        await relay.done(copy);
      }
    }
    if (busy) {
      for (const copy of copies) relay.assertHeld(copy);
      model.release(busy);
      await scenarios.shown(host, words);
    }
    for (const copy of copies) await settled(scenarios, host, copy);
    assert.equal(
      await rows(host, words),
      1,
      `One event showed again by its other route (${order})`
    );
    await host.capture(order);
  }
  const words = tag("two-events-with-the-same-words");
  for (const [index, route] of [topic, direct].entries()) {
    const id = randomUUID();
    const floor = relay.deliveries.length;
    await relay.publish(
      host.id,
      words,
      { event_id: id, source_event_id: id, dedupe_key: `host-records-${id}` },
      route
    );
    await scenarios.shown(host, words, index + 1);
    await relay.done(await relay.delivery(host.id, words, floor));
  }
  control(host, "two-events-with-the-same-words", { rows: 2 });
}

async function hideCard(host: Host, words: string, eventId: string): Promise<void> {
  let hidden = 0;
  const lines = (await host.stored("transcript")).split("\n").map((line) => {
    if (!line.includes(words) || !line.includes(eventId)) return line;
    hidden += 1;
    return withoutMarks(line.replaceAll(eventId, randomUUID()));
  });
  assert(hidden > 0, "No transcript row names the card to hide");
  await host.replaceStored("transcript", lines.join("\n"));
}

export async function manyRecords(scenarios: Scenarios, host: Host): Promise<void> {
  const first = await handled(scenarios, host, "before-20000-records");
  const { completion, delivery, words } = first;
  await restart(host, async () => {
    const load = Array.from(
      { length: 20_001 },
      (_, index) =>
        `${JSON.stringify({
          format: 1,
          required: true,
          sessionId: host.id,
          journalId: completion.journalId,
          id: randomUUID(),
          recordedAt: Date.now(),
          kind: "completion",
          payload: {
            identity: {
              sessionId: host.id,
              source: "agent",
              sessionMail: true,
              eventId: randomUUID(),
              sender: "host-records-load",
              wordsDigest: digestOfWords(`load ${index}`),
            },
            confirmation: "confirmed",
            outcome: { kind: "refused", shown: false, reason: "host-records-load" },
          },
        })}\n`
    );
    await host.replaceStored("records", (await host.stored("records")) + load.join(""));
    await hideCard(host, words, JSON.parse(delivery.data).event_id);
  });
  await repeated(scenarios, host, first);
  await handed(scenarios, host, delivery.data, words, 1);
  await repeated(scenarios, host, await handled(scenarios, host, "after-20000-records"));
  const kept = jsonl(await host.stored("records")).filter(
    (row) => row.kind === "completion"
  ).length;
  assert(kept > 20_000, `The session kept ${kept} completions`);
  await host.capture("many-records");

  await restart(host, async () => {
    const newer = (await host.stored("records"))
      .split("\n")
      .filter((line) => !line.includes(completion.id));
    await host.replaceStored("records", newer.join("\n"));
  });
  await handed(scenarios, host, delivery.data, words, 2);
  control(host, "oldest-record-dropped", { rows: 2 });
}

export async function laterAttempts(scenarios: Scenarios, host: Host): Promise<void> {
  const { relay } = scenarios;
  const sent: {
    hours: number;
    expected: number;
    ownKey: boolean;
    id: string;
    words: string;
    delivery: Json;
  }[] = [];
  for (const [hours, expected, ownKey] of [
    [71, 1, false],
    [73, 2, false],
    [1, 2, true],
  ] as const) {
    const words = tag(`retry-at-${hours}h${ownKey ? "-under-its-own-key" : ""}`);
    const { id } = await relay.person(host.id, words);
    const delivery = await relay.delivery(host.id, words);
    await scenarios.shown(host, words);
    await settled(scenarios, host, delivery);
    sent.push({ hours, expected, ownKey, id, words, delivery });
  }
  await restart(host, async () => {
    let transcript = await host.stored("transcript");
    let records = await host.stored("records");
    for (const { hours, id, words } of sent) {
      const { conversation, digests } = agedRows(transcript, words, hours * HOUR_MS);
      const older = agedRecords(records, id, digests, hours * HOUR_MS);
      assert(digests.size > 0 && older !== records, "A person's message has no row or no record");
      transcript = conversation;
      records = older;
    }
    await host.replaceStored("transcript", transcript);
    await host.replaceStored("records", records);
  });
  const frames: { frame: string; words: string; expected: number }[] = [];
  for (const { hours, expected, ownKey, id, words, delivery } of sent) {
    const { attempt } = await relay.retryPerson(id);
    const later = relay.laterAttempt(delivery.data, attempt);
    const frame = ownKey
      ? JSON.stringify({ ...JSON.parse(later), dedupe_key: `host-records-retry-${randomUUID()}` })
      : later;
    await handed(scenarios, host, frame, words, expected);
    const shown = await scenarios.shown(host, words, expected);
    const own = shown.filter((row) => !rowText(row).startsWith("envoy:\n"));
    assert.equal(own.length, 1, "The person's own turn did not show once");
    const uuids = shown.map(inputUuid);
    const attributed: string[] = jsonl(await host.stored("records"))
      .filter((row) => row.kind === "person-row" && row.payload.identity.person.id === id)
      .map((row) => row.payload.attribution?.uuid ?? row.payload.row?.person?.uuid);
    assert.deepEqual(
      [...new Set(attributed)].sort(),
      [...uuids].sort(),
      "The rows of a person's message do not carry the UUIDs that its attempts saved"
    );
    frames.push({ frame, words, expected });
    record(join(host.dir, "later-attempts.jsonl"), {
      hours,
      ownKey,
      messageId: id,
      attempt,
      uuids,
      cards: shown.length - own.length,
    });
  }
  for (const { frame, words, expected } of frames)
    await handed(scenarios, host, frame, words, expected);
  await restart(host);
  for (const { frame, words, expected } of frames)
    await handed(scenarios, host, frame, words, expected);
  await host.capture("later-attempts");
}

export async function streamRestored(scenarios: Scenarios, host: Host): Promise<void> {
  const { relay } = scenarios;
  const words = tag("unanswered-in-the-backup");
  const eventId = randomUUID();
  const from = jsonl(await host.file("events")).length;
  await host.control("after-confirmRow", "hold", eventId);
  const { ack } = await relay.publish(host.id, words, { event_id: eventId });
  const delivery = await relay.delivery(host.id, words);
  await scenarios.boundary(host, "after-confirmRow", from, eventId);
  relay.assertHeld(delivery);
  const backup = await backUpStream(relay.connection, ack.stream);
  await host.clearControl();
  await settled(scenarios, host, delivery);
  const lost: Handled[] = [];
  for (const name of ["first", "second", "third", "fourth"])
    lost.push(await handled(scenarios, host, `lost-${name}`));
  await host.capture("before-stream-restore");
  let restored: Json = {};
  await restart(host, async () => {
    await scenarios.stackCommand("listener-stop");
    restored = await restoreStream(relay.connection, backup);
    await scenarios.stackCommand("listener-start");
  });
  const fresh = await handled(scenarios, host, "after-the-restore");
  const sequence = (sent: Handled): number => Number(header(sent.delivery, "Envoy-Stream-Seq"));
  writeFileSync(
    join(host.dir, "nats-restore.json"),
    JSON.stringify(
      {
        stream: ack.stream,
        backup: backup.state,
        restored: restored.state,
        lost: lost.map(sequence),
        fresh: sequence(fresh),
      },
      null,
      2
    )
  );
  assert(
    sequence(fresh) <= sequence(lost.at(-1)!),
    "The restored stream reused no sequence of a handled message, so this run proves nothing about sequences"
  );
  for (const sent of [{ words, delivery }, ...lost, fresh]) {
    await repeated(scenarios, host, sent);
    await handed(scenarios, host, sent.delivery.data, sent.words, 1);
  }
  await host.capture("stream-restored");
}
