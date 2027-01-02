export interface DispatchListResponse {
  body: unknown;
  headers: Headers;
}

export type DispatchListGet = (path: string, asOf?: string) => Promise<DispatchListResponse>;

export type DispatchProofScope = {
  issue?: string;
  artifact?: string;
  project?: readonly string[];
  waitingOn?: string;
  ids?: readonly number[];
  types?: readonly string[];
};

export class DispatchListReadError extends Error {
  constructor(
    readonly path: string,
    readonly scope: DispatchProofScope,
    readonly asOf: string | undefined,
    cause: unknown
  ) {
    super(`${path}: ${cause instanceof Error ? cause.message : String(cause)}`, { cause });
  }
}

export function readDispatchList<T>(
  _get: DispatchListGet,
  _path: string,
  _scope: DispatchProofScope,
  _asOf: string | undefined,
  _decode: (body: unknown, headers: Headers) => T
): Promise<{ value: T; headers: Headers }> {
  throw new Error("Dispatch list transport implementation pending");
}
