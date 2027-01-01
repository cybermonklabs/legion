import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import type { ListenerGate, RoleCall } from "./host-records-listener-gate";
import type { Relay } from "./host-records-relay-wire";
import { type Json, record, Refusal } from "./host-records-runtime";

const CLAIMED_MS = 60_000;
const SETTLES_MS = 120_000;
/** The listener refuses the next process of the same session until the dead one has renewed its claim for 5 minutes no more. */
const TAKES_AGAIN_MS = 345_000;
const LEAVES_MS = 20_000;
const SHOWS_MS = 60_000;
const ANSWERS_MS = 60_000;
const QUIET_MS = 6_000;

/** A session of Claude Code or Codex whose way to the listener goes through `gate`. */
export interface MovingSession {
  readonly relay: Relay;
  readonly gate: ListenerGate;
  readonly session: string;
  readonly dir: string;
  /** Has the agent call `envoy_role_set`, and waits for the turn's end. */
  takes(role: string): Promise<unknown>;
  /** The same, without a wait for the turn's end. */
  asksFor(role: string): Promise<unknown>;
  shown(words: string): Promise<unknown>;
  rows(words: string): Promise<number>;
  /** What the model was sent, from which the row reads the tool's answer. */
  requests(): readonly unknown[];
  leave(): Promise<void>;
  comeBack(): Promise<void>;
}

/** The three moments of a move at which the process dies. */
const CUTS = ["before-the-claim", "before-its-answer", "before-the-older-role-is-given-back"] as const;

/** A read that fails, such as a slow answer of the listener, counts as not yet. */
export async function soon(read: () => boolean | Promise<boolean>, ms: number): Promise<boolean> {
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

const named = (what: string): string => `host-records-${what}-${randomUUID().slice(0, 8)}`;

interface ToolResult {
  readonly id: string;
  readonly said: string;
}

/** Claude Code's search for a tool answers with the tool's name, before the agent calls it. */
const isOfACall = ({ said }: ToolResult): boolean => !said.startsWith('[{"type":"tool_reference"');

/** Each result of a tool in the requests, in their order. Claude Code and Codex name it differently. */
function toolResults(value: unknown): ToolResult[] {
  if (value === null || typeof value !== "object") return [];
  const { type, content, output, tool_use_id, call_id } = value as Json;
  if (type === "tool_result") return [{ id: String(tool_use_id), said: JSON.stringify(content) }].filter(isOfACall);
  if (type === "function_call_output" || type === "custom_tool_call_output")
    return [{ id: String(call_id), said: JSON.stringify(output) }];
  return Object.values(value).flatMap(toolResults);
}

/** The role that an answer of the tool names as given back. The answer can stand in a string inside another string. */
const releasedIn = (answer: string): string | null =>
  /released\\*"\s*:\s*\\*"([^"\\]+)/.exec(answer)?.[1] ?? null;

export class Roles<Host extends Omit<MovingSession, "asksFor">> {
  /** Each role that the session asked for. */
  readonly asked = new Set<string>();
  constructor(readonly host: Host) {}
  async holder(role: string): Promise<string | undefined> {
    const answer = await fetch(`${this.host.relay.rig.listener}/v1/roles/${role}`, {
      signal: AbortSignal.timeout(10_000),
    }).catch((error: unknown) => {
      throw new Refusal(`GET /v1/roles/${role}: ${error}`);
    });
    if (answer.status === 404) return undefined;
    if (!answer.ok) throw new Refusal(`GET /v1/roles/${role}: HTTP ${answer.status}`);
    return ((await answer.json()) as Json).holder || undefined;
  }
  async has(role: string): Promise<boolean> {
    return (await this.holder(role)) === this.host.session;
  }
  /** Posts to the role, whoever has it, and returns the words. */
  async post(role: string, name: string): Promise<string> {
    const words = `HOST-RECORDS-ROLE-${name}-${randomUUID()}`;
    await this.host.relay.post(this.host.relay.rig.listener, "/v1/messages/publish", {
      source: "agent",
      source_session: "host-records-driver",
      topic: `notifications.role.${role}`,
      message: words,
      idempotency_key: randomUUID(),
    });
    return words;
  }
  /** Has the agent ask for the role, and returns the tool's answer to that call alone. A later request repeats each older answer. */
  async ask(role: string): Promise<string> {
    // Two calls for one role can have one id, so the row counts the results that a request repeats.
    const asked = this.host.requests().length;
    const known = Math.max(0, ...this.host.requests().map((each) => toolResults(each).length));
    this.asked.add(role);
    let answer: string | undefined;
    const isAnswered = (): boolean =>
      (answer ??= this.host
        .requests()
        .slice(asked)
        .map((each) => toolResults(each)[known]?.said)
        .find((said) => said !== undefined)) !== undefined;
    const watching = soon(isAnswered, ANSWERS_MS);
    await this.host.takes(role);
    if (!(await watching)) throw new Refusal(`The agent got no answer from the tool for ${role}`);
    return answer!.slice(0, 1_500);
  }
  async take(role: string): Promise<{ answer: string; released: string | null; isHeld: boolean }> {
    const answer = await this.ask(role);
    const isHeld = await soon(() => this.has(role), CLAIMED_MS);
    return { answer, released: releasedIn(answer), isHeld };
  }
  /** The listener names the session through a kill, so only its answer to the next process shows that the session asked for the role again. */
  async hasAgain(role: string, since: number): Promise<boolean> {
    return soon(
      async () => this.host.gate.roleCalls.some((call) => call.at >= since && takesRole(call, role) && isOk(call)) && (await this.has(role)),
      TAKES_AGAIN_MS
    );
  }
  /** How often a post shows, once it had its time to show and to show again. */
  async rowsOf(words: string): Promise<number> {
    await soon(async () => (await this.host.rows(words)) > 0, SHOWS_MS);
    await Bun.sleep(QUIET_MS);
    return this.host.rows(words);
  }
  async startsWith(role: string): Promise<void> {
    if (!(await this.take(role)).isHeld) throw new Refusal(`The session did not get its first role ${role}`);
  }
}

const isOk = ({ status }: RoleCall): boolean => status !== undefined && status >= 200 && status < 300;
/** The plugin blanks out each secret that it holds, and this rig has one with the value "host-records", which stands in the roles' names. */
const plain = (text: string | null): string | null => text?.replaceAll(/<withheld>|host-records-?/g, "") ?? null;
export const takesRole = (call: RoleCall, role: string): boolean => call.role === role || call.role === `_.${role}`;
const givesBack = ({ topics }: RoleCall, role: string): boolean =>
  topics.some((topic) => topic.replace(/^notifications\./, "").replace(/^role\.(_\.)?/, "") === role);

/** Whether the older role was given back before the listener had said that the session has the new one. */
function wasLeftFirst(
  calls: readonly RoleCall[],
  older: string,
  newer: string,
  saysSo: (call: RoleCall) => boolean = isOk
): boolean {
  const givenAt = calls.find((call) => takesRole(call, newer) && saysSo(call))?.answeredAt;
  return calls.some((call) => givesBack(call, older) && (givenAt === undefined || call.at < givenAt));
}

/** What each part has seen, in one file, and its failures. */
type Note = (part: string, seen: Json) => void;

/** The agent takes one role and then another one. Only the second one is left, also after a restart, and the answer names the first. */
async function moves(roles: Roles<MovingSession>, note: Note): Promise<void> {
  const { host } = roles;
  const [older, newer] = [named("older"), named("newer")];
  const first = await roles.take(older);
  if (!first.isHeld) throw new Refusal(`The session did not get its first role: ${JSON.stringify(first)}`);
  await host.shown(await roles.post(older, "while-it-has-the-older"));
  const from = host.gate.roleCalls.length;
  const second = await roles.take(newer);
  const leftTheOlder = await soon(async () => !(await roles.has(older)), LEAVES_MS);
  await host.shown(await roles.post(newer, "to-the-newer"));
  const toTheOlder = await roles.post(older, "to-the-older").catch((error: unknown) => {
    if (leftTheOlder) return undefined;
    throw error;
  });
  await Bun.sleep(QUIET_MS);
  const isLeftFirst = wasLeftFirst(host.gate.roleCalls.slice(from), older, newer);
  const again = await roles.take(newer);
  await host.leave();
  const leftAt = Date.now();
  await host.comeBack();
  const hasTheNewer = await roles.hasAgain(newer, leftAt);
  await Bun.sleep(QUIET_MS);
  const seen = {
    older,
    newer,
    second,
    leftTheOlder,
    isLeftFirst,
    rowsOfTheOlder: toTheOlder === undefined ? null : await host.rows(toTheOlder),
    again,
    afterARestart: { hasTheNewer, hasTheOlder: await roles.has(older) },
  };
  note("moves", seen);
  assert(second.isHeld, `The session did not get its second role: ${JSON.stringify(seen)}`);
  assert(leftTheOlder, `The session keeps the role that it left: ${JSON.stringify(seen)}`);
  assert(!isLeftFirst, `The session gave its role back before it had the new one: ${JSON.stringify(seen)}`);
  assert(!seen.rowsOfTheOlder, `A post to the role that the session left came to it: ${JSON.stringify(seen)}`);
  assert.equal(plain(second.released), plain(older), `The answer does not name the role that was given back: ${JSON.stringify(seen)}`);
  assert.equal(again.released, null, `Taking the same role again gave one back: ${JSON.stringify(seen)}`);
  assert(
    seen.afterARestart.hasTheNewer && !seen.afterARestart.hasTheOlder,
    `A restart changed which role the session has: ${JSON.stringify(seen)}`
  );
  await host.shown(await roles.post(newer, "after-the-restart"));
}

/** The listener refuses the second role. The session keeps the first one, also after a restart. */
async function refused(roles: Roles<MovingSession>, note: Note): Promise<void> {
  const { host } = roles;
  const [older, newer] = [named("older"), named("other")];
  await roles.startsWith(older);
  const from = host.gate.roleCalls.length;
  host.gate.refusedRole = newer;
  const answer = await roles.ask(newer);
  await Bun.sleep(QUIET_MS);
  const calls = host.gate.roleCalls.slice(from);
  const isRefused = calls.some((call) => takesRole(call, newer) && call.status === 403);
  const isGivenBack = calls.some((call) => givesBack(call, older));
  const keepsTheOlder = await roles.has(older);
  const toTheOlder = await roles.post(older, "after-the-refusal").catch(() => undefined);
  const rowsOfTheOlder = toTheOlder === undefined ? null : await roles.rowsOf(toTheOlder);
  // From here on the listener would give the role, and the session asks for it no more.
  host.gate.refusedRole = undefined;
  await host.leave();
  const leftAt = Date.now();
  await host.comeBack();
  const hasTheOlder = await roles.hasAgain(older, leftAt);
  await Bun.sleep(QUIET_MS);
  const seen = {
    older,
    newer,
    isRefused,
    isGivenBack,
    answer,
    keepsTheOlder,
    rowsOfTheOlder,
    afterARestart: { hasTheOlder, hasTheNewer: await roles.has(newer) },
  };
  note("refused", seen);
  assert(keepsTheOlder && seen.rowsOfTheOlder === 1, `A refused role cost the session the one it had: ${JSON.stringify(seen)}`);
  assert(hasTheOlder, `After a refused role and a restart, the session has not the one it had: ${JSON.stringify(seen)}`);
  assert(!isGivenBack, `The session gave its role back for one that it did not get: ${JSON.stringify(seen)}`);
  assert(
    !seen.afterARestart.hasTheNewer,
    `The session asked again for a role that it was refused: ${JSON.stringify(seen)}`
  );
  const said = answer.replaceAll(older, "").replaceAll(newer, "");
  assert(
    /refus|not (get|have|hold|allow|taken)|no such role|fail|403|error/i.test(said) && !/\bnow (hold|ha[sv])/i.test(said),
    `The agent does not read that it did not get the role: ${JSON.stringify(seen)}`
  );
  if (!isRefused) throw new Refusal(`The session never asked for the second role: ${JSON.stringify(seen)}`);
}

/** The process dies at one moment of the move. After the next start the session has the role it asked for, and not the one before. */
async function diesInTheMove(roles: Roles<MovingSession>, note: Note, cut: (typeof CUTS)[number]): Promise<void> {
  const { host } = roles;
  const { gate } = host;
  const [older, newer] = [named("older"), named("newer")];
  await roles.startsWith(older);
  const from = gate.roleCalls.length;
  const calls = () => gate.roleCalls.slice(from);
  if (cut === "before-the-older-role-is-given-back") gate.hold("gives-back");
  else gate.hold("takes", cut === "before-the-claim" ? "request" : "answer");
  roles.asked.add(newer);
  await host.asksFor(newer);
  const isAtTheCut = await soon(
    () =>
      calls().some((call) =>
        call.held !== undefined &&
        (cut === "before-the-older-role-is-given-back" ? givesBack(call, older) : takesRole(call, newer))
      ),
    CLAIMED_MS
  );
  const atTheKill = { hasTheNewer: await roles.has(newer), hasTheOlder: await roles.has(older) };
  await host.leave();
  gate.drop();
  await Bun.sleep(1_000);
  const killedAt = Date.now();
  await host.comeBack();
  // The listener names the session, and it refuses the claim of the session's next process for minutes. A post must come all the same.
  // The next process gives the older role back once the listener has said that the session has the new one.
  const leaving = soon(async () => !(await roles.has(older)), TAKES_AGAIN_MS + LEAVES_MS).then((hasLeft) =>
    hasLeft ? Date.now() - killedAt : null
  );
  const answersNow = (status: number): boolean =>
    calls().some((call) => call.at >= killedAt && takesRole(call, newer) && call.status === status);
  await soon(() => answersNow(409) || answersNow(200), CLAIMED_MS);
  const early =
    answersNow(409) && !answersNow(200) && (await roles.has(newer))
      ? { at: Date.now(), words: await roles.post(newer, "while-the-claim-is-refused") }
      : undefined;
  const earlyShownAfterMs =
    early !== undefined && (await soon(async () => (await host.rows(early.words)) > 0, SHOWS_MS))
      ? Date.now() - early.at
      : null;
  // The listener can still name the session as the holder from before the kill, so only an answer to its next process counts.
  const hasTheNewer = await roles.hasAgain(newer, killedAt);
  const leftAfterMs = await leaving;
  const leftTheOlder = leftAfterMs !== null;
  const words = hasTheNewer ? await roles.post(newer, "after-the-kill") : undefined;
  const seen = {
    cut,
    older,
    newer,
    isAtTheCut,
    atTheKill,
    hasTheNewer,
    leftTheOlder,
    leftAfterMs,
    gaveItBack: calls().some((call) => (call.at >= killedAt || !atTheKill.hasTheOlder) && givesBack(call, older) && isOk(call)),
    // Where the listener names the session as the holder, its 409 to the next process says that the dead one got the role.
    isLeftFirst:
      wasLeftFirst(calls().filter(({ at }) => at < killedAt), older, newer) ||
      wasLeftFirst(
        calls().filter(({ at }) => at >= killedAt),
        older,
        newer,
        (call) => isOk(call) || (atTheKill.hasTheNewer && call.status === 409)
      ),
    rowsOfTheNewer: words === undefined ? null : await roles.rowsOf(words),
    earlyShownAfterMs,
    rowsWhileTheClaimWasRefused: early === undefined ? null : await roles.rowsOf(early.words),
    refusals: calls().filter((call) => call.at >= killedAt && call.status === 409).length,
    callsAfterTheKill: calls()
      .filter((call) => call.at >= killedAt && call.status !== 409)
      .slice(0, 20)
      .map((call) => ({
        afterMs: call.at - killedAt,
        takes: takesRole(call, newer) ? "newer" : takesRole(call, older) ? "older" : (call.role ?? null),
        givesBackTheOlder: givesBack(call, older),
        status: call.status ?? null,
      })),
  };
  note(cut, seen);
  assert(hasTheNewer, `After a kill in the move, the session has not the role it asked for: ${JSON.stringify(seen)}`);
  assert(
    !seen.isLeftFirst && (!isAtTheCut || atTheKill.hasTheOlder),
    `The session gave its role back before it had the new one: ${JSON.stringify(seen)}`
  );
  assert(
    leftTheOlder && seen.gaveItBack,
    `After a kill in the move, the session does not give back the role that it left: ${JSON.stringify(seen)}`
  );
  assert.equal(seen.rowsOfTheNewer, 1, `A post to the role after the kill did not show once: ${JSON.stringify(seen)}`);
  assert(
    early === undefined || (earlyShownAfterMs !== null && seen.rowsWhileTheClaimWasRefused === 1),
    `A post to the role before the listener gave it to the next process did not show once: ${JSON.stringify(seen)}`
  );
  if (cut !== "before-the-claim" && early === undefined)
    throw new Refusal(`No post went to the role while the listener refused it to the next process: ${JSON.stringify(seen)}`);
  if (!isAtTheCut) throw new Refusal(`The process did not die at its moment of the move: ${JSON.stringify(seen)}`);
  if (atTheKill.hasTheNewer !== (cut !== "before-the-claim"))
    throw new Refusal(`The listener did not stand as the cut needs it: ${JSON.stringify(seen)}`);
}

/** After all moves the session has at most one of all the roles that it asked for. */
async function hasOneRole(roles: Roles<MovingSession>, note: Note): Promise<void> {
  const held = async (): Promise<string[]> => {
    const names: string[] = [];
    for (const role of roles.asked) if (await roles.has(role)) names.push(role);
    return names;
  };
  await soon(async () => (await held()).length <= 1, LEAVES_MS);
  const seen = { asked: roles.asked.size, held: await held() };
  note("at-the-end", seen);
  assert(seen.held.length <= 1, `The session has more than one role: ${JSON.stringify(seen)}`);
}

/** A session has one role: the one that its agent asked for last and got. */
export async function roleMoves(host: MovingSession): Promise<void> {
  const roles = new Roles(host);
  const note: Note = (part, seen) => record(join(host.dir, "role-moves.jsonl"), { at: Date.now(), part, ...seen });
  const errors: { part: string; error: unknown }[] = [];
  const parts: readonly (readonly [string, () => Promise<void>])[] = [
    ["moves", () => moves(roles, note)],
    ["refused", () => refused(roles, note)],
    ...CUTS.map((cut) => [cut, () => diesInTheMove(roles, note, cut)] as const),
    ["at-the-end", () => hasOneRole(roles, note)],
  ];
  for (const [part, run] of parts)
    try {
      await run();
    } catch (error) {
      host.gate.drop();
      errors.push({ part, error });
    }
  const told = (each: typeof errors): string =>
    each.map(({ part, error }) => `${part}: ${error instanceof Error ? error.message : String(error)}`).join("\n");
  const failures = errors.filter(({ error }) => !(error instanceof Refusal));
  if (failures.length > 0) assert.fail(told([...failures, ...errors.filter((each) => !failures.includes(each))]));
  if (errors.length > 0) throw new Refusal(told(errors));
}

/** Legion gave the session its role at its start. The agent asks for another one, reads that Legion's stays, and gets no second role. */
export async function legionRoleStays(host: Omit<MovingSession, "asksFor">, given: string): Promise<void> {
  const roles = new Roles(host);
  if (!(await soon(() => roles.has(given), SETTLES_MS)))
    throw new Refusal(`The session never got the role that Legion gave it: ${given}`);
  await host.shown(await roles.post(given, "before-it-asks"));
  const newer = named("newer");
  const from = host.gate.roleCalls.length;
  const answer = await roles.ask(newer);
  await Bun.sleep(QUIET_MS);
  const calls = (): RoleCall[] => host.gate.roleCalls.slice(from);
  const afterIt = { hasLegions: await roles.has(given), hasTheNewer: (await roles.holder(newer)) !== undefined };
  const words = await roles.post(given, "after-it-asked").catch(() => undefined);
  const rowsOfLegions = words === undefined ? null : await roles.rowsOf(words);
  await host.leave();
  const leftAt = Date.now();
  await host.comeBack();
  const hasLegions = await roles.hasAgain(given, leftAt);
  await Bun.sleep(QUIET_MS);
  const seen = {
    given,
    newer,
    answer,
    isTold: plain(answer)!.includes(plain(`Legion gave this agent the role ${given}, and it stays`)!),
    isAskedFor: calls().some((call) => takesRole(call, newer)),
    isGivenBack: calls().some((call) => givesBack(call, given)),
    afterIt,
    rowsOfLegions,
    afterARestart: { hasLegions, hasTheNewer: (await roles.holder(newer)) !== undefined },
  };
  record(join(host.dir, "legion-role-stays.jsonl"), { at: Date.now(), ...seen });
  assert(afterIt.hasLegions && hasLegions, `The session lost the role that Legion gave it: ${JSON.stringify(seen)}`);
  assert.equal(rowsOfLegions, 1, `A post to Legion's role did not show once: ${JSON.stringify(seen)}`);
  assert(!seen.isGivenBack, `The session gave Legion's role back: ${JSON.stringify(seen)}`);
  assert(
    !seen.isAskedFor && !afterIt.hasTheNewer && !seen.afterARestart.hasTheNewer,
    `The session asked for a second role beside the one that Legion gave it: ${JSON.stringify(seen)}`
  );
  assert(seen.isTold, `The agent does not read that Legion's role stays: ${JSON.stringify(seen)}`);
}
