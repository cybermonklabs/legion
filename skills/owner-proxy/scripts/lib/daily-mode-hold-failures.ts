import {
  DispatchCreateRefused,
  DispatchPublicationUnconfirmed,
} from "./dispatch-create-outcome.ts";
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
  key: string;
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
  append: (type: string, fields: Record<string, unknown>) => Promise<unknown>,
  reportFailure?: (failure: ModeHoldFailure) => Promise<void>
) {
  const queue = async (failure: ModeHoldFailure) => {
    try {
      await reportFailure?.(failure);
      return true;
    } catch {
      return false;
    }
  };

  return {
    async retryPending(history: readonly ProxyEntry[]) {
      if (!reportFailure) return;
      const queued = new Set(
        history.filter((row) => row.state === "failure_queued").map((row) => row.failure_key)
      );
      for (const row of history) {
        if (
          row.failure_pending !== true ||
          typeof row.failure_key !== "string" ||
          queued.has(row.failure_key) ||
          typeof row.failure_type !== "string" ||
          typeof row.message !== "string"
        )
          continue;
        const done = await queue({
          key: row.failure_key,
          type: row.failure_type,
          message: row.message,
          item: typeof row.failure_item === "string" ? row.failure_item : undefined,
          operation: row.type,
          state:
            row.state === "unknown" || row.state === "committed_unattributed"
              ? row.state
              : undefined,
        });
        if (done) {
          queued.add(row.failure_key);
          await append(row.type, {
            hold_id: row.hold_id,
            state: "failure_queued",
            failure_key: row.failure_key,
          });
        }
      }
    },

    async recordError(context: HoldFailureContext, operation: HoldOperation, error: unknown) {
      if (
        error instanceof DispatchCreateRefused ||
        error instanceof DispatchPublicationUnconfirmed
      ) {
        await this.record(context, operation, error);
      }
    },

    async record(
      { holdId, key, holdMessage, askDestination, item }: HoldFailureContext,
      operation: HoldOperation,
      outcome: UnattributedAsk | DispatchCreateRefused
    ) {
      const refused = "code" in outcome;
      const state = refused ? "dispatch_refused" : outcome.state;
      const type = FAILURE_TYPES[state];
      const publication = operation === "mode_hold_ask" ? "ask" : "notice";
      const detail = refused
        ? `Dispatch refused the mode hold ${publication} (${outcome.code}).`
        : state === "committed_unattributed"
          ? `Dispatch committed the mode hold ${publication} but its receipt could not be attributed.`
          : `Delivery of the mode hold ${publication} is unknown after its request key expired.`;
      const failure: ModeHoldFailure = {
        key: `owner-proxy:${type}:${operation}:${refused ? key : outcome.requestKey}`,
        type,
        message: `${holdMessage} ${detail}`,
        item,
        operation,
        state: state === "dispatch_refused" ? undefined : state,
      };
      const queued = await queue(failure);
      await append(operation, {
        hold_id: holdId,
        state,
        ask_destination: state === "dispatch_refused" ? undefined : askDestination,
        refusal_code: refused ? outcome.code : undefined,
        failure_key: failure.key,
        failure_type: failure.type,
        failure_item: item,
        message: failure.message,
        failure_pending: queued ? undefined : true,
      });
    },
  };
}
