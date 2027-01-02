import { createHash } from "node:crypto";
import type { FileHandle } from "node:fs/promises";
import { artifactPostDestination } from "./dispatch-artifact-route.ts";
import { requireDispatchKeySession } from "./dispatch-key-credential.ts";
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
  | { summary: string }
  | { kind: "question"; question: string; asked_of: string };

export function createBodyKind(body: Readonly<Record<string, unknown>>) {
  if (typeof body.body === "string") return "comment";
  if (typeof body.name === "string" && typeof body.content === "string") return "artifact";
  if (Array.isArray(body.ops) && typeof asObject(body.precondition)?.document === "string")
    return "edit";
  if (
    typeof body.summary === "string" &&
    Object.keys(body).every((key) => key === "summary" || key === "actor")
  )
    return "approval";
  if (
    body.kind === "question" &&
    typeof body.question === "string" &&
    typeof body.asked_of === "string"
  ) {
    return "ask";
  }
}

export function bindSessionArtifactActor(body: Record<string, unknown>, session: string) {
  return body.actor === undefined ? body : { ...body, actor: { kind: "session", id: session } };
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

export interface DispatchCreateSuccessor {
  path: string;
  logicalKey: string;
}

export interface DispatchCreateSupersession {
  type: "dispatch_create_superseded";
  previousPaths: readonly string[];
  previousPath: string;
  previousKey: string;
  previousEndpoint: string;
  at: number;
  next: DispatchCreateSuccessor & {
    body: Record<string, unknown>;
    session: string;
    login: string;
  } & ({ keyed?: undefined; requestKey: string } | { keyed: false; requestKey?: undefined });
}

type AttemptRow = AttemptIdentity &
  (
    | {
        type: "dispatch_create_attempt" | "dispatch_create_replanned";
        session: string;
        requestKey?: string;
        keyed?: false;
        login?: string;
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
    | DispatchCreateSupersession
    | CreateObservation
  );

export const commentIssuePath = /^\/api\/v1\/issues\/([A-Z][A-Z0-9]*-\d+)\/comments$/;
const artifactIssuePath = /^\/api\/v1\/issues\/([A-Z][A-Z0-9]*-\d+)\/artifacts$/;
const savedIssueCommentPath = /^\/api\/v[12]\/issues\/([A-Z][A-Z0-9]*-\d+)\/comments$/;
const finalArtifactPath =
  /^\/api\/v2\/artifacts\?(?:issue=([A-Z][A-Z0-9]*-\d+)|project=([A-Z][A-Z0-9]*))$/;
const artifactOperationPath = /^\/api\/v[12]\/artifacts\/([^/]+)\/(edits|approval-requests)$/;
const documentId = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;
const issueKey = /^[A-Z][A-Z0-9]*-\d+$/;
const projectKey = /^[A-Z][A-Z0-9]*$/;
const commentTargets = ["issue", "artifact", "agent", "reply_to", "ask"] as const;
const idempotencyKey = /^[A-Za-z0-9._:-]{1,128}$/;
const wireUuid = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;
export const keyRetentionMs = 24 * 60 * 60_000;

const pathOrigin = "http://dispatch";

function isExactApiPath(path: string): boolean {
  return !path.includes("#") && URL.parse(path, pathOrigin)?.href === `${pathOrigin}${path}`;
}

function artifactOperation(path: string) {
  const match = artifactOperationPath.exec(path);
  const id = match?.[1];
  if (id && documentId.test(id)) {
    return { id, kind: match[2] === "edits" ? "edit" : "approval" } as const;
  }
}

function previousCreateScope(path: string): string | undefined {
  const operation = artifactOperation(path);
  if (operation) return `dispatch://artifact/${operation.id}`;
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

export function isFinalArtifactUploadPath(path: string): boolean {
  return finalArtifactPath.test(path) && isExactApiPath(path);
}

export function prepareArtifactSupersession(
  previousEndpoint: string,
  saved: Record<string, unknown>,
  path: string,
  proposed: Record<string, unknown>,
  session: string
): Record<string, unknown> {
  if (
    !isFinalArtifactUploadPath(path) ||
    createBodyKind(saved) !== "artifact" ||
    createBodyKind(proposed) !== "artifact"
  )
    throw new Error("Dispatch artifact supersession requires an upload");

  const previousScope = artifactPostDestination(
    previousEndpoint,
    JSON.stringify(saved),
    false,
    true
  );
  const rebound: Record<string, unknown> = { ...saved, actor: { kind: "session", id: session } };
  if (
    !previousScope ||
    artifactPostDestination(path, JSON.stringify(rebound)) !== previousScope ||
    Object.entries(proposed).some(
      ([name, value]) =>
        value !== undefined && JSON.stringify(value) !== JSON.stringify(rebound[name])
    )
  )
    throw new Error("Dispatch artifact supersession changed the saved destination or body");
  return rebound;
}

function supersessionRequestMode(path: string, keyed: unknown, requestKey: unknown) {
  if (isFinalArtifactUploadPath(path) && keyed === false && requestKey === undefined)
    return { keyed: false } as const;
  if (
    path === "/api/v2/comments" &&
    keyed === undefined &&
    typeof requestKey === "string" &&
    wireUuid.test(requestKey)
  )
    return { requestKey };
}

export function isFinalArtifactWritePath(path: string): boolean {
  return (
    finalArtifactPath.test(path) ||
    (path.startsWith("/api/v2/") && artifactOperation(path) !== undefined)
  );
}

export function isFinalCreatePath(path: string): boolean {
  return path === "/api/v2/comments" || isFinalArtifactWritePath(path);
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
  if (path.startsWith("/api/v2/")) {
    const operation = artifactOperation(path);
    if (operation && operation.kind === kind) return `dispatch://artifact/${operation.id}`;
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
  const operation = artifactOperation(previousEndpoint);
  if (
    !destination ||
    kind !== createBodyKind(body) ||
    (operation !== undefined && operation.kind !== kind) ||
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
    ((kind === "edit" || kind === "approval") &&
      JSON.stringify(previousBody) !== JSON.stringify(body)) ||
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
      const { requestKey, keyed, login } = row;
      const body = asObject(row.body);
      if (
        typeof row.session === "string" &&
        row.session &&
        body &&
        createBodyKind(body) &&
        (keyed === undefined ||
          (keyed === false && requestKey === undefined && isFinalArtifactWritePath(path))) &&
        (login === undefined ||
          (type === "dispatch_create_replanned" &&
            keyed === false &&
            isDispatchCreateLogin(login))) &&
        (requestKey === undefined ||
          (typeof requestKey === "string" && idempotencyKey.test(requestKey)))
      ) {
        if (isFinalCreatePath(path)) finalCreateScope(path, body);
        if (login !== undefined) requireDispatchKeySession(login, row.session);
        return { ...identity, type, session: row.session, requestKey, keyed, login, body };
      }
    } else if (type === "dispatch_create_started") {
      const { at, endpoint, login, keyed } = row;
      if (
        typeof at === "number" &&
        Number.isSafeInteger(at) &&
        at >= 0 &&
        (login === undefined || isDispatchCreateLogin(login)) &&
        (keyed === undefined ||
          (keyed === false && isFinalArtifactWritePath(path) && isDispatchCreateLogin(login))) &&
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
    } else if (type === "dispatch_create_superseded") {
      const { previousPaths, previousPath, previousKey, previousEndpoint, at } = row;
      const next = asObject(row.next);
      const body = asObject(next?.body);
      const mode = supersessionRequestMode(path, next?.keyed, next?.requestKey);
      if (
        mode &&
        Array.isArray(previousPaths) &&
        previousPaths.every((route) => typeof route === "string" && isPreviousCreatePath(route)) &&
        typeof previousPath === "string" &&
        typeof previousKey === "string" &&
        typeof previousEndpoint === "string" &&
        typeof at === "number" &&
        Number.isSafeInteger(at) &&
        at >= 0 &&
        next?.path === path &&
        typeof next.logicalKey === "string" &&
        next.logicalKey &&
        typeof next.session === "string" &&
        next.session &&
        isDispatchCreateLogin(next.login) &&
        body
      ) {
        if (mode.keyed === false) requireDispatchKeySession(next.login, next.session);
        return {
          ...identity,
          type,
          previousPaths,
          previousPath,
          previousKey,
          previousEndpoint,
          at,
          next: {
            path: next.path,
            logicalKey: next.logicalKey,
            body,
            session: next.session,
            login: next.login,
            ...mode,
          },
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
  supersededBy?: DispatchCreateSuccessor;
}

export function noticeIssue(endpoint: string, body: Record<string, unknown>): string | undefined {
  if (createBodyKind(body) !== "comment" || body.ask_id !== undefined) return;
  if (endpoint === "/api/v2/comments") {
    if (typeof body.issue === "string") {
      finalCreateScope(endpoint, body);
      return body.issue;
    }
  } else {
    const issue = savedIssueCommentPath.exec(endpoint)?.[1];
    if (issue && commentTargets.every((target) => body[target] === undefined)) return issue;
  }
}

function applyDispatchCreateSupersession(
  paths: Map<string, Map<string, AttemptState>>,
  attempts: Map<string, AttemptState>,
  row: AttemptIdentity & DispatchCreateSupersession
) {
  const history = scopedDispatchCreateHistory(paths, row.path, row.key, row.previousPaths);
  const previousKey = savedDispatchCreateResumeKey(row.path, row.key, history);
  const previous = history.get(previousKey);
  const { body, login, session, requestKey, keyed, ...next } = row.next;
  const actor = asObject(body.actor);
  if (
    !previous?.request ||
    previous.path !== row.previousPath ||
    previousKey !== row.previousKey ||
    (previous.endpoint ?? previous.path) !== row.previousEndpoint ||
    previous.firstPostAt === undefined ||
    row.at - previous.firstPostAt < keyRetentionMs ||
    previous.request.keyed === false ||
    previous.confirmed ||
    previous.committed ||
    previous.refusal ||
    previous.supersededBy ||
    !supersessionRequestMode(row.path, keyed, requestKey) ||
    (body.actor !== undefined && (actor?.kind !== "session" || actor.id !== session)) ||
    next.path !== row.path ||
    next.logicalKey === row.key ||
    history.has(next.logicalKey) ||
    [...history.keys()].some(
      (key) => replacementDispatchCreateKey(row.path, key) === next.logicalKey
    ) ||
    attempts.has(next.logicalKey) ||
    savedDispatchCreateKeys(next.path, next.logicalKey, {
      has: (key) => attempts.has(key) || history.has(key),
    }).length !== 1
  ) {
    throw new Error(
      `Invalid Dispatch ${keyed === false ? "artifact" : "notice"} supersession history`
    );
  }
  if (keyed === false) {
    const prepared = prepareArtifactSupersession(
      row.previousEndpoint,
      previous.request.body,
      next.path,
      body,
      session
    );
    if (JSON.stringify(prepared) !== JSON.stringify(body))
      throw new Error("Incomplete saved Dispatch artifact supersession body");
  } else {
    const oldIssue = noticeIssue(row.previousEndpoint, previous.request.body);
    const newIssue = noticeIssue(next.path, body);
    if (
      !oldIssue ||
      !newIssue ||
      oldIssue === newIssue ||
      requestKey === (previous.request.requestKey ?? previousKey)
    ) {
      throw new Error("Invalid Dispatch notice supersession history");
    }
  }
  for (const key of history.keys()) {
    for (const path of [row.path, ...row.previousPaths]) {
      const state = paths.get(path)?.get(key);
      if (state) state.supersededBy = next;
    }
  }
  if (!attempts.has(row.key)) attempts.set(row.key, { path: row.path, supersededBy: next });
  attempts.set(next.logicalKey, {
    path: next.path,
    login,
    request: { session, requestKey, keyed, body },
  });
  paths.set(row.path, attempts);
}

function attemptsByPath(rows: readonly AttemptRow[], origin: string) {
  const paths = new Map<string, Map<string, AttemptState>>();
  for (const row of rows) {
    if (row.origin !== origin) continue;
    const attempts = paths.get(row.path) ?? new Map<string, AttemptState>();
    const state = attempts.get(row.key) ?? { path: row.path };
    if (state.supersededBy) throw new Error("Dispatch create history continued after supersession");
    if (row.type === "dispatch_create_superseded") {
      applyDispatchCreateSupersession(paths, attempts, row);
      continue;
    }
    if (
      isFinalCreatePath(row.path) &&
      ((row.type === "dispatch_create_started" &&
        (!state.request ||
          state.firstPostAt !== undefined ||
          row.keyed !== state.request.keyed ||
          (state.login !== undefined && row.login !== state.login))) ||
        (row.type === "dispatch_create_attempt" && state.request) ||
        (row.type === "dispatch_create_replanned" && row.keyed !== false))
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
        previous.supersededBy ||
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
      const request = state.request;
      const allowed =
        row.keyed === false
          ? request?.keyed === false &&
            (state.login === undefined) === (row.login === undefined) &&
            JSON.stringify(bindSessionArtifactActor(request.body, row.session)) ===
              JSON.stringify(row.body)
          : request?.keyed === undefined &&
            request?.session === row.session &&
            createBodyKind(request.body) === "comment" &&
            createBodyKind(row.body) === "comment";
      if (state.firstPostAt !== undefined || state.confirmed || !allowed)
        throw new Error("Invalid replanned Dispatch create");
      state.request = row;
      if (row.keyed === false) state.login = row.login;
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

export async function appendDispatchCreateSupersession(
  file: FileHandle,
  identity: AttemptIdentity,
  transition: DispatchCreateSupersession,
  store: DispatchCreateStore
): Promise<void> {
  const row = { ...identity, ...transition };
  attemptsByPath([...(await readAttempts(file, store)), row], identity.origin);
  await file.writeFile(`${JSON.stringify(row)}\n`);
  await file.sync();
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

export function savedDispatchCreateResumeKey(
  path: string,
  logicalKey: string,
  attempts?: ReadonlyMap<string, AttemptState>
): string {
  const keys = savedDispatchCreateKeys(path, logicalKey, attempts);
  const latest = keys.at(-1) ?? logicalKey;
  // A prepared replacement still requires checking the previous POST.
  return attempts?.get(latest)?.firstPostAt === undefined ? (keys.at(-2) ?? latest) : latest;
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
      (final?.request &&
        old &&
        (old.firstPostAt !== undefined || old.confirmed) &&
        final.handoffFrom !== old.path)
    ) {
      throw new Error("Conflicting saved Dispatch create routes");
    }
    const state = final?.request ? final : (old ?? final);
    if (state) history.set(key, state);
  }
  return history;
}
