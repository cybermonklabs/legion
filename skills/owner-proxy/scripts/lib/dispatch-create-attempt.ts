import { createHash } from "node:crypto";
import { existsSync } from "node:fs";
import type { CommandResult } from "./commands.ts";
import {
  attemptsByKey,
  type CreateBody,
  type CreateObservation,
  createBodyKind,
  priorReportArtifactCreates,
  replacementDispatchCreateKey,
  savedDispatchCreateKeys,
} from "./dispatch-create-journal.ts";
import { DispatchCreateRefused, decodeDispatchCreateOutcome } from "./dispatch-create-outcome.ts";
import { stringField } from "./json.ts";
import { runReportPath, withRunReport } from "./run-report-file.ts";

// Dispatch retains request keys for at least 24 hours. Stop replays one hour earlier.
const keyRetentionMs = 24 * 60 * 60_000;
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

export interface PendingDispatchCreate {
  logicalKey: string;
  body: Record<string, unknown>;
  firstPostAt: number;
}

export function withDispatchCreateLock<T>(
  path: string,
  key: string,
  run: () => Promise<T>
): Promise<T> {
  const identity = JSON.stringify([process.env.DISPATCH_URL ?? "", path, key]);
  const digest = createHash("sha256").update(identity).digest("hex");
  return withRunReport(false, run, `${runReportPath()}.dispatch-create-locks/${digest}`);
}

function createJournalPath() {
  return `${runReportPath()}.dispatch-creates.jsonl`;
}

export async function savedDispatchCreateAttempts(path: string) {
  const journal = createJournalPath();
  if (!existsSync(journal)) return;
  const origin = process.env.DISPATCH_URL ?? "";
  return withRunReport(true, (file) => attemptsByKey(file, origin, path), journal);
}

export async function priorReportArtifactAttempts(issue: string, entryName: string) {
  const journal = createJournalPath();
  if (!existsSync(journal)) return [];
  const origin = process.env.DISPATCH_URL ?? "";
  return withRunReport(
    true,
    (file) => priorReportArtifactCreates(file, origin, issue, entryName),
    journal
  );
}

export async function pendingDispatchCreates(path: string): Promise<PendingDispatchCreate[]> {
  const attempts = await savedDispatchCreateAttempts(path);
  if (!attempts) return [];
  const replacements = new Set(
    [...attempts.keys()].map((key) => replacementDispatchCreateKey(path, key))
  );
  const pending: PendingDispatchCreate[] = [];
  for (const logicalKey of attempts.keys()) {
    if (replacements.has(logicalKey)) continue;
    const keys = savedDispatchCreateKeys(path, logicalKey, attempts);
    let key = keys.at(-1) ?? logicalKey;
    if (attempts.get(key)?.firstPostAt === undefined) key = keys.at(-2) ?? key;
    const state = attempts.get(key);
    if (!state?.request || state.firstPostAt === undefined || state.refusal || state.confirmed)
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
  started: boolean;
  replayable: boolean;
  expired: boolean;
  refusal?: string;
  committed: boolean;
  confirmed: boolean;
  beforeSpawn(): Promise<void>;
  recordRefusal(code: string): Promise<void>;
  recordCommitted(): Promise<void>;
  recordConfirmed(): Promise<void>;
  recordUnknown(): Promise<void>;
}

export async function dispatchCreateAttempt(
  path: string,
  key: string,
  proposed: CreateBody,
  endpoint = path,
  refreshUnstartedComment = false
): Promise<DispatchCreateAttempt> {
  const origin = process.env.DISPATCH_URL ?? "";
  const journal = createJournalPath();
  const identity = { origin, path, key };
  async function read() {
    return withRunReport(
      true,
      async (file) => {
        const state = (await attemptsByKey(file, origin, path)).get(key);
        const session = state?.request?.session ?? proxySession();
        const replan =
          refreshUnstartedComment &&
          state?.firstPostAt === undefined &&
          state?.request &&
          "body" in proposed &&
          typeof state.request.body.body === "string" &&
          state.request.body.body !== proposed.body;
        const body: Record<string, unknown> = replan
          ? proposed
          : (state?.request?.body ?? proposed);
        const expected = createBodyKind(proposed);
        if (!expected || createBodyKind(body) !== expected) {
          throw new Error("Invalid saved Dispatch create request");
        }
        if (!state?.request || replan) {
          const type = replan ? "dispatch_create_replanned" : "dispatch_create_attempt";
          await file.writeFile(`${JSON.stringify({ type, ...identity, session, body })}\n`);
          await file.sync();
        }
        return {
          session,
          body,
          firstPostAt: state?.firstPostAt,
          endpoint: state?.firstPostAt === undefined ? endpoint : (state.endpoint ?? path),
          refusal: state?.refusal,
          committed: state?.committed ?? false,
          confirmed: state?.confirmed ?? false,
        };
      },
      journal
    );
  }
  async function recordOutcome(record: CreateObservation): Promise<void> {
    await withRunReport(
      true,
      async (file) => {
        const state = (await attemptsByKey(file, origin, path)).get(key);
        if (state?.confirmed) return;
        if (record.type !== "dispatch_create_confirmed" && (state?.refusal || state?.committed))
          return;
        if (record.type === "dispatch_create_unknown" && state?.unknown) return;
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
  return {
    key,
    endpoint: saved.endpoint,
    body: saved.body,
    actor: { kind: "session" as const, id: saved.session },
    started: saved.firstPostAt !== undefined,
    replayable: isDispatchCreateReplayable(saved.firstPostAt),
    expired: saved.firstPostAt !== undefined && Date.now() - saved.firstPostAt >= keyRetentionMs,
    refusal: saved.refusal,
    committed: saved.committed,
    confirmed: saved.confirmed,
    async beforeSpawn() {
      await withRunReport(
        true,
        async (file) => {
          const state = (await attemptsByKey(file, origin, path)).get(key);
          if (state?.confirmed) throw new Error("The Dispatch create was already confirmed");
          if (state?.committed)
            throw new Error("Dispatch already committed the create without a receipt");
          if (state?.refusal) throw new DispatchCreateRefused(state.refusal);
          if (!state?.request) throw new Error("Missing saved Dispatch create request");
          if (state.firstPostAt !== undefined) {
            if ((state.endpoint ?? path) !== saved.endpoint) {
              throw new Error("The Dispatch create endpoint changed before its replay");
            }
            if (!isDispatchCreateReplayable(state.firstPostAt)) {
              throw new Error("The Dispatch create replay window has expired");
            }
          } else {
            const record = {
              type: "dispatch_create_started",
              ...identity,
              at: Date.now(),
              ...(saved.endpoint !== path && { endpoint: saved.endpoint }),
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
    recordConfirmed: () => recordOutcome({ type: "dispatch_create_confirmed" }),
    recordUnknown: () => recordOutcome({ type: "dispatch_create_unknown" }),
  };
}

interface DispatchCreateRecovery {
  readReceipt(attempt: DispatchCreateAttempt): Promise<string | null>;
  post?(attempt: DispatchCreateAttempt): Promise<CommandResult>;
  directReceipt?(receipt: unknown, attempt: DispatchCreateAttempt): string;
  readConfirmed?: boolean;
  initialEndpoint?: string;
  prepareInitial?(endpoint: string): Promise<CreateBody>;
  reconcileOnly?: boolean;
  reserveReplacement?(): boolean;
  replacementEndpoint?: string;
  prepareReplacement?(endpoint: string): Promise<CreateBody>;
}

type RecoveredCreate =
  | { status: "confirmed" }
  | { status: "sent"; receipt: string; endpoint: string }
  | { status: "unknown"; committed: boolean; detail: string; endpoint: string }
  | { status: "pending"; detail: string };

export function recoverDispatchCreate(
  path: string,
  logicalKey: string,
  body: CreateBody,
  recovery: DispatchCreateRecovery
): Promise<RecoveredCreate> {
  async function load(
    key: string,
    request = body,
    endpoint?: string,
    refreshUnstartedComment = false
  ) {
    const attempt = await dispatchCreateAttempt(
      path,
      key,
      request,
      endpoint,
      refreshUnstartedComment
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
    detail = "The saved receipt could not be read"
  ) {
    const receipt = await recovery.readReceipt(attempt);
    if (receipt) {
      await attempt.recordConfirmed();
      return { status: "sent", receipt, endpoint: attempt.endpoint } as const;
    }
    const committed = attempt.committed || attempt.confirmed;
    if (committed || receipt === null) {
      if (!committed) await attempt.recordUnknown();
      return { status: "unknown", committed, detail, endpoint: attempt.endpoint } as const;
    }
    return { status: "missing" } as const;
  }

  return withDispatchCreateLock(path, logicalKey, async () => {
    const { post } = recovery;
    const saved = await savedDispatchCreateAttempts(path);
    const keys = savedDispatchCreateKeys(path, logicalKey, saved);
    const latest = keys.at(-1) ?? logicalKey;
    // A replacement saved before a wake ran out of room must still check the old request.
    const previous = saved?.get(latest)?.firstPostAt === undefined ? keys.at(-2) : undefined;
    const resumeKey = previous ?? latest;
    const state = saved?.get(resumeKey);
    const initial =
      resumeKey === logicalKey && state?.firstPostAt === undefined && !state?.confirmed;
    if (initial && recovery.reconcileOnly)
      return { status: "pending", detail: "The saved create has not started" };
    const initialEndpoint = initial ? (recovery.initialEndpoint ?? path) : undefined;
    const proposed =
      post && initialEndpoint && recovery.prepareInitial
        ? await recovery.prepareInitial(initialEndpoint)
        : body;
    let attempt = await load(
      resumeKey,
      proposed,
      initialEndpoint,
      initial && (recovery.initialEndpoint !== undefined || recovery.prepareInitial !== undefined)
    );
    let replacementReserved = false;
    if (attempt.confirmed && !recovery.readConfirmed) return { status: "confirmed" };
    if (attempt.started || attempt.confirmed) {
      const found = await readReceipt(attempt);
      if (found.status !== "missing") return found;
      if (!post) return { status: "pending", detail: "The saved create is absent" };
      if (attempt.expired) {
        if (recovery.reconcileOnly) {
          await attempt.recordUnknown();
          return {
            status: "unknown",
            committed: false,
            detail: "The Dispatch key has expired",
            endpoint: attempt.endpoint,
          };
        }
        const endpoint = recovery.replacementEndpoint ?? path;
        const key = replacementDispatchCreateKey(path, attempt.key);
        if (recovery.prepareReplacement && saved?.get(key)?.firstPostAt === undefined) {
          if (recovery.reserveReplacement?.() === false)
            return { status: "pending", detail: "The report resend is queued for a later wake" };
          const request = await recovery.prepareReplacement(endpoint);
          attempt = await load(key, request, endpoint, true);
          replacementReserved = true;
        } else {
          const request = "body" in body ? { body: stringField(attempt.body, "body") } : body;
          attempt = await load(key, request, endpoint);
        }
      } else if (!attempt.replayable) {
        return {
          status: "pending",
          detail: "The Dispatch key is still within its retention period",
        };
      }
    }
    if (!post) return { status: "pending", detail: "The saved create has not started" };
    if (
      attempt.key !== logicalKey &&
      !attempt.started &&
      !replacementReserved &&
      recovery.reserveReplacement?.() === false
    ) {
      return { status: "pending", detail: "The report resend is queued for a later wake" };
    }

    const result = await post(attempt);
    if (result.dispatchRefusal) throw new Error(result.dispatchRefusal.reason);
    const outcome = decodeDispatchCreateOutcome(result);
    if (outcome.status === "refused") {
      await attempt.recordRefusal(outcome.code);
      throw new DispatchCreateRefused(outcome.code);
    }
    if (outcome.status === "in_flight")
      return { status: "pending", detail: "Dispatch is still processing the create" };
    if (
      outcome.status === "created" ||
      outcome.status === "replayed" ||
      outcome.status === "committed_no_receipt"
    ) {
      await attempt.recordCommitted();
      if ("receipt" in outcome) {
        const receipt = recovery.directReceipt?.(outcome.receipt, attempt);
        if (receipt) return { status: "sent", receipt, endpoint: attempt.endpoint };
      }
    }

    const current = await load(attempt.key);
    if (current.confirmed && !recovery.readConfirmed) return { status: "confirmed" };
    const detail =
      outcome.status === "uncertain" ? outcome.detail : "Dispatch returned no matching receipt";
    if (current.started || current.confirmed) {
      const found = await readReceipt(current, detail);
      if (found.status !== "missing") return found;
    }
    return { status: "pending", detail };
  });
}
