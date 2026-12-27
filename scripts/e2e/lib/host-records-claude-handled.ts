import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { backUpStream, restoreStream } from "./host-records-codex-nats";
import type { Host } from "./host-records-host";
import { type Json, jsonl, matching, record, rowText, text, until } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

type Handled = { words: string; delivery: Json; completion: Json };

const HOUR_MS = 3_600_000;
const tag = (name: string): string => `HOST-RECORDS-${name}-${randomUUID()}`;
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
  const answer = await scenarios.relay.done(delivery);
  const saved = jsonl(await host.file("events")).find(
    (event) => event.operation === "after-append" && event.recordIds?.includes(completion.id)
  );
  assert(
    saved && saved.at <= answer.at,
    "The relay was answered before the completion was durable"
  );
  return completion;
}

/** Sends a session's message, and waits for its one row, its record and its answer. */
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
  const floor = scenarios.relay.deliveries.length;
  await scenarios.relay.replay(delivery, host.id);
  await scenarios.relay.done(await scenarios.relay.delivery(host.id, words, floor));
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

async function restart(host: Host, between: () => Promise<void> = async () => {}): Promise<void> {
  await host.kill();
  rmSync(join(host.root, "proof", "control.json"), { force: true });
  await between();
  await host.start(true);
}

function control(host: Host, name: string, evidence: Json): void {
  record(join(host.dir, "negative-controls.jsonl"), { at: Date.now(), name, ...evidence });
}

/** Each kind of message, killed before its row, before its record and before its answer. */
export async function messageKinds(scenarios: Scenarios, host: Host): Promise<void> {
  const topic = `notifications.team.host-records-kinds-${randomUUID()}`;
  await follow(scenarios, host, topic);
  for (const operation of ["findRow", "after-confirmRow", "after-append"]) {
    for (const [name, input] of [
      ["session", "session"],
      ["topic", { topic }],
      ["steer", "steer"],
      ["aside", "aside"],
    ] as const) {
      await scenarios.crash(host, operation, input, false, `${operation}-${name}-`);
    }
  }
}

/**
 * A side question, killed at each step. The record or Dispatch alone holds its end, because Claude Code shows
 * nothing of it: a question that a kill made late is passed over, with no second run and no card.
 */
export async function sideQuestion(scenarios: Scenarios, host: Host): Promise<void> {
  const { model, relay } = scenarios;
  const asked = (words: string): number =>
    model.requests.filter(({ input }) => {
      const content = (input.messages as Json[]).findLast(
        (message) => message.role === "user"
      )?.content;
      return text(Array.isArray(content) ? content.slice(-1) : content).includes(words);
    }).length;
  const answers = async (id: string): Promise<number> =>
    ((await relay.messageThread(id)).replies ?? []).filter(
      (reply: Json) => reply.in_reply_to === id
    ).length;
  const offered = async (): Promise<true> =>
    until<true>("the session to offer side questions", async () => {
      const entry = await relay.get(scenarios.rig.listener, `/v1/registry/${host.id}`);
      return entry.capabilities?.includes("btw") ? true : undefined;
    });
  for (const cut of [
    {
      name: "before-question",
      hold: "findRow",
      asked: 0,
      answers: 0,
      recorded: 0,
      end: "passed-over",
    },
    {
      name: "before-answer",
      hold: undefined,
      asked: 1,
      answers: 0,
      recorded: 0,
      end: "passed-over",
    },
    {
      name: "answered-unrecorded",
      hold: "append",
      asked: 1,
      answers: 1,
      recorded: 0,
      end: "passed-over",
    },
    {
      name: "recorded-unsettled",
      hold: "after-append",
      asked: 1,
      answers: 1,
      recorded: 1,
      end: "answered-side-question",
    },
  ]) {
    await handled(scenarios, host, `${cut.name}-link`);
    await offered();
    const words = tag(`side-${cut.name}`);
    const from = jsonl(await host.file("events")).length;
    if (cut.hold === "findRow") await host.control(cut.hold);
    else model.hold(words);
    const { id } = await relay.person(host.id, words, "btw");
    const delivery = await relay.delivery(host.id, words);
    const eventId = JSON.parse(delivery.data).event_id;
    if (cut.asked > 0)
      await until("the side question to reach the model", () =>
        asked(words) > 0 ? true : undefined
      );
    if (cut.asked > 0 && cut.hold) {
      await host.control(cut.hold, "hold", eventId);
      model.release(words);
    }
    if (cut.hold) await scenarios.boundary(host, cut.hold, from, eventId);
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
    assert.equal(end!.payload.outcome.kind, cut.end);
    await repeated(scenarios, host, { words, delivery }, 0);
    await handed(scenarios, host, delivery.data, words, 0);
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

/** One event that comes by a topic and to the session shows once, in either order and while the first copy waits. */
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
    return line
      .replaceAll(eventId, randomUUID())
      .replaceAll(/mark: [0-9a-f]{64}/g, `mark: ${"0".repeat(64)}`);
  });
  assert(hidden > 0, "No transcript row names the card to hide");
  await host.replaceStored("transcript", lines.join("\n"));
}

/** A message handled before 20,001 later records is still a repeat. The later records are load, not evidence. */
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
              words: `load ${index}`,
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

/**
 * A person's Retry is a repeat 71 hours after the message showed, and shows after 73. Dispatch accepts one attempt of
 * a message as the person's own turn, so the later one shows as a card.
 */
export async function laterAttempts(scenarios: Scenarios, host: Host): Promise<void> {
  const { relay } = scenarios;
  const sent: { hours: number; expected: number; id: string; words: string; delivery: Json }[] = [];
  for (const [hours, expected] of [
    [71, 1],
    [73, 2],
  ] as const) {
    const words = tag(`retry-at-${hours}h`);
    const { id } = await relay.person(host.id, words);
    const delivery = await relay.delivery(host.id, words);
    await scenarios.shown(host, words);
    await settled(scenarios, host, delivery);
    sent.push({ hours, expected, id, words, delivery });
  }
  await restart(host, async () => {
    const aged = new Set<string>();
    const lines = (await host.stored("records")).split("\n").map((line) => {
      if (line.trim() === "") return line;
      const row = JSON.parse(line) as Json;
      const message = sent.find(
        ({ id }) => row.kind === "completion" && row.payload.identity.person?.id === id
      );
      if (message === undefined) return line;
      row.recordedAt -= message.hours * HOUR_MS;
      row.payload.outcome.effect.confirmedAt -= message.hours * HOUR_MS;
      aged.add(message.id);
      return JSON.stringify(row);
    });
    assert.equal(aged.size, sent.length, "A person's message has no completion to age");
    await host.replaceStored("records", lines.join("\n"));
  });
  for (const { hours, expected, id, words, delivery } of sent) {
    const { attempt } = await relay.retryPerson(id);
    await handed(scenarios, host, relay.laterAttempt(delivery.data, attempt), words, expected);
    const shown = await scenarios.shown(host, words, expected);
    const own = shown.filter((row) => !rowText(row).startsWith("envoy:\n"));
    assert.equal(own.length, 1, "The person's own turn did not show once");
    const uuids: string[] = own.map((row) =>
      row.type === "attachment" ? row.attachment.source_uuid : row.uuid
    );
    const attributed: string[] = jsonl(await host.stored("records"))
      .filter((row) => row.kind === "person-row" && row.payload.identity.person.id === id)
      .map((row) => row.payload.attribution?.uuid ?? row.payload.row?.person?.uuid);
    assert.deepEqual(
      [...new Set(attributed)].sort(),
      [...uuids].sort(),
      "A person's row does not carry the UUID that its own attempt saved"
    );
    record(join(host.dir, "later-attempts.jsonl"), {
      hours,
      messageId: id,
      attempt,
      uuids,
      cards: shown.length - own.length,
    });
  }
  await host.capture("later-attempts");
}

/** The stream goes back to its own earlier backup: handled messages stay handled, and new ones reuse their sequences. */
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
  const lost = [
    await handled(scenarios, host, "lost-first"),
    await handled(scenarios, host, "lost-second"),
  ];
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
