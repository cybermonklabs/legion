/**
 * The run's memory of the Dispatch replay stand-in's answered writes (replay-writes.ts), and the
 * reads served from it (`RunMemory`): what the run's writes hold of each issue and document over
 * the case's capture; the lookups of what the run and the capture hold, through which each write
 * route reads what it writes over and stores what it wrote; and the answers the run gives a read
 * of what it wrote (`read`) and of the blocks of a document the case captured and the run has not
 * written (`capturedBlocks`), which dispatch-replay.ts asks with no write. It answers no write.
 */
import { randomUUID } from "node:crypto";
import { issueProject } from "@legion/contracts";
import type { MetPaths } from "./approval-paths";
import { brokenPointers } from "./block-pointers";
import { type CaseBlockSchema, stagedBlockSchema } from "./block-schema";
import {
  capturedArtifact,
  capturedAskKnown,
  capturedAsks,
  capturedCommentKnown,
} from "./captured-lookups";
import {
  type AnchorPosition,
  type DispatchBlocks,
  type DispatchParser,
  isRefusal,
  type ParsedText,
  type ParserRefusal,
} from "./dispatch-blocks";
import {
  ISSUE_MEMBERS,
  modelInteger,
  modelString,
  OMITTED_ISSUE_MEMBERS,
  progressWith,
  ROLE_MEMBERS,
  rolePlayed,
} from "./dispatch-model";
import { goPathSegments } from "./go-request-path";
import { issueAsksRead } from "./issue-asks";
import { openApprovalNames } from "./issue-entries";
import { parsedJson } from "./json-text";
import type { CapturedRead } from "./owner-cases-contracts";
import { type CapturedParse, parsedText, ReplayDocumentReads } from "./replay-document-reads";
import { hex, isJson, type Json, text, tokenOf } from "./replay-values";
import { jsonRead, type ServedRead } from "./stand-in-answers";
import { NotCaptured } from "./write-route";

/** What a case gives its answered writes beside its capture. */
export type AnsweredWorld = {
  /** The case's cut: the made-up times run on from it. */
  readonly at: string;
  /** The keys the real turn's filings got, in order. */
  readonly filed?: readonly string[];
  /** Keys no issue holds, for each filing past `filed`. */
  readonly spareKeys?: readonly string[];
};

/** A version of a document the run holds, with its write's renderer stamp where it had one. */
type HeldVersion = {
  readonly number: number;
  /** The version as a read of its document lists it (model.Version): for a captured version the
   *  capture's own entry of it, each member kept (`named`, `size`, `mime`, `sha256` and `token`
   *  among them); for one the run wrote, the members Dispatch gives a version it writes
   *  (`writeVersion`). */
  readonly listed: Json;
  /** The text of a version the run wrote as a text, which a read of the version answers. */
  readonly markdown?: string;
  /** A text's own stamp from the served build, null where that build stamps no versions.
   *  Captured versions and versions stored as bytes carry none here. */
  readonly rendererVersion?: number | null;
  /** The bytes and the type of a version the run wrote as a file's. */
  readonly bytes?: Uint8Array;
  readonly mime?: string;
};

/** A document the run uploaded, edited or asked approval of: its artifact as the capture or the
 *  upload made it, every version, and a document's live text with the case's parser's reading of
 *  it. */
export type HeldDocument = {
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

/** The run's memory, for one run of a staged case, under the case's block schema, which its reads
 *  hold (block-schema.ts stagedBlockSchema), each read of blocks answered by `build`, the case's
 *  parser's build under that schema (dispatch-blocks.ts). */
export class RunMemory {
  readonly #byPath: ReadonlyMap<string, CapturedRead>;
  readonly #capturedApprovalAsks: readonly Json[];
  readonly #schema: CaseBlockSchema;
  readonly #parser: DispatchParser;
  readonly #at: number;
  readonly #started = performance.now();
  readonly #filed: string[];
  readonly #spares: string[];
  readonly #issues = new Map<string, IssueState>();
  readonly #documents = new Map<string, HeldDocument>();
  readonly #documentReads: ReplayDocumentReads;

  constructor(reads: readonly CapturedRead[], world: AnsweredWorld, build: DispatchBlocks) {
    this.#byPath = new Map(reads.map((read) => [read.path, read]));
    const asks = capturedAsks(this.#byPath.keys(), (path) => this.#captured(path));
    this.#capturedApprovalAsks = asks.filter(
      (ask) => ask.kind === "approval" && ask.state === "open"
    );
    this.#schema = stagedBlockSchema(reads);
    this.#parser = build.under(this.#schema.staged);
    this.#at = Date.parse(world.at);
    this.#filed = [...(world.filed ?? [])];
    this.#spares = [...(world.spareKeys ?? [])];
    this.#documentReads = new ReplayDocumentReads({
      byPath: this.#byPath,
      parser: this.#parser,
      documents: this.#documents,
      issues: this.#issues,
      asks,
      captured: (path) => this.#captured(path),
      pointedNamed: (key, document) => this.#pointedNamed(key, document),
      capturedArtifact: (match, key) => this.capturedArtifact(match, key),
    });
  }

  /** The case's parser under its block schema, shared with the write routes. */
  parser(): DispatchParser {
    return this.#parser;
  }

  /** A replay-built approval at `latest`, with a carry version only where the served model
   *  declares it: the held value, else null because the run records no carry. Captured answers
   *  served without rebuilding keep their own keys. */
  answeredApproval(approval: Json | undefined, latest: number): Json {
    const { carries_version: carriesVersion, ...held } = approval ?? {};
    return {
      ...held,
      latest_version: latest,
      ...(this.#parser.build.declares.approvalCarriesVersion
        ? { carries_version: carriesVersion ?? null }
        : {}),
    };
  }

  /** A made-up time: the case's cut plus the time the run has taken. */
  now(): string {
    return new Date(this.#at + (performance.now() - this.#started)).toISOString();
  }

  #captured(path: string): unknown {
    const read = this.#byPath.get(path);
    if (read === undefined || read.status !== 200 || !("body" in read)) return undefined;
    return parsedJson(read.body);
  }

  /** The id of each approval ask the run opened (approval-request.ts), which a read that holds one
   *  is marked for (approval-paths.ts readPaths). */
  openedAsks(): Set<unknown> {
    return new Set([...this.#issues.values()].flatMap((state) => state.asks.map((ask) => ask.id)));
  }

  /** Whether the run or a captured read holds an open approval request naming a document. */
  hasOpenApprovalRequest(documents: readonly HeldDocument[]): boolean {
    const ids = documents.map((doc) => doc.artifact.id);
    return (
      documents.some((doc) => doc.approval?.state === "awaiting") ||
      [
        ...this.#capturedApprovalAsks,
        ...[...this.#issues.values()].flatMap((state) => state.asks),
      ].some((ask) => openApprovalNames(ask, ids))
    );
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

  /** The run's asks of key, read without creating any issue state. */
  asks(key: string): readonly Json[] {
    return this.#issues.get(key)?.asks ?? [];
  }

  fileIssue(key: string, filed: Json): void {
    this.#state(key).filed = filed;
  }

  patchIssue(key: string, fields: Json): void {
    Object.assign(this.#state(key).patch, fields);
  }

  /** Counts one accepted write; each route calls it once, storing methods never do. */
  countWrite(key: string): void {
    this.#state(key).writes++;
  }

  addComment(key: string, comment: Json): void {
    this.#state(key).comments.push(comment);
  }

  addMessage(key: string, message: Json): void {
    this.#state(key).messages.push(message);
  }

  storeAsk(key: string, ask: Json): void {
    const asks = this.#state(key).asks;
    const index = asks.findIndex((held) => held.id === ask.id);
    if (index === -1) asks.push(ask);
    else asks[index] = ask;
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
  legionManaged(key: string): boolean {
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
  advice(key: string, decisionBlocks = 0): Json {
    const issue = this.#issue(key);
    if (issue === undefined) return {};
    return {
      advice: {
        decision_blocks: decisionBlocks,
        decision_blocks_added: 0,
        issue_status: issue.status,
        legion_managed_status: this.legionManaged(key),
        session_writes_since_human: this.#issues.get(key)?.writes ?? 0,
        your_open_asks: this.asks(key)
          .filter((ask) => ask.state === "open")
          .map((ask) => ({ id: ask.id, question: ask.question })),
      },
    };
  }

  /** The issue a write of it answers (model.Issue): every member, null where the issue holds
   *  none, but a member Dispatch leaves out when it holds none (OMITTED_ISSUE_MEMBERS), which a
   *  captured read of a Dispatch older than the member lacks. */
  issueAnswer(key: string): Json {
    const issue = this.#issue(key) ?? {};
    return Object.fromEntries(
      ISSUE_MEMBERS.filter(
        (member) => issue[member] !== undefined || !OMITTED_ISSUE_MEMBERS.has(member)
      ).map((member) => [member, issue[member] ?? null])
    );
  }

  /** An artifact row with its versions, without the approval only reads hydrate. The v1 upload
   *  answers this shape (api/artifacts.go findArtifactByNameOrSlug, answerUploadV1). */
  artifactRow(doc: HeldDocument): Json {
    return {
      ...doc.artifact,
      versions: doc.versions.map(({ listed }) => {
        if (doc.artifact.kind !== "doc" || !("token" in listed)) return listed;
        const { token: _token, ...version } = listed;
        return version;
      }),
    };
  }

  /** An artifact read, with its approval derived from the latest version (`answeredApproval`).
   *  Only reads answer it. */
  #artifact(doc: HeldDocument): Json {
    const latest = doc.versions.at(-1);
    return {
      ...this.artifactRow(doc),
      ...(doc.approval === undefined
        ? doc.artifact.kind === "doc" && latest !== undefined
          ? { approval: this.answeredApproval({ state: "draft" }, latest.number) }
          : {}
        : { approval: this.answeredApproval(doc.approval, latest?.number ?? 0) }),
    };
  }

  /** The captured artifact match takes, with its issue (captured-lookups.ts). */
  capturedArtifact(
    match: (artifact: Json) => boolean,
    key?: string
  ): { artifact: Json; issueKey: string } | undefined {
    return capturedArtifact(this.#byPath.keys(), (path) => this.#captured(path), match, key);
  }

  /** The document `id` as the run holds it, else as the capture holds it, built afresh at each
   *  call and stored by none (`#capturedDocument`): a write over it stores it at its storing step
   *  (`store`). */
  document(id: string): HeldDocument | undefined {
    const held = this.#documents.get(id);
    if (held !== undefined) return held;
    const captured = this.capturedArtifact((artifact) => artifact.id === id);
    return captured === undefined
      ? undefined
      : this.#capturedDocument(captured.artifact, captured.issueKey);
  }

  /** The capture's cached document text (replay-document-reads.ts). */
  capturedParsed(id: string): CapturedParse {
    return this.#documentReads.capturedParsed(id);
  }

  /** The captured document `artifact` of issue `issueKey`, built afresh and stored nowhere (a write
   *  over it stores it at its storing step, `store`): its artifact as the capture lists it, each
   *  version as the capture lists it, its live text as the case's parser reads it, and its token
   *  as the capture's read of its text holds it (`capturedParsed`), else as the entry of its
   *  latest version does (a file's). Each call builds another object, so a write builds it once
   *  and reads each part of it, its token and its blocks among them, from that one object. */
  #capturedDocument(artifact: Json, issueKey: string): HeldDocument {
    const id = modelString(
      artifact,
      "id",
      `a captured document of issue ${issueKey}`,
      "model.Artifact"
    );
    const captured = this.capturedParsed(id);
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
   * storing step of each write that writes a document: `hold` for a new one, and the end of
   * `#upload` and `#edit` (replay-writes.ts) and of `requestApproval` (approval-request.ts) for one
   * the run holds or the capture does.
   *
   * No undo backs it: every refusal a write makes (a refusal Dispatch makes, NotAnswered,
   * NotCaptured) comes before its first change of the run's memory, whether this store, an issue
   * state (`#state`), a version (`writeVersion`) or a key taken (`takeKey`), so a write refused,
   * answered as not captured or not answered leaves the run's memory as it found it, and each later
   * read answers as though the write never came. Each write keeps that order.
   */
  store(doc: HeldDocument): void {
    const id = String(doc.artifact.id);
    this.#documents.set(id, doc);
    const state = this.#state(doc.issueKey);
    if (!state.documents.includes(id)) state.documents.push(id);
  }

  /** The document of issue `key` the run holds that `named` takes, if any. */
  heldNamed(key: string, named: (artifact: Json) => boolean): HeldDocument | undefined {
    for (const id of this.#issues.get(key)?.documents ?? []) {
      const doc = this.#documents.get(id);
      if (doc !== undefined && named(doc.artifact)) return doc;
    }
    return undefined;
  }

  /** The document the literal name or slug names, with an exact slug ahead of any name
   *  (api/artifacts.go artifactByNameOrSlugSQL), held or captured and stored by none here. */
  documentNamed(key: string, name: string): HeldDocument | undefined {
    for (const member of ["slug", "name"] as const) {
      const named = (artifact: Json) => artifact[member] === name;
      const held = this.heldNamed(key, named);
      if (held !== undefined) return held;
      const captured = this.capturedArtifact(named, key);
      if (captured !== undefined) return this.#capturedDocument(captured.artifact, key);
    }
    return undefined;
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

  /** `doc` as a reference to one of its blocks names it before its `#b-`, as Legion's daemon reads
   *  a plan's `parent` against it (dispatch.DocumentRef, the `document` of plan.FromBlocks):
   *  `dispatch://<issue>/spec` for its issue's primary document (#pointedNamed), else
   *  `dispatch://<issue>/artifact/<slug>`; null for a document that is not the primary and names
   *  no slug. */
  reference(doc: HeldDocument): string | null {
    const key = doc.issueKey;
    if (this.#pointedNamed(key, "spec")(doc.artifact)) return `dispatch://${key}/spec`;
    const slug = doc.artifact.slug;
    return typeof slug === "string" && slug !== "" ? `dispatch://${key}/artifact/${slug}` : null;
  }

  /** The document a block pointer names, `document` of issue `key` (#pointedNamed): its artifact
   *  id, and its live text as the case's parser reads it, as the run holds it, else as the capture
   *  holds it (`capturedParsed`), undefined where neither holds it or the parser refuses it (an
   *  unknown text, block-pointers.ts PointerLookups); undefined where neither the run nor a
   *  captured read of the issue lists it. It takes no captured document into the run's memory. */
  #pointedDocument(
    key: string,
    document: string
  ): { readonly id: unknown; readonly text: ParsedText | undefined } | undefined {
    const named = this.#pointedNamed(key, document);
    const held = this.heldNamed(key, named);
    if (held !== undefined) return { id: held.artifact.id, text: parsedText(held) };
    const captured = this.capturedArtifact(named, key)?.artifact;
    if (captured === undefined) return undefined;
    const id = modelString(captured, "id", `a captured document of issue ${key}`, "model.Artifact");
    const read = this.capturedParsed(id).text;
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
  brokenPointers(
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

  /** A new document on issue `key`, with no version yet (`writeVersion` writes its first), which
   *  the run holds once `hold` takes it. */
  newDocument(
    key: string,
    project: string,
    name: string,
    slug: string,
    kind: string,
    actor: Json,
    primary = false
  ): HeldDocument {
    const role = this.#parser.documentRole(key, kind, slug);
    const created = this.now();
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

  /** Holds `doc`, a new document or file (`newDocument`), one an upload converted into its role's
   *  document (replay-writes.ts convertedRole) or one whose role an upload repaired, among its
   *  issue's documents (`store`), named as the issue's document of the role it plays: its role,
   *  else the role its slug names, as Dispatch's issue read names it whatever its kind
   *  (api/issue_queries.go, documentRolePredicate: a role, or none and an issue's slug of the
   *  role's), at every commit Dispatch served a case. */
  hold(doc: HeldDocument): void {
    this.store(doc);
    const member = ROLE_MEMBERS[rolePlayed(doc.artifact)];
    if (member !== undefined) this.#state(doc.issueKey).patch[member] = String(doc.artifact.id);
  }

  /** The document's next version, of `content`, a text as the case's parser stores it or a file's
   *  bytes, with `summary`, the one Dispatch stores with it or null where it stores none, listed as
   *  Dispatch lists a version it writes (model.Version; docs/mutation.go versionInsert,
   *  api/artifacts.go queueFileVersion): `named` where it stores a summary, its `size`, the bytes
   *  it stores (a text's markdown, a file's bytes), and a file's type and sha256, and its token
   *  (model.FileVersionToken) only where the served `model.Version` declares one
   *  (`this.#parser.build.declares.fileVersionTokens`). A document's version carries no token, as
   *  Dispatch gives none (model.StateFileTokens): a document's token is its live text's, which
   *  `doc.token` holds. A text also keeps the stamp the parser's build gives its rendering, null
   *  where that build stamps no version; a file has no renderer stamp and is read as bytes. */
  writeVersion(
    doc: HeldDocument,
    actor: Json,
    content: ParsedText | { readonly bytes: Uint8Array; readonly mime: string },
    summary: string | null,
    met: MetPaths
  ): HeldVersion {
    const number = (doc.versions.at(-1)?.number ?? 0) + 1;
    const token = tokenOf("bytes" in content ? content.bytes : content.markdown);
    const listed: Json = {
      authors: [actor],
      created_at: this.now(),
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
              ...(this.#parser.build.declares.fileVersionTokens ? { token } : {}),
            },
            bytes: content.bytes,
            mime: content.mime,
          }
        : {
            number,
            listed: { ...listed, size: Buffer.byteLength(content.markdown, "utf8") },
            markdown: content.markdown,
            rendererVersion: content.rendererVersion,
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
    // wrote naming the version it asked about, and a later request renames it (`requestApproval`).
    if (this.hasOpenApprovalRequest([doc])) met.add("version-under-request");
    if (doc.approval?.state === "approved") doc.approval = { ...doc.approval, state: "stale" };
    else if (doc.approval?.state === "awaiting")
      doc.approval = { ...doc.approval, waiting_on: "agent" };
    return version;
  }

  /** The next key of `project` the case names: of `world.filed` in order, then of
   *  `world.spareKeys`; a filing takes it from them (`takeKey`) once it files. */
  nextKey(project: string): string | undefined {
    for (const keys of [this.#filed, this.#spares]) {
      const key = keys.find((each) => issueProject(each) === project);
      if (key !== undefined) return key;
    }
    return undefined;
  }

  /** Takes `key`, the key `nextKey` gave a filing, from the keys a later filing can get. */
  takeKey(key: string): void {
    for (const keys of [this.#filed, this.#spares]) {
      const at = keys.indexOf(key);
      if (at !== -1) {
        keys.splice(at, 1);
        return;
      }
    }
  }

  /** The issue `key` as a write of it reads it, its captured read or the run's filing of it, each
   *  of which names its project (model.Issue, filed-issue.ts); or not captured where neither holds
   *  it: the capture cannot tell such an issue from one Dispatch held at the cut, and the write is
   *  answered as a read the capture holds no answer of (NotCaptured), whatever status Dispatch
   *  would give it. */
  known(key: string, what: string): Json {
    const issue = this.#issue(key);
    if (issue === undefined)
      throw new NotCaptured(
        `issue ${key}`,
        `the capture holds no read of ${key}, so the stand-in cannot answer its ${what}`
      );
    return issue;
  }

  /** The document a write names, or the shared not-captured refusal where none is held. */
  knownDocument(id: string): HeldDocument {
    const doc = this.document(id);
    if (doc === undefined)
      throw new NotCaptured(`document ${id}`, `the capture holds no document ${id}`);
    return doc;
  }

  /** Whether the run or a captured read holds comment id of key (captured-lookups.ts). */
  commentKnown(key: string, id: string): boolean {
    if (this.#issues.get(key)?.comments.some((comment) => comment.id === id)) return true;
    return capturedCommentKnown(this.#byPath.keys(), (path) => this.#captured(path), key, id);
  }

  /** Whether the run or a captured read holds an issue-level ask (captured-lookups.ts). */
  askKnown(key: string, id: string): boolean {
    const held = (asks: unknown) =>
      Array.isArray(asks) && asks.some((ask) => isJson(ask) && ask.id === id);
    return (
      held(this.asks(key)) ||
      held(this.#issue(key)?.open_asks) ||
      capturedAskKnown(this.#byPath.keys(), (path) => this.#captured(path), key, id)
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

  /** The slugs of issue `key`'s documents a new document's slug must not take: each the run holds
   *  of it, and each the captured read of the issue lists (`#capturedIssueSlugs`). */
  takenSlugs(key: string): ReadonlySet<unknown> {
    return new Set(
      [
        ...(this.#issues.get(key)?.documents ?? []).map(
          (id) => this.#documents.get(id)?.artifact.slug
        ),
        ...(this.#capturedIssueSlugs(key) ?? []),
      ].filter((slug) => slug !== undefined)
    );
  }

  /**
   * The answer the run's writes give a read of `pathname` with `query` (no `as_of`), or undefined
   * where they hold nothing of it: an issue the run filed (its read, its comments, its documents
   * list, and each list of it the writes hold nothing in, empty), the read of an issue whose
   * documents, comments, fields, claim or children the run wrote, laid over its capture, an
   * issue's asks once the run wrote to them (issue-asks.ts `issueAsksRead`), and each read of a
   * document the run uploaded or edited (its artifact, text, blocks and versions) or of a comment
   * it wrote, with the position its anchor's block has in the live text (`#anchorPosition`). A
   * read whose query names a key its route reads that the run's memory cannot answer as Dispatch
   * does is undefined too, so it falls to the capture, and to not captured: an issue's comments or
   * messages under any query (a filter, a page of threads), a text or a version under any key but
   * the ones each answers below.
   */
  read(pathname: string, query: URLSearchParams): ServedRead | undefined {
    const segments = goPathSegments(pathname);
    if (segments === undefined) return undefined;
    const [api, v1, kind, id, sub, name, part, ...rest] = segments;
    if (api !== "api" || v1 !== "v1" || id === undefined || rest.length > 0) return undefined;
    if (kind === "issues") {
      const state = this.#issues.get(id);
      const filed = state?.filed !== undefined;
      if (sub === undefined) {
        if (query.size > 0 || (state === undefined && this.#children(id).length === 0)) {
          return undefined;
        }
        const issue = this.#issue(id);
        return issue === undefined ? undefined : jsonRead(issue);
      }
      if (sub === "artifacts" && name !== undefined) {
        const doc = this.heldNamed(
          id,
          (artifact) => artifact.slug === name || (name === "spec" && artifact.primary === true)
        );
        if (doc === undefined) {
          return filed && (part === undefined || part === "text")
            ? jsonRead(
                { code: "ARTIFACT_NOT_FOUND", error: `issue ${id} has no document ${name}` },
                404
              )
            : undefined;
        }
        if (part === undefined) return jsonRead(this.#artifact(doc));
        if (part === "text") return this.#documentReads.text(doc, query);
        return undefined;
      }
      if (part !== undefined || name !== undefined) return undefined;
      if (sub === "comments") {
        if (query.size > 0) return undefined;
        if (filed) return jsonRead(state.comments);
        const captured = this.#captured(`/api/v1/issues/${id}/comments`);
        return state !== undefined && state.comments.length > 0
          ? jsonRead([...(Array.isArray(captured) ? captured : []), ...state.comments])
          : undefined;
      }
      if (sub === "artifacts") {
        if (filed) return jsonRead(this.#withHeld(id, []));
        const captured = this.#captured(`/api/v1/issues/${id}/artifacts`);
        return state !== undefined && state.documents.length > 0 && Array.isArray(captured)
          ? jsonRead(this.#withHeld(id, captured.filter(isJson)))
          : undefined;
      }
      if (sub === "asks") {
        const listed = this.#captured(`/api/v1/issues/${id}/asks`);
        return issueAsksRead(state, listed, query, (raw) => this.#parser.askState(raw));
      }
      if (!filed) return undefined;
      if (sub === "handoffs") return jsonRead([]);
      if (sub === "messages") {
        if (query.size > 0) return undefined;
        return jsonRead(state.messages.map((message) => ({ message, replies: [] })));
      }
      if (sub === "events") {
        // A filed issue's events list holds nothing here, so each query its route reads lists
        // nothing either; one the route refuses is answered with its refusal, by its own read.
        const refused = query.size === 0 ? undefined : this.#parser.eventQuery(query.toString());
        return refused === undefined ? jsonRead([]) : jsonRead(refused.body, refused.status);
      }
      return undefined;
    }
    if (kind === "artifacts") {
      const doc = this.#documents.get(id);
      if (doc === undefined) return undefined;
      if (sub === undefined && query.size === 0) return jsonRead(this.#artifact(doc));
      if (sub === "text" && name === undefined) return this.#documentReads.text(doc, query);
      if (sub === "blocks" && name === undefined && query.size === 0) {
        const blocks = this.#documentReads.blocksOf(id, doc.text);
        return blocks === undefined ? undefined : jsonRead(blocks);
      }
      if (sub === "versions" && name !== undefined && part === undefined) {
        const version = doc.versions.find((entry) => String(entry.number) === name);
        return version === undefined ? undefined : this.#version(version, query);
      }
      return undefined;
    }
    if (kind === "comments" && sub === undefined && query.size === 0) {
      const comments = [...this.#issues.values()].flatMap((state) => state.comments);
      const comment = comments.find((entry) => entry.id === id);
      if (comment === undefined) return undefined;
      return jsonRead({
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
   *  comment's anchor names no block either (comment-routes.ts `postComment`), which Dispatch
   *  answers with nothing too. */
  #anchorPosition(comment: Json): AnchorPosition {
    if (!isJson(comment.anchor)) return {};
    const id = String(comment.anchor.artifact_id);
    const live = this.#documents.get(id)?.text ?? this.capturedParsed(id).text;
    return live === undefined || isRefusal(live) ? {} : this.#parser.position(live, comment.anchor);
  }

  /** Captured ask text rendered by the served parser (replay-document-reads.ts). */
  capturedText(pathname: string, query: URLSearchParams): ServedRead | undefined {
    return this.#documentReads.capturedText(pathname, query);
  }

  /** Captured blocks rendered by the served parser (replay-document-reads.ts). */
  capturedBlocks(pathname: string, query: URLSearchParams): ServedRead | undefined {
    return this.#documentReads.capturedBlocks(pathname, query);
  }

  /** One version of a document as GET /api/v1/artifacts/{id}/versions/{number} answers it with
   *  `query`, of which that route reads `download` and `blocks`, each only as `true`
   *  (api/artifacts.go getArtifactVersion, serveArtifactVersion): a file's bytes, or a text's
   *  markdown with that markdown's sha256 and its own renderer stamp, null where it has none; for
   *  `blocks=true`, the version's own rendering, with its sha256, size, typed blocks and that
   *  rendering's stamp, as the parser's build reads them (dispatch-blocks.ts versionBlocks), or
   *  that read's refusal, and the text as without it where the build's route reads no `blocks`.
   *  Undefined for a version whose text or bytes the run's memory does not hold (a captured one),
   *  for `download=true`, whose answer carries headers a ServedRead does not, and for a query
   *  naming any other key. */
  #version(version: HeldVersion, query: URLSearchParams): ServedRead | undefined {
    if ([...query.keys()].some((key) => key !== "blocks" && key !== "download")) return undefined;
    if (query.get("download") === "true") return undefined;
    if (version.bytes !== undefined) {
      return {
        status: 200,
        contentType: version.mime ?? "application/octet-stream",
        body: version.bytes,
      };
    }
    if (version.markdown === undefined) return undefined;
    const read =
      query.get("blocks") === "true"
        ? this.#parser.versionBlocks(version.markdown, version.rendererVersion ?? null)
        : undefined;
    if (read !== undefined && isRefusal(read)) return jsonRead(read.body, read.status);
    const markdown = read?.markdown ?? version.markdown;
    return jsonRead({
      ...version.listed,
      markdown,
      renderer_version:
        read === undefined ? (version.rendererVersion ?? null) : read.rendererVersion,
      sha256: hex(markdown),
      ...(read === undefined
        ? {}
        : { size: Buffer.byteLength(markdown, "utf8"), blocks: read.blocks }),
    });
  }
}
