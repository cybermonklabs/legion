import {
  controllerToken,
  legionControllerNoticeSubject,
  legionProjectToken,
} from "@legion/contracts";
import { daemonContract } from "@legion/contracts/daemon-contract";
import { scrub } from "@legion/contracts/held-secrets";
import type { LegionControllerRegistration, LegionGrant } from "@legion/contracts/legion-api";
import { messageFor } from "@legion/envoy-client/errors";
import {
  LegionDaemonApiError,
  type LegionDaemonClient,
  type StateReader,
} from "@legion/pi-shared/daemon-client";
import {
  claimAgainReason,
  claimRoleAgainOnBusy,
  claimStandsWithoutHandover,
  roleClaimWords,
} from "@legion/pi-shared/legion-claim-core";
import type { CommandContext, PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import { claimEnvoyRole, subscribeLegionNotice } from "@legion/pi-shared/role-claim-bridge";
import { roleClaimRetryFirstDelayMs } from "@legion/pi-shared/role-claim-retry-delay";
import { claimRefusedForStop } from "@legion/pi-shared/role-claim-stopping";
import {
  CONTROLLER_START_TAG,
  clearStartupTurn,
  markStartupTurnPending,
  markStartupTurnSent,
} from "@legion/pi-shared/startup-turn";
import { recordBootstrappedSession } from "@legion/pi-shared/subagent-session";
import { logger } from "@oh-my-pi/pi-utils";
import pkg from "../package.json";
import {
  classifySession,
  launcherRunsProcess,
  requiredControllerCapability,
  requiredEnvironment,
  requiredSecret,
} from "./classify";
import { daemonLaunchedController } from "./controller-process";
import { exitAfterHostStop, type HostStopExit } from "./host-stop";

const PLUGIN_CONTRACT = daemonContract(pkg, import.meta.dir);

type PersistedTranscript = (
  context: CommandContext | SessionContext
) => Promise<{ readonly sessionFile: string; readonly agentId: string }>;

interface ClaimProgress {
  registered: boolean;
}

type ClaimStarter = "daemon" | "typed";

export interface ControllerSession {
  readonly claim: (context: CommandContext | SessionContext) => Promise<void>;
  readonly handleSessionStart: (context: SessionContext) => Promise<void>;
  readonly handleAgentStart: (context: SessionContext) => void;
  readonly reclaimAfterSessionChange: (context: SessionContext) => Promise<void>;
  readonly startCommand: (context: CommandContext) => Promise<void>;
  readonly isClaimedSession: (sessionID: string) => boolean;
  readonly mintGrant: (sessionID: string) => Promise<LegionGrant>;
  readonly reader: (sessionID: string) => StateReader;
  readonly stop: () => void;
}

const CLAIM_WIDGET = "legion-controller-claim";

export const CONTROLLER_CLAIM_BUSY_ATTEMPTS = 5;

function operatorLaunchedController(env: NodeJS.ProcessEnv): boolean {
  return classifySession(env).kind === "controller" && !daemonLaunchedController(env);
}

export function createControllerSession(
  deps: HostStopExit & {
    readonly daemon: () => LegionDaemonClient;
    readonly persistedTranscript: PersistedTranscript;
    readonly pi: PiApi;
    readonly repositorySkills?: (registration: LegionControllerRegistration) => void;
  }
): ControllerSession {
  const { daemon, persistedTranscript, pi } = deps;
  let controllerSessionID: string | undefined;
  let controllerCapability: string | undefined;
  let mintControllerGrant: (() => Promise<LegionGrant>) | undefined;
  let controllerReader: StateReader | undefined;
  let startMessageSent = false;
  let claimComplete = false;
  let controllerTranscript: string | undefined;
  let claimChain: Promise<void> = Promise.resolve();
  let claimsQueued = 0;
  let startHandedOver = false;
  let claimWidget: { readonly session: string; readonly clear: () => void } | undefined;
  let startTurnSession: string | undefined;
  let sessionStarted = false;
  const waitNotices = new Set<string>();
  const roleClaimGaveUp = new WeakSet<object>();
  const stopped = new AbortController();
  const retryFirstDelayMs = roleClaimRetryFirstDelayMs(process.env, logger);

  const serialised = (task: () => Promise<void>): Promise<void> => {
    claimsQueued += 1;
    const run = claimChain.then(task).finally(() => {
      claimsQueued -= 1;
    });
    claimChain = run.catch(() => undefined);
    return run;
  };

  const claim = (context: CommandContext | SessionContext): Promise<void> =>
    queueClaim(context, { registered: false }, "typed");

  const noteWait = (context: CommandContext | SessionContext): void => {
    if (claimsQueued > 0) {
      context.ui.notify(
        "legion: waiting for the controller claim already running to finish.",
        "info"
      );
    }
  };

  const queueClaim = (
    context: CommandContext | SessionContext,
    progress: ClaimProgress,
    startedBy: ClaimStarter
  ): Promise<void> => {
    noteWait(context);
    return serialised(() => claimOnce(context, progress, startedBy));
  };

  const claimOnce = async (
    context: CommandContext | SessionContext,
    progress: ClaimProgress,
    startedBy: ClaimStarter
  ): Promise<void> => {
    const supervised = daemonLaunchedController(process.env);
    if (!supervised) {
      const claimed = context.sessionManager.getSessionId();
      try {
        await claimWith(context, false, progress, startedBy);
      } catch (error) {
        if (!startMessageSent && claimsQueued <= 1) clearStartupTurn(claimed);
        throw error;
      }
      return;
    }
    try {
      await claimWith(context, true, progress, startedBy);
    } catch (error) {
      if (stopped.signal.aborted) return;
      if (startedBy === "typed" && error instanceof Error && roleClaimGaveUp.has(error))
        throw error;
      logger.error(
        `[legion] the daemon-launched controller's claim failed; exiting so the daemon launches it again: ${messageFor(error)}`
      );
      await exitAfterHostStop(deps, 1);
    }
  };

  const claimWith = async (
    context: CommandContext | SessionContext,
    supervised: boolean,
    progress: ClaimProgress,
    startedBy: ClaimStarter
  ): Promise<void> => {
    const sessionID = context.sessionManager.getSessionId();
    const capability =
      controllerCapability ??
      (supervised
        ? await requiredSecret(process.env, "LEGION_BOOT_TOKEN")
        : await requiredControllerCapability(process.env));
    controllerCapability = capability;
    const launched = classifySession(process.env).kind === "controller";
    const startMessage = operatorLaunchedController(process.env)
      ? requiredEnvironment(process.env, "LEGION_CONTROLLER_START_MESSAGE")
      : undefined;
    const { sessionFile, agentId } = await persistedTranscript(context);
    if (launched) recordBootstrappedSession(sessionFile);

    const project = requiredEnvironment(process.env, "LEGION_PROJECT");
    const client = daemon();
    const served = await client.health();
    const servedRole = controllerToken(legionProjectToken(served.project, "the daemon's project"));
    if (controllerToken(project) !== servedRole) {
      throw new Error(
        `LEGION_PROJECT ${project} names controller role ${controllerToken(project)}, but the daemon at ${requiredEnvironment(process.env, "LEGION_DAEMON_URL")} serves project ${served.project}, whose controller role is ${servedRole}`
      );
    }
    const registration = await client
      .registerController({
        bootToken: capability,
        sessionId: sessionID,
        ompSessionFile: sessionFile,
        agentId,
        pluginContract: PLUGIN_CONTRACT,
      })
      .catch((error: unknown) => {
        if (error instanceof LegionDaemonApiError && !stopped.signal.aborted) {
          logger.error(
            `[legion] claims/register for the controller failed (${error.status}): ${scrub(error.detail)}`
          );
        }
        throw error;
      });
    if (controllerToken(project) !== registration.claimToken) {
      throw new Error(
        `LEGION_PROJECT ${project} names controller role ${controllerToken(project)}, but the daemon registered this controller as ${registration.claimToken}`
      );
    }
    claimComplete = false;
    mintControllerGrant = () =>
      client.controllerGrant({ sessionId: sessionID, secret: registration.secret });
    controllerReader = { claimToken: registration.claimToken, secret: registration.secret };
    controllerSessionID = sessionID;
    controllerTranscript = launched ? sessionFile : undefined;
    progress.registered = true;
    if (supervised) deps.repositorySkills?.(registration);
    const envoyContext = "setInterval" in context ? context : undefined;
    if (startMessage !== undefined && !startMessageSent) {
      if (context.sessionManager.getSessionId() !== sessionID) {
        clearStartupTurn(sessionID);
        startHandedOver = true;
        return;
      }
      const followUp = context.isIdle?.() === false;
      if (!followUp) {
        markStartupTurnSent(sessionID);
        startTurnSession = sessionID;
      }
      const startFailed = () => {
        if (!followUp) clearStartupTurn(sessionID);
      };
      if (pi.sendUserInput !== undefined) {
        void pi
          .sendUserInput(startMessage, {
            tag: CONTROLLER_START_TAG,
            ...(followUp && { deliverAs: "followUp" }),
          })
          .then((result) => {
            if (result.handled !== "prompt") startFailed();
          }, startFailed);
      } else {
        void Promise.resolve(
          followUp
            ? pi.sendUserMessage(startMessage, { deliverAs: "followUp" })
            : pi.sendUserMessage(startMessage)
        ).catch(startFailed);
      }
      startMessageSent = true;
    }
    const ui: SessionContext["ui"] = context.ui;
    let waitShown = false;
    const showWaiting = (line: string, error: unknown): void => {
      const shown = claimStandsWithoutHandover(error)
        ? `legion: this controller holds its Envoy role; the handover of the session it replaces is not recorded yet, so it claims again: ${line}`
        : `legion: this controller holds no Envoy role yet: ${line}`;
      if (ui.setWidget === undefined) {
        ui.notify(shown, "warning");
        return;
      }
      ui.setWidget(CLAIM_WIDGET, [shown]);
      claimWidget = { session: sessionID, clear: () => ui.setWidget?.(CLAIM_WIDGET, undefined) };
      waitShown = true;
    };
    const heardStop = (error: unknown): never => {
      if (claimRefusedForStop(error)) stopped.abort();
      throw error;
    };
    try {
      await claimRoleAgainOnBusy(
        (retryState) =>
          claimEnvoyRole(
            sessionID,
            registration.claimToken,
            envoyContext,
            registration.replaces,
            retryState
          ).catch(heardStop),
        roleClaimWords(registration.claimToken),
        supervised && startedBy === "daemon"
          ? {
              log: (line, error) => {
                logger.warn(`[legion] ${line}`);
                showWaiting(line, error);
              },
              firstDelayMs: retryFirstDelayMs,
              signal: stopped.signal,
            }
          : {
              log: (line, error) => {
                logger.warn(`[legion] ${line}`);
                const notice = `legion: ${line}`;
                waitNotices.add(notice);
                ui.notify(notice, "info");
                if (ui.setWidget !== undefined) showWaiting(line, error);
              },
              maxAttempts: CONTROLLER_CLAIM_BUSY_ATTEMPTS,
              firstDelayMs: retryFirstDelayMs,
              signal: stopped.signal,
            }
      );
    } catch (error) {
      if (waitShown && claimWidget?.session === sessionID) {
        claimWidget.clear();
        claimWidget = undefined;
      }
      if (error instanceof Error && claimAgainReason(error) !== undefined) {
        const gaveUp = claimStandsWithoutHandover(error)
          ? new Error(
              `this controller holds its Envoy role ${registration.claimToken}; only the handover of the session it replaces is missing, still not recorded after ${CONTROLLER_CLAIM_BUSY_ATTEMPTS} claims: ${messageFor(error)}`,
              { cause: error }
            )
          : error;
        roleClaimGaveUp.add(gaveUp);
        throw gaveUp;
      }
      throw error;
    }
    if (waitShown && claimWidget?.session === sessionID) {
      claimWidget.clear();
      claimWidget = undefined;
    }
    await subscribeLegionNotice(
      sessionID,
      legionControllerNoticeSubject(project),
      envoyContext,
      registration.claimToken
    ).catch(heardStop);
    if (supervised) {
      if (launcherRunsProcess(process.env)) clearStartupTurn(sessionID);
      else markStartupTurnSent(sessionID);
      startTurnSession = sessionID;
      await client.ready({
        claimToken: registration.claimToken,
        sessionId: sessionID,
        secret: registration.secret,
        generation: registration.generation,
      });
    }
    claimComplete = true;
    claimWidget?.clear();
    claimWidget = undefined;
  };

  const handleSessionStart = async (context: SessionContext): Promise<void> => {
    if (!daemonLaunchedController(process.env)) {
      if (
        operatorLaunchedController(process.env) &&
        process.env.LEGION_CONTROLLER_START_MESSAGE &&
        !startMessageSent
      ) {
        markStartupTurnPending(context.sessionManager.getSessionId());
      }
      return;
    }
    const sessionID = context.sessionManager.getSessionId();
    sessionStarted = true;
    if (controllerSessionID !== undefined && controllerSessionID !== sessionID) return;
    markStartupTurnPending(sessionID);
    const claiming = queueClaim(context, { registered: false }, "daemon");
    if (!launcherRunsProcess(process.env)) {
      await claiming;
      return;
    }
    void claiming.catch((error: unknown) => {
      logger.error(`[legion] the daemon-launched controller's claim failed: ${messageFor(error)}`);
    });
  };

  const startCommand = (context: CommandContext): Promise<void> => {
    noteWait(context);
    return serialised(async () => {
      if (!operatorLaunchedController(process.env) || claimComplete) {
        context.ui.notify(
          "legion: nothing to do: the controller claim already succeeded in this process, or this session claims no controller from this command (a hand-started takeover, or the controller the daemon launched).",
          "info"
        );
        return;
      }
      if (startMessageSent) {
        context.ui.notify(
          "legion: this process already sent the start message, but its controller claim did not finish; run /legion-claim-controller to claim the controller role and its wakes again.",
          "warning"
        );
        return;
      }
      try {
        await claimOnce(context, { registered: false }, "typed");
      } catch (error) {
        if (stopped.signal.aborted) return;
        const message = messageFor(error);
        logger.error(`[legion] the controller claim failed: ${message}`);
        context.ui.notify(
          startMessageSent
            ? `legion: the controller claim failed after the start message was sent: ${message}. The start turn has the controller's registration; run /legion-claim-controller to claim the controller role and its wakes again.`
            : `legion: the controller claim failed: ${message}. Run /legion-claim-controller to claim again; it sends the start message once the claim succeeds.`,
          "warning"
        );
      }
    });
  };

  const reclaimAfterSessionChange = async (context: SessionContext): Promise<void> => {
    if (classifySession(process.env).kind !== "controller") return;
    if (
      !sessionStarted &&
      daemonLaunchedController(process.env) &&
      launcherRunsProcess(process.env)
    ) {
      return;
    }
    if (
      claimComplete &&
      context.sessionManager.getSessionId() === controllerSessionID &&
      context.sessionManager.getSessionFile() === controllerTranscript
    ) {
      if (claimWidget !== undefined && claimWidget.session !== controllerSessionID) {
        claimWidget.clear();
        claimWidget = undefined;
      }
      return;
    }
    const notices: { readonly message: string; readonly level: "info" | "warning" }[] = [];
    let shown = false;
    const notify = (message: string, level: "info" | "warning"): void => {
      if (shown) context.ui.notify(message, level);
      else notices.push({ message, level });
    };
    const { setWidget } = context.ui;
    const deferred: SessionContext = Object.create(context, {
      ui: {
        value: {
          notify,
          setWidget:
            setWidget === undefined
              ? undefined
              : (key: string, lines: string[] | undefined) => context.ui.setWidget?.(key, lines),
        },
      },
    });
    const progress: ClaimProgress = { registered: false };
    let landed = false;
    try {
      noteWait(context);
      await serialised(async () => {
        waitNotices.clear();
        if (startHandedOver) {
          startHandedOver = false;
          notify(
            "legion: the session changed while the controller claim ran; the claim for the new session follows and sends the start message there.",
            "info"
          );
        }
        await claimOnce(deferred, progress, "daemon");
        landed = true;
      });
    } catch (error) {
      notify(
        progress.registered
          ? `legion: re-claiming the controller for this session failed (${messageFor(error)}). The session keeps its controller registration, but until a re-claim succeeds controller wakes and merges will not reach this session.`
          : `legion: re-claiming the controller for this session failed (${messageFor(error)}). Until a re-claim succeeds, controller wakes and merges will not reach this session${launcherRunsProcess(process.env) ? "." : ", and the `legion` tool's operations that call the daemon have no controller grant to mint and fail."}`,
        "warning"
      );
    } finally {
      const { ui } = context;
      if (stopped.signal.aborted) notices.splice(0);
      if (landed) {
        const kept = notices.filter(({ message }) => !waitNotices.has(message));
        notices.splice(0, notices.length, ...kept);
      }
      if (ui.setWidget === undefined) {
        context.setTimeout(() => {
          shown = true;
          for (const { message, level } of notices.splice(0)) ui.notify(message, level);
        }, 0);
      } else {
        shown = true;
        if (notices.length > 0) {
          ui.setWidget(
            CLAIM_WIDGET,
            notices.splice(0).map(({ message }) => message)
          );
          claimWidget = {
            session: context.sessionManager.getSessionId(),
            clear: () => ui.setWidget?.(CLAIM_WIDGET, undefined),
          };
        }
      }
    }
  };

  const handleAgentStart = (context: SessionContext): void => {
    const sessionID = context.sessionManager.getSessionId();
    if (startTurnSession === sessionID) {
      startTurnSession = undefined;
      return;
    }
    if (claimWidget?.session !== sessionID) return;
    claimWidget.clear();
    claimWidget = undefined;
  };

  const isClaimedSession = (sessionID: string): boolean =>
    controllerSessionID === sessionID && mintControllerGrant !== undefined;

  const mintGrant = async (sessionID: string): Promise<LegionGrant> => {
    if (controllerSessionID !== sessionID || mintControllerGrant === undefined) {
      throw new Error("Controller session is not registered; cannot mint its grant");
    }
    return mintControllerGrant();
  };

  const reader = (sessionID: string): StateReader => {
    if (controllerSessionID !== sessionID || controllerReader === undefined) {
      throw new Error("Controller session is not registered; cannot read the daemon's state");
    }
    return controllerReader;
  };

  return {
    claim,
    handleSessionStart,
    handleAgentStart,
    reclaimAfterSessionChange,
    startCommand,
    isClaimedSession,
    mintGrant,
    reader,
    stop: () => stopped.abort(),
  };
}
