import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { PiHttpGate } from "./host-records-pi-doors";
import type { PiHost } from "./host-records-pi-host";
import { piTag, teamTopic } from "./host-records-pi-rows";
import { holdPieceWith, type RecordHold } from "./host-records-pi-sql-row-freeze";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { type Json, jsonl, Refusal, record, sideBySide } from "./host-records-runtime";

const CLAIMED_MS = 30_000;
const ROUTED_MS = 20_000;
const SHOWS_MS = 60_000;
const QUIET_MS = 5_000;
const ROW_MS = 15_000;
/** The listener refuses the next process of the same session until the dead one has renewed its claim for 5 minutes no more. */
const CONFIRMS_MS = 345_000;
const CLAIM = "/v1/roles/set";
const LEAVE = "/v1/interests/unsubscribe";
const HELD_BEFORE = [undefined, "another role"] as const;

type AnsweredCut = "append" | "after-append" | "the-answer" | "the-claims-line";
const FOLDERS: Readonly<Record<AnsweredCut, string>> = {
  append: "topics-not-saved",
  "after-append": "topics-saved",
  "the-answer": "answer-on-its-way",
  "the-claims-line": "claim-not-stored",
};

/** A read that fails, such as a slow answer of the listener, counts as not yet. */
async function soon(read: () => boolean | Promise<boolean>, ms: number): Promise<boolean> {
  const isSo = async (): Promise<boolean> => {
    try {
      return await read();
    } catch {
      return false;
    }
  };
  for (const end = Date.now() + ms; Date.now() < end; await Bun.sleep(200)) if (await isSo()) return true;
  return isSo();
}

interface Fate {
  readonly to: string;
  readonly rows: number;
  /** Whether Envoy was told that the message is dealt with. */
  readonly isDone: boolean;
  /** Whether Envoy gave the message to the session after its next start. */
  readonly cameAgain: boolean;
}

/** One session that asks for a role with a topic of its own, behind a gate to the listener. */
class RoleSession {
  readonly role = `host-records-${randomUUID().slice(0, 8)}`;
  readonly topic = teamTopic("role");
  readonly gate: PiHttpGate;
  readonly host: PiHost;
  /** When the process of the last start before this one was dead. */
  startedAt = 0;
  private readonly asks = piTag("asks-for-its-role");
  constructor(
    readonly scenarios: PiScenarios,
    readonly dir: string
  ) {
    this.gate = new PiHttpGate(scenarios.rig.listener, join(dir, "listener-gate.jsonl"));
    this.host = scenarios.pi(dir, {
      listener: this.gate.url,
      environment: { ENVOY_ROLE_TOPICS: JSON.stringify({ [this.role]: [this.topic] }) },
    });
  }
  /** Kills the process and starts the next one, with `between` in the time where none runs. */
  async restart(between: () => Promise<void>): Promise<void> {
    await this.scenarios.restart(this.host, async () => {
      this.startedAt = Date.now();
      await between();
    });
  }
  private calls(): number {
    return this.scenarios.door.calls.filter(({ words }) => String(words).includes(this.asks)).length;
  }
  claims(): Json[] {
    return this.gate.calls.filter(({ path, role }) => path === CLAIM && role === this.role);
  }
  async events(): Promise<Json[]> {
    return jsonl(await this.host.file("events"));
  }
  /** Asks for the role once the session is quiet and `prepare` has run. */
  async ask(prepare: () => Promise<void> | void): Promise<void> {
    const { model, door } = this.scenarios;
    model.hold(this.asks);
    try {
      this.scenarios.tool(this.host, "envoy_role_set", { role: this.role }, this.asks).catch(() => undefined);
      if (!(await soon(() => this.calls() > 0, CLAIMED_MS)))
        throw new Refusal(`The agent did not call the tool: ${door.calls.length} calls`);
      await Bun.sleep(QUIET_MS);
      await prepare();
    } finally {
      model.release(this.asks);
    }
  }
  async isHolder(): Promise<boolean> {
    return (await this.scenarios.holder(this.role)) === this.host.id;
  }
  async hasTopic(): Promise<boolean> {
    return (await this.scenarios.topics(this.host.id)).includes(this.topic);
  }
  async post(to: "role" | "topic", name: string): Promise<string> {
    if (to === "role") return this.postToRole(this.role, name);
    const words = piTag(name);
    await this.scenarios.relay.publish(this.host.id, words, {}, this.topic);
    return words;
  }
  async postToRole(role: string, name: string): Promise<string> {
    const words = piTag(name);
    await this.scenarios.relay.post(this.scenarios.rig.listener, "/v1/messages/publish", {
      source: "agent",
      source_session: "host-records-driver",
      topic: `notifications.role.${role}`,
      message: words,
      idempotency_key: randomUUID(),
    });
    return words;
  }
  private frames(words: string, from = 0): Json[] {
    return this.scenarios.relay.deliveries.slice(from).filter(({ data }) => data.includes(words));
  }
  isOnItsWay(words: string): Promise<boolean> {
    return soon(() => this.frames(words).length > 0, SHOWS_MS);
  }
  async fateOf(to: string, words: string, from: number): Promise<Fate> {
    const { relay } = this.scenarios;
    const isDone = (): boolean =>
      this.frames(words).some((frame) => relay.answers(frame).some(({ data }) => data === "done"));
    const rows = async (): Promise<number> => (await this.scenarios.rows(this.host, words)).length;
    await soon(isDone, SHOWS_MS);
    await soon(async () => (await rows()) > 0, ROW_MS);
    await Bun.sleep(QUIET_MS);
    return { to, rows: await rows(), isDone: isDone(), cameAgain: this.frames(words, from).length > 0 };
  }
  /** The next process gives an older role back only once the listener would give that one to it, too. */
  leavesWithin(): number {
    return Math.max(ROUTED_MS, this.startedAt + CONFIRMS_MS + ROUTED_MS - Date.now());
  }
  /** Whether the session holds its role again, and what became of the posts from then on. One goes while the listener still refuses the role. */
  async afterTheStart(): Promise<{
    readonly isHeld: boolean;
    readonly early: Fate | null;
    readonly later: Fate | null;
    readonly toTheRole: Fate | null;
  }> {
    const answersWith = (code: number): boolean =>
      this.claims().some(({ at, status }) => Number(at) >= this.startedAt && status === code);
    const count = (): number => this.scenarios.relay.deliveries.length;
    await soon(() => answersWith(409) || answersWith(200), CLAIMED_MS);
    let early: Fate | null = null;
    if (answersWith(409) && !answersWith(200) && (await this.isHolder())) {
      const from = count();
      early = await this.fateOf("role", await this.post("role", "while-the-claim-is-refused"), from);
    }
    // The listener can still name the session as the holder from before the kill, so only an answer to its next process counts.
    const isHeld = await soon(
      async () => answersWith(200) && (await this.isHolder()) && (await this.hasTopic()),
      CONFIRMS_MS
    );
    if (!isHeld) return { isHeld, early, later: null, toTheRole: null };
    const from = count();
    const later = await this.fateOf("topic", await this.post("topic", "after-the-start"), from);
    const second = count();
    return { isHeld, early, later, toTheRole: await this.fateOf("role", await this.post("role", "after-the-start-to-the-role"), second) };
  }
  refuseASecondCall(seen: Json): void {
    if (this.calls() > 1)
      throw new Refusal(`The agent asked for the role again by itself: ${JSON.stringify(seen)}`);
  }
}

/** A post that the listener took for the session shows once, also where Envoy never gives it to the session again. */
function judgeShownOnce({ to, rows, isDone, cameAgain }: Fate, seen: Json): void {
  const isKept = rows === 0 && !isDone && !cameAgain;
  assert.equal(rows, 1, `A post on the ${to} that Envoy owed the session did not show once${isKept ? ", and Envoy did not give it to the session again" : ""}: ${JSON.stringify(seen)}`);
}

function judgeAfterTheStart(seen: Json): void {
  for (const fate of [seen.early, seen.later, seen.toTheRole]) if (fate !== null) judgeShownOnce(fate, seen);
}

/**
 * The listener has given the role to the session, and the process dies: while the save after it is held, right after that
 * save, before the listener's answer comes, or while the database does not have the line of the claim yet. Each post that the listener takes for the session shows once at the next
 * start, and the session holds the role again.
 */
async function killedAfterTheClaim(scenarios: PiScenarios, dir: string, cut: AnsweredCut): Promise<void> {
  const session = new RoleSession(scenarios, join(dir, FOLDERS[cut]));
  let line: RecordHold | undefined;
  try {
    await killedAtTheCut(session, cut, {
      get: () => line,
      set: (hold) => {
        line = hold;
      },
    });
  } finally {
    await line?.endConnections().catch(() => undefined);
    await line?.release().catch(() => undefined);
  }
}

interface LineHold {
  readonly get: () => RecordHold | undefined;
  readonly set: (hold: RecordHold | undefined) => void;
}

async function killedAtTheCut(session: RoleSession, cut: AnsweredCut, line: LineHold): Promise<void> {
  const { host, gate, scenarios } = session;
  await host.start();
  let saves = 0;
  await session.ask(async () => {
    saves = (await session.events()).length;
    if (cut === "the-answer") gate.holdAnswer(CLAIM);
    else if (cut === "the-claims-line") line.set(await holdPieceWith(host, ["envoy-role-claim", session.role]));
    else await host.control(cut);
  });
  const isAtTheCut = await soon(async () => {
    const hold = line.get();
    if (hold !== undefined) return hold.isHeld();
    if (cut === "the-answer") return session.claims().some(({ answerHeld }) => answerHeld === true);
    return (await session.events()).slice(saves).some(({ operation }) => operation === cut);
  }, CLAIMED_MS);
  const isHolder = await soon(() => session.isHolder(), ROUTED_MS);
  // The session gives up a request that has no answer after 5 seconds, and the topic comes only after the answer.
  const hasTopic = await soon(() => session.hasTopic(), cut === "the-answer" ? 0 : ROUTED_MS);
  const posts: { to: "role" | "topic"; words: string; isOnItsWay: boolean }[] = [];
  for (const to of ["role", "topic"] as const) {
    if (!(to === "role" ? isHolder : hasTopic)) continue;
    const words = await session.post(to, `owed-to-the-${to}`);
    posts.push({ to, words, isOnItsWay: await session.isOnItsWay(words) });
  }
  const shownBefore: number[] = [];
  for (const { words } of posts) shownBefore.push((await scenarios.rows(host, words)).length);
  const isLineStillHeld = (await line.get()?.isHeld()) ?? null;
  const killedAt = Date.now();
  let deadAt = 0;
  let hasTheLine: boolean | null = null;
  await session.restart(async () => {
    deadAt = Date.now();
    gate.release();
    const hold = line.get();
    if (hold === undefined) return;
    await hold.endConnections();
    if (!(await soon(async () => !(await hold.isHeld()), CLAIMED_MS)))
      throw new Refusal("The insert of the dead process still waits for its lock");
    line.set(undefined);
    await hold.release();
    hasTheLine = (await host.journal())
      .split("\n")
      .some((each) => each.includes('"envoy-role-claim"') && each.includes(session.role));
  });
  const from = scenarios.relay.deliveries.findIndex(({ at }) => Number(at) >= deadAt);
  const owed: Fate[] = [];
  for (const { to, words } of posts) owed.push(await session.fateOf(to, words, from < 0 ? scenarios.relay.deliveries.length : from));
  const seen: Json = {
    at: Date.now(),
    cut,
    isAtTheCut,
    isLineStillHeld,
    hasTheLine,
    isHolder,
    hasTopic,
    shownBefore,
    onTheirWay: posts.map(({ to, isOnItsWay }) => ({ to, isOnItsWay })),
    owed,
    ...(await session.afterTheStart()),
    claimsAfterTheKill: session.claims().filter(({ at }) => at >= deadAt).map(({ status }) => status ?? null),
    gaveUpBeforeTheKill: session.claims().some(({ abortedAt }) => abortedAt !== undefined && abortedAt < killedAt),
  };
  record(join(session.dir, "role-claim-cut.jsonl"), seen);
  for (const fate of owed) judgeShownOnce(fate, seen);
  if (seen.gaveUpBeforeTheKill)
    throw new Refusal(`The session gave up its request before the kill: ${JSON.stringify(seen)}`);
  assert(seen.isHeld, `The session does not hold the role again after the kill: ${JSON.stringify(seen)}`);
  judgeAfterTheStart(seen);
  assert(seen.claimsAfterTheKill.length > 0, `The next start did not ask for the role again: ${JSON.stringify(seen)}`);
  if (!isAtTheCut || !isHolder)
    throw new Refusal(`The process did not die at its cut, with the role given: ${JSON.stringify(seen)}`);
  if (isLineStillHeld === false || hasTheLine === true)
    throw new Refusal(`The line of the claim was saved before the kill: ${JSON.stringify(seen)}`);
  if (shownBefore.some((rows) => rows > 0))
    throw new Refusal(`A post showed before the kill, so the next start is not tested: ${JSON.stringify(seen)}`);
  session.refuseASecondCall(seen);
  if (cut !== "the-answer" && !hasTopic)
    throw new Refusal(`The listener had not the role's topic at the kill, so its start time is not tested: ${JSON.stringify(seen)}`);
}

/** The process dies while its request for a role is on the way. The next start asks for that role again, and gets its posts. */
async function killedBeforeTheClaim(
  scenarios: PiScenarios,
  dir: string,
  heldBefore: (typeof HELD_BEFORE)[number]
): Promise<void> {
  const session = new RoleSession(
    scenarios,
    join(dir, `request-on-its-way${heldBefore === undefined ? "" : "-of-a-second-role"}`)
  );
  const { host, gate } = session;
  const older = `host-records-${randomUUID().slice(0, 8)}`;
  await host.start();
  if (heldBefore !== undefined) {
    await scenarios.takeRole(host, older);
    if (!(await soon(async () => (await host.journal()).includes(`Now holding role: ${older}`), CLAIMED_MS)))
      throw new Refusal("The claim of the older role did not end");
  }
  await session.ask(() => gate.hold(CLAIM));
  const heldClaims = (): Json[] => session.claims().filter(({ held }) => held === true);
  const isAsked = await soon(() => heldClaims().length > 0, CLAIMED_MS);
  let heldAtTheKill: string | undefined;
  let keptTheOlder: boolean | null = null;
  await session.restart(async () => {
    gate.drop();
    await Bun.sleep(1_000);
    heldAtTheKill = await scenarios.holder(session.role);
    if (heldBefore !== undefined) keptTheOlder = (await scenarios.holder(older)) === host.id;
  });
  const seen: Json = {
    at: Date.now(),
    isAsked,
    heldAtTheKill: heldAtTheKill ?? null,
    keptTheOlder,
    isAbandoned: heldClaims().every(({ abandoned }) => abandoned === true),
    ...(await session.afterTheStart()),
    holdsTheOlder: !(await soon(async () => (await scenarios.holder(older)) !== host.id, session.leavesWithin())),
    olderJudgedAfterMs: Date.now() - session.startedAt,
  };
  record(join(session.dir, "role-claim-cut.jsonl"), seen);
  if (!isAsked) throw new Refusal(`The session sent no request: ${JSON.stringify(seen)}`);
  assert(keptTheOlder !== false, `The session gave its role back before it had the new one: ${JSON.stringify(seen)}`);
  assert(seen.isHeld, `After a kill during its request, the session did not ask for the role again: ${JSON.stringify(seen)}`);
  judgeAfterTheStart(seen);
  assert.equal(seen.holdsTheOlder, false, "The session holds the role that it left, too");
  if (heldAtTheKill !== undefined)
    throw new Refusal(`The kill did not come before the listener had the claim: ${JSON.stringify(seen)}`);
  session.refuseASecondCall(seen);
}

/** A session that holds an older role and dies while its request for a second one is on the way. `between` runs before the next start. */
async function killedOnItsWayToASecond(
  scenarios: PiScenarios,
  dir: string,
  between: (session: RoleSession) => Promise<void>
): Promise<{ readonly session: RoleSession; readonly older: string; readonly isAsked: boolean; readonly told: number }> {
  const session = new RoleSession(scenarios, dir);
  const { host, gate } = session;
  const older = `host-records-${randomUUID().slice(0, 8)}`;
  await host.start();
  await scenarios.takeRole(host, older);
  if (!(await soon(async () => (await host.journal()).includes(`Now holding role: ${older}`), CLAIMED_MS)))
    throw new Refusal("The claim of the older role did not end");
  await session.ask(() => gate.hold(CLAIM));
  const isAsked = await soon(() => session.claims().some(({ held }) => held === true), CLAIMED_MS);
  let told = 0;
  await session.restart(async () => {
    gate.drop();
    await Bun.sleep(1_000);
    told = (await scenarios.rows(host, session.role)).length;
    await between(session);
  });
  return { session, older, isAsked, told };
}

async function postToTheRole(session: RoleSession, role: string, name: string): Promise<Fate> {
  const from = session.scenarios.relay.deliveries.length;
  return session.fateOf(name, await session.postToRole(role, name), from);
}

/** Another session takes the second role while the process is dead. The session keeps the older role, and reads that it did not get the other one. */
async function refusedAfterTheKill(scenarios: PiScenarios, dir: string): Promise<void> {
  const place = join(dir, "a-second-role-that-another-took");
  let other: PiHost | undefined;
  const { session, older, isAsked, told } = await killedOnItsWayToASecond(scenarios, place, async ({ role }) => {
    other = scenarios.pi(join(place, "other"));
    try {
      await other.start();
      await scenarios.takeRole(other, role);
    } catch (error) {
      throw new Refusal(`The other session did not get the role: ${error instanceof Error ? error.message : String(error)}`);
    }
  });
  const { host } = session;
  /** The agent reads who has the role. */
  const isTold = await soon(
    async () => (await scenarios.rows(host, session.role)).slice(told).some((row) => JSON.stringify(row).includes(other!.id)),
    SHOWS_MS
  );
  const holdsTheOlder = await soon(async () => (await scenarios.holder(older)) === host.id, ROUTED_MS);
  const isWithTheOther = (await scenarios.holder(session.role)) === other?.id;
  const toTheOlder = await postToTheRole(session, older, "to-the-older");
  const seen: Json = {
    at: Date.now(),
    isAsked,
    told,
    isTold,
    rows: (await scenarios.rows(host, session.role)).map((row) => JSON.stringify(row).slice(0, 600)),
    holdsTheOlder,
    isWithTheOther,
    toTheOlder,
    claimsOfTheSecond: session.claims().map(({ at, status, held }) => ({ at, status: status ?? null, held: held ?? null })),
  };
  record(join(place, "role-claim-cut.jsonl"), seen);
  assert(isWithTheOther, `The next start took the role from the session that has it: ${JSON.stringify(seen)}`);
  assert(holdsTheOlder, `The session lost its older role for one that it did not get: ${JSON.stringify(seen)}`);
  judgeShownOnce(toTheOlder, seen);
  assert(isTold, `The session does not read that another one has the role it asked for: ${JSON.stringify(seen)}`);
  if (!isAsked) throw new Refusal(`The session sent no request: ${JSON.stringify(seen)}`);
  session.refuseASecondCall(seen);
}

/** A second kill comes after the next start got the second role, and before the listener has its word that the older one is free. */
async function killedBeforeItLeaves(scenarios: PiScenarios, dir: string): Promise<void> {
  const place = join(dir, "a-second-kill-before-it-leaves");
  const { session, older, isAsked } = await killedOnItsWayToASecond(scenarios, place, async ({ gate }) =>
    gate.hold(LEAVE)
  );
  const { host, gate } = session;
  const isGiven = await soon(() => session.isHolder(), ROUTED_MS);
  const leaves = (): Json[] =>
    gate.calls.filter(({ path, topics }) => path === LEAVE && topics?.includes(`notifications.role.${older}`) === true);
  const isLeaving = await soon(() => leaves().some(({ held }) => held === true), session.leavesWithin());
  const heldTheOlderAtTheKill = (await scenarios.holder(older)) === host.id;
  await session.restart(async () => {
    gate.drop();
    await Bun.sleep(1_000);
  });
  const seen: Json = {
    at: Date.now(),
    isAsked,
    isGiven,
    isLeaving,
    heldTheOlderAtTheKill,
    ...(await session.afterTheStart()),
    holdsTheOlder: !(await soon(async () => (await scenarios.holder(older)) !== host.id, session.leavesWithin())),
    olderJudgedAfterMs: Date.now() - session.startedAt,
    leaves: leaves().map(({ at, status, held }) => ({ at, status: status ?? null, held: held ?? null })),
  };
  record(join(place, "role-claim-cut.jsonl"), seen);
  assert(seen.isHeld, `The session does not hold its second role after the second kill: ${JSON.stringify(seen)}`);
  judgeAfterTheStart(seen);
  assert.equal(seen.holdsTheOlder, false, `The session holds the role that it left, too: ${JSON.stringify(seen)}`);
  if (!isAsked || !isGiven || !isLeaving || !heldTheOlderAtTheKill)
    throw new Refusal(`The second kill did not come between the new role and the end of the older one: ${JSON.stringify(seen)}`);
  session.refuseASecondCall(seen);
}

/** The control: with no kill, a session that takes a second role leaves the first one at the listener. */
async function movesWithoutAKill(scenarios: PiScenarios, dir: string): Promise<void> {
  const session = new RoleSession(scenarios, join(dir, "a-second-role-without-a-kill"));
  const { host } = session;
  const older = `host-records-${randomUUID().slice(0, 8)}`;
  await host.start();
  await scenarios.takeRole(host, older);
  await session.ask(() => undefined);
  const isHeld = await soon(() => session.isHolder(), ROUTED_MS);
  const leftTheOlder = await soon(async () => (await scenarios.holder(older)) !== host.id, ROUTED_MS);
  const seen: Json = { at: Date.now(), isHeld, leftTheOlder };
  record(join(session.dir, "role-claim-cut.jsonl"), seen);
  assert(isHeld && leftTheOlder, `A move with no kill does not leave the older role: ${JSON.stringify(seen)}`);
}

export async function piRoleClaimCut(scenarios: PiScenarios, dir: string): Promise<void> {
  await sideBySide(
    [
      ...(["append", "after-append", "the-answer"] as const).map(
        (cut) => () => killedAfterTheClaim(scenarios, dir, cut)
      ),
      ...HELD_BEFORE.map((heldBefore) => () => killedBeforeTheClaim(scenarios, dir, heldBefore)),
      () => movesWithoutAKill(scenarios, dir),
      () => refusedAfterTheKill(scenarios, dir),
      () => killedBeforeItLeaves(scenarios, dir),
      ...(process.env.HOST_RECORDS_PI_STORAGE === "sql"
        ? [() => killedAfterTheClaim(scenarios, dir, "the-claims-line")]
        : []),
    ],
    1
  );
}
