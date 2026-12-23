import { daemonContract } from "@legion/contracts/daemon-contract";
import { claimFirstTurnBoundMs } from "@legion/pi-shared/claim-first-turn-bound";
import type { LegionDaemonClient } from "@legion/pi-shared/daemon-client";
import {
  exportJjSessionAttribution,
  type PaneAttribution,
  paneAttributionOptions,
  sessionIdFromTranscript,
} from "@legion/pi-shared/jj-attribution";
import { bootLegionClaim, claimStepRecord } from "@legion/pi-shared/legion-claim-core";
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import { claimEnvoyRole, onEnvoyRoleRegained } from "@legion/pi-shared/role-claim-bridge";
import { roleClaimRetryFirstDelayMs } from "@legion/pi-shared/role-claim-retry-delay";
import { claimRefusedForStop } from "@legion/pi-shared/role-claim-stopping";
import { recordBootstrappedSession } from "@legion/pi-shared/subagent-session";
import { logger } from "@oh-my-pi/pi-utils";
import pkg from "../package.json";
import { requiredEnvironment, requiredSecret } from "./classify";
import { exitAfterHostStop, type HostStopExit } from "./host-stop";

const PLUGIN_CONTRACT = daemonContract(pkg, import.meta.dir);

export interface ClaimSession {
  readonly bootstrap: (context: SessionContext) => Promise<void>;
  readonly capability: (sessionID: string) => ClaimCapability | undefined;
  readonly firstTurnStarted: () => void;
  readonly stop: () => void;
}

export function attributionInputs(
  sessionFile: string,
  env: NodeJS.ProcessEnv
): PaneAttribution & {
  readonly sessionId: string | undefined;
  readonly stateDir: string;
} {
  return {
    sessionId: sessionIdFromTranscript(sessionFile),
    stateDir: requiredEnvironment(env, "LEGION_STATE_DIR"),
    ...paneAttributionOptions(env),
  };
}

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
/**
 * Owns a root architect's or a phase worker's claim: the boot, through the claim boot every
 * harness shares (`bootLegionClaim`, `@legion/pi-shared/legion-claim-core`), and the capability it
 * registered. A Legion pane boots as its own Oh My Pi process and holds exactly one claim for its
 * whole lifetime, so the capability is plain closure state, set before `claims/ready`: the
 * daemon's task can arrive the moment ready answers, and the phase-stall hook reads the capability
 * when it does. The ready carries no capability report: the session's capability rows are
 * measured later, on its own interval.
 *
 * The Envoy name is taken last, after `claims/ready` has answered and at the session's first
 * turn (INFRA-1573): the listener keeps a message published to a role no session holds and hands
 * the whole kept lane over the moment the role is claimed, so a name taken before the daemon's
 * task lets that lane take the session's first turn while the task waits for it to end, and a
 * name taken as a turn starts puts the lane inside a turn that is already running. The signal is
 * {@link ClaimSession.firstTurnStarted}, which `legion.ts` calls from `agent_start`, and the
 * bound the boot falls back to is this session's own `claimFirstTurnBoundMs`, so a role brought
 * back with no task of its own still takes its name and still hears what waited for it. Only the
 * claim is deferred: the boot itself is still awaited inside `session_start`, where no turn of
 * this session can begin.
 *
 * The transcript is recorded as the bootstrapped session before the registration; the jj
 * attribution (`exportJjSessionAttribution`) runs once it answered, before the capability is set.
 * A 4xx registration refusal, and any failure after a registration, exit the process, except
 * once the session's stop has begun ({@link ClaimSession.stop}): the stop ends the process
 * itself, and an exit in its middle would cut its role release and its DELETE short. The host's
 * stop can begin before this session hears of its own: in RPC mode a SIGTERM runs pi-envoy's stop
 * and emits no `session_shutdown`. A refusal or a failure that comes then, such as a ready the
 * daemon refuses once its registration deadline retired this process, exits once the host's stop
 * has ended, and at most at its bound (`exitAfterHostStop`), with the same status.
 */
=======
/**
 * Owns a root architect's or a phase worker's claim: the boot, through the claim boot every
 * harness shares (`bootLegionClaim`, `@legion/pi-shared/legion-claim-core`), and the capability it
 * registered. A Legion pane boots as its own Oh My Pi process and holds exactly one claim for its
 * whole lifetime, so the capability is plain closure state, set before `claims/ready`: the
 * daemon's task can arrive the moment ready answers, and the phase-stall hook reads the capability
 * when it does. The ready carries no capability report: the session's capability rows are
 * measured later, on its own interval.
 *
 * The Envoy name is taken last, after `claims/ready` has answered and at the session's first
 * turn (INFRA-1573): the listener keeps a message published to a role no session holds and hands
 * the whole kept lane over the moment the role is claimed, so a name taken before the daemon's
 * task lets that lane take the session's first turn while the task waits for it to end, and a
 * name taken as a turn starts puts the lane inside a turn that is already running. The signal is
 * {@link ClaimSession.firstTurnStarted}, which `legion.ts` calls from `agent_start`, and the
 * bound the boot falls back to is this session's own `claimFirstTurnBoundMs`, so a role brought
 * back with no task of its own still takes its name and still hears what waited for it. Only the
 * claim is deferred: the boot itself is still awaited inside `session_start`, where no turn of
 * this session can begin.
 *
 * The transcript is recorded as the bootstrapped session before the registration; the jj
 * attribution (`exportJjSessionAttribution`) runs once it answered, before the capability is set.
 * A registration failure waits for the host's exit pass rather than cutting off Envoy
 * deregistration. In RPC mode a SIGTERM may have started that pass without a `session_shutdown`.
 */
>>>>>>> f18118e6
export function createClaimSession(
  deps: HostStopExit & {
    readonly daemon: () => LegionDaemonClient;
    readonly startShutdown?: () => Promise<void> | undefined;
    readonly persistedTranscript: (
      context: SessionContext
    ) => Promise<{ readonly sessionFile: string; readonly agentId: string }>;
  }
): ClaimSession {
  let capability: ClaimCapability | undefined;
  let booting: Promise<void> | undefined;
  let reportFirstTurn: (() => void) | undefined;
  let turnStarted = false;
  const stopped = new AbortController();

  const boot = async (
    context: SessionContext,
    sessionID: string,
    bootToken: string,
    daemon: LegionDaemonClient
  ): Promise<void> => {
    const { sessionFile, agentId } = await deps.persistedTranscript(context);
    recordBootstrappedSession(sessionFile);
    const retryState = { conditioned: false, legacy: false };
    await bootLegionClaim({
      daemon,
      registration: {
        bootToken,
        sessionId: sessionID,
        ompSessionFile: sessionFile,
        agentId,
        pluginContract: PLUGIN_CONTRACT,
      },
      afterRegister: async () => {
        const { sessionId, stateDir, ...pane } = attributionInputs(sessionFile, process.env);
        if (sessionId) await exportJjSessionAttribution(sessionId, stateDir, pane);
      },
      setCapability: (registered) => {
        capability = registered;
      },
      claimRole: async (role, replaces) => {
        try {
          await claimEnvoyRole(sessionID, role, context, replaces, retryState);
        } catch (error) {
          if (claimRefusedForStop(error)) stopped.abort();
          throw error;
        }
      },
      onFirstTurn: (started) => {
        reportFirstTurn = started;
        if (turnStarted) started();
      },
      firstTurnBoundMs: claimFirstTurnBoundMs(process.env, logger),
      roleClaimRetryFirstDelayMs: roleClaimRetryFirstDelayMs(process.env, logger),
      recordClaimStep: claimStepRecord(process.env),
      onRoleRegained: onEnvoyRoleRegained,
      log: (line) => console.error(`[legion] ${line}`),
      signal: stopped.signal,
      stopping: "exiting so the daemon launches it again",
<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
      stop: () => {
        if (!stopped.signal.aborted) void exitAfterHostStop(deps, 1);
||||||| 31582146
      // A boot the session's stop overtook exits nothing: the stop ends the process itself. A boot
      // that fails while the host's stop runs exits once that stop has ended.
      stop: () => {
        if (!stopped.signal.aborted) void exitAfterHostStop(deps, 1);
=======
      // A shutdown the session already observed owns the exit.
      stop: (stage) => {
        if (stopped.signal.aborted) return;
        if (stage === "registered") return exitAfterHostStop(deps, 1);
        return exitAfterHostStop(
          {
            exitProcess: deps.exitProcess,
            hostStop: () => deps.hostStop() ?? deps.startShutdown?.(),
          },
          1
        );
>>>>>>> f18118e6
      },
    });
  };

  const bootstrap = async (context: SessionContext): Promise<void> => {
    const sessionID = context.sessionManager.getSessionId();
    if (capability !== undefined && capability.sessionID !== sessionID) return;
    if (booting !== undefined) return booting;

    booting = requiredSecret(process.env, "LEGION_BOOT_TOKEN").then((bootToken) =>
      boot(context, sessionID, bootToken, deps.daemon())
    );
    try {
      await booting;
    } catch (error) {
      booting = undefined;
      throw error;
    }
  };

  return {
    bootstrap,
    capability: (sessionID) => (capability?.sessionID === sessionID ? capability : undefined),
    firstTurnStarted: () => {
      turnStarted = true;
      reportFirstTurn?.();
    },
    stop: () => stopped.abort(),
  };
}
