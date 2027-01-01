import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { type ListenerGate, SUBSCRIBE } from "./host-records-listener-gate";
import type { Relay } from "./host-records-relay-wire";
import { hostRecords, type Json, record, Refusal, until } from "./host-records-runtime";

const PERSON = "host-records-proof";
/** The program reads the request at once in a live session, and at its start in one that was away. */
const CARRIED_OUT_MS = 120_000;
const QUIET_MS = 12_000;

export interface Follower {
  readonly relay: Relay;
  readonly session: string;
}

/** A session of any host that follows issues. */
export interface FollowingSession extends Follower {
  readonly dir: string;
  follow(topic: string): Promise<void>;
  interests(): Promise<string[]>;
  /** Waits until the conversation holds the words. */
  shown(words: string): Promise<unknown>;
  rows(words: string): Promise<number>;
  leave(): Promise<void>;
  comeBack(): Promise<void>;
}

type Save = "append" | "after-append";

/** A session of a build that can hold each save of its records, before it or right after it. */
export interface HeldSession extends FollowingSession {
  /** Starts a turn in which the agent follows the topic, and does not wait for its end. */
  asks(topic: string): Promise<unknown>;
  hold(operation: Save): Promise<void>;
  /** Each point that a save has reached, in order. */
  points(): Promise<Json[]>;
  records(): Promise<Json[]>;
}

export const topicOf = (issue: string): string => `notifications.dispatch.issue.${issue}.>`;

/** The listener holds an issue's follow as two topics: the bare one and the one with `.>`. */
export const formsOf = (issue: string): string[] => [topicOf(issue), topicOf(issue).slice(0, -2)];

export async function askToEnd({ relay, session }: Follower, issue: string): Promise<void> {
  const answer = await fetch(
    `${relay.rig.dispatch}/api/v2/issues/${issue}/subscribers/${session}`,
    {
      method: "DELETE",
      headers: { "X-Dispatch-User": PERSON },
      signal: AbortSignal.timeout(30_000),
    }
  );
  const raw = await answer.text();
  if (!answer.ok)
    throw new Refusal(`Dispatch did not take the unsubscribe request: HTTP ${answer.status}: ${raw}`);
}

/** The session as the page of the issue lists it, and `undefined` once it is no follower there. */
export async function listed({ relay, session }: Follower, issue: string): Promise<Json | undefined> {
  const answer = await relay.get(
    relay.rig.dispatch,
    `/api/v1/issues/${issue}/subscribers`,
    true
  );
  const rows = (Array.isArray(answer) ? answer : (answer.subscribers ?? answer.items)) as Json[];
  assert(Array.isArray(rows), `Dispatch lists no followers: ${JSON.stringify(answer)}`);
  return rows.find((row) => row.session_id === session);
}

export async function confirmedAfterMs(host: Follower, issue: string): Promise<number | null> {
  const from = Date.now();
  while (Date.now() - from < CARRIED_OUT_MS) {
    if ((await listed(host, issue)) === undefined) return Date.now() - from;
    await Bun.sleep(500);
  }
  return null;
}

/**
 * A person ends a session's follow of an issue on its page, once while the session runs and once while it is away. The page stops
 * saying that the request is open, no later comment comes, also after a restart, and the other follow goes on. A follow that the
 * agent makes after that stays.
 */
export async function unsubscribedByAPerson(host: FollowingSession): Promise<void> {
  const { relay } = host;
  const issues = {
    live: await relay.ensureIssue("UNSB", "Ended while the session runs"),
    away: await relay.ensureIssue("UNSB", "Ended while the session is away"),
    kept: await relay.ensureIssue("UNSB", "Never ended"),
  };
  const comment = async (issue: string, name: string): Promise<string> => {
    const words = `HOST-RECORDS-${name}-${randomUUID()}`;
    await relay.commentIssue(issue, words);
    return words;
  };
  const comes = async (issue: string, name: string): Promise<void> => {
    await host.shown(await comment(issue, name));
  };
  const seen: Json = {};
  const note = (more: Json): void => {
    Object.assign(seen, more);
    record(join(host.dir, "unsubscribed.jsonl"), { at: Date.now(), ...more });
  };
  for (const issue of Object.values(issues)) {
    await host.follow(topicOf(issue));
    await comes(issue, "before-the-request");
  }

  await askToEnd(host, issues.live);
  note({ liveConfirmedAfterMs: await confirmedAfterMs(host, issues.live) });
  const afterLive = await comment(issues.live, "after-the-live-request");
  await comes(issues.kept, "beside-the-ended-follow");
  await Bun.sleep(QUIET_MS);
  note({
    followsAfterLive: await host.interests(),
    rowsAfterLive: await host.rows(afterLive),
  });

  await host.leave();
  await askToEnd(host, issues.away);
  const open = await listed(host, issues.away);
  if (open?.unsubscribe_requested !== true)
    throw new Refusal(`The request of an absent session is not open: ${JSON.stringify(open)}`);
  const whileAway = await comment(issues.away, "while-the-session-is-away");
  await host.comeBack();
  note({
    awayConfirmedAfterMs: await confirmedAfterMs(host, issues.away),
    followsAtTheReport: await host.interests(),
  });
  const afterAway = await comment(issues.away, "after-the-session-came-back");
  const afterRestart = await comment(issues.live, "after-the-restart");
  await comes(issues.kept, "after-the-session-came-back-beside");
  await Bun.sleep(QUIET_MS);
  note({
    followsAfterAway: await host.interests(),
    rowsWhileAway: await host.rows(whileAway),
    rowsAfterAway: await host.rows(afterAway),
    rowsOfTheLiveAfterTheRestart: await host.rows(afterRestart),
  });

  await host.leave();
  const ended = [issues.live, issues.away];
  const afterSecond = [];
  for (const issue of ended)
    afterSecond.push(await comment(issue, "before-the-second-restart"));
  await host.comeBack();
  for (const issue of ended) afterSecond.push(await comment(issue, "after-the-second-restart"));
  await comes(issues.kept, "after-the-second-restart-beside");
  await Bun.sleep(QUIET_MS);
  const rowsAfterSecond = [];
  for (const words of afterSecond) rowsAfterSecond.push(await host.rows(words));
  const stillListed = [];
  for (const issue of ended) stillListed.push((await listed(host, issue)) ?? null);
  note({ followsAfterSecond: await host.interests(), rowsAfterSecond, stillListed });

  assert(
    seen.liveConfirmedAfterMs !== null && seen.awayConfirmedAfterMs !== null,
    `Dispatch was never told that a follow ended: ${JSON.stringify(seen)}`
  );
  assert(
    [
      seen.rowsAfterLive,
      seen.rowsAfterAway,
      seen.rowsOfTheLiveAfterTheRestart,
      ...seen.rowsAfterSecond,
    ].every((count) => count === 0),
    `A comment came after the person had ended the follow: ${JSON.stringify(seen)}`
  );
  assert(
    seen.stillListed.every((row: unknown) => row === null),
    `The page lists the session again after another restart: ${JSON.stringify(seen)}`
  );
  assert(
    !formsOf(issues.live).some((topic) => seen.followsAfterLive.includes(topic)) &&
      !formsOf(issues.away).some((topic) => seen.followsAtTheReport.includes(topic)) &&
      [seen.followsAfterAway, seen.followsAfterSecond].every(
        (follows) =>
          !ended.flatMap(formsOf).some((topic) => follows.includes(topic)) &&
          formsOf(issues.kept).every((topic) => follows.includes(topic))
      ),
    `The listener's record does not hold the one follow that goes on: ${JSON.stringify(seen)}`
  );

  for (const issue of ended) {
    await host.follow(topicOf(issue));
    await comes(issue, "followed-again");
  }
  const request = relay.deliveries.find(
    ({ session, data }) =>
      session === host.session && data.includes("subscription.removed") && data.includes(issues.live)
  );
  if (request === undefined) throw new Refusal("The request of the live session never came by Envoy");
  await relay.done(await relay.redeliver(request));
  await Bun.sleep(QUIET_MS);
  const repeated = await listed(host, issues.live);
  note({ afterTheRepeat: repeated ?? null, followsAfterTheRepeat: await host.interests() });
  assert(
    repeated !== undefined &&
      formsOf(issues.live).every((topic) => seen.followsAfterTheRepeat.includes(topic)),
    `The same request ended a later follow when it came again: ${JSON.stringify(seen)}`
  );
  await comes(issues.live, "after-the-repeated-request");
  await host.leave();
  await host.comeBack();
  await Bun.sleep(QUIET_MS);
  const again = await listed(host, issues.away);
  note({ followedAgain: again ?? null, followsAtTheEnd: await host.interests() });
  assert(
    again !== undefined &&
      again.unsubscribe_requested !== true &&
      ended.flatMap(formsOf).every((topic) => seen.followsAtTheEnd.includes(topic)),
    `An old request ended a follow that the agent made after it: ${JSON.stringify(seen)}`
  );
  for (const issue of ended) await comes(issue, "after-another-restart");
}

/** A session of any host that can also end a follow itself. */
export interface AskingSession extends FollowingSession {
  unfollow(topic: string): Promise<void>;
  /** All that the conversation holds, with the answers of the topic tools. */
  conversation(): Promise<string>;
}

const bareOf = (issue: string): string => topicOf(issue).slice(0, -2);

interface AskedPlan {
  readonly name: string;
  readonly asks: readonly ("bare" | "all")[];
  readonly endedBy: "the-agent" | "a-person" | "a-person-while-away" | "the-agent-after-a-restart";
}

const ASKED_PLANS: readonly AskedPlan[] = [
  { name: "asked-first-and-ended-by-the-agent", asks: ["bare", "all"], endedBy: "the-agent" },
  { name: "asked-last-and-ended-by-the-agent", asks: ["all", "bare"], endedBy: "the-agent" },
  { name: "asked-first-and-ended-by-a-person", asks: ["bare", "all"], endedBy: "a-person" },
  { name: "asked-last-and-ended-by-a-person", asks: ["all", "bare"], endedBy: "a-person" },
  { name: "asked-last-and-ended-while-away", asks: ["all", "bare"], endedBy: "a-person-while-away" },
  { name: "asked-last-and-ended-after-a-restart", asks: ["all", "bare"], endedBy: "the-agent-after-a-restart" },
  { name: "never-asked-and-ended-by-the-agent", asks: ["all"], endedBy: "the-agent" },
  { name: "never-asked-and-ended-by-a-person", asks: ["all"], endedBy: "a-person" },
];

/**
 * An agent follows `X.>`, and in most cases also `X` by its own name. Then `X.>` ends: by the agent, by a person while the session runs, or by a
 * person while it is away. A message to `X` still comes where the agent asked for `X`, also after two restarts, and never where it did not.
 */
export async function topicsAskedByName(host: AskingSession): Promise<void> {
  const { relay } = host;
  const plans: (AskedPlan & { readonly issue: string })[] = [];
  for (const plan of ASKED_PLANS) plans.push({ ...plan, issue: await relay.ensureIssue("UNSB", plan.name) });
  const seen: Json = {};
  const note = (more: Json): void => {
    Object.assign(seen, more);
    record(join(host.dir, "topics-asked-by-name.jsonl"), { at: Date.now(), ...more });
  };
  const isAsked = ({ asks }: AskedPlan): boolean => asks.includes("bare");
  const isAway = ({ endedBy }: AskedPlan): boolean => endedBy === "a-person-while-away";
  const isLate = ({ endedBy }: AskedPlan): boolean => endedBy === "the-agent-after-a-restart";
  const hasEnded = (plan: AskedPlan, stage: string): boolean =>
    stage !== "before" && (stage !== "after-the-end" || (!isAway(plan) && !isLate(plan))) && (stage !== "while-away" || !isLate(plan));
  interface Post {
    readonly stage: string;
    readonly plan: string;
    readonly kind: "bare" | "comment";
    readonly words: string;
    /** `null` where the row leaves it open. */
    readonly isExpected: boolean | null;
    rows: number;
  }
  const posts: Post[] = [];
  const sends = async (stage: string): Promise<void> => {
    for (const plan of plans) {
      const isOver = hasEnded(plan, stage);
      const words = { bare: `HOST-RECORDS-bare-${stage}-${randomUUID()}`, comment: `HOST-RECORDS-comment-${stage}-${randomUUID()}` };
      await relay.publish(host.session, words.bare, {}, bareOf(plan.issue));
      await relay.commentIssue(plan.issue, words.comment);
      posts.push(
        { stage, plan: plan.name, kind: "bare", words: words.bare, isExpected: !isOver || isAsked(plan), rows: 0 },
        { stage, plan: plan.name, kind: "comment", words: words.comment, isExpected: isOver ? (stage === "while-away" && isAway(plan) ? null : false) : true, rows: 0 }
      );
    }
  };
  const counts = async (stages: readonly string[]): Promise<void> => {
    const own = posts.filter(({ stage }) => stages.includes(stage));
    const read = async (): Promise<void> => {
      for (const each of own) each.rows = await host.rows(each.words);
    };
    for (const end = Date.now() + CARRIED_OUT_MS; Date.now() < end; await Bun.sleep(1_000)) {
      await read();
      if (own.every(({ isExpected, rows }) => isExpected !== true || rows > 0)) break;
    }
    await Bun.sleep(QUIET_MS);
    await read();
    note({ [`posts-${stages.join("-and-")}`]: own.map(({ stage, plan, kind, isExpected, rows }) => ({ stage, plan, kind, isExpected, rows })) });
  };
  const follows: { stage: string; topics: string[] }[] = [];
  const lists = async (stage: string): Promise<void> => {
    const topics = await host.interests();
    follows.push({ stage, topics });
    const onThePage: Json = {};
    for (const { name, issue } of plans) onThePage[name] = (await listed(host, issue)) ?? null;
    note({ [`follows-${stage}`]: topics.filter((topic) => plans.some(({ issue }) => topic.includes(issue))), [`page-${stage}`]: onThePage });
  };
  const endsWithin = async (issue: string): Promise<number | null> => {
    const from = Date.now();
    while (Date.now() - from < CARRIED_OUT_MS) {
      if (!(await host.interests()).includes(topicOf(issue))) return Date.now() - from;
      await Bun.sleep(500);
    }
    return null;
  };

  note({ plans });
  for (const { asks, issue } of plans) for (const each of asks) await host.follow(each === "bare" ? bareOf(issue) : topicOf(issue));
  await sends("before");
  await counts(["before"]);
  await lists("before");
  if (posts.some(({ rows }) => rows === 0)) throw new Refusal(`A message did not come before any follow had ended: ${JSON.stringify(seen)}`);

  const endedAfterMs: Json = {};
  for (const { name, endedBy, issue } of plans) {
    if (endedBy === "the-agent") await host.unfollow(topicOf(issue));
    if (endedBy === "a-person") await askToEnd(host, issue);
    // Dispatch takes the topic out of the listener's record at once, so only the page tells that the session has carried a person's request out.
    if (endedBy === "the-agent") endedAfterMs[name] = await endsWithin(issue);
    if (endedBy === "a-person") endedAfterMs[name] = await confirmedAfterMs(host, issue);
  }
  note({ endedAfterMs });
  await sends("after-the-end");
  await counts(["after-the-end"]);
  await lists("after-the-end");

  await host.leave();
  for (const { endedBy, issue } of plans) if (endedBy === "a-person-while-away") await askToEnd(host, issue);
  await sends("while-away");
  await host.comeBack();
  for (const { name, endedBy, issue } of plans) if (endedBy === "a-person-while-away") endedAfterMs[name] = await confirmedAfterMs(host, issue);
  await counts(["while-away"]);
  for (const { name, endedBy, issue } of plans) {
    if (endedBy !== "the-agent-after-a-restart") continue;
    await host.unfollow(topicOf(issue));
    endedAfterMs[name] = await endsWithin(issue);
  }
  note({ endedAfterMs });
  await sends("after-a-restart");
  await counts(["after-a-restart"]);
  await lists("after-a-restart");

  await host.leave();
  await host.comeBack();
  await sends("after-another-restart");
  await counts(["after-another-restart"]);
  await lists("after-another-restart");
  writeFileSync(join(host.dir, "topics-asked-by-name-conversation.txt"), await host.conversation());

  const said = JSON.stringify(seen);
  const lost = posts.filter(({ isExpected, rows }) => isExpected === true && rows === 0).map(({ stage, plan, kind }) => `${kind} ${stage}: ${plan}`);
  assert(lost.length === 0, `Messages to a topic that the agent asked for never came: ${lost.join("; ")} in ${said}`);
  const late = posts.filter(({ isExpected, rows }) => isExpected === false && rows > 0).map(({ stage, plan, kind }) => `${kind} ${stage}: ${plan}`);
  assert(late.length === 0, `Messages came to a topic after its follow had ended: ${late.join("; ")} in ${said}`);
  assert(Object.values(endedAfterMs).every((each) => each !== null), `A follow never ended: ${said}`);
  for (const { stage, topics } of follows)
    for (const plan of plans) {
      const isOver = hasEnded(plan, stage);
      assert(topics.includes(topicOf(plan.issue)) === !isOver && topics.includes(bareOf(plan.issue)) === (!isOver || isAsked(plan)), `The listener holds other topics than the agent asked for (${plan.name}, ${stage}): ${said}`);
    }
}

export interface GatedSession extends AskingSession {
  readonly gate: ListenerGate;
  /** Starts a turn in which the agent follows the topic, and does not wait for its end. */
  asks(topic: string): Promise<unknown>;
  /** A whole turn with these words. */
  says(words: string): Promise<unknown>;
  /** The session's records, as they are saved now. */
  records(): Promise<string>;
}

/**
 * The agent follows `X.>` and then asks for `X`. While the listener has not taken that yet, a person ends `X.>`. A message to `X` still comes, also
 * after a restart, and `X.>` has ended. In one of the two orders the agent had ended `X` by its name before it asks for it again.
 */
export async function askedWhileAPersonEnds(host: GatedSession): Promise<void> {
  const undecided: string[] = [];
  for (const order of ["ended-before-and-asked-again", "never-asked-before"] as const) {
    const said = await asksWhileItEnds(host, order);
    if (said !== undefined) undecided.push(said);
  }
  if (undecided.length > 0) throw new Refusal(`The host did not take the removal during the hold: ${undecided.join("; ")}`);
}

async function asksWhileItEnds(host: GatedSession, order: "ended-before-and-asked-again" | "never-asked-before"): Promise<string | undefined> {
  const { relay, gate } = host;
  const issue = await relay.ensureIssue("UNSB", order);
  const seen: Json = { order };
  const note = (more: Json): void => {
    Object.assign(seen, more);
    record(join(host.dir, "asked-while-a-person-ends.jsonl"), { at: Date.now(), order, ...more });
  };
  const comes = async (name: string): Promise<number> => {
    const words = `HOST-RECORDS-bare-${name}-${randomUUID()}`;
    await relay.publish(host.session, words, {}, bareOf(issue));
    for (const end = Date.now() + CARRIED_OUT_MS; Date.now() < end; await Bun.sleep(1_000)) if ((await host.rows(words)) > 0) break;
    await Bun.sleep(QUIET_MS);
    return host.rows(words);
  };
  await host.follow(topicOf(issue));
  if ((await comes("before")) === 0) throw new Refusal("A message did not come before the follow had ended");
  if (order === "ended-before-and-asked-again") await host.says(`HOST-RECORDS-UNFOLLOW:${bareOf(issue)}`);
  note({ followsBefore: await host.interests() });

  // The conversation holds the tool's call before its answer. A heartbeat also sends the topics, so the request alone does not tell of the call.
  const named = async (): Promise<number> => (await host.conversation()).split(`"${bareOf(issue)}`).length;
  const namedBefore = await named();
  let isDecided = false;
  gate.hold("follows");
  const isHeld = (): boolean => gate.roleCalls.some(({ path, held, topics }) => path === SUBSCRIBE && held === "request" && topics.includes(bareOf(issue)));
  try {
    const asked = host.asks(bareOf(issue));
    void asked.catch(() => undefined);
    let isCalled = false;
    for (const end = Date.now() + 60_000; Date.now() < end; await Bun.sleep(100)) {
      isCalled = isHeld() && (await named()) > namedBefore;
      if (isCalled) break;
    }
    note({ registrations: gate.roleCalls.filter(({ path }) => path === SUBSCRIBE).map((call) => ({ ...call })) });
    if (!isCalled) throw new Refusal(`The agent's follow of the bare topic was not held: ${JSON.stringify(seen)}`);
    await askToEnd(host, issue);
    // The client gives a registration up after two tries of five seconds, so the hold ends well before that. The session decides what ends once it
    // saves the removal, and answers the request only after the held registration.
    for (const end = Date.now() + 3_000; !isDecided && Date.now() < end; await Bun.sleep(50))
      isDecided = hostRecords(await host.records()).some(({ kind, payload }) => kind === "removal" && payload.state === "taken-out" && payload.topics.includes(topicOf(issue)));
    note({ isDecided, followsWhileHeld: await host.interests() });
  } finally {
    gate.letGo();
  }
  const endedAfterMs = await confirmedAfterMs(host, issue);
  await Bun.sleep(QUIET_MS);
  note({ endedAfterMs, follows: await host.interests() });
  note({ rows: await comes("after-the-end") });
  await host.leave();
  await host.comeBack();
  note({ rowsAfterARestart: await comes("after-a-restart"), followsAfterARestart: await host.interests(), page: (await listed(host, issue)) ?? null });
  writeFileSync(join(host.dir, `asked-while-a-person-ends-${order}-conversation.txt`), await host.conversation());
  const said = JSON.stringify(seen);
  assert(seen.rows > 0 && seen.rowsAfterARestart > 0, `A message to a topic that the agent asked for while a person ended the wider one never came: ${said}`);
  assert(endedAfterMs !== null, `The follow that the person ended goes on: ${said}`);
  assert(
    [seen.follows, seen.followsAfterARestart].every((topics: string[]) => topics.includes(bareOf(issue)) && !topics.includes(topicOf(issue))),
    `The listener holds other topics than the agent asked for: ${said}`
  );
  return isDecided ? undefined : said;
}

/** The claim of the unsubscribe, the list of follows, and what the relay may save between them. */
const MOST_SAVES = 8;

/**
 * A person ends a follow, and while that is being saved the agent follows another issue. The list of follows for that waits behind
 * the save, and was made before it. The process dies once the list is saved. The ended follow stays ended, and the other one goes on.
 */
export async function unsubscribedWhileItFollows(host: HeldSession): Promise<void> {
  const { relay } = host;
  const ended = await relay.ensureIssue("UNSB", "Ended while the agent follows another one");
  const other = await relay.ensureIssue("UNSB", "Followed during that unsubscribe");
  const comment = async (issue: string, name: string): Promise<string> => {
    const words = `HOST-RECORDS-${name}-${randomUUID()}`;
    await relay.commentIssue(issue, words);
    return words;
  };
  const reached = async (
    operation: Save,
    from: number,
    ms = CARRIED_OUT_MS
  ): Promise<{ ids: string[]; at: number } | undefined> => {
    for (const end = Date.now() + ms; Date.now() < end; await Bun.sleep(100)) {
      const points = await host.points();
      const at = points.findIndex((point, index) => index >= from && point.operation === operation);
      if (at >= 0) return { ids: (points[at]!.recordIds ?? []) as string[], at };
    }
    return undefined;
  };

  await host.follow(topicOf(ended));
  await host.shown(await comment(ended, "before-the-request"));
  await Bun.sleep(QUIET_MS);
  const from = (await host.points()).length;
  await host.hold("append");
  await askToEnd(host, ended);
  let held = await reached("append", from);
  if (held === undefined) throw new Refusal("The unsubscribe reached no save");
  await host.asks(topicOf(other)).catch((error: unknown) => {
    throw new Refusal(`The agent's turn did not start while the save was held: ${String(error)}`);
  });
  let isRegistered = false;
  for (const end = Date.now() + 30_000; !isRegistered && Date.now() < end; await Bun.sleep(250))
    isRegistered = (await host.interests()).includes(topicOf(other));
  await Bun.sleep(QUIET_MS / 4);

  const saved: { kinds: string[]; follows: string[] }[] = [];
  const isOfTheOther = ({ follows }: { follows: string[] }): boolean =>
    follows.includes(topicOf(other));
  let listAt: number | undefined;
  while (held !== undefined && listAt === undefined && saved.length < MOST_SAVES) {
    await host.hold("after-append");
    const after = await reached("after-append", held.at + 1);
    if (after === undefined) break;
    const records = (await host.records()).filter(({ id }) => after.ids.includes(id));
    saved.push({
      kinds: records.map(({ kind }) => kind),
      follows: records.flatMap(({ payload }) => payload.added?.topics ?? []),
    });
    if (isOfTheOther(saved.at(-1)!)) listAt = after.at;
    else {
      await host.hold("append");
      held = await reached("append", after.at + 1, 30_000);
    }
  }
  await host.leave();
  const savedAfterTheList =
    listAt === undefined
      ? null
      : (await host.points()).slice(listAt + 1).filter(({ operation }) => operation === "append").length;
  const followsAtTheKill = await host.interests();
  await host.comeBack();

  const seen: Json = {
    isRegistered,
    saved,
    savedAfterTheList,
    followsAtTheKill,
    followsAtTheStart: await host.interests(),
  };
  const note = (more: Json): void => {
    Object.assign(seen, more);
    record(join(host.dir, "unsubscribed-while-it-follows.jsonl"), { at: Date.now(), ...seen });
  };
  note({});
  note({
    confirmedAfterMs: await confirmedAfterMs(host, ended),
    followsAtTheReport: await host.interests(),
  });
  if (!isRegistered && listAt === undefined)
    throw new Refusal(`The agent never followed the other issue: ${JSON.stringify(seen)}`);
  const onTheEnded = await comment(ended, "after-the-kill");
  await host.shown(await comment(other, "after-the-kill-beside"));
  await Bun.sleep(QUIET_MS);
  note({
    follows: await host.interests(),
    rows: await host.rows(onTheEnded),
    listed: (await listed(host, ended)) ?? null,
  });
  assert(
    seen.rows === 0 &&
      ![...seen.followsAtTheReport, ...seen.follows].some((topic) => formsOf(ended).includes(topic)),
    `A follow that a person had ended is back after a kill: ${JSON.stringify(seen)}`
  );
  assert(
    seen.confirmedAfterMs !== null && seen.listed === null,
    `The page still lists the session for the ended follow: ${JSON.stringify(seen)}`
  );
  assert(
    formsOf(other).every((topic) => seen.follows.includes(topic)),
    `The follow of the other issue is gone: ${JSON.stringify(seen)}`
  );
  const claimedAt = saved.findIndex(({ kinds }) => kinds.includes("removal"));
  if (
    !isRegistered ||
    listAt === undefined ||
    savedAfterTheList !== 0 ||
    claimedAt < 0 ||
    claimedAt >= saved.findIndex(isOfTheOther)
  )
    throw new Refusal(
      `The list for the other issue did not wait behind the unsubscribe: ${JSON.stringify(seen)}`
    );
}

/** The topic of an issue in the spelling that names its project too. */
const longTopicOf = (issue: string): string =>
  `notifications.dispatch.issue.${issue.slice(0, issue.lastIndexOf("-"))}.${issue}.>`;
const withBare = (topic: string): string[] => [topic, topic.slice(0, -2)];

/**
 * The session follows an issue in one spelling of its topic, and the person's request names the other one, since that is what the
 * listener has for the session. The driver writes it there while the session is away, for both spellings. The follow ends in each
 * case, also after another restart, and a follow that the agent makes after that stays.
 */
export async function unsubscribedInTheOtherSpelling(host: FollowingSession): Promise<void> {
  const { relay, session } = host;
  const kept = await relay.ensureIssue("UNSB", "Never ended");
  const pairs = [
    {
      issue: await relay.ensureIssue("UNSB", "Followed with the project"),
      followed: longTopicOf,
      named: topicOf,
    },
    {
      issue: await relay.ensureIssue("UNSB", "Followed without the project"),
      followed: topicOf,
      named: longTopicOf,
    },
  ];
  const comment = async (issue: string, name: string): Promise<string> => {
    const words = `HOST-RECORDS-${name}-${randomUUID()}`;
    await relay.commentIssue(issue, words);
    return words;
  };
  const comes = async (issue: string, name: string): Promise<void> => {
    await host.shown(await comment(issue, name));
  };
  const seen: Json = {};
  const note = (more: Json): void => {
    Object.assign(seen, more);
    record(join(host.dir, "unsubscribed-in-the-other-spelling.jsonl"), { at: Date.now(), ...more });
  };
  for (const [issue, topic] of [
    ...pairs.map(({ issue, followed }) => [issue, followed(issue)] as const),
    [kept, topicOf(kept)] as const,
  ]) {
    await host.follow(topic);
    await comes(issue, "before-the-request");
  }
  await Bun.sleep(QUIET_MS);
  note({ followsBefore: await host.interests() });

  await host.leave();
  const named: Json[] = [];
  for (const { issue, followed, named: other } of pairs) {
    const [from, to] = [withBare(followed(issue)), withBare(other(issue))];
    const wrote = await relay.renameTopics(session, new Map(from.map((topic, at) => [topic, to[at]!])));
    note({ issue, wrote });
    if (!wrote.includes("envoy_interests"))
      throw new Refusal(`The listener stores no topic of the session to rename: ${JSON.stringify(seen)}`);
    await until("the listener to hold the other spelling alone", async () => {
      const follows = await host.interests();
      return to.every((topic) => follows.includes(topic)) &&
        !from.some((topic) => follows.includes(topic))
        ? true
        : undefined;
    });
    const follower = await listed(host, issue);
    named.push({ issue, topics: follower?.topics ?? null });
    const isOther = (topic: string): boolean => withBare(other(issue)).includes(topic);
    if (follower === undefined || follower.topics.length === 0 ||
      !(follower.topics as string[]).map(inFull).every(isOther))
      throw new Refusal(`The page does not name the other spelling: ${JSON.stringify(named)}`);
    await askToEnd(host, issue);
  }
  note({ named });
  await host.comeBack();
  const confirmed = [];
  for (const { issue } of pairs) confirmed.push(await confirmedAfterMs(host, issue));
  note({ confirmed, followsAtTheReport: await host.interests() });

  const words: string[] = [];
  const look = async (name: string): Promise<Json> => {
    for (const { issue } of pairs) words.push(await comment(issue, name));
    await comes(kept, `${name}-beside`);
    await Bun.sleep(QUIET_MS);
    const rows = [];
    for (const each of words) rows.push(await host.rows(each));
    const onThePage = [];
    for (const { issue } of pairs) onThePage.push((await listed(host, issue)) !== undefined);
    return { rows, follows: await host.interests(), onThePage };
  };
  note({ afterTheReport: await look("after-the-report") });
  await host.leave();
  await host.comeBack();
  note({ afterARestart: await look("after-a-restart") });
  const requested = pairs.map(({ issue }) =>
    relay.deliveries.findLast(
      ({ session: to, data }) =>
        to === session && data.includes("subscription.removed") && data.includes(issue)
    )
  );
  const isNamed = (at: number, topics: readonly string[]): boolean =>
    requestedTopics(requested[at]?.data).map(inFull).some((topic) => topics.includes(topic));
  const inTheRequests = pairs.map(({ issue, followed, named: other }, at) => ({
    followed: isNamed(at, withBare(followed(issue))),
    other: isNamed(at, withBare(other(issue))),
  }));
  note({ inTheRequests });
  const looks = [seen.afterTheReport, seen.afterARestart] as Json[];
  const spellings = pairs.flatMap(({ issue }) =>
    [topicOf, longTopicOf].flatMap((spelled) => withBare(spelled(issue)))
  );
  assert(
    looks.every(
      ({ rows, follows, onThePage }) =>
        rows.every((count: number) => count === 0) &&
        !follows.some((topic: string) => spellings.includes(topic)) &&
        !onThePage.includes(true)
    ),
    `A follow that a person had ended goes on in the other spelling: ${JSON.stringify(seen)}`
  );
  assert(
    !confirmed.includes(null),
    `Dispatch was never told that a follow ended: ${JSON.stringify(seen)}`
  );
  assert(
    looks.every(({ follows }) => withBare(topicOf(kept)).every((topic) => follows.includes(topic))),
    `The follow that nobody ended is gone: ${JSON.stringify(seen)}`
  );
  for (const { issue, followed } of pairs) {
    await host.follow(followed(issue));
    await comes(issue, "followed-again");
  }
  await host.leave();
  await host.comeBack();
  await Bun.sleep(QUIET_MS);
  note({ followsAtTheEnd: await host.interests() });
  for (const { issue } of pairs) await comes(issue, "after-the-last-restart");
  if (inTheRequests.some(({ followed, other }) => followed || !other))
    throw new Refusal(`A request did not name the other spelling alone: ${JSON.stringify(seen)}`);
}

/** The topics that a request to end a follow names. The notice of it also goes out on subjects in both spellings. */
function requestedTopics(value: unknown): string[] {
  if (typeof value === "string")
    try {
      return requestedTopics(JSON.parse(value));
    } catch {
      return [];
    }
  if (value === null || typeof value !== "object") return [];
  return Object.entries(value).flatMap(([key, each]) =>
    key === "topics" && Array.isArray(each) ? each.map(String) : requestedTopics(each)
  );
}

/** The page shows an issue's topic without the part that every topic shares. */
const inFull = (topic: string): string =>
  topic.startsWith("notifications.") ? topic : `notifications.dispatch.issue.${topic}`;

/** The claim of the unsubscribe, what the notice saves, and the refusal. */
const MOST_SAVES_OF_A_REFUSAL = 24;
/** Two saves can run side by side, so the second gets this long to reach the hold of the first. */
const SIDE_BY_SIDE_MS = 500;

/**
 * The listener refuses to end a follow that a person ended, and the process dies right after that refusal is saved.
 * The conversation is told of the refusal, before the kill or after it, and at most once more. Once the listener takes
 * the request, the next start ends the follow.
 */
export async function unsubscribeRefusedAtTheKill(
  host: HeldSession & { readonly gate: ListenerGate }
): Promise<void> {
  const { relay, gate } = host;
  const issue = await relay.ensureIssue("UNSB", "Its unsubscribe is refused");
  const words = `HOST-RECORDS-before-the-refusal-${randomUUID()}`;
  await host.follow(topicOf(issue));
  await relay.commentIssue(issue, words);
  await host.shown(words);
  await Bun.sleep(QUIET_MS);

  const reached = async (operation: Save, from: number): Promise<boolean> => {
    for (const end = Date.now() + CARRIED_OUT_MS; Date.now() < end; await Bun.sleep(50))
      if ((await host.points()).slice(from).some((point) => point.operation === operation))
        return true;
    return false;
  };
  const forms = [...formsOf(issue), ...withBare(longTopicOf(issue))];
  gate.isRefusing = true;
  let from = (await host.points()).length;
  await host.hold("append");
  await askToEnd(host, issue);
  const saved: { kind: string; state?: string }[] = [];
  let isRefusalSaved = false;
  let besideTheRefusal: string[] = [];
  for (let saves = 0; saves < MOST_SAVES_OF_A_REFUSAL && !isRefusalSaved; saves += 1) {
    if (!(await reached("append", from))) break;
    from = (await host.points()).length;
    await host.hold("after-append");
    if (!(await reached("after-append", from))) break;
    let points: Json[] = [];
    for (let seenPoints = -1; seenPoints !== points.length; ) {
      seenPoints = points.length;
      await Bun.sleep(SIDE_BY_SIDE_MS);
      points = (await host.points())
        .slice(from)
        .filter(({ operation }) => operation === "after-append");
    }
    from = (await host.points()).length;
    const ids = points.flatMap(({ recordIds }) => (recordIds ?? []) as string[]);
    const records = (await host.records()).filter(({ id }) => ids.includes(id));
    const known = new Set(records.map(({ id }) => id as string));
    besideTheRefusal = ids.filter((id) => !known.has(id)).map(() => "no host record");
    saved.push(...records.map(({ kind, payload }) => ({ kind, state: payload?.state })));
    isRefusalSaved = saved.some(({ kind, state }) => kind === "removal" && state === "refused");
    if (isRefusalSaved)
      besideTheRefusal.push(
        ...records
          .map(({ kind }) => kind as string)
          .filter((kind) => kind !== "removal" && kind !== "relay-position")
      );
    else await host.hold("append");
  }
  await host.leave();
  const notice = "asked to end this session";
  const seen: Json = {
    saved,
    besideTheRefusal,
    refusedBeforeTheKill: gate.refusals(forms),
    toldBeforeTheKill: await host.rows(notice),
  };
  const note = (more: Json): void => {
    Object.assign(seen, more);
    record(join(host.dir, "unsubscribe-refused-at-the-kill.jsonl"), { at: Date.now(), ...seen });
  };
  note({});
  await host.comeBack();
  for (const end = Date.now() + 60_000; Date.now() < end; await Bun.sleep(500))
    if (gate.refusals(forms) > seen.refusedBeforeTheKill) break;
  await Bun.sleep(QUIET_MS);
  const later = await relay.ensureIssue("UNSB", "Followed after the refusal");
  await host.follow(topicOf(later));
  await Bun.sleep(QUIET_MS);
  note({ refused: gate.refusals(forms), told: await host.rows(notice) });
  if (seen.refused === 0)
    throw new Refusal(`The listener was not asked to end the follow: ${JSON.stringify(seen)}`);
  assert(
    seen.told >= 1 && seen.told <= 2,
    `The conversation was told ${seen.told} times that its unsubscribe is refused: ${JSON.stringify(seen)}`
  );
  assert(
    seen.refused > seen.refusedBeforeTheKill,
    `The next start did not ask the listener again: ${JSON.stringify(seen)}`
  );
  gate.isRefusing = false;
  await host.leave();
  await host.comeBack();
  note({
    confirmedAfterMs: await confirmedAfterMs(host, issue),
    follows: await host.interests(),
    toldAtTheEnd: await host.rows(notice),
  });
  assert(
    seen.confirmedAfterMs !== null && !formsOf(issue).some((topic) => seen.follows.includes(topic)),
    `The follow did not end once the listener took the request: ${JSON.stringify(seen)}`
  );
  assert(
    seen.toldAtTheEnd <= 2,
    `The conversation was told of one refusal more than twice: ${JSON.stringify(seen)}`
  );
  if (!isRefusalSaved)
    throw new Refusal(`The refusal was not saved before the kill: ${JSON.stringify(seen)}`);
  if (besideTheRefusal.length > 0)
    throw new Refusal(
      `Another save ran beside the refusal, so no kill came between the two: ${JSON.stringify(seen)}`
    );
}
