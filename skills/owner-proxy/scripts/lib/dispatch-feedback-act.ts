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

interface SourceIdentity {
  sessionIds?: readonly string[];
  tokenIds?: readonly string[];
}

export interface DispatchFeedbackSources {
  proxy?: SourceIdentity;
  cover?: SourceIdentity;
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

function matchedSource(
  identity: string | undefined,
  field: keyof SourceIdentity,
  sources: DispatchFeedbackSources
): DispatchFeedbackActor | undefined {
  if (!identity) return undefined;
  const proxy = sources.proxy?.[field]?.includes(identity) === true;
  const cover = sources.cover?.[field]?.includes(identity) === true;
  if (proxy && cover) return "other";
  if (proxy) return "proxy";
  if (cover) return "cover";
  return undefined;
}

export function delegatedActor(
  act: DispatchFeedbackAct | null,
  sources: DispatchFeedbackSources
): DispatchFeedbackActor {
  if (act === null) return "other";
  const session = act.session_proven === true ? act.session : undefined;
  return (
    matchedSource(session, "sessionIds", sources) ??
    matchedSource(act.token_id, "tokenIds", sources) ??
    "other"
  );
}

export function actorStamp(
  at: string,
  value: unknown,
  sources: DispatchFeedbackSources
): DispatchFeedbackStamp {
  const actor = object(value, "actor");
  const act = readAct(actor.act);
  const who =
    act === null && actor.kind === "user" && actor.proven === true
      ? "owner"
      : delegatedActor(act, sources);
  return { at, actor: who, act };
}
