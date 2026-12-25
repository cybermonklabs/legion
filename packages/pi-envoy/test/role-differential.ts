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
/** The sessions the host moves between: A, where it starts; B, whose transcript may record role S; and C, which records nothing. */
export type Session = "A" | "B" | "C";
/**
 * The topics a session's own tool call can follow: U, which no role names; T, which role R names; P, a
 * peer session's agent subject; and O, the agent subject of another session of the process (B's for A,
 * A's for B and C). Registration leaves P and O out, so the session follows them only locally.
 */
export type ToolTopic = "U" | "T" | "P" | "O";

/**
 * One event of a sequence the differential harness runs against both builds. A switch with no `to` goes
 * from A to B, from B to A and from C to A. `switch(none)` moves the host with no session event and runs
 * a heartbeat; `move` moves it with no session event and runs nothing. `hold` holds the registration of
 * the reconnect it starts, `park` the next registration whatever sends it; `answer` answers the oldest
 * held registration. `drop` loses every replay-state write of the session the host is on until the host
 * moves. `reads` sets how the listener answers interest and holder reads from now on and answers those
 * it holds; `read` answers only the oldest held interest read.
 */
export type Event =
  | {
      readonly kind: "switch";
      readonly reason: "fork" | "new" | "resume" | "none";
      readonly to?: Session;
    }
  | { readonly kind: "move"; readonly to?: Session }
  | { readonly kind: "claim"; readonly role: "R" | "S" }
  | { readonly kind: "claimed"; readonly answer: ClaimAnswer }
  | { readonly kind: "hold" }
  | { readonly kind: "park" }
  | { readonly kind: "answer"; readonly answer: RegistrationAnswer }
  | { readonly kind: "reads"; readonly interest: ReadMode; readonly holder: ReadMode }
  | { readonly kind: "read"; readonly answer: "known" | "unknown" }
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
  | { readonly kind: "drop" }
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
 * agent's notices, the follows of the session the plugin is bound to (`envoy_whoami`'s session, which
 * after a move with no session event stays the left one until a pass applies the move) and the frame's
 * fate. The rest is the context the comparison reads: the session the host is on, the roles the listener
 * granted and the holder it names for each, the role each transcript records, the requests the listener
 * still held, and an answer event that found nothing to answer.
 */
export interface Step {
  readonly event: string;
  readonly listener: string[];
  readonly answered: ToolAnswer[];
  readonly noted: string[];
  readonly notices: string[];
  follows: readonly string[];
  bound: string;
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
const SESSIONS: readonly Session[] = ["A", "B", "C"];
const EVENTS_AT_MOST = 10;

const MENU: readonly (readonly [number, Event])[] = [
  [3, { kind: "switch", reason: "fork" }],
  [3, { kind: "switch", reason: "new" }],
  [3, { kind: "switch", reason: "resume" }],
  [2, { kind: "switch", reason: "none" }],
  [3, { kind: "move" }],
  [2, { kind: "claim", role: "R" }],
  [2, { kind: "claim", role: "S" }],
  [1, { kind: "claimed", answer: "grant" }],
  [1, { kind: "claimed", answer: "409" }],
  [1, { kind: "claimed", answer: "409self" }],
  [2, { kind: "hold" }],
  [3, { kind: "park" }],
  ...READ_MODES.flatMap((interest) =>
    READ_MODES.map((holder) => [1, { kind: "reads", interest, holder }] as const)
  ),
  [1, { kind: "read", answer: "known" }],
  [1, { kind: "read", answer: "unknown" }],
  [1, { kind: "removal", topic: "T" }],
  [1, { kind: "removal", topic: "U" }],
  [1, { kind: "child", topic: "W" }],
  [1, { kind: "child", topic: "T" }],
  [1, { kind: "childRemoval", topic: "W" }],
  [1, { kind: "childRemoval", topic: "T" }],
  [1, { kind: "frame", topic: "T", stored: "before" }],
  [1, { kind: "frame", topic: "T", stored: "between" }],
  [1, { kind: "frame", topic: "T", stored: "now" }],
  [1, { kind: "frame", topic: "U", stored: "now" }],
  [1, { kind: "frame", topic: "V", stored: "now" }],
  [3, { kind: "subscribe" }],
  [2, { kind: "subscribe", topic: "T" }],
  [1, { kind: "subscribe", topic: "P" }],
  [1, { kind: "subscribe", topic: "O" }],
  [2, { kind: "unsubscribe" }],
  [1, { kind: "drop" }],
  [2, { kind: "heartbeat" }],
];
const ANSWERS: readonly (readonly [number, RegistrationAnswer])[] = [
  [2, "200"],
  [2, "403T"],
  [2, "403U"],
  [1, "403V"],
  [3, "503"],
  [2, "lost"],
];
const STARTS: readonly Start[] = ["plain", "own", "holds", "opened", "clock", "removed"];

/**
 * The sequences a seed draws: up to ten events each, the host moving between A, B and C by switches and
 * silent moves. A new or fork switch drawn to a session the host was already on is a resume, since Pi
 * gives a new or forked session an id it never had. Each hold and park is drawn with its answer at a
 * later position, so no registration is held unanswered and an answer can land before or after the
 * switches that follow its hold.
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
    const events: (Event | undefined)[] = Array(1 + Math.floor(draw() * EVENTS_AT_MOST)).fill(
      undefined
    );
    let host: Session = "A";
    const visited = new Set<Session>([host]);
    for (let at = 0; at < events.length; at += 1) {
      if (events[at] !== undefined) continue;
      for (;;) {
        const event = choose(MENU);
        if (event.kind === "hold" || event.kind === "park") {
          const later = events.flatMap((each, index) =>
            index > at && each === undefined ? [index] : []
          );
          const answerAt = later[Math.floor(draw() * later.length)];
          if (answerAt === undefined) continue;
          events[answerAt] = { kind: "answer", answer: choose(ANSWERS) };
        }
        if (event.kind === "switch" || event.kind === "move") {
          const others = SESSIONS.filter((session) => session !== host);
          const to = others[Math.floor(draw() * others.length)] ?? "A";
          events[at] =
            event.kind === "switch" &&
            (event.reason === "new" || event.reason === "fork") &&
            visited.has(to)
              ? { ...event, reason: "resume", to }
              : { ...event, to };
          visited.add(to);
          host = to;
        } else {
          events[at] = event;
        }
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

/**
 * A difference on a token one of main's outcomes left undecided, named with that outcome. It is still a
 * difference: the head has to reach main's outcome for the token, so a row fails on it as on any other.
 */
export interface NamedOutcome extends Difference {
  readonly outcome: string;
}

/** What the comparison of one sequence found: what no class explains, the differences named by main's outcomes, and refused answer events. */
export interface Verdict {
  readonly unexplained: Difference[];
  readonly named: NamedOutcome[];
  readonly refused: string[];
}

/** Main's outcomes for a tool topic it left undecided, which name a difference on that topic. */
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
      readonly sender: string;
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
  readonly roleClosed: (session: string) => ReadonlySet<string>;
  readonly late: ReadonlySet<string>;
  readonly facts: readonly Facts[];
  readonly visitStart: number;
}

const other = (session: string): string => (session === "A" ? "B" : "A");
const AGENT = /^agent\((A|B|C)\)$/;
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
const OWN_TOPIC = /^(U|T|P|agent\((A|B|C)\))$/;
const LOCAL_ONLY = /^(P|agent\((A|B|C)\))$/;
const TOKEN = /agent\((?:A|B|C)\)|\b[PTUVW]\*?(?![\w(])/g;
const LISTED_TOKEN = /(agent\((?:A|B|C)\)|\b[PTUVW]\*?(?![\w(]))(, | )?/g;
const CARRIED_ANSWER: Readonly<Record<string, readonly [string, string | undefined]>> = {
  subscribe: ["already", "added"],
  unsubscribe: ["removed", undefined],
};
const REFUSAL_NOTICE = /notice: Envoy topics refused|^envoy: the listener refused /;
const INBOUND_RESTORED = /notice: Envoy inbound restored|^envoy: inbound messages are back$/;
const SHOWN_FRAME = "shown, received";
const SKIPPED_FRAME = "not shown, received,done";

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
 * task subagent topics; the role facts main's listener and transcripts held; an unheld opening a
 * session left open, until it closes, is replaced or is claimed again; a held role's subjects main
 * took out of another session's row, which stop being the holder's own until it claims the role, is
 * granted it, or comes back while holder reads are answered; and each grant that landed while the host
 * was not on its holder's session, until the role's next answer on the host's session.
 */
function model(scenario: Scenario, head: readonly Step[], main: readonly Step[]): Moment[] {
  const roleSubjects = roleSubjectsOf(scenario);
  const fates: Record<string, Record<string, ToolFate>> = {
    A: { U: { state: scenario.start === "own" ? "own" : "not" } },
    B: {},
    C: {},
  };
  const perSession = () =>
    Object.fromEntries(SESSIONS.map((session) => [session, new Set<string>()]));
  const children: Record<string, Set<string>> = perSession();
  const everChildren: Record<string, Set<string>> = perSession();
  const closed: Record<string, Set<string>> = perSession();
  const roleClosed: Record<string, Set<string>> = perSession();
  const late = new Set<string>();
  let holderRead = "known";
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
    const claimedRoles = (main[at - 1]?.listener ?? []).flatMap((entry) =>
      entry.startsWith("claimed ") ? [entry.split(" ")[2] ?? ""] : []
    );
    if (claimedRoles.length > 0) {
      expire(claimedRoles.flatMap((role) => roleSubjects[role] ?? []));
    }
    if (event?.kind === "switch" || event?.kind === "move") {
      const from = active;
      const to = event.to ?? other(from);
      for (const [token, fate] of Object.entries(fates[from] ?? {})) {
        if (fate.state === "pending" && !fate.sent) undecide(from, token, OUTCOMES.neverSent);
      }
      const reason = event.kind === "move" ? "none" : event.reason;
      if (reason === "fork") continues.set(to, from);
      else if (reason !== "none") continues.delete(to);
      else if (!known.has(to)) continues.set(to, from);
      known.add(from).add(to);
      const last = main[at - 1];
      const opened = [
        last?.recorded[from],
        ...(last?.holders ?? []).flatMap((each) => {
          const [role = "", holder = ""] = each.split(":");
          return holder === from ? [role] : [];
        }),
      ];
      const openedSubjects = opened.flatMap((role) => roleSubjects[role ?? ""] ?? []);
      leftOpen.set(
        from,
        new Set((last?.follows ?? []).filter((token) => openedSubjects.includes(token)))
      );
      leftOpen.delete(to);
      if (holderRead === "known") roleClosed[to]?.clear();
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
      case "reads":
        holderRead = event.holder;
        break;
      case "subscribe": {
        const token = event.topic === "O" ? `agent(${other(active)})` : (event.topic ?? "U");
        if (failed("subscribe", /^Could not/)) break;
        if (fateOf(active, token).state === "own") break;
        if (LOCAL_ONLY.test(token)) {
          setFate(active, token, { state: "own" });
          break;
        }
        setFate(active, token, {
          state: "pending",
          kind: "subscribe",
          sent: false,
          visit,
          sender: head[at - 1]?.bound || active,
        });
        break;
      }
      case "unsubscribe":
        if (fateOf(active, "U").state !== "not") {
          setFate(active, "U", {
            state: "pending",
            kind: "unsubscribe",
            sent: false,
            visit,
            sender: head[at - 1]?.bound || active,
          });
        }
        break;
      case "removal":
        if (step.frame !== "no relay") {
          setFate(active, event.topic, { state: "not" });
          closed[active]?.add(event.topic);
          if (!(main[at]?.follows ?? []).includes(event.topic)) expire([event.topic]);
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
        roleClosed[active]?.clear();
        break;
    }
    const holderOf = (role: string): string | undefined =>
      [...(main[at]?.holders ?? []), ...(main[at - 1]?.holders ?? [])]
        .find((each) => each.startsWith(`${role}:`))
        ?.split(":")[1];
    for (const { kind, session, tokens, entry } of (main[at]?.listener ?? []).map(requestOf)) {
      if (kind === "claimed") {
        const [, holder = "", role = "", , answer = ""] = entry.split(" ");
        if (answer === "grant") {
          for (const subject of roleSubjects[role] ?? []) roleClosed[holder]?.delete(subject);
        }
        if (answer === "grant" || answer === "409self") {
          for (const each of [...late]) if (each.startsWith(`${role}:`)) late.delete(each);
          if (answer === "grant" && holder !== active) late.add(`${role}:${holder}`);
        }
      }
      if (kind !== "unsubscribe") continue;
      for (const [role, subjects] of Object.entries(roleSubjects)) {
        const holder = holderOf(role);
        if (holder === undefined || holder === session) continue;
        for (const token of tokens) {
          if (subjects.includes(subjectOf(token))) roleClosed[holder]?.add(subjectOf(token));
        }
      }
    }
    const askers = (sender: string, token: string): readonly string[] => {
      const pending = SESSIONS.filter((each) => {
        const fate = fateOf(each, token);
        return fate.state === "pending" && fate.sender === sender;
      });
      return pending.length > 0 ? pending : [sender];
    };
    for (const { kind, session, tokens, answer = "" } of step.listener.map(requestOf)) {
      const owned = tokens.map(subjectOf).filter((each) => OWN_TOPIC.test(each));
      const refused = answer.startsWith("403") ? answer.slice(3) : undefined;
      if (kind === "answer" && refused !== undefined && tokens.includes(refused)) {
        if (session === active) closed[session]?.add(refused);
        expire([refused]);
      }
      for (const token of owned) {
        for (const who of askers(session, token)) {
          const fate = fateOf(who, token);
          if (kind === "register") {
            if (fate.state === "pending" && fate.kind === "subscribe" && !fate.sent) {
              setFate(who, token, { ...fate, sent: true, visit });
            }
          } else if (kind === "unsubscribe") {
            if (fate.state === "pending" && fate.kind === "unsubscribe") {
              setFate(who, token, { state: "not" });
            }
          } else if (kind === "answer") {
            const away = who !== active || (fate.state === "pending" && fate.visit !== visit);
            if (answer === "503" || answer === "lost") {
              if (fate.state === "pending" && fate.kind === "subscribe") {
                undecide(who, token, answer === "503" ? OUTCOMES["503"] : OUTCOMES.lost);
              }
            } else if (refused === token) {
              if (fate.state === "not") continue;
              if (away && fate.state !== "undecided") undecide(who, token, OUTCOMES.leftCall);
              else {
                setFate(who, token, {
                  state: "not",
                  via: fate.state === "undecided" ? fate.outcome : undefined,
                });
              }
            } else if (refused === undefined) {
              if (
                (fate.state === "pending" && fate.kind === "subscribe") ||
                fate.state === "undecided"
              ) {
                setFate(who, token, {
                  state: "own",
                  via: fate.state === "undecided" ? fate.outcome : undefined,
                });
              }
            }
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
      roleClosed: Object.fromEntries(
        Object.entries(roleClosed).map(([key, value]) => [key, new Set(value)])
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
      roleClosed: (session) => snapshot.roleClosed[session] ?? new Set(),
      late: new Set(late),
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
 *   a U or P the session's tool calls and answers left it without while another session's did not; a
 *   task subagent topic of another session; or a role subject the session is not entitled to (it
 *   holds no role naming it, no hold continues into it, and its transcript records no role naming it
 *   whose opening stands and shows), which another session's hold that does not continue into it,
 *   the subjects of the role it records that main followed when the host left it (until the step
 *   after a claim lands, the subject is removed or refused, or the host returns to it), its tool call
 *   or its task subagent follows. The session's own entitlement is decided first.
 * - main's missing restored token: a U, T, P or O the session's own tool calls made its own, which
 *   this head follows or registers, never unsubscribes, after the host returned to the session and
 *   main does not.
 * - main taking a foreign token back: main's unsubscribe of only foreign tokens, when this head sent no
 *   unsubscribe of the session sharing a token with it in the step, or its refusal of a foreign token,
 *   and the next registration of that session
 *   it sends after it, in that step or a later one (with that registration's answer and, if accepted,
 *   the inbound-restored notices it brings, which this head may give later), when that registration is
 *   no retry of a 503 or lost answer and its other tokens equal this head's previous registration.
 *   Each registration of the session this head sent in the step with the same tokens apart from
 *   foreign ones, and no retry, pairs with one such registration of main's, in order; only main's
 *   surplus is taken back.
 * - main's earlier carry: a token main registered for the session in an earlier step as foreign, which
 *   the session does not own now, and which main follows or registers again from that row.
 * - another session's own: a T, V, U or P that another session owns by tool and this session does
 *   not, missing here where main has it, when both builds' listeners name the same role holders and
 *   both builds' transcripts record the same roles at the step, and this session's recorded role does
 *   not name the token; f09d4197's goal holds even where the listener names this session as the holder
 *   of a role naming the token.
 * - this head catching up: a registration main did not need because main's row for the session, or
 *   its carry in the visit, already held every token of it, whose new tokens (new to the session's row,
 *   or to this head's previous registration of the session in the step) other than the session's
 *   agent subject are the session's own now and main carried as foreign earlier in the visit (with its
 *   answer, and, if accepted, the inbound-restored notices of that step); and an unsubscribe of tokens
 *   the session does not own, which main carried as foreign in the visit or which only another
 *   session owns by tool. Each is taken out only while this head's step holds more requests than
 *   main's, unsubscribes before registrations.
 * - a token carried apart: one main carried as foreign, or this head carried as restored, in the
 *   visit so far. A tool answer may differ only by moving one such token (a subscribe answers it
 *   `already` in the build that carried it and `added` in the other, or lists it `already` in the build
 *   that carried it when both answer a call the host left; an unsubscribe removes it only in the build
 *   that carried it), every other field equal, landing in the same step or not; a notice only by a
 *   refusal of such a token that the build's listener made in that step; and a frame of its topic only
 *   as `shown, received` in the build that carried it and `not shown, received,done` in the other.
 * A request, a take-back and each registration main sends for a returned session are judged with the
 * role holders, grants and transcript role records as of its place in the log, and a token the session
 * is entitled to there is never excused by an earlier moment. A
 * registration's role subject counts as the session's own only if the registration carries the
 * role's other subjects too and the listener named the session as the role's holder before it; a held
 * role's subject counts as the holder's own on its visit only while main follows the role's other
 * subjects too; and a
 * holder's role subject stops being its own once main takes it out of another session's row, until the
 * holder claims the role, is granted it, or comes back while holder reads are answered. A grant that
 * lands while the host is not on its holder's session is the holder's alone: a session continuing the
 * holder takes it on only once a claim of the role is answered on that session. Follows
 * are judged as the session each build's plugin is bound to (`envoy_whoami`), which after a move with
 * no session event stays the left one until a pass applies the move; both builds must be bound alike.
 * They are judged with the model as it stood when the host was last on that session, and with the
 * role grants and holders as they stand at the step.
 * A tool call's fate follows the registrations of the session its plugin was bound to at the call,
 * and a call never sent before the host left owns nothing. A difference on a token whose outcome main
 * left undecided (a 503 or a lost answer, never sent before the host left, or answered after the host
 * left) is named with that outcome, and so is a different `role_set` answer to a claim whose host left
 * its session while the claim ran (the tool-aba answer). The listener's log, each request and each
 * answer, is compared in
 * order with nothing grouped or merged; so are the tool answers, each with its details and paired with
 * its call, the UI notifications and the agent's notices. So are the frame's fate (shown, and its
 * reply), the held requests and an answer event that found nothing to answer. A sequence must end
 * settled. For a session after the host returned to it, main's follows and each registration main
 * sends for it, in order, may hold no token beyond the follows and the registration at that place of
 * this head's, unless the token is foreign or main's earlier carry.
 */
export function compare(scenario: Scenario, head: readonly Step[], main: readonly Step[]): Verdict {
  const moments = model(scenario, head, main);
  const roleSubjects = roleSubjectsOf(scenario);
  const unexplainedFound: Difference[] = [];
  const named: NamedOutcome[] = [];
  const refused: string[] = [];

  const grantedTo = (session: string, subject: string, moment: Moment, facts: Facts): boolean =>
    facts.granted.some((each) => {
      const [role = "", holder = ""] = each.split(":");
      const recorded = facts.recorded[session];
      return (
        (roleSubjects[role] ?? []).includes(subject) &&
        (holder === session ||
          (session === moment.active &&
            moment.lineage.includes(holder) &&
            (recorded === undefined || recorded === role) &&
            !moment.late.has(each)))
      );
    });

  const entitled = (session: string, subject: string, moment: Moment): boolean =>
    moment.facts.some((facts) => {
      const grantedHere = facts.granted.some((each) => each.endsWith(`:${session}`));
      const heldHere = facts.holders.some((each) => {
        const [role = "", holder = ""] = each.split(":");
        const subjects = roleSubjects[role] ?? [];
        const others = subjects.filter(
          (other) =>
            other !== subject &&
            !moment.closed(session).has(other) &&
            !moment.roleClosed(session).has(other)
        );
        return (
          !grantedHere &&
          holder === session &&
          subjects.includes(subject) &&
          !moment.closed(session).has(subject) &&
          !moment.roleClosed(session).has(subject) &&
          !(
            session === moment.active &&
            others.length > 0 &&
            !others.some((other) => facts.follows.includes(other))
          )
        );
      });
      if (heldHere) return true;
      if (grantedTo(session, subject, moment, facts)) return true;
      const recorded = facts.recorded[session];
      const subjects = roleSubjects[recorded ?? ""] ?? [];
      if (
        recorded === undefined ||
        !subjects.includes(subject) ||
        moment.closed(session).has(subject) ||
        moment.roleClosed(session).has(subject)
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

  const othersOf = (session: string): readonly string[] =>
    SESSIONS.filter((each) => each !== session);
  const voided = (fate: ToolFate): boolean =>
    fate.state === "undecided" && fate.outcome === OUTCOMES.neverSent;
  const owns = (fate: ToolFate): boolean =>
    fate.state === "not" ? fate.via !== undefined : !voided(fate);

  const foreign = (session: string, token: string, moment: Moment): boolean => {
    if (token === `agent(${session})`) return false;
    const subject = subjectOf(token);
    if (AGENT.test(subject) || subject === "U" || subject === "P") {
      if (owns(moment.tool(session, subject))) return false;
      return (
        AGENT.test(subject) ||
        othersOf(session).some((another) => owns(moment.tool(another, subject)))
      );
    }
    if (subject === "W") {
      return (
        !moment.child(session).has("W") &&
        othersOf(session).some((another) => moment.everChild(another).has("W"))
      );
    }
    if (subject !== "T" && subject !== "V") return false;
    if (entitled(session, subject, moment)) return false;
    if (subject === "T" && owns(moment.tool(session, "T"))) return false;
    if (moment.child(session).has(subject)) return false;
    return (
      othersOf(session).some(
        (another) =>
          moment.leftOpen(another).has(subject) ||
          (subject === "T" && owns(moment.tool(another, "T"))) ||
          moment.everChild(another).has(subject)
      ) ||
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
              (recorded === undefined || recorded === role) &&
              !moment.late.has(each)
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
    moment: Moment,
    positive = true,
    before: readonly Moment[] = [],
    earlier: ReadonlySet<string> = new Set()
  ): { readonly left: string[]; readonly outcomes: string[] } => {
    const left: string[] = [];
    const outcomes: string[] = [];
    for (const token of base) {
      if (mine.includes(token) || foreign(session, token, moment)) continue;
      if (
        !entitled(session, subjectOf(token), moment) &&
        before.some((then) => foreign(session, token, then))
      ) {
        continue;
      }
      if (earlier.has(subjectOf(token))) continue;
      const outcome = outcomeOf(session, token, moment);
      if (outcome !== undefined) outcomes.push(outcome);
      else left.push(`-${token}`);
    }
    for (const token of mine) {
      if (base.includes(token)) continue;
      if (positive && [moment, ...before].some((then) => restored(session, token, then))) {
        continue;
      }
      const outcome = outcomeOf(session, token, moment);
      if (outcome !== undefined) outcomes.push(outcome);
      else left.push(`+${token}`);
    }
    return { left, outcomes };
  };

  const textTokens = (text: string): string[] => [...text.matchAll(TOKEN)].map((match) => match[0]);
  const stripOnce = (text: string, tokens: readonly string[]): string => {
    let written = text;
    for (const token of tokens) {
      let found = false;
      written = written.replace(LISTED_TOKEN, (match, listed: string) => {
        if (found || subjectOf(listed) !== subjectOf(token)) return match;
        found = true;
        return "";
      });
    }
    return written
      .replace(/\(none( new)?\)/g, "")
      .split("\n")
      .map((line) => line.replace(/(, |\s)+$/, ""))
      .join("\n");
  };

  const carriedBy = (step: Step, session: string): string[] =>
    [
      ...(step.bound === session ? step.follows : []),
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
  const rowOf = (steps: readonly Step[], session: string, at: number, upTo: number) => {
    const row = new Set<string>();
    for (let step = 0; step <= at; step += 1) {
      const requests = (steps[step]?.listener ?? []).map(requestOf);
      for (const request of step === at ? requests.slice(0, upTo) : requests) {
        if (request.session !== session) continue;
        if (request.kind === "register") for (const token of request.tokens) row.add(token);
        if (request.kind === "unsubscribe") for (const token of request.tokens) row.delete(token);
      }
    }
    return row;
  };
  const unowned = (session: string, token: string, moment: Moment): boolean => {
    const subject = subjectOf(token);
    if (OWN_TOPIC.test(subject) && owns(moment.tool(session, subject))) return false;
    if (moment.child(session).has(subject)) return false;
    return !(subject === "T" || subject === "V") || !entitled(session, subject, moment);
  };
  const earlierCarry = (session: string, at: number, moment: Moment): ReadonlySet<string> => {
    const carried = new Set<string>();
    for (let back = 0; back < at; back += 1) {
      const then = moments[back];
      const ours = head[back];
      const theirs = main[back];
      if (then === undefined || ours === undefined || theirs === undefined) continue;
      const registered = (step: Step) =>
        step.listener
          .map(requestOf)
          .flatMap((request) =>
            request.kind === "register" && request.session === session ? request.tokens : []
          );
      const mine = registered(ours);
      for (const token of registered(theirs)) {
        if (
          !mine.includes(token) &&
          foreign(session, token, then) &&
          unowned(session, token, moment)
        ) {
          carried.add(subjectOf(token));
        }
      }
    }
    return carried;
  };
  const mainSentAt = new Map<string, number>();
  {
    const waiting = new Map<string, number[]>();
    main.forEach((step, at) => {
      step.listener.map(requestOf).forEach((request, index) => {
        const line = `${request.session}: ${request.tokens.join(" ")}`;
        if (request.kind === "register") waiting.set(line, [...(waiting.get(line) ?? []), at]);
        if (request.kind !== "answer") return;
        const sent = waiting.get(line)?.shift();
        if (sent !== undefined) mainSentAt.set(`${at}:${index}`, sent);
      });
    });
  }
  const refusedIn = (requests: readonly Request[]): ReadonlySet<string> =>
    new Set(
      requests.flatMap((request) =>
        request.kind === "answer" && request.answer?.startsWith("403")
          ? [request.answer.slice(3)]
          : []
      )
    );

  const judgeLines = (
    session: string,
    mine: readonly string[],
    base: readonly string[],
    moment: Moment,
    excusable: (line: string, side: "head" | "main") => boolean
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
    let ours = 0;
    let theirs = 0;
    while (ours < mine.length || theirs < base.length) {
      const line = mine[ours];
      const baseLine = base[theirs];
      if (line !== undefined && line === baseLine) {
        ours += 1;
        theirs += 1;
      } else if (line !== undefined && excusable(line, "head")) {
        ours += 1;
      } else if (baseLine !== undefined && excusable(baseLine, "main")) {
        theirs += 1;
      } else {
        differ(...[line, baseLine].filter((each) => each !== undefined));
        if (line !== undefined) ours += 1;
        if (baseLine !== undefined) theirs += 1;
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
  const countOf = (list: readonly string[], token: string): number =>
    list.filter((each) => each === token).length;
  const carriedAnswer = (mine: ToolAnswer, base: ToolAnswer): boolean => {
    const move = CARRIED_ANSWER[mine.tool];
    if (move === undefined) return false;
    const [carried, anew] = move;
    const bound = head[mine.call]?.bound;
    const session = bound !== undefined && bound === main[mine.call]?.bound ? bound : mine.session;
    const visitStart =
      moments.findLast((each, back) => back <= mine.call && each.active === session)?.visitStart ??
      0;
    const apart = carriedApart(session, visitStart, mine.call);
    const leftCall = (answer: ToolAnswer) =>
      (answer.details as Record<string, unknown>).registrationError !== undefined &&
      listOf(answer, anew).length === 0;
    const moved: string[] = [];
    for (const [carrier, other, by] of [
      [base, mine, apart.foreign],
      [mine, base, apart.restored],
    ] as const) {
      for (const token of new Set(listOf(carrier, carried))) {
        const extra =
          countOf(listOf(carrier, carried), token) - countOf(listOf(other, carried), token);
        if (extra <= 0) continue;
        const answeredAnew =
          anew === undefined ||
          countOf(listOf(other, anew), token) - countOf(listOf(carrier, anew), token) === 1 ||
          (leftCall(carrier) && leftCall(other));
        if (extra !== 1 || !answeredAnew || !by.has(subjectOf(token))) return false;
        moved.push(token);
      }
    }
    if (moved.length === 0) return false;
    const rest = (answer: ToolAnswer): string => {
      const lists = [carried, anew].flatMap((field) =>
        field === undefined ? [] : [[field, listOf(answer, field)] as const]
      );
      for (const token of moved) {
        const list = lists.find(([, each]) => each.includes(token))?.[1];
        list?.splice(list.indexOf(token), 1);
      }
      return JSON.stringify({
        ...answer,
        text: stripOnce(answer.text, moved),
        details: { ...(answer.details as Record<string, unknown>), ...Object.fromEntries(lists) },
      });
    };
    return rest(mine) === rest(base);
  };
  const keyOf = (answer: ToolAnswer): string => `${answer.tool}@${answer.call}`;

  const takenAnswers: string[] = [];
  const caughtUpAnswers: string[] = [];
  const restoredAhead = new Map<string, number>();
  interface Unanswered {
    readonly chain: string;
    readonly line: string;
  }
  type TakeBackCredit =
    | {
        readonly kind: "unsubscribe";
        readonly session: string;
        readonly visitStart: number;
        readonly blocking: readonly string[];
      }
    | {
        readonly kind: "refusal";
        readonly session: string;
        readonly at: number;
        readonly index: number;
        readonly visitStart: number;
        readonly remaining: readonly string[];
      };
  const unanswered = new Map<string, Unanswered[]>();
  let credits: TakeBackCredit[] = [];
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
    const sorted = (list: readonly string[]) => JSON.stringify([...list].sort());
    const alike =
      sorted(ours.holders) === sorted(theirs.holders) &&
      sorted(Object.entries(ours.recorded).map(String)) ===
        sorted(Object.entries(theirs.recorded).map(String));
    const withOwnedElsewhere = (who: string, base: ReadonlySet<string>): ReadonlySet<string> =>
      alike
        ? new Set([
            ...base,
            ...["T", "V", "U", "P"].filter(
              (subject) =>
                !owns(moment.tool(who, subject)) &&
                !(roleSubjects[ours.recorded[who] ?? ""] ?? []).includes(subject) &&
                !moment.child(who).has(subject) &&
                !moment.facts.some((facts) => grantedTo(who, subject, moment, facts)) &&
                othersOf(who).some((another) => owns(moment.tool(another, subject)))
            ),
          ])
        : base;
    const ourRequests = ours.listener.map(requestOf);
    const theirAll = theirs.listener.map(requestOf);
    const rolesAt = (place: number) => {
      const holders = new Map(
        (main[at - 1]?.holders ?? []).map((each) => each.split(":") as [string, string])
      );
      const granted = new Map(
        (main[at - 1]?.granted ?? []).map((each) => each.split(":") as [string, string])
      );
      const recorded: Record<string, string> = { ...(main[at - 1]?.recorded ?? {}) };
      for (const claim of theirAll.slice(0, place)) {
        if (claim.kind !== "claimed") continue;
        const [, who = "", role = "", , answer = ""] = claim.entry.split(" ");
        if (answer === "grant" || answer === "409self") {
          holders.set(role, who);
          recorded[who] = role;
        }
        if (answer === "grant") granted.set(role, who);
        else if (answer !== "409") granted.delete(role);
      }
      const listed = (roles: ReadonlyMap<string, string>) =>
        [...roles].map(([role, holder]) => `${role}:${holder}`);
      return { holders: listed(holders), granted: listed(granted), recorded };
    };
    const lateAt = (place: number): ReadonlySet<string> => {
      const late = new Set(previous.late);
      for (const claim of theirAll.slice(0, place)) {
        if (claim.kind !== "claimed") continue;
        const [, who = "", role = "", , answer = ""] = claim.entry.split(" ");
        if (answer !== "grant" && answer !== "409self") continue;
        for (const each of [...late]) if (each.startsWith(`${role}:`)) late.delete(each);
        if (answer === "grant" && who !== moment.active) late.add(`${role}:${who}`);
      }
      return late;
    };
    const asOf = (place: number): Moment => ({
      ...moment,
      late: lateAt(place),
      facts: moment.facts.map((facts) => ({ ...facts, ...rolesAt(place) })),
    });
    const foreignHere = (who: string, token: string, place?: number): boolean =>
      foreign(who, token, moment) ||
      foreign(who, token, previous) ||
      (place !== undefined && foreign(who, token, asOf(place)));
    const lastRegistered = (who: string): readonly string[] | undefined => {
      for (let back = at - 1; back >= 0; back -= 1) {
        const found = (head[back]?.listener ?? [])
          .map(requestOf)
          .findLast((request) => request.kind === "register" && request.session === who);
        if (found !== undefined) return found.tokens;
      }
      return undefined;
    };
    const kept = (who: string, tokens: readonly string[], place?: number) =>
      JSON.stringify(tokens.filter((token) => !foreignHere(who, token, place)));
    const retryAt = (requests: readonly Request[], index: number): boolean => {
      const request = requests[index];
      const previous = requests[index - 1];
      return (
        request !== undefined &&
        previous?.kind === "answer" &&
        (previous.answer === "503" || previous.answer === "lost") &&
        previous.session === request.session &&
        previous.tokens.join(" ") === request.tokens.join(" ")
      );
    };
    const unpaired = new Map<string, number>();
    let takenUp = false;
    const takenBack = new Set<number>();
    credits = credits.filter((credit) => credit.visitStart === moment.visitStart);
    const answeredRequests = new Map<number, Unanswered>();
    theirAll.forEach((request, index) => {
      const line = `${request.session}: ${request.tokens.join(" ")}`;
      const waiting = unanswered.get(request.session) ?? [];
      unanswered.set(request.session, waiting);
      credits = credits.filter(
        (credit) => credit.kind !== "refusal" || (credit.at === at && credit.index + 1 === index)
      );
      if (request.kind === "unsubscribe") {
        if (
          request.tokens.length > 0 &&
          request.tokens.every((token) => foreignHere(request.session, token, index)) &&
          !ourRequests.some(
            (each) =>
              each.kind === "unsubscribe" &&
              each.session === request.session &&
              request.tokens.some((token) => each.tokens.includes(token))
          )
        ) {
          takenBack.add(index);
          credits.push({
            session: request.session,
            kind: "unsubscribe",
            visitStart: moment.visitStart,
            blocking: waiting.map((each) => each.chain),
          });
        }
      } else if (request.kind === "answer") {
        const answered = waiting.findIndex((each) => each.line === line);
        if (answered !== -1) {
          const [sent] = waiting.splice(answered, 1);
          if (sent !== undefined) answeredRequests.set(index, sent);
        }
        const taken = takenAnswers.indexOf(line);
        if (taken !== -1) {
          takenAnswers.splice(taken, 1);
          takenBack.add(index);
          takenUp ||= request.answer === "200";
          return;
        }
        const refusedToken = request.answer?.startsWith("403")
          ? request.answer.slice(3)
          : undefined;
        if (
          refusedToken !== undefined &&
          request.tokens.includes(refusedToken) &&
          foreignHere(request.session, refusedToken, index) &&
          !ours.listener.includes(request.entry)
        ) {
          credits.push({
            session: request.session,
            kind: "refusal",
            at,
            index,
            visitStart: moment.visitStart,
            remaining: request.tokens.filter((token) => token !== refusedToken),
          });
        }
      } else if (request.kind === "register") {
        const prior = theirAll[index - 1];
        const retry = retryAt(theirAll, index);
        const resend =
          prior?.kind === "answer" &&
          prior.session === request.session &&
          prior.answer?.startsWith("403") === true;
        const origin = `${at}:${index}`;
        const continued = retry || resend ? answeredRequests.get(index - 1) : undefined;
        const chain = continued?.chain ?? origin;
        const blocking = [...waiting];
        waiting.push({ chain, line });
        if (retry) return;
        const eligible = credits.filter(
          (credit) =>
            credit.session === request.session &&
            (credit.kind === "refusal" || !credit.blocking.includes(chain))
        );
        if (eligible.length === 0) return;
        const credit = eligible[0];
        if (credit === undefined) return;
        credits = credits.filter(
          (each) =>
            each !== credit &&
            !(
              credit.kind === "unsubscribe" &&
              each.kind === "unsubscribe" &&
              each.session === credit.session &&
              each.blocking.length > 0 &&
              each.blocking.join(" ") === credit.blocking.join(" ")
            )
        );
        const before = lastRegistered(request.session);
        const sameKept = kept(request.session, request.tokens, index);
        if (before === undefined || sameKept !== kept(request.session, before, index)) return;
        if (credit.kind === "refusal") {
          if (request.tokens.join(" ") !== credit.remaining.join(" ")) return;
        } else {
          if (blocking.some((sent) => credit.blocking.includes(sent.chain))) return;
          const key = `${request.session}:${sameKept}`;
          const ours =
            unpaired.get(key) ??
            ourRequests.filter(
              (each, at) =>
                each.kind === "register" &&
                each.session === request.session &&
                kept(each.session, each.tokens, index) === sameKept &&
                !retryAt(ourRequests, at)
            ).length;
          if (ours > 0) {
            unpaired.set(key, ours - 1);
            return;
          }
        }
        takenBack.add(index);
        takenAnswers.push(line);
      }
    });
    credits = credits.filter(
      (credit) =>
        credit.kind === "unsubscribe" &&
        theirs.held.includes("registration") &&
        credit.blocking.some((chain) =>
          unanswered.get(credit.session)?.some((sent) => sent.chain === chain)
        )
    );
    const theirRequests = theirAll.filter((_, index) => !takenBack.has(index));

    const caughtUpOrReleased = new Set<number>();
    let caughtUp = false;
    let excess = ourRequests.length - theirRequests.length;
    const takeOut = (request: Request, index: number): void => {
      if (excess <= 0) return;
      const line = `${request.session}: ${request.tokens.join(" ")}`;
      if (request.kind === "answer") {
        const taken = caughtUpAnswers.indexOf(line);
        if (taken === -1) return;
        caughtUpAnswers.splice(taken, 1);
        caughtUpOrReleased.add(index);
        excess -= 1;
        caughtUp ||= request.answer === "200";
        return;
      }
      if (request.kind !== "register" && request.kind !== "unsubscribe") return;
      const apart = carriedApart(request.session, moment.visitStart, at).foreign;
      const carriedByMain = {
        has: (subject: string) =>
          apart.has(subject) ||
          theirAll.some(
            (each, place) =>
              each.kind === "register" &&
              each.session === request.session &&
              each.tokens.some((token) => subjectOf(token) === subject) &&
              foreign(request.session, subject, asOf(place))
          ),
      };
      if (request.kind === "unsubscribe") {
        const ownedElsewhere = (token: string) =>
          !owns(moment.tool(request.session, subjectOf(token))) &&
          othersOf(request.session).some((another) => owns(moment.tool(another, subjectOf(token))));
        if (
          request.tokens.length > 0 &&
          request.tokens.every(
            (token) =>
              (carriedByMain.has(subjectOf(token)) && foreign(request.session, token, moment)) ||
              ownedElsewhere(token)
          )
        ) {
          caughtUpOrReleased.add(index);
          excess -= 1;
        }
        return;
      }
      const before = rowOf(head, request.session, at, index);
      const mainRow = rowOf(main, request.session, at, Number.POSITIVE_INFINITY);
      const previousHere = ourRequests
        .slice(0, index)
        .findLast((each) => each.kind === "register" && each.session === request.session);
      const fresh = request.tokens.filter(
        (token) =>
          (!before.has(token) ||
            (previousHere !== undefined && !previousHere.tokens.includes(token))) &&
          token !== `agent(${request.session})`
      );
      if (
        fresh.length > 0 &&
        request.tokens.every(
          (token) =>
            mainRow.has(token) ||
            carriedByMain.has(subjectOf(token)) ||
            token === `agent(${request.session})`
        ) &&
        fresh.every(
          (token) => carriedByMain.has(subjectOf(token)) && !foreign(request.session, token, moment)
        )
      ) {
        caughtUpOrReleased.add(index);
        excess -= 1;
        caughtUpAnswers.push(line);
      }
    };
    ourRequests.forEach((request, index) => {
      if (request.kind === "unsubscribe") takeOut(request, index);
    });
    ourRequests.forEach((request, index) => {
      if (request.kind !== "unsubscribe") takeOut(request, index);
    });
    const ourKept = ourRequests.filter((_, index) => !caughtUpOrReleased.has(index));
    {
      const outcomes: string[] = [];
      let left = ourKept.length !== theirRequests.length;
      const answersAgree = (mine: Request, base: Request): boolean => {
        if (mine.answer === base.answer) return true;
        const [refusing, accepting] = mine.answer === "200" ? [base, mine] : [mine, base];
        const token = refusing.answer?.startsWith("403") ? refusing.answer.slice(3) : undefined;
        return (
          accepting.answer === "200" &&
          token !== undefined &&
          refusing.tokens.includes(token) &&
          !accepting.tokens.includes(token)
        );
      };
      ourKept.forEach((request, index) => {
        const base = theirRequests[index];
        if (base === undefined || request.entry === base.entry) return;
        if (
          request.kind !== base.kind ||
          request.session !== base.session ||
          !answersAgree(request, base) ||
          request.kind === "claim" ||
          request.kind === "claimed"
        ) {
          left = true;
          return;
        }
        const positive = request.kind !== "unsubscribe";
        const place = theirAll.indexOf(base);
        const sentAt = request.kind === "answer" ? (mainSentAt.get(`${at}:${place}`) ?? -1) : -1;
        const shown = (then: Moment, roles = {}): Moment => ({
          ...then,
          facts: then.facts.map((facts) => ({ ...facts, follows: base.tokens, ...roles })),
        });
        const judged = judgeTokens(
          request.session,
          request.tokens,
          base.tokens,
          positive ? shown({ ...moment, late: lateAt(place) }, rolesAt(place)) : moment,
          positive,
          (sentAt === -1
            ? [previous]
            : [moments[sentAt], moments[sentAt - 1]].filter((each) => each !== undefined)
          ).map((then) => (positive ? shown(then) : then)),
          positive
            ? withOwnedElsewhere(request.session, earlierCarry(request.session, at, moment))
            : undefined
        );
        outcomes.push(...judged.outcomes);
        const spared = (token: string) => {
          const subject = subjectOf(token.slice(1));
          return (
            !positive &&
            token.startsWith("+") &&
            OWN_TOPIC.test(subject) &&
            !owns(moment.tool(request.session, subject)) &&
            othersOf(request.session).some((another) => owns(moment.tool(another, subject)))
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
      const hostLeft = (answer: ToolAnswer) =>
        moments.slice(answer.call, at + 1).some((each) => each.active !== answer.session);
      const differ = (answer: ToolAnswer): void => {
        const token = callToken(answer);
        const outcome =
          token !== undefined
            ? outcomeOf(answer.session, token, moment)
            : answer.tool === "role_set" && hostLeft(answer)
              ? OUTCOMES.leftCall
              : undefined;
        if (outcome !== undefined) outcomes.push(outcome);
        else left = true;
      };
      const ourKeys = ours.answered.map(keyOf);
      const theirKeys = theirs.answered.map(keyOf);
      const elsewhere = (steps: readonly Step[], key: string) =>
        steps.flatMap((step) => step.answered).find((answer) => keyOf(answer) === key);
      for (const answer of ours.answered) {
        const base = theirs.answered.find((each) => keyOf(each) === keyOf(answer));
        const landed = base ?? elsewhere(main, keyOf(answer));
        const moved = base === undefined || JSON.stringify(answer) !== JSON.stringify(landed);
        if (landed === undefined || (moved && !carriedAnswer(answer, landed))) differ(answer);
      }
      for (const base of theirs.answered) {
        if (ourKeys.includes(keyOf(base))) continue;
        const landed = elsewhere(head, keyOf(base));
        if (landed === undefined || !carriedAnswer(landed, base)) differ(base);
      }
      const inBoth = (keys: readonly string[], others: readonly string[]) =>
        JSON.stringify(keys.filter((key) => others.includes(key)));
      if (inBoth(ourKeys, theirKeys) !== inBoth(theirKeys, ourKeys)) left = true;
      if (left || outcomes.length > 0) report("answered", outcomes, left);
    }

    const apart = carriedApart(session, moment.visitStart, at);
    const refusals = { head: refusedIn(ourRequests), main: refusedIn(theirAll) };
    const excusable = (line: string, side: "head" | "main"): boolean => {
      if (INBOUND_RESTORED.test(line)) {
        if (side === "head" && caughtUp) return true;
        if (side === "main" && takenUp) {
          restoredAhead.set(line, (restoredAhead.get(line) ?? 0) + 1);
          return true;
        }
        const ahead = restoredAhead.get(line) ?? 0;
        if (side === "head" && ahead > 0) {
          restoredAhead.set(line, ahead - 1);
          return true;
        }
      }
      if (!REFUSAL_NOTICE.test(line)) return false;
      const tokens = textTokens(line).map(subjectOf);
      const [carried, refusedHere] =
        side === "head" ? [apart.restored, refusals.head] : [apart.foreign, refusals.main];
      return (
        tokens.length > 0 && tokens.every((token) => carried.has(token) && refusedHere.has(token))
      );
    };
    for (const field of ["noted", "notices"] as const) {
      const judged = judgeLines(session, ours[field], theirs[field], moment, excusable);
      if (judged.left || judged.outcomes.length > 0) report(field, judged.outcomes, judged.left);
    }

    if (ours.bound !== theirs.bound) {
      if (JSON.stringify(ours.follows) !== JSON.stringify(theirs.follows)) {
        report("follows", [], true);
      }
    } else {
      const view =
        moments.findLast((each, back) => back <= at && each.active === ours.bound) ?? moment;
      const unchilded: Moment = {
        ...view,
        child: () => new Set<string>(),
        late: moment.late,
        facts: moment.facts.map((current, index) => ({
          ...(view.facts[index] ?? current),
          granted: current.granted,
          holders: current.holders,
        })),
      };
      const follows = judgeTokens(
        ours.bound,
        ours.follows,
        theirs.follows,
        unchilded,
        true,
        [],
        withOwnedElsewhere(ours.bound, earlierCarry(ours.bound, at, unchilded))
      );
      if (follows.left.length > 0 || follows.outcomes.length > 0) {
        report("follows", follows.outcomes, follows.left.length > 0);
      }
    }

    if (ours.frame !== theirs.frame) {
      const happened = scenario.events[at - 1];
      const topic = happened?.kind === "frame" ? happened.topic : undefined;
      const outcome = topic === undefined ? undefined : outcomeOf(session, topic, moment);
      const shownApart = (shown: Step, skipped: Step, carried: ReadonlySet<string>) =>
        shown.frame === SHOWN_FRAME && skipped.frame === SKIPPED_FRAME && carried.has(topic ?? "");
      const excused =
        (topic !== undefined &&
          unowned(session, topic, moment) &&
          shownApart(theirs, ours, apart.foreign)) ||
        shownApart(ours, theirs, apart.restored);
      if (!excused) report("frame", outcome === undefined ? [] : [outcome], outcome === undefined);
    }

    if (JSON.stringify(ours.held) !== JSON.stringify(theirs.held)) report("held", [], true);

    if (ours.refused !== theirs.refused) report("refused", [], true);
    else if (ours.refused !== undefined) refused.push(`${at}: ${ours.event} ${ours.refused}`);

    if (at === head.length - 1 && (!ours.settled || !theirs.settled)) report("settled", [], true);

    if (moment.returned) {
      const missing =
        ours.bound === session && theirs.bound === session
          ? theirs.follows.filter(
              (token) =>
                !ours.follows.includes(token) &&
                !foreign(session, token, moment) &&
                !withOwnedElsewhere(session, earlierCarry(session, at, moment)).has(
                  subjectOf(token)
                )
            )
          : [];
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
        requests.filter((request) => request.kind === "register" && request.session === session);
      const mine = registrationsOf(ourKept).map((request) => request.tokens);
      registrationsOf(theirRequests).forEach(({ tokens }, index, registrations) => {
        const place = theirAll.indexOf(registrations[index] as Request);
        const lost = tokens.filter(
          (token) =>
            !(mine[index] ?? []).includes(token) &&
            !foreign(session, token, moment) &&
            !foreign(session, token, asOf(place)) &&
            !withOwnedElsewhere(session, earlierCarry(session, at, moment)).has(subjectOf(token))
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
  const ids: Record<Session, string> = {
    A: `ses_${query}_a`,
    B: `ses_${query}_b`,
    C: `ses_${query}_c`,
  };
  const names: readonly (readonly [string, string])[] = [
    [agent(PEER), "P"],
    ...SESSIONS.map((session) => [agent(ids[session]), `agent(${session})`] as const),
    ...SESSIONS.map((session) => [ids[session], session] as const),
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
    [ids.C, [NOTE]],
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
      bound: "",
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
  let dropFor: string | undefined;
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
    const refusable = answer.startsWith("403") ? TOPICS[answer.slice(3) as "T" | "U" | "V"] : "";
    const returned = refusable === "" || topics.includes(refusable) ? answer : "200";
    step.listener.push(
      `answer ${plain(session)}: ${topics.map(plain).sort().join(" ")} = ${returned}`
    );
    if (answer === "503" || answer === "lost") {
      if (first) retries.set(session, Array(LISTENER_CALL_ATTEMPTS - 1).fill(answer));
      if (answer === "503") return Response.json({ error: "listener overloaded" }, { status: 503 });
      write(session, topics);
      throw new TypeError("the connection closed before the listener answered");
    }
    if (returned !== "200") {
      return Response.json(projectRefusal([refusable], "topic_not_in_project"), { status: 403 });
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
        if (customType !== REPLAY_STATE_ENTRY || dropFor !== host) {
          transcript().push(custom(customType, data));
        }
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
      const whoami = fixture.tools.find((each) => each.name === "envoy_whoami");
      if (whoami === undefined) throw new Error("envoy_whoami was not registered");
      const { details } = await whoami.execute("follows", {}, undefined, undefined, context);
      step.follows = (Array.isArray(details.topics) ? details.topics : [])
        .map((topic) => plain(String(topic)))
        .sort();
      step.bound = plain(String(details.sessionID ?? ""));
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
        case "switch":
        case "move": {
          children.delete(host);
          host = ids[event.to ?? (other(plain(host)) as Session)];
          dropFor = undefined;
          if (event.kind === "move") break;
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
        case "park":
          holdRegistration = true;
          break;
        case "drop":
          dropFor = host;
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
        case "read":
          release("interest", event.answer);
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
                    ? agent(ids[other(plain(host)) as Session])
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
 * against both builds, and the row fails on any difference f09d4197's class does not explain, a named one
 * included. The seed is `ROLE_DIFFERENTIAL_SEED` (1 when unset). Each row prints the named differences
 * and refused answer events it met, and with `ROLE_DIFFERENTIAL_RESULTS` set appends its verdict to that
 * file as one JSON line.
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
          expect({ unexplained: verdict.unexplained, named: verdict.named }).toEqual({
            unexplained: [],
            named: [],
          });
        })()
    );
  });
}
