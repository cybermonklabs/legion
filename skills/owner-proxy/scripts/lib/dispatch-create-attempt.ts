import { createHash, randomUUID } from "node:crypto";
import { existsSync } from "node:fs";
import {
  appendDispatchCreateHandoff,
  appendDispatchCreateSupersession,
  assertHandoffScope,
  attemptsByKey,
  bindSessionArtifactActor,
  type CreateBody,
  type CreateObservation,
  canObserveDispatchCreatePredecessor,
  canonicalDispatchCreatePath,
  createBodyKind,
  type DispatchCreatePredecessor,
  type DispatchCreateStore,
  type DispatchCreateSuccessor,
  finalCreateScope,
  finalDispatchAskPath,
  isDispatchCreateLogin,
  isDispatchCreatePath,
  isFinalArtifactUploadPath,
  isFinalArtifactWritePath,
  isFinalCreatePath,
  isPreviousCreatePath,
  keyRetentionMs,
  matchesRetiredCreateRoute,
  noticeIssue,
  prepareArtifactSupersession,
  priorReportArtifactCreates,
  readDispatchCreatePaths,
  replacementDispatchCreateKey,
  savedDispatchCreateKeys,
  savedDispatchCreateResumeKey,
  scopedDispatchCreateHistory,
} from "./dispatch-create-journal.ts";
import {
  DispatchCreateRefused,
  decodeDispatchCreateOutcome,
  type LegacyDispatchCreateResult,
} from "./dispatch-create-outcome.ts";
import { requireDispatchKeySession } from "./dispatch-key-credential.ts";
import { DispatchDestinationRefused, type KeyedCommandResult } from "./dispatch-keyed-command.ts";
import type { DispatchKeyedPostAnswer } from "./dispatch-keyed-post.ts";
import { asObject, stringField } from "./json.ts";

export type { DispatchCreateStore } from "./dispatch-create-journal.ts";

// Dispatch retains request keys for at least 24 hours. Stop replays one hour earlier.
const replayWindowMs = keyRetentionMs - 60 * 60_000;

export function proxySession(): string {
  const id =
    process.env.OMP_SESSION_ID ||
    process.env.ENVOY_SESSION_ID ||
    process.env.CLAUDE_CODE_SESSION_ID;
  if (!id) throw new Error("The owner proxy requires an agent session ID");
  return id;
}

export function isDispatchCreateReplayable(firstPostAt: number | undefined): boolean {
  if (firstPostAt === undefined) return true;
  const age = Date.now() - firstPostAt;
  return age >= 0 && age < replayWindowMs;
}

export function isDispatchCreateExpired(firstPostAt: number | undefined): boolean {
  return firstPostAt !== undefined && Date.now() - firstPostAt >= keyRetentionMs;
}

export interface PendingDispatchCreate {
  logicalKey: string;
  body: Record<string, unknown>;
  firstPostAt: number;
}

export function withDispatchCreateLock<T>(
  path: string,
  key: string,
  run: () => Promise<T>,
  store: DispatchCreateStore
): Promise<T> {
  const identity = JSON.stringify([
    process.env.DISPATCH_URL ?? "",
    canonicalDispatchCreatePath(path),
    key,
  ]);
  const digest = createHash("sha256").update(identity).digest("hex");
  return store.withFile(false, run, `${store.reportPath()}.dispatch-create-locks/${digest}`);
}

function withDispatchCreateLocks<T>(
  identities: readonly (readonly [path: string, key: string])[],
  run: () => Promise<T>,
  store: DispatchCreateStore
): Promise<T> {
  const ordered = [...identities].sort(([leftPath, leftKey], [rightPath, rightKey]) =>
    leftPath === rightPath
      ? leftKey < rightKey
        ? -1
        : Number(leftKey > rightKey)
      : leftPath < rightPath
        ? -1
        : 1
  );
  return ordered.reduceRight(
    (next, [path, key]) =>
      () =>
        withDispatchCreateLock(path, key, next, store),
    run
  )();
}

function createJournalPath(store: DispatchCreateStore) {
  return `${store.reportPath()}.dispatch-creates.jsonl`;
}

export interface DispatchCreateLookup {
  logicalKey: string;
  previousPaths: readonly string[];
}

function cutoverPaths(path: string, previousPaths: readonly string[]): string[] {
  if (!isFinalCreatePath(path) || previousPaths.some((route) => !isPreviousCreatePath(route))) {
    throw new Error("Invalid Dispatch create cutover paths");
  }
  return [...new Set(previousPaths)];
}

export async function savedDispatchCreateAttempts(
  requestPath: string,
  lookup: DispatchCreateLookup | undefined,
  store: DispatchCreateStore
) {
  const path = canonicalDispatchCreatePath(requestPath);
  const previousPaths = lookup && cutoverPaths(path, lookup.previousPaths);
  const journal = createJournalPath(store);
  if (!existsSync(journal)) return;
  const origin = process.env.DISPATCH_URL ?? "";
  return store.withFile(
    true,
    async (file) => {
      if (!lookup || !previousPaths) return attemptsByKey(file, origin, path, store);
      const paths = await readDispatchCreatePaths(file, origin, store);
      return scopedDispatchCreateHistory(paths, path, lookup.logicalKey, previousPaths);
    },
    journal
  );
}

export async function priorReportArtifactAttempts(
  issue: string,
  entryName: string,
  store: DispatchCreateStore
) {
  const journal = createJournalPath(store);
  if (!existsSync(journal)) return [];
  const origin = process.env.DISPATCH_URL ?? "";
  return store.withFile(
    true,
    (file) => priorReportArtifactCreates(file, origin, issue, entryName, store),
    journal
  );
}

export async function pendingDispatchCreates(
  path: string,
  store: DispatchCreateStore
): Promise<PendingDispatchCreate[]> {
  const attempts = await savedDispatchCreateAttempts(path, undefined, store);
  if (!attempts) return [];
  const replacements = new Set(
    [...attempts.keys()].map((key) => replacementDispatchCreateKey(path, key))
  );
  const pending: PendingDispatchCreate[] = [];
  for (const logicalKey of attempts.keys()) {
    if (replacements.has(logicalKey)) continue;
    const key = savedDispatchCreateResumeKey(path, logicalKey, attempts);
    const state = attempts.get(key);
    if (
      !state?.request ||
      state.firstPostAt === undefined ||
      state.refusal ||
      state.confirmed ||
      state.handoffTo ||
      state.supersededBy
    )
      continue;
    pending.push({
      logicalKey,
      body: state.request.body,
      firstPostAt: state.firstPostAt,
    });
  }
  return pending;
}

export interface DispatchCreateAttempt {
  key: string;
  endpoint: string;
  body: Record<string, unknown>;
  actor: { kind: "session"; id: string };
  login?: string;
  keyHeld: boolean;
  started: boolean;
  firstPostAt?: number;
  replayable: boolean;
  expired: boolean;
  refusal?: string;
  committed: boolean;
  confirmed: boolean;
  beforeSpawn(): Promise<void>;
  recordRefusal(code: string): Promise<void>;
  recordCommitted(): Promise<void>;
  recordKeyHeld(): Promise<void>;
  recordConfirmed(): Promise<void>;
  recordUnknown(): Promise<void>;
}

export async function dispatchCreateAttempt(
  requestPath: string,
  key: string,
  proposed: CreateBody,
  endpoint = requestPath,
  _refreshUnstartedComment = false,
  credential: string | { login: string | undefined; keyed: false; session?: string } | undefined,
  store: DispatchCreateStore,
  readPredecessor = false
) {
  const path = canonicalDispatchCreatePath(requestPath);
  if (!isDispatchCreatePath(path) || !key) throw new Error("Invalid Dispatch create path or key");
  const origin = process.env.DISPATCH_URL ?? "";
  const journal = createJournalPath(store);
  const identity = { origin, path, key };
  const final = isFinalCreatePath(path);
  const unkeyed = typeof credential === "object";
  const login = unkeyed ? credential.login : credential;
  if (unkeyed && !isFinalArtifactWritePath(path)) {
    throw new Error("Only a final artifact write can omit the Dispatch request key");
  }
  if (login !== undefined && !isDispatchCreateLogin(login)) {
    throw new Error("A verified Dispatch create login is required");
  }
  if (final && canonicalDispatchCreatePath(endpoint) !== path)
    throw new Error("Invalid final Dispatch create endpoint");
  if (final) finalCreateScope(path, proposed);
  async function read() {
    return store.withFile(
      true,
      async (file) => {
        const state = (await attemptsByKey(file, origin, path, store)).get(key);
        if (state?.supersededBy && !(readPredecessor && (state.handoffTo || state.handoffStarted)))
          throw new Error("The Dispatch create was superseded");
        const preparedLogin = state?.firstPostAt === undefined ? state?.login : undefined;
        const canRebind =
          unkeyed &&
          credential.session !== undefined &&
          isDispatchCreateLogin(login) &&
          state?.firstPostAt === undefined &&
          !state?.confirmed;
        if (
          preparedLogin !== undefined &&
          login !== undefined &&
          preparedLogin !== login &&
          !canRebind
        )
          throw new Error("The Dispatch create login differs from the prepared login");
        if (state?.handoffTo && !readPredecessor)
          throw new Error("The Dispatch create moved to a final route");
        if (!final && state?.firstPostAt === undefined && !state?.confirmed)
          throw new Error("A new Dispatch create requires its final path");
        if (state?.request && (state.request.keyed === false) !== unkeyed)
          throw new Error("The Dispatch create changed its request key mode");
        const request = state?.request;
        const savedBody: Record<string, unknown> = request?.body ?? proposed;
        const actor = asObject(savedBody.actor);
        const namedSession = actor?.kind === "session" ? stringField(actor, "id") : "";
        const savedSession = request?.session ?? (namedSession || proxySession());
        if (
          (actor?.kind === "session" && namedSession !== savedSession) ||
          (unkeyed && savedBody.actor !== undefined && !namedSession)
        ) {
          throw new Error("The Dispatch create body names a different writer session");
        }
        const session =
          unkeyed && state?.firstPostAt === undefined && !state?.confirmed
            ? (credential.session ?? savedSession)
            : savedSession;
        const body =
          session === savedSession ? savedBody : bindSessionArtifactActor(savedBody, session);
        const requestKey = request
          ? request.requestKey
          : final && !unkeyed
            ? randomUUID()
            : undefined;
        const expected = createBodyKind(proposed);
        if (!expected || createBodyKind(body) !== expected) {
          throw new Error("Invalid saved Dispatch create request");
        }
        if (
          final &&
          !state?.handoffFrom &&
          finalCreateScope(path, body) !== finalCreateScope(path, proposed)
        ) {
          throw new Error("The Dispatch create destination differs from the saved request");
        }
        const boundLogin = preparedLogin !== undefined && canRebind ? login : preparedLogin;
        if (boundLogin !== undefined && canRebind) requireDispatchKeySession(boundLogin, session);
        if (!request || session !== savedSession || boundLogin !== preparedLogin) {
          const record = {
            type: request ? "dispatch_create_replanned" : "dispatch_create_attempt",
            ...identity,
            session,
            requestKey,
            keyed: unkeyed ? false : undefined,
            login: boundLogin,
            body,
          };
          await file.writeFile(`${JSON.stringify(record)}\n`);
          await file.sync();
        }
        return {
          session,
          requestKey: requestKey ?? key,
          body,
          firstPostAt: state?.firstPostAt,
          endpoint: state?.firstPostAt === undefined ? endpoint : (state.endpoint ?? path),
          login: state?.firstPostAt === undefined ? (boundLogin ?? login) : state.login,
          keyHeld: state?.keyHeld ?? false,
          askInFlight: state?.askInFlight ?? false,
          refusal: state?.refusal,
          committed: state?.committed ?? false,
          confirmed: state?.confirmed ?? false,
          handoffFrom: state?.handoffFrom,
          handoffStarted: state?.handoffStarted,
          retiredHandoff: state?.retiredHandoff,
        };
      },
      journal
    );
  }
  async function recordOutcome(record: CreateObservation): Promise<void> {
    await store.withFile(
      true,
      async (file) => {
        const state = (await attemptsByKey(file, origin, path, store)).get(key);
        const readingPrior = canObserveDispatchCreatePredecessor(state, record.type);
        if (state?.supersededBy && !readingPrior)
          throw new Error("The Dispatch create was superseded");
        if (state?.handoffTo && !readingPrior)
          throw new Error("The Dispatch create moved to a final route");
        if (record.type === "dispatch_create_handoff_absent") {
          if (!state?.handoffTo)
            throw new Error("Only a retired Dispatch create can prove absence");
          if (state.handoffAbsent) return;
        }
        if (state?.confirmed) return;
        if (record.type !== "dispatch_create_confirmed" && (state?.refusal || state?.committed))
          return;
        if (record.type === "dispatch_create_unknown" && state?.unknown) return;
        if (record.type === "dispatch_create_key_held" && state?.keyHeld) return;
        if (record.type === "dispatch_create_ask_in_flight" && state?.askInFlight) return;
        if (
          !state?.request ||
          (record.type !== "dispatch_create_confirmed" && state.firstPostAt === undefined)
        )
          throw new Error("Missing Dispatch create history for terminal outcome");
        await file.writeFile(`${JSON.stringify({ ...identity, ...record })}\n`);
        await file.sync();
      },
      journal
    );
  }
  const saved = await read();
  const savedBody = JSON.stringify(saved.body);
  return {
    key: saved.requestKey,
    endpoint: saved.endpoint,
    body: saved.body,
    actor: { kind: "session" as const, id: saved.session },
    login: saved.login,
    keyHeld: saved.keyHeld,
    askInFlight: saved.askInFlight,
    firstPostAt: saved.firstPostAt,
    started: saved.firstPostAt !== undefined,
    replayable: isDispatchCreateReplayable(saved.firstPostAt),
    expired: isDispatchCreateExpired(saved.firstPostAt),
    refusal: saved.refusal,
    committed: saved.committed,
    confirmed: saved.confirmed,
    handoffFrom: saved.handoffFrom,
    handoffStarted: saved.handoffStarted,
    retiredHandoff: saved.retiredHandoff,
    async beforeSpawn() {
      if (final && !isDispatchCreateLogin(login))
        throw new Error("A verified Dispatch create login is required");
      if (path === finalDispatchAskPath && login) requireDispatchKeySession(login, saved.session);
      await store.withFile(
        true,
        async (file) => {
          const state = (await attemptsByKey(file, origin, path, store)).get(key);
          if (state?.supersededBy) throw new Error("The Dispatch create was superseded");
          if (state?.handoffTo) throw new Error("The Dispatch create moved to a final route");
          if (state?.confirmed) throw new Error("The Dispatch create was already confirmed");
          if (state?.committed)
            throw new Error("Dispatch already committed the create without a receipt");
          if (state?.keyHeld) throw new Error("The held Dispatch create key requires history");
          if (state?.askInFlight) throw new Error("The in-flight Dispatch ask requires history");
          if (state?.refusal) throw new DispatchCreateRefused(state.refusal);
          if (!state?.request) throw new Error("Missing saved Dispatch create request");
          if (
            final &&
            (JSON.stringify(state.request.body) !== savedBody ||
              JSON.stringify(saved.body) !== savedBody ||
              (state.request.requestKey ?? key) !== saved.requestKey ||
              state.request.session !== saved.session)
          ) {
            throw new Error("The saved Dispatch create changed before its POST");
          }
          if (state.firstPostAt !== undefined) {
            if (state.login !== login)
              throw new Error("The Dispatch create login cannot be proved for replay");
            if ((state.endpoint ?? path) !== saved.endpoint) {
              throw new Error("The Dispatch create endpoint changed before its replay");
            }
            if (!unkeyed && !isDispatchCreateReplayable(state.firstPostAt)) {
              throw new Error("The Dispatch create replay window has expired");
            }
          } else if (state.login !== undefined && state.login !== login) {
            throw new Error("The Dispatch create login differs from the prepared login");
          }
          const prior = state.retiredHandoff?.source;
          if (prior && (!prior.handoffAbsent || prior.confirmed))
            throw new Error("The retired Dispatch route requires authoritative absence");
          const predecessor = state.supersededBeforeExpiry?.source;
          if (
            state.firstPostAt === undefined &&
            predecessor &&
            (predecessor.confirmed || !isDispatchCreateExpired(predecessor.firstPostAt))
          ) {
            throw new Error(
              "The previous final Dispatch key must expire before a successor starts"
            );
          }
          const startingHandoff = state.handoffFrom !== undefined && !state.handoffStarted;
          if (state.firstPostAt === undefined || startingHandoff) {
            if (!final) throw new Error("A new Dispatch create requires its final path");
            const record = {
              type: "dispatch_create_started",
              ...identity,
              at: Date.now(),
              ...(login || saved.endpoint !== path ? { endpoint: saved.endpoint } : {}),
              ...(login && { login }),
              ...(unkeyed && { keyed: false }),
            };
            await file.writeFile(`${JSON.stringify(record)}\n`);
            await file.sync();
          }
        },
        journal
      );
    },
    recordRefusal: (code: string) => recordOutcome({ type: "dispatch_create_refused", code }),
    recordCommitted: () => recordOutcome({ type: "dispatch_create_committed" }),
    recordKeyHeld: () =>
      recordOutcome({ type: "dispatch_create_key_held", status: 422, code: "KEY_REUSED" }),
    recordAskInFlight: () =>
      recordOutcome({ type: "dispatch_create_ask_in_flight", status: 409, code: "KEY_IN_FLIGHT" }),
    recordConfirmed: () => recordOutcome({ type: "dispatch_create_confirmed" }),
    recordUnknown: () => recordOutcome({ type: "dispatch_create_unknown" }),
    recordHandoffAbsence: () => recordOutcome({ type: "dispatch_create_handoff_absent" }),
  };
}

async function loadDispatchCreatePredecessor(
  { key, source }: DispatchCreatePredecessor,
  store: DispatchCreateStore
) {
  if (!source.request) throw new Error("The previous Dispatch create has no saved request");
  return dispatchCreateAttempt(
    source.path,
    key,
    source.request.body as CreateBody,
    undefined,
    false,
    undefined,
    store,
    true
  );
}

async function reconcileRetiredDispatchHandoff(
  predecessor: DispatchCreatePredecessor,
  readReceipt: DispatchCreateRecovery["readReceipt"],
  readConfirmed: boolean,
  store: DispatchCreateStore
) {
  const { source } = predecessor;
  if (source.confirmed && !readConfirmed) return { status: "confirmed" } as const;
  if (source.handoffAbsent && !source.confirmed) return;
  const prior = await loadDispatchCreatePredecessor(predecessor, store);
  const receipt = await readReceipt(prior);
  if (receipt) {
    await prior.recordConfirmed();
    return { status: "sent", receipt, endpoint: prior.endpoint } as const;
  }
  if (receipt === "" && !prior.confirmed) {
    await prior.recordHandoffAbsence();
    return;
  }
  if (!prior.confirmed) await prior.recordUnknown();
  return {
    status: "unknown",
    committed: prior.confirmed,
    detail: "The retired Dispatch route requires authoritative history",
    endpoint: prior.endpoint,
  } as const;
}

export interface DispatchCreateRecovery {
  login?: string;
  keyed?: false;
  verifySession?(session: string): Promise<void>;
  postUnkeyedArtifact?(
    attempt: Omit<DispatchCreateAttempt, "key">
  ): Promise<{ kind: "readback_required"; command: KeyedCommandResult }>;
  readReceipt(attempt: DispatchCreateAttempt): Promise<string | null>;
  post?(
    attempt: DispatchCreateAttempt
  ): Promise<LegacyDispatchCreateResult | DispatchKeyedPostAnswer>;
  directReceipt?(receipt: unknown, attempt: DispatchCreateAttempt): string;
  readConfirmed?: boolean;
  initialEndpoint?: string;
  prepareInitial?(endpoint: string): Promise<CreateBody>;
  reconcileOnly?: boolean;
  reserveReplacement?(): boolean;
  replacementEndpoint?: string;
  prepareReplacement?(endpoint: string): Promise<CreateBody>;
  cutover?: {
    previousPaths: readonly string[];
    finalBody(attempt: DispatchCreateAttempt): CreateBody;
  };
}

type RecoveredCreate =
  | { status: "confirmed" }
  | { status: "sent"; receipt: string; endpoint: string }
  | { status: "unknown"; committed: boolean; detail: string; endpoint: string }
  | { status: "pending"; detail: string }
  | { status: "superseded"; next: DispatchCreateSuccessor };

export async function supersedeDispatchCreate(
  previous: DispatchCreateSuccessor & { previousPaths?: readonly string[] },
  next: DispatchCreateSuccessor & {
    body: CreateBody;
    login: string;
    session?: string;
    keyed?: false;
  },
  readReceipt: (attempt: DispatchCreateAttempt) => Promise<string | null>,
  store: DispatchCreateStore
): Promise<
  | { status: "prepared"; next: DispatchCreateSuccessor }
  | { status: "sent"; receipt: string; endpoint: string }
> {
  const { path, logicalKey } = previous;
  const successor = { path: next.path, logicalKey: next.logicalKey };
  const body = structuredClone(next.body);
  const login = next.login;
  const unkeyed = next.keyed === false;
  const subject = unkeyed ? "artifact" : "notice";
  if (
    (unkeyed ? !isFinalArtifactUploadPath(path) : path !== "/api/v2/comments") ||
    (!unkeyed && next.keyed !== undefined) ||
    successor.path !== path ||
    !logicalKey ||
    !successor.logicalKey ||
    logicalKey === successor.logicalKey ||
    !isDispatchCreateLogin(login)
  ) {
    throw new Error(
      `Dispatch ${subject} supersession requires distinct final ${subject} identities`
    );
  }
  const issue = unkeyed ? undefined : noticeIssue(successor.path, body);
  if (!unkeyed && !issue) throw new Error("Dispatch notice supersession requires an issue comment");
  const previousPaths = cutoverPaths(path, previous.previousPaths ?? []);
  const session = next.session ?? proxySession();
  if (unkeyed) requireDispatchKeySession(login, session);
  const origin = process.env.DISPATCH_URL ?? "";

  return withDispatchCreateLocks(
    [
      ...[path, ...previousPaths].map((route) => [route, logicalKey] as const),
      [successor.path, successor.logicalKey],
    ],
    async () => {
      const history = await savedDispatchCreateAttempts(path, { logicalKey, previousPaths }, store);
      const key = savedDispatchCreateResumeKey(path, logicalKey, history);
      const state = history?.get(key);
      const supersededBy = history?.get(logicalKey)?.supersededBy ?? state?.supersededBy;
      if (supersededBy) {
        const prepared = (await savedDispatchCreateAttempts(successor.path, undefined, store))?.get(
          successor.logicalKey
        );
        if (
          supersededBy.path !== successor.path ||
          supersededBy.logicalKey !== successor.logicalKey ||
          !prepared?.request ||
          (prepared.request.keyed === false) !== unkeyed ||
          (!unkeyed &&
            (prepared.login !== login ||
              prepared.request.session !== session ||
              JSON.stringify(prepared.request.body) !== JSON.stringify(body)))
        ) {
          throw new Error(`The Dispatch ${subject} already has a different supersession`);
        }
        if (unkeyed) prepareArtifactSupersession(path, prepared.request.body, path, body, session);
        return { status: "prepared", next: successor };
      }
      if (
        !state?.request ||
        state.request.keyed === false ||
        !isDispatchCreateExpired(state.firstPostAt)
      ) {
        throw new Error(
          unkeyed
            ? "The saved Dispatch artifact must be a keyed upload at least 24 hours old"
            : "The saved Dispatch notice key must be at least 24 hours old"
        );
      }
      const endpoint = state.endpoint ?? state.path;
      const preparedBody = unkeyed
        ? prepareArtifactSupersession(endpoint, state.request.body, path, body, session)
        : body;
      if (!unkeyed) {
        const oldIssue = noticeIssue(endpoint, state.request.body);
        if (!oldIssue || oldIssue === issue)
          throw new Error("Dispatch notice supersession requires a different saved issue");
      }

      const attempt = await dispatchCreateAttempt(
        state.path,
        key,
        state.request.body as CreateBody,
        undefined,
        false,
        undefined,
        store
      );
      if (state.retiredHandoff) {
        const earlier = await reconcileRetiredDispatchHandoff(
          state.retiredHandoff,
          readReceipt,
          true,
          store
        );
        if (earlier?.status === "sent") return earlier;
        if (earlier)
          throw new Error(`Dispatch history does not prove the saved ${subject} is absent`);
      }
      const receipt = await readReceipt(attempt);
      if (receipt) {
        await attempt.recordConfirmed();
        return { status: "sent", receipt, endpoint };
      }
      if (receipt !== "" || attempt.confirmed || attempt.committed || attempt.refusal)
        throw new Error(`Dispatch history does not prove the saved ${subject} is absent`);

      await store.withFile(
        true,
        (file) =>
          appendDispatchCreateSupersession(
            file,
            { origin, path, key: logicalKey },
            {
              type: "dispatch_create_superseded",
              previousPaths,
              previousPath: state.path,
              previousKey: key,
              previousEndpoint: endpoint,
              at: Date.now(),
              next: unkeyed
                ? { ...successor, body: preparedBody, session, login, keyed: false }
                : { ...successor, body: preparedBody, session, login, requestKey: randomUUID() },
            },
            store
          ),
        createJournalPath(store)
      );
      return { status: "prepared", next: successor };
    },
    store
  );
}

export async function recoverDispatchCreate(
  wirePath: string,
  logicalKey: string,
  body: CreateBody,
  recovery: DispatchCreateRecovery,
  store: DispatchCreateStore
): Promise<RecoveredCreate> {
  const path = canonicalDispatchCreatePath(wirePath);
  if (!isDispatchCreatePath(path) || !logicalKey)
    throw new Error("Invalid Dispatch create path or key");
  const { cutover, post, login, postUnkeyedArtifact, verifySession } = recovery;
  const unkeyed = recovery.keyed === false;
  const kind = createBodyKind(body);
  if ((unkeyed && post) || (!unkeyed && postUnkeyedArtifact)) {
    throw new Error("The Dispatch create transport does not match its request key mode");
  }
  const hasTransport = post !== undefined || postUnkeyedArtifact !== undefined;
  const final = isFinalCreatePath(path);
  if (final && hasTransport && !isDispatchCreateLogin(login))
    throw new Error("A verified Dispatch create login is required");
  if (final && hasTransport && !verifySession)
    throw new Error("Dispatch writer session verification is required");
  const previousPaths = cutover ? cutoverPaths(path, cutover.previousPaths) : [];
  if (final && (recovery.initialEndpoint || recovery.replacementEndpoint)) {
    throw new Error("Invalid override of the final Dispatch create path");
  }
  const origin = process.env.DISPATCH_URL ?? "";

  async function load(
    key: string,
    request = body,
    endpoint?: string,
    refreshUnstartedComment = false,
    requestPath = path,
    session?: string
  ) {
    const attempt = await dispatchCreateAttempt(
      requestPath,
      key,
      request,
      endpoint ?? (requestPath === path ? wirePath : requestPath),
      refreshUnstartedComment,
      unkeyed ? { login, keyed: false, session } : login,
      store
    );
    if (
      "name" in body &&
      (attempt.body.name !== body.name || attempt.body.content !== body.content)
    )
      throw new Error(`The document differs from the saved Dispatch create request ${key}`);
    if (attempt.refusal) throw new DispatchCreateRefused(attempt.refusal);
    return attempt;
  }

  async function readReceipt(
    attempt: DispatchCreateAttempt,
    detail = "The saved receipt could not be read",
    allowSameKeyReplay = false
  ) {
    const receipt = await recovery.readReceipt(attempt);
    if (receipt) {
      await attempt.recordConfirmed();
      return { status: "sent", receipt, endpoint: attempt.endpoint } as const;
    }
    const committed = attempt.committed || attempt.confirmed;
    if (receipt === null && !committed && allowSameKeyReplay)
      return { status: "unreadable" } as const;
    if (committed || receipt === null) {
      if (!committed) await attempt.recordUnknown();
      return { status: "unknown", committed, detail, endpoint: attempt.endpoint } as const;
    }
    return { status: "missing" } as const;
  }

  async function readSessionHistory(attempts: readonly DispatchCreateAttempt[], detail?: string) {
    let unknown: Extract<RecoveredCreate, { status: "unknown" }> | undefined;
    for (const attempt of attempts) {
      if (attempt.confirmed && !recovery.readConfirmed) return { status: "confirmed" } as const;
      const found = await readReceipt(attempt, detail);
      if (found.status === "sent") return found;
      if (found.status === "unknown" && (!unknown || found.committed)) unknown = found;
    }
    return unknown;
  }

  async function runSessionArtifact(
    saved: Awaited<ReturnType<typeof savedDispatchCreateAttempts>>
  ): Promise<RecoveredCreate> {
    const keys = savedDispatchCreateKeys(path, logicalKey, saved);
    const latest = keys.at(-1) ?? logicalKey;
    const state = saved?.get(latest);
    const started = new Map<string, DispatchCreateAttempt>();
    for (const key of keys) {
      const previous = saved?.get(key);
      if (previous?.firstPostAt !== undefined || previous?.confirmed) {
        started.set(key, await load(key, body, undefined, false, previous.path));
      }
    }
    const found = await readSessionHistory([...started.values()]);
    if (found) return found;
    if (!postUnkeyedArtifact || recovery.reconcileOnly) {
      return {
        status: "pending",
        detail: started.size ? "The saved create is absent" : "The saved create has not started",
      };
    }

    const proposed: Record<string, unknown> = body;
    const actor = asObject(proposed.actor);
    const writer = (actor?.kind === "session" && stringField(actor, "id")) || proxySession();
    const previous = started.get(latest);
    const attemptId =
      previous && (previous.actor.id !== writer || previous.login !== login)
        ? replacementDispatchCreateKey(path, latest)
        : latest;
    if (
      attemptId !== logicalKey &&
      !started.has(attemptId) &&
      recovery.reserveReplacement?.() === false
    )
      return { status: "pending", detail: "The report resend is queued for a later wake" };

    await verifySession?.(writer);
    const request = (state?.request?.body as CreateBody | undefined) ?? body;
    const attempt = await load(attemptId, request, undefined, false, path, writer);
    const { key: _key, ...artifact } = attempt;
    const { command } = await postUnkeyedArtifact(artifact);
    if (command.dispatchRefusal) throw new DispatchDestinationRefused(command.dispatchRefusal);
    const committedUpload = kind === "artifact" && !command.timedOut && command.code === 0;
    if (committedUpload) await attempt.recordCommitted();

    const current = await load(attemptId, request, undefined, false, path);
    started.delete(attemptId);
    // A precondition conflict can mean that a previous writer committed after the first read.
    const candidates: DispatchCreateAttempt[] = [];
    if (current.started || current.confirmed) candidates.push(current);
    if (!committedUpload) candidates.push(...started.values());
    const detail = "The session artifact command requires history";
    return (await readSessionHistory(candidates, detail)) ?? { status: "pending", detail };
  }

  async function run(): Promise<RecoveredCreate> {
    const saved = await savedDispatchCreateAttempts(
      path,
      cutover && { logicalKey, previousPaths },
      store
    );
    const resumeKey = savedDispatchCreateResumeKey(path, logicalKey, saved);
    const state = saved?.get(resumeKey);
    const supersededBy = saved?.get(logicalKey)?.supersededBy ?? state?.supersededBy;
    if (supersededBy) return { status: "superseded", next: supersededBy };
    if (state?.supersededBeforeExpiry && state.firstPostAt === undefined) {
      const prior = await loadDispatchCreatePredecessor(state.supersededBeforeExpiry, store);
      if (prior.confirmed && !recovery.readConfirmed) return { status: "confirmed" };
      const found = await readReceipt(prior);
      if (found.status === "sent" || found.status === "unknown") return found;
      if (!prior.expired)
        return { status: "pending", detail: "The previous final Dispatch key has not expired" };
    }
    if (unkeyed) {
      if (state?.retiredHandoff && !state.confirmed && !state.committed && !state.refusal) {
        const earlier = await reconcileRetiredDispatchHandoff(
          state.retiredHandoff,
          recovery.readReceipt,
          recovery.readConfirmed ?? false,
          store
        );
        if (earlier) return earlier;
      }
      return runSessionArtifact(saved);
    }
    let requestPath = state?.path ?? path;
    let newHandoff = false;
    const initial = state?.firstPostAt === undefined && !state?.confirmed;
    if (initial && (!final || !hasTransport || recovery.reconcileOnly))
      return { status: "pending", detail: "The saved create has not started" };
    let attemptId = resumeKey;
    let attempt = await load(resumeKey, body, undefined, false, requestPath);
    for (;;) {
      if (attempt.confirmed && !recovery.readConfirmed) return { status: "confirmed" };
      const startingHandoff = attempt.handoffFrom !== undefined && !attempt.handoffStarted;
      if (attempt.retiredHandoff && !attempt.committed) {
        const earlier = await reconcileRetiredDispatchHandoff(
          attempt.retiredHandoff,
          recovery.readReceipt,
          recovery.readConfirmed ?? false,
          store
        );
        if (earlier) return earlier;
      }
      if (
        (attempt.started || attempt.confirmed) &&
        !(newHandoff && kind !== "approval" && attempt.replayable)
      ) {
        const allowSameKeyReplay =
          final &&
          hasTransport &&
          kind !== "approval" &&
          !attempt.keyHeld &&
          !attempt.askInFlight &&
          attempt.replayable &&
          attempt.login !== undefined &&
          attempt.login === login;
        const found = await readReceipt(attempt, undefined, allowSameKeyReplay);
        if (found.status !== "missing" && found.status !== "unreadable") return found;
        if (attempt.askInFlight)
          return { status: "pending", detail: "Dispatch is still processing the ask" };
        if (!hasTransport) return { status: "pending", detail: "The saved create is absent" };
        if (
          found.status === "missing" &&
          (attempt.expired || (attempt.keyHeld && attempt.handoffFrom && attempt.login === login))
        ) {
          if (!final || recovery.reconcileOnly) {
            await attempt.recordUnknown();
            return {
              status: "unknown",
              committed: false,
              detail: attempt.keyHeld
                ? "The held Dispatch key requires history"
                : "The Dispatch key has expired",
              endpoint: attempt.endpoint,
            };
          }
          const key = replacementDispatchCreateKey(path, attemptId);
          const request =
            requestPath !== path && cutover
              ? cutover.finalBody(attempt)
              : (attempt.body as CreateBody);
          if (requestPath !== path)
            assertHandoffScope(attempt.endpoint, attempt.body, path, request);
          attempt = await load(key, request);
          attemptId = key;
          requestPath = path;
        } else if (attempt.keyHeld) {
          return { status: "pending", detail: "Dispatch still holds the saved create key" };
        } else if (final && (attempt.login === undefined || attempt.login !== login)) {
          await attempt.recordUnknown();
          return {
            status: "unknown",
            committed: false,
            detail:
              attempt.login === undefined
                ? "The saved Dispatch create has no proved login"
                : "The Dispatch create login differs from the saved login",
            endpoint: attempt.endpoint,
          };
        } else if (!attempt.replayable) {
          return {
            status: "pending",
            detail: "The Dispatch key is still within its retention period",
          };
        }
      }
      newHandoff = false;
      if (!hasTransport || (kind === "approval" && !final))
        return { status: "pending", detail: "The saved create cannot be sent on this route" };
      if (startingHandoff && attempt.handoffFrom && recovery.reconcileOnly)
        return {
          status: "pending",
          detail: "The retired Dispatch create is only being reconciled",
        };
      if (
        attemptId !== logicalKey &&
        !attempt.started &&
        recovery.reserveReplacement?.() === false
      ) {
        return { status: "pending", detail: "The report resend is queued for a later wake" };
      }

      const send = async (current: DispatchCreateAttempt) => {
        await verifySession?.(current.actor.id);
        if (!post) throw new Error("Missing Dispatch create transport");
        const result = await post(current);
        if ("dispatchRefusal" in result && result.dispatchRefusal)
          throw new Error(result.dispatchRefusal.reason);
        return decodeDispatchCreateOutcome(result);
      };
      const outcome = await send(attempt);
      if (
        outcome.status === "route_ended" &&
        cutover &&
        login &&
        requestPath !== path &&
        matchesRetiredCreateRoute(attempt.endpoint, outcome.code)
      ) {
        const finalBody = cutover.finalBody(attempt);
        const handoff = {
          type: "dispatch_create_handoff",
          previousPath: requestPath,
          previousEndpoint: attempt.endpoint,
          status: outcome.httpStatus,
          code: outcome.code,
          login,
          requestKey: attempt.key,
          body: finalBody,
        } as const;
        await store.withFile(
          true,
          (file) =>
            appendDispatchCreateHandoff(file, { origin, path, key: attemptId }, handoff, store),
          createJournalPath(store)
        );
        requestPath = path;
        newHandoff = true;
        attempt = await load(attemptId, finalBody);
        continue;
      }
      if (outcome.status === "key_held") {
        attempt = await load(attemptId, attempt.body as CreateBody, undefined, false, requestPath);
        if (!attempt.started) throw new Error("Missing durable Dispatch create start for held key");
        await attempt.recordKeyHeld();
        attempt = await load(attemptId, attempt.body as CreateBody, undefined, false, requestPath);
        continue;
      }
      if (outcome.status === "refused" || outcome.status === "route_ended") {
        await attempt.recordRefusal(outcome.code);
        throw new DispatchCreateRefused(outcome.code);
      }
      if (outcome.status === "in_flight") {
        if (path !== finalDispatchAskPath)
          return { status: "pending", detail: "Dispatch is still processing the create" };
        await attempt.recordAskInFlight();
        attempt = await load(attemptId, attempt.body as CreateBody, undefined, false, requestPath);
        continue;
      }
      if (
        outcome.status === "created" ||
        outcome.status === "replayed" ||
        outcome.status === "committed_no_receipt"
      ) {
        await attempt.recordCommitted();
        if ("receipt" in outcome) {
          const receipt =
            recovery.directReceipt?.(outcome.receipt, attempt) ??
            (path === finalDispatchAskPath ? stringField(outcome.receipt, "id") : "");
          if (receipt) return { status: "sent", receipt, endpoint: attempt.endpoint };
        }
      }

      const current = await load(
        attemptId,
        attempt.body as CreateBody,
        undefined,
        false,
        requestPath
      );
      if (current.confirmed && !recovery.readConfirmed) return { status: "confirmed" };
      const detail =
        outcome.status === "uncertain" ? outcome.detail : "Dispatch returned no matching receipt";
      if (current.started || current.confirmed) {
        const found = await readReceipt(current, detail);
        if (found.status === "sent" || found.status === "unknown") return found;
      }
      return { status: "pending", detail };
    }
  }

  return withDispatchCreateLocks(
    [path, ...previousPaths].map((route) => [route, logicalKey]),
    run,
    store
  );
}
