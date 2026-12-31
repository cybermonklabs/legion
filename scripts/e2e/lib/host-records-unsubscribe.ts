import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import type { Relay } from "./host-records-relay-wire";
import { type Json, record, Refusal } from "./host-records-runtime";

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

export const topicOf = (issue: string): string => `notifications.dispatch.issue.${issue}.>`;

/** The listener holds an issue's follow as two topics: the bare one and the one with `.>`. */
export const formsOf = (issue: string): string[] => [topicOf(issue), topicOf(issue).slice(0, -2)];

export async function askToEnd({ relay, session }: Follower, issue: string): Promise<void> {
  const answer = await fetch(
    `${relay.rig.dispatch}/api/v1/issues/${issue}/subscribers/${session}`,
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
