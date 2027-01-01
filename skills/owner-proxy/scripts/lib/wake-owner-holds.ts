import type { WakeEntry, WakeState } from "./wake-state.ts";

export function administrativeAskFilter(
  records: readonly WakeEntry[],
  askRefs: readonly string[] = [],
  ownerHolds: WakeState["ownerHolds"] = []
) {
  const refs = new Set(askRefs);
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
  return (kind: string, item: string) => {
    if (ownerHolds.some((holds) => holds(kind, item))) return true;
    if (kind !== "questions") return false;
    const id = /\/ask\/([^/]+)$/.exec(item)?.[1];
    return refs.has(item) || (id !== undefined && ids.has(id));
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
