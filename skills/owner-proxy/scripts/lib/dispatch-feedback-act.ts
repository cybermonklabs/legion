import { list, object, text } from "./dispatch-feedback-read.ts";

export type DispatchFeedbackActor = "proxy" | "cover" | "owner" | "other";

export interface DispatchFeedbackAct {
  session?: string;
  session_proven?: boolean;
  token_id?: string;
  token_name?: string;
  scopes?: readonly string[] | null;
  agent?: string;
  run?: string;
}

type ProxySender = { session: string; tokenId: string } & (
  | { sourceId: string; eventId?: never }
  | { eventId: number; sourceId?: never }
);

interface SourceReceipt {
  readonly sourceId?: string;
  readonly eventId?: number;
}

export interface DispatchFeedbackSources {
  owner: string;
  proxySenders?: readonly ProxySender[];
  coverSession?: string;
}

export interface DispatchFeedbackStamp {
  at: string;
  actor: DispatchFeedbackActor;
  act: DispatchFeedbackAct | null;
}

export function readAct(value: unknown): DispatchFeedbackAct | null {
  if (value == null) return null;
  const act = object(value, "act");
  for (const key of ["session", "token_id", "token_name", "agent", "run"]) {
    if (act[key] !== undefined) text(act[key], `act.${key}`);
  }
  if (act.scopes != null) {
    for (const scope of list(act.scopes, "act.scopes")) text(scope, "act.scope");
  }
  if (act.session_proven !== undefined && typeof act.session_proven !== "boolean") {
    throw new Error("Invalid Dispatch act.session_proven: expected a boolean");
  }
  return act as DispatchFeedbackAct;
}

export function feedbackActor(
  user: unknown,
  act: DispatchFeedbackAct | null,
  sources: DispatchFeedbackSources,
  receipt: SourceReceipt
): DispatchFeedbackActor {
  if (typeof user !== "string" || user.toLowerCase() !== sources.owner.toLowerCase()) {
    return "other";
  }
  if (act === null) return "owner";
  if (act.session === undefined || act.session === "") return "other";
  if (act.session === sources.coverSession) {
    return !act.token_id && !act.token_name ? "cover" : "other";
  }
  if (
    act.token_id &&
    sources.proxySenders?.some(
      (sender) =>
        sender.session === act.session &&
        sender.tokenId === act.token_id &&
        ((sender.sourceId !== undefined && sender.sourceId === receipt.sourceId) ||
          (sender.eventId !== undefined && sender.eventId === receipt.eventId))
    )
  ) {
    return "proxy";
  }
  return "other";
}

export function actorStamp(
  at: string,
  value: unknown,
  sources: DispatchFeedbackSources,
  receipt: SourceReceipt = {}
): DispatchFeedbackStamp {
  const actor = object(value, "actor");
  const act = readAct(actor.act);
  const who =
    actor.kind === "user" && actor.proven === true
      ? feedbackActor(actor.id, act, sources, receipt)
      : "other";
  return { at, actor: who, act };
}
