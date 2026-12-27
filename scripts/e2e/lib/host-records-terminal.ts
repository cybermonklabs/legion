import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { rm } from "node:fs/promises";
import { jsonl, matching, record, until, type Json } from "./host-records-runtime";
import type { Host } from "./host-records-host";
import type { Scenarios } from "./host-records-scenarios";

export async function terminalRetained(scenarios: Scenarios, host: Host): Promise<void> {
  const stopWatch = scenarios.relay.watchTurns(host.id);
  try {
    for (const route of ["idle-asUser", "busy-note", "composer"] as const) {
      const busy = `HOST-RECORDS-TERMINAL-BUSY-${randomUUID()}`;
      const words = `HOST-RECORDS-TERMINAL-${route}-${randomUUID()}`;
      if (route !== "idle-asUser") {
        scenarios.model.hold(busy);
        await host.prompt(busy);
        await until("the actual busy terminal model request", () => scenarios.model.requests.some((row) => JSON.stringify(row.input.messages).includes(busy)) ? true : undefined);
      }
      if (route === "composer") {
        const current = await until("the terminal's production turn id", () => [...scenarios.relay.turns].reverse().find((row) => row.session === host.id && row.frame.kind === "turn" && row.frame.running === true));
        const stopped = await scenarios.relay.interrupt(host.id, current.frame.turnId);
        assert.equal(stopped.outcome, "stopped");
        scenarios.model.release(busy);
      }
      const from = jsonl(await host.file("events")).length;
      await host.control("after-confirmRow");
      const sent = await scenarios.relay.person(host.id, words, "steer");
      const delivery = await scenarios.relay.delivery(host.id, words);
      await scenarios.boundary(host, "after-confirmRow", from);
      const rows = matching(await host.stored("transcript"), host.id, words);
      assert.equal(rows.length, 1);
      const uuid = rows[0]!.type === "attachment" ? rows[0]!.attachment.source_uuid : rows[0]!.uuid;
      const events = jsonl(await host.file("events")).slice(from);
      const before = events.find((event) => event.operation === "mod-before-next" && event.uuid === uuid);
      const after = events.find((event) => event.operation === "mod-after-next" && event.uuid === uuid);
      assert(before && after, `The retained production session handle did not emit both UUID-bound append boundaries for ${route}`);
      assert.equal(before.dispatchMessageId, sent.id);
      assert(before.at <= after.at);
      if (route === "busy-note") assert.equal(before.door, "note");
      const attribution = jsonl(await host.stored("records")).find((row) => row.kind === "person-row" && row.payload.identity.person.id === sent.id);
      assert(attribution, "The production before-next hook did not persist person attribution");
      assert.equal(attribution.payload.attribution?.uuid ?? attribution.payload.row?.person?.uuid, uuid);
      scenarios.relay.assertHeld(delivery);
      record(join(host.dir, "terminal-routes.jsonl"), { route, uuid, before, after, completionBeforeKill: false });
      await host.capture(`${route}-before-kill`);
      await host.kill();
      scenarios.model.release(busy);
      await rm(join(host.root, "proof", "control.json"), { force: true });
      await host.start(true);
      await scenarios.committed(host, delivery);
      const floor = scenarios.relay.deliveries.length;
      await scenarios.relay.replay(delivery);
      await scenarios.relay.done(await scenarios.relay.delivery(host.id, words, floor));
      assert.equal(matching(await host.stored("transcript"), host.id, words).length, 1);
      await host.capture(`${route}-recovered`);
    }
  } finally {
    stopWatch();
  }
}

export async function sourceCollisions(scenarios: Scenarios, host: Host): Promise<void> {
  const event = randomUUID();
  const first = `HOST-RECORDS-COLLISION-A-${randomUUID()}`;
  const second = `HOST-RECORDS-COLLISION-B-${randomUUID()}`;
  const third = `HOST-RECORDS-COLLISION-C-${randomUUID()}`;
  const base = { event_id: event, source_event_id: event, dedupe_key: `host-records-shared-${event}` };
  await scenarios.relay.publish(host.id, first, { ...base, source_session: "sender-A" });
  await scenarios.shown(host, first);
  await scenarios.relay.publish(host.id, second, { ...base, source_session: "sender-A" });
  await scenarios.shown(host, second);
  await scenarios.relay.publish(host.id, third, { ...base, source_session: "sender-B" });
  await scenarios.shown(host, third);
  const floor = scenarios.relay.deliveries.length;
  await scenarios.relay.publish(host.id, first, { ...base, source_session: "sender-A" });
  await scenarios.relay.done(await scenarios.relay.delivery(host.id, first, floor));
  assert.equal(matching(await host.stored("transcript"), host.id, first).length, 1);
  const family = `HOST-RECORDS-SOURCE-FAMILY-${randomUUID()}`;
  await scenarios.relay.publish(host.id, family, { ...base, source: "github", source_session: undefined });
  await scenarios.shown(host, family);
  const contentKey = `host-records-content-${randomUUID()}`;
  for (const name of ["content-key-a", "content-key-b"]) {
    const id = randomUUID();
    const words = `HOST-RECORDS-${name}-${randomUUID()}`;
    const since = scenarios.relay.deliveries.length;
    await scenarios.relay.publish(host.id, words, { event_id: id, source_event_id: id, dedupe_key: contentKey, source: "github", source_session: undefined });
    await scenarios.shown(host, words);
    await scenarios.committed(host, await scenarios.relay.delivery(host.id, words, since));
    await scenarios.relay.done(await scenarios.relay.delivery(host.id, words, since));
  }
  await host.capture("source-sender-body-collisions");
}

export async function originCollision(scenarios: Scenarios, host: Host): Promise<void> {
  // Phase 1 (forged session BEFORE genuine Dispatch): predict the exact next Dispatch event ID,
  // deliver a session-origin publication with that event_id/dedupe_key first, then emit the true
  // Dispatch event and assert both distinct sources show.
  const issueKey = await scenarios.relay.ensureIssue("ORIG", "Origin authority proof");
  const topic = `notifications.dispatch.issue.ORIG.${issueKey}.>`;
  const done = await host.promptStarted(`HOST-RECORDS-FOLLOW:${topic}`);
  await until("the origin issue subscription", async () => {
    const interests = await scenarios.relay.get(scenarios.rig.listener, `/v1/interests/${host.id}`);
    return interests.topics?.includes(topic) ? true : undefined;
  });
  await done();
  const seqRows = await host.dispatchSql("select row_to_json(t) from (select last_value, is_called from public.events_id_seq) t");
  assert.equal(seqRows.length, 1);
  const nextId = Number(seqRows[0]!.last_value) + (seqRows[0]!.is_called ? 1 : 0);
  const predictedEventId = `dispatch-${nextId}`;
  const forgedBefore = `HOST-RECORDS-FORGED-BEFORE-DISPATCH-${randomUUID()}`;
  const forgedFloor = scenarios.relay.deliveries.length;
  await scenarios.relay.publish(host.id, forgedBefore, {
    event_id: predictedEventId,
    source: "agent",
    source_session: "unprivileged-session",
    source_event_id: String(nextId),
    dedupe_key: predictedEventId,
    payload: forgedBefore,
  });
  const forgedDelivery = await scenarios.relay.delivery(host.id, forgedBefore, forgedFloor);
  await scenarios.shown(host, forgedBefore);
  await scenarios.relay.done(forgedDelivery);
  const genuineAfter = `HOST-RECORDS-DISPATCH-AFTER-FORGED-${randomUUID()}`;
  const commentFloor = scenarios.relay.deliveries.length;
  await scenarios.relay.commentIssue(issueKey, genuineAfter);
  const commentDelivery = await scenarios.relay.delivery(host.id, genuineAfter, commentFloor);
  assert.equal(JSON.parse(commentDelivery.data).event_id, predictedEventId, "The true Dispatch event did not claim the forged event_id");
  await scenarios.shown(host, genuineAfter);
  await scenarios.relay.done(commentDelivery);
  // Same source/event sent across topic and direct stays one.
  const directFloor = scenarios.relay.deliveries.length;
  await scenarios.relay.replay(commentDelivery, host.id);
  await scenarios.relay.done(await scenarios.relay.delivery(host.id, genuineAfter, directFloor));
  assert.equal(matching(await host.stored("transcript"), host.id, genuineAfter).length, 1, "Same Dispatch event across topic and direct showed twice");

  // Phase 2 (genuine Dispatch BEFORE forged session + replay): both distinct sources show and genuine replay stays one.
  const genuine = `HOST-RECORDS-DISPATCH-ORIGIN-${randomUUID()}`;
  await scenarios.relay.person(host.id, genuine, "steer");
  const original = await scenarios.relay.delivery(host.id, genuine);
  await scenarios.shown(host, genuine);
  await scenarios.relay.done(original);
  const envelope = JSON.parse(original.data);
  const forged = `HOST-RECORDS-SESSION-ORIGIN-${randomUUID()}`;
  const malicious: Json = { ...envelope, source: "agent", source_session: "unprivileged-session", payload_summary: forged, payload: forged };
  const floor = scenarios.relay.deliveries.length;
  await scenarios.relay.publish(host.id, forged, malicious);
  const copy = await scenarios.relay.delivery(host.id, forged, floor);
  await scenarios.shown(host, forged);
  await scenarios.relay.done(copy);
  const replayFloor = scenarios.relay.deliveries.length;
  await scenarios.relay.replay(original);
  await scenarios.relay.done(await scenarios.relay.delivery(host.id, genuine, replayFloor));
  assert.equal(matching(await host.stored("transcript"), host.id, genuine).length, 1);
  record(join(host.dir, "origin-verdict.jsonl"), { predictedEventId, forgedBefore, genuineAfter, genuine, forged });
  await host.capture("distinct-source-authority");
}
