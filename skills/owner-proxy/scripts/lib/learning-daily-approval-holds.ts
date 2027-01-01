import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import { PersistentJudgeReadFailure } from "./judge-read-failures.ts";
import {
  dailyApprovalEventMatches,
  dailyApprovalFollowups,
  pendingDailyApproval,
  recordedDailyApprovalReadFailure,
  unresolvedDailyApprovalOwnership,
} from "./learning-daily-approval-attribution.ts";
import type { AppliedSpecEdit } from "./learning-daily-followups.ts";
import { positiveFollowupNumber } from "./learning-daily-followups-entries.ts";
import { specRef } from "./learning-daily-followups-native.ts";
import { DailyReadFailure, dailyFactReader, dailyReadKey } from "./learning-daily-history-read.ts";
import { reviewAskId } from "./learning-review-ref.ts";
import { WakeDeadlineExceeded } from "./wake-deadline.ts";
import type { WakeState } from "./wake-state.ts";

export async function holdDailyApprovals(
  records: readonly ProxyEntry[],
  publications: () => readonly AppliedSpecEdit[],
  state: WakeState
) {
  const approvalScope = state.runtime.sources.find(({ kind }) => kind === "approvals");
  const config = state.runtime.config;
  if (!approvalScope) return;
  const { groups, held } = dailyApprovalFollowups(records, publications);
  if (!groups.size) return;
  state.ownerHolds.push((kind, ref) => kind === "approvals" && held.has(reviewAskId(ref) ?? ""));

  for (const [key, group] of groups) {
    const pending = pendingDailyApproval(group);
    if (!pending) continue;
    const { edit } = group;
    const { artifact, version } = pending;

    const candidates = new Map<string, string>();
    let ref = edit && specRef(edit);
    for (const entry of state.latest.values()) {
      if (
        entry.kind !== "approvals" ||
        typeof entry.project !== "string" ||
        (edit && entry.project !== edit.project) ||
        approvalScope.mode(entry.project) === "off" ||
        entry.type === "handled" ||
        entry.type === "owner_answer"
      )
        continue;
      const id = reviewAskId(entry.item);
      const root = `dispatch://${entry.project}/artifact/${artifact}`;
      if (!id || held.has(id) || entry.item !== `${root}/ask/${id}`) continue;
      const documents = asObject(entry.revision)?.documents;
      if (!Array.isArray(documents) || documents.length !== 1) continue;
      const document = asObject(documents[0]);
      if (
        document?.artifact_id === artifact &&
        positiveFollowupNumber(document.version) &&
        document.version >= version
      ) {
        candidates.set(id, entry.project);
        ref ??= root;
      }
    }
    const project = candidates.values().next().value;
    if (!ref || !project) continue;
    const item = ref;

    const owner = config?.owner.email.toLowerCase();
    const terminal = recordedDailyApprovalReadFailure(state.records, owner, item, key, artifact);
    const holdUnresolved = async (failure?: Record<string, unknown>) => {
      for (const id of candidates.keys()) {
        if ((await unresolvedDailyApprovalOwnership(pending, id, failure)) !== "independent")
          held.add(id);
      }
    };
    if (terminal) {
      await state.report({
        type: "cannot_judge",
        kind: "approvals",
        key: String(terminal.failure_key),
        item,
        message: String(terminal.cannot_judge_reason),
      });
      await holdUnresolved(terminal);
      continue;
    }

    try {
      if (!config) throw new Error("The wake has no configuration for approval attribution");
      const read = dailyFactReader(config, {
        kind: "proxy",
        item,
        project,
        revision: key,
        arrived: null,
      });
      for await (const match of dailyApprovalEventMatches(pending, item, read)) {
        if (candidates.get(match.id) === match.project) {
          held.add(match.id);
          candidates.delete(match.id);
        }
        if (!candidates.size) break;
      }
    } catch (error) {
      if (error instanceof WakeDeadlineExceeded) throw error;
      if (owner && error instanceof DailyReadFailure && error.terminal) {
        const failureKey = dailyReadKey(owner, item, key, error.read);
        const { cause } = error;
        const failure = await state.append({
          type: "verdict",
          kind: "proxy",
          state: "verdict",
          mode: "shadow",
          item,
          project,
          revision: key,
          verdict: "cannot_judge",
          cannot_judge_reason: error.message,
          failure_key: failureKey,
          required_read: error.read,
          ...(cause instanceof PersistentJudgeReadFailure && {
            first_failure_at: cause.firstFailureAt,
            last_failure_at: cause.lastFailureAt,
          }),
        });
        await state.report({
          type: "cannot_judge",
          kind: "approvals",
          key: failureKey,
          item,
          message: error.message,
        });
        await holdUnresolved(failure);
        continue;
      }
      await state.report({
        type: "source_unreadable",
        kind: "approvals",
        key: `learning-approval:${key}`,
        item,
        message: `Could not verify the daily learning approval: ${String(error)}`,
      });
      await holdUnresolved();
    }
  }
}
