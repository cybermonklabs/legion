import { expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { hashVerdict, newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { firstJudgeEntry } from "../../../skills/owner-proxy/scripts/lib/judge-records.ts";
import type { JudgeJob, JudgeWork } from "../../../skills/owner-proxy/scripts/lib/judge-work.ts";
import {
  createLedger,
  LedgerConflictError,
} from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { fileBackend } from "../../../skills/owner-proxy/scripts/lib/ledger-file.ts";

const arrived = "2026-01-02T00:00:00.000Z";
const same = "2026-01-02T00:00:00.000001Z";
const next = "2026-01-02T00:00:00.000002Z";
const day = "2026-01-02";
const recorded = "2026-01-02T01:00:00.000001Z";
const laterRecorded = "2026-01-02T01:00:01.000Z";
type RequestCase = Pick<JudgeWork, "kind" | "revision"> & {
  label: string;
  oppositeIds: boolean;
  renewedAt: string;
  oldRequest: Pick<JudgeWork, "revision_arrived" | "request_seq">;
  newRequest: Pick<JudgeWork, "revision_arrived" | "request_seq">;
};

const cases = [
  {
    kind: "questions",
    label: "a question re-ask",
    oppositeIds: false,
    renewedAt: laterRecorded,
    revision: null,
    oldRequest: { revision_arrived: same },
    newRequest: { revision_arrived: next },
  },
  {
    kind: "approvals",
    label: "an approval hand-back",
    oppositeIds: false,
    renewedAt: laterRecorded,
    revision: { documents: [{ artifact_id: "01222222-1111-4222-8333-555555555555", version: 2 }] },
    oldRequest: { revision_arrived: same, request_seq: 41 },
    newRequest: { revision_arrived: same, request_seq: 42 },
  },
  {
    kind: "questions",
    label: "a question re-ask recorded in the same millisecond",
    oppositeIds: true,
    renewedAt: "2026-01-02T01:00:00.000002Z",
    revision: null,
    oldRequest: { revision_arrived: same },
    newRequest: { revision_arrived: next },
  },
  {
    kind: "approvals",
    label: "an approval hand-back with the same recorded timestamp",
    oppositeIds: true,
    renewedAt: recorded,
    revision: { documents: [{ artifact_id: "01222222-1111-4222-8333-555555555555", version: 2 }] },
    oldRequest: { revision_arrived: same, request_seq: 41 },
    newRequest: { revision_arrived: same, request_seq: 42 },
  },
] satisfies RequestCase[];

test.each(cases)(
  "the old verdict loses compare-and-set to $label",
  async ({ kind, revision, oldRequest, newRequest, oppositeIds, renewedAt }) => {
    const directory = await mkdtemp(join(tmpdir(), "owner-proxy-judge-cas-"));
    try {
      const ref = join(directory, "ledger.md");
      const backend = fileBackend(ref);
      const ledger = createLedger(backend);
      const session = crypto.randomUUID();
      const item = "dispatch://LAB-42/ask/01222222-1111-4222-8333-444444444444";
      const fields = {
        kind,
        item,
        project: "LAB",
        revision,
        arrived,
        mode: "shadow",
        free_at: null,
      } as const;
      const old = await ledger.append(
        newEntry({
          ...fields,
          ...oldRequest,
          type: "judging",
          state: "judging",
          actor: session,
          session,
          judge_session: session,
          started: recorded,
          ...(oppositeIds && { id: "01ARZ3NDEKTSV4RRFFQ69G5FAZ" }),
          at: recorded,
        })
      );
      const renewed = newEntry({
        ...fields,
        ...newRequest,
        type: "found",
        state: "waiting",
        actor: "fixture-parent",
        session: "fixture-parent",
        ...(oppositeIds && { id: "01ARZ3NDEKTSV4RRFFQ69G5FAY" }),
        at: renewedAt,
      });
      const job: JudgeJob = {
        work: { ...fields, ...oldRequest, entry_id: old.id },
        session,
        configPath: join(directory, "config.yaml"),
        ledger: ref,
        checkout: directory,
        started: recorded,
        standalone: false,
      };
      const verdict = { verdict: "hold" as const, hold_reason: "credential", evidence: [] };
      const candidate = firstJudgeEntry(
        job,
        { verdict, hash: hashVerdict(verdict), at: recorded },
        undefined,
        ""
      );

      const insertStatuses: string[] = [];
      const oldWorker = createLedger({
        ...backend,
        async insert(snapshot, selectedDay, section, rendered) {
          expect(selectedDay).toBe(day);
          if (insertStatuses.length === 0) {
            expect(await ledger.readDays(day, day)).toEqual([old]);
            await ledger.append(renewed);
          }
          const result = await backend.insert(snapshot, selectedDay, section, rendered);
          insertStatuses.push(result.status);
          return result;
        },
      });
      await expect(
        oldWorker.append(candidate, { ifLatest: old.id, ifRunning: true })
      ).rejects.toBeInstanceOf(LedgerConflictError);
      expect(insertStatuses).toEqual(["stale"]);
      expect(await ledger.readDays(day, day)).toEqual([old, renewed]);

      const newSession = crypto.randomUUID();
      const newClaimAt = "2026-01-02T01:00:02.000Z";
      const nextClaim = newEntry({
        ...fields,
        ...newRequest,
        type: "judging",
        state: "judging",
        actor: newSession,
        session: newSession,
        judge_session: newSession,
        started: newClaimAt,
        at: newClaimAt,
      });
      expect(await ledger.append(nextClaim, { ifLatest: renewed.id })).toEqual(nextClaim);
      expect(await ledger.readDays(day, day)).toEqual([old, renewed, nextClaim]);
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  }
);
