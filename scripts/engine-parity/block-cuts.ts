import { stableJSON } from "./canonical.ts";
import type { JSONNode } from "./engine.ts";

export const BLOCK_CUT_CLASS = "typed-block-content-cut";
export const TRAILING_CODE_LINES_CLASS = "trailing whitespace-only code lines";

export interface BlockCut {
  context: "item" | "document";
  blockID?: string;
  type?: string;
  hash?: string;
  block?: {
    id: string;
    type: string;
    from: number;
    to: number;
    token: string;
    references: unknown;
    attributes?: unknown;
  };
  from: number;
  to: number;
  content: string;
  refusal?: string;
  body?: JSONNode;
  latest?: JSONNode;
  parsed_body?: JSONNode;
  parsed_latest?: JSONNode;
  in_place_body?: JSONNode;
  in_place_latest?: JSONNode;
}

export interface BlockCutRecord {
  id: string;
  source: string;
  refusal?: string;
  documentRefusal?: string;
  documentMarkdown?: string;
  blocks: BlockCut[];
}

export interface BlockCuts {
  blocks: number;
  bytesOnly: number;
  treeChanged: number;
  refusalChanged: number;
  splitChanged: number;
  fieldsChanged: number;
  inPlaceMismatch: number;
  trailingWhitespaceCodeLines: number;
}

export function cutContext(source: string): "item-body" | "item-latest" | "document" | "none" {
  if (/^production:document-(latest|approved)$/.test(source)) return "document";
  if (/^production:(comment|reply|message)$/.test(source)) return "item-body";
  if (source === "production:priority-description") return "none";
  return "item-latest";
}
function trailingCodeLinesOnly(cut?: JSONNode, inPlace?: JSONNode): boolean {
  let changed = false;
  const walk = (left?: JSONNode, right?: JSONNode): boolean => {
    if (stableJSON(left) === stableJSON(right)) return true;
    if (
      !left ||
      !right ||
      stableJSON({ ...left, content: undefined }) !== stableJSON({ ...right, content: undefined })
    )
      return false;
    const before = left.content ?? [];
    const after = right.content ?? [];
    if (left.type === "code_block") {
      if (before.length > 1 || after.length > 1) return false;
      const a = before[0] ?? { type: "text", text: "" };
      const b = after[0] ?? { type: "text", text: "" };
      if (
        a.type !== "text" ||
        b.type !== "text" ||
        typeof a.text !== "string" ||
        typeof b.text !== "string" ||
        stableJSON({ ...a, text: undefined }) !== stableJSON({ ...b, text: undefined })
      )
        return false;
      const withoutTrailingLines = (text: string) => text.replace(/(?:\n[ \t]*)+$/u, "");
      if (a.text === b.text || withoutTrailingLines(a.text) !== withoutTrailingLines(b.text))
        return false;
      changed = true;
      return true;
    }
    return (
      before.length === after.length && before.every((node, index) => walk(node, after[index]))
    );
  };
  return walk(cut, inPlace) && changed;
}

export function compareBlockCuts(
  base: BlockCutRecord,
  head: BlockCutRecord
): {
  counts?: BlockCuts;
  fields: [string, string | undefined][];
  diagnostics: [string, string | undefined][];
} {
  const context = cutContext(base.source);
  if (context === "none") return { fields: [], diagnostics: [] };
  const accepts = (block: BlockCut) =>
    !base.source.startsWith("production:") ||
    block.context === (context === "document" ? "document" : "item");
  const left = base.blocks.filter(accepts);
  const right = head.blocks.filter(accepts);
  const counts: BlockCuts = {
    blocks: Math.max(left.length, right.length),
    bytesOnly: 0,
    treeChanged: 0,
    refusalChanged: 0,
    splitChanged: 0,
    fieldsChanged: 0,
    inPlaceMismatch: 0,
    trailingWhitespaceCodeLines: 0,
  };
  if (counts.blocks === 0) return { fields: [], diagnostics: [] };
  let outcome: string | undefined;
  let tree: string | undefined;
  let fields: string | undefined;
  let inPlace: string | undefined;
  let trailing: string | undefined;
  if (
    !base.source.startsWith("production:")
      ? base.refusal !== head.refusal || base.documentRefusal !== head.documentRefusal
      : context === "document"
        ? base.documentRefusal !== head.documentRefusal
        : base.refusal !== head.refusal
  ) {
    counts.refusalChanged++;
    outcome = "cut split refusal changed";
  }
  const mode = context === "item-body" ? "body" : "latest";
  const modesOf = (block: BlockCut): ("body" | "latest")[] =>
    block.context === "document"
      ? ["latest"]
      : base.source.startsWith("production:")
        ? [mode]
        : ["body", "latest"];
  const keyOf = (block: BlockCut) =>
    `${block.context}:${block.blockID ?? `${block.from}:${block.to}`}`;
  const heads = new Map(right.map((block) => [keyOf(block), block]));
  for (const block of left) {
    const key = keyOf(block);
    const other = heads.get(key);
    if (!other) {
      counts.splitChanged++;
      outcome ??= "cut block split changed";
      continue;
    }
    heads.delete(key);
    const metadata = (cut: BlockCut) =>
      cut.block
        ? {
            type: cut.block.type,
            token: cut.block.token,
            references: cut.block.references,
            attributes: cut.block.attributes,
          }
        : { type: cut.type };
    if (stableJSON(metadata(block)) !== stableJSON(metadata(other))) {
      counts.fieldsChanged++;
      fields = "cut typed block fields changed";
    }
    if (block.refusal !== other.refusal) {
      counts.refusalChanged++;
      outcome ??= "cut refusal changed";
    } else if (modesOf(block).some((read) => stableJSON(block[read]) !== stableJSON(other[read]))) {
      counts.treeChanged++;
      tree ??= "cut text tree changed";
    } else if (block.content !== other.content) {
      counts.bytesOnly++;
    }
  }
  if (heads.size > 0) {
    counts.splitChanged += heads.size;
    outcome ??= "cut block split changed";
  }
  for (const block of right) {
    if (block.refusal !== undefined) continue;
    const mismatches = modesOf(block).filter(
      (read) => stableJSON(block[`parsed_${read}`]) !== stableJSON(block[`in_place_${read}`])
    );
    if (mismatches.length === 0) continue;
    counts.inPlaceMismatch++;
    if (
      mismatches.every((read) =>
        trailingCodeLinesOnly(block[`parsed_${read}`], block[`in_place_${read}`])
      )
    ) {
      counts.trailingWhitespaceCodeLines++;
      trailing = "cut trailing whitespace-only code lines";
    } else {
      inPlace = "cut in-place tree changed";
    }
  }
  return {
    counts,
    fields: [
      ["cut:outcome", outcome],
      ["cut:text_tree", tree],
      ["cut:fields", fields],
    ],
    diagnostics: [
      ["cut:in_place", inPlace],
      ["cut:trailing_code_lines", trailing],
    ],
  };
}
