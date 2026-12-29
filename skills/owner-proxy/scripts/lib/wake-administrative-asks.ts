import type { WakeEntry } from "./wake-state.ts";

export function administrativeAskFilter(records: readonly WakeEntry[]) {
  const ids = new Set<string>();
  for (const { type, state, ask_id } of records) {
    if (typeof ask_id !== "string") continue;
    if (type === "mode_hold_ask" || (state === "sent" && (type === "daily_review" || type === "daily_report"))) {
      ids.add(ask_id);
    }
  }
  return (kind: string, item: string) => {
    const id = kind === "questions" ? /\/ask\/([^/]+)$/.exec(item)?.[1] : undefined;
    return id !== undefined && ids.has(id);
  };
}
