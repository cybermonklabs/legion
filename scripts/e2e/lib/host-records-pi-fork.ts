import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { newRegistration, registeredProcess } from "./host-records-host";
import type { PiHost } from "./host-records-pi-host";
import { untilHeld, whileHeld } from "./host-records-pi-kill-in-save";
import { asJsonl, piEntries, piRecords, piRows, piTag, teamTopic } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import {
  hostRecords,
  type Json,
  jsonl,
  matching,
  record,
  Refusal,
  rowText,
  sideBySide,
  until,
} from "./host-records-runtime";

type Candidate = "upgraded" | "fresh";
type Variant = "main" | Candidate;
type Storage = "file" | "sql";
type Stage = "in-the-forking-program" | "in-a-new-program" | "after-the-return";

interface Conversation {
  readonly session: string;
  readonly path: string;
  readonly pid: number;
}

interface Mail {
  readonly words: string;
  readonly envelope: Json;
  readonly delivery: Json;
  readonly completion?: Json;
  /** How this run saw that the completion was stored before the `done` answer. Files show it by their size at the answer. */
  readonly order?: "file-size" | "held-save" | "not-observed";
}

/** Mail for a session that is not open, and where the relay's frames stood when it was posted. */
interface Waiting {
  readonly words: string;
  readonly floor: number;
  readonly published: Json;
}

interface ForkTopics {
  readonly kept: string;
  readonly old: string;
  readonly current: string;
}

interface TopicMail {
  readonly forbidden: string;
  readonly floor: number;
}

interface StageMail {
  readonly own: Mail;
  readonly waiting: Waiting;
  readonly topics: TopicMail;
}

interface Run {
  readonly scenarios: PiScenarios;
  readonly host: PiHost;
  readonly directory: string;
  readonly variant: Variant;
  readonly plugin: string;
  /** Whether the plugin that runs keeps host records, which are then judged. Main's does not. */
  readonly records: boolean;
  readonly followed: ForkTopics;
  /** The first conversation and then its fork, each with the program that has it now. */
  readonly conversations: Conversation[];
}

interface Source {
  readonly first: Conversation;
  /** Mail that the first session handled before the fork, so that the fork copies it. */
  readonly copied: readonly Mail[];
}

interface Forked extends Source {
  readonly fork: Conversation;
  readonly person: string;
  readonly sourceTopics: readonly string[];
}

interface ForkRun {
  readonly variant: Variant;
  readonly first: Conversation;
  readonly fork: Conversation;
  readonly sourceTopics: readonly string[];
  readonly copyTimeTopics: readonly string[];
  readonly normalizedCopyTimeTopics: readonly string[];
  readonly topics: readonly string[];
  readonly normalizedTopics: readonly string[];
}

const MAIL_MS = 120_000;
/** Longer than the minute after which the plugin tells the agent that it cannot open the session's records. */
const REGISTER_MS = 120_000;
/** Longer than two heartbeats of the host, each of which can register the session again. */
const STANDS_MS = 2_500;
const QUIET_MS = 2_000;
/** Shorter than the 10 seconds after which the plugin gives up a save and asks again. */
const HELD_MS = 2_000;

/** `pi-fork-wire.py` builds the failures that qualify its controls from these names and the messages that follow them. */
const UPGRADED = "The upgraded session";
const FORK_IN_PLACE = "The fork in the program that forked";
const FORK_RESTARTED = "The fork in a new program";

const OLDER_ENTRY_KINDS: Readonly<Record<string, true>> = {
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

const messageOf = (error: unknown): string => (error instanceof Error ? error.message : String(error));

/** A step that only the driver and main's released plugin take. Its failure says nothing about this build. */
async function setup<Result>(step: string, work: () => Promise<Result>): Promise<Result> {
  try {
    return await work();
  } catch (error) {
    throw new Refusal(`Pi fork setup not reached: ${step}: ${messageOf(error)}`, { cause: error });
  }
}

async function idle(host: PiHost): Promise<Conversation> {
  return until("the Pi conversation to be idle", async () => {
    const state = await host.state();
    return state.streaming === false && state.settled === true && state.queued === 0
      ? { session: state.session, path: state.transcript, pid: state.pid }
      : undefined;
  }, 120_000);
}

async function visible(host: PiHost, session: string, words: string): Promise<Json[]> {
  return matching(asJsonl(piRows(await host.journal(session), session)), session, words);
}

/** The session's own completions of one event. A fork's journal also holds those of the session it was copied from. */
function completions(raw: string, session: string, eventId: string): Json[] {
  return hostRecords(asJsonl(piRecords(raw))).filter(({ kind, sessionId, payload }) =>
    kind === "completion" && sessionId === session && payload.identity?.eventId === eventId
  );
}

const subjectOf = ({ headers }: Json): string => [headers["Envoy-Subject"]].flat()[0];

const frames = ({ scenarios: { relay } }: Run, session: string, words: string, floor: number): Json[] =>
  relay.deliveries.slice(floor).filter((frame) => frame.session === session && frame.data.includes(words));

async function savedMail(
  { scenarios: { relay }, host, records }: Run,
  session: string,
  words: string,
  floor: number,
  operation: string,
  held = false
): Promise<Mail> {
  const mail = await until<Mail>(operation, async () => {
    const rows = await visible(host, session, words);
    assert(rows.length <= 1, `Session ${session} shows a message ${rows.length} times: ${words}`);
    const delivery = relay.answered(session, words, floor);
    if (rows.length !== 1 || delivery === undefined) return undefined;
    const envelope = JSON.parse(delivery.data) as Json;
    if (!records) return { words, envelope, delivery };
    const owned = completions(await host.journal(session), session, envelope.event_id);
    assert.equal(
      owned.length,
      1,
      `After its done answer the stored journal of ${session} holds ${owned.length} completions of ${words}`
    );
    return { words, envelope, delivery, completion: owned[0]! };
  }, MAIL_MS);
  if (mail.completion === undefined) return mail;
  if (host.storage === "file") {
    relay.assertRecordedFirst(mail.delivery, mail.completion.id);
    return { ...mail, order: "file-size" };
  }
  return { ...mail, order: held ? "held-save" : "not-observed" };
}

/** Posts while PostgreSQL holds the save of the message's completion, and lets that save go only after a time without an answer. */
async function publishHeld(
  run: Run,
  session: string,
  words: string,
  floor: number,
  subject?: string
): Promise<void> {
  const { scenarios: { relay }, host, directory } = run;
  const eventId = randomUUID();
  const stored = async (): Promise<number> =>
    completions(await host.journal(session), session, eventId).length;
  const hold = await host.holdSave(["envoy-host-record", '"kind":"completion"', eventId]);
  await whileHeld(hold, async () => {
    const { ack } = await relay.publish(session, words, { event_id: eventId }, subject);
    try {
      await untilHeld(hold);
    } catch (error) {
      if ((await stored()) > 0)
        throw new Refusal(
          `PostgreSQL stored the completion of ${words} past the driver's hold, so this run cannot show whether it came before the answer`,
          { cause: error }
        );
      throw new Error(`Session ${session} did not try to save a completion of ${words}: ${messageOf(error)}`, {
        cause: error,
      });
    }
    await relay.delivery(session, words, floor);
    await Bun.sleep(HELD_MS);
    const held = frames(run, session, words, floor);
    const early = await stored();
    record(join(directory, "completion-held.jsonl"), {
      at: Date.now(), session, words, eventId, ack, heldMs: HELD_MS, stored: early,
      frames: held.map((frame) => ({ ...frame, answers: relay.answers(frame) })),
    });
    assert.equal(early, 0, `PostgreSQL shows a completion whose save it holds: ${words}`);
    for (const frame of held) relay.assertHeld(frame);
  });
}

async function post(run: Run, session: string, name: string, subject?: string): Promise<Mail> {
  const { scenarios: { relay }, host, records } = run;
  const words = piTag(name);
  const floor = relay.deliveries.length;
  const held = records && host.storage === "sql";
  if (held) await publishHeld(run, session, words, floor, subject);
  else await relay.publish(session, words, {}, subject);
  return savedMail(run, session, words, floor, `session ${session} to show and settle ${name}`, held);
}

function normalizeTopics(topics: readonly string[], { first, fork }: Forked, followed: ForkTopics): string[] {
  return topics.map((value) => value
    .replaceAll(first.session, "<first-session>")
    .replaceAll(fork.session, "<fork-session>")
    .replaceAll(followed.kept, "<kept-topic>")
    .replaceAll(followed.current, "<new-topic>")
    .replaceAll(followed.old, "<unfollowed-topic>")
  ).sort();
}

/** What the conversation shows last. The plugin tells the agent there why it takes no mail: with `--no-ui` its notices to a person go nowhere. */
async function lastRows(host: PiHost, session: string): Promise<string> {
  try {
    return JSON.stringify(piRows(await host.journal(session), session).slice(-3).map(rowText));
  } catch (error) {
    return `unreadable: ${messageOf(error)}`;
  }
}

/**
 * Waits until the program that has the session now registered it, and the listener's list of its topics stands still.
 * Main's fork and this build's fork are read by the same wait, so neither is read half-registered.
 */
async function registeredTopics(
  { scenarios, host }: Run,
  session: string,
  who: string,
  ended: string | undefined
): Promise<string[]> {
  let seen: { readonly at: number; readonly topics: string[] } | undefined;
  try {
    await newRegistration(scenarios.rig.listener, session, ended, `${who} to register with the listener`, REGISTER_MS);
    return await until(`the registered topics of ${session} to stand still`, async () => {
      const topics = [...await scenarios.topics(session)].sort();
      if (seen?.topics.join("\n") !== topics.join("\n")) seen = { at: Date.now(), topics };
      return topics.includes(`notifications.agent.${session}`) && Date.now() - seen!.at >= STANDS_MS
        ? topics
        : undefined;
    }, REGISTER_MS, () => seen);
  } catch (error) {
    throw new Error(`${messageOf(error)}; its conversation ends with ${await lastRows(host, session)}`, {
      cause: error,
    });
  }
}

/** The session is registered with its own list and has its lease in the program that has it now, so what is posted next must reach it there. */
async function registeredList(
  run: Run,
  conversation: Conversation,
  who: string,
  { ended, follows = [run.followed.kept, run.followed.current], left = [run.followed.old] }: {
    readonly ended?: string | undefined;
    readonly follows?: readonly string[];
    readonly left?: readonly string[];
  } = {}
): Promise<string[]> {
  const topics = await registeredTopics(run, conversation.session, who, ended);
  record(join(run.directory, "registered-lists.jsonl"), { at: Date.now(), who, conversation, follows, left, topics });
  assert.deepEqual(await idle(run.host), conversation, `${who} did not stay open while it registered`);
  await exclusiveLease(run, conversation);
  const lost = follows.filter((topic) => !topics.includes(topic));
  assert.deepEqual(lost, [], `${who} lost topics that it follows: ${lost.join(", ")}; it registered ${topics.join(", ")}`);
  const regained = left.filter((topic) => topics.includes(topic));
  assert.deepEqual(regained, [], `${who} follows topics that it left: ${regained.join(", ")}`);
  return topics;
}

/** Takes the session's list from the listener, so that only what the session itself saved can say what it follows. */
async function forgetList({ scenarios, directory }: Run, session: string, when: string): Promise<void> {
  const before = await scenarios.topics(session);
  await scenarios.relay.deleteInterestRow(session);
  await until(`the listener to forget the topics of ${session}`, async () =>
    (await scenarios.topics(session)).length === 0 ? true : undefined, 30_000);
  record(join(directory, "forgotten-lists.jsonl"), { at: Date.now(), session, when, before });
}

async function exclusiveLease({ host, directory }: Run, conversation: Conversation): Promise<void> {
  if (host.storage !== "sql") return;
  let rows: Json[] = [];
  await until(`program ${conversation.pid} alone to hold the lease of ${conversation.session}`, async () => {
    rows = await host.sql(
      `select row_to_json(t) from (select session_id,holder,pid,acquired_at,heartbeat_at from public.omp_session_leases where session_id='${conversation.session}') t`
    );
    return rows.length === 1 && rows[0]!.pid === conversation.pid ? true : undefined;
  }, 30_000, () => rows);
  record(join(directory, "leases.jsonl"), { at: Date.now(), conversation, rows });
}

async function assertOnce({ host, records }: Run, { session }: Conversation, mail: Mail): Promise<void> {
  const raw = await host.journal(session);
  const rows = matching(asJsonl(piRows(raw, session)), session, mail.words);
  assert.equal(rows.length, 1, `Session ${session} shows a handled message ${rows.length} times: ${mail.words}`);
  if (!records) return;
  const owned = completions(raw, session, mail.envelope.event_id);
  assert.equal(owned.length, 1, `Session ${session} has ${owned.length} completions of its own for ${mail.words}`);
  const { sessionId, journalId, payload } = owned[0]!;
  const effect = payload.outcome.effect ?? payload.outcome.evidence?.effect;
  assert.deepEqual(
    {
      binding: { sessionId, journalId },
      recipient: payload.identity.sessionId,
      rowBinding: effect?.row.binding,
      entry: effect?.row.location.entryId,
    },
    {
      binding: { sessionId: session, journalId: session },
      recipient: session,
      rowBinding: { sessionId: session, journalId: session },
      entry: rows[0]!.uuid,
    },
    "The completion names another session's binding or line instead of this session's own"
  );
}

async function assertNever(run: Run, { session }: Conversation, { forbidden, floor }: TopicMail): Promise<void> {
  assert.equal((await visible(run.host, session, forbidden)).length, 0, "The fork showed mail on the topic left before the copy");
  assert.deepEqual(frames(run, session, forbidden, floor), [], "The fork received mail on the topic left before the copy");
}

/** The kept and the newest topic are waited for after the post on the left topic, which the listener would send first. */
async function topicMail(run: Run, fork: Conversation, stage: Stage): Promise<TopicMail> {
  const { scenarios: { relay }, host, followed, directory } = run;
  const floor = relay.deliveries.length;
  const forbidden = piTag(`${stage}-mail-on-the-topic-left-before-the-copy`);
  const published = await relay.publish(fork.session, forbidden, {}, followed.old);
  const kept = await post(run, fork.session, `${stage}-mail-on-the-kept-topic`, followed.kept);
  const current = await post(run, fork.session, `${stage}-mail-on-the-newest-topic`, followed.current);
  await idle(host);
  await Bun.sleep(QUIET_MS);
  writeJson(join(directory, `${stage}-topic-mail.json`), {
    fork, followed, floor, forbidden, published, kept, current,
    deliveries: relay.deliveries.slice(floor)
      .filter(({ session }) => session === fork.session)
      .map((delivery) => ({ ...delivery, answers: relay.answers(delivery) })),
  });
  for (const [mail, topic] of [[kept, followed.kept], [current, followed.current]] as const) {
    await assertOnce(run, fork, mail);
    assert.equal(subjectOf(mail.delivery), topic, "The fork's topic mail came by another address");
  }
  const mail = { forbidden, floor };
  await assertNever(run, fork, mail);
  return mail;
}

async function assertUntouched(run: Run, { first, fork }: Forked, { words, floor }: Waiting): Promise<void> {
  const { scenarios: { relay }, host } = run;
  assert.equal((await visible(host, fork.session, words)).length, 0, "The fork showed new mail of the session it was copied from");
  assert.deepEqual(frames(run, fork.session, words, floor), [], "The fork received new mail of the session it was copied from");
  assert.equal((await visible(host, first.session, words)).length, 0, "The first conversation changed while only its fork was open");
  assert.equal(relay.answered(first.session, words, floor), undefined, "The first session's mail was answered while only its fork was open");
}

/**
 * Brings a handled message to a session again and waits for its answer.
 * Mail to a session comes at a new place in the stream and then directly. Topic mail comes only directly, under its own topic.
 */
async function repeat({ scenarios: { relay } }: Run, { session }: Conversation, { delivery }: Mail): Promise<void> {
  const subject = subjectOf(delivery);
  const isTopicMail = subject !== `notifications.agent.${delivery.session}`;
  if (!isTopicMail) await relay.replay(delivery, session);
  await relay.done(
    session === delivery.session
      ? await relay.redeliver(delivery)
      : await relay.deliverDirectly(session, delivery.data, isTopicMail ? { subject } : {})
  );
}

/** All that the fork gets while one program has it: mail for the first session beside its own, topic mail, and `repeats` of what it copied. */
async function forkStage(
  run: Run,
  forked: Forked,
  stage: Stage,
  repeats: readonly Mail[]
): Promise<StageMail> {
  const { scenarios: { relay }, host } = run;
  const { first, fork, copied, person } = forked;
  const floor = relay.deliveries.length;
  const words = piTag(`${stage}-only-for-the-first-session`);
  const waiting = { words, floor, published: await relay.publish(first.session, words) };
  const own = await post(run, fork.session, `${stage}-only-for-the-fork`);
  await idle(host);
  await assertOnce(run, fork, own);
  await assertUntouched(run, forked, waiting);
  const topics = await topicMail(run, fork, stage);
  for (const mail of repeats) await repeat(run, fork, mail);
  await idle(host);
  await Bun.sleep(QUIET_MS);
  await assertCopiedOnce(run, fork, [...copied.map((mail) => mail.words), person], stage);
  await assertUntouched(run, forked, waiting);
  writeJson(join(run.directory, `${stage}-own-mail.json`), {
    first, fork, own, waiting,
    repeats: repeats.map((mail) => ({ words: mail.words, subject: subjectOf(mail.delivery) })),
  });
  return { own, waiting, topics };
}

async function assertCopiedOnce({ host }: Run, fork: Conversation, copied: readonly string[], when: string): Promise<void> {
  for (const words of copied) {
    const { length } = await visible(host, fork.session, words);
    assert.equal(length, 1, `Pi fork shows a copied message ${length} times ${when}: ${words}`);
  }
}

async function capture({ host, conversations, directory }: Run, label: string): Promise<void> {
  writeFileSync(join(directory, `${label}-program.log`), host.programLog(), { mode: 0o600 });
  for (const conversation of conversations) {
    const prefix = join(directory, `${label}-${conversation.session}`);
    let raw: string;
    if (host.storage === "sql") {
      const path = (await host.sqlTranscriptPath(conversation.session)).replaceAll("'", "''");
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

async function switchTo(host: PiHost, conversation: Conversation): Promise<void> {
  await idle(host);
  assert.notEqual((await host.omp({ type: "switch_session", sessionPath: conversation.path })).cancelled, true);
  assert.deepEqual(await idle(host), conversation, "The real Pi program did not return to the selected conversation");
}

async function followingSession(run: Run, plugin: string): Promise<Conversation> {
  const { scenarios, host, followed, conversations } = run;
  await host.start(false, plugin);
  await scenarios.follow(host, followed.old);
  await scenarios.follow(host, followed.kept);
  const first = await idle(host);
  conversations.push(first);
  assert.equal(first.session, host.id);
  await exclusiveLease(run, first);
  return first;
}

async function newSession(run: Run): Promise<Source> {
  const first = await followingSession(run, run.plugin);
  return { first, copied: [await post(run, first.session, "handled-before-the-real-fork")] };
}

async function upgradedSession(run: Run): Promise<Source> {
  const { scenarios, host, directory, followed, conversations } = run;
  const { previous, earlier } = await setup("a session of main's released plugin before the upgrade", async () => {
    const onMain: Run = { ...run, records: false };
    const previous = await followingSession(onMain, scenarios.rig.basePlugin!);
    const earlier = await post(onMain, previous.session, "handled-on-main-before-the-upgrade");
    await idle(host);
    const raw = await host.journal();
    assert.equal(piRecords(raw).length, 0, "Main's plugin already wrote this build's host records");
    const older = piEntries(raw).findLast(({ type, customType }) => type === "custom" && customType === "envoy-replay-state");
    assert(older !== undefined, "Main's session saved no replay state before the upgrade");
    assert(older.data?.topics?.includes(followed.old), "Main's plugin did not save the topic that is left after the upgrade");
    assert(older.data?.topics?.includes(followed.kept), "Main's plugin did not save the topic that stays followed");
    writeJson(join(directory, "main-saved-topics-before-upgrade.json"), { first: previous, followed, replayState: older });
    await capture(onMain, "before-upgrade");
    await host.kill();
    await forgetList(onMain, previous.session, "between main's plugin and the candidate");
    return { previous, earlier };
  });
  await host.start(true, run.plugin);
  const first = await idle(host);
  conversations[0] = first;
  assert.equal(first.session, previous.session, "The upgrade did not resume the main session");
  assert.equal(first.path, previous.path, "The upgrade did not resume the actual main journal");
  assert.notEqual(first.pid, previous.pid, "The candidate did not start in a new program at the upgrade");
  // Only main's saved list still names these two, and no agent has changed a topic since.
  const restored = await registeredList(run, first, UPGRADED, { follows: [followed.old, followed.kept], left: [] });
  const handled = await post(run, first.session, "handled-after-the-real-main-upgrade");
  await assertOnce(run, first, earlier);
  assert(piRecords(await host.journal()).some(({ kind }) => kind === "initialization"), "The candidate has not completed takeover before the topic changes");
  writeJson(join(directory, "takeover.json"), { baseline: scenarios.selection.base, previous, current: first, restored, earlier, handled });
  await capture(run, "after-takeover-before-topic-changes");
  return { first, copied: [earlier, handled] };
}

/** Leaves one topic, follows another, handles a person's message and calls the real fork. */
async function realFork(run: Run, source: Source): Promise<Forked> {
  const { scenarios, host, directory, variant, records, followed, conversations } = run;
  const { relay } = scenarios;
  const { first } = source;
  const copied = [
    ...source.copied,
    await post(run, first.session, "handled-on-the-kept-topic", followed.kept),
    await post(run, first.session, "handled-and-first-repeated-in-a-new-program"),
  ];
  await host.prompt(`HOST-RECORDS-UNFOLLOW:${followed.old}`);
  await scenarios.awaitFollow(first.session, followed.old, false);
  await scenarios.follow(host, followed.current);
  const person = piTag("person-handled-before-the-real-fork");
  const floor = relay.deliveries.length;
  await relay.person(first.session, person, "steer");
  const personMail = await savedMail(run, first.session, person, floor, "the first session to finish the person's message before the fork");
  await idle(host);
  const original = await host.journal(first.session);
  const copiedRecords = piRecords(original);
  const olderEntries = piEntries(original).filter(({ type, customType }) => type === "custom" && Object.hasOwn(OLDER_ENTRY_KINDS, customType));
  if (records) {
    for (const kind of ["initialization", "completion", "hand-over", "follow-change"])
      assert(copiedRecords.some((row) => row.kind === kind), `The real first session has no ${kind} record to copy`);
    assert(copiedRecords.every(({ sessionId, journalId }) => sessionId === first.session && journalId === first.session));
  }
  if (variant === "fresh" && olderEntries.length > 0)
    throw new Refusal("The new session holds an entry of the older plugin's kinds, so this is not the fork without one");
  const sourceTopics = [...await scenarios.topics(first.session)].sort();
  assert(!sourceTopics.includes(followed.old), "The source still follows the topic that was left before the copy");
  assert(sourceTopics.includes(followed.kept), "The source lost the topic that must stay followed");
  assert(sourceTopics.includes(followed.current), "The source does not follow the topic added before the copy");
  writeJson(join(directory, "copy-time-source-topics.json"), { first, followed, actual: sourceTopics, olderEntries, copiedRecords });
  await capture(run, "before-fork");

  assert.equal((await host.omp({ type: "fork" })).cancelled, false, "The real Pi fork was cancelled");
  const fork = await idle(host);
  assert.notEqual(fork.session, first.session, "Pi did not mint a fork session id");
  assert.notEqual(fork.path, first.path, "Pi did not create a fork journal");
  assert.equal(fork.pid, first.pid, "Forking replaced the real Pi program");
  conversations.push(fork);
  relay.recordFiles.push({
    session: () => fork.session,
    path: () => (host.storage === "file" ? host.journalFile(fork.session) : undefined),
  });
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
  for (const row of copiedRecords)
    assert.deepEqual(forkRecords.get(row.id), row, "A copied host record was rewritten to the fork's binding");
  const copiedWords = [...copied.map(({ words }) => words), person];
  if (records) await assertCopiedOnce(run, fork, copiedWords, "right after the copy");
  else
    for (const words of copiedWords)
      assert((await visible(host, fork.session, words)).length >= 1, `Main's fork did not copy ${words}`);
  writeJson(join(directory, "derivation.json"), {
    variant,
    baseline: scenarios.selection.base,
    ompPin: scenarios.rig.ompPin,
    storage: host.storage,
    exclusive: host.storage === "sql",
    first,
    fork,
    oldBinding: { sessionId: first.session, journalId: first.session },
    newBinding: { sessionId: fork.session, journalId: fork.session },
    followed,
    sourceTopics,
    olderEntries,
    header,
    copiedRecords,
    copied,
    personMail,
  });
  await capture(run, "fork-created");
  return { first, fork, copied, person, sourceTopics };
}

/** Ends the program, takes the fork's list from the listener, and starts another program on the fork's own id and journal. */
async function restartedFork(run: Run, forked: Forked): Promise<{ readonly current: Forked; readonly ended: string | undefined }> {
  const { scenarios, host, directory, plugin, conversations } = run;
  const { first, fork } = forked;
  const ended = await registeredProcess(scenarios.rig.listener, fork.session);
  await host.kill();
  await setup("the listener without the fork's list", () => forgetList(run, fork.session, "between the two programs of the fork"));
  const launch = host.launch.bind(host);
  host.launch = (resume, selectedPlugin) => ({ ...launch(resume, selectedPlugin), session: fork.session });
  try {
    await host.start(true, plugin, false);
  } finally {
    host.launch = launch;
  }
  const state = await host.state();
  assert.equal(state.session, fork.session, "The new process did not resume the actual Pi-minted fork id");
  assert.equal(state.transcript, fork.path, "The new process did not resume the real fork journal");
  assert.notEqual(state.pid, fork.pid, "The fork startup case reused the original program");
  const current = { ...forked, first: { ...first, pid: state.pid }, fork: { ...fork, pid: state.pid } };
  conversations[0] = current.first;
  conversations[1] = current.fork;
  writeJson(join(directory, "fork-new-process.json"), { previous: fork, current: current.fork, registrationBefore: ended, state });
  return { current, ended };
}

/** Opens a conversation again in the running program, after the listener forgot its list. */
async function openAgain(run: Run, conversation: Conversation, who: string): Promise<void> {
  await forgetList(run, conversation.session, `before ${who} opens again`);
  await switchTo(run.host, conversation);
  await registeredList(run, conversation, who);
}

/** Opens the first session and its fork in turn. Each must have its own list, and the first session must get what waited for it. */
async function thereAndBack(run: Run, forked: Forked, stages: readonly StageMail[]): Promise<void> {
  const { host, directory } = run;
  const { first, fork, copied, person } = forked;
  const received: Mail[] = [];
  const firstSession = async (who: string, waited: readonly StageMail[]): Promise<void> => {
    await openAgain(run, first, who);
    for (const { waiting } of waited)
      received.push(await savedMail(
        run, first.session, waiting.words, waiting.floor,
        `${who} to receive the mail that waited while its fork was open`
      ));
  };
  const firstKeeps = async (handled: readonly Mail[], forkStages: readonly StageMail[]): Promise<void> => {
    await idle(host);
    await Bun.sleep(QUIET_MS);
    for (const mail of handled) await assertOnce(run, first, mail);
    for (const { own } of forkStages)
      assert.equal((await visible(host, first.session, own.words)).length, 0, "The first conversation took its fork's new mail");
  };

  await firstSession("The first session after its fork", stages);
  for (const mail of copied) await repeat(run, first, mail);
  const continued = await post(run, first.session, "the-first-session-goes-on-after-the-fork");
  await firstKeeps([...copied, ...received, continued], stages);

  await openAgain(run, fork, "The fork after the first session");
  const all = [...stages, await forkStage(run, forked, "after-the-return", [])];
  await capture(run, "after-the-return");

  await firstSession("The first session after the return", all.slice(-1));
  await firstKeeps([...copied, ...received, continued], all);

  await openAgain(run, fork, "The fork at the end");
  for (const { own, topics } of all) {
    await assertOnce(run, fork, own);
    await assertNever(run, fork, topics);
  }
  for (const { words } of [...received, continued]) {
    assert.equal((await visible(host, fork.session, words)).length, 0, "The fork showed new mail of the session it was copied from");
    assert.deepEqual(frames(run, fork.session, words, 0), [], "The fork received new mail of the session it was copied from");
  }
  await assertCopiedOnce(run, fork, [...copied.map(({ words }) => words), person], "at the end");
  writeJson(join(directory, "received-done.json"), { first, fork, copied, received, continued, stages: all });
}

async function driveFork(run: Run, created: Forked): Promise<ForkRun> {
  const { directory, variant, records, followed } = run;
  const { first, fork, copied, sourceTopics } = created;
  const stages: StageMail[] = [];
  const drive = async (forked: Forked, stage: Stage, repeats: readonly Mail[]): Promise<void> => {
    if (records) stages.push(await forkStage(run, forked, stage, repeats));
    else await topicMail(run, forked.fork, stage);
    await capture(run, stage);
  };

  const copyTimeTopics = await registeredList(run, fork, FORK_IN_PLACE);
  const normalizedCopyTimeTopics = normalizeTopics(copyTimeTopics, created, followed);
  writeJson(join(directory, "copy-time-fork-topics.json"), { first, fork, followed, sourceTopics, raw: copyTimeTopics, normalized: normalizedCopyTimeTopics });
  // The last copied message is first repeated in the new program, where only its copied line can tell that it was handled.
  await drive(created, "in-the-forking-program", copied.slice(0, -1));

  const { current, ended } = await restartedFork(run, created);
  const topics = await registeredList(run, current.fork, FORK_RESTARTED, { ended });
  const normalizedTopics = normalizeTopics(topics, current, followed);
  writeJson(join(directory, "fork-topics.json"), {
    first: current.first, fork: current.fork, followed, sourceTopics, copyTimeTopics, normalizedCopyTimeTopics, raw: topics, normalized: normalizedTopics,
  });
  await drive(current, "in-a-new-program", copied);
  if (records) await thereAndBack(run, current, stages);
  return { variant, first: current.first, fork: current.fork, sourceTopics, copyTimeTopics, normalizedCopyTimeTopics, topics, normalizedTopics };
}

async function endRun(run: Run, hasFailed: boolean): Promise<void> {
  const { scenarios: { relay }, host, directory, conversations } = run;
  try {
    if (conversations.length > 0) await capture(run, "final");
    record(join(directory, "received-done-final.jsonl"), {
      at: Date.now(), hasFailed,
      deliveries: relay.deliveries
        .filter(({ session }) => conversations.some((conversation) => conversation.session === session))
        .map((delivery) => ({ ...delivery, answers: relay.answers(delivery) })),
    });
  } catch (error) {
    if (!hasFailed) throw error;
    record(join(directory, "capture-failures.jsonl"), { error: String(error) });
  } finally {
    if (host.active) await host.kill();
  }
}

async function runFork(scenarios: PiScenarios, directory: string, variant: Variant, storage: Storage): Promise<ForkRun> {
  mkdirSync(directory, { recursive: true });
  const run: Run = {
    scenarios,
    host: scenarios.pi(directory, { storage }),
    directory,
    variant,
    plugin: variant === "main" ? scenarios.rig.basePlugin! : scenarios.rig.plugin,
    records: variant !== "main",
    followed: {
      kept: teamTopic(`real-fork-${variant}-kept-through-the-copy`),
      old: teamTopic(`real-fork-${variant}-unfollowed-before-the-copy`),
      current: teamTopic(`real-fork-${variant}-followed-before-the-copy`),
    },
    conversations: [],
  };
  let hasFailed = true;
  try {
    const source = variant === "upgraded" ? await upgradedSession(run) : await newSession(run);
    const result = await driveFork(run, await realFork(run, source));
    hasFailed = false;
    return result;
  } finally {
    await endRun(run, hasFailed);
  }
}

/**
 * Drives each of `variants` against one fork of main's released plugin. The failure of one does not keep the next from running.
 * The verdict is a refusal only when no variant failed on this build.
 */
async function forks(scenarios: PiScenarios, dir: string, variants: readonly Candidate[]): Promise<void> {
  if (!scenarios.selection.base || !scenarios.rig.basePlugin)
    throw new Refusal("A lost-record/pi-fork schedule needs --base <exact current-main commit> and its actually packed Pi plugin for the topic comparison");
  if (scenarios.selection.placement !== "local")
    throw new Refusal("A lost-record/pi-fork schedule uses the real local Pi program with file or exclusive SQL storage");
  const storage = process.env.HOST_RECORDS_PI_STORAGE;
  if (storage !== "file" && storage !== "sql")
    throw new Refusal(`A lost-record/pi-fork schedule needs HOST_RECORDS_PI_STORAGE to be file or sql, not ${JSON.stringify(storage)}`);
  const baseline = await setup("a fork under main's released plugin", () =>
    runFork(scenarios, join(dir, "main-released-baseline"), "main", storage)
  );
  const judge = async (variant: Candidate): Promise<void> => {
    const candidate = await runFork(scenarios, join(dir, variant), variant, storage);
    writeJson(join(dir, `${variant}-topic-comparison.json`), { baselineCommit: scenarios.selection.base, baseline, candidate });
    assert.deepEqual(candidate.normalizedCopyTimeTopics, baseline.normalizedCopyTimeTopics, `The ${variant} Pi fork's copy-time topics differ from the actual main fork's current topics`);
    assert.deepEqual(candidate.normalizedTopics, baseline.normalizedTopics, `The ${variant} Pi fork's topics in a new process differ from the actual main fork's in a new process`);
  };
  const works = variants.map((variant) => async (): Promise<void> => {
    try {
      await judge(variant);
      record(join(dir, "variants.jsonl"), { variant, verdict: "pass" });
    } catch (error) {
      record(join(dir, "variants.jsonl"), {
        variant, verdict: error instanceof Refusal ? "refused" : "fail", reason: messageOf(error),
      });
      throw error;
    }
  });
  try {
    await sideBySide(works, 1);
  } catch (error) {
    if (error instanceof AggregateError && error.errors.every((each) => each instanceof Refusal))
      throw new Refusal(error.message, { cause: error });
    throw error;
  }
}

export const piFork = (scenarios: PiScenarios, dir: string): Promise<void> =>
  forks(scenarios, dir, ["upgraded", "fresh"]);
export const piForkUpgraded = (scenarios: PiScenarios, dir: string): Promise<void> =>
  forks(scenarios, dir, ["upgraded"]);
export const piForkFresh = (scenarios: PiScenarios, dir: string): Promise<void> =>
  forks(scenarios, dir, ["fresh"]);
