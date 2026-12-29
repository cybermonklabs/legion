import assert from "node:assert/strict";
import { Database } from "bun:sqlite";
import { readdirSync } from "node:fs";
import { join } from "node:path";
import { marker, type CodexHost } from "./host-records-codex-host";
import type { CodexModelRequest } from "./host-records-codex-model";
import { shownRows } from "./host-records-codex-rollout";
import type { CodexScenarios, Sent, Sort } from "./host-records-codex-scenarios";
import { type Json, Refusal, endHost, record, until } from "./host-records-runtime";

type Waiting = { plugin: string; queued: Json[]; rows: Json[] };
const REFERENCE_LIST =
  "[Dispatch: what people wrote to this session in the last 72 hours, newest first, word for word. Reference, not a new request.]";

function carries(request: CodexModelRequest, word: string): boolean {
  return (JSON.parse(request.whole) as Json[]).some((item) =>
    (item.role === "user" || item.role === "developer") &&
    Array.isArray(item.content) && item.content.some((part: Json) =>
      typeof part.text === "string" && !part.text.startsWith(REFERENCE_LIST) &&
      part.text.includes(word)
    )
  );
}

function savedAtCut(host: CodexHost, starter: string, words: readonly string[]) {
  const rollouts = host.rollouts();
  const began = shownRows(rollouts, starter)[0];
  if (!began || rollouts.length !== 1)
    throw new Refusal("The interrupted starter is not in one current rollout");
  const turn = began.rollout.rows.findLast(({ row, start }) =>
    start < began.start && row.type === "event_msg" && row.payload?.type === "task_started"
  )?.row.payload.turn_id;
  const cut = began.rollout.rows.find(({ row }) =>
    row.type === "event_msg" && row.payload?.type === "turn_aborted" &&
    row.payload.turn_id === turn
  );
  if (typeof turn !== "string" || !cut)
    throw new Refusal("The starter's interrupted turn has no matching durable turn_aborted row");
  return {
    turn, cut,
    lines: words.map((word) => ({
      word, rows: shownRows(rollouts, word).filter((each) => each.start < cut.start),
    })),
  };
}

function waiting(host: CodexHost): Waiting {
  const rows = host.shown("").map(({ text, row, rollout }) => ({ text, row, thread: rollout.thread }));
  const file = readdirSync(host.codexHome).find((name) => /^queue_\d+\.sqlite$/.test(name));
  if (file === undefined) return { plugin: host.waitingItems(), queued: [], rows };
  const database = new Database(join(host.codexHome, file), { readonly: true });
  try {
    database.run("PRAGMA busy_timeout = 2000");
    return {
      plugin: host.waitingItems(),
      rows,
      queued: database.query<Json, [string]>(
        "SELECT payload_json FROM queued_items WHERE thread_id = ?"
      ).all(host.thread),
    };
  } finally {
    database.close();
  }
}

async function cutOff(scenarios: CodexScenarios, dir: string, starts: Sort): Promise<void> {
  const { model, relay } = scenarios;
  const host = await scenarios.started(dir);
  const first = marker(`cut-off-starts-${starts}`);
  const second = marker(`cut-off-waits-${starts === "card" ? "person" : "agent"}`);
  const words = [first, second];
  const evidence = join(dir, "cut-off.jsonl");
  model.hold(first);
  try {
    const requestFloor = model.requests.length;
    const starter = await scenarios.send(host, first, starts);
    await until("the delivered message to start an unanswered Codex model request", () =>
      model.requests.slice(requestFloor).some((request) =>
        request.thread === host.thread && request.latest.includes(first))
        ? true : undefined
    );
    let firstRow;
    try {
      firstRow = await until("the held starter's durable line", () => host.shown(first).at(-1));
    } catch (error) {
      throw new Refusal(`The held starter's durable line was not observed: ${String(error)}`);
    }
    const beforeOther = model.requests.length;
    const other = await scenarios.send(host, second, starts === "card" ? "person" : "card");
    let kept: Waiting;
    try {
      kept = await until("the second message to wait outside every model request", () => {
        if (model.requests.slice(beforeOther).some((request) =>
          request.thread === host.thread && carries(request, second)))
          throw new Refusal("The unanswered-turn cut was missed: a model request already carried the second message");
        const state = waiting(host);
        return JSON.stringify(state).includes(second) ? state : undefined;
      }, 60_000);
    } catch (error) {
      if (error instanceof Refusal) throw error;
      record(evidence, { step: "setup not reached", at: Date.now(), waiting: waiting(host), error: String(error) });
      throw new Refusal(`The unanswered-turn waiting message was not reached: ${String(error)}`);
    }
    const produced = host.rollouts().flatMap(({ rows }) => rows).filter(({ row }) =>
      row.timestamp >= firstRow.row.timestamp && row.type === "response_item" &&
      (row.payload?.role === "assistant" || row.payload?.type === "function_call")
    );
    if (produced.length !== 0)
      throw new Refusal("The required cut has already produced assistant output or a tool call");
    const messages: Sent[] = [starter, other];
    await host.capture("both-wait-before-cut");
    try {
      await host.interrupt();
    } catch (error) {
      throw new Refusal(`The unanswered Codex turn could not be interrupted: ${String(error)}`);
    }
    const claimed = messages.map((sent) =>
      relay.answered(host.id, sent.words) !== undefined ||
      scenarios.completions(host, sent.delivery).length > 0
    );
    messages.forEach((sent, index) => {
      if (claimed[index])
        assert(shownRows(host.rollouts(), sent.words).length > 0,
          `Handled with no saved line: ${sent.words}`);
    });
    const cut = savedAtCut(host, first, words);
    const linesAtCut = cut.lines;
    assert.equal(linesAtCut[0]!.rows.length, 1, "The starter has other than one saved line at interruption");
    assert(linesAtCut.every(({ rows }) => rows.length <= 1), "A waiting message already showed twice");
    record(evidence, { step: "at interruption", at: Date.now(), starts, thread: host.thread,
      starter, other, cut, claimed, waiting: kept, requests: model.requests.slice(requestFloor), produced });
    model.release(first);
    const nextPrompt = marker("after-the-cut-off-turn");
    const nextFloor = model.requests.length;
    await host.prompt(nextPrompt, false);
    const next = await until("the first model request that carries the next prompt", () =>
      model.requests.slice(nextFloor).find((request) =>
        request.thread === host.thread && carries(request, nextPrompt)));
    record(evidence, { step: "first request after cut", at: Date.now(), next, linesAtCut,
      before: model.requests.slice(nextFloor, model.requests.indexOf(next)) });
    for (const { word, rows } of linesAtCut)
      if (rows.length > 0)
        assert(carries(next, word), `The next model request lost a saved interrupted message: ${word}`);
    for (const { word, rows } of linesAtCut)
      if (rows.length === 0)
        await until(`a later model request to carry the still-queued interrupted message ${word}`, () =>
          model.requests.slice(nextFloor).some((request) =>
            request.thread === host.thread && carries(request, word)) ? true : undefined,
          180_000
        );
    for (const sent of messages) {
      const [line] = await scenarios.shown(host, sent.words);
      const completion = await scenarios.committed(host, sent.delivery);
      assert(completion.recordedAt >= Date.parse(line!.row.timestamp),
        `Recorded as handled before its saved line: ${sent.words}`);
      relay.assertRecordedFirst(await relay.settled(host.id, sent.words), completion.id);
      assert.equal(shownRows(host.allRollouts(), sent.words).length, 1,
        "The interrupted message showed in more than one conversation");
    }
    await host.idle();
    await host.capture("requests-carried-both");
    await host.kill();
    await host.resume();
    for (const sent of messages) {
      await relay.replay(sent.delivery, host.id);
      await relay.done(await relay.redeliver(sent.delivery));
    }
    const afterRestart = marker("after-cut-off-restart-and-replay");
    const restartedFloor = model.requests.length;
    await host.prompt(afterRestart);
    const resumed = model.requests.slice(restartedFloor).find((request) =>
      request.thread === host.thread && request.latest.includes(afterRestart));
    assert(resumed, "The real Codex host did not request the model after restart");
    for (const sent of messages) {
      assert.equal(shownRows(host.allRollouts(), sent.words).length, 1,
        `A restart or replay duplicated the interrupted message: ${sent.words}`);
      assert.equal(scenarios.completions(host, sent.delivery).length, 1,
        "The interrupted message has more than one completion");
      assert(carries(resumed, sent.words), "Restart lost the handled message from the active conversation");
    }
    record(evidence, { step: "restart and copies", at: Date.now(), starts,
      rows: words.map((word) => shownRows(host.allRollouts(), word)), resumed });
    await host.capture("after-cut-off-restart");
  } finally {
    try {
      await endHost(host, true);
    } finally {
      model.release(first);
    }
  }
}

export async function codexCutOffTurn(scenarios: CodexScenarios, dir: string): Promise<void> {
  const failures: unknown[] = [];
  for (const starts of ["card", "person"] as const) {
    try {
      await cutOff(scenarios, join(dir, `starts-${starts}`), starts);
    } catch (error) {
      failures.push(error);
    }
  }
  if (failures.length === 1) throw failures[0];
  if (failures.length > 1) {
    const reasons = failures.map(String).join(" ## ");
    throw failures.every((failure) => failure instanceof Refusal)
      ? new Refusal(reasons) : new AggregateError(failures, reasons);
  }
}
