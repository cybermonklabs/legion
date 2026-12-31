import { captureCommand } from "../../lib/commands.ts";
import { object, text } from "../dispatch/shape.ts";
import type { FollowAttribution } from "./types.ts";

export async function requireDispatchSession(session: string): Promise<FollowAttribution> {
  const result = await captureCommand(["dispatch", "api", "--path", "/api/v1/whoami"], {
    timeoutMs: 30_000,
  });
  if (result.code !== 0) throw new Error("Could not verify the Dispatch follow-through session");
  const actor = object(JSON.parse(result.stdout));
  if (
    actor?.kind !== "agent" ||
    actor.session !== session ||
    (actor.token_id !== undefined && actor.token_id !== "") ||
    !Array.isArray(actor.scopes) ||
    actor.scopes.some((scope) => scope === "approve" || scope === "person" || scope === "read") ||
    actor.sign_in_required === true
  ) {
    throw new Error("Follow-through writes require the proxy's own Dispatch session credential");
  }
  return { judge_session: session, token_id: "" };
}

export function sourceAttribution(value: unknown): FollowAttribution | undefined {
  const actor = object(value);
  const act = object(actor?.act);
  const session = text(actor?.id);
  if (actor?.kind !== "session" || actor.proven !== true || !session) return;
  if (
    actor.act !== undefined &&
    (act?.session !== session ||
      act.session_proven !== true ||
      (act.token_id !== undefined && act.token_id !== ""))
  )
    return;
  return { judge_session: session, token_id: "" };
}

export function sameAttribution(
  a: FollowAttribution | undefined,
  b: FollowAttribution | undefined
): boolean {
  return (
    !!a && !!b && a.judge_session === b.judge_session && a.token_id === "" && b.token_id === ""
  );
}
