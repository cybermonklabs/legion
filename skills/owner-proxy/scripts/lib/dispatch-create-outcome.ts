import type { CommandResult } from "./commands.ts";
import { asObject, stringField } from "./json.ts";

export class DispatchCreateRefused extends Error {
  override name = "DispatchCreateRefused";

  constructor(readonly code: string) {
    super(`Dispatch refused the create (${code})`);
  }
}

export class DispatchPublicationUnconfirmed extends Error {
  override name = "DispatchPublicationUnconfirmed";

  constructor(
    readonly state: "committed_unattributed" | "unknown",
    readonly requestKey: string
  ) {
    super("Dispatch could not confirm a publication receipt");
  }
}

export type DispatchCreateOutcome =
  | { status: "created" | "replayed"; receipt: unknown }
  | { status: "committed_no_receipt" | "in_flight" }
  | { status: "refused"; code: string }
  | { status: "uncertain"; detail: string };

export function decodeDispatchCreateOutcome(result: CommandResult): DispatchCreateOutcome {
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
