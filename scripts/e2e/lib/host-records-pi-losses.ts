import assert from "node:assert/strict";
import { join } from "node:path";
import type { PiHost } from "./host-records-pi-host";
import { piTag } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { DeadlineError, until } from "./host-records-runtime";
import { requireKeyedGaps } from "./host-records-transitions";

const LOSS_NOTICE = "messages may be missing";
const SETTLE_MS = 5_000;

/**
 * The `expiry` schedules on a release without the confirmed calls, which records no loss. It requires one
 * notice of the first loss, and writes down what the session is told after a restart and of a second loss.
 */
export async function noticedLosses(
  scenarios: PiScenarios,
  way: string,
  dir: string
): Promise<void> {
  requireKeyedGaps(scenarios.rig);
  const { relay } = scenarios;
  const isUnread = way === "unread-losses";
  const isReconnect = way === "reconnect-losses";
  const notices = async (of: PiHost): Promise<number> =>
    (await scenarios.rows(of, LOSS_NOTICE)).length;
  const take = async (to: PiHost, name: string): Promise<void> => {
    const words = piTag(name);
    const delivery = await scenarios.send(to, words);
    await scenarios.shown(to, words);
    await relay.done(delivery);
  };
  const host = scenarios.pi(dir);
  await host.start();
  await take(host, "before-the-losses");
  const quiet = isUnread ? undefined : scenarios.pi(join(dir, "quiet-control"));
  if (quiet) {
    await quiet.start();
    await take(quiet, "before-the-losses");
  }
  const lost: string[] = [];
  const lose = async (): Promise<void> => {
    const words = piTag(`lost-${lost.length + 1}`);
    lost.push(words);
    if (isReconnect) await host.nats(false);
    else await host.kill();
    if (isUnread) await scenarios.stackCommand("listeners-pause");
    try {
      const { ack } = await relay.publish(host.id, words);
      if (isUnread) await relay.expireUnread(ack.stream, ack.seq);
      else await relay.expireStreamThrough(ack.stream, ack.seq);
    } finally {
      if (isUnread) await scenarios.stackCommand("listeners-resume");
    }
    if (isReconnect) await host.nats(true);
    else await host.start(true);
  };

  await lose();
  await until(
    "the notice of the first loss",
    async () => ((await notices(host)) > 0 ? true : undefined),
    180_000
  );
  await Bun.sleep(SETTLE_MS);
  const afterFirst = await notices(host);
  assert.equal(afterFirst, 1, "The first loss was told more than once");
  await scenarios.restart(host);
  await Bun.sleep(SETTLE_MS);
  const afterRestart = await notices(host);
  await take(host, "between-the-losses");
  await lose();
  await until(
    "a notice of the second loss",
    async () => ((await notices(host)) > afterRestart ? true : undefined),
    180_000
  ).catch((error: unknown) => {
    if (!(error instanceof DeadlineError)) throw error;
  });
  await take(host, "after-the-losses");
  const afterSecond = await notices(host);
  scenarios.note(host, "loss-notices", {
    afterFirst,
    afterRestart,
    afterSecond,
    restartRepeatsTheNotice: afterRestart > afterFirst,
    secondLossIsTold: afterSecond > afterRestart,
  });
  for (const words of lost)
    assert.equal((await scenarios.rows(host, words)).length, 0, "The expired message still came");
  if (quiet) {
    await scenarios.restart(quiet);
    await Bun.sleep(SETTLE_MS);
    assert.equal(await notices(quiet), 0, "A session that lost nothing was told of a loss");
  }
}
