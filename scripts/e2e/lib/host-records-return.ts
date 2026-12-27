import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import type { Relay } from "./host-records-relay-wire";
import { type Json, until } from "./host-records-runtime";

export type ReturnedMessage = { words: string; delivery: Json };

export interface ReturnAndBackOptions {
  readonly relay: Relay;
  /** Sends one message, from a session or from a person, and waits until it shows and is answered. */
  readonly handle: (label: string, from: "session" | "person") => Promise<ReturnedMessage>;
  /** Ends the host's process, and starts the same conversation on a build. */
  readonly changeBuild: (build: "base" | "head", between?: () => Promise<unknown>) => Promise<void>;
  readonly follow: (topic: string) => Promise<void>;
  /** Has the agent leave a topic with the plugin's own tool. */
  readonly unfollow: (topic: string) => Promise<void>;
  readonly interests: () => Promise<readonly string[]>;
  readonly session: () => string;
  /** Waits until the words stand in exactly this many rows of the conversation. */
  readonly shown: (words: string, expected: number) => Promise<unknown>;
  /** Brings a message again, through the stream and handed to the host, and requires its one row. */
  readonly again: (sent: ReturnedMessage) => Promise<void>;
}

/** A session of the base release goes on under the head, back to the base release, and under the head again. The caller has started it on the base release. */
export async function returnAndBack(options: ReturnAndBackOptions): Promise<void> {
  const { relay, handle, changeBuild, follow, unfollow, interests, session, shown, again } =
    options;
  const topic = (name: string): string => `notifications.team.host-records-${name}-${randomUUID()}`;
  const [left, added] = [topic("left"), topic("added")];
  const both = async (build: string): Promise<ReturnedMessage[]> => [
    await handle(`${build}-session`, "session"),
    await handle(`${build}-person`, "person"),
  ];

  await follow(left);
  const sent = await both("base");
  await changeBuild("head");
  sent.push(...(await both("head")));
  for (const each of sent) await again(each);

  await changeBuild("base");
  await follow(added);
  await unfollow(left);
  sent.push(...(await both("base-again")));
  const followed = [...(await interests())].sort();
  assert(
    followed.includes(added) && !followed.includes(left),
    `The base release did not change its follows: ${followed.join(", ")}`
  );

  const [owed, notOwed] = [
    `HOST-RECORDS-owed-${randomUUID()}`,
    `HOST-RECORDS-not-owed-${randomUUID()}`,
  ];
  await changeBuild("head", async () => {
    await relay.publish(session(), owed, {}, added);
    await relay.publish(session(), notOwed, {}, left);
  });
  await shown(owed, 1);
  for (const each of sent) await again(each);
  await handle("head-again-session", "session");
  await shown(notOwed, 0);
  await until(
    "the follows of the base release at the listener",
    async () =>
      JSON.stringify([...(await interests())].sort()) === JSON.stringify(followed)
        ? true
        : undefined,
    60_000
  );
}
