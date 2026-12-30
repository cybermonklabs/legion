import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { existsSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { marksOf } from "../../../packages/envoy-client/src/host/card-correlation";
import { type CodexHost, deleteRecords, dispatchDatabase, marker } from "./host-records-codex-host";
import { NatsGate } from "./host-records-codex-nats";
import type { Rollout } from "./host-records-codex-rollout";
import type { CodexScenarios, Sent } from "./host-records-codex-scenarios";
import { returnAndBack } from "./host-records-return";
import { hiddenAndToldOnce, shownInEachMode } from "./host-records-retry-in-the-other-mode";
import { watchKnownSession } from "./host-records-known-session";
import { command, type Json, jsonl, Refusal, record, until } from "./host-records-runtime";
import { newEventsAfterRestore } from "./host-records-transitions";
import { unreadLosses } from "./host-records-unread-losses";
import { unseenPost } from "./host-records-unseen-post";

async function dispatchSql(scenarios: CodexScenarios, sql: string): Promise<Json[]> {
  return jsonl(
    await command(
      ["psql", "-XAtq", "-v", "ON_ERROR_STOP=1", "-c", sql],
      undefined,
      dispatchDatabase(scenarios.rig)
    )
  );
}

async function forgeNextEvent(
  scenarios: CodexScenarios
): Promise<{ eventId: string; words: string; additions: Json }> {
  const [row] = await dispatchSql(
    scenarios,
    "select row_to_json(t) from (select last_value, is_called from public.events_id_seq) t"
  );
  assert(row);
  const next = Number(row.last_value) + (row.is_called ? 1 : 0);
  const eventId = `dispatch-${next}`;
  const words = marker("forged-before-dispatch");
  return {
    eventId,
    words,
    additions: {
      event_id: eventId,
      source_event_id: String(next),
      dedupe_key: eventId,
      source: "agent",
      source_session: "unprivileged-session",
      payload: words,
    },
  };
}

async function told(scenarios: CodexScenarios, messageId: string, words: string): Promise<boolean> {
  return JSON.stringify(await scenarios.relay.messageThread(messageId)).includes(words);
}

export async function legacyTakeover(scenarios: CodexScenarios, dir: string): Promise<void> {
  const { relay, install, model } = scenarios;
  if (install.base === undefined)
    throw new Refusal("upgrade/legacy-takeover requires --base <40-hex commit>");
  const host = scenarios.host(join(dir, "upgraded"));
  await host.start(install.base);
  const topic = `notifications.team.host-records-upgrade-${randomUUID()}`;
  const issue = await relay.ensureIssue("CUPG", "Codex upgrade proof");
  await host.follow(topic);
  await host.follow(`notifications.dispatch.issue.${issue}.>`);
  const old = async (
    words: string,
    sort: "card" | "person",
    additions: Json = {}
  ): Promise<Sent> => {
    const sent = await scenarios.send(host, words, sort, additions);
    await scenarios.shown(host, words);
    await relay.done(sent.delivery);
    await host.idle();
    return sent;
  };
  const card = await old(marker("old-card"), "card");
  const person = await old(marker("old-person"), "person");
  const retried = scenarios.retryOf(host);
  const inEachMode = await shownInEachMode(retried);
  const forged = await forgeNextEvent(scenarios);
  await old(forged.words, "card", forged.additions);
  await host.capture("base-release");
  await host.kill();

  const genuine = marker("dispatch-after-forged");
  await relay.commentIssue(issue, genuine);
  const attempted = marker("attempt-only-person");
  const attemptOnly = await relay.person(host.id, attempted);
  const commands: Record<string, Json> = {};
  for (const state of ["queued", "started", "answered", "missing"])
    commands[state] = await relay.person(host.id, `/host-records-${state}-${randomUUID()}`);

  const turnsPath = join(host.stateDir, "turns", `${host.id}.json`);
  const replayPath = join(host.stateDir, `replay-${host.id}.json`);
  const taken = join(host.stateDir, "turns", `${host.id}.taken`, `${person.id}.taken`);
  for (const path of [turnsPath, replayPath, taken])
    assert(existsSync(path), `The base release wrote no ${path}`);
  const turns = JSON.parse(readFileSync(turnsPath, "utf8"));
  assert(
    turns.handled.includes(`${person.id}#1`),
    "The base release saved no attempt of the person's message"
  );
  for (const { id } of [attemptOnly, commands.queued!, commands.started!, commands.answered!])
    turns.handled.push(`${id}#1`);
  for (const state of ["queued", "started", "answered"])
    turns.commands.push([`${commands[state]!.id}#1`, state]);
  writeFileSync(turnsPath, `${JSON.stringify(turns)}\n`);
  const replay = JSON.parse(readFileSync(replayPath, "utf8"));
  const bare = { event_id: randomUUID(), dedupe_key: `host-records-bare-${randomUUID()}` };
  writeFileSync(
    replayPath,
    `${JSON.stringify({ ...replay, ledger: [...replay.ledger, { ...bare, at: Date.now() }] })}\n`
  );
  const left = [turnsPath, replayPath].map((path) => readFileSync(path, "utf8"));
  const backlog = marker("topic-backlog");
  await relay.publish(host.id, backlog, {}, topic);

  await host.installPlugin(install.head, "upgrade");
  await host.resume();
  await scenarios.shown(host, backlog);
  for (const sent of [card, person]) {
    await scenarios.repeated(host, sent);
    await scenarios.handed(host, sent.delivery.data, sent.words, 1);
  }
  await scenarios.handed(host, relay.laterAttempt(person.delivery.data, 2), person.words, 1);
  await scenarios.shown(host, genuine);
  assert.equal(
    JSON.parse((await relay.delivery(host.id, genuine)).data).event_id,
    forged.eventId,
    "Another Dispatch event took the forged id"
  );
  const [attempt] = await scenarios.shown(host, attempted);
  assert(attempt?.text.includes("envoy:"), "The attempt that never showed did not come as a card");
  await scenarios.handled(host, marker("bare-old-key"), "card", {
    ...bare,
    source_event_id: bare.event_id,
  });
  for (const [state, message] of Object.entries(commands)) {
    await until(
      `the settled ${state} command`,
      () =>
        host
          .records()
          .find(
            (row) => row.kind === "completion" && row.payload.identity.person?.id === message.id
          ),
      120_000
    );
    assert.equal(
      host.shown(`/host-records-${state}-`).length,
      0,
      `The old ${state} command reached the agent`
    );
    assert(
      !model.requests.some(({ whole }) => whole.includes(message.body)),
      `The old ${state} command reached the model`
    );
    const answer =
      state === "missing"
        ? `${message.body} was not run: a Codex session runs only the commands typed at its own terminal; nothing was sent`
        : `${message.body}: its result is not known.`;
    if (state !== "answered")
      assert(
        await told(scenarios, message.id, answer),
        `Dispatch was not told of the ${state} command: ${answer}`
      );
  }
  await scenarios.handled(host, marker("after-the-upgrade"));
  assert.deepEqual(
    [turnsPath, replayPath].map((path) => readFileSync(path, "utf8")),
    left,
    "An old writer still changes the base release's files"
  );
  await hiddenAndToldOnce(retried, inEachMode);
  await host.capture("upgraded");
}

export async function returned(scenarios: CodexScenarios, dir: string): Promise<void> {
  const { relay, install } = scenarios;
  const { base, head } = install;
  if (base === undefined)
    throw new Refusal("upgrade/return-and-back requires --base <40-hex commit>");
  const host = scenarios.host(join(dir, "returned"));
  await host.start(base);
  await returnAndBack({
    relay,
    dir: host.dir,
    session: () => host.id,
    handle: async (label, from) => {
      const sent = await scenarios.send(host, marker(label), from === "person" ? "person" : "card");
      await scenarios.shown(host, sent.words);
      await relay.done(sent.delivery);
      await host.idle();
      return sent;
    },
    changeBuild: async (build, between) => {
      await host.capture(`before-${build}-${host.generation}`);
      await host.kill();
      await between?.();
      await host.installPlugin(build === "base" ? base : head, "upgrade");
      await host.resume();
      await host.idle();
    },
    follow: (topic) => host.follow(topic),
    unfollow: (topic) => host.follow(topic, true),
    interests: () => host.interests(),
    shown: (words, expected) => scenarios.shown(host, words, expected),
    rows: async (words) => host.shown(words).length,
    again: async (sent, expected) => {
      await scenarios.repeated(host, sent, expected);
      await scenarios.handed(host, sent.delivery.data, sent.words, expected);
    },
  });
  await host.capture("returned-and-back");
}

export async function upgradedWithoutRecord(scenarios: CodexScenarios, dir: string): Promise<void> {
  const { relay, install } = scenarios;
  if (install.base === undefined)
    throw new Refusal("lost-record/unseen-post requires --base <40-hex commit>");
  const host = scenarios.host(join(dir, "upgraded"));
  await host.start(install.base);
  await unseenPost({
    relay,
    session: host.id,
    follow: (topic) => host.follow(topic),
    shown: async (words) => {
      await scenarios.shown(host, words);
      await host.idle();
    },
    leave: async () => {
      await host.capture("base-release");
      await host.kill();
      const replay = join(host.stateDir, `replay-${host.id}.json`);
      if (!existsSync(replay)) throw new Refusal(`The base release wrote no ${replay}`);
      rmSync(replay);
    },
    upgrade: async () => {
      await host.installPlugin(install.head, "upgrade");
      await host.resume();
    },
  });
  await host.capture("upgraded-without-record");
}

async function broughtTo(
  scenarios: CodexScenarios,
  fork: CodexHost,
  sent: Pick<Sent, "words" | "delivery">,
  expected: number
): Promise<void> {
  await scenarios.relay.replay(sent.delivery, fork.id);
  await scenarios.shown(fork, sent.words, expected);
  await fork.idle();
}

async function heldWithoutAncestor(
  scenarios: CodexScenarios,
  fork: CodexHost,
  name: string,
  damage: () => void,
  repair: () => void
): Promise<void> {
  const { relay } = scenarios;
  const own = fork.rollouts().map(({ path }) => path);
  const words = marker(`mail-with-a-${name}-ancestor`);
  const since = relay.deliveries.length;
  const copies = () =>
    relay.deliveries
      .slice(since)
      .filter((row) => row.session === fork.id && row.data.includes(words));
  try {
    await fork.kill();
    const from = fork.events().length;
    await fork.resume(false, damage);
    await until("the restarted plugin to read its records", () =>
      fork.events().length > from ? true : undefined
    );
    await relay.publish(fork.id, words);
    await Bun.sleep(10_000);
    for (const copy of copies()) relay.assertHeld(copy);
    assert(
      own.every((path) => !readFileSync(path, "utf8").includes(words)),
      `Mail showed while its ${name} ancestor could not be read`
    );
  } finally {
    repair();
  }
  await scenarios.shown(fork, words);
  await scenarios.committed(fork, await scenarios.relay.settled(fork.id, words, since));
  await fork.idle();
}

export async function forkedCards(scenarios: CodexScenarios, dir: string): Promise<void> {
  const { relay } = scenarios;
  const source = await scenarios.started(join(dir, "source"));
  const topic = `notifications.team.host-records-fork-${randomUUID()}`;
  await source.follow(topic);
  const older = await scenarios.handled(source, marker("card-in-the-first-rollout"));
  const anchor = marker("source-anchor");
  await source.prompt(anchor);
  const suffixed = await source.goBack(anchor, marker("source-after-the-step"));
  const inherited = await scenarios.handled(source, marker("card-in-the-suffixed-rollout"));
  const lastOrdinal = (rollout: Rollout): number => rollout.rows.at(-1)!.row.ordinal;
  const newest = (): Rollout => source.rollouts().at(-1)!;
  while (lastOrdinal(newest()) < 100) await source.prompt(marker("source-turn"));

  const fork = scenarios.host(join(dir, "fork"), "no-daemon", source);
  await fork.fork(source.id);
  const control = scenarios.host(join(dir, "past-the-cutoff-control"), "no-daemon", source);
  await control.fork(source.id);
  await control.kill();
  for (const each of [fork, control]) {
    const [rollout] = each.rollouts();
    assert.equal(rollout?.meta.forked_from_id, source.id);
    assert.equal(
      rollout?.base?.thread_id,
      suffixed.rolloutId,
      "The fork does not go on from the source's suffixed rollout"
    );
    const raw = readFileSync(rollout!.path, "utf8");
    assert(
      !raw.includes(older.words) && !raw.includes(inherited.words),
      "The fork copied its source's rows, so it proves nothing about history_base"
    );
  }
  const { base } = fork.rollouts()[0]!;
  await fork.follow(topic);

  const postWords = marker("topic-post-after-the-fork");
  const since = relay.deliveries.length;
  await relay.publish(source.id, postWords, {}, topic);
  const post = { words: postWords, delivery: await relay.delivery(source.id, postWords, since) };
  await scenarios.shown(source, postWords);
  await scenarios.committed(source, post.delivery);
  assert(
    source.shown(postWords)[0]!.start >= base!.end_byte_offset,
    "The source handled the post before the fork's cutoff"
  );
  await scenarios.shown(fork, postWords);
  await source.idle();
  await fork.idle();
  for (const card of [older, inherited]) await broughtTo(scenarios, fork, card, 0);
  await broughtTo(scenarios, fork, post, 1);
  await fork.capture("inherited-cards-held-back");

  const inner = marker("fork-anchor");
  await fork.prompt(inner);
  const step = await fork.goBack(inner, marker("fork-after-the-step"));
  assert.equal(step.base?.thread_id, fork.id);
  await source.kill();
  await fork.kill();
  deleteRecords(fork);
  await fork.resume();
  for (const card of [older, inherited]) await broughtTo(scenarios, fork, card, 0);
  await broughtTo(scenarios, fork, post, 1);
  await fork.capture("fork-after-its-own-step");

  await heldWithoutAncestor(
    scenarios,
    fork,
    "missing",
    () => renameSync(suffixed.path, `${suffixed.path}.away`),
    () => renameSync(`${suffixed.path}.away`, suffixed.path)
  );
  const whole = readFileSync(suffixed.path);
  const end = whole.indexOf(10, whole.indexOf(10) + 1);
  assert(end > 0 && end < base!.end_byte_offset);
  const broken = Buffer.from(whole);
  broken[end - 1] = 0x78;
  await heldWithoutAncestor(
    scenarios,
    fork,
    "corrupt",
    () => writeFileSync(suffixed.path, broken),
    () => writeFileSync(suffixed.path, whole)
  );

  await fork.kill();
  deleteRecords(fork);
  source.hideCard(inherited.id, [suffixed]);
  await fork.resume();
  await broughtTo(scenarios, fork, inherited, 1);
  await broughtTo(scenarios, fork, older, 0);
  record(join(fork.dir, "negative-controls.jsonl"), {
    at: Date.now(),
    control: "own-rollouts-only",
    rows: 1,
  });

  const [forked] = control.rollouts();
  const later = newest();
  const past = {
    ...forked!.base!,
    end_ordinal_exclusive: lastOrdinal(later) + 1,
    end_byte_offset: later.size,
  };
  const raw = readFileSync(forked!.path, "utf8");
  const moved = raw.replace(JSON.stringify(forked!.base), JSON.stringify(past));
  assert.notEqual(moved, raw);
  assert.equal(
    Buffer.byteLength(moved),
    Buffer.byteLength(raw),
    "The later cutoff moved the fork's own rows"
  );
  writeFileSync(forked!.path, moved);
  deleteRecords(control);
  await control.resume();
  await broughtTo(scenarios, control, post, 0);
  record(join(control.dir, "negative-controls.jsonl"), {
    at: Date.now(),
    control: "ancestor-past-its-cutoff",
    cutoff: forked!.base,
    past,
    rows: 0,
  });
}

export async function recordDeleted(scenarios: CodexScenarios, dir: string): Promise<void> {
  const host = await scenarios.started(dir);
  const queued = await scenarios.handled(host, marker("queued-card"));
  await scenarios.busyWithTool(host, 6);
  const hooked = await scenarios.handled(host, marker("hook-card"));
  assert.equal(host.shown(hooked.words)[0]!.route, "hook");
  await host.capture("before-the-loss");
  await host.kill();
  deleteRecords(host);
  await host.resume();
  for (const sent of [queued, hooked]) {
    await scenarios.repeated(host, sent);
    await scenarios.handed(host, sent.delivery.data, sent.words, 1);
  }
  await scenarios.repeated(host, await scenarios.handled(host, marker("after-the-loss")));
  await host.capture("rebuilt");

  await host.kill();
  deleteRecords(host);
  host.hideCard(queued.id);
  await host.resume();
  await scenarios.handed(host, queued.delivery.data, queued.words, 2);
  record(join(host.dir, "negative-controls.jsonl"), {
    at: Date.now(),
    control: "empty-records-without-the-row",
    rows: 2,
  });
}

export async function quotedNative(scenarios: CodexScenarios, dir: string): Promise<void> {
  const { relay } = scenarios;
  const host = await scenarios.started(dir);
  const card = await scenarios.handled(host, marker("real-card"));
  const quoted = randomUUID();
  const words = marker("quoted-card");
  await scenarios.handled(
    host,
    marker("person-who-quotes"),
    "person",
    {},
    [
      "",
      "envoy:",
      `  mark: ${marksOf({ sessionId: host.id, source: "dispatch", eventId: quoted }, "another store's secret").join(" ")}`,
      `  id: ${quoted}`,
      "  from: host-records-driver",
      `  message: ${words}`,
      `a:native:msg_${randomUUID()} sessionId=${host.id}`,
    ].join("\n")
  );
  await host.kill();
  deleteRecords(host);
  await host.resume();
  await scenarios.repeated(host, card);
  assert.equal(host.shown(words).length, 1);
  const genuine = await scenarios.send(host, words, "card", {
    event_id: quoted,
    source_event_id: quoted,
    dedupe_key: `host-records-${quoted}`,
  });
  await scenarios.shown(host, words, 2);
  await scenarios.committed(host, genuine.delivery);
  await relay.done(genuine.delivery);
  await host.capture("quotation-is-no-card");
}

export async function follows(scenarios: CodexScenarios, dir: string): Promise<void> {
  const { relay } = scenarios;
  const host = await scenarios.started(dir);
  const topic = `notifications.team.host-records-${randomUUID()}`;
  await host.follow(topic);
  const post = async (name: string): Promise<string> => {
    const words = marker(name);
    await relay.publish(host.id, words, {}, topic);
    return words;
  };
  const first = await post("while-up");
  await scenarios.shown(host, first);
  await host.idle();
  const known: string[] = [first];
  for (const [name, forget] of [
    ["known-to-both", async () => {}],
    ["known-to-the-host-only", () => relay.deleteInterestRow(host.id)],
    ["known-to-the-listener-only", async () => deleteRecords(host)],
  ] as const) {
    await host.kill();
    await forget();
    const owed = await post(name);
    await host.resume();
    await scenarios.shown(host, owed);
    await host.idle();
    known.push(owed);
    assert((await host.interests()).includes(topic), `The follow was lost when ${name}`);
    for (const words of known)
      assert.equal(host.shown(words).length, 1, `A followed post showed again when ${name}`);
    await host.capture(name);
  }
}

export async function newSession(scenarios: CodexScenarios, dir: string): Promise<void> {
  const { relay } = scenarios;
  const host = await scenarios.started(dir);
  const topic = `notifications.team.host-records-${randomUUID()}`;
  await host.follow(topic);
  const id = randomUUID();
  const event = { event_id: id, source_event_id: id, dedupe_key: `host-records-${id}` };
  const first = await scenarios.handled(host, marker("one-event-to-two-sessions"), "card", event);
  const before = host.id;
  const next = await host.newSession();
  const owed = marker("owed-to-the-session-before");
  await relay.publish(before, owed, {}, topic);
  const own = await scenarios.handled(host, marker("mail-of-the-new-session"));
  const second = await scenarios.handled(host, first.words, "card", event);
  await scenarios.repeated(host, second);
  await scenarios.handed(host, second.delivery.data, second.words, 1);
  assert(
    !(await host.interests()).includes(topic),
    "The new session follows the topic of the session before it"
  );
  assert.equal(
    host.shown(owed).length,
    0,
    "The new session got the topic of the session before it"
  );
  await host.capture("new-session");
  await host.kill();
  host.thread = before;
  await host.resume();
  await scenarios.shown(host, owed);
  assert((await host.interests()).includes(topic), "The resumed session lost its own follow");
  assert.equal(host.shown(own.words).length, 0);
  await scenarios.repeated(host, first);
  await scenarios.handed(host, first.delivery.data, first.words, 1);
  record(join(host.dir, "sessions.jsonl"), { at: Date.now(), before, next, topic });
  await host.capture("resumed-session");
}

export async function originCollision(scenarios: CodexScenarios, dir: string): Promise<void> {
  const { relay } = scenarios;
  const host = await scenarios.started(dir);
  const issue = await relay.ensureIssue("CORG", "Codex origin proof");
  await host.follow(`notifications.dispatch.issue.${issue}.>`);
  const forged = await forgeNextEvent(scenarios);
  await scenarios.handled(host, forged.words, "card", forged.additions);
  const words = marker("dispatch-after-forged");
  const since = relay.deliveries.length;
  await relay.commentIssue(issue, words);
  const delivery = await relay.delivery(host.id, words, since);
  assert.equal(
    JSON.parse(delivery.data).event_id,
    forged.eventId,
    "Another Dispatch event took the forged id"
  );
  await scenarios.shown(host, words);
  await scenarios.committed(host, delivery);
  await relay.done(delivery);
  await scenarios.repeated(host, { words, delivery });

  const genuine = await scenarios.handled(host, marker("dispatch-before-forged"), "person");
  const copied = marker("forged-after-dispatch");
  await scenarios.handled(host, copied, "card", {
    ...JSON.parse(genuine.delivery.data),
    source: "agent",
    source_session: "unprivileged-session",
    payload_summary: copied,
    payload: copied,
  });
  await scenarios.repeated(host, genuine);
  await host.capture("both-origins-shown");
}

async function tellsEachLoss(
  scenarios: CodexScenarios,
  host: CodexHost,
  quiet: CodexHost,
  leave: () => Promise<void>,
  comeBack: () => Promise<void>
): Promise<void> {
  const { relay } = scenarios;
  const gaps = (of: CodexHost) => of.records().filter((row) => row.kind === "gap");
  for (const each of [host, quiet]) await scenarios.handled(each, marker("before-the-loss"));
  for (const losses of [1, 2]) {
    await leave();
    const lost = marker(`lost-${losses}`);
    const { ack } = await relay.publish(host.id, lost);
    await relay.expireStreamThrough(ack.stream, ack.seq);
    await comeBack();
    await until(
      `${losses} saved gaps`,
      () => (gaps(host).length === losses ? true : undefined),
      180_000
    );
    const told = gaps(host).at(-1)!.payload.effect.row.location;
    assert(
      host
        .rollouts()
        .some(
          ({ path, rows }) =>
            path === told.fileId && rows.some(({ start }) => start === told.startByte)
        ),
      "The gap's record names no row of the conversation"
    );
    assert.equal(host.shown(lost).length, 0, "The expired message still came");
    await host.capture(`told-of-loss-${losses}`);
    for (const each of [host, quiet]) {
      await each.kill();
      await each.resume();
      await scenarios.handled(each, marker("ordinary-restart"));
    }
    assert.equal(gaps(host).length, losses, "An ordinary restart told the loss again");
    assert.equal(gaps(quiet).length, 0, "A session that lost nothing was told of a loss");
  }
}

function requireKeyedGaps({ rig }: CodexScenarios): void {
  if (!rig.listenerBinary || !readFileSync(rig.listenerBinary).includes("Envoy-Gap-Stream-Id")) {
    throw new Refusal(
      "The tested head's listener has no keyed gap wire (Envoy-Gap-Stream-Id): join the expiry listener change first"
    );
  }
}

export async function expiryLosses(scenarios: CodexScenarios, dir: string): Promise<void> {
  requireKeyedGaps(scenarios);
  const host = await scenarios.started(join(dir, "losing"));
  const quiet = await scenarios.started(join(dir, "quiet-control"));
  await tellsEachLoss(
    scenarios,
    host,
    quiet,
    () => host.kill(),
    () => host.resume()
  );
}

export async function reconnectLosses(scenarios: CodexScenarios, dir: string): Promise<void> {
  requireKeyedGaps(scenarios);
  const gate = await NatsGate.open(scenarios.rig.nats);
  try {
    const host = scenarios.host(join(dir, "losing"), "no-daemon", undefined, gate.url);
    await host.start();
    const quiet = await scenarios.started(join(dir, "quiet-control"));
    await tellsEachLoss(
      scenarios,
      host,
      quiet,
      async () => gate.cut(),
      async () => gate.restore()
    );
  } finally {
    gate.close();
  }
}

export async function unreadMail(scenarios: CodexScenarios, dir: string): Promise<void> {
  requireKeyedGaps(scenarios);
  const host = await scenarios.started(dir);
  const known = await watchKnownSession(scenarios.relay, host.id, host.dir);
  try {
    await unreadLosses({
      relay: scenarios.relay,
      session: host.id,
      stackCommand: scenarios.context.stackCommand,
      beforeLeave: async (label) => {
        if (process.env.HOST_RECORDS_CONFIRM_FIRST === "1" && label !== "first") await known.confirmed();
        record(join(host.dir, "known-session.jsonl"), { at: Date.now(), what: "driver", leavesBefore: label });
      },
      leave: () => host.kill(),
      comeBack: () => host.resume(),
      handle: async (label) => {
        await scenarios.handled(host, marker(label));
      },
      rows: async (words) => host.shown(words).map(({ text }) => text),
    });
  } finally {
    await known.stop();
  }
}

export async function databaseRestore(scenarios: CodexScenarios, dir: string): Promise<void> {
  const { relay } = scenarios;
  const host = await scenarios.started(dir);
  await newEventsAfterRestore({
    relay,
    session: host.id,
    dir: host.dir,
    project: "CRST",
    stackCommand: scenarios.context.stackCommand,
    dispatchSql: (sql) => dispatchSql(scenarios, sql),
    follow: (topic) => host.follow(topic),
    handled: async (words, delivery) => {
      await scenarios.shown(host, words);
      await scenarios.committed(host, delivery);
      await relay.done(delivery);
      await host.idle();
    },
    rows: async (words) => host.shown(words).length,
  });
}
