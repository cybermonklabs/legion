import { beforeAll, describe, expect, spyOn, test } from "bun:test";
import { appendFileSync } from "node:fs";
import { LISTENER_CALL_ATTEMPTS, SESSION_HEARTBEAT_MS } from "@legion/contracts";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import { Timeline } from "@legion/envoy-client/test/registration-outage";
import { projectRefusal } from "@legion/envoy-client/test/subscribe-answer";
import type { PiApi } from "@legion/pi-shared/pi-types";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { resolveSubagentTopicRelay, type SubagentTopicTarget } from "../src/envoy-session";
import {
  CONSUMER_STATE_ENTRY,
  REPLAY_NOTICE_ENTRY,
  REPLAY_STATE_ENTRY,
} from "../src/missed-messages";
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
/**
 * The topics a session's own tool call can follow: U, which no role names; T, which role R names; P, a
 * peer session's agent subject; and O, the agent subject of the process's other session. Registration
 * leaves P and O out, so the session follows them only locally.
 */
export type ToolTopic = "U" | "T" | "P" | "O";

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
  | { readonly kind: "childRemoval"; readonly topic: "W" | "T" }
  | {
      readonly kind: "frame";
      readonly topic: "T" | "U" | "V" | "W";
      readonly stored: "before" | "between" | "now";
    }
  | { readonly kind: "subscribe"; readonly topic?: ToolTopic }
  | { readonly kind: "unsubscribe" }
  | { readonly kind: "heartbeat" };

/**
 * One sequence: how it starts, whether B's transcript records role S, whether S names T beside its own V
 * (`sharedT`, true when left out), and its events.
 */
export interface Scenario {
  readonly start: Start;
  readonly bRole: boolean;
  readonly sharedT?: boolean;
  readonly events: readonly Event[];
}

/**
 * One tool call's answer: the tool, the step the call was made in, the session the host was on then,
 * the answer's text and details, and whether the tool answered an error or threw.
 */
export interface ToolAnswer {
  readonly tool: string;
  readonly call: number;
  readonly session: string;
  readonly text: string;
  readonly details?: unknown;
  readonly error?: "isError" | "threw";
}

/**
 * What one build did in one step, in the harness's names (A, B, R, S, T, U, V, W, agent(A)): the
 * listener's log of the requests it took and the answers it gave, in order (registrations, unsubscribes,
 * claims and each answer), the tool answers in the order they landed, the UI notifications and the
 * agent's notices, the active session's follows and the frame's fate. The rest is the context the
 * comparison reads: the active session, the roles the listener granted and the holder it names for each,
 * the role each transcript records, the requests the listener still held, and an answer event that found
 * nothing to answer.
 */
export interface Step {
  readonly event: string;
  readonly listener: string[];
  readonly answered: ToolAnswer[];
  readonly noted: string[];
  readonly notices: string[];
  follows: readonly string[];
  frame?: string;
  active: string;
  granted: readonly string[];
  holders: readonly string[];
  recorded: Readonly<Record<string, string>>;
  held: readonly string[];
  settled: boolean;
  refused?: string;
}

export function label(event: Event): string {
  const { kind, ...rest } = event;
  const values = Object.values(rest);
  return values.length === 0 ? kind : `${kind}(${values.join(",")})`;
}

export function describeScenario(scenario: Scenario): string {
  const notes = [
    scenario.bRole ? "B records S" : undefined,
    scenario.sharedT === false ? "S names only V" : undefined,
  ].filter((note) => note !== undefined);
  return [`start(${[scenario.start, ...notes].join(",")})`, ...scenario.events.map(label)].join(
    " "
  );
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

const READ_MODES: readonly ReadMode[] = ["known", "unknown", "held"];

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
  [4, { kind: "hold" }],
  ...READ_MODES.flatMap((interest) =>
    READ_MODES.map((holder) => [1, { kind: "reads", interest, holder }] as const)
  ),
  [1, { kind: "removal", topic: "T" }],
  [1, { kind: "removal", topic: "U" }],
  [1, { kind: "child", topic: "W" }],
  [1, { kind: "child", topic: "T" }],
  [1, { kind: "childRemoval", topic: "W" }],
  [1, { kind: "childRemoval", topic: "T" }],
  [1, { kind: "frame", topic: "T", stored: "between" }],
  [1, { kind: "frame", topic: "T", stored: "now" }],
  [1, { kind: "frame", topic: "U", stored: "now" }],
  [1, { kind: "frame", topic: "V", stored: "now" }],
  [2, { kind: "subscribe" }],
  [1, { kind: "subscribe", topic: "T" }],
  [1, { kind: "subscribe", topic: "P" }],
  [1, { kind: "subscribe", topic: "O" }],
  [1, { kind: "unsubscribe" }],
  [1, { kind: "heartbeat" }],
];
const ANSWERS: readonly (readonly [number, RegistrationAnswer])[] = [
  [2, "200"],
  [2, "403T"],
  [2, "403U"],
  [1, "403V"],
  [2, "503"],
  [2, "lost"],
];
const STARTS: readonly Start[] = ["plain", "own", "holds", "opened", "clock", "removed"];

/**
 * The sequences a seed draws: up to six events each. Each hold is drawn with its answer at a later
 * position, so a hold never ends a sequence unanswered.
 */
export function generate(seed: number, count: number): Scenario[] {
  const draw = seeded(seed);
  const choose = <T>(menu: readonly (readonly [number, T])[]): T => {
    const total = menu.reduce((sum, [weight]) => sum + weight, 0);
    let left = draw() * total;
    for (const [weight, item] of menu) {
      left -= weight;
      if (left < 0) return item;
    }
    return menu[0]?.[1] as T;
  };
  return Array.from({ length: count }, () => {
    const start = STARTS[Math.floor(draw() * STARTS.length)] ?? "plain";
    const bRole = draw() < 0.5;
    const sharedT = draw() < 0.5;
    const events: (Event | undefined)[] = Array(1 + Math.floor(draw() * 6)).fill(undefined);
    for (let at = 0; at < events.length; at += 1) {
      if (events[at] !== undefined) continue;
      for (;;) {
        const event = choose(MENU);
        if (event.kind === "hold") {
          const later = events.flatMap((each, index) =>
            index > at && each === undefined ? [index] : []
          );
          const answerAt = later[Math.floor(draw() * later.length)];
          if (answerAt === undefined) continue;
          events[answerAt] = { kind: "answer", answer: choose(ANSWERS) };
        }
        events[at] = event;
        break;
      }
    }
    return { start, bRole, sharedT, events: events.filter((each) => each !== undefined) };
  });
}

const roleSubjectsOf = (scenario: Scenario): Readonly<Record<string, readonly string[]>> => ({
  R: ["T"],
  S: scenario.sharedT === false ? ["V"] : ["T", "V"],
});

const COMPARED = [
  "requests",
  "answered",
  "noted",
  "notices",
  "follows",
  "frame",
  "held",
  "settled",
  "refused",
  "carried",
] as const;

/** A step where the builds differ in something f09d4197's class does not explain. */
export interface Difference {
  readonly at: number;
  readonly event: string;
  readonly field: (typeof COMPARED)[number];
  readonly head: unknown;
  readonly main: unknown;
}

/** A difference one of the outcomes main shares names, which the comparison reports with its sequence. */
export interface NamedOutcome extends Difference {
  readonly outcome: string;
}

/** What the comparison of one sequence found: what no class explains, what a named outcome explains, and refused answer events. */
export interface Verdict {
  readonly unexplained: Difference[];
  readonly named: NamedOutcome[];
  readonly refused: string[];
}

/** The outcomes #13157 shares with main, which the comparison names rather than explains. */
export const OUTCOMES = {
  "503": "the 503 replay",
  lost: "the lost answer",
  neverSent: "the never-sent answer",
  leftCall: "the answer to a tool call the host left (tool-aba, tool-switch-403)",
} as const;

type ToolFate =
  | { readonly state: "own" | "not"; readonly via?: string }
  | {
      readonly state: "pending";
      readonly kind: "subscribe" | "unsubscribe";
      readonly sent: boolean;
      readonly visit: number;
    }
  | { readonly state: "undecided"; readonly outcome: string };

interface Facts {
  readonly granted: readonly string[];
  readonly holders: readonly string[];
  readonly recorded: Readonly<Record<string, string>>;
  readonly follows: readonly string[];
}

interface Moment {
  readonly active: string;
  readonly returned: boolean;
  readonly lineage: readonly string[];
  readonly tool: (session: string, token: string) => ToolFate;
  readonly child: (session: string) => ReadonlySet<string>;
  readonly everChild: (session: string) => ReadonlySet<string>;
  readonly leftOpen: (session: string) => ReadonlySet<string>;
  readonly closed: (session: string) => ReadonlySet<string>;
  readonly facts: readonly Facts[];
  readonly visitStart: number;
}

const other = (session: string): string => (session === "A" ? "B" : "A");
const AGENT = /^agent\((A|B)\)$/;
const subjectOf = (token: string): string => (token.endsWith("*") ? token.slice(0, -1) : token);
const lineOf = (line: string): { readonly session: string; readonly tokens: string[] } => {
  const [session = "", rest = ""] = line.split(": ");
  return { session, tokens: rest.split(" ").filter(Boolean) };
};
interface Request {
  readonly kind: string;
  readonly session: string;
  readonly tokens: readonly string[];
  readonly answer?: string;
  readonly entry: string;
}
const requestOf = (entry: string): Request => {
  const [kind = "", rest = ""] = entry.split(/ (.*)/s);
  if (kind === "claim" || kind === "claimed") {
    return { kind, session: rest.split(" ")[0] ?? "", tokens: [], entry };
  }
  const [line = "", answer] = rest.split(" = ");
  return { kind, ...lineOf(line), answer, entry };
};
const OWN_TOPIC = /^(U|T|P|agent\((A|B)\))$/;
const LOCAL_ONLY = /^(P|agent\((A|B)\))$/;
const TOKEN = /agent\((?:A|B)\)|\b[PTUVW]\*?(?![\w(])/g;
const LISTED_TOKEN = /(agent\((?:A|B)\)|\b[PTUVW]\*?(?![\w(]))(, | )?/g;
const CARRIED_ANSWER: Readonly<Record<string, readonly [string, string | undefined]>> = {
  subscribe: ["already", "added"],
  unsubscribe: ["removed", undefined],
};

interface Apart {
  readonly foreign: Set<string>;
  readonly restored: Set<string>;
}

const chainOf = (continues: ReadonlyMap<string, string>, session: string): string[] => {
  const chain = [session];
  for (let next = continues.get(session); next !== undefined && !chain.includes(next); ) {
    chain.push(next);
    next = continues.get(next);
  }
  return chain;
};

/**
 * The model each step is judged against: each session's own tool topics, decided by the session's replay
 * and by each subscribe, unsubscribe, removal and deciding answer the head's listener gave; each session's
 * task subagent topics; the role facts main's listener and transcripts held; and an unheld opening a
 * session left open, until it closes, is replaced or is claimed again.
 */
function model(scenario: Scenario, head: readonly Step[], main: readonly Step[]): Moment[] {
  const roleSubjects = roleSubjectsOf(scenario);
  const fates: Record<string, Record<string, ToolFate>> = {
    A: { U: { state: scenario.start === "own" ? "own" : "not" } },
    B: {},
  };
  const children: Record<string, Set<string>> = { A: new Set(), B: new Set() };
  const everChildren: Record<string, Set<string>> = { A: new Set(), B: new Set() };
  const closed: Record<string, Set<string>> = { A: new Set(), B: new Set() };
  const leftOpen = new Map<string, Set<string>>();
  const continues = new Map<string, string>();
  const known = new Set(["A"]);
  const left = new Set<string>();
  let active = "A";
  let returned = false;
  let visit = 0;
  let visitStart = 0;
  const expire = (subjects: readonly string[] | undefined): void => {
    for (const open of leftOpen.values()) {
      for (const subject of subjects ?? [...open]) open.delete(subject);
    }
  };
  const setFate = (session: string, token: string, fate: ToolFate): void => {
    const owned = fates[session];
    if (owned !== undefined) owned[token] = fate;
  };
  const fateOf = (session: string, token: string): ToolFate =>
    fates[session]?.[token] ?? { state: "not" };
  const undecide = (session: string, token: string, outcome: string): void =>
    setFate(session, token, { state: "undecided", outcome });
  return head.map((step, at) => {
    const event = scenario.events[at - 1];
    if ((main[at - 1]?.listener ?? []).some((entry) => entry.startsWith("claimed "))) {
      expire(undefined);
    }
    if (event?.kind === "switch") {
      const from = active;
      const to = other(from);
      for (const [token, fate] of Object.entries(fates[from] ?? {})) {
        if (fate.state === "pending" && !fate.sent) undecide(from, token, OUTCOMES.neverSent);
      }
      if (event.reason === "fork") continues.set(to, from);
      else if (event.reason !== "none") continues.delete(to);
      else if (!known.has(to)) continues.set(to, from);
      known.add(from).add(to);
      const last = main[at - 1];
      const recorded = last?.recorded[from];
      leftOpen.set(
        from,
        new Set(
          (last?.follows ?? []).filter(
            (token) => recorded !== undefined && (roleSubjects[recorded] ?? []).includes(token)
          )
        )
      );
      leftOpen.delete(to);
      children[from]?.clear();
      returned = left.has(to);
      left.add(from);
      active = to;
      visit += 1;
      visitStart = at;
    }
    const failed = (tool: string, error: RegExp) =>
      step.answered.some(
        (answer) =>
          answer.tool === tool &&
          answer.call === at &&
          (answer.error !== undefined || error.test(answer.text))
      );
    switch (event?.kind) {
      case "subscribe": {
        const token = event.topic === "O" ? `agent(${other(active)})` : (event.topic ?? "U");
        if (failed("subscribe", /^Could not/)) break;
        if (LOCAL_ONLY.test(token)) {
          setFate(active, token, { state: "own" });
          break;
        }
        setFate(active, token, { state: "pending", kind: "subscribe", sent: false, visit });
        break;
      }
      case "unsubscribe":
        if (fateOf(active, "U").state !== "not") {
          setFate(active, "U", { state: "pending", kind: "unsubscribe", sent: false, visit });
        }
        break;
      case "removal":
        if (step.frame !== "no relay") {
          setFate(active, event.topic, { state: "not" });
          closed[active]?.add(event.topic);
          expire([event.topic]);
        }
        break;
      case "child":
        if (!failed("child", /^no relay$/)) {
          children[active]?.add(event.topic);
          everChildren[active]?.add(event.topic);
        }
        break;
      case "childRemoval":
        children[active]?.delete(event.topic);
        break;
      case "claim":
        closed[active]?.clear();
        break;
    }
    for (const { kind, session, tokens, answer = "" } of step.listener.map(requestOf)) {
      const owned = tokens.map(subjectOf).filter((each) => OWN_TOPIC.test(each));
      if (kind === "register") {
        for (const token of owned) {
          const fate = fateOf(session, token);
          if (fate.state === "pending" && fate.kind === "subscribe" && !fate.sent) {
            setFate(session, token, { ...fate, sent: true, visit });
          }
        }
      } else if (kind === "answer") {
        const refused = answer.startsWith("403") ? answer.slice(3) : undefined;
        if (refused !== undefined && tokens.includes(refused)) {
          if (session === active) closed[session]?.add(refused);
          expire([refused]);
        }
        for (const token of owned) {
          const fate = fateOf(session, token);
          const away = session !== active || (fate.state === "pending" && fate.visit !== visit);
          if (answer === "503" || answer === "lost") {
            if (fate.state === "pending" && fate.kind === "subscribe") {
              undecide(session, token, answer === "503" ? OUTCOMES["503"] : OUTCOMES.lost);
            }
          } else if (refused === token) {
            if (fate.state === "not") continue;
            if (away && fate.state !== "undecided") undecide(session, token, OUTCOMES.leftCall);
            else {
              setFate(session, token, {
                state: "not",
                via: fate.state === "undecided" ? fate.outcome : undefined,
              });
            }
          } else if (refused === undefined) {
            if (
              (fate.state === "pending" && fate.kind === "subscribe") ||
              fate.state === "undecided"
            ) {
              setFate(session, token, {
                state: "own",
                via: fate.state === "undecided" ? fate.outcome : undefined,
              });
            }
          }
        }
      } else if (kind === "unsubscribe") {
        for (const token of owned) {
          const fate = fateOf(session, token);
          if (fate.state === "pending" && fate.kind === "unsubscribe") {
            setFate(session, token, { state: "not" });
          }
        }
      }
    }
    const snapshot = {
      fates: Object.fromEntries(Object.entries(fates).map(([key, value]) => [key, { ...value }])),
      children: Object.fromEntries(
        Object.entries(children).map(([key, value]) => [key, new Set(value)])
      ),
      ever: Object.fromEntries(
        Object.entries(everChildren).map(([key, value]) => [key, new Set(value)])
      ),
      closed: Object.fromEntries(
        Object.entries(closed).map(([key, value]) => [key, new Set(value)])
      ),
      leftOpen: new Map([...leftOpen].map(([key, value]) => [key, new Set(value)])),
    };
    const facts = [main[at], main[at - 1]].filter((each) => each !== undefined);
    return {
      active,
      returned,
      lineage: chainOf(continues, active),
      tool: (session, topic) => snapshot.fates[session]?.[topic] ?? { state: "not" },
      child: (session) => snapshot.children[session] ?? new Set(),
      everChild: (session) => snapshot.ever[session] ?? new Set(),
      leftOpen: (session) => snapshot.leftOpen.get(session) ?? new Set(),
      closed: (session) => snapshot.closed[session] ?? new Set(),
      facts,
      visitStart,
    };
  });
}

/**
 * The differences between this head's steps and main's, judged against f09d4197's class: B carries none
 * of A's own, and A's return restores A's own from its records. The class explains only:
 * - main's foreign token: one main has and this head does not, which the session does not own and
 *   another session does. That is another session's agent subject the session did not follow by tool;
 *   a U or P the session's tool calls and answers left it without while the other session's did not;
 *   a task subagent topic of another session; or a role subject the session is not entitled to (it
 *   holds no role naming it, no hold continues into it, and its transcript records no role naming it
 *   whose opening stands and shows), which another session's hold that does not continue into it,
 *   the subjects of the role it records that main followed when the host left it (until the step
 *   after a claim lands, the subject is removed or refused, or the host returns to it), its tool call
 *   or its task subagent follows. The session's own entitlement is decided first.
 * - main's missing restored token: a U, T, P or O the session's own tool calls made its own, which
 *   this head carries after the host returned to the session and main does not.
 * - main taking a foreign token back: main's unsubscribe of only foreign tokens, or its refusal of a
 *   foreign token, and the registration of that session it sends after it (with that registration's
 *   answer), when that registration's other tokens equal this head's previous one; and this head's
 *   unsubscribe of a tool topic the session does not own that main kept only because the other
 *   session does.
 * - a token carried apart: one main carried as foreign, or this head carried as restored, in the
 *   visit so far. A tool answer may differ only by it (a subscribe answers it `already` in the build
 *   that carried it and `added` in the other; an unsubscribe removes it only in the build that carried
 *   it), and so may a notice or a UI notification line (one that names only such tokens, or a pair that
 *   differs only by them) and a frame of its topic shown only by the build that carried it.
 * The outcomes main shares are named, not explained: a tool topic whose registration met a 503 or a
 * lost answer, was never sent before the host left, or was answered after the host left, and the
 * answer to the tool call of such a topic. The listener's log, each request and each answer, is
 * compared in order with nothing grouped or merged; so are the tool answers, each with its details and
 * paired with its call, the UI notifications and the agent's notices. So are the frame's fate (shown,
 * and its reply), the held requests and an answer event that found nothing to answer. A sequence must
 * end settled. For a session after the host returned to it, main's follows and each registration main
 * sends for it, in order, may hold no token beyond the follows and the registration at that place of
 * this head's, unless the token is foreign.
 */
export function compare(scenario: Scenario, head: readonly Step[], main: readonly Step[]): Verdict {
  const moments = model(scenario, head, main);
  const roleSubjects = roleSubjectsOf(scenario);
  const unexplainedFound: Difference[] = [];
  const named: NamedOutcome[] = [];
  const refused: string[] = [];

  const entitled = (session: string, subject: string, moment: Moment): boolean =>
    moment.facts.some((facts) => {
      for (const each of facts.granted) {
        const [role = "", holder = ""] = each.split(":");
        if (!(roleSubjects[role] ?? []).includes(subject)) continue;
        if (holder === session) return true;
        const recorded = facts.recorded[session];
        if (
          session === moment.active &&
          moment.lineage.includes(holder) &&
          (recorded === undefined || recorded === role)
        ) {
          return true;
        }
      }
      const recorded = facts.recorded[session];
      const subjects = roleSubjects[recorded ?? ""] ?? [];
      if (
        recorded === undefined ||
        !subjects.includes(subject) ||
        moment.closed(session).has(subject)
      ) {
        return false;
      }
      const others = subjects.filter(
        (each) => each !== subject && !moment.closed(session).has(each)
      );
      if (
        session === moment.active &&
        others.length > 0 &&
        !others.some((each) => facts.follows.includes(each))
      ) {
        return false;
      }
      const holder = facts.holders.find((each) => each.startsWith(`${recorded}:`))?.split(":")[1];
      return holder === undefined || holder === session;
    });

  const foreign = (session: string, token: string, moment: Moment): boolean => {
    if (token === `agent(${session})`) return false;
    const subject = subjectOf(token);
    const another = other(session);
    if (AGENT.test(subject) || subject === "U" || subject === "P") {
      const fate = moment.tool(session, subject);
      if (fate.state !== "not" || fate.via !== undefined) return false;
      const theirs = moment.tool(another, subject);
      return AGENT.test(subject) || theirs.state !== "not" || theirs.via !== undefined;
    }
    if (subject === "W") {
      return !moment.child(session).has("W") && moment.everChild(another).has("W");
    }
    if (subject !== "T" && subject !== "V") return false;
    if (entitled(session, subject, moment)) return false;
    if (subject === "T" && outcomeOf(session, "T", moment) !== undefined) return false;
    if (subject === "T" && moment.tool(session, "T").state !== "not") return false;
    if (moment.child(session).has(subject)) return false;
    return (
      moment.leftOpen(another).has(subject) ||
      (subject === "T" && moment.tool(another, "T").state !== "not") ||
      moment.everChild(another).has(subject) ||
      moment.facts.some((facts) =>
        facts.granted.some((each) => {
          const [role = "", holder = ""] = each.split(":");
          const recorded = facts.recorded[session];
          return (
            holder !== session &&
            (roleSubjects[role] ?? []).includes(subject) &&
            !(
              session === moment.active &&
              moment.lineage.includes(holder) &&
              (recorded === undefined || recorded === role)
            )
          );
        })
      )
    );
  };

  const restored = (session: string, token: string, moment: Moment): boolean => {
    const subject = subjectOf(token);
    if (!moment.returned || session !== moment.active || !OWN_TOPIC.test(subject)) return false;
    const fate = moment.tool(session, subject);
    return fate.state === "own" && fate.via === undefined;
  };

  const outcomeOf = (session: string, token: string, moment: Moment): string | undefined => {
    const subject = subjectOf(token);
    if (!OWN_TOPIC.test(subject)) return undefined;
    const fate = moment.tool(session, subject);
    return fate.state === "undecided"
      ? fate.outcome
      : fate.state === "pending"
        ? undefined
        : fate.via;
  };

  const judgeTokens = (
    session: string,
    mine: readonly string[],
    base: readonly string[],
    moment: Moment
  ): { readonly left: string[]; readonly outcomes: string[] } => {
    const left: string[] = [];
    const outcomes: string[] = [];
    for (const token of base) {
      if (mine.includes(token) || foreign(session, token, moment)) continue;
      const outcome = outcomeOf(session, token, moment);
      if (outcome !== undefined) outcomes.push(outcome);
      else left.push(`-${token}`);
    }
    for (const token of mine) {
      if (base.includes(token) || restored(session, token, moment)) continue;
      const outcome = outcomeOf(session, token, moment);
      if (outcome !== undefined) outcomes.push(outcome);
      else left.push(`+${token}`);
    }
    return { left, outcomes };
  };

  const textTokens = (text: string): string[] => [...text.matchAll(TOKEN)].map((match) => match[0]);
  const strip = (text: string, tokens: ReadonlySet<string>): string =>
    text
      .replace(/\(none( new)?\)/g, "")
      .replace(LISTED_TOKEN, (match, token: string) => (tokens.has(subjectOf(token)) ? "" : match))
      .split("\n")
      .map((line) => line.replace(/(, |\s)+$/, ""))
      .join("\n");

  const carriedBy = (step: Step, session: string): string[] =>
    [
      ...step.follows,
      ...step.listener
        .map(requestOf)
        .flatMap((request) =>
          request.kind === "register" && request.session === session ? request.tokens : []
        ),
    ].map(subjectOf);
  const carriedApart = (session: string, from: number, to: number): Apart => {
    const apart: Apart = { foreign: new Set(), restored: new Set() };
    for (let at = from; at <= to; at += 1) {
      const ours = head[at];
      const theirs = main[at];
      const moment = moments[at];
      if (ours === undefined || theirs === undefined || moment === undefined) continue;
      const mine = carriedBy(ours, session);
      const base = carriedBy(theirs, session);
      for (const token of base) {
        if (!mine.includes(token) && foreign(session, token, moment)) apart.foreign.add(token);
      }
      for (const token of mine) {
        if (!base.includes(token) && restored(session, token, moment)) apart.restored.add(token);
      }
    }
    return apart;
  };

  const judgeLines = (
    session: string,
    mine: readonly string[],
    base: readonly string[],
    moment: Moment,
    apart: Apart
  ): { readonly left: boolean; readonly outcomes: string[] } => {
    const outcomes: string[] = [];
    let left = false;
    const differ = (...lines: string[]): void => {
      const outcome = lines
        .flatMap(textTokens)
        .map((token) => outcomeOf(session, token, moment))
        .find((each) => each !== undefined);
      if (outcome !== undefined) outcomes.push(outcome);
      else left = true;
    };
    const only = (line: string, carried: ReadonlySet<string>): boolean => {
      const tokens = textTokens(line).map(subjectOf);
      return tokens.length > 0 && tokens.every((token) => carried.has(token));
    };
    let ours = 0;
    let theirs = 0;
    while (ours < mine.length || theirs < base.length) {
      const line = mine[ours];
      const baseLine = base[theirs];
      if (line !== undefined && line === baseLine) {
        ours += 1;
        theirs += 1;
      } else if (line !== undefined && only(line, apart.restored)) {
        ours += 1;
      } else if (baseLine !== undefined && only(baseLine, apart.foreign)) {
        theirs += 1;
      } else if (line !== undefined && baseLine !== undefined) {
        const lineTokens = textTokens(line).map(subjectOf);
        const baseTokens = textTokens(baseLine).map(subjectOf);
        const added = lineTokens.filter((token) => !baseTokens.includes(token));
        const lost = baseTokens.filter((token) => !lineTokens.includes(token));
        const explained =
          added.length + lost.length > 0 &&
          added.every((token) => apart.restored.has(token)) &&
          lost.every((token) => apart.foreign.has(token)) &&
          strip(line, new Set(added)) === strip(baseLine, new Set(lost));
        if (!explained) differ(line, baseLine);
        ours += 1;
        theirs += 1;
      } else {
        differ(line ?? baseLine ?? "");
        if (line !== undefined) ours += 1;
        else theirs += 1;
      }
    }
    return { left, outcomes };
  };

  const callToken = (answer: ToolAnswer): string | undefined => {
    const event = scenario.events[answer.call - 1];
    if (event?.kind === "unsubscribe") return "U";
    if (event?.kind !== "subscribe") return undefined;
    return event.topic === "O" ? `agent(${other(answer.session)})` : (event.topic ?? "U");
  };
  const listOf = (answer: ToolAnswer, field: string | undefined): string[] => {
    const value =
      field === undefined ? undefined : (answer.details as Record<string, unknown>)[field];
    return Array.isArray(value) ? value.map(String) : [];
  };
  const carriedAnswer = (mine: ToolAnswer, base: ToolAnswer): boolean => {
    const move = CARRIED_ANSWER[mine.tool];
    if (move === undefined || mine.error !== base.error) return false;
    const [carried, anew] = move;
    const apart = carriedApart(mine.session, moments[mine.call]?.visitStart ?? 0, mine.call);
    const moved = new Set<string>();
    for (const [carrier, other, by] of [
      [base, mine, apart.foreign],
      [mine, base, apart.restored],
    ] as const) {
      for (const token of listOf(carrier, carried)) {
        if (listOf(other, carried).includes(token)) continue;
        const answeredAnew =
          anew === undefined ||
          (listOf(other, anew).includes(token) && !listOf(carrier, anew).includes(token));
        if (!by.has(subjectOf(token)) || !answeredAnew) return false;
        moved.add(token);
      }
    }
    if (moved.size === 0) return false;
    const rest = (answer: ToolAnswer): string =>
      JSON.stringify({
        text: strip(answer.text, moved),
        details: Object.fromEntries(
          Object.entries(answer.details as Record<string, unknown>).map(([key, value]) => [
            key,
            Array.isArray(value) ? value.filter((each) => !moved.has(each)) : value,
          ])
        ),
      });
    return rest(mine) === rest(base);
  };
  const keyOf = (answer: ToolAnswer): string => `${answer.tool}@${answer.call}`;

  const takenAnswers: string[] = [];
  for (let at = 0; at < Math.max(head.length, main.length); at += 1) {
    const ours = head[at];
    const theirs = main[at];
    const moment = moments[at];
    if (ours === undefined || theirs === undefined || moment === undefined) {
      unexplainedFound.push({
        at,
        event: ours?.event ?? theirs?.event ?? "",
        field: "requests",
        head: ours,
        main: theirs,
      });
      continue;
    }
    const session = moment.active;
    const report = (
      field: Difference["field"],
      outcomes: readonly string[],
      left: boolean,
      [headValue, mainValue]: readonly [unknown, unknown] = [
        ours[field as keyof Step],
        theirs[field as keyof Step],
      ]
    ) => {
      const difference = { at, event: ours.event, field, head: headValue, main: mainValue };
      if (left) unexplainedFound.push(difference);
      for (const outcome of new Set(outcomes)) named.push({ ...difference, outcome });
    };

    const previous = moments[at - 1] ?? moment;
    const foreignHere = (who: string, token: string): boolean =>
      foreign(who, token, moment) || foreign(who, token, previous);
    const ourRequests = ours.listener.map(requestOf);
    const theirAll = theirs.listener.map(requestOf);
    const lastRegistered = (who: string): readonly string[] | undefined => {
      for (let back = at - 1; back >= 0; back -= 1) {
        const found = (head[back]?.listener ?? [])
          .map(requestOf)
          .findLast((request) => request.kind === "register" && request.session === who);
        if (found !== undefined) return found.tokens;
      }
      return undefined;
    };
    const kept = (who: string, tokens: readonly string[]) =>
      JSON.stringify(tokens.filter((token) => !foreignHere(who, token)));
    const owed = new Map<string, number>();
    const owe = (who: string, change: number) => owed.set(who, (owed.get(who) ?? 0) + change);
    const takenBack = new Set<number>();
    theirAll.forEach((request, index) => {
      const line = `${request.session}: ${request.tokens.join(" ")}`;
      if (request.kind === "unsubscribe") {
        if (
          request.tokens.length > 0 &&
          request.tokens.every((token) => foreignHere(request.session, token)) &&
          !ourRequests.some(
            (each) =>
              each.kind === "unsubscribe" &&
              each.session === request.session &&
              request.tokens.every((token) => each.tokens.includes(token))
          )
        ) {
          takenBack.add(index);
          owe(request.session, 1);
        }
      } else if (request.kind === "answer") {
        const taken = takenAnswers.indexOf(line);
        if (taken !== -1) {
          takenAnswers.splice(taken, 1);
          takenBack.add(index);
          return;
        }
        const refusedToken = request.answer?.startsWith("403")
          ? request.answer.slice(3)
          : undefined;
        if (
          refusedToken !== undefined &&
          request.tokens.includes(refusedToken) &&
          foreignHere(request.session, refusedToken) &&
          !ours.listener.includes(request.entry)
        ) {
          owe(request.session, 1);
        }
      } else if (request.kind === "register") {
        const before = lastRegistered(request.session);
        if (
          (owed.get(request.session) ?? 0) > 0 &&
          before !== undefined &&
          kept(request.session, request.tokens) === kept(request.session, before)
        ) {
          takenBack.add(index);
          owe(request.session, -1);
          takenAnswers.push(line);
        }
      }
    });
    const theirRequests = theirAll.filter((_, index) => !takenBack.has(index));
    {
      const outcomes: string[] = [];
      let left = ourRequests.length !== theirRequests.length;
      const own = (fate: ToolFate) => fate.state !== "not" || fate.via !== undefined;
      ourRequests.forEach((request, index) => {
        const base = theirRequests[index];
        if (base === undefined || request.entry === base.entry) return;
        if (
          request.kind !== base.kind ||
          request.session !== base.session ||
          request.answer !== base.answer ||
          request.kind === "claim" ||
          request.kind === "claimed"
        ) {
          left = true;
          return;
        }
        const judged = judgeTokens(request.session, request.tokens, base.tokens, moment);
        outcomes.push(...judged.outcomes);
        const spared = (token: string) => {
          const subject = subjectOf(token.slice(1));
          return (
            request.kind === "unsubscribe" &&
            token.startsWith("+") &&
            OWN_TOPIC.test(subject) &&
            !own(moment.tool(request.session, subject)) &&
            own(moment.tool(other(request.session), subject))
          );
        };
        if (judged.left.some((token) => !spared(token))) left = true;
      });
      if (left || outcomes.length > 0) {
        report("requests", outcomes, left, [ours.listener, theirs.listener]);
      }
    }

    {
      const outcomes: string[] = [];
      let left = false;
      const differ = (answer: ToolAnswer): void => {
        const token = callToken(answer);
        const outcome = token === undefined ? undefined : outcomeOf(answer.session, token, moment);
        if (outcome !== undefined) outcomes.push(outcome);
        else left = true;
      };
      const ourKeys = ours.answered.map(keyOf);
      const theirKeys = theirs.answered.map(keyOf);
      for (const answer of ours.answered) {
        const base = theirs.answered.find((each) => keyOf(each) === keyOf(answer));
        if (base === undefined) differ(answer);
        else if (JSON.stringify(answer) !== JSON.stringify(base) && !carriedAnswer(answer, base)) {
          differ(answer);
        }
      }
      for (const base of theirs.answered) if (!ourKeys.includes(keyOf(base))) differ(base);
      const inBoth = (keys: readonly string[], others: readonly string[]) =>
        JSON.stringify(keys.filter((key) => others.includes(key)));
      if (inBoth(ourKeys, theirKeys) !== inBoth(theirKeys, ourKeys)) left = true;
      if (left || outcomes.length > 0) report("answered", outcomes, left);
    }

    const apart = carriedApart(session, moment.visitStart, at);
    for (const field of ["noted", "notices"] as const) {
      const judged = judgeLines(session, ours[field], theirs[field], moment, apart);
      if (judged.left || judged.outcomes.length > 0) report(field, judged.outcomes, judged.left);
    }

    const follows = judgeTokens(session, ours.follows, theirs.follows, moment);
    if (follows.left.length > 0 || follows.outcomes.length > 0) {
      report("follows", follows.outcomes, follows.left.length > 0);
    }

    if (ours.frame !== theirs.frame) {
      const happened = scenario.events[at - 1];
      const topic = happened?.kind === "frame" ? happened.topic : undefined;
      const parts = (frame: string | undefined) => ({
        shown: frame?.startsWith("shown,") === true,
        replies: frame?.split(", ")[1]?.split(",") ?? [],
      });
      const mine = parts(ours.frame);
      const base = parts(theirs.frame);
      const outcome = topic === undefined ? undefined : outcomeOf(session, topic, moment);
      const [shownSide, skippedSide] = base.shown ? [base, mine] : [mine, base];
      const excused =
        topic !== undefined &&
        mine.shown !== base.shown &&
        skippedSide.replies.includes("done") &&
        shownSide.replies.some((reply) => reply === "received" || reply === "done") &&
        (base.shown ? apart.foreign : apart.restored).has(topic);
      if (!excused) report("frame", outcome === undefined ? [] : [outcome], outcome === undefined);
    }

    if (JSON.stringify(ours.held) !== JSON.stringify(theirs.held)) report("held", [], true);

    if (ours.refused !== theirs.refused) report("refused", [], true);
    else if (ours.refused !== undefined) refused.push(`${at}: ${ours.event} ${ours.refused}`);

    if (at === head.length - 1 && (!ours.settled || !theirs.settled)) report("settled", [], true);

    if (moment.returned) {
      const missing = theirs.follows.filter(
        (token) => !ours.follows.includes(token) && !foreign(session, token, moment)
      );
      if (missing.length > 0) {
        unexplainedFound.push({
          at,
          event: ours.event,
          field: "carried",
          head: { follows: ours.follows },
          main: { follows: missing },
        });
      }
      const registrationsOf = (requests: readonly Request[]) =>
        requests
          .filter((request) => request.kind === "register" && request.session === session)
          .map((request) => request.tokens);
      const mine = registrationsOf(ourRequests);
      registrationsOf(theirRequests).forEach((tokens, index) => {
        const lost = tokens.filter(
          (token) => !(mine[index] ?? []).includes(token) && !foreign(session, token, moment)
        );
        if (lost.length > 0) {
          unexplainedFound.push({
            at,
            event: ours.event,
            field: "carried",
            head: { registration: index, tokens: mine[index] ?? [] },
            main: { registration: index, missing: lost },
          });
        }
      });
    }
  }
  return { unexplained: unexplainedFound, named, refused };
}

/** The differences between this head's steps and main's that f09d4197's class and the named outcomes do not explain. */
export function unexplained(
  scenario: Scenario,
  head: readonly Step[],
  main: readonly Step[]
): Difference[] {
  return compare(scenario, head, main).unexplained;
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
const roleTopicsOf = (scenario: Scenario) => ({
  [ROLES.R]: [TOPICS.T],
  [ROLES.S]: scenario.sharedT === false ? [TOPICS.V] : [TOPICS.T, TOPICS.V],
});
const OTHER = "ses_other";
const PEER = "ses_peer";
const ROLE_LANE = "notifications.role.";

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

const DRAIN_ROUNDS = 20;

async function observe(entry: string, query: string, scenario: Scenario): Promise<Step[]> {
  const ids = { A: `ses_${query}_a`, B: `ses_${query}_b` };
  const names: readonly (readonly [string, string])[] = [
    [agent(PEER), "P"],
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
      listener: [],
      answered: [],
      noted: [],
      notices: [],
      follows: [],
      active: "",
      granted: [],
      holders: [],
      recorded: {},
      held: [],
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
    step.listener.push(
      `answer ${plain(session)}: ${topics.map(plain).sort().join(" ")} = ${answer}`
    );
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
    step.listener.push(`claimed ${plain(session)} ${plain(role)} = ${answer}`);
    const lane = `${ROLE_LANE}${role}`;
    if (answer === "grant") {
      const previous = holders.get(role);
      if (previous !== undefined && previous !== session) rows.get(previous)?.delete(lane);
      write(session, [lane]);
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
      const line = `${plain(session)}: ${topics.map(plain).sort().join(" ")}`;
      step.listener.push(`register ${line}`);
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
      const line = `${plain(session)}: ${topics.map(plain).sort().join(" ")}`;
      step.listener.push(`unsubscribe ${line}`);
      for (const topic of topics) {
        rows.get(session)?.delete(topic);
        const role = topic.startsWith(ROLE_LANE) ? topic.slice(ROLE_LANE.length) : undefined;
        if (role !== undefined && holders.get(role) === session) holders.delete(role);
        if (role !== undefined && granted.get(role) === session) granted.delete(role);
      }
      return response({});
    }
    if (path === "/v1/roles/set" || path === "/v1/roles/set-if-holder") {
      const session = String(body.session_id);
      const role = String(body.role);
      step.listener.push(`claim ${plain(session)} ${plain(role)}`);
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
      sendMessage: (message: Parameters<typeof fixture.pi.sendMessage>[0], options: unknown) => {
        const details = "details" in message ? message.details : undefined;
        if (typeof details === "object" && details !== null && "localNotice" in details) {
          step.notices.push(`handed: ${plain(message.content)}`);
        }
        fixture.pi.sendMessage(message, options);
      },
      appendEntry: (customType: string, data: unknown) => {
        fixture.pi.appendEntry(customType, data);
        transcript().push(custom(customType, data));
        const content =
          typeof data === "object" && data !== null && "content" in data ? data.content : undefined;
        if (customType === REPLAY_NOTICE_ENTRY && typeof content === "string") {
          step.notices.push(`held: ${plain(content)}`);
        }
      },
    } as unknown as PiApi);
    const started = natsState.statusReaders.length;
    const act = (tool: string, running: Promise<unknown> | undefined): void => {
      const call = steps.length - 1;
      const session = plain(host);
      void Promise.resolve(running).then(
        (result) => {
          const told = result as ToolResult | undefined;
          if (told?.content === undefined) return;
          step.answered.push({
            tool,
            call,
            session,
            text: plain(told.content.map((each) => each.text).join(" | ")),
            details: JSON.parse(plain(JSON.stringify(told.details ?? {}))),
            ...(told.isError === true ? { error: "isError" as const } : {}),
          });
        },
        (error: unknown) =>
          step.answered.push({
            tool,
            call,
            session,
            text: plain(error instanceof Error ? error.message : String(error)),
            error: "threw",
          })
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
      step.holders = [...holders].map(([role, holder]) => plain(`${role}:${holder}`)).sort();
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
      step.held = parked.map((each) => each.kind).sort();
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
          children.delete(host);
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
          if (!release("registration", event.answer)) {
            holdRegistration = false;
            step.refused = "answers nothing: no registration is held";
          }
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
        case "child":
        case "childRemoval": {
          const relay = resolveSubagentTopicRelay(`/tmp/${host}/Scout.jsonl`, "ses_child");
          if (relay === undefined) {
            step.answered.push({
              tool: event.kind,
              call: steps.length - 1,
              session: plain(host),
              text: "no relay",
            });
            break;
          }
          const known = children.get(host);
          if (event.kind === "childRemoval") {
            if (known === undefined) {
              step.answered.push({
                tool: "childRemoval",
                call: steps.length - 1,
                session: plain(host),
                text: "no child",
              });
              break;
            }
            act(
              "childRemoval",
              relay.unsubscribe(known, [TOPICS[event.topic]]).then((removed) => ({
                content: [{ type: "text", text: `removed [${removed.join(",")}]` }],
                details: { removed },
              }))
            );
            break;
          }
          const target = known ?? { topics: new Map(), open: () => true, deliver: () => undefined };
          children.set(host, target);
          act(
            "child",
            relay.subscribe(target, [TOPICS[event.topic]]).then(({ added, already, refused }) => ({
              content: [{ type: "text", text: `refused [${refused.join(",")}]` }],
              details: { added, already, refused },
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
          const reply = replies(inbox);
          step.frame = `${shown(`peer message ${text}`) ? "shown" : "not shown"}, ${
            reply.length === 0 ? "unanswered" : reply.join(",")
          }`;
          break;
        }
        case "subscribe":
          act(
            "subscribe",
            tool("envoy_subscribe", {
              topics: [
                event.topic === "P"
                  ? agent(PEER)
                  : event.topic === "O"
                    ? agent(host === ids.A ? ids.B : ids.A)
                    : TOPICS[event.topic ?? "U"],
              ],
            })
          );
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
    holdRegistration = false;
    parkClaim = false;
    if (interestMode === "held") interestMode = "known";
    if (holderMode === "held") holderMode = "known";
    for (let round = 0; round < DRAIN_ROUNDS && parked.length > 0; round += 1) {
      for (const held of parked.splice(0)) {
        held.resume(
          held.kind === "claim" ? "grant" : held.kind === "registration" ? "200" : "known"
        );
      }
      await quiet();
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

const withRoleTopics = async <T>(scenario: Scenario, body: () => Promise<T>): Promise<T> => {
  const previous = process.env.ENVOY_ROLE_TOPICS;
  process.env.ENVOY_ROLE_TOPICS = JSON.stringify(roleTopicsOf(scenario));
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
  const run = <T>(scenario: Scenario, body: () => Promise<T>): Promise<T> =>
    withRoleTopics(scenario, () =>
      withEnvoyTimings({ passDeadlineMs: UNRACED_PASS_DEADLINE_MS }, body)
    );
  return {
    both: (scenario) =>
      run(scenario, async () => {
        runs += 1;
        const head = await observe(entries.head, `rd${runs}h`, scenario);
        const main = await observe(entries.main, `rd${runs}m`, scenario);
        return { head, main };
      }),
    seen: (build, scenario) => {
      runs += 1;
      return run(scenario, () => observe(entries[build], `rf${runs}${build}`, scenario));
    },
  };
}

const SEED = Number(process.env.ROLE_DIFFERENTIAL_SEED ?? "1");
const SEQUENCES = generate(SEED, 400);
const SEED_PARTS = 10;

/**
 * Declares the rows of one of the equal parts of the seed's sequences, numbered from 1: each sequence runs
 * against both builds, and the row fails on any difference f09d4197's class and the named outcomes do not
 * explain. The seed is `ROLE_DIFFERENTIAL_SEED` (1 when unset). Each row prints the named outcomes and
 * refused answer events it met, and with `ROLE_DIFFERENTIAL_RESULTS` set appends its verdict to that file
 * as one JSON line.
 */
export function describeSeedPart(part: number): void {
  const { both } = useRoleDifferential();
  const size = SEQUENCES.length / SEED_PARTS;
  const rows = SEQUENCES.map(
    (scenario, index) => [index, describeScenario(scenario), scenario] as const
  ).slice((part - 1) * size, part * size);
  describe(`seed ${SEED}, part ${part} of ${SEED_PARTS}: this build's role half against main's`, () => {
    test.each(rows)(
      "sequence %p differs from main's only as f09d4197's class allows: %s",
      (index, name, scenario) =>
        inRow(async () => {
          const began = performance.now();
          const { head, main } = await both(scenario);
          const verdict = compare(scenario, head, main);
          const results = process.env.ROLE_DIFFERENTIAL_RESULTS;
          if (results !== undefined) {
            appendFileSync(
              results,
              `${JSON.stringify({ seed: SEED, index, name, ms: Math.round(performance.now() - began), ...verdict, head, main })}\n`
            );
          }
          if (verdict.named.length > 0 || verdict.refused.length > 0) {
            console.log(
              `seed ${SEED} sequence ${index} (${name}): named ${JSON.stringify(
                verdict.named.map(({ at, field, outcome }) => ({ at, field, outcome }))
              )}, refused ${JSON.stringify(verdict.refused)}`
            );
          }
          expect(verdict.unexplained).toEqual([]);
        })()
    );
  });
}
