import { captureCommand } from "../../lib/commands.ts";
import { asObject } from "../../lib/json.ts";
import { object, text } from "../dispatch/shape.ts";
import type { FollowAttribution } from "./types.ts";

export async function checkDispatchSession(session: string) {
  const result = await captureCommand(["dispatch", "api", "--path", "/api/v1/whoami"], {
    timeoutMs: 30_000,
  });
  if (result.code !== 0) throw new Error("Could not verify the Dispatch follow-through session");
  const actor = asObject(JSON.parse(result.stdout));
  if (
    actor?.kind !== "agent" ||
    actor.session !== session ||
    !Array.isArray(actor.scopes) ||
    actor.scopes.some((scope) => scope === "approve" || scope === "person" || scope === "read") ||
    actor.sign_in_required === true
  ) {
    throw new Error("Follow-through writes require the proxy's own Dispatch session credential");
  }
  return actor;
}

export async function requireDispatchSession(session: string): Promise<FollowAttribution> {
  const actor = await checkDispatchSession(session);
  const token = text(actor.token_id);
  if (!token) throw new Error("Dispatch did not identify the follow-through session token");
  return { judge_session: session, token_id: token };
}

export function sourceAttribution(value: unknown): FollowAttribution | undefined {
  const actor = object(value);
  const act = object(actor?.act);
  const session = text(act?.session);
  const token = text(act?.token_id);
  if (
    actor?.kind === "session" &&
    actor.proven === true &&
    actor.id === session &&
    act?.session_proven === true &&
    session &&
    token
  ) {
    return { judge_session: session, token_id: token };
  }
}

export function sameAttribution(
  a: FollowAttribution | undefined,
  b: FollowAttribution | undefined
): boolean {
  return !!a && !!b && a.judge_session === b.judge_session && a.token_id === b.token_id;
}
