import type { ProxyEntry } from "./entry.ts";
import type { Occurrence } from "./report-notice.ts";

interface LearningCursor {
  entry_id: string;
  source_cursor: number;
  source_cursor_at?: string;
}

export function ledgerSwitchSnapshot(
  entries: readonly ProxyEntry[],
  owner: string,
  openCauses: Occurrence[]
) {
  let learningCursor: LearningCursor | null = null;
  let cursorTime = Number.NEGATIVE_INFINITY;
  const proposals: string[] = [];
  const edits: string[] = [];
  for (const row of entries) {
    switch (row.type) {
      case "learning_day": {
        if (Array.isArray(row.edits) && row.edits.length) proposals.push(row.id);
        if (Array.isArray(row.draft_edits) && row.draft_edits.length) edits.push(row.id);
        const { source_cursor, source_cursor_at } = row;
        if (
          row.learning_owner !== owner ||
          typeof source_cursor !== "number" ||
          !Number.isSafeInteger(source_cursor) ||
          source_cursor < 0 ||
          (source_cursor_at !== undefined && typeof source_cursor_at !== "string")
        ) {
          break;
        }
        const at =
          typeof source_cursor_at === "string"
            ? Date.parse(source_cursor_at)
            : Number.NEGATIVE_INFINITY;
        if (
          at > cursorTime ||
          (at === cursorTime && source_cursor > (learningCursor?.source_cursor ?? -1))
        ) {
          cursorTime = at;
          learningCursor = { entry_id: row.id, source_cursor };
          if (typeof source_cursor_at === "string")
            learningCursor.source_cursor_at = source_cursor_at;
        }
        break;
      }
      case "learning_proposal":
      case "learning_batch":
        proposals.push(row.id);
        break;
      case "learning_edit":
      case "learning_draft_decision":
      case "learning_spec_notice_plan":
      case "learning_spec_followup":
        edits.push(row.id);
        break;
    }
  }
  return {
    learning_cursor: learningCursor,
    spec_proposals: proposals,
    spec_edits: edits,
    open_causes: openCauses,
  };
}
