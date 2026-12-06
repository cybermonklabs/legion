/**
 * The Dispatch replay stand-in's answered writes: a case whose `world.writes` is `answered` has its
 * agent's Dispatch writes answered as Dispatch answers them, kept in the stand-in's memory alone,
 * and its later reads of what it wrote served from that memory, so the agent reads its own plan's
 * upload as stored rather than refused. Nothing here sends a request anywhere: every id, version,
 * token and time an answer holds is made up here, and the one input besides the agent's own
 * writes is the case's capture, which holds only reads at the case's cut.
 *
 * The routes answered (`#route`), each with the status and the shape its route
 * declares (packages/contracts/schemas/dispatch-openapi.json, which `envoy-dispatch openapi
 * --check` keeps equal to the Go route table) and the members the CLI's client reads of it
 * (`WRITE_ROWS`, packages/envoy-client/src/dispatch-write-rows.ts). They are the routes the
 * write commands of the owners' real planning turns send (dispatch artifact, doc-edit, comment,
 * issue, issue-update, request-approval and claim):
 *
 * - `POST /api/v1/issues` (`dispatch issue`): 201 the issue with `advice`
 *   (route_api_v1_issues+post.go; issue_create.go: status triage, a primary `spec.md` document
 *   holding `spec`, last_seq 1). Its key is the next of `world.filed`, then of `world.spareKeys`.
 * - `PATCH /api/v1/issues/{key}` (`dispatch issue-update`): 200 the issue with `advice`
 *   (route_api_v1_issues_{key}+patch.go).
 * - `POST /api/v1/issues/{key}/messages` (`dispatch issue-update --reason`): 201 the message with
 *   `advice`.
 * - `POST` and `DELETE /api/v1/issues/{key}/claim` (`dispatch claim`, `--release`): 200 the issue
 *   with its claim and `legion_managed_status` (route_api_v1_issues_{key}_claim+post.go).
 * - `POST /api/v1/issues/{key}/comments` (`dispatch comment`, on the issue, on a document's quote,
 *   a reply, a reply under an ask): 201 the comment with `advice`
 *   (route_api_v1_issues_{key}_comments+post.go); 404 NOT_FOUND for an anchor naming no document
 *   of its issue (api/anchors.go loadAnchorArtifact), and for one on a document with no version
 *   yet, whose quote it marks (resolveAnchor, docs SnapshotVersion); 409 ISSUE_CLOSED for a
 *   suggestion on a closed issue, which takes every other comment (comment_create.go
 *   lockCommentOwner).
 * - `POST /api/v1/issues/{key}/artifacts` (`dispatch artifact`, JSON for `--content` and
 *   `--content-file`, multipart for `--path`): 201 `{artifact, version, advice}`; an upload over a
 *   held name writes its next version, and one naming a token that is not the document's
 *   (`--force --precondition-json`) is 409 PRECONDITION_FAILED (artifacts.go uploadArtifact,
 *   writeUploadDocumentError); an upload to a closed issue is 409 ISSUE_CLOSED before its body is
 *   read, naming no Idempotency-Key (refuseUploadToAClosedIssue).
 * - `POST /api/v1/artifacts/{id}/edits` (`dispatch doc-edit`): 200 `{applied, changed, version,
 *   token, written, unchanged_ops, lost_ops, advice}` (route_api_v1_artifacts_{id}_edits+post.go),
 *   its body read and its ops applied by Dispatch's own code (dispatch-blocks.ts `editOps`,
 *   `edit`), 400 NOT_DOCUMENT for a file or an image, 409 ISSUE_CLOSED on a closed issue
 *   (requireOpenOwnerStatus), 404 NOT_FOUND for an edit that changes a document with no version
 *   yet and carries no summary (docs SnapshotVersion).
 * - `POST /api/v1/artifacts/{id}/approval-requests` (`dispatch request-approval`): 201 `{approval,
 *   artifact_id, ask, coverage, version}`, its ask naming each document it asks approval of
 *   (`include_verification` adds the issue's Verification document) and its question in Dispatch's
 *   words, and each of those documents reading as awaiting it; refused in the order and with the
 *   statuses, codes and words of Dispatch's route (api/reviews.go requestApproval,
 *   `#requestApproval`): 400 SUMMARY_INPUT, 400 NOT_DOCUMENT, 409 ISSUE_CLOSED, 409
 *   PLAN_APPROVED_BY_REVIEW on a plan, 409 NOT_SPEC_DOCUMENT, 409 NO_VERSION and 409
 *   NO_VERIFICATION_DOCUMENT, then 409 APPROVAL_WAITS_ON_HUMAN for a renewal of the run's open
 *   request that brings a new summary or another document while it waits on the human
 *   (renewApprovalAsk).
 *
 * Every other write, and a write of the set the stand-in cannot answer as Dispatch would (a filing
 * past every key the case names or from an external reference, a comment anchored by a browser
 * mark, a comment's suggestion, an edit of a document whose captured text the case's parser does
 * not read, a table edit), answers 403 REBUILD_WRITE_RECORDED and is kept with `answered: false`
 * and its reason (`NotAnswered`). A write whose object neither the run filed or wrote nor a
 * captured read holds (the issue it writes to, a filing's parent, a comment or an ask it replies
 * to, the document it edits or asks approval of, or the text or the token of a captured document
 * it edits or uploads over) is answered as the stand-in answers a read the capture holds no answer
 * of, 404 REBUILD_NOT_CAPTURED, naming what no captured read holds (`notCapturedAnswer`). The
 * capture cannot tell such an object from one Dispatch held at the cut, so an answer that stored
 * the write would make up Dispatch's state; and a request whose answer stands on a read the
 * capture lacks gets the code and status of an uncaptured read, not the status Dispatch would
 * answer it with, which for some of these writes is 400 (a filing whose parent Dispatch does not
 * hold, 400 PARENT_INPUT; a comment whose `reply_to` or `ask_id` it does not hold, 400
 * INVALID_COMMENT). It stores nothing, and is kept with `captured: false` and its reason
 * (`NotCaptured`); each run's row names it beside its uncaptured reads (owner-cases-score.ts,
 * `uncapturedWrites`), and each arm's line the runs that met one. A call of the case's parser that
 * fails (ParserFailed) is no answer of any kind: `write` throws it, and the run stops as a rig
 * error (dispatch-replay.ts, rebuild.ts runStagedCase).
 *
 * A known difference: the stand-in stores each filing without Dispatch's near-copy check. Dispatch
 * answers an unforced filing 409 POSSIBLE_DUPLICATE after a search of every issue of the project at
 * the moment of the filing, which no capture can answer, since a run's filing text is new; a filing
 * that sends `force: true` it stores past that search (api/issue_create.go runNearCopyGate). Each
 * run's row counts the unforced filings the stand-in stored so (owner-cases.ts uncheckedFilings,
 * `uncheckedFilings`), and each arm's line their total over its counted runs.
 *
 * A known difference of a case whose parser was built with the docs glue's form for a docs package
 * that declares none of SeedRendering, ReplacementRendering, refuseCICheckText and
 * introducedCIChecks (dispatch-blocks.ts DOCS_GLUE_SOURCES): such a package holds a `:::check`
 * block a write adds or changes to the rule of a check block's own attributes only inside
 * refuseCICheckBlocks (docs/ci_check.go), a step that reads the database, which the parser leaves
 * out, so the stand-in stores such a write without that rule. Each such write names on its line
 * the check blocks it added or changed (`#uncheckedCheckBlocks`), each run's row counts the writes
 * that name any (owner-cases.ts uncheckedCheckBlockWrites, `uncheckedCheckBlockWrites`), and each
 * arm's line their total over its counted runs. A parser built with the other form holds every
 * write to that rule, and names none.
 *
 * Each read and write of a document's blocks is answered by Dispatch's own parser, built from the
 * commit production Dispatch served at the case's time where the case names it, else from the
 * case's commit (rebuild.ts runStagedCase, dispatch-blocks.ts), under the case's own block schema
 * (block-schema.ts `stagedBlockSchema`, the read of `GET /api/v1/schema/blocks` every run's reads
 * hold, the stage's or the schema the parser's build embeds, which runStagedCase adds): a write
 * that leaves a document's text (a filing's spec, an upload, an edit) stores the text Dispatch
 * stores, its rendering of what was written, with the blocks and the block ids Dispatch gives it,
 * and each read of the document's blocks lists them, a table with its rows, with the captured and
 * run-written comments anchored to each block; or the write is refused with the status and the
 * body Dispatch answers, stores nothing, and its outcome names that refusal (`dispatchRefusal`:
 * its status, code and words). A read of the blocks of a document the case captured and the run
 * has not written, which the CLI makes before an edit or an approval request, is answered from the
 * capture's text of it (`capturedBlocks`).
 *
 * The stand-in refuses no write for its block pointers, as Dispatch's `pmdoc.CheckBlockPointers`
 * (packages/envoy/internal/dispatch/pmdoc/pointers.go) does: it cannot tell a pointer into a
 * document the case never captured from a good one. Each answered 2xx write that leaves a
 * document's text names, beside its answer, each pointer it introduced that Dispatch would refuse,
 * as far as the run's memory, the capture and the case's schema tell (`#brokenPointers`,
 * block-pointers.ts brokenPointers); the answer is the same whatever it names.
 */
import { randomUUID } from "node:crypto";
import { issueFields, issueProject } from "@legion/contracts";
import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts/dispatch-api-constants";
import { goBlankPattern, goTrimSpace } from "@legion/contracts/go-blank";
import { brokenPointers } from "./block-pointers";
import { type CaseBlockSchema, stagedBlockSchema } from "./block-schema";
import { blocksOf, capturedAnchoredComments, capturedListed } from "./captured-reads";
import {
  type AnchorPosition,
  type DispatchBlocks,
  type DispatchParser,
  isRefusal,
  type ParsedText,
  type ParserRefusal,
  type RoundTripAnswer,
} from "./dispatch-blocks";
import { chosenComponents, filedIssue } from "./filed-issue";
import { badRequestPath, goPathSegments } from "./go-request-path";
import { parsedJson } from "./json-text";
import type { CapturedRead } from "./owner-cases-contracts";
import { hex, isJson, type Json, text, tokenOf } from "./replay-values";
import type { DispatchCodeRefusal } from "./scored-runs-contracts";
import { notCapturedAnswer, recordedWriteRefusal } from "./stand-in-answers";

/** What a case gives its answered writes beside its capture. */
export type AnsweredWorld = {
  /** The case's cut: the made-up times run on from it. */
  readonly at: string;
  /** The keys the real turn's filings got, in order. */
  readonly filed?: readonly string[];
  /** Keys no issue holds, for each filing past `filed`. */
  readonly spareKeys?: readonly string[];
};

export type WriteRequest = {
  readonly method: string;
  readonly url: URL;
  readonly headers: Headers;
  readonly bytes: Uint8Array;
};

/** A write's answer: answered as Dispatch does (`answered: true`), with, on a 2xx write that
 *  introduced any, the block pointers Dispatch would refuse (`#brokenPointers`), each once in
 *  document order, on a 2xx write that added or changed any without the rule of a check block's
 *  own attributes, the ids of those check blocks (`#uncheckedCheckBlocks`), in document order, and
 *  on a write answered with a refusal Dispatch's own code made, that refusal (`dispatchRefusal`);
 *  refused as a write the stand-in does not answer (`answered: false`, NotAnswered), with why; or
 *  answered as not captured (`captured: false`, NotCaptured), with why. */
export type WriteOutcome =
  | {
      readonly response: Response;
      readonly answered: true;
      readonly brokenPointers?: readonly string[];
      readonly uncheckedCheckBlocks?: readonly string[];
      readonly dispatchRefusal?: DispatchCodeRefusal;
    }
  | { readonly response: Response; readonly answered: false; readonly reason: string }
  | { readonly response: Response; readonly captured: false; readonly reason: string };

/** A read the run itself answers. */
export type ServedRead = {
  readonly status: number;
  readonly contentType: string;
  readonly body: string | Uint8Array;
};

/** A write the stand-in does not answer as Dispatch would: 403 REBUILD_WRITE_RECORDED, kept with
 *  `answered: false` and this reason. */
class NotAnswered extends Error {}

/** A write whose object neither the run filed or wrote nor a captured read holds: 404
 *  REBUILD_NOT_CAPTURED naming `holds`, what no captured read holds, as a read the capture holds
 *  no answer of is answered (`notCapturedAnswer`), kept with `captured: false` and this reason. */
class NotCaptured extends Error {
  constructor(
    readonly holds: string,
    reason: string
  ) {
    super(reason);
  }
}

/** An answer as Dispatch gives it, the block pointers the write introduced that Dispatch would
 *  refuse (`#brokenPointers`) and the check blocks it stored without the rule of a check block's
 *  own attributes (`#uncheckedCheckBlocks`), which change nothing of it, and the refusal Dispatch's
 *  own code made that it is, where it is one. */
class Answer {
  constructor(
    readonly status: number,
    readonly body: unknown,
    readonly brokenPointers: readonly string[] = [],
    readonly uncheckedCheckBlocks: readonly string[] = [],
    readonly dispatchRefusal?: DispatchCodeRefusal
  ) {}
}

/** A refusal Dispatch makes, which ends the write it refuses with `answer`; `keyed` false for one
 *  Dispatch makes before its keyed layer sees the request, which names no Idempotency-Key back
 *  (an upload to a closed issue, artifacts.go refuseUploadToAClosedIssue). */
class Refused extends Error {
  constructor(
    readonly answer: Answer,
    readonly keyed = true
  ) {
    super(`Dispatch refuses the write: ${answer.status}`);
  }
}

function refusal(status: number, code: string, error: string, extra: Json = {}): Refused {
  return new Refused(new Answer(status, { code, error, ...extra }));
}

/** Dispatch's refusal of a write as the case's parser answers it (dispatch-blocks.ts), which the
 *  write's outcome names as its `dispatchRefusal`. */
function parserRefused({ status, body }: ParserRefusal): Refused {
  return new Refused(
    new Answer(status, body, [], [], { status, code: body.code, error: body.error })
  );
}

/** The ask blocks of `text`, at any depth, as Dispatch counts them in a document write's advice
 *  (`decision_blocks`, packages/envoy/internal/dispatch/api/write_advice.go documentBlocksOf):
 *  each block of type `ask` the case's parser reads (none, for a text it does not read). */
function askBlocks(text: ParsedText | undefined): number {
  return text?.blocks.filter((block) => block.type === "ask").length ?? 0;
}

/** The id of each `:::check` block of `after`, at any depth, that a write over `before` adds or
 *  changes, in document order, as the case's parser lists the blocks of each (ParsedBlock): one
 *  under an id that `before` holds no check block under, or one whose markdown or attributes
 *  differ from those of the check block `before` holds under its id. */
function changedCheckBlocks(before: ParsedText | undefined, after: ParsedText): string[] {
  const held = new Map(
    (before?.blocks ?? [])
      .filter((block) => block.type === "check")
      .map((block) => [block.id, block])
  );
  return after.blocks
    .filter((block) => {
      if (block.type !== "check") return false;
      const was = held.get(block.id);
      return (
        was === undefined ||
        was.markdown !== block.markdown ||
        JSON.stringify(was.attributes ?? []) !== JSON.stringify(block.attributes ?? [])
      );
    })
    .map((block) => block.id);
}

/** The actor a write names in its body (every write of the CLI names one), else the one the CLI's
 *  `toolActor` (dispatch-commands/command-context.ts) names for a host that names no session. */
const UNKNOWN_ACTOR: Json = { kind: "session", id: "unknown" };

function actorOf(body: Json): Json {
  return isJson(body.actor) ? body.actor : UNKNOWN_ACTOR;
}

/** Member `member` of `value`, an answer of the capture's or the run's own filing, `of` naming that
 *  answer and its issue, where Dispatch's `model` always gives the member as a string. A capture
 *  that holds none breaks Dispatch's own shape, which the stand-in makes no answer up for: it
 *  throws a plain Error, a fault of its own (`write`, dispatch-replay.ts), and the run stops as a
 *  rig error. */
function modelString(value: Json, member: string, of: string, model: string): string {
  const held = text(value[member]);
  if (held === undefined)
    throw new Error(`${of} names no ${member} as a string, which Dispatch's ${model} always names`);
  return held;
}

/** Member `member` of `value`, as `modelString` reads one, where Dispatch's `model` always gives
 *  the member as an integer: a capture that holds none is a fault of the stand-in's. */
function modelInteger(value: Json, member: string, of: string, model: string): number {
  const held = value[member];
  if (typeof held !== "number" || !Number.isInteger(held))
    throw new Error(
      `${of} names no ${member} as an integer, which Dispatch's ${model} always names`
    );
  return held;
}

/** The progress of issue `key`, `issue` its captured read or the run's filing of it, with `filed`,
 *  the run's filings under it, counted among its direct children, as Dispatch counts them on each
 *  read (model.IssueProgress). Every issue read and every filing (filed-issue.ts) names a
 *  progress, whose `children` is null for an issue with no child, which counts from 0 done of 0,
 *  or a count whose `done` and `total` are integers (model.ProgressCount). Any other progress
 *  breaks Dispatch's shape: a fault of the stand-in's naming the issue (`modelString`). */
function progressWith(key: string, issue: Json, filed: readonly Json[]): Json {
  const progress = issue.progress;
  if (!isJson(progress))
    throw new Error(
      `the read of issue ${key} names no progress, which Dispatch's model.IssueProgress always is on an issue read`
    );
  const counted = progress.children;
  if (counted !== null && !isJson(counted))
    throw new Error(
      `the progress of issue ${key} names its children as neither null nor a count, one of which Dispatch's model.IssueProgress always names`
    );
  const of = `the count of children in the progress of issue ${key}`;
  const done = counted === null ? 0 : modelInteger(counted, "done", of, "model.ProgressCount");
  const total = counted === null ? 0 : modelInteger(counted, "total", of, "model.ProgressCount");
  return {
    ...progress,
    children: {
      done: done + filed.filter((child) => child.status === "done").length,
      total: total + filed.length,
    },
  };
}

/** model.ArtifactSlug (packages/envoy/internal/dispatch/model/model.go): ASCII letters and digits,
 *  each other run one dash, none at either end. */
export function artifactSlug(name: string): string {
  return name
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "");
}

/** model.RoleDocumentSlugs: the role of an issue's document by its slug. */
const ROLE_SLUGS: Readonly<Record<string, string>> = {
  "plan-md": "plan",
  "verification-md": "verification",
  "decisions-md": "decisions",
};

/** The issue member naming each role's document. */
const ROLE_MEMBERS: Readonly<Record<string, string>> = {
  plan: "plan_artifact_id",
  verification: "verification_artifact_id",
  decisions: "decisions_artifact_id",
};

/** The part `artifact`, an issue's document, plays beside the issue's spec, as documentPlays reads
 *  it (api/artifacts.go): its role, else, for one that carries none, the role its slug names
 *  (ROLE_SLUGS); "" for a document that plays none. */
function rolePlayed(artifact: Json): string {
  return text(artifact.role) || ROLE_SLUGS[text(artifact.slug) ?? ""] || "";
}

/** The documents an approval ask names (model.AskApproval's `documents`); none for no ask. */
function approvalDocuments(ask: Json | undefined): Json[] {
  const approval = ask?.approval;
  return isJson(approval) && Array.isArray(approval.documents)
    ? approval.documents.filter(isJson)
    : [];
}

/** An approval ask's question as Dispatch words it (docs.ApprovalQuestion): each document it names
 *  with its version, the last two joined with "and", then the request's summary where it gives
 *  one. */
function approvalQuestion(documents: readonly Json[], summary: string): string {
  const named = documents.map(
    (document) => `${String(document.name)} (version ${String(document.version)})`
  );
  const joined =
    named.length < 2 ? named.join("") : `${named.slice(0, -1).join(", ")} and ${named.at(-1)}`;
  return summary === "" ? `Approve ${joined}?` : `Approve ${joined}? ${summary}`;
}

/** The summary an approval ask's question carries, as Dispatch reads it back
 *  (docs.ApprovalAskSummary): the question past `Approve <documents>?` and a space, for the
 *  documents the ask names or, where it names more than one, for its first alone; "" for a
 *  question that carries none. A question the approval route did not write is a fault of the
 *  stand-in's own, as it is an error of Dispatch's. */
function approvalAskSummary(ask: Json): string {
  const documents = approvalDocuments(ask);
  const question = text(ask.question) ?? "";
  for (const candidate of documents.length > 1 ? [documents, documents.slice(0, 1)] : [documents]) {
    const prefix = approvalQuestion(candidate, "");
    if (question === prefix) return "";
    const summary = question.startsWith(`${prefix} `) ? question.slice(prefix.length + 1) : "";
    if (summary !== "") return summary;
  }
  throw new Error(
    `approval ask ${String(ask.id)} has a question not written by the approval route`
  );
}

/** The escapes Go's strconv.Quote writes as a backslash and a letter. */
const GO_SHORT_ESCAPES: Readonly<Partial<Record<string, string>>> = {
  "\u0007": "\\a",
  "\b": "\\b",
  "\f": "\\f",
  "\n": "\\n",
  "\r": "\\r",
  "\t": "\\t",
  "\v": "\\v",
};

/** `value` as Go's strconv.Quote writes it, which a refusal's `%q` prints: in double quotes, with
 *  `"` and `\` after a backslash, each printable character (strconv.IsPrint: a letter, mark,
 *  number, punctuation or symbol, or the ASCII space) as it is, and each other one as `\a`, `\b`,
 *  `\f`, `\n`, `\r`, `\t` or `\v`, else `\xNN` below the space and for DEL, `\uNNNN` in the basic
 *  plane and `\UNNNNNNNN` past it. A lone surrogate, which Go's JSON decoding reads as U+FFFD, is
 *  written as U+FFFD. */
function goQuote(value: string): string {
  let quoted = "";
  for (const each of value) {
    const character = /^\p{Cs}$/u.test(each) ? "\ufffd" : each;
    if (character === '"' || character === "\\") {
      quoted += `\\${character}`;
      continue;
    }
    if (/^[\p{L}\p{M}\p{N}\p{P}\p{S} ]$/u.test(character)) {
      quoted += character;
      continue;
    }
    const point = character.codePointAt(0) ?? 0;
    quoted +=
      GO_SHORT_ESCAPES[character] ??
      (point < 0x20 || point === 0x7f
        ? `\\x${point.toString(16).padStart(2, "0")}`
        : point > 0xffff
          ? `\\U${point.toString(16).padStart(8, "0")}`
          : `\\u${point.toString(16).padStart(4, "0")}`);
  }
  return `"${quoted}"`;
}

/** The two options of every approval ask, as Dispatch opens one (api/reviews.go
 *  approvalAskOptions; docs ApprovalOptionApprove and ApprovalOptionRequestChanges). An option's
 *  `id` is the block id of the part Dispatch indexes it as, which no write's answer carries and a
 *  read gives once the index reaches the ask (model.AskOption, attachAskPartIDs); the stand-in
 *  indexes no part, so its reads give none, as Dispatch's do before the index reaches the ask. */
const APPROVAL_ASK_OPTIONS: readonly Json[] = [
  { label: "Approve", description: "Approve this version of the document." },
  { label: "Request changes", description: "Say what must change before it can be approved." },
];

/** The members of `model.Issue`, which a write of an issue answers (IssueDetails carries more). */
const ISSUE_MEMBERS = Object.keys(issueFields);

/** The leading bytes of a picture Dispatch stores as an image (PNG, JPEG, GIF, WebP). */
function isPicture(bytes: Uint8Array): boolean {
  const starts = (...prefix: number[]) => prefix.every((byte, index) => bytes[index] === byte);
  return (
    starts(0x89, 0x50, 0x4e, 0x47) ||
    starts(0xff, 0xd8, 0xff) ||
    starts(0x47, 0x49, 0x46, 0x38) ||
    (starts(0x52, 0x49, 0x46, 0x46) && String.fromCharCode(...bytes.subarray(8, 12)) === "WEBP")
  );
}

/** A version of a document the run holds. */
type HeldVersion = {
  readonly number: number;
  /** The version as a read of its document lists it (model.Version): for a captured version the
   *  capture's own entry of it, each member kept (`named`, `size`, `mime`, `sha256` and `token`
   *  among them); for one the run wrote, the members Dispatch gives a version it writes
   *  (`#writeVersion`). */
  readonly listed: Json;
  /** The text of a version the run wrote as a text, which a read of the version answers. */
  readonly markdown?: string;
  /** The bytes and the type of a version the run wrote as a file's. */
  readonly bytes?: Uint8Array;
  readonly mime?: string;
};

/** A document the run uploaded, edited or asked approval of: its artifact as the capture or the
 *  upload made it, every version, and a document's live text with the case's parser's reading of
 *  it. */
type HeldDocument = {
  readonly artifact: Json;
  readonly issueKey: string;
  versions: HeldVersion[];
  /** The live text; undefined for a file, or a captured document whose text the capture lacks. */
  markdown: string | undefined;
  /** The live text as the case's parser reads it (dispatch-blocks.ts): its block ids and blocks,
   *  or the parser's refusal of a captured text; undefined where `markdown` is. */
  text: ParsedText | ParserRefusal | undefined;
  /** The live document token; undefined where the capture names none. */
  token: string | undefined;
  approval: Json | undefined;
};

/** What the capture holds of a captured document's live text (`#capturedParsed`): its read of the
 *  text, the markdown that read holds, and the case's parser's reading of that markdown or its
 *  refusal; each undefined where the capture holds none. */
type CapturedParse = {
  readonly live: Json | undefined;
  readonly markdown: string | undefined;
  readonly text: ParsedText | ParserRefusal | undefined;
};

/** What the run wrote of one issue: the issue a filing made, the fields its writes set over the
 *  captured issue, its documents, comments, messages and asks. */
type IssueState = {
  filed: Json | undefined;
  patch: Json;
  readonly documents: string[];
  readonly comments: Json[];
  readonly messages: Json[];
  readonly asks: Json[];
  writes: number;
};

/** An upload's fields, from its JSON body or its multipart form (`#uploadInput`). */
type UploadInput = {
  readonly name: string | undefined;
  /** The summary Dispatch stores with the version, null where it stores none: where the upload
   *  names none or an empty one (api/artifacts.go uploadArtifact, documentSummary). */
  readonly summary: string | null;
  readonly precondition: unknown;
  readonly actor: Json;
  readonly content:
    | { readonly markdown: string }
    | { readonly bytes: Uint8Array; readonly mime: string };
  readonly kind: string;
  readonly blank: boolean;
};

/** Dispatch's writes and the reads of what they wrote, for one run of a staged case, under the
 *  case's block schema, which its reads hold (block-schema.ts stagedBlockSchema), each read and
 *  write of blocks answered by `build`, the case's parser's build (dispatch-blocks.ts), under that
 *  schema. */
export class ReplayWrites {
  readonly #byPath: ReadonlyMap<string, CapturedRead>;
  readonly #schema: CaseBlockSchema;
  readonly #parser: DispatchParser;
  readonly #at: number;
  readonly #started = performance.now();
  readonly #filed: string[];
  readonly #spares: string[];
  readonly #issues = new Map<string, IssueState>();
  readonly #documents = new Map<string, HeldDocument>();
  /** What the capture holds of each captured document's live text, by artifact id, which the
   *  case's parser reads once (`#capturedParsed`). */
  readonly #capturedParses = new Map<string, CapturedParse>();
  /** The comments the capture holds anchored to each block, by artifact id and then block id
   *  (`#anchoredComments`). */
  #anchored: Map<string, Map<string, number>> | undefined;

  constructor(reads: readonly CapturedRead[], world: AnsweredWorld, build: DispatchBlocks) {
    this.#byPath = new Map(reads.map((read) => [read.path, read]));
    this.#schema = stagedBlockSchema(reads);
    this.#parser = build.under(this.#schema.staged);
    this.#at = Date.parse(world.at);
    this.#filed = [...(world.filed ?? [])];
    this.#spares = [...(world.spareKeys ?? [])];
  }

  /** A made-up time: the case's cut plus the time the run has taken. */
  #now(): string {
    return new Date(this.#at + (performance.now() - this.#started)).toISOString();
  }

  #captured(path: string): unknown {
    const read = this.#byPath.get(path);
    if (read === undefined || read.status !== 200 || !("body" in read)) return undefined;
    return parsedJson(read.body);
  }

  #state(key: string): IssueState {
    let state = this.#issues.get(key);
    if (state === undefined) {
      state = {
        filed: undefined,
        patch: {},
        documents: [],
        comments: [],
        messages: [],
        asks: [],
        writes: 0,
      };
      this.#issues.set(key, state);
    }
    return state;
  }

  /** The issue as the capture and the run's writes leave it (IssueDetails), or undefined where
   *  neither holds it. */
  #issue(key: string): Json | undefined {
    const state = this.#issues.get(key);
    const base = state?.filed ?? this.#captured(`/api/v1/issues/${key}`);
    if (!isJson(base)) return undefined;
    const filedChildren = this.#children(key);
    if (state === undefined && filedChildren.length === 0) return base;
    const listed = Array.isArray(base.artifacts) ? base.artifacts.filter(isJson) : [];
    const children = Array.isArray(base.children) ? base.children : [];
    const openAsks = Array.isArray(base.open_asks) ? base.open_asks : [];
    return {
      ...base,
      ...state?.patch,
      artifacts: this.#withHeld(key, listed),
      children: [...children, ...filedChildren],
      open_asks: [
        ...openAsks,
        ...(state?.asks
          .filter((ask) => ask.state === "open")
          .map((ask) => ({ ...ask, last_reply: null })) ?? []),
      ],
      ...(filedChildren.length === 0 ? {} : { progress: progressWith(key, base, filedChildren) }),
      ...(typeof base.comment_count === "number"
        ? { comment_count: base.comment_count + (state?.comments.length ?? 0) }
        : {}),
    };
  }

  /** `listed`, an issue's documents as a read lists them, with each document the run holds of
   *  issue `key` as it holds it, those it made last. */
  #withHeld(key: string, listed: readonly Json[]): Json[] {
    const held = (this.#issues.get(key)?.documents ?? [])
      .map((id) => this.#documents.get(id))
      .filter((doc) => doc !== undefined);
    return [
      ...listed.map((artifact) => {
        const doc = held.find((entry) => entry.artifact.id === artifact.id);
        return doc === undefined ? artifact : this.#artifact(doc);
      }),
      ...held
        .filter((doc) => !listed.some((artifact) => artifact.id === doc.artifact.id))
        .map((doc) => this.#artifact(doc)),
    ];
  }

  /** Each issue the run filed under `key`, as an issue read lists its children. */
  #children(key: string): Json[] {
    return [...this.#issues.values()]
      .filter((state) => state.filed !== undefined)
      .map((state) => ({ ...state.filed, ...state.patch }))
      .filter((issue) => issue.parent === key)
      .map((issue) => ({
        active_at: issue.updated_at,
        external_links: issue.external_links,
        key: issue.key,
        status: issue.status,
        subtree_done: issue.status === "done" ? 1 : 0,
        subtree_total: 1,
        title: issue.title,
      }));
  }

  /** Whether Legion runs `key`: it, or an issue above it of its own project, carries the label
   *  `legion` in any case (the rule `legion_managed_status` answers by). */
  #legionManaged(key: string): boolean {
    const seen = new Set<string>();
    let at = key;
    let issue = this.#issue(at);
    const project = issue?.project;
    while (issue !== undefined && issue.project === project) {
      const held = modelString(issue, "key", `the read of issue ${at}`, "model.Issue");
      if (seen.has(held)) return false;
      if (
        Array.isArray(issue.labels) &&
        issue.labels.some((label) => /^legion$/i.test(String(label)))
      )
        return true;
      seen.add(held);
      if (typeof issue.parent !== "string") return false;
      at = issue.parent;
      issue = this.#issue(at);
    }
    return false;
  }

  /** A write's `advice` on an issue (WriteAdvice), or nothing for an issue no read holds. */
  #advice(key: string, decisionBlocks = 0): Json {
    const issue = this.#issue(key);
    if (issue === undefined) return {};
    return {
      advice: {
        decision_blocks: decisionBlocks,
        decision_blocks_added: 0,
        issue_status: issue.status,
        legion_managed_status: this.#legionManaged(key),
        session_writes_since_human: this.#state(key).writes,
        your_open_asks: this.#state(key)
          .asks.filter((ask) => ask.state === "open")
          .map((ask) => ({ id: ask.id, question: ask.question })),
      },
    };
  }

  /** The issue a write of it answers (model.Issue). */
  #issueAnswer(key: string): Json {
    const issue = this.#issue(key) ?? {};
    return Object.fromEntries(ISSUE_MEMBERS.map((member) => [member, issue[member] ?? null]));
  }

  #artifact(doc: HeldDocument): Json {
    const latest = doc.versions.at(-1);
    return {
      ...doc.artifact,
      versions: doc.versions.map((version) => version.listed),
      ...(doc.approval === undefined
        ? doc.artifact.kind === "doc" && latest !== undefined
          ? { approval: { state: "draft", latest_version: latest.number } }
          : {}
        : { approval: { ...doc.approval, latest_version: latest?.number ?? 0 } }),
    };
  }

  /** The captured artifact `match` takes, of issue `key` where given, and the issue it is of: as an
   *  issue's read or its documents' list lists it, each of which lists every document of its
   *  issue, else as a read of the document alone holds it, by its id or by its issue and its slug
   *  (`GET /api/v1/artifacts/{id}`, `GET /api/v1/issues/{key}/artifacts/{slug}`: dispatch-http.ts
   *  getArtifact, getIssueArtifact), where it is a document of an issue. */
  #capturedArtifact(
    match: (artifact: Json) => boolean,
    key?: string
  ): { artifact: Json; issueKey: string } | undefined {
    for (const [path, read] of this.#byPath) {
      const owner = /^\/api\/v1\/issues\/([^/?]+)(?:\/artifacts)?$/.exec(path)?.[1];
      if (owner === undefined || (key !== undefined && owner !== key) || read.status !== 200)
        continue;
      const body = this.#captured(path);
      const listed = Array.isArray(body)
        ? body
        : isJson(body) && Array.isArray(body.artifacts)
          ? body.artifacts
          : [];
      const artifact = listed.find((entry): entry is Json => isJson(entry) && match(entry));
      if (artifact !== undefined) return { artifact, issueKey: owner };
    }
    for (const path of this.#byPath.keys()) {
      if (!/^\/api\/v1\/(?:artifacts\/[^/?]+|issues\/[^/?]+\/artifacts\/[^/?]+)$/.test(path))
        continue;
      const artifact = this.#captured(path);
      if (
        isJson(artifact) &&
        typeof artifact.issue_key === "string" &&
        (key === undefined || artifact.issue_key === key) &&
        match(artifact)
      )
        return { artifact, issueKey: artifact.issue_key };
    }
    return undefined;
  }

  /** The document `id` as the run holds it, else as the capture holds it, built afresh at each
   *  call and stored by none (`#capturedDocument`): a write over it stores it at its storing step
   *  (`#store`). */
  #document(id: string): HeldDocument | undefined {
    const held = this.#documents.get(id);
    if (held !== undefined) return held;
    const captured = this.#capturedArtifact((artifact) => artifact.id === id);
    return captured === undefined
      ? undefined
      : this.#capturedDocument(captured.artifact, captured.issueKey);
  }

  /** What the capture holds of document `id`'s live text (CapturedParse): its plain read of the
   *  text, else its `?blocks=true` read; and that read's markdown, read by the case's parser with
   *  each block named by the id the `?blocks=true` read gives the block that stands where it
   *  stands (captured-reads.ts capturedListed), or its refusal. A captured read is the same all
   *  run, so each is read once, and every reader of it meets the same block ids, the ids a block
   *  the capture does not list is given being new each time the parser reads the text: a read of
   *  its blocks before any write over it (`capturedBlocks`), its build for each write over it
   *  (`#capturedDocument`) and the pointer check (`#pointedDocument`). */
  #capturedParsed(id: string): CapturedParse {
    let captured = this.#capturedParses.get(id);
    if (captured === undefined) {
      const withBlocks = this.#captured(`/api/v1/artifacts/${id}/text?blocks=true`);
      const read = this.#captured(`/api/v1/artifacts/${id}/text`) ?? withBlocks;
      const live = isJson(read) ? read : undefined;
      const markdown = text(live?.markdown);
      captured = {
        live,
        markdown,
        text:
          markdown === undefined
            ? undefined
            : this.#parser.blocks(markdown, { listed: capturedListed(markdown, withBlocks) }),
      };
      this.#capturedParses.set(id, captured);
    }
    return captured;
  }

  /** The captured document `artifact` of issue `issueKey`, built afresh and stored nowhere (a write
   *  over it stores it at its storing step, `#store`): its artifact as the capture lists it, each
   *  version as the capture lists it, its live text as the case's parser reads it, and its token
   *  as the capture's read of its text holds it (`#capturedParsed`), else as the entry of its
   *  latest version does (a file's). Each call builds another object, so a write builds it once
   *  and reads each part of it, its token and its blocks among them, from that one object. */
  #capturedDocument(artifact: Json, issueKey: string): HeldDocument {
    const id = modelString(
      artifact,
      "id",
      `a captured document of issue ${issueKey}`,
      "model.Artifact"
    );
    const captured = this.#capturedParsed(id);
    // A document with no version yet, which Dispatch can hold (it refuses an approval request of
    // one 409 NO_VERSION), lists none; each version it lists names its number (model.Version).
    const versions = (Array.isArray(artifact.versions) ? artifact.versions : []).filter(isJson).map(
      (version): HeldVersion => ({
        number: modelInteger(
          version,
          "number",
          `a version of captured document ${id} of issue ${issueKey}`,
          "model.Version"
        ),
        listed: version,
      })
    );
    const { versions: _versions, approval, ...rest } = artifact;
    return {
      artifact: rest,
      issueKey,
      versions,
      markdown: captured.markdown,
      text: captured.text,
      token: text(captured.live?.token) ?? text(versions.at(-1)?.listed.token),
      approval: isJson(approval) ? approval : undefined,
    };
  }

  /**
   * Stores `doc`, the document a write wrote: among the documents the run holds and its issue's,
   * so each later read of it is answered from the run's memory rather than the capture. It is the
   * storing step of each write that writes a document: `#hold` for a new one, and the end of
   * `#upload`, `#edit` and `#requestApproval` for one the run holds or the capture does.
   *
   * No undo backs it: every refusal a write makes (a refusal Dispatch makes, NotAnswered,
   * NotCaptured) comes before its first change of the run's memory, whether this store, an issue
   * state (`#state`), a version (`#writeVersion`) or a key taken (`#takeKey`), so a write refused,
   * answered as not captured or not answered leaves the run's memory as it found it, and each later
   * read answers as though the write never came. Each write keeps that order.
   */
  #store(doc: HeldDocument): void {
    const id = String(doc.artifact.id);
    this.#documents.set(id, doc);
    const state = this.#state(doc.issueKey);
    if (!state.documents.includes(id)) state.documents.push(id);
  }

  /** The document of issue `key` the run holds that `named` takes, if any. */
  #heldNamed(key: string, named: (artifact: Json) => boolean): HeldDocument | undefined {
    for (const id of this.#issues.get(key)?.documents ?? []) {
      const doc = this.#documents.get(id);
      if (doc !== undefined && named(doc.artifact)) return doc;
    }
    return undefined;
  }

  /** The document `name` or its slug names on issue `key`, as the run holds it, else built from the
   *  capture and stored by none (`#capturedDocument`). */
  #documentNamed(key: string, name: string): HeldDocument | undefined {
    const slug = artifactSlug(name);
    const named = (artifact: Json) => artifact.name === name || artifact.slug === slug;
    const held = this.#heldNamed(key, named);
    if (held !== undefined) return held;
    const captured = this.#capturedArtifact(named, key);
    return captured === undefined ? undefined : this.#capturedDocument(captured.artifact, key);
  }

  /** Whether an artifact of issue `key` is the document a block pointer names `document`: the
   *  issue's primary document for `spec`, else the one of that slug. */
  #pointedNamed(key: string, document: string): (artifact: Json) => boolean {
    const primary = document === "spec" ? this.#issue(key)?.primary_artifact_id : undefined;
    return (artifact) =>
      document === "spec"
        ? artifact.primary === true || (typeof primary === "string" && artifact.id === primary)
        : artifact.slug === document;
  }

  /** The document a block pointer names, `document` of issue `key` (#pointedNamed): its artifact
   *  id, and its live text as the case's parser reads it, as the run holds it, else as the capture
   *  holds it (`#capturedParsed`), undefined where neither holds it or the parser refuses it (an
   *  unknown text, block-pointers.ts PointerLookups); undefined where neither the run nor a
   *  captured read of the issue lists it. It takes no captured document into the run's memory. */
  #pointedDocument(
    key: string,
    document: string
  ): { readonly id: unknown; readonly text: ParsedText | undefined } | undefined {
    const named = this.#pointedNamed(key, document);
    const held = this.#heldNamed(key, named);
    if (held !== undefined) return { id: held.artifact.id, text: parsedText(held) };
    const captured = this.#capturedArtifact(named, key)?.artifact;
    if (captured === undefined) return undefined;
    const id = modelString(captured, "id", `a captured document of issue ${key}`, "model.Artifact");
    const read = this.#capturedParsed(id).text;
    return { id, text: read === undefined || isRefusal(read) ? undefined : read };
  }

  /** The issues above `key`, `issue`, `parent` upward, as the capture and the run's writes hold
   *  each (`#issue`), the run's filings and their parents among them; undefined where an issue on
   *  the way up is neither captured nor filed, so what stands above it is unknown. */
  #above(key: string, issue: Json | undefined): string[] | undefined {
    const above: string[] = [];
    for (let at = issue; at !== undefined; ) {
      const parent = at.parent;
      if (typeof parent !== "string" || parent === key || above.includes(parent)) return above;
      above.push(parent);
      at = this.#issue(parent);
    }
    return undefined;
  }

  /** The block pointers `after`, `doc`'s text after a 2xx write, introduces over `prior`, its text
   *  before the write as the case's parser reads it (undefined for a document the write makes, and
   *  for one whose text the parser refuses, which holds no pointer: block-pointers.ts
   *  WritingDocument), that Dispatch's `pmdoc.CheckBlockPointers` would refuse, as far as the
   *  run's memory, the capture and the case's schema tell (block-pointers.ts brokenPointers): it
   *  looks a named document up with `#pointedDocument`, `doc` among them, and the issues above
   *  `doc`'s with `#above`, from `filed` for the issue a filing makes. A write asks it before it
   *  holds anything of what it writes, so a call of the parser that fails here (ParserFailed,
   *  `write`) leaves the write unheld: `doc` may be a document the write makes and `filed` the
   *  issue it files, neither held yet. */
  #brokenPointers(
    doc: HeldDocument,
    after: ParsedText,
    prior: ParsedText | undefined,
    filed?: Json
  ): string[] {
    return brokenPointers(
      { issueKey: doc.issueKey, id: doc.artifact.id, text: after, prior },
      {
        pointedDocument: (key, document) =>
          key === doc.issueKey && this.#pointedNamed(key, document)(doc.artifact)
            ? { id: doc.artifact.id, text: after }
            : this.#pointedDocument(key, document),
        above: (key) =>
          this.#above(key, key === doc.issueKey && filed !== undefined ? filed : this.#issue(key)),
      },
      this.#schema
    );
  }

  /** The `:::check` blocks of `after`, a document's text after a 2xx write the stand-in stores,
   *  that the write stores without the rule of a check block's own attributes: none where the
   *  case's parser holds the write to that rule (dispatch-blocks.ts DispatchBlocks
   *  checksCheckBlocks), else each check block the write adds or changes over `before`, its text
   *  before the write (changedCheckBlocks), every one of them for a document the write makes or
   *  one whose text the stand-in does not hold (undefined). */
  #uncheckedCheckBlocks(before: ParsedText | undefined, after: ParsedText): string[] {
    return this.#parser.build.checksCheckBlocks ? [] : changedCheckBlocks(before, after);
  }

  /** A new document on issue `key`, with no version yet (`#writeVersion` writes its first), which
   *  the run holds once `#hold` takes it. */
  #newDocument(
    key: string,
    project: string,
    name: string,
    slug: string,
    kind: string,
    actor: Json,
    primary = false
  ): HeldDocument {
    const role = primary ? undefined : ROLE_SLUGS[slug];
    const created = this.#now();
    return {
      artifact: {
        created_at: created,
        created_by: actor,
        id: randomUUID(),
        issue_key: key,
        kind,
        name,
        primary,
        project,
        ref_key: `${key}/${slug}`,
        ...(role === undefined ? {} : { role }),
        session_id: null,
        slug,
      },
      issueKey: key,
      versions: [],
      markdown: undefined,
      text: undefined,
      token: undefined,
      approval: undefined,
    };
  }

  /** Holds `doc`, a new document (`#newDocument`), among its issue's documents (`#store`), as its
   *  role's where it has one. */
  #hold(doc: HeldDocument): void {
    this.#store(doc);
    const role = text(doc.artifact.role);
    const member = role === undefined ? undefined : ROLE_MEMBERS[role];
    if (member !== undefined) this.#state(doc.issueKey).patch[member] = String(doc.artifact.id);
  }

  /** The document's next version, of `content`, a text as the case's parser stores it or a file's
   *  bytes, with `summary`, the one Dispatch stores with it or null where it stores none, listed as
   *  Dispatch lists a version it writes (model.Version; docs/mutation.go versionInsert,
   *  api/artifacts.go queueFileVersion): `named` where it stores a summary, its `size`, the bytes
   *  it stores (a text's markdown, a file's bytes), and a file's type, sha256 and token
   *  (model.FileVersionToken). A document's version carries no token, as Dispatch gives none
   *  (model.StateFileTokens): a document's token is its live text's, which `doc.token` holds. */
  #writeVersion(
    doc: HeldDocument,
    actor: Json,
    content: ParsedText | { readonly bytes: Uint8Array; readonly mime: string },
    summary: string | null
  ): HeldVersion {
    const number = (doc.versions.at(-1)?.number ?? 0) + 1;
    const token = tokenOf("bytes" in content ? content.bytes : content.markdown);
    const listed: Json = {
      authors: [actor],
      created_at: this.#now(),
      named: summary !== null,
      number,
      summary,
    };
    const version: HeldVersion =
      "bytes" in content
        ? {
            number,
            listed: {
              ...listed,
              mime: content.mime,
              sha256: hex(content.bytes),
              size: content.bytes.byteLength,
              token,
            },
            bytes: content.bytes,
            mime: content.mime,
          }
        : {
            number,
            listed: { ...listed, size: Buffer.byteLength(content.markdown, "utf8") },
            markdown: content.markdown,
          };
    doc.versions.push(version);
    doc.token = token;
    if (!("bytes" in content)) {
      doc.markdown = content.markdown;
      doc.text = content;
    }
    // The document's approval: an approved one goes stale, and one awaiting a request goes back to
    // the agent. A known difference: Dispatch also moves the open approval ask that names the
    // document to this version (docs.MoveApprovalAsk: that document's `version` in the ask's
    // documents, and its question reworded, edited_at stamped); the stand-in leaves the ask it
    // wrote naming the version it asked about, and a later request renames it (`#requestApproval`).
    if (doc.approval?.state === "approved") doc.approval = { ...doc.approval, state: "stale" };
    else if (doc.approval?.state === "awaiting")
      doc.approval = { ...doc.approval, waiting_on: "agent" };
    return version;
  }

  /** The next key of `project` the case names: of `world.filed` in order, then of
   *  `world.spareKeys`; a filing takes it from them (`#takeKey`) once it files. */
  #nextKey(project: string): string | undefined {
    for (const keys of [this.#filed, this.#spares]) {
      const key = keys.find((each) => issueProject(each) === project);
      if (key !== undefined) return key;
    }
    return undefined;
  }

  /** Takes `key`, the key `#nextKey` gave a filing, from the keys a later filing can get. */
  #takeKey(key: string): void {
    for (const keys of [this.#filed, this.#spares]) {
      const at = keys.indexOf(key);
      if (at !== -1) {
        keys.splice(at, 1);
        return;
      }
    }
  }

  /** The case parser's round-trip answer under the case's block schema, including the handler's
   *  status, headers and body, or the router's fallback when the commit serves no such route. */
  roundTrip(route: string, body: string): RoundTripAnswer {
    return this.#parser.roundTrip(route, body);
  }

  /** A write's answer (`#route`), or 403 REBUILD_WRITE_RECORDED for one the stand-in does not
   *  answer as Dispatch would (`NotAnswered`), or 404 REBUILD_NOT_CAPTURED for one whose object no
   *  captured read holds (`NotCaptured`), with `Idempotency-Key` named back as Dispatch's keyed
   *  layer does, the block pointers an answered write introduced that Dispatch would refuse
   *  (`#brokenPointers`), and the refusal Dispatch's parser made that an answer is, where it is
   *  one. A write refused (a refusal Dispatch makes, NotAnswered) or answered as not captured
   *  (NotCaptured) stores nothing, since each refusal comes before the write changes the run's
   *  memory (`#store`): every later read answers as though the write never came. A write whose path
   *  net/http cannot unescape is answered as net/http answers it, before Dispatch's keyed layer or
   *  its mux sees the request, so with no Idempotency-Key (go-request-path.ts). Any other error, a
   *  call of the case's parser that failed (ParserFailed) among them, is thrown: a fault of the
   *  stand-in's, which gets no answer (dispatch-replay.ts). */
  async write(request: WriteRequest): Promise<WriteOutcome> {
    const segments = goPathSegments(request.url.pathname);
    if (segments === undefined) return { response: badRequestPath(), answered: true };
    const key = request.headers.get(IDEMPOTENCY_KEY_HEADER);
    const headers: Record<string, string> = key === null ? {} : { [IDEMPOTENCY_KEY_HEADER]: key };
    let answer: Answer;
    let named = headers;
    try {
      answer = await this.#route(request, segments);
    } catch (error) {
      if (error instanceof Refused) {
        answer = error.answer;
        if (!error.keyed) named = {};
      } else if (error instanceof NotCaptured) {
        return {
          response: notCapturedAnswer("dispatch", `holds ${error.holds}`, headers),
          captured: false,
          reason: error.message,
        };
      } else if (error instanceof NotAnswered) {
        return {
          response: recordedWriteRefusal("dispatch", headers),
          answered: false,
          reason: error.message,
        };
      } else throw error;
    }
    const { brokenPointers, uncheckedCheckBlocks } = answer;
    return {
      response: Response.json(answer.body, { status: answer.status, headers: named }),
      answered: true,
      ...(brokenPointers.length === 0 ? {} : { brokenPointers }),
      ...(uncheckedCheckBlocks.length === 0 ? {} : { uncheckedCheckBlocks }),
      ...(answer.dispatchRefusal === undefined ? {} : { dispatchRefusal: answer.dispatchRefusal }),
    };
  }

  /** The answer of the write `request` names, `segments` its path's segments (go-request-path.ts
   *  goPathSegments). */
  async #route(request: WriteRequest, segments: readonly string[]): Promise<Answer> {
    const { method, url } = request;
    const [api, v1, kind, id, sub, ...rest] = segments;
    const route = `${method} ${url.pathname}`;
    if (api !== "api" || v1 !== "v1" || rest.length > 0)
      throw new NotAnswered(`${route} is not a write the stand-in answers`);
    const json = (pattern: string) => this.#jsonBody(`${method} ${pattern}`, request.bytes);
    if (kind === "issues" && id === undefined && method === "POST")
      return this.#fileIssue(json("/api/v1/issues"));
    if (kind === "issues" && id !== undefined) {
      if (sub === undefined && method === "PATCH")
        return this.#updateIssue(id, json("/api/v1/issues/{key}"));
      if (sub === "claim" && (method === "POST" || method === "DELETE"))
        return this.#claim(id, actorOf(json("/api/v1/issues/{key}/claim")), method === "DELETE");
      if (sub === "comments" && method === "POST")
        return this.#comment(id, json("/api/v1/issues/{key}/comments"));
      if (sub === "messages" && method === "POST")
        return this.#message(id, json("/api/v1/issues/{key}/messages"));
      if (sub === "artifacts" && method === "POST") {
        // Dispatch refuses an upload to a closed issue before its keyed layer or its handler reads
        // the body, so with no Idempotency-Key named back (artifacts.go
        // refuseUploadToAClosedIssue, refuseOwnerBeforeResolving); an issue no read holds is
        // answered as not captured, before the body as well.
        if (typeof this.#known(id, "upload").closed_at === "string")
          throw new Refused(
            new Answer(409, { code: "ISSUE_CLOSED", error: "issue is closed" }),
            false
          );
        return this.#upload(id, await this.#uploadInput(request));
      }
    }
    if (kind === "artifacts" && id !== undefined && method === "POST") {
      if (sub === "edits") return this.#edit(id, request.bytes);
      if (sub === "approval-requests")
        return this.#requestApproval(id, json("/api/v1/artifacts/{id}/approval-requests"));
    }
    throw new NotAnswered(`${route} is not a write the stand-in answers`);
  }

  /** The JSON object `bytes`, a write's body, holds as `route`, its method and pattern, reads it:
   *  Dispatch's own read refuses what that route refuses (dispatch-blocks.ts `readBody`, the
   *  route's input type and reader), and a body it reads that is no object, such as `null`, reads
   *  as an object with no member, as Go decodes it into the route's input. */
  #jsonBody(route: string, bytes: Uint8Array): Json {
    const body = new TextDecoder().decode(bytes);
    const refused = this.#parser.readBody(route, body);
    if (refused !== undefined) throw parserRefused(refused);
    const parsed = parsedJson(body);
    return isJson(parsed) ? parsed : {};
  }

  /** The issue `key` as a write of it reads it, its captured read or the run's filing of it, each
   *  of which names its project (model.Issue, filed-issue.ts); or not captured where neither holds
   *  it: the capture cannot tell such an issue from one Dispatch held at the cut, and the write is
   *  answered as a read the capture holds no answer of (NotCaptured), whatever status Dispatch
   *  would give it. */
  #known(key: string, what: string): Json {
    const issue = this.#issue(key);
    if (issue === undefined)
      throw new NotCaptured(
        `issue ${key}`,
        `the capture holds no read of ${key}, so the stand-in cannot answer its ${what}`
      );
    return issue;
  }

  /** Whether comment `id` of issue `key` is one the run wrote or a captured read holds: the
   *  issue's comments, or the read of a comment (`GET /api/v1/comments/{id}`, dispatch-http.ts
   *  getComment) as its comment or as one of its replies, where it is a comment of the issue, as
   *  loadOwnedComment reads one (commentHasOwner). */
  #commentKnown(key: string, id: string): boolean {
    if (this.#issues.get(key)?.comments.some((comment) => comment.id === id)) return true;
    const listed = this.#captured(`/api/v1/issues/${key}/comments`);
    if (Array.isArray(listed) && listed.some((comment) => isJson(comment) && comment.id === id))
      return true;
    const ofIssue = (comment: unknown) =>
      isJson(comment) && comment.id === id && comment.issue_key === key;
    return [...this.#byPath.keys()].some((path) => {
      if (!/^\/api\/v1\/comments\/[^/?]+$/.test(path)) return false;
      const read = this.#captured(path);
      return (
        isJson(read) &&
        (ofIssue(read.comment) || (Array.isArray(read.replies) && read.replies.some(ofIssue)))
      );
    });
  }

  /** Whether ask `id` of issue `key` is one the run opened or a captured read holds: the issue's
   *  open asks; a read of its asks under any query (dispatch-http.ts listIssueAsks sends
   *  `?state=`; `?thread=1` lists them too, and `?order=activity` answers a page of their
   *  threads), each of which lists asks of the issue alone; or an ask's own read (`GET
   *  /api/v1/asks/{id}`, dispatch-http.ts getAsk, which `dispatch read dispatch://KEY/ask/<id>`
   *  makes), where it holds an ask of the issue itself, as describeAsk reads one: of `key`, on no
   *  document. An answered ask is in no issue read's open asks, so a reply under one is known only
   *  by these. */
  #askKnown(key: string, id: string): boolean {
    const held = (asks: unknown) =>
      Array.isArray(asks) && asks.some((ask) => isJson(ask) && ask.id === id);
    if (held(this.#issues.get(key)?.asks) || held(this.#issue(key)?.open_asks)) return true;
    const asks = `/api/v1/issues/${key}/asks`;
    return [...this.#byPath.keys()].some((path) => {
      if (path === asks || path.startsWith(`${asks}?`)) {
        const listed = this.#captured(path);
        return held(listed) || (isJson(listed) && held(listed.threads));
      }
      if (!/^\/api\/v1\/asks\/[^/?]+$/.test(path)) return false;
      const read = this.#captured(path);
      return (
        isJson(read) &&
        isJson(read.ask) &&
        read.ask.id === id &&
        read.ask.issue_key === key &&
        (read.ask.artifact_id ?? null) === null
      );
    });
  }

  /** A filing (`POST /api/v1/issues`), answered as Dispatch's create route answers it
   *  (api/issue_create.go). A known difference: Dispatch checks a filing under a parent on the
   *  parent's chain (refuseSpecWriter, spec_writer.go), refusing on an issue Legion runs a session
   *  that is no person and no architect of it or of an issue above it 403
   *  DOCUMENT_WRITER_NOT_ARCHITECT; the check stands on the writer the request's credential proves
   *  (specWriterOf), which no capture holds, and the stand-in does not make it. */
  #fileIssue(input: Json): Answer {
    const project = text(input.project);
    if (!project) throw refusal(400, "INVALID_ISSUE", "every create names its project");
    if (input.external !== undefined)
      throw new NotAnswered("a filing from an external reference is not answered");
    const title = text(input.title) ?? "";
    if (!title.trim()) throw refusal(400, "INVALID_ISSUE", "title is required");
    const parent = text(input.parent) ?? null;
    const above = parent === null ? undefined : this.#known(parent, "child's filing");
    // The spec is seeded as a new document, whose refusal leaves the issue unfiled and its number
    // untaken (issue_create.go SeedText, docs/mutation.go seedRendering).
    const spec = text(input.spec);
    const seeded = this.#parser.seed(spec !== undefined && spec.trim() !== "" ? spec : "");
    if (isRefusal(seeded)) throw parserRefused(seeded);
    const key = this.#nextKey(project);
    if (key === undefined) {
      throw new NotAnswered(
        `no key left for a filing in ${project}: the case's world.filed and world.spareKeys are used up`
      );
    }
    const actor = actorOf(input);
    const created = this.#now();
    const filed = filedIssue(input, { key, project, title, parent, above, actor, created });
    const doc = this.#newDocument(key, project, "spec.md", "spec", "doc", actor, true);
    filed.primary_artifact_id = doc.artifact.id;
    const broken = this.#brokenPointers(doc, seeded, undefined, filed);
    this.#takeKey(key);
    const state = this.#state(key);
    state.filed = filed;
    this.#hold(doc);
    this.#writeVersion(doc, actor, seeded, null);
    state.writes++;
    return new Answer(
      201,
      { ...this.#issueAnswer(key), ...this.#advice(key, askBlocks(seeded)) },
      broken,
      this.#uncheckedCheckBlocks(undefined, seeded)
    );
  }

  /** An update of issue `key` (`PATCH /api/v1/issues/{key}`), laid over its read. A known
   *  difference: Dispatch checks the write's writer (refuseSpecWriterOfIssueWrite, issue_patch.go
   *  writeIssue and status_change.go; refuseSpecWriterOfMovedSubtree for a move under a parent),
   *  refusing on an issue Legion runs a session that is no person and no architect 403
   *  DOCUMENT_WRITER_NOT_ARCHITECT; the check stands on the writer the request's credential proves,
   *  which no capture holds, and the stand-in does not make it. */
  #updateIssue(key: string, input: Json): Answer {
    const issue = this.#known(key, "update");
    const state = this.#state(key);
    const now = this.#now();
    const fields: Json = {};
    for (const member of [
      "title",
      "priority",
      "assignee",
      "route",
      "parent",
      "blocked_by",
      "repo",
      "due_date",
      "external_links",
      "labels",
    ] as const) {
      if (member in input) fields[member] = input[member];
    }
    if (Array.isArray(input.labels_add)) {
      const held = Array.isArray(issue.labels) ? issue.labels : [];
      fields.labels = [...held, ...input.labels_add.filter((label) => !held.includes(label))];
    }
    if (Array.isArray(input.advances))
      fields.advances = input.advances.map((advance) => ({ id: advance, inherited: false }));
    if (isJson(input.components)) {
      fields.components = chosenComponents(input.components);
    }
    if (typeof input.status === "string") {
      fields.status = input.status;
      fields.closed_at = input.status === "done" ? (issue.closed_at ?? now) : null;
    }
    if ("repo" in fields && fields.repo === null) fields.resolved_repo = null;
    if (typeof fields.repo === "string") fields.resolved_repo = fields.repo;
    Object.assign(state.patch, fields, { updated_at: now });
    state.writes++;
    return new Answer(200, { ...this.#issueAnswer(key), ...this.#advice(key) });
  }

  #claim(key: string, actor: Json, release: boolean): Answer {
    this.#known(key, release ? "claim's release" : "claim");
    const state = this.#state(key);
    state.patch.claim = release ? null : { actor, at: this.#now() };
    return new Answer(200, {
      ...this.#issueAnswer(key),
      legion_managed_status: this.#legionManaged(key),
    });
  }

  #comment(key: string, input: Json): Answer {
    // Dispatch takes a suggestion with no body, and refuses any other comment whose body is blank
    // once trimmed (api/comment_create.go createCommentFor).
    const suggestion = input.suggestion !== undefined && input.suggestion !== null;
    const body = text(input.body);
    if (!suggestion && (body === undefined || goTrimSpace(body) === ""))
      throw refusal(400, "INVALID_COMMENT", "comment body is required");
    const issue = this.#known(key, "comment");
    if (suggestion) {
      // A suggestion is the one comment a closed issue refuses, under the owner's lock
      // (lockCommentOwner, refuseClosed), and a closed issue takes every other. The stand-in
      // neither stores a suggestion's proposed edit nor applies one, so it answers no other.
      if (typeof issue.closed_at === "string")
        throw refusal(409, "ISSUE_CLOSED", "issue is closed");
      throw new NotAnswered(
        "a comment's suggestion is a proposed edit, which the stand-in neither stores nor applies"
      );
    }
    const actor = actorOf(input);
    const id = randomUUID();
    let anchor: Json | null = null;
    if (isJson(input.anchor)) {
      if (input.reply_to != null || input.ask_id != null)
        throw refusal(400, "INVALID_COMMENT", "replies cannot carry anchors");
      const artifactRef = String(input.anchor.artifact ?? "").trim();
      if (artifactRef === "") throw refusal(400, "INVALID_ANCHOR", "anchor artifact is required");
      const quote = text(input.anchor.quote);
      const mark = text(input.anchor.mark_id);
      const occurrence =
        typeof input.anchor.occurrence === "number" ? input.anchor.occurrence : undefined;
      const quotePath = quote !== undefined && mark === undefined;
      const markPath = quote === undefined && mark !== undefined && occurrence === undefined;
      if (!quotePath && !markPath)
        throw refusal(
          400,
          "INVALID_ANCHOR",
          "anchor must provide quote with optional occurrence or mark_id"
        );
      if (quote === "") throw refusal(400, "INVALID_ANCHOR", "anchor quote must not be empty");
      if (mark !== undefined && mark.trim() === "")
        throw refusal(400, "INVALID_ANCHOR", "anchor mark_id must not be empty");
      // The document the anchor names on this issue, by id or slug (loadAnchorArtifact), read
      // where the run holds it, else from the capture, which a comment takes into nothing.
      // Dispatch loads it before anything else of the anchor, and answers a reference no
      // document of the issue holds 404 NOT_FOUND (its scan's pgx.ErrNoRows, writeHandlerError).
      // The stand-in holds the issue (`#known`): its read, which lists each of its documents, or
      // its filing, each of whose documents the run holds, so it tells such a reference too.
      const named = (artifact: Json) =>
        artifact.id === artifactRef || artifact.slug === artifactRef;
      const held = this.#heldNamed(key, named);
      const artifact = held?.artifact ?? this.#capturedArtifact(named, key)?.artifact;
      if (artifact === undefined) throw refusal(404, "NOT_FOUND", "not found");
      if (artifact.kind !== "doc")
        throw refusal(400, "NOT_DOCUMENT", "anchors require a document artifact");
      if (quote === undefined)
        throw new NotAnswered("the stand-in holds no browser marks to verify an anchor's mark_id");
      const artifactId = modelString(
        artifact,
        "id",
        `the document the anchor names on issue ${key}`,
        "model.Artifact"
      );
      const live = held === undefined ? this.#capturedParsed(artifactId).text : held.text;
      // The numbers of the document's versions as the run holds them, else as the capture lists
      // them, each named (model.Version). Dispatch pins the anchor to the version its snapshot of
      // the live text returns (anchors.go resolveAnchor, docs SnapshotVersion), once the quote is
      // marked: the newest version where it holds the text, else one it writes; the stand-in pins
      // the newest version it holds. The snapshot reads the newest version first (latestVersion),
      // so for a document with no version yet, which Dispatch can hold (its text read names version
      // null, and it refuses an approval request of one 409 NO_VERSION), the read finds no row and
      // its pgx.ErrNoRows answers the comment 404 NOT_FOUND (writeHandlerError), after the quote's
      // own refusals; the stand-in answers it so and stores nothing. Where it holds no text of such
      // a document, or its parser does not read the captured one, it cannot tell the quote's
      // refusal from that 404, as an edit cannot.
      const numbers =
        held?.versions.map((version) => version.number) ??
        (Array.isArray(artifact.versions) ? artifact.versions.filter(isJson) : []).map((version) =>
          modelInteger(
            version,
            "number",
            `a version of document ${artifactId} of issue ${key}`,
            "model.Version"
          )
        );
      const newest = numbers.at(-1);
      if (newest === undefined && live === undefined)
        throw new NotCaptured(
          `the text of ${artifact.name} on ${key}`,
          `the capture holds no text of ${artifact.name} on ${key}, a document with no version, whose quote Dispatch marks before it refuses the anchor`
        );
      if (newest === undefined && live !== undefined && isRefusal(live))
        throw new NotAnswered(
          `the case's parser (built from ${this.#parser.build.commit}) reads no document of the captured text of ${artifact.name} on ${key}, a document with no version, so the stand-in cannot tell the quote's refusal from Dispatch's 404: ${live.body.error}`
        );
      const anchored =
        live === undefined || isRefusal(live)
          ? { quote, block_id: null }
          : this.#parser.anchor(live, quote, occurrence, id, actor);
      if (isRefusal(anchored)) throw parserRefused(anchored);
      if (newest === undefined) throw refusal(404, "NOT_FOUND", "not found");
      anchor = {
        artifact_id: artifactId,
        block_id: anchored.block_id,
        mark_id: id,
        orphaned: false,
        quote: anchored.quote,
        version: newest,
      };
    }
    // Dispatch reads the comment a reply names and the ask a reply under an ask names, each of
    // this issue (loadOwnedComment, describeAsk): the stand-in answers a reply to one it holds or
    // a captured read lists, and cannot tell any other.
    const replyTo = text(input.reply_to) ?? null;
    if (replyTo !== null && !this.#commentKnown(key, replyTo))
      throw new NotCaptured(
        `comment ${replyTo} of ${key}`,
        `neither the run nor a captured read holds comment ${replyTo} of ${key}, so the stand-in cannot tell the reply's answer`
      );
    const askId = text(input.ask_id) ?? null;
    if (askId !== null && !this.#askKnown(key, askId))
      throw new NotCaptured(
        `ask ${askId} of ${key}`,
        `neither the run nor a captured read holds ask ${askId} of ${key}, so the stand-in cannot tell the reply's answer`
      );
    const turn = text(input.turn) ?? (askId === null ? null : "human");
    const comment: Json = {
      anchor,
      answers: null,
      // The route of an issue's comments stores the comment under its issue alone: its
      // artifact_id is the owning artifact's (owner.ArtifactID), which that route names none of.
      artifact_id: null,
      ask_id: askId,
      author: actor,
      body,
      created_at: this.#now(),
      deleted_at: null,
      deleted_by: null,
      deliveries: null,
      edited_at: null,
      id,
      issue_key: key,
      mentions: Array.isArray(input.mentions)
        ? input.mentions.filter(isJson).map((mention) => ({
            delivery: "pending",
            session_id: null,
            target: String(mention.target),
          }))
        : null,
      reply_block: null,
      reply_to: replyTo,
      resolved: false,
      resolved_at: null,
      resolved_by: null,
      suggestion: null,
      turn,
    };
    const state = this.#state(key);
    state.comments.push(comment);
    state.writes++;
    return new Answer(201, {
      ...comment,
      ...(askId === null ? {} : { ask_waiting_on: turn }),
      ...this.#advice(key),
    });
  }

  #message(key: string, input: Json): Answer {
    const body = text(input.body);
    if (body === undefined || body.trim() === "")
      throw refusal(400, "INVALID_MESSAGE", "body is required");
    this.#known(key, "message");
    const message: Json = {
      author: actorOf(input),
      body,
      broadcast_id: null,
      created_at: this.#now(),
      deleted_at: null,
      deleted_by: null,
      deliveries: null,
      edited_at: null,
      id: randomUUID(),
      in_reply_to: null,
      issue_key: key,
      reply_block: null,
      target: null,
    };
    const state = this.#state(key);
    state.messages.push(message);
    state.writes++;
    return new Answer(201, { ...message, ...this.#advice(key) });
  }

  /** An upload's fields, from its JSON body or its multipart form (`#upload` of dispatch-http.ts). */
  async #uploadInput(request: WriteRequest): Promise<UploadInput> {
    const type = request.headers.get("content-type") ?? "";
    if (type.startsWith("multipart/form-data")) {
      const form = await new Response(request.bytes, {
        headers: { "content-type": type },
      }).formData();
      const file = form.get("file");
      const field = (name: string) => {
        const value = form.get(name);
        return typeof value === "string" ? value : undefined;
      };
      const actor = parsedJson(field("actor") ?? "");
      const precondition = field("precondition");
      if (!(file instanceof Blob))
        throw refusal(
          400,
          "ARTIFACT_INPUT",
          "a multipart upload carries its file in the part file"
        );
      const bytes = new Uint8Array(await file.arrayBuffer());
      const mime = file.type || "application/octet-stream";
      const markdown = mime.startsWith("text/markdown");
      const decoded = markdown ? new TextDecoder().decode(bytes) : undefined;
      return {
        name: field("name"),
        summary: field("summary") || null,
        precondition: precondition === undefined ? undefined : parsedJson(precondition),
        actor: isJson(actor) ? actor : UNKNOWN_ACTOR,
        content: decoded === undefined ? { bytes, mime } : { markdown: decoded },
        kind: markdown ? "doc" : isPicture(bytes) ? "image" : "file",
        blank: false,
      };
    }
    const body = this.#jsonBody("POST /api/v1/issues/{key}/artifacts", request.bytes);
    const content = text(body.content);
    return {
      name: text(body.name),
      summary: text(body.summary) || null,
      precondition: body.precondition ?? undefined,
      actor: actorOf(body),
      content: { markdown: content ?? "" },
      kind: "doc",
      blank: content === undefined || goBlankPattern.test(content),
    };
  }

  /** An upload `input` to issue `key`, answered as Dispatch's upload route answers it
   *  (api/artifacts.go uploadArtifact, storeArtifact). A known difference: Dispatch checks who
   *  writes the issue's spec or Verification document (refuseSpecWriterOfDocument, in
   *  storeArtifact), refusing on an issue Legion runs a session that is no person and no architect
   *  403 DOCUMENT_WRITER_NOT_ARCHITECT; the check stands on the writer the request's credential
   *  proves, which no capture holds, and the stand-in does not make it. */
  #upload(key: string, input: UploadInput): Answer {
    const name = input.name;
    if (!name) throw refusal(400, "ARTIFACT_INPUT", "name is required");
    let precondition: string | undefined;
    if (input.precondition !== undefined && input.precondition !== null) {
      if (!isJson(input.precondition) || Array.isArray(input.precondition.blocks)) {
        throw refusal(
          400,
          "INVALID_PRECONDITION",
          "an upload's precondition names the document token and nothing else"
        );
      }
      precondition = text(input.precondition.document);
      if (!precondition) {
        throw refusal(
          400,
          "INVALID_PRECONDITION",
          "an upload's precondition names the token of the version it replaces as document"
        );
      }
    }
    const project = modelString(
      this.#known(key, "upload"),
      "project",
      `the read of issue ${key}`,
      "model.Issue"
    );
    const holder = this.#documentNamed(key, name);
    if (holder === undefined) {
      if (precondition !== undefined) {
        throw refusal(
          409,
          "PRECONDITION_FAILED",
          `${JSON.stringify(name)} has no token for an upload to name: send it again naming no token`
        );
      }
      const base = artifactSlug(name);
      const taken = new Set(
        [
          ...(this.#issues.get(key)?.documents ?? []).map(
            (id) => this.#documents.get(id)?.artifact.slug
          ),
          ...(this.#capturedIssueSlugs(key) ?? []),
        ].filter((slug) => slug !== undefined)
      );
      let slug = base;
      for (let suffix = 2; taken.has(slug); suffix++) slug = `${base}-${suffix}`;
      const role = ROLE_SLUGS[slug];
      if (input.blank && role !== undefined) {
        throw refusal(
          400,
          "ARTIFACT_ROLE_NAME",
          `${JSON.stringify(name)} gives the slug ${slug}, the slug of the issue's ${role} document, which Dispatch makes itself; give this document another name`
        );
      }
      // A new document is seeded from its text (docs/mutation.go SeedText, seedRendering).
      const content =
        "markdown" in input.content ? this.#parser.seed(input.content.markdown) : input.content;
      if (isRefusal(content)) throw parserRefused(content);
      const doc = this.#newDocument(key, project, name, slug, input.kind, input.actor);
      const broken = "bytes" in content ? [] : this.#brokenPointers(doc, content, undefined);
      // The upload's storing step: each of its refusals is above (`#store`).
      this.#hold(doc);
      const version = this.#writeVersion(doc, input.actor, content, input.summary);
      this.#state(key).writes++;
      return new Answer(
        201,
        {
          artifact: this.#artifact(doc),
          version: version.listed,
          ...this.#advice(key, askBlocks("bytes" in content ? undefined : content)),
        },
        broken,
        "bytes" in content ? [] : this.#uncheckedCheckBlocks(undefined, content)
      );
    }
    const artifact = holder.artifact;
    if (artifact.kind !== input.kind) {
      throw refusal(
        400,
        "ARTIFACT_KIND_MISMATCH",
        `${JSON.stringify(name)} names artifact ${artifact.slug} (${artifact.name}), whose kind is ${artifact.kind}; this upload's kind is ${input.kind}, so it cannot be its next version: give it another name`
      );
    }
    if (input.blank) {
      throw refusal(
        400,
        "ARTIFACT_INPUT",
        `${JSON.stringify(name)} names artifact ${artifact.slug} (${artifact.name}), which exists; a write with no content makes no document and writes no version: edit it with dispatch doc-edit, or give the new document another name`
      );
    }
    if (precondition !== undefined) {
      if (holder.token === undefined)
        throw new NotCaptured(
          `the token of ${artifact.name} on ${key}`,
          `the capture holds no token of ${artifact.name} on ${key}`
        );
      if (precondition !== holder.token) {
        const version = holder.versions.at(-1)?.number ?? 0;
        const what =
          artifact.kind === "doc" ? "document" : artifact.kind === "image" ? "picture" : "file";
        const advice = `read the ${what} with \`dispatch doc-read\`, which prints \`Document token: sha256:…\`, and upload again naming that token as the upload's precondition, \`{"document":"sha256:…"}\``;
        throw refusal(
          409,
          "PRECONDITION_FAILED",
          artifact.kind === "doc"
            ? `document edit precondition failed: document changed; ${advice}`
            : `${what} upload precondition failed: ${JSON.stringify(name)} stands at version ${version}, whose token is not the one this upload names; ${advice}`,
          {
            current: { blocks: [], document: holder.token, version },
            mismatches: [{ current: holder.token, expected: precondition, scope: "document" }],
          }
        );
      }
    }
    // The replacement is parsed against the document it replaces once its token is checked, so a
    // block id the document already names twice is no refusal (docs/mutation.go ReplaceText,
    // pmdoc.ParseForWrite); one whose text the stand-in does not hold, or its parser does not read,
    // is replaced as the most permissive replacement answers (docs.SkillScenariosReplacement).
    const live = parsedText(holder);
    const content =
      "markdown" in input.content
        ? this.#parser.replace(live, input.content.markdown)
        : input.content;
    if (isRefusal(content)) throw parserRefused(content);
    // A document whose text the capture lacks has no prior text to tell its new pointers by; one
    // whose captured text the parser refuses holds no pointer (block-pointers.ts WritingDocument),
    // so each pointer of the replacement is introduced, as Dispatch reads it.
    const broken =
      holder.markdown === undefined || "bytes" in content
        ? []
        : this.#brokenPointers(holder, content, live);
    // The upload's storing step: each of its refusals is above (`#store`).
    const version = this.#writeVersion(holder, input.actor, content, input.summary);
    this.#store(holder);
    this.#state(key).writes++;
    return new Answer(
      201,
      {
        artifact: this.#artifact(holder),
        version: version.listed,
        ...this.#advice(key, askBlocks("bytes" in content ? undefined : content)),
      },
      broken,
      "bytes" in content ? [] : this.#uncheckedCheckBlocks(live, content)
    );
  }

  /** The slugs the captured read of issue `key` lists. */
  #capturedIssueSlugs(key: string): string[] | undefined {
    const issue = this.#captured(`/api/v1/issues/${key}`);
    if (!isJson(issue) || !Array.isArray(issue.artifacts)) return undefined;
    return issue.artifacts
      .filter(isJson)
      .map((artifact) =>
        modelString(artifact, "slug", `a document the read of issue ${key} lists`, "model.Artifact")
      );
  }

  /** The edit `bytes`, a request's body, of document `id`, answered as Dispatch's edit route
   *  answers it (api/artifacts.go editArtifact, applyEdits): its body read, and refused, first, by
   *  Dispatch's own read (dispatch-blocks.ts `editOps`); then the document, a file or an image
   *  refused 400 NOT_DOCUMENT; then its issue, closed refused 409 ISSUE_CLOSED under the owner's
   *  lock before the edit applies (requireOpenOwnerStatus), and one no read holds answered as not
   *  captured, since whether it is closed decides the edit; then the edit, applied by Dispatch's
   *  own edit (dispatch-blocks.ts `edit`), which checks its precondition as ApplyOps does against
   *  the tokens the stand-in's reads give; then its version, which refuses an edit that changes a
   *  document with no version yet and carries no summary 404 NOT_FOUND. A table edit is not
   *  answered, since the stand-in holds none of the comment anchors on a table's rows and columns
   *  Dispatch refuses one by. Dispatch's check of who may write an issue's spec or Verification
   *  document (refuseSpecWriterOfDocument), between the two, stands on the writer the request's
   *  credential proves, which no capture holds, and the stand-in does not make it. */
  #edit(id: string, bytes: Uint8Array): Answer {
    const body = new TextDecoder().decode(bytes);
    const ops = this.#parser.editOps(body);
    if (isRefusal(ops)) throw parserRefused(ops);
    const doc = this.#document(id);
    if (doc === undefined)
      throw new NotCaptured(`document ${id}`, `the capture holds no document ${id}`);
    if (doc.artifact.kind !== "doc")
      throw refusal(400, "NOT_DOCUMENT", "artifact is not a document");
    if (typeof this.#known(doc.issueKey, "edit").closed_at === "string")
      throw refusal(409, "ISSUE_CLOSED", "issue is closed");
    const live = doc.text;
    if (doc.markdown === undefined || doc.token === undefined || live === undefined) {
      throw new NotCaptured(
        `the text of ${doc.artifact.name} on ${doc.issueKey}`,
        `the capture holds no text of ${doc.artifact.name} on ${doc.issueKey}`
      );
    }
    if (isRefusal(live)) {
      throw new NotAnswered(
        `the case's parser (built from ${this.#parser.build.commit}) reads no document of the captured text of ${doc.artifact.name} on ${doc.issueKey}: ${live.body.error}`
      );
    }
    const table = ops.find((op) => op === "delete_row" || op === "delete_column");
    if (table !== undefined)
      throw new NotAnswered(
        `doc-edit's ${table} is a table edit, which the stand-in does not apply`
      );
    const blocks: Record<string, string> = {};
    for (const block of live.blocks) blocks[block.id] ??= tokenOf(block.markdown);
    const edited = this.#parser.edit(live, body, { document: doc.token, blocks });
    if (isRefusal(edited)) throw parserRefused(edited);
    // Dispatch's read took the body as one JSON value, which JSON.parse reads too, unless a closing
    // bracket or brace follows it, which Go's decoder leaves unread (readJSONBody).
    const parsed = parsedJson(body);
    const input = isJson(parsed) ? parsed : {};
    // An edit that changes the text writes a version (api/artifacts.go editArtifact): named with
    // its summary where it carries one that is not blank (docs NamedVersion), numbered past the
    // newest version, or 1 for a document with none (versionSlot), else its snapshot of the live
    // text (SnapshotVersion), which reads the newest version first (latestVersion). For a document
    // with no version yet, which Dispatch can hold (its text read names version null), that read
    // finds no row, its pgx.ErrNoRows answers the edit 404 NOT_FOUND (writeHandlerError), and the
    // edit's transaction does not commit: the stand-in answers it so, after every refusal of the
    // edit's own above, and stores nothing.
    const summary = goTrimSpace(text(input.summary) ?? "") || null;
    if (edited.changed && summary === null && doc.versions.length === 0)
      throw refusal(404, "NOT_FOUND", "not found");
    const broken = edited.changed ? this.#brokenPointers(doc, edited.text, live) : [];
    // The edit's storing step: each of its refusals is above (`#store`).
    const version = edited.changed
      ? this.#writeVersion(doc, actorOf(input), edited.text, summary)
      : undefined;
    this.#store(doc);
    this.#state(doc.issueKey).writes++;
    return new Answer(
      200,
      {
        applied: edited.applied,
        changed: edited.changed,
        // No concurrent change reaches a run's document: none of the edit's text was lost.
        lost_ops: [],
        token: doc.token,
        unchanged_ops: edited.unchanged,
        version: version?.listed ?? null,
        written: edited.written,
        ...this.#advice(doc.issueKey, askBlocks(edited.changed ? edited.text : live)),
      },
      broken,
      edited.changed ? this.#uncheckedCheckBlocks(live, edited.text) : []
    );
  }

  /** An approval request of document `id`, answered as Dispatch's route answers it (api/reviews.go
   *  requestApproval), its body read first (`#jsonBody`) and its refusals in Dispatch's order: a
   *  summary that is blank once trimmed 400 SUMMARY_INPUT; a document no read holds as not
   *  captured (loadArtifact); a file or an image 400 NOT_DOCUMENT; an issue no read holds as not
   *  captured (`#known`), since whether it is closed decides the next; a closed issue 409
   *  ISSUE_CLOSED (requireOpenOwner); a plan 409 PLAN_APPROVED_BY_REVIEW; `include_verification`
   *  on a document that is not its issue's spec 409 NOT_SPEC_DOCUMENT (isSpecDocument); a document
   *  with no version 409 NO_VERSION (settledVersionNumber); with `include_verification`, an issue
   *  with no Verification document 409 NO_VERIFICATION_DOCUMENT, or one whose Verification
   *  document has no version 409 NO_VERSION (verificationDocumentFor); and, past the answer of a
   *  request every document of which stands approved, a renewal of the run's open request that
   *  brings a new summary or another document while it waits on the human 409
   *  APPROVAL_WAITS_ON_HUMAN (renewApprovalAsk). Three refusals of the route the stand-in does not
   *  make, each standing on what it cannot decide: an actor the request's credential does not
   *  prove (requireActor: no capture holds a credential); a summary longer than the bound the
   *  ask's question shares leaves room for (approvalQuestion), and The Spec's form (refuseSpecForm,
   *  spec_form.go), each judged by Dispatch's own code, which the stand-in does not run. */
  #requestApproval(id: string, input: Json): Answer {
    const summary = typeof input.summary === "string" ? goTrimSpace(input.summary) : "";
    if (typeof input.summary === "string" && summary === "")
      throw refusal(
        400,
        "SUMMARY_INPUT",
        "summary is blank; say what the human is approving, or omit it"
      );
    const doc = this.#document(id);
    if (doc === undefined)
      throw new NotCaptured(`document ${id}`, `the capture holds no document ${id}`);
    if (doc.artifact.kind !== "doc")
      throw refusal(400, "NOT_DOCUMENT", "only documents can be approved");
    const issue = this.#known(doc.issueKey, "approval request");
    if (typeof issue.closed_at === "string") {
      throw refusal(409, "ISSUE_CLOSED", "issue is closed");
    }
    if (rolePlayed(doc.artifact) === "plan") {
      throw refusal(
        409,
        "PLAN_APPROVED_BY_REVIEW",
        "a plan is approved by its plan review, not by a person: record it with dispatch plan-approve (POST /api/v1/artifacts/{id}/plan-reviews)"
      );
    }
    if (input.include_verification === true && doc.artifact.primary !== true)
      throw refusal(
        409,
        "NOT_SPEC_DOCUMENT",
        "include_verification asks for the issue's spec and its Verification document together, and this document is not the issue's spec: request approval of it alone"
      );
    const latest = doc.versions.at(-1)?.number;
    if (latest === undefined)
      throw refusal(409, "NO_VERSION", "the document has no settled version to approve yet");
    // The documents the request names, each at its newest version (model.AskApprovalDocument):
    // the document, then, with include_verification, the issue's Verification document, as the
    // documents its read lists and the run holds name it (verificationDocument, documentPlays).
    const named: { readonly doc: HeldDocument; readonly version: number }[] = [
      { doc, version: latest },
    ];
    if (input.include_verification === true) {
      const listed = Array.isArray(issue.artifacts) ? issue.artifacts.filter(isJson) : [];
      const listing = listed.find((artifact) => rolePlayed(artifact) === "verification");
      if (listing === undefined)
        throw refusal(
          409,
          "NO_VERIFICATION_DOCUMENT",
          "the issue has no Verification document to approve beside this one; write verification.md first, or request approval of this document alone"
        );
      const verificationId = modelString(
        listing,
        "id",
        `a document the read of issue ${doc.issueKey} lists`,
        "model.Artifact"
      );
      const verification = this.#document(verificationId);
      if (verification === undefined)
        throw new NotCaptured(
          `document ${verificationId}`,
          `the capture holds no document ${verificationId}`
        );
      const version = verification.versions.at(-1)?.number;
      if (version === undefined)
        throw refusal(
          409,
          "NO_VERSION",
          `${verification.artifact.name} has no settled version to approve yet`
        );
      named.push({ doc: verification, version });
    }
    const documents: Json[] = named.map(({ doc: each, version }) => ({
      artifact_id: String(each.artifact.id),
      name: each.artifact.name,
      version,
      requested_version: version,
    }));
    const actor = actorOf(input);
    const before = doc.approval;
    // An approval of every document the request names, each at its version, needs no request
    // (docs.NamedDocumentsApproved): the answer is the document's approval as it stands.
    const settled = named.every(
      ({ doc: each, version }) =>
        each.approval?.state === "approved" && each.approval.version === version
    );
    // The open request is the run's open approval ask that names any document this one names
    // (docs.OpenApprovalAskForDocuments), stored on its issue alone, with no artifact_id
    // (ownerForArtifact). A request renews it to name each document this one names besides its
    // own, each at its newest version, handed back to the human (renewedApprovalDocuments,
    // handBackApprovalAsk); one whose documents it names already, at those versions, while it
    // waits on the human, stands as it is (200).
    //
    // Two known differences. Dispatch finds the newest open approval ask naming any of these
    // documents among every ask of the issue (docs.OpenApprovalAskForDocuments); the stand-in looks
    // among the asks the run wrote alone, so a request on a document a captured open approval ask
    // names opens a second ask where Dispatch renews the captured one. And Dispatch's renewal
    // (api/reviews.go renewApprovalAsk) keeps the open request's summary where this request names
    // none, keeps each document at the version docs.MoveApprovalAsk moved it to, and rewords the
    // question only for a new summary or another document; the stand-in names each document at
    // its newest version and, where that changes the request or it waits on the agent, rewords it
    // with this request's summary, none where it names none, and hands it back.
    const asks = this.#state(doc.issueKey).asks;
    const open = asks.find(
      (ask) =>
        ask.kind === "approval" &&
        ask.state === "open" &&
        approvalDocuments(ask).some((listed) =>
          documents.some((document) => document.artifact_id === listed.artifact_id)
        )
    );
    // A renewal that brings a new summary, or a document the open request does not name, while
    // that request waits on the human is refused 409 APPROVAL_WAITS_ON_HUMAN in Dispatch's words,
    // quoting the question it asks, after the settled answer above and before anything is stored
    // (renewApprovalAsk); a request that names no summary keeps the open one's
    // (docs.ApprovalAskSummary). Whom the request waits on is the state the stand-in keeps in place
    // of Dispatch's turn rule (askWaitingOn, waitingOnExpression), which reads the version moves
    // docs.MoveApprovalAsk makes: the ask's `waiting_on`, which a request sets to the human, and the
    // approval of each document it names, which a version the run writes leaves waiting on the
    // agent (`#writeVersion`). A reply in the ask's thread moves neither, where Dispatch's request
    // waits on its agent after a session's reply marked `turn: "agent"` (askReplyTurn).
    if (!settled && open !== undefined) {
      const changed =
        (summary !== "" && summary !== approvalAskSummary(open)) ||
        documents.some(
          (document) =>
            !approvalDocuments(open).some((listed) => listed.artifact_id === document.artifact_id)
        );
      const waitsOnHuman =
        open.waiting_on === "human" &&
        approvalDocuments(open).every((listed) => {
          const approval = this.#document(String(listed.artifact_id))?.approval;
          return approval?.ask_id !== open.id || approval?.waiting_on !== "agent";
        });
      if (changed && waitsOnHuman)
        throw refusal(
          409,
          "APPROVAL_WAITS_ON_HUMAN",
          `the approval request already waits on the human, asking ${goQuote(String(open.question))}, and a different summary or another document would rewrite the card they are reading, so nothing was changed; raise what changed with the human first, in the request's thread or as an ask block in the document, and once they have agreed to every point in it and a reply or a new version leaves the request waiting on you, hand it back with the new summary`
        );
    }
    // The request's storing step: each of its refusals is above (`#store`). An answered request
    // stores each document it names whether or not it changes it, as an answered edit does.
    for (const { doc: each } of named) this.#store(each);
    if (settled) {
      return new Answer(200, {
        approval: { ...before, latest_version: latest },
        artifact_id: id,
        ask: null,
        coverage: null,
        coverage_unread: true,
        version: latest,
      });
    }
    const renewed = [
      ...approvalDocuments(open).map(
        (listed) =>
          documents.find((document) => document.artifact_id === listed.artifact_id) ?? {
            ...listed,
            requested_version: listed.version,
          }
      ),
      ...documents.filter(
        (document) =>
          !approvalDocuments(open).some((listed) => listed.artifact_id === document.artifact_id)
      ),
    ];
    const stood =
      open !== undefined &&
      open.waiting_on === "human" &&
      JSON.stringify(approvalDocuments(open)) === JSON.stringify(renewed);
    const ask: Json = open ?? {
      anchor: null,
      answer: null,
      artifact_id: null,
      asked_of: null,
      asked_of_at: null,
      asked_of_by: null,
      author: actor,
      block_id: null,
      created_at: this.#now(),
      edited_at: null,
      id: randomUUID(),
      issue_key: doc.issueKey,
      kind: "approval",
      multiple: false,
      options: APPROVAL_ASK_OPTIONS.map((option) => ({ ...option })),
      question: "",
      state: "open",
      urgency: "high",
    };
    if (!stood) {
      // The request as Dispatch stores it (model.AskApproval): its documents, the first one's
      // artifact, name and versions leading them, and, on a request it opens, the approval a
      // person gave the first one before (openApprovalAsk, docs.LatestApprovedReview), where the
      // document's approval reads as that review's, approved or stale since; one whose latest
      // review requested changes, or that an open request hides, may hold an earlier approval no
      // capture tells, and carries none. Its question names them (docs.ApprovalQuestion).
      const [lead] = renewed;
      const approved =
        open !== undefined
          ? isJson(ask.approval)
            ? ask.approval.approved
            : undefined
          : (before?.state === "approved" || before?.state === "stale") &&
              typeof before.version === "number" &&
              typeof before.at === "string" &&
              isJson(before.by)
            ? { version: before.version, at: before.at, by: before.by }
            : undefined;
      Object.assign(ask, {
        approval: {
          ...lead,
          ...(approved === undefined ? {} : { approved }),
          documents: renewed,
        },
        question: approvalQuestion(renewed, summary),
        waiting_on: "human",
        ...(typeof issue.assignee === "string" ? { waiting_on_person: issue.assignee } : {}),
      });
      if (open === undefined) asks.push(ask);
      // Each document the request names reads as awaiting it, unless it stands approved
      // (api/reviews.go applyApprovals): who asked, the ask, whose turn it is, and, for a request
      // naming more than one document, each of them (scanOpenApprovalRequests).
      for (const document of renewed) {
        const each = this.#document(String(document.artifact_id));
        if (each === undefined || each.approval?.state === "approved") continue;
        const { documents: _documents, ...rest } = each.approval ?? {};
        each.approval = {
          ...rest,
          state: "awaiting",
          requested_by: actor,
          ask_id: ask.id,
          waiting_on: "human",
          ...(renewed.length > 1 ? { documents: renewed } : {}),
        };
        this.#store(each);
      }
      this.#state(doc.issueKey).writes++;
    }
    // The answer's approval is the document's as it stood before the request, as the request
    // leaves it (approvalAfterRequest): awaiting the request, which waits on the human.
    return new Answer(stood ? 200 : 201, {
      approval: {
        ...before,
        state: "awaiting",
        requested_by: actor,
        ask_id: ask.id,
        waiting_on: "human",
        latest_version: latest,
      },
      artifact_id: id,
      ask,
      coverage: null,
      coverage_unread: true,
      version: latest,
    });
  }

  /**
   * The answer the run's writes give a read of `pathname` with `query` (no `as_of`), or undefined
   * where they hold nothing of it: an issue the run filed (its read, its comments, its documents
   * list, and each list of it the writes hold nothing in, empty), the read of an issue whose
   * documents, comments, fields, claim or children the run wrote, laid over its capture, and each
   * read of a document the run uploaded or edited (its artifact, text, blocks and versions) or of
   * a comment it wrote, with the position its anchor's block has in the live text
   * (`#anchorPosition`).
   */
  read(pathname: string, query: URLSearchParams): ServedRead | undefined {
    const segments = goPathSegments(pathname);
    if (segments === undefined) return undefined;
    const [api, v1, kind, id, sub, name, part, ...rest] = segments;
    if (api !== "api" || v1 !== "v1" || id === undefined || rest.length > 0) return undefined;
    const json = (body: unknown, status = 200): ServedRead => ({
      status,
      contentType: "application/json",
      body: JSON.stringify(body),
    });
    if (kind === "issues") {
      const state = this.#issues.get(id);
      const filed = state?.filed !== undefined;
      if (sub === undefined) {
        if (query.size > 0 || (state === undefined && this.#children(id).length === 0)) {
          return undefined;
        }
        const issue = this.#issue(id);
        return issue === undefined ? undefined : json(issue);
      }
      if (sub === "artifacts" && name !== undefined) {
        const doc = this.#heldNamed(
          id,
          (artifact) => artifact.slug === name || (name === "spec" && artifact.primary === true)
        );
        if (doc === undefined) {
          return filed && (part === undefined || part === "text")
            ? json(
                { code: "ARTIFACT_NOT_FOUND", error: `issue ${id} has no document ${name}` },
                404
              )
            : undefined;
        }
        if (part === undefined) return json(this.#artifact(doc));
        if (part === "text") return this.#text(doc, query);
        return undefined;
      }
      if (part !== undefined || name !== undefined) return undefined;
      if (sub === "comments") {
        if (filed) return json(state.comments);
        const captured = this.#captured(`/api/v1/issues/${id}/comments`);
        return state !== undefined && state.comments.length > 0
          ? json([...(Array.isArray(captured) ? captured : []), ...state.comments])
          : undefined;
      }
      if (sub === "artifacts") {
        if (filed) return json(this.#withHeld(id, []));
        const captured = this.#captured(`/api/v1/issues/${id}/artifacts`);
        return state !== undefined && state.documents.length > 0 && Array.isArray(captured)
          ? json(this.#withHeld(id, captured.filter(isJson)))
          : undefined;
      }
      if (!filed) return undefined;
      if (sub === "handoffs") return json([]);
      if (sub === "messages") {
        return json(state.messages.map((message) => ({ message, replies: [] })));
      }
      if (sub === "asks") return json(state.asks);
      if (sub === "events") return json([]);
      return undefined;
    }
    if (kind === "artifacts") {
      const doc = this.#documents.get(id);
      if (doc === undefined) return undefined;
      if (sub === undefined && query.size === 0) return json(this.#artifact(doc));
      if (sub === "text" && name === undefined) return this.#text(doc, query);
      if (sub === "blocks" && name === undefined && query.size === 0) {
        const blocks = this.#blocksOf(id, doc.text);
        return blocks === undefined ? undefined : json(blocks);
      }
      if (sub === "versions" && name !== undefined && part === undefined) {
        const version = doc.versions.find((entry) => String(entry.number) === name);
        if (version?.bytes !== undefined) {
          return {
            status: 200,
            contentType: version.mime ?? "application/octet-stream",
            body: version.bytes,
          };
        }
        if (version?.markdown === undefined) return undefined;
        // A read of one version of a document gives the sha256 of the markdown it answers
        // (api/artifacts.go serveArtifactVersion).
        return json({
          ...version.listed,
          markdown: version.markdown,
          sha256: hex(version.markdown),
        });
      }
      return undefined;
    }
    if (kind === "comments" && sub === undefined && query.size === 0) {
      const comments = [...this.#issues.values()].flatMap((state) => state.comments);
      const comment = comments.find((entry) => entry.id === id);
      if (comment === undefined) return undefined;
      return json({
        comment: { ...comment, ...this.#anchorPosition(comment) },
        replies: comments.filter((entry) => entry.reply_to === id),
      });
    }
    return undefined;
  }

  /** The position GET /api/v1/comments/{id} gives the block of `comment`'s anchor in its
   *  document's live text, computed at the read from the text the stand-in holds now, as
   *  Dispatch's anchorBlock computes it from the live document (dispatch-blocks.ts `position`):
   *  `anchor_block`, `anchor_block_error`, or neither. Nothing for a comment with no anchor, and
   *  nothing where the stand-in holds no text of the document the case's parser reads, where the
   *  comment's anchor names no block either (`#comment`), which Dispatch answers with nothing too. */
  #anchorPosition(comment: Json): AnchorPosition {
    if (!isJson(comment.anchor)) return {};
    const id = String(comment.anchor.artifact_id);
    const live = this.#documents.get(id)?.text ?? this.#capturedParsed(id).text;
    return live === undefined || isRefusal(live) ? {} : this.#parser.position(live, comment.anchor);
  }

  /**
   * The answer the case's parser gives a read of `pathname` with `query` that reads the blocks of
   * a document the case captured and the run has not written, `GET /api/v1/artifacts/{id}/blocks`,
   * which the capture holds no answer of: the blocks of the capture's text of it as the case's
   * parser reads them (`#capturedParsed`), listed as a held document's blocks read lists them
   * (`#blocksOf`), each by the id the capture's `?blocks=true` read gives it where the capture
   * holds that read, so a later write over the document names the same blocks. Undefined for any
   * other read, for a document the run holds, and where the capture holds no text of the document
   * or the parser refuses it. The CLI reads it before an edit and before an approval request.
   */
  capturedBlocks(pathname: string, query: URLSearchParams): ServedRead | undefined {
    const segments = goPathSegments(pathname);
    if (segments === undefined) return undefined;
    const [api, v1, kind, id, sub, ...rest] = segments;
    if (
      api !== "api" ||
      v1 !== "v1" ||
      kind !== "artifacts" ||
      id === undefined ||
      sub !== "blocks" ||
      rest.length > 0 ||
      query.size > 0 ||
      this.#documents.has(id) ||
      this.#byPath.has(pathname)
    )
      return undefined;
    const blocks = this.#blocksOf(id, this.#capturedParsed(id).text);
    return blocks === undefined
      ? undefined
      : { status: 200, contentType: "application/json", body: JSON.stringify(blocks) };
  }

  /** The blocks of document `id`, whose live text the case's parser reads as `text`, as Dispatch's
   *  blocks reads list them (api/artifacts.go getArtifactBlocks, describeBlocks): each block of
   *  `text` (captured-reads.ts blocksOf), with captured and run-written anchored comments
   *  (`#anchoredComments`); undefined where the stand-in holds no text of it, or the parser
   *  refused the captured one. */
  #blocksOf(id: string, text: ParsedText | ParserRefusal | undefined): Json[] | undefined {
    return text === undefined || isRefusal(text)
      ? undefined
      : blocksOf(text, this.#anchoredComments(id));
  }

  /** How many captured and run-written comments anchor to each block of document `id`, as
   *  Dispatch's blocks read counts them (api/artifacts.go blockReferences): each comment, of any
   *  issue, thread or state, whose anchor names the document and a block, counted once however
   *  many captured reads hold it. The capture is counted once (captured-reads.ts
   *  capturedAnchoredComments); the run's comments are added on each read, so a blocks read before
   *  a comment cannot leave its count stale. */
  #anchoredComments(id: string): ReadonlyMap<string, number> {
    this.#anchored ??= capturedAnchoredComments(this.#byPath.keys(), (path) =>
      this.#captured(path)
    );
    const counts = new Map(this.#anchored.get(id));
    for (const state of this.#issues.values()) {
      for (const comment of state.comments) {
        const anchor = isJson(comment.anchor) ? comment.anchor : undefined;
        const block = text(anchor?.block_id);
        if (anchor?.artifact_id === id && block !== undefined && block !== "")
          counts.set(block, (counts.get(block) ?? 0) + 1);
      }
    }
    return counts;
  }

  /** A document's live text (ArtifactText), with its blocks for `?blocks=true` where the case's
   *  parser reads it (`#blocksOf`). */
  #text(doc: HeldDocument, query: URLSearchParams): ServedRead | undefined {
    if (doc.markdown === undefined || doc.token === undefined) return undefined;
    const blocks = query.get("blocks") === "true";
    if ([...query.keys()].some((key) => key !== "blocks")) return undefined;
    const listed = blocks ? this.#blocksOf(String(doc.artifact.id), doc.text) : undefined;
    if (blocks && listed === undefined) return undefined;
    return {
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        asks: [],
        markdown: doc.markdown,
        token: doc.token,
        unsettled: false,
        version: doc.versions.at(-1)?.number ?? null,
        ...(listed === undefined ? {} : { blocks: listed }),
      }),
    };
  }
}

/** A held document's live text as the case's parser reads it; undefined where the stand-in holds
 *  no text of it, or the parser refused the captured one. */
function parsedText(doc: HeldDocument): ParsedText | undefined {
  return doc.text !== undefined && !isRefusal(doc.text) ? doc.text : undefined;
}
