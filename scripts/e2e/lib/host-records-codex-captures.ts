import assert from "node:assert/strict";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type { CodexHost } from "./host-records-codex-host";
import { signal } from "./host-records-codex-process";
import { companionRows, v7Time, type ShownRow } from "./host-records-codex-rollout";
import { deleteRecords, marker, type CodexScenarios } from "./host-records-codex-scenarios";
import { Process, record, until, type Json } from "./host-records-runtime";

const QUEUE_RUN_MS = 30_000;
const QUEUE_LIMIT = 100;

function companion(host: CodexHost, words: string): ReturnType<typeof companionRows>[number] | undefined {
  return companionRows(host.rollouts(), words)[0];
}

function runsOf(host: CodexHost, messageId: string): Json[] {
  return host.records().filter((row) => row.kind === "person-row" && row.payload.identity.person?.id === messageId && row.payload.attribution?.queueOutcome !== undefined).map((row) => row.payload.attribution);
}

/** Has a person's message wait in Codex's own queue behind a turn that lasts longer than a queue run may. */
async function behindLongTurn(scenarios: CodexScenarios, host: CodexHost): Promise<{ words: string; delivery: Json; companionRow: NonNullable<ReturnType<typeof companion>>; row: ShownRow }> {
  const { relay, model } = scenarios;
  const words = marker("delayed-person");
  const turn = marker("long-turn");
  const from = host.events().length;
  // The run stops before Codex stores the message, so the long turn is sure to start first.
  host.queues.freezeNext = 1;
  await relay.person(host.id, words);
  const delivery = await relay.delivery(host.id, words);
  const run = await host.queues.next(words);
  model.hold(turn);
  await host.type(turn);
  await until("the long turn to reach the model", () => model.requests.some(({ latest }) => latest.includes(turn)) ? true : undefined);
  host.control("after-confirmRow");
  signal(run.pid, "SIGCONT");
  await host.queues.ended(run, QUEUE_RUN_MS);
  await Bun.sleep(QUEUE_RUN_MS + 5_000);
  assert.equal(host.shown(words).length, 0, "Codex took the message before its long turn ended");
  model.release(turn);
  const [row] = await scenarios.shown(host, words);
  await scenarios.boundary(host, "after-confirmRow", from, delivery);
  const companionRow = companion(host, words);
  assert(row && companionRow, "The message has no companion row that names its queue run");
  const queued = v7Time(companionRow.clientId), taken = v7Time(row.row.payload.id);
  assert(queued !== undefined && taken !== undefined, "The rows do not carry both of Codex's times");
  record(join(host.dir, "delayed-person.jsonl"), { at: Date.now(), run: run.at, queued, taken, waitedMs: taken - queued, clientId: companionRow.clientId, messageRow: row.row.payload.id });
  assert(taken - queued > QUEUE_RUN_MS, `The message waited only ${taken - queued} ms, so its take time would match its run too`);
  assert.equal(scenarios.completions(host, delivery).length, 0);
  relay.assertHeld(delivery);
  await host.capture("delayed-before-kill");
  await host.kill();
  host.clearControl();
  return { words, delivery, companionRow, row };
}

export async function delayedPerson(scenarios: CodexScenarios, dir: string): Promise<void> {
  const host = await scenarios.started(join(dir, "queue-time"));
  const sent = await behindLongTurn(scenarios, host);
  await host.resume();
  await scenarios.shown(host, sent.words);
  await scenarios.committed(host, sent.delivery);
  await scenarios.repeated(host, sent);
  await host.capture("delayed-recovered");

  // A host that read the take time would see this id, which no run made.
  const control = await scenarios.started(join(dir, "take-time-control"));
  const late = await behindLongTurn(scenarios, control);
  const { path } = late.companionRow.rollout;
  const before = readFileSync(path, "utf8");
  const after = before.replace(`"client_id":"${late.companionRow.clientId}"`, `"client_id":"${late.row.row.payload.id.replace(/^msg_/, "")}"`);
  assert.notEqual(after, before);
  assert.equal(Buffer.byteLength(after), Buffer.byteLength(before));
  writeFileSync(path, after);
  await control.resume();
  await scenarios.shown(control, late.words, 2);
  record(join(control.dir, "negative-controls.jsonl"), { at: Date.now(), control: "take-time-as-queue-time", rows: 2 });
}

/** Stops Codex between a user message's own row and the companion row that names its client id, then kills it. */
async function killAtFirstRow(host: CodexHost, words: string, act: () => Promise<void> | void): Promise<ShownRow> {
  const newest = host.rollouts().at(-1)!;
  const codex = host.pluginProcesses()[0]?.parent;
  assert(codex, "No Codex process to stop");
  const watcher = new Process([process.execPath, join(import.meta.dir, "host-records-codex-freeze.ts"), newest.path, String(newest.size), words, String(codex)], join(host.dir, `first-row-${host.generation}`), { PATH: process.env.PATH });
  await until("the first-row watcher", () => watcher.rows.find((row) => row.ready));
  await act();
  await until("Codex to stop at the first row", () => {
    assert(watcher.child.exitCode === null || watcher.child.exitCode === 0, "The first-row watcher failed");
    return watcher.rows.find((row) => row.stopped);
  });
  const row = host.shown(words).at(-1);
  assert(row, "The stopped rollout holds no complete row");
  const missed = companionRows(host.rollouts(), words).some(({ start, rollout }) => rollout.path === row.rollout.path && start > row.start);
  record(join(host.dir, "first-row-only.jsonl"), { at: Date.now(), words, start: row.start, end: row.end, companionWritten: missed });
  assert(!missed, "Codex wrote the companion row before it stopped, so this run shows no first-row-only state");
  await host.capture(`first-row-${host.generation}`);
  await host.kill();
  return row;
}

/** The completed row that a message's record names. */
async function recordedRow(scenarios: CodexScenarios, host: CodexHost, messageId: string): Promise<Json> {
  const completion = await until("the person's completion", () => {
    const found = host.records().filter((row) => row.kind === "completion" && row.payload.identity.person?.id === messageId);
    assert(found.length <= 1, "A person's message has two completions");
    return found[0];
  }, 120_000);
  return completion.payload.outcome.effect.row.location;
}

export async function firstRowOnly(scenarios: CodexScenarios, dir: string): Promise<void> {
  const { relay } = scenarios;

  // Two runs with equal words wait in Codex's queue. The one row can only be the older run's.
  const equal = await scenarios.started(join(dir, "oldest-of-equal"));
  const words = marker("equal-words");
  const codex = await equal.freezeEngine();
  const older = await relay.person(equal.id, words);
  await equal.queues.ended(await equal.queues.next(words, 1));
  const newer = await relay.person(equal.id, words);
  await equal.queues.ended(await equal.queues.next(words, 2));
  assert.deepEqual([older, newer].map(({ id }) => runsOf(equal, id).length > 0), [true, true], "The host did not save both runs before it queued them");
  const first = await killAtFirstRow(equal, words, () => signal(codex, "SIGCONT"));
  await equal.resume();
  const oldest = await recordedRow(scenarios, equal, older.id);
  assert.equal(oldest.startByte, first.start, "The first row was given to another run than the oldest");
  const second = await recordedRow(scenarios, equal, newer.id);
  assert.notEqual(second.startByte, first.start, "One row was given to two runs");
  await equal.idle();
  record(join(equal.dir, "equal-runs.jsonl"), { at: Date.now(), older: { id: older.id, row: oldest }, newer: { id: newer.id, row: second }, queueRuns: equal.queues.of(words).length, rows: equal.shown(words).length });
  // Codex keeps the newer message in its own queue over the kill, so a second run of it may show it twice.
  assert(equal.shown(words).length <= equal.queues.of(words).length, "A message showed without a queue run of its own");
  await equal.capture("oldest-of-equal");

  // Codex refused the only run, so equal words that a person typed are not that message.
  const refused = await scenarios.started(join(dir, "refused-run"));
  const refusedWords = marker("refused-then-typed");
  const full = await fillQueue(refused);
  refused.queues.freezeNext = 1;
  const refusedMessage = await relay.person(refused.id, refusedWords);
  const refusedRun = await refused.queues.next(refusedWords);
  // Every later copy waits here, so the refused run stays the only one.
  refused.control("findRow");
  signal(refusedRun.pid, "SIGCONT");
  await refused.queues.ended(refusedRun);
  await until("the saved refusal", () => runsOf(refused, refusedMessage.id).find((run) => run.queueOutcome === "refused"));
  await drainQueue(refused, full);
  await killAtFirstRow(refused, refusedWords, () => refused.type(refusedWords));
  refused.clearControl();
  await refused.resume();
  await scenarios.shown(refused, refusedWords, 2);
  await refused.capture("refused-run");

  // Nobody can tell whether Codex took a killed run, so equal typed words count as that message.
  const unknown = await scenarios.started(join(dir, "not-known-run"));
  const unknownWords = marker("not-known-then-typed");
  const unknownMessage = await notKnownRun(scenarios, unknown, unknownWords);
  await killAtFirstRow(unknown, unknownWords, () => unknown.type(unknownWords));
  unknown.queues.freezeNext = 0;
  await unknown.resume();
  await recordedRow(scenarios, unknown, unknownMessage.id);
  await unknown.idle();
  assert.equal(unknown.shown(unknownWords).length, 1, "The not-known run was shown beside the equal typed words");
  await unknown.capture("not-known-run");

  // The companion row names a typed message's own id, which is no run's, so the message still shows.
  const typed = await scenarios.started(join(dir, "typed-with-companion"));
  const typedWords = marker("not-known-then-typed-whole");
  await notKnownRun(scenarios, typed, typedWords);
  await typed.prompt(typedWords);
  const clientId = companion(typed, typedWords)?.clientId;
  assert(clientId && v7Time(clientId) === undefined, "Codex gave typed words the id of a queue run");
  await typed.kill();
  typed.queues.freezeNext = 0;
  await typed.resume();
  await scenarios.shown(typed, typedWords, 2);
  record(join(typed.dir, "negative-controls.jsonl"), { at: Date.now(), control: "typed-words-with-their-own-client-id", clientId, rows: 2 });
  await typed.capture("typed-with-companion");
}

/** Kills a queue run at its start, and keeps each later run of the message from reaching Codex. */
async function notKnownRun(scenarios: CodexScenarios, host: CodexHost, words: string): Promise<Json> {
  host.queues.freezeNext = Number.POSITIVE_INFINITY;
  const sent = await scenarios.relay.person(host.id, words);
  const run = await host.queues.next(words);
  signal(run.pid, "SIGKILL");
  await host.queues.ended(run);
  const outcomes = runsOf(host, sent.id).map((each) => each.queueOutcome);
  assert(outcomes.length > 0 && outcomes.every((outcome) => outcome === "not-known"), `A killed queue run was saved as ${outcomes.join(", ")}`);
  return sent;
}

/** Fills the queue of a stopped Codex to its limit, so that Codex itself refuses the next message. */
async function fillQueue(host: CodexHost): Promise<{ codex: number; last: string }> {
  const codex = await host.freezeEngine();
  const words = Array.from({ length: QUEUE_LIMIT }, (_, index) => marker(`queue-filler-${index}`));
  for (let at = 0; at < words.length; at += 10) {
    const runs = await Promise.all(words.slice(at, at + 10).map((each) => host.queue(each)));
    for (const run of runs) assert.equal(run.code, 0, `Codex refused message ${at} before its queue was full: ${run.stderr || run.stdout}`);
  }
  return { codex, last: "HOST-RECORDS-queue-filler-" };
}

async function drainQueue(host: CodexHost, { codex, last }: { codex: number; last: string }): Promise<void> {
  signal(codex, "SIGCONT");
  await until("Codex to take its whole queue", () => host.shown(last).length === QUEUE_LIMIT ? true : undefined, 600_000);
  await host.idle();
}

export async function queueRefused(scenarios: CodexScenarios, dir: string): Promise<void> {
  const host = await scenarios.started(dir);
  const full = await fillQueue(host);
  const refusal = await host.queue(marker("refused-by-codex"));
  writeFileSync(join(dir, "codex-queue-refusal.json"), JSON.stringify({ codex: scenarios.install.version, argv: ["queue", "--thread", "<thread>", "--message=<text>"], ...refusal }, null, 2));
  assert(refusal.signal === null && refusal.code === 1 && refusal.stderr.includes(`queue cannot contain more than ${QUEUE_LIMIT} submissions`), `Codex did not refuse message ${QUEUE_LIMIT + 1} for its full queue: ${JSON.stringify(refusal)}`);
  const words = marker("person-refused-by-codex");
  const card = marker("card-refused-by-codex");
  const person = await scenarios.relay.person(host.id, words);
  await host.queues.ended(await host.queues.next(words));
  await until("the host to save Codex's refusal", () => runsOf(host, person.id).find((run) => run.queueOutcome === "refused"));
  await scenarios.relay.publish(host.id, card);
  await host.queues.ended(await host.queues.next(card));
  for (const each of [words, card]) {
    assert.equal(host.shown(each).length, 0);
    assert(!scenarios.relay.deliveries.some((row) => row.data.includes(each) && scenarios.relay.answers(row).some(({ data }) => data === "done")), "A refused message was answered as done");
  }
  await host.capture("queue-full");
  await drainQueue(host, full);
  for (const each of [words, card]) { await scenarios.settled(host, each, 0, 300_000); await scenarios.shown(host, each); }
  await host.capture("queue-refusal-recovered");
}

export async function goBack(scenarios: CodexScenarios, dir: string): Promise<void> {
  const host = await scenarios.started(dir);
  const before = await scenarios.handled(host, marker("card-before-the-step"));
  const anchor = marker("first-anchor");
  await host.prompt(anchor);
  const left = await scenarios.handled(host, marker("card-that-the-step-leaves"));

  // The row of this message is behind history_base when the kill comes, and no record names it.
  const words = marker("person-that-the-step-leaves");
  const from = host.events().length;
  host.control("after-confirmRow");
  const person = await scenarios.send(host, words, "person");
  await scenarios.shown(host, words);
  await scenarios.boundary(host, "after-confirmRow", from, person.delivery);
  await host.idle();
  const original = host.rollouts().at(-1)!;
  const second = await host.goBack(anchor, marker("after-first-step"));
  assert.equal(second.base?.thread_id, original.rolloutId, "The new rollout does not go on from the file that the step left");
  for (const each of [left.words, words]) assert(host.shown(each)[0]!.start >= second.base!.end_byte_offset, "The step back did not leave this message behind");
  assert.equal(scenarios.completions(host, person.delivery).length, 0);
  await host.capture("first-step-before-kill");
  await host.kill();
  host.clearControl();
  await host.resume();
  await scenarios.shown(host, words);
  await scenarios.committed(host, person.delivery);
  for (const sent of [before, left, person]) await scenarios.repeated(host, sent);

  const afterPerson = await scenarios.crash(host, "after-confirmRow", "person");
  assert.equal(host.shown(afterPerson.words)[0]!.rollout.path, second.path, "The message after the step is not in the new rollout");
  const afterCard = await scenarios.handled(host, marker("card-after-the-step"));

  const nextAnchor = marker("second-anchor");
  await host.prompt(nextAnchor);
  const third = await host.goBack(nextAnchor, marker("after-second-step"));
  assert.equal(third.base?.thread_id, second.rolloutId, "The second step does not go on from the first step's own file id");
  assert.notEqual(third.base?.thread_id, host.id);
  const newest = await scenarios.handled(host, marker("card-after-the-second-step"));
  await host.compact();
  assert.equal(host.rollouts().at(-1)!.path, third.path, "/compact started another rollout");
  const compacted = await scenarios.handled(host, marker("card-after-compact"));
  for (const sent of [person, afterPerson]) await scenarios.repeated(host, sent);
  await host.kill();
  deleteRecords(host);
  await host.resume();
  const cards = [before, left, afterCard, newest, compacted];
  for (const sent of cards) { await scenarios.repeated(host, sent); await scenarios.handed(host, sent.delivery.data, sent.words, 1); }
  await host.capture("every-rollout-read");

  // A host that reads only the first file never sees these rows.
  await host.kill();
  deleteRecords(host);
  host.hideCard(newest.id, host.rollouts().filter(({ base }) => base !== undefined));
  await host.resume();
  await scenarios.handed(host, newest.delivery.data, newest.words, 2);
  await scenarios.handed(host, before.delivery.data, before.words, 1);
  record(join(host.dir, "negative-controls.jsonl"), { at: Date.now(), control: "first-rollout-only", rows: 2 });
}
