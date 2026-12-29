import { randomUUID } from "node:crypto";
import path from "node:path";
import { daemonContract } from "@legion/contracts/daemon-contract";
import { activeDispatchSettings } from "@legion/envoy-client/dispatch-config";
import { DispatchClient, type DispatchClientOptions } from "@legion/envoy-client/dispatch-http";
import { sessionDirectory as dispatchSessionDirectory } from "@legion/envoy-client/dispatch-session-directory";
import { writeSessionTitle } from "@legion/envoy-client/dispatch-session-state";
import { messageFor } from "@legion/envoy-client/errors";
import {
  sessionConfigFile,
  sessionDispatchSettings,
  sessionEnvoySettings,
} from "@legion/envoy-client/session-settings";
import { createEnvoyClient } from "@legion/envoy-client/transport";
import {
  createFailureLogGate,
  createLegionDaemonClient,
  type LegionDaemonClient,
  withBound,
} from "@legion/pi-shared/daemon-client";
import { currentSessionID } from "@legion/pi-shared/dispatch-session-id";
import { readGoalContext } from "@legion/pi-shared/goal-context";
import { findPushedBranchHead, paneHandoffReport } from "@legion/pi-shared/handoff-record";
import { hostAgentRegistry } from "@legion/pi-shared/host-agent-registry";
import { matchInjectedUserTurn } from "@legion/pi-shared/injected-user-turns";
import {
  ENVOY_PLUGIN_INTERFACE_VERSION,
  LEGACY_LEGION_LOADED_KEY,
  LEGION_PLUGIN_LOADED_KEY,
  readEnvoyPluginInterface,
} from "@legion/pi-shared/interface";
import { mintClaimGrant } from "@legion/pi-shared/legion-phase-ops";
import {
  createPhaseReminder,
  type EnvoyPublish,
  ompReminderSender,
} from "@legion/pi-shared/phase-reminder";
import {
  assistantRanTool,
  isInbound,
  PHASE_STALL_ENTRY,
  restorePhaseStallEntry,
  turnEndOf,
} from "@legion/pi-shared/phase-stall";
import type {
  AgentEndEvent,
  CommandContext,
  PiApi,
  SessionContext,
  SessionStopEventResult,
} from "@legion/pi-shared/pi-types";
import { legionRoleClaimBridge } from "@legion/pi-shared/role-claim-bridge";
import { everyRowSkills } from "@legion/pi-shared/role-skills";
import {
  asyncJobKinds,
  reportActivityBetweenTurns,
  reportActivityWithin,
  type SessionActivityReport,
  sameSessionActivity,
  sessionActivity,
  sessionActivityRequest,
} from "@legion/pi-shared/session-activity";
import { stallLimits, stallSweepMs } from "@legion/pi-shared/stall-limits";
import {
  createStallWatchdog,
  type StallWatchdog,
  type StallWatchdogProcesses,
} from "@legion/pi-shared/stall-watchdog";
import { clearStartupTurn } from "@legion/pi-shared/startup-turn";
import { liveSessionCompacting, subagentSessionCheck } from "@legion/pi-shared/subagent-session";
import { markUpdateAnswered } from "@legion/pi-shared/update-answered";
import { logger } from "@oh-my-pi/pi-utils";
import pkg from "../package.json";
import {
  hasPreparedTrialPolicy,
  hasTrialJournalEntry,
  type LaunchTrialPrompt,
  latestVendorBaseRecord,
  readLaunchTrialPrompt,
  systemPromptArmsVariable,
  type TrialPromptLineage,
  trialLineageFor,
} from "../src/arm-prompt-exposure";
import {
  type CapabilityBudgets,
  type CapabilityHost,
  measureCapabilities,
  ompCapabilityHost,
} from "../src/capability-report";
import {
  CAPABILITY_SEND_TIMEOUT_MS,
  CAPABILITY_TICK_MS,
  createCapabilitySchedule,
} from "../src/capability-schedule";
import { createClaimSession } from "../src/claim-session";
import { classifySession, type LegionSessionKind, requiredEnvironment } from "../src/classify";
import { controllerProcess } from "../src/controller-process";
import { createControllerSession } from "../src/controller-session";
import { firstReflection, hasMemoryArm, reflectionContext } from "../src/first-reflection";
import { createGoalContextHook, GOAL_CONTEXT_DEADLINE_MS } from "../src/goal-context-hook";
import { ompHostStop, quitOmpHost } from "../src/host-stop";
import { createModelFallback } from "../src/model-fallback";
import { RepositorySkills } from "../src/repository-skills";
import { SkillCollections, sessionSkills } from "../src/role-skills";
import { sessionActivityPeriodMs } from "../src/session-activity-period";
import { applySessionTitle, legionSessionTitle } from "../src/session-title";
import { createStallAborter } from "../src/stall-abort";
import { createStallTeller } from "../src/stall-evidence";
import { createStallExits } from "../src/stall-exits";
import { createStallProcesses, type StallProcessesDeps } from "../src/stall-recovery";
import { createLegionTool } from "../src/tools";
import { createTurnOutcomeReporter } from "../src/turn-outcome";
import {
  createVendorBaseTrial,
  type TrialExposure,
  vendorBaseTrialVariable,
} from "../src/vendor-base-trial";
import {
  branchHoldsWorkspaceRecreatedNotice,
  type WorkspaceRecreatedNotice,
  withoutRepeatedWorkspaceRecreatedNotice,
  workspaceRecreatedMessage,
  workspaceRecreatedNotice,
} from "../src/workspace-recreated";

const PI_LEGION_USER_AGENT = `pi-legion/${pkg.version}`;

const PLUGIN_CONTRACT = daemonContract(pkg, import.meta.dir);

const skillCollections = new SkillCollections(path.resolve(import.meta.dir, ".."));
process.once("exit", () => skillCollections.dispose());

const repositorySkills = new RepositorySkills();
process.once("exit", () => repositorySkills.dispose());

const nativeExit = (code: number): never => process.exit(code) as never;
let exitProcess = nativeExit;
let quitHost: (code: number) => Promise<void> | undefined = quitOmpHost;
export function setLegionBootstrapExitForTests(hook?: (code: number) => never): void {
  exitProcess = hook ?? nativeExit;
  quitHost = hook === undefined ? quitOmpHost : () => undefined;
}

let stallProcessHost: (deps: StallProcessesDeps) => StallWatchdogProcesses = createStallProcesses;
export function setLegionStallProcessesForTests(
  host: ((deps: StallProcessesDeps) => StallWatchdogProcesses) | undefined
): void {
  stallProcessHost = host ?? createStallProcesses;
}

let capabilityHost: () => CapabilityHost = ompCapabilityHost;
export function setLegionCapabilityHostForTests(host: () => CapabilityHost): void {
  capabilityHost = host;
}

let capabilityBudgets: CapabilityBudgets | undefined;
export function setLegionCapabilityBudgetsForTests(budgets: CapabilityBudgets | undefined): void {
  capabilityBudgets = budgets;
}

let capabilitySendTimeoutMs = CAPABILITY_SEND_TIMEOUT_MS;
export function setLegionCapabilitySendTimeoutForTests(ms: number | undefined): void {
  capabilitySendTimeoutMs = ms ?? CAPABILITY_SEND_TIMEOUT_MS;
}

async function persistedTranscript(
  context: CommandContext | SessionContext
): Promise<{ readonly sessionFile: string; readonly agentId: string }> {
  await context.sessionManager.ensureOnDisk();
  const sessionFile = context.sessionManager.getSessionFile();
  if (!sessionFile?.endsWith(".jsonl")) {
    throw new Error("Legion session must have a persisted transcript");
  }
  const agentId = path.basename(sessionFile, ".jsonl");
  if (!agentId) throw new Error("Legion session transcript has no agent id");
  return { sessionFile, agentId };
}

function envoyPluginRefusal(): string | undefined {
  const legacy = (globalThis as Record<symbol, unknown>)[LEGACY_LEGION_LOADED_KEY];
  if (legacy !== undefined) {
    const where = typeof legacy === "string" ? ` from ${legacy}` : "";
    return `Legion plugin at ${import.meta.url} found the pre-split @sjawhar/pi-legion-envoy loaded${where}; uninstall @sjawhar/pi-legion-envoy (omp plugin uninstall @sjawhar/pi-legion-envoy) and keep @sjawhar/pi-envoy beside @sjawhar/pi-legion`;
  }
  const reading = readEnvoyPluginInterface();
  switch (reading.kind) {
    case "present":
      return undefined;
    case "absent":
      return `Legion plugin at ${import.meta.url} needs @sjawhar/pi-envoy at interface version ${ENVOY_PLUGIN_INTERFACE_VERSION}, found none; install @sjawhar/pi-envoy beside @sjawhar/pi-legion`;
    case "mismatch":
      return `Legion plugin at ${import.meta.url} needs @sjawhar/pi-envoy at interface version ${reading.expected}, found version ${reading.found} from ${reading.from}; install the @sjawhar/pi-envoy released with this @sjawhar/pi-legion`;
  }
}

export default function legionExtension(pi: PiApi): void {
  const instance = randomUUID().slice(0, 8);
  logger.debug("extension instance loaded", { extension: import.meta.url, instance });
  (globalThis as Record<symbol, unknown>)[LEGION_PLUGIN_LOADED_KEY] = {
    from: import.meta.url,
    envoyInterface: ENVOY_PLUGIN_INTERFACE_VERSION,
    agentCatalogs: [path.resolve(import.meta.dir, "..")],
    everyRowSkills: () => skillCollections.collection("every", everyRowSkills()),
  };
  pi.on("resources_discover", async () => {
    try {
      const kind = classifySession(process.env);
      const { key, skills } = sessionSkills(kind);
      const repository = kind.kind === "controller" ? repositorySkills.paths() : [];
      return { skillPaths: [skillCollections.collection(key, skills), ...repository] };
    } catch (error) {
      logger.error("Legion gives this session none of its role's skills", {
        error: messageFor(error),
      });
      return {};
    }
  });
  if (controllerProcess(process.env)) {
    legionRoleClaimBridge().controllerProcess = true;
  }

  const checkSubagentSession = subagentSessionCheck();

  let paneContext: SessionContext | undefined;
  const reminderSession = (context: SessionContext): boolean =>
    claimSession.capability(context.sessionManager.getSessionId()) !== undefined;
  const legionClaimSession = (context: CommandContext | SessionContext): boolean => {
    const sessionID = context.sessionManager.getSessionId();
    return (
      claimSession.capability(sessionID) !== undefined ||
      controllerSession.isClaimedSession(sessionID)
    );
  };
  const modelFallbackSession = async (context: SessionContext): Promise<boolean> =>
    !(await checkSubagentSession(context)) && legionClaimSession(context);
  const paneClaim = () =>
    paneContext === undefined
      ? undefined
      : claimSession.capability(paneContext.sessionManager.getSessionId());
  const limits = stallLimits(process.env, logger, process.env.LEGION_ROLE);
  let noticePublisher: Promise<EnvoyPublish | undefined> | undefined;
  const publisher = (): Promise<EnvoyPublish | undefined> => {
    noticePublisher ??= sessionEnvoySettings(sessionConfigFile("omp", process.env), process.env, {
      cwd: process.cwd(),
      nats: false,
      session: currentSessionID,
    })
      .then((envoy) =>
        envoy.enabled
          ? createEnvoyClient({ baseUrl: envoy.url, credential: envoy.credential, fetch }).publish
          : undefined
      )
      .catch((error: unknown) => {
        noticePublisher = undefined;
        throw error;
      });
    return noticePublisher;
  };
  const phaseReminder = createPhaseReminder({
    sendReminder: ompReminderSender(pi),
    turnPending: () =>
      paneContext?.isIdle?.() === false || paneContext?.hasPendingMessages?.() === true,
    retainsCards: true,
    armTimer: (callback, delayMs) => paneContext?.setTimeout(callback, delayMs),
    saveEntry: (entry) => pi.appendEntry(PHASE_STALL_ENTRY, entry),
    claim: paneClaim,
    readOwed: (input, signal) => roleDaemon().owed(input, { signal }),
    readTask: (input, signal) => roleDaemon().task(input, { signal }),
    reportNews: (input, signal) => roleDaemon().waitNews(input, { signal }),
    wakeChanged: () => {
      if (paneContext !== undefined) void reportActivity(paneContext, { turnEnd: false });
    },
    publisher,
    project: process.env.LEGION_PROJECT,
    limits,
    log: logger,
  });

  const modelFallback = createModelFallback({ log: logger });

  const cyberPolicyRefusal = async (message: unknown): Promise<boolean> =>
    (await import("@oh-my-pi/pi-ai/error")).isCyberPolicyRefusal(message);

  const activityPeriodMs = sessionActivityPeriodMs(process.env, logger);
  const mayLogActivityFailure = createFailureLogGate(Date.now);
  let lastActivity: SessionActivityReport | undefined;
  let betweenTurnsOpen = false;
  const reportActivity = async (
    context: SessionContext,
    options: { readonly turnEnd: boolean }
  ): Promise<void> => {
    if (!options.turnEnd && betweenTurnsOpen) return;
    const sessionID = context.sessionManager.getSessionId();
    const claim = claimSession.capability(sessionID);
    if (claim === undefined) {
      const registered = claimSession.registered();
      if (options.turnEnd && registered !== undefined) {
        logger.warn(
          "legion: skipped this session's activity report because the claim is registered to a different session",
          { issue: registered.issue, session: sessionID, claimSession: registered.sessionID }
        );
      }
      return;
    }
    const report = sessionActivity(
      asyncJobKinds(context.getAsyncJobSnapshot?.() ?? null),
      phaseReminder.phaseWake()
    );
    if (
      !options.turnEnd &&
      lastActivity !== undefined &&
      sameSessionActivity(lastActivity, report)
    ) {
      return;
    }
    const request = sessionActivityRequest({
      claim,
      report,
    });
    lastActivity = report;
    const bounded = options.turnEnd ? reportActivityWithin : reportActivityBetweenTurns;
    if (!options.turnEnd) betweenTurnsOpen = true;
    try {
      await bounded((body, signal) => roleDaemon().activity(body, { signal }), request);
    } catch (error) {
      if (lastActivity === report) lastActivity = undefined;
      if (mayLogActivityFailure(claim.claimToken)) {
        logger.warn("legion: this session's activity report did not reach the daemon", {
          issue: claim.issue,
          error: messageFor(error),
        });
      }
    } finally {
      if (!options.turnEnd) betweenTurnsOpen = false;
    }
  };

  const endTurn = async <Settled>(
    context: SessionContext,
    settle: () => Promise<Settled>
  ): Promise<Settled | undefined> => {
    const settled = reminderSession(context) ? await settle() : undefined;
    await reportActivity(context, { turnEnd: true });
    return settled;
  };

  const settleTurn = async (
    reply: unknown,
    context: SessionContext
  ): Promise<SessionStopEventResult | undefined> => {
    const reminder = await endTurn(context, () => phaseReminder.settle(turnEndOf(reply)));
    return reminder === undefined ? undefined : { continue: true, additionalContext: reminder };
  };

  let daemonClient: LegionDaemonClient | undefined;
  const roleDaemon = (signal?: AbortSignal): LegionDaemonClient => {
    if (signal === undefined && daemonClient !== undefined) return daemonClient;
    const client = createLegionDaemonClient(requiredEnvironment(process.env, "LEGION_DAEMON_URL"), {
      pluginContract: PLUGIN_CONTRACT,
      ...(signal === undefined
        ? {}
        : { fetch: ((input, init) => fetch(input, { ...init, signal })) as typeof fetch }),
    });
    if (signal === undefined) daemonClient = client;
    return client;
  };

  const turnOutcomes = createTurnOutcomeReporter({
    daemon: roleDaemon,
    claim: (sessionID) => claimSession.capability(sessionID),
    log: logger,
    cyberPolicyRefusal,
    carried: () => phaseReminder.turnCarried(),
  });

  const claimSession = createClaimSession({
    daemon: roleDaemon,
    persistedTranscript,
    exitProcess: (code) => exitProcess(code),
    hostStop: ompHostStop,
    startShutdown: () => quitHost(1),
  });
  const controllerSession = createControllerSession({
    daemon: roleDaemon,
    persistedTranscript,
    pi,
    exitProcess: (code) => exitProcess(code),
    hostStop: ompHostStop,
    repositorySkills: (registration) => {
      try {
        repositorySkills.write(registration);
      } catch (error) {
        logger.error("Legion gives the controller none of its repository's skills", {
          error: messageFor(error),
        });
      }
    },
  });

  const sessionDispatchClient = async (
    options: Pick<DispatchClientOptions, "deadlineMs" | "retryNoRoute" | "signal"> = {}
  ): Promise<DispatchClient | undefined> => {
    const config = activeDispatchSettings(
      (
        await sessionDispatchSettings(sessionConfigFile("omp", process.env), process.env, {
          cwd: process.cwd(),
          session: currentSessionID,
        })
      ).dispatch
    );
    return config === null
      ? undefined
      : new DispatchClient(config.url, config.credential, fetch, {
          ...options,
          userAgent: PI_LEGION_USER_AGENT,
        });
  };

  let stallWatch: StallWatchdog | undefined;
  const stallSweep = (): void => {
    void stallWatch?.sweep();
  };
  const armStallWatch = (session: LegionSessionKind): void => {
    const stateDir = requiredEnvironment(process.env, "LEGION_STATE_DIR");
    stallWatch = createStallWatchdog({
      now: Date.now,
      limits,
      isIdle: () => paneContext?.isIdle?.() ?? false,
      processes: stallProcessHost({
        sessionFile: () => {
          const file = paneContext?.sessionManager.getSessionFile();
          return file?.endsWith(".jsonl") === true ? file : undefined;
        },
        openCalls: () => stallWatch?.openCalls() ?? [],
        backgroundJobs: () => paneContext?.getAsyncJobSnapshot?.()?.running ?? [],
        log: logger,
      }),
      teller: createStallTeller({
        now: Date.now,
        session: () => session,
        claim: paneClaim,
        project: process.env.LEGION_PROJECT,
        readOwed: (input, signal) => roleDaemon().owed(input, { signal }),
        publisher,
        reportStopped: async (claim, report) => {
          const daemon = roleDaemon();
          const grantId = await mintClaimGrant(daemon, claim);
          await daemon.stallStopped({ grantId, ...report });
        },
        appendEntry: (customType, data) => pi.appendEntry(customType, data),
        log: logger,
      }),
      aborter: createStallAborter({
        context: () => paneContext,
        sendMessage: (message, options) => pi.sendMessage(message, options),
      }),
      exits:
        session.kind === "controller"
          ? undefined
          : {
              counter: createStallExits({ stateDir, session, now: Date.now, log: logger }),
              exitProcess: (code) => exitProcess(code),
            },
      log: logger,
    });
  };

  const subagentEvent = (context: SessionContext): boolean => context.agent?.kind === "sub";

  pi.on("tool_call", async (event, context) => {
    if (subagentEvent(context)) return;
    stallWatch?.callRequested(event);
    if (
      limits.callBoundMs > 0 &&
      controllerSession.isClaimedSession(context.sessionManager.getSessionId())
    ) {
      return { deadlineMs: limits.callBoundMs };
    }
  });
  pi.on("tool_execution_start", async (event, context) => {
    if (subagentEvent(context)) return;
    stallWatch?.executionStarted(event);
  });
  pi.on("tool_execution_end", async (event, context) => {
    if (subagentEvent(context)) return;
    stallWatch?.executionEnded(event);
  });
  pi.on("tool_result", async (event, context) => {
    if (subagentEvent(context)) return;
    stallWatch?.resultDelivered(event);
  });
  pi.on("turn_end", async (_event, context) => {
    if (subagentEvent(context)) return;
    stallWatch?.turnEnded();
  });
  const pendingAtEnd = new WeakSet<AgentEndEvent>();
  pi.on("agent_end", async (event, context) => {
    if (context.hasPendingMessages?.() === true) pendingAtEnd.add(event);
  });
  pi.on("agent_end", async (_event, context) => {
    if (subagentEvent(context)) return;
    stallWatch?.turnEnded();
  });

  const titleSession = async (context: SessionContext): Promise<void> => {
    const title = legionSessionTitle(classifySession(process.env), process.env.LEGION_PROJECT);
    if (title === undefined) return;
    await applySessionTitle(pi, context, title);
    const sessionID = context.sessionManager.getSessionId();
    if (sessionID === "") return;
    writeSessionTitle(
      dispatchSessionDirectory(process.env, sessionID),
      context.sessionManager.getSessionName?.() ?? title
    );
  };

  let recreatedNotice: WorkspaceRecreatedNotice | undefined;
  let rootTrial: LaunchTrialPrompt | undefined;
  let trialRootID: string | undefined;
  let trialHost: { sessionID: string; lineage: TrialPromptLineage } | undefined;
  let pendingChildTrial: { sessionID: string; records: readonly unknown[] } | undefined;
  let priorPreparedChildSession: string | undefined;

  const attachTrialHost = (context: SessionContext): void => {
    const sessionID = context.sessionManager.getSessionId();
    if (trialHost?.sessionID === sessionID) return;
    trialHost?.lineage.forget(trialHost.sessionID);
    trialHost = undefined;
    const roster = hostAgentRegistry?.global();
    if (!roster || !sessionID) return;
    const lineage = trialLineageFor(roster);
    lineage.attach(sessionID);
    trialHost = { sessionID, lineage };
  };

  pi.on("session_start", async (_event, context) => {
    if (await checkSubagentSession(context)) return;
    attachTrialHost(context);
    await titleSession(context);
    paneContext = context;
    const branch = context.sessionManager.getBranch?.() ?? [];
    phaseReminder.restore(restorePhaseStallEntry(branch));
    const session = classifySession(process.env);
    if (session.kind === "not-legion") return;
    const refusal = envoyPluginRefusal();
    if (refusal !== undefined) {
      logger.error(refusal);
      exitProcess(1);
    }
    armStallWatch(session);
    context.setInterval(stallSweep, stallSweepMs(limits));
    registerLegionTool();
    await activateLegionTool();
    if (session.kind === "controller") {
      await controllerSession.handleSessionStart(context);
    } else {
      recreatedNotice = workspaceRecreatedNotice(
        process.env,
        session.kind === "root-architect" ? session.tree : session.issue
      );
      if (recreatedNotice !== undefined) {
        void pi.sendMessage(workspaceRecreatedMessage(recreatedNotice), {
          deliverAs: "steer",
          triggerTurn: false,
        });
      }
      await claimSession.bootstrap(context);
      const armManifest = process.env[systemPromptArmsVariable];
      const bootTokenPath = process.env.LEGION_BOOT_TOKEN_FILE;
      const launch = claimSession.capability(context.sessionManager.getSessionId());
      if (armManifest && bootTokenPath && launch) {
        try {
          const trial = readLaunchTrialPrompt(armManifest, bootTokenPath, launch);
          if (trial) {
            rootTrial = trial;
            trialHost?.lineage.register(launch.sessionID, trial);
            trialRootID = launch.sessionID;
          }
        } catch {
          logger.warn("legion: could not read the system prompt arm manifest");
        }
      }
      if (reminderSession(context)) await phaseReminder.armResumeReminder();
      context.setInterval(() => {
        if (paneContext !== undefined) {
          void reportActivity(paneContext, { turnEnd: false });
        }
      }, activityPeriodMs);
      const capabilityClaim = claimSession.capability(context.sessionManager.getSessionId());
      if (capabilityClaim !== undefined) {
        const capabilityInput = {
          cwd: context.cwd,
          sessionId: capabilityClaim.sessionID,
          issue: capabilityClaim.issue,
          promptAgents: capabilityClaim.promptAgents ?? [],
          activeTools: pi.getActiveTools(),
          agentsExposed: pi.agents !== undefined,
        };
        const capabilitySchedule = createCapabilitySchedule({
          claim: capabilityClaim,
          measure: () => measureCapabilities(capabilityHost(), capabilityInput, capabilityBudgets),
          send: (report, signal) =>
            roleDaemon().ready(
              {
                claimToken: capabilityClaim.claimToken,
                sessionId: capabilityClaim.sessionID,
                secret: capabilityClaim.secret,
                generation: capabilityClaim.generation,
                capabilities: report,
              },
              { signal }
            ),
          sendTimeoutMs: capabilitySendTimeoutMs,
          isIdle: () => paneContext?.isIdle?.(),
          log: (message, fields) => logger.warn(message, fields),
        });
        context.setInterval(() => {
          void capabilitySchedule.tick();
        }, CAPABILITY_TICK_MS);
      }
    }
  });

  pi.on("before_agent_start", async (event, context) => {
    pendingChildTrial = undefined;
    const sessionID = context.sessionManager.getSessionId();
    const base = event.systemPrompt;
    const marker = "Live instruction trial claim is active.";
    const ordinary = () =>
      base &&
      (priorPreparedChildSession === sessionID ||
        hasPreparedTrialPolicy(context.sessionManager.getBranch?.() ?? []))
        ? { systemPrompt: base, replaceSystemPromptPrefix: true }
        : undefined;
    if (context.agent?.kind !== "sub") {
      if (!base) return undefined;
      if (!rootTrial) return ordinary();
      if (trialRootID !== sessionID || !claimSession.capability(sessionID)) {
        return { systemPrompt: base, replaceSystemPromptPrefix: true };
      }
      const entries = context.sessionManager.getBranch?.() ?? [];
      for (const record of rootTrial.arms) {
        if (!hasTrialJournalEntry(entries, record)) pi.appendEntry("experiments", record);
      }
      const passages = rootTrial.arms.map(({ live }) => live.intendedText).filter(Boolean);
      return { systemPrompt: [...base, ...passages, marker], replaceSystemPromptPrefix: true };
    }
    const roster = hostAgentRegistry?.global();
    if (!roster) return ordinary();
    const lineage = trialLineageFor(roster);
    const answer = await lineage.resolveChild(sessionID);
    if (!answer || answer.kind === "no-trial") return ordinary();
    if (answer.kind === "unverified") {
      const rootSessionId = answer.rootSessionID ?? lineage.soleRootSessionID();
      pendingChildTrial = {
        sessionID,
        records: [
          {
            v: 1,
            live: {
              issueKey: null,
              ancestry: "unverified",
              ...(rootSessionId ? { rootSessionId } : {}),
            },
          },
        ],
      };
      return ordinary();
    }
    if (!base) return undefined;
    const records = answer.arms;
    const additions = records.map(({ live }) => live.intendedText).filter(Boolean);
    const rootSessionId = answer.rootSessionID;
    pendingChildTrial = {
      sessionID,
      records: records.map((record) => ({
        ...record,
        live: { ...record.live, rootSessionId, ancestry: "verified" },
      })),
    };
    const systemPrompt = [...base, ...additions, marker];
    priorPreparedChildSession = sessionID;
    return { systemPrompt, replaceSystemPromptPrefix: true };
  });

  const hostLineage = () => {
    const roster = hostAgentRegistry?.global();
    return roster ? trialLineageFor(roster) : undefined;
  };
  const vendorBaseTrial = createVendorBaseTrial({
    configPath: process.env[vendorBaseTrialVariable],
    now: Date.now,
    assigneeOf: async (issueKey) => {
      try {
        const client = await sessionDispatchClient();
        if (!client) {
          return (await hostLineage()?.assigneeOf(issueKey)) ?? undefined;
        }
        const details = await client.getIssue(issueKey);
        const read = details ? Reflect.get(details, "assignee") : undefined;
        return typeof read === "string" ? read : undefined;
      } catch (error) {
        const known = await hostLineage()?.assigneeOf(issueKey);
        if (known === undefined) throw error;
        return known ?? undefined;
      }
    },
    onAssigned: (issueKey, assignee) => {
      hostLineage()?.registerAssignee(issueKey, assignee);
    },
    importModule: async (modulePath) => await import(modulePath),
  });
  const vendorBaseInput = async (context: SessionContext) => {
    const sessionID = context.sessionManager.getSessionId();
    const subagent = context.agent?.kind === "sub";
    const lineage = hostLineage();
    let issueKey: string | undefined;
    if (!subagent) {
      issueKey = claimSession.capability(sessionID)?.issue;
      if (issueKey) lineage?.registerIssue(sessionID, issueKey);
    } else {
      issueKey = await lineage?.issueOf(sessionID);
    }
    const current = context.models?.current();
    let tools: readonly string[] | undefined;
    try {
      tools = pi.getActiveTools();
    } catch {}
    return {
      subagent,
      issueKey,
      model: current && {
        provider: current.provider,
        id: current.id,
        ...(current.api ? { api: current.api } : {}),
        ...(typeof current.maxTokens === "number" ? { maxTokens: current.maxTokens } : {}),
      },
      ...(tools ? { tools } : {}),
    };
  };
  const journalVendorBase = (context: SessionContext, exposure: TrialExposure) => {
    const record = {
      v: 1,
      live: { ...exposure, surface: "system_prompt", transform: "vendor-base" },
    };
    const latest = latestVendorBaseRecord(context.sessionManager.getBranch?.() ?? []);
    if (latest !== undefined && Bun.deepEquals(latest, record)) return;
    pi.appendEntry("experiments", record);
  };
  pi.on("before_agent_start", async (event, context) => {
    if (!vendorBaseTrial.enabled || !event.systemPrompt) return undefined;
    const sessionID = context.sessionManager.getSessionId();
    const { blocks, exposure } = await vendorBaseTrial.blocks({
      ...(await vendorBaseInput(context)),
      blocks: event.systemPrompt,
    });
    if (context.sessionManager.getSessionId() !== sessionID) return undefined;
    journalVendorBase(context, exposure);
    return blocks ? { systemPrompt: blocks, replaceSystemPromptPrefix: true } : undefined;
  });

  const memoryArm = hasMemoryArm(process.env.OTEL_RESOURCE_ATTRIBUTES);
  if (memoryArm) {
    const reflect = firstReflection();
    pi.on("before_agent_start", async (event, context) => {
      if (event.reason !== "prompt" || subagentEvent(context) || !reminderSession(context)) {
        return undefined;
      }
      return reflect(event.prompt, context);
    });
  }

  let resentNoticeId: string | undefined;
  pi.on("before_agent_start", async (_event, context) => {
    if (recreatedNotice === undefined) return undefined;
    const branch = context.sessionManager.getBranch?.() ?? [];
    if (branchHoldsWorkspaceRecreatedNotice(branch, recreatedNotice.id)) return undefined;
    resentNoticeId = recreatedNotice.id;
    return { message: workspaceRecreatedMessage(recreatedNotice) };
  });
  pi.on("agent_start", async (_event, context) => {
    recreatedNotice = undefined;
    clearStartupTurn(context.sessionManager.getSessionId());
    turnOutcomes.runStarted(context.sessionManager.getSessionId());
    controllerSession.handleAgentStart(context);
    if (!subagentEvent(context)) {
      if (reminderSession(context)) phaseReminder.turnStarted();
      claimSession.firstTurnStarted();
      sessionRuns.set(context.sessionManager.getSessionId(), {});
    }
    if (await modelFallbackSession(context)) modelFallback.runStarted();
  });
  pi.on("session_shutdown", async (_event, context) => {
    trialHost?.lineage.forget(trialHost.sessionID);
    trialHost = undefined;
    claimSession.stop();
    controllerSession.stop();
    clearStartupTurn(context.sessionManager.getSessionId());
    stallWatch?.sessionChanged();
  });
  const goalContext = createGoalContextHook();

  pi.on("context", async (event, context) => {
    const noticeId = resentNoticeId;
    const deduplicated =
      noticeId === undefined
        ? undefined
        : withoutRepeatedWorkspaceRecreatedNotice(event.messages, noticeId);
    const history = deduplicated ?? event.messages;
    const reflection = reflectionContext(event.messages, memoryArm);
    const goal = await rereadArchitectGoal(history, context);
    if (reflection === undefined) {
      const messages = goal ?? deduplicated;
      return messages === undefined ? undefined : { messages };
    }

    const messages =
      noticeId === undefined
        ? reflection.messages
        : (withoutRepeatedWorkspaceRecreatedNotice(reflection.messages, noticeId) ??
          reflection.messages);
    return {
      messages: goal === undefined ? messages : [...messages, ...goal.slice(history.length)],
    };
  });

  const hostCompacting = async (sessionID: string): Promise<boolean> => {
    try {
      return liveSessionCompacting(sessionID);
    } catch {
      return false;
    }
  };

  const rereadArchitectGoal = async (
    messages: readonly unknown[],
    context: SessionContext
  ): Promise<unknown[] | undefined> => {
    if (subagentEvent(context)) return undefined;
    const sessionID = context.sessionManager.getSessionId();
    const claim = claimSession.capability(sessionID);
    if (claim?.role !== "architect" || claim.issue !== claim.tree) return undefined;
    const branch = context.sessionManager.getBranch?.() ?? [];
    const result = await goalContext.read({
      sessionID,
      messages,
      branch,
      compacting: await hostCompacting(sessionID),
      read: () =>
        withBound(async (signal) => {
          const { claimToken, secret, tree: root } = claim;
          const state = await roleDaemon(signal).goalState({ claimToken, secret });
          if (state.issues[root]?.goal === undefined) return { kind: "closed" };
          const dispatch = await sessionDispatchClient({
            deadlineMs: GOAL_CONTEXT_DEADLINE_MS,
            retryNoRoute: false,
            signal,
          });
          if (dispatch === undefined) throw new Error("this session has no Dispatch configuration");
          return await readGoalContext({ root, state, dispatch, now: Date.now });
        }, GOAL_CONTEXT_DEADLINE_MS),
    });
    return context.sessionManager.getSessionId() === sessionID ? result : undefined;
  };
  pi.on("assistant_message", async (event, context) => {
    if (!subagentEvent(context)) {
      goalContext.replyCompleted(context.sessionManager.getSessionId(), event.message.stopReason);
    }
    if (!(await modelFallbackSession(context))) return;
    modelFallback.replyFinalized(event.message, context);
  });

  pi.on("agent_end", async (event, context) => {
    if (!(await modelFallbackSession(context))) return;
    modelFallback.turnSettled(event, context);
  });

  const afterSessionChange = async (context: SessionContext): Promise<void> => {
    if (await checkSubagentSession(context)) return;
    if (trialRootID !== undefined && trialRootID !== context.sessionManager.getSessionId()) {
      trialRootID = undefined;
    }
    attachTrialHost(context);
    paneContext = context;
    phaseReminder.sessionChanged();
    stallWatch?.sessionChanged();
    if (classifySession(process.env).kind === "controller") await titleSession(context);
    await controllerSession.reclaimAfterSessionChange(context);
  };
  pi.on("session_switch", (_event, context) => afterSessionChange(context));
  pi.on("session_branch", (_event, context) => afterSessionChange(context));
  pi.on("session_tree", (_event, context) => afterSessionChange(context));

  pi.on("message_start", async (event, context) => {
    if (!reminderSession(context)) return;
    const injected =
      matchInjectedUserTurn(context.sessionManager.getSessionId(), event.message) !== undefined;
    const message = event.message;
    if (injected) await phaseReminder.news();
    else if (
      isInbound(message) &&
      typeof message === "object" &&
      message !== null &&
      "role" in message &&
      message.role === "custom"
    ) {
      const details = "details" in message ? message.details : undefined;
      const key =
        typeof details === "object" &&
        details !== null &&
        "dedupe_key" in details &&
        typeof details.dedupe_key === "string"
          ? details.dedupe_key
          : undefined;
      await phaseReminder.news(key);
    } else if (isInbound(message)) phaseReminder.apply({ kind: "inbound" });
    else {
      const own = reminderCardText(message);
      if (own !== undefined) await phaseReminder.inputStarted(own);
    }
  });

  pi.on("message_end", async (event, context) => {
    if (!subagentEvent(context)) stallWatch?.assistantMessage(event.message);
    if (!reminderSession(context)) return;
    if (assistantRanTool(event.message)) phaseReminder.apply({ kind: "tool-call" });
  });

  const reportingStopPasses = new Map<string, object>();
  const sessionRuns = new Map<string, object>();
  const endedRuns = new WeakSet<object>();
  const runOf = (sessionID: string): object => {
    const known = sessionRuns.get(sessionID);
    if (known !== undefined) return known;
    const run = {};
    sessionRuns.set(sessionID, run);
    return run;
  };

  const endClosedTurn = async (reply: unknown, context: SessionContext): Promise<void> => {
    const reminderDue = await endTurn(context, () => phaseReminder.settleClosed(turnEndOf(reply)));
    if (reminderDue !== true) return;
    logger.warn(
      "legion: no session_stop pass continued this turn (none ran, it was aborted, or the runner stopped waiting for it), so the phase reminder it earned comes from a timer instead",
      { issue: claimSession.capability(context.sessionManager.getSessionId())?.issue }
    );
  };

  pi.on("input", async (event, context) => {
    turnOutcomes.inputArrived(context.sessionManager.getSessionId(), event);
    return undefined;
  });
  pi.on("before_provider_request", async (_event, context) => {
    const sessionID = context.sessionManager.getSessionId();
    turnOutcomes.requestSent(sessionID);
    if (pendingChildTrial?.sessionID === sessionID) {
      const entries = context.sessionManager.getBranch?.() ?? [];
      for (const record of pendingChildTrial.records) {
        if (!hasTrialJournalEntry(entries, record)) pi.appendEntry("experiments", record);
      }
    }
    return undefined;
  });
  pi.on("before_provider_request", async (event, context) => {
    if (!vendorBaseTrial.enabled || event.payload === undefined) return undefined;
    const sessionID = context.sessionManager.getSessionId();
    const { payload, failure } = await vendorBaseTrial.payload({
      ...(await vendorBaseInput(context)),
      payload: event.payload,
    });
    if (context.sessionManager.getSessionId() !== sessionID) return undefined;
    if (failure) journalVendorBase(context, failure);
    return payload;
  });
  pi.on("agent_end", async (event, context) => {
    const pendingMessages = pendingAtEnd.has(event);
    const sessionID = context.sessionManager.getSessionId();
    const subagent = subagentEvent(context);
    const run = subagent ? undefined : sessionRuns.get(sessionID);
    const passReported = run !== undefined && reportingStopPasses.get(sessionID) === run;
    if (!subagent && event.willContinue !== true) reportingStopPasses.delete(sessionID);
    if (run !== undefined && event.willContinue !== true) endedRuns.add(run);
    const closedWithNoPass =
      !subagent && !passReported && event.willContinue !== true && !pendingMessages;
    logger.debug("legion: a turn ended", {
      willContinue: event.willContinue === true,
      awaitingAsyncWork: event.awaitingAsyncWork === true,
      pendingMessages,
      closedWithNoPass,
    });
    const outcome = turnOutcomes.report(sessionID, event);
    await Promise.all([
      outcome,
      closedWithNoPass ? endClosedTurn(turnOutcomes.runReply(), context) : undefined,
    ]);
  });

  pi.on("session_stop", async (event, context) => {
    logger.debug("legion: session_stop ran", { aborted: event.signal.aborted });
    const sessionID = context.sessionManager.getSessionId();
    const run = runOf(sessionID);
    turnOutcomes.stopPassed(sessionID, event.last_assistant_message);
    const fallbackSession = await modelFallbackSession(context);
    if (fallbackSession) modelFallback.stopPassed(event.last_assistant_message);
    if (event.signal.aborted) return undefined;
    if (event.signal.aborted || endedRuns.has(run) || sessionRuns.get(sessionID) !== run) {
      return undefined;
    }
    reportingStopPasses.set(sessionID, run);
    return settleTurn(event.last_assistant_message, context);
  });

  pi.on("agent_end", async (event, context) => {
    if (event.willContinue || subagentEvent(context) || !reminderSession(context)) return;
    if (phaseReminder.continuationDropped()) await reportActivity(context, { turnEnd: true });
  });

  const onUpdateAnswered = (context: SessionContext): void => {
    markUpdateAnswered(context.sessionManager.getSessionId());
    if (reminderSession(context)) phaseReminder.apply({ kind: "update-answered" });
  };

  const activateLegionTool = async (): Promise<void> => {
    const activeTools = pi.getActiveTools();
    if (activeTools.includes("legion")) return;
    await pi.setActiveTools([...activeTools, "legion"]);
  };

  let legionToolRegistered = false;
  const registerLegionTool = (): void => {
    if (legionToolRegistered) return;
    legionToolRegistered = true;
    pi.registerTool(
      createLegionTool({
        pi,
        daemon: roleDaemon,
        session: (context) => {
          const sessionID = context.sessionManager.getSessionId();
          const active = claimSession.capability(sessionID);
          if (active !== undefined) {
            return { kind: active.role === "architect" ? "architect" : "phase-worker", ...active };
          }
          if (controllerSession.isClaimedSession(sessionID)) {
            return { kind: "controller", sessionID, reader: controllerSession.reader(sessionID) };
          }
          throw new Error("legion is available only to this session's registered claim");
        },
        controllerGrant: (sessionId) => controllerSession.mintGrant(sessionId),
        onUpdateAnswered,
        onWaitDeclared: (_context, id) => phaseReminder.waitDeclared(id),
        env: process.env,
        handoffReport: paneHandoffReport(process.env),
        branchHead: (step) => findPushedBranchHead({ env: process.env, step }),
        dispatch: sessionDispatchClient,
      })
    );
  };

  pi.registerCommand("legion-claim-controller", {
    description: "Claim the Legion controller role and register daemon authority for this session",
    handler: async (_args, context) => {
      const refusal = envoyPluginRefusal();
      if (refusal !== undefined) throw new Error(refusal);
      await controllerSession.claim(context);
      registerLegionTool();
      await activateLegionTool();
    },
  });

  pi.registerCommand("legion-controller-start", {
    description:
      "Claim the Legion controller and send its start message as the session's first turn; `legion controller start` passes this command on Oh My Pi's command line",
    handler: async (_args, context) => {
      await controllerSession.startCommand(context);
    },
  });
}

function reminderCardText(message: unknown): string | undefined {
  if (typeof message !== "object" || message === null) return undefined;
  if (!("role" in message) || message.role !== "custom") return undefined;
  if (!("customType" in message) || message.customType !== "legion-phase-reminder")
    return undefined;
  if (!("content" in message)) return undefined;
  const content = message.content;
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return undefined;
  return content
    .map((block: unknown) =>
      typeof block === "object" &&
      block !== null &&
      "text" in block &&
      typeof block.text === "string"
        ? block.text
        : ""
    )
    .join("");
}
