import { classifyDispatchKeyedPost, type DispatchKeyedPostAnswer } from "./dispatch-keyed-post.ts";
import { asObject, field, stringField } from "./json.ts";

export interface LegacyDispatchCreateResult {
  code: number | null;
  stdout: string;
  stderr: string;
  timedOut: boolean;
  dispatchRefusal?: { reason: string };
}

export class DispatchCreateRefused extends Error {
  override name = "DispatchCreateRefused";

  constructor(readonly code: string) {
    super(`Dispatch refused the create (${code})`);
  }
}

export function matchesDispatchCreateActor(author: unknown, session: string): boolean {
  const act = field(author, "act");
  const token = field(act, "token_id");
  if (field(author, "kind") === "user") {
    const tokenName = field(act, "token_name");
    const scopes = field(act, "scopes");
    return (
      Boolean(session && stringField(author, "id")) &&
      field(act, "session") === session &&
      field(act, "session_proven") === true &&
      (token === undefined || token === "") &&
      (tokenName === undefined || tokenName === "") &&
      (scopes === undefined || (Array.isArray(scopes) && scopes.length === 0))
    );
  }
  return (
    field(author, "kind") === "session" &&
    field(author, "id") === session &&
    field(author, "proven") === true &&
    (act == null || (asObject(act) !== null && (token === undefined || token === "")))
  );
}

export type DispatchCreateOutcome =
  | { status: "created" | "replayed"; receipt: unknown }
  | { status: "committed_no_receipt" | "in_flight" }
  | { status: "refused"; code: string }
  | { status: "route_ended"; httpStatus: 410; code: "API_V1_ENDED" | "API_ROUTE_ENDED" }
  | { status: "key_held"; code: "KEY_REUSED" }
  | { status: "uncertain"; detail: string };

export function decodeDispatchCreateOutcome(
  result: LegacyDispatchCreateResult | DispatchKeyedPostAnswer
): DispatchCreateOutcome {
  if ("status" in result) {
    const outcome = classifyDispatchKeyedPost(result);
    switch (outcome.kind) {
      case "receipt":
        return { status: "created", receipt: outcome.receipt };
      case "route_ended":
        return { status: outcome.kind, httpStatus: outcome.status, code: outcome.code };
      case "key_held":
        return { status: outcome.kind, code: outcome.code };
      case "refused":
        return { status: outcome.kind, code: outcome.code };
      case "in_flight":
        return { status: outcome.kind };
      case "committed_no_receipt":
        return { status: "committed_no_receipt" };
      case "unknown":
        return {
          status: "uncertain",
          detail: `Dispatch HTTP ${result.status} did not confirm the create`,
        };
    }
  }
  let payload: Record<string, unknown> | null = null;
  try {
    payload = asObject(JSON.parse(result.stdout));
  } catch (error) {
    if (!(error instanceof SyntaxError)) throw error;
  }
  const status = stringField(payload, "status");
  if (!result.timedOut && result.code === 0) {
    if ((status === "created" || status === "replayed") && payload?.receipt != null) {
      return { status, receipt: payload.receipt };
    }
    if (status === "committed_no_receipt" || status === "in_flight") return { status };
  }
  const code = stringField(payload, "code");
  if (!result.timedOut && result.code === 1 && status === "refused" && code) {
    return { status, code };
  }
  return {
    status: "uncertain",
    detail:
      result.stderr.trim() ||
      (result.timedOut
        ? "Dispatch timed out"
        : `Dispatch exited ${result.code} without a typed create outcome`),
  };
}
