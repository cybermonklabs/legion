import { asObject, field } from "../../../skills/owner-proxy/scripts/lib/json.ts";

export const GRAPH_ASK_PREFIX = "Owner proxy graph item: ";

const MARKER = /^Owner proxy graph item: (\S+\.md)$/m;

export function graphAskLine(path: string): string {
  return `${GRAPH_ASK_PREFIX}${path}`;
}

export function graphAskPath(question: string): string | null {
  return MARKER.exec(question)?.[1] ?? null;
}

const MARKER_START = GRAPH_ASK_PREFIX.trim();

function withoutAskLines(question: string): string {
  return question
    .split(/\r?\n/)
    .filter((l) => !l.trim().startsWith(MARKER_START))
    .join("\n");
}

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
