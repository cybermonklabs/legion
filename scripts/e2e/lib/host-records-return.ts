import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import type { Relay } from "./host-records-relay-wire";
import { DeadlineError, type Json, record, until } from "./host-records-runtime";

const SHOWN_AGAIN_MS = 15_000;

type ReturnedMessage = { words: string; delivery: Json; isUnnamed?: boolean };

export interface ReturnAndBackOptions {
  readonly relay: Relay;
  /** Where the evidence of the session goes. */
  readonly dir: string;
  readonly handle: (label: string, from: "session" | "person") => Promise<ReturnedMessage>;
  readonly changeBuild: (build: "base" | "head", between?: () => Promise<unknown>) => Promise<void>;
  readonly follow: (topic: string) => Promise<void>;
  readonly unfollow: (topic: string) => Promise<void>;
  readonly interests: () => Promise<readonly string[]>;
  readonly session: () => string;
  readonly shown: (words: string, expected: number) => Promise<unknown>;
  /** How many rows of the conversation hold the words now, also while no build runs. */
  readonly rows: (words: string) => Promise<number>;
  readonly again: (sent: ReturnedMessage, expected: number) => Promise<void>;
  /** The base release's own files go with each stop, so nothing names a person's message that it showed. */
  readonly losesFiles?: boolean;
  /** Runs before the head first starts; the schedule ends there if it returns true. */
  readonly boundary?: (sent: readonly ReturnedMessage[]) => Promise<boolean>;
}

export async function returnAndBack(options: ReturnAndBackOptions): Promise<void> {
  const {
    relay,
    dir,
    handle,
    changeBuild,
    follow,
    unfollow,
    interests,
    session,
    shown,
    rows,
    again,
    losesFiles = false,
  } = options;
  const topic = (name: string): string => `notifications.team.host-records-${name}-${randomUUID()}`;
  const [left, added] = [topic("left"), topic("added")];
  const both = async (build: string): Promise<ReturnedMessage[]> => [
    await handle(`${build}-session`, "session"),
    { ...(await handle(`${build}-person`, "person")), isUnnamed: losesFiles },
  ];
  const broughtAgain = async (each: ReturnedMessage, stood: number): Promise<void> => {
    if (!each.isUnnamed) return again(each, stood);
    await relay.done(await relay.deliverDirectly(session(), each.delivery.data));
    const now = await rows(each.words);
    record(join(dir, "return.jsonl"), { unnamed: each.words, stood, now });
    assert(now <= stood + 1, `A message that nothing names showed ${now - stood} times more`);
    await again(each, now);
  };

  await follow(left);
  const sent = await both("base");
  if (await options.boundary?.(sent)) return;
  await changeBuild("head");
  const [ofHead, personOfHead] = [
    await handle("head-session", "session"),
    await handle("head-person", "person"),
  ];
  sent.push(ofHead, personOfHead);
  for (const each of sent) await broughtAgain(each, 1);

  await changeBuild("base");
  await follow(added);
  await unfollow(left);
  sent.push(...(await both("base-again")));
  const followed = [...(await interests())].sort();
  assert(
    followed.includes(added) && !followed.includes(left),
    `The base release did not change its follows: ${followed.join(", ")}`
  );
  const alone = await rows(ofHead.words);
  await relay.done(await relay.deliverDirectly(session(), ofHead.delivery.data));
  const isShownAgain = await until(
    "the base release to show a message of the head again",
    async () => ((await rows(ofHead.words)) > alone ? true : undefined),
    SHOWN_AGAIN_MS
  ).catch((error: unknown) => {
    if (error instanceof DeadlineError) return false;
    throw error;
  });
  record(join(dir, "return.jsonl"), { isShownAgain, rows: await rows(ofHead.words) });

  const [owed, notOwed] = [
    `HOST-RECORDS-owed-${randomUUID()}`,
    `HOST-RECORDS-not-owed-${randomUUID()}`,
  ];
  const stood = new Map<string, number>();
  await changeBuild("head", async () => {
    for (const { words } of sent) stood.set(words, await rows(words));
    await relay.publish(session(), owed, {}, added);
    await relay.publish(session(), notOwed, {}, left);
  });
  await shown(owed, 1);
  for (const each of sent) await broughtAgain(each, stood.get(each.words)!);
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
