import { isDeepStrictEqual } from "node:util";
import { type ProxyEntry, registerEntryType, utcTime } from "../../lib/entry.ts";
import { asObject } from "../../lib/json.ts";
import { initialStep } from "./steps.ts";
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

export function registerFollowEntries(): void {
  registerEntryType("decision_observed", (entry) => {
    const decision = followDecision(entry.decision);
    assertEnvelope(entry, decision);
    return { decision };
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

export function latestDecisionEntries(records: readonly FollowRecord[]) {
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
  return [...decisions.values()].map((decision) => ({
    decision,
    latest: latest.get(decision.receipt),
  }));
}

export function currentRevisionEntry(records: readonly FollowRecord[], decision: FollowDecision) {
  return records.findLast(
    (entry) =>
      entry.kind === decision.kind &&
      entry.item === decision.item &&
      isDeepStrictEqual(entry.revision, decision.revision)
  );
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

export function actionMayHaveLeft(
  records: readonly FollowRecord[],
  pending: FollowDue,
  type: string,
  target: string
) {
  const cancelled = new Set(
    records.flatMap((entry) =>
      entry.type === "followed" && typeof entry.cancelled_claim === "string"
        ? [entry.cancelled_claim]
        : []
    )
  );
  return records.some((entry) => {
    if (
      entry.type !== "follow_claim" ||
      entry.state !== "sending" ||
      cancelled.has(entry.id) ||
      entry.action_type !== type ||
      entry.action_target !== target
    )
      return false;
    const prior = followDue(entry.follow);
    return prior.decision.receipt === pending.decision.receipt && prior.step === pending.step;
  });
}

export function followMarker(pending: FollowDue): string {
  const key = JSON.stringify([pending.decision.receipt, pending.step]);
  return `owner-proxy-follow-${new Bun.CryptoHasher("sha256").update(key).digest("hex")}`;
}
