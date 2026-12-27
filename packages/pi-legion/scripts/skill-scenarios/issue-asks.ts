import type { ParserRefusal } from "./dispatch-blocks";
import { isJson, type Json } from "./replay-values";
import { jsonRead, type ServedRead, UNCAPTURED_READ } from "./stand-in-answers";

type WrittenIssue = {
  readonly filed: Json | undefined;
  readonly asks: readonly Json[];
  readonly comments: readonly Json[];
};

export function issueAsksRead(
  written: WrittenIssue | undefined,
  listed: unknown,
  query: URLSearchParams,
  askState: (query: string) => string | ParserRefusal
): ServedRead | undefined {
  if (written === undefined) return undefined;
  const filed = written.filed !== undefined;
  const replied = written.comments.some((comment) => typeof comment.ask_id === "string");
  if (!filed && written.asks.length === 0 && !replied) return undefined;
  const state = askState(query.toString());
  if (typeof state !== "string") return jsonRead(state.body, state.status);
  const captured = filed ? [] : listed;
  if (replied || !Array.isArray(captured) || [...query.keys()].some((name) => name !== "state"))
    return UNCAPTURED_READ;
  const rows: Json[] = [
    ...captured.filter(isJson),
    ...written.asks.map((ask) => ({ ...ask, last_reply: null })),
  ];
  return jsonRead(state === "all" ? rows : rows.filter((row) => row.state === state));
}
