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

export type BodyReads = { untyped?: string };

export class NotAnswered extends Error {}

export class NotCaptured extends Error {
  constructor(
    readonly holds: string,
    reason: string
  ) {
    super(reason);
  }
}

export class Answer {
  constructor(
    readonly status: number,
    readonly body: unknown,
    readonly brokenPointers: readonly string[] = [],
    readonly uncheckedCheckBlocks: readonly string[] = [],
    readonly storedText?: StoredText,
    readonly dispatchRefusal?: DispatchCodeRefusal
  ) {}

  withBody(body: unknown): Answer {
    return Object.assign(Object.create(Answer.prototype), this, { body });
  }
}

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

export function refuseClosed(issue: Json, keyed = true): void {
  if (typeof issue.closed_at === "string")
    throw new Refused(new Answer(409, { code: "ISSUE_CLOSED", error: "issue is closed" }), keyed);
}

export function parserRefused({ status, body }: ParserRefusal): Refused {
  return new Refused(
    new Answer(status, body, [], [], undefined, { status, code: body.code, error: body.error })
  );
}

const UNKNOWN_ACTOR: Json = { kind: "session", id: "unknown" };

export function actorOf(body: Json): Json {
  return isJson(body.actor) ? body.actor : UNKNOWN_ACTOR;
}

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
