import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import type { ListenerGate } from "./host-records-listener-gate";
import type { Relay } from "./host-records-relay-wire";
import { type Json, record, Refusal } from "./host-records-runtime";

const CLAIMED_MS = 60_000;
/** The listener lets a dead process's claim go only after it has not heard of it for a while, so a next start may ask for long. */
const SETTLES_MS = 120_000;
const LEAVES_MS = 20_000;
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

async function soon(read: () => boolean | Promise<boolean>, ms: number): Promise<boolean> {
  for (const end = Date.now() + ms; Date.now() < end; await Bun.sleep(200))
    if (await read()) return true;
  return read();
}

const named = (what: string): string => `host-records-${what}-${randomUUID().slice(0, 8)}`;

/** Each result of a tool in the requests, in their order. Claude Code and Codex name it differently. */
function toolResults(value: unknown): string[] {
  if (value === null || typeof value !== "object") return [];
  const { type, content, output } = value as Json;
  if (type === "tool_result") return [JSON.stringify(content)];
  if (type === "function_call_output" || type === "custom_tool_call_output") return [JSON.stringify(output)];
  return Object.values(value).flatMap(toolResults);
}

/** The role that an answer of the tool names as given back. The answer can stand in a string inside another string. */
const releasedIn = (answer: string): string | null =>
  /released\\*"\s*:\s*\\*"([^"\\]+)/.exec(answer)?.[1] ?? null;

class Roles<Host extends Omit<MovingSession, "gate" | "asksFor">> {
  constructor(readonly host: Host) {}
  async holder(role: string): Promise<string | undefined> {
    const answer = await fetch(`${this.host.relay.rig.listener}/v1/roles/${role}`, {
      signal: AbortSignal.timeout(10_000),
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
  /** The tool's answer to the newest call that names the role. */
  answer(role: string, from: number): string {
    return (
      this.host.requests().slice(from).flatMap(toolResults).findLast((each) => each.includes(role)) ?? ""
    );
  }
  async take(role: string): Promise<{ answer: string; released: string | null; isHeld: boolean }> {
    const from = this.host.requests().length;
    await this.host.takes(role);
    const isHeld = await soon(() => this.has(role), CLAIMED_MS);
    await soon(() => this.answer(role, from) !== "", LEAVES_MS);
    const answer = this.answer(role, from);
    return { answer: answer.slice(0, 1_500), released: releasedIn(answer), isHeld };
  }
  async startsWith(role: string): Promise<void> {
    if (!(await this.take(role)).isHeld) throw new Refusal(`The session did not get its first role ${role}`);
  }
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
  const second = await roles.take(newer);
  const leftTheOlder = await soon(async () => !(await roles.has(older)), LEAVES_MS);
  await host.shown(await roles.post(newer, "to-the-newer"));
  const toTheOlder = await roles.post(older, "to-the-older").catch((error: unknown) => {
    if (leftTheOlder) return undefined;
    throw error;
  });
  await Bun.sleep(QUIET_MS);
  const again = await roles.take(newer);
  await host.leave();
  await host.comeBack();
  const hasTheNewer = await soon(() => roles.has(newer), SETTLES_MS);
  await Bun.sleep(QUIET_MS);
  const seen = {
    older,
    newer,
    second,
    leftTheOlder,
    rowsOfTheOlder: toTheOlder === undefined ? null : await host.rows(toTheOlder),
    again,
    afterARestart: { hasTheNewer, hasTheOlder: await roles.has(older) },
  };
  note("moves", seen);
  assert(second.isHeld, `The session did not get its second role: ${JSON.stringify(seen)}`);
  assert(leftTheOlder, `The session keeps the role that it left: ${JSON.stringify(seen)}`);
  assert(!seen.rowsOfTheOlder, `A post to the role that the session left came to it: ${JSON.stringify(seen)}`);
  assert.equal(second.released, older, `The answer does not name the role that was given back: ${JSON.stringify(seen)}`);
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
  const [older, newer] = [named("older"), named("refused")];
  await roles.startsWith(older);
  const from = host.requests().length;
  host.gate.refusedRole = newer;
  await host.takes(newer);
  await Bun.sleep(QUIET_MS);
  const isRefused = host.gate.roleCalls.some(({ role, status }) => role === newer && status === 403);
  const keepsTheOlder = await roles.has(older);
  const toTheOlder = await roles.post(older, "after-the-refusal").catch(() => undefined);
  await Bun.sleep(QUIET_MS);
  await host.leave();
  await host.comeBack();
  const hasTheOlder = await soon(() => roles.has(older), SETTLES_MS);
  await Bun.sleep(QUIET_MS);
  const seen = {
    older,
    newer,
    isRefused,
    answer: roles.answer("", from).slice(0, 800),
    keepsTheOlder,
    rowsOfTheOlder: toTheOlder === undefined ? null : await host.rows(toTheOlder),
    afterARestart: { hasTheOlder, hasTheNewer: await roles.has(newer) },
  };
  host.gate.refusedRole = undefined;
  note("refused", seen);
  assert(keepsTheOlder && seen.rowsOfTheOlder === 1, `A refused role cost the session the one it had: ${JSON.stringify(seen)}`);
  assert(hasTheOlder, `After a refused role and a restart, the session has not the one it had: ${JSON.stringify(seen)}`);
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
  const givesBack = (topics: readonly string[]): boolean =>
    topics.some((topic) => topic === `notifications.role.${older}` || topic === `role.${older}`);
  if (cut === "before-the-older-role-is-given-back") gate.hold("gives-back");
  else gate.hold("takes", cut === "before-the-claim" ? "request" : "answer");
  await host.asksFor(newer);
  const isAtTheCut = await soon(
    () =>
      calls().some(({ role, topics, held }) =>
        cut === "before-the-older-role-is-given-back"
          ? held !== undefined && givesBack(topics)
          : held !== undefined && role === newer
      ),
    CLAIMED_MS
  );
  const atTheKill = { hasTheNewer: await roles.has(newer), hasTheOlder: await roles.has(older) };
  await host.leave();
  gate.drop();
  await Bun.sleep(1_000);
  const killedAt = Date.now();
  await host.comeBack();
  const hasTheNewer = await soon(() => roles.has(newer), SETTLES_MS);
  const leftTheOlder = await soon(async () => !(await roles.has(older)), LEAVES_MS);
  const words = hasTheNewer ? await roles.post(newer, "after-the-kill") : undefined;
  await Bun.sleep(QUIET_MS);
  const seen = {
    cut,
    older,
    newer,
    isAtTheCut,
    atTheKill,
    hasTheNewer,
    leftTheOlder,
    rowsOfTheNewer: words === undefined ? null : await host.rows(words),
    callsAfterTheKill: calls()
      .filter(({ at }) => at >= killedAt)
      .slice(0, 20)
      .map(({ at, role, topics, status }) => ({
        afterMs: at - killedAt,
        takes: role === newer ? "newer" : role === older ? "older" : (role ?? null),
        givesBackTheOlder: givesBack(topics),
        status: status ?? null,
      })),
  };
  note(cut, seen);
  assert(hasTheNewer, `After a kill in the move, the session has not the role it asked for: ${JSON.stringify(seen)}`);
  assert(leftTheOlder, `After a kill in the move, the session has the role that it left, too: ${JSON.stringify(seen)}`);
  assert.equal(seen.rowsOfTheNewer, 1, `A post to the role after the kill did not show once: ${JSON.stringify(seen)}`);
  if (!isAtTheCut) throw new Refusal(`The process did not die at its moment of the move: ${JSON.stringify(seen)}`);
  if (atTheKill.hasTheNewer !== (cut !== "before-the-claim") || !atTheKill.hasTheOlder)
    throw new Refusal(`The listener did not stand as the cut needs it: ${JSON.stringify(seen)}`);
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
export async function legionRoleStays(host: Omit<MovingSession, "gate" | "asksFor">, given: string): Promise<void> {
  const roles = new Roles(host);
  if (!(await soon(() => roles.has(given), SETTLES_MS)))
    throw new Refusal(`The session never got the role that Legion gave it: ${given}`);
  const before = await roles.post(given, "before-it-asks");
  await host.shown(before);
  const newer = named("newer");
  const from = host.requests().length;
  await host.takes(newer);
  await soon(() => roles.answer("", from) !== "", LEAVES_MS);
  await Bun.sleep(QUIET_MS);
  const answer = roles.answer("", from);
  const afterIt = { hasLegions: await roles.has(given), hasTheNewer: (await roles.holder(newer)) !== undefined };
  const words = await roles.post(given, "after-it-asked").catch(() => undefined);
  await Bun.sleep(QUIET_MS);
  await host.leave();
  await host.comeBack();
  const hasLegions = await soon(() => roles.has(given), SETTLES_MS);
  await Bun.sleep(QUIET_MS);
  const seen = {
    given,
    newer,
    answer: answer.slice(0, 1_000),
    isTold: answer.includes(`Legion gave this agent the role ${given}, and it stays`),
    afterIt,
    rowsOfLegions: words === undefined ? null : await host.rows(words),
    afterARestart: { hasLegions, hasTheNewer: (await roles.holder(newer)) !== undefined },
  };
  record(join(host.dir, "legion-role-stays.jsonl"), { at: Date.now(), ...seen });
  assert(afterIt.hasLegions && hasLegions, `The session lost the role that Legion gave it: ${JSON.stringify(seen)}`);
  assert.equal(seen.rowsOfLegions, 1, `A post to Legion's role did not show once: ${JSON.stringify(seen)}`);
  assert(
    !afterIt.hasTheNewer && !seen.afterARestart.hasTheNewer,
    `The session took a second role beside the one that Legion gave it: ${JSON.stringify(seen)}`
  );
  assert(seen.isTold, `The agent does not read that Legion's role stays: ${JSON.stringify(seen)}`);
}
