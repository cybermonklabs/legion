import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { type CodexHost, type CodexMode, marker } from "./host-records-codex-host";
import { unloadThreadsAfter } from "./host-records-codex-pod";
import { freeze, inspect, owned, signal } from "./host-records-codex-process";
import type { CodexScenarios } from "./host-records-codex-scenarios";
import { openDispatchGate } from "./host-records-dispatch-gate";
import { registeredProcess } from "./host-records-host";
import { type Json, Refusal, record, until } from "./host-records-runtime";

/** Codex kills the server two seconds after it asks it to stop. */
const STOPS_WITHIN_MS = 1_000;
const ENDS_WITHIN_MS = 120_000;
const QUIET_MS = 15_000;
/** The server gives a request for a message's turn up by itself after ten seconds. */
const ACCEPT_WAITS_MS = 8_000;
const UNLOAD_SECS = 1;

interface Close {
  readonly tookMs: number;
  readonly stopsAt: number | null;
  readonly stopsAfterMs: number | null;
  readonly endsAfterMs: number;
  readonly subscriptions: readonly Json[];
  readonly isRegistered: boolean;
}

/** The person closes Codex. The server ends its subscription first when it stops, so the time from there to the end of its process is what the stop takes. */
async function closes(scenarios: CodexScenarios, host: CodexHost, label: string): Promise<Close> {
  const { rig } = scenarios;
  const plugins = host.pluginProcesses();
  if (plugins.length !== 1) throw new Refusal(`Codex runs ${plugins.length} servers of the plugin before the close`);
  const { pid, started, parent } = plugins[0]!;
  const engine = inspect(parent);
  const isThere = (): boolean => inspect(pid)?.started === started;
  const connections = async (): Promise<Map<number, number>> => {
    try {
      const answer = await fetch(`${rig.natsMonitor}/connz?auth=true&limit=1024`, { signal: AbortSignal.timeout(5_000) });
      if (!answer.ok) throw new Error(`the monitor answered ${answer.status}`);
      const all = ((await answer.json()) as Json).connections as Json[];
      return new Map(all.filter((each) => each.authorized_user === `session/${host.id}`).map((each) => [each.cid as number, each.subscriptions as number]));
    } catch (error) {
      throw new Refusal(`The NATS monitor cannot be read: ${String(error)}`);
    }
  };
  const own = await connections();
  const before = [...own.values()].reduce((sum, each) => sum + each, 0);
  if (before === 0) throw new Refusal("The server has no subscription before the close");
  const seen: { at: number; count: number }[] = [];
  let isOver = false;
  let ended: number | null = null;
  let wholeAt = Date.now();
  let hasNewConnection = false;
  const watching = (async (): Promise<void> => {
    while (!isOver) {
      const askedAt = Date.now();
      const now = await connections();
      const count = [...own.keys()].reduce((sum, cid) => sum + (now.get(cid) ?? 0), 0);
      if (ended === null && count >= before) wholeAt = askedAt;
      if (ended === null && [...now.keys()].some((cid) => !own.has(cid))) hasNewConnection = true;
      if (count !== (seen.at(-1)?.count ?? before)) seen.push({ at: Date.now(), count });
      await Bun.sleep(10);
    }
  })();
  void watching.catch(() => undefined);
  await host.type("/quit");
  const typedAt = Date.now();
  for (const last = typedAt + ENDS_WITHIN_MS; ended === null && Date.now() < last; await Bun.sleep(5)) if (!isThere()) ended = Date.now();
  await Bun.sleep(200);
  isOver = true;
  await watching;
  await host.capture(label);
  const subscriptions = [{ before }, ...seen.map((each) => ({ afterMs: each.at - typedAt, count: each.count }))];
  const said = JSON.stringify({ ended: ended === null ? null : ended - typedAt, wholeAfterMs: wholeAt - typedAt, subscriptions });
  if (hasNewConnection) throw new Refusal(`The server connected to NATS anew during the close: ${said}`);
  if (ended === null) {
    const hasEngine = engine !== undefined && inspect(parent)?.started === engine.started;
    if (!hasEngine || seen.some(({ count }) => count < before)) assert.fail(`The server goes on after Codex was closed: ${said}`);
    throw new Refusal(`Codex did not ask the server to stop: ${said}`);
  }
  const endedAt = ended;
  const upToTheEnd = seen.filter(({ at }) => at <= endedAt);
  const stop = upToTheEnd[upToTheEnd.findLastIndex(({ count }) => count >= before) + 1];
  // The monitor can miss the drop of a server that ends within some milliseconds. One that Codex had to kill ends two seconds after the close or later.
  const noKillBefore = typedAt + 1_900 + (host.mode === "shared" ? UNLOAD_SECS * 1_000 : 0);
  if (stop === undefined) assert(endedAt < noKillBefore, `The server ended with its subscriptions whole, so Codex may have killed it: ${said}`);
  return {
    tookMs: endedAt - (stop?.at ?? wholeAt),
    stopsAt: stop?.at ?? null,
    stopsAfterMs: stop === undefined ? null : stop.at - typedAt,
    endsAfterMs: endedAt - typedAt,
    subscriptions,
    isRegistered: (await registeredProcess(rig.listener, host.id)) !== undefined,
  };
}

interface Under {
  readonly delivery: Json;
  /** Whether the message is still on its way when the server stops. */
  readonly isUnderWay: (stopsAt: number) => boolean;
  /** What the message has come to, in the words of the evidence. */
  readonly ends: () => Promise<Json & { readonly times: number }>;
  readonly afterTheClose: () => void;
}

/** A person's side question, whose answer the model holds back. */
async function aSideQuestion(scenarios: CodexScenarios, host: CodexHost, mode: CodexMode): Promise<Under> {
  const { model, relay } = scenarios;
  const id = randomUUID();
  const question = `HOST-RECORDS-SIDE:${id}`;
  const asked = (): number => model.requests.filter(({ latest }) => latest.includes(question) && !latest.includes("envoy:")).length;
  model.hold(question);
  const message = (await relay.person(host.id, question, "btw")).id as string;
  const delivery = await relay.delivery(host.id, question);
  await until("the side question to reach the model", () => (asked() === 1 ? true : undefined));
  const frozen: { pid: number; started: string }[] = [];
  if (mode === "shared") {
    // Codex's signal reaches the process that asks the question too. A frozen one stands for one that is slow to end.
    const plugin = host.pluginProcesses()[0];
    const asking = owned(() => true).filter(({ parent, argv }) => parent === plugin?.pid && argv.includes("app-server"));
    if (asking.length !== 1) throw new Refusal(`${asking.length} processes ask a side question`);
    await freeze(asking[0]!.pid);
    frozen.push(asking[0]!);
  }
  return {
    delivery,
    isUnderWay: () => true,
    async ends() {
      const thread = JSON.stringify(await relay.messageThread(message));
      const answers = thread.split(`HOST-RECORDS-SIDE-ANSWER-${id}`).length - 1;
      const failure = /app-server exited [^"\\]{0,60}before answering/.exec(thread)?.[0] ?? null;
      const cards = host.shown(question).map(({ text }) => text.slice(-220));
      return { asked: asked(), answers, failure, cards, times: Number(answers > 0) + Number(failure !== null) + Number(cards.length > 0) + Math.max(0, answers - 1) + Math.max(0, cards.length - 1) };
    },
    afterTheClose() {
      for (const { pid, started } of frozen) if (inspect(pid)?.started === started) signal(pid, "SIGKILL");
      model.release(question);
    },
  };
}

/** A person's message that Dispatch has not given the session its turn for, since Dispatch does not answer. */
async function aMessageWithoutItsTurn(scenarios: CodexScenarios, host: CodexHost, gate: Awaited<ReturnType<typeof openDispatchGate>>): Promise<Under> {
  const { relay } = scenarios;
  const words = marker("a-person-while-dispatch-is-silent");
  gate.become("silent");
  const asksBefore = gate.accepts.length;
  const id = (await relay.person(host.id, words)).id as string;
  const delivery = await relay.delivery(host.id, words);
  await until("the server to ask Dispatch for the message's turn", () => (gate.accepts.slice(asksBefore).includes(id) ? true : undefined));
  const askedAt = Date.now();
  return {
    delivery,
    isUnderWay: (stopsAt) => stopsAt - askedAt < ACCEPT_WAITS_MS && host.shown(words).length === 0,
    async ends() {
      const cards = host.shown(words).map(({ text }) => text.slice(-220));
      return { asks: gate.accepts.slice(asksBefore).filter((each) => each === id).length, cards, times: cards.length };
    },
    afterTheClose: () => gate.become("open"),
  };
}

type Kind = "a-side-question" | "a-message-without-its-turn";

/** Codex is closed twice: with nothing under way, and while a person's message is still on its way. */
async function closedInADelivery(scenarios: CodexScenarios, dir: string, kind: Kind, mode: CodexMode): Promise<void> {
  const gate = kind === "a-message-without-its-turn" ? await openDispatchGate(scenarios.rig, "local", dir) : undefined;
  const host = scenarios.host(dir, mode);
  if (gate !== undefined) host.reachDispatchBy(gate);
  if (mode === "shared") unloadThreadsAfter(host, UNLOAD_SECS);
  let under: Under | undefined;
  try {
    await host.start();
    const first = await scenarios.handled(host, marker("handled-before-any-close"));
    const idle = await closes(scenarios, host, "after-the-idle-close");
    await host.kill();
    await host.resume();
    const last = await scenarios.handled(host, marker("handled-just-before-the-close"));
    under = gate === undefined ? await aSideQuestion(scenarios, host, mode) : await aMessageWithoutItsTurn(scenarios, host, gate);
    const { delivery, ends, isUnderWay } = under;
    if (scenarios.completions(host, delivery).length > 0) throw new Refusal("The message had come to its end before the close");
    const busy = await closes(scenarios, host, "after-the-close-in-a-delivery");
    const wasUnderWay = isUnderWay(busy.stopsAt ?? Date.now());
    const recorded = { first: scenarios.completions(host, first.delivery).length, last: scenarios.completions(host, last.delivery).length };
    const atTheClose = await ends();
    under.afterTheClose();
    await host.kill();
    await host.resume();
    await until("the message to come to its end", async () => ((await ends()).times > 0 ? true : undefined), 120_000).catch(() => undefined);
    await Bun.sleep(QUIET_MS);
    await host.idle();
    await host.capture("after-the-next-start");
    const seen = {
      kind,
      mode,
      idle,
      busy,
      wasUnderWay,
      recorded,
      atTheClose,
      shownAfterTheStart: { first: host.shown(first.words).length, last: host.shown(last.words).length },
      message: await ends(),
    };
    record(join(dir, "closed-in-a-delivery.jsonl"), { at: Date.now(), ...seen });
    const said = JSON.stringify(seen);
    assert.deepEqual(recorded, { first: 1, last: 1 }, `A message that showed is not on its record after the close: ${said}`);
    assert.deepEqual(seen.shownAfterTheStart, { first: 1, last: 1 }, `A message that showed comes again at the next start: ${said}`);
    assert.equal(seen.message.times, 1, `The message under way does not come to one end: ${said}`);
    if (kind === "a-side-question") assert.equal(seen.message.asked, 1, `The side question is asked again: ${said}`);
    assert(idle.tookMs < STOPS_WITHIN_MS, `The server takes ${idle.tookMs} ms to stop with nothing under way: ${said}`);
    if (!wasUnderWay) throw new Refusal(`The message was not on its way when the server stopped: ${said}`);
    assert(busy.tookMs < STOPS_WITHIN_MS, `The server takes ${busy.tookMs} ms to stop while a message is under way: ${said}`);
  } finally {
    under?.afterTheClose();
    await host.kill().catch(() => undefined);
    gate?.close();
  }
}

const CLOSED: Readonly<Record<string, readonly [Kind, CodexMode]>> = {
  "closed-in-a-side-question": ["a-side-question", "no-daemon"],
  "closed-in-a-side-question-shared": ["a-side-question", "shared"],
  "closed-while-dispatch-is-silent": ["a-message-without-its-turn", "no-daemon"],
  "closed-while-dispatch-is-silent-shared": ["a-message-without-its-turn", "shared"],
};

export async function runClosed(scenarios: CodexScenarios, name: string, dir: string): Promise<void> {
  const [kind, mode] = CLOSED[name]!;
  await closedInADelivery(scenarios, dir, kind, mode);
}
