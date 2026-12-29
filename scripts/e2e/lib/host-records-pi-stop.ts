import assert from "node:assert/strict";
import { join } from "node:path";
import type { PiHost } from "./host-records-pi-host";
import { piTag } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { type Json, until } from "./host-records-runtime";

export async function stopTellsTheTruth(scenarios: PiScenarios, dir: string): Promise<void> {
  const { relay } = scenarios;
  const host = scenarios.pi(dir);
  await host.start();
  const stopWatch = relay.watchTurns(host.id);
  try {
    const issue = await relay.ensureIssue("STOP", "Stop isolation proof");
    await scenarios.follow(host, `notifications.dispatch.issue.${issue}.>`);
    await early(scenarios, host, issue, false);
    await early(scenarios, host, issue, true);
    await recordsUnreadable(scenarios, host);
  } finally {
    stopWatch();
  }
  await late(scenarios, dir);
}

async function early(
  scenarios: PiScenarios,
  host: PiHost,
  issue: string,
  handed: boolean
): Promise<void> {
  const { model, relay } = scenarios;
  const label = handed ? "queued" : "unhanded";
  const { busy, turnId } = await scenarios.busyTurn(host);
  const kept: { words: string; delivery: Json }[] = [];
  const keep = async (name: string, send: (words: string) => Promise<unknown>): Promise<void> => {
    const words = piTag(name);
    const floor = relay.deliveries.length;
    await send(words);
    kept.push({ words, delivery: await relay.delivery(host.id, words, floor) });
  };
  const queued = (await host.state()).queued as number;
  const from = await scenarios.eventCount(host);
  if (!handed) await host.control("before-hand");
  const words = piTag(`${label}-person`);
  const { id, delivery } = await scenarios.personMail(host, words);
  if (handed)
    await until("the harness to queue the person's message", async () =>
      (await host.state()).queued > queued ? true : undefined
    );
  else {
    const eventId = JSON.parse(delivery.data).event_id;
    await host.control("before-hand", "hold", eventId);
    await scenarios.boundary(host, "before-hand", from, eventId);
  }
  await keep(`${label}-session`, (mail) => relay.agent(host.id, mail));
  await keep(`${label}-comment`, (mail) => relay.commentIssue(issue, `@${host.id} ${mail}`));
  const stopped = await relay.interrupt(host.id, turnId);
  model.release(busy);
  assert.equal(stopped.outcome, "stopped", JSON.stringify(stopped));
  assert.deepEqual(
    stopped.withdrawn,
    [id],
    "The Stop did not withdraw exactly the person's message"
  );
  assert.equal(
    (await scenarios.outcome(host, id))?.payload.outcome.kind,
    "withdrawn",
    "The Stop named a withdrawal that is not durable"
  );
  if (!handed) await host.clearControl();
  await keep(`${label}-after-stop`, (after) => relay.person(host.id, after));
  await relay.done(delivery);
  for (const item of kept) {
    await scenarios.shown(host, item.words);
    await relay.done(item.delivery);
  }

  await host.capture(`stop-${label}-before-kill`);
  await scenarios.restart(host);
  await relay.done(await relay.deliverDirectly(host.id, delivery.data));
  assert.equal(
    (await scenarios.rows(host, words)).length,
    0,
    "A withdrawn message ran after a restart"
  );
  for (const item of kept) assert.equal((await scenarios.rows(host, item.words)).length, 1);
  const { delivery: retried } = await relay.retryDirectly(host.id, id, delivery);
  await scenarios.shown(host, words);
  await relay.done(retried);
}

async function recordsUnreadable(scenarios: PiScenarios, host: PiHost): Promise<void> {
  const { model, relay } = scenarios;
  const { busy, turnId } = await scenarios.busyTurn(host);
  const from = await scenarios.eventCount(host);
  await host.control("read", "unavailable");
  const words = piTag("unreadable-person");
  const { id, delivery } = await scenarios.personMail(host, words);
  await scenarios.boundary(host, "read", from);
  const stopped = await relay.interrupt(host.id, turnId);
  model.release(busy);
  assert.equal(stopped.outcome, "stopped", JSON.stringify(stopped));
  assert(!stopped.withdrawn?.includes(id), "The Stop named a withdrawal that it could not save");
  await scenarios.toldNotKnown(host, id);
  relay.assertHeld(delivery);
  await host.clearControl();
  await relay.done(delivery);
  assert.equal(
    (await scenarios.outcome(host, id))?.payload.outcome.kind,
    "stop-not-known",
    "The records do not say what the person was told"
  );
  await scenarios.restart(host);
  await relay.done(await relay.deliverDirectly(host.id, delivery.data));
  assert.equal(
    (await scenarios.rows(host, words)).length,
    0,
    "A message whose outcome was told as not known ran by itself"
  );
  const { delivery: retried } = await relay.retryDirectly(host.id, id, delivery);
  await scenarios.shown(host, words);
  await relay.done(retried);
}

async function late(scenarios: PiScenarios, dir: string): Promise<void> {
  const { door, model, relay } = scenarios;
  const host = scenarios.pi(join(dir, "late"), { storage: "sql" });
  await host.start();
  const stopWatch = relay.watchTurns(host.id);
  try {
    const { busy, turnId } = await scenarios.busyTurn(host);
    const words = piTag("late-person");
    const { id, delivery } = await scenarios.personMail(host, words);
    await until("the harness to queue the person's message", async () =>
      (await host.state()).queued > 0 ? true : undefined
    );
    const release = await host.holdDatabase();
    let answer: Promise<Json>;
    try {
      model.hold(words);
      model.release(busy);
      await until("the harness to take the message", async () =>
        (await host.state()).queued === 0 ? true : undefined
      );
      assert.equal(
        (await scenarios.rows(host, words)).length,
        0,
        "The message was saved while PostgreSQL held the session's row"
      );
      await until("the turn to ask the model about the message", () =>
        door.requests(words).length > 0 ? true : undefined
      );
      answer = relay
        .interrupt(host.id, turnId)
        .catch((error: unknown) => ({ unanswered: String(error) }));
      await Bun.sleep(3_000);
      relay.assertHeld(delivery);
    } finally {
      await release();
    }
    const stopped = await answer;
    model.release(words);
    await relay.done(delivery);
    const outcome = (await scenarios.outcome(host, id))?.payload.outcome.kind;
    const rows = (await scenarios.rows(host, words)).length;
    scenarios.note(host, "late-stop", { id, stopped, outcome, rows });
    assert.equal(stopped.unanswered, undefined, "The late Stop got no answer");
    assert.equal(stopped.outcome, "stopped", JSON.stringify(stopped));
    assert.equal(
      stopped.withdrawn?.includes(id) === true,
      outcome === "withdrawn",
      "The Stop's answer and the record disagree about a withdrawal"
    );
    assert.equal(
      rows,
      outcome === "conversation" ? 1 : 0,
      `A message that ended as "${outcome}" has ${rows} lines`
    );
    if (outcome === "stop-not-known") await scenarios.toldNotKnown(host, id);
    else
      assert(
        outcome === "conversation" || outcome === "withdrawn",
        `A late Stop left the message as "${outcome}"`
      );

    await host.capture("late-before-kill");
    await scenarios.restart(host);
    await relay.done(await relay.deliverDirectly(host.id, delivery.data));
    assert.equal(
      (await scenarios.rows(host, words)).length,
      rows,
      "The same attempt showed again after a late Stop"
    );
    if (rows === 0) {
      const { delivery: retried } = await relay.retryDirectly(host.id, id, delivery);
      await scenarios.shown(host, words);
      await relay.done(retried);
    }
  } finally {
    stopWatch();
  }
}
