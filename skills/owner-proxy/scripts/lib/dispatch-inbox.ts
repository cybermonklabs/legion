import type { DispatchListGet } from "./dispatch-list-transport.ts";

export interface DispatchAskRow extends Record<string, unknown> {
  id: string;
  kind: "approval" | "question";
  approval?: {
    documents: readonly (Record<string, unknown> & {
      artifact_id: string;
      requested_version: number;
    })[];
  } | null;
  last_reply: (Record<string, unknown> & { created_at: string }) | null;
}

export interface DispatchWaitingAsksQuery {
  waitingOn: string;
  project?: readonly string[];
  limit?: number;
  asOf?: string;
}

export interface DispatchWaitingAsksPage<T = DispatchAskRow> {
  items: readonly T[];
  path: string;
  headers: Headers;
}

export interface DispatchWaitingAsks<T = DispatchAskRow> {
  items: readonly T[];
  total: number;
  pages: readonly DispatchWaitingAsksPage<T>[];
}

export function listWaitingAsks<T = DispatchAskRow>(
  _get: DispatchListGet,
  _query: DispatchWaitingAsksQuery,
  _options?: { decode?: (row: DispatchAskRow, headers: Headers) => T }
): Promise<DispatchWaitingAsks<T>> {
  throw new Error("Dispatch waiting asks implementation pending");
}
