import { getDailyDispatch, readDailyAskReceiptId } from "./daily-review-dispatch.ts";
import { readDailyAskAttempts } from "./daily-run-report-file.ts";
import { field } from "./json.ts";
import { isolatedReportOrigin } from "./report-destination.ts";
import type { WakeState } from "./wake-state.ts";

export async function administrativeAskFilter(wake: WakeState) {
  const { records, runtime } = wake;
  const ids = new Set<string>();
  const settledKeys = new Set<string>();
  for (const { type, state, ask_id, day, hold_id, publication_key } of records) {
    if (typeof ask_id !== "string") continue;
    if (
      type === "mode_hold_ask" ||
      (type === "report" && state === "reported") ||
      (state === "sent" && (type === "daily_review" || type === "daily_report"))
    ) {
      ids.add(ask_id);
      if (type === "daily_review" && typeof day === "string")
        settledKeys.add(`daily-review-${day}`);
      if (type === "mode_hold_ask" && typeof hold_id === "string") {
        settledKeys.add(
          typeof publication_key === "string" ? publication_key : `mode-hold-${hold_id}`
        );
      }
    }
  }
  const config = runtime.config;
  const questionScope = runtime.sources.find((scope) => scope.kind === "questions");
  const origin = isolatedReportOrigin();
  if (config && questionScope && !runtime.githubDelivery && origin) {
    const owner = config.owner.email.toLowerCase();
    const candidates = new Map<string, string>();
    for (const entry of wake.found.values()) {
      if (
        entry.kind !== "questions" ||
        typeof entry.item !== "string" ||
        typeof entry.project !== "string" ||
        questionScope.mode(entry.project) === "off"
      )
        continue;
      const match = /^dispatch:\/\/([A-Z][A-Z0-9]*-\d+)\/ask\/([^/]+)$/.exec(entry.item);
      if (match?.[1] && match[2] && !ids.has(match[2])) candidates.set(match[2], match[1]);
    }
    if (candidates.size) {
      const attempts = await readDailyAskAttempts(origin, owner).catch(async (error: unknown) => {
        for (const id of candidates.keys()) ids.add(id);
        await wake.report({
          kind: "questions",
          type: "source_unreadable",
          key: `daily-review-attempts-read:${wake.at.slice(0, 10)}`,
          message: `Could not read pending owner proxy ask attempts: ${String(error)}`,
        });
      });
      for (const [id, issue] of candidates) {
        const sendersByKey = attempts?.get(`dispatch://${issue}`);
        const pending = [...(sendersByKey ?? [])].filter(
          ([key, senders]) => !settledKeys.has(key) && senders.size > 0
        );
        if (!pending.length) continue;
        const path = `/api/v1/asks/${encodeURIComponent(id)}`;
        try {
          const response = await getDailyDispatch(path);
          const ask = field(response, "ask");
          let incomplete: unknown;
          for (const [key, senders] of pending) {
            try {
              if (readDailyAskReceiptId([ask], key, owner, senders, path, { id, issue })) {
                ids.add(id);
                break;
              }
            } catch (error) {
              incomplete = error;
            }
          }
          if (!ids.has(id) && incomplete) throw incomplete;
        } catch (error) {
          ids.add(id);
          await wake.report({
            kind: "questions",
            type: "source_unreadable",
            key: `daily-review-ask-read:${issue}:${id}`,
            message: `Could not check pending owner proxy ask ${id}: ${String(error)}`,
          });
        }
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
