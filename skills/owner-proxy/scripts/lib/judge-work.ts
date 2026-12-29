import { isDeepStrictEqual } from "node:util";
import type { Mode } from "./config.ts";
import { type ProxyEntry, utcTime } from "./entry.ts";
import type { Revision } from "./judge-packet.ts";
import { asObject } from "./json.ts";

export const JUDGE_TIMEOUT_MS = 20 * 60_000;

export type DispatchKind = "approvals" | "questions";

export interface JudgeWork {
  kind: DispatchKind;
  item: string;
  entry_id: string | null;
  revision: Revision;
  arrived: string;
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
}

export function readWork(value: unknown): JudgeWork {
  const raw = asObject(value);
  if (!raw || (raw.kind !== "approvals" && raw.kind !== "questions")) {
    throw new Error("This judge handles Dispatch approvals and questions");
  }
  const { kind, item, entry_id, revision, arrived, free_at, project, mode, slot, packetDir } = raw;
  if (typeof item !== "string" || typeof project !== "string" || !project ||
      (entry_id !== null && (typeof entry_id !== "string" || !entry_id)) ||
      (revision !== null && typeof revision !== "string" && typeof revision !== "number" && !asObject(revision)) ||
      (mode !== "shadow" && mode !== "decide") ||
      (packetDir !== undefined && (typeof packetDir !== "string" || !packetDir)) ||
      (slot !== undefined && (typeof slot !== "number" || !Number.isSafeInteger(slot) || slot < 0))) {
    throw new Error("The judge work item has an invalid identity, revision, mode or slot");
  }
  return {
    kind, item, entry_id, revision: revision as Revision, project, mode,
    arrived: utcTime(arrived, "arrived"),
    free_at: free_at === null ? null : utcTime(free_at, "free_at"),
    ...(slot === undefined ? {} : { slot }),
    ...(typeof packetDir === "string" ? { packetDir } : {}),
  };
}

export function matchesWork(entry: ProxyEntry, work: JudgeWork) {
  return entry.kind === work.kind && entry.item === work.item && isDeepStrictEqual(entry.revision, work.revision);
}

export function judgeFields(job: JudgeJob): Record<string, unknown> {
  const { kind, item, revision, project, mode, arrived, free_at, slot } = job.work;
  return {
    kind, item, revision, project, mode, arrived, free_at, slot,
    session: job.session, actor: job.session, judge_session: job.session, started: job.started,
  };
}

export function stopIsCurrent(entries: ProxyEntry[]): boolean {
  return entries.findLast((entry) => entry.type === "start" || entry.type === "stop")?.type === "stop";
}

export function judgeDue(work: JudgeWork): string {
  const arrivalDue = Date.parse(work.arrived) + 60 * 60_000;
  const slotDue = work.free_at === null ? arrivalDue : Date.parse(work.free_at) + 30 * 60_000;
  return new Date(Math.min(arrivalDue, slotDue)).toISOString();
}
