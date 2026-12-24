import { beforeAll, describe, expect, spyOn, test } from "bun:test";
import { LISTENER_CALL_ATTEMPTS, SESSION_HEARTBEAT_MS } from "@legion/contracts";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import { Timeline } from "@legion/envoy-client/test/registration-outage";
import { projectRefusal } from "@legion/envoy-client/test/subscribe-answer";
import type { PiApi } from "@legion/pi-shared/pi-types";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { resolveSubagentTopicRelay, type SubagentTopicTarget } from "../src/envoy-session";
import { CONSUMER_STATE_ENTRY, REPLAY_STATE_ENTRY } from "../src/missed-messages";
import { peer } from "./consumer-delivery-session";
import type { EnvoyModule } from "./envoy-module";
import {
  createPi,
  followedTopics,
  sessionContext,
  settle,
  UNRACED_PASS_DEADLINE_MS,
  useExtensionHarness,
  withEnvoyTimings,
} from "./extension-harness";
import {
  claimGranted,
  inRow,
  natsState,
  response,
  responseWithRegistration,
  standInFetch,
  TEST_STREAM_ID,
} from "./listener-stand-in";
import { materializeMainBuild } from "./main-build";
import type { SessionContext, ToolResult } from "./stand-in-host";

/** How the stand-in listener can start a sequence: the left session A's transcript and file, and whether B's transcript records role S. */
export type Start = "plain" | "own" | "holds" | "opened" | "clock" | "removed";
export type ClaimAnswer = "grant" | "409" | "409self";
export type RegistrationAnswer = "200" | "403T" | "403U" | "403V" | "503" | "lost";
export type ReadMode = "known" | "unknown" | "held";

/** One event of a sequence the differential harness runs against both builds. */
export type Event =
  | { readonly kind: "switch"; readonly reason: "fork" | "new" | "resume" | "none" }
  | { readonly kind: "claim"; readonly role: "R" | "S" }
  | { readonly kind: "claimed"; readonly answer: ClaimAnswer }
  | { readonly kind: "hold" }
  | { readonly kind: "answer"; readonly answer: RegistrationAnswer }
  | { readonly kind: "reads"; readonly interest: ReadMode; readonly holder: ReadMode }
  | { readonly kind: "removal"; readonly topic: "T" | "U" }
  | { readonly kind: "child"; readonly topic: "W" | "T" }
  | {
      readonly kind: "frame";
      readonly topic: "T" | "U" | "V" | "W";
      readonly stored: "before" | "between" | "now";
    }
  | { readonly kind: "subscribe" }
  | { readonly kind: "unsubscribe" }
  | { readonly kind: "heartbeat" };

export interface Scenario {
  readonly start: Start;
  readonly bRole: boolean;
  readonly events: readonly Event[];
}

/**
 * What one build did in one step, in the harness's names (A, B, R, S, T, U, V, W, agent(A)): each registration's
 * session and topics, the notices, the active session's follows and the frame's fate. The rest is the context
 * the comparison reads: the active session, the roles the listener granted, the role each transcript records,
 * and whether any request was still held at the listener.
 */
export interface Step {
  readonly event: string;
  readonly registered: string[];
  readonly answered: string[];
  readonly noted: string[];
  follows: readonly string[];
  frame?: string;
  readonly unsubscribed: string[];
  readonly claimed: string[];
  active: string;
  granted: readonly string[];
  recorded: Readonly<Record<string, string>>;
  settled: boolean;
}

export function label(event: Event): string {
  const { kind, ...rest } = event;
  const values = Object.values(rest);
  return values.length === 0 ? kind : `${kind}(${values.join(",")})`;
}

export function describeScenario(scenario: Scenario): string {
  return [
    `start(${scenario.start}${scenario.bRole ? ",B records S" : ""})`,
    ...scenario.events.map(label),
  ].join(" ");
}

function seeded(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let mixed = Math.imul(state ^ (state >>> 15), 1 | state);
    mixed = (mixed + Math.imul(mixed ^ (mixed >>> 7), 61 | mixed)) ^ mixed;
    return ((mixed ^ (mixed >>> 14)) >>> 0) / 4_294_967_296;
  };
}

const MENU: readonly (readonly [number, Event])[] = [
  [3, { kind: "switch", reason: "fork" }],
  [3, { kind: "switch", reason: "new" }],
  [3, { kind: "switch", reason: "resume" }],
  [3, { kind: "switch", reason: "none" }],
  [2, { kind: "claim", role: "R" }],
  [2, { kind: "claim", role: "S" }],
  [1, { kind: "claimed", answer: "grant" }],
  [1, { kind: "claimed", answer: "409" }],
  [1, { kind: "claimed", answer: "409self" }],
  [3, { kind: "hold" }],
  [1, { kind: "answer", answer: "200" }],
  [1, { kind: "answer", answer: "403T" }],
  [1, { kind: "answer", answer: "403U" }],
  [1, { kind: "answer", answer: "403V" }],
  [1, { kind: "answer", answer: "503" }],
  [1, { kind: "answer", answer: "lost" }],
  [1, { kind: "reads", interest: "known", holder: "known" }],
  [1, { kind: "reads", interest: "unknown", holder: "known" }],
  [1, { kind: "reads", interest: "known", holder: "unknown" }],
  [1, { kind: "reads", interest: "held", holder: "known" }],
  [1, { kind: "reads", interest: "known", holder: "held" }],
  [1, { kind: "removal", topic: "T" }],
  [1, { kind: "removal", topic: "U" }],
  [1, { kind: "child", topic: "W" }],
  [1, { kind: "child", topic: "T" }],
  [1, { kind: "frame", topic: "T", stored: "between" }],
  [1, { kind: "frame", topic: "T", stored: "now" }],
  [1, { kind: "frame", topic: "U", stored: "now" }],
  [1, { kind: "frame", topic: "V", stored: "now" }],
  [2, { kind: "subscribe" }],
  [1, { kind: "unsubscribe" }],
  [1, { kind: "heartbeat" }],
];
const STARTS: readonly Start[] = ["plain", "own", "holds", "opened", "clock", "removed"];

/** The sequences a seed draws: up to six events each, and an answer only after a hold it can answer. */
export function generate(seed: number, count: number): Scenario[] {
  const draw = seeded(seed);
  const total = MENU.reduce((sum, [weight]) => sum + weight, 0);
  const pick = (): Event => {
    let left = draw() * total;
    for (const [weight, event] of MENU) {
      left -= weight;
      if (left < 0) return event;
    }
    return MENU[0][1];
  };
  return Array.from({ length: count }, () => {
    const start = STARTS[Math.floor(draw() * STARTS.length)] ?? "plain";
    const bRole = draw() < 0.5;
    const events: Event[] = [];
    let held = false;
    for (let length = 1 + Math.floor(draw() * 6); events.length < length; ) {
      const event = pick();
      if (event.kind === "answer" && !held) continue;
      if (event.kind === "hold") held = true;
      if (event.kind === "answer") held = false;
      events.push(event);
    }
    return { start, bRole, events };
  });
}

const COMPARED = ["registered", "noted", "follows", "frame"] as const;
const ROLE_SUBJECTS: Readonly<Record<string, readonly string[]>> = { R: ["T"], S: ["T", "V"] };

/** A step where the builds differ in something none of the named classes explains. */
export interface Difference {
  readonly at: number;
  readonly event: string;
  readonly field: (typeof COMPARED)[number];
  readonly head: unknown;
  readonly main: unknown;
}

interface Visit {
  readonly active: string;
  readonly switched: boolean;
  readonly lineage: (session: string) => readonly string[];
  readonly leftOpen: (session: string) => ReadonlySet<string>;
}

const chainOf = (continues: ReadonlyMap<string, string>, session: string): string[] => {
  const chain = [session];
  for (let next = continues.get(session); next !== undefined && !chain.includes(next); ) {
    chain.push(next);
    next = continues.get(next);
  }
  return chain;
};

function visits(scenario: Scenario, head: readonly Step[]): Visit[] {
  const known = new Set(["A"]);
  const continues = new Map<string, string>();
  const leftOpen = new Map<string, Set<string>>();
  let active = "A";
  let switched = false;
  return head.map((step, at) => {
    const event = scenario.events[at - 1];
    if (event?.kind === "switch") {
      const from = active;
      const to = from === "A" ? "B" : "A";
      if (event.reason === "fork") continues.set(to, from);
      else if (event.reason !== "none") continues.delete(to);
      else if (!known.has(to)) continues.set(to, from);
      known.add(from).add(to);
      const last = head[at - 1];
      const lineage = chainOf(continues, from);
      leftOpen.set(
        from,
        new Set(
          (last?.follows ?? []).filter(
            (token) =>
              (token === "T" || token === "V") &&
              last !== undefined &&
              !last.granted.some((each) => {
                const [role = "", holder = ""] = each.split(":");
                if (!(ROLE_SUBJECTS[role] ?? []).includes(token)) return false;
                const recorded = last.recorded[from];
                return recorded !== undefined ? recorded === role : lineage.includes(holder);
              })
          )
        )
      );
      active = to;
      switched = true;
    }
    const snapshot = new Map(continues);
    const opened = new Map(
      [...leftOpen].map(([session, subjects]) => [session, new Set(subjects)])
    );
    return {
      active: step.active === "" ? active : step.active,
      switched,
      lineage: (session) => chainOf(snapshot, session),
      leftOpen: (session) => opened.get(session) ?? new Set(),
    };
  });
}

function anotherSessions(
  session: string,
  subject: string,
  steps: readonly (Step | undefined)[],
  visit: Visit
): boolean {
  const other = session === "A" ? "B" : "A";
  if (visit.leftOpen(other).has(subject)) return true;
  if (
    steps.some((step) => (ROLE_SUBJECTS[step?.recorded[session] ?? ""] ?? []).includes(subject))
  ) {
    return false;
  }
  return steps.some((step) =>
    (step?.granted ?? []).some((each) => {
      const [role = "", holder = ""] = each.split(":");
      if (holder === session || !(ROLE_SUBJECTS[role] ?? []).includes(subject)) return false;
      const recorded = step?.recorded[session];
      return recorded !== undefined ? recorded !== role : !visit.lineage(session).includes(holder);
    })
  );
}

/**
 * The differences between this head's steps and main's that the named classes do not explain. Each class
 * leaves topics out of both builds' observations before they are compared:
 * - own topics: after the first switch, the tool topic U, which only a session's own subscribe follows;
 * - another session's: in main's observations, another session's agent subject, and a role subject of
 *   another session's opening, or of a hold that does not continue into the session and that the role the
 *   session records does not name too; and in this head's, the session's own agent subject that main's one
 *   followed set has not taken back yet;
 * - the departure: a subject of a session's own unheld opening, in that session, once the host has left it;
 * - a late claim completes only in the visit that started it (the hold mark): in main's observations, at a
 *   step where a claim asked for before the latest switch is answered, a registration of a session that puts
 *   back the subjects of the role the session records, which main took out of that session's row since its
 *   previous registration, where this head took nothing out;
 * - a repeated registration: one whose remaining topics equal the previous registration of its session in the
 *   same build, where that build took nothing out of that session's row in between but topics the classes
 *   above leave out, which changes nothing the listener holds.
 */
export function unexplained(
  scenario: Scenario,
  head: readonly Step[],
  main: readonly Step[]
): Difference[] {
  const visited = visits(scenario, head);
  const found: Difference[] = [];
  const lastCarried = { head: new Map<string, string>(), main: new Map<string, string>() };
  const takenOut = { head: new Map<string, Set<string>>(), main: new Map<string, Set<string>>() };
  const headTookSinceMain = new Set<string>();
  const takeOut = (build: "head" | "main", step: Step): void => {
    for (const line of step.unsubscribed) {
      const [session = "", rest = ""] = line.split(": ");
      const taken = takenOut[build].get(session) ?? new Set<string>();
      for (const token of rest.split(" ").filter(Boolean)) taken.add(token);
      takenOut[build].set(session, taken);
      if (build === "head") headTookSinceMain.add(session);
    }
  };
  const kept = (
    build: "head" | "main",
    session: string,
    tokens: readonly string[],
    others: ReadonlySet<string>,
    steps: readonly (Step | undefined)[],
    visit: Visit
  ): string[] =>
    tokens.filter((token) => {
      if (visit.switched && token === "U") return false;
      if (visit.leftOpen(session).has(token)) return false;
      if (/^agent\((A|B)\)$/.test(token) && token !== `agent(${session})`) {
        return build === "head" && !others.has(token);
      }
      if (build === "head" || others.has(token)) return true;
      return !((token === "T" || token === "V") && anotherSessions(session, token, steps, visit));
    });
  const leftToClasses = (
    session: string,
    token: string,
    steps: readonly (Step | undefined)[],
    visit: Visit
  ): boolean =>
    (visit.switched && token === "U") ||
    visit.leftOpen(session).has(token) ||
    (/^agent\((A|B)\)$/.test(token) && token !== `agent(${session})`) ||
    ((token === "T" || token === "V") && anotherSessions(session, token, steps, visit));
  const tokensOf = (step: Step, session: string): Set<string> =>
    new Set(
      step.registered.flatMap((line) => {
        const [who = "", rest = ""] = line.split(": ");
        return who === session ? rest.split(" ").filter(Boolean) : [];
      })
    );
  const carried = (
    build: "head" | "main",
    step: Step,
    other: Step,
    steps: readonly (Step | undefined)[],
    visit: Visit,
    lateClaim: boolean
  ): string[] =>
    step.registered.flatMap((line) => {
      const [session = "", rest = ""] = line.split(": ");
      const others = tokensOf(other, session);
      const remaining = kept(build, session, rest.split(" ").filter(Boolean), others, steps, visit);
      const content = `${session}: ${remaining.join(" ")}`;
      const taken = [...(takenOut[build].get(session) ?? [])].filter(
        (token) => !leftToClasses(session, token, steps, visit)
      );
      takenOut[build].delete(session);
      const headTook = headTookSinceMain.has(session);
      if (build === "main") headTookSinceMain.delete(session);
      if (lastCarried[build].get(session) === content) {
        if (taken.length === 0) return [];
        const own = ROLE_SUBJECTS[step.recorded[session] ?? ""] ?? [];
        if (
          build === "main" &&
          lateClaim &&
          !headTook &&
          taken.every((token) => own.includes(token))
        ) {
          return [];
        }
      }
      lastCarried[build].set(session, content);
      return [content];
    });
  for (let at = 0; at < Math.max(head.length, main.length); at += 1) {
    const ours = head[at];
    const theirs = main[at];
    const visit = visited[at];
    if (ours === undefined || theirs === undefined || visit === undefined) {
      found.push({
        at,
        event: ours?.event ?? theirs?.event ?? "",
        field: "registered",
        head: ours,
        main: theirs,
      });
      continue;
    }
    const plugin = ours.follows.find((token) => /^agent\((A|B)\)$/.test(token))?.slice(6, 7);
    const session = plugin ?? visit.active;
    const ownAgent = `agent(${session})`;
    const steps = [theirs, main[at - 1]];
    const follows = (build: "head" | "main", step: Step, other: Step): string[] => {
      const remaining = kept(build, session, step.follows, new Set(other.follows), steps, visit);
      return build === "head" && !other.follows.includes(ownAgent)
        ? remaining.filter((token) => token !== ownAgent)
        : remaining;
    };
    const happened = scenario.events[at - 1];
    const topic = happened?.kind === "frame" ? happened.topic : undefined;
    const frameLeftOut =
      topic !== undefined &&
      ((visit.switched && topic === "U") ||
        visit.leftOpen(session).has(topic) ||
        ((topic === "T" || topic === "V") &&
          ours.frame !== "shown" &&
          anotherSessions(session, topic, steps, visit)));
    const notes = (step: Step): string[] =>
      step.noted.filter((note) => !(visit.switched && /refused U for/.test(note)));
    takeOut("head", ours);
    takeOut("main", theirs);
    const claimedAt = scenario.events.slice(0, at).findLastIndex((event) => event.kind === "claim");
    const lateClaim =
      theirs.answered.some((line) => line.startsWith("role_set:")) &&
      claimedAt !== -1 &&
      scenario.events.slice(claimedAt + 1, at).some((event) => event.kind === "switch");
    const projected = {
      registered: [
        carried("head", ours, theirs, steps, visit, lateClaim),
        carried("main", theirs, ours, steps, visit, lateClaim),
      ],
      noted: [notes(ours), notes(theirs)],
      follows: [follows("head", ours, theirs), follows("main", theirs, ours)],
      frame: frameLeftOut ? [undefined, undefined] : [ours.frame, theirs.frame],
    } as const;
    for (const field of COMPARED) {
      const [mine, base] = projected[field];
      if (JSON.stringify(mine) === JSON.stringify(base)) continue;
      found.push({ at, event: ours.event, field, head: ours[field], main: theirs[field] });
    }
  }
  return found;
}

/** The two builds a differential run compares: this checkout's production files, and the base branch's. */
export type Build = "head" | "main";

const ROLES = { R: "legion-controller", S: "legion-reviewer" } as const;
const TOPICS = {
  T: "notifications.slack.*.C0ALERTS.message",
  V: "notifications.slack.*.C0REVIEWS.message",
  U: "notifications.team.own",
  W: "notifications.team.child",
} as const;
const SUBJECTS = {
  T: "notifications.slack.T1.C0ALERTS.message",
  V: "notifications.slack.T1.C0REVIEWS.message",
  U: TOPICS.U,
  W: TOPICS.W,
} as const;
const ROLE_TOPICS = { [ROLES.R]: [TOPICS.T], [ROLES.S]: [TOPICS.T, TOPICS.V] };
const OTHER = "ses_other";

const custom = (customType: string, data: unknown) => ({ type: "custom", customType, data });
const roleClaim = (role: string) => custom("envoy-role-claim", { role });
const agent = (id: string) => `notifications.agent.${id}`;
const NOTE = custom("session-note", {});

function startEntries(start: Start, id: string, fileClock: number): unknown[] {
  switch (start) {
    case "plain":
      return [NOTE];
    case "own":
      return [custom(REPLAY_STATE_ENTRY, { topics: [agent(id), TOPICS.U] })];
    case "holds":
    case "opened":
      return [roleClaim(ROLES.R)];
    case "clock":
      return [
        roleClaim(ROLES.R),
        custom(CONSUMER_STATE_ENTRY, { session_id: id, follows: { [TOPICS.T]: fileClock } }),
      ];
    case "removed":
      return [
        custom(CONSUMER_STATE_ENTRY, { session_id: id, follows: { [TOPICS.T]: fileClock } }),
        custom(REPLAY_STATE_ENTRY, { topics: [agent(id)], unfollowed: [TOPICS.T] }),
      ];
  }
}

interface Parked {
  readonly kind: "registration" | "claim" | "interest" | "holder";
  readonly resume: (answer: string) => void;
}

async function observe(entry: string, query: string, scenario: Scenario): Promise<Step[]> {
  const ids = { A: `ses_${query}_a`, B: `ses_${query}_b` };
  const names: readonly (readonly [string, string])[] = [
    [agent(ids.A), "agent(A)"],
    [agent(ids.B), "agent(B)"],
    [ids.A, "A"],
    [ids.B, "B"],
    ...Object.entries(TOPICS).map(([name, topic]) => [topic, name] as const),
    ...Object.entries(SUBJECTS).map(([name, subject]) => [subject, `${name}*`] as const),
    ...Object.entries(ROLES).map(([name, role]) => [role, name] as const),
  ];
  const plain = (text: string): string =>
    names.reduce((written, [from, to]) => written.replaceAll(from, to), text);
  const fileClock = Date.now() - 120_000;
  const transcripts = new Map<string, unknown[]>([
    [ids.A, startEntries(scenario.start, ids.A, fileClock)],
    [ids.B, scenario.bRole ? [roleClaim(ROLES.S)] : [NOTE]],
  ]);
  let host = ids.A;
  const timeline = new Timeline(0);
  const steps: Step[] = [];
  const begin = (event: string): Step => {
    const step: Step = {
      event,
      registered: [],
      answered: [],
      noted: [],
      follows: [],
      unsubscribed: [],
      claimed: [],
      active: "",
      granted: [],
      recorded: {},
      settled: true,
    };
    steps.push(step);
    return step;
  };
  let step = begin("start");

  let inflight = 0;
  let activity = 0;
  const parked: Parked[] = [];
  const park = (kind: Parked["kind"]): Promise<string> => {
    inflight -= 1;
    activity += 1;
    const { promise, resolve } = Promise.withResolvers<string>();
    parked.push({
      kind,
      resume: (answer) => {
        inflight += 1;
        activity += 1;
        resolve(answer);
      },
    });
    return promise;
  };
  const release = (kind: Parked["kind"], answer: string): boolean => {
    const at = parked.findIndex((each) => each.kind === kind);
    if (at === -1) return false;
    const [held] = parked.splice(at, 1);
    held?.resume(answer);
    return true;
  };

  const rows = new Map<string, Set<string>>();
  const holders = new Map<string, string>();
  const granted = new Map<string, string>();
  const retries = new Map<string, RegistrationAnswer[]>();
  let holdRegistration = false;
  let parkClaim = false;
  let claimMode: ClaimAnswer =
    scenario.start === "opened" || scenario.start === "clock" ? "409self" : "grant";
  let interestMode: ReadMode = scenario.start === "removed" ? "unknown" : "known";
  let holderMode: ReadMode = "known";

  const write = (session: string, topics: readonly string[]): void => {
    const row = rows.get(session) ?? new Set<string>();
    for (const topic of topics) row.add(topic);
    rows.set(session, row);
  };
  const registrationAnswer = (
    answer: RegistrationAnswer,
    session: string,
    topics: readonly string[],
    input: Parameters<typeof fetch>[0],
    init: RequestInit | undefined,
    first: boolean
  ): Response => {
    if (answer === "503" || answer === "lost") {
      if (first) retries.set(session, Array(LISTENER_CALL_ATTEMPTS - 1).fill(answer));
      if (answer === "503") return Response.json({ error: "listener overloaded" }, { status: 503 });
      write(session, topics);
      throw new TypeError("the connection closed before the listener answered");
    }
    if (answer !== "200") {
      const refused = TOPICS[answer.slice(3) as "T" | "U" | "V"];
      if (topics.includes(refused)) {
        return Response.json(projectRefusal([refused], "topic_not_in_project"), { status: 403 });
      }
    }
    write(session, topics);
    return responseWithRegistration(input, init, {});
  };
  const claimAnswer = (answer: ClaimAnswer, session: string, role: string): Response => {
    if (answer === "grant") {
      holders.set(role, session);
      granted.set(role, session);
      return claimGranted(session, role);
    }
    const known = holders.get(role);
    const holder =
      answer === "409self" ? session : known !== undefined && known !== session ? known : OTHER;
    holders.set(role, holder);
    granted.delete(role);
    return Response.json(
      { error: `role ${role} is held by ${holder}`, role, holder },
      { status: 409 }
    );
  };
  const read = async (mode: ReadMode, kind: "interest" | "holder"): Promise<boolean> =>
    (mode === "held" ? await park(kind) : mode) === "known";

  const answer = async (
    input: Parameters<typeof fetch>[0],
    init: RequestInit | undefined
  ): Promise<Response> => {
    const url = new URL(input.toString());
    const method = init?.method ?? "GET";
    const body = typeof init?.body === "string" ? JSON.parse(init.body) : {};
    const path = url.pathname;
    if (path === "/v1/interests/subscribe") {
      const session = String(body.session_id);
      const topics: string[] = Array.isArray(body.topics) ? body.topics : [];
      step.registered.push(`${plain(session)}: ${topics.map(plain).sort().join(" ")}`);
      const retry = retries.get(session)?.shift();
      if (retry !== undefined)
        return registrationAnswer(retry, session, topics, input, init, false);
      let chosen: RegistrationAnswer = "200";
      if (holdRegistration) {
        holdRegistration = false;
        chosen = (await park("registration")) as RegistrationAnswer;
      }
      return registrationAnswer(chosen, session, topics, input, init, true);
    }
    if (path === "/v1/interests/unsubscribe") {
      const session = String(body.session_id);
      const topics: string[] = Array.isArray(body.topics) ? body.topics : [];
      step.unsubscribed.push(`${plain(session)}: ${topics.map(plain).sort().join(" ")}`);
      for (const topic of topics) {
        rows.get(session)?.delete(topic);
        const role = topic.startsWith("notifications.role.")
          ? topic.slice("notifications.role.".length)
          : undefined;
        if (role !== undefined && holders.get(role) === session) holders.delete(role);
        if (role !== undefined && granted.get(role) === session) granted.delete(role);
      }
      return response({});
    }
    if (path === "/v1/roles/set" || path === "/v1/roles/set-if-holder") {
      const session = String(body.session_id);
      const role = String(body.role);
      step.claimed.push(`${plain(session)} claims ${plain(role)}`);
      let chosen = claimMode;
      if (parkClaim) {
        parkClaim = false;
        chosen = (await park("claim")) as ClaimAnswer;
      }
      return claimAnswer(chosen, session, role);
    }
    if (path.startsWith("/v1/roles/") && method === "GET") {
      const role = decodeURIComponent(path.slice("/v1/roles/".length));
      if (!(await read(holderMode, "holder"))) {
        return Response.json({ error: "listener overloaded" }, { status: 503 });
      }
      const holder = holders.get(role);
      return holder === undefined
        ? Response.json({ error: "no live holder" }, { status: 404 })
        : response({ role, holder, last_seen: 1, state: "live" });
    }
    if (path.startsWith("/v1/interests/") && method === "GET") {
      const session = decodeURIComponent(path.slice("/v1/interests/".length));
      if (!(await read(interestMode, "interest"))) {
        return Response.json({ error: "listener overloaded" }, { status: 503 });
      }
      return response({
        session_id: session,
        machine_id: "test",
        dir: "/tmp",
        topics: [...(rows.get(session) ?? [])],
      });
    }
    return responseWithRegistration(input, init, {});
  };
  globalThis.fetch = standInFetch(async (input, init) => {
    inflight += 1;
    activity += 1;
    try {
      return await answer(input, init);
    } finally {
      inflight -= 1;
      activity += 1;
    }
  });

  const shortTimers = new Set<ReturnType<typeof setTimeout>>();
  const realSetTimeout = globalThis.setTimeout;
  const realClearTimeout = globalThis.clearTimeout;
  globalThis.setTimeout = ((run: (...args: unknown[]) => void, ms?: number, ...args: unknown[]) => {
    if ((ms ?? 0) > 1_000) return realSetTimeout(run, ms, ...args);
    const handle = realSetTimeout(() => {
      shortTimers.delete(handle);
      activity += 1;
      run(...args);
    }, ms);
    shortTimers.add(handle);
    return handle;
  }) as typeof setTimeout;
  globalThis.clearTimeout = ((handle: ReturnType<typeof setTimeout> | undefined) => {
    if (handle !== undefined) shortTimers.delete(handle);
    realClearTimeout(handle);
  }) as typeof clearTimeout;

  const quiet = async (): Promise<void> => {
    const endsAt = performance.now() + 20_000;
    for (let calm = 0; calm < 3; ) {
      if (performance.now() > endsAt) {
        throw new Error(
          `the run did not settle: ${inflight} requests in flight, ${shortTimers.size} timers`
        );
      }
      const seen = activity;
      await settle();
      calm = inflight === 0 && shortTimers.size === 0 && seen === activity ? calm + 1 : 0;
    }
  };

  const draws = spyOn(Math, "random").mockReturnValue(0);
  try {
    const { default: envoyExtension }: EnvoyModule = await import(`${entry}?${query}`);
    const fixture = createPi();
    const transcript = (): unknown[] => transcripts.get(host) ?? [];
    const base = sessionContext(ids.A);
    const context: SessionContext = {
      ...base,
      sessionManager: {
        ...base.sessionManager,
        getSessionId: () => host,
        getSessionFile: () => `/tmp/${host}.jsonl`,
        getBranch: transcript,
        getEntries: transcript,
      },
      setInterval: (run, everyMs) => timeline.every(everyMs, run),
      setTimeout: (run, delayMs) => {
        timeline.after(delayMs, () => void run());
      },
      ui: { ...base.ui, notify: (message) => step.noted.push(plain(message)) },
    };
    await envoyExtension({
      ...fixture.pi,
      appendEntry: (customType: string, data: unknown) => {
        fixture.pi.appendEntry(customType, data);
        transcript().push(custom(customType, data));
      },
    } as unknown as PiApi);
    const started = natsState.statusReaders.length;
    const act = (what: string, running: Promise<unknown> | undefined): void => {
      void Promise.resolve(running).then(
        (result) => {
          const told = result as ToolResult | undefined;
          if (told?.content !== undefined) {
            step.answered.push(
              plain(`${what}: ${told.content.map((each) => each.text).join(" | ")}`)
            );
          }
        },
        (error: unknown) =>
          step.answered.push(
            plain(`${what} threw: ${error instanceof Error ? error.message : String(error)}`)
          )
      );
    };
    const tool = (name: string, parameters: Record<string, unknown>): Promise<ToolResult> => {
      const found = fixture.tools.find((each) => each.name === name);
      if (found === undefined) throw new Error(`${name} was not registered`);
      return found.execute("", parameters, undefined, undefined, context);
    };
    const heartbeat = () => {
      const endsAt = timeline.now + SESSION_HEARTBEAT_MS;
      return timeline.run(() => endsAt, quiet);
    };
    const children = new Map<string, SubagentTopicTarget>();
    let frames = 0;
    const replies = (inbox: string) =>
      natsState.published
        .filter((published) => published.subject === inbox)
        .map((published) => new TextDecoder().decode(published.data));
    const shown = (text: string) =>
      fixture.deliveries.some(
        (delivery) => delivery.customType === "envoy-message" && delivery.content.includes(text)
      );
    const look = async (): Promise<void> => {
      step.follows = (await followedTopics(fixture.tools, context)).map(plain).sort();
      step.active = plain(host);
      step.granted = [...granted].map(([role, holder]) => plain(`${role}:${holder}`)).sort();
      step.recorded = Object.fromEntries(
        Object.entries(ids).flatMap(([name, id]) => {
          const claim = (transcripts.get(id) ?? []).findLast(
            (entry) =>
              typeof entry === "object" &&
              entry !== null &&
              "customType" in entry &&
              entry.customType === "envoy-role-claim"
          ) as { readonly data?: { readonly role?: string } } | undefined;
          return claim?.data?.role === undefined ? [] : [[name, plain(claim.data.role)]];
        })
      );
      step.settled = parked.length === 0;
    };

    act("start", fixture.handlers.get("session_start")?.({}, context));
    await quiet();
    await look();
    const ownReaders = natsState.statusReaders.slice(started);

    for (const event of scenario.events) {
      step = begin(label(event));
      switch (event.kind) {
        case "switch": {
          const to = host === ids.A ? ids.B : ids.A;
          host = to;
          if (event.reason === "none") {
            await heartbeat();
          } else {
            act(
              "switch",
              fixture.handlers.get("session_switch")?.(
                { reason: event.reason === "fork" ? undefined : event.reason },
                context
              )
            );
          }
          break;
        }
        case "claim":
          parkClaim = true;
          act("role_set", tool("envoy_role_set", { role: ROLES[event.role] }));
          break;
        case "claimed":
          if (!release("claim", event.answer)) claimMode = event.answer;
          break;
        case "hold":
          holdRegistration = true;
          for (const reader of ownReaders) reader({ type: "reconnect", data: "" });
          break;
        case "answer":
          release("registration", event.answer);
          break;
        case "reads":
          interestMode = event.interest;
          holderMode = event.holder;
          if (event.interest !== "held") while (release("interest", event.interest));
          if (event.holder !== "held") while (release("holder", event.holder));
          break;
        case "removal": {
          const relay = natsState.controls.get(deliverSubject(host));
          if (relay?.active() !== true) {
            step.frame = "no relay";
            break;
          }
          frames += 1;
          relay.push(
            JSON.stringify({
              source: "dispatch",
              topic: agent(host),
              payload: JSON.stringify({
                issue_key: "LEGION-1",
                type: "subscription.removed",
                actor: { kind: "user", id: "alice" },
                notify: true,
                payload: {
                  session_id: host,
                  by: { kind: "user", id: "alice" },
                  topics: [TOPICS[event.topic]],
                },
              }),
            }),
            `_INBOX.removal.${query}.${frames}`,
            {
              [RelayHeader.subject]: agent(host),
              [RelayHeader.streamSeq]: String(9_000 + frames),
              [RelayHeader.streamID]: TEST_STREAM_ID,
              [RelayHeader.delivered]: "1",
              [RelayHeader.storedAt]: new Date().toISOString(),
            }
          );
          break;
        }
        case "child": {
          const relay = resolveSubagentTopicRelay(`/tmp/${host}/Scout.jsonl`, "ses_child");
          if (relay === undefined) {
            step.answered.push("child: no relay");
            break;
          }
          const target = children.get(host) ?? {
            topics: new Map(),
            open: () => true,
            deliver: () => undefined,
          };
          children.set(host, target);
          act(
            "child",
            relay.subscribe(target, [TOPICS[event.topic]]).then((answered) => ({
              content: [{ type: "text", text: `refused [${answered.refused.join(",")}]` }],
            }))
          );
          break;
        }
        case "frame": {
          const relay = natsState.controls.get(deliverSubject(host));
          if (relay?.active() !== true) {
            step.frame = "no relay";
            break;
          }
          frames += 1;
          const text = `${query}-frame-${frames}`;
          const inbox = `_INBOX.differential.${query}.${frames}`;
          const storedAt =
            event.stored === "now"
              ? new Date()
              : new Date(fileClock + (event.stored === "before" ? -60_000 : 60_000));
          relay.push(
            JSON.stringify({ ...JSON.parse(peer(text)), topic: SUBJECTS[event.topic] }),
            inbox,
            {
              [RelayHeader.subject]: SUBJECTS[event.topic],
              [RelayHeader.streamSeq]: String(frames),
              [RelayHeader.streamID]: TEST_STREAM_ID,
              [RelayHeader.delivered]: "1",
              [RelayHeader.storedAt]: storedAt.toISOString(),
            }
          );
          await quiet();
          step.frame = shown(`peer message ${text}`)
            ? "shown"
            : replies(inbox).includes("done")
              ? "done"
              : `unanswered ${replies(inbox).join(",")}`;
          break;
        }
        case "subscribe":
          act("subscribe", tool("envoy_subscribe", { topics: [TOPICS.U] }));
          break;
        case "unsubscribe":
          act("unsubscribe", tool("envoy_unsubscribe", { topics: [TOPICS.U] }));
          break;
        case "heartbeat":
          await heartbeat();
          break;
      }
      await quiet();
      await look();
    }
    step = begin("drained");
    for (const held of parked.splice(0)) {
      held.resume(held.kind === "claim" ? "grant" : held.kind === "registration" ? "200" : "known");
    }
    await quiet();
    await look();
    const observed = [...steps];
    step = begin("shutdown");
    act("shutdown", fixture.handlers.get("session_shutdown")?.({}, context));
    await quiet();
    return observed;
  } finally {
    for (const held of parked.splice(0)) held.resume("unknown");
    draws.mockRestore();
    globalThis.setTimeout = realSetTimeout;
    globalThis.clearTimeout = realClearTimeout;
  }
}

const withRoleTopics = async <T>(body: () => Promise<T>): Promise<T> => {
  const previous = process.env.ENVOY_ROLE_TOPICS;
  process.env.ENVOY_ROLE_TOPICS = JSON.stringify(ROLE_TOPICS);
  try {
    return await body();
  } finally {
    if (previous === undefined) delete process.env.ENVOY_ROLE_TOPICS;
    else process.env.ENVOY_ROLE_TOPICS = previous;
  }
};

/**
 * Registers the hooks a differential test file needs, and answers its two runs: one sequence against both
 * builds, and one sequence against one build. Call it once, at the test file's module scope.
 */
export function useRoleDifferential(): {
  readonly both: (scenario: Scenario) => Promise<{ readonly head: Step[]; readonly main: Step[] }>;
  readonly seen: (build: Build, scenario: Scenario) => Promise<Step[]>;
} {
  useExtensionHarness();
  const root = temporaryDirectory("role-differential-main", { root: bunModuleRoot() });
  const entries: Record<Build, string> = { head: "../extensions/envoy.ts", main: "" };
  beforeAll(() => {
    entries.main = materializeMainBuild(root);
  });
  let runs = 0;
  const run = <T>(body: () => Promise<T>): Promise<T> =>
    withRoleTopics(() => withEnvoyTimings({ passDeadlineMs: UNRACED_PASS_DEADLINE_MS }, body));
  return {
    both: (scenario) =>
      run(async () => {
        runs += 1;
        const head = await observe(entries.head, `rd${runs}h`, scenario);
        const main = await observe(entries.main, `rd${runs}m`, scenario);
        return { head, main };
      }),
    seen: (build, scenario) => {
      runs += 1;
      return run(() => observe(entries[build], `rf${runs}${build}`, scenario));
    },
  };
}

const SEED = 2;
const SEQUENCES = generate(SEED, 400);
const SEED_PARTS = 10;

/**
 * Declares the rows of one of the equal parts of the seed's sequences, numbered from 1: each sequence runs
 * against both builds, and the row fails on any difference the named classes do not explain.
 */
export function describeSeedPart(part: number): void {
  const { both } = useRoleDifferential();
  const size = SEQUENCES.length / SEED_PARTS;
  const rows = SEQUENCES.map(
    (scenario, index) => [index, describeScenario(scenario), scenario] as const
  ).slice((part - 1) * size, part * size);
  describe(`seed ${SEED}, part ${part} of ${SEED_PARTS}: this build's role half against main's`, () => {
    test.each(rows)(
      "sequence %p differs from main's only as the named classes allow: %s",
      (_index, _name, scenario) =>
        inRow(async () => {
          const { head, main } = await both(scenario);
          expect(unexplained(scenario, head, main)).toEqual([]);
        })()
    );
  });
}
