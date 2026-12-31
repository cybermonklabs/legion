import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import type { PiHost } from "./host-records-pi-host";
import { piTag } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { hostRecords, type Json, Refusal, record, until } from "./host-records-runtime";

const QUIET_MS = 3_000;
const DID_NOT_RUN = /\b(?:taken back|withdra(?:wn|wal)|did not run|didn't run|not run|not sent)\b/i;

interface Waiting {
  readonly id: string;
  readonly words: string;
  readonly mark: string;
  readonly others: readonly string[];
  readonly floor: number;
}

async function seen(scenarios: PiScenarios, host: PiHost, waiting: Waiting, phase: string) {
  const { door, relay } = scenarios;
  const { id, words, mark, others, floor } = waiting;
  const { message } = await relay.messageThread(id);
  const rows: number[] = [];
  for (const each of [words, ...others]) rows.push((await scenarios.rows(host, each)).length);
  const found = {
    phase,
    at: Date.now(),
    id,
    attempts: message.deliveries as Json[],
    replies: await relay.repliesTo(id),
    rows,
    records: hostRecords(await host.stored("records")).filter(
      (row) => row.payload?.identity?.person?.id === id
    ),
    frames: relay.deliveries
      .slice(floor)
      .filter(
        (row) =>
          row.session === host.id && [words, ...others].some((each) => row.data.includes(each))
      ).length,
    asked: door.requests(words).length,
    ran: door.ran(mark),
  };
  record(join(host.dir, "still-in-envoy.jsonl"), found);
  assert(found.attempts.length > 0, "Dispatch kept no attempt of the person's message");
  for (const { withdrawn_at, error } of found.attempts)
    assert(
      withdrawn_at == null && !DID_NOT_RUN.test(error ?? ""),
      `Dispatch says that a message still in Envoy was taken back: ${error ?? withdrawn_at}`
    );
  for (const reply of found.replies)
    assert(!DID_NOT_RUN.test(reply), `Dispatch gives a false answer to the message: ${reply}`);
  return found;
}

async function stillInEnvoy(
  scenarios: PiScenarios,
  host: PiHost,
  waiting: Waiting,
  phase: string
): Promise<void> {
  const found = await seen(scenarios, host, waiting, phase);
  assert.equal((await host.state()).exited, null, "The Stop ended the program, not its turn");
  assert.equal(found.frames, 0, "Mail left Envoy early, so this run proves nothing about it");
  assert.deepEqual(found.rows, [0, 0, 0], "The conversation holds mail that is still in Envoy");
  assert.equal(found.records.length, 0, "The host recorded a message that is still in Envoy");
  assert.equal(found.asked, 0, "The model read a message that is still in Envoy");
  assert.equal(found.ran, 0, "A message that is still in Envoy ran");
  assert.equal(found.replies.length, 0, "The host answered a message that is still in Envoy");
  for (const { accepted_at } of found.attempts)
    assert(accepted_at == null, "The host accepted a message that is still in Envoy");
}

async function handledOnce(
  scenarios: PiScenarios,
  host: PiHost,
  waiting: Waiting,
  phase: string
): Promise<void> {
  const found = await seen(scenarios, host, waiting, phase);
  assert.deepEqual(found.rows, [1, 1, 1], "The Stop lost or repeated mail that was in Envoy");
  assert.equal(found.ran, 1, "The message's tool call did not run exactly once");
  assert.deepEqual(
    found.records
      .filter(({ kind }) => kind === "completion")
      .map(({ payload }) => payload.outcome.kind),
    ["conversation"],
    "The host did not record the message as one line of the conversation"
  );
}

export async function piEnvoyOnlyStop(scenarios: PiScenarios, dir: string): Promise<void> {
  const { door, model, relay } = scenarios;
  const host = scenarios.pi(dir, { tools: ["bash"] });
  await host.start();
  const stopWatch = relay.watchTurns(host.id);
  try {
    const before = piTag("envoy-only-before");
    const first = await scenarios.send(host, before);
    await scenarios.shown(host, before);
    await relay.done(first);
    const issue = await relay.ensureIssue("ENVO", "A Stop leaves mail that is still in Envoy");
    const { busy, turnId } = await scenarios.busyTurn(host);

    const mark = randomUUID();
    const words = piTag("envoy-only-person");
    const session = piTag("envoy-only-session");
    const comment = piTag("envoy-only-comment");
    const releaseMail = await relay.holdMail(host.id);
    let waiting: Waiting;
    try {
      const floor = relay.deliveries.length;
      await relay.agent(host.id, session);
      await relay.storedMail(host.id, session);
      const posted = await relay.commentIssue(issue, `dispatch://agent/${host.id} ${comment}`);
      const target = `session:${host.id}`;
      const isMentioned = Array.isArray(posted.mentions) && posted.mentions.some(
        (each: Json) => each.target === target && each.session_id === host.id
      );
      const isOwed = Array.isArray(posted.deliveries) && posted.deliveries.some(
        (each: Json) => each.comment_id === posted.id && each.target === target &&
          each.attempt === 1 && each.state !== "failed"
      );
      if (typeof posted.id !== "string" || !isMentioned || !isOwed)
        throw new Refusal(
          `Dispatch did not address the comment to ${target}: ${JSON.stringify(posted)}`
        );
      await relay.storedMail(host.id, comment);
      const { id } = await relay.person(host.id, `${words} ${door.counted(mark)}`);
      await relay.storedMail(host.id, words);
      waiting = { id, words, mark, others: [session, comment], floor };
      await stillInEnvoy(scenarios, host, waiting, "before-stop");
      const stopped = await relay.interrupt(host.id, turnId);
      model.release(busy);
      scenarios.note(host, "envoy-only-stop", { id, stopped });
      assert.equal(stopped.outcome, "stopped", JSON.stringify(stopped));
      assert.deepEqual(
        stopped.withdrawn,
        [],
        "The Stop named a message that had not reached the host"
      );
      await Bun.sleep(QUIET_MS);
      await stillInEnvoy(scenarios, host, waiting, "after-stop");
      await host.capture("envoy-only-stopped");
    } finally {
      await releaseMail();
    }

    const turnsFrom = relay.turns.length;
    const sent: { words: string; delivery: Json }[] = [];
    for (const each of [session, comment, words]) {
      const delivery = await relay.delivery(host.id, each, waiting.floor);
      await scenarios.shown(host, each);
      await relay.done(delivery);
      sent.push({ words: each, delivery });
    }
    await until(
      "the turn of the message to run its tool call and end",
      () => {
        const turn = relay.turns
          .slice(turnsFrom)
          .findLast((row) => row.session === host.id && row.frame.kind === "turn");
        return door.ran(mark) > 0 && turn?.frame.running === false ? true : undefined;
      },
      120_000
    );
    await Bun.sleep(QUIET_MS);
    await handledOnce(scenarios, host, waiting, "released");

    await host.capture("envoy-only-before-kill");
    await scenarios.restart(host);
    for (const each of sent) await scenarios.again(host, each.delivery, each.words);
    await Bun.sleep(QUIET_MS);
    await handledOnce(scenarios, host, waiting, "restarted-and-sent-again");
  } finally {
    stopWatch();
  }
}
