import assert from "node:assert/strict";
import { existsSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { tag } from "./host-records-claude-handled";
import type { Host } from "./host-records-host";
import { type Json, matching, Refusal, record, until } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

const ROUNDS = 3;
const COPY_WAIT_MS = 45_000;

/**
 * The released plugin behind this build's bridge, as a pod runs them until its plugin changes too.
 * A Stop comes while Claude Code has a person's message and has not confirmed it: a hook of the person's own still checks the prompt.
 * The message must not come back by itself.
 */
export async function releasedPluginStop(scenarios: Scenarios, terminal: Host): Promise<void> {
  const { model, relay, rig } = scenarios;
  const host = scenarios.host(join(terminal.dir, "bridge"), false);
  const held = join(host.root, "hold-the-prompt");
  const inHook = join(host.root, "in-the-hook");
  const command = `touch '${inHook}'; while [ -e '${held}' ]; do sleep 0.1; done`;
  host.files["cwd/.claude/settings.json"] = JSON.stringify({
    hooks: { UserPromptSubmit: [{ hooks: [{ type: "command", command, timeout: 120 }] }] },
  });
  await host.start(false, rig.basePlugin);
  const watch = relay.watchTurns(host.id);
  const rows = async (words: string): Promise<number> =>
    matching(await host.stored("transcript"), host.id, words).length;
  const asked = (words: string): number =>
    model.requests.filter(({ input }) => JSON.stringify(input.messages).includes(words)).length;
  const idle = () =>
    until("Claude Code to be idle", () => {
      const last = relay.turns.findLast(
        (row) => row.session === host.id && row.frame.kind === "turn"
      );
      return last?.frame.running === true ? undefined : true;
    });
  const seen: Json[] = [];
  try {
    for (let round = 0; round < ROUNDS; round += 1) {
      await idle();
      const words = tag(`released-plugin-${round}`);
      const turnFloor = relay.turns.length;
      const floor = relay.deliveries.length;
      rmSync(inHook, { force: true });
      writeFileSync(held, "", { mode: 0o600 });
      let sent: Json;
      let delivery: Json;
      let stop: Json;
      let atTheStop: number;
      try {
        sent = await relay.person(host.id, words, "steer");
        delivery = await relay.delivery(host.id, sent.id, floor);
        const turn = await until("the bridge to name the message's turn", () =>
          relay.turns
            .slice(turnFloor)
            .find(
              (row) =>
                row.session === host.id && row.frame.kind === "turn" && row.frame.running === true
            )
        );
        await until("Claude Code to check the prompt", () => (existsSync(inHook) ? true : undefined));
        assert.equal(relay.answers(delivery).at(-1)?.data, "received");
        stop = await relay.interrupt(host.id, turn.frame.turnId);
        atTheStop = await rows(words);
      } finally {
        rmSync(held, { force: true });
      }
      await until(
        "the plugin to settle the stopped message",
        () =>
          relay.answers(delivery).find(({ data }) => data !== "received" && data !== "progress"),
        60_000
      );
      await Bun.sleep(COPY_WAIT_MS);
      const copies = relay.deliveries
        .slice(floor)
        .filter((row) => row.session === host.id && row.data.includes(words));
      const { deliveries } = (await relay.messageThread(sent.id)).message;
      const result = {
        round,
        id: sent.id,
        words,
        stop,
        saysNotRun:
          stop.withdrawn?.includes(sent.id) === true || deliveries.at(-1).withdrawn_at != null,
        answers: copies.map((row) => relay.answers(row).map(({ data }) => data)),
        atTheStop,
        later: { rows: await rows(words), asked: asked(words) },
      };
      record(join(terminal.dir, "released-plugin-stop.jsonl"), result);
      if (stop.outcome !== "stopped" || atTheStop > 0)
        throw new Refusal(
          `The Stop answered ${stop.outcome} with ${atTheStop} rows of the message, so Claude Code was not stopped before it confirmed it`
        );
      seen.push({ ...result, delivery });
    }
    await host.capture("stopped");
    for (const { round, answers, later, saysNotRun } of seen) {
      assert.deepEqual(
        { failed: answers.flat().includes("nak"), copies: answers.length },
        { failed: false, copies: 1 },
        `The stopped message went back to Envoy (round ${round})`
      );
      assert.deepEqual(
        later,
        { rows: 0, asked: 0 },
        `The stopped message ran after the Stop (round ${round})`
      );
      assert(saysNotRun, `Nobody was told that the stopped message did not run (round ${round})`);
    }
    await host.kill();
    await host.start(true, rig.basePlugin);
    for (const { words, delivery } of seen) {
      await relay.done(await relay.redeliver(delivery));
      assert.equal(await rows(words), 0, "The stopped message came back after a restart");
    }
  } finally {
    rmSync(held, { force: true });
    watch();
  }
}
