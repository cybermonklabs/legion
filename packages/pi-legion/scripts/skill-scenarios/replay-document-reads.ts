/** Captured document parsing and live text and block reads for replay-memory.ts. */
import {
  blocksOf,
  capturedAnchoredAsks,
  capturedAnchoredComments,
  capturedListed,
} from "./captured-reads";
import {
  CapturedAsk,
  type DispatchParser,
  isRefusal,
  type ParsedText,
  type ParserRefusal,
} from "./dispatch-blocks";
import { goPathSegments } from "./go-request-path";
import type { CapturedRead } from "./owner-cases-contracts";
import type { HeldDocument, ServedRead } from "./replay-memory";
import { isJson, type Json, text } from "./replay-values";

type AnchoredIssues = ReadonlyMap<
  string,
  { readonly comments: readonly Json[]; readonly asks: readonly Json[] }
>;

/** What the capture holds of a captured document's live text (`capturedParsed`): its read of the
 *  text, its restored stored markdown and parser reading, and captured block metadata by id.
 *  Text members are undefined where the capture holds none. */
export type CapturedParse = {
  readonly live: Json | undefined;
  readonly markdown: string | undefined;
  readonly text: ParsedText | ParserRefusal | undefined;
  readonly blockReads: ReadonlyMap<string, CapturedBlockRead>;
};

/** Captured index metadata, with the original renderings that can still use its embedding. */
type CapturedBlockRead = {
  readonly row: Json;
  stored?: string;
  served?: string;
};

/** Document reads share the run's lookups and keep only captured parse and anchor caches. */
export class ReplayDocumentReads {
  readonly #byPath: ReadonlyMap<string, CapturedRead>;
  readonly #parser: DispatchParser;
  readonly #documents: ReadonlyMap<string, HeldDocument>;
  readonly #issues: AnchoredIssues;
  readonly #captured: (path: string) => unknown;
  readonly #pointedNamed: (key: string, document: string) => (artifact: Json) => boolean;

  /** What the capture holds of each captured document's live text, by artifact id, which the
   *  case's parser reads once (`capturedParsed`). */
  readonly #capturedParses = new Map<string, CapturedParse>();
  /** Captured reference counts by kind, artifact id and block id (`#anchoredReferences`). */
  readonly #anchored = new Map<"comments" | "asks", Map<string, Map<string, number>>>();

  constructor(
    byPath: ReadonlyMap<string, CapturedRead>,
    parser: DispatchParser,
    documents: ReadonlyMap<string, HeldDocument>,
    issues: AnchoredIssues,
    captured: (path: string) => unknown,
    pointedNamed: (key: string, document: string) => (artifact: Json) => boolean,
    private readonly capturedArtifact: (
      match: (artifact: Json) => boolean,
      key?: string
    ) => { artifact: Json; issueKey: string } | undefined
  ) {
    this.#byPath = byPath;
    this.#parser = parser;
    this.#documents = documents;
    this.#issues = issues;
    this.#captured = captured;
    this.#pointedNamed = pointedNamed;
  }

  /** What the capture holds of document `id`'s live text (CapturedParse): its plain read of the
   *  text, else its `?blocks=true` read; and that read's markdown, read by the case's parser with
   *  each block named by the id the `?blocks=true` read gives the block that stands where it
   *  stands, and a table's rows and cells by the ids that read lists under the table
   *  (captured-reads.ts capturedListed), or its refusal. A captured read is the same all run, so
   *  each is read once, and every reader of it meets the same block ids, the ids a block the
   *  capture does not name is given being new each time the parser reads the text: a read of its
   *  blocks before any write over it (`capturedBlocks`), its build for each write over it
   *  (replay-memory.ts `#capturedDocument`) and the pointer check (`#pointedDocument`). */
  capturedParsed(id: string): CapturedParse {
    let captured = this.#capturedParses.get(id);
    if (captured === undefined) {
      const withBlocks = this.#captured(`/api/v1/artifacts/${id}/text?blocks=true`);
      const read = this.#captured(`/api/v1/artifacts/${id}/text`) ?? withBlocks;
      const live = isJson(read) ? read : undefined;
      const markdown = text(live?.markdown);
      const asks = Array.isArray(live?.asks) ? live.asks.map((ask) => CapturedAsk.parse(ask)) : [];
      const parsed =
        markdown === undefined
          ? undefined
          : this.#parser.blocks(markdown, { listed: capturedListed(markdown, withBlocks), asks });
      const blockRead = this.#captured(`/api/v1/artifacts/${id}/blocks`);
      const listed = Array.isArray(blockRead)
        ? blockRead
        : isJson(withBlocks) && withBlocks.markdown === markdown && Array.isArray(withBlocks.blocks)
          ? withBlocks.blocks
          : [];
      const blockReads = new Map<string, CapturedBlockRead>(
        listed
          .filter(isJson)
          .flatMap((block) =>
            typeof block.id === "string" ? [[block.id, { row: block }] as const] : []
          )
      );
      if (parsed !== undefined && !isRefusal(parsed)) {
        for (const block of parsed.blocks) {
          const previous = blockReads.get(block.id);
          if (previous !== undefined) previous.stored = block.markdown;
        }
        for (const block of parsed.read?.blocks ?? []) {
          const previous = blockReads.get(block.id);
          if (previous !== undefined) previous.served = block.markdown;
        }
      }
      captured = {
        live,
        markdown: parsed === undefined || isRefusal(parsed) ? markdown : parsed.markdown,
        text: parsed,
        blockReads,
      };
      this.#capturedParses.set(id, captured);
    }
    return captured;
  }

  /** A captured text read with ask metadata, rendered by the served parser before any write.
   *  Other text reads keep their captured answer, including its version and token. */
  capturedText(pathname: string, query: URLSearchParams): ServedRead | undefined {
    const segments = goPathSegments(pathname);
    if (segments === undefined) return undefined;
    const [api, v1, kind, owner, sub, name, part, ...rest] = segments;
    if (
      api !== "api" ||
      v1 !== "v1" ||
      owner === undefined ||
      rest.length > 0 ||
      [...query.keys()].some((key) => key !== "blocks")
    )
      return undefined;
    let id: string | undefined;
    if (kind === "artifacts" && sub === "text" && name === undefined) id = owner;
    else if (kind === "issues" && sub === "artifacts" && name !== undefined && part === "text") {
      const named = this.#pointedNamed(owner, name);
      id = text(this.capturedArtifact(named, owner)?.artifact.id);
    }
    if (id === undefined || this.#documents.has(id)) return undefined;
    const read =
      this.#captured(`/api/v1/artifacts/${id}/text`) ??
      this.#captured(`/api/v1/artifacts/${id}/text?blocks=true`);
    if (!isJson(read) || !Array.isArray(read.asks) || read.asks.length === 0) return undefined;
    const captured = this.capturedParsed(id);
    const parsed = captured.text;
    if (
      captured.live === undefined ||
      parsed === undefined ||
      isRefusal(parsed) ||
      parsed.asks === undefined
    )
      return undefined;
    const rendering = parsed.read ?? parsed;
    const blocks = query.get("blocks") === "true" ? this.blocksOf(id, rendering) : undefined;
    const { blocks: _blocks, asks: _asks, ...live } = captured.live;
    return {
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        ...live,
        markdown: rendering.markdown,
        ...(parsed.separateAsks ? { asks: parsed.asks } : {}),
        ...(blocks === undefined ? {} : { blocks }),
      }),
    };
  }

  /**
   * The answer the case's parser gives a read of `pathname` with `query` that reads the blocks of
   * a document the case captured and the run has not written, `GET /api/v1/artifacts/{id}/blocks`,
   * rendered from the capture's text as the served build reads it (`capturedParsed`), even where
   * the capture holds a blocks answer rendered by a newer build. They are listed as held blocks
   * (`blocksOf`), each by the id the capture's `?blocks=true` read gives it where the capture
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
      this.#documents.has(id)
    )
      return undefined;
    const blocks = this.blocksOf(id, this.capturedParsed(id).text);
    return blocks === undefined
      ? undefined
      : { status: 200, contentType: "application/json", body: JSON.stringify(blocks) };
  }

  /** The blocks of document `id`, whose live text the case's parser reads as `text`, as Dispatch's
   *  blocks reads list them (api/artifacts.go getArtifactBlocks, describeBlocks): each block of
   *  `text` (captured-reads.ts blocksOf), with captured and run-written anchored comments and asks
   *  (`#anchoredReferences`), or captured reference totals plus run-written anchors where a listing
   *  already supplies totals, and captured embedding state; undefined where the stand-in holds
   *  no text of it or the parser refused it. */
  blocksOf(
    id: string,
    text: Pick<ParsedText, "blocks"> | ParserRefusal | undefined
  ): Json[] | undefined {
    if (text === undefined || isRefusal(text)) return undefined;
    const blocks = blocksOf(
      text,
      this.#anchoredReferences(id, "comments"),
      this.#anchoredReferences(id, "asks")
    );
    const captured = this.capturedParsed(id).blockReads;
    if (captured.size === 0) return blocks;
    return blocks.map((block, index) => {
      const previous = captured.get(block.id);
      if (previous === undefined) return block;
      const references = { ...block.references };
      for (const kind of ["comments", "asks"] as const) {
        const baseline = isJson(previous.row.references)
          ? previous.row.references[kind]
          : undefined;
        if (typeof baseline !== "number") continue;
        const counts = this.#anchored.get(kind)?.get(id);
        const known = (text.blocks[index]?.descendants ?? []).reduce(
          (sum, descendant) => sum + (counts?.get(descendant) ?? 0),
          counts?.get(block.id) ?? 0
        );
        references[kind] = baseline + block.references[kind] - known;
      }
      const markdown = text.blocks[index]?.markdown;
      const unchanged = markdown === previous.stored || markdown === previous.served;
      return {
        ...block,
        references,
        ...(unchanged && typeof previous.row.embedding === "string"
          ? { embedding: previous.row.embedding }
          : {}),
      };
    });
  }

  /** Anchored rows in any state, counted once by id across captured reads. Run-written rows
   *  are added at each read so an earlier blocks read cannot leave the count stale. */
  #anchoredReferences(id: string, kind: "comments" | "asks"): ReadonlyMap<string, number> {
    let captured = this.#anchored.get(kind);
    if (captured === undefined) {
      const read = kind === "comments" ? capturedAnchoredComments : capturedAnchoredAsks;
      captured = read(this.#byPath.keys(), (path) => this.#captured(path));
      this.#anchored.set(kind, captured);
    }
    const counts = new Map(captured.get(id));
    for (const state of this.#issues.values()) {
      for (const row of state[kind]) {
        const anchor = isJson(row.anchor) ? row.anchor : undefined;
        const block = text(anchor?.block_id);
        if (anchor?.artifact_id === id && block !== undefined && block !== "")
          counts.set(block, (counts.get(block) ?? 0) + 1);
      }
    }
    return counts;
  }

  /** A document's live text (ArtifactText), with its blocks for `?blocks=true` where the case's
   *  parser reads it (`blocksOf`). */
  text(doc: HeldDocument, query: URLSearchParams): ServedRead | undefined {
    if (doc.markdown === undefined || doc.token === undefined) return undefined;
    const blocks = query.get("blocks") === "true";
    if ([...query.keys()].some((key) => key !== "blocks")) return undefined;
    const parsed = parsedText(doc);
    const listed = blocks
      ? this.blocksOf(String(doc.artifact.id), parsed?.read ?? doc.text)
      : undefined;
    if (blocks && listed === undefined) return undefined;
    return {
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        ...(parsed?.separateAsks && parsed.asks?.length ? { asks: parsed.asks } : {}),
        markdown: parsed?.read?.markdown ?? doc.markdown,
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
