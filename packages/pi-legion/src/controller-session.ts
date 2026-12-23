import { controllerToken, legionProjectToken, slackMentionTopic } from "@legion/contracts";
import { daemonContract } from "@legion/contracts/daemon-contract";
import { scrub } from "@legion/contracts/held-secrets";
import type { LegionControllerRegistration, LegionGrant } from "@legion/contracts/legion-api";
import { messageFor } from "@legion/envoy-client/errors";
import {
  LegionDaemonApiError,
  type LegionDaemonClient,
  type StateReader,
} from "@legion/pi-shared/daemon-client";
import { envoyPluginInterface } from "@legion/pi-shared/interface";
import {
  claimRoleAgainOnBusy,
  claimStandsWithoutHandover,
  listenerAskedToClaimAgain,
  roleClaimWords,
} from "@legion/pi-shared/legion-claim-core";
import type { CommandContext, SessionContext } from "@legion/pi-shared/pi-types";
import { claimEnvoyRole, subscribeLegionNotice } from "@legion/pi-shared/role-claim-bridge";
import { roleClaimRetryFirstDelayMs } from "@legion/pi-shared/role-claim-retry-delay";
import { claimRefusedForStop } from "@legion/pi-shared/role-claim-stopping";
import { recordBootstrappedSession } from "@legion/pi-shared/subagent-session";
import { logger } from "@oh-my-pi/pi-utils";
import pkg from "../package.json";
import {
  classifySession,
  requiredControllerCapability,
  requiredEnvironment,
  requiredSecret,
} from "./classify";
import { exitAfterHostStop, type HostStopExit } from "./host-stop";
import { daemonControllerSlackChannels, daemonLaunchedController } from "./slack-channels";

/** The daemon API contract this build speaks, which the controller's registration states as
 * `pluginContract` (`daemonContract`, read once as the module loads). */
const PLUGIN_CONTRACT = daemonContract(pkg, import.meta.dir);

type PersistedTranscript = (
  context: CommandContext | SessionContext
) => Promise<{ readonly sessionFile: string; readonly agentId: string }>;

/** How far one claim got, which its caller's notice reports. */
interface ClaimProgress {
  /** The daemon holds this claim's registration, and the session's grants mint with its secret. */
  registered: boolean;
}

/** Who started a claim: the controller's own claim at `session_start` or after a session change
 * (`daemon`), or a command a person typed (`typed`). It decides how long a `503` is waited out. */
type ClaimStarter = "daemon" | "typed";

export interface ControllerSession {
  readonly claim: (context: CommandContext | SessionContext) => Promise<void>;
  readonly handleSessionStart: (context: SessionContext) => Promise<void>;
  readonly handleAgentStart: (context: SessionContext) => void;
  readonly reclaimAfterSessionChange: (context: SessionContext) => Promise<void>;
  readonly startCommand: (context: CommandContext) => Promise<void>;
  readonly isClaimedSession: (sessionID: string) => boolean;
  readonly mintGrant: (sessionID: string) => Promise<LegionGrant>;
  /** The credential the registered controller session's state reads present: the controller's
   * claim token and its registration's secret (daemon API contract entry 20261130025255). */
  readonly reader: (sessionID: string) => StateReader;
  /** The session's stop has begun (`legion.ts` calls it at `session_shutdown`), R24 of
   * dispatch://INFRA-3589: the claim's signal aborts, so a role claim the listener answered 503
   * is not made again, and a claim that fails from then on says nothing: the daemon-launched
   * controller's exits nothing, and the operator-launched controller's start command and re-claim
   * log and show nothing. A role claim or a notice subscription Envoy refuses because the
   * session's stop has begun (`claimRefusedForStop`) is that same stop: in RPC mode, which the
   * daemon-launched controller runs, a SIGTERM stops Envoy's session with no `session_shutdown`. */
  readonly stop: () => void;
}

/** The host widget a session change's re-claim shows its outcome in (`reclaimAfterSessionChange`). */
const CLAIM_WIDGET = "legion-controller-claim";

/** How many tries a person's controller claim makes while the listener answers it 503: four
 * waits of 1, 2, 4 and 8 seconds, then the command fails with the listener's answer. The first
 * wait is the session's `roleClaimRetryFirstDelayMs` (LEGION_ROLE_CLAIM_RETRY_FIRST_DELAY_MS,
 * 1 s unless a test sets a shorter one), and each wait after it doubles. */
export const CONTROLLER_CLAIM_BUSY_ATTEMPTS = 5;

/**
 * The controller `legion controller start` launched for the operator: the controller marker
 * (`LEGION_CONTROLLER=1`) without the boot token of a controller the daemon launched itself. It
 * Claims from `/legion-controller-start` once the terminal can accept input.
 */
function operatorLaunchedController(env: NodeJS.ProcessEnv): boolean {
  return classifySession(env).kind === "controller" && !daemonLaunchedController(env);
}

/**
 * Owns the controller session's identity, transcript, role claim, and grant path. This is
 * deliberately separate from the claim session (`claim-session.ts`) and the extension's
 * tool-routing policy: a controller holds no claim, and its session can change in place.
 */
export function createControllerSession(
  deps: HostStopExit & {
    readonly daemon: () => LegionDaemonClient;
    readonly persistedTranscript: PersistedTranscript;
    /** Takes the registration of the controller the daemon launched, whose `repositorySkills`
     *  the extension offers the session (`repository-skills.ts`). That controller registers at
     *  `session_start`, before Oh My Pi asks for the session's skills; the operator's controller
     *  registers after, and `legion controller start` wrote its skills where Oh My Pi finds them. */
    readonly repositorySkills?: (registration: LegionControllerRegistration) => void;
  }
): ControllerSession {
  const { daemon, persistedTranscript } = deps;
  // Daemon grants become available at registration, even if Envoy later refuses the role.
  let controllerSessionID: string | undefined;
  let controllerCapability: string | undefined;
  let mintControllerGrant: (() => Promise<LegionGrant>) | undefined;
  // The registration's claim and secret, which the session's state reads present.
  let controllerReader: StateReader | undefined;
  // A registration can succeed without the role claim or its subscriptions succeeding.
  let claimComplete = false;
  // The controller's own transcript as of the last registration, which a session navigation
  // compares to decide whether to claim again; a hand-started takeover records none.
  let controllerTranscript: string | undefined;
  // Serialize claims because every registration replaces the daemon's controller secret.
  let claimChain: Promise<void> = Promise.resolve();
  let claimsQueued = 0;
  // Navigation can overtake registration. Report the handover after navigation resets the UI.
  let claimHandedOver = false;
  // The claim widget a session change's re-claim left up (`reclaimAfterSessionChange`): the session
  // it was shown for, and how to take it down, which that session's next run (`handleAgentStart`)
  // or a later claim that succeeds does.
  let claimWidget: { readonly session: string; readonly clear: () => void } | undefined;
  // The wait notices of the claim running now (`claimWith`): a session change's re-claim holds its
  // notices until it settles, and drops these once its claim landed, so no wait is shown after it.
  const waitNotices = new Set<string>();
  // The errors a bounded role claim gave up with on the listener's 503 (`claimWith`): the one
  // failure of a typed claim the daemon-launched controller stays up for (`claimOnce`).
  // A refusal of a Slack subscription is not a refusal of the role claim.
  const roleClaimGaveUp = new WeakSet<object>();
  // Aborts as the session's stop begins (`stop`): the role claim's signal, and what tells a claim
  // the stop overtook to end quietly (`claimOnce`).
  const stopped = new AbortController();
  // The first wait before a role claim the listener answered 503 is made again, read once from the
  // session's own environment, so a bad value warns once per process: 1 s, the wait every
  // deployment runs on, unless a test sets a shorter one.
  const retryFirstDelayMs = roleClaimRetryFirstDelayMs(process.env, logger);

  const serialised = (task: () => Promise<void>): Promise<void> => {
    claimsQueued += 1;
    const run = claimChain.then(task).finally(() => {
      claimsQueued -= 1;
    });
    claimChain = run.catch(() => undefined);
    return run;
  };

  // The daemon's controller claims during `session_start`. Terminal startup waits for the host
  // to accept input before claiming, so a card on the role's lane cannot block terminal startup.
  const claim = (context: CommandContext | SessionContext): Promise<void> =>
    queueClaim(context, { registered: false }, "typed");

  // Says so when the claim or command about to queue has to wait for one already running: the
  // daemon client sets no request timeout, so a hung claim would otherwise hold it silently.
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

  // A claim of the daemon-launched controller that fails exits Oh My Pi, so the daemon launches it
  // again, except a command a person typed there whose role claim gave up on the listener's 503
  // after its counted tries (`claimWith`, `roleClaimGaveUp`): that command fails where the person
  // reads it and the process stays up. Other failures exit unless the session is already stopping.
  // If the host's stop has begun but sent no `session_shutdown`, wait for it before exiting so
  // the host can release the role and deregister.
  const claimOnce = async (
    context: CommandContext | SessionContext,
    progress: ClaimProgress,
    startedBy: ClaimStarter
  ): Promise<void> => {
    const supervised = daemonLaunchedController(process.env);
    if (!supervised) {
      await claimWith(context, false, progress, startedBy);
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
    if (stopped.signal.aborted) return;
    const sessionID = context.sessionManager.getSessionId();
    const capability =
      controllerCapability ??
      (supervised
        ? await requiredSecret(process.env, "LEGION_BOOT_TOKEN")
        : await requiredControllerCapability(process.env));
    controllerCapability = capability;
    const launched = classifySession(process.env).kind === "controller";
    // The controller's own transcript, which persistedTranscript puts on disk, is recorded so the
    // controller's own `task` subagents are recognised even when the transcript is not a file on
    // disk; a hand-started takeover records nothing.
    const { sessionFile, agentId } = await persistedTranscript(context);
    if (launched) recordBootstrappedSession(sessionFile);

    const project = requiredEnvironment(process.env, "LEGION_PROJECT");
    // The daemon names the project's channels to the controller it launched alone, so only it hears
    // them; any other ignores whatever LEGION_SLACK_CHANNELS it inherited.
    const slackChannels = supervised ? daemonControllerSlackChannels(process.env) : [];
    const client = daemon();
    // The health route, which answers the project in one word: the boot check read the whole
    // project body for it before (dispatch://INFRA-2694).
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
        // A refusal that arrives after the session's stop began writes no line: the stop overtook
        // this claim, and such a claim says nothing (`claimOnce`).
        if (error instanceof LegionDaemonApiError && !stopped.signal.aborted) {
          // The daemon's detail is its own text, and it can echo the boot token it was sent.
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
    // From here the registered session can mint grants, whether or not it claims the Envoy role.
    claimComplete = false;
    mintControllerGrant = () =>
      client.controllerGrant({ sessionId: sessionID, secret: registration.secret });
    controllerReader = { claimToken: registration.claimToken, secret: registration.secret };
    controllerSessionID = sessionID;
    controllerTranscript = launched ? sessionFile : undefined;
    progress.registered = true;
    if (supervised) deps.repositorySkills?.(registration);
    const envoyContext = "setInterval" in context ? context : undefined;
    if (stopped.signal.aborted) return;
    if (context.sessionManager.getSessionId() !== sessionID) {
      if (!launched) throw new Error("the session changed while the controller claim ran");
      claimHandedOver = true;
      return;
    }
    // A claim the listener answered 503 wrote nothing - every try met a conflict, or the takeover
    // record a claim writes first did not store - or landed and stands, with only the handover of
    // the session it replaces not recorded (`claimStandsWithoutHandover`). Either is made again
    // after a growing wait (claimRoleAgainOnBusy), each wait logged with its attempt and the
    // listener's answer, and the claim widget shows which of the two it waits on - that the
    // controller holds no Envoy role yet, or that it holds the role and claims again for the
    // handover - until the claim lands (taken down below). The bound follows who started the
    // claim. The daemon-launched controller's own
    // claim at `session_start` claims again, as the claim boot does, rather than exiting for a
    // relaunch that would meet the same 503; it is bounded by the daemon's registration deadline
    // (120 s x 3 by default), after which the daemon retires and relaunches a controller that never
    // reported ready, logging the claim, the reason and the launch it counts (supervise's
    // registrationDeadline). A session change there never reaches this claim: the daemon refuses a
    // registration from a session other than the one it recorded (SameAgentRefusal, 409), so the
    // controller exits (claimOnce) and is relaunched on its recorded session. Under `controller:
    // daemon` the controller runs as `omp --mode rpc`, where the widget and the notices are frames
    // to the daemon that nothing shows: each wait shows in the Oh My Pi log of the controller's
    // session. A command a person typed (`/legion-claim-controller`, `/legion-controller-start`),
    // wherever it runs, and any claim of a controller the daemon did not launch, also shows each
    // wait as a notice and gives up after CONTROLLER_CLAIM_BUSY_ATTEMPTS tries, so it fails where
    // the person sees it, with the listener's answer (for a claim that stands, that it holds the
    // role and only the handover is missing); in the daemon-launched controller its process
    // stays up, with the role and topics its first claim took, and its waits are in that log.
    // Every wait ends at the session's stop (`stopped`), and no claim is made after it.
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
    // Envoy refused a step of this claim because the session's stop has begun
    // (`claimRefusedForStop`): that stop is this claim's too, so the claim ends quietly
    // (`claimOnce`). In RPC mode a SIGTERM stops Envoy's session with no `session_shutdown`.
    const heardStop = (error: unknown): never => {
      if (claimRefusedForStop(error)) stop();
      throw error;
    };
    try {
      // `replaces`, the session the registration says this one replaces (the controller session
      // the daemon forgot), is the claim's `previous_session_id`: the listener hands that
      // session's unread direct and role messages to this one once the claim lands.
      await claimRoleAgainOnBusy(
        () =>
          claimEnvoyRole(
            sessionID,
            registration.claimToken,
            envoyContext,
            registration.replaces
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
      // A claim that gave up, or met any other refusal, takes its waiting line down: the claim no
      // longer claims again, and its failure is what the person reads now.
      if (waitShown && claimWidget?.session === sessionID) {
        claimWidget.clear();
        claimWidget = undefined;
      }
      // The listener's 503 thrown here is the bounded role claim giving up after its counted tries,
      // the one failure a typed claim of the daemon-launched controller is answered on screen for
      // (`claimOnce`). One to a claim that stands is not a claim that holds nothing: what it says
      // is that the controller holds the role, and only the handover of the session it replaces is
      // missing.
      if (error instanceof Error && listenerAskedToClaimAgain(error)) {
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
    if (stopped.signal.aborted || context.sessionManager.getSessionId() !== sessionID) return;
    envoyPluginInterface().controllerSession = sessionID;
    if (waitShown && claimWidget?.session === sessionID) {
      claimWidget.clear();
      claimWidget = undefined;
    }
    // The role claim, not a session subscription, opens the controller's Envoy delivery lane.
    // The project's Slack channels, as the daemon that launched this controller names them: each
    // channel's app mentions, for as long as this session holds the controller role, never
    // registered with the listener, so a resume hears the list it is launched with and no other.
    for (const channel of slackChannels) {
      await subscribeLegionNotice(
        sessionID,
        slackMentionTopic(channel),
        envoyContext,
        registration.claimToken
      ).catch(heardStop);
    }
    if (supervised) {
      await client.ready({
        claimToken: registration.claimToken,
        sessionId: sessionID,
        secret: registration.secret,
        generation: registration.generation,
      });
    }
    claimComplete = true;
    // A re-claim's refusal or hand-over the widget still shows is out of date once a claim succeeds.
    claimWidget?.clear();
    claimWidget = undefined;
  };

  // A terminal controller claims only once the host runs its positional slash command.
  const handleSessionStart = async (context: SessionContext): Promise<void> => {
    if (!daemonLaunchedController(process.env)) return;
    const sessionID = context.sessionManager.getSessionId();
    if (controllerSessionID === undefined || controllerSessionID === sessionID) {
      await queueClaim(context, { registered: false }, "daemon");
    }
  };

  // The terminal executes this command after startup. Keep failures visible in the terminal.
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
      try {
        await claimOnce(context, { registered: false }, "typed");
      } catch (error) {
        // A session already stopping cannot act on a claim refusal.
        if (stopped.signal.aborted) return;
        const message = messageFor(error);
        logger.error(`[legion] the controller claim failed: ${message}`);
        context.ui.notify(
          `legion: the controller claim failed: ${message}. Run /legion-claim-controller to claim again.`,
          "warning"
        );
      }
    });
  };

  /**
   * `/new`, `/resume`, or `/fork` can replace the controller session and its transcript in place.
   * The caller never passes a `task` subagent's session (legion.ts `afterSessionChange`). A session
   * that is still the one last registered, on the same transcript, claims again only when that
   * claim did not finish. If navigation overtook a claim, the re-claim reports the handover.
   *
   * A re-claim that has to wait for the claim in flight says so at once, on the screen as the
   * session change stands, so a `/new` held behind a hung start claim says what holds it. Its
   * outcome (that hand-over, its refusal) is shown where the session change's reset leaves it. Oh
   * My Pi's `/new` (command-controller.ts `#runNewSessionFlow` at the pinned tag) awaits
   * `newSession`, which emits session_switch last and awaits every handler (agent-session.ts
   * `newSession`), and only then resets the transcript and clears the scrollback: a notice, which
   * goes to the transcript, shown while the handler runs is wiped before the operator can read it.
   * With a subagent view focused, that flow first returns to the main session, and the replay that
   * return runs can wait on file writes and on `setImmediate` before the reset (session-focus-
   * controller.ts `#attach`, ui-helpers.ts `renderSessionContextIncrementally`), so a notice from
   * a timer can still land before the reset. So the outcome goes to the host's extension widget
   * (`ui.setWidget`, key `legion-controller-claim`), which neither that reset, the transient UI it
   * clears, nor the return to the main session takes down; the session's next run
   * (`handleAgentStart`) or a later claim that succeeds does. A host with no widget shows the
   * outcome as notices from its managed timer once the re-claim settles, a macrotask that runs
   * after an unfocused `/new`'s reset, which waits on nothing but promises. A re-claim that settles
   * once the session's stop has begun (`stop`) shows no outcome: the stop ends the process itself.
   *
   * The claim runs with a context whose `ui` collects its notices for the same delivery and that
   * delegates everything else to the host's (`Object.create`, as the host scopes a handler's
   * context, so its live accessors stay live): a notice from anywhere in the claim path joins the
   * outcome, and one shown through that context once the outcome is out (the Envoy role claim
   * keeps the context) goes to the screen at once.
   */
  const reclaimAfterSessionChange = async (context: SessionContext): Promise<void> => {
    const iface = envoyPluginInterface();
    if (
      iface.controllerSession === controllerSessionID &&
      context.sessionManager.getSessionId() !== controllerSessionID
    ) {
      iface.controllerSession = undefined;
    }
    if (classifySession(process.env).kind !== "controller") return;
    if (
      claimComplete &&
      context.sessionManager.getSessionId() === controllerSessionID &&
      context.sessionManager.getSessionFile() === controllerTranscript
    ) {
      // Back on the session the daemon still holds as the controller: a widget a re-claim showed
      // for another session (one refused after a `/new`) speaks of that session, not this one.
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
    // The host's widget is passed through as it is: it outlasts the session change's reset, so a
    // claim that waits on the listener shows so at once (`claimWith`'s waiting state).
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
    // Whether this claim reached its registration: one refused after it left this session
    // registered, so its grants mint; one refused before it registered nothing for it.
    const progress: ClaimProgress = { registered: false };
    // Whether the re-claim's claim landed: its wait notices are then dropped from those it shows.
    let landed = false;
    try {
      noteWait(context);
      await serialised(async () => {
        waitNotices.clear();
        if (claimHandedOver) {
          claimHandedOver = false;
          notify(
            "legion: the session changed while the controller claim ran. The claim for the new session follows.",
            "info"
          );
        }
        await claimOnce(deferred, progress, "daemon");
        landed = true;
      });
    } catch (error) {
      notify(
        progress.registered
          ? `legion: re-claiming the controller for this session failed (${messageFor(error)}). The session keeps its controller registration, so the \`legion\` tool's set_status still works, but until a re-claim succeeds controller wakes and merges will not reach this session.`
          : `legion: re-claiming the controller for this session failed (${messageFor(error)}). Until a re-claim succeeds, controller wakes and merges will not reach this session, and the \`legion\` tool's set_status and its other operations that call the daemon have no controller grant to mint and fail.`,
        "warning"
      );
    } finally {
      const { ui } = context;
      // Once the session's stop has begun, the re-claim drops every notice it held for its
      // outcome: its failure notice, its wait notices and the start claim's hand-over. The stop
      // ends the process itself.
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

  /**
   * Clear this session's claim widget when its next turn starts. A subagent's run cannot clear it.
   */
  const handleAgentStart = (context: SessionContext): void => {
    const sessionID = context.sessionManager.getSessionId();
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

  const stop = (): void => {
    stopped.abort();
    const iface = envoyPluginInterface();
    if (iface.controllerSession === controllerSessionID) iface.controllerSession = undefined;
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
    stop,
  };
}
