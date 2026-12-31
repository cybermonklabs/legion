import { ROLE_TOPIC_PREFIX } from "@legion/contracts";
import { messageFor } from "@legion/envoy-client/errors";
import type { RegistrationVisit } from "@legion/envoy-client/registration-lane";
import {
  EnvoyApiError,
  type EnvoyClient,
  listenerRoleKey,
  newClientInstanceID,
  type RoleClaimRetryState,
  roleHeldBy,
  type SetRoleInput,
  type SetRoleResult,
  type SubscribeInput,
  type SubscribeResult,
  UNNAMED_HOLDER,
} from "@legion/envoy-client/transport";
import type { RoleRegainReason } from "@legion/pi-shared/role-claim-bridge";
import { createHandBackLedger } from "./hand-back-ledger";
import {
  createListenerReads,
  type InterestRead,
  type RoleHolderRead,
  type UnregisterTopics,
} from "./listener-reads";
import type { RoleTopicFollows } from "./role-topics";
import type { SessionInbound } from "./session-inbound";
import {
  createQueue,
  type RunningTask,
  refuseStep,
  stepWasRefused,
  type TaskQueue,
} from "./task-queue";

export type RegistrationInput = Omit<SubscribeInput, "clientInstanceID">;

export type RoleClaimOutcome =
  | { readonly claimed: true; readonly warnings: readonly string[] }
  | { readonly claimed: false; readonly holder: string };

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
  readonly redialed?: () => void;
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
  /**
   * Envoy's program beside the agent claims the role, keeps it and gives it back. This state then only knows its name:
   * a claim from here has another client instance, so each of the two would take the role from the other.
   */
  readonly programBeside: boolean;
}

const holderText = (holder: string): string =>
  holder === UNNAMED_HOLDER ? holder : `session ${holder}`;

interface RoleEnded {
  readonly role: string;
  readonly pluginHeld: boolean;
}

export interface LeftHold {
  readonly role: string;
  readonly sessionID: string;
  readonly leftBy: string | undefined;
  readonly unanswered: boolean;
}

interface RoleReassertion {
  readonly decided: boolean;
  readonly regain?: RoleRegainReason;
  readonly lostTo?: string;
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
  readonly giveBackLeft: (left: LeftHold) => Promise<boolean>;
  readonly claimRole: (
    role: string,
    options?: {
      readonly soft?: boolean;
      readonly keepsHeldRole?: boolean;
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
  readonly onStartReleased: (watcher: () => void) => void;
  readonly releaseStart: () => boolean;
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
  let holdUnconfirmed = false;
  const holds = createHandBackLedger({
    client: deps.client,
    clientInstanceID,
    programBeside: deps.programBeside,
    warn: (message, context) => deps.log.warn(message, context),
  });
  const askedFor = new Set<string>();
  const askedKey = (role: string, sessionID: string): string =>
    `${listenerRoleKey(role)}@${sessionID}`;
  let claimEnded: Promise<void> = Promise.resolve();
  const refusedRoles = new Map<string, string>();
  let roleNoticesFor: string | undefined;
  const roleNoticeSubjects = new Set<string>();
  let roleEnds = 0;
  let registeredFor = "";
  let registeredAt = -Infinity;
  let establishedSession = "";
  let roleSettledFor = "";
  const agentSessions = new Set<string>();
  let inboundOpenFor: RegistrationVisit | undefined;

  const heldRole = (): string | undefined => claimedRoleTopic?.slice(ROLE_TOPIC_PREFIX.length);
  const isRoleBound = (subject: string): boolean =>
    roleNoticeSubjects.has(subject) || deps.roleTopics.roleOnly(subject);

  const landHold = (topic: string, sessionID: string): void => {
    claimedRoleTopic = topic;
    claimedRoleSessionID = sessionID;
    const role = heldRole();
    if (role === undefined) return;
    const dropped = deps.roleTopics.open(role, sessionID);
    if (dropped.length > 0) deps.closeSubjects(sessionID, dropped);
  };

  const endRole = (): void => {
    const held = claimedRoleSessionID ?? "";
    const closed = [...new Set([...roleNoticeSubjects, ...deps.roleTopics.close()])];
    claimedRoleTopic = undefined;
    claimedRoleSessionID = undefined;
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
    const movedOff = previousTopic === topic ? undefined : previousTopic;
    if (movedOff !== undefined) endRole();
    landHold(topic, sessionID);
    recordClaim?.();
    if (movedOff !== undefined && previousHoldID) {
      await holds.handBackOrAbandon(movedOff, previousHoldID, {
        topic: movedOff,
        sessionID: previousHoldID,
      });
    }
  };

  const createHandle = (
    givenUp: AbortSignal,
    deadlineAt: number,
    stopped: () => boolean
  ): RunningTask<TaskHandle, TaskRefusal> => {
    const live = (): boolean => !givenUp.aborted;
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

    const sendClaim = async (
      claim: Omit<SetRoleInput, "clientInstanceID" | "signal">
    ): Promise<SetRoleResult> => {
      await claimEnded;
      guard();
      const sent = deps.client().setRole({ ...claim, clientInstanceID, signal: givenUp });
      const ended = (): void => undefined;
      claimEnded = sent.then(ended, ended);
      return sent;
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
          listenerRoleKey(hold.topic.slice(ROLE_TOPIC_PREFIX.length)) !== listenerRoleKey(wanted) ||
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

    const handBackLeftRole = async (topic: string, role: string, left: string): Promise<void> => {
      try {
        await holds.handBack(topic, left);
      } catch (error) {
        throw new Error(
          `role ${role} is still held by session ${left}, which this process left, and could not be handed back: ${messageFor(error)}`,
          { cause: error }
        );
      }
      holds.forgetHoldsOf(topic);
    };

    const claimRole = async (
      role: string,
      options: {
        readonly soft?: boolean;
        readonly keepsHeldRole?: boolean;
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
      const previousHoldID = claimedRoleSessionID;
      const land = (): Promise<void> =>
        moveHold(topic, id, previousTopic, previousHoldID, () =>
          deps.appendRoleClaimEntry({
            role: topic.slice(ROLE_TOPIC_PREFIX.length),
            sessionID: id,
            clientInstanceID,
          })
        );
      if (deps.programBeside) {
        await land();
        return { claimed: true, warnings: [] };
      }
      const ask = (): Promise<SetRoleResult> =>
        sendClaim({
          sessionID: id,
          role,
          soft: options.soft,
          previousSessionID: options.previousSessionID,
          retryUnansweredConditionally: options.retryUnansweredConditionally,
          retryState: options.retryState,
        }).catch((error: unknown) => {
          if (!live() && !stepWasRefused(error)) holds.recordEndedHold(topic, id);
          throw error;
        });
      askedFor.add(askedKey(role, id));
      let result = await ask();
      if (
        !result.claimed &&
        !options.soft &&
        result.holder !== id &&
        askedFor.has(askedKey(role, result.holder))
      ) {
        guard();
        await handBackLeftRole(topic, role, result.holder);
        result = await ask();
      }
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
      if (!deps.sessionOpen(id)) {
        if (result.claimed) {
          await moveHold(topic, id, previousTopic, previousHoldID);
          refusal.claimAdopted = true;
        }
        refuse(`the session moved on while its claim of role ${role} was in flight`);
      }
      if (!result.claimed && !options.soft) {
        throw new Error(
          `role ${role} is held by ${holderText(result.holder)}; the claim was refused`
        );
      }
      if (!result.claimed) {
        const { holder } = result;
        if (holder === id || options.keepsHeldRole) return { claimed: false, holder };
        endRole();
        const waitingOnReap = await holds.observeAbandonedHold(topic, role, holder, live);
        refuseOnceStopping(
          `the role move that claimed ${role} for session ${id} ended: the session's stop began before the refusal was recorded`
        );
        const notRecorded = !live()
          ? "the move was abandoned at its deadline before the refusal was recorded"
          : deps.sessionOpen(id)
            ? undefined
            : "the session moved on before the refusal was recorded";
        if (notRecorded === undefined && !waitingOnReap) refusedRoles.set(id, role);
        deps.log.warn(
          notRecorded !== undefined
            ? `envoy: role held by another live session; ${notRecorded}`
            : waitingOnReap
              ? "envoy: role still held by a session this process left; claiming again once the listener reaps it"
              : "envoy: role held by another live session; not reclaimed",
          { role, sessionID: id, holder }
        );
        return { claimed: false, holder };
      }
      await land();
      refuseOnceStopping(
        `the role move that claimed ${role} for session ${id} ended: the session's stop began as the claim landed`
      );
      return { claimed: true, warnings: result.warnings };
    };

    const listenerReads = createListenerReads({ guard, client: deps.client, log: deps.log });

    const giveBackLeft = async ({
      role,
      sessionID,
      leftBy,
      unanswered,
    }: LeftHold): Promise<boolean> => {
      const id = actingFor();
      const isLeft = (other: string | undefined): boolean =>
        other !== undefined && listenerRoleKey(other) === listenerRoleKey(role);
      if (isLeft(heldRole())) return true;
      const topic = ROLE_TOPIC_PREFIX + role;
      if (leftBy === clientInstanceID && !unanswered) return !holds.owes(topic, sessionID);
      guard();
      if (heldRole() === undefined && isLeft(deps.roleTopics.role()?.role)) endRole();
      try {
        if (leftBy === undefined) {
          if (sessionID !== id) return true;
          const read = await listenerReads.readRoleHolder(role);
          if (!read.known) return false;
          if (read.holder !== id) return true;
          const claimed = await sendClaim({ sessionID: id, role, soft: true });
          if (!claimed.claimed) return claimed.holder !== id;
        }
        await holds.handBack(topic, sessionID, leftBy);
        return true;
      } catch (error) {
        guard();
        deps.log.warn(
          "envoy: a role this session left was not handed back; the next pass hands it back",
          { role, sessionID, error: messageFor(error) }
        );
        return false;
      }
    };

    const reassertRole = async (role: string, afterOutage: boolean): Promise<RoleReassertion> => {
      const id = actingFor();
      guard();
      if (deps.programBeside) return { decided: true };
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
      const result = await sendClaim({ sessionID: id, role, soft: true });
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
          `envoy: role ${role} is now held by ${holderText(result.holder)}; this session no longer holds it`,
          "warning"
        );
        return { decided: true, lostTo: result.holder };
      }
      logClaimWarnings(deps.log, role, id, result.warnings);
      deps.log.warn("envoy: role re-asserted after the listener lost the claim", {
        role,
        sessionID: id,
        previousHolder: holding?.holder ?? null,
      });
      return { decided: true, regain: "reclaimed" };
    };

    let startReleased: (() => void) | undefined;
    const releaseStart = (): boolean => {
      startReleased?.();
      return startReleased !== undefined;
    };
    const dial = async (): Promise<SessionInbound> => {
      guard();
      const dialled = await deps.dial({
        deadlineAt,
        stopped: () => !acting(),
        redialed: releaseStart,
      });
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
      giveBackLeft,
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
      ...listenerReads,
      connect,
      onStartReleased: (watcher) => {
        startReleased = watcher;
      },
      releaseStart,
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
    passes: createQueue(deps.deadlineMs, (givenUp, deadlineAt) =>
      createHandle(givenUp, deadlineAt, () => false)
    ),
    roleMoves: createQueue(deps.deadlineMs, (givenUp, deadlineAt) =>
      createHandle(givenUp, deadlineAt, deps.stopping)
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
      const held = heldRole();
      const topic = claimedRoleTopic;
      const holdID = claimedRoleSessionID;
      if (held === undefined || topic === undefined || holdID === undefined) return;
      const carried = holdID === host || lineage.includes(holdID);
      const wanted = recordedRole === undefined ? carried : recordedRole === held;
      if (wanted) return;
      endRole();
      if (holdID !== "") holds.recordEndedHold(topic, holdID);
    },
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
    holdsRoleTopic: (topic) =>
      claimedRoleTopic !== undefined &&
      topic.startsWith(ROLE_TOPIC_PREFIX) &&
      listenerRoleKey(claimedRoleTopic.slice(ROLE_TOPIC_PREFIX.length)) ===
        listenerRoleKey(topic.slice(ROLE_TOPIC_PREFIX.length)),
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
