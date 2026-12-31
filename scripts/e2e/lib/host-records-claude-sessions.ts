import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { existsSync, readdirSync, readFileSync, rmSync, statSync } from "node:fs";
import { join } from "node:path";
import { follow, handed, handled, interests, repeated, tag } from "./host-records-claude-handled";
import { DatabaseGate } from "./host-records-database-gate";
import type { Host } from "./host-records-host";
import {
  driverAddress,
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
/** Where Claude Code keeps the data of a plugin that `--plugin-dir` loads, which a session after `/clear` shares. */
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

/** Types `/clear` into the running terminal, and gives the session that Claude Code starts after it. */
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

/** A person's `/clear` in the running terminal: one process, and a session of its own after it. */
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

/** In a pod: the old pod goes on with a message after its replacement read the transcript, and before it reads the records. */
export async function savedBetweenReads(scenarios: Scenarios, host: Host): Promise<void> {
  const { relay } = scenarios;
  const address = driverAddress(host.placement);
  const before = await handled(scenarios, host, "before-the-replacement");
  const typed = tag("only-in-the-transcript");
  await host.prompt(typed);
  await scenarios.shown(host, typed);

  const words = tag("saved-between-the-reads");
  const eventId = randomUUID();
  const from = jsonl(await host.file("events")).length;
  await host.control("findRow", "hold", eventId);
  await relay.publish(host.id, words, { event_id: eventId });
  const delivery = await relay.delivery(host.id, words);
  await scenarios.boundary(host, "findRow", from, eventId);
  assert.equal(await rows(host, words), 0, "The old pod saved the message before its replacement");

  const gate = await DatabaseGate.open(
    new URL(readFileSync(scenarios.rig.databaseFile, "utf8").trim()),
    address
  );
  try {
    const next = scenarios.host(join(host.dir, "replacement"), false, host.id, host.run);
    next.generation = host.generation;
    next.sessionDatabase = { host: address, port: gate.port };
    gate.holdAfterReading(typed);
    const starting = next.start(true);
    await Promise.race([
      until("the replacement to stand between its two reads", () => gate.heldAt, 420_000),
      starting.then(() => {
        throw new Error("The replacement started without a stop between its two reads");
      }),
    ]);
    await host.clearControl();
    const oldKeeper = await until("the old pod's save to be kept or refused", async () => {
      const { kind } = await host.socket("keeper", {
        operation: "capability",
        sessionId: host.id,
        requestId: randomUUID(),
      });
      return kind === "stale-owner" || relay.answered(host.id, words)
        ? (kind as string)
        : undefined;
    });
    const saved = await rows(host, words);
    const floor = relay.deliveries.length;
    gate.release();
    record(join(host.dir, "between-the-reads.jsonl"), {
      heldAt: gate.heldAt,
      releasedAt: Date.now(),
      oldKeeper,
      oldAnswered: relay.answered(host.id, words) !== undefined,
      savedRows: saved,
    });
    await starting;

    await scenarios.shown(next, words);
    assert.equal(
      matching(await next.file("transcript"), next.id, words).length,
      1,
      "The replacement's own conversation lacks a message that the old pod saved between its reads"
    );
    await scenarios.committed(next, delivery);
    await relay.settled(host.id, words, floor);
    assert(
      hostRecords(await next.stored("records")).some(({ id }) => id === before.completion.id),
      "The replacement lost a record that the old pod had saved"
    );
    await scenarios.oldSavesRefused(host, next);
    for (const sent of [before, { words, delivery }]) {
      await repeated(scenarios, next, sent);
      await handed(scenarios, next, sent.delivery.data, sent.words, 1);
    }
    const after = await handled(scenarios, next, "after-the-replacement");
    assert.equal(
      matching(await host.file("transcript"), host.id, after.words).length,
      0,
      "The old pod's host still takes mail"
    );
    await next.capture("replacement-complete");
    await next.kill();
  } finally {
    gate.close();
  }
}

/** The upgrade of a session whose older record file is gone, with a post that it was never shown. */
export async function upgradedWithoutRecord(scenarios: Scenarios, host: Host): Promise<void> {
  await unseenPost({
    relay: scenarios.relay,
    session: host.id,
    follow: (topic) => follow(scenarios, host, topic),
    shown: (words) => scenarios.shown(host, words),
    leave: async () => {
      await host.capture("base-release");
      await host.kill();
      if (host.placement === "pod") {
        assert.equal(
          (await host.stored("records")).trim(),
          "",
          "The base image saved a record of this build"
        );
        return;
      }
      const replay = join(
        host.root,
        "config",
        host.pluginData,
        `replay-${encodeURIComponent(host.id)}.json`
      );
      if (!existsSync(replay)) throw new Refusal(`The base release wrote no ${replay}`);
      rmSync(replay);
    },
    upgrade: async () => {
      host.image = undefined;
      await host.start(true);
    },
  });
  await host.capture("upgraded-without-record");
}

/** How long a session stays idle after its first turns, before the person types `/clear`. */
const IDLE_BEFORE_CLEAR_MS = [0, 1_500, 5_000, 15_000] as const;
const REACHED_WITHIN_MS = 30_000;
const LOOKS_FOR_MS = 400_000;

function filesUnder(root: string, wanted: RegExp): string[] {
  return (readdirSync(root, { recursive: true, withFileTypes: true }) as Json[])
    .filter((entry) => entry.isFile() && wanted.test(join(entry.parentPath, entry.name)))
    .map((entry) => join(entry.parentPath, entry.name));
}

/** A person types `/clear` soon after a session started. The session after it can be reached at once, as after a later `/clear`. */
export async function clearedSoon(scenarios: Scenarios, dir: string): Promise<void> {
  const all: Json[] = [];
  for (const idleMs of IDLE_BEFORE_CLEAR_MS) {
    const host = scenarios.host(join(dir, `idle-${idleMs}`), true);
    const startedAt = Date.now();
    await host.start();
    await handled(scenarios, host, "before-the-clear");
    await Bun.sleep(idleMs);
    const known = new Set(sessionsUnder(host.root));
    const clearedAt = Date.now();
    await host.prompt("/clear");
    await Bun.sleep(CLEAR_MS);
    await host.prompt(tag("typed-after-the-clear"));
    const nextId = await until("a session of its own after /clear", () =>
      sessionsUnder(host.root).find((session) => !known.has(session))
    );
    const isReached = async (id: string): Promise<boolean> =>
      (await fetch(`${scenarios.rig.listener}/v1/registry/${id}`)).ok;
    const notes = (): Json[] =>
      filesUnder(host.root, /\/sessions\/\d+\/session-id$/).map((file) => ({
        file: file.slice(host.root.length),
        id: readFileSync(file, "utf8").trim(),
        changedMs: statSync(file).mtimeMs - clearedAt,
      }));
    let reachedMs: number | null = null;
    let atThirty: Json | undefined;
    for (const end = clearedAt + LOOKS_FOR_MS; Date.now() < end; await Bun.sleep(100)) {
      if (await isReached(nextId)) {
        reachedMs = Date.now() - clearedAt;
        break;
      }
      if (atThirty === undefined && Date.now() - clearedAt > REACHED_WITHIN_MS)
        atThirty = { notes: notes(), isTheOldOneReached: await isReached(host.id) };
    }
    const seen = {
      idleMs,
      session: host.id,
      nextId,
      clearedAfterTheStartMs: clearedAt - startedAt,
      reachedMs,
      atThirty: atThirty ?? null,
      notes: notes(),
      isTheOldOneReached: await isReached(host.id),
      log: filesUnder(host.root, /mcp-logs/).flatMap((file) =>
        readFileSync(file, "utf8")
          .split("\n")
          .filter((line) => /envoy/.test(line))
          .slice(-25)
      ),
    };
    all.push(seen);
    record(join(dir, "cleared-soon.jsonl"), { at: Date.now(), ...seen });
    await host.capture("after-the-clear");
    await host.kill();
  }
  assert(
    all.every(({ reachedMs }) => reachedMs !== null && reachedMs <= REACHED_WITHIN_MS),
    `A session after /clear could not be reached for a long time: ${JSON.stringify(all.map(({ idleMs, reachedMs }) => ({ idleMs, reachedMs })))}`
  );
}
