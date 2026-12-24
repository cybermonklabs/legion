import { ROLE_TOPIC_PREFIX } from "@legion/contracts";
import type { RegistrationVisit } from "@legion/envoy-client/registration-lane";
import {
  EnvoyApiError,
  type EnvoyClient,
  newClientInstanceID,
  type RoleClaimRetryState,
  roleHeldBy,
  type SubscribeInput,
  type SubscribeResult,
} from "@legion/envoy-client/transport";
import type { RoleRegainReason } from "@legion/pi-shared/role-claim-bridge";
import { createHandBackLedger } from "./hand-back-ledger";
import {
  createListenerReads,
  type InterestRead,
  type RoleHolderRead,
  type UnregisterTopics,
} from "./listener-reads";
import { listenerRoleKey } from "./listener-role-name";
import type { RoleTopicFollows } from "./role-topics";
import type { SessionInbound } from "./session-inbound";
import { createQueue, type RunningTask, refuseStep, type TaskQueue } from "./task-queue";

export type RegistrationInput = Omit<SubscribeInput, "clientInstanceID">;

export type RoleClaimOutcome =
  | { readonly claimed: true; readonly warnings: readonly string[] }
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

/** A plugin notice subscription's marks, which it takes back only while the hold that took them lasts. */
export interface NoticeMarks {
  readonly subjects: readonly string[];
  readonly ends: number;
}

export interface RegistrationStateDeps {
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
  readonly closeSubjects: (sessionID: string, subjects: readonly string[]) => void;
  readonly roleTopics: RoleTopicFollows;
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
    }
  ) => Promise<RoleClaimOutcome>;
  readonly reassertRole: (role: string, afterOutage: boolean) => Promise<RoleReassertion>;
  readonly noteNoticesClosed: (role: string) => void;

  readonly readRoleHolder: (role: string) => Promise<RoleHolderRead>;
  readonly readInterest: (sessionID: string) => Promise<InterestRead>;
  readonly unregisterTopics: UnregisterTopics;

  readonly connect: () => Promise<SessionInbound>;
  readonly subscribe: (topic: string) => Promise<boolean>;
}

interface TaskRefusal {
  readonly claimAdopted: boolean;
}

/** The hold and visit a role move started from: a late answer to the move acts only while they still stand. */
export interface HoldMark {
  readonly topic: string | undefined;
  readonly holdID: string | undefined;
  readonly generation: number;
  readonly binds: number;
  readonly visit: RegistrationVisit;
}

export interface RegistrationState {
  readonly clientInstanceID: string;
  readonly passes: TaskQueue<TaskHandle, TaskRefusal>;
  readonly roleMoves: TaskQueue<TaskHandle, TaskRefusal>;

  readonly refreshRegistration: (input: RegistrationInput) => Promise<SubscribeResult>;
  readonly registrationFresherThan: (sessionID: string, ms: number) => boolean;
  readonly deregister: (sessionID: string, timeoutMs?: number) => Promise<void>;
  readonly handBackAllHolds: (log: RegistrationStateLog) => Promise<void>;
  readonly clearRefusal: (sessionID: string) => void;
  readonly endUnwantedRole: (
    host: string,
    recordedRole: string | null | undefined,
    lineage: readonly string[]
  ) => void;
  /** The host leaves a session: the subjects of its own opening of a role it does not hold leave that session's listener row, and the opening stays its own. */
  readonly leaveRoleTopics: (sessionID: string) => void;
  /** Closes the session's own opening of a role it does not hold and forgets that session's clocks of it; answers every subject it wanted. */
  readonly closeOwnOpening: (sessionID: string) => readonly string[];
  readonly markRoleBoundSubjects: (
    subjects: readonly string[],
    role: string
  ) => NoticeMarks | undefined;
  readonly unmarkRoleBoundSubjects: (marks: NoticeMarks) => void;
  /** The identity of the opening that stands now, which a send keeps to judge its own answer by. */
  readonly roleOpening: () => number;
  /** A refusal naming subjects the role followed in the opening given: while that opening stands, they leave it and the notices; answers those it followed. */
  readonly refuseRoleSubjects: (subjects: readonly string[], opening: number) => readonly string[];
  /** A removal the listener made of subjects the role follows: they leave its opening and notices; answers those it followed. */
  readonly unfollowRoleSubjects: (subjects: readonly string[]) => readonly string[];
  /**
   * Decides, for a registration or recovery of the session given, whether a hold continues into it, which the
   * session's records decide, and binds such a hold to it; a subject the role then follows into it and keeps no
   * clock of yet starts from the session's existing delivery clock of it, or from now.
   */
  readonly carryRole: (
    host: string,
    recordedRole: () => string | null | undefined,
    lineage: readonly string[],
    existingClocks: () => Readonly<Record<string, number>>
  ) => void;
  /** The subjects the role follows into the session given: its own opening of a role it does not hold, and the opening and notices of a hold bound to it. */
  readonly roleSubjects: (sessionID: string) => readonly string[];
  /** The subjects the role follows into the session given, counting a hold its records show continues into it as the next registration will bind it; binds nothing. */
  readonly carriedRoleSubjects: (
    host: string,
    recordedRole: () => string | null | undefined,
    lineage: readonly string[]
  ) => readonly string[];
  /** Whether the role's opening owes the session given a registration that carries it. */
  readonly roleOwed: (sessionID: string) => boolean;
  /** A closing relay's clocks for the subjects the role follows, kept for the session that relay served. */
  readonly keepRoleClocks: (sessionID: string, clocks: Readonly<Record<string, number>>) => void;
  readonly roleClocks: (sessionID: string) => Readonly<Record<string, number>>;
  /** A decision that the role's subjects given are not the session's: forgets that session's clocks of them. */
  readonly ruleOutRoleClocks: (sessionID: string, subjects: readonly string[]) => void;
  readonly recordClaimAfterDeadline: (topic: string, sessionID: string) => void;
  readonly adoptClaimAfterSessionMoved: (
    topic: string,
    sessionID: string,
    mark: HoldMark
  ) => Promise<boolean>;
  readonly holdMark: () => HoldMark;
  /** Whether the host is still on the visit given, and the plugin bound to it. */
  readonly inVisit: (visit: RegistrationVisit) => boolean;

  readonly heldRole: () => string | undefined;
  readonly holdsRoleTopic: (topic: string) => boolean;
  readonly holdSessionID: () => string | undefined;
  readonly isRoleBound: (subject: string) => boolean;
  readonly pluginRoleSubjects: () => readonly string[];
  readonly refusalFor: (sessionID: string) => string | undefined;
  readonly roleEndCount: () => number;
  readonly holdIsUnconfirmed: () => boolean;
  readonly establishedFor: () => string;
  readonly inboundOpenVisit: () => RegistrationVisit | undefined;
  readonly roleSettledSession: () => string;
}

export function createRegistrationState(deps: RegistrationStateDeps): RegistrationState {
  const clientInstanceID = newClientInstanceID();

  let claimedRoleTopic: string | undefined;
  let claimedRoleSessionID: string | undefined;
  let holdUnconfirmed = false;
  const holds = createHandBackLedger({
    client: deps.client,
    clientInstanceID,
    warn: (message, context) => deps.log.warn(message, context),
  });
  const refusedRoles = new Map<string, string>();
  let roleNoticesFor: string | undefined;
  const roleNoticeSubjects = new Set<string>();
  const roleClockStore = new Map<string, Map<string, number>>();
  let holdRecord: string | undefined;
  let holdGeneration = 0;
  let holdBinds = 0;
  let roleEnds = 0;
  let registeredFor = "";
  let registeredAt = -Infinity;
  let establishedSession = "";
  let roleSettledFor = "";
  const agentSessions = new Set<string>();
  let inboundOpenFor: RegistrationVisit | undefined;

  const heldRole = (): string | undefined => claimedRoleTopic?.slice(ROLE_TOPIC_PREFIX.length);
  const sameRole = (one: string, other: string): boolean =>
    listenerRoleKey(one) === listenerRoleKey(other);
  const holdsRoleTopic = (topic: string): boolean =>
    claimedRoleTopic !== undefined &&
    topic.startsWith(ROLE_TOPIC_PREFIX) &&
    sameRole(
      claimedRoleTopic.slice(ROLE_TOPIC_PREFIX.length),
      topic.slice(ROLE_TOPIC_PREFIX.length)
    );
  const isRoleBound = (subject: string): boolean =>
    roleNoticeSubjects.has(subject) || deps.roleTopics.roleOnly(subject);

  const inVisit = (visit: RegistrationVisit): boolean =>
    deps.sessionOpen(visit.session) && deps.visit() === visit;

  const holdContinues = (
    host: string,
    recordedRole: string | null | undefined,
    lineage: readonly string[]
  ): boolean | undefined => {
    const held = heldRole();
    const holdID = claimedRoleSessionID;
    if (held === undefined || holdID === undefined) return undefined;
    if (recordedRole !== undefined) return recordedRole === held;
    return holdID === host || lineage.includes(holdID);
  };

  const bindHold = (sessionID: string): void => {
    if (holdRecord === sessionID) return;
    holdRecord = sessionID;
    holdGeneration += 1;
    holdBinds += 1;
  };

  const ownsOpening = (sessionID: string): boolean => {
    const opening = deps.roleTopics.role();
    if (opening?.sessionID !== sessionID) return false;
    const held = heldRole();
    return held === undefined || !sameRole(held, opening.role);
  };
  const carriesOpening = (sessionID: string): boolean => {
    if (ownsOpening(sessionID)) return true;
    const opening = deps.roleTopics.role();
    const held = heldRole();
    return (
      held !== undefined &&
      holdRecord === sessionID &&
      opening !== undefined &&
      sameRole(held, opening.role)
    );
  };
  const roleSubjects = (sessionID: string): readonly string[] => {
    const subjects = carriesOpening(sessionID) ? [...deps.roleTopics.subjects()] : [];
    if (claimedRoleTopic !== undefined && holdRecord === sessionID) {
      subjects.push(...roleNoticeSubjects);
    }
    return [...new Set(subjects)];
  };
  const ruleOutRoleClocks = (sessionID: string, subjects: readonly string[]): void => {
    const kept = roleClockStore.get(sessionID);
    for (const subject of subjects) kept?.delete(subject);
  };

  const landHold = (topic: string, sessionID: string): void => {
    const opening = deps.roleTopics.role();
    const continuing = claimedRoleTopic !== undefined && holdRecord === sessionID;
    claimedRoleTopic = topic;
    claimedRoleSessionID = sessionID;
    holdRecord = sessionID;
    holdGeneration += 1;
    const role = heldRole();
    if (role === undefined) return;
    if (
      opening !== undefined &&
      opening.sessionID !== sessionID &&
      !continuing &&
      sameRole(opening.role, role)
    ) {
      ruleOutRoleClocks(opening.sessionID, deps.roleTopics.close());
    }
    const dropped = deps.roleTopics.open(role, sessionID);
    if (dropped.length > 0) deps.closeSubjects(sessionID, dropped);
  };

  const endRole = (): void => {
    const held = holdRecord ?? deps.roleTopics.role()?.sessionID ?? "";
    const closed = [...new Set([...roleNoticeSubjects, ...deps.roleTopics.close()])];
    claimedRoleTopic = undefined;
    claimedRoleSessionID = undefined;
    holdRecord = undefined;
    holdGeneration += 1;
    roleEnds += 1;
    roleNoticeSubjects.clear();
    roleClockStore.clear();
    if (closed.length > 0) deps.closeSubjects(held, closed);
  };

  const refreshRegistration = (input: RegistrationInput): Promise<SubscribeResult> => {
    holds.adoptFor(input.sessionID);
    deps.roleTopics.registered(input.topics);
    return deps
      .client()
      .subscribe({ ...input, clientInstanceID })
      .then((result) => {
        registeredFor = input.sessionID;
        registeredAt = Date.now();
        return result;
      });
  };

  const moveHold = async (
    topic: string,
    sessionID: string,
    mark: HoldMark,
    recordClaim?: () => void
  ): Promise<void> => {
    const movedOff = mark.topic === topic ? undefined : mark.topic;
    if (movedOff !== undefined) endRole();
    landHold(topic, sessionID);
    recordClaim?.();
    if (movedOff !== undefined && mark.holdID) {
      await holds.handBackOrAbandon(movedOff, mark.holdID, {
        topic: movedOff,
        sessionID: mark.holdID,
      });
    }
  };

  const holdMark = (): HoldMark => ({
    topic: claimedRoleTopic,
    holdID: claimedRoleSessionID,
    generation: holdGeneration,
    binds: holdBinds,
    visit: deps.visit(),
  });

  const adoptClaimAfterSessionMoved = async (
    topic: string,
    sessionID: string,
    mark: HoldMark
  ): Promise<boolean> => {
    const continued =
      claimedRoleTopic !== undefined && claimedRoleTopic === mark.topic && holdBinds !== mark.binds;
    if (!continued && (holdGeneration === mark.generation || deps.sessionOpen(sessionID))) {
      await moveHold(
        topic,
        sessionID,
        mark,
        deps.sessionOpen(sessionID)
          ? () =>
              deps.appendRoleClaimEntry({
                role: topic.slice(ROLE_TOPIC_PREFIX.length),
                sessionID,
                clientInstanceID,
              })
          : undefined
      );
      return true;
    }
    if (topic === claimedRoleTopic) {
      claimedRoleSessionID = sessionID;
      return true;
    }
    holds.recordEndedHold(topic, sessionID);
    return false;
  };

  const createHandle = (
    live: () => boolean,
    deadlineAt: number,
    stopped: () => boolean
  ): RunningTask<TaskHandle, TaskRefusal> => {
    let bound: string | undefined;
    let boundVisit: RegistrationVisit | undefined;
    let refused = false;
    const refusal = { claimAdopted: false };
    const acting = (): boolean => {
      if (refused) return false;
      if (
        !stopped() &&
        live() &&
        (bound === undefined || (deps.sessionOpen(bound) && deps.visit() === boundVisit))
      )
        return true;
      refused = true;
      return false;
    };
    const refuse = (message: string): never => {
      refused = true;
      return refuseStep(message);
    };
    const guard = (): void => {
      if (acting()) return;
      refuse(
        stopped()
          ? "the role move refused a step: this session's stop has begun"
          : live()
            ? `the task acting for session ${bound} refused a step: that session is no longer the open one`
            : "the task refused a step: it was abandoned at its deadline"
      );
    };
    const refuseOnceStopping = (message: string): void => {
      if (stopped()) refuse(message);
    };
    const actingFor = (): string => {
      if (bound === undefined) {
        throw new Error("this queued task has not named the session it acts for (actFor)");
      }
      return bound;
    };

    const handBackHeldRole = async (tellUser: boolean): Promise<RoleEnded | undefined> => {
      guard();
      const role = heldRole();
      const holdID = claimedRoleSessionID;
      const topic = claimedRoleTopic;
      if (role === undefined || topic === undefined) return undefined;
      const pluginHeld = roleNoticeSubjects.size > 0;
      endRole();
      if (holdID !== undefined && holdID !== "") {
        await holds.handBackOrAbandon(topic, holdID, { role, sessionID: holdID });
      }
      refuseOnceStopping(`the role move ended role ${role} as the session's stop began`);
      if (tellUser) {
        const host = bound ?? "";
        deps.log.warn("envoy: role ended after a move with no session event", {
          role,
          sessionID: host,
        });
        deps.notify(
          pluginHeld
            ? `envoy: role ${role} ended: the host moved to session ${host} with no session event, and that session's records do not name it; the plugin that opened its notices claims it again on its next session switch or restart`
            : `envoy: role ${role} ended: the host moved to session ${host} with no session event, and that session's records do not name it; if this session should hold it, run envoy_role_set`,
          "warning"
        );
      }
      return { role, pluginHeld };
    };

    const settleEndedHolds = async (wanted: string | undefined): Promise<boolean> => {
      guard();
      const restored = await holds.settleEnded(acting, (hold) => {
        if (
          wanted === undefined ||
          hold.topic !== ROLE_TOPIC_PREFIX + wanted ||
          !deps.sessionOpen(hold.id)
        ) {
          return false;
        }
        landHold(hold.topic, hold.id);
        holdUnconfirmed = true;
        return true;
      });
      guard();
      return restored;
    };

    const claimRole = async (
      role: string,
      options: {
        readonly soft?: boolean;
        readonly previousSessionID?: string;
        readonly retryUnansweredConditionally?: boolean;
        readonly retryState?: RoleClaimRetryState;
      } = {}
    ): Promise<RoleClaimOutcome> => {
      const id = actingFor();
      guard();
      const previousTopic = claimedRoleTopic;
      const topic =
        previousTopic !== undefined &&
        listenerRoleKey(previousTopic.slice(ROLE_TOPIC_PREFIX.length)) === listenerRoleKey(role)
          ? previousTopic
          : ROLE_TOPIC_PREFIX + role;
      const mark = holdMark();
      const result = await deps.client().setRole({
        sessionID: id,
        role,
        soft: options.soft,
        previousSessionID: options.previousSessionID,
        retryUnansweredConditionally: options.retryUnansweredConditionally,
        retryState: options.retryState,
        clientInstanceID,
      });
      refuseOnceStopping(
        `the role move that claimed ${role} for session ${id} ended: the session's stop began while the claim was in flight`
      );
      if (result.claimed) logClaimWarnings(deps.log, role, id, result.warnings);
      if (!live()) {
        if (result.claimed) holds.recordEndedHold(topic, id);
        refuse(
          `the role move that claimed ${role} for session ${id} was abandoned at its deadline while the claim was in flight`
        );
      }
      if (result.claimed) {
        refusedRoles.delete(id);
        holdUnconfirmed = false;
        holds.forgetHoldsOf(topic);
      }
      if (!acting()) {
        if (result.claimed)
          refusal.claimAdopted = await adoptClaimAfterSessionMoved(topic, id, mark);
        refuse(`the session moved on while its claim of role ${role} was in flight`);
      }
      if (!result.claimed && !options.soft) {
        throw new Error(`role ${role} is held by session ${result.holder}; the claim was refused`);
      }
      if (!result.claimed) {
        if (result.holder === id) return { claimed: false };
        endRole();
        const waitingOnReap = await holds.observeAbandonedHold(topic, role, result.holder, live);
        refuseOnceStopping(
          `the role move that claimed ${role} for session ${id} ended: the session's stop began before the refusal was recorded`
        );
        const notRecorded = !live()
          ? "the move was abandoned at its deadline before the refusal was recorded"
          : inVisit(mark.visit)
            ? undefined
            : "the session moved on before the refusal was recorded";
        if (notRecorded === undefined && !waitingOnReap) refusedRoles.set(id, role);
        deps.log.warn(
          notRecorded !== undefined
            ? `envoy: role held by another live session; ${notRecorded}`
            : waitingOnReap
              ? "envoy: role still held by a session this process left; claiming again once the listener reaps it"
              : "envoy: role held by another live session; not reclaimed",
          { role, sessionID: id, holder: result.holder }
        );
        return { claimed: false };
      }
      await moveHold(topic, id, mark, () =>
        deps.appendRoleClaimEntry({
          role: topic.slice(ROLE_TOPIC_PREFIX.length),
          sessionID: id,
          clientInstanceID,
        })
      );
      refuseOnceStopping(
        `the role move that claimed ${role} for session ${id} ended: the session's stop began as the claim landed`
      );
      return { claimed: true, warnings: result.warnings };
    };

    const reassertRole = async (role: string, afterOutage: boolean): Promise<RoleReassertion> => {
      const id = actingFor();
      guard();
      const topic = ROLE_TOPIC_PREFIX + role;
      const client = deps.client();
      const stillHolds = (): boolean => claimedRoleTopic === topic;
      const holding = await client.getRole(role).then(
        (info) => info,
        (error: unknown) => {
          if (error instanceof EnvoyApiError && error.details.status === 404) return undefined;
          throw error;
        }
      );
      guard();
      if (!stillHolds()) return { decided: false };
      if (roleHeldBy(holding, id, clientInstanceID)) {
        return afterOutage ? { decided: true, regain: "reregistered" } : { decided: true };
      }
      const result = await client.setRole({ sessionID: id, role, soft: true, clientInstanceID });
      guard();
      if (!stillHolds()) return { decided: false };
      if (!result.claimed) {
        if (result.holder === id) {
          return { decided: true };
        }
        endRole();
        refusedRoles.set(id, role);
        deps.log.warn("envoy: role re-assertion refused; held by another live session", {
          role,
          sessionID: id,
          holder: result.holder,
        });
        deps.notify(
          `envoy: role ${role} is now held by session ${result.holder}; this session no longer holds it`,
          "warning"
        );
        return { decided: true };
      }
      logClaimWarnings(deps.log, role, id, result.warnings);
      deps.log.warn("envoy: role re-asserted after the listener lost the claim", {
        role,
        sessionID: id,
        previousHolder: holding?.holder ?? null,
      });
      return { decided: true, regain: "reclaimed" };
    };

    const dial = async (): Promise<SessionInbound> => {
      guard();
      const dialled = await deps.dial({ deadlineAt, stopped: () => !acting() });
      if (!acting()) {
        await dialled.close().catch(() => {});
        refuse(
          live()
            ? `the task acting for session ${bound} opened its ${dialled.name} for a session that is no longer the open one; the connection it opened was closed`
            : `the task that opened the ${dialled.name} was abandoned at its deadline while it was being opened; the connection it opened was closed`
        );
      }
      return dialled;
    };

    const connect = async (): Promise<SessionInbound> => {
      guard();
      const connected = await deps.connect(dial);
      if (!acting()) {
        refuse(
          live()
            ? `the task acting for session ${bound} took its ${connected.name} for a session that is no longer the open one`
            : `the task that took the ${connected.name} was abandoned at its deadline while the connection was made`
        );
      }
      return connected;
    };

    const handle: TaskHandle = {
      actFor: (id) => {
        if (bound !== undefined) {
          throw new Error(
            `this queued task already acts for session ${bound} and cannot act for ${id}`
          );
        }
        bound = id;
        boundVisit = deps.visit();
      },
      check: guard,
      register: (input) => {
        guard();
        return refreshRegistration(input);
      },
      markEstablished: (id) => {
        guard();
        establishedSession = id;
      },
      forgetOtherAgentSessions: (host) => {
        guard();
        const closed: string[] = [];
        for (const other of agentSessions) {
          if (other === host) continue;
          closed.push(other);
          agentSessions.delete(other);
          if (inboundOpenFor?.session === other) inboundOpenFor = undefined;
        }
        return closed;
      },
      markAgentSessionOpen: (id) => {
        guard();
        agentSessions.add(id);
      },
      markInboundOpen: (visit) => {
        guard();
        inboundOpenFor = visit;
      },
      markRoleSettled: (id) => {
        guard();
        roleSettledFor = id;
      },
      handBackHeldRole,
      settleEndedHolds,
      claimRole,
      reassertRole,
      noteNoticesClosed: (role) => {
        guard();
        if (
          roleNoticesFor === undefined ||
          listenerRoleKey(roleNoticesFor) !== listenerRoleKey(role) ||
          roleNoticeSubjects.size > 0
        )
          return;
        roleNoticesFor = undefined;
        deps.notify(
          `envoy: role ${role} is held again, but the notices a plugin opened for it stay closed until that plugin claims it again on its next session switch or restart`,
          "warning"
        );
      },
      ...createListenerReads({ guard, client: deps.client, log: deps.log }),
      connect,
      subscribe: async (topic) => {
        guard();
        const opened = await deps.subscribeTopic(topic, connect);
        guard();
        return opened;
      },
    };

    return { handle, refusal };
  };

  return {
    clientInstanceID,
    passes: createQueue(deps.deadlineMs, (live, deadlineAt) =>
      createHandle(live, deadlineAt, () => false)
    ),
    roleMoves: createQueue(deps.deadlineMs, (live, deadlineAt) =>
      createHandle(live, deadlineAt, deps.stopping)
    ),

    refreshRegistration,
    registrationFresherThan: (sessionID, ms) =>
      registeredFor === sessionID && Date.now() - registeredAt < ms,
    deregister: async (sessionID, timeoutMs) => {
      await deps.client().unregisterSession({
        sessionID,
        clientInstanceID,
        ...(timeoutMs === undefined ? {} : { timeoutMs }),
      });
    },
    handBackAllHolds: (log) =>
      holds.handBackAll(
        claimedRoleTopic === undefined || !claimedRoleSessionID
          ? undefined
          : { topic: claimedRoleTopic, id: claimedRoleSessionID },
        (message, context) => log.warn(message, context)
      ),
    clearRefusal: (sessionID) => {
      refusedRoles.delete(sessionID);
    },
    endUnwantedRole: (host, recordedRole, lineage) => {
      const topic = claimedRoleTopic;
      const holdID = claimedRoleSessionID;
      const continues = holdContinues(host, recordedRole, lineage);
      if (continues === undefined || topic === undefined || holdID === undefined) return;
      if (continues) {
        bindHold(host);
        return;
      }
      endRole();
      if (holdID !== "") holds.recordEndedHold(topic, holdID);
    },
    leaveRoleTopics: (sessionID) => {
      if (!ownsOpening(sessionID)) return;
      const left = deps.roleTopics.subjects();
      if (left.length > 0) deps.closeSubjects(sessionID, left);
    },
    closeOwnOpening: (sessionID) => {
      if (!ownsOpening(sessionID)) return [];
      ruleOutRoleClocks(sessionID, deps.roleTopics.subjects());
      return deps.roleTopics.close();
    },
    markRoleBoundSubjects: (subjects, role) => {
      if (!holdsRoleTopic(ROLE_TOPIC_PREFIX + role)) return undefined;
      const marked = subjects.filter((subject) => !roleNoticeSubjects.has(subject));
      for (const subject of marked) roleNoticeSubjects.add(subject);
      roleNoticesFor = role;
      return { subjects: marked, ends: roleEnds };
    },
    unmarkRoleBoundSubjects: (marks) => {
      if (roleEnds !== marks.ends) return;
      for (const subject of marks.subjects) roleNoticeSubjects.delete(subject);
    },
    roleOpening: deps.roleTopics.generation,
    refuseRoleSubjects: (subjects, opening) => {
      if (opening !== deps.roleTopics.generation()) return [];
      const followed = subjects.filter(
        (subject) => deps.roleTopics.has(subject) || roleNoticeSubjects.has(subject)
      );
      deps.roleTopics.refuse(followed);
      for (const subject of followed) roleNoticeSubjects.delete(subject);
      return followed;
    },
    unfollowRoleSubjects: (subjects) => {
      const removed = new Set(deps.roleTopics.unfollow(subjects));
      for (const subject of subjects) {
        if (roleNoticeSubjects.delete(subject)) removed.add(subject);
      }
      return [...removed];
    },
    carryRole: (host, recordedRole, lineage, existingClocks) => {
      if (
        claimedRoleTopic !== undefined &&
        holdRecord !== host &&
        holdContinues(host, recordedRole(), lineage) === true
      ) {
        bindHold(host);
      }
      const unclocked = roleSubjects(host).filter(
        (subject) => roleClockStore.get(host)?.has(subject) !== true
      );
      if (unclocked.length === 0) return;
      const clocks = roleClockStore.get(host) ?? new Map<string, number>();
      const existing = existingClocks();
      const now = Date.now();
      for (const subject of unclocked) clocks.set(subject, existing[subject] ?? now);
      roleClockStore.set(host, clocks);
    },
    roleSubjects,
    carriedRoleSubjects: (host, recordedRole, lineage) => {
      const opening = deps.roleTopics.role();
      const held = heldRole();
      if (
        held === undefined ||
        holdRecord === host ||
        holdContinues(host, recordedRole(), lineage) !== true
      ) {
        return roleSubjects(host);
      }
      const subjects = [...roleSubjects(host), ...roleNoticeSubjects];
      if (opening !== undefined && sameRole(opening.role, held)) {
        subjects.push(...deps.roleTopics.subjects());
      }
      return [...new Set(subjects)];
    },
    roleOwed: (sessionID) => deps.roleTopics.owed() && carriesOpening(sessionID),
    keepRoleClocks: (sessionID, clocks) => {
      const kept = roleClockStore.get(sessionID) ?? new Map<string, number>();
      for (const [subject, clock] of Object.entries(clocks)) {
        if (deps.roleTopics.has(subject) || roleNoticeSubjects.has(subject)) {
          kept.set(subject, clock);
        }
      }
      if (kept.size > 0) roleClockStore.set(sessionID, kept);
    },
    roleClocks: (sessionID) => Object.fromEntries(roleClockStore.get(sessionID) ?? []),
    ruleOutRoleClocks,
    recordClaimAfterDeadline: holds.recordEndedHold,
    adoptClaimAfterSessionMoved,
    holdMark,
    inVisit,

    heldRole,
    holdsRoleTopic,
    holdSessionID: () => claimedRoleSessionID,
    isRoleBound,
    pluginRoleSubjects: () => [...roleNoticeSubjects],
    refusalFor: (sessionID) => refusedRoles.get(sessionID),
    roleEndCount: () => roleEnds,
    holdIsUnconfirmed: () => holdUnconfirmed,
    establishedFor: () => establishedSession,
    inboundOpenVisit: () => inboundOpenFor,
    roleSettledSession: () => roleSettledFor,
  };
}
