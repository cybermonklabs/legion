import assert from "node:assert/strict";
import { appendStopped, rewriteStopped, truncateStopped } from "./host-records-pi-stopped-journal";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { cutCommand } from "./host-records-cut-command";
import type { PiHost } from "./host-records-pi-host";
import { piEntries, piTag, teamTopic } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { hiddenAndToldOnce, shownInEachMode } from "./host-records-retry-in-the-other-mode";
import { returnAndBack } from "./host-records-return";
import { type Json, Refusal, rowText, until } from "./host-records-runtime";

const receiptEntry = "envoy-dispatch-command-receipt";
const attemptEntry = "envoy-dispatch-handled-attempt";
const deliveredEntry = "envoy-replay-delivered";
const HIDDEN_RETRY = /before its plugin was updated/;
const earlierEntries = [
  receiptEntry,
  attemptEntry,
  deliveredEntry,
  "envoy-dispatch-message-taken",
  "envoy-replay-state",
  "envoy-consumer-state",
  "envoy-stop-withdrawn",
];

async function custom(host: PiHost, customType: string): Promise<Json[]> {
  return piEntries(await host.journal())
    .filter((entry) => entry.type === "custom" && entry.customType === customType)
    .map((entry) => entry.data);
}
async function startedByEarlierBuild(
  scenarios: PiScenarios,
  host: PiHost,
  mark: string
): Promise<{ id: string; delivery: Json }> {
  scenarios.model.hold(mark);
  const sent = await scenarios.personMail(host, scenarios.door.command(mark), "steer", mark);
  await until("the earlier build to run the command", () =>
    scenarios.door.ran(mark) === 1 ? true : undefined
  );
  await until("the earlier build's started receipt", async () =>
    (await custom(host, receiptEntry)).some(
      (data) => data.message_id === sent.id && data.state === "shell-started"
    )
      ? true
      : undefined
  );
  return sent;
}

export async function legacyTakeover(scenarios: PiScenarios, dir: string): Promise<void> {
  if (!scenarios.rig.basePlugin)
    throw new Refusal(
      "upgrade/legacy-takeover needs --base <40-hex commit>, whose pi-envoy host-records-pi-install.sh packs"
    );
  await handledBefore(scenarios, dir);
  await queuedBefore(scenarios, join(dir, "queued-command"));
  await cardAlone(scenarios, join(dir, "card-alone"));
  await forgedBefore(scenarios, join(dir, "forged-before"));
}

/** A session of the base release goes to the head, back to the base release and forward again, and changes its follows on the way. */
export async function returned(scenarios: PiScenarios, dir: string): Promise<void> {
  const { relay } = scenarios;
  if (!scenarios.rig.basePlugin)
    throw new Refusal(
      "upgrade/return-and-back needs --base <40-hex commit>, whose pi-envoy host-records-pi-install.sh packs"
    );
  const host = scenarios.pi(dir);
  const rows = async (words: string): Promise<number> => (await scenarios.rows(host, words)).length;
  await host.start(false, scenarios.rig.basePlugin);
  await returnAndBack({
    relay,
    dir: host.dir,
    session: () => host.id,
    handle: async (label, from) => {
      const words = piTag(label);
      return {
        words,
        delivery: await scenarios.take(host, words, from === "person"),
      };
    },
    changeBuild: (build, between) => scenarios.changeBuild(host, build, between),
    follow: (topic) => scenarios.follow(host, topic),
    unfollow: async (topic) => {
      await host.prompt(`HOST-RECORDS-UNFOLLOW:${topic}`);
      await scenarios.awaitFollow(host.id, topic, false);
    },
    interests: () => scenarios.topics(host.id),
    shown: (words, expected) => scenarios.shown(host, words, expected),
    rows,
    again: async ({ words, delivery }, expected) => {
      await scenarios.again(host, delivery, words, expected);
      await relay.done(await relay.deliverDirectly(host.id, delivery.data));
      assert.equal(await rows(words), expected, "A copy handed to the host changed what it shows");
    },
  });
  await host.capture("returned-and-back");
}
export async function commandCut(scenarios: PiScenarios, dir: string): Promise<void> {
  if (!scenarios.rig.basePlugin)
    throw new Refusal(
      "upgrade/cut-command needs --base <40-hex commit>, whose pi-envoy host-records-pi-install.sh packs"
    );
  const host = scenarios.pi(dir);
  await host.start(false, scenarios.rig.basePlugin);
  await cutCommand({
    relay: scenarios.relay,
    model: scenarios.model,
    session: host.id,
    dir: host.dir,
    command: (mark) => scenarios.door.command(mark),
    handle: (label) => scenarios.take(host, piTag(label)),
    changeBuild: (build, between) => scenarios.changeBuild(host, build, between),
    rows: async (words) => (await scenarios.rows(host, words)).length,
    baseTells: true,
    mayShow: false,
  });
}

async function handledBefore(scenarios: PiScenarios, dir: string): Promise<void> {
  const { model, relay, door } = scenarios;
  const host = scenarios.pi(dir);
  await host.start(false, scenarios.rig.basePlugin);
  const topic = teamTopic("upgrade");
  await scenarios.follow(host, topic);
  const cardWords = piTag("old-card"),
    personWords = piTag("old-person"),
    attemptWords = piTag("old-attempt-only");
  const card = await scenarios.send(host, cardWords);
  await scenarios.shown(host, cardWords);
  await relay.done(card);
  const person = await scenarios.personMail(host, personWords);
  await scenarios.shown(host, personWords);
  await relay.done(person.delivery);
  const retried = {
    relay,
    id: host.id,
    dir: host.dir,
    tag: piTag,
    rows: async (words: string) => (await scenarios.rows(host, words)).map(rowText),
    restart: () => scenarios.restart(host),
    capture: (label: string) => host.capture(label),
  };
  const inEachMode = await shownInEachMode(retried);
  const answered = randomUUID(),
    started = randomUUID(),
    unseen = randomUUID();
  const answeredCommand = await scenarios.personMail(
    host,
    door.command(answered),
    "steer",
    answered
  );
  await relay.done(answeredCommand.delivery);
  const startedCommand = await startedByEarlierBuild(scenarios, host, started);
  const busy = piTag("busy");
  model.hold(busy);
  await host.prompt(busy);
  await until("the reply that holds the agent busy", () =>
    door.requests(busy).length > 0 ? true : undefined
  );
  const attempt = await scenarios.personMail(host, attemptWords);
  await until("the earlier build's attempt entry", async () =>
    (await custom(host, attemptEntry)).some((data) => data.message_id === attempt.id)
      ? true
      : undefined
  );
  await host.capture("earlier-build-before-kill");
  let unseenCommand: Json = {};
  const backlog = piTag("old-follow-backlog");
  await scenarios.restart(host, async () => {
    model.release(busy);
    model.release(started);
    assert.equal(
      (await scenarios.rows(host, attemptWords)).length,
      0,
      "The earlier build saved the message that was to have an attempt only"
    );
    unseenCommand = await relay.person(host.id, door.command(unseen));
    await relay.publish(host.id, backlog, {}, topic);
  });

  await scenarios.shown(host, backlog);
  await scenarios.again(host, card, cardWords);
  await relay.done(await relay.deliverDirectly(host.id, person.delivery.data));
  const wordOf = async (id: string, attempt: number): Promise<unknown> => {
    const { message } = await relay.messageThread(id);
    return (message.deliveries as Json[]).find((each) => each.attempt === attempt)?.error;
  };
  const hidden = await relay.retryDirectly(host.id, person.id, person.delivery);
  await relay.done(hidden.delivery);
  assert.equal(
    (await scenarios.rows(host, personWords)).length,
    1,
    "A person's message that the earlier build showed was shown again"
  );
  assert.match(
    String(await wordOf(person.id, hidden.attempt)),
    HIDDEN_RETRY,
    "The person was not told that the Retry stays hidden"
  );
  const [late] = await scenarios.shown(host, attemptWords);
  assert.equal(late!.card, true, "A message with an attempt and no line did not come as a card");
  await scenarios.toldNotKnown(host, startedCommand.id);
  await scenarios.toldNotKnown(host, unseenCommand.id);
  await relay.done(await relay.deliverDirectly(host.id, answeredCommand.delivery.data));
  await Bun.sleep(3_000);
  assert.deepEqual(
    [answered, started, unseen].map((mark) => door.ran(mark)),
    [1, 1, 0],
    "The upgrade ran a command from before it"
  );

  const count = async (): Promise<number[]> =>
    Promise.all(earlierEntries.map(async (type) => (await custom(host, type)).length));
  const before = await count();
  const ownWords = piTag("own-person");
  const own = await scenarios.personMail(host, ownWords);
  await scenarios.shown(host, ownWords);
  await relay.done(own.delivery);
  const ownRetry = await relay.retryDirectly(host.id, own.id, own.delivery);
  await relay.done(ownRetry.delivery);
  assert.doesNotMatch(
    String(await wordOf(own.id, ownRetry.attempt)),
    HIDDEN_RETRY,
    "The person was told of a Retry whose message this build showed"
  );
  const fresh = piTag("after-upgrade");
  const next = await scenarios.send(host, fresh);
  await scenarios.shown(host, fresh);
  await scenarios.committed(host, next);
  await relay.done(next);
  assert.deepEqual(
    await count(),
    before,
    `The candidate still writes entries of the earlier build: ${earlierEntries.join(", ")}`
  );
  await hiddenAndToldOnce(retried, inEachMode);
}

async function queuedBefore(scenarios: PiScenarios, dir: string): Promise<void> {
  const { model, door } = scenarios;
  const host = scenarios.pi(dir);
  await host.start(false, scenarios.rig.basePlugin);
  const mark = randomUUID();
  const { id } = await startedByEarlierBuild(scenarios, host, mark);
  await scenarios.restart(host, async () => {
    model.release(mark);
    await truncateStopped(host,
      (entry) =>
        entry.type === "custom" &&
        entry.customType === receiptEntry &&
        entry.data.message_id === id &&
        entry.data.state === "pending"
    );
    const [receipt, ...later] = await custom(host, receiptEntry);
    assert.equal(later.length, 0);
    assert(
      Date.now() - receipt!.confirmed_at_ms < 60_000,
      "The queued command is older than the minute in which the earlier build would have run it"
    );
  });
  await scenarios.toldNotKnown(host, id);
  await Bun.sleep(3_000);
  assert.equal(door.ran(mark), 1, "The upgrade ran a command that the earlier build had queued");
}

async function cardAlone(scenarios: PiScenarios, dir: string): Promise<void> {
  const { relay } = scenarios;
  const host = scenarios.pi(dir);
  await host.start(false, scenarios.rig.basePlugin);
  const words = piTag("card-alone"),
    listed = piTag("listed-key-only");
  const card = await scenarios.send(host, words);
  await scenarios.shown(host, words);
  await relay.done(card);
  const id = randomUUID(),
    key = `host-records-${id}`;
  await scenarios.restart(host, async () => {
    await rewriteStopped(host, (entry) =>
      entry.type === "custom" && entry.customType === deliveredEntry
        ? { ...entry, customType: "host-records-removed" }
        : entry
    );
    await appendStopped(host, [
      {
        customType: deliveredEntry,
        data: { event_id: id, dedupe_key: key, at: Date.now() },
      },
    ]);
  });
  await scenarios.again(host, card, words);
  await relay.publish(host.id, listed, {
    event_id: id,
    source_event_id: id,
    dedupe_key: key,
  });
  await scenarios.shown(host, listed);
}

async function forgedBefore(scenarios: PiScenarios, dir: string): Promise<void> {
  const { relay } = scenarios;
  const host = scenarios.pi(dir);
  await host.start(false, scenarios.rig.basePlugin);
  const issue = await relay.ensureIssue("OLDF", "Forged before the upgrade");
  await scenarios.follow(host, `notifications.dispatch.issue.${issue}.>`);
  const [sequence] = await host.dispatchSql(
    "select row_to_json(t) from (select last_value, is_called from public.events_id_seq) t"
  );
  const next = Number(sequence!.last_value) + (sequence!.is_called ? 1 : 0);
  const forged: string[] = [];
  for (let id = next; id < next + 20; id++) {
    const words = piTag("forged"),
      event = `dispatch-${id}`;
    const floor = relay.deliveries.length;
    await relay.publish(host.id, words, {
      event_id: event,
      source_event_id: String(id),
      dedupe_key: event,
      source_session: "unprivileged-session",
    });
    await scenarios.shown(host, words);
    await relay.done(await relay.delivery(host.id, words, floor));
    forged.push(event);
  }
  await scenarios.restart(host);
  const genuine = piTag("genuine-comment");
  const floor = relay.deliveries.length;
  await relay.commentIssue(issue, genuine);
  const delivery = await relay.delivery(host.id, genuine, floor);
  const event = JSON.parse(delivery.data).event_id;
  assert(
    forged.includes(event),
    `The Dispatch event ${event} is none of the ids seeded before the upgrade`
  );
  await scenarios.shown(host, genuine);
  await relay.done(delivery);
}

export async function newOldNew(scenarios: PiScenarios, dir: string): Promise<void> {
  const { model, relay, door } = scenarios;
  if (!scenarios.selection.baseImage)
    throw new Refusal("rollback/new-old-new needs --base-image <image@sha256:digest>");
  const host = scenarios.pi(dir);
  await host.start();
  const firstTopic = teamTopic("rollback-new"),
    secondTopic = teamTopic("rollback-old");
  await scenarios.follow(host, firstTopic);
  const newWords = piTag("rollback-new"),
    oldWords = piTag("rollback-old");
  const first = await scenarios.send(host, newWords);
  await scenarios.shown(host, newWords);
  await scenarios.committed(host, first);
  await relay.done(first);
  await host.capture("candidate-before-rollback");
  await host.kill();

  const old = scenarios.pi(join(dir, "earlier-image"), {}, host.id);
  old.image = scenarios.selection.baseImage;
  await old.start(true);
  assert.equal(
    (await scenarios.rows(old, newWords)).length,
    1,
    "The earlier image did not restore the session's messages"
  );
  await scenarios.follow(old, secondTopic);
  const second = await scenarios.send(old, oldWords);
  await scenarios.shown(old, oldWords);
  await relay.done(second);
  const mark = randomUUID();
  const command = await startedByEarlierBuild(scenarios, old, mark);
  await old.capture("earlier-image-before-kill");
  await old.kill();
  model.release(mark);

  const owed = [firstTopic, secondTopic].map((topic) => ({
    topic,
    words: piTag("rollback-owed"),
  }));
  for (const { topic, words } of owed) await relay.publish(host.id, words, {}, topic);
  await host.start(true);
  for (const { words } of owed) await scenarios.shown(host, words);
  await scenarios.again(host, first, newWords);
  await scenarios.again(host, second, oldWords);
  await scenarios.toldNotKnown(host, command.id);
  assert.equal(door.ran(mark), 1, "The second upgrade ran the earlier build's command again");

  const recorded = piTag("rollback-recorded-follow");
  await scenarios.restart(host, async () => {
    await relay.deleteInterestRow(host.id);
    await relay.publish(host.id, recorded, {}, firstTopic);
  });
  await scenarios.shown(host, recorded);
  for (const topic of [firstTopic, secondTopic]) await scenarios.awaitFollow(host.id, topic, true);
}
