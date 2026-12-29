import { ROLE_TOPIC_PREFIX } from "@legion/contracts";
import type { RegistrationVisit } from "@legion/envoy-client/registration-lane";
import {
  EnvoyApiError,
  holderStateOf,
  roleHeldBy,
  type EnvoyClient,
  newClientInstanceID,
  type RoleClaimRetryState,
  type RoleInfo,
  type SetRoleResult,
  type SubscribeInput,
  type SubscribeResult,
} from "@legion/envoy-client/transport";
import type { RoleRegainReason } from "@legion/pi-shared/role-claim-bridge";
import { createHandBackLedger, type HandBackOutcome } from "./hand-back-ledger";
import {
  createListenerReads,
  type InterestRead,
  type RoleHolderRead,
  type UnregisterTopics,
} from "./listener-reads";
import { listenerRoleKey, listenerRoleTopicKey } from "./listener-role-name";
import {
  holdAuthorized,
  holdContinues,
  holdKey,
  obligationKey,
  lineageOf,
  sessionOf,
  type Claim,
  type ClaimAnswer,
  type HolderAnswer,
  type RoleAuthorityEffect,
  type RoleAuthorityEvent,
  type RoleAuthorityOwner,
} from "./role-authority";
import type { RoleTopicFollows } from "./role-topics";
import type { SessionInbound } from "./session-inbound";
import { createQueue, type RunningTask, refuseStep, type TaskQueue } from "./task-queue";

export type RegistrationInput = Omit<SubscribeInput, "clientInstanceID">;

export type RoleClaimOutcome =
  | {
      readonly claimed: true;
      readonly warnings: readonly string[];
      readonly releaseRefused?: boolean;
    }
  | { readonly claimed: false };

export interface RegistrationStateLog {
  readonly warn: (message: string, context?: Record<string, unknown>) => void;
}

function logClaimWarnings(
  log: RegistrationStateLog,
  role: string,
  sessionID: string,
  warnings: readonly string[]
): void {
  for (const warning of warnings) {
    log.warn("envoy: the listener warned about a role claim", { role, sessionID, warning });
  }
}

export interface DialLimit {
  readonly deadlineAt: number;
  readonly stopped: () => boolean;
}

export interface RegistrationStateDeps {
  readonly owner: () => RoleAuthorityOwner;
  readonly transition: (event: RoleAuthorityEvent) => readonly RoleAuthorityEffect[];
  readonly client: () => EnvoyClient;
  readonly sessionOpen: (id: string) => boolean;
  readonly visit: () => RegistrationVisit;
  readonly stopping: () => boolean;
  readonly deadlineMs: () => number;
  readonly notify: (message: string, level: "warning") => void;
  readonly log: RegistrationStateLog;
  readonly appendRoleClaimEntry: (claim: {
    readonly role: string;
    readonly sessionID: string;
    readonly clientInstanceID: string;
  }) => void;
  readonly dial: (limit?: DialLimit) => Promise<SessionInbound>;
  readonly connect: (dial: () => Promise<SessionInbound>) => Promise<SessionInbound>;
  readonly subscribeTopic: (
    topic: string,
    connect: () => Promise<SessionInbound>
  ) => Promise<boolean>;
  readonly closeSubjects: (session: string, subjects: readonly string[]) => void;
  readonly roleTopics: RoleTopicFollows;
  readonly taskAbandoned?: (queue: "pass" | "move", actor: "pass" | "move", session: string | undefined, visit: RegistrationVisit | undefined) => void;
  readonly taskEnded?: (queue: "pass" | "move", actor: "pass" | "move", session: string, visit: RegistrationVisit) => void;
}

interface RoleEnded {
  readonly role: string;
  readonly pluginHeld: boolean;
}

interface RoleReassertion {
  readonly decided: boolean;
  readonly regain?: RoleRegainReason;
}

export interface TaskHandle {
  readonly actFor: (id: string) => void;
  readonly check: () => void;
  readonly acting: () => boolean;

  readonly register: (input: RegistrationInput) => Promise<SubscribeResult>;

  readonly markEstablished: (id: string) => void;
  readonly forgetOtherAgentSessions: (host: string) => readonly string[];
  readonly markAgentSessionOpen: (id: string) => void;
  readonly markInboundOpen: (visit: RegistrationVisit) => void;
  readonly markRoleSettled: (id: string) => void;

  readonly handBackHeldRole: (tellUser: boolean) => Promise<RoleEnded | undefined>;
  readonly settleEndedHolds: (wanted: string | undefined) => Promise<boolean>;
  readonly claimRole: (
    role: string,
    options?: {
      readonly soft?: boolean;
      readonly previousSessionID?: string;
      readonly retryUnansweredConditionally?: boolean;
      readonly retryState?: RoleClaimRetryState;
      readonly onAnswer?: (answer: ClaimAnswer) => readonly RoleAuthorityEffect[];
    }
  ) => Promise<RoleClaimOutcome>;
  readonly reassertRole: (
    role: string,
    afterOutage: boolean,
    observed?: {
      readonly onClaim?: () => void;
      readonly onHolder?: (answer: HolderAnswer) => void;
      readonly onAnswer?: (answer: ClaimAnswer) => readonly RoleAuthorityEffect[];
    }
  ) => Promise<RoleReassertion>;
  readonly noteNoticesClosed: (role: string) => void;

  readonly readRoleHolder: (role: string, propagateFailure?: boolean) => Promise<RoleHolderRead>;
  readonly readInterest: (sessionID: string) => Promise<InterestRead>;
  readonly unregisterTopics: UnregisterTopics;

  readonly connect: () => Promise<SessionInbound>;
  readonly subscribe: (topic: string) => Promise<boolean>;
}

interface TaskRefusal {
  readonly claimAdopted: boolean;
}

export interface RegistrationState {
  readonly clientInstanceID: string;
  readonly holderLastSeen: (instance: string, info: RoleInfo) => "same" | "changed";
  readonly release: (effect: Extract<RoleAuthorityEffect, { kind: "release" }>) => Promise<HandBackOutcome>;
  readonly releasing: () => readonly string[];
  readonly applyEffects: (effects: readonly RoleAuthorityEffect[]) => void;
  readonly finishShutdown: (effect: Extract<RoleAuthorityEffect, { kind: "handBackAll" }>) => Promise<void>;
  readonly passes: TaskQueue<TaskHandle, TaskRefusal>;
  readonly roleMoves: TaskQueue<TaskHandle, TaskRefusal>;

  readonly refreshRegistration: (input: RegistrationInput) => Promise<SubscribeResult>;
  readonly registrationFresherThan: (sessionID: string, ms: number) => boolean;
  readonly deregister: (sessionID: string, timeoutMs?: number) => Promise<void>;
  readonly handBackAllHolds: (log: RegistrationStateLog) => Promise<void>;
  readonly clearRefusal: (sessionID: string) => void;
  readonly notifyRoleEnded: (role: string, host: string, pluginHeld: boolean) => void;
  readonly noteNoticesClosed: (role: string) => void;
  readonly endUnwantedRole: (
    host: string,
    recordedRole: string | null | undefined,
    lineage: readonly string[]
  ) => void;
  readonly holdContinues: (
    host: string,
    recordedRole: string | null | undefined,
    lineage: readonly string[]
  ) => boolean;
  readonly holdTopicsAuthorized: (sessionID: string, role: string) => boolean;
  readonly withdrawHoldTopics: (sessionID: string, role: string) => void;
  readonly markRoleBoundSubjects: (subjects: readonly string[], role: string) => readonly string[];
  readonly unmarkRoleBoundSubjects: (subjects: readonly string[]) => void;
  readonly recordClaimAfterDeadline: (topic: string, sessionID: string) => void;
  readonly adoptClaimAfterSessionMoved: (
    topic: string,
    sessionID: string,
    previousTopic: string | undefined,
    previousHoldID: string | undefined
  ) => Promise<void>;

  readonly heldRole: () => string | undefined;
  readonly holdsRoleTopic: (topic: string) => boolean;
  readonly holdSessionID: () => string | undefined;
  readonly isRoleBound: (subject: string) => boolean;
  readonly pluginRoleSubjects: () => readonly string[];
  readonly pluginRoleOwner: () => string | undefined;
  readonly refusalFor: (sessionID: string) => string | undefined;
  readonly roleEndCount: () => number;
  readonly holdIsUnconfirmed: () => boolean;
  readonly establishedFor: () => string;
  readonly inboundOpenVisit: () => RegistrationVisit | undefined;
  readonly roleSettledSession: () => string;
}

export function createRegistrationState(deps: RegistrationStateDeps): RegistrationState {
  const clientInstanceID = newClientInstanceID();
  const holds = createHandBackLedger({
    client: deps.client,
    clientInstanceID,
    warn: (message, context) => deps.log.warn(message, context),
    started: (key) => (outcome) => {
      deps.transition({ kind: "releaseAnswer", key, ok: outcome === "handed back", superseded: outcome === "superseded" });
    },
  });
  const releases = new WeakMap<object, Promise<HandBackOutcome>>();
  const release = (effect: Extract<RoleAuthorityEffect, { kind: "release" }>): Promise<HandBackOutcome> => {
    let sending = releases.get(effect);
    if (sending === undefined) {
      sending = holds.release(effect);
      releases.set(effect, sending);
    }
    return sending;
  };
  let roleNoticesFor: string | undefined;
  let roleNoticesSession: string | undefined;
  const roleNoticeSubjects = new Set<string>();
  let roleEnds = 0;
  const reapSeen = new Map<string, number>();
  const holderLastSeen = (instance: string, info: RoleInfo): "same" | "changed" => {
    const previous = reapSeen.get(instance);
    reapSeen.set(instance, info.last_seen);
    return previous === undefined || previous === info.last_seen ? "same" : "changed";
  };
  let registeredFor = "";
  let registeredAt = -Infinity;
  let establishedSession = "";
  let inboundOpenFor: RegistrationVisit | undefined;
  const agentSessions = new Set<string>();
  const heldRole = () => deps.owner().state.hold?.role;
  const heldSession = () => deps.owner().state.hold?.session;
  const holdsRoleTopic = (topic: string): boolean => {
    const role = heldRole();
    return role !== undefined && topic.startsWith(ROLE_TOPIC_PREFIX) &&
      listenerRoleKey(role) === listenerRoleTopicKey(topic);
  };
  const refreshRegistration = async (input: RegistrationInput): Promise<SubscribeResult> => {
    deps.transition({ kind: "registrationStarted", session: input.sessionID, subjects: input.topics });
    const result = await deps.client().subscribe({ ...input, clientInstanceID });
    registeredFor = input.sessionID;
    registeredAt = Date.now();
    return result;
  };
  const releaseEffects = async (effects: readonly RoleAuthorityEffect[]): Promise<boolean> => {
    let refused = false;
    for (const effect of effects)
      if (effect.kind === "release")
        refused = (await release(effect)) === "superseded" || refused;
    return refused;
  };
  const notifyRoleEnded = (role: string, host: string, pluginHeld: boolean): void => {
    deps.log.warn("envoy: role ended after a move with no session event", { role, sessionID: host });
    deps.notify(pluginHeld
      ? `envoy: role ${role} ended: the host moved to session ${host} with no session event, and that session's records do not name it; the plugin that opened its notices claims it again on its next session switch or restart`
      : `envoy: role ${role} ended: the host moved to session ${host} with no session event, and that session's records do not name it; if this session should hold it, run envoy_role_set`, "warning");
  };
  const noteNoticesClosed = (role: string): void => {
    if (roleNoticesFor === undefined || listenerRoleKey(roleNoticesFor) !== listenerRoleKey(role) || roleNoticeSubjects.size > 0) return;
    roleNoticesFor = undefined;
    deps.notify(`envoy: role ${role} is held again, but the notices a plugin opened for it stay closed until that plugin claims it again on its next session switch or restart`, "warning");
  };
  const captureClaim = (role: string): { readonly actor: "pass" | "move"; readonly claim: Claim } => {
    const state = deps.owner().state;
    const pass = state.pass;
    if (pass?.step.at === "claim" || pass?.step.at === "reassertClaim") {
      if (listenerRoleKey(pass.step.claim.role) === listenerRoleKey(role))
        return { actor: "pass", claim: pass.step.claim };
    }
    if (state.move !== undefined && listenerRoleKey(state.move.claim.role) === listenerRoleKey(role))
      return { actor: "move", claim: state.move.claim };
    throw new Error("the role claim has no current owner decision");
  };
  const createHandle = (
    live: () => boolean,
    deadlineAt: number,
    stopped: () => boolean,
    roleMove: boolean
  ): RunningTask<TaskHandle, TaskRefusal> => {
    let ownerActor: "pass" | "move" = roleMove ? "move" : "pass";
    let bound: string | undefined;
    let visit: RegistrationVisit | undefined;
    let refused = false;
    const refusal = { claimAdopted: false };
    const acting = (): boolean => !refused && !stopped() && live() &&
      (bound === undefined || (deps.sessionOpen(bound) && deps.visit() === visit));
    const guard = (): void => {
      if (acting()) return;
      refused = true;
      refuseStep(stopped()
        ? "the role move refused a step: this session's stop has begun"
        : live()
          ? `the task acting for session ${bound} refused a step: that session is no longer the open one`
          : "the task refused a step: it was abandoned at its deadline");
    };
    const refuseOnceStopping = (message: string): void => {
      if (!stopped()) return;
      refused = true;
      refuseStep(message);
    };
    const actingFor = (): string => {
      if (bound === undefined)
        throw new Error("this queued task has not named the session it acts for (actFor)");
      return bound;
    };
    const claimRole: TaskHandle["claimRole"] = async (role, options = {}) => {
      guard();
      const id = actingFor();
      if (options.onAnswer === undefined && deps.owner().state.move === undefined &&
          deps.owner().state.pass?.step.at !== "reassertClaim")
        deps.transition({ kind: "roleSet", role, soft: options.soft, ...(options.previousSessionID === undefined ? {} : { replaces: options.previousSessionID }) });
      const { actor, claim } = captureClaim(role);
      ownerActor = actor;
      const reasserting = actor === "pass" && deps.owner().state.pass?.step.at === "reassertClaim";
      const answer = (reply: ClaimAnswer) => {
        if (options.onAnswer !== undefined) return options.onAnswer(reply);
        return deps.transition(deps.owner().state.lateClaims.includes(claim)
          ? { kind: "lateClaimAnswer", claim, answer: reply }
          : { kind: "claimAnswer", actor, claim, answer: reply });
      };
      let result: SetRoleResult;
      try {
        result = await deps.client().setRole({
          sessionID: id,
          role: claim.role,
          soft: claim.soft,
          previousSessionID: options.previousSessionID,
          retryUnansweredConditionally: options.retryUnansweredConditionally,
          retryState: options.retryState,
          clientInstanceID,
        });
      } catch (error) {
        answer({ kind: "unanswered" });
        throw error;
      }
      const effects = answer(result.claimed ? { kind: "claimed" } : { kind: "held", holder: result.holder });
      refuseOnceStopping(
        `the role move that claimed ${role} for session ${id} ended: the session's stop began while the claim was in flight`
      );
      if (result.claimed) logClaimWarnings(deps.log, role, id, result.warnings);
      if (!deps.sessionOpen(id) && result.claimed)
        refusal.claimAdopted = deps.owner().state.hold?.session === id;
      guard();
      const releaseRefused = await releaseEffects(effects);
      guard();
      if (!result.claimed) {
        if (!claim.soft)
          throw new Error(`role ${role} is held by session ${result.holder}; the claim was refused`);
        if (result.holder !== id) {
          const state = deps.owner().state;
          const key = holdKey(state, role, result.holder);
          const instance = state.obligations.abandoned.find((held) => obligationKey(held) === key);
          if (!reasserting && instance !== undefined) {
            const read = deps.owner().readStart(id);
            const info = await deps.client().getRole(role).catch(() => undefined);
            const current = acting() && deps.owner().current(read);
            const lastSeen = current && info?.holder === result.holder
              ? holderLastSeen(instance, info) : undefined;
            deps.transition({
              kind: "abandonedHolderRead", claim, holder: result.holder, instance, current,
              answer: info === undefined ? { known: false } : { known: true, holder: info.holder },
              lastSeen,
            });
            refuseOnceStopping(
              `the role move that claimed ${role} for session ${id} ended: the session's stop began before the refusal was recorded`
            );
            const notRecorded = !live()
              ? "the move was abandoned at its deadline before the refusal was recorded"
              : !deps.sessionOpen(id) || deps.visit() !== visit
                ? "the session moved on before the refusal was recorded" : undefined;
            deps.log.warn(
              notRecorded !== undefined
                ? `envoy: role held by another live session; ${notRecorded}`
                : deps.owner().state.obligations.abandoned.includes(instance)
                  ? "envoy: role still held by a session this process left; claiming again once the listener reaps it"
                  : "envoy: role held by another live session; not reclaimed",
              { role, sessionID: id, holder: result.holder }
            );
            return { claimed: false };
          }
          if (reasserting) {
            deps.log.warn("envoy: role re-assertion refused; held by another live session", { role, sessionID: id, holder: result.holder });
            deps.notify(`envoy: role ${role} is now held by session ${result.holder}; this session no longer holds it`, "warning");
          } else {
            deps.log.warn("envoy: role held by another live session; not reclaimed", { role, sessionID: id, holder: result.holder });
          }
        }
        if (!reasserting && claim.soft && result.holder === id &&
            deps.owner().state.hold?.session === id &&
            deps.owner().state.hold?.authority === "confirmed")
          return { claimed: true, warnings: [] };
        return { claimed: false };
      }
      return { claimed: true, warnings: result.warnings, ...(releaseRefused ? { releaseRefused: true } : {}) };
    };
    const dial = async (): Promise<SessionInbound> => {
      guard();
      const dialled = await deps.dial({ deadlineAt, stopped: () => !acting() });
      if (!acting()) {
        await dialled.close().catch(() => {});
        refused = true;
        refuseStep(`the task acting for session ${bound} opened its ${dialled.name} after its session or deadline ended; the connection it opened was closed`);
      }
      return dialled;
    };
    const connect = async (): Promise<SessionInbound> => {
      guard();
      const connected = await deps.connect(dial);
      guard();
      return connected;
    };
    const handle: TaskHandle = {
      actFor: (id) => {
        if (bound !== undefined)
          throw new Error(`this queued task already acts for session ${bound} and cannot act for ${id}`);
        bound = id;
        visit = deps.visit();
      },
      check: guard,
      acting,
      register: (input) => { guard(); return refreshRegistration(input); },
      markEstablished: (id) => { guard(); establishedSession = id; },
      forgetOtherAgentSessions: (host) => {
        guard();
        const closed: string[] = [];
        for (const id of agentSessions) {
          if (id === host) continue;
          agentSessions.delete(id);
          closed.push(id);
          if (inboundOpenFor?.session === id) inboundOpenFor = undefined;
        }
        return closed;
      },
      markAgentSessionOpen: (id) => { guard(); agentSessions.add(id); },
      markInboundOpen: (current) => { guard(); inboundOpenFor = current; },
      markRoleSettled: (session) => { guard(); deps.transition({ kind: "roleSettled", session }); },
      handBackHeldRole: async (tellUser) => {
        guard();
        const hold = deps.owner().state.hold;
        if (hold === undefined) return undefined;
        const pluginHeld = roleNoticeSubjects.size > 0;
        await releaseEffects(deps.transition({ kind: "releaseHold", role: hold.role, session: hold.session }));
        guard();
        if (tellUser) notifyRoleEnded(hold.role, actingFor(), pluginHeld);
        return { role: hold.role, pluginHeld };
      },
      settleEndedHolds: async (role) => {
        guard();
        let adopted = false;
        const seen = new Set<string>();
        for (;;) {
          guard();
          const instance = deps.owner().state.obligations.pending.find((held) => !seen.has(held));
          if (instance === undefined) break;
          seen.add(instance);
          const effects = deps.transition({ kind: "settleObligations", role, instances: [instance] });
          await releaseEffects(effects);
          guard();
          adopted ||= effects.some((effect) => effect.kind === "adopt");
        }
        return adopted;
      },
      claimRole,
      reassertRole: async (role, afterOutage, observed = {}) => {
        guard();
        const id = actingFor();
        ownerActor = "pass";
        if (deps.owner().state.pass?.step.at !== "reassertRead")
          deps.transition({ kind: "reassert", session: id, role });
        const read = deps.owner().readStart(id);
        let holding: RoleInfo | undefined;
        try {
          holding = await deps.client().getRole(role);
        } catch (error) {
          if (!(error instanceof EnvoyApiError) || error.details.status !== 404) {
            deps.transition({ kind: "holderRead", actor: "pass", current: acting() && deps.owner().current(read), answer: { known: false } });
            throw error;
          }
        }
        const answer: HolderAnswer = holding === undefined
          ? { known: true, holder: null }
          : roleHeldBy(holding, holding.holder, clientInstanceID)
            ? { known: true, holder: holding.holder }
            : { known: true, holder: holding.holder, process: holderStateOf(holding) === "live" ? "renewed" : "lapsed" };
        const current = acting() && deps.owner().current(read);
        const effects = deps.transition({ kind: "holderRead", actor: "pass", current, answer });
        observed.onHolder?.(answer);
        guard();
        if (!current) return { decided: false };
        if (deps.owner().state.pass?.step.at !== "reassertClaim")
          return {
            decided: effects.some((effect) => effect.kind === "decided" && effect.role !== undefined && listenerRoleKey(effect.role) === listenerRoleKey(role)),
            ...(afterOutage && roleHeldBy(holding, id, clientInstanceID) ? { regain: "reregistered" as const } : {}),
          };
        observed.onClaim?.();
        const result = await claimRole(role, { onAnswer: observed.onAnswer });
        if (result.claimed)
          deps.log.warn("envoy: role re-asserted after the listener lost the claim", { role, sessionID: id, previousHolder: holding?.holder ?? null });
        return { decided: true, ...(result.claimed ? { regain: "reclaimed" as const } : {}) };
      },
      noteNoticesClosed: (role) => { guard(); noteNoticesClosed(role); },
      ...createListenerReads({ guard, client: deps.client, log: deps.log }),
      connect,
      subscribe: async (topic) => {
        guard();
        const opened = await deps.subscribeTopic(topic, connect);
        guard();
        return opened;
      },
    };
    return {
      handle,
      refusal,
      abandoned: () => deps.taskAbandoned?.(roleMove ? "move" : "pass", ownerActor, bound, visit),
      finished: () => {
        if (bound !== undefined && visit !== undefined)
          deps.taskEnded?.(roleMove ? "move" : "pass", ownerActor, bound, visit);
      },
    };
  };
  return {
    clientInstanceID,
    holderLastSeen,
    notifyRoleEnded,
    noteNoticesClosed,
    release,
    finishShutdown: (effect) => holds.handBackAll(effect),
    releasing: holds.releasing,
    applyEffects: (effects) => {
      for (const effect of effects) {
        if (effect.kind === "release") void release(effect);
        if (effect.kind === "recordRole")
          deps.appendRoleClaimEntry({ role: effect.role, sessionID: effect.session, clientInstanceID });
        if (effect.kind === "ended" && effect.reason === "end") roleEnds += 1;
        if (effect.kind === "ended" &&
            roleNoticesSession === effect.session &&
            roleNoticesFor !== undefined &&
            listenerRoleKey(roleNoticesFor) === listenerRoleKey(effect.role) &&
            (effect.reason === "end" || effect.reason === "transfer")) {
          const closed = [...roleNoticeSubjects];
          const hold = deps.owner().state.hold;
          const continued = effect.reason === "transfer" && hold !== undefined &&
            listenerRoleKey(hold.role) === listenerRoleKey(effect.role) &&
            lineageOf(deps.owner().state, hold.session).includes(effect.session);
          if (continued && hold !== undefined) {
            roleNoticesSession = hold.session;
            roleNoticesFor = hold.role;
          } else roleNoticeSubjects.clear();
          if (closed.length > 0) deps.closeSubjects(effect.session, closed);
        }
      }
    },
    passes: createQueue(deps.deadlineMs, (live, at) => createHandle(live, at, () => false, false)),
    roleMoves: createQueue(deps.deadlineMs, (live, at) => createHandle(live, at, deps.stopping, true)),
    refreshRegistration,
    registrationFresherThan: (session, ms) => registeredFor === session && Date.now() - registeredAt < ms,
    deregister: async (sessionID, timeoutMs) => {
      await deps.client().unregisterSession({ sessionID, clientInstanceID, ...(timeoutMs === undefined ? {} : { timeoutMs }) });
    },
    handBackAllHolds: async (log) => {
      const effects = deps.transition({ kind: "shutdown" });
      for (const effect of effects)
        if (effect.kind === "handBackAll") await holds.handBackAll(effect, (message, context) => log.warn(message, context));
    },
    clearRefusal: (session) => { deps.transition({ kind: "refusalCleared", session }); },
    endUnwantedRole: (session) => { deps.transition({ kind: "checkUnwantedRole", session }); },
    holdContinues: (session) => holdContinues(deps.owner().state, session, deps.owner().rules),
    holdTopicsAuthorized: (session, role) => holdAuthorized(deps.owner().state, session, role),
    withdrawHoldTopics: (session, role) => {
      deps.transition({ kind: "holdContradicted", role, session });
    },
    markRoleBoundSubjects: (subjects, role) => {
      const added = subjects.filter((subject) => !roleNoticeSubjects.has(subject));
      for (const subject of added) roleNoticeSubjects.add(subject);
      roleNoticesFor = role;
      roleNoticesSession = deps.owner().state.hold?.session;
      return added;
    },
    unmarkRoleBoundSubjects: (subjects) => { for (const subject of subjects) roleNoticeSubjects.delete(subject); },
    recordClaimAfterDeadline: (topic, session) => { deps.transition({ kind: "holdRecorded", role: topic.slice(ROLE_TOPIC_PREFIX.length), session }); },
    adoptClaimAfterSessionMoved: async (topic, session, previousTopic, previousSession) => {
      await releaseEffects(deps.transition({ kind: "claimMoved", claim: {
        role: topic.slice(ROLE_TOPIC_PREFIX.length), session, soft: false,
        previousRole: previousTopic?.slice(ROLE_TOPIC_PREFIX.length), previousSession,
      } }));
    },
    heldRole,
    holdsRoleTopic,
    holdSessionID: heldSession,
    isRoleBound: (subject) => roleNoticeSubjects.has(subject) || deps.roleTopics.roleOnly(subject),
    pluginRoleSubjects: () => [...roleNoticeSubjects],
    pluginRoleOwner: () => roleNoticesSession,
    refusalFor: (session) => sessionOf(deps.owner().state, session).refusedRole,
    roleEndCount: () => roleEnds,
    holdIsUnconfirmed: () => {
      const hold = deps.owner().state.hold;
      return hold !== undefined && hold.authority !== "confirmed";
    },
    establishedFor: () => establishedSession,
    inboundOpenVisit: () => inboundOpenFor,
    roleSettledSession: () => deps.owner().state.settled,
  };
}
