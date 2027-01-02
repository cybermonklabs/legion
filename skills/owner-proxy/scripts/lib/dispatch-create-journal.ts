import { createHash } from "node:crypto";
import type { FileHandle } from "node:fs/promises";
import { asObject } from "./json.ts";

export interface DispatchCreateStore {
  reportPath(): string;
  withFile<T>(readable: boolean, use: (file: FileHandle) => Promise<T>, path: string): Promise<T>;
  readRows(file: FileHandle, journal: string): Promise<Record<string, unknown>[]>;
}

export type CreateBody =
  | {
      body: string;
      issue?: string;
      ask?: string;
      artifact?: string;
      agent?: string;
      reply_to?: string;
      ask_id?: string;
      mentions?: readonly unknown[];
    }
  | { name: string; content: string; summary?: string; precondition?: { document: string } }
  | { ops: readonly unknown[]; precondition: { document: string }; summary?: string }
  | { kind: "question"; question: string; asked_of: string };

export function createBodyKind(body: Readonly<Record<string, unknown>>) {
  if (typeof body.body === "string") return "comment";
  if (typeof body.name === "string" && typeof body.content === "string") return "artifact";
  if (Array.isArray(body.ops) && typeof asObject(body.precondition)?.document === "string")
    return "edit";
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
  | { type: "dispatch_create_key_held"; status: 422; code: "KEY_REUSED" }
  | { type: "dispatch_create_committed" | "dispatch_create_confirmed" | "dispatch_create_unknown" };

interface CreateHandoff {
  type: "dispatch_create_handoff";
  previousPath: string;
  previousEndpoint: string;
  status: 410;
  code: "API_V1_ENDED" | "API_ROUTE_ENDED";
  login: string;
  requestKey?: string;
  body: Record<string, unknown>;
}

type AttemptRow = AttemptIdentity &
  (
    | {
        type: "dispatch_create_attempt" | "dispatch_create_replanned";
        session: string;
        requestKey?: string;
        keyed?: false;
        body: Record<string, unknown>;
      }
    | {
        type: "dispatch_create_started";
        at: number;
        endpoint?: string;
        login?: string;
        keyed?: false;
      }
    | CreateHandoff
    | CreateObservation
  );

export const commentIssuePath = /^\/api\/v1\/issues\/([A-Z][A-Z0-9]*-\d+)\/comments$/;
const artifactIssuePath = /^\/api\/v1\/issues\/([A-Z][A-Z0-9]*-\d+)\/artifacts$/;
const savedIssueCommentPath = /^\/api\/v[12]\/issues\/[A-Z][A-Z0-9]*-\d+\/comments$/;
const finalArtifactPath =
  /^\/api\/v2\/artifacts\?(?:issue=([A-Z][A-Z0-9]*-\d+)|project=([A-Z][A-Z0-9]*))$/;
const editPath = /^\/api\/v[12]\/artifacts\/([^/]+)\/edits$/;
const documentId = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;
const issueKey = /^[A-Z][A-Z0-9]*-\d+$/;
const projectKey = /^[A-Z][A-Z0-9]*$/;
const commentTargets = ["issue", "artifact", "agent", "reply_to", "ask"] as const;
const idempotencyKey = /^[A-Za-z0-9._:-]{1,128}$/;

const pathOrigin = "http://dispatch";

function isExactApiPath(path: string): boolean {
  return !path.includes("#") && URL.parse(path, pathOrigin)?.href === `${pathOrigin}${path}`;
}

function editedArtifact(path: string): string | undefined {
  const id = editPath.exec(path)?.[1];
  if (id && documentId.test(id)) return id;
}

function previousCreateScope(path: string): string | undefined {
  const edit = editedArtifact(path);
  if (edit) return `dispatch://artifact/${edit}`;
  const match = /^\/api\/v[12]\/(issues|projects|artifacts)\/([^/]+)\/(comments|artifacts)$/.exec(
    path
  );
  if (!match) return;
  const [, owner, id, resource] = match;
  if (owner === "issues" && issueKey.test(id)) return `dispatch://${id}`;
  if (resource === "artifacts" && owner === "projects" && projectKey.test(id))
    return `dispatch://${id}`;
  if (resource === "comments" && owner === "artifacts" && documentId.test(id))
    return `dispatch://artifact/${id}`;
}

export function isFinalCreatePath(path: string): boolean {
  return (
    path === "/api/v2/comments" ||
    finalArtifactPath.test(path) ||
    (path.startsWith("/api/v2/") && editedArtifact(path) !== undefined)
  );
}

export function isPreviousCreatePath(path: string): boolean {
  return (
    isExactApiPath(path) && !isFinalCreatePath(path) && previousCreateScope(path) !== undefined
  );
}

export function isDispatchCreatePath(path: string): boolean {
  return (
    isExactApiPath(path) &&
    (path.startsWith("/api/v1/") || isFinalCreatePath(path) || isPreviousCreatePath(path))
  );
}

export function finalCreateScope(path: string, body: Record<string, unknown>): string {
  const kind = createBodyKind(body);
  if (path === "/api/v2/comments" && kind === "comment" && body.ask_id === undefined) {
    const targets = commentTargets.filter((field) => body[field] !== undefined);
    const [target] = targets;
    if (targets.length === 1 && target) {
      const id = body[target];
      if (typeof id === "string") {
        if (target === "issue" && issueKey.test(id)) return `dispatch://${id}`;
        if (target !== "issue" && documentId.test(id)) {
          return `dispatch://${target === "reply_to" ? "comment" : target}/${id}`;
        }
      }
    }
  }
  if (kind === "artifact") {
    const scope = finalArtifactPath.exec(path);
    if (scope && body.issue === undefined && body.project === undefined) {
      return `dispatch://${scope[1] ?? scope[2]}`;
    }
  }
  if (kind === "edit" && path.startsWith("/api/v2/")) {
    const id = editedArtifact(path);
    if (id) return `dispatch://artifact/${id}`;
  }
  throw new Error("Invalid final Dispatch create destination");
}

export function isDispatchCreateLogin(login: unknown): login is string {
  return typeof login === "string" && login.length > 0;
}

export function matchesRetiredCreateRoute(
  endpoint: string,
  code: unknown
): code is CreateHandoff["code"] {
  return code === (endpoint.startsWith("/api/v1/") ? "API_V1_ENDED" : "API_ROUTE_ENDED");
}

export function assertHandoffScope(
  previousEndpoint: string,
  previousBody: Record<string, unknown>,
  path: string,
  body: Record<string, unknown>
) {
  const ask = previousBody.ask_id;
  const destination = previousCreateScope(previousEndpoint);
  const kind = createBodyKind(previousBody);
  if (
    !destination ||
    kind !== createBodyKind(body) ||
    (kind === "comment") !== previousEndpoint.endsWith("/comments") ||
    (ask !== undefined && (kind !== "comment" || typeof ask !== "string" || body.ask !== ask)) ||
    finalCreateScope(path, body) !== (ask === undefined ? destination : `dispatch://ask/${ask}`)
  ) {
    throw new Error("Dispatch create handoff changed the saved destination");
  }
  if (
    previousBody.body !== body.body ||
    previousBody.name !== body.name ||
    previousBody.content !== body.content ||
    previousBody.summary !== body.summary ||
    JSON.stringify(previousBody.precondition) !== JSON.stringify(body.precondition) ||
    (kind === "edit" && JSON.stringify(previousBody) !== JSON.stringify(body)) ||
    (previousBody.mentions !== undefined &&
      JSON.stringify(previousBody.mentions) !== JSON.stringify(body.mentions))
  ) {
    throw new Error("Dispatch create handoff changed the saved body");
  }
}

async function readAttempts(file: FileHandle, store: DispatchCreateStore): Promise<AttemptRow[]> {
  return (await store.readRows(file, "create-attempt journal")).map<AttemptRow>((row) => {
    const { origin, path, key, type } = row;
    if (
      typeof origin !== "string" ||
      typeof path !== "string" ||
      !isDispatchCreatePath(path) ||
      typeof key !== "string" ||
      !key
    ) {
      throw new Error("Invalid saved Dispatch create identity");
    }
    const identity = { origin, path, key };
    if (type === "dispatch_create_attempt" || type === "dispatch_create_replanned") {
      const { requestKey, keyed } = row;
      const body = asObject(row.body);
      if (
        typeof row.session === "string" &&
        row.session &&
        body &&
        createBodyKind(body) &&
        (keyed === undefined ||
          (keyed === false &&
            requestKey === undefined &&
            type === "dispatch_create_attempt" &&
            finalArtifactPath.test(path))) &&
        (requestKey === undefined ||
          (typeof requestKey === "string" && idempotencyKey.test(requestKey)))
      ) {
        if (isFinalCreatePath(path)) finalCreateScope(path, body);
        return { ...identity, type, session: row.session, requestKey, keyed, body };
      }
    } else if (type === "dispatch_create_started") {
      const { at, endpoint, login, keyed } = row;
      if (
        typeof at === "number" &&
        Number.isSafeInteger(at) &&
        at >= 0 &&
        (login === undefined || isDispatchCreateLogin(login)) &&
        (keyed === undefined ||
          (keyed === false && finalArtifactPath.test(path) && isDispatchCreateLogin(login))) &&
        (endpoint === undefined || typeof endpoint === "string") &&
        (endpoint === path ||
          (!isFinalCreatePath(path) &&
            (endpoint === undefined ||
              (savedIssueCommentPath.test(path) &&
                isPreviousCreatePath(endpoint) &&
                savedIssueCommentPath.test(endpoint)))))
      ) {
        return { ...identity, type, at, endpoint, login, keyed };
      }
    } else if (type === "dispatch_create_handoff") {
      const { previousPath, previousEndpoint, status, code, login, requestKey } = row;
      const body = asObject(row.body);
      if (
        isFinalCreatePath(path) &&
        typeof previousPath === "string" &&
        isPreviousCreatePath(previousPath) &&
        typeof previousEndpoint === "string" &&
        isPreviousCreatePath(previousEndpoint) &&
        status === 410 &&
        matchesRetiredCreateRoute(previousEndpoint, code) &&
        isDispatchCreateLogin(login) &&
        (requestKey === undefined ||
          (typeof requestKey === "string" && idempotencyKey.test(requestKey))) &&
        body
      ) {
        return {
          ...identity,
          type,
          previousPath,
          previousEndpoint,
          status,
          code,
          login,
          requestKey,
          body,
        };
      }
    } else if (type === "dispatch_create_refused" && typeof row.code === "string" && row.code) {
      return { ...identity, type, code: row.code };
    } else if (
      type === "dispatch_create_key_held" &&
      row.status === 422 &&
      row.code === "KEY_REUSED"
    ) {
      return { ...identity, type, status: row.status, code: row.code };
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

export interface AttemptState {
  path: string;
  request?: { session: string; requestKey?: string; keyed?: false; body: Record<string, unknown> };
  firstPostAt?: number;
  endpoint?: string;
  login?: string;
  keyHeld?: boolean;
  refusal?: string;
  committed?: boolean;
  confirmed?: boolean;
  unknown?: boolean;
  handoffFrom?: string;
  handoffTo?: string;
}

function attemptsByPath(rows: readonly AttemptRow[], origin: string) {
  const paths = new Map<string, Map<string, AttemptState>>();
  for (const row of rows) {
    if (row.origin !== origin) continue;
    const attempts = paths.get(row.path) ?? new Map<string, AttemptState>();
    const state = attempts.get(row.key) ?? { path: row.path };
    if (
      isFinalCreatePath(row.path) &&
      ((row.type === "dispatch_create_started" &&
        (!state.request || state.firstPostAt !== undefined || row.keyed !== state.request.keyed)) ||
        (row.type === "dispatch_create_attempt" && state.request) ||
        row.type === "dispatch_create_replanned")
    ) {
      throw new Error("Invalid saved Dispatch create history for the final route");
    }
    if (state.handoffTo) throw new Error("Dispatch create history continued on a retired route");
    if (row.type === "dispatch_create_handoff") {
      const previous = paths.get(row.previousPath)?.get(row.key);
      if (
        attempts.has(row.key) ||
        !previous?.request ||
        previous.firstPostAt === undefined ||
        previous.refusal ||
        previous.committed ||
        previous.confirmed ||
        previous.login !== row.login ||
        previous.request.keyed === false ||
        (row.requestKey !== undefined &&
          row.requestKey !== (previous.request.requestKey ?? row.key)) ||
        previous.handoffFrom ||
        previous.handoffTo ||
        (previous.endpoint ?? row.previousPath) !== row.previousEndpoint
      ) {
        throw new Error("Invalid Dispatch create handoff history");
      }
      assertHandoffScope(row.previousEndpoint, previous.request.body, row.path, row.body);
      previous.handoffTo = row.path;
      state.handoffFrom = row.previousPath;
      state.firstPostAt = previous.firstPostAt;
      state.endpoint = row.path;
      state.login = row.login;
      state.request = {
        session: previous.request.session,
        requestKey: previous.request.requestKey,
        body: row.body,
      };
    }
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
      state.login = row.login;
    }
    if (row.type === "dispatch_create_refused") state.refusal ??= row.code;
    if (row.type === "dispatch_create_committed") state.committed = true;
    if (row.type === "dispatch_create_confirmed") state.confirmed = true;
    if (row.type === "dispatch_create_unknown") state.unknown = true;
    if (row.type === "dispatch_create_key_held") {
      if (
        state.firstPostAt === undefined ||
        state.request?.keyed === false ||
        state.refusal ||
        state.committed ||
        state.confirmed
      ) {
        throw new Error("Invalid held key in the Dispatch create journal");
      }
      state.keyHeld = true;
    }
    attempts.set(row.key, state);
    paths.set(row.path, attempts);
  }
  for (const attempts of paths.values()) {
    for (const state of attempts.values()) {
      if (
        (!state.request && (state.firstPostAt !== undefined || state.confirmed)) ||
        ((state.refusal || state.committed || state.unknown) && state.firstPostAt === undefined) ||
        (state.refusal && state.committed)
      ) {
        throw new Error("Invalid Dispatch create journal history");
      }
    }
  }
  return paths;
}

export async function readDispatchCreatePaths(
  file: FileHandle,
  origin: string,
  store: DispatchCreateStore
) {
  return attemptsByPath(await readAttempts(file, store), origin);
}

export async function attemptsByKey(
  file: FileHandle,
  origin: string,
  path: string,
  store: DispatchCreateStore
) {
  return (
    (await readDispatchCreatePaths(file, origin, store)).get(path) ??
    new Map<string, AttemptState>()
  );
}

export async function appendDispatchCreateHandoff(
  file: FileHandle,
  identity: AttemptIdentity,
  handoff: CreateHandoff,
  store: DispatchCreateStore
): Promise<void> {
  const row = { ...identity, ...handoff };
  attemptsByPath([...(await readAttempts(file, store)), row], identity.origin);
  await file.writeFile(`${JSON.stringify(row)}\n`);
  await file.sync();
}

export async function priorReportArtifactCreates(
  file: FileHandle,
  origin: string,
  currentIssue: string,
  entryName: string,
  store: DispatchCreateStore
) {
  const partsPrefix = `${entryName.slice(0, -".md".length)}-`;
  const active = [];
  for (const [path, attempts] of await readDispatchCreatePaths(file, origin, store)) {
    const issue = artifactIssuePath.exec(path)?.[1];
    if (!issue || issue === currentIssue) continue;
    const replacements = new Set(
      [...attempts.keys()].map((key) => replacementDispatchCreateKey(path, key))
    );
    for (const [key, state] of attempts) {
      const { name, content } = state.request?.body ?? {};
      if (
        replacements.has(key) ||
        typeof name !== "string" ||
        typeof content !== "string" ||
        (name !== entryName &&
          !(
            name.startsWith(partsPrefix) &&
            /^(part|index)-\d+\.md$/.test(name.slice(partsPrefix.length))
          ))
      )
        continue;
      const keys = savedDispatchCreateKeys(path, key, attempts);
      const latest = attempts.get(keys.at(-1) ?? key);
      const started = latest?.firstPostAt === undefined ? attempts.get(keys.at(-2) ?? key) : latest;
      if (
        started?.firstPostAt === undefined ||
        started.refusal ||
        started.confirmed ||
        started.handoffTo
      )
        continue;
      active.push({ issue, key, name, content });
    }
  }
  return active;
}

export function dispatchCreateKey(...identity: string[]): string {
  return `owner-proxy:${createHash("sha256").update(JSON.stringify(identity)).digest("hex")}`;
}

export function replacementDispatchCreateKey(path: string, key: string): string {
  const kind = path.endsWith("/comments")
    ? "failure-comment-replacement"
    : "dispatch-create-replacement";
  return dispatchCreateKey(kind, key);
}

export function savedDispatchCreateKeys(
  path: string,
  key: string,
  attempts?: Pick<ReadonlyMap<string, AttemptState>, "has">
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

export function scopedDispatchCreateHistory(
  paths: ReadonlyMap<string, ReadonlyMap<string, AttemptState>>,
  path: string,
  logicalKey: string,
  previousPaths: readonly string[]
): Map<string, AttemptState> {
  const current = paths.get(path);
  const activePrevious = previousPaths.flatMap((route) => {
    const attempts = paths.get(route);
    if (!attempts) return [];
    const started = savedDispatchCreateKeys(route, logicalKey, attempts).some((key) => {
      const state = attempts.get(key);
      return state?.firstPostAt !== undefined || state?.confirmed;
    });
    return started ? [attempts] : [];
  });
  if (activePrevious.length > 1) throw new Error("Multiple saved routes for the Dispatch create");
  const [previous] = activePrevious;
  const keys = savedDispatchCreateKeys(path, logicalKey, {
    has: (key) => current?.has(key) === true || previous?.has(key) === true,
  });
  const history = new Map<string, AttemptState>();
  for (const key of keys) {
    const old = previous?.get(key);
    const final = current?.get(key);
    if (
      (old?.handoffTo && old.handoffTo !== path) ||
      (final &&
        old &&
        (old.firstPostAt !== undefined || old.confirmed) &&
        final.handoffFrom !== old.path)
    ) {
      throw new Error("Conflicting saved Dispatch create routes");
    }
    const state = final ?? old;
    if (state) history.set(key, state);
  }
  return history;
}
