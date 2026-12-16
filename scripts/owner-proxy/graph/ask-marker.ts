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
