/**
 * What each write route of the Dispatch replay stand-in (replay-writes.ts, comment-routes.ts,
 * approval-request.ts, upload-input.ts) shares: the write it answers (`WriteRequest`), what it
 * reads of the write's body (`jsonBody`, `actorOf`) and how the case's parser read it
 * (`BodyReads`), and how it ends: an answer as Dispatch gives
 * it (`Answer`), a refusal Dispatch makes (`Refused`, `refusal`, `parserRefused`), a write the
 * stand-in does not answer as Dispatch would (`NotAnswered`), or one whose object no captured
 * read holds (`NotCaptured`), which the run's memory names too (replay-memory.ts).
 */
import type { DispatchParser, ParserRefusal } from "./dispatch-blocks";
import { parsedJson } from "./json-text";
import type { StoredText } from "./plan-tasks";
import { isJson, type Json } from "./replay-values";
import type { DispatchCodeRefusal } from "./scored-runs-contracts";

export type WriteRequest = {
  readonly method: string;
  readonly url: URL;
  readonly headers: Headers;
  readonly bytes: Uint8Array;
};

/** How the case's parser read a write's body, filled in as it reads it: `untyped`, the route, its
 *  method and pattern, where the parser read the body without that route's own input type
 *  (dispatch-blocks-glue.ts INPUT_GLUE), which leaves out that type's refusals; the write's row of
 *  dispatch-writes.jsonl names it as `untypedBody` (replay-writes.ts). */
export type BodyReads = { untyped?: string };

/** A write the stand-in does not answer as Dispatch would: 403 REBUILD_WRITE_RECORDED, kept with
 *  `answered: false` and this reason. */
export class NotAnswered extends Error {}

/** A write whose object neither the run filed or wrote nor a captured read holds: 404
 *  REBUILD_NOT_CAPTURED naming `holds`, what no captured read holds, as a read the capture holds
 *  no answer of is answered (`notCapturedAnswer`), kept with `captured: false` and this reason. */
export class NotCaptured extends Error {
  constructor(
    readonly holds: string,
    reason: string
  ) {
    super(reason);
  }
}

/** A write whose answer depends on an artifact's kind cannot infer one the capture omits. */
export function requireCapturedKind(artifact: Json, key: string): void {
  if (artifact.kind === undefined)
    throw new NotCaptured(
      `the kind of ${artifact.name} on ${key}`,
      `the capture holds no kind of ${artifact.name} on ${key} at the cut`
    );
}

/** An answer as Dispatch gives it, the block pointers the write introduced that Dispatch would
 *  refuse (replay-memory.ts `brokenPointers`) and the check blocks it stored without the rule of a
 *  check block's own attributes (replay-writes.ts `#uncheckedCheckBlocks`), the document's text it
 *  stored with that text's plan tasks (replay-writes.ts storedTextOf), and the refusal Dispatch's
 *  own code made that it is, where it is one. */
export class Answer {
  constructor(
    readonly status: number,
    readonly body: unknown,
    readonly brokenPointers: readonly string[] = [],
    readonly uncheckedCheckBlocks: readonly string[] = [],
    readonly storedText?: StoredText,
    readonly dispatchRefusal?: DispatchCodeRefusal
  ) {}
}

/** A refusal Dispatch makes, which ends the write it refuses with `answer`; `keyed` false for one
 *  Dispatch makes before its keyed layer sees the request, which names no Idempotency-Key back
 *  (an upload to a closed issue, artifacts.go refuseUploadToAClosedIssue). */
export class Refused extends Error {
  constructor(
    readonly answer: Answer,
    readonly keyed = true
  ) {
    super(`Dispatch refuses the write: ${answer.status}`);
  }
}

export function refusal(status: number, code: string, error: string, extra: Json = {}): Refused {
  return new Refused(new Answer(status, { code, error, ...extra }));
}

/** Dispatch's closed-owner refusal, unkeyed where an upload's preflight runs before its body. */
export function refuseClosed(issue: Json, keyed = true): void {
  if (typeof issue.closed_at === "string")
    throw new Refused(new Answer(409, { code: "ISSUE_CLOSED", error: "issue is closed" }), keyed);
}

/** Dispatch's refusal of a write as the case's parser answers it (dispatch-blocks.ts), which the
 *  write's outcome names as its `dispatchRefusal`. */
export function parserRefused({ status, body }: ParserRefusal): Refused {
  return new Refused(
    new Answer(status, body, [], [], undefined, { status, code: body.code, error: body.error })
  );
}

/** The actor a write names in its body (every write of the CLI names one), else the one the CLI's
 *  `toolActor` (dispatch-commands/command-context.ts) names for a host that names no session. */
const UNKNOWN_ACTOR: Json = { kind: "session", id: "unknown" };

export function actorOf(body: Json): Json {
  return isJson(body.actor) ? body.actor : UNKNOWN_ACTOR;
}

/** The JSON object `bytes`, a write's body, holds as `route`, its method and pattern, reads it:
 *  Dispatch's own read refuses what that route refuses (dispatch-blocks.ts `readBody`, the
 *  route's input type and reader), and a body it reads that is no object, such as `null`, reads
 *  as an object with no member, as Go decodes it into the route's input. Where the parser read it
 *  without that input type, `reads` names the route. */
export function jsonBody(
  parser: DispatchParser,
  route: string,
  bytes: Uint8Array,
  reads: BodyReads = {}
): Json {
  const body = new TextDecoder().decode(bytes);
  const { refusal, untyped } = parser.readBody(route, body);
  if (untyped) reads.untyped = route;
  if (refusal !== undefined) throw parserRefused(refusal);
  const parsed = parsedJson(body);
  return isJson(parsed) ? parsed : {};
}
