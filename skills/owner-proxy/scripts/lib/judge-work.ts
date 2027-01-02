import { isDeepStrictEqual } from "node:util";
import type { Mode } from "./config.ts";
import { isLifecycleEntry, type ProxyEntry, utcTime } from "./entry.ts";
import { asObject } from "./json.ts";
import type { Revision } from "./judge-packet.ts";
import { compareDispatchReplies, requestMicros } from "./judge-request.ts";
import type { JudgeReplayGuidance } from "./judge-spec-guidance.ts";

export { stopIsCurrent } from "./ledger.ts";

export const JUDGE_TIMEOUT_MS = 20 * 60_000;

export type JudgeKind = "approvals" | "questions" | "code_owner_reviews" | "deployments";

export interface JudgeWork {
  kind: JudgeKind;
  item: string;
  entry_id: string | null;
  revision: Revision;
  arrived: string | null;
  revision_arrived?: string;
  request_seq?: number;
  last_reply_at?: string | null;
  observed_at?: string;
  observation_source?: string;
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
  sealedPacketLost?: true;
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
  const { revision_arrived, request_seq, last_reply_at } = raw;
  if (
    (revision_arrived !== undefined &&
      (typeof revision_arrived !== "string" || requestMicros(revision_arrived) === undefined)) ||
    (request_seq !== undefined &&
      (kind !== "approvals" ||
        typeof request_seq !== "number" ||
        !Number.isSafeInteger(request_seq) ||
        request_seq < 1))
  ) {
    throw new Error("The judge work item has an invalid Dispatch request binding");
  }
  if (
    last_reply_at !== undefined &&
    ((kind !== "approvals" && kind !== "questions") ||
      (last_reply_at !== null &&
        (typeof last_reply_at !== "string" || requestMicros(last_reply_at) === undefined)))
  ) {
    throw new Error("The judge work item has an invalid Dispatch reply time");
  }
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
  const observed =
    arrived === null
      ? {
          observed_at: utcTime(raw.observed_at, "observed_at"),
          observation_source: raw.observation_source,
        }
      : undefined;
  if (
    observed &&
    (typeof observed.observation_source !== "string" || !observed.observation_source.trim())
  )
    throw new Error("The judge work item needs an observation source");
  return {
    kind,
    item,
    entry_id,
    revision: revision as Revision,
    project,
    mode,
    arrived: arrived === null ? null : utcTime(arrived, "arrived"),
    ...(revision_arrived === undefined ? {} : { revision_arrived }),
    ...(request_seq === undefined ? {} : { request_seq }),
    ...(last_reply_at !== undefined && { last_reply_at }),
    ...(observed && {
      observed_at: observed.observed_at,
      observation_source: observed.observation_source as string,
    }),
    free_at: free_at === null ? null : utcTime(free_at, "free_at"),
    ...(slot === undefined ? {} : { slot }),
    ...(typeof packetDir === "string" ? { packetDir } : {}),
  };
}

export function matchesWork(entry: ProxyEntry, work: JudgeWork) {
  return (
    isLifecycleEntry(entry) &&
    entry.kind === work.kind &&
    entry.item === work.item &&
    isDeepStrictEqual(entry.revision, work.revision) &&
    (compareDispatchReplies(entry.last_reply_at, work.last_reply_at) === 0 ||
      ((entry.type === "handled" || entry.type === "owner_answer") &&
        entry.state === "closed" &&
        entry.historical_event !== true))
  );
}

export function judgeFields(job: JudgeJob): Record<string, unknown> {
  const {
    kind,
    item,
    revision,
    project,
    mode,
    arrived,
    revision_arrived,
    request_seq,
    last_reply_at,
    observed_at,
    observation_source,
    free_at,
    slot,
  } = job.work;
  return {
    kind,
    item,
    revision,
    project,
    mode,
    arrived,
    revision_arrived,
    request_seq,
    ...(last_reply_at !== undefined && { last_reply_at }),
    observed_at,
    observation_source,
    free_at,
    slot,
    session: job.session,
    actor: job.session,
    judge_session: job.session,
    started: job.started,
  };
}

export function judgeDue(work: JudgeWork): string {
  const arrival = work.arrived ?? utcTime(work.observed_at, "observed_at");
  const arrivalDue = Date.parse(arrival) + 60 * 60_000;
  const slotDue = work.free_at === null ? arrivalDue : Date.parse(work.free_at) + 30 * 60_000;
  return new Date(Math.min(arrivalDue, slotDue)).toISOString();
}
