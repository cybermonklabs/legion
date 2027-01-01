import type { FileHandle } from "node:fs/promises";
import { dispatchCreateKey } from "./commands.ts";
import { asObject } from "./json.ts";
import { readReportRows } from "./run-report-file.ts";

export type CreateBody =
  | { body: string }
  | { name: string; content: string }
  | { kind: "question"; question: string; asked_of: string };

export function createBodyKind(body: Readonly<Record<string, unknown>>) {
  if (typeof body.body === "string") return "comment";
  if (typeof body.name === "string" && typeof body.content === "string") return "artifact";
  if (
    body.kind === "question" &&
    typeof body.question === "string" &&
    typeof body.asked_of === "string"
  ) {
    return "ask";
  }
}

interface AttemptIdentity {
  origin: string;
  path: string;
  key: string;
}

export type CreateObservation =
  | { type: "dispatch_create_refused"; code: string }
  | { type: "dispatch_create_committed" | "dispatch_create_confirmed" | "dispatch_create_unknown" };

type AttemptRow = AttemptIdentity &
  (
    | {
        type: "dispatch_create_attempt" | "dispatch_create_replanned";
        session: string;
        body: Record<string, unknown>;
      }
    | { type: "dispatch_create_started"; at: number; endpoint?: string }
    | CreateObservation
  );

export const commentIssuePath = /^\/api\/v1\/issues\/([A-Z][A-Z0-9]*-\d+)\/comments$/;

async function readAttempts(file: FileHandle): Promise<AttemptRow[]> {
  return (await readReportRows(file, "create-attempt journal")).map<AttemptRow>((row) => {
    const { origin, path, key, type } = row;
    if (
      typeof origin !== "string" ||
      typeof path !== "string" ||
      !path.startsWith("/api/v1/") ||
      typeof key !== "string" ||
      !key
    ) {
      throw new Error("Invalid saved Dispatch create identity");
    }
    const identity = { origin, path, key };
    if (type === "dispatch_create_attempt" || type === "dispatch_create_replanned") {
      const body = asObject(row.body);
      if (typeof row.session === "string" && row.session && body && createBodyKind(body)) {
        return { ...identity, type, session: row.session, body };
      }
    } else if (type === "dispatch_create_started") {
      const { at, endpoint } = row;
      if (
        typeof at === "number" &&
        Number.isSafeInteger(at) &&
        at >= 0 &&
        (endpoint === undefined ||
          (typeof endpoint === "string" &&
            commentIssuePath.test(path) &&
            commentIssuePath.test(endpoint)))
      ) {
        return { ...identity, type, at, endpoint };
      }
    } else if (type === "dispatch_create_refused" && typeof row.code === "string" && row.code) {
      return { ...identity, type, code: row.code };
    } else if (
      type === "dispatch_create_committed" ||
      type === "dispatch_create_confirmed" ||
      type === "dispatch_create_unknown"
    ) {
      return { ...identity, type };
    }
    throw new Error("Invalid saved Dispatch create record");
  });
}

interface AttemptState {
  request?: { session: string; body: Record<string, unknown> };
  firstPostAt?: number;
  endpoint?: string;
  refusal?: string;
  committed?: boolean;
  confirmed?: boolean;
  unknown?: boolean;
}

export async function attemptsByKey(file: FileHandle, origin: string, path: string) {
  const attempts = new Map<string, AttemptState>();
  for (const row of await readAttempts(file)) {
    if (row.origin !== origin || row.path !== path) continue;
    const state = attempts.get(row.key) ?? {};
    if (row.type === "dispatch_create_attempt") state.request ??= row;
    if (row.type === "dispatch_create_replanned") {
      if (
        state.firstPostAt !== undefined ||
        !state.request ||
        state.request.session !== row.session ||
        createBodyKind(state.request.body) !== "comment" ||
        createBodyKind(row.body) !== "comment"
      )
        throw new Error("Invalid replanned Dispatch comment");
      state.request = row;
    }
    if (row.type === "dispatch_create_started" && state.firstPostAt === undefined) {
      state.firstPostAt = row.at;
      state.endpoint = row.endpoint;
    }
    if (row.type === "dispatch_create_refused") state.refusal ??= row.code;
    if (row.type === "dispatch_create_committed") state.committed = true;
    if (row.type === "dispatch_create_confirmed") state.confirmed = true;
    if (row.type === "dispatch_create_unknown") state.unknown = true;
    attempts.set(row.key, state);
  }
  for (const state of attempts.values()) {
    if (
      (!state.request && (state.firstPostAt !== undefined || state.confirmed)) ||
      ((state.refusal || state.committed || state.unknown) && state.firstPostAt === undefined) ||
      (state.refusal && state.committed)
    ) {
      throw new Error("Invalid Dispatch create journal history");
    }
  }
  return attempts;
}

export function replacementDispatchCreateKey(path: string, key: string): string {
  return dispatchCreateKey(
    path.endsWith("/comments") ? "failure-comment-replacement" : "dispatch-create-replacement",
    key
  );
}

export function savedDispatchCreateKeys(
  path: string,
  key: string,
  attempts?: ReadonlyMap<string, AttemptState>
): string[] {
  const keys = [key];
  for (
    let next = replacementDispatchCreateKey(path, key);
    attempts?.has(next);
    next = replacementDispatchCreateKey(path, next)
  ) {
    keys.push(next);
  }
  return keys;
}
