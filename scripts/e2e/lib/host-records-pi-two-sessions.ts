import assert from "node:assert/strict";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import type { PiHost } from "./host-records-pi-host";
import { asJsonl, piRecords, piRows, piTag, teamTopic } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { hostRecords, type Json, matching, record, until } from "./host-records-runtime";

interface Conversation {
  readonly session: string;
  readonly path: string;
}
interface Handled {
  readonly rows: readonly Json[];
  readonly completions: readonly Json[];
}

async function settledConversation(host: PiHost): Promise<Conversation> {
  return until(
    "the program to end its turn",
    async () => {
      const { session, transcript, streaming, settled } = await host.state();
      return streaming === false && settled === true ? { session, path: transcript } : undefined;
    },
    120_000
  );
}

async function handledIn(host: PiHost, session: string, event: Json): Promise<Handled> {
  const journal = await host.journal(session);
  return {
    rows: matching(asJsonl(piRows(journal, session)), session, event.payload_summary),
    completions: hostRecords(asJsonl(piRecords(journal))).filter(
      ({ kind, payload }) => kind === "completion" && payload.identity.eventId === event.event_id
    ),
  };
}

async function assertHandledOnce(
  host: PiHost,
  { session }: Conversation,
  event: Json,
  when: string
): Promise<void> {
  const { rows, completions } = await handledIn(host, session, event);
  assert.equal(
    rows.length,
    1,
    `Session ${session} answered that it handled the event and shows it ${rows.length} times ${when}`
  );
  assert.equal(
    completions.length,
    1,
    `Session ${session} has ${completions.length} records of the event ${when}`
  );
  const { sessionId, payload } = completions[0]!;
  const { identity, outcome } = payload;
  assert.deepEqual(
    {
      owner: sessionId,
      recipient: identity.sessionId,
      dedupeKey: identity.dedupeKey,
      outcome: outcome.kind,
      line: (outcome.effect?.row ?? outcome.row)?.location.entryId,
    },
    {
      owner: session,
      recipient: session,
      dedupeKey: event.dedupe_key,
      outcome: "conversation",
      line: rows[0]!.uuid,
    },
    `The record of session ${session} does not name its own line of the event ${when}`
  );
}

async function switchTo(
  { relay }: PiScenarios,
  host: PiHost,
  { session, path }: Conversation
): Promise<void> {
  await settledConversation(host);
  assert.notEqual((await host.omp({ type: "switch_session", sessionPath: path })).cancelled, true);
  assert.equal((await host.state()).session, session, "The program opened another session");
  const own = piTag("own-mail-after-the-switch");
  const floor = relay.deliveries.length;
  await relay.publish(session, own);
  await relay.settled(session, own, floor);
  const journal = await host.journal(session);
  assert.equal(
    matching(asJsonl(piRows(journal, session)), session, own).length,
    1,
    `Session ${session} does not show its own mail once after the switch`
  );
}

async function secondConversation(
  scenarios: PiScenarios,
  host: PiHost,
  topic: string
): Promise<Conversation> {
  assert.notEqual((await host.omp({ type: "new_session" })).cancelled, true);
  const session = (await host.state()).session as string;
  assert.notEqual(session, host.id);
  await until(
    "the second session's registration",
    async () => ((await scenarios.topics(session)).length > 0 ? true : undefined),
    120_000
  );
  assert(
    !(await scenarios.topics(session)).includes(topic),
    "The second session follows the topic before it asks for it"
  );
  await host.prompt(`HOST-RECORDS-FOLLOW:${topic}`);
  await scenarios.awaitFollow(session, topic, true);
  const second = await settledConversation(host);
  assert.equal(second.session, session);
  return second;
}

export async function piTwoSessions(scenarios: PiScenarios, dir: string): Promise<void> {
  const { relay } = scenarios;
  const host = scenarios.pi(dir);
  await host.start();
  const { pid } = await host.state();
  const topic = teamTopic("two-sessions");
  await scenarios.follow(host, topic);
  const first = await settledConversation(host);
  assert.equal(first.session, host.id);
  const second = await secondConversation(scenarios, host, topic);
  await switchTo(scenarios, host, first);
  for (const { session } of [first, second]) await scenarios.awaitFollow(session, topic, true);

  const words = piTag("one-event-to-two-sessions");
  const floor = relay.deliveries.length;
  const { envelope, ack } = await relay.publish(first.session, words, {}, topic);
  const inFirst = await relay.settled(first.session, words, floor);
  await assertHandledOnce(host, first, envelope, "while it is open");
  assert.equal(
    relay.answered(second.session, words, floor),
    undefined,
    "The second session answered for the event while the first one was open"
  );
  assert.deepEqual(
    await handledIn(host, second.session, envelope),
    { rows: [], completions: [] },
    "The event reached the second session while the first one was open"
  );

  await switchTo(scenarios, host, second);
  const inSecond = await relay.settled(second.session, words, floor);
  await assertHandledOnce(host, second, envelope, "after the switch to it");
  await assertHandledOnce(host, first, envelope, "after the switch away from it");

  await switchTo(scenarios, host, first);
  await assertHandledOnce(host, first, envelope, "after the switch back to it");
  await assertHandledOnce(host, second, envelope, "after the switch away from it");
  assert.equal((await host.state()).pid, pid, "The two sessions were not in one program");

  const copies = relay.deliveries
    .slice(floor)
    .filter(({ data }) => data.includes(words))
    .map(({ session, data, headers }) => {
      const { event_id, dedupe_key } = JSON.parse(data) as Json;
      return {
        session: session as string,
        event_id,
        dedupe_key,
        subject: [headers["Envoy-Subject"]].flat()[0],
        sequence: Number([headers["Envoy-Stream-Seq"]].flat()[0]),
      };
    });
  record(join(dir, "two-sessions.jsonl"), {
    at: Date.now(),
    pid,
    first: first.session,
    second: second.session,
    envelope,
    ack,
    copies,
  });
  assert.deepEqual(
    new Set(copies.map(({ session }) => session)),
    new Set([first.session, second.session])
  );
  for (const { session, ...copy } of copies)
    assert.deepEqual(
      copy,
      {
        event_id: envelope.event_id,
        dedupe_key: envelope.dedupe_key,
        subject: topic,
        sequence: ack.seq,
      },
      `Session ${session} got something other than the one event that was posted`
    );

  for (const start of ["same-program", "restarted"] as const) {
    if (start === "restarted") {
      await switchTo(scenarios, host, first);
      await scenarios.restart(host);
    }
    for (const [conversation, delivery] of [
      [first, inFirst],
      [second, inSecond],
    ] as const) {
      if ((await host.state()).session !== conversation.session)
        await switchTo(scenarios, host, conversation);
      await relay.replay(delivery);
      await relay.done(await relay.redeliver(delivery));
      await assertHandledOnce(host, conversation, envelope, `after its repeats (${start})`);
    }
    await host.capture(start);
    writeFileSync(join(dir, `${start}-second-journal.jsonl`), await host.journal(second.session), {
      mode: 0o600,
    });
  }
}
