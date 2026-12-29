import { learningReviewAskId } from "./learning-review-ref.ts";
import type { WakeEntry, WakeState } from "./wake-state.ts";

export function administrativeAskFilter(records: readonly WakeEntry[]) {
  const ids = new Set<string>();
  for (const entry of records) {
    const reviewId = learningReviewAskId(entry);
    if (reviewId) ids.add(reviewId);
    const { type, state, ask_id } = entry;
    if (typeof ask_id !== "string") continue;
    if (
      type === "mode_hold_ask" ||
      (type === "report" && state === "reported") ||
      (state === "sent" && (type === "daily_review" || type === "daily_report"))
    ) {
      ids.add(ask_id);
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
