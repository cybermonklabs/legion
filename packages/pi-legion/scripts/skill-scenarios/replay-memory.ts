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

export type AnsweredWorld = {
  readonly at: string;
  readonly filed?: readonly string[];
  readonly spareKeys?: readonly string[];
};

type HeldVersion = {
  readonly number: number;
  readonly listed: Json;
  readonly markdown?: string;
  readonly bytes?: Uint8Array;
  readonly mime?: string;
};

export type HeldDocument = {
  readonly artifact: Json;
  readonly issueKey: string;
  versions: HeldVersion[];
  markdown: string | undefined;
  text: ParsedText | ParserRefusal | undefined;
  token: string | undefined;
  approval: Json | undefined;
};

type IssueState = {
  filed: Json | undefined;
  patch: Json;
  readonly documents: string[];
  readonly comments: Json[];
  readonly messages: Json[];
  readonly asks: Json[];
  writes: number;
};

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

  parser(): DispatchParser {
    return this.#parser;
  }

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

  now(): string {
    return new Date(this.#at + (performance.now() - this.#started)).toISOString();
  }

  #captured(path: string): unknown {
    const read = this.#byPath.get(path);
    if (read === undefined || read.status !== 200 || !("body" in read)) return undefined;
    return parsedJson(read.body);
  }

  openedAsks(): Set<unknown> {
    return new Set([...this.#issues.values()].flatMap((state) => state.asks.map((ask) => ask.id)));
  }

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

  asks(key: string): readonly Json[] {
    return this.#issues.get(key)?.asks ?? [];
  }

  fileIssue(key: string, filed: Json): void {
    this.#state(key).filed = filed;
  }

  patchIssue(key: string, fields: Json): void {
    Object.assign(this.#state(key).patch, fields);
  }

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

  #children(key: string): Json[] {
    return [...this.#issues.values()]
      .filter((state) => state.filed !== undefined)
      .map((state) => ({ ...state.filed, ...state.patch }))
      .filter((issue) => issue.parent === key)
      .map((issue) => ({
        active_at: issue.updated_at,
        blockers: [],
        external_links: issue.external_links,
        key: issue.key,
        status: issue.status,
        subtree_done: issue.status === "done" ? 1 : 0,
        subtree_total: 1,
        title: issue.title,
      }));
  }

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

  issueAnswer(key: string): Json {
    const issue = this.#issue(key) ?? {};
    return Object.fromEntries(
      ISSUE_MEMBERS.filter(
        (member) => issue[member] !== undefined || !OMITTED_ISSUE_MEMBERS.has(member)
      ).map((member) => [member, issue[member] ?? null])
    );
  }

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

  capturedArtifact(
    match: (artifact: Json) => boolean,
    key?: string
  ): { artifact: Json; issueKey: string } | undefined {
    return capturedArtifact(this.#byPath.keys(), (path) => this.#captured(path), match, key);
  }

  document(id: string): HeldDocument | undefined {
    const held = this.#documents.get(id);
    if (held !== undefined) return held;
    const captured = this.capturedArtifact((artifact) => artifact.id === id);
    return captured === undefined
      ? undefined
      : this.#capturedDocument(captured.artifact, captured.issueKey);
  }

  capturedParsed(id: string): CapturedParse {
    return this.#documentReads.capturedParsed(id);
  }

  #capturedDocument(artifact: Json, issueKey: string): HeldDocument {
    const id = modelString(
      artifact,
      "id",
      `a captured document of issue ${issueKey}`,
      "model.Artifact"
    );
    const captured = this.capturedParsed(id);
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

  store(doc: HeldDocument): void {
    const id = String(doc.artifact.id);
    this.#documents.set(id, doc);
    const state = this.#state(doc.issueKey);
    if (!state.documents.includes(id)) state.documents.push(id);
  }

  heldNamed(key: string, named: (artifact: Json) => boolean): HeldDocument | undefined {
    for (const id of this.#issues.get(key)?.documents ?? []) {
      const doc = this.#documents.get(id);
      if (doc !== undefined && named(doc.artifact)) return doc;
    }
    return undefined;
  }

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

  #pointedNamed(key: string, document: string): (artifact: Json) => boolean {
    const primary = document === "spec" ? this.#issue(key)?.primary_artifact_id : undefined;
    return (artifact) =>
      document === "spec"
        ? artifact.primary === true || (typeof primary === "string" && artifact.id === primary)
        : artifact.slug === document;
  }

  reference(doc: HeldDocument): string | null {
    const key = doc.issueKey;
    if (this.#pointedNamed(key, "spec")(doc.artifact)) return `dispatch://${key}/spec`;
    const slug = doc.artifact.slug;
    return typeof slug === "string" && slug !== "" ? `dispatch://${key}/artifact/${slug}` : null;
  }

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

  hold(doc: HeldDocument): void {
    this.store(doc);
    const member = ROLE_MEMBERS[rolePlayed(doc.artifact)];
    if (member !== undefined) this.#state(doc.issueKey).patch[member] = String(doc.artifact.id);
  }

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
          };
    doc.versions.push(version);
    doc.token = token;
    if (!("bytes" in content)) {
      doc.markdown = content.markdown;
      doc.text = content;
    }
    if (this.hasOpenApprovalRequest([doc])) met.add("version-under-request");
    if (doc.approval?.state === "approved") doc.approval = { ...doc.approval, state: "stale" };
    else if (doc.approval?.state === "awaiting")
      doc.approval = { ...doc.approval, waiting_on: "agent" };
    return version;
  }

  nextKey(project: string): string | undefined {
    for (const keys of [this.#filed, this.#spares]) {
      const key = keys.find((each) => issueProject(each) === project);
      if (key !== undefined) return key;
    }
    return undefined;
  }

  takeKey(key: string): void {
    for (const keys of [this.#filed, this.#spares]) {
      const at = keys.indexOf(key);
      if (at !== -1) {
        keys.splice(at, 1);
        return;
      }
    }
  }

  known(key: string, what: string): Json {
    const issue = this.#issue(key);
    if (issue === undefined)
      throw new NotCaptured(
        `issue ${key}`,
        `the capture holds no read of ${key}, so the stand-in cannot answer its ${what}`
      );
    return issue;
  }

  knownDocument(id: string): HeldDocument {
    const doc = this.document(id);
    if (doc === undefined)
      throw new NotCaptured(`document ${id}`, `the capture holds no document ${id}`);
    return doc;
  }

  commentKnown(key: string, id: string): boolean {
    if (this.#issues.get(key)?.comments.some((comment) => comment.id === id)) return true;
    return capturedCommentKnown(this.#byPath.keys(), (path) => this.#captured(path), key, id);
  }

  askKnown(key: string, id: string): boolean {
    const held = (asks: unknown) =>
      Array.isArray(asks) && asks.some((ask) => isJson(ask) && ask.id === id);
    return (
      held(this.asks(key)) ||
      held(this.#issue(key)?.open_asks) ||
      capturedAskKnown(this.#byPath.keys(), (path) => this.#captured(path), key, id)
    );
  }

  #capturedIssueSlugs(key: string): string[] | undefined {
    const issue = this.#captured(`/api/v1/issues/${key}`);
    if (!isJson(issue) || !Array.isArray(issue.artifacts)) return undefined;
    return issue.artifacts
      .filter(isJson)
      .map((artifact) =>
        modelString(artifact, "slug", `a document the read of issue ${key} lists`, "model.Artifact")
      );
  }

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

  read(pathname: string, query: URLSearchParams): ServedRead | undefined {
    const segments = goPathSegments(pathname);
    if (segments === undefined) return undefined;
    const [api, version, kind, id, sub, name, part, ...rest] = segments;
    if (api !== "api" || id === undefined || rest.length > 0) return undefined;
    if (version === "v2" && name === undefined) return this.#handoffReadV2(kind, id, sub, query);
    if (version !== "v1") return undefined;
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

  #handoffReadV2(
    kind: string | undefined,
    id: string,
    sub: string | undefined,
    query: URLSearchParams
  ): ServedRead | undefined {
    if (kind === "handoffs" && sub === undefined) {
      const handoff = this.#captured(`/api/v1/handoffs/${id}`);
      return handoff === undefined ? undefined : jsonRead(handoff);
    }
    if (kind !== "issues" || sub !== "handoffs") return undefined;
    const filed = this.#issues.get(id)?.filed !== undefined;
    const rows = filed ? [] : this.#captured(`/api/v1/issues/${id}/handoffs`);
    if (!Array.isArray(rows)) return undefined;
    const limit = Number(query.get("limit") ?? 50);
    const offset = Number(query.get("offset") ?? 0);
    return jsonRead({
      items: rows.slice(offset, offset + limit),
      total: rows.length,
      limit,
      offset,
    });
  }

  #anchorPosition(comment: Json): AnchorPosition {
    if (!isJson(comment.anchor)) return {};
    const id = String(comment.anchor.artifact_id);
    const live = this.#documents.get(id)?.text ?? this.capturedParsed(id).text;
    return live === undefined || isRefusal(live) ? {} : this.#parser.position(live, comment.anchor);
  }

  capturedText(pathname: string, query: URLSearchParams): ServedRead | undefined {
    return this.#documentReads.capturedText(pathname, query);
  }

  capturedBlocks(pathname: string, query: URLSearchParams): ServedRead | undefined {
    return this.#documentReads.capturedBlocks(pathname, query);
  }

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
      query.get("blocks") === "true" ? this.#parser.versionBlocks(version.markdown) : undefined;
    if (read !== undefined && isRefusal(read)) return jsonRead(read.body, read.status);
    const markdown = read?.markdown ?? version.markdown;
    return jsonRead({
      ...version.listed,
      markdown,
      sha256: hex(markdown),
      ...(read === undefined
        ? {}
        : { size: Buffer.byteLength(markdown, "utf8"), blocks: read.blocks }),
    });
  }
}
