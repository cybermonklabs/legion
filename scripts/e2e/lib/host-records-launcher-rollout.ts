import assert from "node:assert/strict";
import { join } from "node:path";
import { tag } from "./host-records-claude-handled";
import type { Host } from "./host-records-host";
import { type Json, jsonl, matching, Refusal, record } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

const SESSIONS = 3;
const WRITES_ON_MS = 6_000;
const LATE_SAVE_MS = 8_000;

interface Taken {
  readonly words: string;
  readonly delivery: Json;
}

async function taken(scenarios: Scenarios, at: Host, name: string): Promise<Taken> {
  const { relay } = scenarios;
  const words = tag(name);
  const floor = relay.deliveries.length;
  await relay.publish(at.id, words);
  const delivery = await relay.delivery(at.id, words, floor);
  await scenarios.shown(at, words);
  await relay.done(delivery);
  return { words, delivery };
}

const rowsOf = (raw: string, session: string, { words }: Taken): number =>
  matching(raw, session, words).length;

function follower(scenarios: Scenarios, dir: string, of: Host, image?: string): Host {
  const next = scenarios.host(dir, false, of.id, of.run);
  next.generation = of.generation;
  next.image = image;
  return next;
}

/** At the release the old pod still has the released launcher, writes on, and its replacement has this build's. */
export async function launcherRollout(scenarios: Scenarios, first: Host): Promise<void> {
  const image = scenarios.selection.baseImage;
  const seen: Json[] = [];
  for (let session = 0; session < SESSIONS; session += 1) {
    const dir = join(first.dir, `session-${session}`);
    const old = session === 0 ? first : scenarios.host(join(dir, "old-pod"));
    if (session > 0) {
      old.image = image;
      await old.start(false);
    }
    const before = await taken(scenarios, old, `rollout-${session}-before`);
    const next = follower(scenarios, join(dir, "replacement"), old);
    const typed: string[] = [];
    let isWriting = true;
    const writes = (async () => {
      while (isWriting) {
        const words = tag(`rollout-${session}-old-pod-${typed.length}`);
        typed.push(words);
        await old.prompt(words);
        await Bun.sleep(250);
      }
    })();
    let atTheTake = 0;
    try {
      await next.start(true);
      atTheTake = typed.length;
      await Bun.sleep(WRITES_ON_MS);
    } finally {
      isWriting = false;
      await writes;
    }
    const during = await taken(scenarios, next, `rollout-${session}-during`);
    await Bun.sleep(LATE_SAVE_MS);
    const later = await taken(scenarios, next, `rollout-${session}-later`);
    await Bun.sleep(LATE_SAVE_MS);
    const saved = await next.stored("transcript");
    const own = await next.file("transcript");
    const inTheOldPod = await old.file("transcript");
    const afterTheTake = typed.slice(atTheTake).filter((words) => inTheOldPod.includes(words));
    const isSaved = (words: string): boolean => saved.includes(words);
    const savedFromTheOldPod = afterTheTake.filter(
      (words) => isSaved(words) && !own.includes(words)
    );
    await next.capture("replacement");
    await old.kill(true);
    await next.kill(true);
    const last = follower(scenarios, join(dir, "one-more-start"), next);
    await last.start(true);
    const again = await taken(scenarios, last, `rollout-${session}-after-one-more-start`);
    const final = await last.stored("transcript");
    const missing = jsonl(own)
      .map(({ uuid }) => uuid)
      .filter((uuid) => typeof uuid === "string" && !final.includes(uuid)).length;
    const result = {
      session,
      typed: typed.length,
      writtenInTheOldPodAfterTheTake: afterTheTake.length,
      savedFromTheOldPod: savedFromTheOldPod.length,
      saved: [before, during, later].map((each) => rowsOf(saved, next.id, each)),
      afterOneMoreStart: [before, during, later, again].map((each) =>
        rowsOf(final, last.id, each)
      ),
      rowsOfTheReplacementThatAreGone: missing,
    };
    seen.push(result);
    record(join(first.dir, "launcher-rollout.jsonl"), result);
    console.log(`LIST launcher-rollout ${JSON.stringify(result)}`);
    await last.capture("one-more-start");
    await last.kill(true);
  }
  for (const row of seen) {
    if (row.writtenInTheOldPodAfterTheTake === 0)
      throw new Refusal(
        `The old pod of session ${row.session} wrote nothing after the replacement took the session`
      );
    assert.deepEqual(
      {
        saved: row.saved,
        afterOneMoreStart: row.afterOneMoreStart,
        gone: row.rowsOfTheReplacementThatAreGone,
      },
      { saved: [1, 1, 1], afterOneMoreStart: [1, 1, 1, 1], gone: 0 },
      `The replacement of session ${row.session} lost what it handled, or stopped saving`
    );
  }
}

/** A return to the released launcher after this build's, and this build once more. */
export async function launcherReturn(scenarios: Scenarios, first: Host): Promise<void> {
  const image = scenarios.selection.baseImage;
  const sent: Taken[] = [];
  let host = scenarios.host(join(first.dir, "this-build"));
  await host.start(false);
  const steps: Json[] = [];
  const step = async (name: string): Promise<void> => {
    const held = await host.stored("transcript");
    const kept = sent.map((each) => rowsOf(held, host.id, each));
    sent.push(await taken(scenarios, host, `return-${name}`));
    await Bun.sleep(LATE_SAVE_MS);
    const saved = await host.stored("transcript");
    steps.push({ name, kept, saved: sent.map((each) => rowsOf(saved, host.id, each)) });
    record(join(first.dir, "launcher-return.jsonl"), steps.at(-1));
    console.log(`LIST launcher-return ${JSON.stringify(steps.at(-1))}`);
    await host.capture(name);
    await host.kill(true);
  };
  await step("this-build");
  host = follower(scenarios, join(first.dir, "released"), host, image);
  await host.start(true);
  await step("released");
  host = follower(scenarios, join(first.dir, "this-build-again"), host);
  await host.start(true);
  await step("this-build-again");
  assert.deepEqual(
    steps.map(({ kept, saved }) => ({ kept, saved })),
    [
      { kept: [], saved: [1] },
      { kept: [1], saved: [1, 1] },
      { kept: [1, 1], saved: [1, 1, 1] },
    ],
    "A return to the released launcher, or the way forward again, lost a message"
  );
}
