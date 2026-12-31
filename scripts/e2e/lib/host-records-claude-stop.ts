import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { tag } from "./host-records-claude-handled";
import type { Host } from "./host-records-host";
import { type Json, jsonl, matching, record, until } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

const THAW_DELAYS_MS = [200, 700, 1_500, 2_500, 6_000];

/** The one running process of `binary` that carries the run's token. */
export function claudeProcess(run: string, binary: string): number {
  const found = readdirSync("/proc").filter((name) => {
    if (!/^\d+$/.test(name)) return false;
    try {
      return (
        readFileSync(`/proc/${name}/cmdline`, "utf8").split("\0")[0] === binary &&
        readFileSync(`/proc/${name}/environ`, "utf8")
          .split("\0")
          .includes(`HOST_RECORDS_RUN=${run}`)
      );
    } catch (error) {
      if (
        ["ENOENT", "ESRCH", "EACCES", "EPERM"].includes((error as NodeJS.ErrnoException).code ?? "")
      )
        return false;
      throw error;
    }
  });
  assert.equal(found.length, 1, `Expected one Claude Code process, found ${found.join(", ")}`);
  return Number(found[0]);
}

/** A Stop while the bridge has written a person's message to Claude Code, which has not echoed it. */
export async function stopUnechoed(scenarios: Scenarios, host: Host): Promise<void> {
  const { model, relay } = scenarios;
  const watch = relay.watchTurns(host.id);
  const rows = async (words: string): Promise<number> =>
    matching(await host.stored("transcript"), host.id, words).length;
  const asked = (words: string): number =>
    model.requests.filter(({ input }) => JSON.stringify(input.messages).includes(words)).length;
  const outcomeOf = async (id: string): Promise<string | undefined> =>
    jsonl(await host.stored("records")).find(
      (row) => row.kind === "completion" && row.payload.identity.person?.id === id
    )?.payload.outcome.kind;
  const idle = () =>
    until("Claude Code to be idle", () => {
      const last = relay.turns.findLast(
        (row) => row.session === host.id && row.frame.kind === "turn"
      );
      return last?.frame.running === true ? undefined : true;
    });
  const stops: { words: string; outcome: string; rows: number; asked: number; delivery: Json }[] =
    [];
  try {
    for (const thaw of THAW_DELAYS_MS) {
      await idle();
      const claude = claudeProcess(host.run, scenarios.rig.claude);
      const words = tag(`unechoed-${thaw}`);
      const turnFloor = relay.turns.length;
      const floor = relay.deliveries.length;
      process.kill(claude, "SIGSTOP");
      let sent: Json;
      let delivery: Json;
      let stopping: Promise<Json>;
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
        assert.equal(await rows(words), 0, "Claude Code echoed the message before the Stop");
        stopping = relay.interrupt(host.id, turn.frame.turnId);
        stopping.catch(() => undefined);
        await Bun.sleep(thaw);
      } finally {
        process.kill(claude, "SIGCONT");
      }
      const stopped = await stopping;
      const outcome = await until("the outcome of the stopped message", () => outcomeOf(sent.id));
      await relay.done(delivery);
      await idle();
      const seen = { words, outcome, rows: await rows(words), asked: asked(words), delivery };
      const { deliveries } = (await relay.messageThread(sent.id)).message;
      const saysNotRun =
        stopped.withdrawn?.includes(sent.id) === true || deliveries.at(-1).withdrawn_at != null;
      record(join(host.dir, "unechoed.jsonl"), { thaw, id: sent.id, stopped, saysNotRun, ...seen });
      assert.equal(
        saysNotRun,
        outcome === "withdrawn",
        `The person was told another outcome than the records hold (thaw ${thaw})`
      );
      if (saysNotRun)
        assert.deepEqual(
          { rows: seen.rows, asked: seen.asked },
          { rows: 0, asked: 0 },
          `The person was told that the message did not run, and Claude Code ran it (thaw ${thaw})`
        );
      stops.push(seen);
    }
    await host.capture("unechoed");
    await host.kill();
    await host.start(true);
    for (const { words, outcome, delivery, rows: stood } of stops) {
      await relay.done(await relay.deliverDirectly(host.id, delivery.data));
      assert.equal(
        await rows(words),
        outcome === "conversation" ? 1 : stood,
        `A stopped message with the outcome ${outcome} came back by itself`
      );
      if (outcome === "withdrawn")
        assert.equal(asked(words), 0, "Claude Code read a withdrawn message after the restart");
    }
    await host.capture("unechoed-restarted");
  } finally {
    watch();
  }
}
