import { strict as assert } from "node:assert";
import { join } from "node:path";
import { ANY_LOSS, asks, follows, inTheMailbox, lossesIn, type NativeSession, relayFrames, rowsWith, shows, storesOf, told } from "./host-records-native-checks";
import { attempt, LATE_COPY_MS, LONGEST_MOVE_MS, marker, type Ran, ran, rolesTo, type Services, servicesOf } from "./host-records-pi-real-native";
import { losesProject } from "./host-records-pi-way-back";
import { claimedRole, type Role } from "./host-records-role";
import { type Json, Refusal, record, until } from "./host-records-runtime";

/** Long enough for a stored message to reach the program behind its running turn. */
const REACHES_MS = 10_000;
const TURN_BESIDE_THE_MOVE_MS = 60_000;
/** After a move the session's program can take minutes to its next login on the other path. */
const AFTER_A_MOVE_MS = 15 * 60_000;
const SAID_BY_THE_MODEL = "HOST-RECORDS-MODEL-ACK";

function note(session: NativeSession, name: string, found: Json): void {
  record(join(session.dir, "moves.jsonl"), { at: Date.now(), name, ...found });
  console.log(`${name} ${JSON.stringify(found).slice(0, 2_500)}`);
}

/** Runs the repository's own program that moves a session. It asks with --check first, as the guide says. */
async function moves(session: NativeSession, services: Services, to: "native" | "legacy", hasRoles: boolean): Promise<{ readonly moving: Promise<Ran & { readonly tookMs: number }> }> {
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

/**
 * A message waits behind a turn for the whole move, and one more is sent in the move. Each comes to stand in `sent`, and a message that Envoy
 * refused in `refused`.
 */
async function movesWithOneWaiting(session: NativeSession, services: Services, to: "native" | "legacy", role: Role | undefined, sent: string[], refused: string[]): Promise<void> {
  const { relay } = session;
  const goesOn = await session.heldTurn();
  const waiting = marker(`waits-at-the-move-to-${to}`);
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
    const waitedToTheEnd = (await seen()) === 0;
    note(session, `native-moved-to-${to}`, { ...end, waitedToTheEnd });
    assert.equal(end.code, 0, `The move to ${to} did not end well: ${JSON.stringify(end).slice(0, 2_500)}`);
    assert(!/place: +unknown|may be missing|nobody knows|stays behind/.test(end.out), `The move to ${to} lost something: ${end.out}`);
    if (!wasInTheMove) throw new Refusal(`The move to ${to} had ended before the message that should come in it: ${JSON.stringify(end).slice(0, 600)}`);
    if (!waitedToTheEnd) throw new Refusal(`The message did not wait behind the turn for the whole move to ${to}`);
    sent.push(waiting);
    if ("answer" in taken) sent.push(during);
    else refused.push(during);
    if (toTheRole !== undefined && "answer" in toTheRole) sent.push(toTheRole.answer.words);
  } finally {
    goesOn();
  }
}

/** Dispatch's page shows a turn: it runs, the model's words come, and it ends. Dispatch's own history then has what the person asked. */
async function liveView(session: NativeSession, side: "relay" | "native", path: string, hasTwoSets: boolean): Promise<void> {
  const { relay, rig } = session;
  const from = relay.turns.length;
  const unwatch = relay.watchTurns(session.id());
  // With two sets of servers a frame says by its server which path the program is on. Frames on the other set would mean that it never left.
  const framesOn = (isOnNative: boolean): readonly Json[] => relay.turns.slice(from).filter((row) => row.session === session.id() && row.isOnNative === isOnNative).map(({ frame }) => frame);
  const isOnNative = side === "native" && hasTwoSets;
  const mine = (): readonly Json[] => framesOn(isOnNative);
  const seen = (): string => JSON.stringify(mine()).slice(0, 1_200);
  let goesOn = (): void => undefined;
  try {
    goesOn = await session.heldTurn();
    await until(`the live view on ${path} to show a running turn`, () => (mine().findLast(({ kind }) => kind === "turn")?.running === true ? true : undefined), 90_000, seen);
    goesOn();
    await until(`the live view on ${path} to show the end of the turn`, () => (mine().findLast(({ kind }) => kind === "turn")?.running === false ? true : undefined), 90_000, seen);
    const words = marker("a-person-asks-before-dispatch-reads");
    await session.prompt(words);
    const history = await until(
      `Dispatch to read the conversation on ${path}`,
      async () => {
        const response = await fetch(`${rig.dispatch}/api/v1/agents/${session.id()}/stream/history`, { headers: { "X-Dispatch-User": "host-records-proof" }, signal: AbortSignal.timeout(30_000) });
        const text = await response.text();
        return response.status === 200 && text.includes(words) ? text.length : undefined;
      },
      90_000
    );
    const found = { path, onTheOtherServers: framesOn(!isOnNative).length, kinds: [...new Set(mine().map(({ kind }) => kind))], words: mine().filter((frame) => JSON.stringify(frame).includes(SAID_BY_THE_MODEL)).length, history };
    note(session, "native-live-view", found);
    assert(found.words > 0, `The live view on ${path} does not show the model's words`);
    assert.equal(found.onTheOtherServers, 0, `The program still shows its turns on the other path's servers: ${path}`);
  } finally {
    goesOn();
    unwatch();
  }
}

/** The relay alone brings the message. */
async function comesByTheRelay(session: NativeSession, words: string): Promise<void> {
  const afterMs = await shows(session, words, AFTER_A_MOVE_MS);
  const frames = relayFrames(session, [session.id()], [words]);
  const isSettled = await session.relay.settled(session.id(), words).then(() => true, () => false);
  const copies = await (await storesOf(session)).copies(words).then((found) => found.length, () => null);
  note(session, "native-relay-arrival", { words, afterMs, relayFrames: frames, isSettled, copies });
  assert(frames > 0 && isSettled, `The session did not take ${words} from the relay: ${frames} frames, answered: ${isSettled}`);
  assert.equal(copies ?? 0, 0, `A mailbox of native also holds ${words}`);
}

/** The session's own mailbox alone brings the message. */
async function comesByTheMailbox(session: NativeSession, words: string): Promise<void> {
  const afterMs = await shows(session, words, AFTER_A_MOVE_MS);
  const copies = (await (await storesOf(session)).copies(words)).length;
  const frames = relayFrames(session, [session.id()], [words]);
  note(session, "native-mailbox-arrival", { words, afterMs, copies, relayFrames: frames });
  assert(copies > 0 && frames === 0, `The mailbox alone did not bring ${words}: ${copies} copies and ${frames} frames of the relay`);
}

const isOnTheRelay = (session: NativeSession): Promise<true> =>
  until("the relay to know the session", async () => ((await fetch(`${session.rig.listener}/v1/registry/${session.id()}`, { signal: AbortSignal.timeout(10_000) })).status === 200 ? true : undefined), 180_000, session.log);

/** One direct message, one on the followed topic, one of a person and, with a role, one to it. */
async function eachKind(session: NativeSession, issue: string, role: Role | undefined, label: string, comes: (session: NativeSession, words: string) => Promise<void>, sent: string[]): Promise<void> {
  const direct = marker(`direct-${label}`);
  await session.relay.agent(session.id(), direct);
  await comes(session, direct);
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

/**
 * A running session goes from the relay to native and back, each time with one message waiting. Where one set of servers serves both paths it
 * holds a role all the time; the role service takes one set. Each message shows once, and the live view works on both paths.
 */
export async function movesThereAndBack(session: NativeSession): Promise<void> {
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
  await movesWithOneWaiting(session, services, "native", role, sent, refused);
  await eachKind(session, issue, role, "on-native", comesByTheMailbox, sent);
  await liveView(session, "native", "native", !hasRoles);

  await movesWithOneWaiting(session, services, "legacy", role, sent, refused);
  if (hasRoles) await rolesTo(services, "listener");
  await eachKind(session, issue, role, "back-on-the-relay", comesByTheRelay, sent);
  await liveView(session, "relay", "the relay after the way back", !hasRoles);

  await Bun.sleep(LATE_COPY_MS);
  await asks(session);
  await session.capture("final-native");
  const countsOf = async (all: readonly string[]): Promise<Record<string, number>> => Object.fromEntries(await Promise.all(all.map(async (words) => [words, await rowsWith(session, session.id(), words)] as const)));
  const said = await told(session);
  const found = { hasRoles, counts: await countsOf(sent), refused: await countsOf(refused), unread: sent.filter((words) => session.requests(words) === 0), told: said };
  note(session, "native-there-and-back", found);
  if (relay.failure) throw relay.failure;
  assert.deepEqual(Object.entries(found.counts).filter(([, count]) => count !== 1), [], "A message does not show once over the two moves");
  assert.deepEqual(Object.values(found.refused).filter((count) => count > 1), [], "A message that Envoy refused shows more than once");
  assert.deepEqual(found.unread, [], "No request to the model holds a message that the conversation shows");
  assert.deepEqual(lossesIn(ANY_LOSS, said), [], "The agent is told of a loss although nothing was lost");
}

/** A private project is taken from the agent while one of its messages waits behind a running turn. The message never shows, also not after a start. */
export async function losesAProject(session: NativeSession): Promise<void> {
  const services = servicesOf(session);
  const { relay } = session;
  if (!(process.env.HOST_RECORDS_AGENT_PROJECTS ?? "").split(",").includes("PRIV")) throw new Refusal("This case needs HOST_RECORDS_AGENT_PROJECTS=NAT,PRIV");
  await session.begin();
  const project = await losesProject(session, services);
  const open = await follows(session);
  await session.prompt(`HOST-RECORDS-FOLLOW:${project.topic}`);
  const stores = await storesOf(session);
  await until("the list to name the private topic", async () => ((await stores.list())?.includes(project.issue) ? true : undefined), 120_000, session.log);
  const allowed = marker("private-while-allowed");
  await relay.commentIssue(project.issue, allowed);
  await shows(session, allowed, 180_000).catch((error: unknown) => {
    throw new Refusal(`The agent gets no message of the private project while it has it, so its absence later proves nothing: ${String(error).slice(0, 900)}`);
  });
  const goesOn = await session.heldTurn();
  const waits = marker("private-and-waiting");
  const beside = marker("open-and-waiting");
  let toldMs: number | null = null;
  try {
    await relay.commentIssue(project.issue, waits);
    await inTheMailbox(stores, waits);
    await relay.commentIssue(open, beside);
    await inTheMailbox(stores, beside);
    await Bun.sleep(REACHES_MS);
    const before = { rows: [await rowsWith(session, session.id(), waits), await rowsWith(session, session.id(), beside)], asked: session.requests(waits) };
    const queued = await session.held?.(waits).catch(String);
    note(session, "native-held-by-the-host", { queued: queued ?? "not read on this host" });
    if (before.rows.some((count) => count > 0) || before.asked > 0) throw new Refusal(`A message does not wait behind the turn: ${JSON.stringify(before)}`);
    toldMs = await project.isTaken(async () => `${JSON.stringify(await session.records(session.id()))}${(await session.rows(session.id())).join("")}${((await session.heldLines?.(session.id())) ?? []).join("")}`, session.log);
    if ((await rowsWith(session, session.id(), beside)) > 0) throw new Refusal("The turn ended before the host heard of the loss, so the message did not wait for it");
  } finally {
    goesOn();
  }
  note(session, "native-project-taken", { toldMs });
  if (toldMs === null) throw new Refusal("The host never heard that the project is gone, while the turn still held the message back");
  await shows(session, beside, 300_000);
  const late = marker("private-and-late");
  await relay.commentIssue(project.issue, late);
  await until("the log to hold the later private message", async () => ((await stores.entries("ENVOY_NOTIFICATIONS", late).catch(() => [])).length > 0 ? true : undefined), 120_000);
  const later = marker("open-and-later");
  await relay.commentIssue(open, later);
  await shows(session, later, 180_000);
  await Bun.sleep(LATE_COPY_MS);
  await session.kill();
  await session.resume();
  const last = marker("open-after-one-more-start");
  await relay.commentIssue(open, last);
  await shows(session, last, AFTER_A_MOVE_MS);
  await Bun.sleep(LATE_COPY_MS);
  await asks(session);
  await session.capture("final-native");
  const all = [allowed, waits, beside, late, later, last];
  const counts = Object.fromEntries(await Promise.all(all.map(async (words) => [words, await rowsWith(session, session.id(), words)] as const)));
  const lines = (await session.rows(session.id())).join("\n").split("can no longer see project PRIV").length - 1;
  const found = { toldMs, lines, counts, asked: { waits: session.requests(waits), late: session.requests(late) }, lineIsRead: session.requests("can no longer see project PRIV") > 0 };
  note(session, "native-lost-project", found);
  if (relay.failure) throw relay.failure;
  assert.deepEqual(counts, { [allowed]: 1, [waits]: 0, [beside]: 1, [late]: 0, [later]: 1, [last]: 1 }, "A private message shows after the project was taken away, or another one does not show once");
  assert.deepEqual(found.asked, { waits: 0, late: 0 }, "The model read a private message after the project was taken away");
  assert.equal(lines, 1, `The conversation says ${lines} times that the project is gone`);
  assert(found.lineIsRead, "No request to the model holds the line that the project is gone");
}
