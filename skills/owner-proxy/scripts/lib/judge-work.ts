import type { Mode } from "./config.ts";
import { type ProxyEntry, utcTime } from "./entry.ts";
import { asObject } from "./json.ts";
import type { Revision } from "./judge-packet.ts";
import type { JudgeReplayGuidance } from "./judge-spec-guidance.ts";
import { sameRequestInstance } from "./request-binding.ts";

export { stopIsCurrent } from "./ledger.ts";

export const JUDGE_TIMEOUT_MS = 20 * 60_000;

export type JudgeKind = "approvals" | "questions" | "code_owner_reviews" | "deployments";

export interface JudgeWork {
  kind: JudgeKind;
  item: string;
  entry_id: string | null;
  revision: Revision;
  arrived: string;
  revision_arrived?: string;
  request_seq?: number;
  free_at: string | null;
  project: string;
  mode: Exclude<Mode, "off">;
  slot?: number;
  packetDir?: string;
}

export interface JudgeJob {
  work: JudgeWork;
  session: string;
  configPath: string;
  ledger: string;
  checkout: string;
  started: string;
  standalone: boolean;
  standaloneLedgerBase?: string;
  replayGuidance?: JudgeReplayGuidance;
}

export function readWork(value: unknown): JudgeWork {
  const raw = asObject(value);
  if (
    !raw ||
    (raw.kind !== "approvals" &&
      raw.kind !== "questions" &&
      raw.kind !== "code_owner_reviews" &&
      raw.kind !== "deployments")
  ) {
    throw new Error("The item has no supported judge kind");
  }
  const { kind, item, entry_id, revision, arrived, free_at, project, mode, slot, packetDir } = raw;
  const requestSeq = raw.request_seq;
  if (
    typeof item !== "string" ||
    typeof project !== "string" ||
    !project ||
    (entry_id !== null && (typeof entry_id !== "string" || !entry_id)) ||
    (revision !== null &&
      typeof revision !== "string" &&
      typeof revision !== "number" &&
      !asObject(revision)) ||
    (mode !== "shadow" && mode !== "decide") ||
    (requestSeq !== undefined &&
      (typeof requestSeq !== "number" || !Number.isSafeInteger(requestSeq) || requestSeq < 1)) ||
    (packetDir !== undefined && (typeof packetDir !== "string" || !packetDir)) ||
    (slot !== undefined && (typeof slot !== "number" || !Number.isSafeInteger(slot) || slot < 0))
  ) {
    throw new Error("The judge work item has an invalid identity, revision, mode or slot");
  }
  if (kind === "code_owner_reviews" || kind === "deployments") {
    const url = URL.parse(item);
    const expected =
      kind === "deployments"
        ? /^\/[^/]+\/[^/]+\/actions\/runs\/\d+$/
        : /^\/[^/]+\/[^/]+\/pull\/\d+$/;
    if (url?.origin !== "https://github.com" || !expected.test(url.pathname)) {
      throw new Error("A GitHub judge needs a source URL");
    }
  }
  return {
    kind,
    item,
    entry_id,
    revision: revision as Revision,
    project,
    mode,
    arrived: utcTime(arrived, "arrived"),
    ...(raw.revision_arrived === undefined
      ? {}
      : { revision_arrived: utcTime(raw.revision_arrived, "revision_arrived") }),
    ...(typeof requestSeq === "number" ? { request_seq: requestSeq } : {}),
    free_at: free_at === null ? null : utcTime(free_at, "free_at"),
    ...(slot === undefined ? {} : { slot }),
    ...(typeof packetDir === "string" ? { packetDir } : {}),
  };
}

export function matchesWork(entry: ProxyEntry, work: JudgeWork) {
  return sameRequestInstance(entry, work);
}

export function judgeFields(job: JudgeJob): Record<string, unknown> {
  const { kind, item, revision, project, mode, arrived, free_at, slot } = job.work;
  return {
    kind,
    item,
    revision,
    project,
    mode,
    arrived,
    revision_arrived: job.work.revision_arrived,
    request_seq: job.work.request_seq,
    free_at,
    slot,
    session: job.session,
    actor: job.session,
    judge_session: job.session,
    started: job.started,
  };
}

export function judgeDue(work: JudgeWork): string {
  const arrivalDue = Date.parse(work.arrived) + 60 * 60_000;
  const slotDue = work.free_at === null ? arrivalDue : Date.parse(work.free_at) + 30 * 60_000;
  return new Date(Math.min(arrivalDue, slotDue)).toISOString();
}
