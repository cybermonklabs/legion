import assert from "node:assert/strict";
import { join } from "node:path";
import { jetstreamManager } from "@nats-io/jetstream";
import type { PiHost } from "./host-records-pi-host";
import { piTag } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { Refusal, record, until } from "./host-records-runtime";

const NOTICES = ["stream recreated", "messages may be missing"];
const SETTLE_MS = 10_000;
const LOST = 3;

const ways = {
  /** The stream is another one when the session comes back. */
  async recreated({ relay }: PiScenarios, _host: PiHost, stream: string): Promise<void> {
    const { streams } = await jetstreamManager(relay.connection);
    const { config } = await streams.info(stream);
    await streams.delete(stream);
    await streams.add(config);
  },
  /** The stream has lost messages for the session, and those before them. */
  async purged({ relay }: PiScenarios, host: PiHost, stream: string): Promise<void> {
    for (let count = 1; count <= LOST; count += 1)
      await relay.publish(host.id, piTag(`lost-${count}`));
    const { streams } = await jetstreamManager(relay.connection);
    await streams.purge(stream);
  },
};

/** How often a session is told that mail is missing: when it comes back, and after one more restart. */
async function toldOf(
  scenarios: PiScenarios,
  dir: string,
  build: "base" | "head",
  way: keyof typeof ways
): Promise<readonly [number, number]> {
  const { relay, rig } = scenarios;
  const plugin = build === "base" ? rig.basePlugin : rig.plugin;
  const host = scenarios.pi(join(dir, `${build}-${way}`));
  const notices = async (): Promise<number> => {
    const rows = await Promise.all(NOTICES.map((words) => scenarios.rows(host, words)));
    return rows.flat().length;
  };
  const handle = async (label: string): Promise<void> => {
    await scenarios.take(host, piTag(label));
  };
  await host.start(false, plugin);
  await handle("before-the-loss");
  assert.equal(await notices(), 0, "The session was told of missing mail before any was lost");
  await host.kill();
  const { ack } = await relay.publish(`${host.id}-nobody`, piTag("names-the-stream"));
  await ways[way](scenarios, host, ack.stream);
  await host.start(true, plugin);
  await until(
    `the notice of missing mail (${build}, ${way})`,
    async () => ((await notices()) > 0 ? true : undefined),
    120_000
  );
  await Bun.sleep(SETTLE_MS);
  const onReturn = await notices();
  await handle("after-the-loss");
  await host.kill();
  await host.start(true, plugin);
  await handle("after-one-more-restart");
  await Bun.sleep(SETTLE_MS);
  const later = await notices();
  record(join(dir, "told-on-return.jsonl"), { at: Date.now(), build, way, onReturn, later });
  await host.capture("told");
  await host.kill();
  return [onReturn, later];
}

/** Mail for a stopped session is lost, and the listener of the head tells the session when it comes back. */
export async function toldOnReturn(scenarios: PiScenarios, dir: string): Promise<void> {
  if (!scenarios.rig.basePlugin)
    throw new Refusal("gap/told-on-return needs --base <40-hex commit>, whose plugin it compares");
  for (const way of Object.keys(ways) as (keyof typeof ways)[]) {
    const base = await toldOf(scenarios, dir, "base", way);
    const head = await toldOf(scenarios, dir, "head", way);
    assert.deepEqual(
      head,
      [1, 1],
      `The session was not told once of missing mail (${way}); the base release told it ${base.join(", then ")} times`
    );
  }
}
