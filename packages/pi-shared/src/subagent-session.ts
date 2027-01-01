import fs from "node:fs";
import path from "node:path";
import { LAUNCHER_SOCKET_VARIABLE } from "@legion/contracts/launcher";
import { messageFor } from "@legion/envoy-client/errors";
import type { AgentRef } from "@oh-my-pi/pi-coding-agent/registry/agent-registry";
import { logger } from "@oh-my-pi/pi-utils";
import { hostAgentRegistry } from "./host-agent-registry";
import { envoyPluginInterface } from "./interface";
import type { CommandContext, SessionContext } from "./pi-types";

export type SessionIdentityContext = Pick<SessionContext | CommandContext, "sessionManager">;

export async function confirmSessionSave(
  manager: Pick<SessionContext["sessionManager"], "ensureOnDisk" | "flushSyncThenConfirm">,
  save: () => Promise<void> = async () => {
    await manager.ensureOnDisk();
    await manager.flushSyncThenConfirm?.();
  }
): Promise<void> {
  if (manager.flushSyncThenConfirm === undefined) return;
  const limit = Promise.withResolvers<never>();
  const limitMs = 10_000;
  const timer = setTimeout(
    () => limit.reject(new Error(`no save within ${limitMs / 1_000} seconds`)),
    limitMs
  );
  try {
    await Promise.race([save(), limit.promise]);
  } finally {
    clearTimeout(timer);
  }
}

export function recordBootstrappedSession(
  sessionFile: string,
  manager: SessionIdentityContext["sessionManager"]
): void {
  Object.assign(envoyPluginInterface().bootstrappedSession, { file: sessionFile, manager });
}

interface SubagentSessionAnswer {
  readonly subagent: boolean;
  readonly settled: boolean;
}

/**
 * A launcher runs one conversation in the process. Another main session there is a copy that Envoy's program made of it
 * (ACP `session/fork`) to answer a side question, and the host's roster calls that one `main` too. Only its session
 * manager tells them apart: the copy starts with the agent's own file and ID, and the agent's file can move.
 */
function copiesLaunchedSession(context: SessionIdentityContext): boolean {
  const launched = envoyPluginInterface().bootstrappedSession;
  return (
    Boolean(process.env[LAUNCHER_SOCKET_VARIABLE]) &&
    launched.file !== undefined &&
    launched.manager !== context.sessionManager
  );
}

async function isSubagentSession(context: SessionIdentityContext): Promise<SubagentSessionAnswer> {
  if (copiesLaunchedSession(context)) return { subagent: true, settled: true };
  const registered = registeredSubagent(context);
  if (registered !== undefined) return { subagent: registered, settled: true };
  try {
    await context.sessionManager.ensureOnDisk();
  } catch (error) {
    const subagent = transcriptSaysSubagent(context);
    logger.warn(
      "subagent check: publishing the transcript failed; answered from the transcript on disk, and the next call asks again",
      { sessionFile: context.sessionManager.getSessionFile(), subagent, error: messageFor(error) }
    );
    return { subagent, settled: false };
  }
  return { subagent: transcriptSaysSubagent(context), settled: true };
}

function transcriptSaysSubagent(context: SessionIdentityContext): boolean {
  const sessionFile = context.sessionManager.getSessionFile();
  if (sessionFile !== undefined) {
    if (fs.existsSync(`${path.dirname(sessionFile)}.jsonl`)) return true;
    if (fs.existsSync(sessionFile)) return false;
  }
  const bootstrapped = envoyPluginInterface().bootstrappedSession.file;
  return bootstrapped !== undefined && bootstrapped !== sessionFile;
}

function registeredSubagent(context: SessionIdentityContext): boolean | undefined {
  const roster = hostAgentRegistry?.global().list();
  if (roster === undefined) return undefined;
  const sessionID = context.sessionManager.getSessionId();
  const sessionFile = context.sessionManager.getSessionFile();
  const own = roster.filter((ref) =>
    ref.session === null
      ? sessionFile !== undefined && ref.sessionFile === sessionFile
      : ref.session.sessionManager.getSessionId() === sessionID
  );
  if (own.length === 0) return undefined;
  return own.some((ref) => ref.kind !== "main");
}

export type LiveAgentSession = NonNullable<AgentRef["session"]>;

export function liveAgentSession(session: string): LiveAgentSession | undefined {
  return (
    hostAgentRoster()?.find((ref) => ref.session?.sessionManager.getSessionId() === session)
      ?.session ?? undefined
  );
}

export function hostAgentRoster(): readonly AgentRef[] {
  return hostAgentRegistry?.global().list() ?? [];
}

export function liveSessionCompacting(session: string): boolean {
  const live = liveAgentSession(session);
  return (
    live !== undefined &&
    (("isCompacting" in live && live.isCompacting === true) ||
      ("compactionSpeculation" in live && live.compactionSpeculation === "running"))
  );
}

export function subagentSessionCheck(): (context: SessionIdentityContext) => Promise<boolean> {
  let settled: boolean | undefined;
  return async (context) => {
    if (settled !== undefined) return settled;
    const answer = await isSubagentSession(context);
    if (answer.settled) settled = answer.subagent;
    return answer.subagent;
  };
}
