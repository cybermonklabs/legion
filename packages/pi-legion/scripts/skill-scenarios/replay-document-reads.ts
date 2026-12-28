import {
  anchoredTo,
  anchorOf,
  blocksOf,
  capturedAnchoredAsks,
  capturedAnchoredComments,
  capturedListed,
  countAnchor,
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
import type { HeldDocument } from "./replay-memory";
import { isJson, type Json, text } from "./replay-values";
import { jsonRead, type ServedRead } from "./stand-in-answers";

type AnchoredIssues = ReadonlyMap<
  string,
  { readonly comments: readonly Json[]; readonly asks: readonly Json[] }
>;

export type CapturedParse = {
  readonly live: Json | undefined;
  readonly markdown: string | undefined;
  readonly text: ParsedText | ParserRefusal | undefined;
  readonly blockReads: ReadonlyMap<string, CapturedBlockRead>;
};

type CapturedBlockRead = {
  readonly row: Json;
  stored?: string;
  served?: string;
};

export type DocumentReadsOf = {
  readonly byPath: ReadonlyMap<string, CapturedRead>;
  readonly parser: DispatchParser;
  readonly documents: ReadonlyMap<string, HeldDocument>;
  readonly issues: AnchoredIssues;
  readonly asks: readonly Json[];
  readonly captured: (path: string) => unknown;
  readonly pointedNamed: (key: string, document: string) => (artifact: Json) => boolean;
  readonly capturedArtifact: (
    match: (artifact: Json) => boolean,
    key?: string
  ) => { artifact: Json; issueKey: string } | undefined;
};

export class ReplayDocumentReads {
  readonly #byPath: ReadonlyMap<string, CapturedRead>;
  readonly #parser: DispatchParser;
  readonly #documents: ReadonlyMap<string, HeldDocument>;
  readonly #issues: AnchoredIssues;
  readonly #asks: readonly Json[];
  readonly #captured: (path: string) => unknown;
  readonly #pointedNamed: (key: string, document: string) => (artifact: Json) => boolean;
  readonly #capturedArtifact: DocumentReadsOf["capturedArtifact"];

  readonly #liveReads = new Map<string, Json | undefined>();
  readonly #capturedParses = new Map<string, CapturedParse>();
  readonly #anchored = new Map<"comments" | "asks", Map<string, Map<string, number>>>();

  constructor(of: DocumentReadsOf) {
    this.#byPath = of.byPath;
    this.#parser = of.parser;
    this.#documents = of.documents;
    this.#issues = of.issues;
    this.#asks = of.asks;
    this.#captured = of.captured;
    this.#pointedNamed = of.pointedNamed;
    this.#capturedArtifact = of.capturedArtifact;
  }

  #liveRead(id: string): Json | undefined {
    if (!this.#liveReads.has(id)) {
      const read =
        this.#captured(`/api/v1/artifacts/${id}/text`) ??
        this.#captured(`/api/v1/artifacts/${id}/text?blocks=true`);
      this.#liveReads.set(id, isJson(read) ? read : undefined);
    }
    return this.#liveReads.get(id);
  }

  capturedParsed(id: string): CapturedParse {
    let captured = this.#capturedParses.get(id);
    if (captured === undefined) {
      const withBlocks = this.#captured(`/api/v1/artifacts/${id}/text?blocks=true`);
      const live = this.#liveRead(id);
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
      id = text(this.#capturedArtifact(named, owner)?.artifact.id);
    }
    if (id === undefined || this.#documents.has(id)) return undefined;
    const live = this.#liveRead(id);
    if (live === undefined || !Array.isArray(live.asks) || live.asks.length === 0) return undefined;
    const parsed = this.capturedParsed(id).text;
    if (parsed === undefined || isRefusal(parsed) || !answersAsks(parsed)) return undefined;
    const rendering = parsed.read ?? parsed;
    const blocks = query.get("blocks") === "true" ? this.blocksOf(id, rendering) : undefined;
    const { blocks: _blocks, asks: _asks, ...read } = live;
    return jsonRead({
      ...read,
      markdown: rendering.markdown,
      ...(parsed.textAsks === undefined ? {} : { asks: parsed.textAsks }),
      ...(blocks === undefined ? {} : { blocks }),
    });
  }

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
    return blocks === undefined ? undefined : jsonRead(blocks);
  }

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
        const known = anchoredTo(
          { id: block.id, descendants: text.blocks[index]?.descendants },
          this.#anchored.get(kind)?.get(id)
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

  #anchoredReferences(id: string, kind: "comments" | "asks"): ReadonlyMap<string, number> {
    let captured = this.#anchored.get(kind);
    if (captured === undefined) {
      captured =
        kind === "comments"
          ? capturedAnchoredComments(this.#byPath.keys(), (path) => this.#captured(path))
          : capturedAnchoredAsks(this.#asks);
      this.#anchored.set(kind, captured);
    }
    const counts = new Map([[id, new Map(captured.get(id))]]);
    for (const state of this.#issues.values()) {
      for (const row of state[kind]) {
        const anchor = anchorOf(row);
        if (anchor?.document === id) countAnchor(counts, id, anchor.block);
      }
    }
    return counts.get(id) ?? new Map();
  }

  text(doc: HeldDocument, query: URLSearchParams): ServedRead | undefined {
    if (doc.markdown === undefined || doc.token === undefined) return undefined;
    const blocks = query.get("blocks") === "true";
    if ([...query.keys()].some((key) => key !== "blocks")) return undefined;
    const parsed = parsedText(doc);
    const listed = blocks
      ? this.blocksOf(String(doc.artifact.id), parsed?.read ?? doc.text)
      : undefined;
    if (blocks && listed === undefined) return undefined;
    return jsonRead({
      ...(parsed?.textAsks === undefined ? {} : { asks: parsed.textAsks }),
      markdown: parsed?.read?.markdown ?? doc.markdown,
      token: doc.token,
      unsettled: false,
      version: doc.versions.at(-1)?.number ?? null,
      ...(listed === undefined ? {} : { blocks: listed }),
    });
  }
}

export function parsedText(doc: HeldDocument): ParsedText | undefined {
  return doc.text !== undefined && !isRefusal(doc.text) ? doc.text : undefined;
}

function answersAsks(parsed: ParsedText): boolean {
  if (parsed.textAsks !== undefined) return true;
  const ids = new Set(
    parsed.blocks.filter((block) => block.type === "ask").map((block) => block.id)
  );
  return parsed.asks?.some((ask) => ids.has(ask.block_id)) === true;
}
