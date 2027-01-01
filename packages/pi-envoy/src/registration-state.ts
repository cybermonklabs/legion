import { ROLE_TOPIC_PREFIX } from "@legion/contracts";
import { messageFor } from "@legion/envoy-client/errors";
import type { RoleClaimAnswer, SessionRegistry } from "@legion/envoy-client/host/session-registry";
import type { RegistrationVisit } from "@legion/envoy-client/registration-lane";
import {
  EnvoyApiError,
  EnvoyUnreachedError,
  expandSubscriptionTopics,
  listenerRoleKey,
  newClientInstanceID,
  type RoleClaimRetryState,
  roleHeldBy,
  type SetRoleInput,
  type SubscribeInput,
  type SubscribeResult,
  UNNAMED_HOLDER,
} from "@legion/envoy-client/transport";
import type { RoleRegainReason } from "@legion/pi-shared/role-claim-bridge";
import { createHandBackLedger, type Hold } from "./hand-back-ledger";
import { createListenerReads, type InterestRead, type RoleHolderRead } from "./listener-reads";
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
  readonly client: () => SessionRegistry;
  readonly subscribe: (input: SubscribeInput) => Promise<SubscribeResult>;
  readonly sessionOpen: (id: string) => boolean;
  /** Whether the session that is open now continues session `id`, or can still turn out to. */
  readonly mayContinue: (id: string) => boolean;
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
  readonly registering: <Answer>(
    registered: Pick<RegistrationInput, "sessionID" | "topics">,
    send: () => Promise<Answer>
  ) => Promise<Answer>;
  readonly registrationFresherThan: (sessionID: string, ms: number) => boolean;
  readonly deregister: (sessionID: string, timeoutMs?: number) => Promise<void>;
  readonly handBackAllHolds: (log: RegistrationStateLog) => Promise<void>;
  readonly clearRefusal: (sessionID: string) => void;
  readonly endUnwantedRole: (
    host: string,
    recordedRole: string | null | undefined,
    lineage: readonly string[]
  ) => void;
  readonly markRoleBoundSubjects: (
    subjects: readonly string[],
    role: string,
    isFollowed?: (subject: string) => boolean
  ) => readonly string[];
  readonly unmarkRoleBoundSubjects: (subjects: readonly string[]) => void;
  readonly claimNotices: (topic: string) => readonly string[];
  readonly releaseNotice: (subject: string) => boolean;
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

  let claimed: Hold | undefined;
  let holdUnconfirmed = false;
  const holds = createHandBackLedger({
    client: deps.client,
    clientInstanceID,
    warn: (message, context) => deps.log.warn(message, context),
  });
  const askedFor = new Set<string>();
  const askedKey = (role: string, sessionID: string): string =>
    `${listenerRoleKey(role)}@${sessionID}`;
  let claimEnded: Promise<void> = Promise.resolve();
  const refusedRoles = new Map<string, string>();
  let roleNoticesFor: string | undefined;
  const roleNoticeSubjects = new Set<string>();
  const ownNotices = new Set<string>();
  let roleEnds = 0;
  let registeredFor = "";
  let registeredAt = -Infinity;
  let establishedSession = "";
  let roleSettledFor = "";
  const agentSessions = new Set<string>();
  let inboundOpenFor: RegistrationVisit | undefined;

  const roleOf = (topic: string): string => topic.slice(ROLE_TOPIC_PREFIX.length);
  const isSameRole = (topic: string, other: string): boolean =>
    listenerRoleKey(roleOf(topic)) === listenerRoleKey(roleOf(other));
  const heldRole = (): string | undefined =>
    claimed === undefined ? undefined : roleOf(claimed.topic);
  const openedHold = (): Hold | undefined => {
    const opened = deps.roleTopics.role();
    return opened && { topic: ROLE_TOPIC_PREFIX + opened.role, id: opened.sessionID };
  };
  const isRoleBound = (subject: string): boolean =>
    (roleNoticeSubjects.has(subject) && !ownNotices.has(subject)) ||
    deps.roleTopics.roleOnly(subject);

  const keepHold = (hold: Hold): void => {
    claimed = hold;
    holds.settleClaim(hold);
  };
  const landHold = (hold: Hold): void => {
    keepHold(hold);
    const dropped = deps.roleTopics.open(roleOf(hold.topic), hold.id);
    if (dropped.length > 0) deps.closeSubjects(hold.id, dropped);
  };

  const endRole = (): void => {
    const held = claimed?.id ?? openedHold()?.id ?? "";
    const notices = [...roleNoticeSubjects].filter((subject) => !ownNotices.has(subject));
    const closed = [...new Set([...notices, ...deps.roleTopics.close()])];
    claimed = undefined;
    roleEnds += 1;
    roleNoticeSubjects.clear();
    ownNotices.clear();
    if (closed.length > 0) deps.closeSubjects(held, closed);
  };

  const registering: RegistrationState["registering"] = ({ sessionID, topics }, send) => {
    holds.adoptFor(sessionID);
    deps.roleTopics.registered(topics);
    return send().then((result) => {
      registeredFor = sessionID;
      registeredAt = Date.now();
      return result;
    });
  };
  const refreshRegistration = (input: RegistrationInput): Promise<SubscribeResult> =>
    registering(input, () => deps.subscribe({ ...input, clientInstanceID }));

  const moveHold = async (
    hold: Hold,
    previous: Hold | undefined,
    recordClaim?: () => void
  ): Promise<void> => {
    const movedOff = previous?.topic === hold.topic ? undefined : previous;
    if (movedOff !== undefined) endRole();
    landHold(hold);
    recordClaim?.();
    if (movedOff !== undefined && movedOff.id !== "") {
      await holds.handBackOrAbandon(movedOff, { topic: movedOff.topic, sessionID: movedOff.id });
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

    const sendClaim = (
      claim: Omit<SetRoleInput, "clientInstanceID" | "signal">
    ): Promise<RoleClaimAnswer> => {
      const sent = claimEnded.then(async () => {
        const { role, sessionID } = claim;
        guard();
        await holds.settleUnanswered(role, sessionID);
        guard();
        return await holds.claim({ topic: ROLE_TOPIC_PREFIX + role, id: sessionID }, () =>
          deps.client().setRole({ ...claim, clientInstanceID, signal: givenUp })
        );
      });
      const ended = (): void => undefined;
      claimEnded = sent.then(ended, ended);
      return sent;
    };

    const handBackHeldRole = async (tellUser: boolean): Promise<RoleEnded | undefined> => {
      guard();
      const hold = claimed;
      if (hold === undefined) return undefined;
      const role = roleOf(hold.topic);
      const pluginHeld = roleNoticeSubjects.size > 0;
      endRole();
      if (hold.id !== "") await holds.handBackOrAbandon(hold, { role, sessionID: hold.id });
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
      const isWanted = (hold: Hold): boolean =>
        wanted !== undefined &&
        isSameRole(hold.topic, ROLE_TOPIC_PREFIX + wanted) &&
        deps.sessionOpen(hold.id);
      const opened = openedHold();
      if (claimed === undefined && opened !== undefined && !isWanted(opened)) {
        if (holds.owed(opened.topic, opened.id) !== undefined) endRole();
      }
      const restored = await holds.settleEnded(acting, isWanted, (hold) => {
        landHold(hold);
        holdUnconfirmed = true;
      });
      guard();
      return restored;
    };

    const handBackLeftRole = async (topic: string, role: string, left: string): Promise<void> => {
      try {
        await holds.handBack({ topic, id: left });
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
      const previous = claimed;
      const asked = ROLE_TOPIC_PREFIX + role;
      const topic =
        previous !== undefined && isSameRole(previous.topic, asked) ? previous.topic : asked;
      const ask = (): Promise<RoleClaimAnswer> =>
        sendClaim({
          sessionID: id,
          role,
          soft: options.soft,
          previousSessionID: options.previousSessionID,
          retryUnansweredConditionally: options.retryUnansweredConditionally,
          retryState: options.retryState,
        }).catch((error: unknown) => {
          const isUnsent = stepWasRefused(error) || error instanceof EnvoyUnreachedError;
          if (!live() && !isUnsent) holds.recordEndedHold(topic, id);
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
      if (!acting() && (!live() || deps.sessionOpen(id))) {
        if (result.claimed) holds.recordEndedHold(topic, id);
        refuse(
          live()
            ? `session ${id} was left and opened again while its claim of role ${role} was in flight`
            : `the role move that claimed ${role} for session ${id} was abandoned at its deadline while the claim was in flight`
        );
      }
      if (result.claimed) {
        refusedRoles.delete(id);
        holdUnconfirmed = false;
        holds.forgetHoldsOf(topic);
      }
      if (!deps.sessionOpen(id)) {
        if (result.claimed) {
          if (deps.mayContinue(id)) await moveHold({ topic, id }, previous);
          else holds.recordEndedHold(topic, id);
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
      await moveHold({ topic, id }, previous, () =>
        deps.appendRoleClaimEntry({
          role: roleOf(topic),
          sessionID: id,
          clientInstanceID,
        })
      );
      refuseOnceStopping(
        `the role move that claimed ${role} for session ${id} ended: the session's stop began as the claim landed`
      );
      return { claimed: true, warnings: result.warnings };
    };

    const listenerReads = createListenerReads({ guard, client: deps.client });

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
      if (leftBy === clientInstanceID && !unanswered) {
        return holds.owed(topic, sessionID) === undefined;
      }
      guard();
      if (heldRole() === undefined && isLeft(deps.roleTopics.role()?.role)) endRole();
      try {
        if (leftBy === undefined) {
          if (sessionID !== id) return true;
          if (await holds.settleUnanswered(role, sessionID)) return true;
          const read = await listenerReads.readRoleHolder(role);
          if (!read.known) return false;
          if (read.holder !== id) return true;
          const result = await sendClaim({ sessionID: id, role, soft: true });
          if (!result.claimed) return result.holder !== id;
        }
        await holds.handBack({ topic, id: sessionID }, leftBy);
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
      const topic = ROLE_TOPIC_PREFIX + role;
      const client = deps.client();
      const stillHolds = (): boolean => claimed?.topic === topic;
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
        keepHold({ topic, id });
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
      keepHold({ topic, id });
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
    registering,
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
      holds.handBackAll(claimed?.id === "" ? undefined : claimed, claimEnded, (message, context) =>
        log.warn(message, context)
      ),
    clearRefusal: (sessionID) => {
      refusedRoles.delete(sessionID);
    },
    endUnwantedRole: (host, recordedRole, lineage) => {
      const hold = claimed ?? openedHold();
      if (hold === undefined) return;
      const { topic, id } = hold;
      const carried = id === host || lineage.includes(id);
      const wanted = recordedRole === undefined ? carried : recordedRole === roleOf(topic);
      if (wanted) return;
      endRole();
      if (id !== "") holds.recordEndedHold(topic, id);
    },
    markRoleBoundSubjects: (subjects, role, isFollowed = () => false) => {
      const marked: string[] = [];
      for (const subject of subjects) {
        if (roleNoticeSubjects.has(subject)) continue;
        if (isFollowed(subject) && !isRoleBound(subject)) ownNotices.add(subject);
        roleNoticeSubjects.add(subject);
        marked.push(subject);
      }
      roleNoticesFor = role;
      return marked;
    },
    unmarkRoleBoundSubjects: (subjects) => {
      for (const subject of subjects) {
        roleNoticeSubjects.delete(subject);
        ownNotices.delete(subject);
      }
    },
    claimNotices: (topic) => {
      const claimed = expandSubscriptionTopics([topic]).filter(
        (subject) => roleNoticeSubjects.has(subject) && !ownNotices.has(subject)
      );
      for (const subject of claimed) ownNotices.add(subject);
      return claimed;
    },
    releaseNotice: (subject) => ownNotices.delete(subject),
    recordClaimAfterDeadline: holds.recordEndedHold,
    adoptClaimAfterSessionMoved: (topic, sessionID, previousTopic, previousHoldID = "") =>
      moveHold(
        { topic, id: sessionID },
        previousTopic === undefined ? undefined : { topic: previousTopic, id: previousHoldID }
      ),

    heldRole,
    holdsRoleTopic: (topic) =>
      claimed !== undefined &&
      topic.startsWith(ROLE_TOPIC_PREFIX) &&
      isSameRole(claimed.topic, topic),
    holdSessionID: () => claimed?.id,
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
