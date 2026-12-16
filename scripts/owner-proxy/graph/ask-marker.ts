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

/** The question's text other than the item's marker line. */
function withoutAskLine(question: string, item: string): string {
  const line = graphAskLine(item);
  return question
    .split(/\r?\n/)
    .filter((l) => l.trim() !== line)
    .join("\n");
}

/**
 * A judge's ask act as shadow records it: no ask made (no id, not reused, tracked by nothing), in
 * the records project, its question carrying the item's marker line on a line of its own. A
 * question that is only the marker line says nothing to the owner, so it is emptied for the entry
 * to refuse.
 */
export function shadowAskAct(
  act: unknown,
  item: string,
  recordsProject: string
): Record<string, unknown> {
  const question = field(act, "question");
  const said = typeof question === "string" && withoutAskLine(question, item).trim() !== "";
  const line = graphAskLine(item);
  return {
    ...(asObject(act) ?? {}),
    ask_id: null,
    project: recordsProject,
    reused: false,
    tracked_by: null,
    question: !said
      ? ""
      : question.split(/\r?\n/).includes(line)
        ? question
        : `${question.trimEnd()}\n\n${line}`,
  };
}
