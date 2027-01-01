import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import type { ListenerGate } from "./host-records-listener-gate";
import type { Relay } from "./host-records-relay-wire";
import { type MovingSession, Roles, soon, takesRole } from "./host-records-role-moves";
import { type Json, record, Refusal } from "./host-records-runtime";

/** The plugin renews its claim every 90 s, and reads then that another session has the role. */
const TOLD_MS = 240_000;
/** Before the first heartbeat of a session that comes back. */
const TOLD_AT_THE_START_MS = 60_000;
const HEARTBEATS_MS = 300_000;
const BETWEEN_HEARTBEATS_MS = 60_000;
const QUIET_MS = 6_000;

/** An open session. */
export type OpenSession = Pick<MovingSession, "session" | "takes" | "shown" | "rows" | "leave" | "comeBack">;

export interface TwoSessions {
  readonly relay: Relay;
  readonly gate: ListenerGate;
  readonly dir: string;
  /** Has a role until the other one takes it. Only this one reaches the listener through `gate`. */
  readonly first: OpenSession;
  readonly second: OpenSession;
  /** What the model was sent by the session whose conversation holds `mark`. */
  requestsWith(mark: string): readonly unknown[];
  /** On Oh My Pi, the notice waits in the session and wakes nobody: the agent reads it with the next mail. A loss while the session is closed stays untold there. */
  readonly isReadWithTheNextMail?: boolean;
}

interface Notice {
  readonly role: string;
  readonly holder: string;
  /** Claude Code can have taken the notice as a note that no request carried yet. The plugin then quotes it in a prompt of its own. */
  readonly isQuoted: boolean;
}

const textsIn = (value: unknown): string[] => {
  if (typeof value === "string") return [value];
  return value === null || typeof value !== "object" ? [] : Object.values(value).flatMap(textsIn);
};

/** Each notice in a request that the session has lost a role. */
export const noticesOfALostRole = (request: unknown): Notice[] =>
  textsIn(request).flatMap((text) =>
    [...text.matchAll(/This session no longer has the role ([^:"\\]+): ([^\s"\\]+) holds it/g)].map(([, role, holder]) => ({
      role: role!,
      holder: holder!,
      isQuoted: text.includes("An Envoy message delivered to this session, which nobody here typed:"),
    }))
  );

/** Whether a prompt that the row typed at the session's start stands last in the request. */
const endsInTheStartPrompt = (request: unknown): boolean => {
  const { input } = request as Json;
  const turns: unknown = input?.messages ?? input;
  return Array.isArray(turns) && JSON.stringify(turns.at(-1)).includes("HOST-RECORDS-START-");
};

const roleNamed = (what: string): string => `a-role-${what}-${randomUUID().slice(0, 8)}`;

/** The times at which the listener heard the session's next `count` heartbeats. */
export async function heartbeatsOf(listener: string, session: string, count: number): Promise<number[]> {
  const lastSeen = async (): Promise<number | undefined> => {
    const answer = await fetch(`${listener}/v1/registry/${session}`, { signal: AbortSignal.timeout(10_000) });
    return answer.ok ? ((await answer.json()) as Json).last_seen : undefined;
  };
  const heard: number[] = [];
  let last = await lastSeen();
  await soon(async () => {
    const now = await lastSeen();
    // Another request of the session can renew its entry too, so only times that lie far enough apart count.
    if (now !== undefined && (last === undefined || now - last >= BETWEEN_HEARTBEATS_MS)) {
      if (last !== undefined) heard.push(now);
      last = now;
    }
    return heard.length >= count;
  }, HEARTBEATS_MS);
  return heard;
}

/** One of the two sessions, with what its own agent was sent. */
class Side {
  private constructor(
    private readonly two: TwoSessions,
    readonly open: OpenSession,
    readonly roles: Roles<MovingSession>,
    private readonly mark: string
  ) {}
  static async of(two: TwoSessions, open: OpenSession, name: string): Promise<Side> {
    const mark = `HOST-RECORDS-${name}-${randomUUID()}`;
    await two.relay.publish(open.session, mark);
    await open.shown(mark);
    const roles = new Roles<MovingSession>({
      ...open,
      relay: two.relay,
      gate: two.gate,
      dir: two.dir,
      asksFor: open.takes,
      requests: () => two.requestsWith(mark),
    });
    return new Side(two, open, roles, mark);
  }
  /** The requests of this session that hold `words` and a notice about `role`, each with its notices. */
  told(role: string, words = this.mark): { request: unknown; notices: Notice[] }[] {
    return this.two
      .requestsWith(words)
      .filter((request) => words === this.mark || JSON.stringify(request).includes(this.mark))
      .map((request) => ({ request, notices: noticesOfALostRole(request).filter((each) => each.role.endsWith(role)) }))
      .filter(({ notices }) => notices.length > 0);
  }
  /** The most that one request holds of the notice about `role`: as it came, and quoted. */
  most(role: string, words = this.mark): { itself: number; quotes: number } {
    const told = this.told(role, words);
    const count = (isQuoted: boolean): number =>
      Math.max(0, ...told.map(({ notices }) => notices.filter((each) => each.isQuoted === isQuoted).length));
    return { itself: count(false), quotes: count(true) };
  }
  /** Whether the session's own conversation holds the notice, read or not. */
  async holdsNotice(role: string, holder: string): Promise<boolean> {
    return (await this.open.rows(`${role}: ${holder} holds it`)) > 0;
  }
  /** Mail to the session itself, once it had its time to show. */
  async ownMail(name: string): Promise<{ words: string; rows: number }> {
    const words = `HOST-RECORDS-${name}-${randomUUID()}`;
    await this.two.relay.publish(this.open.session, words);
    return { words, rows: await this.roles.rowsOf(words) };
  }
}

type Note = (part: string, seen: Json) => void;

/** The other session's agent takes the role by `envoy_role_set`. */
async function takesIt(first: Side, second: Side, role: string): Promise<number> {
  const { answer, isHeld } = await second.roles.take(role);
  if (isHeld) return Date.now();
  const holder = await second.roles.holder(role);
  assert.notEqual(holder, first.open.session, `The role stays with the session that had it, though another one took it: ${answer}`);
  throw new Refusal(`The other session did not get the role ${role}, which ${holder} has: ${answer}`);
}

/** How often each of the two sessions shows a post to the role. */
async function rowsOfBoth(first: Side, second: Side, words: string): Promise<{ first: number; second: number }> {
  const ofTheSecond = await second.roles.rowsOf(words);
  return { first: await first.open.rows(words), second: ofTheSecond };
}

function judge(second: Side, seen: Json): void {
  const said = JSON.stringify(seen);
  assert(seen.toldAfterMs !== null, `The agent does not hear in time that another session has its role: ${said}`);
  assert.equal(seen.notice?.holder, second.open.session, `The notice does not name the session that has the role: ${said}`);
  for (const [when, { itself, quotes }] of Object.entries(seen.notices as Record<string, { itself: number; quotes: number }>))
    assert(
      itself <= 1 && quotes <= 1 && itself + quotes >= 1,
      `The agent reads the notice ${itself} times, and quoted ${quotes} times (${when}): ${said}`
    );
  assert.equal(seen.noticesToTheOther, 0, `The session that took the role hears that it lost it: ${said}`);
  for (const [when, rows] of Object.entries(seen.posts as Record<string, { first: number; second: number }>))
    assert.deepEqual(rows, { first: 0, second: 1 }, `A post to the role did not come once to its new holder alone (${when}): ${said}`);
  for (const [when, rows] of Object.entries(seen.ownMail as Record<string, number>))
    assert.equal(rows, 1, `The session does not take its own mail once (${when}): ${said}`);
  for (const [when, holder] of Object.entries(seen.holders as Record<string, string | null>))
    assert.equal(holder, second.open.session, `The role did not stay with the session that took it (${when}): ${said}`);
}

/** The first session learns of it at a heartbeat: no prompt and no tool call stands behind the notice. */
async function takenWhileItRuns(two: TwoSessions, first: Side, second: Side, note: Note): Promise<void> {
  const role = roleNamed("taken-while-it-runs");
  await first.roles.startsWith(role);
  await first.open.shown(await first.roles.post(role, "before-it-is-taken"));
  const from = two.gate.roleCalls.length;
  const takenAt = await takesIt(first, second, role);
  const atOnce = await first.roles.post(role, "at-once");
  const isTold = await soon(
    () => (two.isReadWithTheNextMail ? first.holdsNotice(role, second.open.session) : first.told(role).length > 0),
    TOLD_MS
  );
  const toldAfterMs = isTold ? Date.now() - takenAt : null;
  let withTheNextMail: Json | null = null;
  if (two.isReadWithTheNextMail) {
    await Bun.sleep(QUIET_MS);
    const isReadBefore = first.told(role).length > 0;
    const next = await first.ownMail("that-wakes-the-agent");
    withTheNextMail = { isReadBefore, rows: next.rows, ...first.most(role, next.words) };
  }
  const posts: Json = { atOnce: await rowsOfBoth(first, second, atOnce) };
  posts.afterTheNotice = await rowsOfBoth(first, second, await first.roles.post(role, "after-the-notice"));
  const heartbeats = await heartbeatsOf(two.relay.rig.listener, first.open.session, 2);
  const later = await first.ownMail("after-two-heartbeats");
  const holders: Json = { afterTwoHeartbeats: (await first.roles.holder(role)) ?? null };
  await first.open.leave();
  await first.open.comeBack();
  const heartbeatsOnceBack = await heartbeatsOf(two.relay.rig.listener, first.open.session, 1);
  const back = await first.ownMail("after-the-restart");
  holders.afterTheRestart = (await first.roles.holder(role)) ?? null;
  const seen = {
    role,
    sessions: { first: first.open.session, second: second.open.session },
    toldAfterMs,
    withTheNextMail,
    notice: first.told(role)[0]?.notices[0] ?? null,
    notices: {
      afterTwoHeartbeats: first.most(role, later.words),
      afterTheRestart: first.most(role, back.words),
    },
    noticesToTheOther: second.told(role).length,
    heartbeatsAfterMs: heartbeats.map((at) => at - takenAt),
    heartbeatsOnceBack: heartbeatsOnceBack.length,
    posts,
    ownMail: { afterTwoHeartbeats: later.rows, afterTheRestart: back.rows },
    holders,
    claims: two.gate.roleCalls
      .slice(from)
      .filter((call) => takesRole(call, role))
      .map(({ at, status }) => ({ afterMs: at - takenAt, status: status ?? null })),
  };
  note("while-it-runs", seen);
  judge(second, seen);
  if (withTheNextMail !== null)
    assert.deepEqual(
      { isReadBefore: withTheNextMail.isReadBefore, rows: withTheNextMail.rows, itself: withTheNextMail.itself },
      { isReadBefore: false, rows: 1, itself: 1 },
      `The agent does not read the notice once, with its next mail: ${JSON.stringify(seen)}`
    );
  if (heartbeats.length < 2 || heartbeatsOnceBack.length < 1)
    throw new Refusal(`The listener heard too few heartbeats after the notice: ${JSON.stringify(seen)}`);
  if (!seen.claims.some(({ status }) => status === 409))
    throw new Refusal(`No heartbeat of the session was refused the role: ${JSON.stringify(seen)}`);
}

/** The first session is closed at that time, and learns of it when it comes back. */
async function takenWhileItIsClosed(two: TwoSessions, first: Side, second: Side, note: Note): Promise<void> {
  const role = roleNamed("taken-while-it-is-closed");
  await first.roles.startsWith(role);
  await first.open.shown(await first.roles.post(role, "before-it-closes"));
  await first.open.leave();
  await takesIt(first, second, role);
  const from = two.gate.roleCalls.length;
  await first.open.comeBack();
  const backAt = Date.now();
  const isTold = await soon(() => first.told(role).length > 0, TOLD_AT_THE_START_MS);
  const toldAfterMs = isTold ? Date.now() - backAt : null;
  await Bun.sleep(QUIET_MS);
  const posts = { afterTheNotice: await rowsOfBoth(first, second, await first.roles.post(role, "after-the-notice")) };
  const later = await first.ownMail("after-it-came-back");
  const seen = {
    role,
    sessions: { first: first.open.session, second: second.open.session },
    toldAfterMs,
    notice: first.told(role)[0]?.notices[0] ?? null,
    notices: { afterItCameBack: first.most(role, later.words) },
    cameWithTheStartPrompt: isTold ? endsInTheStartPrompt(first.told(role)[0]!.request) : null,
    noticesToTheOther: second.told(role).length,
    posts,
    ownMail: { afterItCameBack: later.rows },
    holders: { afterItCameBack: (await first.roles.holder(role)) ?? null },
    claims: two.gate.roleCalls
      .slice(from)
      .filter((call) => takesRole(call, role))
      .map(({ at, status }) => ({ afterMs: at - backAt, status: status ?? null })),
  };
  note("while-it-is-closed", seen);
  judge(second, seen);
}

/** Another session takes the role of a session by `envoy_role_set`. The agent that lost it hears that once. */
export async function roleTaken(two: TwoSessions): Promise<void> {
  const note: Note = (part, seen) => record(join(two.dir, "role-taken.jsonl"), { at: Date.now(), part, ...seen });
  const first = await Side.of(two, two.first, "of-the-first-session");
  const second = await Side.of(two, two.second, "of-the-second-session");
  const errors: { part: string; error: unknown }[] = [];
  for (const [part, run] of [
    ["while-it-runs", takenWhileItRuns],
    ["while-it-is-closed", takenWhileItIsClosed],
  ] as const) {
    if (part === "while-it-is-closed" && two.isReadWithTheNextMail) {
      note(part, { isRun: false });
      continue;
    }
    try {
      await run(two, first, second, note);
    } catch (error) {
      errors.push({ part, error });
    }
  }
  const told = (each: typeof errors): string =>
    each.map(({ part, error }) => `${part}: ${error instanceof Error ? error.message : String(error)}`).join("\n");
  const failures = errors.filter(({ error }) => !(error instanceof Refusal));
  if (failures.length > 0) assert.fail(told([...failures, ...errors.filter((each) => !failures.includes(each))]));
  if (errors.length > 0) throw new Refusal(told(errors));
}
