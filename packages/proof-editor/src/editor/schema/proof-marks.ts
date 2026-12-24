/**
 * Proof Mark Schemas
 *
 * Anchors for suggestions, comments, review marks, and authored marks.
 * Serialized as inline HTML spans with data-proof attributes.
 */

import type { Attrs, Mark, MarkType } from "@milkdown/kit/prose/model";
import type { MarkSchema, ParserState, SerializerState } from "@milkdown/kit/transformer";
import type { NamedMarkSchema } from "./headless-schemas";

type ProofSuggestionKind = "insert" | "delete" | "replace";

type ProofNode = {
  type?: string;
  proof?: string;
  attrs?: Record<string, string | null | undefined>;
  children?: unknown[];
};

function normalizeSuggestionKind(kind: string | null | undefined): ProofSuggestionKind {
  if (kind === "insert" || kind === "delete" || kind === "replace") return kind;
  return "replace";
}

function parseCommonAttrs(dom: HTMLElement): { id: string | null; by: string } {
  return {
    id: dom.getAttribute("data-id"),
    by: dom.getAttribute("data-by") || "unknown",
  };
}

function parseBooleanAttr(value: string | null): boolean | null {
  if (value === null) return null;
  if (value === "true") return true;
  if (value === "false") return false;
  return null;
}

function buildCommonDomAttrs(mark: {
  attrs: { id?: string | null; by?: string | null };
}): Record<string, string> {
  const attrs: Record<string, string> = {};
  if (mark.attrs.id) attrs["data-id"] = mark.attrs.id;
  if (mark.attrs.by) attrs["data-by"] = mark.attrs.by;
  return attrs;
}

function serializeProofMark(
  state: SerializerState,
  mark: Mark,
  proof: string,
  attrs: Record<string, string | null>
): void {
  state.withMark(mark, "proofMark", undefined, { proof, attrs });
}

/**
 * The comment and suggestion spans the markdown parser has open, outermost first, per parser
 * state and mark type. Two people's comments (or suggestions) may cover the same text, so their
 * spans nest, but `ParserState.closeMark` drops every open mark of the type: closing an inner
 * comment would end the comment around it too. The runner closes its own span, then re-opens the
 * outer ones.
 */
const openProofSpans = new WeakMap<ParserState, Map<MarkType, Attrs[]>>();

function runNestableProofMark(
  state: ParserState,
  node: ProofNode,
  markType: MarkType,
  attrs: Attrs
): void {
  let byType = openProofSpans.get(state);
  if (!byType) {
    byType = new Map();
    openProofSpans.set(state, byType);
  }
  const outer = byType.get(markType) ?? [];
  byType.set(markType, outer);
  state.openMark(markType, attrs);
  outer.push(attrs);
  try {
    state.next((node.children || []) as Parameters<ParserState["next"]>[0]);
  } finally {
    outer.pop();
    state.closeMark(markType);
    for (const outerAttrs of outer) state.openMark(markType, outerAttrs);
  }
}

// Suggestion mark
export const proofSuggestionSpec: MarkSchema = {
  attrs: {
    id: { default: null },
    kind: { default: "replace" },
    by: { default: "unknown" },
    content: { default: null },
    status: { default: null },
    createdAt: { default: null },
    runId: { default: null },
    focusAreaId: { default: null },
    focusAreaName: { default: null },
    agentId: { default: null },
    proposalId: { default: null },
    provisional: { default: null },
    orchestrator: { default: null },
    debugAutoFixedQuotes: { default: null },
    debugAutoFixedQuotesReason: { default: null },
  },
  inclusive: false,
  // Two people's suggestions may cover the same text: by default a mark excludes its own type,
  // and adding one would cut the other out of the overlap.
  excludes: "",
  spanning: true,
  parseDOM: [
    {
      tag: 'span[data-proof="suggestion"]',
      getAttrs: (dom: HTMLElement): Attrs => {
        const attrs = parseCommonAttrs(dom);
        const provisional = parseBooleanAttr(dom.getAttribute("data-provisional"));
        const orchestrator = parseBooleanAttr(dom.getAttribute("data-orchestrator"));
        const debugAutoFixedQuotes = parseBooleanAttr(
          dom.getAttribute("data-debug-autofixed-quotes")
        );
        return {
          ...attrs,
          kind: normalizeSuggestionKind(dom.getAttribute("data-kind")),
          content: dom.getAttribute("data-content"),
          status: dom.getAttribute("data-status"),
          createdAt: dom.getAttribute("data-created-at"),
          runId: dom.getAttribute("data-run-id"),
          focusAreaId: dom.getAttribute("data-focus-area-id"),
          focusAreaName: dom.getAttribute("data-focus-area-name"),
          agentId: dom.getAttribute("data-agent-id"),
          proposalId: dom.getAttribute("data-proposal-id"),
          provisional: provisional ?? null,
          orchestrator: orchestrator ?? null,
          debugAutoFixedQuotes: debugAutoFixedQuotes ?? null,
          debugAutoFixedQuotesReason: dom.getAttribute("data-debug-autofixed-quotes-reason"),
        };
      },
    },
  ],
  toDOM: (mark) => {
    const domAttrs: Record<string, string> = {
      "data-proof": "suggestion",
      "data-kind": normalizeSuggestionKind(mark.attrs.kind),
      ...buildCommonDomAttrs(mark),
    };
    if (mark.attrs.content) domAttrs["data-content"] = String(mark.attrs.content);
    if (mark.attrs.status) domAttrs["data-status"] = String(mark.attrs.status);
    if (mark.attrs.createdAt) domAttrs["data-created-at"] = String(mark.attrs.createdAt);
    if (mark.attrs.runId) domAttrs["data-run-id"] = String(mark.attrs.runId);
    if (mark.attrs.focusAreaId) domAttrs["data-focus-area-id"] = String(mark.attrs.focusAreaId);
    if (mark.attrs.focusAreaName) {
      domAttrs["data-focus-area-name"] = String(mark.attrs.focusAreaName);
    }
    if (mark.attrs.agentId) domAttrs["data-agent-id"] = String(mark.attrs.agentId);
    if (mark.attrs.proposalId) domAttrs["data-proposal-id"] = String(mark.attrs.proposalId);
    if (typeof mark.attrs.provisional === "boolean") {
      domAttrs["data-provisional"] = String(mark.attrs.provisional);
    }
    if (typeof mark.attrs.orchestrator === "boolean") {
      domAttrs["data-orchestrator"] = String(mark.attrs.orchestrator);
    }
    if (typeof mark.attrs.debugAutoFixedQuotes === "boolean") {
      domAttrs["data-debug-autofixed-quotes"] = String(mark.attrs.debugAutoFixedQuotes);
    }
    if (mark.attrs.debugAutoFixedQuotesReason) {
      domAttrs["data-debug-autofixed-quotes-reason"] = String(
        mark.attrs.debugAutoFixedQuotesReason
      );
    }
    return ["span", domAttrs, 0];
  },
  parseMarkdown: {
    match: (node) =>
      (node as ProofNode).type === "proofMark" && (node as ProofNode).proof === "suggestion",
    runner: (state, node, markType) => {
      const proofNode = node as ProofNode;
      const attrs = proofNode.attrs || {};
      const provisional = parseBooleanAttr(attrs.provisional ?? null);
      const orchestrator = parseBooleanAttr(attrs.orchestrator ?? null);
      runNestableProofMark(state, proofNode, markType, {
        id: attrs.id ?? null,
        kind: normalizeSuggestionKind(attrs.kind),
        by: attrs.by ?? "unknown",
        content: attrs.content ?? null,
        status: attrs.status ?? null,
        createdAt: attrs.createdAt ?? null,
        runId: attrs.runId ?? null,
        focusAreaId: attrs.focusAreaId ?? null,
        focusAreaName: attrs.focusAreaName ?? null,
        agentId: attrs.agentId ?? null,
        proposalId: attrs.proposalId ?? null,
        provisional: provisional ?? null,
        orchestrator: orchestrator ?? null,
      });
    },
  },
  toMarkdown: {
    match: (mark) => mark.type.name === "proofSuggestion",
    runner: (state, mark) => {
      serializeProofMark(state, mark, "suggestion", {
        id: mark.attrs.id ?? null,
        by: mark.attrs.by ?? null,
        kind: normalizeSuggestionKind(mark.attrs.kind),
      });
    },
  },
};

// Comment mark
export const proofCommentSpec: MarkSchema = {
  attrs: {
    id: { default: null },
    by: { default: "unknown" },
  },
  inclusive: false,
  // Two people's comments may cover the same text: by default a mark excludes its own type, and
  // adding one would cut the other out of the overlap.
  excludes: "",
  spanning: true,
  parseDOM: [
    {
      tag: 'span[data-proof="comment"]',
      getAttrs: (dom: HTMLElement): Attrs => parseCommonAttrs(dom),
    },
  ],
  toDOM: (mark) => ["span", { "data-proof": "comment", ...buildCommonDomAttrs(mark) }, 0],
  parseMarkdown: {
    match: (node) =>
      (node as ProofNode).type === "proofMark" && (node as ProofNode).proof === "comment",
    runner: (state, node, markType) => {
      const proofNode = node as ProofNode;
      const attrs = proofNode.attrs || {};
      runNestableProofMark(state, proofNode, markType, {
        id: attrs.id ?? null,
        by: attrs.by ?? "unknown",
      });
    },
  },
  toMarkdown: {
    match: (mark) => mark.type.name === "proofComment",
    runner: (state, mark) => {
      serializeProofMark(state, mark, "comment", {
        id: mark.attrs.id ?? null,
        by: mark.attrs.by ?? null,
      });
    },
  },
};

// Flagged mark
export const proofFlaggedSpec: MarkSchema = {
  attrs: {
    id: { default: null },
    by: { default: "unknown" },
  },
  inclusive: false,
  spanning: true,
  parseDOM: [
    {
      tag: 'span[data-proof="flagged"]',
      getAttrs: (dom: HTMLElement): Attrs => parseCommonAttrs(dom),
    },
  ],
  toDOM: (mark) => ["span", { "data-proof": "flagged", ...buildCommonDomAttrs(mark) }, 0],
  parseMarkdown: {
    match: (node) =>
      (node as ProofNode).type === "proofMark" && (node as ProofNode).proof === "flagged",
    runner: (state, node, markType) => {
      const proofNode = node as ProofNode;
      const attrs = proofNode.attrs || {};
      state.openMark(markType, {
        id: attrs.id ?? null,
        by: attrs.by ?? "unknown",
      });
      state.next((proofNode.children || []) as Parameters<ParserState["next"]>[0]);
      state.closeMark(markType);
    },
  },
  toMarkdown: {
    match: (mark) => mark.type.name === "proofFlagged",
    runner: (state, mark) => {
      serializeProofMark(state, mark, "flagged", {
        id: mark.attrs.id ?? null,
        by: mark.attrs.by ?? null,
      });
    },
  },
};

// Approved mark
export const proofApprovedSpec: MarkSchema = {
  attrs: {
    id: { default: null },
    by: { default: "unknown" },
  },
  inclusive: false,
  spanning: true,
  parseDOM: [
    {
      tag: 'span[data-proof="approved"]',
      getAttrs: (dom: HTMLElement): Attrs => parseCommonAttrs(dom),
    },
  ],
  toDOM: (mark) => ["span", { "data-proof": "approved", ...buildCommonDomAttrs(mark) }, 0],
  parseMarkdown: {
    match: (node) =>
      (node as ProofNode).type === "proofMark" && (node as ProofNode).proof === "approved",
    runner: (state, node, markType) => {
      const proofNode = node as ProofNode;
      const attrs = proofNode.attrs || {};
      state.openMark(markType, {
        id: attrs.id ?? null,
        by: attrs.by ?? "unknown",
      });
      state.next((proofNode.children || []) as Parameters<ParserState["next"]>[0]);
      state.closeMark(markType);
    },
  },
  toMarkdown: {
    match: (mark) => mark.type.name === "proofApproved",
    runner: (state, mark) => {
      serializeProofMark(state, mark, "approved", {
        id: mark.attrs.id ?? null,
        by: mark.attrs.by ?? null,
      });
    },
  },
};

// Authored mark
export const proofAuthoredSpec: MarkSchema = {
  attrs: {
    by: { default: "human:unknown" },
    id: { default: null },
  },
  inclusive: true,
  excludes: "proofAuthored",
  spanning: true,
  parseDOM: [
    {
      tag: 'span[data-proof="authored"]',
      getAttrs: (dom: HTMLElement): Attrs => ({
        by: dom.getAttribute("data-by") || "human:unknown",
        id: dom.getAttribute("data-proof-id") || dom.getAttribute("data-id") || null,
      }),
    },
  ],
  toDOM: (mark) => [
    "span",
    {
      "data-proof": "authored",
      "data-by": mark.attrs.by,
      "data-proof-id": mark.attrs.id ?? null,
    },
    0,
  ],
  parseMarkdown: {
    match: (node) =>
      (node as ProofNode).type === "proofMark" && (node as ProofNode).proof === "authored",
    runner: (state, node, markType) => {
      const proofNode = node as ProofNode;
      const attrs = proofNode.attrs || {};
      state.openMark(markType, {
        by: attrs.by ?? "human:unknown",
        id: attrs.id ?? null,
      });
      state.next((proofNode.children || []) as Parameters<ParserState["next"]>[0]);
      state.closeMark(markType);
    },
  },
  toMarkdown: {
    match: (mark) => mark.type.name === "proofAuthored",
    runner: (state, mark) => {
      serializeProofMark(state, mark, "authored", {
        by: mark.attrs.by ?? null,
        id: mark.attrs.id ?? null,
      });
    },
  },
};

export const proofMarkSpecs: readonly NamedMarkSchema[] = [
  ["proofSuggestion", proofSuggestionSpec],
  ["proofComment", proofCommentSpec],
  ["proofFlagged", proofFlaggedSpec],
  ["proofApproved", proofApprovedSpec],
  ["proofAuthored", proofAuthoredSpec],
];
