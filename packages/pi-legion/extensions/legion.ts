import { randomUUID } from "node:crypto";
import path from "node:path";
import { daemonContract } from "@legion/contracts/daemon-contract";
import { sessionDirectory as dispatchSessionDirectory } from "@legion/envoy-client/dispatch-session-directory";
import { writeSessionTitle } from "@legion/envoy-client/dispatch-session-state";
import { messageFor } from "@legion/envoy-client/errors";
import { createLegionDaemonClient, type LegionDaemonClient } from "@legion/pi-shared/daemon-client";
import { withoutHostIntent } from "@legion/pi-shared/host-intent";
import {
  ENVOY_PLUGIN_INTERFACE_VERSION,
  LEGACY_LEGION_LOADED_KEY,
  LEGION_PLUGIN_LOADED_KEY,
  readEnvoyPluginInterface,
} from "@legion/pi-shared/interface";
import type { CommandContext, PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import { legionRoleClaimBridge } from "@legion/pi-shared/role-claim-bridge";
import { everyRowSkills } from "@legion/pi-shared/role-skills";
import { integerSetting } from "@legion/pi-shared/stall-limits";
import { clearStartupTurn } from "@legion/pi-shared/startup-turn";
import { subagentSessionCheck } from "@legion/pi-shared/subagent-session";
import { logger } from "@oh-my-pi/pi-utils";
import pkg from "../package.json";
import { classifySession, requiredEnvironment } from "../src/classify";
import { controllerProcess } from "../src/controller-process";
import { createControllerSession } from "../src/controller-session";
import { ompHostStop } from "../src/host-stop";
import { createModelFallback } from "../src/model-fallback";
import { RepositorySkills } from "../src/repository-skills";
import { SkillCollections, sessionSkills } from "../src/role-skills";
import { applySessionTitle, legionSessionTitle } from "../src/session-title";
import { createLegionTool } from "../src/tools";

const PLUGIN_CONTRACT = daemonContract(pkg, import.meta.dir);

const skillCollections = new SkillCollections(path.resolve(import.meta.dir, ".."));
process.once("exit", () => skillCollections.dispose());

const repositorySkills = new RepositorySkills();
process.once("exit", () => repositorySkills.dispose());

const nativeExit = (code: number): never => process.exit(code) as never;
let exitProcess = nativeExit;
export function setLegionBootstrapExitForTests(hook?: (code: number) => never): void {
  exitProcess = hook ?? nativeExit;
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

  const modelFallbackSession = async (context: SessionContext): Promise<boolean> =>
    !(await checkSubagentSession(context)) &&
    controllerSession.isClaimedSession(context.sessionManager.getSessionId());

  const modelFallback = createModelFallback({ log: logger });

  let daemonClient: LegionDaemonClient | undefined;
  const roleDaemon = (): LegionDaemonClient => {
    daemonClient ??= createLegionDaemonClient(
      requiredEnvironment(process.env, "LEGION_DAEMON_URL"),
      { pluginContract: PLUGIN_CONTRACT }
    );
    return daemonClient;
  };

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

  let controllerDeadlineMs: number | undefined;
  pi.on("tool_call", async (_event, context) => {
    if (
      context.agent?.kind === "sub" ||
      !controllerSession.isClaimedSession(context.sessionManager.getSessionId())
    ) {
      return;
    }
    controllerDeadlineMs ??= integerSetting(
      process.env,
      logger,
      "LEGION_STALL_CALL_BOUND_MS",
      3_600_000,
      0
    );
    if (controllerDeadlineMs > 0) return { deadlineMs: controllerDeadlineMs };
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

  pi.on("session_start", async (_event, context) => {
    if (await checkSubagentSession(context)) return;
    await titleSession(context);
    if (classifySession(process.env).kind === "not-legion") return;
    const refusal = envoyPluginRefusal();
    if (refusal !== undefined) {
      logger.error(refusal);
      exitProcess(1);
    }
    registerLegionTool();
    await activateLegionTool();
    await controllerSession.handleSessionStart(context);
  });

  pi.on("agent_start", async (_event, context) => {
    clearStartupTurn(context.sessionManager.getSessionId());
    controllerSession.handleAgentStart(context);
    if (await modelFallbackSession(context)) modelFallback.runStarted();
  });
  pi.on("session_shutdown", async (_event, context) => {
    controllerSession.stop();
    clearStartupTurn(context.sessionManager.getSessionId());
  });
  pi.on("assistant_message", async (event, context) => {
    if (!(await modelFallbackSession(context))) return;
    modelFallback.replyFinalized(event.message, context);
  });

  pi.on("agent_end", async (event, context) => {
    if (!(await modelFallbackSession(context))) return;
    modelFallback.turnSettled(event, context);
  });

  const afterSessionChange = async (context: SessionContext): Promise<void> => {
    if (await checkSubagentSession(context)) return;
    await titleSession(context);
    await controllerSession.reclaimAfterSessionChange(context);
  };
  pi.on("session_switch", (_event, context) => afterSessionChange(context));
  pi.on("session_branch", (_event, context) => afterSessionChange(context));
  pi.on("session_tree", (_event, context) => afterSessionChange(context));

  pi.on("session_stop", async (event, context) => {
    if (await modelFallbackSession(context)) modelFallback.stopPassed(event.last_assistant_message);
    return undefined;
  });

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
      withoutHostIntent(
        createLegionTool({
          pi,
          daemon: roleDaemon,
          session: (context) => {
            const sessionID = context.sessionManager.getSessionId();
            if (!controllerSession.isClaimedSession(sessionID)) {
              throw new Error("legion is available only to this session's registered claim");
            }
            return { sessionID, reader: controllerSession.reader(sessionID) };
          },
          controllerGrant: (sessionId) => controllerSession.mintGrant(sessionId),
        })
      )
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
