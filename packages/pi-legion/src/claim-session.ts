import { daemonContract } from "@legion/contracts/daemon-contract";
import type { LegionDaemonClient } from "@legion/pi-shared/daemon-client";
import {
  exportJjSessionAttribution,
  type PaneAttribution,
  paneAttributionOptions,
  sessionIdFromTranscript,
} from "@legion/pi-shared/jj-attribution";
import { bootLegionClaim } from "@legion/pi-shared/legion-claim-core";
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

/** The daemon API contract this build speaks, which its registration states as `pluginContract`
 * (`daemonContract`, read once as the module loads). */
const PLUGIN_CONTRACT = daemonContract(pkg, import.meta.dir);

export interface ClaimSession {
  /** Boots the claim behind a root architect's or a phase worker's pane (`legion.ts` calls it for
   * every Legion session but the controller). A second call while the first runs waits on it; a
   * call once the claim is registered, from its session or another, boots nothing. */
  readonly bootstrap: (context: SessionContext) => Promise<void>;
  /** The claim `sessionID` registered, or undefined: before its registration, and for any other
   * session. */
  readonly capability: (sessionID: string) => ClaimCapability | undefined;
  /** The session's stop has begun (`session_shutdown`): the boot's signal aborts, so no more
   * role claim is made or retried, a failed `claims/ready` is neither said nor sent again, and
   * a claim that fails after the stop is not logged and does not exit the pane. A claim Envoy
   * refuses because the session's stop has begun
   * (`claimRefusedForStop`) is that same stop: in RPC mode a SIGTERM stops Envoy's session with
   * no `session_shutdown`. */
  readonly stop: () => void;
}

/**
 * What this pane's jj attribution overlay is written from
 * (`exportJjSessionAttribution`, `@legion/pi-shared/jj-attribution`): the Oh My Pi session id read
 * off the transcript (undefined for a subagent's, which owns no claim), the state directory the
 * daemon names, and what `paneAttributionOptions` gives.
 */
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

/**
 * Owns a root architect's or a phase worker's claim: the boot, through the claim boot every
 * harness shares (`bootLegionClaim`, `@legion/pi-shared/legion-claim-core`), and the capability it
 * registered. A Legion pane boots as its own Oh My Pi process and holds exactly one claim for its
 * whole lifetime, so the capability is plain closure state, set before `claims/ready`: the
 * daemon's task can arrive the moment ready answers, and the phase-stall hook reads the capability
 * when it does. The ready carries no capability report: the session's capability rows are
 * measured later, on its own interval.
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
export function createClaimSession(
  deps: HostStopExit & {
    readonly daemon: () => LegionDaemonClient;
    readonly persistedTranscript: (
      context: SessionContext
    ) => Promise<{ readonly sessionFile: string; readonly agentId: string }>;
  }
): ClaimSession {
  let capability: ClaimCapability | undefined;
  let booting: Promise<void> | undefined;
  // Aborts as the session's stop begins: the boot's signal (`LegionClaimHost.signal`).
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
      // The claim's role topic is where the daemon sends every notice for an architect (the
      // notice executor, packages/daemon/internal/daemon/outbox.go): no issue topic carries one,
      // so no claim subscribes to one. `replaces`, the session the registration says this one
      // replaces, is the claim's `previous_session_id`, so its unread messages come here.
      claimRole: async (role, replaces) => {
        try {
          await claimEnvoyRole(sessionID, role, context, replaces, retryState);
        } catch (error) {
          // A role claim refused during shutdown must not start another shutdown.
          if (claimRefusedForStop(error)) stopped.abort();
          throw error;
        }
      },
      // Tests can shorten the first wait without changing the retry schedule in deployments.
      roleClaimRetryFirstDelayMs: roleClaimRetryFirstDelayMs(process.env, logger),
      onRoleRegained: onEnvoyRoleRegained,
      log: (line) => console.error(`[legion] ${line}`),
      signal: stopped.signal,
      stopping: "exiting so the daemon launches it again",
      // A boot the session's stop overtook exits nothing: the stop ends the process itself. A boot
      // that fails while the host's stop runs exits once that stop has ended.
      stop: () => {
        if (!stopped.signal.aborted) void exitAfterHostStop(deps, 1);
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
    stop: () => stopped.abort(),
  };
}
