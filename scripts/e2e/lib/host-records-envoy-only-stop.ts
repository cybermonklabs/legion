import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { restart as restartClaude } from "./host-records-claude-handled";
import type { Host } from "./host-records-host";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { hostRecords, type Json, matching, record, until } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";
import { startBusyTurn } from "./host-records-terminal";

const QUIET_MS = 3_000;
const DID_NOT_RUN = /\b(?:taken back|withdra(?:wn|wal)|did not run|didn't run|not run|not sent)\b/i;

type BusyTurn = { readonly busy: string; readonly turnId: string };
type StopMessage = {
  readonly words: string;
  readonly mark: string;
  readonly runs?: () => number;
};
type WaitingMessage = StopMessage & { readonly id: string };

function attemptsOf(thread: Json): Json[] {
  assert(Array.isArray(thread.message?.deliveries), "Dispatch returned no delivery attempts");
  assert(thread.message.deliveries.length > 0, "Dispatch kept no attempt of the person's message");
  return thread.message.deliveries;
}

function assertNotWithdrawn(thread: Json, id: string): void {
  for (const attempt of attemptsOf(thread)) {
    assert.equal(attempt.withdrawn_at == null, true, "Dispatch says that mail still in Envoy was taken back");
    assert(
      !["not_sent", "refused"].includes(attempt.command_outcome),
      `Dispatch says that mail still in Envoy did not run: ${JSON.stringify(attempt)}`
    );
    assert(
      !DID_NOT_RUN.test(attempt.error ?? ""),
      `Dispatch gives a false Stop result: ${JSON.stringify(attempt)}`
    );
  }
  for (const reply of (thread.replies ?? []).filter((each: Json) => each.in_reply_to === id))
    assert(!DID_NOT_RUN.test(reply.body ?? ""), `Dispatch gives a false Stop reply: ${reply.body}`);
}

async function stillInEnvoy(
  scenarios: Scenarios,
  host: Host,
  person: WaitingMessage,
  companions: readonly string[],
  floor: number,
  phase: string
): Promise<void> {
  const { relay, model } = scenarios;
  const thread = await relay.messageThread(person.id);
  const rows = matching(await host.stored("transcript"), host.id, person.words);
  const records = hostRecords(await host.stored("records")).filter(
    (row) => row.payload?.identity?.person?.id === person.id
  );
  const frames = relay.deliveries.slice(floor).filter(
    (row) => row.session === host.id && [person.words, ...companions].some((words) => row.data.includes(words))
  );
  const read = model.requests.some(({ input }) => JSON.stringify(input.messages).includes(person.words));
  const state = await host.state();
  record(join(host.dir, "still-in-envoy.jsonl"), {
    phase,
    at: Date.now(),
    id: person.id,
    thread,
    mark: person.mark,
    rows,
    records,
    frames,
    read,
    runs: person.runs?.(),
    state,
  });
  assert.equal(state.exited, null, "The Stop ended the host instead of its turn");
  assert.equal(frames.length, 0, "Mail left Envoy before release; this is not an Envoy-only Stop");
  assert.equal(rows.length, 0, "The host already saved the person's message");
  assert.equal(records.length, 0, "The host recorded mail that must still be in Envoy");
  assert.equal(read, false, "The model already read the person's message");
  if (person.runs !== undefined)
    assert.equal(person.runs(), 0, "The command ran before its mail left Envoy");
  for (const attempt of attemptsOf(thread)) {
    assert.equal(attempt.accepted_at == null, true, "The host accepted mail while it was held in Envoy");
    assert.equal(attempt.command_outcome == null, true, "Dispatch has an outcome for undelivered mail");
  }
  assert.equal(
    (thread.replies ?? []).filter((reply: Json) => reply.in_reply_to === person.id).length,
    0,
    "The host answered mail it never received"
  );
  assertNotWithdrawn(thread, person.id);
  for (const words of companions)
    assert.equal(matching(await host.stored("transcript"), host.id, words).length, 0);
}

async function shownOnce(
  scenarios: Scenarios,
  host: Host,
  person: WaitingMessage,
  companions: readonly string[],
  phase: string
): Promise<void> {
  const { relay } = scenarios;
  const thread = await relay.messageThread(person.id);
  const records = hostRecords(await host.stored("records")).filter(
    (row) => row.payload?.identity?.person?.id === person.id
  );
  const counts = [person.words, ...companions].map((words) => ({ words, rows: 0 }));
  const transcript = await host.stored("transcript");
  for (const each of counts) each.rows = matching(transcript, host.id, each.words).length;
  record(join(host.dir, "still-in-envoy.jsonl"), {
    phase,
    at: Date.now(),
    id: person.id,
    mark: person.mark,
    thread,
    records,
    counts,
    runs: person.runs?.(),
  });
  assertNotWithdrawn(thread, person.id);
  if (person.runs !== undefined)
    assert.equal(person.runs(), 1, "The real command effect did not happen exactly once");
  for (const each of counts)
    assert.equal(each.rows, 1, `The Stop lost or repeated ${each.words}`);
  assert.deepEqual(
    records.filter((row) => row.kind === "completion").map((row) => row.payload.outcome.kind),
    ["conversation"],
    "The host did not keep the later delivery as one ordinary conversation message"
  );
}

async function envoyOnlyStop(
  scenarios: Scenarios,
  host: Host,
  message: StopMessage,
  works: () => Promise<BusyTurn>,
  restart: () => Promise<void>
): Promise<void> {
  const { relay, model } = scenarios;
  const watch = relay.watchTurns(host.id);
  let busy: string | undefined;
  let releaseMail: (() => Promise<void>) | undefined;
  try {
    await host.start();
    const linked = `HOST-RECORDS-ENVOY-ONLY-LINK-${randomUUID()}`;
    await relay.agent(host.id, linked);
    const linkedDelivery = await relay.delivery(host.id, linked);
    if (host.terminal) await host.prompt(`HOST-RECORDS-ENVOY-ONLY-LINK-READ-${randomUUID()}`);
    await relay.done(linkedDelivery);
    await scenarios.shown(host, linked);
    const issue = await relay.ensureIssue("ENVO", "A Stop leaves mail that is still in Envoy");
    const held = await works();
    busy = held.busy;
    releaseMail = await relay.holdMail(host.id);
    const floor = relay.deliveries.length;
    const companions = [
      `HOST-RECORDS-ENVOY-ONLY-SESSION-${randomUUID()}`,
      `HOST-RECORDS-ENVOY-ONLY-COMMENT-${randomUUID()}`,
    ];
    await relay.agent(host.id, companions[0]!);
    await relay.commentIssue(issue, `dispatch://agent/${host.id} ${companions[1]!}`);
    const { words } = message;
    const { id } = await relay.person(host.id, words, "steer");
    assert.equal(typeof id, "string", "Dispatch returned no id for the person's message");
    const person: WaitingMessage = { ...message, id };
    await relay.storedMail(host.id, words);
    await stillInEnvoy(scenarios, host, person, companions, floor, "before-stop");
    const stopped = await relay.interrupt(host.id, held.turnId);
    record(join(host.dir, "still-in-envoy.jsonl"), { phase: "stop", at: Date.now(), id, stopped });
    assert.equal(stopped.outcome, "stopped", JSON.stringify(stopped));
    assert.deepEqual(stopped.withdrawn ?? [], [], "The Stop took back mail that had not reached its host");
    model.release(busy);
    busy = undefined;
    await Bun.sleep(QUIET_MS);
    await stillInEnvoy(scenarios, host, person, companions, floor, "after-stop-before-release");
    await host.capture("still-in-envoy-stopped");
    const turnsFrom = relay.turns.length;
    const requestsFrom = model.requests.length;
    await releaseMail();
    releaseMail = undefined;
    const deliveries: Json[] = [];
    for (const each of [...companions, words]) {
      const delivery = await relay.delivery(host.id, each, floor);
      deliveries.push(delivery);
      if (host.terminal) await host.prompt(`HOST-RECORDS-ENVOY-ONLY-MAIL-READ-${randomUUID()}`);
      await relay.done(delivery);
      await scenarios.shown(host, each);
    }
    const runs = person.runs;
    if (runs !== undefined)
      await until("the real command to run once after Envoy releases its mail", () => {
        const count = runs();
        assert(count <= 1, "The later delivery ran the real command more than once");
        return count === 1 ? true : undefined;
      }, 120_000);
    await until("the later message to reach the scripted model and its turn to finish", () => {
      const read = model.requests.slice(requestsFrom).some(
        ({ input }) => JSON.stringify(input.messages).includes(words)
      );
      const turn = relay.turns.slice(turnsFrom).findLast(
        (row) => row.session === host.id && row.frame.kind === "turn"
      );
      return read && turn?.frame.running === false ? true : undefined;
    }, 120_000);
    await Bun.sleep(QUIET_MS);
    await shownOnce(scenarios, host, person, companions, "released");
    await host.capture("still-in-envoy-delivered");
    await restart();
    const resumed = `HOST-RECORDS-ENVOY-ONLY-RESUMED-${randomUUID()}`;
    await relay.agent(host.id, resumed);
    const resumedDelivery = await relay.delivery(host.id, resumed);
    if (host.terminal) await host.prompt(`HOST-RECORDS-ENVOY-ONLY-RESUMED-READ-${randomUUID()}`);
    await relay.done(resumedDelivery);
    await scenarios.shown(host, resumed);
    for (const delivery of deliveries) await relay.replay(delivery);
    await Bun.sleep(QUIET_MS);
    await shownOnce(scenarios, host, person, companions, "restarted-and-replayed");
    await host.capture("still-in-envoy-restarted");
  } finally {
    try {
      if (busy !== undefined) model.release(busy);
      await releaseMail?.();
    } finally {
      watch();
    }
  }
}

export async function piEnvoyOnlyStop(scenarios: PiScenarios, dir: string): Promise<void> {
  const host = scenarios.pi(dir, { tools: ["bash"] });
  const mark = randomUUID();
  await envoyOnlyStop(
    scenarios,
    host,
    { mark, words: scenarios.door.counted(mark), runs: () => scenarios.door.ran(mark) },
    () => scenarios.busyTurn(host),
    () => scenarios.restart(host)
  );
}

export async function claudeEnvoyOnlyStop(
  scenarios: Scenarios,
  dir: string,
  terminal = false
): Promise<void> {
  const host = scenarios.host(dir, terminal);
  const mark = randomUUID();
  await envoyOnlyStop(
    scenarios,
    host,
    { mark, words: `HOST-RECORDS-ENVOY-ONLY-PERSON-${mark}` },
    async () => {
      const busy = await startBusyTurn(scenarios, host);
      const turn = await scenarios.relay.heldTurn(host);
      return { busy, turnId: turn.frame.turnId };
    },
    () => restartClaude(host)
  );
}
