import { dailyAskIdentity, getDailyDispatch, matchingDailyAsk } from "./daily-review-dispatch.ts";
import { field } from "./json.ts";
import { isolatedReportOrigin } from "./report-destination.ts";
import { readDailyAskAttempts } from "./run-report-file.ts";
import type { WakeState } from "./wake-state.ts";

export async function administrativeAskFilter(wake: WakeState) {
  const { records, runtime } = wake;
  const ids = new Set<string>();
  for (const { type, state, ask_id } of records) {
    if (typeof ask_id !== "string") continue;
    if (
      type === "mode_hold_ask" ||
      (type === "report" && state === "reported") ||
      (state === "sent" && (type === "daily_review" || type === "daily_report"))
    ) {
      ids.add(ask_id);
    }
  }
  const config = runtime.config;
  const questionScope = runtime.sources.find((scope) => scope.kind === "questions");
  if (config?.report_to && questionScope && !runtime.githubDelivery && isolatedReportOrigin()) {
    const issue = config.report_to.slice("dispatch://".length);
    const candidates = new Set<string>();
    for (const entry of wake.found.values()) {
      if (
        entry.kind !== "questions" ||
        typeof entry.item !== "string" ||
        typeof entry.project !== "string" ||
        !entry.item.startsWith(`${config.report_to}/ask/`) ||
        questionScope.mode(entry.project) === "off"
      )
        continue;
      const id = entry.item.slice(`${config.report_to}/ask/`.length);
      if (id && !ids.has(id)) candidates.add(id);
    }
    if (candidates.size) {
      try {
        const completed = new Set(
          records
            .filter((row) => row.type === "daily_review" && row.state === "sent")
            .map((row) => row.day)
        );
        const attempts = await readDailyAskAttempts(
          dailyAskIdentity(config).slice(0, -1),
          completed
        );
        const hasPendingSender = [...attempts.values()].some((senders) => senders.size > 0);
        for (const id of hasPendingSender ? candidates : []) {
          try {
            const response = await getDailyDispatch(`/api/v1/asks/${encodeURIComponent(id)}`);
            const ask = field(response, "ask");
            if (field(ask, "issue_key") !== issue) continue;
            for (const [day, senders] of attempts) {
              if (
                matchingDailyAsk(
                  ask,
                  `daily-review-${day}`,
                  config.owner.email.toLowerCase(),
                  senders
                ) === id
              ) {
                ids.add(id);
                break;
              }
            }
          } catch (error) {
            ids.add(id);
            await wake.report({
              kind: "questions",
              type: "source_unreadable",
              key: `daily-review-ask-read:${issue}:${wake.at.slice(0, 10)}`,
              message: `Could not check pending daily review ask ${id}: ${String(error)}`,
            });
          }
        }
      } catch (error) {
        for (const id of candidates) ids.add(id);
        await wake.report({
          kind: "questions",
          type: "source_unreadable",
          key: `daily-review-ask-read:${issue}:${wake.at.slice(0, 10)}`,
          message: `Could not distinguish pending daily review asks at ${config.report_to}: ${String(error)}`,
        });
      }
    }
  }
  return (kind: string, item: string) => {
    const id = kind === "questions" ? /\/ask\/([^/]+)$/.exec(item)?.[1] : undefined;
    return id !== undefined && ids.has(id);
  };
}

export async function applyOwnerHolds(
  state: WakeState,
  remainsWithOwner: (kind: string, item: string) => boolean
): Promise<void> {
  for (const entry of state.latest.values()) {
    if (
      entry.type !== "found" ||
      typeof entry.item !== "string" ||
      typeof entry.project !== "string"
    )
      continue;
    if (remainsWithOwner(entry.kind, entry.item)) continue;
    const scope = state.runtime.sources.find(({ kind }) => kind === entry.kind);
    const mode = scope?.mode(entry.project);
    if (!mode || mode === "off") continue;
    const { id: _id, at: _at, ...fields } = entry;
    if (entry.owner_wait === true) {
      await state.append({ ...fields, mode, type: "owner_wait", state: "owner_wait" });
      continue;
    }
    const keys = new Set([
      entry.item,
      entry.project,
      `kind:${entry.kind}`,
      ...(Array.isArray(entry.keys) ? entry.keys : []),
    ]);
    const ownerKey = state.runtime.alwaysAsk.find((candidate) => keys.has(candidate));
    if (ownerKey) {
      await state.append({
        ...fields,
        mode,
        type: "verdict",
        state: "verdict",
        verdict: "hold",
        hold_reason: `The owner keeps ${ownerKey} in always_ask.`,
        evidence: [{ ref: entry.item, reason: "Matched the owner's exact key" }],
      });
    }
  }
}
