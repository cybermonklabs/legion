import assert from "node:assert/strict";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { tag } from "./host-records-claude-handled";
import type { Rig } from "./host-records-host";
import { command, type Json, matching, Refusal, record } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

const BUILD_MS = 600_000;
const QUIET_MS = 5_000;

/** Builds the `legion` of the base release, whose source host-records-stack.sh has unpacked. */
export async function baseLegion({ work }: Rig): Promise<string> {
  const legion = join(work, "bin", "legion-base");
  await command(
    [
      "go",
      "-C",
      join(work, "base-source", "packages", "daemon"),
      "build",
      "-o",
      legion,
      "./cmd/legion",
    ],
    undefined,
    process.env,
    BUILD_MS
  );
  return legion;
}

/** This build's plugin behind the base release's bridge, which cannot confirm a message. */
export async function olderBridge(scenarios: Scenarios, dir: string): Promise<void> {
  const { relay, rig } = scenarios;
  const inbox = readFileSync(
    join(rig.work, "base-source", "packages", "daemon", "internal", "claudebridge", "inbox.go"),
    "utf8"
  );
  if (inbox.includes("InboxCapabilities"))
    throw new Refusal("upgrade/older-bridge needs a base release whose bridge confirms no message");
  const host = scenarios.host(dir, false);
  host.legion = await baseLegion(rig);
  await host.start();
  const rows = async (words: string): Promise<number> =>
    matching(await host.stored("transcript"), host.id, words).length;
  const shownOnce = async (
    name: string,
    send: (words: string) => Promise<unknown>
  ): Promise<void> => {
    const words = tag(name);
    const floor = relay.deliveries.length;
    await send(words);
    const delivery: Json = await relay.delivery(host.id, words, floor);
    await scenarios.shown(host, words);
    await relay.done(delivery);
    await Bun.sleep(QUIET_MS);
    assert.equal(await rows(words), 1, `${name} did not show once beside an older bridge`);
  };
  await shownOnce("agent-message", (words) =>
    relay.agent(host.id, words, `host-records-${crypto.randomUUID()}`)
  );
  await shownOnce("person-message", (words) => relay.person(host.id, words, "steer"));
  const hasRecords = existsSync(host.recordsFile());
  record(join(dir, "older-bridge.jsonl"), { at: Date.now(), hasRecords });
  assert(!hasRecords, "The session keeps records that the older bridge cannot confirm");
  await host.capture("beside-an-older-bridge");
}
