import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { existsSync, readdirSync, readFileSync, rmSync } from "node:fs";
import { join } from "node:path";
import { follow, handed, handled, interests, repeated, tag } from "./host-records-claude-handled";
import type { Host } from "./host-records-host";
import {
  hostRecords,
  type Json,
  jsonl,
  matching,
  Refusal,
  record,
  until,
} from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";
import { unseenPost } from "./host-records-unseen-post";

const SESSION_FILE = /^([0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})\.jsonl$/;
const CLEAR_MS = 3_000;
export const PLUGIN_DIR_DATA = "plugins/data/claude-envoy-inline";

function sessionsUnder(root: string): string[] {
  const projects = join(root, "config", "projects");
  return readdirSync(projects, { withFileTypes: true })
    .filter((entry) => entry.isDirectory())
    .flatMap(({ name }) => readdirSync(join(projects, name)))
    .flatMap((file) => SESSION_FILE.exec(file)?.[1] ?? []);
}

async function rows(host: Host, words: string): Promise<number> {
  return matching(await host.stored("transcript"), host.id, words).length;
}

export async function sessionAfterClear(scenarios: Scenarios, host: Host): Promise<Host> {
  const known = new Set(sessionsUnder(host.root));
  await host.prompt("/clear");
  await Bun.sleep(CLEAR_MS);
  await host.prompt(tag("typed-after-the-clear"));
  const nextId = await until("a session of its own after /clear", () =>
    sessionsUnder(host.root).find((session) => !known.has(session))
  );
  await until("the listener to register the session after /clear", async () =>
    (await fetch(`${scenarios.rig.listener}/v1/registry/${nextId}`)).ok ? true : undefined
  );
  const next = scenarios.host(join(host.dir, "after-clear"), true, nextId, undefined, host.root);
  next.pluginData = host.pluginData;
  return next;
}

export async function clearedSession(scenarios: Scenarios, host: Host): Promise<void> {
  const { relay } = scenarios;
  const topic = `notifications.team.host-records-clear-${randomUUID()}`;
  const take = async (
    to: Host,
    name: string,
    event: Json = {},
    words = tag(name)
  ): Promise<{ words: string; delivery: Json }> => {
    const floor = relay.deliveries.length;
    await relay.publish(to.id, words, event);
    const delivery = await relay.delivery(to.id, words, floor);
    await scenarios.shown(to, words);
    await scenarios.committed(to, delivery);
    await relay.done(delivery);
    return { words, delivery };
  };
  await follow(scenarios, host, topic);
  const old = await take(host, "before-the-clear");
  const id = randomUUID();
  const event = { event_id: id, source_event_id: id, dedupe_key: `host-records-${id}` };
  const first = await take(host, "one-event-to-two-sessions", event);
  const kept = await host.stored("records");

  const next = await sessionAfterClear(scenarios, host);
  const own = await take(next, "mail-of-the-session-after-clear");
  const second = await take(next, "one-event-to-two-sessions", event, first.words);
  assert(
    !(await interests(scenarios, next)).includes(topic),
    "The session after /clear follows the topic of the session before it"
  );
  const owed = tag("owed-to-the-session-before");
  await relay.publish(host.id, owed, {}, topic);
  const later = await take(next, "later-mail-after-clear");
  assert.equal(
    await rows(next, owed),
    0,
    "The session after /clear got the topic of the session before it"
  );
  const left = await host.stored("records");
  assert(left.startsWith(kept), "The record of the session before /clear was rewritten");
  assert.deepEqual(
    jsonl(left.slice(kept.length)).filter(({ kind }) => kind !== "relay-position"),
    [],
    "The session after /clear wrote into the record of the session before it"
  );
  record(join(host.dir, "sessions.jsonl"), {
    at: Date.now(),
    before: host.id,
    next: next.id,
    topic,
  });
  await host.capture("after-clear");

  await host.kill();
  await next.start(true);
  for (const sent of [own, second, later]) {
    await repeated(scenarios, next, sent);
    await handed(scenarios, next, sent.delivery.data, sent.words, 1);
  }
  assert(!(await interests(scenarios, next)).includes(topic));
  await next.capture("after-clear-restarted");
  await next.kill();

  await host.start(true);
  await scenarios.shown(host, owed);
  for (const sent of [old, first]) {
    await repeated(scenarios, host, sent);
    await handed(scenarios, host, sent.delivery.data, sent.words, 1);
  }
  assert.equal(await rows(host, own.words), 0);
  assert(
    (await interests(scenarios, host)).includes(topic),
    "The session before /clear lost its own follow"
  );
  await host.capture("before-clear-resumed");
}

export async function upgradedWithoutRecord(scenarios: Scenarios, host: Host): Promise<void> {
  await unseenPost({
    relay: scenarios.relay,
    session: host.id,
    follow: (topic) => follow(scenarios, host, topic),
    shown: (words) => scenarios.shown(host, words),
    leave: async () => {
      await host.capture("base-release");
      await host.kill();
      const replay = join(
        host.root,
        "config",
        host.pluginData,
        `replay-${encodeURIComponent(host.id)}.json`
      );
      if (!existsSync(replay)) throw new Refusal(`The base release wrote no ${replay}`);
      rmSync(replay);
    },
    upgrade: () => host.start(true),
  });
  await host.capture("upgraded-without-record");
}
