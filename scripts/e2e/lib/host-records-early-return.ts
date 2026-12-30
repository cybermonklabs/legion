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
  const returned = await relay.settled(session, words.missedDirect, floor, WAIT_MS);
  const headers = returned.headers;
  const expectedMessages = EXPECTED[listener].sent;
  for (const name of expectedMessages) {
    const copy = await relay.delivery(session, words[name as keyof typeof words], floor);
    await relay.done(copy);
  }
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
  assert(header({ headers }, "Envoy-Stream-Id").length > 0, "The new stream's delivery has no identity");
  for (const name of expectedMessages) {
    const matching = copies.filter(({ message }) => message === name);
    assert.equal(matching.length, 1, `The returning session got ${matching.length} copies of ${name}`);
    assert.deepEqual(matching[0]!.answers, ["received", "done"], `The returning session did not finish ${name} once`);
  }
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

/** Longer than the 2 s before its follow of a topic from which a released plugin still shows a post. */
const PAST_THE_FOLLOW_MS = 5_000;
const CONSUMER_STATE = "envoy-consumer-state";

interface Outcome {
  readonly sent: readonly string[];
  readonly shown: Readonly<Record<string, number>>;
}
interface Loss {
  readonly label: string;
  readonly directAfterRegistration?: boolean;
  /** Whether the session has shown a message to itself, from which the base listener starts again. */
  readonly hasDirect: boolean;
  /** Whether what the plugin saved stays, without its place on the stream. */
  readonly keepsRecord: boolean;
  readonly lose: () => Promise<void>;
  readonly expected: Readonly<Record<keyof typeof EXPECTED, Outcome>>;
}
interface ReleasedSession extends EarlyReturnOptions {
  /** Takes the place on the stream, and nothing else, out of what the stopped plugin saved. */
  readonly dropPlace: () => Promise<void>;
  readonly end: () => Promise<void>;
}
interface FileSession extends ReleasedSession {
  /** The plugin's own record of what it showed, its follows and its place. */
  readonly file: string;
}

const ALL_ONCE = { seenPost: 1, seenDirect: 1, missedPost: 1, missedDirect: 1 };
const FROM_THE_DIRECT = ["seenDirect", "missedPost", "missedDirect"];
const FROM_THE_FIRST = ["seenPost", ...FROM_THE_DIRECT];
const PLACE_LOST_POSTS_ONLY = {
  base: { sent: ["missedDirect"], shown: { seenPost: 1, missedPost: 0, missedDirect: 1 } },
  candidate: {
    sent: ["seenPost", "missedPost", "missedDirect"],
    shown: { seenPost: 1, missedPost: 1, missedDirect: 1 },
  },
};
const PLACE_LOST_AFTER_A_DIRECT = {
  base: { sent: FROM_THE_DIRECT, shown: ALL_ONCE },
  candidate: { sent: FROM_THE_FIRST, shown: ALL_ONCE },
};
/** Without its record the plugin follows the topic from its return on, and has shown nothing. The candidate may show no more than the base. */
const SHOWN_WITHOUT_A_RECORD = { seenPost: 1, seenDirect: 2, missedPost: 0, missedDirect: 1 };
const RECORD_LOST = {
  base: { sent: FROM_THE_DIRECT, shown: SHOWN_WITHOUT_A_RECORD },
  candidate: { sent: FROM_THE_FIRST, shown: SHOWN_WITHOUT_A_RECORD },
};

async function consumersOf(relay: Relay, session: string): Promise<Json[]> {
  const { consumers } = await jetstreamManager(relay.connection);
  const found: Json[] = [];
  for await (const { name, created, config } of consumers.list(STREAM)) {
    const subjects = config.filter_subjects ?? [config.filter_subject];
    if (config.ack_policy !== "none" && subjects.includes(`notifications.agent.${session}`))
      found.push({ name, created, start: config.opt_start_seq, subjects });
  }
  return found;
}

async function lastStored(relay: Relay, subject: string): Promise<string | undefined> {
  const { streams } = await jetstreamManager(relay.connection);
  const last = await streams
    .getMessage(STREAM, { last_by_subj: subject })
    .catch((error: unknown) => {
      if (String(error).includes("no message found")) return undefined;
      throw error;
    });
  return last?.string();
}

async function storedRow(relay: Relay, session: string): Promise<Json> {
  const interests = await new Kvm(relay.connection).open("envoy_interests");
  const entry = await interests.get(session);
  assert(entry?.operation === "PUT", "The listener stores no row of the session");
  return entry.json<Json>();
}

async function takeSeen(
  { relay, session, shown }: EarlyReturnOptions,
  name: string,
  topic?: string
): Promise<{ readonly words: string; readonly eventId: string }> {
  const words = marker(name);
  const floor = relay.deliveries.length;
  const { envelope } = await relay.publish(session, words, {}, topic);
  const delivery = await relay.delivery(session, words, floor);
  await until(
    `the session to show ${words}`,
    async () => ((await shown(words)).length > 0 ? true : undefined),
    WAIT_MS
  );
  await relay.done(delivery);
  return { words, eventId: envelope.event_id };
}

/** A session of the released plugin comes back to the same stream, which no longer has its consumer, after its plugin lost its place there. */
async function returnWithoutPlace(released: ReleasedSession, loss: Loss): Promise<void> {
  const { relay, dir, session, stack, shown, saved } = released;
  const { label, hasDirect, keepsRecord, expected } = loss;
  const listener = listenerUnderTest();
  const { consumers } = await jetstreamManager(relay.connection);
  const note = (step: string, facts: Json): void =>
    record(join(dir, "early-return.jsonl"), { at: Date.now(), label, step, ...facts });
  note("listener", { listener, binaries: present(join(relay.rig.work, "binaries.sha256")) });

  const topic = `notifications.team.host-records-early-${randomUUID()}`;
  await released.follow(topic);
  const post = await takeSeen(released, "seen-post", topic);
  const direct = hasDirect ? await takeSeen(released, "seen-direct") : undefined;
  const eventIds = [post, direct].flatMap((each) => (each === undefined ? [] : [each.eventId]));
  const namesAll = ({ text }: SavedPlace): boolean => eventIds.every((id) => text.includes(id));
  await until(
    "the released plugin to save its place and what it showed",
    async () => {
      const state = await saved();
      return namesAll(state) && state.consumer?.resume !== undefined ? true : undefined;
    },
    60_000
  );
  await released.leave();
  const leftAt = Date.now();
  const before = await saved();
  const own = await consumersOf(relay, session);
  assert.equal(own.length, 1, `The session had ${own.length} consumers before the loss`);

  await stack(loss.directAfterRegistration ? "listeners-stop" : "listener-stop");
  await consumers.delete(STREAM, own[0]!.name);
  await loss.lose();
  const after = await saved();
  note("lost", { consumer: own[0], before: before.consumer, after: after.consumer });
  if (keepsRecord) {
    assert(namesAll(after), "The plugin's record lost what it showed, not only its place");
    assert.deepEqual(
      { resume: after.consumer?.resume, follows: after.consumer?.follows },
      { resume: undefined, follows: before.consumer?.follows },
      "The plugin's record did not lose its place alone"
    );
  } else assert.equal(after.text, "", "The plugin's record is still there");
  if (!loss.directAfterRegistration) await stack("listener-start");

  const ownMail = await lastStored(relay, `notifications.agent.${session}`);
  assert.equal(
    ownMail !== undefined,
    hasDirect,
    "The stream's messages to the session itself are not the ones that this schedule sent"
  );
  const floor = relay.deliveries.length;
  const words: Record<string, string> = {
    seenPost: post.words,
    ...(direct === undefined ? {} : { seenDirect: direct.words }),
    missedPost: marker("missed-post"),
    missedDirect: marker("missed-direct"),
  };
  const stored = [(await relay.publish(session, words.missedPost!, {}, topic)).ack.seq];
  if (!loss.directAfterRegistration)
    stored.push((await relay.publish(session, words.missedDirect!)).ack.seq);
  await Bun.sleep(PAST_THE_FOLLOW_MS);
  if (loss.directAfterRegistration) await stack("listeners-start");

  const row = await storedRow(relay, session);
  const standing = await consumersOf(relay, session);
  const resumeRecord = await lastStored(relay, `notifications.envoy.resume.${session}`);
  const atReturn = await saved();
  note("before the return", {
    stored,
    place: atReturn.consumer,
    hasRecord: atReturn.text !== "",
    row,
    consumers: standing,
    resumeRecord,
  });
  assert(
    row.topics?.includes(topic) && row.stopped !== true,
    "The listener does not hold the session as one that follows its topic and has not stopped"
  );
  assert.deepEqual(standing, [], "The session had a consumer before it came back");
  assert.equal(resumeRecord, undefined, "The stream holds a resume record of the session");
  assert.equal(atReturn.consumer?.resume, undefined, "The plugin has a place again");

  await released.comeBack();
  const awayMs = Date.now() - leftAt;
  if (loss.directAfterRegistration) {
    const consumer = await until("the returned session to register without any direct mail", async () =>
      (await consumersOf(relay, session))[0], WAIT_MS);
    note("registered without direct mail", { consumer, stored, row: await storedRow(relay, session) });
    assert.equal(await lastStored(relay, `notifications.agent.${session}`), undefined,
      "A direct message was stored before the returned session registered");
    assert.equal(consumer.start === 1, listener === "candidate",
      "The returned consumer did not use the expected no-direct start rule");
    if (listener === "base") assert(consumer.start > stored[0]!,
      "The base did not register behind the post while it had no direct mail");
    stored.push((await relay.publish(session, words.missedDirect!)).ack.seq);
  }
  await relay.settled(session, words.missedDirect!, floor, WAIT_MS);
  for (const name of expected[listener].sent) {
    const copy = await relay.delivery(session, words[name]!, floor);
    await relay.done(copy);
  }
  await Bun.sleep(QUIET_MS);

  const copies = relay.deliveries
    .slice(floor)
    .filter((copy) => copy.session === session)
    .map((copy) => ({
      message: Object.entries(words).find(([, each]) => copy.data.includes(each))?.[0],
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
    row: await storedRow(relay, session),
    consumers: await consumersOf(relay, session),
  });
  assert(copies.every(({ message }) => message !== undefined), `${label}: an unnamed copy was delivered`);
  for (const [name, lines] of Object.entries(notices))
    assert.equal(lines.length, 0, `${label}: an unexpected ${name} notice was shown`);
  for (const name of expected[listener].sent) {
    const matching = copies.filter(({ message }) => message === name);
    assert.equal(matching.length, 1, `${label}: the returning session got ${matching.length} copies of ${name}`);
    assert.deepEqual(matching[0]!.answers, ["received", "done"], `${label}: ${name} did not finish once`);
  }
  const sent = new Set(copies.flatMap(({ message }) => (message === undefined ? [] : [message])));
  assert.deepEqual(
    { sent: [...sent], shown: seen },
    expected[listener],
    `${label}: the session did not come back as the ${listener} listener should bring it back`
  );
}

/** SYNTHETIC: no released plugin loses its place alone. The schedule takes it out of what the plugin saved. */
async function resumeOnly(
  open: (dir: string) => Promise<ReleasedSession>,
  dir: string
): Promise<void> {
  listenerUnderTest();
  const noDirect = process.env.HOST_RECORDS_EARLY_NO_DIRECT === "1";
  for (const hasDirect of noDirect ? [false] : [false, true]) {
    const released = await open(join(dir, hasDirect ? "after-a-direct" : "posts-only"));
    await returnWithoutPlace(released, {
      label: `${noDirect ? "EXACT no direct at registration; " : ""}SYNTHETIC resume only, ${hasDirect ? "after a direct message" : "posts only"}`,
      hasDirect,
      keepsRecord: true,
      directAfterRegistration: noDirect,
      lose: released.dropPlace,
      expected: hasDirect ? PLACE_LOST_AFTER_A_DIRECT : PLACE_LOST_POSTS_ONLY,
    });
    await released.end();
  }
}

async function missingRecords(released: FileSession): Promise<void> {
  await returnWithoutPlace(released, {
    label: "missing record",
    hasDirect: true,
    keepsRecord: false,
    lose: () => Bun.file(released.file).delete(),
    expected: RECORD_LOST,
  });
  await released.end();
}

async function dropPlaceIn(file: string): Promise<void> {
  const state = JSON.parse(present(file)) as Json;
  const consumer = { ...state.consumer, resume: undefined };
  await Bun.write(file, `${JSON.stringify({ ...state, consumer })}\n`);
}

async function piSession(scenarios: PiScenarios, dir: string): Promise<ReleasedSession> {
  const { basePlugin } = scenarios.rig;
  if (!basePlugin)
    throw new Refusal(
      "The early returns need --base <40-hex commit>, whose pi-envoy host-records-pi-install.sh packs"
    );
  const host = scenarios.pi(dir);
  await host.start(false, basePlugin);
  const isState = ({ type, customType, data }: Json): boolean =>
    type === "custom" && customType === CONSUMER_STATE && data?.session_id === host.id;
  return {
    relay: scenarios.relay,
    dir: host.dir,
    session: host.id,
    stack: scenarios.stackCommand,
    follow: (topic) => scenarios.follow(host, topic),
    shown: async (words) => (await scenarios.rows(host, words)).map(rowText),
    saved: async () => {
      const text = await host.journal();
      const states = piEntries(text)
        .filter(isState)
        .map(({ data }) => data as Json);
      const newest = (field: string): unknown =>
        states.findLast((state) => state[field] !== undefined)?.[field];
      return { text, consumer: { resume: newest("resume"), follows: newest("follows") } };
    },
    leave: async () => {
      await host.capture("before-the-return");
      await host.kill();
    },
    comeBack: async () => {
      await host.start(true, basePlugin);
    },
    dropPlace: () =>
      host.rewriteStopped((entry) =>
        isState(entry) && entry.data.resume !== undefined
          ? { ...entry, data: { ...entry.data, resume: undefined } }
          : entry
      ),
    end: async () => {
      await host.capture("returned-early");
      await host.kill();
    },
  };
}

async function claudeSession(scenarios: Scenarios, dir: string): Promise<FileSession> {
  const { basePlugin } = scenarios.rig;
  if (!basePlugin)
    throw new Refusal(
      "The early returns need --base <40-hex commit> packed by host-records-stack.sh"
    );
  const host = scenarios.host(dir);
  await host.start(false, basePlugin);
  const name = `replay-${encodeURIComponent(host.id)}.json`;
  const file = join(host.root, "config", host.pluginData, name);
  return {
    relay: scenarios.relay,
    dir: host.dir,
    session: host.id,
    file,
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
    dropPlace: () => dropPlaceIn(file),
    end: async () => {
      await host.capture("returned-early");
      await host.kill();
    },
  };
}

async function codexSession(scenarios: CodexScenarios, dir: string): Promise<FileSession> {
  const { base } = scenarios.install;
  if (base === undefined) throw new Refusal("The early returns need --base <40-hex commit>");
  const host = scenarios.host(dir);
  await host.start(base);
  const file = join(host.stateDir, `replay-${encodeURIComponent(host.id)}.json`);
  return {
    relay: scenarios.relay,
    dir: host.dir,
    session: host.id,
    file,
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
    dropPlace: () => dropPlaceIn(file),
    end: async () => {
      await host.capture("returned-early");
      await host.kill();
    },
  };
}

export async function piEarlyReturnResumeOnly(scenarios: PiScenarios, dir: string): Promise<void> {
  await resumeOnly((each) => piSession(scenarios, each), dir);
}

export async function claudeEarlyReturnResumeOnly(
  scenarios: Scenarios,
  dir: string
): Promise<void> {
  await resumeOnly((each) => claudeSession(scenarios, each), dir);
}

export async function codexEarlyReturnResumeOnly(
  scenarios: CodexScenarios,
  dir: string
): Promise<void> {
  await resumeOnly((each) => codexSession(scenarios, each), dir);
}

export async function claudeEarlyReturnMissingRecords(
  scenarios: Scenarios,
  dir: string
): Promise<void> {
  listenerUnderTest();
  await missingRecords(await claudeSession(scenarios, dir));
}

export async function codexEarlyReturnMissingRecords(
  scenarios: CodexScenarios,
  dir: string
): Promise<void> {
  listenerUnderTest();
  await missingRecords(await codexSession(scenarios, join(dir, "returned")));
}
