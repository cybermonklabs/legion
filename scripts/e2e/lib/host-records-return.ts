import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import type { Relay } from "./host-records-relay-wire";
import { type Json, until } from "./host-records-runtime";

export type ReturnedMessage = { words: string; delivery: Json };

export interface ReturnAndBackOptions {
  readonly relay: Relay;
  readonly handle: (label: string, from: "session" | "person") => Promise<ReturnedMessage>;
  readonly changeBuild: (build: "base" | "head", between?: () => Promise<unknown>) => Promise<void>;
  readonly follow: (topic: string) => Promise<void>;
  readonly unfollow: (topic: string) => Promise<void>;
  readonly interests: () => Promise<readonly string[]>;
  readonly session: () => string;
  readonly shown: (words: string, expected: number) => Promise<unknown>;
  readonly again: (sent: ReturnedMessage) => Promise<void>;
}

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
