import fs from "node:fs";
import path from "node:path";
import { messageFor } from "@legion/envoy-client/errors";
import type { AgentRef } from "@oh-my-pi/pi-coding-agent/registry/agent-registry";
import { logger } from "@oh-my-pi/pi-utils";
import { envoyPluginInterface } from "./interface";
import type { CommandContext, SessionContext } from "./pi-types";

// Static import would fail plugin loading on hosts without this optional registry module.
const agentRegistry = await import("@oh-my-pi/pi-coding-agent/registry/agent-registry").then(
  (module) => module.AgentRegistry,
  () => undefined
);

export type SessionIdentityContext = Pick<SessionContext | CommandContext, "sessionManager">;

export function recordBootstrappedSession(sessionFile: string): void {
  envoyPluginInterface().bootstrappedSession.file = sessionFile;
}

interface SubagentSessionAnswer {
  readonly subagent: boolean;
  readonly settled: boolean;
}

async function isSubagentSession(context: SessionIdentityContext): Promise<SubagentSessionAnswer> {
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
  const roster = agentRegistry?.global().list();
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
  return agentRegistry?.global().list() ?? [];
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
