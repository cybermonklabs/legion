/**
 * An issue's asks as the Dispatch replay stand-in's memory answers a read of them,
 * `GET /api/v1/issues/{key}/asks` (replay-memory.ts `read`), once the run has written to them: the
 * captured list with the asks the run opened, or not captured where the stand-in cannot answer
 * the read as Dispatch does (`issueAsksRead`).
 */
import type { ParserRefusal } from "./dispatch-blocks";
import { isJson, type Json } from "./replay-values";
import { jsonRead, type ServedRead, UNCAPTURED_READ } from "./stand-in-answers";

/** What the run wrote of one issue, as far as its asks list reads it: the issue a filing made, the
 *  asks the run opened on it, each as Dispatch stores it (model.Ask), and its comments. */
type WrittenIssue = {
  readonly filed: Json | undefined;
  readonly asks: readonly Json[];
  readonly comments: readonly Json[];
};

/**
 * Leaves an untouched issue's answer to the capture. Otherwise reads the state the list lists by
 * from `query` as the route does, through `askState`, Dispatch's own parseAskListState at the
 * commit the case's parser is built at (dispatch-blocks.ts DispatchParser `askState`), and answers
 * its refusal as the route does, before it reads the issue; else lists the captured rows followed
 * by the run's asks, all opened after the cut, those of that state. A filed issue starts with no
 * captured rows. Dispatch's unpaged list orders by creation and includes each ask's newest reply
 * (api/asks.go listIssueAsks, queryOwnerAsks, issueAskRow); a new ask has `last_reply: null`. A
 * missing capture, a query naming another key than `state`, or a run-written ask reply makes the
 * answer uncaptured, never the captured list alone. A reply changes both the newest reply and the
 * turn state, which this memory does not reproduce.
 */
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
