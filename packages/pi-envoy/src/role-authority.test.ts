import { afterAll, describe, expect, test } from "bun:test";
import {
  ALL_NEW_RULES as NEW_RULES,
  ALPHA,
  type AllRules as Rules,
  abandonedHolder,
  ans,
  answers,
  BASE,
  BASE_WILD,
  BETA,
  BUDGET_ALL,
  C_SCRIPT,
  C_START,
  COVERED_WITHHELD,
  COVERING,
  configOf,
  describeViolation,
  EXCLUDING,
  ev,
  explore,
  FORKED,
  FORMS,
  FULL_UNIVERSE,
  FULL_UNIVERSE_SCOPE,
  healthyMove,
  INBOUND_OFF,
  LAUNCHED,
  type Move,
  meet,
  minus,
  mergedStateCount,
  model,
  PLAN150_RULES,
  passAt,
  peakMemory,
  type Root,
  releaseFailed,
  repeat,
  recordRuleSearches,
  rootFrom,
  rowSubjects,
  runScript,
  type Scope,
  type ScriptStep,
  type Search,
  SHORT,
  SMALL_UNIVERSE,
  sameRole,
  sampleMemory,
  scenarioRoots,
  scopeOf,
  smallRoots,
  T,
  TODAY_RULES,
  unheldAlpha,
  until,
  V,
  type Violation,
  type World,
  walk,
  withheldBeta,
  worldOf,
  WRITERS,
} from "../test/role-authority-explorer";
import {
  type ClaimAnswer,
  type Phase,
  type RoleAuthorityEvent,
  RoleAuthorityOwner,
  type RoleConfig,
  type Subjects,
  sessionOf,
} from "./role-authority";

function note(line: string): void {
  sampleMemory();
  console.log(line);
}

describe("role authority: today's rules reproduce the findings", () => {
  test("finding A: a withheld confirmed hold stays withheld after its cleanup (I2)", () => {
    const { start, script } = withheldBeta(EXCLUDING);
    const root = rootFrom(
      "a holds beta confirmed, withheld by cleanup of T",
      start,
      script,
      TODAY_RULES
    );
    const result = explore({
      rules: TODAY_RULES,
      roots: [root],
      scope: scopeOf(
        { transcript: 2, pass: 1, unknown: 1 },
        { sessions: ["a"], roles: [ALPHA, BETA] }
      ),
      depth: 10,
      target: "I2",
    });
    expect(result.violations.length).toBe(1);
    note(
      `A (I2) TODAY: depth ${result.depth}, states ${result.states}, ${result.ms} ms\n${describeViolation(result.violations[0] as Violation)}`
    );
  });

  test("finding C: a switch carries a withheld hold's topic past the arriving session's refusal (I4)", () => {
    const start = worldOf(configOf({ [ALPHA]: [T], [BETA]: [V] }, ["a", "b"]), {
      holders: { [ALPHA]: "a", [BETA]: "b" },
    });
    const root = rootFrom(
      "b has an unheld beta opening whose V it removed; a owes cleanup of T and follows V independently",
      start,
      [
        ev.transcript("a", ALPHA),
        ev.pass(),
        "drain",
        ev.subscribe(V),
        "drain",
        ev.transcript("a", BETA),
        ev.reconnect(),
        "drain",
        ev.switchTo("b"),
        ev.transcript("b", BETA),
        ev.pass(),
        "drain",
        ev.removal(V),
        "drain",
      ],
      TODAY_RULES
    );
    const result = explore({
      rules: TODAY_RULES,
      roots: [root],
      scope: scopeOf({ switch: 2, roleSet: 1, pass: 1 }, { claimRoles: [BETA] }),
      depth: 8,
      target: "I4",
    });
    expect(result.violations.length).toBe(1);
    note(
      `C (I4) TODAY: depth ${result.depth}, states ${result.states}, ${result.ms} ms\n${describeViolation(result.violations[0] as Violation)}`
    );
  });

  test("Plan150 R1: no-opening recovery drops a live confirmed hold's topic (I1)", () => {
    const { start, script } = withheldBeta(COVERING);
    const root = rootFrom(
      "a holds beta confirmed and open on T, T still owed",
      start,
      script,
      PLAN150_RULES
    );
    const result = explore({
      rules: PLAN150_RULES,
      roots: [root],
      scope: scopeOf({ pass: 1, unknown: 2 }, { sessions: ["a"] }),
      depth: 8,
      target: "I1",
    });
    expect(result.violations.length).toBe(1);
    note(
      `R1 (I1) PLAN150: depth ${result.depth}, states ${result.states}, ${result.ms} ms\n${describeViolation(result.violations[0] as Violation)}`
    );
  });
});

interface ScriptedTrace {
  readonly name: string;
  readonly source: string;
  readonly start: World;
  readonly script: readonly ScriptStep[];
  readonly control?: { readonly rules: Rules; readonly violates: string };
  readonly outcome?: (world: World) => string | undefined;
  readonly historical?: { readonly guard: keyof Rules; readonly violates: string };
}

const rowHas = (world: World, session: string, subject: string): boolean =>
  rowSubjects(world, session).includes(subject);

const expectOpen =
  (role: string, subjects: Subjects) =>
  (world: World): string | undefined => {
    const state = world.model;
    if (
      state.hold === undefined ||
      !sameRole(state, state.hold.role, role) ||
      state.hold.phase !== "open"
    )
      return `${role} is not open: ${JSON.stringify(state.hold)}`;
    const missing = minus(subjects, state.followed);
    if (missing.length > 0) return `${role} open but ${missing.join(",")} not followed`;
    const unregistered = subjects.filter((subject) => !rowHas(world, state.local, subject));
    return unregistered.length > 0
      ? `${unregistered.join(",")} not in the listener row`
      : undefined;
  };

const expectGone =
  (...subjects: string[]) =>
  (world: World): string | undefined => {
    const state = world.model;
    const kept = subjects.filter(
      (subject) => state.followed.includes(subject) || rowHas(world, state.local, subject)
    );
    return kept.length > 0 ? `${kept.join(",")} still followed or registered` : undefined;
  };

const both =
  (...checks: ((world: World) => string | undefined)[]) =>
  (world: World): string | undefined => {
    for (const check of checks) {
      const failure = check(world);
      if (failure !== undefined) return failure;
    }
    return undefined;
  };

const noopen = (config: RoleConfig): ScriptStep[] => [
  ...unheldAlpha(config).script,
  ev.transcript("a", BETA),
  ev.reconnect(),
  "drain",
  ev.roleSet(BETA),
  "drain",
  ev.pass(),
  ev.transcript("a", ALPHA),
  ans.interestKnown(),
  ans.interestKnown(),
  ans.holderUnknown(),
  ans.unregistered(),
  ev.transcript("a", BETA),
  "drain",
  "heartbeat",
  "heartbeat",
  "rest",
];

const coveringHold = (config: RoleConfig): ScriptStep[] => [
  ...unheldAlpha(config).script,
  ev.transcript("a", BETA),
  ev.reconnect(),
  "drain",
  ev.roleSet(BETA),
  "drain",
];

const GAMMA = "gamma";
const QUEUED_ALPHA = configOf({ [ALPHA]: [T], [GAMMA]: [] });
const QUEUED_PAIR = configOf({ [ALPHA]: [T], [BETA]: [T], [GAMMA]: [] });
const ALPHA_ONLY = configOf({ [ALPHA]: [T] });

const isEvent =
  (kind: RoleAuthorityEvent["kind"]) =>
  (move: Move): boolean =>
    move.kind === "model" && move.event.kind === kind;

const drainWith = (pick: (move: Move) => Move | undefined): ScriptStep[] =>
  Array.from({ length: 40 }, () => (world: World): Move | undefined => {
    if (world.model.stopped) return undefined;
    for (const move of answers(world, true)) {
      const chosen = pick(move);
      if (chosen !== undefined) return chosen;
    }
    return undefined;
  });

const drainWithout = (skip: (move: Move) => boolean): ScriptStep[] =>
  drainWith((move) => (skip(move) ? undefined : move));

const lateClaim =
  (answer: ClaimAnswer, applied: boolean) =>
  (world: World): Move | undefined => {
    if (world.model.abandoned !== undefined)
      return model({ kind: "claimAnswer", actor: "abandoned", answer }, undefined, applied);
    const claim = world.model.lateClaims[0];
    return claim === undefined
      ? undefined
      : model({ kind: "lateClaimAnswer", claim, answer }, undefined, applied);
  };

const drainLosingClaims = drainWith((move) =>
  move.kind === "model" && move.event.kind === "claimAnswer"
    ? model({ kind: "claimAnswer", actor: move.event.actor, answer: { kind: "unanswered" } })
    : move
);

const drainUnsentRegistrations = drainWith((move) =>
  move.kind === "model" && move.event.kind === "registrationAnswer"
    ? model({
        kind: "registrationAnswer",
        registration: move.event.registration,
        answer: { kind: "notSent" },
      })
    : move
);

const follows =
  (...subjects: string[]) =>
  (world: World): string | undefined => {
    const missing = subjects.filter((subject) => !world.model.followed.includes(subject));
    return missing.length > 0 ? `${missing.join(",")} not followed` : undefined;
  };

const notFollowed =
  (...subjects: string[]) =>
  (world: World): string | undefined => {
    const kept = subjects.filter((subject) => world.model.followed.includes(subject));
    return kept.length > 0 ? `${kept.join(",")} still followed` : undefined;
  };

const inRowOf =
  (session: string, ...subjects: string[]) =>
  (world: World): string | undefined => {
    const missing = subjects.filter((subject) => !rowHas(world, session, subject));
    return missing.length > 0 ? `${missing.join(",")} not in ${session}'s row` : undefined;
  };

const notInRowOf =
  (session: string, ...subjects: string[]) =>
  (world: World): string | undefined => {
    const kept = subjects.filter((subject) => rowHas(world, session, subject));
    return kept.length > 0 ? `${kept.join(",")} still in ${session}'s row` : undefined;
  };

const holdOf =
  (role: string, session: string, authority: string) =>
  (world: World): string | undefined => {
    const hold = world.model.hold;
    return hold?.role === role && hold.session === session && hold.authority === authority
      ? undefined
      : `expected ${role}@${session} ${authority}, found ${JSON.stringify(hold)}`;
  };

const childReplacement: ScriptStep[] = [
  ev.child(T, true),
  ev.roleSet(ALPHA),
  "drain",
  ev.pass(),
  "drain",
  ev.roleSet(BETA),
  "drain",
  ev.pass(),
  "drain",
];

const M2_TRACES: readonly ScriptedTrace[] = [
  {
    name: "H(a): opening-branch recovery keeps a live confirmed hold's T while the transcript names another role",
    source: "tester163 red-tests-report-h.md case H(a); killed by mut-hold",
    start: worldOf(QUEUED_ALPHA, { holders: { [ALPHA]: "a" } }),
    script: [
      ev.transcript("a", ALPHA),
      ev.pass(),
      ans.interestUnknown(),
      "drain",
      ev.roleSet(ALPHA),
      "drain",
      ev.pass(),
      ev.transcript("a", GAMMA),
      ans.interestKnown(),
      ans.interestKnown(),
      ans.holderKnown(),
      ev.transcript("a", ALPHA),
      "drain",
      "heartbeat",
      "rest",
    ],
    control: { rules: PLAN150_RULES, violates: "I1" },
    outcome: expectOpen(ALPHA, [T]),
  },
  {
    name: "H(b): closeSubjects' in-turn recheck keeps a live confirmed hold's T while the transcript names another role",
    source: "tester163 red-tests-report-h.md case H(b); killed by mut-hold",
    start: worldOf(QUEUED_PAIR, { host: "b" }),
    script: [
      ev.roleSet(ALPHA),
      "drain",
      ev.pass(),
      "drain",
      ev.switchTo("a"),
      ev.roleSet(ALPHA),
      ...drainWithout(isEvent("removalSend")),
      ev.pass(),
      ...drainWithout(isEvent("removalSend")),
      ev.transcript("a", GAMMA),
      ev.roleSet(BETA),
      ans.claim("move"),
      ev.transcript("a", GAMMA),
      ans.removalSend(0),
      ans.unregistered(0),
      ans.removalSend(0),
      ev.transcript("a", BETA),
      "drain",
      "heartbeat",
      "rest",
    ],
    control: { rules: PLAN150_RULES, violates: "I1" },
    outcome: both(expectOpen(BETA, [T]), inRowOf("a", T)),
  },
  {
    name: "tester150 a1: a replacement drops the parent's T while the child keeps T",
    source: "tester150-probes.ts probe-a1 (first half); killed by mut-endrole-order",
    start: worldOf(EXCLUDING),
    script: childReplacement,
    outcome: both(follows(V), notFollowed(T), inRowOf("a", T, V)),
  },
  {
    name: "tester150 a1: the child's release then removes T at the listener",
    source: "tester150-probes.ts probe-a1 (second half)",
    start: worldOf(EXCLUDING),
    script: [...childReplacement, ev.child(T, false), "drain"],
    outcome: both(follows(V), notFollowed(T), inRowOf("a", V), notInRowOf("a", T)),
  },
  {
    name: "tester150 a2: a newer read naming self clears only the mark, so a later unknown-holder return restores T",
    source: "tester150-probes.ts probe-a2; mut-m9's target",
    start: unheldAlpha(EXCLUDING).start,
    script: [
      ...unheldAlpha(EXCLUDING).script,
      ev.listener(ALPHA, "x"),
      ev.switchTo("b"),
      ev.switchTo("a"),
      ev.pass(),
      ans.interestUnknown(),
      ans.holderKnown(),
      ...drainLosingClaims,
      ev.listener(ALPHA, "a"),
      ev.pass(),
      ans.interestUnknown(),
      ans.holderKnown(),
      ...drainLosingClaims,
      ev.switchTo("b"),
      ev.switchTo("a"),
      ev.pass(),
      ans.interestRow([T]),
      ans.holderUnknown(),
      ...drainLosingClaims,
    ],
    outcome: both(follows(T), inRowOf("a", T)),
  },
  {
    name: "tester150 a3: a contradiction of a confirmed hold drops the parent's T while the child keeps it",
    source: "tester150-probes.ts probe-a3; killed by mut-contradict-order and mut-authority",
    start: worldOf(ALPHA_ONLY, { holders: { [ALPHA]: "a" } }),
    script: [
      ev.transcript("a", ALPHA),
      ev.pass(),
      ans.interestUnknown(),
      "drain",
      ev.child(T, true),
      ev.roleSet(ALPHA),
      "drain",
      ev.listener(ALPHA, "x"),
      ev.pass(),
      "drain",
      ev.shutdown(),
    ],
    outcome: both(notFollowed(T), inRowOf("a", T)),
  },
  {
    name: "tester150 a4: envoy_unsubscribe removes T when the opening is an unconfirmed adoption",
    source: "tester150-probes.ts probe-a4",
    start: worldOf(ALPHA_ONLY, { holders: { [ALPHA]: "a" } }),
    script: [
      ev.transcript("a", ALPHA),
      ev.pass(),
      ans.interestUnknown(),
      "drain",
      ev.subscribe(T),
      "drain",
      ev.roleSet(ALPHA),
      "drain",
      ev.switchTo("c"),
      ev.pass(),
      ...drainWithout(isEvent("releaseAnswer")),
      releaseFailed(`${ALPHA}@a`),
      "drain",
      ev.switchTo("a"),
      ev.pass(),
      ans.interestUnknown(),
      ans.holderUnknown(),
      "drain",
      ev.unsubscribe(T),
      "drain",
    ],
    outcome: both(holdOf(ALPHA, "a", "confirmed"), expectOpen(ALPHA, [T])),
  },
  {
    name: "tool A→B→A: neither B nor A's second visit carries A's unanswered pending topic",
    source: "plan105 record, row 7 (tester-12522-tool-aba-probe)",
    start: worldOf(EXCLUDING),
    script: [
      ev.subscribe(BASE),
      ans.unanswered(),
      ev.switchTo("b"),
      ev.reconnect(),
      "drain",
      ev.switchTo("a"),
      ev.reconnect(),
      "drain",
    ],
    outcome: both(notFollowed(BASE), notInRowOf("a", BASE), notInRowOf("b", BASE)),
  },
  {
    name: "tool switch 403: A's in-flight topic does not move into B, and A's late refusal changes nothing for B",
    source: "plan105 record (tester-12522-tool-switch-403-probe)",
    start: worldOf(EXCLUDING),
    script: [ev.subscribe(BASE), ev.switchTo("b"), ans.refused(BASE), ev.reconnect(), "drain"],
    outcome: both(notFollowed(BASE), notInRowOf("b", BASE), (world) =>
      world.model.exclusion === undefined
        ? undefined
        : "a refusal for A's old visit made an exclusion"
    ),
  },
  {
    name: "row fail: a return whose first row read fails gets T back once a read succeeds",
    source: "plan105 record, rowfail residual",
    start: unheldAlpha(EXCLUDING).start,
    script: [
      ...unheldAlpha(EXCLUDING).script,
      ev.switchTo("b"),
      ev.switchTo("a"),
      ev.pass(),
      ans.interestUnknown(),
      ans.holderUnknown(),
      "drain",
      "heartbeat",
      "rest",
    ],
    outcome: both(follows(T), inRowOf("a", T)),
  },
  {
    name: "empty transcript: a return with no role record restores no role topic",
    source: "joint check section 6, earlier rounds",
    start: unheldAlpha(EXCLUDING).start,
    script: [
      ...unheldAlpha(EXCLUDING).script,
      ev.switchTo("b"),
      ev.transcript("a", undefined),
      ev.switchTo("a"),
      ev.pass(),
      "drain",
      "heartbeat",
      "rest",
    ],
    outcome: expectGone(T),
  },
  {
    name: "owed: a subscribe after a silent move is credited to the host, which carries and follows it through a switch away and back",
    source:
      "registration-retry.test.ts rows 'a subscribe made after a move no session event announced, before that move's pass runs, is followed and registered by the session moved to' and '... stays with the session moved to through a switch away before that move's pass runs'",
    start: worldOf(EXCLUDING),
    script: [
      ev.moveTo("b"),
      ev.subscribe(BASE),
      "drain",
      ev.switchTo("c"),
      "drain",
      ev.switchTo("b"),
      ev.pass(),
      "drain",
      "heartbeat",
      "rest",
    ],
    outcome: both(follows(BASE), inRowOf("b", BASE), notInRowOf("c", BASE)),
  },
  {
    name: "owed late: a subscribe after a silent move back is credited to the host, which carries and follows it on its return",
    source:
      "registration-retry.test.ts row 'a subscribe made after a move no session event announced stays with the session moved to through a switch away before that move's pass runs'",
    start: worldOf(EXCLUDING),
    script: [
      ev.switchTo("b"),
      "drain",
      ev.moveTo("a"),
      ev.subscribe(BASE),
      "drain",
      ev.switchTo("c"),
      "drain",
      ev.switchTo("a"),
      ev.pass(),
      "drain",
      "heartbeat",
      "rest",
    ],
    outcome: both(
      follows(BASE),
      inRowOf("a", BASE),
      notInRowOf("b", BASE),
      notInRowOf("c", BASE)
    ),
  },
  {
    name: "Plan125 §3: a late old obligation does not displace a newer authorized owner",
    source: "returns/plan125.md §3",
    start: worldOf(EXCLUDING),
    script: [
      ev.switchTo("b"),
      ev.transcript("b", BETA),
      ev.roleSet(BETA),
      ev.deadline("move"),
      ev.listener(BETA, "b"),
      ev.switchTo("a"),
      ev.transcript("a", BETA),
      ev.roleSet(BETA),
      ans.claim("move"),
      lateClaim({ kind: "claimed" }, false),
      ev.switchTo("b"),
      ev.pass(),
      ...drainUnsentRegistrations,
    ],
    outcome: holdOf(BETA, "a", "confirmed"),
    historical: { guard: "adoptionFillsOnlyEmptySlot", violates: "I10" },
  },
  {
    name: "Plan119 §5: a newer pending obligation supersedes an old abandoned one for the same key",
    source: "returns/plan119.md §5",
    start: worldOf(EXCLUDING),
    script: [
      ev.transcript("a", BETA),
      ev.roleSet(BETA),
      "drain",
      ev.roleSet(BETA),
      ev.deadline("move"),
      ev.transcript("a", null),
      ev.pass(),
      ans.interestKnown(),
      ans.registered(),
      releaseFailed(`${BETA}@a`),
      lateClaim({ kind: "claimed" }, true),
      "drain",
      "heartbeat",
      "rest",
    ],
    outcome: (world) =>
      meet(world.model.obligations.pending, world.model.obligations.abandoned).length === 0
        ? undefined
        : "an obligation is both pending and abandoned",
    historical: { guard: "pendingSupersedesAbandoned", violates: "I10" },
  },
];

const noFrame = (world: World): string | undefined =>
  world.env.delivered.length > 0
    ? `${world.env.delivered.join(",")} reached the parent`
    : undefined;

const debtOrRetry =
  (session: string, subject: string) =>
  (world: World): string | undefined =>
    sessionOf(world.model, session).debt.includes(subject) ||
    world.model.interestRowCheck === session
      ? undefined
      : `${session} owes neither ${subject} nor a recovery`;

const owesNothing =
  (session: string, subject: string) =>
  (world: World): string | undefined =>
    debtOrRetry(session, subject)(world) === undefined
      ? `${session} still owes ${subject} or a recovery`
      : undefined;

const owes =
  (session: string, ...subjects: string[]) =>
  (world: World): string | undefined => {
    const missing = minus(subjects, sessionOf(world.model, session).debt);
    return missing.length > 0 ? `${session} no longer owes ${missing.join(",")}` : undefined;
  };

const recoveryOwed =
  (session: string) =>
  (world: World): string | undefined =>
    world.model.interestRowCheck === session ? undefined : `no recovery is owed for ${session}`;

const confirmedIn =
  (phase: Phase) =>
  (role: string, session: string) =>
  (world: World): string | undefined => {
    const hold = world.model.hold;
    return hold?.session === session &&
      sameRole(world.model, hold.role, role) &&
      hold.authority === "confirmed" &&
      hold.phase === phase
      ? undefined
      : `expected ${role}@${session} ${phase} and confirmed, found ${JSON.stringify(hold)}`;
  };

const openConfirmed = confirmedIn("open");
const withheldConfirmed = confirmedIn("withheld");

const withheldExcluding = withheldBeta(EXCLUDING);
const withheldCovered = withheldBeta(COVERED_WITHHELD);
const heldBetaOpen: ScriptStep[] = [ev.transcript("a", BETA), ev.roleSet(BETA), "drain"];
const restartedHandingBack: ScriptStep[] = [
  ev.transcript("a", ALPHA),
  ev.roleSet(ALPHA),
  "drain",
  ev.transcript("a", BETA),
  ev.roleSet(BETA),
  ...drainWithout(isEvent("releaseAnswer")),
  model({ kind: "restart" }),
];

const alphaRegistering: ScriptStep[] = [
  ev.transcript("a", ALPHA),
  ev.roleSet(ALPHA),
  "drain",
  ev.pass(),
  ...drainWithout(isEvent("registrationAnswer")),
];

const betaClaimedWhileRegistering: ScriptStep[] = [
  ...alphaRegistering,
  ev.transcript("a", BETA),
  ev.roleSet(BETA),
  ...drainWithout(isEvent("registrationAnswer")),
];

const moveClaimInFlight: ScriptStep[] = [
  ev.transcript("a", ALPHA),
  ev.roleSet(ALPHA),
  ...drainWithout(isEvent("claimAnswer")),
];

const lostApplied = (world: World): Move | undefined => {
  const inFlight = world.env.registration;
  return inFlight === undefined
    ? undefined
    : model(
        {
          kind: "registrationAnswer",
          registration: inFlight.registration,
          answer: { kind: "unanswered" },
        },
        "regLost",
        true
      );
};

const capturedAlpha: ScriptStep[] = [
  ev.transcript("a", ALPHA),
  ev.roleSet(ALPHA),
  ans.claim("move"),
  ev.capture(),
];

const alphaLapses: ScriptStep[] = [
  model({ kind: "restart" }),
  { kind: "listener", role: ALPHA, holder: "a", process: "gone" },
];

const orphanAtRestart: ScriptStep[] = [...capturedAlpha, ...alphaLapses, ev.transcript("a", BETA)];

const staleAfterRestart: ScriptStep[] = [
  ...capturedAlpha,
  ans.registered(),
  ...alphaLapses,
  ev.transcript("a", BETA),
];

const staleOpening: ScriptStep[] = [...unheldAlpha(EXCLUDING).script, ...alphaLapses];

const unsubscribedAtRestart: ScriptStep[] = [
  ev.subscribe(V),
  ans.registered(),
  ev.unsubscribe(V),
  model({ kind: "restart" }),
];

const legacyShortKey = worldOf(EXCLUDING, { rows: { a: [SHORT] } });

const unmappedRemoval: ScriptStep[] = [
  ev.subscribe(BASE),
  ans.registered(),
  ev.removal(BASE),
  ans.removalSend(),
  ans.unregistered(0),
];

const unknownRow = worldOf(COVERING, { rows: { a: [V] } });

const legacyBaseRow: World = { ...unheldAlpha(FORMS).start, rows: { a: [SHORT] } };

const coveringOpen = withheldBeta(COVERING);

const racedUnsubscribe: ScriptStep[] = [
  ...coveringOpen.script,
  ev.capture(),
  ans.registered(),
  ev.transcript("a", ALPHA),
  ev.subscribe(V),
  ans.registered(),
  ev.subscribe(BASE_WILD),
  ev.unsubscribe(V),
];

const failedHeldToolRemoval: ScriptStep[] = [
  ...heldBetaOpen,
  ev.pass(),
  "drain",
  ev.subscribe(T),
  ans.registered(),
  ev.unsubscribe(T),
  ans.removalSend(),
];

const resubscribedAfterFailedRemoval: ScriptStep[] = [
  ev.subscribe(V),
  ans.registered(),
  ev.unsubscribe(V),
  ans.removalSend(),
  ans.unregistered(0, false),
  ev.subscribe(V),
];

const subscribedV: ScriptStep[] = [ev.subscribe(V), ans.registered()];

const refusedWhileOpen: ScriptStep[] = [
  ...heldBetaOpen,
  "heartbeat",
  ev.subscribe(T),
  lostApplied,
  ev.reconnect(),
  ans.refused(T),
];

const refusedBeforeClaim: ScriptStep[] = [
  ...unheldAlpha(EXCLUDING).script,
  ev.reconnect(),
  ans.refused(T),
  ev.transcript("a", BETA),
  ans.registered(),
];

const childReleaseOwed: ScriptStep[] = [
  ...heldBetaOpen,
  ev.child(T, true),
  ev.subscribe(BASE),
  lostApplied,
  ev.child(T, false),
];

const refusedAfterChild: ScriptStep[] = [ev.subscribe(V), ev.child(BASE, true), ans.refused(V)];

const openedDuringRegistration: ScriptStep[] = [
  ...heldBetaOpen,
  ev.subscribe(V),
  ans.registered(),
  ev.unsubscribe(V),
  ev.child(T, true),
  ev.capture(),
  ev.roleSet(ALPHA),
  ans.claim("move"),
];

const notHeldBy =
  (role: string, session: string) =>
  (world: World): string | undefined =>
    world.holders[role] === session ? `${role} is still held for ${session}` : undefined;
const roleSetDuringSettlement: ScriptStep[] = [
  ...withheldExcluding.script,
  ev.switchTo("b"),
  ev.pass(),
  ...repeat(until(passAt("settleCleanup"))),
  ev.roleSet(BETA),
];
const moveClaimed = model({ kind: "claimAnswer", actor: "move", answer: { kind: "claimed" } });
const settlementFailsAfterDeadline: ScriptStep[] = [
  ...roleSetDuringSettlement,
  ev.deadline("pass"),
  moveClaimed,
  ans.unregistered("abandoned", false),
];
const withheldOwingTwo = withheldBeta(configOf({ [ALPHA]: [T, V], [BETA]: [BASE] }));
const twoFailedOneChildHeld: ScriptStep[] = [
  ...withheldOwingTwo.script,
  ev.transcript("a", null),
  ev.pass(),
  ans.interestKnown(),
  ev.child(T, true),
  ans.unregistered("pass", false),
];

const M3_TRACES: readonly ScriptedTrace[] = [
  {
    name: "A1: a pass that spans a switch away and back lands its claim but does not settle",
    source: "tester173-probes.ts A1; return item 1.1",
    start: worldOf(EXCLUDING, { holders: {} }),
    script: [
      ev.transcript("a", ALPHA),
      ev.pass(),
      ...repeat(until(passAt("claim"))),
      ev.switchTo("b"),
      ev.switchTo("a"),
      ans.claim(),
    ],
    outcome: (world) =>
      world.model.pass === undefined ? undefined : "the pass went on after its visit ended",
    historical: { guard: "taskActsOnlyWhileLive", violates: "I11" },
  },
  {
    name: "A2: an accepted registration saves no proof for a role it did not capture",
    source: "tester173-probes.ts A2; return item 1.2",
    start: worldOf(COVERING, { holders: { [ALPHA]: "a" } }),
    script: [
      ev.transcript("a", ALPHA),
      ev.pass(),
      "drain",
      ev.reconnect(),
      ev.transcript("a", BETA),
      ev.pass(),
      ...repeat(until((world) => world.model.pass?.step.at === "lane")),
      ans.registered(),
    ],
    outcome: (world) => {
      const proof = sessionOf(world.model, "a").proof;
      return proof !== undefined && sameRole(world.model, proof.role, BETA)
        ? `beta's proof was saved from a capture of alpha: ${JSON.stringify(proof)}`
        : undefined;
    },
  },
  {
    name: "RW1: a child-only V is not delivered to a withheld hold's parent",
    source: "tester173-probes.ts RW1; ruling 3.1",
    start: withheldExcluding.start,
    script: [
      ...withheldExcluding.script,
      ev.child(V, true),
      ev.reconnect(),
      ans.registered(),
      ev.frame(V),
      ev.frameWrite(V),
    ],
    outcome: noFrame,
  },
  {
    name: "RW2: a frame of T after a read named another holder of alpha is not delivered",
    source: "tester173-probes.ts RW2; ruling 3.1",
    start: withheldCovered.start,
    script: [
      ...withheldCovered.script,
      ev.transcript("a", ALPHA),
      ev.listener(ALPHA, "x"),
      ev.pass(),
      ans.interestKnown(),
      ans.holderKnown(),
      ev.frame(T),
      ev.frameWrite(T),
    ],
    outcome: noFrame,
  },
  {
    name: "Q2: a cleanup removal answered after the opening commits is registered again at once",
    source: "tester173-probes.ts Q2; return section 8, the I1 schedule",
    start: withheldExcluding.start,
    script: [
      ...withheldExcluding.script,
      ev.switchTo("b"),
      ev.switchTo("a"),
      ev.pass(),
      ans.interestKnown(),
      ans.holderKnown(),
      ans.removalSend(0),
      ans.unregistered("pass", true),
      ans.registered(),
      ans.unregistered(0, true),
      "drain",
    ],
    outcome: (world) =>
      world.model.followed.includes(V) && !rowHas(world, "a", V)
        ? "V is followed but missing from a's row"
        : undefined,
  },
  {
    name: "T5: a claim answered after the transcript went back keeps beta's proof and mask",
    source: "tester173-probes.ts T5; return items 8.2 and 8.5",
    start: C_START,
    script: [
      ...C_SCRIPT,
      ev.transcript("b", ALPHA),
      ev.pass(),
      ...repeat(until(passAt("claim"))),
      ev.transcript("b", BETA),
      ans.claim(),
    ],
    historical: { guard: "claimDropsReplacedDecision", violates: "I11" },
  },
  {
    name: "section 7: a failed settlement cleanup answered after a host move owes nothing today and keeps b's debt under the new rules",
    source: "return section 7, the M2 I15 schedule (moveTo); today's outcome from return-0a77e9b8",
    start: withheldExcluding.start,
    script: [
      ...withheldExcluding.script,
      ev.switchTo("b"),
      ev.pass(),
      ...repeat(until(passAt("settleCleanup"))),
      ev.moveTo("a"),
      ans.unregistered("pass", false),
    ],
    outcome: debtOrRetry("b", T),
    historical: { guard: "failedSettlementCleanupOutlivesTask", violates: "I15" },
  },
  {
    name: "section 7: a failed settlement cleanup answered after the pass's deadline owes nothing today and keeps b's debt under the new rules",
    source:
      "return section 7, the M2 I15 schedule (deadline); today's outcome from return-0a77e9b8",
    start: withheldExcluding.start,
    script: [
      ...withheldExcluding.script,
      ev.switchTo("b"),
      ev.pass(),
      ...repeat(until(passAt("settleCleanup"))),
      ev.deadline("pass"),
      ans.unregistered("abandoned", false),
    ],
    outcome: debtOrRetry("b", T),
    control: {
      rules: {
        ...NEW_RULES,
        deadlineFreesQueue: false,
        failedSettlementCleanupOutlivesTask: false,
      },
      violates: "I15",
    },
  },
  {
    name: "a role set on b while b's settlement removal of T is in flight opens at once today and lands withheld under the new rules",
    source: "Plan v192 item 1",
    start: withheldExcluding.start,
    script: [...roleSetDuringSettlement, moveClaimed],
    outcome: both(withheldConfirmed(BETA, "b"), owes("b", T)),
  },
  {
    name: "a role set on b while b's settlement removal of T is in flight opens when the removal succeeds",
    source: "Plan v192 item 1",
    start: withheldExcluding.start,
    script: [...roleSetDuringSettlement, moveClaimed, ans.unregistered("pass", true)],
    outcome: both(openConfirmed(BETA, "b"), owesNothing("b", T)),
  },
  {
    name: "a role set on b while b's settlement removal of T is in flight stays withheld with T owed after the deadline and the failed answer",
    source:
      "the search from the depth-8 Job's state after event 18 (deep/deep-withheld-beta.log), Plan v192",
    start: withheldExcluding.start,
    script: settlementFailsAfterDeadline,
    outcome: both(withheldConfirmed(BETA, "b"), owes("b", T), recoveryOwed("b")),
    control: {
      rules: {
        ...NEW_RULES,
        deadlineFreesQueue: false,
        settlementCleanupOwedFromSend: false,
        claimWaitsForRegistration: false,
      },
      violates: "phase",
    },
  },
  {
    name: "the retry of that cleanup clears T's debt and opens beta@b",
    source: "Plans v192 and v193",
    start: withheldExcluding.start,
    script: [...settlementFailsAfterDeadline, "heartbeat", "rest"],
    outcome: both(openConfirmed(BETA, "b"), owesNothing("b", T)),
  },
  {
    name: "a failed settlement cleanup answered after a host move keeps T, which b's child took up meanwhile",
    source: "the depth-8 Job's I15 trace (deep/deep-withheld-beta.log, events 14-21); Plan v188",
    start: withheldExcluding.start,
    script: [
      ...withheldExcluding.script,
      ev.switchTo("b"),
      ev.pass(),
      ans.interestKnown(),
      ans.registered(),
      ans.released(),
      ans.interestKnown(),
      ev.moveTo("a"),
      ev.child(T, true),
      ans.unregistered("pass", false),
    ],
    outcome: both(owes("b", T), recoveryOwed("b")),
    historical: { guard: "childExemptionAtAnswer", violates: "I15" },
  },
  {
    name: "a failed recovery cleanup of T and V, whose T a's child took up in flight, keeps both owed",
    source: "Plan v188 item 5, Plan v190 item 1",
    start: withheldOwingTwo.start,
    script: twoFailedOneChildHeld,
    outcome: both(owes("a", T, V), recoveryOwed("a")),
    historical: { guard: "childExemptionAtAnswer", violates: "I3" },
  },
  {
    name: "the retry of that cleanup removes V and clears T's debt without removing T",
    source: "Plan v188 items 3 and 5",
    start: withheldOwingTwo.start,
    script: [...twoFailedOneChildHeld, "drain", ev.pass(), "drain"],
    outcome: both(
      (world) =>
        sessionOf(world.model, "a").debt.length === 0
          ? undefined
          : `a still owes ${sessionOf(world.model, "a").debt.join(",")}`,
      (world) => (rowHas(world, "a", T) ? undefined : "T was removed from a's row"),
      notInRowOf("a", V)
    ),
    historical: { guard: "childExemptionAtAnswer", violates: "I3" },
  },
  {
    name: "send order: a registration sent before an unsubscribe's removal does not re-add V",
    source: "return section 7, the M2 I13 schedule at depth 5; Plan v239 point 2 (topic turns)",
    start: C_START,
    script: [
      ...C_SCRIPT,
      ev.subscribe(V),
      ans.registered(),
      ev.pass(),
      ...repeat(
        until((world) => world.env.registration !== undefined || world.model.pass === undefined)
      ),
      ev.unsubscribe(V),
      ans.removalSend(0),
      ans.unregistered(0, true),
      ans.registered(),
      "drain",
      "heartbeat",
      "rest",
    ],
    outcome: notInRowOf("b", V),
  },
  {
    name: "ruling 3.3: a lifted contradiction ends in an open, confirmed hold",
    source: "plan177 ruling 3; return item 2.2",
    start: worldOf(EXCLUDING),
    script: [
      ...heldBetaOpen,
      ev.listener(BETA, "x"),
      ev.pass(true),
      ans.interestKnown(),
      ans.holderKnown(),
      ans.registered(),
      ans.claimLost(),
      "drain",
      ev.listener(BETA, "a"),
      "heartbeat",
      "heartbeat",
      "rest",
    ],
    outcome: openConfirmed(BETA, "a"),
    historical: { guard: "selfConflictAnswersClaim", violates: "D5" },
  },
  {
    name: "ruling 3.3: a claim whose answer was lost ends in an open, confirmed hold",
    source: "plan177 ruling 3; return item 2.6",
    start: worldOf(EXCLUDING),
    script: [
      ev.transcript("a", BETA),
      ev.pass(),
      ...repeat(until(passAt("claim"))),
      ans.claimLost("pass", true),
      "drain",
      "heartbeat",
      "heartbeat",
      "rest",
    ],
    outcome: openConfirmed(BETA, "a"),
    historical: { guard: "selfConflictAnswersClaim", violates: "D5" },
  },
  {
    name: "ruling 3.3: a process restart ends in an open, confirmed hold",
    source: "plan177 ruling 3; return item 2.6",
    start: worldOf(EXCLUDING),
    script: [...heldBetaOpen, model({ kind: "restart" }), "heartbeat", "heartbeat", "rest"],
    outcome: openConfirmed(BETA, "a"),
    historical: { guard: "selfConflictAnswersClaim", violates: "D5" },
  },
  {
    name: "K9: a restart in the middle of a hand-back releases the unwanted role by its holding process",
    source: "Plan v200 decision 3; contract test K9",
    start: worldOf(EXCLUDING),
    script: [
      ...restartedHandingBack,
      "drain",
      "heartbeat",
      { kind: "listener", role: ALPHA, holder: "a", process: "gone" },
      "heartbeat",
      "rest",
    ],
    control: { rules: { ...NEW_RULES, restartReadsHeldRoles: false }, violates: "D6" },
    outcome: both(notHeldBy(ALPHA, "a"), openConfirmed(BETA, "a")),
  },
  {
    name: "Plan v200 point 4: the restart read spares a role another live process of the session renews",
    source: "Plan v200 decision 3; role_claim_process_test.go second-process cases",
    start: worldOf(EXCLUDING),
    script: [
      ...restartedHandingBack,
      { kind: "listener", role: ALPHA, holder: "a", process: "twin" },
      "drain",
      "heartbeat",
      "rest",
    ],
    control: { rules: { ...NEW_RULES, handBackSparesRenewedProcess: false }, violates: "I10" },
    outcome: (world) =>
      world.holders[ALPHA] === "a" && world.processes[ALPHA] === "twin"
        ? undefined
        : `${ALPHA} was taken from the live process that renews it`,
  },
  {
    name: "Plan v205: a claim that lands while the pass's registration carries alpha waits, and a lost answer still ends in an open hold",
    source: "Plan v205 rule 2; I19",
    start: worldOf(EXCLUDING),
    script: [
      ...betaClaimedWhileRegistering,
      ans.unanswered(),
      "drain",
      "heartbeat",
      "heartbeat",
      "rest",
    ],
    control: { rules: { ...NEW_RULES, claimWaitsForRegistration: false }, violates: "phase" },
    outcome: both(openConfirmed(BETA, "a"), notInRowOf("a", T)),
  },
  {
    name: "Plan v221: a claim that lands while the pass's registration carried nothing into the session's row opens with no wait",
    source: "Plan v221 item 2",
    start: withheldExcluding.start,
    script: [
      ...withheldExcluding.script,
      ev.transcript("b", BETA),
      ev.switchTo("b"),
      ev.pass(),
      ...drainWithout(isEvent("claimAnswer")),
      ans.claim(),
    ],
    outcome: both(openConfirmed(BETA, "b"), (world) =>
      world.model.pass?.session === "b" ? undefined : "b's pass ended before its claim landed"
    ),
  },
  {
    name: "Plan v206: the pass's deadline before the claim, its registration landing before the claim",
    source: "Plan v206 rule 2",
    start: worldOf(EXCLUDING),
    script: [
      ...alphaRegistering,
      ev.deadline("pass"),
      ans.registered(),
      ev.transcript("a", BETA),
      ev.roleSet(BETA),
      "drain",
      "heartbeat",
      "heartbeat",
      "rest",
    ],
    control: { rules: { ...NEW_RULES, landedCaptureOwesRemoval: false }, violates: "phase" },
    outcome: both(openConfirmed(BETA, "a"), notInRowOf("a", T)),
  },
  {
    name: "Plan v206: the claim before the pass's deadline, its registration landing after the claim",
    source: "Plan v206 rule 2",
    start: worldOf(EXCLUDING),
    script: [
      ...betaClaimedWhileRegistering,
      ev.deadline("pass"),
      ans.registered(),
      "drain",
      "heartbeat",
      "heartbeat",
      "rest",
    ],
    control: { rules: { ...NEW_RULES, landedCaptureOwesRemoval: false }, violates: "phase" },
    outcome: both(openConfirmed(BETA, "a"), notInRowOf("a", T)),
  },
  {
    name: "Plan v210: a claim answered after the stop began is handed back by the stop's release",
    source: "Plan v210 points 1 and 2",
    start: worldOf(EXCLUDING),
    script: [...moveClaimInFlight, model({ kind: "shutdown" }), "drain", "rest"],
    control: { rules: { ...NEW_RULES, stopRecordsClaims: false }, violates: "I10" },
    outcome: notHeldBy(ALPHA, "a"),
  },
  {
    name: "Plan v222 option 1: after a restart, a stale role subject in the row holds the claim until the settlement removes it",
    source: "Plan v222 option 1; whole-file finding P1; Plan v239 point 4",
    start: worldOf(EXCLUDING),
    script: [
      ...staleAfterRestart,
      ev.pass(true),
      ans.rolesKnown(),
      ans.registered(),
      ans.interestKnown(),
      ev.roleSet(BETA),
      ans.claim("move"),
      "drain",
      "heartbeat",
      "rest",
    ],
    control: { rules: { ...NEW_RULES, claimWaitsForStaleRow: false }, violates: "phase" },
    outcome: both(openConfirmed(BETA, "a"), notInRowOf("a", T)),
  },
  {
    name: "Plan v223: an orphan of the previous process that lands before the first fenced write is in the row the recovery reads",
    source: "Plan v223 points 1 to 3; Plan v239 point 4",
    start: worldOf(EXCLUDING),
    script: [
      ...orphanAtRestart,
      ev.pass(true),
      ans.rolesKnown(),
      ans.unregistered("abandoned"),
      ans.registered(),
      ans.interestKnown(),
      ev.roleSet(BETA),
      ans.claim("move"),
      "drain",
      "heartbeat",
      "rest",
    ],
    control: { rules: { ...NEW_RULES, claimWaitsForStaleRow: false }, violates: "phase" },
    outcome: both(openConfirmed(BETA, "a"), notInRowOf("a", T)),
  },
  {
    name: "Plan v223: a restart whose row holds nothing stale opens at its claim, with no wait",
    source: "Plan v223 point 4",
    start: worldOf(EXCLUDING),
    script: [
      ev.transcript("a", ALPHA),
      "heartbeat",
      "rest",
      model({ kind: "restart" }),
      ev.pass(true),
      ...repeat(until(passAt("claim"))),
      ans.claim(),
    ],
    outcome: openConfirmed(ALPHA, "a"),
  },
  {
    name: "Plan v222 option 2: a subject unsubscribed after a registration whose answer is lost is owed cleanup like any right lost while the hold is open",
    source: "Plan v222 option 2; Plan v242 ruling 2",
    start: coveringOpen.start,
    script: [...racedUnsubscribe, lostApplied, "drain", "heartbeat", "rest"],
    outcome: notInRowOf("a", V),
  },
];

const SCRIPTED_TRACES: readonly ScriptedTrace[] = [
  {
    name: "A: noopen, a withheld hold whose target excludes T",
    source: "tester169-noopen.ts row excl; return-a09795ef finding A",
    start: unheldAlpha(EXCLUDING).start,
    script: noopen(EXCLUDING),
    control: { rules: TODAY_RULES, violates: "I2" },
    outcome: both(expectOpen(BETA, [V]), expectGone(T)),
  },
  {
    name: "A: noopen, a withheld hold whose target is T while V is owed",
    source: "tester169-noopen.ts row coverwithheld; return-a09795ef finding A",
    start: unheldAlpha(COVERED_WITHHELD).start,
    script: noopen(COVERED_WITHHELD),
    control: { rules: TODAY_RULES, violates: "I2" },
    outcome: both(expectOpen(BETA, [T]), expectGone(V)),
  },
  {
    name: "R1 row 1: interest and holder reads unknown",
    source: "plan150 combined return finding 1 (probe-r1); plan159 disposition",
    start: unheldAlpha(COVERING).start,
    script: [
      ...coveringHold(COVERING),
      ev.pass(),
      ans.interestUnknown(),
      ans.holderUnknown(),
      "drain",
      "heartbeat",
      "rest",
    ],
    control: { rules: PLAN150_RULES, violates: "I1" },
    outcome: expectOpen(BETA, [T]),
  },
  {
    name: "R1 row 2: interest row known without T, holder read unknown",
    source: "plan159 disposition (known-row-without-T variant)",
    start: unheldAlpha(COVERING).start,
    script: [
      ...coveringHold(COVERING),
      ev.pass(),
      ans.interestRow([]),
      ans.holderUnknown(),
      "drain",
      "heartbeat",
      "rest",
    ],
    control: { rules: PLAN150_RULES, violates: "I1" },
    outcome: expectOpen(BETA, [T]),
  },
  {
    name: "R1 row 3 control: no hold, T no right covers is removed",
    source: "plan159 disposition (control); return-a09795ef finding B rows 1-3",
    start: unheldAlpha(COVERING).start,
    script: [
      ...unheldAlpha(COVERING).script,
      ev.transcript("a", null),
      ev.reconnect(),
      "drain",
      ev.pass(),
      ans.interestKnown(),
      "drain",
      "heartbeat",
      "rest",
    ],
    outcome: expectGone(T),
  },
  {
    name: "B row 4: a withheld hold's recovery removes T on the opening branch",
    source: "return-a09795ef finding B (row 4 is the opening branch)",
    start: unheldAlpha(EXCLUDING).start,
    script: [
      ...coveringHold(EXCLUDING),
      ev.pass(),
      ans.interestKnown(),
      ans.holderUnknown(),
      ans.unregistered(),
      "drain",
      "heartbeat",
      "rest",
    ],
    outcome: both(expectOpen(BETA, [V]), expectGone(T)),
  },
  {
    name: "C: a switch carries a withheld hold's V past b's refusal, then a 409 naming b lands it",
    source: "return-a09795ef finding C",
    start: C_START,
    script: [
      ...C_SCRIPT,
      ev.switchTo("a"),
      ev.roleSet(BETA),
      "drain",
      ev.switchTo("b"),
      ev.listener(BETA, "b"),
      ev.pass(),
      "drain",
      "heartbeat",
      "rest",
    ],
    control: { rules: TODAY_RULES, violates: "I4" },
    outcome: (world) =>
      world.model.followed.includes(V) ? "b follows V past its own refusal" : undefined,
  },
  {
    name: "w1 midpass: the transcript leaves the role during the interest read",
    source: "tester163-probes-v2.ts probe-w1 row 3",
    start: unheldAlpha(COVERED_WITHHELD).start,
    script: [
      ...coveringHold(COVERED_WITHHELD),
      ev.pass(),
      ev.transcript("a", null),
      ans.interestKnown(),
      ans.interestKnown(),
      "drain",
      "heartbeat",
      "heartbeat",
      "rest",
    ],
    outcome: both(
      (world) => (world.model.hold === undefined ? undefined : "the hold survived"),
      expectGone(T, V)
    ),
  },
  {
    name: "a failed tool removal is queued again and sent as itself",
    source: "Plan v234 point 2; batch-v230 class F2",
    start: worldOf(EXCLUDING),
    script: [...failedHeldToolRemoval, ans.unregistered(0, false), "drain", "heartbeat", "rest"],
    outcome: notInRowOf("a", T),
    historical: { guard: "everyFailedCleanupRetried", violates: "I13" },
  },
  {
    name: "a subscribe whose ledger write does not land answers that it did not save the subscription",
    source: "Plan v245; envoy.ts:3554, 7869-7870",
    start: worldOf(COVERING),
    script: [
      ...resubscribedAfterFailedRemoval,
      ans.registered(true),
      model({ kind: "restart" }),
      "drain",
      "heartbeat",
      "rest",
    ],
    control: { rules: TODAY_RULES, violates: "I20" },
    outcome: both(notFollowed(V), notInRowOf("a", V)),
    historical: { guard: "subscribeAnswersSaved", violates: "I20" },
  },
  {
    name: "an unsubscribe whose ledger write does not land answers that it did not save the unsubscribe",
    source: "Plan v245; envoy.ts:7950-7996, 5915-5953",
    start: worldOf(COVERING),
    script: [
      ...subscribedV,
      ev.unsubscribe(V, true),
      ans.removalSend(),
      model({ kind: "restart" }),
      { kind: "env", event: { kind: "orphanLand", index: 0, ok: true } },
      "drain",
      "heartbeat",
      "rest",
    ],
    control: { rules: TODAY_RULES, violates: "I20" },
    outcome: both(follows(V), inRowOf("a", V)),
    historical: { guard: "unsubscribeAnswersSaved", violates: "I20" },
  },
  {
    name: "a subject refused after the hold opened, carried by a possibly landed capture, is owed cleanup and the hold stays open",
    source: "Plan v242 ruling 2 case (a); v239walks2 seed 456",
    start: worldOf(EXCLUDING),
    script: [...refusedWhileOpen, ans.unanswered(), "drain", "heartbeat", "rest"],
    outcome: both(openConfirmed(BETA, "a"), notInRowOf("a", T)),
    historical: { guard: "lostRightOwesCleanup", violates: "I13" },
  },
  {
    name: "a role subject the row holds that a refusal took before the claim holds the claim until the settlement removes it",
    source: "Plans v192, v206, v222; full universe from unheld alpha opening",
    start: unheldAlpha(EXCLUDING).start,
    script: [...refusedBeforeClaim, "heartbeat", "rest"],
    control: { rules: { ...NEW_RULES, claimWaitsForRefusedRow: false }, violates: "phase" },
    outcome: both(openConfirmed(BETA, "a"), notInRowOf("a", T)),
  },
  {
    name: "a settlement whose row read is unknown does not end the wait of a refused role subject the row holds",
    source: "Plans v192, v206, v222; search from refusedBeforeClaim",
    start: unheldAlpha(EXCLUDING).start,
    script: [
      ...refusedBeforeClaim,
      ev.pass(),
      ans.notSent(),
      ans.interestUnknown(),
      "heartbeat",
      "heartbeat",
      "rest",
    ],
    control: { rules: { ...NEW_RULES, claimWaitsForRefusedRow: false }, violates: "phase" },
    outcome: both(openConfirmed(BETA, "a"), notInRowOf("a", T)),
  },
  {
    name: "a claim that lands again on the open hold of its role keeps it open while a registration carrying a subject outside the target is in flight",
    source: "Plan v242 ruling 3; envoy.ts:5266-5270, registration-state.ts:251",
    start: worldOf(EXCLUDING),
    script: [...heldBetaOpen, "heartbeat", ev.subscribe(BASE), ev.roleSet(BETA), ans.claim("move")],
    outcome: openConfirmed(BETA, "a"),
  },
  {
    name: "a claim on a hold that is not open waits for a registration carrying a subject outside the target",
    source: "Plans v205, v221, v242 ruling 3",
    start: worldOf(EXCLUDING),
    script: [ev.subscribe(BASE), ev.transcript("a", BETA), ev.roleSet(BETA), ans.claim("move")],
    outcome: withheldConfirmed(BETA, "a"),
  },
  {
    name: "a recovery opening removes the stale role subjects its read found before it commits",
    source: "Plan v239 point 1; batch-v234 class P",
    start: unheldAlpha(EXCLUDING).start,
    script: [...staleOpening, ev.roleSet(BETA), ans.claim("move"), "drain", "heartbeat", "rest"],
    control: { rules: { ...NEW_RULES, openingCleansStaleRow: false }, violates: "phase" },
    outcome: both(openConfirmed(BETA, "a"), notInRowOf("a", T)),
  },
  {
    name: "an unsubscribe whose removal is not sent before a restart is removed by the next recovery",
    source: "Plan v239 point 2; batch-v234 class U",
    start: worldOf(COVERING),
    script: [...unsubscribedAtRestart, "drain", "heartbeat", "rest"],
    outcome: both(notFollowed(V), notInRowOf("a", V)),
    historical: { guard: "recoveryReleasesUnfollowed", violates: "I13" },
  },
  {
    name: "an unsubscribe whose removal is lost at a restart is removed by the next recovery",
    source: "Plan v239 point 2; batch-v234 class U",
    start: worldOf(COVERING),
    script: [
      ev.subscribe(V),
      ans.registered(),
      ev.unsubscribe(V),
      ans.removalSend(),
      model({ kind: "restart" }),
      { kind: "env", event: { kind: "orphanLand", index: 0, ok: false } },
      "drain",
      "heartbeat",
      "rest",
    ],
    outcome: both(notFollowed(V), notInRowOf("a", V)),
    historical: { guard: "recoveryReleasesUnfollowed", violates: "I13" },
  },
  {
    name: "a child's subject left in the row at a restart is removed, because the ledger lists it as unfollowed",
    source: "Plan v239 point 3; envoy.ts:3555-3563",
    start: worldOf(COVERING),
    script: [
      ev.child(V, true),
      ev.capture(),
      model({ kind: "restart" }),
      ans.unregistered("abandoned"),
      "drain",
      "heartbeat",
      "rest",
    ],
    outcome: both(notFollowed(V), notInRowOf("a", V)),
    historical: { guard: "recoveryReleasesUnfollowed", violates: "I13" },
  },
  {
    name: "a recovery follows as the session's own a row subject that names no role and that the ledger does not know",
    source: "Plan v239 point 3; envoy.ts:5933-5953",
    start: unknownRow,
    script: ["heartbeat", "rest"],
    outcome: both(follows(V), inRowOf("a", V)),
    historical: { guard: "recoveryAdoptsUnknownRow", violates: "I13" },
  },
  {
    name: "a replayed removal sent without the short-key map keeps its subject unfollowed, so the next recovery removes the short form",
    source: "Plan v239 seed 87; batch-v234 I13 seed 87",
    start: legacyShortKey,
    script: [...unmappedRemoval, "drain", "heartbeat", "rest"],
    control: { rules: TODAY_RULES, violates: "I13" },
    outcome: both(notFollowed(BASE), notInRowOf("a", BASE)),
    historical: { guard: "unmappedRemovalKeepsUnfollowed", violates: "I13" },
  },
  ...M2_TRACES,
  ...M3_TRACES,
];

describe("role authority: scripted traces", () => {
  for (const trace of SCRIPTED_TRACES) {
    test(`${trace.name} (${trace.source})`, () => {
      const control = trace.control;
      if (control !== undefined) {
        const old = runScript(trace.start, trace.script, control.rules);
        expect(old.violations.map((violation) => violation.invariant)).toContain(control.violates);
        const first = old.violations.find((violation) => violation.invariant === control.violates);
        note(`scripted ${trace.name}, control:\n${describeViolation(first as Violation)}`);
      }
      const fresh = runScript(trace.start, trace.script, NEW_RULES);
      expect(fresh.violations.map(describeViolation)).toEqual([]);
      expect(trace.outcome?.(fresh.world)).toBeUndefined();
      if (trace.historical !== undefined) {
        const { guard, violates } = trace.historical;
        const old = runScript(trace.start, trace.script, { ...NEW_RULES, [guard]: false });
        expect(old.violations.map((violation) => violation.invariant)).toContain(violates);
        note(`scripted ${trace.name}, without ${guard}: ${violates} broken`);
      }
    });
  }
  test("an explicit role set with inbound off leaves no claim or role move", () => {
    const result = runScript(
      worldOf(INBOUND_OFF),
      [ev.transcript("a", ALPHA), ev.roleSet(ALPHA)],
      NEW_RULES
    );
    expect(result.world.model.move).toBeUndefined();
    expect(result.world.holders[ALPHA]).toBeUndefined();
  });

  test("an unsubscribe of a registry-only topic answers no removed subject, so recovery can adopt it after a restart", () => {
    const result = runScript(
      worldOf(EXCLUDING, { rows: { a: [BASE_WILD] } }),
      [ev.unsubscribe(BASE_WILD), model({ kind: "restart" }), "heartbeat", "rest"],
      NEW_RULES
    );
    expect(result.violations.map(describeViolation)).toEqual([]);
    expect(result.world.ghost.answers).toEqual({});
    expect(result.world.model.followed).toContain(BASE_WILD);
    expect(rowSubjects(result.world, "a")).toContain(BASE_WILD);
  });

  test("a superseded hand-back remains visible through registration until the stop names it", () => {
    const result = runScript(
      worldOf(EXCLUDING),
      [
        ev.roleSet(ALPHA),
        ans.claim("move"),
        ev.roleSet(BETA),
        ans.claim("move"),
        model({ kind: "releaseAnswer", key: "alpha@a#0", ok: false, superseded: true }),
        ev.reconnect(),
        "drain",
        ev.shutdown(),
      ],
      NEW_RULES
    );
    expect(result.violations.map(describeViolation)).toEqual([]);
    expect(result.world.model.obligations.superseded).toEqual(["alpha@a#0"]);
    expect(result.world.holders[ALPHA]).toBeNull();
    expect(result.world.holders[BETA]).toBeNull();
  });

  test.each(["claimed", "refused"] as const)(
    "a heartbeat reassert answered %s after its deadline keeps only a granted obligation",
    (answer) => {
      const start = runScript(
        worldOf(EXCLUDING),
        [
          ev.roleSet(ALPHA),
          ans.claim("move"),
          "drain",
          ev.pass(true),
          ...repeat(until(passAt("reassertRead"))),
          model({ kind: "holderRead", actor: "pass", current: true, answer: { known: true, holder: null } }),
          model({ kind: "deadline", actor: "pass" }),
        ],
        NEW_RULES
      );
      const claim = start.world.model.lateClaims[0];
      if (claim === undefined) throw new Error("the heartbeat reassert send was not captured");
      const result = runScript(
        start.world,
        [
          ev.transcript("b", null),
          ev.switchTo("b"),
          ev.pass(),
          ...drainWithout(isEvent("lateClaimAnswer")),
          model({
            kind: "lateClaimAnswer",
            claim,
            answer:
              answer === "claimed" ? { kind: "claimed" } : { kind: "held", holder: "b" },
          }),
        ],
        NEW_RULES
      );
      expect(start.violations.map(describeViolation)).toEqual([]);
      expect(result.violations.map(describeViolation)).toEqual([]);
      expect(result.world.model.hold).toBeUndefined();
      expect(result.world.model.projection).toBeUndefined();
      expect(result.world.model.obligations.pending).toEqual(
        answer === "claimed" ? ["alpha@a#0"] : []
      );
      expect(result.world.model.lateClaims).toEqual([]);
    }
  );

  test("a recovery refresh port reads the changed transcript before deciding its opening", () => {
    const result = runScript(
      worldOf(EXCLUDING),
      [
        ev.transcript("a", ALPHA),
        ev.pass(),
        ans.interestKnown(),
        ev.transcript("a", null),
        model({ kind: "recoveryStart", session: "a", refreshing: true }),
        "drain",
        "rest",
      ],
      NEW_RULES
    );
    expect(result.violations.map(describeViolation)).toEqual([]);
    expect(result.world.model.projection).toBeUndefined();
    expect(result.world.model.followed).not.toContain(T);
  });

  test("a queue completion port releases a pass left behind by a silent host move", () => {
    const result = runScript(
      worldOf(EXCLUDING),
      [
        ev.pass(),
        ev.moveTo("b"),
        model({ kind: "taskEnd", actor: "pass", session: "a" }),
        ev.pass(),
        "drain",
        "rest",
      ],
      NEW_RULES
    );
    expect(result.violations.map(describeViolation)).toEqual([]);
    expect(result.world.model.local).toBe("b");
    expect(result.world.model.pass).toBeUndefined();
  });

  test("a real capture port registers the follows that exist at its send", () => {
    const result = runScript(
      worldOf(EXCLUDING),
      [
        model({ kind: "registrationCapture", by: "state", session: "a" }),
        ans.registered(),
        ev.subscribe(V),
        ans.registered(),
        model({ kind: "registrationCapture", by: "state", session: "a" }),
        ans.registered(),
        "rest",
      ],
      NEW_RULES
    );
    expect(result.violations.map(describeViolation)).toEqual([]);
    expect(rowSubjects(result.world, "a")).toEqual([V]);
    expect(result.world.env.registered.a).toEqual([V]);
  });

  test("phase counts an automatic claim's queued removal outside its target, but not an explicit role set's", () => {
    const automatic: ScriptStep[] = [
      ...alphaRegistering,
      ans.registered(),
      ev.transcript("a", BETA),
      ans.interestKnown(),
      ev.pass(true),
      ...repeat(until(passAt("settleRelease"))),
      ans.released(),
      ans.claim(),
      "drain",
    ];
    const fault = { ...NEW_RULES, claimWaitsForRegistration: false };
    const fixed = runScript(worldOf(EXCLUDING), automatic, NEW_RULES);
    const broken = runScript(worldOf(EXCLUDING), automatic, fault);
    expect(fixed.violations.map(describeViolation)).toEqual([]);
    expect(broken.violations.map((violation) => violation.invariant)).toContain("phase");
    const explicit = runScript(
      worldOf(EXCLUDING),
      [ev.transcript("a", ALPHA), ev.roleSet(ALPHA), "drain", ev.roleSet(BETA), ans.claim("move")],
      fault
    );
    expect(explicit.violations.map(describeViolation)).toEqual([]);
  });

  test("an unanswered same-key claim that landed during an older release does not fail I10 once that release succeeds, while a dropped known grant still fails I10", () => {
    const setup: ScriptStep[] = [
      ev.transcript("a", BETA),
      ev.pass(),
      "drain",
      ev.transcript("a", BETA, { underLaunch: true }),
      ev.pass(),
      ...repeat(until(passAt("settleRelease"))),
    ];
    const start = worldOf(LAUNCHED, { rowRoles: { b: ALPHA } });
    const unanswered = runScript(
      start,
      [...setup, ev.roleSet(ALPHA), ans.claimLost("move", true), ans.released()],
      NEW_RULES
    );
    expect(unanswered.violations.map(describeViolation)).toEqual([]);
    expect(unanswered.world.holders[ALPHA]).toBe("a");
    expect(unanswered.world.model.obligations.pending).toEqual([]);
    const knownScript: ScriptStep[] = [
      ...setup,
      ev.roleSet(ALPHA),
      ev.deadline("move"),
      lateClaim({ kind: "claimed" }, true),
      ans.released(),
    ];
    const known = runScript(start, knownScript, NEW_RULES);
    expect(known.violations.map(describeViolation)).toEqual([]);
    expect(known.world.model.obligations.pending).toEqual(["alpha@a#1"]);
    const dropped = runScript(start, knownScript, { ...NEW_RULES, lateClaimRecorded: false });
    expect(dropped.violations.map((violation) => violation.invariant)).toContain("I10");
    const finalStep = dropped.violations.filter(
      (violation) => violation.trace.at(-1)?.startsWith("releaseAnswer") === true
    );
    expect(finalStep.map((violation) => violation.invariant)).toContain("I10");
  });

  test.each([false, true])(
    "a double project-refusal resend carries a previously refused subject only after a genuine later grant: grant %p",
    (grant) => {
      const start = unheldAlpha(FORMS).start;
      const script: ScriptStep[] = [
        ...unheldAlpha(FORMS).script,
        ev.subscribe(V),
        "drain",
        ev.reconnect(),
        ans.refused(BASE),
        ...(grant ? [ev.roleSet(ALPHA), ans.claim("move")] : []),
        ans.refused(V),
      ];
      const result = runScript(start, script, NEW_RULES);
      expect(result.violations.map(describeViolation)).toEqual([]);
      expect(result.world.env.registration?.registration.carried.includes(BASE)).toBe(grant);
      expect(result.world.env.registration?.registration.carried).not.toContain(V);
    }
  );

  test("the first local pass after a silent-move acceptance removes another owner's role-configured subject from the local row", () => {
    const result = runScript(
      worldOf(EXCLUDING),
      [ev.moveTo("b"), ev.subscribe(V), "drain", ev.moveTo("a"), "heartbeat", "rest"],
      NEW_RULES
    );
    expect(result.violations.map(describeViolation)).toEqual([]);
    expect(result.world.model.followed).not.toContain(V);
    expect(rowSubjects(result.world, "a")).not.toContain(V);
    expect(result.world.code.b?.independent).toContain(V);
  });

  test("a partitioned search merges to the whole search's exact distinct state count", () => {
    const abandoned = recordRuleSearches(NEW_RULES).find(
      (entry) => entry.root.name === "the abandoned holder"
    );
    if (abandoned === undefined) throw new Error("the abandoned holder search is missing");
    const whole = explore({
      rules: NEW_RULES,
      roots: [abandoned.root],
      scope: abandoned.scope,
      depth: 4,
      collectKeys: true,
    });
    const parts = Array.from({ length: 4 }, (_, index) =>
      explore({
        rules: NEW_RULES,
        roots: [abandoned.root],
        scope: abandoned.scope,
        depth: 4,
        partition: { index, count: 4 },
        collectKeys: true,
      })
    );
    expect(whole.violations).toEqual([]);
    expect(parts.flatMap((part) => part.violations)).toEqual([]);
    expect(mergedStateCount(parts)).toBe(whole.states);

    const branchSearch: Search = {
      rules: NEW_RULES,
      roots: [{ name: "second-prefix branches", world: worldOf(EXCLUDING), trace: [] }],
      scope: scopeOf(
        { transcript: 2 },
        { sessions: ["a", "b", "c"], roles: [ALPHA, BETA] }
      ),
      depth: 2,
      partition: { index: 0, count: 6 },
      collectKeys: true,
    };
    const branch = explore(branchSearch);
    const ancestors = explore({ ...branchSearch, depth: 1 });
    const subparts = Array.from({ length: 4 }, (_, index) =>
      explore({
        ...branchSearch,
        partition: { index: 0, count: 6, second: { index, count: 4 } },
      })
    );
    expect(branch.violations).toEqual([]);
    expect(ancestors.violations).toEqual([]);
    expect(subparts.flatMap((part) => part.violations)).toEqual([]);
    expect(branch.states).toBe(7);
    expect(ancestors.states).toBe(2);
    expect(subparts.map((part) => part.states)).toEqual([4, 3, 3, 3]);
    expect(subparts.map((part) => part.transitions)).toEqual([3, 2, 2, 2]);
    expect(new Set(subparts.flatMap((part) => Array.from(part.keys ?? [])))).toEqual(
      new Set(branch.keys)
    );
    for (const part of subparts) {
      const keys = new Set(part.keys);
      for (const key of ancestors.keys ?? []) expect(keys.has(key)).toBe(true);
    }
  });


  test("the opening pass of a blank visit the process records nothing of registers with no recovery read, as the code's pass does", () => {
    const pass = (blank: boolean, recorded: boolean) => {
      const owner = new RoleAuthorityOwner(worldOf(EXCLUDING).model.config, "", () => ({
        children: [],
        registering: undefined,
        registered: [],
        releasing: [],
        followed: [],
        rights: {},
        recorded: recorded ? ["a"] : [],
      }));
      owner.apply({ kind: "switch", to: "a" });
      owner.apply({ kind: "transcript", session: "a", role: undefined, blank });
      return owner.apply({ kind: "pass", heartbeat: false }).map((effect) => effect.kind);
    };
    expect({
      blank: pass(true, false),
      written: pass(false, false),
      recorded: pass(true, true),
    }).toEqual({ blank: ["register"], written: ["readInterest"], recorded: ["readInterest"] });
  });

  test("a child's subject carried by a possibly landed capture is owed cleanup once the child ends while the hold is open (Plan v230 point 4, Plan v242 ruling 2)", () => {
    const owed = runScript(worldOf(EXCLUDING), childReleaseOwed, NEW_RULES);
    expect(owed.violations.map(describeViolation)).toEqual([]);
    expect(owed.world.env.childReleases).toEqual([`${T}@a`]);
    const drop: Move = {
      kind: "env",
      event: { kind: "childRelease", key: `${T}@a`, ok: false, dropped: true },
    };
    const dropped = runScript(
      worldOf(EXCLUDING),
      [...childReleaseOwed, drop, "drain", "heartbeat", "rest"],
      NEW_RULES
    );
    expect(dropped.violations.map(describeViolation)).toEqual([]);
    expect(openConfirmed(BETA, "a")(dropped.world)).toBeUndefined();
    expect(notInRowOf("a", T)(dropped.world)).toBeUndefined();
  });

  test("a project 403's retry carries a subject followed since the first send (Plan v230 point 5)", () => {
    const carried = (rules: Rules): Subjects =>
      runScript(worldOf(EXCLUDING), refusedAfterChild, rules).world.env.registration?.registration
        .carried ?? [];
    expect(carried(NEW_RULES)).toEqual([BASE]);
    expect(carried(TODAY_RULES)).toEqual([]);
  });
});

const SEARCH_DEPTH = 4;
const WALK_LENGTH = 40;
const WALK_SEEDS = Array.from({ length: 1000 }, (_, index) => index + 1);

const heldOpen = (): ScriptStep[] => [ev.transcript("a", BETA), ev.roleSet(BETA), "drain"];

const contradictedHold = (): ScriptStep[] => [
  ...heldOpen(),
  ev.listener(BETA, "x"),
  ev.pass(true),
  ans.interestKnown(),
  ans.holderKnown(),
  ans.registered(),
  ans.claimLost(),
  "drain",
];

const releaseAnswered =
  (key: string) =>
  (world: World): Move | undefined => {
    const instance = world.env.releasing.find((candidate) => candidate.startsWith(`${key}#`));
    return instance === undefined
      ? undefined
      : model({ kind: "releaseAnswer", key: instance, ok: true });
  };

const FAULT_ROOTS: Record<
  string,
  { readonly start: World; readonly script: readonly ScriptStep[] }
> = {
  withheld: withheldBeta(EXCLUDING),
  withheldFollowsV: {
    start: withheldBeta(EXCLUDING).start,
    script: [...withheldBeta(EXCLUDING).script, ev.subscribe(V), "drain"],
  },
  unheld: unheldAlpha(EXCLUDING),
  unheldOnBase: unheldAlpha(FORMS),
  legacyBaseRow: { start: legacyBaseRow, script: [] },
  alphaContradicted: {
    start: unheldAlpha(EXCLUDING).start,
    script: [
      ev.transcript("a", ALPHA),
      ev.pass(),
      ans.interestUnknown(),
      "drain",
      ev.listener(ALPHA, "x"),
      ev.pass(),
      ans.interestUnknown(),
      ans.holderKnown(),
      ans.registered(),
      ans.claimLost(),
      ans.interestUnknown(),
    ],
  },
  heldOpen: { start: worldOf(EXCLUDING), script: heldOpen() },
  adoptEmpty: {
    start: worldOf(EXCLUDING),
    script: [
      ev.switchTo("b"),
      ev.transcript("b", BETA),
      ev.roleSet(BETA),
      ev.deadline("move"),
      lateClaim({ kind: "claimed" }, true),
    ],
  },
  lifted: { start: worldOf(EXCLUDING), script: [...contradictedHold(), ev.listener(BETA, "a")] },
  continuing: {
    start: worldOf(EXCLUDING),
    script: [
      ...contradictedHold(),
      ev.listener(BETA, "b"),
      ev.transcript("b", BETA),
      ev.switchTo("b"),
    ],
  },
  abandonedPending: {
    start: worldOf(EXCLUDING),
    script: [
      ...heldOpen(),
      ev.roleSet(BETA),
      ev.deadline("move"),
      ev.transcript("a", null),
      ev.pass(),
      ans.interestKnown(),
      ans.registered(),
      releaseFailed(`${BETA}@a`),
    ],
  },
  adopt: {
    start: worldOf(EXCLUDING),
    script: [
      ev.switchTo("b"),
      ev.transcript("b", BETA),
      ev.roleSet(BETA),
      ev.deadline("move"),
      ev.listener(BETA, "b"),
      ev.switchTo("a"),
      ev.transcript("a", BETA),
      ev.roleSet(BETA),
      ans.claim("move"),
      lateClaim({ kind: "claimed" }, false),
    ],
  },
  exclusion: {
    start: unheldAlpha(COVERED_WITHHELD).start,
    script: [
      ...unheldAlpha(COVERED_WITHHELD).script,
      ev.subscribe(V),
      "drain",
      ev.roleSet(BETA),
      ev.moveTo("b"),
      ans.claim("move"),
      ev.moveTo("a"),
      ev.reconnect(),
      ev.transcript("a", null),
      ans.refused(V),
    ],
  },
  contributionAway: {
    start: worldOf(EXCLUDING, { holders: { [ALPHA]: "a" } }),
    script: [
      ev.transcript("a", ALPHA),
      ev.reconnect(),
      ev.pass(),
      ans.interestKnown(),
      ans.holderKnown(),
      ev.moveTo("b"),
      ans.registered(),
    ],
  },
  returnUnfollowed: {
    start: withheldBeta(COVERING).start,
    script: [
      ...withheldBeta(COVERING).script,
      ev.transcript("b", BETA),
      ev.switchTo("b"),
      ev.transcript("b", ALPHA),
      ev.switchTo("a"),
    ],
  },
  transferAway: {
    start: withheldBeta(EXCLUDING).start,
    script: [
      ...withheldBeta(EXCLUDING).script,
      ev.transcript("b", BETA),
      ev.switchTo("b"),
      ev.roleSet(BETA),
      ev.switchTo("a"),
    ],
  },
  undecidedRowRead: {
    start: unheldAlpha(EXCLUDING).start,
    script: [
      ...unheldAlpha(EXCLUDING).script,
      ev.switchTo("b"),
      ev.pass(),
      ...Array.from({ length: 12 }, () => (world: World): Move | undefined => {
        const state = world.model;
        if (state.pass === undefined || state.pass.step.at === "rowRead") return undefined;
        if (world.env.registration?.registration.by === "pass") return ans.notSent()(world);
        return healthyMove(world);
      }),
    ],
  },
  maskedArrival: {
    start: unheldAlpha(EXCLUDING).start,
    script: [
      ...unheldAlpha(EXCLUDING).script,
      ev.removal(T),
      "drain",
      ev.switchTo("b"),
      "drain",
      ev.roleSet(ALPHA),
      ans.claim("move"),
      "drain",
    ],
  },
  withheldExclusion: {
    start: withheldBeta(EXCLUDING).start,
    script: [
      ...withheldBeta(EXCLUDING).script,
      ev.subscribe(V),
      "drain",
      ev.unsubscribe(V),
      "drain",
      ev.subscribe(T),
      ans.refused(T),
    ],
  },
  claimInFlight: {
    start: C_START,
    script: [...C_SCRIPT, ev.transcript("b", ALPHA), ev.pass(), ...repeat(until(passAt("claim")))],
  },
  settleCleanupOnB: {
    start: withheldExcluding.start,
    script: [
      ...withheldExcluding.script,
      ev.switchTo("b"),
      ev.pass(),
      ...repeat(until(passAt("settleCleanup"))),
    ],
  },
  reassertReading: {
    start: worldOf(EXCLUDING),
    script: [...heldBetaOpen, ev.pass(true), ...repeat(until(passAt("reassertRead")))],
  },
  noRoleRowRead: {
    start: unheldAlpha(EXCLUDING).start,
    script: [
      ...unheldAlpha(EXCLUDING).script,
      ev.transcript("a", null),
      ev.pass(),
      ...repeat(until(passAt("rowRead"))),
    ],
  },
  withheldUnsubscribedV: {
    start: withheldBeta(EXCLUDING).start,
    script: [
      ...withheldBeta(EXCLUDING).script,
      ev.subscribe(V),
      "drain",
      ev.unsubscribe(V),
      "drain",
    ],
  },
  withheldUnregisteredV: {
    start: withheldBeta(EXCLUDING).start,
    script: [
      ...withheldBeta(EXCLUDING).script,
      ev.subscribe(V),
      ans.notSent(),
      ev.unsubscribe(V),
    ],
  },
  carriedIntoB: {
    start: worldOf(configOf({ [ALPHA]: [T], [BETA]: [V] }, ["a", "b"], { b: "a" })),
    script: [...heldOpen(), ev.switchTo("b"), ev.listener(BETA, "x")],
  },
  cleanupInFlight: {
    start: withheldBeta(EXCLUDING).start,
    script: [
      ...withheldBeta(EXCLUDING).script,
      ev.transcript("a", null),
      ev.pass(),
      ans.interestKnown(),
    ],
  },
  unwantedAlphaHeld: {
    start: worldOf(EXCLUDING),
    script: [ev.transcript("a", ALPHA), ev.roleSet(ALPHA), "drain", ev.transcript("a", BETA)],
  },
  recordedV: {
    start: worldOf(EXCLUDING),
    script: [ev.subscribe(V), "drain"],
  },
  passAtLane: {
    start: worldOf(EXCLUDING),
    script: [
      ev.transcript("a", ALPHA),
      ev.roleSet(ALPHA),
      "drain",
      ev.reconnect(),
      ev.pass(),
      ...drainWithout(isEvent("registrationAnswer")),
    ],
  },
  alphaRegistering: { start: worldOf(EXCLUDING), script: alphaRegistering },
  betaClaimedWhileRegistering: { start: worldOf(EXCLUDING), script: betaClaimedWhileRegistering },
  recoveryCleanupSent: {
    start: withheldExcluding.start,
    script: [...withheldExcluding.script, ev.pass(), ...repeat(until(passAt("recoveryCleanup")))],
  },
  moveClaimInFlight: { start: worldOf(EXCLUDING), script: moveClaimInFlight },
  staleAfterRestart: { start: worldOf(EXCLUDING), script: staleAfterRestart },
  orphanAtRestart: { start: worldOf(EXCLUDING), script: orphanAtRestart },
  refusedWhileOpen: { start: worldOf(EXCLUDING), script: refusedWhileOpen },
  refusedBeforeClaim: { start: unheldAlpha(EXCLUDING).start, script: refusedBeforeClaim },
  failedHeldToolRemoval: { start: worldOf(EXCLUDING), script: failedHeldToolRemoval },
  resubscribedAfterFailedRemoval: {
    start: worldOf(COVERING),
    script: resubscribedAfterFailedRemoval,
  },
  subscribedV: { start: worldOf(COVERING), script: subscribedV },
  openedDuringRegistration: {
    start: worldOf(COVERED_WITHHELD),
    script: openedDuringRegistration,
  },
  staleOpening: { start: unheldAlpha(EXCLUDING).start, script: staleOpening },
  unsubscribedAtRestart: { start: worldOf(COVERING), script: unsubscribedAtRestart },
  unmappedRemoval: { start: legacyShortKey, script: unmappedRemoval },
  unknownRow: { start: unknownRow, script: [] },
  launchOther: { start: worldOf(LAUNCHED, { host: "b" }), script: [] },
  launchSession: { start: worldOf(LAUNCHED), script: [] },
  launchRecordBeta: { start: worldOf(LAUNCHED), script: [ev.transcript("a", BETA)] },
  foreignBetaOverHeldAlpha: {
    start: worldOf(WRITERS),
    script: [
      ev.transcript("a", ALPHA),
      ev.roleSet(ALPHA),
      "drain",
      ev.transcript("a", BETA, { writer: "other" }),
    ],
  },
  forkedFromHolder: {
    start: worldOf(FORKED, { host: "c", holders: { [ALPHA]: "a" } }),
    script: [ev.transcript("c", ALPHA)],
  },
  inboundOff: { start: worldOf(INBOUND_OFF), script: [ev.transcript("a", ALPHA)] },
  abandonedHolder: abandonedHolder(),
  silentMove: { start: worldOf(EXCLUDING), script: [] },
  acceptedSubscribeAfterMove: {
    start: worldOf(EXCLUDING),
    script: [ev.moveTo("b"), ev.subscribe(V), "drain", ev.moveTo("a")],
  },
  hostRightBeforeMove: {
    start: worldOf(EXCLUDING),
    script: [ev.switchTo("b"), ev.subscribe(BASE), "drain", ev.switchTo("a"), "drain"],
  },
  failedSubscribeAfterMove: {
    start: worldOf(EXCLUDING),
    script: [
      ev.moveTo("b"),
      ev.subscribe(BASE),
      (world: World) =>
        world.env.registration === undefined
          ? undefined
          : model({
              kind: "registrationAnswer",
              registration: world.env.registration.registration,
              answer: { kind: "notSent" },
            }),
      ev.moveTo("a"),
    ],
  },
  movedWithCloseQueued: {
    start: worldOf(EXCLUDING),
    script: [
      ev.transcript("a", ALPHA),
      ev.roleSet(ALPHA),
      "drain",
      ev.roleSet(BETA),
      model({ kind: "claimAnswer", actor: "move", answer: { kind: "claimed" } }),
    ],
  },
  moveAfterSameRelease: {
    start: withheldBeta(COVERING).start,
    script: [
      ...withheldBeta(COVERING).script,
      ev.transcript("a", ALPHA),
      ev.pass(),
      ans.interestKnown(),
      ans.holderKnown(),
      ans.registered(),
      ev.roleSet(BETA),
      releaseAnswered(`${BETA}@a`),
    ],
  },
  moveAfterOtherRelease: {
    start: withheldBeta(COVERING).start,
    script: [
      ...withheldBeta(COVERING).script,
      ev.switchTo("b"),
      ev.pass(),
      ans.interestKnown(),
      ev.transcript("b", ALPHA),
      ans.registered(),
      ev.roleSet(BETA),
      releaseAnswered(`${BETA}@a`),
    ],
  },
  automaticAfterRelease: {
    start: withheldBeta(EXCLUDING).start,
    script: [
      ...withheldBeta(EXCLUDING).script,
      ev.transcript("a", null),
      ev.pass(),
      ans.interestUnknown(),
      ans.unregistered(),
      ans.registered(),
      ev.transcript("a", BETA),
      releaseAnswered(`${BETA}@a`),
    ],
  },
};

interface PlantedFault {
  readonly name: keyof Rules;
  readonly violates: string;
  readonly rules: Rules;
  readonly partner?: keyof Rules;
  readonly clause?: RegExp;
  readonly label?: string;
  readonly root?: string;
  readonly budget?: Record<string, number>;
  readonly depth?: number;
  readonly scope?: Partial<Scope>;
}

const fault = (
  guard: keyof Rules,
  violates: string,
  search: Omit<PlantedFault, "name" | "violates" | "rules"> = {}
): PlantedFault => ({
  name: guard,
  violates,
  rules: {
    ...NEW_RULES,
    [guard]: false,
    ...(search.partner === undefined ? {} : { [search.partner]: false }),
  },
  ...search,
});

const EXCLUSION_SCOPE: Partial<Scope> = {
  sessions: ["a", "b"],
  roles: [ALPHA, BETA, null],
  claimRoles: [BETA],
  topics: [V, BASE_WILD],
  subjects: [T, V],
};

const PLANTED_FAULTS: readonly PlantedFault[] = [
  fault("openSettledHold", "I2", {
    root: "withheld",
    budget: { transcript: 2, pass: 1, unknown: 1 },
    depth: 10,
    scope: { sessions: ["a"], roles: [ALPHA, BETA] },
  }),
  fault("carryAdmittedOnly", "I4", {
    root: "withheldFollowsV",
    budget: { transcript: 1, switch: 1 },
    depth: 3,
    scope: { roles: [BETA] },
  }),
  fault("carryExcludesArrivingMask", "I4", {
    root: "maskedArrival",
    budget: { switch: 1 },
    depth: 2,
    scope: { sessions: ["a", "b"] },
  }),
  fault("heartbeatReadDecides", "I6"),
  fault("unsubscribeKeepsHeld", "I1", {
    root: "withheldFollowsV",
    budget: { unsubscribe: 1 },
    depth: 2,
  }),
  fault("treeChangeChecksOpening", "I7", {
    root: "unheldOnBase",
    budget: { transcript: 1 },
    depth: 2,
    scope: { sessions: ["a"] },
  }),
  fault("unconfirmedHoldWaitsForWitness", "I7", {
    root: "adoptEmpty",
    budget: { pass: 1, unknown: 1 },
    depth: 8,
  }),
  fault("everyFailedCleanupRetried", "I13", {
    root: "failedHeldToolRemoval",
    budget: { fail: 1 },
    depth: 4,
    scope: { sessions: ["a"] },
  }),
  fault("removalRequestsExact", "I14", {
    root: "unheldOnBase",
    budget: { subscribe: 1, unsubscribe: 1 },
    depth: 4,
    scope: { sessions: ["a"] },
  }),
  fault("cleanupProtectsHold", "I1"),
  fault("cleanupProtectsProjection", "I1"),
  fault("cleanupProtectsIndependent", "I8"),
  fault("listenerRemovalSparesChildren", "I8"),
  fault("childExemptionAtAnswer", "I3", {
    root: "cleanupInFlight",
    budget: { child: 2, fail: 1 },
    depth: 3,
  }),
  fault("otherHolderWithdraws", "I6"),
  fault("contradictionKeepsHold", "I10", {
    root: "heldOpen",
    budget: { listener: 1, heartbeat: 1 },
    depth: 8,
  }),
  fault("contradictionBlocksRestore", "I6", {
    root: "alphaContradicted",
    budget: { pass: 1, unknown: 1 },
    depth: 4,
  }),
  fault("rejectStaleObservations", "I11"),
  fault("decidedRowReadChecksCurrent", "I5", {
    root: "noRoleRowRead",
    budget: { subscribe: 1, transcript: 1 },
    depth: 4,
    scope: { sessions: ["a"] },
  }),
  fault("taskActsOnlyWhileLive", "I11"),
  fault("replacementWaitsForCleanup", "I3"),
  fault("failedCleanupStaysOwed", "I3", {
    root: "withheld",
    budget: { pass: 1, unknown: 1, fail: 1 },
    depth: 6,
  }),
  fault("maskBlocksAdmission", "I17"),
  fault("exclusionCoversAdmission", "I9", {
    clause: /admitted excluded/,
    root: "withheldExclusion",
    budget: { transcript: 1, pass: 1, subscribe: 1, refused: 1, fail: 1 },
    depth: 9,
    scope: EXCLUSION_SCOPE,
  }),
  fault("refusalMasksOpening", "I9", {
    partner: "exclusionCoversAdmission",
    clause: /admitted excluded/,
    root: "withheldExclusion",
    budget: { transcript: 1, pass: 1, unknown: 1 },
    depth: 8,
    scope: { sessions: ["a"] },
  }),
  fault("recoveryAppliesExclusion", "I9", {
    clause: /outlived its registration decision/,
    root: "withheldExclusion",
    budget: { transcript: 1, pass: 1, unknown: 1 },
    depth: 8,
    scope: { sessions: ["a"] },
  }),
  fault("exclusionRetiresOnlyOnDecision", "I9", {
    root: "exclusion",
    budget: { pass: 1, notSent: 1 },
    depth: 8,
  }),
  fault("roleEndRetiresEvidence", "I5"),
  fault("decisionRetiresOtherRoles", "I5"),
  fault("grantClearsOwnMask", "I17"),
  fault("duplicateHoldDropped", "I10"),
  fault("pendingSupersedesAbandoned", "I10", { root: "abandonedPending", budget: {}, depth: 6 }),
  fault("adoptionFillsOnlyEmptySlot", "I10", {
    root: "adopt",
    budget: { switch: 1, pass: 1 },
    depth: 8,
  }),
  fault("lateClaimRecorded", "I10"),
  fault("canonicalRoles", "I5"),
  fault("contradictionClosesHeldSubjects", "I12", {
    root: "withheldFollowsV",
    budget: { unsubscribe: 1, listener: 1 },
    depth: 3,
  }),
  fault("openingRecoveryCleans", "I3", { root: "withheld", budget: {}, depth: 2 }),
  fault("noOpeningRecoveryCleans", "I15", {
    root: "unheld",
    budget: { transcript: 1 },
    depth: 2,
    scope: { sessions: ["a"] },
  }),
  fault("endClosesWithdrawnHold", "I13"),
  fault("endClearsHoldFirst", "I12"),
  fault("contradictionWithdrawsFirst", "I12"),
  fault("parentRemovalIgnoresChildren", "I12"),
  fault("captureAdmittedOnly", "I18"),
  fault("staleCaptureRefusesSend", "I18", {
    root: "withheldUnregisteredV",
    budget: { reconnect: 1 },
    depth: 1,
    scope: { sessions: ["a"] },
  }),
  fault("proofFromContribution", "I16", {
    root: "contributionAway",
    budget: { reconnect: 1, moveTo: 1 },
    depth: 5,
  }),
  fault("exclusionRetiresOnlyApplied", "I9", {
    clause: /retired before an applicable registration decision/,
    root: "withheldExclusion",
    budget: { transcript: 1, pass: 1, subscribe: 1, refused: 1, fail: 1 },
    depth: 7,
    scope: EXCLUSION_SCOPE,
  }),
  fault("continuationNeedsAuthority", "I7", {
    partner: "selfConflictAnswersClaim",
    root: "continuing",
    budget: { pass: 1 },
    depth: 8,
  }),
  fault("transferClosesPrevious", "I12", { root: "transferAway", budget: { pass: 1 }, depth: 8 }),
  fault("arrivalFollowsAdmitted", "I13", {
    root: "returnUnfollowed",
    budget: { pass: 1, unknown: 1 },
    depth: 6,
  }),
  fault("moveLandsBeforeClosing", "I1"),
  fault("refusalOwesRowCheck", "I13"),
  fault("captureSparesHeldSubjects", "I1"),
  fault("reassertReadChecksCurrent", "I11", {
    root: "reassertReading",
    budget: { transcript: 1, removal: 1, subscribe: 1, roleSet: 1 },
    depth: 3,
    scope: { sessions: ["a"] },
  }),
  fault("rowReadChecksCurrent", "I11", {
    root: "undecidedRowRead",
    budget: { subscribe: 1, transcript: 1 },
    depth: 4,
  }),
  fault("claimDropsReplacedDecision", "I11", {
    root: "claimInFlight",
    budget: { transcript: 1 },
    depth: 3,
    scope: { sessions: ["a", "b"] },
  }),
  fault("failedRecoveryCleanupOutlivesTask", "I3", {
    root: "cleanupInFlight",
    budget: { moveTo: 1, deadline: 1, fail: 1 },
    depth: 3,
    scope: { sessions: ["a", "b"] },
  }),
  fault("settlementCleanupOwedFromSend", "phase", {
    partner: "claimWaitsForRegistration",
    root: "settleCleanupOnB",
    budget: { roleSet: 1, deadline: 1, fail: 1 },
    depth: 4,
    scope: { sessions: ["a", "b"] },
  }),
  fault("failedSettlementCleanupOutlivesTask", "I15", {
    root: "settleCleanupOnB",
    budget: { moveTo: 1, deadline: 1, fail: 1 },
    depth: 3,
    scope: { sessions: ["a", "b"] },
  }),
  fault("toolRemovalRechecksAtSend", "I8"),
  fault("settlementExpandsShortForms", "I13", {
    root: "legacyBaseRow",
    budget: { pass: 1 },
    depth: 2,
    scope: { sessions: ["a"] },
  }),
  fault("restartKeepsEvidence", "I5"),
  fault("restartReadsHeldRoles", "D6", {
    root: "unwantedAlphaHeld",
    budget: { restart: 1 },
    depth: 2,
  }),
  fault("handBackSparesRenewedProcess", "I10", {
    root: "unwantedAlphaHeld",
    budget: { restart: 1, twin: 1, pass: 1 },
    depth: 6,
  }),
  fault("unconfirmedOpeningKeepsOtherProof", "I5"),
  fault("selfConflictAnswersClaim", "D5"),
  fault("refusalKeepsRecordedRights", "I8", {
    root: "recordedV",
    budget: { subscribe: 1, refused: 1 },
    depth: 3,
  }),
  fault("deadlineFreesQueue", "I19", { root: "passAtLane", budget: { deadline: 1 }, depth: 2 }),
  fault("claimWaitsForRegistration", "phase", {
    root: "alphaRegistering",
    budget: { transcript: 1, roleSet: 1 },
    depth: 8,
  }),
  fault("landedCaptureOwesRemoval", "phase", {
    root: "alphaRegistering",
    budget: { deadline: 1, transcript: 1, roleSet: 1 },
    depth: 6,
  }),
  fault("landedCaptureOwesRemoval", "phase", {
    label: "abandonment after the claim landed",
    root: "betaClaimedWhileRegistering",
    budget: { deadline: 1 },
    depth: 4,
    clause: /possibly landed capture/,
  }),
  fault("abandonmentKeepsDebt", "phase", {
    partner: "claimWaitsForStaleRow",
    root: "recoveryCleanupSent",
    budget: { deadline: 1 },
    depth: 4,
    scope: { sessions: ["a"] },
    clause: /outside its target in flight/,
  }),
  fault("stopRecordsClaims", "I10", {
    root: "moveClaimInFlight",
    budget: { shutdown: 1 },
    depth: 3,
  }),
  fault("unsentRegistrationEndsWait", "I19"),
  fault("subscribeCreditsHost", "I1", {
    root: "silentMove",
    budget: { moveTo: 1, subscribe: 1 },
    depth: 2,
    scope: { sessions: ["a", "b"] },
  }),
  fault("passUndoesOtherPending", "I13", {
    root: "failedSubscribeAfterMove",
    budget: { pass: 1 },
    depth: 6,
    scope: { sessions: ["a", "b"] },
  }),
  fault("passDropsAcceptedWindowFollows", "I7", {
    root: "acceptedSubscribeAfterMove",
    budget: { pass: 1 },
    depth: 3,
    scope: { sessions: ["a", "b"] },
  }),
  fault("silentMoveLeavesFollows", "I7", {
    root: "hostRightBeforeMove",
    budget: { moveTo: 1 },
    depth: 1,
    scope: { sessions: ["a", "b"] },
  }),
  fault("captureKeepsRowSubjects", "I13", {
    clause: /let s\.V wait/,
    root: "withheldUnsubscribedV",
    budget: { reconnect: 1 },
    depth: 2,
  }),
  fault("contradictionClosesCarriedSubjects", "I7", {
    root: "carriedIntoB",
    budget: { pass: 1, reconnect: 1 },
    depth: 4,
    scope: { sessions: ["a", "b"] },
  }),
  fault("lostRightOwesCleanup", "I13", {
    root: "refusedWhileOpen",
    budget: { regLost: 1 },
    depth: 1,
    scope: { sessions: ["a"] },
  }),
  fault("subscribeAnswersSaved", "I20", {
    root: "resubscribedAfterFailedRemoval",
    budget: { unsaved: 1, restart: 1 },
    depth: 2,
    scope: { sessions: ["a"] },
  }),
  fault("unsubscribeAnswersSaved", "I20", {
    root: "subscribedV",
    budget: { unsubscribe: 1, unsaved: 1, restart: 1 },
    depth: 2,
    scope: { sessions: ["a"] },
  }),
  fault("refusalRetryCarriesCurrent", "I13", {
    root: "openedDuringRegistration",
    budget: { refused: 1 },
    depth: 1,
    scope: { sessions: ["a"] },
  }),
  fault("claimWaitsForStaleRow", "phase", {
    root: "staleAfterRestart",
    budget: { pass: 1, roleSet: 1 },
    depth: 4,
    scope: { sessions: ["a"] },
  }),
  fault("claimWaitsForRefusedRow", "phase", {
    root: "refusedBeforeClaim",
    budget: { heartbeat: 1 },
    depth: 1,
    scope: { sessions: ["a"] },
  }),
  fault("recoveryReadsAfterFence", "phase", {
    root: "orphanAtRestart",
    budget: { pass: 1, roleSet: 1 },
    depth: 6,
    scope: { sessions: ["a"] },
  }),
  fault("openingCleansStaleRow", "phase", {
    root: "staleOpening",
    budget: { pass: 1, roleSet: 1 },
    depth: 3,
    scope: { sessions: ["a"] },
  }),
  fault("recoveryReleasesUnfollowed", "I13", {
    root: "unsubscribedAtRestart",
    budget: { pass: 1 },
    depth: 2,
    scope: { sessions: ["a"] },
  }),
  fault("unmappedRemovalKeepsUnfollowed", "I13", {
    root: "unmappedRemoval",
    budget: { pass: 1 },
    depth: 3,
    scope: { sessions: ["a"] },
  }),
  fault("recoveryAdoptsUnknownRow", "I13", {
    root: "unknownRow",
    budget: { pass: 1 },
    depth: 2,
    scope: { sessions: ["a"] },
  }),
  fault("launchRefusesOthers", "I21", {
    root: "launchOther",
    budget: { roleSet: 1 },
    depth: 2,
    scope: { sessions: ["b"], claimRoles: [ALPHA] },
  }),
  fault("launchClaimsHard", "I22", {
    root: "launchSession",
    budget: { pass: 1 },
    depth: 8,
    scope: { sessions: ["a"] },
  }),
  fault("launchOverridesRecord", "I23", {
    root: "launchRecordBeta",
    budget: { pass: 1 },
    depth: 8,
    scope: { sessions: ["a"] },
  }),
  fault("foreignRecordWaitsForNoHold", "I23", {
    root: "foreignBetaOverHeldAlpha",
    budget: { pass: 1 },
    depth: 8,
    scope: { sessions: ["a"] },
  }),
  fault("supersedesLineageHolder", "I24", {
    root: "forkedFromHolder",
    budget: { pass: 1 },
    depth: 10,
    scope: { sessions: ["c"] },
  }),
  fault("inboundOffClaimsNothing", "I25", {
    root: "inboundOff",
    budget: { pass: 1 },
    depth: 8,
    scope: { sessions: ["a"] },
  }),
  fault("roleSetRequiresInbound", "I25", {
    root: "inboundOff",
    budget: { roleSet: 1 },
    depth: 1,
    scope: { sessions: ["a"] },
  }),
  fault("changedLastSeenRefuses", "I26", {
    root: "abandonedHolder",
    budget: { pass: 1 },
    depth: 10,
    scope: { sessions: ["b"], roles: [ALPHA] },
  }),
  fault("rereadRecordsWhileActing", "I27", {
    root: "abandonedHolder",
    budget: { pass: 1, switch: 1 },
    depth: 10,
    scope: { sessions: ["a", "b"], roles: [ALPHA] },
  }),
  fault("staleCleanupSparesRemoving", "phase", {
    root: "movedWithCloseQueued",
    budget: { pass: 1 },
    depth: 5,
    scope: { sessions: ["a"] },
  }),
  fault("settlementSparesRemoving", "phase", {
    root: "movedWithCloseQueued",
    budget: { pass: 1 },
    depth: 7,
    scope: { sessions: ["a"] },
  }),
  fault("settlementWaitsForMoves", "I10", {
    partner: "claimKeepsDisplacedHold",
    root: "moveAfterSameRelease",
    budget: {},
    depth: 4,
    scope: { sessions: ["a"] },
  }),
  fault("claimRefusalKeepsUnrelatedHold", "I10", {
    partner: "settlementWaitsForMoves",
    root: "moveAfterOtherRelease",
    budget: {},
    depth: 4,
    scope: { sessions: ["a", "b"] },
  }),
  fault("automaticOpeningPreparesCleanup", "phase", {
    root: "automaticAfterRelease",
    budget: {},
    depth: 3,
    scope: { sessions: ["a"] },
  }),
];

const FAULT_BUDGET: Record<string, number> = {
  ...BUDGET_ALL,
  transcript: 1,
  pass: 1,
  heartbeat: 1,
};

describe("role authority: planted faults", () => {
  test("every guard has a planted fault", () => {
    const covered = new Set(
      PLANTED_FAULTS.flatMap((planted) =>
        planted.partner === undefined ? [planted.name] : [planted.name, planted.partner]
      )
    );
    expect(Object.keys(NEW_RULES).filter((guard) => !covered.has(guard as keyof Rules))).toEqual(
      []
    );
  });

  for (const planted of PLANTED_FAULTS) {
    const name = `${planted.name}${planted.partner === undefined ? "" : ` with ${planted.partner}`}${planted.label === undefined ? "" : ` at ${planted.label}`}`;
    test(`${name} breaks ${planted.violates}`, () => {
      const tailored = planted.root === undefined ? undefined : FAULT_ROOTS[planted.root];
      const roots =
        tailored === undefined
          ? scenarioRoots(planted.rules)
          : [rootFrom(planted.root ?? "", tailored.start, tailored.script, planted.rules)];
      const result = explore({
        rules: planted.rules,
        roots,
        scope: scopeOf(planted.budget ?? FAULT_BUDGET, {
          ...FULL_UNIVERSE_SCOPE,
          ...planted.scope,
        }),
        depth: planted.depth ?? 3,
        target: planted.violates,
        ...(planted.clause === undefined ? {} : { clause: planted.clause }),
        maxStates: 200_000,
      });
      note(
        `fault ${name}: ${result.violations.length > 0 ? "caught" : "NOT caught"} (${planted.violates}), depth ${result.depth}, states ${result.states}, ${result.ms} ms${result.violations.length > 0 ? `\n${describeViolation(result.violations[0] as Violation)}` : ""}`
      );
      expect(result.violations.length).toBe(1);
    });
  }
});

const SMALL_DEPTH = 9;

const rootNamed = (roots: readonly Root[], name: string): Root =>
  roots.find((root) => root.name === name) as Root;

describe("role authority: the smallest universe of A, C and R1", () => {
  const controls = [
    {
      root: "withheld beta (excluding)",
      rules: TODAY_RULES,
      ruleSet: "today's rules",
      target: "I2",
      finding: "A",
      depth: 7,
      split: true,
      parts: 16,
    },
    {
      root: "finding C setup",
      rules: TODAY_RULES,
      ruleSet: "today's rules",
      target: "I4",
      finding: "C",
      depth: 4,
      split: false,
    },
    {
      root: "open beta covering owed T",
      rules: PLAN150_RULES,
      ruleSet: "the Plan150 rules",
      target: "I1",
      finding: "R1",
      depth: 1,
      split: true,
      parts: 32,
    },
  ] as const;
  for (const control of controls) {
    if (!control.split) {
      test(`from ${control.root}, ${control.ruleSet} find ${control.finding} (${control.target}) at depth ${control.depth} and the new rules find nothing at depth ${SMALL_DEPTH}`, () => {
        const old = explore({
          rules: control.rules,
          roots: [rootNamed(smallRoots(control.rules), control.root)],
          scope: SMALL_UNIVERSE,
          depth: SMALL_DEPTH,
          target: control.target,
        });
        note(
          `small universe ${control.root}, ${control.ruleSet}, ${control.finding} (${control.target}): depth ${old.depth}, states ${old.states}, ${old.ms} ms`
        );
        expect(old.violations.map((violation) => violation.invariant)).toEqual([control.target]);
        expect(old.depth).toBe(control.depth);
        const fresh = explore({
          rules: NEW_RULES,
          roots: [rootNamed(smallRoots(NEW_RULES), control.root)],
          scope: SMALL_UNIVERSE,
          depth: SMALL_DEPTH,
        });
        note(
          `small universe ${control.root}, new rules: depth ${fresh.depth}, states ${fresh.states}, transitions ${fresh.transitions}, ${fresh.ms} ms`
        );
        expect(fresh.violations.map(describeViolation)).toEqual([]);
      });
      continue;
    }
    test(`from ${control.root}, ${control.ruleSet} find ${control.finding} (${control.target}) at depth ${control.depth}`, () => {
      const old = explore({
        rules: control.rules,
        roots: [rootNamed(smallRoots(control.rules), control.root)],
        scope: SMALL_UNIVERSE,
        depth: SMALL_DEPTH,
        target: control.target,
      });
      note(
        `small universe ${control.root}, ${control.ruleSet}, ${control.finding} (${control.target}): depth ${old.depth}, states ${old.states}, ${old.ms} ms`
      );
      expect(old.violations.map((violation) => violation.invariant)).toEqual([control.target]);
      expect(old.depth).toBe(control.depth);
    });
    for (let index = 0; index < control.parts; index += 1) {
      const subparts = control.root === "open beta covering owed T" && index === 6 ? 4 : 1;
      for (let subpart = 0; subpart < subparts; subpart += 1) {
        const second = subparts === 1 ? undefined : { index: subpart, count: subparts };
        const part = `part ${index + 1}/${control.parts}${second === undefined ? "" : `, subpart ${subpart + 1}/${subparts}`}`;
        test(`from ${control.root}, the new rules find nothing at depth ${SMALL_DEPTH} (${part})`, () => {
          const fresh = explore({
            rules: NEW_RULES,
            roots: [rootNamed(smallRoots(NEW_RULES), control.root)],
            scope: SMALL_UNIVERSE,
            depth: SMALL_DEPTH,
            partition: { index, count: control.parts, ...(second === undefined ? {} : { second }) },
          });
          note(
            `small universe ${control.root} ${part}, new rules: depth ${fresh.depth}, states ${fresh.states}, transitions ${fresh.transitions}, ${fresh.ms} ms`
          );
          expect(fresh.violations.map(describeViolation)).toEqual([]);
        });
      }
    }
  }
});

describe("role authority: the new rules", () => {
  const roots = scenarioRoots(NEW_RULES);
  const findingSearches: readonly { readonly finding: string; readonly search: Search }[] = [
    {
      finding: "A",
      search: {
        rules: NEW_RULES,
        roots: [rootNamed(roots, "withheld beta (excluding)")],
        scope: scopeOf(
          { transcript: 2, pass: 1, unknown: 1 },
          { sessions: ["a"], roles: [ALPHA, BETA] }
        ),
        depth: 10,
      },
    },
    {
      finding: "C",
      search: {
        rules: NEW_RULES,
        roots: [rootNamed(roots, "finding C setup")],
        scope: scopeOf({ switch: 2, roleSet: 1, pass: 1 }),
        depth: 8,
      },
    },
    {
      finding: "R1",
      search: {
        rules: NEW_RULES,
        roots: [rootNamed(roots, "open beta covering owed T")],
        scope: scopeOf({ pass: 1, unknown: 2 }, { sessions: ["a"] }),
        depth: 8,
      },
    },
  ];

  for (const { finding, search } of findingSearches)
    test(`the ${finding} search finds nothing`, () => {
      const result = explore(search);
      note(
        `new rules, ${finding} search: depth ${result.depth}, states ${result.states}, ${result.ms} ms`
      );
      expect(result.violations.map(describeViolation)).toEqual([]);
    });
});

const FULL_UNIVERSE_PARTS: Readonly<Record<string, number>> = {
  "unheld alpha opening": 64,
  "open beta covering owed T": 64,
  "withheld beta covering T, V owed": 64,
  "held alpha, c forked from a": 64,
};

const FULL_UNIVERSE_GROUPS: readonly (readonly string[])[] = [
  ["initial", "unheld alpha opening", "withheld beta (excluding)", "open beta covering owed T"],
  [
    "withheld beta covering T, V owed",
    "finding C setup",
    "unheld alpha opening on BASE",
    "held alpha, c forked from a",
  ],
];

test("the full-universe groups hold every root once", () => {
  expect(FULL_UNIVERSE_GROUPS.flat().sort()).toEqual(
    scenarioRoots(NEW_RULES)
      .map((root) => root.name)
      .sort()
  );
});

FULL_UNIVERSE_GROUPS.forEach((names, groupIndex) => {
  describe(`role authority: the full universe, group ${groupIndex + 1}`, () => {
    for (const name of names) {
      const count = FULL_UNIVERSE_PARTS[name] ?? 16;
      for (let index = 0; index < count; index += 1)
        test(`the new rules find no violation from ${name} at depth ${SEARCH_DEPTH} (part ${index + 1}/${count})`, () => {
          const result = explore({
            rules: NEW_RULES,
            roots: [rootNamed(scenarioRoots(NEW_RULES), name)],
            scope: FULL_UNIVERSE,
            depth: SEARCH_DEPTH,
            partition: { index, count },
          });
          note(
            `full universe ${name} part ${index + 1}/${count}: depth ${result.depth}, states ${result.states}, transitions ${result.transitions}, ${result.ms} ms`
          );
          expect(result.violations.map(describeViolation)).toEqual([]);
        });
    }
  });
});

describe("role authority: seeded walks", () => {
  const scope = scopeOf(
    Object.fromEntries(Object.keys(BUDGET_ALL).map((key) => [key, 3])),
    FULL_UNIVERSE_SCOPE
  );

  for (const root of scenarioRoots(NEW_RULES))
    test(`walks from ${root.name} longer than the exhaustive depth find no violation`, () => {
      const found: string[] = [];
      const started = performance.now();
      for (const seed of WALK_SEEDS) {
        const violation = walk(root, NEW_RULES, scope, seed, WALK_LENGTH);
        if (violation !== undefined) found.push(`seed ${seed}: ${describeViolation(violation)}`);
      }
      note(
        `walks from ${root.name}: ${WALK_SEEDS.length} walks of ${WALK_LENGTH} events, ${Math.round(performance.now() - started)} ms`
      );
      expect(found.slice(0, 3)).toEqual([]);
    });
});

const RECORD_RULE_DEPTH = 6;
const RECORD_RULE_PARTS: Readonly<Record<string, number>> = {
  "the launch role": 8,
  "two writers": 32,
};

describe("role authority: the launch role, two writers and the lineage holder", () => {
  for (const { root, scope } of recordRuleSearches(NEW_RULES)) {
    const count = RECORD_RULE_PARTS[root.name];
    if (count === undefined) {
      test(`the new rules find no violation from ${root.name} at depth ${RECORD_RULE_DEPTH}`, () => {
        const result = explore({
          rules: NEW_RULES,
          roots: [root],
          scope,
          depth: RECORD_RULE_DEPTH,
        });
        note(
          `new rules from ${root.name}: depth ${result.depth}, states ${result.states}, ${result.ms} ms${result.violations.length > 0 ? `\n${describeViolation(result.violations[0] as Violation)}` : ""}`
        );
        expect(result.violations).toEqual([]);
      });
      continue;
    }
    for (let index = 0; index < count; index += 1)
      test(`the new rules find no violation from ${root.name} at depth ${RECORD_RULE_DEPTH} (part ${index + 1}/${count})`, () => {
        const result = explore({
          rules: NEW_RULES,
          roots: [root],
          scope,
          depth: RECORD_RULE_DEPTH,
          partition: { index, count },
        });
        note(
          `new rules from ${root.name} part ${index + 1}/${count}: depth ${result.depth}, states ${result.states}, ${result.ms} ms${result.violations.length > 0 ? `\n${describeViolation(result.violations[0] as Violation)}` : ""}`
        );
        expect(result.violations).toEqual([]);
      });
  }
});

afterAll(() => {
  note(`peak resident memory sampled: ${Math.round(peakMemory() / 1048576)} MiB`);
});
