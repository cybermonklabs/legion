import { isDeepStrictEqual } from "node:util";
import type { ProxyConfig } from "../../lib/config.ts";
import { isLifecycleEntry, type ProxyEntry, registerEntryType, utcTime } from "../../lib/entry.ts";
import { asObject } from "../../lib/json.ts";
import { currentFollowDeadline, followDeadline, initialStep } from "./steps.ts";
import type { FollowDecision, FollowDue } from "./types.ts";

export interface FollowRecord {
  kind: string;
  type: string;
  id: string;
  at: string;
  [key: string]: unknown;
}

function validateSourceTime(value: unknown, field: string): void {
  utcTime(typeof value === "string" ? value.replace(/(\.\d{3})\d+Z$/, "$1Z") : value, field);
}

export function followDecision(value: unknown): FollowDecision {
  const input = asObject(value);
  if (
    !input ||
    !["approvals", "questions", "code_owner_reviews", "deployments"].includes(String(input.kind)) ||
    typeof input.item !== "string" ||
    typeof input.project !== "string" ||
    !input.project ||
    typeof input.receipt !== "string" ||
    !input.receipt ||
    input.revision === undefined
  ) {
    throw new Error(
      "Follow-through requires a source decision receipt, item, kind, project and revision"
    );
  }
  validateSourceTime(input.at, "follow.decision.at");
  if (input.interval !== undefined) {
    const interval = asObject(input.interval);
    if (
      !interval ||
      input.kind !== "deployments" ||
      interval.lower !== input.at ||
      typeof interval.upper !== "string" ||
      typeof interval.pending_receipt !== "string" ||
      !interval.pending_receipt ||
      typeof interval.reviewed_receipt !== "string" ||
      !interval.reviewed_receipt ||
      Date.parse(interval.upper) < Date.parse(String(interval.lower))
    ) {
      throw new Error("Invalid deployment decision bounds");
    }
    validateSourceTime(interval.upper, "follow.decision.interval.upper");
    if (interval.pending_read_at !== undefined)
      validateSourceTime(interval.pending_read_at, "follow.decision.interval.pending_read_at");
    if (interval.reviewed_read_at !== undefined)
      validateSourceTime(interval.reviewed_read_at, "follow.decision.interval.reviewed_read_at");
  }
  const decision = input as unknown as FollowDecision;
  initialStep(decision.kind, decision.outcome);
  return decision;
}

export function followDue(value: unknown): FollowDue {
  const input = asObject(value);
  if (
    !input ||
    typeof input.stalls !== "number" ||
    !Number.isSafeInteger(input.stalls) ||
    input.stalls < 0
  ) {
    throw new Error("Follow-through requires a nonnegative stall count");
  }
  const decision = followDecision(input.decision);
  const expected = initialStep(decision.kind, decision.outcome);
  if (input.step !== expected && !(expected === "merge_or_queue" && input.step === "merge")) {
    throw new Error(`Invalid follow-through step for ${decision.item}`);
  }
  validateSourceTime(input.since, "follow.since");
  utcTime(input.due, "follow.due");
  return input as unknown as FollowDue;
}

function assertEnvelope(entry: ProxyEntry, decision: FollowDecision): void {
  if (
    entry.kind !== decision.kind ||
    entry.item !== decision.item ||
    entry.project !== decision.project ||
    !isDeepStrictEqual(entry.revision, decision.revision) ||
    (entry.mode !== "shadow" && entry.mode !== "decide")
  ) {
    throw new Error("Follow-through entry does not name its source decision");
  }
}

export function pendingObservation(value: unknown) {
  const pending = asObject(value);
  if (
    !pending ||
    typeof pending.at !== "string" ||
    typeof pending.receipt !== "string" ||
    !pending.receipt ||
    !Array.isArray(pending.reviews) ||
    !pending.reviews.every((fingerprint): fingerprint is string => typeof fingerprint === "string")
  ) {
    throw new Error("Invalid pending deployment observation");
  }
  validateSourceTime(pending.at, "deployment_pending.at");
  if (pending.read_at !== undefined && typeof pending.read_at !== "string")
    throw new Error("Invalid pending deployment read time");
  if (pending.read_at !== undefined)
    validateSourceTime(pending.read_at, "deployment_pending.read_at");
  return {
    at: pending.at,
    receipt: pending.receipt,
    reviews: pending.reviews,
    ...(pending.read_at !== undefined && { read_at: pending.read_at }),
  };
}

export function registerFollowEntries(): void {
  registerEntryType("decision_observed", (entry) => {
    const decision = followDecision(entry.decision);
    assertEnvelope(entry, decision);
    return { decision };
  });
  registerEntryType("deployment_pending", (entry) => {
    if (
      entry.kind !== "deployments" ||
      typeof entry.item !== "string" ||
      typeof entry.project !== "string" ||
      !entry.revision
    ) {
      throw new Error("A pending deployment observation needs its original item and revision");
    }
    return { pending: pendingObservation(entry.pending) };
  });
  for (const type of ["next_due", "follow_claim", "followed"]) {
    registerEntryType(type, (entry) => {
      if (!entry.follow && type !== "follow_claim") return;
      const follow = followDue(entry.follow);
      assertEnvelope(entry, follow.decision);
      return { follow };
    });
  }
}

export function decisionFields(decision: FollowDecision, mode: "shadow" | "decide") {
  const { kind, item, project, revision } = decision;
  return { kind, item, project, revision, mode };
}

export function followFields(pending: FollowDue, mode: "shadow" | "decide") {
  return { ...decisionFields(pending.decision, mode), follow: pending };
}

function decisionAndFollowEntries(records: readonly FollowRecord[]) {
  const decisions = new Map<string, FollowDecision>();
  const latest = new Map<string, FollowRecord>();
  for (const entry of records) {
    if (entry.type === "decision_observed") {
      const decision = followDecision(entry.decision);
      const key = JSON.stringify([decision.kind, decision.item]);
      const prior = decisions.get(key);
      if (!prior || Date.parse(decision.at) >= Date.parse(prior.at)) decisions.set(key, decision);
    }
    if (entry.follow) {
      const { decision } = followDue(entry.follow);
      latest.set(decision.receipt, entry);
    }
  }
  return { decisions, latest };
}

export function latestFollowEntries(records: readonly FollowRecord[]) {
  return decisionAndFollowEntries(records).latest.values();
}

export function latestDecisionEntries(records: readonly FollowRecord[]) {
  const { decisions, latest } = decisionAndFollowEntries(records);
  return [...decisions.values()].map((decision) => ({
    decision,
    latest: latest.get(decision.receipt),
  }));
}

export function currentRevisionEntry(records: readonly FollowRecord[], decision: FollowDecision) {
  return records.findLast(
    (entry) =>
      isLifecycleEntry(entry) &&
      entry.kind === decision.kind &&
      entry.item === decision.item &&
      isDeepStrictEqual(entry.revision, decision.revision)
  );
}

export function followReadyAt(
  records: readonly FollowRecord[],
  pending: FollowDue,
  durations: ProxyConfig["due"]
): number {
  const deadline = Date.parse(currentFollowDeadline(pending, durations));
  if (!pending.stalls) return deadline;
  const stall = records.findLast((entry) => {
    if (entry.type !== "followed" || entry.stalls !== pending.stalls || !entry.follow) return false;
    const previous = followDue(entry.follow);
    return previous.decision.receipt === pending.decision.receipt && previous.step === pending.step;
  });
  if (!stall) return deadline;
  return Math.max(deadline, Date.parse(followDeadline(pending.step, stall.at, durations)));
}

export function previousDelivery(
  records: readonly FollowRecord[],
  pending: FollowDue
): string | undefined {
  for (const entry of records) {
    if (entry.type !== "followed" || !entry.follow || typeof entry.delivery !== "string") continue;
    const prior = followDue(entry.follow);
    if (prior.decision.receipt === pending.decision.receipt && prior.step === pending.step)
      return entry.delivery;
  }
}

export function followMarker(pending: FollowDue): string {
  const key = JSON.stringify([pending.decision.receipt, pending.step]);
  return `owner-proxy-follow-${new Bun.CryptoHasher("sha256").update(key).digest("hex")}`;
}
