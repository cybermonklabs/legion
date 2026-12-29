import assert from "node:assert/strict";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { newRegistration, registeredProcess } from "./host-records-host";
import type { PiHost } from "./host-records-pi-host";
import { asJsonl, piEntries, piRecords, piRows, piTag, teamTopic } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { type Json, jsonl, matching, record, Refusal, until } from "./host-records-runtime";

interface Conversation {
  readonly session: string;
  readonly path: string;
  readonly pid: number;
}

interface Mail {
  readonly words: string;
  readonly envelope: Json;
  readonly delivery: Json;
}

interface ForkRun {
  readonly variant: "main" | "upgraded" | "fresh";
  readonly first: Conversation;
  readonly fork: Conversation;
  readonly sourceTopics: readonly string[];
  readonly copyTimeTopics: readonly string[];
  readonly normalizedCopyTimeTopics: readonly string[];
  readonly topics: readonly string[];
  readonly normalizedTopics: readonly string[];
}

interface ForkTopics {
  readonly kept: string;
  readonly old: string;
  readonly current: string;
}

const OLDER_ENTRY_KINDS: Readonly<Record<string, true>> = {
  "envoy-dispatch-command-receipt": true,
  "envoy-dispatch-handled-attempt": true,
  "envoy-replay-delivered": true,
  "envoy-dispatch-message-taken": true,
  "envoy-replay-state": true,
  "envoy-consumer-state": true,
  "envoy-stop-withdrawn": true,
};

function writeJson(path: string, value: unknown): void {
  writeFileSync(path, `${JSON.stringify(value, null, 2)}\n`, { mode: 0o600 });
}

async function idle(host: PiHost): Promise<Conversation> {
  return until("the Pi conversation to be idle before the fork or switch", async () => {
    const state = await host.state();
    return state.streaming === false && state.settled === true && state.queued === 0
      ? { session: state.session, path: state.transcript, pid: state.pid }
      : undefined;
  }, 120_000);
}

async function visible(host: PiHost, session: string, words: string): Promise<Json[]> {
  return matching(asJsonl(piRows(await host.journal(session), session)), session, words);
}

async function savedMail(
  scenarios: PiScenarios,
  host: PiHost,
  session: string,
  words: string,
  floor: number,
  records: boolean,
  operation: string
): Promise<Mail> {
  const delivery = await until(operation, async () => {
    const rows = await visible(host, session, words);
    assert(rows.length <= 1, `Pi fork duplicated a visible message: ${words}`);
    const done = scenarios.relay.answered(session, words, floor);
    if (rows.length !== 1 || done === undefined) return undefined;
    const envelope = JSON.parse(done.data) as Json;
    if (records) {
      const owned = piRecords(await host.journal(session)).filter(({ kind, sessionId, payload }) =>
        kind === "completion" && sessionId === session && payload.identity?.eventId === envelope.event_id
      );
      assert(owned.length <= 1, "The Pi conversation wrote two completions for one publication");
      if (owned.length !== 1) return undefined;
    }
    return done;
  }, 120_000);
  return { words, envelope: JSON.parse(delivery.data) as Json, delivery };
}

async function post(
  scenarios: PiScenarios,
  host: PiHost,
  session: string,
  name: string,
  records: boolean,
  subject?: string
): Promise<Mail> {
  const words = piTag(name);
  const floor = scenarios.relay.deliveries.length;
  await scenarios.relay.publish(session, words, {}, subject);
  return savedMail(scenarios, host, session, words, floor, records, `the active session to handle ${name}`);
}

function normalizeTopics(topics: readonly string[], first: Conversation, fork: Conversation, followed: ForkTopics): string[] {
  return topics.map((value) => value
    .replaceAll(first.session, "<first-session>")
    .replaceAll(fork.session, "<fork-session>")
    .replaceAll(followed.kept, "<kept-topic>")
    .replaceAll(followed.current, "<new-topic>")
    .replaceAll(followed.old, "<unfollowed-topic>")
  ).sort();
}

async function topicMail(
  scenarios: PiScenarios,
  host: PiHost,
  fork: Conversation,
  followed: ForkTopics,
  records: boolean,
  directory: string
): Promise<{ readonly forbidden: string; readonly floor: number }> {
  mkdirSync(directory, { recursive: true });
  const floor = scenarios.relay.deliveries.length;
  const forbidden = piTag("mail-on-topic-unfollowed-before-the-copy");
  const published = await scenarios.relay.publish(fork.session, forbidden, {}, followed.old);
  writeJson(join(directory, "unfollowed-topic-publication.json"), { fork, followed, floor, forbidden, published });
  const kept = await post(scenarios, host, fork.session, "mail-on-kept-topic-after-the-fork", records, followed.kept);
  const current = await post(scenarios, host, fork.session, "mail-on-newly-followed-topic-after-the-fork", records, followed.current);
  await idle(host);
  await assertOnce(host, fork, kept, records);
  await assertOnce(host, fork, current, records);
  await noUnfollowedMail(scenarios, host, fork, forbidden, floor);
  writeJson(join(directory, "topic-mail.json"), {
    fork, followed, forbidden, published, floor, kept, current,
    deliveries: scenarios.relay.deliveries.slice(floor).filter(({ session }) => session === fork.session).map((delivery) => ({ ...delivery, answers: scenarios.relay.answers(delivery) })),
  });
  return { forbidden, floor };
}

async function noUnfollowedMail(
  scenarios: PiScenarios,
  host: PiHost,
  fork: Conversation,
  words: string,
  floor: number
): Promise<void> {
  assert.equal((await visible(host, fork.session, words)).length, 0, "The fork showed mail on the topic unfollowed before the copy");
  assert.deepEqual(
    scenarios.relay.deliveries.slice(floor).filter(({ session, data }) => session === fork.session && data.includes(words)),
    [],
    "The fork received mail on the topic unfollowed before the copy"
  );
}

async function capture(
  host: PiHost,
  conversations: readonly Conversation[],
  directory: string,
  label: string
): Promise<void> {
  writeFileSync(join(directory, `${label}-program.log`), host.programLog(), { mode: 0o600 });
  for (const conversation of conversations) {
    const prefix = join(directory, `${label}-${conversation.session}`);
    let raw: string;
    if (host.storage === "sql") {
      const path = conversation.path.replaceAll("'", "''");
      const rows = await host.sql(
        `select row_to_json(t) from (select kind,start_offset,byte_len,content from (select 0 kind,0::bigint start_offset,byte_len,content from public.omp_session_files where path='${path}' union all select 1,start_offset,null,content from public.omp_session_files_parts where path='${path}') p order by kind,start_offset) t`
      );
      writeJson(`${prefix}-sql-rows.json`, rows);
      let offset = 0;
      for (const row of rows) {
        assert.equal(row.start_offset, offset, "The SQL fork journal has a missing or overlapping part");
        offset += Buffer.byteLength(row.content);
      }
      assert.equal(rows[0]?.byte_len, offset, "The SQL fork journal's byte length differs from its stored parts");
      raw = rows.map(({ content }) => content).join("");
    } else raw = await host.journal(conversation.session);
    writeFileSync(`${prefix}-journal.jsonl`, raw, { mode: 0o600 });
    writeFileSync(`${prefix}-transcript.jsonl`, asJsonl(piRows(raw, conversation.session)), { mode: 0o600 });
    writeFileSync(`${prefix}-records.jsonl`, asJsonl(piRecords(raw)), { mode: 0o600 });
  }
  for (const name of ["output", "events", "stderr"])
    writeFileSync(join(directory, `${label}-${name}.log`), await host.file(name), { mode: 0o600 });
}

async function exclusiveLease(host: PiHost, conversation: Conversation, directory: string): Promise<void> {
  if (host.storage !== "sql") return;
  const rows = await host.sql(
    `select row_to_json(t) from (select session_id,holder,pid,acquired_at,heartbeat_at from public.omp_session_leases where session_id='${conversation.session}') t`
  );
  record(join(directory, "leases.jsonl"), { at: Date.now(), conversation, rows });
  assert.equal(rows.length, 1, "The SQL Pi conversation has no exclusive lease");
  assert.equal(rows[0]!.pid, conversation.pid, "Another process owns the SQL Pi conversation");
}

async function switchTo(host: PiHost, conversation: Conversation): Promise<void> {
  await idle(host);
  assert.notEqual((await host.omp({ type: "switch_session", sessionPath: conversation.path })).cancelled, true);
  assert.deepEqual(await idle(host), conversation, "The real Pi program did not return to the selected conversation");
}

async function assertOnce(host: PiHost, conversation: Conversation, mail: Mail, records: boolean): Promise<void> {
  const raw = await host.journal(conversation.session);
  const rows = matching(asJsonl(piRows(raw, conversation.session)), conversation.session, mail.words);
  assert.equal(rows.length, 1, `Pi fork duplicated or lost a visible message: ${mail.words}`);
  if (!records) return;
  const owned = piRecords(raw).filter(({ kind, sessionId, payload }) =>
    kind === "completion" && sessionId === conversation.session && payload.identity?.eventId === mail.envelope.event_id
  );
  assert.equal(owned.length, 1, "The active Pi conversation has no unique completion for its own mail");
  const completion = owned[0]!;
  const effect = completion.payload.outcome.effect ?? completion.payload.outcome.evidence?.effect;
  assert.deepEqual(
    {
      binding: { sessionId: completion.sessionId, journalId: completion.journalId },
      recipient: completion.payload.identity.sessionId,
      rowBinding: effect?.row.binding,
      entry: effect?.row.location.entryId,
    },
    {
      binding: { sessionId: conversation.session, journalId: conversation.session },
      recipient: conversation.session,
      rowBinding: { sessionId: conversation.session, journalId: conversation.session },
      entry: rows[0]!.uuid,
    },
    "The fork adopted another session's completion binding instead of recording its own row"
  );
}

async function runFork(
  scenarios: PiScenarios,
  directory: string,
  followed: ForkTopics,
  variant: ForkRun["variant"]
): Promise<ForkRun> {
  mkdirSync(directory, { recursive: true });
  const storage = process.env.HOST_RECORDS_PI_STORAGE === "sql" ? "sql" : "file";
  const host = scenarios.pi(directory, { storage });
  const records = variant !== "main";
  const plugin = variant === "main" ? scenarios.rig.basePlugin! : scenarios.rig.plugin;
  const conversations: Conversation[] = [];
  let reached = false;
  let failed = false;
  try {
    let first: Conversation;
    let fork: Conversation;
    let handled: Mail;
    let personWords: string;
    let sourceTopics: string[];
    try {
      await host.start(false, variant === "fresh" ? plugin : scenarios.rig.basePlugin!);
      await scenarios.follow(host, followed.old);
      await scenarios.follow(host, followed.kept);
      first = await idle(host);
      conversations.push(first);
      assert.equal(first.session, host.id);
      await exclusiveLease(host, first, directory);
      if (variant === "upgraded") {
        const earlier = await post(scenarios, host, first.session, "handled-on-main-before-the-upgrade", false);
        await idle(host);
        const earlierRaw = await host.journal();
        assert.equal(piRecords(earlierRaw).length, 0, "The main baseline already wrote the candidate's host records");
        const older = piEntries(earlierRaw).findLast(({ type, customType }) => type === "custom" && customType === "envoy-replay-state");
        assert(older !== undefined, "The actual main session has no older replay state before the upgrade");
        assert(older.data?.topics?.includes(followed.old), "The actual main plugin did not save the topic that will be unfollowed after takeover");
        assert(older.data?.topics?.includes(followed.kept), "The actual main plugin did not save the topic that stays followed");
        writeJson(join(directory, "main-saved-topics-before-upgrade.json"), { first, followed, replayState: older });
        await capture(host, [first], directory, "before-upgrade");
        const previous = first;
        await host.kill();
        await host.start(true, plugin);
        first = await idle(host);
        conversations[0] = first;
        assert.equal(first.session, previous.session, "The upgrade did not resume the main session");
        assert.equal(first.path, previous.path, "The upgrade did not resume the actual main journal");
        assert.notEqual(first.pid, previous.pid, "The candidate did not start in a new program at the upgrade");
        handled = await post(scenarios, host, first.session, "handled-after-the-real-main-upgrade", true);
        await assertOnce(host, first, earlier, true);
        assert(piRecords(await host.journal()).some(({ kind }) => kind === "initialization"), "The candidate has not completed takeover before the topic changes");
        writeJson(join(directory, "takeover.json"), { baseline: scenarios.selection.base, previous, current: first, earlier, handled });
        await capture(host, [first], directory, "after-takeover-before-topic-changes");
      } else {
        handled = await post(scenarios, host, first.session, "handled-before-the-real-fork", records);
      }

      await host.prompt(`HOST-RECORDS-UNFOLLOW:${followed.old}`);
      await scenarios.awaitFollow(first.session, followed.old, false);
      await scenarios.follow(host, followed.current);
      personWords = piTag("person-handled-before-the-real-fork");
      const personFloor = scenarios.relay.deliveries.length;
      await scenarios.relay.person(first.session, personWords, "steer");
      await savedMail(scenarios, host, first.session, personWords, personFloor, records, "the first session to finish the person's message before the fork");
      await idle(host);
      const original = await host.journal(first.session);
      const copied = piRecords(original);
      const olderEntries = piEntries(original).filter(({ type, customType }) => type === "custom" && Object.hasOwn(OLDER_ENTRY_KINDS, customType));
      if (records) {
        for (const kind of ["initialization", "completion", "hand-over", "follow-change"])
          assert(copied.some((row) => row.kind === kind), `The real first session has no ${kind} record to copy`);
        assert(copied.every(({ sessionId, journalId }) => sessionId === first.session && journalId === first.session));
      }
      if (variant === "fresh")
        assert.deepEqual(olderEntries, [], "The fresh candidate session has an older plugin entry, so this is not the no-older-entry fork case");
      sourceTopics = [...await scenarios.topics(first.session)].sort();
      assert(!sourceTopics.includes(followed.old), "The source still follows the topic that was unfollowed before the copy");
      assert(sourceTopics.includes(followed.kept), "The source lost the topic that must stay followed");
      assert(sourceTopics.includes(followed.current), "The source does not follow the topic added before the copy");
      writeJson(join(directory, "copy-time-source-topics.json"), { first, followed, actual: sourceTopics, olderEntries, copiedRecords: copied });
      await capture(host, [first], directory, "before-fork");
      const result = await host.omp({ type: "fork" });
      assert.equal(result.cancelled, false, "The real Pi fork was cancelled");
      fork = await idle(host);
      assert.notEqual(fork.session, first.session, "Pi did not mint a fork session id");
      assert.notEqual(fork.path, first.path, "Pi did not create a fork journal");
      assert.equal(fork.pid, first.pid, "Forking replaced the real Pi program");
      conversations.push(fork);
      const forkRaw = await host.journal(fork.session);
      const header = jsonl(forkRaw).find(({ type }) => type === "session");
      assert.equal(header?.id, fork.session, "The fork's id is not derived from its actual journal");
      assert.equal(header?.parentSession, first.session, "The real fork journal does not name its parent session");
      const forkEntries = new Map(piEntries(forkRaw).map((entry) => [entry.id, entry]));
      for (const entry of piEntries(original)) {
        assert(forkEntries.has(entry.id), `Pi did not copy source entry ${entry.id}`);
        const hostRecord = entry.type === "custom" && entry.customType === "envoy-host-record";
        const card = entry.type === "custom_message" && entry.customType === "envoy-message";
        const user = entry.type === "message" && entry.message?.role === "user";
        if (hostRecord || card || user)
          assert.deepEqual(forkEntries.get(entry.id), entry, `Pi changed a copied host record, envoy card or user message ${entry.id}`);
      }
      const forkRecords = new Map(piRecords(forkRaw).map((row) => [row.id, row]));
      for (const row of copied)
        assert.deepEqual(forkRecords.get(row.id), row, "A copied host record was rewritten to the fork's binding");
      assert((await visible(host, fork.session, handled.words)).length >= 1, "The fork did not copy the handled publication");
      assert((await visible(host, fork.session, personWords)).length >= 1, "The fork did not copy the person's message");
      writeJson(join(directory, "derivation.json"), {
        variant,
        baseline: scenarios.selection.base,
        sourcePin: scenarios.rig.ompPin,
        storage: host.storage,
        exclusive: true,
        first,
        fork,
        oldBinding: { sessionId: first.session, journalId: first.session },
        newBinding: { sessionId: fork.session, journalId: fork.session },
        followed,
        sourceTopics,
        olderEntries,
        header,
        copiedRecords: copied,
        handled,
        personWords,
      });
      await capture(host, conversations, directory, "fork-created");
      reached = true;
    } catch (error) {
      throw new Refusal(`Pi fork setup not reached: ${error instanceof Error ? error.message : String(error)}`);
    }
    if (records) {
      assert.equal((await visible(host, fork.session, handled.words)).length, 1, "Pi fork repeated the copied handled publication at the fork");
      assert.equal((await visible(host, fork.session, personWords)).length, 1, "Pi fork repeated the copied person's message at the fork");
    }

    let copyTimeTopics: string[] = [];
    if (!records) {
      await until("the actual main fork's copy-time topic list to register", async () => {
        copyTimeTopics = [...await scenarios.topics(fork.session)].sort();
        return copyTimeTopics.includes(`notifications.agent.${fork.session}`) ? true : undefined;
      }, 45_000);
    } else copyTimeTopics = [...await scenarios.topics(fork.session)].sort();
    const normalizedCopyTimeTopics = normalizeTopics(copyTimeTopics, first, fork, followed);
    if (!records) {
      assert(!copyTimeTopics.includes(followed.old), "The main fork's copy-time current list still contains the unfollowed topic");
      assert(copyTimeTopics.includes(followed.kept), "The main fork's copy-time current list lacks the kept topic");
      assert(copyTimeTopics.includes(followed.current), "The main fork's copy-time current list lacks the newly followed topic");
    }
    writeJson(join(directory, "copy-time-fork-topics.json"), { first, fork, followed, sourceTopics, raw: copyTimeTopics, normalized: normalizedCopyTimeTopics });
    const previous = fork;
    const ended = await registeredProcess(scenarios.rig.listener, fork.session);
    await host.kill();
    const launch = host.launch.bind(host);
    host.launch = (resume, selectedPlugin) => ({
      ...launch(resume, selectedPlugin),
      session: fork.session,
    });
    try {
      await host.start(true, plugin, false);
    } finally {
      host.launch = launch;
    }
    const state = await host.state();
    assert.equal(state.session, fork.session, "The new process did not resume the actual Pi-minted fork id");
    assert.equal(state.transcript, fork.path, "The new process did not resume the real fork journal");
    assert.notEqual(state.pid, previous.pid, "The fork startup case reused the original program");
    fork = { ...fork, pid: state.pid };
    first = { ...first, pid: state.pid };
    conversations[0] = first;
    conversations[1] = fork;
    writeJson(join(directory, "fork-new-process.json"), { previous, current: fork, registrationBefore: ended, state });

    let topics: string[];
    let normalizedTopics: string[];
    if (!records) {
      await newRegistration(scenarios.rig.listener, fork.session, ended, "the actual main fork's registration in its new process", 120_000);
      const topicProof = await topicMail(scenarios, host, fork, followed, false, join(directory, "topic-mail"));
      topics = [...await scenarios.topics(fork.session)].sort();
      assert(!topics.includes(followed.old), "The main fork restored an unfollowed topic instead of its copy-time list");
      assert(topics.includes(followed.kept), "The main fork lost its kept topic");
      assert(topics.includes(followed.current), "The main fork lost its copy-time followed topic");
      normalizedTopics = normalizeTopics(topics, first, fork, followed);
      writeJson(join(directory, "fork-topics.json"), { first, fork, followed, sourceTopics, copyTimeTopics, normalizedCopyTimeTopics, raw: topics, normalized: normalizedTopics });
      await noUnfollowedMail(scenarios, host, fork, topicProof.forbidden, topicProof.floor);
      return { variant, first, fork, sourceTopics, copyTimeTopics, normalizedCopyTimeTopics, topics, normalizedTopics };
    }

    const firstFresh = piTag("mail-only-for-the-original-session");
    const forkFresh = piTag("mail-only-for-the-real-fork");
    const floor = scenarios.relay.deliveries.length;
    const firstPost = await scenarios.relay.publish(first.session, firstFresh);
    const forkPost = await scenarios.relay.publish(fork.session, forkFresh);
    writeJson(join(directory, "new-publications.json"), { first: firstPost, fork: forkPost, floor });
    const own = await savedMail(
      scenarios, host, fork.session, forkFresh, floor, records,
      "Pi fork to show and settle its own new mail without adopting copied host records"
    );
    await newRegistration(scenarios.rig.listener, fork.session, ended, "the candidate fork's registration in its new process", 120_000);
    await idle(host);
    await assertOnce(host, fork, own, records);
    await exclusiveLease(host, fork, directory);
    assert.equal((await visible(host, fork.session, firstFresh)).length, 0, "The fork took the first session's new mail");
    assert.equal(scenarios.relay.answered(first.session, firstFresh, floor), undefined, "The original session's mail was answered while only its fork was open");
    assert.equal((await visible(host, first.session, firstFresh)).length, 0);
    const topicProof = await topicMail(scenarios, host, fork, followed, true, join(directory, "topic-mail"));

    topics = [...await scenarios.topics(fork.session)].sort();
    normalizedTopics = normalizeTopics(topics, first, fork, followed);
    writeJson(join(directory, "fork-topics.json"), { first, fork, followed, sourceTopics, copyTimeTopics, normalizedCopyTimeTopics, raw: topics, normalized: normalizedTopics });
    await scenarios.relay.replay(handled.delivery, fork.session);
    await scenarios.relay.done(await scenarios.relay.deliverDirectly(fork.session, handled.delivery.data));
    assert.equal((await visible(host, fork.session, handled.words)).length, 1, "Pi fork repeated the copied handled publication");
    assert.equal((await visible(host, fork.session, personWords)).length, 1, "Pi fork repeated the copied person's message");

    await switchTo(host, first);
    const originalOwn = await savedMail(scenarios, host, first.session, firstFresh, floor, records, "the original Pi session to receive the mail that waited while its fork was open");
    await scenarios.relay.replay(handled.delivery, first.session);
    await scenarios.relay.done(await scenarios.relay.redeliver(handled.delivery));
    await assertOnce(host, first, handled, records);
    await assertOnce(host, first, originalOwn, records);
    const continued = await post(scenarios, host, first.session, "original-session-goes-on-after-the-fork", records);
    await assertOnce(host, first, continued, records);
    await exclusiveLease(host, first, directory);
    assert.equal((await visible(host, first.session, forkFresh)).length, 0, "The original conversation took its fork's new mail");

    await switchTo(host, fork);
    await assertOnce(host, fork, own, records);
    await noUnfollowedMail(scenarios, host, fork, topicProof.forbidden, topicProof.floor);
    assert.equal((await visible(host, fork.session, firstFresh)).length, 0);
    assert.equal((await visible(host, fork.session, continued.words)).length, 0);
    assert.equal((await visible(host, fork.session, handled.words)).length, 1);
    assert.equal((await visible(host, fork.session, personWords)).length, 1);
    const diverted = scenarios.relay.deliveries.slice(floor).filter(({ session, data }) => session === fork.session && data.includes(firstFresh));
    assert.deepEqual(diverted, [], "The fork held a relay frame addressed only to the original session");
    writeJson(join(directory, "received-done.json"), {
      first, fork, copied: handled,
      own: [originalOwn, own, continued],
      deliveries: scenarios.relay.deliveries.filter(({ session }) => session === first.session || session === fork.session).map((delivery) => ({ ...delivery, answers: scenarios.relay.answers(delivery) })),
    });
    return { variant, first, fork, sourceTopics, copyTimeTopics, normalizedCopyTimeTopics, topics, normalizedTopics };
  } catch (error) {
    failed = true;
    if (!records)
      throw new Refusal(`The actual main fork topic baseline was not established: ${error instanceof Error ? error.message : String(error)}`);
    if (reached && error instanceof Refusal)
      throw new Error(`Pi fork behavior failed after the real fork was created: ${error.message}`);
    throw error;
  } finally {
    try {
      if (conversations.length > 0) await capture(host, conversations, directory, "final");
      record(join(directory, "received-done-final.jsonl"), {
        at: Date.now(), reached,
        deliveries: scenarios.relay.deliveries.filter(({ session }) => conversations.some((conversation) => conversation.session === session)).map((delivery) => ({ ...delivery, answers: scenarios.relay.answers(delivery) })),
      });
    } catch (error) {
      if (!failed) throw error;
      record(join(directory, "capture-failures.jsonl"), { error: String(error) });
    } finally {
      if (host.active) await host.kill();
    }
  }
}

export async function piFork(scenarios: PiScenarios, dir: string): Promise<void> {
  if (!scenarios.selection.base || !scenarios.rig.basePlugin)
    throw new Refusal("lost-record/pi-fork needs --base <exact current-main commit> and its actually packed Pi plugin for the topic comparison");
  if (scenarios.selection.placement !== "local")
    throw new Refusal("lost-record/pi-fork uses the real local Pi program with file or exclusive SQL storage");
  const topicsFor = (variant: ForkRun["variant"]): ForkTopics => ({
    kept: teamTopic(`real-fork-${variant}-kept-through-the-copy`),
    old: teamTopic(`real-fork-${variant}-unfollowed-before-the-copy`),
    current: teamTopic(`real-fork-${variant}-followed-before-the-copy`),
  });
  const baseline = await runFork(scenarios, join(dir, "main-released-baseline"), topicsFor("main"), "main");
  for (const variant of ["upgraded", "fresh"] as const) {
    const candidate = await runFork(scenarios, join(dir, variant), topicsFor(variant), variant);
    writeJson(join(dir, `${variant}-topic-comparison.json`), { baselineCommit: scenarios.selection.base, baseline, candidate });
    assert.deepEqual(candidate.normalizedCopyTimeTopics, baseline.normalizedCopyTimeTopics, `The ${variant} Pi fork's copy-time topics differ from the actual main fork's current topics`);
    assert.deepEqual(candidate.normalizedTopics, baseline.normalizedTopics, `The ${variant} Pi fork's new-process topics differ from the actual main fork's copy-time current topics`);
  }
}
