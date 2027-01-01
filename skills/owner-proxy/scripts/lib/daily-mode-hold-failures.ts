import { DispatchPublicationUnconfirmed } from "./daily-publication.ts";
import { DispatchCreateRefused } from "./dispatch-create-outcome.ts";
import type { ProxyEntry } from "./entry.ts";

export type UnattributedAsk = {
  state: "committed_unattributed" | "unknown";
  requestKey: string;
};

type HoldOperation = "mode_hold_ask" | "mode_hold_notice";

export interface ModeHoldFailure {
  key: string;
  type: string;
  message: string;
  item?: string;
  operation?: string;
  state?: UnattributedAsk["state"];
}

interface HoldFailureContext {
  holdId: string;
  publicationKey: string;
  requestKey: string;
  holdMessage: string;
  askDestination: string;
  item?: string;
}

const FAILURE_TYPES = {
  dispatch_refused: "write_refused",
  committed_unattributed: "dispatch_committed_unattributed",
  unknown: "dispatch_publication_unknown",
} as const;

export function modeHoldFailures(
  append: (type: string, fields: Record<string, unknown>) => Promise<ProxyEntry>,
  history: readonly ProxyEntry[],
  reportFailure?: (failure: ModeHoldFailure) => Promise<void>
) {
  const knownKeys = new Set(history.map((row) => row.failure_key));
  const queuedKeys = new Set(
    history.filter((row) => row.state === "failure_queued").map((row) => row.failure_key)
  );

  async function stage(failure: ModeHoldFailure) {
    if (!reportFailure) return false;
    try {
      await reportFailure(failure);
      return true;
    } catch {
      return false;
    }
  }

  async function queue(row: ProxyEntry) {
    if (
      !reportFailure ||
      row.failure_pending !== true ||
      typeof row.failure_key !== "string" ||
      queuedKeys.has(row.failure_key) ||
      typeof row.failure_type !== "string" ||
      typeof row.message !== "string"
    )
      return;
    const staged = await stage({
      key: row.failure_key,
      type: row.failure_type,
      message: row.message,
      item: typeof row.failure_item === "string" ? row.failure_item : undefined,
      operation: typeof row.failure_operation === "string" ? row.failure_operation : row.type,
      state:
        row.state === "unknown" || row.state === "committed_unattributed" ? row.state : undefined,
    });
    if (!staged) return;
    queuedKeys.add(row.failure_key);
    try {
      await append(row.type, {
        hold_id: row.hold_id,
        state: "failure_queued",
        failure_key: row.failure_key,
      });
    } catch {
      return;
    }
  }

  async function record(
    { holdId, publicationKey, requestKey, holdMessage, askDestination, item }: HoldFailureContext,
    operation: HoldOperation,
    state: keyof typeof FAILURE_TYPES | "failure_pending",
    type: string,
    detail: string,
    refusalCode?: string,
    failureOperation: string = operation
  ) {
    const key = `owner-proxy:${type}:${failureOperation}:${requestKey}`;
    if (knownKeys.has(key)) return;
    const message = `${holdMessage} ${detail}`;
    const row = await append(operation, {
      hold_id: holdId,
      state,
      ask_destination: askDestination,
      publication_key: publicationKey,
      request_key: requestKey,
      refusal_code: refusalCode,
      failure_key: key,
      failure_type: type,
      failure_item: item,
      failure_operation: failureOperation,
      message,
      failure_pending: true,
    }).catch(async (error: unknown) => {
      const staged = await stage({
        key,
        type,
        message,
        item,
        operation: failureOperation,
        state: state === "unknown" || state === "committed_unattributed" ? state : undefined,
      });
      if (!staged) throw error;
    });
    knownKeys.add(key);
    if (row) await queue(row);
  }

  async function recordOutcome(
    context: HoldFailureContext,
    operation: HoldOperation,
    outcome: UnattributedAsk | DispatchCreateRefused
  ) {
    const publication = operation === "mode_hold_ask" ? "ask" : "notice";
    if (outcome instanceof DispatchCreateRefused) {
      await record(
        context,
        operation,
        "dispatch_refused",
        FAILURE_TYPES.dispatch_refused,
        `Dispatch refused the mode hold ${publication} (${outcome.code}).`,
        outcome.code
      );
      return;
    }
    const detail =
      outcome.state === "committed_unattributed"
        ? `Dispatch committed the mode hold ${publication} but its receipt could not be attributed.`
        : `Delivery of the mode hold ${publication} is unknown.`;
    await record(
      { ...context, requestKey: outcome.requestKey },
      operation,
      outcome.state,
      FAILURE_TYPES[outcome.state],
      detail
    );
  }

  return {
    async retryPending() {
      for (const row of history) await queue(row);
    },
    recordOutcome,
    async recordError(
      context: HoldFailureContext,
      operation: HoldOperation,
      error: unknown,
      readOnly = false
    ) {
      if (
        !readOnly &&
        (error instanceof DispatchCreateRefused || error instanceof DispatchPublicationUnconfirmed)
      ) {
        await recordOutcome(context, operation, error);
        return;
      }
      const publication = operation === "mode_hold_ask" ? "ask" : "notice";
      await record(
        context,
        operation,
        "failure_pending",
        readOnly ? "source_unreadable" : "write_failed",
        `Could not ${readOnly ? "read back" : "deliver"} the mode hold ${publication}: ${String(error)}`
      );
    },
    async recordAnswerReadError(context: HoldFailureContext, error: unknown) {
      await record(
        context,
        "mode_hold_ask",
        "failure_pending",
        "source_unreadable",
        `Could not read the answer to the mode hold ask: ${String(error)}`,
        undefined,
        "mode_hold_answer"
      );
    },
  };
}
