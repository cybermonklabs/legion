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
 * - `POST /api/v1/issues/{key}/comments` (`dispatch comment`): comment-routes.ts `postComment`,
 *   which owns its anchor, reply and suggestion refusals.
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
 * - `POST /api/v1/artifacts/{id}/approval-requests` (`dispatch request-approval`):
 *   approval-request.ts `requestApproval`, which owns the request's refusals and its ask.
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
 * (block-schema.ts `stagedBlockSchema`, replay-memory.ts): a write
 * that leaves a document's text (a filing's spec, an upload, an edit) stores the text Dispatch
 * stores, its rendering of what was written, with the blocks and the block ids Dispatch gives it,
 * and each read of the document's blocks lists them, a table with its rows, with the captured and
 * run-written comments anchored to each block; or the write is refused with the status and the
 * body Dispatch answers, stores nothing, and its outcome names that refusal (`dispatchRefusal`:
 * its status, code and words). A read of the blocks of a document the case captured and the run
 * has not written, which the CLI makes before an edit or an approval request, is answered from the
 * capture's text of it (replay-memory.ts `capturedBlocks`).
 *
 * The stand-in refuses no write for its block pointers, as Dispatch's `pmdoc.CheckBlockPointers`
 * (packages/envoy/internal/dispatch/pmdoc/pointers.go) does: it cannot tell a pointer into a
 * document the case never captured from a good one. Each answered 2xx write that leaves a
 * document's text names, beside its answer, each pointer it introduced that Dispatch would refuse,
 * as far as the run's memory, the capture and the case's schema tell (replay-memory.ts
 * `brokenPointers`, block-pointers.ts brokenPointers); the answer is the same whatever it names.
 *
 * Each answered write that meets a path on which the stand-in answers otherwise than Dispatch and
 * keeps the difference names it beside its answer (`approvalPaths`, approval-paths.ts), which
 * changes nothing of the answer: `spec-writer`, for a write that reaches Dispatch's check of who
 * writes an issue's spec or Verification document, which the stand-in does not make (a filing
 * under a parent, an issue update, and an upload or an edit of such a document);
 * `version-under-request` (replay-memory.ts `writeVersion`); and `second-request` and `renewal`
 * (approval-request.ts).
 */

import { isIssueStatus } from "@legion/contracts";
import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts/dispatch-api-constants";
import { goTrimSpace } from "@legion/contracts/go-blank";
import { type MetPaths, namedPaths, specWriterHolds } from "./approval-paths";
import { requestApproval } from "./approval-request";
import { postComment, postMessage } from "./comment-routes";
import {
  type DispatchBlocks,
  type DispatchParser,
  isRefusal,
  type ParsedText,
  type RoundTripAnswer,
} from "./dispatch-blocks";
import { artifactSlug, modelString, ROLE_SLUGS, rolePlayed } from "./dispatch-model";
import { chosenComponents, filedIssue } from "./filed-issue";
import { badRequestPath, goPathSegments } from "./go-request-path";
import { parsedJson } from "./json-text";
import type { CapturedRead } from "./owner-cases-contracts";
import { type AnsweredWorld, parsedText, RunMemory } from "./replay-memory";
import { goQuote, isJson, type Json, text, tokenOf } from "./replay-values";
import type { ApprovalPath, DispatchCodeRefusal } from "./scored-runs-contracts";
import { notCapturedAnswer, recordedWriteRefusal } from "./stand-in-answers";
import { uploadInput } from "./upload-input";
import {
  Answer,
  actorOf,
  jsonBody,
  NotAnswered,
  NotCaptured,
  parserRefused,
  Refused,
  refusal,
  refuseClosed,
  type WriteRequest,
} from "./write-route";

/** A write's answer: answered as Dispatch does (`answered: true`), with, on a 2xx write that
 *  introduced any, the block pointers Dispatch would refuse (`brokenPointers`), each once in
 *  document order, on a 2xx write that added or changed any without the rule of a check block's
 *  own attributes, the ids of those check blocks (`#uncheckedCheckBlocks`), in document order, and
 *  on a write answered with a refusal Dispatch's own code made, that refusal (`dispatchRefusal`),
 *  and on a write that met any, the paths on which the stand-in answers otherwise than Dispatch
 *  (`approvalPaths`, approval-paths.ts); refused as a write the stand-in does not answer
 *  (`answered: false`, NotAnswered), with why; or answered as not captured (`captured: false`,
 *  NotCaptured), with why. */
export type WriteOutcome =
  | {
      readonly response: Response;
      readonly answered: true;
      readonly brokenPointers?: readonly string[];
      readonly uncheckedCheckBlocks?: readonly string[];
      readonly dispatchRefusal?: DispatchCodeRefusal;
      readonly approvalPaths?: readonly ApprovalPath[];
    }
  | { readonly response: Response; readonly answered: false; readonly reason: string }
  | { readonly response: Response; readonly captured: false; readonly reason: string };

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

/** Dispatch's file/image role-name refusal, behind its writer check and before kind comparison
 *  (api/artifacts.go refuseFileUnderRoleName). A minted suffixed slug plays no role. */
function refuseFileUnderRoleName(kind: string, name: string, slug: string, role: string): void {
  if (kind === "doc" || role === "") return;
  const document = `${role}.md`;
  throw refusal(
    400,
    "ARTIFACT_ROLE_NAME",
    `${goQuote(name)} names the issue's ${role} document (${slug}), which holds Markdown: upload it as text/markdown (save it as ${document} and send it with dispatch artifact --name ${document} --path ${document}: its name and its path both end in .md, so every dispatch release sends it as Markdown), or give this file another name`
  );
}

/** Dispatch's writes and, through the run's memory it holds (`memory`, replay-memory.ts), the reads
 *  of what they wrote, for one run of a staged case, under the case's block schema, which its reads
 *  hold (block-schema.ts stagedBlockSchema), each read and write of blocks answered by `build`, the
 *  case's parser's build (dispatch-blocks.ts), under that schema. */
export class ReplayWrites {
  /** The run's memory: what its writes hold over the capture, and the reads served from it. */
  readonly memory: RunMemory;
  readonly #parser: DispatchParser;

  constructor(reads: readonly CapturedRead[], world: AnsweredWorld, build: DispatchBlocks) {
    this.memory = new RunMemory(reads, world, build);
    this.#parser = this.memory.parser();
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

  /** The case parser's round-trip answer under the case's block schema, including the handler's
   *  status, headers and body, or the router's fallback when the commit serves no such route. */
  roundTrip(route: string, body: string): RoundTripAnswer {
    return this.#parser.roundTrip(route, body);
  }

  /** A write's answer (`#route`), or 403 REBUILD_WRITE_RECORDED for one the stand-in does not
   *  answer as Dispatch would (`NotAnswered`), or 404 REBUILD_NOT_CAPTURED for one whose object no
   *  captured read holds (`NotCaptured`), with `Idempotency-Key` named back as Dispatch's keyed
   *  layer does, the block pointers an answered write introduced that Dispatch would refuse
   *  (`brokenPointers`), the refusal Dispatch's parser made that an answer is, where it is one, and
   *  the paths an answered write met on which the stand-in answers otherwise than Dispatch
   *  (`approvalPaths`, approval-paths.ts), which a write answered as not captured or not answered
   *  names none of. A write refused (a refusal Dispatch makes, NotAnswered) or answered as not
   *  captured (NotCaptured) stores nothing, since each refusal comes before the write changes the
   *  run's memory (`store`): every later read answers as though the write never came. A write
   *  whose path net/http cannot unescape is answered as net/http answers it, before Dispatch's
   *  keyed layer or its mux sees the request, so with no Idempotency-Key (go-request-path.ts). Any
   *  other error, a call of the case's parser that failed (ParserFailed) among them, is thrown: a
   *  fault of the stand-in's, which gets no answer (dispatch-replay.ts). */
  async write(request: WriteRequest): Promise<WriteOutcome> {
    const segments = goPathSegments(request.url.pathname);
    if (segments === undefined) return { response: badRequestPath(), answered: true };
    const key = request.headers.get(IDEMPOTENCY_KEY_HEADER);
    const headers: Record<string, string> = key === null ? {} : { [IDEMPOTENCY_KEY_HEADER]: key };
    let answer: Answer;
    let named = headers;
    const met: MetPaths = new Set();
    try {
      answer = await this.#route(request, segments, met);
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
    const approvalPaths = namedPaths(met);
    return {
      response: Response.json(answer.body, { status: answer.status, headers: named }),
      answered: true,
      ...(brokenPointers.length === 0 ? {} : { brokenPointers }),
      ...(uncheckedCheckBlocks.length === 0 ? {} : { uncheckedCheckBlocks }),
      ...(answer.dispatchRefusal === undefined ? {} : { dispatchRefusal: answer.dispatchRefusal }),
      ...(approvalPaths.length === 0 ? {} : { approvalPaths }),
    };
  }

  /** The answer of the write `request` names, `segments` its path's segments (go-request-path.ts
   *  goPathSegments), each path it meets on which the stand-in answers otherwise than Dispatch
   *  added to `met` (approval-paths.ts). */
  async #route(request: WriteRequest, segments: readonly string[], met: MetPaths): Promise<Answer> {
    const { method, url } = request;
    const [api, v1, kind, id, sub, ...rest] = segments;
    const route = `${method} ${url.pathname}`;
    if (api !== "api" || v1 !== "v1" || rest.length > 0)
      throw new NotAnswered(`${route} is not a write the stand-in answers`);
    const json = (pattern: string) => jsonBody(this.#parser, `${method} ${pattern}`, request.bytes);
    if (kind === "issues" && id === undefined && method === "POST")
      return this.#fileIssue(json("/api/v1/issues"), met);
    if (kind === "issues" && id !== undefined) {
      if (sub === undefined && method === "PATCH")
        return this.#updateIssue(id, json("/api/v1/issues/{key}"), met);
      if (sub === "claim" && (method === "POST" || method === "DELETE"))
        return this.#claim(id, actorOf(json("/api/v1/issues/{key}/claim")), method === "DELETE");
      if (sub === "comments" && method === "POST")
        return postComment(this.memory, this.#parser, id, json("/api/v1/issues/{key}/comments"));
      if (sub === "messages" && method === "POST")
        return postMessage(this.memory, id, json("/api/v1/issues/{key}/messages"));
      if (sub === "artifacts" && method === "POST") return this.#upload(id, request, met);
    }
    if (kind === "artifacts" && id !== undefined && method === "POST") {
      if (sub === "edits") return this.#edit(id, request.bytes, met);
      if (sub === "approval-requests")
        return requestApproval(
          this.memory,
          id,
          json("/api/v1/artifacts/{id}/approval-requests"),
          met
        );
    }
    throw new NotAnswered(`${route} is not a write the stand-in answers`);
  }

  /** A filing (`POST /api/v1/issues`), answered as Dispatch's create route answers it
   *  (api/issue_create.go). A known difference: Dispatch checks a filing under a parent on the
   *  parent's chain (refuseSpecWriter, spec_writer.go), refusing on an issue Legion runs a session
   *  that is no person and no architect of it or of an issue above it 403
   *  DOCUMENT_WRITER_NOT_ARCHITECT; the check stands on the writer the request's credential proves
   *  (specWriterOf), which no capture holds, and the stand-in does not make it: it marks a filing
   *  under a parent that reaches the check, before its spec is seeded, `spec-writer`
   *  (approval-paths.ts). */
  #fileIssue(input: Json, met: MetPaths): Answer {
    const project = text(input.project);
    if (!project) throw refusal(400, "INVALID_ISSUE", "every create names its project");
    if (input.external !== undefined)
      throw new NotAnswered("a filing from an external reference is not answered");
    const title = goTrimSpace(text(input.title) ?? "");
    if (title === "") throw refusal(400, "INVALID_ISSUE", "title is required");
    const parent = text(input.parent) ?? null;
    const above = parent === null ? undefined : this.memory.known(parent, "child's filing");
    if (parent !== null) met.add("spec-writer");
    // The spec is seeded as a new document, whose refusal leaves the issue unfiled and its number
    // untaken (issue_create.go SeedText, docs/mutation.go seedRendering).
    const spec = text(input.spec);
    const seeded = this.#parser.seed(spec !== undefined && spec.trim() !== "" ? spec : "");
    if (isRefusal(seeded)) throw parserRefused(seeded);
    const key = this.memory.nextKey(project);
    if (key === undefined) {
      throw new NotAnswered(
        `no key left for a filing in ${project}: the case's world.filed and world.spareKeys are used up`
      );
    }
    const actor = actorOf(input);
    const created = this.memory.now();
    const filed = filedIssue(input, { key, project, title, parent, above, actor, created });
    const doc = this.memory.newDocument(key, project, "spec.md", "spec", "doc", actor, true);
    filed.primary_artifact_id = doc.artifact.id;
    const broken = this.memory.brokenPointers(doc, seeded, undefined, filed);
    this.memory.takeKey(key);
    this.memory.fileIssue(key, filed);
    this.memory.hold(doc);
    this.memory.writeVersion(doc, actor, seeded, null, met);
    this.memory.countWrite(key);
    return new Answer(
      201,
      { ...this.memory.issueAnswer(key), ...this.memory.advice(key, askBlocks(seeded)) },
      broken,
      this.#uncheckedCheckBlocks(undefined, seeded)
    );
  }

  /** An update of issue `key` (`PATCH /api/v1/issues/{key}`), laid over its read. A known
   *  difference: Dispatch checks the write's writer (refuseSpecWriterOfIssueWrite, issue_patch.go
   *  writeIssue and status_change.go; refuseSpecWriterOfMovedSubtree for a move under a parent),
   *  refusing on an issue Legion runs a session that is no person and no architect 403
   *  DOCUMENT_WRITER_NOT_ARCHITECT; the check stands on the writer the request's credential proves,
   *  which no capture holds, and the stand-in does not make it: it marks an answered update
   *  `spec-writer` (approval-paths.ts) at that check's call, before the row is changed. */
  #updateIssue(key: string, input: Json, met: MetPaths): Answer {
    const title = typeof input.title === "string" ? goTrimSpace(input.title) : undefined;
    if (title === "") throw refusal(400, "INVALID_ISSUE", "title must not be blank");
    const status = typeof input.status === "string" ? goTrimSpace(input.status) : undefined;
    if (status === "") throw refusal(400, "INVALID_ISSUE", "status must not be blank");
    if (status !== undefined && !isIssueStatus(status))
      throw refusal(400, "INVALID_STATUS", "status is not in the Legion lifecycle");
    const issue = this.memory.known(key, "update");
    // issue_patch.go writeIssue: pointer fields count only when non-null; raw tri-state fields
    // count when provided, even as null. A reopen takes no otherwise-forbidden field beside it.
    const links = Array.isArray(input.external_links) ? input.external_links : undefined;
    const heldLinks = Array.isArray(issue.external_links)
      ? issue.external_links.filter(isJson)
      : [];
    const addsLink =
      links?.some((link) => !isJson(link) || !heldLinks.some((held) => held.url === link.url)) ??
      false;
    const others =
      ["title", "labels", "labels_add", "route", "blocked_by", "advances"].some(
        (member) => input[member] !== undefined && input[member] !== null
      ) ||
      ["priority", "assignee", "parent", "repo", "due_date"].some((member) => member in input) ||
      addsLink;
    if (
      others ||
      status === "done" ||
      (status === undefined &&
        input.rank == null &&
        !("components" in input) &&
        links === undefined)
    )
      refuseClosed(issue);
    const now = this.memory.now();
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
    if (title !== undefined) fields.title = title;
    if (Array.isArray(input.labels_add)) {
      const held = Array.isArray(issue.labels) ? issue.labels : [];
      fields.labels = [...held, ...input.labels_add.filter((label) => !held.includes(label))];
    }
    if (Array.isArray(input.advances))
      fields.advances = input.advances.map((advance) => ({ id: advance, inherited: false }));
    if (isJson(input.components)) {
      fields.components = chosenComponents(input.components);
    }
    if (status !== undefined) {
      fields.status = status;
      fields.closed_at = status === "done" ? (issue.closed_at ?? now) : null;
    }
    if ("repo" in fields && fields.repo === null) fields.resolved_repo = null;
    if (typeof fields.repo === "string") fields.resolved_repo = fields.repo;
    met.add("spec-writer");
    this.memory.patchIssue(key, { ...fields, updated_at: now });
    this.memory.countWrite(key);
    return new Answer(200, { ...this.memory.issueAnswer(key), ...this.memory.advice(key) });
  }

  #claim(key: string, actor: Json, release: boolean): Answer {
    this.memory.known(key, release ? "claim's release" : "claim");
    this.memory.patchIssue(key, { claim: release ? null : { actor, at: this.memory.now() } });
    return new Answer(200, {
      ...this.memory.issueAnswer(key),
      legion_managed_status: this.memory.legionManaged(key),
    });
  }

  /** An upload request to issue key, answered as Dispatch's upload route answers it
   *  (api/artifacts.go uploadArtifact, storeArtifact). A known difference: Dispatch checks who
   *  writes the issue's spec or Verification document (refuseSpecWriterOfDocument, in
   *  storeArtifact), refusing on an issue Legion runs a session that is no person and no architect
   *  403 DOCUMENT_WRITER_NOT_ARCHITECT; the check stands on the writer the request's credential
   *  proves, which no capture holds, and the stand-in does not make it: it marks an upload of such
   *  a document that reaches the check `spec-writer` (approval-paths.ts specWriterHolds). */
  async #upload(key: string, request: WriteRequest, met: MetPaths): Promise<Answer> {
    const issue = this.memory.known(key, "upload");
    // refuseUploadToAClosedIssue runs before the keyed layer reads the body.
    refuseClosed(issue, false);
    const input = await uploadInput(request, this.#parser);
    const name = input.name;
    if (name === "") throw refusal(400, "INVALID_ARTIFACT", "artifact name is required");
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
    const project = modelString(issue, "project", `the read of issue ${key}`, "model.Issue");
    const holder = this.memory.documentNamed(key, name);
    if (holder === undefined) {
      const base = artifactSlug(name);
      const taken = this.memory.takenSlugs(key);
      let slug = base;
      for (let suffix = 2; taken.has(slug); suffix++) slug = `${base}-${suffix}`;
      const role = ROLE_SLUGS[slug];
      // Dispatch checks who writes a new Verification document once it has refused a blank upload
      // under a role's slug and before it refuses a token named for a document it makes
      // (storeArtifact).
      if (!input.blank && specWriterHolds({ slug })) met.add("spec-writer");
      refuseFileUnderRoleName(input.kind, name, slug, role ?? "");
      if (precondition !== undefined) {
        throw refusal(
          409,
          "PRECONDITION_FAILED",
          `${JSON.stringify(name)} has no token for an upload to name: send it again naming no token`
        );
      }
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
      const doc = this.memory.newDocument(key, project, name, slug, input.kind, input.actor);
      const broken = "bytes" in content ? [] : this.memory.brokenPointers(doc, content, undefined);
      // The upload's storing step: each of its refusals is above (`store`).
      this.memory.hold(doc);
      const version = this.memory.writeVersion(doc, input.actor, content, input.summary, met);
      this.memory.countWrite(key);
      return new Answer(
        201,
        {
          artifact: this.memory.artifact(doc),
          version: version.listed,
          ...this.memory.advice(key, askBlocks("bytes" in content ? undefined : content)),
        },
        broken,
        "bytes" in content ? [] : this.#uncheckedCheckBlocks(undefined, content)
      );
    }
    const artifact = holder.artifact;
    // The file-role check reaches the writer check before kind comparison.
    const role = rolePlayed(artifact);
    if (input.kind !== "doc" && role === "verification") met.add("spec-writer");
    refuseFileUnderRoleName(input.kind, name, String(artifact.slug), role);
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
    if (specWriterHolds(artifact)) met.add("spec-writer");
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
        : this.memory.brokenPointers(holder, content, live);
    // The upload's storing step: each of its refusals is above (`store`).
    const version = this.memory.writeVersion(holder, input.actor, content, input.summary, met);
    this.memory.store(holder);
    this.memory.countWrite(key);
    return new Answer(
      201,
      {
        artifact: this.memory.artifact(holder),
        version: version.listed,
        ...this.memory.advice(key, askBlocks("bytes" in content ? undefined : content)),
      },
      broken,
      "bytes" in content ? [] : this.#uncheckedCheckBlocks(live, content)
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
   *  credential proves, which no capture holds, and the stand-in does not make it: it marks an
   *  edit of such a document that reaches the check `spec-writer` (approval-paths.ts
   *  specWriterHolds). */
  #edit(id: string, bytes: Uint8Array, met: MetPaths): Answer {
    const body = new TextDecoder().decode(bytes);
    const ops = this.#parser.editOps(body);
    if (isRefusal(ops)) throw parserRefused(ops);
    const doc = this.memory.knownDocument(id);
    if (doc.artifact.kind !== "doc")
      throw refusal(400, "NOT_DOCUMENT", "artifact is not a document");
    refuseClosed(this.memory.known(doc.issueKey, "edit"));
    if (specWriterHolds(doc.artifact)) met.add("spec-writer");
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
    const broken = edited.changed ? this.memory.brokenPointers(doc, edited.text, live) : [];
    // The edit's storing step: each of its refusals is above (`store`).
    const version = edited.changed
      ? this.memory.writeVersion(doc, actorOf(input), edited.text, summary, met)
      : undefined;
    this.memory.store(doc);
    this.memory.countWrite(doc.issueKey);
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
        ...this.memory.advice(doc.issueKey, askBlocks(edited.changed ? edited.text : live)),
      },
      broken,
      edited.changed ? this.#uncheckedCheckBlocks(live, edited.text) : []
    );
  }
}
