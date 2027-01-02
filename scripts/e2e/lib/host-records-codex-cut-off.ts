import assert from "node:assert/strict";
import { Database } from "bun:sqlite";
import { existsSync, readdirSync } from "node:fs";
import { basename, join } from "node:path";
import { type CodexHost, marker } from "./host-records-codex-host";
import type { CodexModelRequest } from "./host-records-codex-model";
import { type RolloutRow, type ShownRow, shownRows } from "./host-records-codex-rollout";
import type { CodexScenarios, Sent, Sort } from "./host-records-codex-scenarios";
import { endHost, type Json, present, Refusal, record, until } from "./host-records-runtime";

type Message = Sent & { sort: Sort };

const SENDER: Readonly<Record<Sort, string>> = { card: "agent", person: "person" };
/** The items that Codex saves in a conversation to set up a turn. The model did not write them. */
const SETUP_ITEMS: readonly string[] = ["additional_tools", "configuration_update"];

/** Whether one user's item of the request holds the words, and says exactly `text`. What a hook adds, like Dispatch's list of people's messages, is a developer's item. */
function carriesOnce(request: CodexModelRequest, words: string, text = words): boolean {
  const holding = userTexts(request).filter((each) => each.includes(words));
  return holding.length === 1 && holding[0] === text;
}

function userTexts(request: CodexModelRequest): string[] {
  return (JSON.parse(request.whole) as Json[])
    .filter((item) => item.role === "user" && Array.isArray(item.content))
    .map((item) => item.content.map((part: Json) => part.text ?? "").join("\n"));
}

/** Whether the line is the message in its own form. A person's message that the session could not accept comes as a card, which holds the words too. */
function isOwnLine({ sort, words }: Message, { route, text }: ShownRow): boolean {
  return route === "user" && (sort === "person" ? text === words : text.startsWith("envoy:\n"));
}

function place({ rollout, row, start, end }: ShownRow): Json {
  return { path: rollout.path, start, end, row };
}

/** Runs a step that only brings the case to its cut, or to the first request after it. Its failure refuses the run: it says nothing about an interrupted message. */
async function premise<T>(missed: string, reach: () => Promise<T>): Promise<T> {
  try {
    return await reach();
  } catch (error) {
    throw error instanceof Refusal ? error : new Refusal(`${missed}: ${String(error)}`);
  }
}

function queued(host: CodexHost): { payload_json: string }[] {
  const file = readdirSync(host.codexHome).find((name) => /^queue_\d+\.sqlite$/.test(name));
  if (file === undefined) return [];
  const database = new Database(join(host.codexHome, file), { readonly: true });
  try {
    database.run("PRAGMA busy_timeout = 2000");
    return database
      .query<{ payload_json: string }, [string]>(
        "SELECT payload_json FROM queued_items WHERE thread_id = ?"
      )
      .all(host.thread);
  } finally {
    database.close();
  }
}

type Whereabouts = {
  inPlugin: boolean;
  queuedFile: boolean;
  queueAttempts: number;
  queueRuns: number;
  inQueue: boolean;
  lines: number;
};

/**
 * Where the message is now. The plugin moves its file from `waiting` to `queued`, names the message in `sent`, and then runs `codex queue`.
 * A message that is lost with an attempt or a run was lost after the plugin gave it to Codex. The attempts are files, because the look for runs can miss a short one.
 */
function whereIs(host: CodexHost, { words, id }: Sent): Whereabouts {
  const files = (name: string): string[] => {
    const directory = join(host.stateDir, "codex-inbox", encodeURIComponent(host.thread), name);
    if (!existsSync(directory)) return [];
    return readdirSync(directory)
      .filter((each) => each.endsWith(".json"))
      .map((each) => present(join(directory, each)));
  };
  return {
    inPlugin: host.waitingItems().includes(words),
    queuedFile: files("queued").some((item) => item.includes(words)),
    queueAttempts: files("sent")
      .flatMap((file): Json[] => JSON.parse(file).sent)
      .filter((attempt) => JSON.stringify(attempt).includes(id)).length,
    queueRuns: host.queues.of(words).length,
    inQueue: queued(host).some(({ payload_json }) => payload_json.includes(words)),
    lines: host.shown(words).length,
  };
}

/** Whether Codex wrote the row for something other than the turn's input. */
function isOutput({ type, payload }: Json): boolean {
  if (type === "response_item")
    return payload?.type === "message"
      ? !["user", "developer"].includes(payload.role)
      : !SETUP_ITEMS.includes(payload?.type);
  return (
    type === "event_msg" &&
    payload?.type === "item_completed" &&
    payload.item?.type !== "UserMessage"
  );
}

/** The turn that holds the starter's line, from its start to the Escape. Refuses a turn that ended in another way, or that had any output. */
function unansweredCut(
  host: CodexHost,
  starter: ShownRow
): { turn: string; began: RolloutRow; ended: RolloutRow } {
  const rollouts = host.rollouts();
  if (rollouts.length !== 1 || rollouts[0]!.path !== starter.rollout.path)
    throw new Refusal("The interrupted starter is not in one current rollout");
  const { rows } = rollouts[0]!;
  const turn = starter.row.payload.internal_chat_message_metadata_passthrough?.turn_id;
  if (typeof turn !== "string") throw new Refusal("The starter's line names no turn");
  const mark = (type: string): RolloutRow | undefined =>
    rows.find(
      ({ row }) =>
        row.type === "event_msg" && row.payload?.type === type && row.payload.turn_id === turn
    );
  const began = mark("task_started");
  const ended = mark("turn_aborted");
  if (!began || !ended || began.start >= starter.start || starter.start >= ended.start)
    throw new Refusal("The starter's interrupted turn has no matching durable turn_aborted row");
  if (ended.row.payload.reason !== "interrupted")
    throw new Refusal(
      `The starter's turn was not ended by Escape, but as ${ended.row.payload.reason}`
    );
  const output = rows.filter(
    ({ row, start }) => start > began.start && start < ended.start && isOutput(row)
  );
  if (output.length > 0)
    throw new Refusal(
      `The interrupted turn had already produced output or a tool call: ${JSON.stringify(output)}`
    );
  return { turn, began, ended };
}

/** The message's one completion, which has to name its only attempt and the line that shows it. */
async function completed(
  scenarios: CodexScenarios,
  host: CodexHost,
  { id, sort, words, delivery }: Message,
  line: ShownRow
): Promise<Json> {
  const completion = await scenarios.committed(host, delivery);
  const { identity, outcome } = completion.payload;
  const location = outcome.effect?.row?.location;
  assert.deepEqual(
    {
      message: sort === "person" ? identity.person?.id : identity.eventId,
      attempt: identity.person?.attempt,
      file: basename(location?.fileId ?? ""),
      startByte: location?.startByte,
      endByteExclusive: location?.endByteExclusive,
    },
    {
      message: id,
      attempt: sort === "person" ? 1 : undefined,
      file: basename(line.rollout.path),
      startByte: line.start,
      endByteExclusive: line.end,
    },
    `The completion does not name the message's attempt and its saved line: ${words}`
  );
  assert(
    completion.recordedAt >= Date.parse(line.row.timestamp),
    `Recorded as handled before its saved line: ${words}`
  );
  return completion;
}

async function cutOff(scenarios: CodexScenarios, dir: string, starts: Sort): Promise<void> {
  const { model, relay } = scenarios;
  const host = await scenarios.started(dir);
  const waits: Sort = starts === "card" ? "person" : "card";
  const first = marker(`cut-off-starts-${starts}`);
  const second = marker(`cut-off-waits-${SENDER[waits]}`);
  const evidence = join(dir, "cut-off.jsonl");
  const requestsSince = (floor: number): CodexModelRequest[] =>
    model.requests.slice(floor).filter(({ thread }) => thread === host.thread);
  model.hold(first);
  try {
    const starterFloor = model.requests.length;
    const starter: Message = { ...(await scenarios.send(host, first, starts)), sort: starts };
    await until("the delivered message to start an unanswered Codex model request", () =>
      requestsSince(starterFloor).some(({ latest }) => latest.includes(first)) ? true : undefined
    );
    const saved = await premise("The held starter's durable line was not observed", () =>
      until("the held starter's durable line", () => host.shown(first)[0])
    );
    if (!isOwnLine(starter, saved))
      throw new Refusal(
        `The ${SENDER[starts]}'s message started the turn in another form: ${saved.text}`
      );

    const other: Message = { ...(await scenarios.send(host, second, waits)), sort: waits };
    await premise("The second message did not wait in the plugin's inbox", () =>
      until(
        "the second message to be in the plugin's inbox",
        () => (whereIs(host, other).inPlugin ? true : undefined),
        60_000,
        () => whereIs(host, other)
      )
    );
    await host.capture("both-wait-before-cut");
    const waiting = { ...whereIs(host, other), plugin: host.waitingItems() };
    if (
      !waiting.inPlugin ||
      waiting.queuedFile ||
      waiting.queueAttempts > 0 ||
      waiting.queueRuns > 0 ||
      waiting.inQueue ||
      waiting.lines > 0
    )
      throw new Refusal(
        `The second message did not wait in the plugin's inbox alone at Escape: ${JSON.stringify(waiting)}`
      );
    const beforeCut = requestsSince(starterFloor);
    if (beforeCut.length !== 1)
      throw new Refusal(
        `The unanswered-turn cut was missed: Codex sent ${beforeCut.length} model requests before Escape`
      );

    const nextFloor = model.requests.length;
    await premise("The unanswered Codex turn could not be interrupted", () => host.interrupt());
    const cut = unansweredCut(host, saved);
    if (host.shown(second).some(({ start }) => start < cut.ended.start))
      throw new Refusal("The second message got its line before the cut, so it did not wait");
    const messages = [starter, other];
    const handledUnsaved = messages
      .filter(
        ({ words, delivery }) =>
          (relay.answered(host.id, words) !== undefined ||
            scenarios.completions(host, delivery).length > 0) &&
          host.shown(words).length === 0
      )
      .map(({ words }) => words);
    record(evidence, {
      step: "at interruption",
      at: Date.now(),
      starts,
      thread: host.thread,
      starter,
      other,
      saved: place(saved),
      cut,
      handledUnsaved,
      waiting,
      requests: beforeCut,
    });

    await premise("Codex did not come back to an empty composer after Escape", async () => {
      await host.capture("after-escape");
      await host.emptyComposer();
    });
    model.release(first);
    const nextPrompt = marker("after-the-cut-off-turn");
    const next = await premise(
      "The typed prompt did not bring the first model request after the cut",
      async () => {
        await host.prompt(nextPrompt, false);
        const [typed] = await scenarios.shown(host, nextPrompt);
        const request = await until(
          "the first model request after the cut",
          () => requestsSince(nextFloor)[0]
        );
        record(evidence, {
          step: "first request after cut",
          at: Date.now(),
          typed: place(typed!),
          next: request,
          second: whereIs(host, other),
          rolledBack: host
            .rollouts()
            .flatMap(({ rows }) => rows)
            .filter(
              ({ row, start }) =>
                start > cut.ended.start && row.payload?.type === "thread_rolled_back"
            ),
        });
        if (typed!.text !== nextPrompt || !carriesOnce(request, nextPrompt))
          throw new Refusal(
            `The first model request after the cut is not that of the typed prompt alone, which got the line: ${typed!.text}`
          );
        return request;
      }
    );

    const handled: { message: Message; line: ShownRow }[] = [];
    const failures: unknown[] = [];
    /** Judges one message by the request that has to carry it. A failure is kept, so that the starter, which Codex keeps, does not hide the other, which the plugin keeps. */
    const judge = async (
      message: Message,
      request: () => CodexModelRequest | Promise<CodexModelRequest>
    ): Promise<void> => {
      const { words, sort } = message;
      try {
        assert(!handledUnsaved.includes(words), `Handled with no saved line: ${words}`);
        const carrying = await request();
        const [line] = await scenarios.shown(host, words);
        assert(
          isOwnLine(message, line!),
          `The ${SENDER[sort]}'s message has a line in another form: ${line!.text}`
        );
        assert(
          carriesOnce(carrying, words, line!.text),
          `Model request ${carrying.number} does not carry the interrupted message exactly once: ${words}`
        );
        const completion = await completed(scenarios, host, message, line!);
        relay.assertRecordedFirst(await relay.settled(host.id, words), completion.id);
        assert.equal(
          shownRows(host.allRollouts(), words).length,
          1,
          `The interrupted message showed in more than one conversation: ${words}`
        );
        handled.push({ message, line: line! });
      } catch (error) {
        failures.push(error);
      }
    };
    await judge(starter, () => next);
    await judge(other, () =>
      until(
        `a later model request to carry the still-queued interrupted message ${second}`,
        () =>
          requestsSince(nextFloor).find((request) =>
            userTexts(request).some((text) => text.includes(second))
          ),
        180_000,
        () => {
          const { queueAttempts, queueRuns } = whereIs(host, starter);
          return { ...whereIs(host, other), starter: { queueAttempts, queueRuns } };
        }
      )
    );
    record(evidence, {
      step: "both messages judged",
      at: Date.now(),
      starter: whereIs(host, starter),
      other: whereIs(host, other),
      failures: failures.map(String),
    });
    if (failures.length === 1) throw failures[0];
    if (failures.length > 1) throw new AggregateError(failures, failures.map(String).join(" && "));
    await host.idle();
    await host.capture("requests-carried-both");

    await host.kill();
    await host.resume();
    const copies = messages.map(({ words, delivery }) => ({ copy: "original", words, delivery }));
    for (const { words, delivery } of messages) {
      const since = relay.deliveries.length;
      await relay.replay(delivery, host.id);
      const replayed = relay.deliveries
        .slice(since)
        .find((row) => row.session === host.id && row.data.includes(words));
      assert(replayed, `The replay at a new sequence did not reach the session: ${words}`);
      const redelivered = await relay.redeliver(delivery);
      await relay.done(redelivered);
      copies.push(
        { copy: "replay", words, delivery: replayed },
        { copy: "redelivery", words, delivery: redelivered }
      );
    }
    const afterRestart = marker("after-cut-off-restart-and-replay");
    const restartedFloor = model.requests.length;
    await host.prompt(afterRestart);
    const resumed = requestsSince(restartedFloor).find((request) =>
      carriesOnce(request, afterRestart)
    );
    const done = copies.map(({ copy, words, delivery }) => ({
      copy,
      words,
      done: relay.answers(delivery).filter(({ data }) => data === "done").length,
    }));
    record(evidence, {
      step: "restart and copies",
      at: Date.now(),
      starts,
      rows: messages.map(({ words }) => shownRows(host.allRollouts(), words).map(place)),
      done,
      resumed,
    });
    assert(resumed, "The real Codex host did not request the model after restart");
    for (const { message, line } of handled) {
      const { words, delivery } = message;
      assert.equal(
        shownRows(host.allRollouts(), words).length,
        1,
        `A restart or replay duplicated the interrupted message: ${words}`
      );
      assert.equal(
        scenarios.completions(host, delivery).length,
        1,
        `The interrupted message has more than one completion: ${words}`
      );
      assert(
        carriesOnce(resumed, words, line.text),
        `The active conversation does not hold the handled message exactly once after the restart: ${words}`
      );
    }
    assert.deepEqual(
      done.filter((each) => each.done !== 1),
      [],
      "A copy of an interrupted message was not answered with done exactly once"
    );
    await host.capture("after-cut-off-restart");
  } finally {
    try {
      await endHost(host, true);
    } finally {
      model.release(first);
    }
  }
}

/** Runs both starters. The reason names the outcome of each, and one refused starter refuses the whole case. */
export async function codexCutOffTurn(scenarios: CodexScenarios, dir: string): Promise<void> {
  const problems: { starts: Sort; error: unknown }[] = [];
  for (const starts of ["card", "person"] as const) {
    try {
      await cutOff(scenarios, join(dir, `starts-${starts}`), starts);
    } catch (error) {
      problems.push({ starts, error });
    }
  }
  if (problems.length === 0) return;
  const reason = problems
    .map(({ starts, error }) => {
      const outcome = error instanceof Refusal ? "refused" : "failed";
      return `${SENDER[starts]} starter ${outcome}: ${String(error)}`;
    })
    .join(" ## ");
  const errors = problems.map(({ error }) => error);
  throw errors.some((error) => error instanceof Refusal)
    ? new Refusal(reason)
    : new AggregateError(errors, reason);
}
