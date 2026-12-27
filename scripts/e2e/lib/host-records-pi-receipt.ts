import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { Refusal } from "./host-records-options";
import { piTag } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { measureReceipts, readReceiptWorkload, RECEIPT_LIMIT_MS } from "./host-records-receipt-workload";
import { until } from "./host-records-runtime";

async function receiptTime(scenarios: PiScenarios, dir: string, rate: 1 | 10): Promise<void> {
  const workload = readReceiptWorkload();
  const host = scenarios.pi(dir);
  await host.start();
  if (!(await host.state()).proofControls.includes("after-append")) throw new Refusal("The packed pi-envoy reports no after-append receipt under LEGION_HOST_RECORDS_PROOF_DIR");
  const p99 = await measureReceipts(scenarios, host, workload, { rate }, (topic) => scenarios.follow(host, topic));
  assert(p99 <= RECEIPT_LIMIT_MS, `The p99 from storage to durable receipt is ${p99} ms, over ${RECEIPT_LIMIT_MS} ms`);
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
