import {
  type Actor,
  admittedProjection,
  admittedSubjects,
  authoritySubjects,
  type ClaimAnswer,
  canonicalRole,
  desiredRole,
  expandTopics,
  type HolderAnswer,
  type HoldingProcess,
  heldTopicsOpen,
  holdAuthorized,
  holdContinues,
  independentRights,
  initialState,
  liveExclusion,
  liveRights,
  maskOf,
  NEW_RULES,
  obligationKey,
  type Pass,
  type RecordedRole,
  type Registration,
  type Removal,
  type RoleAuthorityEffect,
  type RoleAuthorityEvent,
  type RoleAuthorityState,
  type RoleConfig,
  type Move as RoleMove,
  type Rules,
  replacementReady,
  roleNamed,
  roleRights,
  type Subjects,
  type Surroundings,
  sessionOf,
  step,
  subjectOfForm,
  targetOf,
  type Unregister,
  unsubscribeWaits,
  witnessValid,
} from "../src/role-authority";

const TODAY_RULES: Rules = {
  ...NEW_RULES,
  arrivalFollowsAdmitted: false,
  captureAdmittedOnly: false,
  captureKeepsRowSubjects: false,
  carryAdmittedOnly: false,
  carryExcludesArrivingMask: false,
  claimDropsReplacedDecision: false,
  claimWaitsForRefusedRow: false,
  claimWaitsForRegistration: false,
  claimWaitsForStaleRow: false,
  contradictionClosesCarriedSubjects: false,
  contradictionClosesHeldSubjects: false,
  decidedRowReadChecksCurrent: false,
  everyFailedCleanupRetried: false,
  failedSettlementCleanupOutlivesTask: false,
  handBackSparesRenewedProcess: false,
  heartbeatReadDecides: false,
  landedCaptureOwesRemoval: false,
  moveLandsBeforeClosing: false,
  openingCleansStaleRow: false,
  openSettledHold: false,
  reassertReadChecksCurrent: false,
  recoveryReadsAfterFence: false,
  refusalOwesRowCheck: false,
  refusalRetryCarriesCurrent: false,
  removalRequestsExact: false,
  restartKeepsEvidence: false,
  restartReadsHeldRoles: false,
  rowReadChecksCurrent: false,
  selfConflictAnswersClaim: false,
  settlementCleanupOwedFromSend: false,
  settlementExpandsShortForms: false,
  stopRecordsClaims: false,
  subscribeAnswersSaved: false,
  subscribeCreditsFollowingSession: false,
  toolRemovalRechecksAtSend: false,
  transferClosesPrevious: false,
  treeChangeChecksOpening: false,
  unconfirmedHoldWaitsForWitness: false,
  unconfirmedOpeningKeepsOtherProof: false,
  unmappedRemovalKeepsUnfollowed: false,
  unsubscribeAnswersSaved: false,
  unsubscribeKeepsHeld: false,
};

const PLAN150_RULES: Rules = { ...TODAY_RULES, cleanupProtectsHold: false };

type Process = "fresh" | "gone" | "twin";

const READ_PROCESS: Readonly<Record<Process, HoldingProcess>> = {
  fresh: "renewed",
  gone: "lapsed",
  twin: "renewed",
};

const T = "s.T";
const V = "s.V";
const BASE = "s.B";
const BASE_WILD = "s.B.>";
const SHORT = "B";
const ALPHA = "alpha";
const ALPHA_ALT = "_.alpha";
const BETA = "beta";

const set = (values: Iterable<string>): Subjects => [...new Set(values)].sort();
const union = (...sets: Subjects[]): Subjects => set(sets.flat());
const minus = (from: Subjects, take: Subjects): Subjects =>
  from.filter((value) => !take.includes(value));
const meet = (left: Subjects, right: Subjects): Subjects =>
  left.filter((value) => right.includes(value));

const configOf = (
  topics: Record<string, Subjects>,
  sessions: readonly string[] = ["a", "b", "c"],
  lineage: Record<string, string> = {}
): RoleConfig => ({
  sessions,
  topics,
  canonical: { [ALPHA_ALT]: ALPHA },
  shortForms: { [SHORT]: BASE },
  lineage,
});

const EXCLUDING = configOf({ [ALPHA]: [T], [BETA]: [V] });
const COVERING = configOf({ [ALPHA]: [T], [BETA]: [T] });
const COVERED_WITHHELD = configOf({ [ALPHA]: [T, V], [BETA]: [T] });
const FORMS = configOf({ [ALPHA]: [BASE], [BETA]: [BASE_WILD] });

interface Ghost {
  readonly namedOther: Subjects;
  readonly obligations: Subjects;
  readonly failed: Subjects;
  readonly staleObservations: Subjects;
  readonly applied: number | undefined;
  readonly landed: Readonly<Record<string, { readonly subjects: Subjects; readonly seq: number }>>;
  readonly answers: Readonly<Record<string, Answer>>;
  readonly lostAfterClaim: Readonly<Record<string, Subjects>>;
}

interface Answer {
  readonly tool: "subscribe" | "unsubscribe";
  readonly restarted: boolean;
}

interface QueuedRemoval {
  readonly removal: Removal;
  readonly sent: Unregister | undefined;
  readonly seq: number;
}

interface InFlight {
  readonly registration: Registration;
  readonly seq: number;
}

/** A request of an ended task or an earlier process still in flight; `fence` is the serial at the restart that left it, after which it lands only until the new process stores a write of its row (K12). */
interface Orphan {
  readonly session: string;
  readonly request: Subjects;
  readonly seq: number;
  readonly add: boolean;
  readonly fence: number | undefined;
}

interface Env {
  readonly consumer: Subjects;
  readonly registered: Readonly<Record<string, Subjects>>;
  readonly children: Subjects;
  readonly relayed: boolean;
  readonly childReleases: Subjects;
  readonly registration: InFlight | undefined;
  readonly removals: readonly QueuedRemoval[];
  readonly releasing: Subjects;
  readonly releaseStale: Subjects;
  readonly releaseNames: Readonly<Record<string, HoldingProcess>>;
  readonly frames: Subjects;
  readonly delivered: Subjects;
  readonly cleanups: Readonly<Partial<Record<Actor, number>>>;
  readonly orphans: readonly Orphan[];
  readonly serial: number;
}

const EMPTY_ENV: Env = {
  consumer: [],
  registered: {},
  children: [],
  relayed: false,
  childReleases: [],
  registration: undefined,
  removals: [],
  releasing: [],
  releaseStale: [],
  releaseNames: {},
  frames: [],
  delivered: [],
  cleanups: {},
  orphans: [],
  serial: 0,
};

interface World {
  readonly model: RoleAuthorityState;
  readonly env: Env;
  readonly rows: Readonly<Record<string, Subjects>>;
  readonly stamps: Readonly<Record<string, number>>;
  readonly holders: Readonly<Record<string, string | null>>;
  readonly processes: Readonly<Record<string, Process>>;
  readonly budget: Readonly<Record<string, number>>;
  readonly ghost: Ghost;
}

type EnvEvent =
  | { readonly kind: "child"; readonly subject: string; readonly held: boolean }
  | {
      readonly kind: "childRelease";
      readonly key: string;
      readonly ok: boolean;
      readonly dropped?: boolean;
    }
  | { readonly kind: "frame"; readonly subject: string }
  | { readonly kind: "frameWrite"; readonly subject: string }
  | { readonly kind: "orphanLand"; readonly index: number; readonly ok: boolean };

type Move =
  | {
      readonly kind: "model";
      readonly event: RoleAuthorityEvent;
      readonly cost?: string;
      readonly applied?: boolean;
    }
  | { readonly kind: "env"; readonly event: EnvEvent; readonly cost?: string }
  | {
      readonly kind: "listener";
      readonly role: string;
      readonly holder: string | null;
      readonly process?: "twin" | "gone";
    };

interface Applied {
  readonly pre: World;
  readonly move: Move;
  readonly post: World;
  readonly effects: readonly RoleAuthorityEffect[];
  readonly delivered?: { readonly session: string; readonly subject: string };
}

const model = (event: RoleAuthorityEvent, cost?: string, applied?: boolean): Move => ({
  kind: "model",
  event,
  ...(cost === undefined ? {} : { cost }),
  ...(applied === undefined ? {} : { applied }),
});

const envMove = (event: EnvEvent, cost?: string): Move => ({
  kind: "env",
  event,
  ...(cost === undefined ? {} : { cost }),
});

function label(move: Move): string {
  if (move.kind === "listener")
    return `listener: ${move.role} held by ${move.holder ?? "nobody"}${move.process === "twin" ? " under another live process" : move.process === "gone" ? " whose claim lapsed" : ""}`;
  const { kind, ...rest } = move.event;
  const fields = Object.entries(rest)
    .map(([key, value]) => `${key}=${JSON.stringify(value) ?? "undefined"}`)
    .join(" ");
  const applied =
    move.kind === "model" && move.applied === true ? " (applied at the listener)" : "";
  return `${move.kind === "env" ? "env " : ""}${kind}${fields === "" ? "" : ` ${fields}`}${applied}`;
}

function worldOf(
  config: RoleConfig,
  options: {
    readonly host?: string;
    readonly holders?: Record<string, string | null>;
    readonly rows?: Record<string, Subjects>;
  } = {}
): World {
  return {
    model: initialState(config, options.host ?? "a"),
    env: EMPTY_ENV,
    rows: options.rows ?? {},
    stamps: {},
    holders: options.holders ?? {},
    processes: {},
    budget: {},
    ghost: {
      namedOther: [],
      obligations: [],
      failed: [],
      staleObservations: [],
      applied: undefined,
      landed: {},
      answers: {},
      lostAfterClaim: {},
    },
  };
}

const taskOf = (state: RoleAuthorityState, actor: Actor) =>
  actor === "pass" ? state.pass : actor === "move" ? state.move : state.abandoned;

interface ClaimShape {
  readonly role: string;
  readonly session: string;
  readonly soft: boolean;
  readonly previousRole: string | undefined;
  readonly previousSession: string | undefined;
}

function claimOf(task: Pass | RoleMove | undefined): ClaimShape | undefined {
  if (task === undefined) return undefined;
  if (task.kind === "move") return task.claim;
  if (task.step.at === "claim") return task.step.claim;
  if (task.step.at === "reassertClaim")
    return {
      role: task.step.role,
      session: task.session,
      soft: true,
      previousRole: undefined,
      previousSession: undefined,
    };
  return undefined;
}

const cleanupStep = (task: Pass | RoleMove | undefined) =>
  task?.kind === "pass" && (task.step.at === "recoveryCleanup" || task.step.at === "settleCleanup")
    ? task.step
    : undefined;

function requestOf(
  world: World,
  target: Actor | Unregister
):
  | {
      readonly session: string;
      readonly request: Subjects;
      readonly subjects: Subjects;
      readonly cleanup: boolean;
      readonly prerequisite: boolean;
      readonly seq: number;
    }
  | undefined {
  if (typeof target !== "string") {
    const queued = world.env.removals.find((entry) => entry.sent === target);
    if (queued === undefined) return undefined;
    return {
      session: target.session,
      request: target.request,
      subjects: target.subjects,
      cleanup: target.removal === "cleanup",
      prerequisite: false,
      seq: queued.seq,
    };
  }
  const task = taskOf(world.model, target);
  const at = cleanupStep(task);
  if (task === undefined || task.kind !== "pass" || at === undefined) return undefined;
  return {
    session: task.session,
    request: at.request,
    subjects: at.removed,
    cleanup: true,
    prerequisite: at.at === "recoveryCleanup",
    seq: world.env.cleanups[target] ?? 0,
  };
}

const sessionOpen = (state: RoleAuthorityState, session: string): boolean =>
  state.local === session && state.host === session;

const OBSERVED_STEPS = [
  "interest",
  "holder",
  "recoveryCleanup",
  "rowRead",
  "reassertRead",
  "roles",
];

const passActing = (state: RoleAuthorityState, actor: Actor): boolean => {
  const task = taskOf(state, actor);
  return (
    task?.kind === "pass" &&
    task.live &&
    task.visit === state.visit &&
    sessionOpen(state, task.session)
  );
};

const readCurrent = (world: World, actor: Actor): boolean =>
  passActing(world.model, actor) && !world.ghost.staleObservations.includes(actor);

function exemptAtAnswer(world: World, post: RoleAuthorityState, actor: Actor): Subjects {
  const pre = world.model;
  const task = taskOf(pre, actor);
  if (task?.kind !== "pass" || task.step.at !== "recoveryCleanup") return [];
  const session = task.session;
  const failed = minus(
    task.step.removed,
    union(authoritySubjects(post, session), independentRights(post, session), task.step.surviving)
  );
  const childHeld = pre.local === session ? world.env.children : [];
  return readCurrent(world, actor) && failed.every((subject) => childHeld.includes(subject))
    ? task.step.removed
    : [];
}

const sameRecord = (before: object, after: object): boolean =>
  before === after || JSON.stringify(before) === JSON.stringify(after);

function addressedSessions(
  pre: World,
  post: World,
  move: Move,
  effects: readonly RoleAuthorityEffect[]
): Subjects {
  const before = pre.model;
  const after = post.model;
  const out: string[] = [];
  const add = (session: string | undefined): void => {
    if (session !== undefined && session !== "") out.push(session);
  };
  if (move.kind === "env") {
    if (move.event.kind === "child" && pre.env.children !== post.env.children)
      if (sessionOpen(before, before.local)) add(before.local);
    return set(out);
  }
  if (move.kind !== "model") return [];
  const event = move.event;
  if (event.kind === "transcript" && sessionOf(before, event.session).transcript !== event.role)
    add(event.session);
  if (event.kind === "rebind") add(before.host);
  if (before.roleDecisions !== after.roleDecisions) add(before.local);
  for (const [left, right] of [
    [before.host, after.host],
    [before.local, after.local],
  ])
    if (left !== right) {
      add(left);
      add(right);
    }
  const sessionsOf = (
    left?: { readonly session: string },
    right?: { readonly session: string }
  ) => {
    add(left?.session);
    add(right?.session);
  };
  if (before.hold !== after.hold) sessionsOf(before.hold, after.hold);
  if (before.projection !== after.projection) sessionsOf(before.projection, after.projection);
  if (before.witness !== after.witness) sessionsOf(before.witness, after.witness);
  if (before.exclusion !== after.exclusion) {
    add(before.exclusion?.owner);
    add(after.exclusion?.owner);
  }
  if (before.followed !== after.followed && !sameRecord(before.followed, after.followed))
    add(after.local);
  for (const session of Object.keys(after.sessions))
    if (!sameRecord(sessionOf(before, session), sessionOf(after, session))) add(session);
  for (const effect of effects) {
    if (effect.kind === "unregister" && event.kind === "removalSend") add(effect.session);
    if (effect.kind === "decided") add(effect.session);
  }
  if (event.kind === "unregisterAnswer" && event.ok && typeof event.target !== "string")
    add(event.target.session);
  if (
    event.kind === "registrationAnswer" &&
    (event.answer.kind === "accepted" || event.answer.kind === "refused")
  )
    add(event.registration.session);
  return set(out);
}

interface Claims {
  readonly holders: Readonly<Record<string, string | null>>;
  readonly processes: Readonly<Record<string, Process>>;
}

const withoutKey = <T>(record: Readonly<Record<string, T>>, key: string): Record<string, T> => {
  const { [key]: _dropped, ...rest } = record;
  return rest;
};

function releaseAt(claims: Claims, instance: string, names?: HoldingProcess): Claims {
  const key = obligationKey(instance);
  const at = key.lastIndexOf("@");
  const role = key.slice(0, at);
  const process = claims.processes[role];
  if (claims.holders[role] !== key.slice(at + 1)) return claims;
  if ((process === undefined ? undefined : READ_PROCESS[process]) !== names) return claims;
  return {
    holders: { ...claims.holders, [role]: null },
    processes: withoutKey(claims.processes, role),
  };
}

const RECOVERY_STEPS = ["interest", "holder", "recoveryCleanup"];

function nextGhost(
  world: World,
  move: Move,
  post: World,
  effects: readonly RoleAuthorityEffect[]
): Ghost {
  if (move.kind === "listener") return world.ghost;
  const pre = world.model;
  const state = post.model;
  const event = move.kind === "model" ? move.event : undefined;
  let { namedOther, obligations, failed, applied } = world.ghost;
  const heldElsewhere = (role: string, holder: string | null): void => {
    const canonical = `${canonicalRole(pre, role)}@`;
    obligations = obligations.filter(
      (held) => !held.startsWith(canonical) || held === `${canonical}${holder}`
    );
  };
  if (event?.kind === "restart") {
    obligations = [];
    failed = [];
  }
  if (event?.kind === "holderRead" && event.current && readCurrent(world, event.actor)) {
    const task = taskOf(pre, event.actor);
    if (
      task?.kind === "pass" &&
      (task.step.at === "holder" || task.step.at === "reassertRead") &&
      event.answer.known
    ) {
      const role = task.step.at === "holder" ? task.step.wanted : task.step.role;
      const key = `${canonicalRole(pre, role)}@${task.session}`;
      namedOther =
        event.answer.holder === null || event.answer.holder === task.session
          ? minus(namedOther, [key])
          : union(namedOther, [key]);
    }
  }
  if (
    event?.kind === "lateClaimAnswer" &&
    pre.lateClaims.some((late) => sameRecord(late, event.claim))
  ) {
    const key = `${canonicalRole(pre, event.claim.role)}@${event.claim.session}`;
    if (event.answer.kind === "claimed") {
      if (move.kind === "model" && move.applied !== false)
        heldElsewhere(event.claim.role, event.claim.session);
      obligations = union(obligations, [key]);
      namedOther = minus(namedOther, [key]);
    } else if (event.answer.kind === "held") heldElsewhere(event.claim.role, event.answer.holder);
  }
  if (event?.kind === "claimAnswer") {
    const task = taskOf(pre, event.actor);
    const claim = claimOf(task);
    if (claim !== undefined && task !== undefined) {
      const canonical = canonicalRole(pre, claim.role);
      const key = `${canonical}@${claim.session}`;
      if (event.answer.kind === "claimed") {
        if (move.kind === "model" && move.applied !== false)
          heldElsewhere(claim.role, claim.session);
        obligations = union(obligations, [key]);
        namedOther = minus(namedOther, [key]);
      } else if (event.answer.kind === "held") {
        if (event.answer.holder === claim.session) {
          namedOther = minus(namedOther, [key]);
          obligations = union(obligations, [key]);
        }
        heldElsewhere(claim.role, event.answer.holder);
      }
    }
  }
  if (event?.kind === "releaseAnswer" && event.ok) {
    const key = obligationKey(event.key);
    const at = key.lastIndexOf("@");
    const role = key.slice(0, at);
    if (post.holders[role] !== key.slice(at + 1) || post.processes[role] === "twin")
      obligations = minus(obligations, [key]);
  }
  if (event?.kind === "unregisterAnswer") {
    const request = requestOf(world, event.target);
    if (request !== undefined) {
      const mark = (subject: string): string => `${subject}@${request.session}`;
      if (event.ok) failed = minus(failed, request.subjects.map(mark));
      else if (request.prerequisite && typeof event.target === "string")
        failed = union(
          failed,
          minus(request.subjects, exemptAtAnswer(world, state, event.target)).map(mark)
        );
    }
  }
  failed = failed.filter((mark) => {
    const at = mark.lastIndexOf("@");
    const subject = mark.slice(0, at);
    const session = mark.slice(at + 1);
    return !(
      state.local === session &&
      post.env.children.includes(subject) &&
      sessionOf(pre, session).debt.includes(subject) &&
      !sessionOf(state, session).debt.includes(subject)
    );
  });
  const scope = state.exclusion;
  if (scope === undefined || scope.id !== pre.exclusion?.id) applied = undefined;
  const pass = state.pass;
  if (
    scope !== undefined &&
    pass !== undefined &&
    pass.session === scope.owner &&
    pass.sawScope === scope.id &&
    pre.pass !== undefined &&
    RECOVERY_STEPS.includes(pre.pass.step.at) &&
    (pass.step.at === "lane" || pass.step.at === "register")
  )
    applied = scope.id;
  const addressed = addressedSessions(world, post, move, effects);
  const observationStarted = effects.some(
    (effect) =>
      effect.kind === "readInterest" ||
      effect.kind === "readHolder" ||
      effect.kind === "readRoles" ||
      (effect.kind === "unregister" &&
        effect.removal === "cleanup" &&
        event?.kind !== "removalSend")
  );
  const wasStale = (actor: Actor): boolean => world.ghost.staleObservations.includes(actor);
  const passBefore =
    event !== undefined &&
    "actor" in event &&
    event.actor === "abandoned" &&
    pre.pass === undefined &&
    state.pass !== undefined
      ? wasStale("abandoned")
      : wasStale("pass");
  const abandonedBefore = event?.kind === "deadline" ? wasStale("pass") : wasStale("abandoned");
  const staleObservations: string[] = [];
  if (
    pass !== undefined &&
    OBSERVED_STEPS.includes(pass.step.at) &&
    !observationStarted &&
    (passBefore || addressed.includes(pass.session))
  )
    staleObservations.push("pass");
  const abandoned = state.abandoned;
  if (
    abandoned?.kind === "pass" &&
    OBSERVED_STEPS.includes(abandoned.step.at) &&
    (abandonedBefore || addressed.includes(abandoned.session))
  )
    staleObservations.push("abandoned");
  return {
    namedOther,
    obligations,
    failed,
    staleObservations,
    applied,
    landed: nextLanded(world, move),
    answers: nextAnswers(world, move, post, effects),
    lostAfterClaim: nextLostAfterClaim(world, post),
  };
}

function nextAnswers(
  world: World,
  move: Move,
  post: World,
  effects: readonly RoleAuthorityEffect[]
): Ghost["answers"] {
  const pre = world.model;
  const event = move.kind === "model" ? move.event : undefined;
  let answers = world.ghost.answers;
  if (event?.kind === "restart")
    answers = Object.fromEntries(
      Object.entries(answers).map(([key, answer]) => [key, { ...answer, restarted: true }])
    );
  const forget = (session: string, subjects: Subjects): void => {
    for (const subject of subjects) answers = withoutKey(answers, `${subject}@${session}`);
  };
  if (event?.kind === "registrationAnswer" && event.answer.kind === "refused")
    forget(event.registration.session, event.answer.subjects);
  if (event?.kind === "removal" && pre.local === pre.host) forget(pre.local, [event.subject]);
  if ((event?.kind === "subscribe" || event?.kind === "unsubscribe") && pre.local === pre.host)
    forget(pre.local, expandTopics([event.topic]));
  for (const effect of effects) {
    if (effect.kind !== "answered") continue;
    forget(effect.session, effect.subjects);
    if (!effect.done) continue;
    for (const subject of effect.subjects)
      if (post.model.followed.includes(subject) === (effect.tool === "subscribe"))
        answers = {
          ...answers,
          [`${subject}@${effect.session}`]: { tool: effect.tool, restarted: false },
        };
  }
  return answers;
}

function nextLostAfterClaim(world: World, post: World): Ghost["lostAfterClaim"] {
  const before = world.model.hold;
  const after = post.model.hold;
  if (
    before === undefined ||
    after === undefined ||
    before.phase === "closed" ||
    after.phase === "closed" ||
    before.session !== after.session ||
    !sameRole(post.model, before.role, after.role)
  )
    return {};
  const session = after.session;
  const rights = (at: World): Subjects =>
    union(liveRights(at.model, session), at.model.local === session ? at.env.children : []);
  const lost = minus(rights(world), rights(post));
  if (lost.length === 0) return world.ghost.lostAfterClaim;
  return { [session]: union(world.ghost.lostAfterClaim[session] ?? [], lost) };
}

function nextLanded(world: World, move: Move): Ghost["landed"] {
  const landed = world.ghost.landed;
  const pre = world.model;
  const inFlight = world.env.registration;
  const add = (session: string, subjects: Subjects, seq: number): Ghost["landed"] => ({
    ...landed,
    [session]: {
      subjects: union(landed[session]?.subjects ?? [], subjects),
      seq: Math.max(landed[session]?.seq ?? seq, seq),
    },
  });
  const removed = (session: string, subjects: Subjects, seq: number): Ghost["landed"] => {
    const entry = landed[session];
    if (entry === undefined || seq <= entry.seq) return landed;
    const left = minus(entry.subjects, subjects);
    return left.length === 0
      ? withoutKey(landed, session)
      : { ...landed, [session]: { ...entry, subjects: left } };
  };
  if (move.kind === "env") {
    const event = move.event;
    if (event.kind === "childRelease" && event.ok && event.dropped !== true) {
      const at = event.key.lastIndexOf("@");
      const subject = event.key.slice(0, at);
      const session = event.key.slice(at + 1);
      const kept =
        session === pre.local &&
        (pre.followed.includes(subject) || world.env.children.includes(subject));
      return kept ? landed : removed(session, [subject], world.env.serial + 1);
    }
    if (event.kind !== "orphanLand" || !event.ok) return landed;
    const orphan = world.env.orphans[event.index];
    return orphan === undefined || orphan.add
      ? landed
      : removed(orphan.session, orphan.request, orphan.seq);
  }
  if (move.kind !== "model") return landed;
  const event = move.event;
  if (event.kind === "restart") return {};
  if (event.kind === "deadline" && event.actor === "pass") {
    const pass = pre.pass;
    const registration = inFlight?.registration;
    if (
      pass === undefined ||
      inFlight === undefined ||
      registration === undefined ||
      registration.session !== pass.session ||
      (pass.step.at !== "register" && pass.step.at !== "again") ||
      (registration.by !== "pass" && registration.by !== "again")
    )
      return landed;
    return add(pass.session, registration.carried, inFlight.seq);
  }
  if (event.kind === "registrationAnswer") {
    if (inFlight === undefined || !sameRecord(inFlight.registration, event.registration))
      return landed;
    const session = event.registration.session;
    if (event.answer.kind === "unanswered")
      return add(session, event.registration.carried, inFlight.seq);
    const entry = landed[session];
    if (event.answer.kind === "accepted" && entry !== undefined && inFlight.seq > entry.seq)
      return withoutKey(landed, session);
    return landed;
  }
  if (event.kind === "unregisterAnswer" && event.ok) {
    const request = requestOf(world, event.target);
    return request === undefined ? landed : removed(request.session, request.request, request.seq);
  }
  return landed;
}

const childReleaseRequest = (
  state: RoleAuthorityState,
  session: string,
  subject: string
): Subjects => {
  const forms = state.shortRegistry?.session === session ? state.shortRegistry.forms : [];
  return union(
    [subject],
    forms.filter((form) => state.config.shortForms[form] === subject)
  );
};

function applyRequest(
  rows: Readonly<Record<string, Subjects>>,
  stamps: Readonly<Record<string, number>>,
  session: string,
  forms: Subjects,
  seq: number,
  add: boolean
): {
  rows: Readonly<Record<string, Subjects>>;
  stamps: Readonly<Record<string, number>>;
} {
  let row = rows[session] ?? [];
  const floor = stamps[session] ?? -1;
  const next = { ...stamps, [writeKey(session)]: Math.max(stamps[writeKey(session)] ?? -1, seq) };
  for (const form of forms) {
    const key = `${session} ${form}`;
    if (seq <= Math.max(floor, stamps[key] ?? -1)) continue;
    next[key] = seq;
    row = add ? union(row, [form]) : minus(row, [form]);
  }
  return { rows: { ...rows, [session]: row }, stamps: next };
}

const writeKey = (session: string): string => `${session} *`;

const fenced = (stamps: Readonly<Record<string, number>>, orphan: Orphan): boolean =>
  orphan.fence !== undefined && (stamps[writeKey(orphan.session)] ?? -1) > orphan.fence;

const surroundingsOf = (state: RoleAuthorityState, env: Env): Surroundings => ({
  children: env.children,
  registering: env.registration?.registration,
  registered: env.registered[state.local] ?? [],
  releasing: env.releasing,
});

const owedRemovals = (world: World, session: string): Subjects =>
  union(
    ...world.env.removals
      .filter((entry) => entry.removal.session === session && entry.removal.kind !== "cleanup")
      .map((entry) => entry.removal.subjects),
    world.env.childReleases
      .filter((key) => key.slice(key.lastIndexOf("@") + 1) === session)
      .map((key) => key.slice(0, key.lastIndexOf("@")))
  );

function spend(world: World, move: Move): Readonly<Record<string, number>> {
  const cost =
    move.kind !== "listener"
      ? move.cost
      : move.process === "twin"
        ? "twin"
        : move.process === "gone"
          ? "lapse"
          : "listener";
  return cost === undefined
    ? world.budget
    : { ...world.budget, [cost]: (world.budget[cost] ?? 0) - 1 };
}

function settleEnv(
  pre: World,
  event: RoleAuthorityEvent | undefined,
  state: RoleAuthorityState,
  effects: readonly RoleAuthorityEffect[],
  start: {
    env: Env;
    rows: Readonly<Record<string, Subjects>>;
    stamps: Readonly<Record<string, number>>;
    claims: Claims;
  }
): {
  env: Env;
  rows: Readonly<Record<string, Subjects>>;
  stamps: Readonly<Record<string, number>>;
  claims: Claims;
} {
  let { env, rows, stamps, claims } = start;
  let serial = env.serial;
  const next = (): number => {
    serial += 1;
    return serial;
  };
  let removals = env.removals;
  let registration = env.registration;
  let releasing = env.releasing;
  let releaseNames = env.releaseNames;
  let registered = env.registered;
  if (event?.kind === "removalSend") {
    const index = removals.findIndex(
      (entry) => entry.removal === event.removal && entry.sent === undefined
    );
    const sent = effects.find(
      (effect): effect is Extract<RoleAuthorityEffect, { kind: "unregister" }> =>
        effect.kind === "unregister"
    );
    if (index >= 0)
      removals =
        sent === undefined
          ? removals.filter((_, at) => at !== index)
          : removals.map((entry, at) => (at === index ? { ...entry, sent, seq: next() } : entry));
  }
  let requested: Subjects | undefined;
  for (const effect of effects) {
    if (effect.kind === "register") {
      registration = { registration: effect.registration, seq: next() };
      if (effect.registration.session === state.local) requested = effect.registration.carried;
    }
    if (effect.kind === "remove")
      removals = [...removals, { removal: effect.removal, sent: undefined, seq: 0 }];
    if (effect.kind === "deregister") {
      const seq = next();
      rows = { ...rows, [effect.session]: [] };
      stamps = { ...stamps, [effect.session]: seq, [writeKey(effect.session)]: seq };
      registered = { ...registered, [effect.session]: [] };
    }
    if (effect.kind === "release") {
      releasing = union(releasing, [effect.key]);
      releaseNames =
        effect.names === undefined
          ? withoutKey(releaseNames, effect.key)
          : { ...releaseNames, [effect.key]: effect.names };
    }
    if (effect.kind === "handBackAll")
      for (const key of effect.keys) claims = releaseAt(claims, key, effect.named[key]);
  }
  const sentCleanup =
    event?.kind !== "removalSend" &&
    effects.some((effect) => effect.kind === "unregister" && effect.removal === "cleanup");
  const cleanups: Partial<Record<Actor, number>> = {};
  for (const actor of ["pass", "abandoned"] as const) {
    const now = cleanupStep(taskOf(state, actor));
    if (now === undefined) continue;
    const from = (["pass", "abandoned"] as const).find(
      (other) => cleanupStep(taskOf(pre.model, other)) === now
    );
    const kept = from === undefined ? undefined : env.cleanups[from];
    if (kept !== undefined) cleanups[actor] = kept;
    else if (sentCleanup) cleanups[actor] = next();
  }
  let orphans = env.orphans;
  if (event?.kind === "deadline" || event?.kind === "shutdown")
    for (const actor of ["pass", "abandoned"] as const) {
      const seq = env.cleanups[actor];
      const request = requestOf(pre, actor);
      if (seq === undefined || request === undefined || Object.values(cleanups).includes(seq))
        continue;
      orphans = [
        ...orphans,
        { session: request.session, request: request.request, seq, add: false, fence: undefined },
      ];
    }
  env = {
    ...env,
    removals,
    registration,
    releasing,
    releaseNames,
    registered,
    cleanups,
    orphans,
    serial,
  };
  if (state.local !== pre.model.local)
    env = { ...env, children: [], relayed: false, consumer: [], frames: [], delivered: [] };
  if (requested !== undefined) env = { ...env, consumer: requested };
  return { env, rows, stamps, claims };
}

function applyEnv(world: World, move: Extract<Move, { kind: "env" }>, rules: Rules): Applied {
  const pre = world.model;
  const event = move.event;
  let env = world.env;
  let rows = world.rows;
  let stamps = world.stamps;
  let state = pre;
  let effects: readonly RoleAuthorityEffect[] = [];
  let delivered: Applied["delivered"];
  if (event.kind === "child") {
    if (event.held) {
      env = { ...env, children: union(env.children, [event.subject]), relayed: true };
      const result = step(
        pre,
        { kind: "childStart", subject: event.subject },
        surroundingsOf(pre, env),
        rules
      );
      state = result.state;
      effects = result.effects;
    } else {
      env = { ...env, children: minus(env.children, [event.subject]) };
      if (!pre.followed.includes(event.subject))
        env = {
          ...env,
          consumer: minus(env.consumer, [event.subject]),
          childReleases: union(env.childReleases, [`${event.subject}@${pre.local}`]),
        };
    }
  } else if (event.kind === "childRelease") {
    const at = event.key.lastIndexOf("@");
    const subject = event.key.slice(0, at);
    const session = event.key.slice(at + 1);
    if (event.dropped === true) {
      env = { ...env, childReleases: minus(env.childReleases, [event.key]) };
    } else if (event.ok) {
      env = { ...env, childReleases: minus(env.childReleases, [event.key]) };
      const kept =
        session === pre.local && (pre.followed.includes(subject) || env.children.includes(subject));
      if (!kept) {
        env = { ...env, serial: env.serial + 1 };
        ({ rows, stamps } = applyRequest(
          rows,
          stamps,
          session,
          childReleaseRequest(pre, session, subject),
          env.serial,
          false
        ));
      }
    }
  } else if (event.kind === "orphanLand") {
    const orphan = env.orphans[event.index];
    if (orphan !== undefined && event.ok && !fenced(stamps, orphan))
      ({ rows, stamps } = applyRequest(
        rows,
        stamps,
        orphan.session,
        orphan.request,
        orphan.seq,
        orphan.add
      ));
    env = { ...env, orphans: env.orphans.filter((_, at) => at !== event.index) };
  } else if (event.kind === "frame") {
    env = { ...env, frames: union(env.frames, [event.subject]) };
  } else {
    env = { ...env, frames: minus(env.frames, [event.subject]) };
    if (liveRights(pre, pre.local).includes(event.subject)) {
      delivered = { session: pre.local, subject: event.subject };
      env = { ...env, delivered: union(env.delivered, [event.subject]) };
    }
  }
  const { claims, ...settled } = settleEnv(world, undefined, state, effects, {
    env,
    rows,
    stamps,
    claims: world,
  });
  const post: World = {
    model: state,
    ...settled,
    holders: claims.holders,
    processes: claims.processes,
    budget: spend(world, move),
    ghost: world.ghost,
  };
  return {
    pre: world,
    move,
    post: { ...post, ghost: nextGhost(world, move, post, effects) },
    effects,
    ...(delivered === undefined ? {} : { delivered }),
  };
}

function landedClaim(pre: RoleAuthorityState, move: Move): ClaimShape | undefined {
  if (move.kind !== "model") return undefined;
  const event = move.event;
  if (event.kind !== "claimAnswer" && event.kind !== "lateClaimAnswer") return undefined;
  const claim = event.kind === "claimAnswer" ? claimOf(taskOf(pre, event.actor)) : event.claim;
  const lands =
    (event.answer.kind === "claimed" && move.applied !== false) || move.applied === true;
  return lands ? claim : undefined;
}

function applyMove(world: World, move: Move, rules: Rules): Applied {
  if (move.kind === "listener")
    return {
      pre: world,
      move,
      post: {
        ...world,
        budget: spend(world, move),
        holders: { ...world.holders, [move.role]: move.holder },
        processes:
          move.process === undefined
            ? withoutKey(world.processes, move.role)
            : { ...world.processes, [move.role]: move.process },
      },
      effects: [],
    };
  if (move.kind === "env") return applyEnv(world, move, rules);
  const pre = world.model;
  const event = move.event;
  let env = world.env;
  let listener = { rows: world.rows, stamps: world.stamps };
  let claims: Claims = world;
  const landed = landedClaim(pre, move);
  if (landed !== undefined) {
    const role = canonicalRole(pre, landed.role);
    claims = {
      holders: { ...claims.holders, [role]: landed.session },
      processes: withoutKey(claims.processes, role),
    };
    const superseded = env.releasing.filter(
      (instance) => obligationKey(instance) === `${role}@${landed.session}`
    );
    if (superseded.length > 0) env = { ...env, releaseStale: union(env.releaseStale, superseded) };
  }
  if (event.kind === "registrationAnswer") {
    const inFlight = env.registration;
    env = { ...env, registration: undefined };
    if (inFlight !== undefined) {
      const { registration, seq } = inFlight;
      if (
        event.answer.kind === "accepted" ||
        (event.answer.kind === "unanswered" && move.applied === true)
      )
        listener = applyRequest(
          listener.rows,
          listener.stamps,
          registration.session,
          registration.carried,
          seq,
          true
        );
      if (event.answer.kind === "accepted") {
        env = {
          ...env,
          registered: { ...env.registered, [registration.session]: registration.carried },
        };
        if (registration.session === pre.local) env = { ...env, consumer: registration.carried };
      }
      if (event.answer.kind === "refused" && registration.session === pre.local)
        env = {
          ...env,
          consumer: minus(env.registered[registration.session] ?? [], event.answer.subjects),
        };
    }
  }
  if (event.kind === "unregisterAnswer") {
    const request = requestOf(world, event.target);
    if (request !== undefined && event.ok)
      listener = applyRequest(
        listener.rows,
        listener.stamps,
        request.session,
        request.request,
        request.seq,
        false
      );
    const target = event.target;
    if (typeof target === "string") {
      const { [target]: _answered, ...cleanups } = env.cleanups;
      env = { ...env, cleanups };
    } else env = { ...env, removals: env.removals.filter((entry) => entry.sent !== target) };
  }
  if (event.kind === "releaseAnswer") {
    if (event.ok && env.releasing.includes(event.key) && !env.releaseStale.includes(event.key))
      claims = releaseAt(claims, event.key, env.releaseNames[event.key]);
    env = {
      ...env,
      releasing: minus(env.releasing, [event.key]),
      releaseStale: minus(env.releaseStale, [event.key]),
      releaseNames: withoutKey(env.releaseNames, event.key),
    };
  }
  if (event.kind === "restart") {
    const fence = env.serial;
    const registration = env.registration;
    const left: Orphan[] = [
      ...env.orphans,
      ...(registration === undefined
        ? []
        : [
            {
              session: registration.registration.session,
              request: registration.registration.carried,
              seq: registration.seq,
              add: true,
              fence: undefined,
            },
          ]),
      ...env.removals.flatMap((entry) =>
        entry.sent === undefined
          ? []
          : [
              {
                session: entry.sent.session,
                request: entry.sent.request,
                seq: entry.seq,
                add: false,
                fence: undefined,
              },
            ]
      ),
      ...(["pass", "abandoned"] as const).flatMap((actor) => {
        const request = requestOf(world, actor);
        const seq = env.cleanups[actor];
        return request === undefined || seq === undefined
          ? []
          : [
              {
                session: request.session,
                request: request.request,
                seq,
                add: false,
                fence: undefined,
              },
            ];
      }),
    ];
    env = {
      ...EMPTY_ENV,
      serial: env.serial,
      orphans: left.map((orphan) => ({ ...orphan, fence: orphan.fence ?? fence })),
    };
    const processes: Record<string, Process> = { ...claims.processes };
    for (const [role, holder] of Object.entries(claims.holders))
      if (holder !== null && pre.config.sessions.includes(holder) && processes[role] !== "twin")
        processes[role] = "fresh";
    claims = { holders: claims.holders, processes };
  }
  const { state, effects } = step(pre, event, surroundingsOf(pre, env), rules);
  const { claims: settledClaims, ...settled } = settleEnv(world, event, state, effects, {
    env,
    rows: listener.rows,
    stamps: listener.stamps,
    claims,
  });
  const post: World = {
    model: state,
    ...settled,
    holders: settledClaims.holders,
    processes: settledClaims.processes,
    budget: spend(world, move),
    ghost: world.ghost,
  };
  return {
    pre: world,
    move,
    post: { ...post, ghost: nextGhost(world, move, post, effects) },
    effects,
  };
}

interface Scope {
  readonly budget: Readonly<Record<string, number>>;
  readonly sessions: readonly string[];
  readonly roles: readonly RecordedRole[];
  readonly claimRoles: readonly string[];
  readonly topics: readonly string[];
  readonly subjects: readonly string[];
  readonly listenerRoles: readonly string[];
}

const holderOf = (world: World, role: string): string | null =>
  world.holders[canonicalRole(world.model, role)] ?? null;

function holderAnswer(world: World, role: string): HolderAnswer {
  const holder = holderOf(world, role);
  const process = world.processes[canonicalRole(world.model, role)];
  return holder === null || process === undefined
    ? { known: true, holder }
    : { known: true, holder, process: READ_PROCESS[process] };
}

function listenerAnswer(world: World, claim: ClaimShape): ClaimAnswer {
  const holder = holderOf(world, claim.role);
  if (!claim.soft) return holder === "x" ? { kind: "held", holder: "x" } : { kind: "claimed" };
  const supersedes =
    claim.previousRole !== undefined &&
    canonicalRole(world.model, claim.previousRole) === canonicalRole(world.model, claim.role)
      ? claim.previousSession
      : undefined;
  const lapsed =
    holder === claim.session && world.processes[canonicalRole(world.model, claim.role)] === "gone";
  if (holder === null || lapsed || (holder === supersedes && holder !== claim.session))
    return { kind: "claimed" };
  return { kind: "held", holder };
}

const rowSubjects = (world: World, session: string): Subjects =>
  set((world.rows[session] ?? []).map((form) => subjectOfForm(world.model, form)));

function taskAnswers(world: World, actor: Actor, healthy: boolean): Move[] {
  const state = world.model;
  const task = taskOf(state, actor);
  if (task === undefined) return [];
  const can = (cost: string): boolean => !healthy && (world.budget[cost] ?? 0) > 0;
  const out: Move[] = [];
  const current = readCurrent(world, actor);
  const read = (make: (current: boolean) => RoleAuthorityEvent, cost?: string): void => {
    out.push(model(make(current), cost));
    if (current && can("stale")) out.push(model(make(false), "stale"));
  };
  if (task.kind === "pass") {
    const at = task.step.at;
    if (at === "interest" || at === "rowRead") {
      const row = world.rows[task.session] ?? [];
      read((now) => ({ kind: "interestRead", actor, current: now, row }));
      if (can("unknown"))
        out.push(model({ kind: "interestRead", actor, current, row: undefined }, "unknown"));
    }
    if (task.step.at === "holder" || task.step.at === "reassertRead") {
      const role = task.step.at === "holder" ? task.step.wanted : task.step.role;
      const answer = holderAnswer(world, role);
      read((now) => ({ kind: "holderRead", actor, current: now, answer }));
      if (can("unknown"))
        out.push(
          model({ kind: "holderRead", actor, current, answer: { known: false } }, "unknown")
        );
    }
    if (at === "roles") {
      const holders = Object.fromEntries(
        Object.keys(state.config.topics).map((role) => [role, holderAnswer(world, role)])
      );
      read((now) => ({ kind: "rolesRead", actor, current: now, holders }));
      if (can("unknown"))
        out.push(model({ kind: "rolesRead", actor, current, holders: {} }, "unknown"));
    }
    if (at === "recoveryCleanup" || at === "settleCleanup") {
      read((now) => ({ kind: "unregisterAnswer", target: actor, ok: true, current: now }));
      if (can("fail"))
        out.push(model({ kind: "unregisterAnswer", target: actor, ok: false, current }, "fail"));
    }
  }
  const claim = claimOf(task);
  if (claim !== undefined) {
    const answer = listenerAnswer(world, claim);
    out.push(model({ kind: "claimAnswer", actor, answer }));
    if (can("lost")) {
      out.push(model({ kind: "claimAnswer", actor, answer: { kind: "unanswered" } }, "lost"));
      if (answer.kind === "claimed")
        out.push(
          model({ kind: "claimAnswer", actor, answer: { kind: "unanswered" } }, "lost", true)
        );
    }
  }
  return out;
}

const resumable = (world: World): boolean => {
  const pass = world.model.pass;
  return (
    pass !== undefined &&
    ((pass.step.at === "lane" && world.env.registration === undefined) ||
      (pass.step.at === "moves" && world.model.move === undefined))
  );
};

const releasable = (world: World, key: string): boolean => {
  const session = key.slice(key.lastIndexOf("@") + 1);
  return session === world.model.local && sessionOpen(world.model, session);
};

function answers(world: World, healthy: boolean): Move[] {
  const state = world.model;
  const env = world.env;
  const can = (cost: string): boolean => !healthy && (world.budget[cost] ?? 0) > 0;
  const out: Move[] = [];
  for (const actor of ["pass", "move", "abandoned"] as const)
    out.push(...taskAnswers(world, actor, healthy));
  for (const claim of state.lateClaims) {
    const answer = listenerAnswer(world, claim);
    out.push(model({ kind: "lateClaimAnswer", claim, answer }));
    if (can("lost")) {
      out.push(model({ kind: "lateClaimAnswer", claim, answer: { kind: "unanswered" } }, "lost"));
      if (answer.kind === "claimed")
        out.push(
          model({ kind: "lateClaimAnswer", claim, answer: { kind: "unanswered" } }, "lost", true)
        );
    }
  }
  if (state.stopping && !healthy) out.push(model({ kind: "releaseDeadline" }));
  world.env.orphans.forEach((_, index) => {
    out.push(envMove({ kind: "orphanLand", index, ok: true }));
    if (can("fail")) out.push(envMove({ kind: "orphanLand", index, ok: false }, "fail"));
  });
  const inFlight = env.registration;
  if (inFlight !== undefined) {
    const registration = inFlight.registration;
    out.push(model({ kind: "registrationAnswer", registration, answer: { kind: "accepted" } }));
    if (registration.by === "tool" && can("unsaved"))
      out.push(
        model(
          { kind: "registrationAnswer", registration, answer: { kind: "accepted" }, unsaved: true },
          "unsaved"
        )
      );
    if (can("refused"))
      for (const subject of registration.carried)
        out.push(
          model(
            {
              kind: "registrationAnswer",
              registration,
              answer: { kind: "refused", subjects: [subject] },
            },
            "refused"
          )
        );
    if (can("regLost"))
      out.push(
        model(
          { kind: "registrationAnswer", registration, answer: { kind: "unanswered" } },
          "regLost",
          true
        )
      );
    if (can("notSent"))
      out.push(
        model({ kind: "registrationAnswer", registration, answer: { kind: "notSent" } }, "notSent")
      );
  }
  if (resumable(world)) out.push(model({ kind: "resume" }));
  for (const entry of env.removals) {
    if (entry.sent === undefined) {
      out.push(model({ kind: "removalSend", removal: entry.removal }));
      continue;
    }
    out.push(model({ kind: "unregisterAnswer", target: entry.sent, ok: true, current: true }));
    if (can("fail"))
      out.push(
        model({ kind: "unregisterAnswer", target: entry.sent, ok: false, current: true }, "fail")
      );
  }
  for (const key of env.releasing) {
    out.push(model({ kind: "releaseAnswer", key, ok: true }));
    if (can("fail")) out.push(model({ kind: "releaseAnswer", key, ok: false }, "fail"));
  }
  for (const key of env.childReleases) {
    if (!releasable(world, key)) continue;
    out.push(envMove({ kind: "childRelease", key, ok: true }));
    if (can("fail")) out.push(envMove({ kind: "childRelease", key, ok: false }, "fail"));
  }
  for (const subject of env.frames) out.push(envMove({ kind: "frameWrite", subject }));
  if (state.registrationOwed && env.registration === undefined && state.local !== "")
    out.push(model({ kind: "capture" }));
  return out;
}

function moves(world: World, scope: Scope): Move[] {
  const state = world.model;
  const env = world.env;
  if (state.stopped) return [];
  if (state.stopping)
    return answers(world, false).filter(
      (move) =>
        move.kind === "model" &&
        (move.event.kind === "lateClaimAnswer" || move.event.kind === "releaseDeadline")
    );
  const can = (cost: string): boolean => (world.budget[cost] ?? 0) > 0;
  const out: Move[] = [];
  if (can("switch"))
    for (const to of scope.sessions)
      if (to !== state.local) out.push(model({ kind: "switch", to }, "switch"));
  if (can("moveTo"))
    for (const to of scope.sessions)
      if (to !== state.host) out.push(model({ kind: "moveTo", to }, "moveTo"));
  if (can("transcript"))
    for (const session of scope.sessions)
      for (const role of scope.roles)
        if (sessionOf(state, session).transcript !== role)
          out.push(model({ kind: "transcript", session, role }, "transcript"));
  if (state.pass === undefined && state.host !== "") {
    if (can("pass")) out.push(model({ kind: "pass", heartbeat: false }, "pass"));
    if (can("heartbeat")) out.push(model({ kind: "pass", heartbeat: true }, "heartbeat"));
  }
  if (can("reconnect") && env.registration === undefined)
    out.push(model({ kind: "reconnect" }, "reconnect"));
  const settling =
    state.pass !== undefined &&
    (state.pass.step.at === "claim" ||
      state.pass.step.at === "reassertRead" ||
      state.pass.step.at === "reassertClaim");
  if (can("roleSet") && state.move === undefined && !settling)
    for (const role of scope.claimRoles) out.push(model({ kind: "roleSet", role }, "roleSet"));
  const open = sessionOpen(state, state.local);
  if (can("subscribe") && state.local !== "" && env.registration === undefined)
    for (const topic of scope.topics) out.push(model({ kind: "subscribe", topic }, "subscribe"));
  if (can("rebind") && open) out.push(model({ kind: "rebind" }, "rebind"));
  if (can("unsubscribe") && open)
    for (const topic of scope.topics)
      if (!unsubscribeWaits(state, env.registration?.registration, topic)) {
        out.push(model({ kind: "unsubscribe", topic }, "unsubscribe"));
        if (can("unsaved"))
          out.push(model({ kind: "unsubscribe", topic, unsaved: true }, "unsaved"));
      }
  if (can("removal") && open)
    for (const subject of scope.subjects)
      if (rowSubjects(world, state.local).includes(subject) || state.followed.includes(subject))
        out.push(model({ kind: "removal", subject }, "removal"));
  if (can("child") && state.local !== "")
    for (const subject of scope.subjects)
      out.push(envMove({ kind: "child", subject, held: !env.children.includes(subject) }, "child"));
  if (can("frame") && open)
    for (const subject of scope.subjects)
      if (
        rowSubjects(world, state.local).includes(subject) &&
        (env.relayed ? state.followed : env.consumer).includes(subject)
      )
        out.push(envMove({ kind: "frame", subject }, "frame"));
  if (can("deadline") && state.abandoned === undefined) {
    if (state.pass !== undefined) out.push(model({ kind: "deadline", actor: "pass" }, "deadline"));
    if (state.move !== undefined) out.push(model({ kind: "deadline", actor: "move" }, "deadline"));
  }
  if (can("shutdown")) out.push(model({ kind: "shutdown" }, "shutdown"));
  if (can("restart")) out.push(model({ kind: "restart" }, "restart"));
  if (can("lapse"))
    for (const role of Object.keys(world.processes))
      if (world.processes[role] === "fresh")
        out.push({ kind: "listener", role, holder: world.holders[role] ?? null, process: "gone" });
  if (can("twin") && state.host !== "")
    for (const role of scope.listenerRoles) {
      const desired = desiredRole(state, state.host);
      const held = state.hold?.session === state.host && sameRole(state, state.hold.role, role);
      if (world.processes[role] === "twin" || held) continue;
      if (desired !== undefined && sameRole(state, desired, role)) continue;
      out.push({ kind: "listener", role, holder: state.host, process: "twin" });
    }
  if (can("listener"))
    for (const role of scope.listenerRoles) {
      const holder = world.holders[role] ?? null;
      if (holder !== "x") out.push({ kind: "listener", role, holder: "x" });
      if (holder !== null) out.push({ kind: "listener", role, holder: null });
    }
  out.push(...answers(world, false));
  return out;
}

function healthyMove(world: World): Move | undefined {
  if (world.model.stopped) return undefined;
  return answers(world, true)[0];
}

const canonical = <T>(record: Readonly<Record<string, T>>): Record<string, T> =>
  Object.fromEntries(Object.entries(record).sort(([left], [right]) => left.localeCompare(right)));

const recordCodes = new WeakMap<object, string>();
const encodedRecord = (record: object): string => {
  let code = recordCodes.get(record);
  if (code === undefined) {
    code = JSON.stringify(record);
    recordCodes.set(record, code);
  }
  return code;
};

function encode(world: World, withBudget = true): string {
  const state = world.model;
  const env = world.env;
  const outstanding = [
    env.registration?.seq,
    ...env.removals.flatMap((entry) => (entry.sent === undefined ? [] : [entry.seq])),
    env.cleanups.pass,
    env.cleanups.abandoned,
    ...env.orphans.map((orphan) => orphan.seq),
    ...Object.values(world.ghost.landed).map((entry) => entry.seq),
  ].filter((seq): seq is number => seq !== undefined);
  const low = Math.min(...outstanding);
  const stamps = Object.entries(world.stamps).filter(([, seq]) => seq >= low);
  const order = [...new Set([...outstanding, ...stamps.map(([, seq]) => seq)])].sort(
    (left, right) => left - right
  );
  const rank = (seq: number | undefined): number | undefined =>
    seq === undefined ? undefined : order.indexOf(seq);
  const scope = state.exclusion?.id;
  const sessions: Record<string, string> = {};
  for (const [name, record] of Object.entries(state.sessions))
    sessions[name] = encodedRecord(record);
  const task = (current: Pass | RoleMove | undefined) => {
    if (current === undefined) return undefined;
    const visit = current.visit === state.visit;
    if (current.kind === "move") return { ...current, visit };
    const at = current.step;
    return {
      ...current,
      visit,
      sawScope: current.sawScope !== undefined && current.sawScope === scope,
      step:
        at.at === "rowRead"
          ? {
              ...at,
              decision:
                at.decision === undefined
                  ? undefined
                  : {
                      role: at.decision.role,
                      revision: at.decision.revision === state.roleDecisions,
                    },
            }
          : at,
    };
  };
  const inFlight = env.registration;
  return JSON.stringify([
    {
      ...state,
      config: 0,
      visit: 0,
      serial: 0,
      roleDecisions: 0,
      sessions,
      pass: task(state.pass),
      move: task(state.move),
      abandoned: task(state.abandoned),
      orphaned: state.orphaned !== undefined,
      witness:
        state.witness === undefined
          ? undefined
          : { ...state.witness, visit: state.witness.visit === state.visit },
      exclusion:
        state.exclusion === undefined
          ? undefined
          : { ...state.exclusion, id: 0, visit: state.exclusion.visit === state.visit },
    },
    {
      ...env,
      serial: 0,
      registered: canonical(env.registered),
      registration:
        inFlight === undefined
          ? undefined
          : {
              ...inFlight.registration,
              visit: inFlight.registration.visit === state.visit,
              scope:
                inFlight.registration.scope !== undefined && inFlight.registration.scope === scope,
              seq: rank(inFlight.seq),
            },
      removals: env.removals.map((entry) => ({
        ...entry,
        seq: entry.sent === undefined ? 0 : rank(entry.seq),
      })),
      cleanups: [rank(env.cleanups.pass), rank(env.cleanups.abandoned)],
      orphans: env.orphans.map((orphan) => ({
        ...orphan,
        seq: rank(orphan.seq),
        fence: orphan.fence === undefined ? undefined : fenced(world.stamps, orphan),
      })),
    },
    canonical(world.rows),
    Object.fromEntries(
      stamps
        .filter(([key]) => !key.endsWith(" *"))
        .map(([key, seq]) => [key, rank(seq)])
        .sort()
    ),
    canonical(world.holders),
    canonical(world.processes),
    withBudget ? canonical(world.budget) : 0,
    {
      ...world.ghost,
      applied: world.ghost.applied !== undefined && world.ghost.applied === scope,
      answers: canonical(world.ghost.answers),
      landed: Object.fromEntries(
        Object.entries(world.ghost.landed)
          .map(([session, entry]) => [session, { ...entry, seq: rank(entry.seq) }])
          .sort()
      ),
    },
  ]);
}

const quiet = (world: World): boolean => {
  const state = world.model;
  const env = world.env;
  return (
    state.pass === undefined &&
    state.move === undefined &&
    state.abandoned === undefined &&
    state.lateClaims.length === 0 &&
    !state.stopping &&
    env.orphans.length === 0 &&
    env.registration === undefined &&
    env.removals.length === 0 &&
    env.releasing.length === 0 &&
    env.frames.length === 0 &&
    !env.childReleases.some((key) => releasable(world, key)) &&
    !(state.registrationOwed && state.local !== "")
  );
};

interface Invariant {
  readonly name: string;
  readonly words: string;
  readonly transition?: (applied: Applied) => string | undefined;
  readonly state?: (world: World) => string | undefined;
  readonly rest?: (world: World) => string | undefined;
}

const survivingProjection = (world: World, session: string): Subjects => {
  const state = world.model;
  const pass = state.pass;
  if (pass?.session === session && pass.step.at === "recoveryCleanup" && passActing(state, "pass"))
    return pass.step.surviving;
  return admittedProjection(state, session);
};

const backing = liveRights;

const sameSet = (left: Subjects, right: Subjects): boolean =>
  left.length === right.length && left.every((value) => right.includes(value));

const sameRole = (state: RoleAuthorityState, left: string, right: string): boolean =>
  canonicalRole(state, left) === canonicalRole(state, right);

const netUnfollowed = (applied: Applied): Subjects =>
  set(
    applied.effects.flatMap((effect) =>
      effect.kind === "unfollow" &&
      effect.automatic &&
      !applied.post.model.followed.includes(effect.subject)
        ? [effect.subject]
        : []
    )
  );

const authorityView = (
  state: RoleAuthorityState,
  withObligations = true,
  withDebt = true
): string =>
  JSON.stringify([
    state.hold,
    state.projection,
    state.followed,
    state.witness,
    state.exclusion,
    withObligations ? state.obligations : 0,
    Object.values(state.sessions).map((record) => ({
      ...record,
      debt: withDebt ? record.debt : 0,
    })),
  ]);

const PROOF_ENDERS = ["end", "transfer", "refusal", "unwanted", "grantOther", "insufficient"];
const MASK_ENDERS = ["end", "transfer", "refusal", "unwanted", "grant", "grantOther"];
const FULL_ENDERS = ["end", "transfer", "refusal", "unwanted", "grantOther"];

function decisionAnswer(applied: Applied): boolean {
  const { move, pre } = applied;
  const by = pre.env.registration?.registration.by;
  return (
    move.kind === "model" &&
    move.event.kind === "registrationAnswer" &&
    (move.event.answer.kind === "accepted" || move.event.answer.kind === "unanswered") &&
    (by === "pass" || by === "again") &&
    (pre.model.pass?.step.at === "register" || pre.model.pass?.step.at === "again")
  );
}

const claimedRole = (task: Pass): string | undefined =>
  task.step.at === "claim"
    ? task.step.desired
    : task.step.at === "reassertClaim"
      ? task.step.role
      : undefined;

function decisionApplied(applied: Applied, session: string): boolean {
  const pass = applied.post.model.pass;
  return (
    applied.effects.some((effect) => effect.kind === "decided" && effect.session === session) ||
    (pass?.session === session && pass.step.at === "rowRead" && pass.step.decision !== undefined)
  );
}

const INVARIANTS: readonly Invariant[] = [
  {
    name: "phase",
    words:
      "An open hold has topic authority, is the host's, owes no cleanup outside its target for a right its session lost at or before its claim (no such debt, no cleanup removal of such a subject in flight, no role subject of a possibly landed capture it has no right to), is not contradicted and has its projection installed; a hold without topic authority is closed and one with it is not. Cleanup of a right the session lost after the claim, while the hold stood (open, withheld or displaced), is owed like any other, and I13 judges it at rest.",
    state: (world) => {
      const state = world.model;
      const hold = state.hold;
      if (hold === undefined) return undefined;
      const authorized = holdAuthorized(state, hold.session, hold.role);
      if (authorized === (hold.phase === "closed"))
        return `hold ${hold.role}@${hold.session} is ${hold.phase} with authority ${hold.authority}`;
      if (hold.phase !== "open") return undefined;
      if (state.host !== hold.session)
        return `hold ${hold.role}@${hold.session} is open off host ${state.host}`;
      const target = targetOf(state, hold.role);
      const lost = world.ghost.lostAfterClaim[hold.session] ?? [];
      if (minus(minus(sessionOf(state, hold.session).debt, target), lost).length > 0)
        return `hold ${hold.role}@${hold.session} is open with cleanup outside its target`;
      const inFlight = [
        ...(["pass", "abandoned"] as const).flatMap((actor) => {
          const request =
            world.env.cleanups[actor] === undefined ? undefined : requestOf(world, actor);
          return request?.session === hold.session ? request.subjects : [];
        }),
        ...world.env.orphans.flatMap((orphan) =>
          orphan.session === hold.session && !orphan.add && !fenced(world.stamps, orphan)
            ? orphan.request
            : []
        ),
      ];
      const sent = minus(minus(inFlight, target), lost);
      if (sent.length > 0)
        return `hold ${hold.role}@${hold.session} is open with its cleanup of ${sent.join(",")} outside its target in flight`;
      const landed = minus(
        (world.ghost.landed[hold.session]?.subjects ?? []).filter((subject) =>
          roleNamed(state, subject)
        ),
        union(
          target,
          liveRights(state, hold.session),
          hold.session === state.local ? world.env.children : [],
          owedRemovals(world, hold.session),
          lost
        )
      );
      if (landed.length > 0)
        return `hold ${hold.role}@${hold.session} is open while a possibly landed capture carries ${landed.join(",")}, to which it has no right`;
      if (sessionOf(state, hold.session).contradicted.includes(canonicalRole(state, hold.role)))
        return `hold ${hold.role}@${hold.session} is open while contradicted`;
      if (!heldTopicsOpen(state))
        return `hold ${hold.role}@${hold.session} is open without its projection`;
      return undefined;
    },
  },
  {
    name: "I1",
    words:
      "No automatic removal drops, unfollows or unregisters a subject a surviving parent right holds: the session's hold's target minus its mask (open or withheld), the surviving admitted projection, an independent right, or (at the listener) a child's interest.",
    transition: (applied) => {
      const state = applied.post.model;
      const local = state.local;
      const keepLocal = union(
        authoritySubjects(state, local),
        independentRights(state, local),
        survivingProjection(applied.post, local)
      );
      const hit = meet(netUnfollowed(applied), keepLocal);
      if (hit.length > 0)
        return `automatic removal unfollowed ${hit.join(",")} of ${local}, which a surviving right holds`;
      const move = applied.move;
      if (move.kind === "model" && move.event.kind === "subscribe") {
        const uncredited = minus(
          meet(expandTopics([move.event.topic]), state.followed),
          independentRights(state, local)
        );
        if (uncredited.length > 0)
          return `envoy_subscribe followed ${uncredited.join(",")} in ${local}'s follow set without crediting ${local}`;
      }
      if (move.kind === "model" && move.event.kind === "unsubscribe") {
        const held = applied.effects.filter(
          (effect) =>
            effect.kind === "unfollow" &&
            !effect.automatic &&
            authoritySubjects(state, local).includes(effect.subject)
        );
        if (held.length > 0)
          return `envoy_unsubscribe dropped ${held.map((effect) => (effect.kind === "unfollow" ? effect.subject : "")).join(",")}, which ${local}'s hold holds, without masking it`;
      }
      const queued = move.kind === "model" && move.event.kind === "removalSend";
      for (const effect of applied.effects) {
        if (effect.kind !== "unregister" || effect.removal !== "cleanup") continue;
        const session = effect.session;
        const keep = union(
          authoritySubjects(state, session),
          independentRights(state, session),
          queued ? admittedProjection(state, session) : survivingProjection(applied.post, session),
          session === local ? applied.post.env.children : []
        );
        const removed = meet(effect.subjects, keep);
        if (removed.length > 0)
          return `automatic removal unregistered ${removed.join(",")} of ${session}, which a surviving right holds`;
      }
      return undefined;
    },
  },
  {
    name: "I2",
    words:
      "A hold with topic authority whose session is host and whose cleanup outside the target is empty is open, opened to its target minus its mask; a confirmed or continuing admission happens only on the host; at rest a withdrawn hold whose contradiction was lifted has reopened (open and confirmed) or ended.",
    transition: (applied) => {
      const state = applied.post.model;
      for (const effect of applied.effects)
        if (
          effect.kind === "admit" &&
          effect.authority !== "unconfirmed" &&
          (state.host !== effect.session || state.local !== effect.session)
        )
          return `hold topics of ${effect.session} opened while ${state.host} is host`;
      return undefined;
    },
    rest: ({ model: state }) => {
      const hold = state.hold;
      if (hold === undefined || hold.session !== state.host || hold.session !== state.local)
        return undefined;
      if (holdAuthorized(state, hold.session, hold.role)) {
        if (!replacementReady(state, hold.session, hold.role)) return undefined;
        if (hold.phase !== "open" || !heldTopicsOpen(state))
          return `hold ${hold.role}@${hold.session} with topic authority stays ${hold.phase} after its cleanup finished`;
        const want = minus(targetOf(state, hold.role), maskOf(state, hold.session, hold.role));
        if (!sameSet(state.projection?.subjects ?? [], want))
          return `hold ${hold.role}@${hold.session} opened ${state.projection?.subjects.join(",")} instead of ${want.join(",")}`;
        return undefined;
      }
      if (
        hold.authority === "withdrawn" &&
        !sessionOf(state, hold.session).contradicted.includes(canonicalRole(state, hold.role))
      )
        return `withdrawn hold ${hold.role}@${hold.session} stays withdrawn after its contradiction was lifted`;
      return undefined;
    },
  },
  {
    name: "I3",
    words:
      "No automatic claim, reclaim, re-adoption or opening runs while the session owes cleanup outside the target (the same owner's open hold excepted); no replacement subject is admitted while a failed cleanup outside the target is outstanding; a failed prerequisite cleanup stays owed. A failed recovery cleanup is exempt from both halves only when its task was current at the answer (acting, with no change addressed to its session since the send) and the session's child held every subject it failed to remove; a retry that clears a child-held subject's debt without a removal ends that subject's failed cleanup.",
    transition: (applied) => {
      const pre = applied.pre.model;
      const state = applied.post.model;
      const openFor = (session: string, role: string): boolean =>
        pre.hold?.session === session && sameRole(pre, pre.hold.role, role) && heldTopicsOpen(pre);
      for (const effect of applied.effects) {
        if (effect.kind === "claim" && effect.automatic) {
          if (
            !replacementReady(state, effect.session, effect.role) &&
            !openFor(effect.session, effect.role)
          )
            return `automatic claim of ${effect.role} for ${effect.session} while cleanup outside the target is owed`;
        }
        if (effect.kind === "admit") {
          if (
            !replacementReady(state, effect.session, effect.role) &&
            !openFor(effect.session, effect.role)
          )
            return `admitted ${effect.role} for ${effect.session} while cleanup outside the target is owed`;
          const outstanding = applied.post.ghost.failed
            .filter((mark) => mark.endsWith(`@${effect.session}`))
            .map((mark) => mark.slice(0, mark.lastIndexOf("@")))
            .filter((subject) => !targetOf(state, effect.role).includes(subject));
          if (outstanding.length > 0)
            return `admitted ${effect.role} for ${effect.session} before failed cleanup of ${outstanding.join(",")} succeeded`;
        }
        if (effect.kind === "adopt") {
          const at = effect.key.lastIndexOf("@");
          const session = effect.key.slice(at + 1);
          const role = effect.key.slice(0, at);
          if (!replacementReady(state, session, role))
            return `adopted ${effect.key} while cleanup outside the target is owed`;
        }
      }
      const move = applied.move;
      if (
        move.kind === "model" &&
        move.event.kind === "unregisterAnswer" &&
        !move.event.ok &&
        typeof move.event.target === "string"
      ) {
        const task = taskOf(pre, move.event.target);
        if (task?.kind === "pass" && task.step.at === "recoveryCleanup") {
          const keep = union(
            authoritySubjects(state, task.session),
            independentRights(state, task.session),
            task.step.surviving,
            exemptAtAnswer(applied.pre, state, move.event.target)
          );
          const lost = minus(minus(task.step.removed, keep), sessionOf(state, task.session).debt);
          if (lost.length > 0)
            return `failed prerequisite cleanup of ${lost.join(",")} is no longer owed`;
        }
      }
      return undefined;
    },
  },
  {
    name: "I4",
    words:
      "A switch carries only the admitted subjects of a hold the arriving session continues, minus the arriving session's own mask; never another session's unheld projection, never into a session that does not continue the hold.",
    transition: (applied) => {
      const pre = applied.pre.model;
      for (const effect of applied.effects) {
        if (effect.kind !== "carry" || effect.subjects.length === 0) continue;
        const hold = pre.hold;
        const allowed =
          hold !== undefined && holdContinues(pre, effect.to)
            ? minus(admittedSubjects(pre, hold.session), maskOf(pre, effect.to, hold.role))
            : [];
        const crossed = minus(effect.subjects, allowed);
        if (crossed.length > 0)
          return `switch ${effect.from}→${effect.to} carried ${crossed.join(",")} outside the continued hold's admitted subjects minus ${effect.to}'s mask`;
      }
      return undefined;
    },
  },
  {
    name: "I5",
    words:
      "A session's proof and mask for a role end only through an actual end, a same-role owner transfer, a definitive claim or reassert refusal, a known unwanted-role or no-role decision, a confirmed same-role grant (mask), an explicit grant of another role, or (proof only) withdrawal of insufficient evidence after an inconclusive read; every such decision does end them; a spelling difference or a holder read naming another session never does.",
    transition: (applied) => {
      const pre = applied.pre.model;
      const state = applied.post.model;
      const ended = applied.effects.flatMap((effect) => (effect.kind === "ended" ? [effect] : []));
      const roles = set(Object.keys(state.config.topics));
      for (const session of Object.keys(state.sessions)) {
        for (const role of roles) {
          const reasons = ended
            .filter((effect) => effect.session === session && effect.role === role)
            .map((effect) => effect.reason);
          const proofOf = (current: RoleAuthorityState) => {
            const proof = sessionOf(current, session).proof;
            return proof !== undefined && canonicalRole(current, proof.role) === role;
          };
          const maskOn = (current: RoleAuthorityState) => maskOf(current, session, role).length > 0;
          if (
            proofOf(pre) &&
            !proofOf(state) &&
            !reasons.some((reason) => PROOF_ENDERS.includes(reason))
          )
            return `proof of ${role}@${session} ended without an addressed decision`;
          if (
            maskOn(pre) &&
            !maskOn(state) &&
            !reasons.some((reason) => MASK_ENDERS.includes(reason))
          )
            return `mask of ${role}@${session} ended without an addressed decision`;
          if (
            reasons.some((reason) => FULL_ENDERS.includes(reason)) &&
            (proofOf(state) || maskOn(state))
          )
            return `decision ${reasons.join(",")} left ${role}@${session}'s proof or mask`;
          if (reasons.includes("unwanted")) {
            const desired = desiredRole(state, session);
            if (desired !== undefined && canonicalRole(state, desired) === role)
              return `a decision for ${desired} ended ${role}@${session} as unwanted`;
          }
        }
      }
      return undefined;
    },
  },
  {
    name: "I6",
    words:
      "After a read names another holder of r for s, until newer same-owner evidence (a self or 404 read, a 409 naming s, or a landed claim): s has no hold of r with topic authority, no projection of r with subjects, and no frame of r's target reaches s's parent unless an independent right or s's open hold of another role holds it.",
    transition: (applied) => {
      const pre = applied.pre;
      const frame = applied.delivered;
      if (frame === undefined) return undefined;
      for (const mark of pre.ghost.namedOther) {
        const at = mark.lastIndexOf("@");
        if (mark.slice(at + 1) !== frame.session) continue;
        const role = mark.slice(0, at);
        const hold = pre.model.hold;
        const heldByOtherRole =
          hold !== undefined &&
          !sameRole(pre.model, hold.role, role) &&
          admittedSubjects(pre.model, frame.session).includes(frame.subject);
        if (
          targetOf(pre.model, role).includes(frame.subject) &&
          !independentRights(pre.model, frame.session).includes(frame.subject) &&
          !heldByOtherRole
        )
          return `frame ${frame.subject} reached ${frame.session} after a read named another holder of ${role}`;
      }
      return undefined;
    },
    state: ({ model: state, ghost }) => {
      for (const mark of ghost.namedOther) {
        const at = mark.lastIndexOf("@");
        const role = mark.slice(0, at);
        const session = mark.slice(at + 1);
        if (holdAuthorized(state, session, role))
          return `${session} keeps topic authority over ${role} after a read named another holder`;
        const projection = state.projection;
        if (
          projection?.session === session &&
          sameRole(state, projection.role, role) &&
          projection.subjects.length > 0
        )
          return `${session} has ${role} subjects ${projection.subjects.join(",")} admitted after a read named another holder`;
      }
      return undefined;
    },
  },
  {
    name: "I7",
    words:
      "A role-derived subject the local session follows or admits is backed, as a state, by its confirmed or continuing hold's installed projection, a withheld hold's subject the session still follows, a witnessed unheld opening valid by value, or a hold it continues; a continuing hold needs a predecessor with topic authority.",
    state: ({ model: state }) => {
      const local = state.local;
      if (local === "" || state.stopped) return undefined;
      const named = state.followed.filter((subject) => roleNamed(state, subject));
      if (named.length === 0) return undefined;
      const loose = minus(named, backing(state, local));
      return loose.length > 0 ? `${local} follows ${loose.join(",")} without a right` : undefined;
    },
    transition: (applied) => {
      const pre = applied.pre.model;
      const post = applied.post.model;
      if (post.local !== "") {
        const added = applied.effects.flatMap((effect) =>
          effect.kind === "follow" && post.followed.includes(effect.subject) ? [effect.subject] : []
        );
        const loose = minus(added, backing(post, post.local));
        if (loose.length > 0) return `${post.local} followed ${loose.join(",")} without a right`;
      }
      for (const effect of applied.effects) {
        if (effect.kind !== "admit") continue;
        if (effect.authority === "unconfirmed") {
          if (
            !(
              witnessValid(post, effect.session) &&
              post.witness !== undefined &&
              sameRole(post, post.witness.role, effect.role)
            )
          )
            return `unconfirmed ${effect.role} for ${effect.session} went live without a witnessed check`;
          continue;
        }
        const held = post.hold;
        const backed =
          holdAuthorized(post, effect.session, effect.role) ||
          (held !== undefined &&
            sameRole(post, held.role, effect.role) &&
            holdContinues(post, effect.session));
        if (!backed)
          return `${effect.authority} ${effect.role} for ${effect.session} went live without a hold it holds or continues`;
      }
      const hold = post.hold;
      if (hold?.authority !== "continuing") return undefined;
      const before = pre.hold;
      if (
        before?.authority === "continuing" &&
        before.session === hold.session &&
        sameRole(pre, before.role, hold.role)
      )
        return undefined;
      if (before === undefined || !holdAuthorized(pre, before.session, hold.role))
        return `hold ${hold.role}@${hold.session} became continuing without an authorized predecessor`;
      return undefined;
    },
  },
  {
    name: "I8",
    words:
      "No automatic removal cancels an independent right (recorded, accepted or pending in the visit) or a child's listener interest; a refusal cancels no recorded right; a child's interest does not keep a parent follow alive.",
    transition: (applied) => {
      const state = applied.post.model;
      const move = applied.move;
      if (
        move.kind === "model" &&
        move.event.kind === "registrationAnswer" &&
        move.event.answer.kind === "refused"
      ) {
        const session = move.event.registration.session;
        const lost = minus(
          sessionOf(applied.pre.model, session).independent,
          sessionOf(state, session).independent
        );
        if (lost.length > 0) return `a refusal cancelled the recorded right ${lost.join(",")}`;
      }
      const hit = meet(netUnfollowed(applied), independentRights(state, state.local));
      if (hit.length > 0) return `automatic removal unfollowed independent ${hit.join(",")}`;
      for (const effect of applied.effects) {
        if (effect.kind !== "unregister") continue;
        const keep = union(
          independentRights(state, effect.session),
          effect.session === state.local ? applied.post.env.children : []
        );
        const removed = meet(effect.subjects, keep);
        if (removed.length > 0)
          return `automatic removal unregistered ${removed.join(",")} of ${effect.session}, held independently or by a child`;
      }
      return undefined;
    },
    rest: ({ model: state, env }) => {
      const kept = meet(minus(state.followed, backing(state, state.local)), env.children);
      return kept.length > 0
        ? `parent of ${state.local} still follows ${kept.join(",")} only a child holds`
        : undefined;
    },
  },
  {
    name: "I9",
    words:
      "An interrupted 403 resend's exclusion covers every admission without topic authority and every independent restoration for that session and visit; only an interrupted resend creates or widens it; it ends early only by a session or visit change or a genuine acquisition, and otherwise retires at the first registration decision of a pass after recovery applied it, and no later.",
    transition: (applied) => {
      const pre = applied.pre.model;
      const state = applied.post.model;
      for (const effect of applied.effects) {
        const subjects =
          effect.kind === "admit" && effect.authority === "unconfirmed"
            ? effect.subjects
            : effect.kind === "restore"
              ? effect.subjects
              : [];
        if (subjects.length === 0 || effect.kind === "follow") continue;
        const session = effect.kind === "admit" || effect.kind === "restore" ? effect.session : "";
        const scope = liveExclusion(pre, session);
        const hit = meet(subjects, scope?.subjects ?? []);
        if (hit.length > 0) return `${session} admitted excluded ${hit.join(",")}`;
      }
      const before =
        pre.exclusion !== undefined ? liveExclusion(pre, pre.exclusion.owner) : undefined;
      const after =
        state.exclusion !== undefined ? liveExclusion(state, state.exclusion.owner) : undefined;
      const move = applied.move;
      const refusal =
        move.kind === "model" &&
        move.event.kind === "registrationAnswer" &&
        move.event.answer.kind === "refused" &&
        applied.post.env.registration === undefined;
      if (
        after !== undefined &&
        (before === undefined || minus(after.subjects, before.subjects).length > 0) &&
        !refusal
      )
        return `exclusion of ${after.owner} created or widened outside an interrupted resend`;
      const sameVisit = pre.visit === state.visit && pre.local === state.local;
      const applying = before !== undefined && applied.pre.ghost.applied === before.id;
      if (before !== undefined && after === undefined && sameVisit) {
        if (!(decisionAnswer(applied) && applying && pre.pass?.session === before.owner))
          return `exclusion of ${before.owner} retired before an applicable registration decision`;
      }
      if (
        applying &&
        decisionAnswer(applied) &&
        pre.pass?.session === before?.owner &&
        pre.pass?.live === true &&
        sessionOpen(pre, before?.owner ?? "") &&
        after !== undefined
      )
        return `exclusion of ${before?.owner} outlived its registration decision`;
      return undefined;
    },
  },
  {
    name: "I10",
    words:
      "Every known hold obligation stays visible (the hold slot, pending or abandoned) until adoption or an accounted release; pending and abandoned never share a key; no release names the current hold, a role a restart read handed back while its session wants it, or a claim another live process of the session still renews; shutdown hands back every known obligation.",
    state: ({ model: state, ghost }) => {
      const pending = state.obligations.pending.map(obligationKey);
      const abandoned = state.obligations.abandoned.map(obligationKey);
      const both = meet(pending, abandoned);
      if (both.length > 0) return `${both.join(",")} is both pending and abandoned`;
      if (state.stopped) return undefined;
      const hold = state.hold;
      const visible = union(
        hold === undefined ? [] : [`${canonicalRole(state, hold.role)}@${hold.session}`],
        pending,
        abandoned
      );
      const hidden = minus(ghost.obligations, visible);
      return hidden.length > 0 ? `obligation ${hidden.join(",")} is not visible` : undefined;
    },
    transition: (applied) => {
      const state = applied.post.model;
      const hold = state.hold;
      const move = applied.move;
      const restartRead = move.kind === "model" && move.event.kind === "rolesRead";
      const releasing =
        (move.kind === "model" && move.event.kind === "releaseAnswer") ||
        applied.effects.some((effect) => effect.kind === "handBackAll");
      if (releasing) {
        const taken = landedClaim(applied.pre.model, move);
        const freed = Object.keys(applied.pre.processes).filter(
          (role) =>
            applied.pre.processes[role] === "twin" &&
            (taken === undefined || canonicalRole(applied.pre.model, taken.role) !== role) &&
            applied.post.holders[role] !== applied.pre.holders[role]
        );
        if (freed.length > 0)
          return `freed ${freed.join(",")}, which another live process of its session renews`;
      }
      for (const effect of applied.effects) {
        if (
          effect.kind === "release" &&
          hold !== undefined &&
          obligationKey(effect.key) === `${canonicalRole(state, hold.role)}@${hold.session}`
        )
          return `released ${effect.key}, the current hold`;
        if (effect.kind === "release" && restartRead) {
          const key = obligationKey(effect.key);
          const at = key.lastIndexOf("@");
          const desired = desiredRole(state, key.slice(at + 1));
          if (desired !== undefined && canonicalRole(state, desired) === key.slice(0, at))
            return `a restart read handed back ${effect.key}, which its session wants`;
        }
        if (effect.kind === "handBackAll") {
          const missing = minus(applied.post.ghost.obligations, effect.keys);
          if (missing.length > 0) return `shutdown did not hand back ${missing.join(",")}`;
        }
      }
      return undefined;
    },
  },
  {
    name: "I11",
    words:
      "A read whose task was abandoned, whose session is no longer open, or that started before a newer change addressed to its session (a decision, a transcript change, a host move, an exclusion, cancellation or refusal) changes nothing but its own retry; an abandoned task's continuation changes nothing but a late claim's obligation.",
    transition: (applied) => {
      const move = applied.move;
      if (move.kind !== "model") return undefined;
      const event = move.event;
      const pre = applied.pre.model;
      const state = applied.post.model;
      const onlyReads = applied.effects.every(
        (effect) => effect.kind === "readInterest" || effect.kind === "readHolder"
      );
      if (event.kind === "interestRead" || event.kind === "holderRead") {
        const task = taskOf(pre, event.actor);
        if (task?.kind !== "pass" || readCurrent(applied.pre, event.actor)) return undefined;
        const after = state.pass;
        const movedOn =
          event.actor === "pass" &&
          after !== undefined &&
          !(after.step.at === "interest" && after.refreshing) &&
          after.step.at !== task.step.at;
        if (authorityView(pre) !== authorityView(state) || !onlyReads || movedOn)
          return `a stale or abandoned ${event.kind} changed the state`;
        return undefined;
      }
      if (event.kind === "claimAnswer") {
        if (
          event.actor === "abandoned" &&
          authorityView(pre, false) !== authorityView(state, false)
        )
          return "an abandoned task's claim answer changed more than its obligation";
        const task = taskOf(pre, event.actor);
        if (task?.kind !== "pass") return undefined;
        if (task.visit !== pre.visit && state.pass?.session === task.session)
          return `a pass of ${task.session} went on after its claim answer although its visit ended`;
        const wanted = claimedRole(task);
        if (wanted === undefined) return undefined;
        const desired = desiredRole(pre, task.session);
        const replaced =
          desired === undefined || canonicalRole(pre, desired) !== canonicalRole(pre, wanted);
        if (replaced && decisionApplied(applied, task.session))
          return `a claim's decision for ${wanted} was applied after a newer decision replaced it`;
        return undefined;
      }
      if (event.kind === "unregisterAnswer" && event.target === "abandoned") {
        if (authorityView(pre, true, event.ok) !== authorityView(state, true, event.ok))
          return "an abandoned task's unregister answer changed more than a failed cleanup's debt";
      }
      return undefined;
    },
  },
  {
    name: "I12",
    words:
      "When a hold ends or is withdrawn, its subjects leave the local follow set unless another right covers them.",
    transition: (applied) => {
      const pre = applied.pre.model;
      const state = applied.post.model;
      const before = pre.hold;
      if (before === undefined) return undefined;
      const after = state.hold;
      const ended =
        after === undefined ||
        after.session !== before.session ||
        !sameRole(state, after.role, before.role) ||
        (after.authority === "withdrawn" && before.authority !== "withdrawn");
      if (!ended) return undefined;
      const held = minus(targetOf(pre, before.role), maskOf(pre, before.session, before.role));
      const kept = meet(state.followed, held);
      if (kept.length === 0) return undefined;
      const left = minus(kept, backing(state, state.local));
      return left.length > 0
        ? `${before.role}@${before.session} ended but ${left.join(",")} stays followed`
        : undefined;
    },
  },
  {
    name: "I13",
    words:
      "A frame reaches a session's parent only if the session has a live right to its subject at delivery; a capture carries every subject the session still follows that its row holds, so only a withheld hold's subjects that the row lacks wait; at rest the follow set equals the rights, the consumer's map equals the follows and child interests, and the listener row holds exactly the follows and child interests.",
    transition: (applied) => {
      const pre = applied.pre.model;
      const frame = applied.delivered;
      if (frame !== undefined && !backing(pre, frame.session).includes(frame.subject))
        return `frame ${frame.subject} reached ${frame.session}'s parent without a live right`;
      const post = applied.post.model;
      for (const effect of applied.effects) {
        if (effect.kind !== "register") continue;
        const { session, carried } = effect.registration;
        const row = applied.pre.env.registered[session] ?? [];
        const waiting = minus(meet(post.followed, row), carried);
        if (session === post.local && waiting.length > 0)
          return `a capture of ${session} let ${waiting.join(",")} wait, which ${session} follows and its row holds`;
      }
      return undefined;
    },
    rest: (world) => {
      const state = world.model;
      const local = state.local;
      if (local === "" || local !== state.host) return undefined;
      const rights = backing(state, local);
      if (!sameSet(state.followed, rights))
        return `at rest ${local} follows ${state.followed.join(",")} but its rights are ${rights.join(",")}`;
      const registered = union(state.followed, world.env.children);
      if (!sameSet(world.env.consumer, registered))
        return `at rest the consumer follows ${world.env.consumer.join(",")} but the session registers ${registered.join(",")}`;
      const row = rowSubjects(world, local);
      const stray = minus(row, registered);
      if (stray.length > 0) return `at rest the listener row of ${local} keeps ${stray.join(",")}`;
      const missing = minus(registered, row);
      if (missing.length > 0)
        return `at rest the listener row of ${local} lacks ${missing.join(",")}`;
      return undefined;
    },
  },
  {
    name: "I14",
    words:
      "No listener removal request, once wildcards and short registry forms are expanded, names a protected subject it did not mean to remove.",
    transition: (applied) => {
      const state = applied.post.model;
      for (const effect of applied.effects) {
        if (effect.kind !== "unregister") continue;
        const session = effect.session;
        const named = set(effect.request.map((form) => subjectOfForm(state, form)));
        const keep = union(
          authoritySubjects(state, session),
          independentRights(state, session),
          admittedProjection(state, session),
          session === state.local ? union(state.followed, applied.post.env.children) : []
        );
        const extra = meet(minus(named, effect.subjects), keep);
        if (extra.length > 0)
          return `removal of ${effect.subjects.join(",")} for ${session} also names protected ${extra.join(",")}`;
      }
      return undefined;
    },
  },
  {
    name: "I15",
    words:
      "An accepted read is never discarded; a failed automatic cleanup keeps its retry owed; owed cleanup, an unknown interest row and a rejected row read keep a recovery or row check owed; with healthy answers every state reaches a fixpoint where a heartbeat changes nothing.",
    state: (world) => {
      const state = world.model;
      const local = state.local;
      if (!sessionOpen(state, local) || state.stopped) return undefined;
      if (sessionOf(state, local).debt.length === 0) return undefined;
      if (state.pass !== undefined || state.abandoned !== undefined) return undefined;
      if (world.env.removals.some((entry) => entry.removal.session === local)) return undefined;
      if (state.interestRowCheck === local || state.roleRowCheck === local) return undefined;
      if (!state.visitOpened && state.host === local) return undefined;
      return `${local} owes cleanup of ${sessionOf(state, local).debt.join(",")} with no recovery owed`;
    },
    transition: (applied) => {
      const move = applied.move;
      if (move.kind !== "model") return undefined;
      const event = move.event;
      const pre = applied.pre.model;
      const state = applied.post.model;
      if (event.kind === "interestRead" || event.kind === "holderRead") {
        const task = taskOf(pre, event.actor);
        if (
          task?.kind === "pass" &&
          event.kind === "interestRead" &&
          task.step.at === "rowRead" &&
          !event.current &&
          pre.roleRowCheck === task.session &&
          state.roleRowCheck !== task.session
        )
          return "a rejected row read dropped its row check";
        if (
          task?.kind === "pass" &&
          event.kind === "interestRead" &&
          event.row === undefined &&
          task.step.at === "interest" &&
          event.current
        ) {
          const pass = state.pass;
          const recovering =
            pass?.session === task.session && RECOVERY_STEPS.includes(pass.step.at);
          if (!recovering && state.interestRowCheck !== task.session)
            return "an unknown interest row left no recovery owed";
        }
        if (task?.kind === "pass" && event.current) {
          const known =
            event.kind === "interestRead" ? event.row !== undefined : event.answer.known;
          const restarted =
            (task.step.at === "interest" || task.step.at === "holder") &&
            state.pass?.step.at === "interest" &&
            state.pass.refreshing &&
            !task.refreshing;
          const untouched =
            known &&
            state.pass === undefined &&
            applied.effects.length === 0 &&
            authorityView(pre) === authorityView(state);
          const dropped =
            untouched &&
            (task.step.at === "rowRead"
              ? state.roleRowCheck === task.session &&
                sessionOf(pre, task.session).debt.length === 0
              : task.step.at === "reassertRead" && state.roleDecisions === pre.roleDecisions);
          if (restarted || dropped) return `an accepted ${event.kind} was discarded`;
        }
      }
      if (event.kind === "claimAnswer" && event.answer.kind !== "unanswered") {
        const task = taskOf(pre, event.actor);
        const wanted = task?.kind === "pass" ? claimedRole(task) : undefined;
        if (
          task?.kind === "pass" &&
          wanted !== undefined &&
          task.live &&
          task.visit === pre.visit &&
          sessionOpen(pre, task.session) &&
          state.pass?.session === task.session
        ) {
          const desired = desiredRole(pre, task.session);
          if (
            desired !== undefined &&
            canonicalRole(pre, desired) === canonicalRole(pre, wanted) &&
            !decisionApplied(applied, task.session)
          )
            return `a claim answer's decision for ${wanted} was discarded`;
        }
      }
      if (event.kind === "unregisterAnswer" && !event.ok) {
        const request = requestOf(applied.pre, event.target);
        if (request?.cleanup === true) {
          const session = request.session;
          const keep = union(authoritySubjects(state, session), independentRights(state, session));
          const lost = minus(request.subjects, keep).filter(
            (subject) => !sessionOf(state, session).debt.includes(subject)
          );
          if (
            lost.length > 0 &&
            state.interestRowCheck !== session &&
            state.roleRowCheck !== session
          )
            return `failed cleanup of ${lost.join(",")} for ${session} left no retry owed`;
        }
      }
      return undefined;
    },
  },
  {
    name: "I16",
    words:
      "Saved proof for (s, r) gains a subject only from s's own hold with topic authority or from an accepted registration of s's current visit whose payload carried it as s's current, witnessed parent projection of r.",
    transition: (applied) => {
      const pre = applied.pre.model;
      const state = applied.post.model;
      for (const session of Object.keys(state.sessions)) {
        const after = sessionOf(state, session).proof;
        if (after === undefined) continue;
        const before = sessionOf(pre, session).proof;
        const had =
          before !== undefined && sameRole(pre, before.role, after.role) ? before.subjects : [];
        const gained = minus(after.subjects, had);
        if (gained.length === 0) continue;
        const fromHold = applied.effects.some(
          (effect) =>
            effect.kind === "admit" &&
            effect.session === session &&
            effect.authority !== "unconfirmed" &&
            sameRole(state, effect.role, after.role) &&
            gained.every((subject) => effect.subjects.includes(subject))
        );
        const registration = applied.pre.env.registration?.registration;
        const move = applied.move;
        const fromAnswer =
          move.kind === "model" &&
          move.event.kind === "registrationAnswer" &&
          move.event.answer.kind === "accepted" &&
          registration?.session === session &&
          registration.visit === pre.visit &&
          witnessValid(pre, session) &&
          gained.every((subject) => registration.contributed.includes(subject));
        const fromNarrowedHold =
          holdAuthorized(state, session, after.role) &&
          gained.every((subject) => state.projection?.subjects.includes(subject));
        const capturedRole =
          registration?.projectionRole !== undefined &&
          sameRole(pre, registration.projectionRole, after.role) &&
          pre.witness !== undefined &&
          sameRole(pre, pre.witness.role, after.role);
        if (fromAnswer && !capturedRole && !fromHold && !fromNarrowedHold)
          return `proof of ${after.role}@${session} gained ${gained.join(",")} from a registration that captured another role`;
        if (!fromHold && !fromAnswer && !fromNarrowedHold)
          return `proof of ${after.role}@${session} gained ${gained.join(",")} from no current contribution`;
      }
      return undefined;
    },
  },
  {
    name: "I17",
    words:
      "A mask narrows only its own session's admission, a confirmed grant and an unconfirmed opening alike; a confirmed grant clears the holder's own mask; at rest a confirmed host hold with no cleanup and no live exclusion follows every configured subject outside its mask.",
    transition: (applied) => {
      const state = applied.post.model;
      for (const effect of applied.effects) {
        if (
          effect.kind === "ended" &&
          effect.reason === "grant" &&
          maskOf(state, effect.session, effect.role).length > 0
        )
          return `confirmed grant of ${effect.role} left ${effect.session}'s mask`;
        if (effect.kind === "admit" && effect.authority !== "unconfirmed") {
          const want = minus(
            targetOf(state, effect.role),
            maskOf(state, effect.session, effect.role)
          );
          if (!sameSet(effect.subjects, want))
            return `grant of ${effect.role} to ${effect.session} opened ${effect.subjects.join(",")} instead of ${want.join(",")}`;
        }
        if (effect.kind === "admit" && effect.authority === "unconfirmed") {
          const masked = meet(
            effect.subjects,
            maskOf(applied.pre.model, effect.session, effect.role)
          );
          if (masked.length > 0)
            return `unconfirmed opening of ${effect.role} for ${effect.session} admitted masked ${masked.join(",")}`;
        }
      }
      return undefined;
    },
    rest: ({ model: state }) => {
      const hold = state.hold;
      if (
        hold?.authority !== "confirmed" ||
        hold.session !== state.host ||
        hold.session !== state.local
      )
        return undefined;
      if (
        sessionOf(state, hold.session).debt.length > 0 ||
        liveExclusion(state, hold.session) !== undefined
      )
        return undefined;
      const want = minus(targetOf(state, hold.role), maskOf(state, hold.session, hold.role));
      const missing = minus(want, state.followed);
      return missing.length > 0
        ? `confirmed ${hold.role}@${hold.session} does not follow ${missing.join(",")}`
        : undefined;
    },
  },
  {
    name: "I18",
    words:
      "A captured registration carries a role-derived subject only if a projection valid by value at capture, the session's open hold or a hold it continues admits it, or the session still follows it and its row holds it; a stale capture keeps cleanup and recovery owed: each subject it drops stays owed, and a recovery is owed.",
    transition: (applied) => {
      const state = applied.post.model;
      const children = applied.post.env.children;
      const roleDerived = (session: string, subjects: Subjects): Subjects =>
        subjects.filter(
          (subject) =>
            roleNamed(state, subject) &&
            !independentRights(state, session).includes(subject) &&
            !children.includes(subject)
        );
      let captured = false;
      for (const effect of applied.effects) {
        if (effect.kind !== "register") continue;
        captured = true;
        const { session, carried } = effect.registration;
        const row = applied.pre.env.registered[session] ?? [];
        const loose = minus(
          roleDerived(session, carried),
          union(roleRights(state, session, true), meet(row, state.followed))
        );
        if (loose.length > 0)
          return `registration of ${session} carried ${loose.join(",")} without a valid admission`;
        const stale = minus(roleDerived(session, state.followed), roleRights(state, session, true));
        if (stale.length > 0 && state.interestRowCheck !== session)
          return `a capture of ${session} left ${stale.join(",")} waiting with no recovery owed`;
      }
      const move = applied.move;
      const capturing =
        captured ||
        (move.kind === "model" &&
          (move.event.kind === "transcript" || move.event.kind === "registrationAnswer"));
      if (!capturing) return undefined;
      const local = state.local;
      const cleaning = applied.effects.flatMap((effect) =>
        effect.kind === "unregister" && effect.session === local
          ? effect.subjects
          : effect.kind === "remove" && effect.removal.session === local
            ? effect.removal.subjects
            : []
      );
      const before = sessionOf(applied.pre.model, local).contradicted;
      const contradicting = sessionOf(state, local)
        .contradicted.filter((role) => !before.includes(role))
        .flatMap((role) => targetOf(state, role));
      const dropped = minus(
        roleDerived(local, netUnfollowed(applied)),
        union(liveRights(state, local), cleaning, contradicting)
      );
      const unowed = minus(dropped, sessionOf(state, local).debt);
      if (unowed.length > 0)
        return `a stale capture of ${local} dropped ${unowed.join(",")} with no cleanup owed`;
      if (dropped.length > 0 && state.interestRowCheck !== local)
        return `a stale capture of ${local} dropped ${dropped.join(",")} with no recovery owed`;
      return undefined;
    },
  },
  {
    name: "I19",
    words:
      "No started task waits on something that is not in flight: every started task completes or is abandoned, so at rest no task is in flight; a pass awaiting its registration or its register-again has that registration in flight.",
    state: ({ model: state, env }) => {
      const pass = state.pass;
      const by = env.registration?.registration.by;
      if (pass?.step.at === "register" && by !== "pass")
        return "the pass waits for a registration that is not in flight";
      if (pass?.step.at === "again" && by !== "again")
        return "the pass waits for a register-again that is not in flight";
      return undefined;
    },
    rest: ({ model: state }) => {
      const task = state.pass ?? state.move ?? state.abandoned;
      if (task === undefined)
        return state.lateClaims.length > 0 || state.stopping
          ? "a late claim or the stop's release is still in flight at rest"
          : undefined;
      return `a ${task.kind} is still in flight at rest${task.kind === "pass" ? ` at ${task.step.at}` : ""}`;
    },
  },
  {
    name: "I20",
    words:
      "At rest after a restart, a topic whose subscribe the tool answered as done while the session followed it, with no later tool call, answer, refusal or replayed removal of it, is followed and in the session's row; a topic whose unsubscribe the tool answered as done while the session no longer followed it is neither followed nor in the row unless a role right or a child holds it.",
    rest: (world) => {
      const state = world.model;
      const session = state.host;
      if (session === "" || session !== state.local || state.stopped) return undefined;
      const row = rowSubjects(world, session);
      const held = union(roleRights(state, session), world.env.children);
      for (const [key, answer] of Object.entries(world.ghost.answers)) {
        const at = key.lastIndexOf("@");
        if (!answer.restarted || key.slice(at + 1) !== session) continue;
        const subject = key.slice(0, at);
        const followed = state.followed.includes(subject);
        const kept = row.includes(subject);
        if (answer.tool === "subscribe" && !(followed && kept))
          return `the subscribe of ${subject} was answered as done, but after the restart ${session} ${followed ? "follows it" : "does not follow it"} and its row ${kept ? "holds" : "lacks"} it`;
        if (answer.tool === "unsubscribe" && (followed || kept) && !held.includes(subject))
          return `the unsubscribe of ${subject} was answered as done, but after the restart ${session} ${followed ? "follows it" : "does not follow it"} and its row ${kept ? "holds" : "lacks"} it`;
      }
      return undefined;
    },
  },
  {
    name: "D5",
    words:
      "At rest no role stays held at the listener for the host session that wants it while that session's hold of it is not open and confirmed: after a lifted contradiction, a lost claim answer or a restart, healthy heartbeats end in an open, confirmed hold.",
    rest: (world) => {
      const state = world.model;
      const host = state.host;
      if (host === "" || host !== state.local) return undefined;
      const desired = desiredRole(state, host);
      if (desired === undefined) return undefined;
      const role = canonicalRole(state, desired);
      if (world.holders[role] !== host || !replacementReady(state, host, desired)) return undefined;
      if (world.processes[role] === "twin") return undefined;
      const hold = state.hold;
      if (
        hold?.session === host &&
        sameRole(state, hold.role, desired) &&
        hold.authority === "confirmed" &&
        hold.phase === "open"
      )
        return undefined;
      return `${role} is held at the listener for ${host}, which wants it, but its hold is ${hold === undefined ? "absent" : `${hold.role} ${hold.authority} ${hold.phase}`}`;
    },
  },
  {
    name: "D6",
    words:
      "At rest after a restart, no role stays held at the listener for the host session under a process that no longer renews it while that session does not want the role: the restart's holder read names the process, and a hand-back that names it frees the claim.",
    rest: (world) => {
      const state = world.model;
      const host = state.host;
      if (host === "" || host !== state.local || state.stopped) return undefined;
      const desired = desiredRole(state, host);
      const stuck = Object.keys(world.processes).filter(
        (role) =>
          (world.processes[role] === "gone" || world.processes[role] === "fresh") &&
          world.holders[role] === host &&
          (desired === undefined || canonicalRole(state, desired) !== role)
      );
      return stuck.length > 0
        ? `${stuck.join(",")} stays held for ${host} by a process that no longer renews it, and ${host} does not want it`
        : undefined;
    },
  },
];

interface Violation {
  readonly invariant: string;
  readonly detail: string;
  readonly trace: readonly string[];
  readonly state: World;
}

/** `withState` false skips the state predicates, for a post state that already passed them. */
function checkTransition(
  applied: Applied,
  only?: string,
  withState = true
): { invariant: string; detail: string } | undefined {
  for (const invariant of INVARIANTS) {
    if (only !== undefined && invariant.name !== only) continue;
    const detail =
      invariant.transition?.(applied) ?? (withState ? invariant.state?.(applied.post) : undefined);
    if (detail !== undefined) return { invariant: invariant.name, detail };
  }
  return undefined;
}

const SETTLE_BEATS = 6;

interface Settled {
  readonly world: World;
  readonly fixpoint: boolean;
  readonly trace: readonly string[];
  /** The world after each heartbeat whose drain finished, in order. */
  readonly beats: readonly World[];
  /** Heartbeats still needed after the last world, when the settle stopped at a world whose settle already passed. */
  readonly known?: number;
}

function settle(
  start: World,
  rules: Rules,
  onApplied: (applied: Applied) => boolean,
  passed?: (world: World) => number | undefined
): Settled {
  let world = start;
  const trace: string[] = [];
  const beats: World[] = [];
  const run = (move: Move): boolean => {
    const applied = applyMove(world, move, rules);
    trace.push(label(move));
    world = applied.post;
    return onApplied(applied);
  };
  const drain = (): boolean | undefined => {
    for (let index = 0; index < 200; index += 1) {
      const move = healthyMove(world);
      if (move === undefined) return true;
      if (!run(move)) return undefined;
    }
    return false;
  };
  for (const role of Object.keys(world.processes))
    if (
      world.processes[role] === "fresh" &&
      !run({ kind: "listener", role, holder: world.holders[role] ?? null, process: "gone" })
    )
      return { world, fixpoint: true, trace, beats };
  const drained = drain();
  if (drained !== true) return { world, fixpoint: drained === undefined, trace, beats };
  for (let beat = 0; beat < SETTLE_BEATS; beat += 1) {
    if (world.model.stopped) return { world, fixpoint: true, trace, beats };
    const before = encode(world, false);
    if (world.model.pass === undefined && !run(model({ kind: "pass", heartbeat: true })))
      return { world, fixpoint: true, trace, beats };
    const after = drain();
    if (after !== true) return { world, fixpoint: after === undefined, trace, beats };
    beats.push(world);
    if (encode(world, false) === before && world.model.interestRowCheck !== world.model.host)
      return { world, fixpoint: true, trace, beats };
    const known = passed?.(world);
    if (known !== undefined && beat + 1 + known <= SETTLE_BEATS)
      return { world, fixpoint: true, trace, beats, known };
  }
  return { world, fixpoint: false, trace, beats };
}

const restKeyOf = (world: World): bigint => BigInt(Bun.hash(encode(world, false))) || 1n;

/** A settle is deterministic, so a world it crosses settles the same way from there: `memo` keeps, per budget-free world, the heartbeats its passing settle needs. */
function checkRest(
  world: World,
  rules: Rules,
  only?: string,
  memo?: Visited
): { invariant: string; detail: string; trace: readonly string[]; state: World } | undefined {
  let found: { invariant: string; detail: string } | undefined;
  const settled = settle(
    world,
    rules,
    (applied) => {
      found = checkTransition(applied, only);
      return found === undefined;
    },
    memo === undefined ? undefined : (current) => memo.get(restKeyOf(current))
  );
  if (found !== undefined) return { ...found, trace: settled.trace, state: settled.world };
  if (!settled.fixpoint) {
    if (only === undefined || only === "I15")
      return {
        invariant: "I15",
        detail: "healthy heartbeats reach no fixpoint",
        trace: settled.trace,
        state: settled.world,
      };
    return undefined;
  }
  if (settled.world.model.stopped) return undefined;
  if (settled.known === undefined)
    for (const invariant of INVARIANTS) {
      if (only !== undefined && invariant.name !== only) continue;
      const detail = invariant.rest?.(settled.world);
      if (detail !== undefined)
        return { invariant: invariant.name, detail, trace: settled.trace, state: settled.world };
    }
  if (memo !== undefined) {
    const total = settled.beats.length + (settled.known ?? 0);
    memo.set(restKeyOf(world), Math.max(total, 1));
    settled.beats.forEach((crossed, index) => {
      memo.set(restKeyOf(crossed), Math.max(total - index - 1, 1));
    });
  }
  return undefined;
}

interface Root {
  readonly name: string;
  readonly world: World;
  readonly trace: readonly string[];
}

interface Search {
  readonly rules: Rules;
  readonly roots: readonly Root[];
  readonly scope: Scope;
  readonly depth: number;
  readonly target?: string;
  readonly clause?: RegExp;
  readonly rest?: boolean;
  readonly maxStates?: number;
}

interface SearchResult {
  readonly violations: readonly Violation[];
  readonly states: number;
  readonly transitions: number;
  readonly ms: number;
  readonly depth: number;
}

function explore(search: Search): SearchResult {
  if (search.target === undefined) return exploreTo(search);
  let total: SearchResult = { violations: [], states: 0, transitions: 0, ms: 0, depth: 0 };
  for (let depth = 1; depth <= search.depth; depth += 1) {
    const result = exploreTo({ ...search, depth });
    total = {
      violations: result.violations,
      states: result.states,
      transitions: total.transitions + result.transitions,
      ms: total.ms + result.ms,
      depth,
    };
    if (result.violations.length > 0) break;
  }
  return total;
}

/** A state-hash table that stores each 64-bit hash and its remaining depth in typed arrays, so a deep search keeps about 9 bytes per state. */
class Visited {
  private keys = new BigUint64Array(1 << 16);
  private depths = new Uint8Array(1 << 16);
  size = 0;

  private slot(key: bigint): number {
    const mask = this.keys.length - 1;
    let at = Number(key & BigInt(mask));
    for (;;) {
      const held = this.keys[at] as bigint;
      if (held === 0n || held === key) return at;
      at = (at + 1) & mask;
    }
  }

  get(key: bigint): number | undefined {
    const at = this.slot(key);
    return this.keys[at] === key ? this.depths[at] : undefined;
  }

  set(key: bigint, remaining: number): void {
    const at = this.slot(key);
    if (this.keys[at] !== key) {
      this.keys[at] = key;
      this.size += 1;
    }
    this.depths[at] = remaining;
    if (this.size * 2 > this.keys.length) this.grow();
  }

  private grow(): void {
    const keys = this.keys;
    const depths = this.depths;
    this.keys = new BigUint64Array(keys.length * 2);
    this.depths = new Uint8Array(keys.length * 2);
    for (let index = 0; index < keys.length; index += 1) {
      const key = keys[index] as bigint;
      if (key === 0n) continue;
      const at = this.slot(key);
      this.keys[at] = key;
      this.depths[at] = depths[index] as number;
    }
  }
}

function exploreTo(search: Search): SearchResult {
  const started = performance.now();
  const visited = new Visited();
  const violations: Violation[] = [];
  let transitions = 0;
  let deepest = 0;
  let stopped = false;
  const prefix: string[] = [];
  const path: Move[] = [];
  const trace = (): string[] => [...prefix, ...path.map(label)];
  const record = (violation: Violation): void => {
    violations.push(violation);
    if (search.target !== undefined || violations.length >= 3) stopped = true;
  };
  const restChecked = new Visited();
  const restCheck = (world: World): void => {
    if (search.rest === false || (!quiet(world) && healthyMove(world) !== undefined)) return;
    const restKey = restKeyOf(world);
    if (restChecked.get(restKey) !== undefined) return;
    restChecked.set(restKey, SETTLE_BEATS + 1);
    const found = checkRest(world, search.rules, search.target, restChecked);
    if (found === undefined || !matches(found.detail)) return;
    record({
      invariant: found.invariant,
      detail: found.detail,
      trace: [...trace(), "(healthy settle:)", ...found.trace],
      state: found.state,
    });
  };
  const matches = (detail: string): boolean => search.clause?.test(detail) ?? true;
  const keyOf = (world: World): bigint => BigInt(Bun.hash(encode(world))) || 1n;
  const visit = (world: World, depth: number, key: bigint): void => {
    const remaining = search.depth - depth;
    const seen = visited.get(key);
    if (seen !== undefined && seen >= remaining) return;
    if (seen === undefined) {
      if (search.maxStates !== undefined && visited.size >= search.maxStates) return;
      restCheck(world);
    }
    visited.set(key, remaining);
    if (visited.size % 4096 === 0) sampleMemory();
    if (stopped || remaining === 0) return;
    deepest = Math.max(deepest, depth + 1);
    for (const move of moves(world, search.scope)) {
      if (stopped) return;
      transitions += 1;
      const applied = applyMove(world, move, search.rules);
      const next = keyOf(applied.post);
      path.push(move);
      const found = checkTransition(applied, search.target, visited.get(next) === undefined);
      if (found !== undefined && matches(found.detail))
        record({ ...found, trace: trace(), state: applied.post });
      else visit(applied.post, depth + 1, next);
      path.pop();
    }
  };
  for (const root of search.roots) {
    if (stopped) break;
    prefix.push(`root ${root.name}:`, ...root.trace);
    const start = { ...root.world, budget: { ...search.scope.budget } };
    visit(start, 0, keyOf(start));
    prefix.length = 0;
  }
  return {
    violations,
    states: visited.size,
    transitions,
    ms: Math.round(performance.now() - started),
    depth: deepest,
  };
}

function mulberry32(seed: number): () => number {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function walk(
  root: Root,
  rules: Rules,
  scope: Scope,
  seed: number,
  length: number
): Violation | undefined {
  const random = mulberry32(seed);
  let world: World = { ...root.world, budget: { ...scope.budget } };
  const trace = [`root ${root.name}:`, ...root.trace];
  for (let index = 0; index < length; index += 1) {
    const options = moves(world, scope);
    if (options.length === 0) break;
    const move = options[Math.floor(random() * options.length)] as Move;
    const applied = applyMove(world, move, rules);
    trace.push(label(move));
    const found = checkTransition(applied);
    if (found !== undefined) return { ...found, trace, state: applied.post };
    world = applied.post;
    if (quiet(world) && index % 4 === 3) {
      const rest = checkRest(world, rules);
      if (rest !== undefined)
        return {
          ...rest,
          trace: [...trace, "(healthy settle:)", ...rest.trace],
          state: rest.state,
        };
    }
  }
  const rest = checkRest(world, rules);
  return rest === undefined
    ? undefined
    : { ...rest, trace: [...trace, "(healthy settle:)", ...rest.trace], state: rest.state };
}

type ScriptStep = Move | ((world: World) => Move | undefined) | "drain" | "heartbeat" | "rest";

interface ScriptResult {
  readonly world: World;
  readonly trace: readonly string[];
  readonly violations: readonly Violation[];
}

function runScript(start: World, script: readonly ScriptStep[], rules: Rules): ScriptResult {
  let world = start;
  const trace: string[] = [];
  const violations: Violation[] = [];
  const apply = (move: Move): void => {
    const applied = applyMove(world, move, rules);
    trace.push(label(move));
    for (const invariant of INVARIANTS) {
      const detail = invariant.transition?.(applied) ?? invariant.state?.(applied.post);
      if (detail !== undefined)
        violations.push({
          invariant: invariant.name,
          detail,
          trace: [...trace],
          state: applied.post,
        });
    }
    world = applied.post;
  };
  const drain = (): void => {
    for (let index = 0; index < 200; index += 1) {
      const move = healthyMove(world);
      if (move === undefined) return;
      apply(move);
    }
  };
  for (const item of script) {
    if (item === "drain") drain();
    else if (item === "heartbeat") {
      if (world.model.pass === undefined) apply(model({ kind: "pass", heartbeat: true }));
      drain();
    } else if (item === "rest") {
      for (const invariant of INVARIANTS) {
        const detail = invariant.rest?.(world);
        if (detail !== undefined)
          violations.push({
            invariant: invariant.name,
            detail,
            trace: [...trace, "(rest)"],
            state: world,
          });
      }
    } else {
      const move = typeof item === "function" ? item(world) : item;
      if (move !== undefined) apply(move);
    }
  }
  return { world, trace, violations };
}

const ev = {
  transcript: (session: string, role: RecordedRole): Move =>
    model({ kind: "transcript", session, role }),
  pass: (heartbeat = false): Move => model({ kind: "pass", heartbeat }),
  switchTo: (to: string): Move => model({ kind: "switch", to }),
  moveTo: (to: string): Move => model({ kind: "moveTo", to }),
  roleSet: (role: string): Move => model({ kind: "roleSet", role }),
  reconnect: (): Move => model({ kind: "reconnect" }),
  subscribe: (topic: string): Move => model({ kind: "subscribe", topic }),
  unsubscribe: (topic: string, unsaved = false): Move =>
    model({ kind: "unsubscribe", topic, ...(unsaved ? { unsaved } : {}) }),
  removal: (subject: string): Move => model({ kind: "removal", subject }),
  child: (subject: string, held: boolean): Move => envMove({ kind: "child", subject, held }),
  frame: (subject: string): Move => envMove({ kind: "frame", subject }),
  frameWrite: (subject: string): Move => envMove({ kind: "frameWrite", subject }),
  capture: (): Move => model({ kind: "capture" }),
  rebind: (): Move => model({ kind: "rebind" }),
  deadline: (actor: "pass" | "move"): Move => model({ kind: "deadline", actor }),
  shutdown: (): Move => model({ kind: "shutdown" }),
  listener: (role: string, holder: string | null): Move => ({ kind: "listener", role, holder }),
};

const passSession = (world: World, actor: Actor): string => {
  const task = taskOf(world.model, actor);
  return task?.kind === "pass" ? task.session : "";
};

const answerRegistration =
  (
    answer: Extract<RoleAuthorityEvent, { kind: "registrationAnswer" }>["answer"],
    unsaved = false
  ) =>
  (world: World): Move | undefined => {
    const inFlight = world.env.registration;
    return inFlight === undefined
      ? undefined
      : model({
          kind: "registrationAnswer",
          registration: inFlight.registration,
          answer,
          ...(unsaved ? { unsaved } : {}),
        });
  };

const ans = {
  interestKnown:
    (actor: Actor = "pass") =>
    (world: World): Move =>
      model({
        kind: "interestRead",
        actor,
        current: readCurrent(world, actor),
        row: world.rows[passSession(world, actor)] ?? [],
      }),
  interestRow:
    (row: Subjects, actor: Actor = "pass") =>
    (world: World): Move =>
      model({ kind: "interestRead", actor, current: readCurrent(world, actor), row }),
  interestUnknown:
    (actor: Actor = "pass") =>
    (world: World): Move =>
      model({ kind: "interestRead", actor, current: readCurrent(world, actor), row: undefined }),
  holderKnown:
    (actor: Actor = "pass") =>
    (world: World): Move | undefined => {
      const task = taskOf(world.model, actor);
      if (task?.kind !== "pass") return undefined;
      const role =
        task.step.at === "holder"
          ? task.step.wanted
          : task.step.at === "reassertRead"
            ? task.step.role
            : "";
      return model({
        kind: "holderRead",
        actor,
        current: readCurrent(world, actor),
        answer: holderAnswer(world, role),
      });
    },
  rolesKnown:
    (actor: Actor = "pass") =>
    (world: World): Move =>
      model({
        kind: "rolesRead",
        actor,
        current: readCurrent(world, actor),
        holders: Object.fromEntries(
          Object.keys(world.model.config.topics).map((role) => [role, holderAnswer(world, role)])
        ),
      }),
  holderUnknown:
    (actor: Actor = "pass") =>
    (world: World): Move =>
      model({
        kind: "holderRead",
        actor,
        current: readCurrent(world, actor),
        answer: { known: false },
      }),
  claim:
    (actor: Actor = "pass") =>
    (world: World): Move | undefined => {
      const claim = claimOf(taskOf(world.model, actor));
      return claim === undefined
        ? undefined
        : model({ kind: "claimAnswer", actor, answer: listenerAnswer(world, claim) });
    },
  claimLost: (actor: Actor = "pass", applied = false): Move =>
    model({ kind: "claimAnswer", actor, answer: { kind: "unanswered" } }, undefined, applied),
  registered: (unsaved = false) => answerRegistration({ kind: "accepted" }, unsaved),
  refused: (subject: string) => answerRegistration({ kind: "refused", subjects: [subject] }),
  unanswered: () => answerRegistration({ kind: "unanswered" }),
  notSent: () => answerRegistration({ kind: "notSent" }),
  unregistered:
    (target: Actor | number = "pass", ok = true) =>
    (world: World): Move | undefined => {
      if (target === "abandoned" && world.model.abandoned === undefined)
        return world.env.orphans.length === 0
          ? undefined
          : envMove({ kind: "orphanLand", index: 0, ok }, ok ? undefined : "fail");
      if (typeof target === "string")
        return model({
          kind: "unregisterAnswer",
          target,
          ok,
          current: readCurrent(world, target),
        });
      const sent = world.env.removals[target]?.sent;
      return sent === undefined
        ? undefined
        : model({ kind: "unregisterAnswer", target: sent, ok, current: true });
    },
  removalSend:
    (index = 0) =>
    (world: World): Move | undefined => {
      const entry = world.env.removals[index];
      return entry === undefined || entry.sent !== undefined
        ? undefined
        : model({ kind: "removalSend", removal: entry.removal });
    },
  resume: (): Move => model({ kind: "resume" }),
};

const releaseFailed =
  (key: string) =>
  (world: World): Move | undefined => {
    const instance = world.env.releasing.find((candidate) => obligationKey(candidate) === key);
    return instance === undefined
      ? undefined
      : model({ kind: "releaseAnswer", key: instance, ok: false });
  };

const until =
  (done: (world: World) => boolean) =>
  (world: World): Move | undefined =>
    done(world) ? undefined : healthyMove(world);

const repeat = (step: ScriptStep, times = 12): ScriptStep[] =>
  Array.from({ length: times }, () => step);

const passAt = (at: string) => (world: World) => world.model.pass?.step.at === at;

function rootFrom(name: string, start: World, script: readonly ScriptStep[], rules: Rules): Root {
  const result = runScript(start, script, rules);
  return { name, world: result.world, trace: result.trace };
}

const unheldAlpha = (config: RoleConfig): { start: World; script: ScriptStep[] } => ({
  start: worldOf(config, { holders: { [ALPHA]: "a" } }),
  script: [
    ev.transcript("a", ALPHA),
    ev.pass(),
    ...repeat(until(passAt("claim"))),
    ans.claimLost(),
    "drain",
  ],
});

const withheldBeta = (config: RoleConfig): { start: World; script: ScriptStep[] } => {
  const unheld = unheldAlpha(config);
  return {
    start: unheld.start,
    script: [
      ...unheld.script,
      ev.transcript("a", BETA),
      ev.reconnect(),
      "drain",
      ev.roleSet(BETA),
      "drain",
    ],
  };
};

const BUDGET_ALL: Record<string, number> = {
  switch: 1,
  moveTo: 1,
  transcript: 2,
  pass: 2,
  heartbeat: 1,
  reconnect: 1,
  roleSet: 1,
  subscribe: 1,
  unsubscribe: 1,
  removal: 1,
  child: 1,
  frame: 1,
  deadline: 1,
  shutdown: 1,
  restart: 1,
  twin: 1,
  lapse: 1,
  rebind: 1,
  listener: 1,
  unknown: 1,
  lost: 1,
  refused: 1,
  regLost: 1,
  notSent: 1,
  fail: 1,
  stale: 1,
  unsaved: 1,
};

const scopeOf = (budget: Record<string, number>, extra: Partial<Scope> = {}): Scope => ({
  budget,
  sessions: ["a", "b"],
  roles: [ALPHA, BETA, null],
  claimRoles: [BETA],
  topics: [V],
  subjects: [T, V],
  listenerRoles: [ALPHA, BETA],
  ...extra,
});

const FULL_UNIVERSE_SCOPE: Partial<Scope> = {
  sessions: ["a", "b", "c"],
  roles: [ALPHA, ALPHA_ALT, BETA, null],
  claimRoles: [ALPHA, ALPHA_ALT, BETA],
  topics: [V, BASE_WILD],
  subjects: [T, V, BASE],
};

const FULL_UNIVERSE = scopeOf(BUDGET_ALL, FULL_UNIVERSE_SCOPE);

function describeViolation(violation: Violation): string {
  return [
    `${violation.invariant}: ${violation.detail}`,
    ...violation.trace.map((line, index) => `  ${index + 1}. ${line}`),
  ].join("\n");
}

let peakRss = 0;

function sampleMemory(): void {
  peakRss = Math.max(peakRss, process.memoryUsage().rss);
}

const peakMemory = (): number => peakRss;

const C_START = worldOf(configOf({ [ALPHA]: [T], [BETA]: [V] }, ["a", "b"]), {
  holders: { [ALPHA]: "a", [BETA]: "b" },
});

const C_SCRIPT: readonly ScriptStep[] = [
  ev.transcript("a", ALPHA),
  ev.pass(),
  ...repeat(until(passAt("claim"))),
  ans.claimLost(),
  "drain",
  ev.subscribe(V),
  "drain",
  ev.transcript("a", BETA),
  ev.reconnect(),
  "drain",
  ev.switchTo("b"),
  ev.transcript("b", BETA),
  ev.pass(),
  ...repeat(until(passAt("claim"))),
  ans.claimLost(),
  "drain",
  ev.removal(V),
  "drain",
];

function scenarioRoots(rules: Rules): readonly Root[] {
  const withheld = withheldBeta(EXCLUDING);
  const covering = withheldBeta(COVERING);
  const covered = withheldBeta(COVERED_WITHHELD);
  const unheld = unheldAlpha(EXCLUDING);
  const forms = unheldAlpha(FORMS);
  const legacy = { ...forms.start, rows: { a: [SHORT] } };
  return [
    { name: "initial", world: worldOf(EXCLUDING), trace: [] },
    rootFrom("unheld alpha opening", unheld.start, unheld.script, rules),
    rootFrom("withheld beta (excluding)", withheld.start, withheld.script, rules),
    rootFrom("open beta covering owed T", covering.start, covering.script, rules),
    rootFrom("withheld beta covering T, V owed", covered.start, covered.script, rules),
    rootFrom("finding C setup", C_START, C_SCRIPT, rules),
    rootFrom("unheld alpha opening on BASE", legacy, forms.script, rules),
    rootFrom(
      "held alpha, c forked from a",
      worldOf(configOf({ [ALPHA]: [T], [BETA]: [V] }, ["a", "b", "c"], { c: "a" })),
      [ev.transcript("a", ALPHA), ev.roleSet(ALPHA), "drain"],
      rules
    ),
  ];
}

const SMALL_UNIVERSE = scopeOf(
  { transcript: 2, pass: 1, unknown: 2, switch: 2, roleSet: 1 },
  { sessions: ["a", "b"], roles: [ALPHA, BETA, null], claimRoles: [BETA], listenerRoles: [] }
);

function smallRoots(rules: Rules): readonly Root[] {
  const withheld = withheldBeta(EXCLUDING);
  const covering = withheldBeta(COVERING);
  return [
    rootFrom("withheld beta (excluding)", withheld.start, withheld.script, rules),
    rootFrom("finding C setup", C_START, C_SCRIPT, rules),
    rootFrom("open beta covering owed T", covering.start, covering.script, rules),
  ];
}

const TESTER_UNIVERSE = scopeOf(BUDGET_ALL, {
  sessions: ["a", "b"],
  roles: [ALPHA, BETA, null],
  claimRoles: [ALPHA, BETA],
  topics: [V],
  subjects: [T, V],
  listenerRoles: [ALPHA, BETA],
});

export type { Move, Root, Scope, ScriptStep, Search, Violation, World };
export {
  ALPHA,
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
  FORMS,
  FULL_UNIVERSE,
  FULL_UNIVERSE_SCOPE,
  healthyMove,
  meet,
  minus,
  model,
  PLAN150_RULES,
  passAt,
  peakMemory,
  releaseFailed,
  repeat,
  rootFrom,
  rowSubjects,
  runScript,
  SHORT,
  SMALL_UNIVERSE,
  sameRole,
  sampleMemory,
  scenarioRoots,
  scopeOf,
  smallRoots,
  T,
  TESTER_UNIVERSE,
  TODAY_RULES,
  unheldAlpha,
  until,
  V,
  walk,
  withheldBeta,
  worldOf,
};
