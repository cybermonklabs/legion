import { daemonContract } from "@legion/contracts/daemon-contract";
import { claimFirstTurnBoundMs } from "@legion/pi-shared/claim-first-turn-bound";
import type { LegionDaemonClient } from "@legion/pi-shared/daemon-client";
import {
  exportJjSessionAttribution,
  type PaneAttribution,
  paneAttributionOptions,
  sessionIdFromTranscript,
} from "@legion/pi-shared/jj-attribution";
import {
  bootLegionClaim,
  claimStepRecord,
  observedWorkspaceHead,
} from "@legion/pi-shared/legion-claim-core";
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import { registerRetryBudgetMs } from "@legion/pi-shared/register-retry-budget";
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
  readonly registered: () => Pick<ClaimCapability, "issue" | "sessionID"> | undefined;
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

export function createClaimSession(
  deps: HostStopExit & {
    readonly daemon: () => LegionDaemonClient;
    readonly startShutdown?: () => Promise<void> | undefined;
    readonly replayTaskReports?: (sessionID: string, signal: AbortSignal) => void;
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
    const replayTaskReports = (): void => {
      if (!stopped.signal.aborted && context.sessionManager.getSessionId() === sessionID) {
        deps.replayTaskReports?.(sessionID, stopped.signal);
      }
    };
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
      observeWorkspaceHead: () => observedWorkspaceHead(process.env),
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
      registerRetryBudgetMs: registerRetryBudgetMs(process.env, logger),
      recordClaimStep: claimStepRecord(process.env),
      onRoleRegained: (listener) => {
        onEnvoyRoleRegained(async (role, reason) => {
          await listener(role, reason);
          if (role === capability?.claimToken) replayTaskReports();
        });
        replayTaskReports();
      },
      log: (line) => console.error(`[legion] ${line}`),
      signal: stopped.signal,
      stopping: "exiting so the daemon launches it again",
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
    registered: () => {
      if (capability === undefined) return undefined;
      return { issue: capability.issue, sessionID: capability.sessionID };
    },
    firstTurnStarted: () => {
      turnStarted = true;
      reportFirstTurn?.();
    },
    stop: () => stopped.abort(),
  };
}
