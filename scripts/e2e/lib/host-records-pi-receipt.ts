import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { Refusal } from "./host-records-options";
import { asJsonl, piTag } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { jsonl, until, type Json } from "./host-records-runtime";

const minutes = 10;
const limitMs = 2_000;

/**
 * Ten minutes of the busiest retained minute, with sixteen more messages every thirty seconds. A sample runs from
 * the stream's own storage time to the production receipt event, which follows the durable record.
 * The journal and events are read once, at the end, so the measurement does not load the store it measures.
 */
async function receiptTime(scenarios: PiScenarios, dir: string, rate: number): Promise<void> {
  const file = process.env.HOST_RECORDS_WORKLOAD_FILE;
  if (!file) throw new Refusal("HOST_RECORDS_WORKLOAD_FILE must name the measured minute: source {query, window, count} and events [{offsetMs}]");
  const workload = JSON.parse(readFileSync(file, "utf8")) as Json;
  assert(typeof workload.source?.query === "string" && workload.source.window && Number.isSafeInteger(workload.source.count), "The workload does not say how it was read");
  assert(Array.isArray(workload.events) && workload.events.length > 0 && workload.events.every((event: Json) => event.offsetMs >= 0 && event.offsetMs < 60_000), "The workload is not one minute of events");
  const { relay } = scenarios;
  const host = scenarios.pi(dir);
  await host.start();
  if (!(await host.state()).proofControls.includes("after-append")) throw new Refusal("The packed pi-envoy reports no after-append receipt under LEGION_HOST_RECORDS_PROOF_DIR");
  const offsets = Array.from({ length: minutes }, (_, minute) => workload.events.flatMap((event: Json) => Array<number>(rate).fill(minute * 60_000 + event.offsetMs))).flat() as number[];
  for (let offset = 0; offset < minutes * 60_000; offset += 30_000) offsets.push(...Array<number>(16).fill(offset));
  offsets.sort((left, right) => left - right);

  const stopWatch = relay.watchTurns(host.id);
  const started = Date.now();
  const sent: { eventId: string; delivery: Json }[] = [];
  try {
    await Promise.all(offsets.map(async (offset) => {
      await Bun.sleep(Math.max(0, started + offset - Date.now()));
      const eventId = randomUUID(), words = piTag("receipt");
      const floor = relay.deliveries.length;
      await relay.publish(host.id, words, { event_id: eventId });
      const delivery = await until("the receipt workload's frame", () => relay.deliveries.slice(floor).find((row) => row.session === host.id && row.data.includes(eventId)), 600_000);
      sent.push({ eventId, delivery });
      await until("the receipt workload's settlement", () => {
        assert(!relay.answers(delivery).some((answer) => answer.data === "nak"), "The host gave a message back during the workload");
        return relay.answers(delivery).find((answer) => answer.data === "done");
      }, 600_000);
    }));
    await Bun.sleep(Math.max(0, started + minutes * 60_000 - Date.now()));
  } finally { stopWatch(); }

  const receipts = new Map<string, number>();
  for (const event of jsonl(await host.file("events"))) {
    if (event.operation === "after-append" && event.identity?.eventId) receipts.set(event.identity.eventId, event.at);
  }
  const turns = relay.turns.filter((row) => row.session === host.id && row.frame.kind === "turn");
  const samples = sent.map(({ eventId, delivery }) => {
    const receiptAt = receipts.get(eventId);
    assert(receiptAt !== undefined, `The host wrote no durable receipt event for ${eventId}`);
    const storedAt = Date.parse([delivery.headers["Envoy-Stored-At"]].flat()[0]);
    assert(Number.isFinite(storedAt));
    return { eventId, sequence: Number([delivery.headers["Envoy-Stream-Seq"]].flat()[0]), storedAt, hostAt: delivery.at as number, receiptAt,
      busy: turns.filter((row) => row.at <= storedAt).at(-1)?.frame.running === true, waited: false };
  }).sort((left, right) => left.sequence - right.sequence);
  let earlier = 0;
  for (const sample of samples) { sample.waited = earlier > sample.storedAt; earlier = Math.max(earlier, sample.receiptAt); }
  writeFileSync(join(dir, "receipt-samples.jsonl"), asJsonl(samples));
  const counted = samples.filter((sample) => !sample.busy && !sample.waited).map((sample) => sample.receiptAt - sample.storedAt).sort((left, right) => left - right);
  assert(counted.length > 0, "Every message was stored while the agent was busy or an earlier one waited");
  const p99 = counted[Math.ceil(counted.length * 0.99) - 1]!;
  scenarios.note(host, "receipt-summary", { source: workload.source, rate, storage: host.storage, durationMs: Date.now() - started, total: samples.length, counted: counted.length,
    busy: samples.filter((sample) => sample.busy).length, waited: samples.filter((sample) => !sample.busy && sample.waited).length, p99StorageToReceiptMs: p99, limitMs,
    storageToHostMs: samples.map((sample) => sample.hostAt - sample.storedAt), hostToReceiptMs: samples.map((sample) => sample.receiptAt - sample.hostAt) });
  assert(p99 <= limitMs, `The p99 from storage to durable receipt is ${p99} ms, over ${limitMs} ms`);
}
export const receiptTime1x = (scenarios: PiScenarios, dir: string): Promise<void> => receiptTime(scenarios, dir, 1);
export const receiptTime10x = (scenarios: PiScenarios, dir: string): Promise<void> => receiptTime(scenarios, dir, 10);

/** Two messages expire while the session's connection is down, one in each of two cuts, and each loss is told once. */
export async function reconnectLosses(scenarios: PiScenarios, dir: string): Promise<void> {
  const binary = scenarios.rig.listenerBinary;
  if (!binary || !readFileSync(binary).includes("Envoy-Gap-Stream-Id")) throw new Refusal("The tested listener has no keyed expiry gap (Envoy-Gap-Stream-Id); join the expiry branch first");
  const { relay } = scenarios;
  const host = scenarios.pi(dir);
  await host.start();
  const baseline = piTag("reconnect-baseline");
  const delivery = await scenarios.send(host, baseline);
  await scenarios.shown(host, baseline); await relay.done(delivery);
  for (const loss of [1, 2]) {
    await host.nats(false);
    const words = piTag(`reconnect-loss-${loss}`);
    const { ack } = await relay.publish(host.id, words);
    await relay.expireStreamThrough("ENVOY_NOTIFICATIONS", ack.seq);
    await host.nats(true);
    await until(`loss ${loss} to be told`, async () => (await scenarios.records(host, "gap")).length === loss ? true : undefined, 180_000);
    await scenarios.gapsShown(host, loss);
    assert.equal((await scenarios.rows(host, words)).length, 0);
    await scenarios.restart(host);
    await Bun.sleep(5_000);
    await scenarios.gapsShown(host, loss);
  }
}
