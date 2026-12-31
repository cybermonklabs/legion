import { createHash } from "node:crypto";
import { existsSync } from "node:fs";
import {
  attemptsByKey,
  type CreateBody,
  type CreateObservation,
  createBodyKind,
} from "./dispatch-create-journal.ts";
import { DispatchCreateRefused } from "./dispatch-create-outcome.ts";
import { runReportPath, withRunReport } from "./run-report-file.ts";

const replayWindowMs = 23 * 60 * 60_000;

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
  key: string;
  body: Record<string, unknown>;
  session: string;
  firstPostAt: number;
  replayable: boolean;
  committed: boolean;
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

export async function pendingDispatchCreates(path: string): Promise<PendingDispatchCreate[]> {
  const origin = process.env.DISPATCH_URL ?? "";
  const journal = `${runReportPath()}.dispatch-creates.jsonl`;
  if (!existsSync(journal)) return [];
  return withRunReport(
    true,
    async (file) => {
      const pending: PendingDispatchCreate[] = [];
      for (const [
        key,
        { request, firstPostAt, refusal, confirmed, committed },
      ] of await attemptsByKey(file, origin, path)) {
        if (request && firstPostAt !== undefined && !refusal && !confirmed) {
          pending.push({
            key,
            body: request.body,
            session: request.session,
            firstPostAt,
            replayable: isDispatchCreateReplayable(firstPostAt),
            committed: committed ?? false,
          });
        }
      }
      return pending;
    },
    journal
  );
}

export async function dispatchCreateAttempt(path: string, key: string, proposed: CreateBody) {
  const origin = process.env.DISPATCH_URL ?? "";
  const journal = `${runReportPath()}.dispatch-creates.jsonl`;
  const identity = { origin, path, key };
  async function read() {
    return withRunReport(
      true,
      async (file) => {
        const state = (await attemptsByKey(file, origin, path)).get(key);
        const session = state?.request?.session ?? proxySession();
        const body: Record<string, unknown> = state?.request?.body ?? proposed;
        const expected = createBodyKind(proposed);
        if (!expected || createBodyKind(body) !== expected) {
          throw new Error("Invalid saved Dispatch create request");
        }
        if (!state?.request) {
          await file.writeFile(
            `${JSON.stringify({ type: "dispatch_create_attempt", ...identity, session, body })}\n`
          );
          await file.sync();
        }
        return {
          session,
          body,
          firstPostAt: state?.firstPostAt,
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
    body: saved.body,
    actor: { kind: "session" as const, id: saved.session },
    started: saved.firstPostAt !== undefined,
    replayable: isDispatchCreateReplayable(saved.firstPostAt),
    refusal: saved.refusal,
    committed: saved.committed,
    confirmed: saved.confirmed,
    async hasPost() {
      return (await read()).firstPostAt !== undefined;
    },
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
            if (!isDispatchCreateReplayable(state.firstPostAt)) {
              throw new Error("The Dispatch create replay window has expired");
            }
          } else {
            await file.writeFile(
              `${JSON.stringify({ type: "dispatch_create_started", ...identity, at: Date.now() })}\n`
            );
            await file.sync();
          }
        },
        journal
      );
    },
    recordRefusal: (code: string) => recordOutcome({ type: "dispatch_create_refused", code }),
    recordCommitted: () => recordOutcome({ type: "dispatch_create_committed" }),
    recordConfirmed: () => recordOutcome({ type: "dispatch_create_confirmed" }),
  };
}
