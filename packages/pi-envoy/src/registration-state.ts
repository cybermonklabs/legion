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
import type { RoleOpening, RoleTopicFollows } from "./role-topics";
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

/** The role fields of one session's record of its follow state, and how to follow or drop in it. */
export interface RoleRecord {
  readonly roleTopics: RoleTopicFollows;
  readonly notices: Set<string>;
  readonly follow: (topic: string) => readonly string[];
  readonly drop: (subject: string) => void;
  /** A role opening that followed the subject left this record, so the subject keeps its clock, undecided. */
  readonly suspend: (subject: string) => void;
}

/** A plugin notice subscription's marks, made in the record of the session that held the role: it owns them while that hold lasts. */
export interface NoticeMarks {
  readonly sessionID: string;
  readonly subjects: readonly string[];
  readonly ends: number;
}

export interface RegistrationStateDeps {
  readonly client: () => EnvoyClient;
  readonly sessionOpen: (id: string) => boolean;
  readonly hostSession: () => string;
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
  readonly roleRecord: (sessionID: string) => RoleRecord;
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
  readonly continueHeldRole: (
    host: string,
    recordedRole: string | null | undefined,
    lineage: readonly string[]
  ) => void;
  readonly leaveRoleTopics: (sessionID: string) => void;
  readonly markRoleBoundSubjects: (
    subjects: readonly string[],
    role: string
  ) => NoticeMarks | undefined;
  readonly unmarkRoleBoundSubjects: (marks: NoticeMarks, followed: readonly string[]) => void;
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
  readonly holdRecordID: () => string | undefined;
  readonly isRoleBound: (sessionID: string, subject: string) => boolean;
  readonly pluginRoleSubjects: (sessionID: string) => readonly string[];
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
  let holdRecord: string | undefined;
  let holdGeneration = 0;
  let roleEnds = 0;
  let registeredFor = "";
  let registeredAt = -Infinity;
  let establishedSession = "";
  let roleSettledFor = "";
  const agentSessions = new Set<string>();
  let inboundOpenFor: RegistrationVisit | undefined;

  const heldRole = (): string | undefined => claimedRoleTopic?.slice(ROLE_TOPIC_PREFIX.length);
  const isRoleBound = (sessionID: string, subject: string): boolean => {
    const record = deps.roleRecord(sessionID);
    return record.notices.has(subject) || record.roleTopics.roleOnly(subject);
  };
  const holdNotices = (): number =>
    holdRecord === undefined ? 0 : deps.roleRecord(holdRecord).notices.size;

  const inVisit = (visit: RegistrationVisit): boolean =>
    deps.sessionOpen(visit.session) && deps.visit() === visit;

  const moveRoleRecord = (from: string, to: string): RoleOpening | undefined => {
    const left = deps.roleRecord(from);
    const into = deps.roleRecord(to);
    const { roleOnly, opening } = left.roleTopics.handOver();
    for (const subject of roleOnly) left.suspend(subject);
    for (const subject of left.notices) {
      left.suspend(subject);
      into.notices.add(subject);
      into.follow(subject);
    }
    left.notices.clear();
    return opening;
  };

  const openHeldRole = (sessionID: string, reopening: boolean): void => {
    const carried =
      holdRecord !== undefined && holdRecord !== sessionID
        ? moveRoleRecord(holdRecord, sessionID)
        : undefined;
    if (holdRecord !== sessionID) holdGeneration += 1;
    holdRecord = sessionID;
    const role = heldRole();
    if (role === undefined) return;
    const record = deps.roleRecord(sessionID);
    const dropped = reopening
      ? record.roleTopics.reopen(role, sessionID, carried)
      : record.roleTopics.open(role, sessionID, carried);
    for (const subject of dropped) record.drop(subject);
    if (dropped.length > 0) deps.closeSubjects(sessionID, dropped);
  };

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

  const landHold = (topic: string, sessionID: string): void => {
    claimedRoleTopic = topic;
    claimedRoleSessionID = sessionID;
    holdGeneration += 1;
    openHeldRole(sessionID, false);
  };

  const closeRoleRecord = (sessionID: string): void => {
    const record = deps.roleRecord(sessionID);
    const closed = [...new Set([...record.notices, ...record.roleTopics.close()])];
    record.notices.clear();
    for (const subject of closed) record.drop(subject);
    if (closed.length > 0) deps.closeSubjects(sessionID, closed);
  };

  const endRole = (claimant?: string): void => {
    const held = holdRecord;
    claimedRoleTopic = undefined;
    claimedRoleSessionID = undefined;
    holdRecord = undefined;
    holdGeneration += 1;
    roleEnds += 1;
    if (held !== undefined) closeRoleRecord(held);
    if (claimant !== undefined && claimant !== held) closeRoleRecord(claimant);
  };

  const refreshRegistration = (input: RegistrationInput): Promise<SubscribeResult> => {
    holds.adoptFor(input.sessionID);
    deps.roleRecord(input.sessionID).roleTopics.registered(input.topics);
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
    if (movedOff !== undefined && holdGeneration === mark.generation) endRole();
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
    visit: deps.visit(),
  });

  const adoptClaimAfterSessionMoved = async (
    topic: string,
    sessionID: string,
    mark: HoldMark
  ): Promise<boolean> => {
    const visit = deps.visit();
    const returned =
      visit !== mark.visit && (visit.session === sessionID || deps.hostSession() === sessionID);
    if (!returned && holdGeneration === mark.generation) {
      await moveHold(topic, sessionID, mark);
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
      const pluginHeld = holdNotices() > 0;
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
        endRole(id);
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
          holdNotices() > 0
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
    continueHeldRole: (host, recordedRole, lineage) => {
      if (holdContinues(host, recordedRole, lineage) === true) openHeldRole(host, true);
    },
    endUnwantedRole: (host, recordedRole, lineage) => {
      const topic = claimedRoleTopic;
      const holdID = claimedRoleSessionID;
      const continues = holdContinues(host, recordedRole, lineage);
      if (continues === undefined || topic === undefined || holdID === undefined) return;
      if (continues) {
        openHeldRole(host, true);
        return;
      }
      endRole();
      if (holdID !== "") holds.recordEndedHold(topic, holdID);
    },
    leaveRoleTopics: (sessionID) => {
      if (holdRecord === sessionID) return;
      const record = deps.roleRecord(sessionID);
      if (record.roleTopics.role() === undefined) return;
      const closed = record.roleTopics.close();
      for (const subject of closed) record.suspend(subject);
      if (closed.length > 0) deps.closeSubjects(sessionID, closed);
    },
    markRoleBoundSubjects: (subjects, role) => {
      if (holdRecord === undefined) return undefined;
      const notices = deps.roleRecord(holdRecord).notices;
      const marked: string[] = [];
      for (const subject of subjects) {
        if (notices.has(subject)) continue;
        notices.add(subject);
        marked.push(subject);
      }
      roleNoticesFor = role;
      return { sessionID: holdRecord, subjects: marked, ends: roleEnds };
    },
    unmarkRoleBoundSubjects: (marks, followed) => {
      if (roleEnds !== marks.ends || holdRecord === undefined) return;
      const record = deps.roleRecord(holdRecord);
      for (const subject of marks.subjects) {
        if (record.notices.delete(subject) && followed.includes(subject)) record.drop(subject);
      }
    },
    recordClaimAfterDeadline: holds.recordEndedHold,
    adoptClaimAfterSessionMoved,
    holdMark,
    inVisit,

    heldRole,
    holdsRoleTopic: (topic) =>
      claimedRoleTopic !== undefined &&
      topic.startsWith(ROLE_TOPIC_PREFIX) &&
      listenerRoleKey(claimedRoleTopic.slice(ROLE_TOPIC_PREFIX.length)) ===
        listenerRoleKey(topic.slice(ROLE_TOPIC_PREFIX.length)),
    holdSessionID: () => claimedRoleSessionID,
    holdRecordID: () => holdRecord,
    isRoleBound,
    pluginRoleSubjects: (sessionID) => [...deps.roleRecord(sessionID).notices],
    refusalFor: (sessionID) => refusedRoles.get(sessionID),
    roleEndCount: () => roleEnds,
    holdIsUnconfirmed: () => holdUnconfirmed,
    establishedFor: () => establishedSession,
    inboundOpenVisit: () => inboundOpenFor,
    roleSettledSession: () => roleSettledFor,
  };
}
