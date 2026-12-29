import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { jetstreamManager } from "@nats-io/jetstream";
import { Kvm } from "@nats-io/kv";
import { follow } from "./host-records-claude-handled";
import type { CodexScenarios } from "./host-records-codex-scenarios";
import { piEntries } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import type { Relay } from "./host-records-relay-wire";
import {
  type Json,
  matching,
  present,
  Refusal,
  record,
  rowText,
  until,
} from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

const STREAM = "ENVOY_NOTIFICATIONS";
const QUIET_MS = 15_000;
const WAIT_MS = 120_000;
const NOTICES = ["stream recreated", "messages may be missing"];

/** What the listener sends of the new stream, and how often the conversation then shows each message. */
const EXPECTED = {
  base: {
    sent: ["missedDirect"],
    shown: { seenPost: 1, seenDirect: 1, missedPost: 0, missedDirect: 1 },
  },
  candidate: {
    sent: ["seenPost", "missedPost", "missedDirect"],
    shown: { seenPost: 1, seenDirect: 1, missedPost: 1, missedDirect: 1 },
  },
};

interface SavedPlace {
  /** All that the released plugin saved of the session, in which it names each message that it showed. */
  readonly text: string;
  readonly consumer?: Json;
}
interface EarlyReturnOptions {
  readonly relay: Relay;
  readonly dir: string;
  readonly session: string;
  readonly stack: (operation: string) => Promise<void>;
  readonly follow: (topic: string) => Promise<void>;
  /** The text of each row of the conversation that holds the words. */
  readonly shown: (words: string) => Promise<string[]>;
  readonly saved: () => Promise<SavedPlace>;
  readonly leave: () => Promise<void>;
  readonly comeBack: () => Promise<void>;
}

function listenerUnderTest(): keyof typeof EXPECTED {
  const name = process.env.HOST_RECORDS_EARLY_RETURN_LISTENER;
  if (name === "base" || name === "candidate") return name;
  throw new Refusal(
    "upgrade/early-return needs HOST_RECORDS_EARLY_RETURN_LISTENER, base or candidate, which says what the stack's listener is"
  );
}

const header = (delivery: Json, name: string): string => [delivery.headers[name]].flat()[0];
const marker = (name: string): string => `HOST-RECORDS-${name}-${randomUUID()}`;

function savedIn(file: string): SavedPlace {
  const text = present(file);
  return { text, consumer: text === "" ? undefined : JSON.parse(text).consumer };
}

/** A session of the released plugin comes back to a new stream before the listener has marked it as stopped. */
async function earlyReturn(options: EarlyReturnOptions): Promise<void> {
  const { relay, dir, session, stack, shown, saved } = options;
  const listener = listenerUnderTest();
  const { streams, consumers } = await jetstreamManager(relay.connection);
  const interests = await new Kvm(relay.connection).open("envoy_interests");
  const note = (step: string, facts: Json): void =>
    record(join(dir, "early-return.jsonl"), { at: Date.now(), step, ...facts });
  const row = async (): Promise<Json> => {
    const entry = await interests.get(session);
    assert(entry?.operation === "PUT", "The listener stores no row of the session");
    return entry.json<Json>();
  };
  const ownConsumers = async (): Promise<Json[]> => {
    const found: Json[] = [];
    for await (const { name, created, config } of consumers.list(STREAM)) {
      const subjects = config.filter_subjects ?? [config.filter_subject];
      if (config.ack_policy !== "none" && subjects.includes(`notifications.agent.${session}`))
        found.push({ name, created, start: config.opt_start_seq, subjects });
    }
    return found;
  };
  const take = async (name: string, to?: string) => {
    const words = marker(name);
    const floor = relay.deliveries.length;
    const { envelope } = await relay.publish(session, words, {}, to);
    const delivery = await relay.delivery(session, words, floor);
    await until(
      `the session to show ${words}`,
      async () => ((await shown(words)).length > 0 ? true : undefined),
      WAIT_MS
    );
    await relay.done(delivery);
    return { words, envelope, delivery };
  };
  note("listener", { listener, binaries: present(join(relay.rig.work, "binaries.sha256")) });

  const topic = `notifications.team.host-records-early-${randomUUID()}`;
  await options.follow(topic);
  const seenPost = await take("seen-post", topic);
  const seenDirect = await take("seen-direct");
  await until(
    "the released plugin to save its place and both messages",
    async () => {
      const { text, consumer } = await saved();
      const isSaved = [seenPost, seenDirect].every(({ envelope }) =>
        text.includes(envelope.event_id)
      );
      return isSaved && consumer?.resume !== undefined ? true : undefined;
    },
    60_000
  );
  await options.leave();
  const leftAt = Date.now();
  const { consumer: place } = await saved();
  const oldStream = header(seenDirect.delivery, "Envoy-Stream-Id");
  assert.equal(place?.resume.stream_id, oldStream, "The saved place is not one of the old stream");
  note("left", { place, row: await row(), consumers: await ownConsumers() });

  await stack("listener-stop");
  const { config: oldConfig } = await streams.info(STREAM);
  await streams.delete(STREAM);
  await stack("listener-start");
  const { config, created } = await until(
    "the listener to make the stream again",
    () =>
      streams.info(STREAM).catch((error: unknown) => {
        if (String(error).includes("stream not found")) return undefined;
        throw error;
      }),
    60_000
  );
  const floor = relay.deliveries.length;
  const words = {
    seenPost: seenPost.words,
    seenDirect: seenDirect.words,
    missedPost: marker("missed-post"),
    missedDirect: marker("missed-direct"),
  };
  const stored = [
    await relay.publish(session, words.seenPost, seenPost.envelope, topic),
    await relay.publish(session, words.missedPost, {}, topic),
    await relay.publish(session, words.missedDirect),
  ].map(({ ack }) => ack.seq);

  const kept = await row();
  const standing = await ownConsumers();
  const resumeRecord = await streams
    .getMessage(STREAM, { last_by_subj: `notifications.envoy.resume.${session}` })
    .catch((error: unknown) => {
      if (String(error).includes("no message found")) return undefined;
      throw error;
    });
  note("before the return", {
    oldStream: oldConfig.metadata,
    newStream: { created, metadata: config.metadata },
    stored,
    place: (await saved()).consumer,
    row: kept,
    consumers: standing,
    resumeRecord: resumeRecord?.string(),
  });
  assert(
    !Object.values(config.metadata ?? {}).includes(oldStream),
    "The new stream has the identity of the old one, so the saved place still counts"
  );
  assert(
    kept.topics?.includes(topic) && kept.stopped !== true,
    "The listener does not hold the session as one that follows its topic and has not stopped"
  );
  assert.deepEqual(standing, [], "The session had a consumer before it came back");
  assert(!resumeRecord, "The new stream holds a resume record of the session");

  await options.comeBack();
  const awayMs = Date.now() - leftAt;
  const { headers } = await relay.settled(session, words.missedDirect, floor, WAIT_MS);
  await Bun.sleep(QUIET_MS);

  const nameOf = (data: string): string | undefined =>
    Object.entries(words).find(([, each]) => data.includes(each))?.[0];
  const copies = relay.deliveries
    .slice(floor)
    .filter((copy) => copy.session === session)
    .map((copy) => ({
      message: nameOf(copy.data),
      sequence: Number(header(copy, "Envoy-Stream-Seq")),
      subject: header(copy, "Envoy-Subject"),
      gap: header(copy, "Envoy-Gap"),
      answers: relay.answers(copy).map(({ data }) => data),
    }));
  const seen: Record<string, number> = {};
  for (const [name, each] of Object.entries(words)) seen[name] = (await shown(each)).length;
  const notices: Record<string, string[]> = {};
  for (const each of NOTICES) notices[each] = await shown(each);
  note("after the return", {
    awayMs,
    copies,
    shown: seen,
    notices,
    place: (await saved()).consumer,
    row: await row(),
    consumers: await ownConsumers(),
  });
  assert.notEqual(
    header({ headers }, "Envoy-Stream-Id"),
    oldStream,
    "The message of the new stream came with the old stream's identity"
  );
  const sent = new Set(copies.flatMap(({ message }) => (message === undefined ? [] : [message])));
  assert.deepEqual(
    { sent: [...sent], shown: seen },
    EXPECTED[listener],
    `The session did not come back as the ${listener} listener should bring it back`
  );
}

export async function piEarlyReturn(scenarios: PiScenarios, dir: string): Promise<void> {
  const { basePlugin } = scenarios.rig;
  if (!basePlugin)
    throw new Refusal(
      "upgrade/early-return needs --base <40-hex commit>, whose pi-envoy host-records-pi-install.sh packs"
    );
  const host = scenarios.pi(dir);
  await host.start(false, basePlugin);
  await earlyReturn({
    relay: scenarios.relay,
    dir: host.dir,
    session: host.id,
    stack: scenarios.stackCommand,
    follow: (topic) => scenarios.follow(host, topic),
    shown: async (words) => (await scenarios.rows(host, words)).map(rowText),
    saved: async () => {
      const text = await host.journal();
      const state = piEntries(text).findLast(
        ({ type, customType, data }) =>
          type === "custom" &&
          customType === "envoy-consumer-state" &&
          data?.session_id === host.id &&
          data.resume !== undefined
      );
      return { text, consumer: state?.data };
    },
    leave: async () => {
      await host.capture("before-the-return");
      await host.kill();
    },
    comeBack: async () => {
      await host.start(true, basePlugin);
    },
  });
  await host.capture("returned-early");
}

export async function claudeEarlyReturn(scenarios: Scenarios, dir: string): Promise<void> {
  const { basePlugin } = scenarios.rig;
  if (!basePlugin)
    throw new Refusal(
      "upgrade/early-return needs --base <40-hex commit> packed by host-records-stack.sh"
    );
  const host = scenarios.host(dir);
  await host.start(false, basePlugin);
  const file = join(
    host.root,
    "config",
    host.pluginData,
    `replay-${encodeURIComponent(host.id)}.json`
  );
  await earlyReturn({
    relay: scenarios.relay,
    dir: host.dir,
    session: host.id,
    stack: scenarios.stackCommand,
    follow: (topic) => follow(scenarios, host, topic),
    shown: async (words) => matching(await host.stored("transcript"), host.id, words).map(rowText),
    saved: async () => savedIn(file),
    leave: async () => {
      await host.capture("before-the-return");
      await host.kill();
    },
    comeBack: async () => {
      await host.start(true, basePlugin);
    },
  });
  await host.capture("returned-early");
}

export async function codexEarlyReturn(scenarios: CodexScenarios, dir: string): Promise<void> {
  const { base } = scenarios.install;
  if (base === undefined) throw new Refusal("upgrade/early-return needs --base <40-hex commit>");
  const host = scenarios.host(join(dir, "returned"));
  await host.start(base);
  const file = join(host.stateDir, `replay-${encodeURIComponent(host.id)}.json`);
  await earlyReturn({
    relay: scenarios.relay,
    dir: host.dir,
    session: host.id,
    stack: scenarios.context.stackCommand,
    follow: (topic) => host.follow(topic),
    shown: async (words) => host.shown(words).map(({ text }) => text),
    saved: async () => savedIn(file),
    leave: async () => {
      await host.idle();
      await host.capture("before-the-return");
      await host.kill();
    },
    comeBack: async () => {
      await host.resume();
      await host.idle();
    },
  });
  await host.capture("returned-early");
}
