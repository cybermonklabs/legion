import assert from "node:assert/strict";
import { join } from "node:path";
import { keptNotices, piEntries, piTag } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import type { Relay } from "./host-records-relay-wire";
import {
  type Json,
  jsonl,
  matching,
  present,
  record,
  rowText,
  until,
} from "./host-records-runtime";

const TOLD_AFTER_MS = 60_000;
const STAYS_MS = 20_000;
const LATE_MS = 30_000;
const RESTS_MS = 5_000;
const BEGAN = "Envoy cannot use this session's message records";
const ENDED = "Envoy can use this session's message records again";
const SILENT_FOR = /the store has not answered for (\d+) seconds/;

interface Row {
  readonly at: number;
  readonly text: string;
}

/** A running session of one host, whose records can fall silent, and whose model keeps each request. */
export interface LineSession {
  readonly relay: Relay;
  readonly id: string;
  readonly dir: string;
  readonly tag: (label: string) => string;
  /** Asks the agent for one turn, and does not wait for its end. */
  readonly prompt: (words: string) => Promise<unknown>;
  /** Asks for a turn with one tool call, whose first answer the model holds until the returned function is called. */
  readonly heldTurn: (words: string) => Promise<() => void>;
  /** The text of each request to the model, in order. */
  readonly requests: () => Promise<readonly string[]>;
  /** Each row that the conversation shows the agent, in order. */
  readonly rows: () => Promise<readonly Row[]>;
  /** The notices that the host keeps for the agent and has not shown yet. */
  readonly kept: () => Promise<string>;
  /** Lets each read of the records wait without an answer, or answers all of them again. */
  readonly silence: (isSilent: boolean) => Promise<void>;
  /** When the session asked its records to read. */
  readonly asked: () => Promise<readonly number[]>;
  /** How many turns were cut off. */
  readonly cutOff: () => Promise<number>;
  readonly capture: (label: string) => Promise<void>;
  /** Where the line is a queued card, which starts a turn in an idle session. */
  readonly isCard?: true;
  /** Where the host stores a line that comes during a turn only with the request that carries it. */
  readonly storesLate?: true;
  /** Where the agent reads a notice only at a tool call. */
  readonly readsAtToolCalls?: true;
  /** The turn in which a working agent reads the line, where the host lets it wait for the turn's end. */
  readonly workingReadsIn?: "the next turn";
}

interface Outage {
  readonly words: string;
  readonly delivery: Json;
  readonly askedAt: number;
}

const times = (text: string, words: string): number => text.split(words).length - 1;

async function requestsSince(session: LineSession, from: number): Promise<readonly string[]> {
  return (await session.requests()).slice(from);
}

/** The model answers at once, so an agent with no held turn rests once its requests stop. */
async function rests(session: LineSession): Promise<number> {
  for (let seen = -1; ; ) {
    const now = (await session.requests()).length;
    if (now === seen) return now;
    seen = now;
    await Bun.sleep(RESTS_MS);
  }
}

async function shown(session: LineSession, words: string): Promise<number> {
  return (await session.rows()).filter(({ text }) => text.includes(words)).length;
}

async function told(session: LineSession, words: string): Promise<number> {
  return (await shown(session, words)) + times(await session.kept(), words);
}

async function begins(session: LineSession, label: string): Promise<Outage> {
  const words = session.tag(label);
  const silentAt = Date.now();
  await session.silence(true);
  await session.relay.agent(session.id, words);
  const delivery = await session.relay.delivery(session.id, words);
  const askedAt = await until("the session to ask its silent records", async () =>
    (await session.asked()).find((at) => at >= silentAt)
  );
  return { words, delivery, askedAt };
}

/** When the driver first saw the line, in a row or kept for the agent. */
async function lineComes(session: LineSession, past: number): Promise<number> {
  return await until(
    "the line that the records do not answer",
    async () => ((await told(session, BEGAN)) > past ? Date.now() : undefined),
    TOLD_AFTER_MS + 90_000
  );
}

async function stillHeld(
  session: LineSession,
  { words, delivery }: Outage,
  past: { readonly began: number; readonly ended: number }
): Promise<void> {
  session.relay.assertHeld(delivery);
  assert.equal(await shown(session, words), 0, "A message showed while the records were silent");
  assert.deepEqual(
    { began: await told(session, BEGAN), ended: await told(session, ENDED) },
    { began: past.began + 1, ended: past.ended },
    "The agent was not told exactly once that its records do not answer"
  );
}

async function ends(
  session: LineSession,
  { words, delivery }: Outage,
  past: { readonly began: number; readonly ended: number },
  forAMessage: number
): Promise<"read" | "unread"> {
  const from = (await session.requests()).length;
  const line =
    session.readsAtToolCalls === true && times(await session.kept(), BEGAN) > 0 ? "unread" : "read";
  const more = line === "read" ? 1 : 0;
  await session.silence(false);
  await session.relay.done(delivery);
  await rests(session);
  const after = await requestsSince(session, from);
  record(join(session.dir, "line-stops-nothing.jsonl"), {
    at: Date.now(),
    step: "after-the-outage",
    requests: after.length,
    withTheMessage: after.filter((body) => body.includes(words)).length,
    forAMessage,
    line,
  });
  assert.equal(await shown(session, words), 1, "The message that waited did not show once");
  assert.deepEqual(
    { began: await told(session, BEGAN), ended: await told(session, ENDED) },
    { began: past.began + more, ended: past.ended + more },
    line === "read"
      ? "The agent was not told exactly once that its records answer again"
      : "A line that the agent had not read stayed, or its end was told, after the records answered again"
  );
  const most = forAMessage + (session.isCard === true ? 1 : 0);
  assert(
    after.length <= most,
    `The end of the outage brought ${after.length} requests, and the message with a card brings ${most}`
  );
  assert(after.at(-1)?.includes(words), "The agent was not asked to read the message that waited");
  return line;
}

async function toAnIdleAgent(session: LineSession, forAMessage: number): Promise<void> {
  const past = { began: await told(session, BEGAN), ended: await told(session, ENDED) };
  const from = await rests(session);
  const outage = await begins(session, "idle-waits");
  const seenAt = await lineComes(session, past.began);
  await Bun.sleep(STAYS_MS);
  const line = (await session.rows()).filter(({ text }) => text.includes(BEGAN))[past.began];
  const seconds = Number(SILENT_FOR.exec(line?.text ?? (await session.kept()))?.[1]);
  const forTheLine = (await requestsSince(session, from)).length;
  const toldAfterMs = Math.min(line?.at ?? seenAt, seenAt) - outage.askedAt;
  record(join(session.dir, "line-stops-nothing.jsonl"), {
    at: Date.now(),
    step: "idle",
    requestsForTheLine: forTheLine,
    toldAfterMs,
    toldFrom: line !== undefined && line.at <= seenAt ? "its row" : "first seen",
    silentForSeconds: seconds,
  });
  await stillHeld(session, outage, past);
  assert(Number.isFinite(seconds), "The notice does not name why its records did not answer");
  assert.equal(
    forTheLine,
    session.isCard === true ? 1 : 0,
    "The line brought another number of requests to an idle agent than it may"
  );
  assert(
    toldAfterMs > TOLD_AFTER_MS,
    `The line came ${toldAfterMs} ms after the first read that the records did not answer`
  );
  const beforeTheEnd = (await session.requests()).length;
  const more = (await ends(session, outage, past, forAMessage)) === "read" ? 1 : 0;
  const withTheMessage = await requestsSince(session, beforeTheEnd);
  if (session.readsAtToolCalls !== true)
    assert.equal(
      times(withTheMessage.at(-1) ?? "", BEGAN),
      past.began + 1,
      "The next turn of an idle agent does not hold the line once"
    );
  await session.prompt(session.tag("reads"));
  await rests(session);
  const last = (await session.requests()).at(-1) ?? "";
  assert.deepEqual(
    { began: times(last, BEGAN), ended: times(last, ENDED) },
    { began: past.began + more, ended: past.ended + more },
    more === 1
      ? "The agent does not read each line once"
      : "The agent read a line of an outage that was over before it could read the line"
  );
  await session.capture("idle-answered");
}

async function toAWorkingAgent(session: LineSession, forAMessage: number): Promise<void> {
  const past = { began: await told(session, BEGAN), ended: await told(session, ENDED) };
  let from = await rests(session);
  const letGo = await session.heldTurn(session.tag("works-without-the-line"));
  letGo();
  const forATurn = (await rests(session)) - from;
  await session.prompt(session.tag("next-without-the-line"));
  const forTheNext = (await rests(session)) - from - forATurn;

  from = (await session.requests()).length;
  const release = await session.heldTurn(session.tag("works"));
  const outage = await begins(session, "working-waits");
  const before = (await requestsSince(session, from)).length;
  assert(before < forATurn, "The turn was over before the line came, so nothing was held");
  if (session.storesLate === true)
    await Bun.sleep(Math.max(0, outage.askedAt + TOLD_AFTER_MS + LATE_MS - Date.now()));
  else await lineComes(session, past.began);
  await Bun.sleep(STAYS_MS);
  const meanwhile = (await requestsSince(session, from)).length - before;
  release();
  await rests(session);
  const turn = await requestsSince(session, from);
  await stillHeld(session, outage, past);

  const next = session.tag("next");
  await session.prompt(next);
  await until("the next turn's request", async () =>
    (await requestsSince(session, from + turn.length)).some((body) => body.includes(next))
      ? true
      : undefined
  );
  await rests(session);
  const nextTurn = await requestsSince(session, from + turn.length);
  const isReadIn = (requests: readonly string[]): boolean =>
    requests.some((body) => times(body, BEGAN) > past.began);
  const readIn = isReadIn(turn)
    ? "the running turn"
    : isReadIn(nextTurn)
      ? "the next turn"
      : "no turn";
  const cutOff = await session.cutOff();
  record(join(session.dir, "line-stops-nothing.jsonl"), {
    at: Date.now(),
    step: "working",
    requestsWhileHeld: meanwhile,
    requestsOfTheTurn: turn.length,
    withoutTheLine: forATurn,
    requestsOfTheNextTurn: nextTurn.length,
    nextWithoutTheLine: forTheNext,
    readIn,
    cutOff,
  });
  assert.equal(cutOff, 0, "The line cut a turn off");
  assert.equal(meanwhile, 0, "The line brought a request while the model still held the turn");
  assert(
    turn.length <= forATurn + (session.isCard === true ? 1 : 0),
    `The running turn made ${turn.length} requests, and ${forATurn} without the line`
  );
  assert(turn.length >= forATurn, "The running turn did not go on to its own end");
  assert.equal(
    nextTurn.length,
    forTheNext,
    "The turn after the line made another number of requests than without it"
  );
  assert.notEqual(
    readIn,
    "no turn",
    "The agent did not read the line in the running or the next turn"
  );
  assert.equal(
    readIn,
    session.workingReadsIn ?? readIn,
    "A working agent read the line in another turn than this host promises"
  );
  assert.equal(
    times(nextTurn.at(-1) ?? "", BEGAN),
    past.began + 1,
    "The next turn does not hold the line once"
  );
  await ends(session, outage, past, forAMessage);
  await session.capture("working-answered");
}

/** The line that a session's records do not answer comes to an idle agent, and then to one that works. */
export async function lineStopsNothing(session: LineSession): Promise<void> {
  const from = await rests(session);
  const plain = session.tag("without-an-outage");
  await session.relay.agent(session.id, plain);
  await session.relay.done(await session.relay.delivery(session.id, plain));
  const forAMessage = (await rests(session)) - from;
  assert(forAMessage > 0, "A message starts no turn here, so the line cannot be compared with one");
  await toAnIdleAgent(session, forAMessage);
  await toAWorkingAgent(session, forAMessage);
}

const WRONG_CALL = 'HOST-RECORDS-TOOL:envoy_subscribe:{"topics":7}';

/** Oh My Pi refuses the held turn's tool call by itself, since a call that saves a follow would wait for the records. */
export async function piLineStopsNothing(scenarios: PiScenarios, dir: string): Promise<void> {
  const { relay, door, model } = scenarios;
  const host = scenarios.pi(dir);
  await host.start();
  const toolCalls = (): Json[] =>
    jsonl(present(door.evidence)).filter(({ kind }) => kind === "tool-call");
  await lineStopsNothing({
    relay,
    id: host.id,
    dir,
    tag: piTag,
    prompt: (words) => host.prompt(words),
    workingReadsIn: "the next turn",
    async heldTurn(words) {
      const calls = toolCalls().length;
      model.hold(words);
      await host.prompt(`${words} ${WRONG_CALL}`);
      await until("the turn with a tool call to reach the model", () =>
        toolCalls().length > calls ? true : undefined
      );
      return () => model.release(words);
    },
    async requests() {
      const answered = model.requests.map(({ at, input }) => ({
        at,
        body: JSON.stringify(input.messages),
      }));
      const called = toolCalls().map(({ at }) => ({ at, body: "" }));
      return [...answered, ...called]
        .sort((left, right) => left.at - right.at)
        .map(({ body }) => body);
    },
    rows: async () =>
      matching(await host.stored("transcript"), host.id, "").map((row) => ({
        at: Date.parse(row.entry.timestamp),
        text: rowText(row),
      })),
    kept: async () => keptNotices(await host.journal()),
    silence: (isSilent) => (isSilent ? host.control("read") : host.clearControl()),
    asked: async () =>
      jsonl(await host.file("events"))
        .filter(({ operation }) => operation === "read")
        .map(({ at }) => at),
    cutOff: async () =>
      piEntries(await host.journal()).filter(
        ({ type, message }) => type === "message" && message?.stopReason === "aborted"
      ).length,
    capture: (label) => host.capture(label),
  });
}
