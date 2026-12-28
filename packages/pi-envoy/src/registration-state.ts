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
import { listenerRoleKey, listenerRoleTopicKey } from "./listener-role-name";
import type { RoleTopicAuthority, RoleTopicFollows } from "./role-topics";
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
  readonly roleEnded: (sessionID: string, role: string) => void;
  readonly roleObserved: (sessionID: string, role: string) => void;
  readonly holdTopicsReady: (sessionID: string, role: string) => boolean;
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
  readonly holdContinues: (
    host: string,
    recordedRole: string | null | undefined,
    lineage: readonly string[]
  ) => boolean;
  readonly holdTopicsAuthorized: (sessionID: string, role: string) => boolean;
  readonly withdrawHoldTopics: (sessionID: string, role: string) => void;
  readonly roleDecisionRevision: () => number;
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
  let holdAuthority: RoleTopicAuthority | "withdrawn" | undefined;
  const holds = createHandBackLedger({
    client: deps.client,
    clientInstanceID,
    warn: (message, context) => deps.log.warn(message, context),
  });
  const refusedRoles = new Map<string, string>();
  let roleNoticesFor: string | undefined;
  const roleNoticeSubjects = new Set<string>();
  let roleEnds = 0;
  let roleDecisions = 0;
  let registeredFor = "";
  let registeredAt = -Infinity;
  let establishedSession = "";
  let roleSettledFor = "";
  const agentSessions = new Set<string>();
  let inboundOpenFor: RegistrationVisit | undefined;

  const heldRole = (): string | undefined => claimedRoleTopic?.slice(ROLE_TOPIC_PREFIX.length);
  const holdsRoleTopic = (topic: string): boolean =>
    claimedRoleTopic !== undefined &&
    topic.startsWith(ROLE_TOPIC_PREFIX) &&
    listenerRoleTopicKey(claimedRoleTopic) === listenerRoleTopicKey(topic);
  const holdTopicsAuthorized = (sessionID: string, role: string): boolean =>
    (holdAuthority === "confirmed" || holdAuthority === "continuing") &&
    claimedRoleSessionID === sessionID &&
    claimedRoleTopic !== undefined &&
    listenerRoleTopicKey(claimedRoleTopic) === listenerRoleKey(role);
  const advanceRoleDecision = (sessionID: string): void => {
    if (deps.visit().session === sessionID) roleDecisions += 1;
  };
  const observeRole = (sessionID: string, role: string): void => {
    advanceRoleDecision(sessionID);
    deps.roleObserved(sessionID, listenerRoleKey(role));
  };
  const roleEnded = (sessionID: string, role: string): void => {
    advanceRoleDecision(sessionID);
    deps.roleTopics.ended(role, sessionID);
    deps.roleEnded(sessionID, listenerRoleKey(role));
  };
  const closeAndEndOpening = (sessionID: string, role: string): readonly string[] => {
    const opened = deps.roleTopics.role();
    const closed =
      opened !== undefined &&
      opened.sessionID === sessionID &&
      listenerRoleKey(opened.role) === listenerRoleKey(role)
        ? deps.roleTopics.close()
        : [];
    roleEnded(sessionID, role);
    return closed;
  };
  const isRoleBound = (subject: string): boolean =>
    roleNoticeSubjects.has(subject) || deps.roleTopics.roleOnly(subject);
  const holdContinues = (
    host: string,
    recordedRole: string | null | undefined,
    lineage: readonly string[]
  ): boolean => {
    const held = heldRole();
    const holdID = claimedRoleSessionID;
    if (held === undefined || holdID === undefined) return false;
    return recordedRole === undefined
      ? holdID === host || lineage.includes(holdID)
      : recordedRole !== null && listenerRoleKey(recordedRole) === listenerRoleKey(held);
  };

  const landHold = (topic: string, sessionID: string, decision: RoleTopicAuthority): void => {
    const previousID = claimedRoleSessionID;
    const previousRole = heldRole();
    const role = topic.slice(ROLE_TOPIC_PREFIX.length);
    const inherits =
      decision === "continuing" &&
      previousID !== undefined &&
      holdTopicsAuthorized(previousID, role);
    const opens = deps.holdTopicsReady(sessionID, role);
    if (previousID !== undefined && previousID !== sessionID && previousRole !== undefined)
      roleEnded(previousID, previousRole);
    const authority: RoleTopicAuthority =
      decision === "confirmed" ? "confirmed" : inherits ? "continuing" : "unconfirmed";
    claimedRoleTopic = topic;
    claimedRoleSessionID = sessionID;
    holdAuthority = authority;
    advanceRoleDecision(sessionID);
    if (decision === "confirmed") {
      deps.roleObserved(sessionID, listenerRoleKey(role));
      deps.roleTopics.ended(role, sessionID);
    }
    if (!opens || !deps.sessionOpen(sessionID)) return;
    const dropped = deps.roleTopics.open(role, sessionID, authority);
    if (dropped.length > 0) deps.closeSubjects(sessionID, dropped);
  };

  const endRole = (): void => {
    const held = claimedRoleSessionID ?? "";
    const role = heldRole();
    const current = holdAuthority;
    const withdrawn = current === "withdrawn";
    const authority = withdrawn ? "continuing" : current;
    const heldSubjects =
      held !== "" &&
      role !== undefined &&
      authority !== undefined &&
      (withdrawn || holdTopicsAuthorized(held, role))
        ? deps.roleTopics.prepare(role, held, authority).subjects
        : [];
    const ownOpening = held !== "" && role !== undefined ? closeAndEndOpening(held, role) : [];
    const closed = [...new Set([...roleNoticeSubjects, ...heldSubjects, ...ownOpening])];
    claimedRoleTopic = undefined;
    claimedRoleSessionID = undefined;
    holdAuthority = undefined;
    roleEnds += 1;
    roleNoticeSubjects.clear();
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
    previousTopic: string | undefined,
    previousHoldID: string | undefined,
    recordClaim?: () => void
  ): Promise<void> => {
    const movedOff =
      previousTopic === undefined ||
      listenerRoleTopicKey(previousTopic) === listenerRoleTopicKey(topic)
        ? undefined
        : previousTopic;
    if (movedOff !== undefined) endRole();
    landHold(topic, sessionID, "confirmed");
    recordClaim?.();
    if (movedOff !== undefined && previousHoldID) {
      await holds.handBackOrAbandon(movedOff, previousHoldID, {
        topic: movedOff,
        sessionID: previousHoldID,
      });
    }
  };

  const createHandle = (
    live: () => boolean,
    deadlineAt: number,
    stopped: () => boolean,
    { roleMove }: { readonly roleMove: boolean }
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
        if (claimedRoleSessionID === hold.id && holdsRoleTopic(hold.topic)) return "drop";
        if (
          wanted === undefined ||
          listenerRoleTopicKey(hold.topic) !== listenerRoleKey(wanted) ||
          !deps.sessionOpen(hold.id)
        ) {
          return "release";
        }
        if (claimedRoleTopic !== undefined) return "defer";
        if (!deps.holdTopicsReady(hold.id, wanted)) return "defer";
        landHold(hold.topic, hold.id, "unconfirmed");
        return "adopt";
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
        previousTopic !== undefined && listenerRoleTopicKey(previousTopic) === listenerRoleKey(role)
          ? previousTopic
          : ROLE_TOPIC_PREFIX + role;
      const previousHoldID = claimedRoleSessionID;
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
        holds.forgetHoldsOf(topic);
      }
      if (!deps.sessionOpen(id)) {
        if (result.claimed) {
          await moveHold(topic, id, previousTopic, previousHoldID);
          refusal.claimAdopted = true;
        }
        refuse(`the session moved on while its claim of role ${role} was in flight`);
      }
      if (!result.claimed && result.holder === id) observeRole(id, role);
      if (!result.claimed && !options.soft) {
        if (result.holder !== id) {
          if (claimedRoleSessionID === id && holdsRoleTopic(topic)) endRole();
          else {
            const closed = closeAndEndOpening(id, role);
            if (closed.length > 0) deps.closeSubjects(id, closed);
          }
        }
        throw new Error(`role ${role} is held by session ${result.holder}; the claim was refused`);
      }
      if (!result.claimed) {
        if (result.holder === id) {
          if (
            previousTopic !== undefined &&
            listenerRoleTopicKey(previousTopic) === listenerRoleTopicKey(topic) &&
            previousHoldID !== id
          ) {
            landHold(topic, id, "continuing");
          }
          return { claimed: false };
        }
        const addressedHold = claimedRoleSessionID === id && holdsRoleTopic(topic);
        endRole();
        if (!addressedHold) {
          const closed = closeAndEndOpening(id, role);
          if (closed.length > 0) deps.closeSubjects(id, closed);
        }
        const waitingOnReap = await holds.observeAbandonedHold(topic, role, result.holder, live);
        refuseOnceStopping(
          `the role move that claimed ${role} for session ${id} ended: the session's stop began before the refusal was recorded`
        );
        const notRecorded = !live()
          ? "the move was abandoned at its deadline before the refusal was recorded"
          : deps.sessionOpen(id)
            ? undefined
            : "the session moved on before the refusal was recorded";
        if (notRecorded === undefined && !waitingOnReap) {
          refusedRoles.set(id, role);
        }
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
      await moveHold(topic, id, previousTopic, previousHoldID, () =>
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
      const stillHolds = (): boolean => holdsRoleTopic(topic);
      const holding = await client.getRole(role).then(
        (info) => info,
        (error: unknown) => {
          if (error instanceof EnvoyApiError && error.details.status === 404) return undefined;
          throw error;
        }
      );
      guard();
      if (holding === undefined || holding.holder === id) observeRole(id, role);
      if (!stillHolds()) return { decided: false };
      if (roleHeldBy(holding, id, clientInstanceID)) {
        return afterOutage ? { decided: true, regain: "reregistered" } : { decided: true };
      }
      if (!deps.holdTopicsReady(id, role)) return { decided: false };
      const result = await client.setRole({ sessionID: id, role, soft: true, clientInstanceID });
      guard();
      if (!stillHolds()) return { decided: false };
      if (!result.claimed) {
        if (result.holder === id) {
          observeRole(id, role);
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
      landHold(topic, id, "confirmed");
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
        if (roleMove) advanceRoleDecision(id);
      },
      check: guard,
      acting,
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
      createHandle(live, deadlineAt, () => false, { roleMove: false })
    ),
    roleMoves: createQueue(deps.deadlineMs, (live, deadlineAt) =>
      createHandle(live, deadlineAt, deps.stopping, { roleMove: true })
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
      if (topic === undefined || holdID === undefined || holdContinues(host, recordedRole, lineage))
        return;
      endRole();
      if (holdID !== "") holds.recordEndedHold(topic, holdID);
    },
    holdContinues,
    markRoleBoundSubjects: (subjects, role) => {
      const marked: string[] = [];
      for (const subject of subjects) {
        if (roleNoticeSubjects.has(subject)) continue;
        roleNoticeSubjects.add(subject);
        marked.push(subject);
      }
      roleNoticesFor = role;
      return marked;
    },
    unmarkRoleBoundSubjects: (subjects) => {
      for (const subject of subjects) roleNoticeSubjects.delete(subject);
    },
    recordClaimAfterDeadline: holds.recordEndedHold,
    adoptClaimAfterSessionMoved: moveHold,

    heldRole,
    holdsRoleTopic,
    holdTopicsAuthorized,
    withdrawHoldTopics: (sessionID, role) => {
      if (holdTopicsAuthorized(sessionID, role)) holdAuthority = "withdrawn";
    },
    roleDecisionRevision: () => roleDecisions,
    holdSessionID: () => claimedRoleSessionID,
    isRoleBound,
    pluginRoleSubjects: () => [...roleNoticeSubjects],
    refusalFor: (sessionID) => refusedRoles.get(sessionID),
    roleEndCount: () => roleEnds,
    holdIsUnconfirmed: () => holdAuthority !== undefined && holdAuthority !== "confirmed",
    establishedFor: () => establishedSession,
    inboundOpenVisit: () => inboundOpenFor,
    roleSettledSession: () => roleSettledFor,
  };
}
