import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import type { PiHost } from "./host-records-pi-host";
import { asJsonl, piRows } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { type Json, matching, record, Refusal, until } from "./host-records-runtime";
import { askToEnd, confirmedAfterMs, formsOf, listed, topicOf } from "./host-records-unsubscribe";

const QUIET_MS = 12_000;

interface Issues {
  readonly ended: string;
  readonly kept: string;
}

/** A session that follows two issues, until a person ends the first follow on the issue's page. */
async function endedOne(scenarios: PiScenarios, host: PiHost): Promise<Issues> {
  const { relay } = scenarios;
  const ended = await relay.ensureIssue("UNSB", "Ended while the session runs");
  const kept = await relay.ensureIssue("UNSB", "Never ended");
  for (const issue of [ended, kept]) {
    await scenarios.follow(host, topicOf(issue));
    await comes(scenarios, host, host.id, issue, "before-the-request");
  }
  const follower = { relay, session: host.id };
  if ((await listed(follower, ended)) === undefined)
    throw new Refusal("The issue's page does not show the session before the request");
  await askToEnd(follower, ended);
  assert(
    (await confirmedAfterMs(follower, ended)) !== null,
    "Dispatch was never told that the follow ended"
  );
  await comes(scenarios, host, host.id, kept, "after-the-request");
  const follows = await scenarios.topics(host.id);
  assert(
    !formsOf(ended).some((topic) => follows.includes(topic)),
    `The running session still follows the issue: ${follows.join(" ")}`
  );
  await idle(host);
  await Bun.sleep(QUIET_MS);
  return { ended, kept };
}

const idle = (host: PiHost): Promise<true> =>
  until("Oh My Pi to be idle", async () => {
    const { streaming, settled, queued } = await host.state();
    return streaming === false && settled === true && queued === 0 ? true : undefined;
  }, 120_000);

async function comment(scenarios: PiScenarios, issue: string, name: string): Promise<string> {
  const words = `HOST-RECORDS-${name}-${randomUUID()}`;
  await scenarios.relay.commentIssue(issue, words);
  return words;
}

const rows = async (host: PiHost, session: string, words: string): Promise<number> =>
  matching(asJsonl(piRows(await host.journal(session), session)), session, words).length;

async function comes(
  scenarios: PiScenarios,
  host: PiHost,
  session: string,
  issue: string,
  name: string
): Promise<void> {
  const words = await comment(scenarios, issue, name);
  await until(
    `${words} to show`,
    async () => ((await rows(host, session, words)) > 0 ? true : undefined),
    120_000
  );
}

/** The session follows the issue that nobody ended, and not the one that a person ended. */
async function stillEnded(
  scenarios: PiScenarios,
  host: PiHost,
  session: string,
  { ended, kept }: Issues,
  when: string,
  isOnlyRecorded = false
): Promise<void> {
  await until(
    `the listener to have ${topicOf(kept)} of the session ${when}`,
    async () => ((await scenarios.topics(session)).includes(topicOf(kept)) ? true : undefined),
    120_000
  );
  const words = await comment(scenarios, ended, "on-the-ended-issue");
  await comes(scenarios, host, session, kept, "on-the-other-issue");
  await Bun.sleep(QUIET_MS);
  const seen: Json = {
    when,
    session,
    follows: await scenarios.topics(session),
    isListed: (await listed({ relay: scenarios.relay, session }, ended)) !== undefined,
    rows: await rows(host, session, words),
  };
  record(join(host.dir, "still-ended.jsonl"), { at: Date.now(), ...seen });
  await host.capture(when.replaceAll(" ", "-"));
  if (isOnlyRecorded) return;
  assert(
    !formsOf(ended).some((topic) => seen.follows.includes(topic)) &&
      !seen.isListed &&
      seen.rows === 0,
    `A follow that a person had ended is back ${when}: ${JSON.stringify(seen)}`
  );
}

/** A person ends a session's follow of an issue. A fork of that session does not follow it either, and nor does the session later. */
export async function piUnsubscribedThenForked(scenarios: PiScenarios, dir: string): Promise<void> {
  const host = scenarios.pi(dir);
  await host.start();
  const issues = await endedOne(scenarios, host);
  const path = (await host.state()).transcript as string;
  if ((await host.omp({ type: "fork" })).cancelled !== false)
    throw new Refusal("Oh My Pi made no fork");
  const fork = await until("the session of the fork", async () => {
    const { session } = await host.state();
    return session === host.id ? undefined : (session as string);
  });
  await stillEnded(scenarios, host, fork, issues, "in the fork");
  if ((await host.omp({ type: "switch_session", sessionPath: path })).cancelled === true)
    throw new Refusal("Oh My Pi did not go back to the first session");
  await until("the first session after the return", async () =>
    (await host.state()).session === host.id ? true : undefined
  );
  await stillEnded(scenarios, host, host.id, issues, "after the return");
  await idle(host);
  await host.kill();
  const launch = host.launch.bind(host);
  host.launch = (resume, plugin) => ({ ...launch(resume, plugin), session: fork });
  try {
    await host.start(true, undefined, false);
  } finally {
    host.launch = launch;
  }
  if ((await host.state()).session !== fork) throw new Refusal("Oh My Pi did not open the fork");
  await stillEnded(scenarios, host, fork, issues, "in the fork after a restart");
}

/** A person ends a follow, and the session then starts with the plugin of an older release and with this one again. */
export async function piUnsubscribedThenOlder(scenarios: PiScenarios, dir: string): Promise<void> {
  if (!scenarios.rig.basePlugin)
    throw new Refusal("upgrade/unsubscribed-then-older needs --base <40-hex commit>");
  const host = scenarios.pi(dir);
  await host.start();
  const issues = await endedOne(scenarios, host);
  await host.kill();
  await host.start(true, scenarios.rig.basePlugin);
  await stillEnded(scenarios, host, host.id, issues, "with the older plugin", true);
  await idle(host);
  await host.kill();
  await host.start(true);
  await stillEnded(scenarios, host, host.id, issues, "with this plugin again");
}
