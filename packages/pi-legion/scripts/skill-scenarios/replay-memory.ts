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
import { capturedApprovalAsks, type MetPaths, underOpenRequest } from "./approval-paths";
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
} from "./dispatch-blocks";
import {
  artifactSlug,
  ISSUE_MEMBERS,
  modelInteger,
  modelString,
  progressWith,
  ROLE_MEMBERS,
  ROLE_SLUGS,
} from "./dispatch-model";
import { goPathSegments } from "./go-request-path";
import { parsedJson } from "./json-text";
import type { CapturedRead } from "./owner-cases-contracts";
import { hex, isJson, type Json, text, tokenOf } from "./replay-values";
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

/** A read the run itself answers. */
export type ServedRead = {
  readonly status: number;
  readonly contentType: string;
  readonly body: string | Uint8Array;
};

/** A version of a document the run holds. */
type HeldVersion = {
  readonly number: number;
  /** The version as a read of its document lists it (model.Version): for a captured version the
   *  capture's own entry of it, each member kept (`named`, `size`, `mime`, `sha256` and `token`
   *  among them); for one the run wrote, the members Dispatch gives a version it writes
   *  (`writeVersion`). */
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

/** What the capture holds of a captured document's live text (`capturedParsed`): its read of the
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
  /** What the capture holds of each captured document's live text, by artifact id, which the
   *  case's parser reads once (`capturedParsed`). */
  readonly #capturedParses = new Map<string, CapturedParse>();
  /** The comments the capture holds anchored to each block, by artifact id and then block id
   *  (`#anchoredComments`). */
  #anchored: Map<string, Map<string, number>> | undefined;

  constructor(reads: readonly CapturedRead[], world: AnsweredWorld, build: DispatchBlocks) {
    this.#byPath = new Map(reads.map((read) => [read.path, read]));
    this.#capturedApprovalAsks = capturedApprovalAsks(reads);
    this.#schema = stagedBlockSchema(reads);
    this.#parser = build.under(this.#schema.staged);
    this.#at = Date.parse(world.at);
    this.#filed = [...(world.filed ?? [])];
    this.#spares = [...(world.spareKeys ?? [])];
  }

  /** The case's parser under its block schema, shared with the write routes. */
  parser(): DispatchParser {
    return this.#parser;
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
    return underOpenRequest(
      [...this.#capturedApprovalAsks, ...[...this.#issues.values()].flatMap((state) => state.asks)],
      documents
    );
  }

  state(key: string): IssueState {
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
        return doc === undefined ? artifact : this.artifact(doc);
      }),
      ...held
        .filter((doc) => !listed.some((artifact) => artifact.id === doc.artifact.id))
        .map((doc) => this.artifact(doc)),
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
        session_writes_since_human: this.state(key).writes,
        your_open_asks: this.state(key)
          .asks.filter((ask) => ask.state === "open")
          .map((ask) => ({ id: ask.id, question: ask.question })),
      },
    };
  }

  /** The issue a write of it answers (model.Issue). */
  issueAnswer(key: string): Json {
    const issue = this.#issue(key) ?? {};
    return Object.fromEntries(ISSUE_MEMBERS.map((member) => [member, issue[member] ?? null]));
  }

  artifact(doc: HeldDocument): Json {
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
  capturedArtifact(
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
   *  (`store`). */
  document(id: string): HeldDocument | undefined {
    const held = this.#documents.get(id);
    if (held !== undefined) return held;
    const captured = this.capturedArtifact((artifact) => artifact.id === id);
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
  capturedParsed(id: string): CapturedParse {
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
   * state (`state`), a version (`writeVersion`) or a key taken (`takeKey`), so a write refused,
   * answered as not captured or not answered leaves the run's memory as it found it, and each later
   * read answers as though the write never came. Each write keeps that order.
   */
  store(doc: HeldDocument): void {
    const id = String(doc.artifact.id);
    this.#documents.set(id, doc);
    const state = this.state(doc.issueKey);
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

  /** The document `name` or its slug names on issue `key`, as the run holds it, else built from the
   *  capture and stored by none (`#capturedDocument`). */
  documentNamed(key: string, name: string): HeldDocument | undefined {
    const slug = artifactSlug(name);
    const named = (artifact: Json) => artifact.name === name || artifact.slug === slug;
    const held = this.heldNamed(key, named);
    if (held !== undefined) return held;
    const captured = this.capturedArtifact(named, key);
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
    const role = primary ? undefined : ROLE_SLUGS[slug];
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

  /** Holds `doc`, a new document (`newDocument`), among its issue's documents (`store`), as its
   *  role's where it has one. */
  hold(doc: HeldDocument): void {
    this.store(doc);
    const role = text(doc.artifact.role);
    const member = role === undefined ? undefined : ROLE_MEMBERS[role];
    if (member !== undefined) this.state(doc.issueKey).patch[member] = String(doc.artifact.id);
  }

  /** The document's next version, of `content`, a text as the case's parser stores it or a file's
   *  bytes, with `summary`, the one Dispatch stores with it or null where it stores none, listed as
   *  Dispatch lists a version it writes (model.Version; docs/mutation.go versionInsert,
   *  api/artifacts.go queueFileVersion): `named` where it stores a summary, its `size`, the bytes
   *  it stores (a text's markdown, a file's bytes), and a file's type, sha256 and token
   *  (model.FileVersionToken). A document's version carries no token, as Dispatch gives none
   *  (model.StateFileTokens): a document's token is its live text's, which `doc.token` holds.
   *  `met` takes the path the write meets on which the stand-in answers otherwise than Dispatch
   *  (approval-paths.ts): `version-under-request`. */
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
    // wrote naming the version it asked about, and a later request renames it (`requestApproval`).
    // A write of a document an open approval request names, the run's or a captured one, is
    // marked `version-under-request` (approval-paths.ts).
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

  /** Whether comment `id` of issue `key` is one the run wrote or a captured read holds: the
   *  issue's comments, or the read of a comment (`GET /api/v1/comments/{id}`, dispatch-http.ts
   *  getComment) as its comment or as one of its replies, where it is a comment of the issue, as
   *  loadOwnedComment reads one (commentHasOwner). */
  commentKnown(key: string, id: string): boolean {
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
  askKnown(key: string, id: string): boolean {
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
        const doc = this.heldNamed(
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
        if (part === undefined) return json(this.artifact(doc));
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
      if (sub === undefined && query.size === 0) return json(this.artifact(doc));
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
   *  comment's anchor names no block either (comment-routes.ts `postComment`), which Dispatch
   *  answers with nothing too. */
  #anchorPosition(comment: Json): AnchorPosition {
    if (!isJson(comment.anchor)) return {};
    const id = String(comment.anchor.artifact_id);
    const live = this.#documents.get(id)?.text ?? this.capturedParsed(id).text;
    return live === undefined || isRefusal(live) ? {} : this.#parser.position(live, comment.anchor);
  }

  /**
   * The answer the case's parser gives a read of `pathname` with `query` that reads the blocks of
   * a document the case captured and the run has not written, `GET /api/v1/artifacts/{id}/blocks`,
   * which the capture holds no answer of: the blocks of the capture's text of it as the case's
   * parser reads them (`capturedParsed`), listed as a held document's blocks read lists them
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
    const blocks = this.#blocksOf(id, this.capturedParsed(id).text);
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
export function parsedText(doc: HeldDocument): ParsedText | undefined {
  return doc.text !== undefined && !isRefusal(doc.text) ? doc.text : undefined;
}
