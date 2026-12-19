import { asObject, field } from "./json.ts";

/**
 * One line of each graph_items ask names the record it is about, so the `questions` kind can
 * leave the ask to this kind and a later judgement can find the ask again.
 */
export const GRAPH_ASK_PREFIX = "Owner proxy graph item: ";

const MARKER = /^Owner proxy graph item: (\S+\.md)$/m;

export function graphAskLine(path: string): string {
  return `${GRAPH_ASK_PREFIX}${path}`;
}

/** The record path of the question's marker line, or null when no whole line is a marker. */
export function graphAskPath(question: string): string | null {
  return MARKER.exec(question)?.[1] ?? null;
}

const MARKER_START = GRAPH_ASK_PREFIX.trim();

/** The question with every marker line taken out, whichever record a line names. */
function withoutAskLines(question: string): string {
  return question
    .split(/\r?\n/)
    .filter((l) => !l.trim().startsWith(MARKER_START))
    .join("\n");
}

/**
 * A judge's ask act as shadow records it: no ask made (no id, not reused, tracked by nothing), in
 * the records project, its question carrying exactly one marker line, the item's own, on a line of
 * its own at the end. A marker line naming another record is dropped, or the ask would be filed
 * under that record. A question that is only marker lines says nothing to the owner, so it is
 * emptied for the entry to refuse.
 */
export function shadowAskAct(
  act: unknown,
  item: string,
  recordsProject: string
): Record<string, unknown> {
  const question = field(act, "question");
  const text = typeof question === "string" ? withoutAskLines(question).trimEnd() : "";
  return {
    ...(asObject(act) ?? {}),
    ask_id: null,
    project: recordsProject,
    reused: false,
    tracked_by: null,
    question: text === "" ? "" : `${text}\n\n${graphAskLine(item)}`,
  };
}
