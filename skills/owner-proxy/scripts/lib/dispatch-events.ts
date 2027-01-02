import type { DispatchListGet } from "./dispatch-list-transport.ts";

export interface DispatchEventRow extends Record<string, unknown> {
  id: number;
  type: string;
  seq?: number;
}

export interface DispatchEventQuery {
  issue?: string;
  artifact?: string;
  ids?: readonly number[];
  types?: readonly string[];
  after?: number;
  before?: number;
  afterSeq?: number;
  sort?: "id" | "-id";
  limit?: number;
  asOf?: string;
}

export interface DispatchEventPage<T = DispatchEventRow> {
  items: readonly T[];
  next: string | null;
  path: string;
  headers: Headers;
}

export interface DispatchEventRead<T = DispatchEventRow> {
  decode?: (row: DispatchEventRow, headers: Headers) => T;
}

export interface DispatchEventWalk<T = DispatchEventRow> extends DispatchEventRead<T> {
  through?: number;
}

export function eventListPath(_query: DispatchEventQuery = {}): string {
  throw new Error("Dispatch events path implementation pending");
}

export function readEventPage<T = DispatchEventRow>(
  _get: DispatchListGet,
  _query: DispatchEventQuery,
  _options?: DispatchEventRead<T>
): Promise<DispatchEventPage<T>> {
  throw new Error("Dispatch events page implementation pending");
}

export function walkDispatchEvents<T = DispatchEventRow>(
  _get: DispatchListGet,
  _query: DispatchEventQuery,
  _options?: DispatchEventWalk<T>
): AsyncIterable<DispatchEventPage<T>> {
  throw new Error("Dispatch events walk implementation pending");
}
