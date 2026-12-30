import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { until } from "./host-records-runtime";

export async function shellCommand(scenarios: PiScenarios, dir: string): Promise<void> {
  const { model, relay, door } = scenarios;
  const host = scenarios.pi(dir);
  await host.start();
  const send = (mark: string) => scenarios.personMail(host, door.command(mark), "steer", mark);
  const runs = async (mark: string, expected: number, why: string): Promise<void> => {
    await Bun.sleep(3_000);
    assert.equal(door.ran(mark), expected, why);
  };
  const answeredOnce = async (id: string): Promise<void> => {
    const { replies } = await scenarios.told(host, id);
    assert.equal(
      replies.length,
      1,
      `Dispatch holds ${replies.length} answers to one command: ${replies.join(" | ")}`
    );
  };

  const finished = randomUUID();
  const first = await send(finished);
  await relay.done(first.delivery);
  assert.equal(door.ran(finished), 1);
  const result = await scenarios.told(host, first.id);
  assert.equal(result.attempts.at(-1)?.command_outcome, "ran");
  assert.equal(
    result.replies.filter((reply) => reply.includes("HOST-RECORDS-SHELL-RAN")).length,
    1
  );
  await scenarios.restart(host);
  await relay.done(await relay.deliverDirectly(host.id, first.delivery.data));
  await runs(finished, 1, "A finished command ran again");
  await answeredOnce(first.id);

  const reserved = randomUUID();
  let from = await scenarios.eventCount(host);
  await host.control("before-spawn");
  const second = await send(reserved);
  await scenarios.boundary(host, "before-spawn", from, JSON.parse(second.delivery.data).event_id);
  const states = (await scenarios.records(host, "command-state"))
    .filter((row) => row.payload.identity.person?.id === second.id)
    .map((row) => row.payload.state);
  assert.equal(
    states.at(-1),
    "started",
    `The shell was about to start with no durable reservation: ${JSON.stringify(states)}`
  );
  assert.equal(door.ran(reserved), 0);
  relay.assertHeld(second.delivery);
  await host.capture("reserved-before-kill");
  await scenarios.restart(host);
  await scenarios.toldNotKnown(host, second.id);
  await runs(reserved, 0, "A command reserved before the kill was started after it");
  await answeredOnce(second.id);

  const running = randomUUID();
  model.hold(running);
  const third = await send(running);
  await until("the command to run", () => (door.ran(running) === 1 ? true : undefined));
  relay.assertHeld(third.delivery);
  await host.capture("running-before-kill");
  await scenarios.restart(host, async () => model.release(running));
  await scenarios.toldNotKnown(host, third.id);
  await relay.done(await relay.deliverDirectly(host.id, third.delivery.data));
  await runs(running, 1, "A command killed while it ran was started again");
  await answeredOnce(third.id);

  const answered = randomUUID();
  model.hold(answered);
  const fourth = await send(answered);
  await until("the command to run", () => (door.ran(answered) === 1 ? true : undefined));
  from = await scenarios.eventCount(host);
  await host.control("append", "hold", JSON.parse(fourth.delivery.data).event_id);
  model.release(answered);
  await scenarios.boundary(host, "append", from, JSON.parse(fourth.delivery.data).event_id);
  assert.equal(
    (await scenarios.told(host, fourth.id)).attempts.at(-1)?.command_outcome,
    "ran",
    "The command's end was recorded before Dispatch had its result"
  );
  await host.capture("answered-before-kill");
  await scenarios.restart(host);
  await until(
    "the answered command to be settled",
    async () => ((await scenarios.outcome(host, fourth.id)) ? true : undefined),
    120_000
  );
  await runs(answered, 1, "A command whose result Dispatch holds ran again");
  assert.equal(
    (await scenarios.told(host, fourth.id)).attempts.at(-1)?.command_outcome,
    "ran",
    "A restart replaced a known result"
  );
  await answeredOnce(fourth.id);
}
