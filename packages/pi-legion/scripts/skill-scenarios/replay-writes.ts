import { isIssueStatus } from "@legion/contracts";
import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts/dispatch-api-constants";
import { goTrimSpace } from "@legion/contracts/go-blank";
import { type MetPaths, namedPaths } from "./approval-paths";
import { requestApproval } from "./approval-request";
import { postComment, postMessage } from "./comment-routes";
import {
  type DispatchBlocks,
  type DispatchParser,
  isRefusal,
  type ParsedText,
  type RoundTripAnswer,
} from "./dispatch-blocks";
import { artifactSlug, modelString } from "./dispatch-model";
import { isV2, refusedAtV2 } from "./dispatch-v2";
import { v1Write, v2WriteAnswer } from "./dispatch-v2-writes";
import { chosenComponents, chosenDependencies, filedIssue } from "./filed-issue";
import { badRequestPath, goPathSegments } from "./go-request-path";
import { parsedJson } from "./json-text";
import type { CapturedRead } from "./owner-cases-contracts";
import { planTasks, type StoredText } from "./plan-tasks";
import { parsedText } from "./replay-document-reads";
import { type AnsweredWorld, type HeldDocument, RunMemory } from "./replay-memory";
import { goQuote, isJson, type Json, text, tokenOf } from "./replay-values";
import type { ApprovalPath, DispatchCodeRefusal } from "./scored-runs-contracts";
import { notCapturedAnswer, recordedWriteRefusal } from "./stand-in-answers";
import { type UploadInput, uploadInput } from "./upload-input";
import {
  Answer,
  actorOf,
  type BodyReads,
  jsonBody,
  NotAnswered,
  NotCaptured,
  parserRefused,
  Refused,
  refusal,
  refuseClosed,
  type WriteRequest,
} from "./write-route";

export type WriteOutcome =
  | {
      readonly response: Response;
      readonly answered: true;
      readonly brokenPointers?: readonly string[];
      readonly uncheckedCheckBlocks?: readonly string[];
      readonly storedText?: StoredText;
      readonly dispatchRefusal?: DispatchCodeRefusal;
      readonly untypedBody?: string;
      readonly approvalPaths?: readonly ApprovalPath[];
    }
  | { readonly response: Response; readonly answered: false; readonly reason: string }
  | { readonly response: Response; readonly captured: false; readonly reason: string };

function storedTextOf(doc: HeldDocument, stored: ParsedText, reference: string | null): StoredText {
  return {
    artifact: String(doc.artifact.id),
    issue: doc.issueKey,
    name: String(doc.artifact.name),
    reference,
    markdown: stored.markdown,
    planTasks: planTasks(stored.blocks),
  };
}

function askBlocks(text: ParsedText | undefined): number {
  return text?.blocks.filter((block) => block.type === "ask").length ?? 0;
}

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

function refuseFileUnderRoleName(
  parser: DispatchParser,
  key: string,
  kind: string,
  name: string,
  found: Json | undefined,
  minted: string
): void {
  if (!parser.build.declares.fileUnderRoleNameRefusal) return;
  const refused = parser.roleName(key, kind, name, found, minted);
  if (refused === undefined) return;
  throw parserRefused(refused);
}

function convertedRole(
  parser: DispatchParser,
  key: string,
  name: string,
  artifact: Json,
  kind: string,
  blank: boolean
): string {
  const role =
    parser.build.declares.roleFileConversion && !blank
      ? parser.documentRole(key, kind, text(artifact.slug) ?? "")
      : undefined;
  if (role === undefined) throw parserRefused(parser.kindMismatch(name, artifact, kind));
  return role;
}

function noTokenRefusal(name: string): Refused {
  return refusal(
    409,
    "PRECONDITION_FAILED",
    `${goQuote(name)} has no token for an upload to name: send it again naming no token`
  );
}

const ISSUE_PATCH_MEMBERS = {
  title: { form: "pointer", copied: true },
  labels: { form: "pointer", copied: true },
  labels_add: { form: "pointer", copied: false },
  route: { form: "pointer", copied: true },
  blocked_by: { form: "pointer", copied: false },
  needs: { form: "pointer", copied: false },
  advances: { form: "pointer", copied: false },
  priority: { form: "raw", copied: true },
  assignee: { form: "raw", copied: true },
  parent: { form: "raw", copied: true },
  repo: { form: "raw", copied: true },
  due_date: { form: "raw", copied: true },
  external_links: { form: "links", copied: true },
} as const satisfies Record<string, { form: "pointer" | "raw" | "links"; copied: boolean }>;

function refuseClosedUpdate(issue: Json, input: Json, status: string | undefined): void {
  const links = Array.isArray(input.external_links) ? input.external_links : undefined;
  const heldLinks = Array.isArray(issue.external_links) ? issue.external_links.filter(isJson) : [];
  const addsLink =
    links?.some((link) => !isJson(link) || !heldLinks.some((held) => held.url === link.url)) ??
    false;
  const others = Object.entries(ISSUE_PATCH_MEMBERS).some(([member, { form }]) =>
    form === "pointer" ? input[member] != null : form === "raw" && Object.hasOwn(input, member)
  );
  if (
    others ||
    addsLink ||
    status === "done" ||
    (status === undefined && input.rank == null && !("components" in input) && links === undefined)
  )
    refuseClosed(issue);
}

const MAY_START_WITH_A_LIST_MARKER = /^\s*[-*+\d]/;

function mayRemoveUnquoted(op: Json): boolean {
  if (op.op === "retype") return true;
  if (op.op === "replace") return (text(op.with) ?? "").includes(":::");
  return (
    op.op === "delete" &&
    (Boolean(text(op.block)) || MAY_START_WITH_A_LIST_MARKER.test(text(op.find) ?? ""))
  );
}

const STATUS_AT_V2: Readonly<Record<string, number>> = { PRECONDITION_REQUIRED: 428 };

export class ReplayWrites {
  readonly memory: RunMemory;
  readonly #parser: DispatchParser;

  constructor(reads: readonly CapturedRead[], world: AnsweredWorld, build: DispatchBlocks) {
    this.memory = new RunMemory(reads, world, build);
    this.#parser = this.memory.parser();
  }

  #uncheckedCheckBlocks(before: ParsedText | undefined, after: ParsedText): string[] {
    return this.#parser.build.checksCheckBlocks || !this.#parser.holdsCheckBlockRule()
      ? []
      : changedCheckBlocks(before, after);
  }

  roundTrip(route: string, body: string): RoundTripAnswer {
    return this.#parser.roundTrip(route, body);
  }

  async write(sent: WriteRequest): Promise<WriteOutcome> {
    const { pathname } = sent.url;
    if (!isV2(pathname) || goPathSegments(pathname) === undefined) return this.#write(sent);
    const key = sent.headers.get(IDEMPOTENCY_KEY_HEADER);
    const headers: Record<string, string> = key === null ? {} : { [IDEMPOTENCY_KEY_HEADER]: key };
    const at = v1Write(sent);
    if ("refused" in at) return { response: at.refused, answered: true };
    if ("reason" in at)
      return {
        response: await refusedAtV2(pathname, recordedWriteRefusal("dispatch", headers)),
        answered: false,
        reason: at.reason,
      };
    const outcome = await this.#write(at.request, true);
    return { ...outcome, response: await v2WriteAnswer(sent.url, outcome.response, this.memory) };
  }

  async #write(request: WriteRequest, atV2 = false): Promise<WriteOutcome> {
    const segments = goPathSegments(request.url.pathname);
    if (segments === undefined) return { response: badRequestPath(), answered: true };
    const key = request.headers.get(IDEMPOTENCY_KEY_HEADER);
    const headers: Record<string, string> = key === null ? {} : { [IDEMPOTENCY_KEY_HEADER]: key };
    let answer: Answer;
    let named = headers;
    const met: MetPaths = new Set();
    const reads: BodyReads = {};
    try {
      answer = await this.#route(request, segments, met, reads, atV2);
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
    const { brokenPointers, uncheckedCheckBlocks, storedText } = answer;
    const approvalPaths = namedPaths(met);
    return {
      response: Response.json(answer.body, { status: answer.status, headers: named }),
      answered: true,
      ...(brokenPointers.length === 0 ? {} : { brokenPointers }),
      ...(uncheckedCheckBlocks.length === 0 ? {} : { uncheckedCheckBlocks }),
      ...(storedText === undefined ? {} : { storedText }),
      ...(answer.dispatchRefusal === undefined ? {} : { dispatchRefusal: answer.dispatchRefusal }),
      ...(reads.untyped === undefined ? {} : { untypedBody: reads.untyped }),
      ...(approvalPaths.length === 0 ? {} : { approvalPaths }),
    };
  }

  async #route(
    request: WriteRequest,
    segments: readonly string[],
    met: MetPaths,
    reads: BodyReads,
    atV2: boolean
  ): Promise<Answer> {
    const { method, url } = request;
    const [api, v1, kind, id, sub, ...rest] = segments;
    const route = `${method} ${url.pathname}`;
    if (api !== "api" || v1 !== "v1" || rest.length > 0)
      throw new NotAnswered(`${route} is not a write the stand-in answers`);
    const json = (pattern: string) =>
      jsonBody(this.#parser, `${method} ${pattern}`, request.bytes, reads);
    if (kind === "issues" && id === undefined && method === "POST")
      return this.#fileIssue(json("/api/v1/issues"), met);
    if (kind === "issues" && id !== undefined) {
      if (sub === undefined && method === "PATCH")
        return this.#updateIssue(id, json("/api/v1/issues/{key}"));
      if (sub === "claim" && (method === "POST" || method === "DELETE"))
        return this.#claim(id, actorOf(json("/api/v1/issues/{key}/claim")), method === "DELETE");
      if (sub === "comments" && method === "POST")
        return postComment(this.memory, this.#parser, id, json("/api/v1/issues/{key}/comments"));
      if (sub === "messages" && method === "POST")
        return postMessage(this.memory, id, json("/api/v1/issues/{key}/messages"));
      if (sub === "artifacts" && method === "POST") return this.#upload(id, request, met);
    }
    if (kind === "artifacts" && id !== undefined && method === "POST") {
      if (sub === "edits") return this.#edit(id, request.bytes, met, reads, atV2);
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

  #fileIssue(input: Json, met: MetPaths): Answer {
    const project = text(input.project);
    if (!project) throw refusal(400, "INVALID_ISSUE", "every create names its project");
    if (input.external !== undefined)
      throw new NotAnswered("a filing from an external reference is not answered");
    const title = goTrimSpace(text(input.title) ?? "");
    if (title === "") throw refusal(400, "INVALID_ISSUE", "title is required");
    const parent = text(input.parent) ?? null;
    const above = parent === null ? undefined : this.memory.known(parent, "child's filing");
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
      this.#uncheckedCheckBlocks(undefined, seeded),
      storedTextOf(doc, seeded, this.memory.reference(doc))
    );
  }

  #updateIssue(key: string, input: Json): Answer {
    const title = typeof input.title === "string" ? goTrimSpace(input.title) : undefined;
    if (title === "") throw refusal(400, "INVALID_ISSUE", "title must not be blank");
    const status = typeof input.status === "string" ? goTrimSpace(input.status) : undefined;
    if (status === "") throw refusal(400, "INVALID_ISSUE", "status must not be blank");
    if (status !== undefined && !isIssueStatus(status))
      throw refusal(400, "INVALID_STATUS", "status is not in the Legion lifecycle");
    const issue = this.memory.known(key, "update");
    refuseClosedUpdate(issue, input, status);
    const now = this.memory.now();
    const fields: Json = {};
    for (const [member, { copied }] of Object.entries(ISSUE_PATCH_MEMBERS)) {
      if (copied && member in input) fields[member] = input[member];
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
    const dependencies = chosenDependencies(input);
    if (dependencies !== undefined) {
      fields.blocked_by = dependencies;
      fields.needs = dependencies;
    }
    if (status !== undefined) {
      fields.status = status;
      fields.closed_at = status === "done" ? (issue.closed_at ?? now) : null;
    }
    if ("repo" in fields && fields.repo === null) fields.resolved_repo = null;
    if (typeof fields.repo === "string") fields.resolved_repo = fields.repo;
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

  async #upload(key: string, request: WriteRequest, met: MetPaths): Promise<Answer> {
    const issue = this.memory.known(key, "upload");
    refuseClosed(issue, false);
    const input = await uploadInput(request, this.#parser);
    const name = input.name;
    if (input.blank && !this.#parser.refusesBlankUploads())
      throw new NotAnswered(
        `the upload of ${name} to ${key} holds no content, which the Dispatch the case's parser was built from refuses in its upload handler (400 ARTIFACT_INPUT), by no function the parser can call`
      );
    let precondition: string | undefined;
    if (input.precondition !== undefined) {
      if (input.kind !== "doc" && this.#parser.build.declares.filePreconditionRefusal)
        throw parserRefused(this.#parser.filePrecondition());
      if (Array.isArray(input.precondition.blocks)) {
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
      const role = this.#parser.documentRole(key, input.kind, slug);
      refuseFileUnderRoleName(this.#parser, key, input.kind, name, undefined, slug);
      if (input.blank && role !== undefined)
        throw parserRefused(this.#parser.createRoleName(name, slug, role));
      return this.#seedUpload(
        this.memory.newDocument(key, project, name, slug, input.kind, input.actor),
        input,
        precondition,
        met
      );
    }
    const held = holder.artifact;
    refuseFileUnderRoleName(this.#parser, key, input.kind, name, held, "");
    if (held.kind !== input.kind) {
      const role = convertedRole(this.#parser, key, name, held, input.kind, input.blank);
      return this.#seedUpload(
        { ...holder, artifact: { ...held, kind: "doc", role } },
        input,
        precondition,
        met,
        holder.versions.map((version) => version.listed)
      );
    }
    if (input.blank) throw parserRefused(this.#parser.blankWrite(name, held));
    const role = text(held.role)
      ? undefined
      : this.#parser.documentRole(key, text(held.kind) ?? "", text(held.slug) ?? "");
    const doc: HeldDocument =
      role === undefined ? holder : { ...holder, artifact: { ...held, role } };
    const artifact = doc.artifact;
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
        const advice = `read the ${what} with \`dispatch doc-read\`, which prints \`Document token: sha256:…\`, and upload again naming that token as \`--precondition-json '{"document":"sha256:…"}'\` (in a call of the API, the same JSON as \`precondition\`)`;
        throw refusal(
          409,
          "PRECONDITION_FAILED",
          artifact.kind === "doc"
            ? `document edit precondition failed: document changed; ${advice}`
            : `${what} upload precondition failed: ${goQuote(name)} stands at version ${version}, whose token is not the one this upload names; ${advice}`,
          {
            current: { blocks: [], document: holder.token, version },
            mismatches: [{ current: holder.token, expected: precondition, scope: "document" }],
          }
        );
      }
    }
    const live = parsedText(holder);
    const content =
      "markdown" in input.content
        ? this.#parser.replace(live, input.content.markdown)
        : input.content;
    if (isRefusal(content)) throw parserRefused(content);
    const broken =
      "bytes" in content || holder.markdown === undefined
        ? []
        : this.memory.brokenPointers(doc, content, live);
    const uploaded = this.memory.artifactRow(doc);
    const version = this.memory.writeVersion(doc, input.actor, content, input.summary, met);
    if (role === undefined) this.memory.store(doc);
    else this.memory.hold(doc);
    this.memory.countWrite(key);
    return new Answer(
      201,
      {
        artifact: uploaded,
        version: version.listed,
        ...this.memory.advice(key, askBlocks("bytes" in content ? undefined : content)),
      },
      broken,
      "bytes" in content ? [] : this.#uncheckedCheckBlocks(live, content),
      "bytes" in content ? undefined : storedTextOf(doc, content, this.memory.reference(doc))
    );
  }

  #seedUpload(
    doc: HeldDocument,
    input: UploadInput,
    precondition: string | undefined,
    met: MetPaths,
    versions?: readonly Json[]
  ): Answer {
    if (precondition !== undefined) throw noTokenRefusal(input.name);
    const content =
      "markdown" in input.content ? this.#parser.seed(input.content.markdown) : input.content;
    if (isRefusal(content)) throw parserRefused(content);
    const broken = "bytes" in content ? [] : this.memory.brokenPointers(doc, content, undefined);
    this.memory.hold(doc);
    const version = this.memory.writeVersion(doc, input.actor, content, input.summary, met);
    this.memory.countWrite(doc.issueKey);
    return new Answer(
      201,
      {
        artifact: {
          ...this.memory.artifactRow(doc),
          ...(versions === undefined ? {} : { versions }),
        },
        version: version.listed,
        ...this.memory.advice(doc.issueKey, askBlocks("bytes" in content ? undefined : content)),
      },
      broken,
      "bytes" in content ? [] : this.#uncheckedCheckBlocks(undefined, content),
      "bytes" in content ? undefined : storedTextOf(doc, content, this.memory.reference(doc))
    );
  }

  #edit(id: string, bytes: Uint8Array, met: MetPaths, reads: BodyReads, atV2: boolean): Answer {
    const body = new TextDecoder().decode(bytes);
    const { ops, untyped } = this.#parser.editOps(body);
    if (untyped) reads.untyped = "POST /api/v1/artifacts/{id}/edits";
    if (isRefusal(ops)) throw parserRefused(ops);
    const doc = this.memory.knownDocument(id);
    if (doc.artifact.kind !== "doc")
      throw refusal(400, "NOT_DOCUMENT", "artifact is not a document");
    refuseClosed(this.memory.known(doc.issueKey, "edit"));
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
    const parsed = parsedJson(body);
    const input = isJson(parsed) ? parsed : {};
    const edits = (Array.isArray(input.ops) ? input.ops : []).filter(isJson);
    if (
      atV2 &&
      !isJson(input.precondition) &&
      edits.some(mayRemoveUnquoted) &&
      !this.#parser.holdsRemovalRule()
    )
      throw new NotAnswered(
        `the case's parser (built from ${this.#parser.build.commit}) has no rule on an edit without a token that may remove text it does not quote, which /api/v2 refuses`
      );
    const blocks: Record<string, string> = Object.create(null);
    for (const block of live.blocks) blocks[block.id] ??= tokenOf(block.markdown);
    const edited = this.#parser.edit(live, body, { document: doc.token, blocks }, atV2);
    if (isRefusal(edited)) {
      const status = atV2 ? STATUS_AT_V2[edited.body.code] : undefined;
      throw parserRefused({ ...edited, status: status ?? edited.status });
    }
    const answersToken =
      !atV2 || (isJson(input.precondition) && Boolean(text(input.precondition.document)));
    const summary = goTrimSpace(text(input.summary) ?? "") || null;
    if (edited.changed && summary === null && doc.versions.length === 0)
      throw refusal(404, "NOT_FOUND", "not found");
    const broken = edited.changed ? this.memory.brokenPointers(doc, edited.text, live) : [];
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
        lost_ops: [],
        ...(answersToken ? { token: doc.token } : {}),
        unchanged_ops: edited.unchanged,
        version: version?.listed ?? null,
        written: edited.written,
        unguarded_blocks: edited.unguarded_blocks,
        ...this.memory.advice(doc.issueKey, askBlocks(edited.changed ? edited.text : live)),
      },
      broken,
      edited.changed ? this.#uncheckedCheckBlocks(live, edited.text) : [],
      edited.changed ? storedTextOf(doc, edited.text, this.memory.reference(doc)) : undefined
    );
  }
}
