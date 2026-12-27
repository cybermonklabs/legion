import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { rm } from "node:fs/promises";
import { jsonl, matching, record, until, type Json } from "./host-records-runtime";
import type { Host } from "./host-records-host";
import type { Scenarios } from "./host-records-scenarios";

export async function terminalRetained(scenarios: Scenarios, host: Host): Promise<void> {
  for (const route of ["idle-asUser", "busy-note", "composer"] as const) {
    const busy = `HOST-RECORDS-TERMINAL-BUSY-${randomUUID()}`;
    const words = `HOST-RECORDS-TERMINAL-${route}-${randomUUID()}`;
    if (route !== "idle-asUser") {
      scenarios.model.hold(busy);
      await host.prompt(busy);
      await until("the actual busy terminal model request", () => scenarios.model.requests.some((row) => JSON.stringify(row.input.messages).includes(busy)) ? true : undefined);
    }
    if (route === "composer") {
      const current = await until("the terminal's production turn id", () => [...scenarios.relay.turns].reverse().find((row) => row.session === host.id && row.frame.type === "turn" && row.frame.running === true));
      const stopped = await scenarios.relay.post(scenarios.rig.dispatch, `/api/v1/agents/${host.id}/interrupts`, { turn_id: current.frame.turnId }, true);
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
    assert.equal(before.submitted, true);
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
  await host.capture("source-sender-body-collisions");
}

export async function originCollision(scenarios: Scenarios, host: Host): Promise<void> {
  const genuine = `HOST-RECORDS-DISPATCH-ORIGIN-${randomUUID()}`;
  await scenarios.relay.person(host.id, genuine, "steer");
  const original = await scenarios.relay.delivery(host.id, genuine);
  await scenarios.shown(host, genuine); await scenarios.relay.done(original);
  const envelope = JSON.parse(original.data);
  const forged = `HOST-RECORDS-SESSION-ORIGIN-${randomUUID()}`;
  const malicious: Json = { ...envelope, source: "agent", source_session: "unprivileged-session", payload_summary: forged, payload: forged };
  const floor = scenarios.relay.deliveries.length;
  await scenarios.relay.publish(host.id, forged, malicious);
  const copy = await scenarios.relay.delivery(host.id, forged, floor);
  await scenarios.shown(host, forged); await scenarios.relay.done(copy);
  const replayFloor = scenarios.relay.deliveries.length;
  await scenarios.relay.replay(original);
  await scenarios.relay.done(await scenarios.relay.delivery(host.id, genuine, replayFloor));
  assert.equal(matching(await host.stored("transcript"), host.id, genuine).length, 1);
  await host.capture("distinct-source-authority");
}
