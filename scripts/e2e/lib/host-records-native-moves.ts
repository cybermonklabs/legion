import { strict as assert } from "node:assert";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { A_LOSS, ANY_LOSS, arrives, asks, inTheMailbox, lossesIn, MAIL_MS, type NativeSession, relayFrames, rowsWith, shows, storesOf, told } from "./host-records-native-checks";
import { attempt, LATE_COPY_MS, LONGEST_MOVE_MS, marker, type Ran, ran, rolesTo, type Services, servicesOf } from "./host-records-pi-real-native";
import { dispatchView, losesProject } from "./host-records-pi-way-back";
import { claimedRole, type Role } from "./host-records-role";
import { type Json, Refusal, record, until } from "./host-records-runtime";

/** Long enough for a stored message to reach the program behind its running turn. */
const REACHES_MS = 10_000;
const TURN_BESIDE_THE_MOVE_MS = 60_000;
const WRITES_EVERY_MS = 10_000;
const WRITES_AT_MOST_MS = 40 * 60_000;
/** After a move the session's program can take minutes to its next login on the other path. */
export const AFTER_A_MOVE_MS = 15 * 60_000;
const SAID_BY_THE_MODEL = "HOST-RECORDS-MODEL-ACK";

function note(session: NativeSession, name: string, found: Json): void {
  record(join(session.dir, "moves.jsonl"), { at: Date.now(), name, ...found });
  console.log(`${name} ${JSON.stringify(found).slice(0, 2_500)}`);
}

/**
 * Envoy's read service trusts the log's name for a move only where fan-out drew its part of the name at least a minute before. Otherwise it gives
 * the session its mail from the log's beginning and says that some may be missing. Fan-out draws it at its first start, before this program starts.
 */
const NAME_IS_OLD_MS = 150_000;

/** Runs the repository's own program that moves a session. It asks with --check first, as the guide says. */
export async function moves(session: NativeSession, services: Services, to: "native" | "legacy", hasRoles: boolean): Promise<{ readonly moving: Promise<Ran & { readonly tookMs: number }> }> {
  if (to === "native") await Bun.sleep(NAME_IS_OLD_MS);
  const argv = [
    join(services.bin, "envoy-admin"), "session", "move", session.id(), "--to", to, "--servers", services.servers,
    ...(to === "legacy" && services.nativeServers !== undefined ? ["--native-servers", services.nativeServers] : []),
    ...(to === "native" && hasRoles ? ["--served-roles", "all"] : []),
    "--sign-in-url", services.broker, "--token-file", join(services.tokens, "session-move-token"),
  ];
  /** The move refuses to start while the listener changes the session's consumer, and says to run it again. */
  const begun = async (flags: readonly string[], ms: number): Promise<Ran> => {
    for (let tries = 1; ; tries += 1) {
      const end = await ran([...argv, ...flags], ms);
      if (tries === 6 || end.code === 0 || !`${end.out}${end.err}`.includes("is changing its consumer at this moment")) return end;
      await Bun.sleep(5_000);
    }
  };
  const checked = await begun(["--check"], 300_000);
  note(session, `native-check-to-${to}`, { ...checked });
  assert.equal(checked.code, 0, `The move to ${to} could not start: ${JSON.stringify(checked).slice(0, 2_500)}`);
  const from = Date.now();
  // Code 75 says that the move stands and the same command has to run again.
  const whole = async (): Promise<Ran> => {
    for (let tries = 1; ; tries += 1) {
      const end = await begun([], LONGEST_MOVE_MS + 40 * 60_000);
      if (tries === 4 || end.code !== 75) return end;
      await Bun.sleep(30_000);
    }
  };
  const moving = whole().then((end) => ({ ...end, tookMs: Date.now() - from }));
  moving.catch(() => undefined);
  return { moving };
}

interface Written {
  readonly at: number;
  readonly kind: "direct" | "topic" | "role";
  readonly words: string;
  readonly answeredAt: number;
  readonly error?: string;
}

/** Others write to the session every few seconds: to it, on the topic that it follows and, with a role, to that. The answer ends it, and says what they wrote. */
function othersWrite(session: NativeSession, issue: string, role: Role | undefined, label: string, sent: string[], refused: string[]): () => Promise<readonly Written[]> {
  let goesOn = true;
  const all: Written[] = [];
  const kinds = role === undefined ? (["direct", "topic"] as const) : (["direct", "topic", "role"] as const);
  const last = Date.now() + WRITES_AT_MOST_MS;
  const running = (async () => {
    for (let count = 0; goesOn && Date.now() < last; count += 1) {
      const kind = kinds[count % kinds.length]!;
      const name = `${label}-${count + 1}`;
      const words = kind === "role" ? `HOST-RECORDS-ROLE-${name}-${randomUUID()}` : marker(name);
      const at = Date.now();
      const taken = await attempt(
        kind === "direct" ? session.relay.agent(session.id(), words) : kind === "topic" ? session.relay.commentIssue(issue, words).then(() => ({})) : role!.send(name, words).then(() => ({}))
      );
      ("error" in taken ? refused : sent).push(words);
      all.push({ at, kind, words, answeredAt: Date.now(), ...("error" in taken ? { error: taken.error.slice(0, 300) } : {}) });
      await Bun.sleep(WRITES_EVERY_MS);
    }
  })();
  return async () => {
    goesOn = false;
    await running;
    return all;
  };
}

/**
 * A message waits behind a turn for the whole move, and one more is sent in the move. Each comes to stand in `sent`, and a message that Envoy
 * refused in `refused`.
 */
async function movesWithOneWaiting(session: NativeSession, services: Services, to: "native" | "legacy", role: Role | undefined, sent: string[], refused: string[], issue?: string): Promise<(() => Promise<void>) | undefined> {
  const { relay } = session;
  const goesOn = await session.heldTurn();
  const waiting = marker(`waits-at-the-move-to-${to}`);
  const others = issue === undefined ? undefined : othersWrite(session, issue, to === "native" ? role : undefined, `of-others-to-${to}`, sent, refused);
  let isWritingOn = false;
  const seen = async (): Promise<number> => (await rowsWith(session, session.id(), waiting)) + session.requests(waiting);
  try {
    const floor = relay.deliveries.length;
    await relay.agent(session.id(), waiting);
    if (to === "native") await relay.delivery(session.id(), waiting, floor);
    else await inTheMailbox(await storesOf(session), waiting);
    await Bun.sleep(REACHES_MS);
    if ((await seen()) > 0) throw new Refusal(`The message does not wait behind the turn at the move to ${to}`);
    const { moving } = await moves(session, services, to, role !== undefined);
    let hasEnded = false;
    void moving.then(() => undefined, () => undefined).then(() => {
      hasEnded = true;
    });
    await Bun.sleep(TURN_BESIDE_THE_MOVE_MS);
    const during = marker(`sent-in-the-move-to-${to}`);
    const taken = await attempt(relay.agent(session.id(), during));
    const toTheRole = role === undefined || to === "legacy" ? undefined : await attempt(role.send("in-the-move").then((words) => ({ words })));
    const wasInTheMove = !hasEnded;
    note(session, `native-sent-in-the-move-to-${to}`, { taken, toTheRole: toTheRole ?? "no role, or the way back", wasInTheMove });
    const end = await moving;
    const endedAt = Date.now();
    const waitedToTheEnd = (await seen()) === 0;
    note(session, `native-moved-to-${to}`, { ...end, waitedToTheEnd });
    assert.equal(end.code, 0, `The move to ${to} did not end well: ${JSON.stringify(end).slice(0, 2_500)}`);
    // The command says this line wherever mail is unread, also where all of it comes along, so the rows decide about this one.
    const ownMail = /^ +stays behind: its own unread mail since \S+, as far as it is on topics that it no longer follows$/m;
    assert(!/place: +unknown|may be missing|nobody knows|stays behind/.test(end.out.replace(ownMail, "")), `The move to ${to} lost something: ${end.out}`);
    if (!wasInTheMove) throw new Refusal(`The move to ${to} had ended before the message that should come in it: ${JSON.stringify(end).slice(0, 600)}`);
    if (!waitedToTheEnd) throw new Refusal(`The message did not wait behind the turn for the whole move to ${to}`);
    sent.push(waiting);
    if ("answer" in taken) sent.push(during);
    else refused.push(during);
    if (toTheRole !== undefined && "answer" in toTheRole) sent.push(toTheRole.answer.words);
    if (others === undefined) return undefined;
    isWritingOn = true;
    return async () => {
      const all = await others();
      const inTheMove = all.filter(({ at, error }) => at > endedAt - end.tookMs && at < endedAt && error === undefined);
      const number = Object.fromEntries(["direct", "topic", "role"].map((kind) => [kind, [inTheMove.filter((each) => each.kind === kind).length, all.filter((each) => each.kind === kind).length]]));
      note(session, `native-written-by-others-in-the-move-to-${to}`, { takenInTheMoveAndWrittenAtAll: number, refused: all.filter(({ error }) => error !== undefined), from: all[0]?.at, movedFrom: endedAt - end.tookMs, endedAt, last: all.at(-1)?.at });
      if (inTheMove.length === 0) throw new Refusal(`Envoy took nothing of what others wrote during the move to ${to}`);
    };
  } finally {
    if (!isWritingOn) await others?.();
    goesOn();
  }
}

/** Dispatch's page shows a turn: it runs, what the person asked and the model's words come, and it ends. Only the page asks the program for its turns. */
async function liveView(session: NativeSession, side: "relay" | "native", path: string, hasTwoSets: boolean): Promise<void> {
  const { relay, rig } = session;
  const from = relay.turns.length;
  const page = dispatchView(rig, session.id());
  const seen = (): string => page.text().slice(-1_500);
  // With two sets of servers a frame says by its server which path the program is on. Frames on the other set would mean that it never left.
  const framesOn = (isOnNative: boolean): readonly Json[] => relay.turns.slice(from).filter((row) => row.session === session.id() && row.isOnNative === isOnNative).map(({ frame }) => frame);
  const isOnNative = side === "native" && hasTwoSets;
  let goesOn = (): void => undefined;
  try {
    await until(`Dispatch's page to hear the program on ${path}`, () => (page.text().includes('"responding":true') || framesOn(isOnNative).length > 0 ? true : undefined), 90_000, seen);
    goesOn = await session.heldTurn();
    if (session.tellsNoTurn !== true) await until(`Dispatch's page to show a running turn on ${path}`, () => (page.text().includes('"running":true') ? true : undefined), 90_000, seen);
    const before = page.text().length;
    goesOn();
    if (session.tellsNoTurn !== true) await until(`Dispatch's page to show the end of the turn on ${path}`, () => (page.text().slice(before).includes('"running":false') ? true : undefined), 90_000, seen);
    else await until(`Dispatch's page to show the answer of the turn on ${path}`, () => (page.text().slice(before).includes(SAID_BY_THE_MODEL) ? true : undefined), 90_000, seen);
    const words = marker("a-person-asks-before-the-page");
    const asked = page.text().length;
    await session.prompt(words);
    await until(`Dispatch's page to show what the person asked on ${path}`, () => (page.text().slice(asked).includes(words) && page.text().slice(asked).includes(SAID_BY_THE_MODEL) ? true : undefined), 90_000, seen);
    const found = { path, onThePage: page.text().length, framesHere: framesOn(isOnNative).length, framesOnTheOtherServers: framesOn(!isOnNative).length, kinds: [...new Set(framesOn(isOnNative).map(({ kind }) => kind))] };
    note(session, "native-live-view", found);
    assert(found.framesHere > 0, `The program sent no frame on the servers of ${path}`);
    assert.equal(found.framesOnTheOtherServers, 0, `The program still shows its turns on the other path's servers: ${path}`);
  } finally {
    goesOn();
    page.close();
  }
}

/** How often a role's mailbox holds the words. The servers of their own path have no such stream, since the role service takes one set. */
const inARoleMailbox = (stores: Awaited<ReturnType<typeof storesOf>>, words: string): Promise<number> =>
  stores.entries("ENVOY_ROLE_MAILBOXES", words).then(
    (found) => found.length,
    (error: unknown) => {
      if (/stream not found/i.test(String(error))) return 0;
      throw error;
    }
  );

/** The relay alone brings the message. */
export async function comesByTheRelay(session: NativeSession, words: string): Promise<void> {
  const afterMs = await shows(session, words, AFTER_A_MOVE_MS);
  const frames = relayFrames(session, [session.id()], [words]);
  const isSettled = await session.relay.settled(session.id(), words).then(() => true, () => false);
  // Another session that follows the same topic has a copy of its own, and the services' own check leaves such a one.
  const stores = await storesOf(session);
  const copies = (await stores.copies(words)).length + (await inARoleMailbox(stores, words));
  note(session, "native-relay-arrival", { words, afterMs, relayFrames: frames, isSettled, copies });
  assert(frames > 0 && isSettled, `The session did not take ${words} from the relay: ${frames} frames, answered: ${isSettled}`);
  assert.equal(copies, 0, `A mailbox of native also holds ${words}`);
}

/** The session's own mailbox, or the one of its role, alone brings the message. */
async function comesByTheMailbox(session: NativeSession, words: string): Promise<void> {
  const afterMs = await shows(session, words, AFTER_A_MOVE_MS);
  const stores = await storesOf(session);
  const own = (await stores.copies(words)).length;
  const ofTheRole = await inARoleMailbox(stores, words);
  const copies = own + ofTheRole;
  const frames = relayFrames(session, [session.id()], [words]);
  // The role service drops a message once its holder has confirmed it, so its copy can be gone by now.
  const isOfTheRole = words.startsWith("HOST-RECORDS-ROLE-");
  note(session, "native-mailbox-arrival", { words, afterMs, copies, ofTheRole, isOfTheRole, relayFrames: frames });
  assert((copies > 0 || isOfTheRole) && frames === 0, `The mailbox alone did not bring ${words}: ${copies} copies and ${frames} frames of the relay`);
}

export const isOnTheRelay = (session: NativeSession): Promise<true> =>
  until("the relay to know the session", async () => ((await fetch(`${session.rig.listener}/v1/registry/${session.id()}`, { signal: AbortSignal.timeout(10_000) })).status === 200 ? true : undefined), 180_000, session.log);

/** One direct message, one on the followed topic, one of a person and, with a role, one to it. What others still write ends once the first has come. */
async function eachKind(session: NativeSession, issue: string, role: Role | undefined, label: string, comes: (session: NativeSession, words: string) => Promise<void>, sent: string[], onceOneCame?: () => Promise<void>): Promise<void> {
  const direct = marker(`direct-${label}`);
  await session.relay.agent(session.id(), direct);
  const failed = await comes(session, direct).then(() => undefined, (error: unknown) => ({ error }));
  await onceOneCame?.().catch((error: unknown) => {
    if (failed === undefined) throw error;
  });
  if (failed !== undefined) throw failed.error;
  const topic = marker(`topic-${label}`);
  await session.relay.commentIssue(issue, topic);
  await comes(session, topic);
  const person = marker(`person-${label}`);
  await session.relay.person(session.id(), person);
  await comes(session, person);
  sent.push(direct, topic, person);
  if (role === undefined) return;
  await role.heldBy(session.id());
  const toTheRole = await role.send(label);
  await comes(session, toTheRole);
  sent.push(toTheRole);
}

/** The agent on native writes to a role that another program holds on the relay. That one reads the letter once, with its sender. */
export async function writesToARoleOnTheRelay(session: NativeSession, partner: NativeSession): Promise<void> {
  const services = servicesOf(session);
  if (services.nativeServers === undefined) await rolesTo(services, "listener");
  await session.begin();
  await arrives(session, marker("shows-that-the-writer-is-on-native"));
  partner.onRelay(true);
  try {
    await partner.begin();
    await isOnTheRelay(partner);
    const role = await claimedRole({ id: partner.id(), prompt: partner.prompt, kill: partner.kill, capture: partner.capture }, session.relay, session.rig.listener);
    const letter = marker("a-letter-to-a-role");
    await session.prompt(`HOST-RECORDS-TELL:${role.name}.${letter}`);
    const logged = (await (await storesOf(session)).entries("ENVOY_NOTIFICATIONS", letter)).map(({ seq, subject }) => `${seq} ${subject}`);
    if (logged.length === 0) throw new Refusal("The agent's tool wrote no letter, so none could come");
    const shownAfterMs = await shows(partner, letter, MAIL_MS).catch(() => null);
    await Bun.sleep(LATE_COPY_MS);
    // The two programs have one stand-in model, and the writer's own request holds the letter too. The writer is idle now, so a further one is the reader's.
    const before = partner.requests(letter);
    await asks(partner);
    const rows = (await partner.rows(partner.id())).filter((row) => row.includes(letter));
    const found = { role: role.name, logged, shownAfterMs, count: await rowsWith(partner, partner.id(), letter), namesTheSender: rows.some((row) => row.includes(session.id())), frames: relayFrames(partner, [partner.id()], [letter]), readsIt: partner.requests(letter) > before, rows: rows.map((row) => row.slice(0, 900)) };
    note(session, "native-letter-to-a-role-on-the-relay", found);
    await partner.capture("partner");
    await session.capture("final-native");
    if (session.relay.failure) throw session.relay.failure;
    assert.equal(found.count, 1, "The holder of the role on the relay does not get the letter once");
    assert(found.namesTheSender, `The letter does not name its sender: ${JSON.stringify(rows).slice(0, 900)}`);
    assert(found.frames > 0, "The relay did not carry the letter, so its reader was not on the relay");
    assert(found.readsIt, "The conversation shows the letter, and the agent's next request does not hold it");
  } finally {
    await partner.kill();
  }
}

/**
 * A running session goes from the relay to native and back, each time with one message waiting. Where one set of servers serves both paths it
 * holds a role all the time; the role service takes one set. Each message shows once, and the live view works on both paths. Where it goes over
 * a second time, others write to it from before each move until the program has changed its path.
 */
export async function movesThereAndBack(session: NativeSession, goesOverAgain = false): Promise<void> {
  const services = servicesOf(session);
  const { relay, rig } = session;
  const hasRoles = services.nativeServers === undefined;
  const sent: string[] = [];
  const refused: string[] = [];
  if (hasRoles) await rolesTo(services, "listener");
  session.onRelay(true);
  await session.begin();
  await isOnTheRelay(session);
  const host = { id: session.id(), prompt: session.prompt, kill: session.kill, capture: session.capture };
  const role = hasRoles ? await claimedRole(host, relay, rig.listener) : undefined;
  note(session, "native-role-held", { isHeld: role !== undefined });
  const issue = await relay.ensureIssue("NAT", "A topic of a session that moves");
  const written = goesOverAgain ? issue : undefined;
  await session.prompt(`HOST-RECORDS-FOLLOW:notifications.dispatch.issue.NAT.${issue}.comment.created`);
  await eachKind(session, issue, role, "before-the-move", comesByTheRelay, sent);
  await liveView(session, "relay", "the relay", !hasRoles);

  // The machine's setting names the native servers from this start on. The session stays on the relay until somebody moves it.
  await session.stopInOrder();
  session.onRelay(false);
  await session.resume();
  await isOnTheRelay(session);
  await role?.heldBy(session.id());
  const still = marker("still-on-the-relay");
  await relay.agent(session.id(), still);
  await comesByTheRelay(session, still);
  sent.push(still);
  if (hasRoles) await rolesTo(services, "service");
  await Bun.sleep(REACHES_MS);
  const othersEnd = await movesWithOneWaiting(session, services, "native", role, sent, refused, written);
  const stores = await storesOf(session);
  record(join(session.dir, "mailbox-after-the-move.jsonl"), { at: Date.now(), own: await stores.copies(""), lists: await stores.lists() });
  await eachKind(session, issue, role, "on-native", comesByTheMailbox, sent, othersEnd);
  await liveView(session, "native", "native", !hasRoles);

  const othersEndAgain = await movesWithOneWaiting(session, services, "legacy", role, sent, refused, written);
  if (hasRoles) await rolesTo(services, "listener");
  await eachKind(session, issue, role, "back-on-the-relay", comesByTheRelay, sent, othersEndAgain);
  await liveView(session, "relay", "the relay after the way back", !hasRoles);
  if (goesOverAgain) {
    if (hasRoles) await rolesTo(services, "service");
    await Bun.sleep(REACHES_MS);
    const othersEndAtLast = await movesWithOneWaiting(session, services, "native", role, sent, refused, written);
    await eachKind(session, issue, role, "on-native-again", comesByTheMailbox, sent, othersEndAtLast);
    await liveView(session, "native", "native after the second move over", !hasRoles);
  }

  await Bun.sleep(LATE_COPY_MS);
  await asks(session);
  await session.capture("final-native");
  const cards = (await session.rows(session.id())).flatMap((row) => row.split(/^envoy:$/m));
  const countsOf = (all: readonly string[]): Record<string, number> => Object.fromEntries(all.map((words) => [words, cards.filter((card) => card.includes(words)).length]));
  const said = await told(session);
  const found = { hasRoles, counts: countsOf(sent), refused: countsOf(refused), unread: sent.filter((words) => session.requests(words) === 0), told: said, losses: lossesIn(A_LOSS, said), ofTheOutage: lossesIn(ANY_LOSS, said).length };
  note(session, "native-there-and-back", found);
  if (relay.failure) throw relay.failure;
  assert.deepEqual(Object.entries(found.counts).filter(([, count]) => count !== 1), [], "A message does not show once over the two moves");
  assert.deepEqual(Object.values(found.refused).filter((count) => count > 1), [], "A message that Envoy refused shows more than once");
  assert.deepEqual(found.unread, [], "No request to the model holds a message that the conversation shows");
  // A move takes longer than the two minutes after which the host says that no messages come, which is true.
  assert.deepEqual(found.losses, [], "The agent is told of a loss although nothing was lost");
}

/** A private project is taken from the agent while one of its messages waits behind a running turn. The message never shows, also not after a start. */
export async function losesAProject(session: NativeSession): Promise<void> {
  const services = servicesOf(session);
  const { relay } = session;
  // The broker gives the pods of one account one project. They have the private one first, and another one after the operator's change.
  // A session that sees the private one alone gets no topic of the other, so the messages beside it are direct ones, which belong to no project.
  // The listener says to a sender without the private project that such a session does not exist, so the driver publishes them to the session itself.
  if (process.env.HOST_RECORDS_AGENT_PROJECTS !== "PRIV") throw new Refusal("This case needs HOST_RECORDS_AGENT_PROJECTS=PRIV");
  const project = await losesProject(session, services);
  await session.begin();
  await session.prompt(`HOST-RECORDS-FOLLOW:${project.topic}`);
  const stores = await storesOf(session);
  await until("the list to name the private topic", async () => ((await stores.list())?.includes(project.issue) ? true : undefined), 120_000, session.log);
  const allowed = marker("private-while-allowed");
  await relay.commentIssue(project.issue, allowed);
  await shows(session, allowed, 180_000).catch((error: unknown) => {
    throw new Refusal(`The agent gets no message of the private project while it has it, so its absence later proves nothing: ${String(error).slice(0, 900)}`);
  });
  const goesOn = await session.heldTurn();
  const recordsBefore = (await session.records(session.id())).length;
  const waits = marker("private-and-waiting");
  const beside = marker("open-and-waiting");
  let toldMs: number | null = null;
  try {
    await relay.commentIssue(project.issue, waits);
    await inTheMailbox(stores, waits);
    await Bun.sleep(REACHES_MS);
    const written = (await session.records(session.id())).slice(recordsBefore).map((row) => String(row.kind ?? (row.data as Json | undefined)?.kind ?? "?"));
    note(session, "native-written-while-it-waits", { written });
    await relay.publish(session.id(), beside);
    await inTheMailbox(stores, beside);
    await Bun.sleep(REACHES_MS);
    const before = { rows: [await rowsWith(session, session.id(), waits), await rowsWith(session, session.id(), beside)], asked: session.requests(waits) };
    const queued = await session.held?.(waits).catch(String);
    note(session, "native-held-by-the-host", { queued: queued ?? "not read on this host" });
    if (before.rows.some((count) => count > 0) || before.asked > 0) throw new Refusal(`A message does not wait behind the turn: ${JSON.stringify(before)}`);
    toldMs = await project.isTaken(async () => `${JSON.stringify(await session.records(session.id()))}${(await session.rows(session.id())).join("")}${((await session.heldLines?.(session.id())) ?? []).join("")}`, session.log);
    // The host takes the message back from the program's own queue, and the turn must not end in the same moment.
    await Bun.sleep(REACHES_MS);
    if ((await rowsWith(session, session.id(), beside)) > 0) throw new Refusal("The turn ended before the host heard of the loss, so the message did not wait for it");
  } finally {
    goesOn();
  }
  note(session, "native-project-taken", { toldMs });
  assert(toldMs !== null, "The agent is never told that the project is gone");
  await shows(session, beside, 300_000);
  const late = marker("private-and-late");
  await relay.commentIssue(project.issue, late);
  await until("the log to hold the later private message", async () => ((await stores.entries("ENVOY_NOTIFICATIONS", late).catch(() => [])).length > 0 ? true : undefined), 120_000);
  const later = marker("open-and-later");
  await relay.publish(session.id(), later);
  await shows(session, later, 180_000);
  await Bun.sleep(LATE_COPY_MS);
  await session.kill();
  await session.resume();
  const last = marker("open-after-one-more-start");
  await relay.publish(session.id(), last);
  await shows(session, last, AFTER_A_MOVE_MS);
  await Bun.sleep(LATE_COPY_MS);
  await asks(session);
  await session.capture("final-native");
  const all = [allowed, waits, beside, late, later, last];
  const counts = Object.fromEntries(await Promise.all(all.map(async (words) => [words, await rowsWith(session, session.id(), words)] as const)));
  const lines = [...(await session.rows(session.id())), ...((await session.heldLines?.(session.id())) ?? [])].join("\n").split("can no longer see project PRIV").length - 1;
  const found = { toldMs, lines, counts, asked: { waits: session.requests(waits), late: session.requests(late) }, lineIsRead: session.requests("can no longer see project PRIV") > 0 };
  note(session, "native-lost-project", found);
  if (relay.failure) throw relay.failure;
  assert.deepEqual(counts, { [allowed]: 1, [waits]: 0, [beside]: 1, [late]: 0, [later]: 1, [last]: 1 }, "A private message shows after the project was taken away, or another one does not show once");
  assert.deepEqual(found.asked, { waits: 0, late: 0 }, "The model read a private message after the project was taken away");
  assert.equal(lines, 1, `The conversation says ${lines} times that the project is gone`);
  assert(found.lineIsRead, "No request to the model holds the line that the project is gone");
}

/** The number of the attempt that a frame of a person's message names. */
function attemptIn(frame: string): number | undefined {
  const envelope = JSON.parse(frame) as Json;
  const payload = (typeof envelope.payload === "string" ? JSON.parse(envelope.payload) : envelope.payload) as Json | undefined;
  return (payload?.delivery as Json | undefined)?.attempt as number | undefined;
}

export const attemptsOf = async (session: NativeSession, id: string): Promise<{ readonly attempts: readonly Json[]; readonly replies: readonly string[] }> => ({
  attempts: (((await session.relay.messageThread(id)).message?.deliveries ?? []) as Json[]).map(({ attempt, delivery, state, error, accepted_at, withdrawn_at }) => ({ attempt, delivery, state, error, isAccepted: accepted_at != null, isWithdrawn: withdrawn_at != null })),
  replies: await session.relay.repliesTo(id),
});

/**
 * A person's message waits on native behind a running turn. Then the session goes back to the relay, or the person sends the message again in the
 * other delivery mode, or both. The person presses Stop while that turn still runs. The Stop names the message only where the agent never gets it.
 */
export async function stopsOnNative(session: NativeSession, how: { readonly movesBack: boolean; readonly sendsAgain: boolean; readonly isOnTheRelay?: boolean; readonly asideFirst?: boolean }): Promise<void> {
  const services = servicesOf(session);
  const { relay } = session;
  const isOnRelay = how.isOnTheRelay === true;
  if (isOnRelay) session.onRelay(true);
  await session.begin();
  const first = marker("handled-before-the-stop");
  if (isOnRelay) {
    await isOnTheRelay(session);
    await relay.agent(session.id(), first);
    await comesByTheRelay(session, first);
  } else await arrives(session, first);
  const unwatch = relay.watchTurns(session.id());
  let goesOn = (): void => undefined;
  try {
    const turnFrom = Date.now();
    goesOn = await session.heldTurn();
    const { turnId } = (await relay.heldTurn({ id: session.id(), launchedAt: turnFrom })).frame;
    const words = marker("the-person-stops-it");
    /** The attempt that each row shows: a card names it, and the person's own words without a card are the first one. The line that says that the person took the message back quotes it, and is no showing of it. */
    const seen = async (): Promise<{ readonly rows: number; readonly ofAttempts: readonly number[]; readonly asked: number; readonly quoted: number }> => {
      // The words before any card are the person's own, which come with the attempt that is sent as a prompt.
      const asPrompt = how.asideFirst === true ? 2 : 1;
      const all = (await session.rows(session.id())).flatMap((row) => row.split(/^envoy:$/m).map((card, place) => ({ card, other: place === 0 ? asPrompt : 1 }))).filter(({ card }) => card.includes(words));
      const isQuote = (card: string): boolean => !card.replace(/^[^\n]*The person withdrew [^\n]*$/gm, "").includes(words);
      const cards = all.filter(({ card }) => !isQuote(card));
      return { rows: cards.length, ofAttempts: cards.map(({ card, other }) => Number(/^ *attempt: (\d+)$/m.exec(card)?.[1] ?? other)), asked: session.requests(words), quoted: all.length - cards.length };
    };
    const waitsStill = async (when: string): Promise<void> => {
      const now = await seen();
      if (now.rows + now.asked > 0) throw new Refusal(`The person's message does not wait ${when}: ${JSON.stringify(now)}`);
    };
    const from = relay.deliveries.length;
    const { id } = await relay.person(session.id(), words, how.asideFirst === true ? "aside" : "steer");
    const stores = await storesOf(session);
    if (isOnRelay) await relay.delivery(session.id(), words, from);
    else await inTheMailbox(stores, words);
    await Bun.sleep(REACHES_MS);
    await waitsStill("behind the turn");
    if (how.movesBack) {
      const end = await (await moves(session, services, "legacy", false)).moving;
      note(session, "native-moved-to-legacy", { ...end });
      assert.equal(end.code, 0, `The way back did not end well: ${JSON.stringify(end).slice(0, 2_500)}`);
      const probe = marker("by-the-relay-before-the-stop");
      const floor = relay.deliveries.length;
      await relay.agent(session.id(), probe);
      const frame = await relay.delivery(session.id(), probe, floor, AFTER_A_MOVE_MS);
      const answers = await until("the program to answer the relay", () => (relay.answers(frame).length > 0 ? relay.answers(frame).map(({ data }) => data) : undefined), 60_000).catch(() => []);
      note(session, "native-on-the-relay-before-the-stop", { answers });
      if (answers.length === 0) throw new Refusal("The program answered nothing on the relay, so the Stop would not come after its move");
      await waitsStill("after the move");
    }
    if (how.sendsAgain) {
      const floor = relay.deliveries.length;
      const again = await relay.retryPerson(id, how.asideFirst === true ? "steer" : "aside");
      if (again.duplicate === true || again.attempt !== 2) throw new Refusal(`Dispatch made no second attempt: ${JSON.stringify(again).slice(0, 600)}`);
      if (how.movesBack || isOnRelay) await until("the relay to bring the second attempt", () => (relay.deliveries.slice(floor).some((row) => row.session === session.id() && String(row.data).includes(words) && attemptIn(String(row.data)) === 2) ? true : undefined), 120_000);
      else await until("the mailbox to hold the second attempt", async () => ((await stores.copies(words).catch(() => [])).length > 1 ? true : undefined), 120_000);
      await Bun.sleep(REACHES_MS);
    }
    const before = { ...(await seen()), ...(await attemptsOf(session, id)) };
    if (before.ofAttempts.includes(1)) throw new Refusal(`The first attempt shows before the Stop, so the Stop has nothing to take back: ${JSON.stringify(before).slice(0, 900)}`);
    const stopped = await relay.interrupt(session.id(), turnId);
    goesOn();
    note(session, "native-stop", { how, before, stopped });
    await Bun.sleep(LATE_COPY_MS);
    // Words that a program puts back into its input at a Stop go out with the next prompt.
    await asks(session);
    await Bun.sleep(LATE_COPY_MS);
    const after = { ...(await seen()), ...(await attemptsOf(session, id)) };
    await session.capture("after-the-stop");
    await session.kill();
    await session.resume();
    const late = marker("after-one-more-start");
    await relay.agent(session.id(), late);
    await shows(session, late, AFTER_A_MOVE_MS);
    await Bun.sleep(LATE_COPY_MS);
    await asks(session);
    await session.capture("final-native");
    const atTheEnd = { ...(await seen()), ...(await attemptsOf(session, id)) };
    const isNamed = ((stopped.withdrawn ?? []) as string[]).includes(id);
    const found = { how, id, isNamed, stopped, before, after, atTheEnd, first: await rowsWith(session, session.id(), first), late: await rowsWith(session, session.id(), late) };
    note(session, "native-stop-verdict", found);
    record(join(session.dir, "stop-verdict.jsonl"), { at: Date.now(), ...found });
    if (relay.failure) throw relay.failure;
    assert.equal(stopped.outcome, "stopped", JSON.stringify(stopped));
    assert.deepEqual([found.first, found.late], [1, 1], "Another message does not show once");
    // Each attempt is judged by what its person was told of it. One that was taken back never shows. One whose outcome is not known may.
    const isTakenBack = ({ isWithdrawn, error }: Json): boolean => isWithdrawn === true || /withdrew this attempt/i.test(String(error ?? ""));
    const isNotKnown = ({ error }: Json): boolean => /not known/i.test(String(error ?? ""));
    const { attempts, ofAttempts, rows, asked, quoted } = atTheEnd;
    if (attempts.length !== (how.sendsAgain ? 2 : 1)) throw new Refusal(`Dispatch does not list each attempt: ${JSON.stringify(attempts)}`);
    assert(attempts.every((each) => isTakenBack(each) || isNotKnown(each) || ofAttempts.includes(Number(each.attempt))), `The person is not told what became of an attempt that never showed: ${JSON.stringify(attempts)}`);
    for (const each of attempts) assert(!isTakenBack(each) || !ofAttempts.includes(Number(each.attempt)), `An attempt shows that the person reads was taken back: ${JSON.stringify({ each, ofAttempts })}`);
    assert(rows <= 1, `The message shows ${rows} times`);
    if (rows > 0 || asked > (quoted > 0 ? session.requests("The person withdrew ") : 0)) assert(attempts.some((each) => !isTakenBack(each)), `The agent got the message, and the person reads that each attempt was taken back: ${JSON.stringify(attempts)}`);
    const lateAndUntold = attempts.filter((each) => !isTakenBack(each) && !isNotKnown(each) && ofAttempts.includes(Number(each.attempt)) && !before.ofAttempts.includes(Number(each.attempt)));
    const asksWithTheQuote = session.requests("The person withdrew ");
    if (isNamed) assert(rows === 0 && (asked === 0 || (quoted > 0 && asked <= asksWithTheQuote)), "The Stop names a message as taken back that the conversation or a request to the model holds");
    if (lateAndUntold.length > 0 && atTheEnd.replies.length === 0) throw new Refusal(`An attempt shows only after the Stop, and its person is told nothing of it. Read this one by hand: ${JSON.stringify({ lateAndUntold, before, after, atTheEnd })}`);
  } finally {
    goesOn();
    unwatch();
  }
}

/** The stand-in model as a side question needs it: how often it was asked, and whether its answer is kept back. */
export interface SideQuestions {
  readonly asked: (mark: string) => number;
  readonly hold: (words: string) => void;
  readonly release: (words: string) => void;
}

/**
 * A person sends one message two times on native, once as a side question. The side question runs beside a turn, and the other sending waits behind
 * that turn. Then the person presses Stop, and only after it the side question gets its answer. The sending that waited is taken back and never shows.
 * The side question is never told as taken back, since its answer comes.
 */
export async function stopsBesideAQuestion(session: NativeSession, model: SideQuestions, other: "steer" | "aside", questionFirst = false): Promise<void> {
  servicesOf(session);
  const { relay } = session;
  await session.begin();
  const first = marker("handled-before-the-stop");
  await arrives(session, first);
  const unwatch = relay.watchTurns(session.id());
  const side = crypto.randomUUID();
  const words = `HOST-RECORDS-SIDE:${side}`;
  const answer = `HOST-RECORDS-SIDE-ANSWER-${side}`;
  let goesOn = (): void => undefined;
  model.hold(words);
  try {
    const turnFrom = Date.now();
    goesOn = await session.heldTurn();
    const { turnId } = (await relay.heldTurn({ id: session.id(), launchedAt: turnFrom })).frame;
    const stores = await storesOf(session);
    const runs = (): Promise<true> =>
      until("the side question to run", () => (model.asked(side) > 0 ? true : undefined), 120_000, session.log).catch((error: unknown) => {
        throw new Refusal(`The side question did not run beside the turn: ${String(error).slice(0, 900)}`);
      }) as Promise<true>;
    const waits = (copies: number): Promise<unknown> => until("the mailbox to hold the sending", async () => ((await stores.copies(words).catch(() => [])).length >= copies ? true : undefined), 120_000);
    const order = questionFirst ? (["btw", other] as const) : ([other, "btw"] as const);
    const { id } = await relay.person(session.id(), words, order[0]);
    if (questionFirst) await runs();
    else await waits(1);
    await Bun.sleep(REACHES_MS);
    if (!questionFirst && (model.asked(side) > 0 || (await session.rows(session.id())).some((row) => row.includes(side)))) throw new Refusal("The first sending does not wait behind the turn");
    const again = await relay.retryPerson(id, order[1]);
    if (again.duplicate === true || again.attempt !== 2) throw new Refusal(`Dispatch made no second attempt: ${JSON.stringify(again).slice(0, 600)}`);
    if (questionFirst) await waits(2);
    else await runs();
    await Bun.sleep(REACHES_MS);
    const question = questionFirst ? 1 : 2;
    const rows = async (): Promise<readonly string[]> => (await session.rows(session.id())).filter((row) => row.includes(side));
    const held = async (): Promise<readonly string[]> => ((await session.heldLines?.(session.id())) ?? []).filter((row) => row.includes(side));
    const before = { rows: await rows(), asked: model.asked(side), ...(await attemptsOf(session, id)) };
    if (before.replies.some((reply) => reply.includes(answer))) throw new Refusal("The side question had its answer before the Stop");
    if (before.asked !== 1) throw new Refusal(`The model was asked ${before.asked} times before the Stop, so not the side question alone runs`);
    const stopped = await relay.interrupt(session.id(), turnId);
    goesOn();
    await Bun.sleep(LATE_COPY_MS);
    const atTheStop = { rows: await rows(), asked: model.asked(side), ...(await attemptsOf(session, id)) };
    model.release(words);
    const answeredAfterMs = await until("the side question's answer at Dispatch", async () => ((await relay.repliesTo(id).catch(() => [])).some((reply) => reply.includes(answer)) ? Date.now() : undefined), 120_000, session.log).then((at) => at - turnFrom, () => null);
    await asks(session);
    await Bun.sleep(LATE_COPY_MS);
    const after = { rows: await rows(), asked: model.asked(side), ...(await attemptsOf(session, id)) };
    await session.capture("after-the-stop");
    await session.kill();
    await session.resume();
    const late = marker("after-one-more-start");
    await relay.agent(session.id(), late);
    await shows(session, late, AFTER_A_MOVE_MS);
    await Bun.sleep(LATE_COPY_MS);
    await asks(session);
    await session.capture("final-native");
    const atTheEnd = { rows: await rows(), asked: model.asked(side), ...(await attemptsOf(session, id)) };
    const isNamed = ((stopped.withdrawn ?? []) as string[]).includes(id);
    const found = { order, question, id, isNamed, stopped, before, atTheStop, answeredAfterMs, after, atTheEnd, heldAtTheEnd: await held(), first: await rowsWith(session, session.id(), first), late: await rowsWith(session, session.id(), late) };
    note(session, "native-stop-beside-a-question", found);
    record(join(session.dir, "stop-beside-a-question.jsonl"), { at: Date.now(), ...found });
    if (relay.failure) throw relay.failure;
    assert.equal(stopped.outcome, "stopped", JSON.stringify(stopped));
    assert.deepEqual([found.first, found.late], [1, 1], "Another message does not show once");
    const isTakenBack = ({ isWithdrawn, error }: Json): boolean => isWithdrawn === true || /withdrew this attempt/i.test(String(error ?? ""));
    const of = (each: { readonly attempts: readonly Json[] }, number: number): Json => each.attempts.find(({ attempt }) => attempt === number) ?? {};
    const told = [atTheStop, after, atTheEnd].map((each) => ({ question: of(each, question), other: of(each, 3 - question) }));
    if (atTheEnd.attempts.length !== 2) throw new Refusal(`Dispatch does not list each attempt: ${JSON.stringify(atTheEnd.attempts)}`);
    assert(told.every((each) => !isTakenBack(each.question)), `The person reads that the side question was taken back, and it was running: ${JSON.stringify({ told, answeredAfterMs })}`);
    assert(told.slice(1).every((each) => isTakenBack(each.other) || /not known/i.test(String(each.other.error ?? ""))), `The person is not told what became of the sending that waited: ${JSON.stringify(told)}`);
    if (isTakenBack(told.at(-1)!.other)) assert(!atTheEnd.rows.some((row) => !/The person withdrew /.test(row) && !row.includes(answer)), `The sending that was taken back shows. Read the rows by hand: ${JSON.stringify(atTheEnd.rows).slice(0, 2_000)}`);
    if (!isTakenBack(told.at(-1)!.other)) throw new Refusal(`The Stop took no sending back, so the run does not show the case: ${JSON.stringify(told)}`);
    if (!atTheEnd.replies.some((reply) => reply.includes(answer))) assert(/not known/i.test(String(told.at(-1)!.question.error ?? "")), `The side question has no answer, and its person is told nothing of it: ${JSON.stringify(told)}`);
  } finally {
    model.release(words);
    goesOn();
    unwatch();
  }
}
