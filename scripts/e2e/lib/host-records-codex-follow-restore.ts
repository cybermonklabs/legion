import assert from "node:assert/strict";
import { createHash, randomUUID } from "node:crypto";
import { readFileSync, renameSync, statSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { jetstreamManager } from "@nats-io/jetstream";
import { marker } from "./host-records-codex-host";
import { backUpStream, restoreStream } from "./host-records-codex-nats";
import type { CodexScenarios, Sent } from "./host-records-codex-scenarios";
import { type Json, present, Refusal, record, until } from "./host-records-runtime";

const teamTopic = (name: string): string =>
  `notifications.team.host-records-${name}-${randomUUID()}`;

const header = ({ headers }: Json, name: string): string => [headers[name]].flat()[0];

const sequenceOf = (delivery: Json): number => Number(header(delivery, "Envoy-Stream-Seq"));

const eventOf = (delivery: Json): string => JSON.parse(delivery.data).event_id;

function toAnotherInode(path: string): Json {
  const incarnation = (): string => {
    const { dev, ino } = statSync(path, { bigint: true });
    return `${dev}:${ino}`;
  };
  const bytes = readFileSync(path);
  const before = incarnation();
  const numericBefore = `${statSync(path).dev}:${statSync(path).ino}`;
  const copy = `${path}.host-records-copy`;
  writeFileSync(copy, bytes, { mode: 0o600, flag: "wx" });
  renameSync(copy, path);
  const after = incarnation();
  assert.notEqual(after, before, "The replay state file kept its inode");
  const numericAfter = `${statSync(path).dev}:${statSync(path).ino}`;
  assert.notEqual(numericAfter, numericBefore, "The product's numeric inode view did not change");
  assert(readFileSync(path).equals(bytes), "The replay state file changed its bytes");
  const fingerprint = createHash("sha256").update(bytes).digest("hex");
  return { path, before, after, fingerprint };
}

export async function codexReplayInodeFollows(
  scenarios: CodexScenarios,
  dir: string
): Promise<void> {
  const { relay, install } = scenarios;
  if (install.base === undefined)
    throw new Refusal("upgrade/replay-inode-follows requires --base <40-hex commit>");
  const host = scenarios.host(dir);
  await host.start(install.base);
  const [kept, left, leftLater, addedLater] = [
    teamTopic("kept"),
    teamTopic("left"),
    teamTopic("left-later"),
    teamTopic("added-later"),
  ];
  const post = async (name: string, topic: string): Promise<string> => {
    const words = marker(name);
    await relay.publish(host.id, words, {}, topic);
    return words;
  };
  const evidence = (row: Json): void =>
    record(join(host.dir, "replay-inodes.jsonl"), { at: Date.now(), ...row });

  for (const topic of [kept, leftLater, left]) await host.follow(topic);
  await host.follow(left, true);
  const baseline = await post("baseline-on-a-kept-topic", kept);
  await scenarios.shown(host, baseline);
  const baselineDelivery = await relay.settled(host.id, baseline);
  await host.idle();

  const replayFile = join(host.stateDir, `replay-${encodeURIComponent(host.id)}.json`);
  const saved = await until("the base release to save its follows", () => {
    const raw = present(replayFile);
    if (raw === "") return undefined;
    const topics: string[] = JSON.parse(raw).state?.topics ?? [];
    const holds = (topic: string): boolean => topics.some((each) => topic.endsWith(each));
    return holds(kept) && holds(leftLater) && !holds(left) ? topics : undefined;
  });
  await host.capture("base-release");
  await host.kill();
  const original = readFileSync(replayFile);
  evidence({ step: "base-release", session: host.id, topics: saved, kept, left, leftLater });

  const forgottenByTheListener = async (step: string, replace = true): Promise<string> => {
    const moved = replace
      ? toAnotherInode(replayFile)
      : { path: replayFile, fingerprint: createHash("sha256").update(readFileSync(replayFile)).digest("hex"), unchangedInodeControl: true };
    evidence({ step, ...moved });
    await relay.deleteInterestRow(host.id);
    await until("the listener to forget the session's topics", async () =>
      (await host.interests()).length === 0 ? true : undefined
    );
    return moved.fingerprint;
  };
  const follows = async (step: string, expected: string[], ended: string[]): Promise<void> => {
    const topics = await host.interests();
    evidence({
      step,
      topics,
      takeovers: host
        .records()
        .filter(({ kind }) => kind === "initialization")
        .map(({ payload }) => payload.checkpoint.sources),
    });
    for (const topic of ended) assert(!topics.includes(topic), `${step} brought back ${topic}`);
    for (const topic of expected) assert(topics.includes(topic), `${step} lost ${topic}`);
  };

  const fingerprint = await forgottenByTheListener("first-replacement");
  const unwanted = [await post("offline-on-a-left-topic", left)];
  const once = [baseline, await post("offline-on-a-kept-topic", kept)];
  await host.installPlugin(install.head, "upgrade");
  await host.resume();
  for (const words of once) await scenarios.shown(host, words);
  await host.idle();
  await follows("The upgrade", [kept, leftLater], [left]);
  await scenarios.handed(host, baselineDelivery.data, baseline, 1);
  assert(
    host
      .records()
      .some(
        ({ kind, payload }) =>
          kind === "initialization" &&
          payload.checkpoint.sources.some((source: Json) => source.fingerprint === fingerprint)
      ),
    "The upgraded plugin took over no replay state file with the base release's bytes"
  );

  await host.follow(addedLater);
  await host.follow(leftLater, true);
  once.push((await scenarios.handled(host, marker("after-the-later-changes"))).words);
  await host.capture("upgraded");
  await host.kill();
  assert(
    readFileSync(replayFile).equals(original),
    "The upgraded plugin wrote the base release's replay state file"
  );

  await forgottenByTheListener("second-replacement", process.env.HOST_RECORDS_KEEP_REPLAY_INODE !== "1");
  unwanted.push(
    await post("offline-again-on-a-left-topic", left),
    await post("offline-on-a-topic-left-later", leftLater)
  );
  once.push(
    await post("offline-again-on-a-kept-topic", kept),
    await post("offline-on-a-topic-added-later", addedLater)
  );
  await host.resume();
  await until("the second start to restore its kept topic", async () =>
    (await host.interests()).includes(kept) ? true : undefined
  );
  await follows("The second start", [kept, addedLater], [left, leftLater]);
  for (const words of once) await scenarios.shown(host, words);
  await scenarios.handed(host, baselineDelivery.data, baseline, 1);
  await host.idle();
  once.push((await scenarios.handled(host, marker("after-the-second-start"))).words);
  for (const words of once)
    assert.equal(host.shown(words).length, 1, `A message did not show exactly once: ${words}`);
  for (const words of unwanted)
    assert.equal(host.shown(words).length, 0, `A topic that the session left showed: ${words}`);
  await host.capture("second-start");
}

export async function codexNatsPersonAndTopic(
  scenarios: CodexScenarios,
  dir: string
): Promise<void> {
  const { relay, context } = scenarios;
  const host = scenarios.host(dir);
  host.requireProofHook();
  await host.start();
  const topic = teamTopic("restored");
  await host.follow(topic);

  const from = host.events().length;
  host.control("after-confirmRow");
  const person = await scenarios.send(host, marker("person-in-the-backup"), "person");
  await scenarios.boundary(host, "after-confirmRow", from, person.delivery);
  const words = marker("topic-in-the-backup");
  const { ack, envelope } = await relay.publish(host.id, words, {}, topic);
  const post: Sent = {
    words,
    id: envelope.event_id,
    delivery: await relay.delivery(host.id, words),
  };
  assert.equal(header(post.delivery, "Envoy-Subject"), topic, "The post did not come by its topic");
  assert.equal(sequenceOf(post.delivery), ack.seq, "The post came from another place");
  const inBackup = [person, post];
  assert.equal(host.shown(person.words).length, 1, "The person's message held without its row");
  for (const sent of inBackup)
    assert.equal(
      scenarios.completions(host, sent.delivery).length,
      0,
      `A record was saved before the backup: ${sent.words}`
    );
  const backup = await backUpStream(relay.connection, ack.stream);
  for (const { delivery } of inBackup) relay.assertHeld(delivery);
  await host.capture("held-at-the-backup");
  host.clearControl();
  for (const { delivery } of inBackup) {
    await scenarios.committed(host, delivery);
    await relay.done(delivery);
  }
  await host.idle();

  const lost: Sent[] = [];
  for (const name of ["first", "second", "third", "fourth"])
    lost.push(await scenarios.handled(host, marker(`lost-${name}`)));
  const lostSequences = lost.map(({ delivery }) => sequenceOf(delivery));
  await host.capture("before-the-restore");
  await host.kill();
  const completions = inBackup.map((sent) => {
    const found = scenarios.completions(host, sent.delivery);
    assert.equal(found.length, 1, `No single durable record before the restore: ${sent.words}`);
    assert.equal(host.shown(sent.words).length, 1, `No single durable row: ${sent.words}`);
    return found[0]!;
  });
  const { person: attempt } = completions[0]!.payload.identity;
  assert.equal(attempt?.id, person.id, "The person's record names another message");
  assert(Number.isInteger(attempt.attempt), "The person's record names no attempt");

  const since = relay.deliveries.length;
  const answered = relay.replies.length;
  let restored: Json;
  let restoreError: unknown;
  await context.stackCommand("listener-stop");
  try {
    restored = await restoreStream(relay.connection, backup);
    const { streams } = await jetstreamManager(relay.connection);
    for (const sent of inBackup) {
      const stored = await streams.getMessage(ack.stream, { seq: sequenceOf(sent.delivery) });
      assert(
        stored?.string().includes(sent.words),
        `The restored stream does not hold ${sent.words} at its own sequence`
      );
    }
    assert(
      restored.state.last_seq < Math.min(...lostSequences),
      "The restored stream still holds a message from after the backup"
    );
  } catch (error) {
    restoreError = error;
    throw error;
  } finally {
    try {
      await context.stackCommand("listener-start");
    } catch (startError) {
      if (restoreError !== undefined)
        throw new AggregateError([restoreError, startError], "Restoring the stream and restarting its listener failed");
      throw startError;
    }
  }
  await host.resume();

  const copies: Json[] = [];
  for (const sent of inBackup) {
    const copy = await relay.settled(host.id, sent.words, since);
    assert.deepEqual(
      [sequenceOf(copy), eventOf(copy)],
      [sequenceOf(sent.delivery), eventOf(sent.delivery)],
      `The copy after the restore is another message than the one in the backup: ${sent.words}`
    );
    copies.push(copy);
  }
  const fresh = [await scenarios.handled(host, marker("card-after-the-restore"))];
  const freshPost = await scenarios.send(
    host,
    marker("topic-after-the-restore"),
    "card",
    {},
    "",
    topic
  );
  await scenarios.shown(host, freshPost.words);
  await scenarios.committed(host, freshPost.delivery);
  await relay.done(freshPost.delivery);
  await host.idle();
  fresh.push(freshPost);
  while (
    !fresh.some(({ delivery }) => lostSequences.includes(sequenceOf(delivery))) &&
    Math.max(...fresh.map(({ delivery }) => sequenceOf(delivery))) < Math.max(...lostSequences)
  ) {
    fresh.push(await scenarios.handled(host, marker("seeking-a-reused-sequence")));
  }

  const settledTimes = inBackup.map((sent) => {
    const subjects = new Set(
      relay.deliveries
        .slice(since)
        .filter((row) => row.session === host.id && row.data.includes(sent.words))
        .map(({ reply }) => reply)
    );
    return relay.replies
      .slice(answered)
      .filter(({ subject, data }) => data === "done" && subjects.has(subject)).length;
  });
  const { message } = await relay.messageThread(person.id);
  record(join(host.dir, "nats-restore-person-and-topic.jsonl"), {
    at: Date.now(),
    stream: ack.stream,
    topic,
    backup: backup.state,
    restored: restored.state,
    inBackup: inBackup.map((sent, index) => ({
      words: sent.words,
      id: sent.id,
      eventId: eventOf(sent.delivery),
      sequence: sequenceOf(sent.delivery),
      streamId: header(sent.delivery, "Envoy-Stream-Id"),
      streamIdAfter: header(copies[index]!, "Envoy-Stream-Id"),
      recordId: completions[index]!.id,
      identity: completions[index]!.payload.identity,
      settledTimes: settledTimes[index],
    })),
    dispatchAttempts: message.deliveries,
    lost: lostSequences,
    fresh: fresh.map(({ delivery }) => sequenceOf(delivery)),
  });
  assert.deepEqual(settledTimes, [1, 1], "A copy from the restored stream did not settle once");
  const freshSequences = fresh.map(({ delivery }) => sequenceOf(delivery));
  assert(
    Math.max(...freshSequences) <= Math.max(...lostSequences) &&
      freshSequences.some((sequence) => lostSequences.includes(sequence)),
    "No new message reused a handled one's sequence, so this run proves nothing about sequences"
  );
  for (const sent of [...inBackup, ...lost])
    await scenarios.handed(host, sent.delivery.data, sent.words, 1);
  for (const [index, sent] of inBackup.entries()) {
    const after = scenarios.completions(host, sent.delivery);
    assert.equal(after.length, 1, "The stream restore duplicated a completion record");
    assert.equal(after[0]!.id, completions[index]!.id, "The stream restore replaced a completion record");
  }
  for (const { words: each } of [...inBackup, ...lost, ...fresh])
    assert.equal(host.shown(each).length, 1, `A message did not show exactly once: ${each}`);
  assert((await host.interests()).includes(topic), "The restore lost the session's topic");
  await host.capture("nats-restored");
}
