import { strict as assert } from "node:assert";
import { randomUUID } from "node:crypto";
import { readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type { Rig } from "./host-records-host";
import type { PiHost } from "./host-records-pi-host";
import { asJsonl, piEntries, piRows } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { claimedRole } from "./host-records-role";
import { confirmedPlace, newestOf } from "./host-records-real-native-pace";
import type { StreamsOfTheRig } from "./host-records-relay-wire";
import { type Json, jsonl, matching, Refusal, record, text, until } from "./host-records-runtime";

/**
 * A real Oh My Pi on Envoy's native path, at the real services of scripts/e2e/native-services.sh. The sessions reach project NAT alone,
 * since the broker of that script gives their account no other project.
 */
const PROJECT = "NAT";
/** How long a repeated message gets to show. */
const QUIET_MS = 10_000;
/** The listener gives a direct message for a session on native back to the stream for 60 s, and then ends it. */
export const LATE_COPY_MS = 90_000;
/** How long the turn that holds the waiting message goes on after the move began. */
const TURN_BESIDE_THE_MOVE_MS = 60_000;
/** The move waits up to 12 minutes for the old logins to end, and then for the listener to delete its consumer. */
export const LONGEST_MOVE_MS = 25 * 60_000;

export interface Services {
  readonly servers: string;
  readonly broker: string;
  readonly tokens: string;
  readonly seedFile: string;
  /** The second set of servers, where the run has one. No role service runs then, since it takes one set. */
  readonly nativeServers?: string;
  readonly bin: string;
}

export function servicesOf(scenarios: { readonly rig: Rig }): Services {
  const file = scenarios.rig.realServices;
  if (!file || process.env.HOST_RECORDS_NATIVE_SERVERS !== "real")
    throw new Refusal("This case needs HOST_RECORDS_REAL_SERVICES=yes and HOST_RECORDS_NATIVE_SERVERS=real");
  return JSON.parse(readFileSync(file, "utf8")) as Services;
}

export interface Ran {
  readonly code: number;
  readonly out: string;
  readonly err: string;
}

/** Runs a program, and ends it after `ms`: its code is then not 0. */
export async function ran(argv: readonly string[], ms = 120_000): Promise<Ran> {
  const program = Bun.spawn([...argv], { stdout: "pipe", stderr: "pipe", env: { PATH: process.env.PATH, HOME: "/nonexistent" }, timeout: ms, killSignal: "SIGKILL" });
  const [out, err, code] = await Promise.all([new Response(program.stdout).text(), new Response(program.stderr).text(), program.exited]);
  return { code: code ?? -1, out, err };
}

export async function rolesTo(services: Services, side: "listener" | "service"): Promise<void> {
  const gave = await ran([join(services.bin, "nativestores"), "-servers", services.servers, "-seed-file", services.seedFile, `roles-to-${side}`]);
  if (gave.code !== 0) throw new Refusal(`The roles did not go to the ${side}: ${gave.err}`);
}

export const marker = (name: string): string => `HOST-RECORDS-${name}-${randomUUID()}`;

interface Entry {
  readonly seq: number;
  readonly at: number;
  readonly subject: string;
  readonly headers: Readonly<Record<string, string>>;
}

/** What the servers hold for a session on the native path. */
export class Stores {
  private constructor(
    private readonly manager: StreamsOfTheRig,
    private readonly session: string
  ) {}
  static async of(scenarios: Pick<PiScenarios, "relay">, host: Pick<PiHost, "id">): Promise<Stores> {
    return new Stores(await scenarios.relay.manager(), host.id);
  }
  /** The newest list of topics that the log holds from the session. */
  async list(): Promise<string | undefined> {
    const stored = await this.manager.streams
      .getMessage("ENVOY_NOTIFICATIONS", { last_by_subj: `notifications.envoy.list.${this.session}` })
      .catch(() => null);
    return stored ? new TextDecoder().decode(stored.data) : undefined;
  }
  /** The newest list, with its place and its time. */
  async newest(): ReturnType<typeof newestOf> {
    return newestOf(this.manager, "ENVOY_NOTIFICATIONS", `notifications.envoy.list.${this.session}`);
  }
  async confirmed(): ReturnType<typeof confirmedPlace> {
    return confirmedPlace(this.manager, this.session);
  }
  /** Every list that the log holds from the session, with its place, its time and its text. */
  async lists(): Promise<readonly Json[]> {
    const found: Json[] = [];
    for (const { seq, at } of await this.entries("ENVOY_NOTIFICATIONS", "", `notifications.envoy.list.${this.session}`)) {
      const stored = await this.manager.streams.getMessage("ENVOY_NOTIFICATIONS", { seq }).catch(() => null);
      const text = stored ? new TextDecoder().decode(stored.data) : "";
      found.push({ seq, at: new Date(at).toISOString(), isHandover: text.includes("handover"), text: text.slice(0, 500) });
    }
    return found;
  }
  async copies(words: string): Promise<readonly Entry[]> {
    return this.entries("ENVOY_MAILBOXES", words, `notifications.envoy.mailbox.session.${this.session}.`);
  }
  /** Every entry of a stream that holds the words, with its headers. */
  async entries(stream: string, words: string, prefix = ""): Promise<readonly Entry[]> {
    const { state } = await this.manager.streams.info(stream);
    const found: Entry[] = [];
    for (let seq = state.first_seq; seq <= state.last_seq && seq > 0; seq += 1) {
      const stored = await this.manager.streams.getMessage(stream, { seq }).catch((error: unknown) => {
        if (/no message found|10037/i.test(String(error))) return null;
        throw error;
      });
      if (!stored?.subject.startsWith(prefix) || !new TextDecoder().decode(stored.data).includes(words)) continue;
      const headers = stored.header;
      found.push({ seq, at: stored.time.getTime(), subject: stored.subject, headers: Object.fromEntries((headers?.keys() ?? []).map((key) => [key, headers.get(key)])) });
    }
    return found;
  }
}

/** Starts a host whose session the broker puts on native. The listener never hears of it, so its first turn says that it runs. */
export async function startNative(scenarios: PiScenarios, host: PiHost, resume = false): Promise<Stores> {
  await host.start(resume, undefined, false);
  await (await host.promptStarted(`HOST-RECORDS-START-${resume ? 2 : 1}`))();
  return Stores.of(scenarios, host);
}

async function registryAnswer(scenarios: PiScenarios, host: PiHost): Promise<number> {
  const response = await fetch(`${scenarios.rig.listener}/v1/registry/${host.id}`, { signal: AbortSignal.timeout(10_000) });
  return response.status;
}

export async function followed(scenarios: PiScenarios, host: PiHost, stores: Stores): Promise<string> {
  const issue = await scenarios.relay.ensureIssue(PROJECT, "A topic of a session on native");
  const topic = `notifications.dispatch.issue.${PROJECT}.${issue}.comment.created`;
  await host.prompt(`HOST-RECORDS-FOLLOW:${topic}`);
  await until(`the list to name ${topic}`, async () => ((await stores.list())?.includes(issue) ? true : undefined), 120_000, () => host.programLog().slice(-3_000));
  return issue;
}

export function byTheRelay(scenarios: PiScenarios, host: PiHost, words: string): number {
  return scenarios.relay.deliveries.filter((row) => row.session === host.id && String(row.data).includes(words)).length;
}

type Attempt = { readonly answer: Json } | { readonly error: string };

/** A send whose refusal the case records and does not fail on. */
export const attempt = (sending: Promise<Json>): Promise<Attempt> =>
  sending.then(
    (answer) => ({ answer }),
    (error: unknown) => ({ error: String(error).slice(0, 1_500) })
  );

interface Arrived {
  readonly words: string;
  readonly copies: number;
  readonly logged: number;
  readonly relayFrames: number;
  readonly afterMs: number;
}

/** A session's program can change to the new path after the move has ended, so its first message there gets ten minutes. */
async function shownLate(scenarios: PiScenarios, host: PiHost, words: string): Promise<void> {
  await until(`the conversation to show ${words}`, async () => ((await scenarios.rows(host, words)).length > 0 ? true : undefined), 600_000, () => host.programLog().slice(-3_000));
  await scenarios.shown(host, words);
}

/** Waits for the words in the conversation, and proves that they came by the mailbox and not by the relay. */
export async function arrives(scenarios: PiScenarios, host: PiHost, stores: Stores, words: string, sentAt: number): Promise<Arrived> {
  await shownLate(scenarios, host, words);
  const afterMs = Date.now() - sentAt;
  const copies = await stores.copies(words);
  const logged = await stores.entries("ENVOY_NOTIFICATIONS", words);
  const arrived = { words, copies: copies.length, logged: logged.length, relayFrames: byTheRelay(scenarios, host, words), afterMs };
  record(join(host.dir, "native-arrivals.jsonl"), { at: Date.now(), ...arrived, entries: { copies, logged } });
  console.log(`native-arrival ${JSON.stringify(arrived)}`);
  if (copies.length !== 1 || logged.length !== 1) console.log(`native-entries ${JSON.stringify({ words, copies, logged })}`);
  assert(copies.length <= logged.length, `The mailbox holds ${copies.length} copies of ${words}, and the log ${logged.length}`);
  assert.equal(arrived.relayFrames, 0, `The relay carried ${words} to a session on native`);
  return arrived;
}

export async function onceMore(scenarios: PiScenarios, host: PiHost, words: readonly string[]): Promise<void> {
  await Bun.sleep(QUIET_MS);
  for (const each of words) await scenarios.shown(host, each);
}

/** A partner on the relay, whose agent writes with envoy_send. */
export async function partnerOf(scenarios: PiScenarios, dir: string): Promise<PiHost> {
  const partner = scenarios.pi(join(dir, "partner"), { environment: onRelay(), tools: ["envoy_send"] });
  await partner.start();
  return partner;
}

/** A host that names no native server asks the broker for the relay alone. */
const onRelay = (): Record<string, string> => ({ ENVOY_NATIVE_NATS_URL: undefined }) as unknown as Record<string, string>;

/** What the partner's agent reads after its envoy_send. */
export async function partnerSends(scenarios: PiScenarios, partner: PiHost, session: string, words: string): Promise<{ readonly text: string; readonly isError: boolean }> {
  const before = jsonl(await partner.journal()).length;
  await scenarios.tool(partner, "envoy_send", { session_id: session, message: words });
  const answer = await until(
    "the answer of envoy_send",
    async () =>
      jsonl(await partner.journal())
        .slice(before)
        .find((entry) => entry.type === "message" && entry.message?.role === "toolResult" && entry.message.toolName === "envoy_send"),
    120_000
  );
  const text = JSON.stringify(answer.message.content).slice(0, 1_500);
  record(join(partner.dir, "sends.jsonl"), { at: Date.now(), session, words, text });
  console.log(`native-send ${JSON.stringify({ words, text })}`);
  return { text, isError: answer.message.isError === true };
}

/** Dispatch at `envoy` stores a person's message itself, under a subject of its own. The listener's route uses the session's inbox. */
function sentTheWayOf(words: string, subjects: readonly string[]): void {
  const way = process.env.HOST_RECORDS_SESSION_DELIVERY === "envoy" ? "notifications.dispatch.agent." : "notifications.agent.";
  assert(subjects.length > 0 && subjects.every((subject) => subject.startsWith(way)), `The log holds ${words} under ${subjects.join(", ") || "no subject"}, not under ${way}`);
}

/** A person's message from Dispatch, with the time at which the log stored it. */
async function personSends(scenarios: PiScenarios, host: PiHost, stores: Stores, words: string): Promise<void> {
  const sentAt = Date.now();
  const person = await scenarios.relay.person(host.id, words);
  const answeredMs = Date.now() - sentAt;
  assert(/^[0-9a-f-]{36}$/.test(person.id));
  const intents: Json[] = [];
  let isHere = false;
  const watching = (async () => {
    for (let last = ""; !isHere; await Bun.sleep(200)) {
      const now = await host.dispatchSql(
        `select row_to_json(t) from (select state,attempt_count,last_error,connected_only,created_at,first_tried_at,next_attempt_at,settled_at from public.delivery_intents where post_id='${person.id}') t`
      );
      if (JSON.stringify(now) !== last) intents.push({ atMs: Date.now() - sentAt, now });
      last = JSON.stringify(now);
    }
  })().catch((error: unknown) => {
    intents.push({ atMs: Date.now() - sentAt, unread: String(error).slice(0, 400) });
  });
  await arrives(scenarios, host, stores, words, sentAt).finally(() => {
    isHere = true;
  });
  await watching;
  const logged = await stores.entries("ENVOY_NOTIFICATIONS", words);
  const loggedMs = logged.map(({ at }) => at - sentAt);
  const subjects = logged.map(({ subject }) => subject);
  sentTheWayOf(words, subjects);
  const told = { words, answeredMs, loggedMs, subjects, intents, attempts: (await scenarios.told(host, person.id)).attempts };
  record(join(host.dir, "person-send.jsonl"), { at: Date.now(), ...told });
  console.log(`native-person ${JSON.stringify(told).slice(0, 4_000)}`);
}

/** A session that begins on native: a topic message and a person's direct message, each handled once. */
export async function piBeginsOnNative(scenarios: PiScenarios, dir: string): Promise<void> {
  servicesOf(scenarios);
  const host = scenarios.pi(dir);
  const stores = await startNative(scenarios, host);
  const issue = await followed(scenarios, host, stores);
  const topicWords = marker("native-topic");
  let sentAt = Date.now();
  await scenarios.relay.commentIssue(issue, topicWords);
  await arrives(scenarios, host, stores, topicWords, sentAt);
  await host.capture("topic-arrived");
  const registry = await registryAnswer(scenarios, host);
  record(join(host.dir, "listener-registry.jsonl"), { at: Date.now(), registry });
  console.log(`native-registry ${JSON.stringify({ registry })}`);

  const directWords = marker("native-direct");
  sentAt = Date.now();
  await scenarios.relay.publish(host.id, directWords);
  await arrives(scenarios, host, stores, directWords, sentAt);

  const personWords = [marker("native-person"), marker("native-person-again")] as const;
  await personSends(scenarios, host, stores, personWords[0]);
  await personSends(scenarios, host, stores, personWords[1]);

  const partner = await partnerOf(scenarios, dir);
  const agentWords = marker("native-agent");
  sentAt = Date.now();
  const told = await partnerSends(scenarios, partner, host.id, agentWords);
  if (!told.isError) await arrives(scenarios, host, stores, agentWords, sentAt);
  const agentRows = (await scenarios.rows(host, agentWords)).length;
  record(join(host.dir, "agent-send.jsonl"), { at: Date.now(), told, agentRows });
  console.log(`native-agent ${JSON.stringify({ told, agentRows })}`);

  const all = [topicWords, directWords, ...personWords, agentWords];
  await onceMore(scenarios, host, all);
  await Bun.sleep(LATE_COPY_MS);
  await host.capture("final-native");
  const late = await Promise.all(
    all.map(async (words) => ({
      words,
      rows: (await scenarios.rows(host, words)).length,
      relayFrames: byTheRelay(scenarios, host, words),
      logged: await stores.entries("ENVOY_NOTIFICATIONS", words),
      copies: await stores.copies(words),
    }))
  );
  record(join(host.dir, "after-the-long-wait.jsonl"), { at: Date.now(), late });
  for (const each of late) console.log(`native-late ${JSON.stringify({ ...each, logged: each.logged.map(({ seq, subject }) => `${seq} ${subject}`), copies: each.copies.length })}`);
  for (const { words, rows, relayFrames } of late) {
    assert.equal(rows, 1, `The conversation shows ${words} ${rows} times after the long wait`);
    assert.equal(relayFrames, 0, `The relay carried ${words} to a session on native`);
  }
}

/** A running session that moves from the relay to native with one message waiting, and with one role held where a role service runs. */
export async function piMovesToNative(scenarios: PiScenarios, dir: string): Promise<void> {
  const services = servicesOf(scenarios);
  const { relay, rig } = scenarios;
  const hasRoles = services.nativeServers === undefined;
  if (hasRoles) await rolesTo(services, "listener");
  const host = scenarios.pi(dir, { environment: onRelay() });
  await host.start();
  const role = hasRoles ? await claimedRole(host, relay, rig.listener) : undefined;
  console.log(`native-role-held ${JSON.stringify({ isHeld: role !== undefined })}`);
  const live = marker("before-the-move");
  await relay.agent(host.id, live);
  await scenarios.shown(host, live);
  assert(byTheRelay(scenarios, host, live) > 0, "The relay did not carry the message before the move");
  const personBefore = marker("person-before-the-move");
  await relay.offers(host.id, "steer");
  let personAt = Date.now();
  await relay.person(host.id, personBefore);
  await scenarios.shown(host, personBefore);
  const shownMs = Date.now() - personAt;
  const beforeStored = (await (await Stores.of(scenarios, host)).entries("ENVOY_NOTIFICATIONS", personBefore)).map(({ subject }) => subject);
  const cameBefore = { shownMs, relayFrames: byTheRelay(scenarios, host, personBefore), subjects: beforeStored };
  record(join(host.dir, "person-before-the-move.jsonl"), { at: Date.now(), ...cameBefore });
  console.log(`native-person-before-the-move ${JSON.stringify(cameBefore)}`);
  assert(cameBefore.relayFrames > 0, "The relay did not carry the person's message before the move");
  sentTheWayOf(personBefore, beforeStored);

  await scenarios.restart(host, async () => {
    host.environment = {};
  });
  await role?.heldBy(host.id);
  const partner = await partnerOf(scenarios, dir);
  const unwatch = relay.watchTurns(host.id);
  const { busy } = await scenarios.busyTurn(host).finally(unwatch);
  const waiting = marker("waits-at-the-move");
  const floor = relay.deliveries.length;
  await relay.agent(host.id, waiting);
  await relay.delivery(host.id, waiting, floor);
  await host.capture("before-the-move");

  if (hasRoles) await rolesTo(services, "service");
  await Bun.sleep(QUIET_MS);
  const moveOf = (...flags: readonly string[]): readonly string[] => [
    join(services.bin, "envoy-admin"), "session", "move", host.id, "--to", "native", "--servers", services.servers,
    "--sign-in-url", services.broker, "--token-file", join(services.tokens, "session-move-token"), ...(hasRoles ? ["--served-roles", "all"] : []), ...flags,
  ];
  /** The move refuses to start while the listener changes the session's consumer, and says to run it again. */
  const begun = async (flags: readonly string[], ms: number): Promise<Ran> => {
    for (let tries = 1; ; tries += 1) {
      const end = await ran(moveOf(...flags), ms);
      if (tries === 6 || end.code === 0 || !`${end.out}${end.err}`.includes("is changing its consumer at this moment")) return end;
      await Bun.sleep(5_000);
    }
  };
  const checked = await begun(["--check"], 300_000);
  record(join(host.dir, "move-check.jsonl"), { at: Date.now(), ...checked });
  console.log(`native-move-check ${JSON.stringify(checked).slice(0, 2_500)}`);
  assert.equal(checked.code, 0, `The move could not start: ${JSON.stringify(checked).slice(0, 2_500)}`);
  const movedFrom = Date.now();
  const moving = begun([], LONGEST_MOVE_MS).then((end) => ({ ...end, endedMs: Date.now() - movedFrom }));
  await Bun.sleep(TURN_BESIDE_THE_MOVE_MS);
  scenarios.model.release(busy);
  await scenarios.shown(host, waiting);
  const during = marker("sent-in-the-move");
  const taken = await attempt(relay.agent(host.id, during));
  const roleTaken: Attempt = role === undefined ? { error: "no role is held" } : await attempt(role.send("in-the-move").then((words) => ({ words })));
  record(join(host.dir, "sent-in-the-move.jsonl"), { at: Date.now(), sinceMs: Date.now() - movedFrom, during, taken, roleTaken });
  console.log(`native-in-the-move ${JSON.stringify({ taken, roleTaken }).slice(0, 1_500)}`);
  const personDuring = marker("person-in-the-move");
  let isWatched = true;
  const showing = (async (): Promise<number | null> => {
    while (isWatched && host.active) {
      if ((await scenarios.rows(host, personDuring)).length > 0) return Date.now() - movedFrom;
      await Bun.sleep(1_000);
    }
    return null;
  })().catch((error: unknown) => {
    console.log(`native-person-not-watched ${String(error).slice(0, 400)}`);
    return null;
  });
  const offered = await attempt(relay.offers(host.id, "steer").then(() => ({})));
  personAt = Date.now();
  const personTaken = await attempt(relay.person(host.id, personDuring));
  const person = { sentMs: personAt - movedFrom, answeredMs: Date.now() - personAt, offered, taken: personTaken };
  record(join(host.dir, "person-in-the-move.jsonl"), { at: Date.now(), ...person });
  console.log(`native-person-in-the-move ${JSON.stringify(person).slice(0, 1_500)}`);
  const moved = await moving;
  const intentOf = (id: unknown): Promise<Json[]> =>
    host.dispatchSql(
      `select row_to_json(t) from (select state,attempt_count,last_error,created_at,first_tried_at,next_attempt_at,settled_at from public.delivery_intents where post_id='${id}') t`
    );
  const intentAtTheEnd = "answer" in personTaken ? await intentOf(personTaken.answer.id) : [];
  console.log(`native-person-at-the-end-of-the-move ${JSON.stringify({ sentMs: person.sentMs, endedMs: moved.endedMs, intentAtTheEnd })}`);
  const move = { tookMs: Date.now() - movedFrom, ...moved };
  record(join(host.dir, "move.jsonl"), { at: Date.now(), ...move });
  console.log(`native-move ${JSON.stringify(move).slice(0, 2_500)}`);
  await host.capture("after-the-move");
  assert.equal(move.code, 0, `The move did not end well: ${JSON.stringify(move).slice(0, 2_500)}`);

  const stores = await Stores.of(scenarios, host);
  if ("answer" in taken) {
    await shownLate(scenarios, host, during);
    const came = { afterTheMoveMs: Date.now() - movedFrom - move.tookMs, relayFrames: byTheRelay(scenarios, host, during), copies: (await stores.copies(during)).length };
    record(join(host.dir, "came-after-the-move.jsonl"), { at: Date.now(), ...came });
    console.log(`native-came-after-the-move ${JSON.stringify(came)}`);
  }
  if ("answer" in personTaken) {
    await shownLate(scenarios, host, personDuring);
    const stored = await stores.entries("ENVOY_NOTIFICATIONS", personDuring);
    const came = {
      sentMs: person.sentMs,
      endedMs: moved.endedMs,
      shownMs: await showing,
      stored: stored.map(({ seq, at, subject }) => ({ seq, subject, storedMs: at - movedFrom })),
      relayFrames: byTheRelay(scenarios, host, personDuring),
      copies: (await stores.copies(personDuring)).length,
      intent: await intentOf(personTaken.answer.id),
    };
    record(join(host.dir, "person-came-after-the-move.jsonl"), { at: Date.now(), ...came });
    console.log(`native-person-came-after-the-move ${JSON.stringify(came)}`);
    sentTheWayOf(personDuring, came.stored.map(({ subject }) => subject));
  }
  const afterwards = marker("sent-after-the-move");
  let sentAt = Date.now();
  const sent = await partnerSends(scenarios, partner, host.id, afterwards);
  assert(!sent.isError, `A send from the relay to the moved session was refused: ${sent.text}`);
  await arrives(scenarios, host, stores, afterwards, sentAt);
  const personAfter = marker("person-after-the-move");
  await personSends(scenarios, host, stores, personAfter);

  let toRole: string | undefined;
  if (role !== undefined) {
    sentAt = Date.now();
    toRole = await role.send("after-the-move");
    await shownLate(scenarios, host, toRole);
    const roleCame = { afterMs: Date.now() - sentAt, relayFrames: byTheRelay(scenarios, host, toRole) };
    record(join(host.dir, "role-after-the-move.jsonl"), { at: Date.now(), ...roleCame });
    console.log(`native-role ${JSON.stringify(roleCame)}`);
    assert.equal(roleCame.relayFrames, 0, "The relay carried a role's message to a session on native");
  }
  await Bun.sleep(LATE_COPY_MS);
  await onceMore(scenarios, host, [live, personBefore, waiting, ...("answer" in taken ? [during] : []), afterwards, personAfter, ...(toRole === undefined ? [] : [toRole])]);
  isWatched = false;
  const personRows = (await scenarios.rows(host, personDuring)).length;
  console.log(`native-person-in-the-move-shown ${JSON.stringify({ personRows, taken: "answer" in personTaken, wasInTheMove: person.sentMs + person.answeredMs < moved.endedMs })}`);
  assert(personRows <= 1 && (personRows === 1 || !("answer" in personTaken)), `A person's message sent during the move shows ${personRows} times`);
  assert(
    "answer" in personTaken || /\/messages: HTTP |Dispatch did not send/.test(personTaken.error),
    `Nobody knows if Dispatch took the person's message during the move: ${JSON.stringify(personTaken)}`
  );
  if (person.sentMs + person.answeredMs >= moved.endedMs) throw new Refusal("The move had ended before Dispatch answered the person's message");
  const roleRows = "answer" in roleTaken ? (await scenarios.rows(host, roleTaken.answer.words)).length : null;
  record(join(host.dir, "role-in-the-move.jsonl"), { at: Date.now(), roleRows });
  console.log(`native-role-in-the-move ${JSON.stringify({ roleRows })}`);
  if (roleRows !== null) assert.equal(roleRows, 1, `A message sent to the role during the move shows ${roleRows} times`);
  await host.capture("final-native");
}

/** Registers another session of the same pod at the broker, as the session watch does when a program opens a new conversation. */
export async function registersForThePodOf(services: string, host: Pick<PiHost, "dir" | "id">, session: string, dueAt = 0): Promise<number> {
  const signedIn = await ran(
    [process.execPath, join(import.meta.dir, "host-records-real-sign-in.ts"), services, session, join(host.dir, "machine-token-after-the-clear"), host.id, String(dueAt)],
    Math.max(0, dueAt - Date.now()) + 120_000
  );
  if (signedIn.code !== 0) throw new Refusal(`The new conversation is not registered at the broker: ${signedIn.err.slice(0, 800)}`);
  return Number(JSON.parse(signedIn.out).registeredAt);
}

/** Registers a session of no host at the broker, and sends each body to the listener with the session's own token. */
export async function registersAStranger(scenarios: { readonly rig: Rig }, host: Pick<PiHost, "dir">, session: string, bodies: readonly Json[]): Promise<readonly { readonly status: number; readonly text: string }[]> {
  const services = scenarios.rig.realServices!;
  const token = join(host.dir, `machine-token-of-${session}`);
  const signedIn = await ran([process.execPath, join(import.meta.dir, "host-records-real-sign-in.ts"), services, session, token]);
  if (signedIn.code !== 0) throw new Refusal(`The other session is not registered at the broker: ${signedIn.err.slice(0, 800)}`);
  const file = join(host.dir, "bodies-of-a-stranger.json");
  writeFileSync(file, JSON.stringify(bodies), { mode: 0o600 });
  const sent = await ran([process.execPath, join(import.meta.dir, "host-records-signed-caller.ts"), servicesOf(scenarios).broker, session, token, `${scenarios.rig.listener}/v1/messages/send`, file]);
  rmSync(token, { force: true });
  if (sent.code !== 0) throw new Refusal(`The other session could not ask the listener: ${sent.err.slice(0, 1_200)}`);
  return JSON.parse(sent.out) as readonly { readonly status: number; readonly text: string }[];
}

const NAMED_IN_THE_LOG = /no registration for this pod's session ([0-9a-f-]{36}) yet/g;

interface Cleared {
  readonly session: string;
  readonly clearedAt: number;
  /** When the broker had the new session. */
  readonly registered: Promise<number>;
  /** Ends once the program has answered the person, with how long that took. */
  readonly answered: Promise<number>;
}

/**
 * The person starts a new conversation, and the pod's watch registers it `afterMs` later, or at once. The program signs the new session in
 * before it answers the person, so the new session's id comes from the line that it writes when the broker refuses it.
 */
export async function clearsAndRegisters(scenarios: PiScenarios, host: PiHost, known: readonly string[], afterMs: number): Promise<Cleared> {
  const clearedAt = Date.now();
  const answered = host.omp({ type: "new_session" }).then((data) => {
    assert.notEqual(data.cancelled, true, "The program did not open a new conversation");
    return Date.now() - clearedAt;
  });
  answered.catch((error: unknown) => console.error(`native-clear: the program did not answer the /clear: ${String(error).slice(0, 600)}`));
  const session = await until(
    "the program to name its new session",
    async () => [...(await host.file("stderr")).matchAll(NAMED_IN_THE_LOG)].map(([, id]) => id!).find((id) => !known.includes(id)),
    60_000,
    () => host.programLog().slice(-3_000)
  );
  const registered = registersForThePodOf(scenarios.rig.realServices!, host, session, clearedAt + afterMs);
  registered.catch(() => undefined);
  return { session, clearedAt, registered, answered };
}

/**
 * The person starts a new conversation in a session on native. An agent on the relay writes to the new conversation and to the one before it.
 * The first message shows once in the new conversation and nowhere else, and the second shows once.
 */
export async function piClearsOnNative(scenarios: PiScenarios, dir: string): Promise<void> {
  servicesOf(scenarios);
  const host = scenarios.pi(dir);
  const stores = await startNative(scenarios, host);
  const hasItsList = (what: string, of: Stores): Promise<true> =>
    until(`${what} to have its list on native`, async () => ((await of.list()) !== undefined ? true : undefined), 180_000, () => host.programLog().slice(-3_000));
  await hasItsList("the first conversation", stores);
  const early = marker("before-the-clear");
  const sentAt = Date.now();
  await scenarios.relay.publish(host.id, early);
  await arrives(scenarios, host, stores, early, sentAt);
  const partner = await partnerOf(scenarios, dir);

  await Bun.sleep(Number(process.env.HOST_RECORDS_SERVICES_AGE_MS ?? "0"));
  const clearedAt = Date.now();
  assert.notEqual((await host.omp({ type: "new_session" })).cancelled, true);
  const session = (await host.state()).session as string;
  assert.notEqual(session, host.id, "The program did not open a new conversation");
  await registersForThePodOf(scenarios.rig.realServices!, host, session);
  await (await host.promptStarted("HOST-RECORDS-START-2"))();
  const fresh = await Stores.of(scenarios, { id: session });
  const rowsIn = async (of: string, words: string): Promise<number> => matching(asJsonl(piRows(await host.journal(of), of)), of, words).length;
  await hasItsList("the new conversation", fresh);
  await until("the new conversation to have a journal", async () => ((await host.journal(session).catch(() => "")).includes("HOST-RECORDS-START-2") ? true : undefined), 120_000);
  console.log(`native-clear ${JSON.stringify({ before: host.id, session, listedAfterMs: Date.now() - clearedAt })}`);

  const ends: Json[] = [];
  for (const [name, to] of [["to-the-new-conversation", session], ["to-the-one-before", host.id], ["to-the-one-before-again", host.id]] as const) {
    const words = marker(name);
    const listsBefore = await stores.lists();
    const at = Date.now();
    const told = await partnerSends(scenarios, partner, to, words);
    let shownAfterMs: number | null = null;
    for (const end = at + 600_000; !told.isError && shownAfterMs === null && Date.now() < end; await Bun.sleep(250))
      if ((await rowsIn(session, words)) + (await rowsIn(host.id, words)) > 0) shownAfterMs = Date.now() - at;
    writeFileSync(join(host.dir, "new-conversation-journal.jsonl"), await host.journal(session), { mode: 0o600 });
    console.log(`native-old-lists ${JSON.stringify({ name, sentAt: new Date(at).toISOString(), shownAfterMs, before: listsBefore, atTheShowing: (await stores.lists()).filter(({ seq }) => !listsBefore.some((one) => one.seq === seq)) })}`);
    ends.push({ name, words, told, shownAfterMs, copies: (await fresh.entries("ENVOY_MAILBOXES", words)).map(({ seq, subject }) => `${seq} ${subject.split(".").slice(0, 5).join(".")}`) });
  }
  await Bun.sleep(LATE_COPY_MS);
  await host.capture("final-native");
  writeFileSync(join(host.dir, "new-conversation-journal.jsonl"), await host.journal(session), { mode: 0o600 });
  for (const each of ends) {
    Object.assign(each, {
      inTheNew: await rowsIn(session, each.words),
      inTheOneBefore: await rowsIn(host.id, each.words),
      relayFrames: scenarios.relay.deliveries.filter((row) => [session, host.id].includes(row.session) && String(row.data).includes(each.words)).length,
      logged: (await fresh.entries("ENVOY_NOTIFICATIONS", each.words)).map(({ seq, subject }) => `${seq} ${subject}`),
    });
    record(join(host.dir, "after-the-clear.jsonl"), { at: Date.now(), ...each });
    console.log(`native-after-the-clear ${JSON.stringify(each)}`);
  }
  for (const each of ends) {
    const said = JSON.stringify(each);
    assert(each.shownAfterMs !== null, `The message ${each.name} never showed: ${said}`);
    assert(each.relayFrames === 0 && each.copies.length > 0, `The message ${each.name} did not come by the mailbox alone: ${said}`);
  }
  const [toTheNew, toTheOld, again] = ends as [Json, Json, Json];
  const earlyRows = { inTheNew: await rowsIn(session, early), inTheOneBefore: await rowsIn(host.id, early) };
  assert.deepEqual(earlyRows, { inTheNew: 0, inTheOneBefore: 1 }, `The message from before the /clear shows again: ${JSON.stringify(earlyRows)}`);
  assert(toTheNew.inTheNew === 1 && toTheNew.inTheOneBefore === 0, `The message to the new conversation does not show there once: ${JSON.stringify(toTheNew)}`);
  assert(toTheOld.inTheNew + toTheOld.inTheOneBefore === 1, `The message to the conversation before the /clear does not show once: ${JSON.stringify(toTheOld)}`);
  assert(again.inTheNew === 1 && again.inTheOneBefore === 0, `The second message to the conversation before the /clear does not show once in the new one: ${JSON.stringify(again)}`);
}

const CLEARS = 6;
/** After those, the person clears this often just after a message to the conversation was sent. Envoy may then make the new one wait. */
const CLEARS_WITH_MAIL = 3;
const FIRST_MAIL_MS = 5_000;
/** A message that the log holds later than this after the handover says nothing of the program's own time. */
const SENT_LATE_MS = 1_000;

/**
 * The person starts a new conversation six times in one session on native, each time in a free session with no unread mail. Each time a
 * message goes to the new conversation as soon as the log holds the handover. It shows there once, soon after the handover, and nowhere else.
 * Three more times a message to the old conversation is under way at that moment. It shows once in one of the conversations.
 */
export async function piClearsAgainOnNative(scenarios: PiScenarios, dir: string): Promise<void> {
  servicesOf(scenarios);
  const host = scenarios.pi(dir);
  let before = await startNative(scenarios, host);
  const sessions = [host.id];
  await until("the first conversation to have its list on native", async () => ((await before.list()) !== undefined ? true : undefined), 180_000, () => host.programLog().slice(-3_000));
  await Bun.sleep(Number(process.env.HOST_RECORDS_SERVICES_AGE_MS ?? "0"));
  const times: Json[] = [];
  const rowsIn = async (of: string, words: string): Promise<number> => matching(asJsonl(piRows(await host.journal(of), of)), of, words).length;
  const rowsInAll = async (words: string): Promise<number> => (await Promise.all(sessions.map((each) => rowsIn(each, words)))).reduce((sum, rows) => sum + rows, 0);
  for (let number = 1; number <= CLEARS + CLEARS_WITH_MAIL; number += 1) {
    const old = sessions.at(-1)!;
    const listed = (await before.newest())?.seq ?? 0;
    const left = number > CLEARS ? marker(`under-way-at-clear-${number}`) : undefined;
    const leftSeq = left === undefined ? undefined : (await scenarios.relay.publish(old, left)).ack.seq;
    const { session, clearedAt, registered, answered: cleared } = await clearsAndRegisters(scenarios, host, sessions, 0);
    sessions.push(session);
    const registeredAt = await registered;
    const answered = cleared.then(async (ms) => {
      await (await host.promptStarted(`HOST-RECORDS-START-AGAIN-${number}`))();
      return ms;
    });
    answered.catch((error: unknown) => console.error(`native-clear-again: the first prompt of ${session} failed: ${String(error).slice(0, 600)}`));
    await until(
      `the log to hold the handover of ${old}`,
      async () => {
        const list = await before.newest().catch(() => undefined);
        return list !== undefined && list.seq > listed && list.text.includes("handover") ? list : undefined;
      },
      180_000,
      () => host.programLog().slice(-3_000)
    );
    const words = marker(`first-after-clear-${number}`);
    const { ack } = await scenarios.relay.publish(session, words);
    const placeOfTheOld = leftSeq === undefined ? undefined : await before.confirmed().then((place) => place?.seq ?? "none", (error: unknown) => `not read: ${String(error).slice(0, 200)}`);
    const [shownAt, leftShownAt] = await Promise.all([
      until(
        `the new conversation to show ${words}`,
        async () => ((await rowsIn(session, words).catch(() => 0)) > 0 ? Date.now() : undefined),
        180_000,
        () => host.programLog().slice(-3_000)
      ),
      left === undefined
        ? undefined
        : until(
            `a conversation to show ${left}`,
            async () => ((await rowsInAll(left).catch(() => 0)) > 0 ? Date.now() : undefined),
            180_000,
            () => host.programLog().slice(-3_000)
          ),
    ]);
    const answeredAfterMs = await answered;
    assert.equal((await host.state()).session, session, "The program is in another conversation than the one that it named");
    const firstHandover = (await before.lists()).find(({ seq, isHandover }) => seq > listed && isHandover === true);
    assert(firstHandover !== undefined, `The log holds no handover of ${old} any more`);
    const handover = { seq: firstHandover.seq as number, at: Date.parse(String(firstHandover.at)) };
    const fresh = await Stores.of(scenarios, { id: session });
    const [logged] = await fresh.entries("ENVOY_NOTIFICATIONS", words);
    assert(logged !== undefined && logged.seq === ack.seq && logged.seq > handover.seq, `The message does not stand behind the handover: ${JSON.stringify({ handover, logged })}`);
    const [ownList] = await fresh.lists();
    const listedAt = Date.parse(String(ownList?.at));
    const timed = {
      number,
      old,
      session,
      words,
      handoverAfterMs: handover.at - clearedAt,
      storedSinceHandoverMs: logged.at - handover.at,
      shownSinceHandoverMs: shownAt - handover.at,
      shownSinceStoredMs: shownAt - logged.at,
      shownSinceOwnListMs: shownAt - listedAt,
      storedSinceOwnListMs: logged.at - listedAt,
      left,
      leftSeq,
      placeOfTheOld,
      leftSinceHandoverMs: leftShownAt === undefined ? undefined : leftShownAt - handover.at,
      registeredAfterMs: registeredAt - clearedAt,
      answeredAfterMs,
      mailboxCopies: (await fresh.copies(words)).length,
    };
    times.push(timed);
    record(join(host.dir, "clears-again.jsonl"), { at: Date.now(), ...timed });
    console.log(`native-clear-again ${JSON.stringify(timed)}`);
    await until(
      `the session to confirm ${words} and be free`,
      async () => {
        const toCome = left !== undefined && (await rowsIn(session, left)) > 0 ? [words, left] : [words];
        if (toCome.some((each) => scenarios.door.requests(each).length === 0)) return undefined;
        const { streaming, settled, queued } = await host.state();
        const isFree = streaming === false && settled === true && queued === 0;
        return isFree && ((await fresh.confirmed().catch(() => undefined))?.seq ?? 0) >= logged.seq ? true : undefined;
      },
      120_000,
      () => host.programLog().slice(-3_000)
    );
    before = fresh;
  }
  await Bun.sleep(LATE_COPY_MS);
  await host.capture("final-native");
  for (const [place, session] of sessions.entries()) writeFileSync(join(host.dir, `conversation-${place}.jsonl`), await host.journal(session), { mode: 0o600 });
  const counts = await Promise.all(times.map(async ({ session, words }) => ({ inItsOwn: await rowsIn(session, words), elsewhere: (await Promise.all(sessions.filter((each) => each !== session).map((each) => rowsIn(each, words)))).reduce((sum, rows) => sum + rows, 0) })));
  const under = await Promise.all(times.filter(({ left }) => left !== undefined).map(async ({ left, leftSeq, placeOfTheOld, shownSinceHandoverMs, leftSinceHandoverMs }) => ({ rows: await rowsInAll(left), leftSeq, placeOfTheOld, shownSinceHandoverMs, leftSinceHandoverMs })));
  console.log(`native-clears-with-mail ${JSON.stringify(under)}`);
  const shown = times.slice(0, CLEARS).map(({ shownSinceHandoverMs }) => shownSinceHandoverMs as number);
  console.log(`native-clears-again ${JSON.stringify({ counts, shownSinceHandoverMs: shown, storedSinceHandoverMs: times.map(({ storedSinceHandoverMs }) => storedSinceHandoverMs), shownSinceOwnListMs: times.map(({ shownSinceOwnListMs }) => shownSinceOwnListMs) })}`);
  assert(counts.every(({ inItsOwn, elsewhere }) => inItsOwn === 1 && elsewhere === 0), `A first message does not show once in its own conversation alone: ${JSON.stringify(counts)}`);
  const sent = times.flatMap(({ words, left }) => (left === undefined ? [words] : [words, left]) as string[]);
  if (scenarios.relay.failure) throw scenarios.relay.failure;
  const relayFrames = scenarios.relay.deliveries.filter((row) => sessions.includes(row.session) && sent.some((each) => String(row.data).includes(each))).length;
  assert(relayFrames === 0 && times.every(({ mailboxCopies }) => mailboxCopies > 0), `The messages did not come by the mailbox alone: ${JSON.stringify({ relayFrames, copies: times.map(({ mailboxCopies }) => mailboxCopies) })}`);
  assert(under.every(({ rows }) => rows === 1), `A message under way at a /clear does not show once: ${JSON.stringify(under)}`);
  const late = times.slice(0, CLEARS).filter(({ shownSinceStoredMs }) => shownSinceStoredMs > FIRST_MAIL_MS).length;
  assert.equal(late, 0, `${late} of ${CLEARS} first messages showed more than ${FIRST_MAIL_MS} ms after they were sent`);
  if (times.slice(0, CLEARS).some(({ storedSinceHandoverMs }) => storedSinceHandoverMs > SENT_LATE_MS)) throw new Refusal(`The driver sent a message later than ${SENT_LATE_MS} ms after the handover`);
  const slow = shown.filter((ms) => ms > FIRST_MAIL_MS).length;
  assert.equal(slow, 0, `${slow} of ${CLEARS} first messages showed more than ${FIRST_MAIL_MS} ms after the handover`);
}

/**
 * The session's records take no row, and a person sends a message. Dispatch says that one message waits, and says so no more once the message has come.
 * A message of another agent, which the same silence holds up, is not counted.
 */
export const piTellsHowManyWait = async (scenarios: PiScenarios, dir: string): Promise<void> => {
  servicesOf(scenarios);
  const { relay, door, rig } = scenarios;
  const host = scenarios.pi(dir);
  const log = (): string => host.programLog().slice(-3_000);
  const stores = await startNative(scenarios, host);
  const handled = marker("handled-before-the-silence");
  const sentAt = Date.now();
  await relay.publish(host.id, handled);
  await arrives(scenarios, host, stores, handled, sentAt);
  const from = Date.now();
  const seen: Json[] = [];
  const held = async (): Promise<number> => {
    const response = await fetch(`${rig.dispatch}/api/v2/agents/states?id=${host.id}`, { headers: { "X-Dispatch-User": "host-records-proof" }, signal: AbortSignal.timeout(10_000) });
    const body = (await response.json()) as Json;
    if (!response.ok) throw new Error(`GET /api/v2/agents/states: HTTP ${response.status}: ${JSON.stringify(body).slice(0, 400)}`);
    const item = (body.items as Json[]).find(({ session_id }) => session_id === host.id);
    if (item === undefined) throw new Error("Dispatch does not list the session");
    const row = { afterMs: Date.now() - from, held: item.held_messages ?? null };
    if (JSON.stringify(seen.at(-1)?.held) !== JSON.stringify(row.held)) seen.push(row);
    return Number(item.held_messages?.count ?? 0);
  };
  const reaches = (count: number, ms: number): Promise<number | null> => until(`Dispatch to say that ${count} messages wait`, async () => ((await held().catch(() => undefined)) === count ? Date.now() - from : undefined), ms, log).catch(() => null);
  const before = await until("Dispatch to list the session", () => held().catch(() => undefined), 120_000, log);
  const ofAPerson = marker("of-a-person-in-the-silence");
  const ofAnAgent = marker("of-an-agent-in-the-silence");
  let waitsAfterMs: number | null;
  let silentForMs: number;
  let shownInTheSilence: boolean;
  const silentFrom = Date.now();
  await host.control("append", "hold");
  try {
    await relay.person(host.id, ofAPerson);
    await relay.agent(host.id, ofAnAgent);
    waitsAfterMs = await reaches(1, 90_000);
    await Bun.sleep(QUIET_MS);
    await held();
    shownInTheSilence = door.requests(ofAPerson).length > 0;
    silentForMs = Date.now() - silentFrom;
  } finally {
    await host.clearControl();
  }
  const endedAt = Date.now();
  const readAfterMs = await until("the agent to read both messages", () => ([ofAPerson, ofAnAgent].every((words) => door.requests(words).length > 0) ? Date.now() - endedAt : undefined), 180_000, log).catch(() => null);
  const goneAt = await reaches(0, 120_000);
  await Bun.sleep(QUIET_MS);
  const last = await held();
  const journal = await host.journal();
  const cards = Object.fromEntries([ofAPerson, ofAnAgent].map((words) => [words, matching(asJsonl(piRows(journal, host.id)), host.id, words).length]));
  const found = { before, waitsAfterMs, silentForMs, shownInTheSilence, readAfterMs, goneAt, last, seen, cards };
  record(join(host.dir, "how-many-wait.jsonl"), { at: Date.now(), ...found });
  console.log(`native-how-many-wait ${JSON.stringify(found)}`);
  await host.capture("final-native");
  if (shownInTheSilence) throw new Refusal("The agent read the message although its records took no row, so nothing waited");
  assert.equal(before, 0, "Dispatch says that a message waits before the silence");
  assert(waitsAfterMs !== null, "Dispatch never says that one message waits");
  assert(seen.every(({ held: each }) => Number((each as Json | null)?.count ?? 0) <= 1), "Dispatch counts the other agent's message too");
  assert(readAfterMs !== null, "The agent does not read both messages once the records answer again");
  assert(goneAt !== null && last === 0, "Dispatch still says that a message waits after it has come");
  assert(Object.values(cards).every((count) => count === 1), `A message does not show once: ${JSON.stringify(cards)}`);
};

/** Longer than the 5 seconds that Oh My Pi waits at a `/clear` for the old session's mail to end. */
/** Oh My Pi gives a handler of the switch 30 s. */
const LONGER_THAN_THE_HANDLER_MS = 35_000;
const RECORDS_SILENT_MS = 12_000;

/**
 * The session's saved records answer no read for 12 seconds, or until Oh My Pi gives its plugin up after 30 seconds, and in that time the person starts a new conversation. One message waits unread
 * behind a running turn. The program lives, the waiting message shows once, and the new conversation gets its own message once.
 */
export const piClearsWhileItsRecordsAreSilent = (isLong: boolean) => async (scenarios: PiScenarios, dir: string): Promise<void> => {
  servicesOf(scenarios);
  const { relay, model, door } = scenarios;
  const host = scenarios.pi(dir);
  const log = (): string => host.programLog().slice(-3_000);
  const before = await startNative(scenarios, host);
  await until("the first conversation to have its list on native", async () => ((await before.list()) !== undefined ? true : undefined), 180_000, log);
  await Bun.sleep(Number(process.env.HOST_RECORDS_SERVICES_AGE_MS ?? "0"));
  const handled = marker("handled-before-the-clear");
  let sentAt = Date.now();
  await relay.publish(host.id, handled);
  await arrives(scenarios, host, before, handled, sentAt);
  const { pid } = await host.state();
  const unwatch = relay.watchTurns(host.id);
  const { busy } = await scenarios.busyTurn(host).finally(unwatch);
  const unread = marker("unread-at-the-clear");
  let cleared: Cleared;
  let silent: Json;
  try {
    await relay.publish(host.id, unread);
    await until("the mailbox to hold the unread message", async () => ((await before.copies(unread)).length > 0 ? true : undefined), 120_000);
    await Bun.sleep(QUIET_MS);
    if (door.requests(unread).length > 0) throw new Refusal("The agent read the message before the /clear");
    const events = async (): Promise<readonly Json[]> => jsonLines(await host.file("events"));
    const from = (await events()).length;
    await host.control("read", "hold");
    const silentFrom = Date.now();
    const clearing = clearsAndRegisters(scenarios, host, [host.id], 0);
    clearing.catch(() => undefined);
    await Bun.sleep(RECORDS_SILENT_MS);
    // A question to the program waits until the plugin's handler has ended or has run out of its time, so a short silence asks the system alone.
    const isThere = (): boolean => {
      try {
        return process.kill(pid, 0);
      } catch {
        return false;
      }
    };
    if (isLong) await Bun.sleep(LONGER_THAN_THE_HANDLER_MS - RECORDS_SILENT_MS);
    const lives = { answer: { pid: isThere() ? pid : null } };
    const asked = (await events()).slice(from).filter(({ operation }) => operation === "read");
    silent = { ms: Date.now() - silentFrom, readsAsked: asked.map(({ at, binding }) => ({ afterMs: at - silentFrom, session: binding?.sessionId ?? null })), lives: lives.answer.pid === pid };
    record(join(host.dir, "silent.jsonl"), { at: Date.now(), ...silent });
    console.log(`native-clear-silent ${JSON.stringify(silent)}`);
    assert.equal(silent.lives, true, `The program ended at a /clear while its records did not answer: ${log()}`);
    if (asked.length === 0) throw new Refusal("No read of the records was asked for while they were silent, so the /clear shows nothing about that");
    await host.clearControl();
    cleared = await clearing;
  } finally {
    await host.clearControl().catch(() => undefined);
    model.release(busy);
  }
  const { session, clearedAt, registered, answered } = cleared;
  const registeredAt = await registered;
  const answeredAfterMs = await answered;
  const all = [handled, unread];
  // One row can hold several cards, and its details repeat a card's words.
  const rowsIn = async (of: string, words: string): Promise<number> => matching(asJsonl(piRows(await host.journal(of), of)), of, words).flatMap((row) => JSON.stringify(row.content ?? row.message?.content ?? row).split("envoy:\\n")).filter((card) => card.includes(words)).length;
  const own = marker("first-after-the-clear");
  sentAt = Date.now();
  await relay.publish(session, own);
  all.push(own);
  const shownMs = await until("the new conversation to show its own message", async () => ((await rowsIn(session, own).catch(() => 0)) > 0 ? Date.now() - sentAt : undefined), 180_000, log);
  await until("a conversation to show the unread message", async () => ((await rowsIn(session, unread)) + (await rowsIn(host.id, unread)) > 0 ? true : undefined), 180_000, log).catch(() => null);
  await (await host.promptStarted("HOST-RECORDS-START-AFTER-THE-SILENCE"))();
  const again = await clearsAndRegisters(scenarios, host, [host.id, session], 0);
  await again.registered;
  const answeredAgainAfterMs = await again.answered;
  const last = marker("first-after-one-more-clear");
  await relay.publish(again.session, last);
  all.push(last);
  await until("the next conversation to show its own message", async () => ((await rowsIn(again.session, last).catch(() => 0)) > 0 ? true : undefined), 180_000, log);
  await Bun.sleep(LATE_COPY_MS);
  await host.capture("final-native");
  const sessions = [host.id, session, again.session];
  for (const [place, each] of sessions.entries()) writeFileSync(join(host.dir, `conversation-${place}.jsonl`), await host.journal(each), { mode: 0o600 });
  const counts = Object.fromEntries(await Promise.all(all.map(async (words) => [words, await Promise.all(sessions.map((each) => rowsIn(each, words)))] as const)));
  const told = piRows(await host.journal(session), session).map((row) => JSON.stringify(row)).filter((row) => /may be missing|or earlier|were not kept|not be read/.test(row)).map((row) => row.slice(0, 700));
  const found = { silent, registeredAfterMs: registeredAt - clearedAt, answeredAfterMs, shownMs, answeredAgainAfterMs, counts, readByTheModel: door.requests(unread).length, samePid: (await host.state()).pid === pid, told };
  record(join(host.dir, "silent-verdict.jsonl"), { at: Date.now(), ...found });
  console.log(`native-clear-while-silent ${JSON.stringify(found)}`);
  if (relay.failure) throw relay.failure;
  assert.equal(found.samePid, true, "The program is another one than before the /clear");
  assert.deepEqual(counts[handled], [1, 0, 0], "The handled message does not show once, in its own conversation");
  assert.equal((counts[unread] ?? []).reduce((sum, rows) => sum + rows, 0), 1, "The message that was unread at the /clear does not show once");
  assert(found.readByTheModel > 0, "No agent read the message that was unread at the /clear");
  assert.deepEqual(counts[own], [0, 1, 0], "The new conversation's message does not show once there");
  assert.deepEqual(counts[last], [0, 0, 1], "The next conversation's message does not show once there");
};

const REGISTERED_AFTER_MS = [0, 5_000, 120_000];
const FIRST_MAIL_MAX_MS = 240_000;
const SENT_EVERY_MS = 500;

const jsonLines = (raw: string): Json[] =>
  raw
    .slice(0, raw.lastIndexOf("\n") + 1)
    .split("\n")
    .filter((line) => line.startsWith("{"))
    .map((line) => JSON.parse(line) as Json);

/** What the agent or the person reads in a conversation that is none of `words`, and the program's words to the person between two marks. */
async function toldMeanwhile(host: PiHost, session: string, words: string, marks: Readonly<Record<string, number>>): Promise<Json> {
  const shown = piEntries(await host.journal(session))
    .filter(({ type }) => type === "custom_message" || type === "message")
    .map(({ type, customType, display, timestamp, content, message }) => ({
      at: timestamp,
      kind: customType ?? message?.role ?? type,
      display,
      text: text(content ?? message?.content ?? ""),
    }))
    .filter(({ text: said }) => !said.includes(words))
    .map((row) => ({ ...row, text: row.text.slice(0, 600) }));
  const passed = (row: number): string =>
    Object.entries(marks)
      .filter(([, count]) => count <= row)
      .sort(([, left], [, right]) => left - right)
      .at(-1)?.[0] ?? "before";
  const asked = jsonLines(await host.file("output"))
    .map((row, index) => ({ row, after: passed(index) }))
    .filter(({ row, after }) => after !== "before" && row.type === "extension_ui_request" && row.method !== "setWidget")
    .map(({ row, after }) => ({ after, method: row.method, text: String(row.message ?? row.statusText ?? row.title ?? "").slice(0, 600) }));
  return { shown, asked };
}

/** One host's three new conversations, each registered later than the one before it. */
async function clearsRegisteredLate(scenarios: PiScenarios, host: PiHost, path: "relay" | "native"): Promise<readonly Json[]> {
  const sessions = [host.id];
  const found: Json[] = [];
  const rowsIn = async (of: string, words: string): Promise<number> => matching(asJsonl(piRows(await host.journal(of), of)), of, words).length;
  const outputRows = async (): Promise<number> => jsonLines(await host.file("output")).length;
  for (const afterMs of REGISTERED_AFTER_MS) {
    const mark = `HOST-RECORDS-late-${path}-${afterMs}-${randomUUID()}`;
    const marks: Record<string, number> = { clear: await outputRows() };
    const errorsFrom = (await host.file("stderr")).length;
    const { session, clearedAt, registered, answered } = await clearsAndRegisters(scenarios, host, sessions, afterMs);
    sessions.push(session);
    const prompted = answered.then(async (ms) => {
      marks.answer = await outputRows();
      await (await host.promptStarted(`HOST-RECORDS-START-LATE-${afterMs}`))();
      return ms;
    });
    prompted.catch(() => undefined);
    const registeredAt = await registered;
    marks.registration = await outputRows();
    const sent: { readonly words: string; readonly at: number; readonly error?: string }[] = [];
    let firstShownAt: number | undefined;
    for (const end = registeredAt + FIRST_MAIL_MAX_MS; firstShownAt === undefined && Date.now() < end; await Bun.sleep(50)) {
      if (Date.now() - (sent.at(-1)?.at ?? 0) >= SENT_EVERY_MS) {
        const words = `${mark}-${String(sent.length + 1).padStart(3, "0")}`;
        const at = Date.now();
        const error = await scenarios.relay.publish(session, words).then(
          () => undefined,
          (reason: unknown) => String(reason).slice(0, 300)
        );
        sent.push({ words, at, ...(error === undefined ? {} : { error }) });
      }
      if ((await rowsIn(session, mark).catch(() => 0)) > 0) firstShownAt = Date.now();
    }
    marks["first message"] = await outputRows();
    const copiesOf = async (words: string): Promise<number> => (await (await Stores.of(scenarios, { id: session })).copies(words)).length;
    const framesOf = (words: string): number => scenarios.relay.deliveries.filter((row) => row.session === session && String(row.data).includes(words)).length;
    const sentAlready = sent.slice();
    const shownAlready = await Promise.all(sentAlready.map(async ({ words }) => (await rowsIn(session, words).catch(() => 0)) > 0));
    const first = sentAlready.find((_each, index) => shownAlready[index])?.words;
    const firstCame = first === undefined ? null : { relayFrames: framesOf(first), mailboxCopies: await until(`the copies of ${first} to be read`, () => copiesOf(first).then((count): number | undefined => count, () => undefined), 60_000) };
    const times = {
      path,
      afterMs,
      registeredAfterMs: registeredAt - clearedAt,
      firstShownSinceRegisteredMs: firstShownAt === undefined ? null : firstShownAt - registeredAt,
      firstShownSinceClearedMs: firstShownAt === undefined ? null : firstShownAt - clearedAt,
      firstCame,
    };
    console.log(`clear-registered-late-first ${JSON.stringify(times)}`);
    const answeredAfterMs = await prompted;
    await Bun.sleep(LATE_COPY_MS);
    const line = {
      ...times,
      answeredAfterMs,
      sent: sent.length,
      notSent: sent.filter(({ error }) => error !== undefined).length,
      relayFrames: framesOf(mark),
    };
    console.log(`clear-registered-late ${JSON.stringify(line)}`);
    const told = await toldMeanwhile(host, session, mark, marks);
    record(join(host.dir, "registered-late.jsonl"), { at: Date.now(), ...line, clearedAt, registeredAt, firstShownAt, session, sent, told, errors: (await host.file("stderr")).slice(errorsFrom).slice(0, 8_000) });
    console.log(`clear-registered-late-told ${JSON.stringify({ path, afterMs, told }).slice(0, 3_000)}`);
    writeFileSync(join(host.dir, `conversation-${sessions.length - 1}.jsonl`), await host.journal(session), { mode: 0o600 });
    found.push({ ...line, session, sent });
  }
  await host.capture("final-native");
  const counted = await Promise.all(
    found.map(async ({ sent, ...line }) => {
      const counts = await Promise.all(
        (sent as { readonly words: string; readonly error?: string }[])
          .map(async ({ words, error }) => ({ number: words.slice(-3), isSent: error === undefined, rows: (await Promise.all(sessions.map((each) => rowsIn(each, words)))).reduce((sum, rows) => sum + rows, 0) }))
      );
      const judged = { ...line, notShown: counts.filter(({ rows, isSent }) => isSent && rows === 0).map(({ number }) => number), shownTwice: counts.filter(({ rows }) => rows > 1).map(({ number }) => number) };
      console.log(`clear-registered-late-counts ${JSON.stringify(judged)}`);
      return judged;
    })
  );
  if (scenarios.relay.failure) throw scenarios.relay.failure;
  return counted;
}

/**
 * How long a person waits for a new conversation, and the conversation for its first message, where the pod's watch registers it at once, 5 s
 * or 120 s later. The same on the relay and on native. Nothing is judged but that each host shows a message in the end, and none twice.
 */
export async function piClearsRegisteredLate(scenarios: PiScenarios, dir: string): Promise<void> {
  servicesOf(scenarios);
  const native = scenarios.pi(join(dir, "native"));
  const relay = scenarios.pi(join(dir, "relay"), { environment: onRelay() });
  const stores = await startNative(scenarios, native);
  await relay.start();
  await until("the first conversation to have its list on native", async () => ((await stores.list()) !== undefined ? true : undefined), 180_000, () => native.programLog().slice(-3_000));
  await Bun.sleep(Number(process.env.HOST_RECORDS_SERVICES_AGE_MS ?? "0"));
  const ended = await Promise.allSettled([clearsRegisteredLate(scenarios, relay, "relay"), clearsRegisteredLate(scenarios, native, "native")]);
  const failed = ended.flatMap((each) => (each.status === "rejected" ? [each.reason] : []));
  for (const reason of failed) console.error(`clear-registered-late failed: ${String(reason).slice(0, 2_000)}`);
  if (failed.length > 0) throw failed[0];
  const lines = ended.flatMap((each) => (each.status === "fulfilled" ? each.value : []));
  for (const line of lines) {
    assert(line.firstShownSinceRegisteredMs !== null, `No message came into the new conversation: ${JSON.stringify(line)}`);
    assert.equal(line.shownTwice.length, 0, `A message shows twice: ${JSON.stringify(line)}`);
    assert(line.path === "relay" ? line.firstCame.relayFrames > 0 && line.firstCame.mailboxCopies === 0 : line.relayFrames === 0 && line.firstCame.mailboxCopies > 0, `The conversation is not on the path that it names: ${JSON.stringify(line)}`);
  }
}

/**
 * Lets the message's saves go one at a time, and stops after the one that says that the session handled it: the record stands then, and
 * Envoy has no answer yet. `append` is held before a save and `after-append` after it, so no save can pass between two holds.
 */
async function heldAtTheCompletion(scenarios: PiScenarios, host: PiHost, eventId: string, from: number): Promise<Json> {
  const reached = async (operation: string, count: number): Promise<Json> =>
    until(
      `save ${count} of the message at ${operation}`,
      async () =>
        jsonl(await host.file("events"))
          .slice(from)
          .filter((event) => event.operation === operation && event.identity?.eventId === eventId)[count - 1],
      120_000
    );
  for (let save = 1; save <= 6; save += 1) {
    await reached("append", save);
    await host.control("after-append", "hold", eventId);
    const { recordIds } = await reached("after-append", save);
    const completion = (await scenarios.records(host, "completion")).find(({ id }) => recordIds?.includes(id));
    if (completion !== undefined) return completion;
    await host.control("append", "hold", eventId);
  }
  throw new Error("Six saves of the message, and none says that the session handled it");
}

/** A kill after the agent handled a message and before Envoy has the answer, and the restart. */
export async function piKilledOnNative(scenarios: PiScenarios, dir: string): Promise<void> {
  servicesOf(scenarios);
  const host = scenarios.pi(dir);
  const stores = await startNative(scenarios, host);
  const issue = await followed(scenarios, host, stores);
  const handled = marker("handled-then-killed");
  const eventId = randomUUID();
  const from = (await scenarios.eventCount(host));
  await host.control("append", "hold", eventId);
  let sentAt = Date.now();
  await scenarios.relay.publish(host.id, handled, { event_id: eventId });
  const completion = await heldAtTheCompletion(scenarios, host, eventId, from);
  await arrives(scenarios, host, stores, handled, sentAt);
  await host.capture("before-the-kill");
  const restarted = await scenarios.eventCount(host);
  await host.kill();
  rmSync(join(host.root, "proof", "control.json"), { force: true });
  record(join(host.dir, "killed.jsonl"), { at: Date.now(), completion });
  console.log(`native-killed ${JSON.stringify({ completion: completion.id })}`);

  await startNative(scenarios, host, true);
  const next = marker("after-the-restart");
  sentAt = Date.now();
  await scenarios.relay.publish(host.id, next);
  await arrives(scenarios, host, stores, next, sentAt);
  const onTheTopic = marker("topic-after-the-restart");
  sentAt = Date.now();
  await scenarios.relay.commentIssue(issue, onTheTopic);
  await arrives(scenarios, host, stores, onTheTopic, sentAt);
  await onceMore(scenarios, host, [handled, next, onTheTopic]);
  const again = jsonl(await host.file("events"))
    .slice(restarted)
    .filter((event) => event.identity?.eventId === eventId)
    .map(({ operation }) => operation);
  record(join(host.dir, "given-again.jsonl"), { at: Date.now(), again });
  console.log(`native-given-again ${JSON.stringify({ again })}`);
  await host.capture("final-native");
}
