import assert from "node:assert/strict";
import { existsSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type { PiHost } from "./host-records-pi-host";
import { attempt, arrives, byTheRelay, followed, LATE_COPY_MS, LONGEST_MOVE_MS, marker, partnerOf, partnerSends, type Ran, ran, type Services, servicesOf, startNative, type Stores } from "./host-records-pi-real-native";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { claimedRole } from "./host-records-role";
import { type Json, Refusal, record, until } from "./host-records-runtime";

/** Long enough for a stored message to reach the program behind its running turn. */
const REACHES_MS = 10_000;
const TURN_BESIDE_THE_MOVE_MS = 60_000;
const ON_THE_RELAY_MS = 600_000;
/** The stand-in model holds a turn for as long as the way back takes, and Oh My Pi must not give that turn up. */
const UNHURRIED = { PI_STREAM_IDLE_TIMEOUT_MS: "0", PI_STREAM_FIRST_EVENT_TIMEOUT_MS: "0" };
const SAID_BY_THE_MODEL = "HOST-RECORDS-MODEL-ACK";

/** The program of the repository that gives a session back to the relay. */
function goesBack(services: Services, session: string, flags: readonly string[], ms: number): Promise<Ran> {
  return ran(
    [
      join(services.bin, "envoy-admin"), "session", "move", session, "--to", "legacy", "--servers", services.servers,
      ...(services.nativeServers === undefined ? [] : ["--native-servers", services.nativeServers]),
      "--sign-in-url", services.broker, "--token-file", join(services.tokens, "session-move-token"), ...flags,
    ],
    ms
  );
}

/** Asks first whether the session can go back, as the guide says, and then starts the way back. */
async function startsBack(host: PiHost, services: Services): Promise<{ readonly going: Promise<Ran & { readonly tookMs: number }> }> {
  const checked = await goesBack(services, host.id, ["--check"], 300_000);
  record(join(host.dir, "way-back-check.jsonl"), { at: Date.now(), ...checked });
  console.log(`native-way-back-check ${JSON.stringify(checked).slice(0, 2_500)}`);
  assert.equal(checked.code, 0, `The session could not go back: ${JSON.stringify(checked).slice(0, 2_500)}`);
  const from = Date.now();
  const going = goesBack(services, host.id, [], LONGEST_MOVE_MS + 20 * 60_000).then((end) => ({ ...end, tookMs: Date.now() - from }));
  going.catch(() => undefined);
  return { going };
}

async function ended(host: PiHost, going: Promise<Ran & { readonly tookMs: number }>): Promise<number> {
  const back = await going;
  record(join(host.dir, "way-back.jsonl"), { at: Date.now(), ...back });
  console.log(`native-way-back ${JSON.stringify(back).slice(0, 2_500)}`);
  assert.equal(back.code, 0, `The way back did not end well: ${JSON.stringify(back).slice(0, 2_500)}`);
  return back.tookMs;
}

/** What Dispatch itself reads from the agent for a page that shows its turns. */
async function historyOf(scenarios: PiScenarios, session: string): Promise<{ readonly status: number; readonly text: string }> {
  const response = await fetch(`${scenarios.rig.dispatch}/api/v1/agents/${session}/stream/history`, { headers: { "X-Dispatch-User": "host-records-proof" }, signal: AbortSignal.timeout(30_000) });
  return { status: response.status, text: await response.text() };
}

/** A turn as the live view shows it: it runs, it can be stopped, the model's words come, and it ends. Dispatch's own history holds the prompt. */
async function liveView(scenarios: PiScenarios, host: PiHost, path: string): Promise<void> {
  const { relay, model } = scenarios;
  const from = relay.turns.length;
  const unwatch = relay.watchTurns(host.id);
  const mine = (): readonly Json[] => relay.turns.slice(from).filter(({ session }) => session === host.id).map(({ frame }) => frame);
  try {
    const { busy } = await scenarios.busyTurn(host).catch((error: unknown) => {
      throw new Error(`The live view on ${path} shows no running turn: ${String(error).slice(0, 600)}; frames: ${JSON.stringify(mine()).slice(0, 600)}`);
    });
    model.release(busy);
    await until(`the live view on ${path} to show the end of the turn`, () => (mine().findLast(({ kind }) => kind === "turn")?.running === false ? true : undefined), 60_000);
    const history = await until(
      `Dispatch to read the turn on ${path}`,
      async () => {
        const read = await historyOf(scenarios, host.id);
        return read.status === 200 && read.text.includes(busy) ? read : undefined;
      },
      60_000
    );
    const seen = { path, kinds: [...new Set(mine().map(({ kind }) => kind))], words: mine().filter((frame) => JSON.stringify(frame).includes(SAID_BY_THE_MODEL)).length, history: { status: history.status, bytes: history.text.length } };
    record(join(host.dir, "live-view.jsonl"), { at: Date.now(), ...seen });
    console.log(`native-live-view ${JSON.stringify(seen)}`);
    assert(seen.words > 0, `The live view on ${path} does not show the model's words`);
  } finally {
    unwatch();
  }
}

/** Waits for the words in the conversation, and proves that the relay brought them. */
async function byTheRelayAlone(scenarios: PiScenarios, host: PiHost, stores: Stores, words: string, sentAt: number): Promise<void> {
  await until(`the conversation to show ${words}`, async () => ((await scenarios.rows(host, words)).length > 0 ? true : undefined), ON_THE_RELAY_MS, () => host.programLog().slice(-3_000));
  const came = { words, afterMs: Date.now() - sentAt, relayFrames: byTheRelay(scenarios, host, words), copies: await stores.copies(words).then((copies) => copies.length, () => null) };
  record(join(host.dir, "relay-arrivals.jsonl"), { at: Date.now(), ...came });
  console.log(`native-relay-arrival ${JSON.stringify(came)}`);
  assert(came.relayFrames > 0, `The relay did not carry ${words} after the way back`);
}

async function rowsOf(scenarios: PiScenarios, host: PiHost, all: readonly string[]): Promise<Record<string, number>> {
  return Object.fromEntries(await Promise.all(all.map(async (words) => [words, (await scenarios.rows(host, words)).length] as const)));
}

/**
 * A session that began on native writes to a role that an agent on the relay holds, and gets the answer. Then it goes back to the relay
 * with one message waiting. Its live view works on both paths, and each message shows once.
 */
export async function piGoesBackToTheRelay(scenarios: PiScenarios, dir: string): Promise<void> {
  const services = servicesOf(scenarios);
  const { relay, rig, model } = scenarios;
  const host = scenarios.pi(dir, { tools: ["envoy_publish"], environment: UNHURRIED });
  const stores = await startNative(scenarios, host);
  const issue = await followed(scenarios, host, stores);
  const onTheTopic = marker("topic-on-native");
  let sentAt = Date.now();
  await relay.commentIssue(issue, onTheTopic);
  await arrives(scenarios, host, stores, onTheTopic, sentAt);

  const partner = await partnerOf(scenarios, dir);
  const role = await claimedRole(partner, relay, rig.listener);
  const asks = marker("asks-the-role");
  sentAt = Date.now();
  await scenarios.tool(host, "envoy_publish", { topic: `notifications.role.${role.name}`, message: asks });
  await until("the holder of the role to get the letter", async () => ((await scenarios.rows(partner, asks)).length > 0 ? true : undefined), 120_000, () => host.programLog().slice(-3_000));
  const lettersMs = Date.now() - sentAt;
  const names = (await scenarios.rows(partner, asks)).map((row) => JSON.stringify(row).includes(host.id));
  const answers = marker("the-role-answers");
  sentAt = Date.now();
  const told = await partnerSends(scenarios, partner, host.id, answers);
  assert(!told.isError, `The holder of the role could not answer: ${told.text}`);
  await arrives(scenarios, host, stores, answers, sentAt);
  console.log(`native-letter-to-a-role ${JSON.stringify({ lettersMs, namesTheSender: names })}`);
  assert.deepEqual(names, [true], "The holder of the role does not read the letter once, with its sender");

  await liveView(scenarios, host, "native");

  const unwatch = relay.watchTurns(host.id);
  const { busy } = await scenarios.busyTurn(host).finally(unwatch);
  const waiting = marker("waits-at-the-way-back");
  await relay.agent(host.id, waiting);
  await until("the mailbox to hold the waiting message", async () => ((await stores.copies(waiting)).length > 0 ? true : undefined), 120_000);
  await Bun.sleep(REACHES_MS);
  if ((await scenarios.rows(host, waiting)).length > 0) throw new Refusal("The message does not wait behind the turn");
  const { going } = await startsBack(host, services);
  await Bun.sleep(TURN_BESIDE_THE_MOVE_MS);
  model.release(busy);
  const during = marker("sent-during-the-way-back");
  const duringAt = Date.now();
  const taken = await attempt(relay.agent(host.id, during));
  console.log(`native-sent-during-the-way-back ${JSON.stringify(taken).slice(0, 800)}`);
  const tookMs = await ended(host, going);
  await host.capture("after-the-way-back");

  const after = marker("direct-after-the-way-back");
  sentAt = Date.now();
  await relay.agent(host.id, after);
  await byTheRelayAlone(scenarios, host, stores, after, sentAt);
  const topicAfter = marker("topic-after-the-way-back");
  sentAt = Date.now();
  await relay.commentIssue(issue, topicAfter);
  await byTheRelayAlone(scenarios, host, stores, topicAfter, sentAt);
  const person = marker("person-after-the-way-back");
  sentAt = Date.now();
  await relay.person(host.id, person);
  await byTheRelayAlone(scenarios, host, stores, person, sentAt);
  if ("answer" in taken) await until("the message sent during the way back", async () => ((await scenarios.rows(host, during)).length > 0 ? true : undefined), ON_THE_RELAY_MS, () => host.programLog().slice(-3_000));
  await liveView(scenarios, host, "the relay");

  await Bun.sleep(LATE_COPY_MS);
  await host.capture("final-native");
  const all = [onTheTopic, answers, waiting, during, after, topicAfter, person];
  const rows = await rowsOf(scenarios, host, all);
  const told2 = (await scenarios.rows(host, "")).map((row) => JSON.stringify(row)).filter((row) => /may be missing|moved|other path|check (your|its) topics/i.test(row) && !row.includes("HOST-RECORDS"));
  const found = { tookMs, duringSinceMs: Date.now() - duringAt, rows, relayFrames: Object.fromEntries(all.map((words) => [words, byTheRelay(scenarios, host, words)])), toldOfTheMove: told2.map((row) => row.slice(0, 600)) };
  record(join(host.dir, "way-back-verdict.jsonl"), { at: Date.now(), ...found });
  console.log(`native-way-back-verdict ${JSON.stringify(found)}`);
  assert.deepEqual(rows, { ...Object.fromEntries(all.map((words) => [words, 1])), [during]: "answer" in taken ? 1 : rows[during]! }, "A message does not show once after the way back");
  assert((rows[during] ?? 0) <= 1, `A refused message shows ${rows[during]} times`);
}

/**
 * A person's message waits on native behind a running turn. The session goes back to the relay, and the person presses Stop while that
 * turn still runs. The message that the host had is taken back: Dispatch names it, and the agent never reads it.
 */
export async function piStopsAfterTheWayBack(scenarios: PiScenarios, dir: string): Promise<void> {
  const services = servicesOf(scenarios);
  const { relay, model, door } = scenarios;
  const host = scenarios.pi(dir, { environment: UNHURRIED });
  const stores = await startNative(scenarios, host);
  const first = marker("on-native");
  let sentAt = Date.now();
  await relay.publish(host.id, first);
  await arrives(scenarios, host, stores, first, sentAt);

  const unwatch = relay.watchTurns(host.id);
  try {
    const { busy, turnId } = await scenarios.busyTurn(host);
    const taken = marker("the-person-takes-it-back");
    const { id } = await relay.person(host.id, taken);
    await until("the mailbox to hold the person's message", async () => ((await stores.copies(taken)).length > 0 ? true : undefined), 120_000);
    await Bun.sleep(REACHES_MS);
    const atTheStart = { rows: (await scenarios.rows(host, taken)).length, asked: door.requests(taken).length, attempts: (await scenarios.told(host, id)).attempts };
    console.log(`native-waits-for-the-stop ${JSON.stringify(atTheStart)}`);
    if (atTheStart.rows + atTheStart.asked > 0) throw new Refusal("The person's message does not wait behind the turn");
    const tookMs = await ended(host, (await startsBack(host, services)).going);
    const onTheRelay = marker("direct-after-the-way-back");
    await relay.agent(host.id, onTheRelay);
    const came = await until("the relay to bring a message", () => (byTheRelay(scenarios, host, onTheRelay) > 0 ? true : undefined), ON_THE_RELAY_MS, () => host.programLog().slice(-3_000)).catch(() => false);
    const { frame } = await relay.heldTurn(host);
    if (frame.turnId !== turnId) throw new Refusal(`The turn that the message waited behind has ended: ${turnId} and ${frame.turnId}`);
    const beforeTheStop = { rows: (await scenarios.rows(host, taken)).length, asked: door.requests(taken).length };
    if (beforeTheStop.rows + beforeTheStop.asked > 0) throw new Refusal(`The message left the queue before the Stop: ${JSON.stringify(beforeTheStop)}`);
    const pressedAt = Date.now();
    const stopped = await relay.interrupt(host.id, turnId);
    model.release(busy);
    console.log(`native-stop-after-the-way-back ${JSON.stringify({ tookMs, came, answeredMs: Date.now() - pressedAt, stopped })}`);
    await Bun.sleep(LATE_COPY_MS);
    await host.capture("after-the-stop");
    await host.kill();
    await host.start(true, undefined, false);
    await (await host.promptStarted("HOST-RECORDS-START-2"))();
    const late = marker("after-one-more-start");
    sentAt = Date.now();
    await relay.agent(host.id, late);
    await byTheRelayAlone(scenarios, host, stores, late, sentAt);
    await Bun.sleep(LATE_COPY_MS);
    await host.capture("final-native");
    const told = await scenarios.told(host, id);
    const found = { stopped, came, rows: await rowsOf(scenarios, host, [first, taken, onTheRelay, late]), asked: door.requests(taken).length, told, personId: id };
    record(join(host.dir, "stop-after-the-way-back.jsonl"), { at: Date.now(), ...found });
    console.log(`native-stop-verdict ${JSON.stringify(found)}`);
    assert.equal(stopped.outcome, "stopped", JSON.stringify(stopped));
    assert.equal(came, true, "The relay brought nothing after the way back, so the Stop was not pressed on the relay");
    assert.deepEqual(stopped.withdrawn, [id], "The Stop does not name exactly the person's waiting message as taken back");
    assert.deepEqual(found.rows, { [first]: 1, [taken]: 0, [onTheRelay]: 1, [late]: 1 }, "The message that the person took back shows, or another one does not show once");
    assert.equal(found.asked, 0, "The model read the message that the person took back");
    assert(told.attempts.every(({ withdrawn }) => withdrawn === true), `Dispatch does not say that the message was taken back: ${JSON.stringify(told)}`);
  } finally {
    unwatch();
  }
}

const PRIVATE = "PRIV";
/** The broker's login of a session ends within minutes, and the next one brings the projects that the session has then. */
const NEXT_LOGIN_MS = 25 * 60_000;

async function asThePerson(scenarios: { readonly rig: { readonly dispatch: string } }, method: string, path: string, body: Json): Promise<void> {
  const response = await fetch(`${scenarios.rig.dispatch}${path}`, {
    method, headers: { "content-type": "application/json", "X-Dispatch-User": "host-records-proof" }, body: JSON.stringify(body), signal: AbortSignal.timeout(30_000),
  });
  if (!response.ok) throw new Refusal(`${method} ${path}: HTTP ${response.status}: ${(await response.text()).slice(0, 600)}`);
}

/** The operator's entry for the agents' pods loses a project: the broker starts again with the shorter list. */
async function podsKeep(services: Services, projects: string): Promise<void> {
  const has = join(services.tokens, "broker-has");
  rmSync(has, { force: true });
  writeFileSync(join(services.tokens, "broker-projects"), `${projects}\n`, { mode: 0o600 });
  await until("the broker to start with the other projects", () => (existsSync(has) && readFileSync(has, "utf8").trim() === projects ? true : undefined), 120_000);
}

/** A private project is taken from the agent while one of its messages waits behind a running turn. The message never shows, also not after a start. */
export async function piLosesAProject(scenarios: PiScenarios, dir: string): Promise<void> {
  const services = servicesOf(scenarios);
  const { relay, model, door } = scenarios;
  const issue = await relay.ensureIssue(PRIVATE, "An issue of a private project");
  await asThePerson(scenarios, "PUT", `/api/v2/projects/${PRIVATE}/access`, { visibility: "private" });
  const host = scenarios.pi(dir, { environment: UNHURRIED });
  const stores = await startNative(scenarios, host);
  const log = (): string => host.programLog().slice(-3_000);
  const isShown = (words: string, ms: number): Promise<true> => until(`the conversation to show ${words}`, async () => ((await scenarios.rows(host, words)).length > 0 ? true : undefined), ms, log);
  await host.prompt(`HOST-RECORDS-FOLLOW:notifications.dispatch.issue.${PRIVATE}.${issue}.comment.created`);
  await until("the list to name the private topic", async () => ((await stores.list())?.includes(issue) ? true : undefined), 120_000, log);
  const allowed = marker("private-while-allowed");
  await relay.commentIssue(issue, allowed);
  await isShown(allowed, 180_000).catch((error: unknown) => {
    throw new Refusal(`The agent gets no message of the private project while it has it, so its absence later proves nothing: ${String(error).slice(0, 900)}`);
  });

  const unwatch = relay.watchTurns(host.id);
  const { busy } = await scenarios.busyTurn(host).finally(unwatch);
  const waits = marker("private-and-waiting");
  await relay.commentIssue(issue, waits);
  await until("the mailbox to hold the private message", async () => ((await stores.copies(waits)).length > 0 ? true : undefined), 120_000);
  const open = marker("open-and-waiting");
  await relay.publish(host.id, open);
  await until("the mailbox to hold the other message", async () => ((await stores.copies(open)).length > 0 ? true : undefined), 120_000);
  await Bun.sleep(REACHES_MS);
  const before = { rows: await rowsOf(scenarios, host, [waits, open]), asked: door.requests(waits).length };
  if (Object.values(before.rows).some((count) => count > 0)) throw new Refusal(`A message does not wait behind the turn: ${JSON.stringify(before)}`);
  const takenAt = Date.now();
  await podsKeep(services, "NAT");
  const isTold = async (): Promise<number | undefined> => (/can no longer see project PRIV/.test(`${await host.stored("records")}${await host.stored("transcript")}`) ? Date.now() - takenAt : undefined);
  const toldMs = await until("the host to hear that the project is gone", isTold, NEXT_LOGIN_MS, log).catch(() => null);
  console.log(`native-project-taken ${JSON.stringify({ toldMs })}`);
  if (toldMs === null) throw new Refusal("The host never heard that the project is gone, while the turn still held the message back");
  model.release(busy);
  await isShown(open, 300_000);
  const late = marker("private-and-late");
  await relay.commentIssue(issue, late);
  const later = marker("open-and-later");
  await relay.publish(host.id, later);
  await isShown(later, 300_000);
  await Bun.sleep(LATE_COPY_MS);
  await host.capture("after-the-loss");
  await host.kill();
  await startNative(scenarios, host, true);
  const last = marker("open-after-one-more-start");
  await relay.publish(host.id, last);
  await isShown(last, 13 * 60_000);
  await Bun.sleep(LATE_COPY_MS);
  await host.capture("final-native");
  const told = (await scenarios.rows(host, "can no longer see project PRIV")).length;
  const found = { toldMs, told, rows: await rowsOf(scenarios, host, [allowed, waits, open, late, later, last]), asked: { waits: door.requests(waits).length, late: door.requests(late).length } };
  record(join(host.dir, "lost-project.jsonl"), { at: Date.now(), ...found });
  console.log(`native-lost-project ${JSON.stringify(found)}`);
  assert.deepEqual(found.rows, { [allowed]: 1, [waits]: 0, [open]: 1, [late]: 0, [later]: 1, [last]: 1 }, "A private message shows after the project was taken away, or another one does not show once");
  assert.deepEqual(found.asked, { waits: 0, late: 0 }, "The model read a private message after the project was taken away");
  assert.equal(told, 1, `The agent reads ${told} times that the project is gone`);
}

export interface LostProject {
  readonly issue: string;
  readonly topic: string;
  /** Takes the project from the agents' pods, and waits until the host tells of it in `said`. Null where it never does. */
  readonly isTaken: (said: () => Promise<string>, log: () => string) => Promise<number | null>;
}

/** A private project with one issue, and the operator's change that takes it from the agents' pods. */
export async function losesProject(scenarios: Pick<PiScenarios, "rig" | "relay">, services: Services): Promise<LostProject> {
  const issue = await scenarios.relay.ensureIssue(PRIVATE, "An issue of a private project");
  await asThePerson(scenarios, "PUT", `/api/v2/projects/${PRIVATE}/access`, { visibility: "private" });
  return {
    issue,
    topic: `notifications.dispatch.issue.${PRIVATE}.${issue}.comment.created`,
    isTaken: async (said, log) => {
      const takenAt = Date.now();
      await podsKeep(services, "NAT");
      return until("the host to hear that the project is gone", async () => (/can no longer see project PRIV/.test(await said()) ? Date.now() - takenAt : undefined), NEXT_LOGIN_MS, log).catch(() => null);
    },
  };
}
