/**
 * An issue's asks as the Dispatch replay stand-in's memory answers a read of them,
 * `GET /api/v1/issues/{key}/asks` (replay-memory.ts `read`), once the run has written to them: the
 * captured list with the asks the run opened, or not captured where the stand-in cannot answer
 * the read as Dispatch does (`issueAsksRead`).
 */
import type { ServedRead } from "./replay-memory";
import { isJson, type Json } from "./replay-values";
import { notCapturedBody } from "./stand-in-answers";

/** What the run wrote of one issue, as far as its asks list reads it: the issue a filing made, the
 *  asks the run opened on it, each as Dispatch stores it (model.Ask), and its comments. */
type WrittenIssue = {
  readonly filed: Json | undefined;
  readonly asks: readonly Json[];
  readonly comments: readonly Json[];
};

/** The values of `state` the route filters by, `all` where it names none (api/asks.go
 *  parseAskListState). */
const ASK_STATES: readonly string[] = ["all", "open", "answered"];

/** The answer of a read whose captured answer the run's writes changed and that the run's memory
 *  cannot answer as Dispatch does: the stand-in answers and logs it as a read the capture holds no
 *  answer of. */
const UNCAPTURED: ServedRead = {
  status: 404,
  contentType: "application/json",
  body: JSON.stringify(notCapturedBody("dispatch", "for this route")),
  uncaptured: true,
};

/**
 * Leaves an untouched issue's answer to the capture. Otherwise lists the captured rows followed
 * by the run's asks, all opened after the cut. A filed issue starts with no captured rows.
 * Dispatch's unpaged list orders by creation and includes each ask's newest reply
 * (api/asks.go listIssueAsks, queryOwnerAsks, issueAskRow); a new ask has `last_reply: null`.
 * Only `state` filtering is supported. A missing capture, a query requiring another shape, or a
 * run-written ask reply makes the answer uncaptured, never the captured list alone. A reply
 * changes both the newest reply and the turn state, which this memory does not reproduce.
 */
export function issueAsksRead(
  written: WrittenIssue | undefined,
  listed: unknown,
  query: URLSearchParams
): ServedRead | undefined {
  if (written === undefined) return undefined;
  const filed = written.filed !== undefined;
  const replied = written.comments.some((comment) => typeof comment.ask_id === "string");
  if (!filed && written.asks.length === 0 && !replied) return undefined;
  const state = query.get("state") || "all";
  const captured = filed ? [] : listed;
  if (
    replied ||
    !Array.isArray(captured) ||
    !ASK_STATES.includes(state) ||
    [...query.keys()].some((name) => name !== "state")
  )
    return UNCAPTURED;
  const rows: Json[] = [
    ...captured.filter(isJson),
    ...written.asks.map((ask) => ({ ...ask, last_reply: null })),
  ];
  return {
    status: 200,
    contentType: "application/json",
    body: JSON.stringify(state === "all" ? rows : rows.filter((row) => row.state === state)),
  };
}
