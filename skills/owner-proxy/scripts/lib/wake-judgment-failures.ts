import type { ProxyFailure } from "./failure-report.ts";
import { reportCauseKey } from "./report-notice.ts";
import type { WakeEntry, WakeState } from "./wake-state.ts";

function judgmentFailure(
  entry: WakeEntry
): Pick<ProxyFailure, "type" | "key" | "message"> | undefined {
  if (
    entry.type === "verdict" &&
    entry.verdict === "cannot_judge" &&
    typeof entry.cannot_judge_reason === "string"
  ) {
    return {
      type: "cannot_judge",
      key: `cannot_judge:${entry.id}`,
      message: entry.cannot_judge_reason,
    };
  }
  if (entry.type === "retry" && entry.attempts === 3) {
    return {
      type: "judge_failed",
      key: `judge_failed:${entry.id}`,
      message: `Judgement failed three times: ${String(entry.reason ?? "No error was recorded")}`,
    };
  }
  if (entry.type === "unknown") {
    return {
      type: "unknown_write",
      key: `unknown_write:${entry.id}`,
      message: `The write for ${entry.item} has no confirmed source receipt.`,
    };
  }
}

export function activeJudgmentFailures(state: WakeState): ReadonlySet<string> {
  const causes = new Set<string>();
  for (const entry of state.latest.values()) {
    const failure = judgmentFailure(entry);
    if (failure && typeof entry.item === "string") {
      causes.add(reportCauseKey({ ...failure, kind: entry.kind, item: entry.item }));
    }
  }
  return causes;
}

export async function reportJudgmentFailures(state: WakeState): Promise<void> {
  const scopes = new Map(state.runtime.sources.map((scope) => [scope.kind, scope]));
  for (const entry of state.records) {
    if (typeof entry.item !== "string" || typeof entry.project !== "string") continue;
    const mode = scopes.get(entry.kind)?.mode(entry.project);
    if (!mode || mode === "off") continue;
    const failure = judgmentFailure(entry);
    if (failure) await state.report({ ...failure, kind: entry.kind, item: entry.item });
  }
}
