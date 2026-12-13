// data-proof.ts - the class of a written authored, flagged or approved tag, such as
//
//   <span data-proof="authored" data-by="human:a">Zed</span>
//
// in a stored text, which main's reader keeps as inline HTML and the editor's engine reads as its
// proofAuthored, proofFlagged or proofApproved mark. Neither build's writer spells the tag from a
// live edit, so a stored text holds one only where Markdown arrived holding it. It is recognized
// on the trees: main's inline HTML node opening such a tag, and the engine's mark.
import type { JSONNode } from "./engine.ts";

export const DATA_PROOF_CLASS = "data-proof-literal";

/** How the two readers read the text's tags: main as HTML and the engine as the mark (the class's
 *  case), both as the mark, both as HTML, or another reading. */
export type DataProof = "pmdocHtmlEngineMark" | "bothMark" | "bothHtml" | "other";

const KINDS = ["authored", "flagged", "approved"] as const;
type ProofKind = (typeof KINDS)[number];
const MARKS: Record<string, ProofKind> = {
  proofAuthored: "authored",
  proofFlagged: "flagged",
  proofApproved: "approved",
};
const OPENING = /^<span\b[^>]*\bdata-proof\s*=\s*["']?(authored|flagged|approved)\b/i;

/** The kinds `tree` holds as inline HTML opening a tag and as the engine's mark. */
function kindsOf(tree: JSONNode | undefined): { html: Set<ProofKind>; mark: Set<ProofKind> } {
  const html = new Set<ProofKind>();
  const mark = new Set<ProofKind>();
  const walk = (node: JSONNode) => {
    if (node.type === "html" && typeof node.attrs?.value === "string") {
      const kind = OPENING.exec(node.attrs.value.trim())?.[1]?.toLowerCase();
      if (kind) html.add(kind as ProofKind);
    }
    for (const each of node.marks ?? []) {
      const kind = MARKS[each.type];
      if (kind) mark.add(kind);
    }
    for (const child of node.content ?? []) walk(child);
  };
  if (tree) walk(tree);
  return { html, mark };
}

/** Where either tree holds such a tag, how the readers read it and the kinds either holds;
 *  undefined otherwise. */
export function dataProof(
  pmdocTree: JSONNode | undefined,
  engineTree: JSONNode | undefined
): { reading: DataProof; kinds: ProofKind[] } | undefined {
  const pmdoc = kindsOf(pmdocTree);
  const engine = kindsOf(engineTree);
  const kinds = KINDS.filter((kind) =>
    [pmdoc.html, pmdoc.mark, engine.html, engine.mark].some((set) => set.has(kind))
  );
  if (kinds.length === 0) return undefined;
  const reading: DataProof =
    pmdoc.html.size > 0 && engine.mark.size > 0 && pmdoc.mark.size === 0
      ? "pmdocHtmlEngineMark"
      : pmdoc.mark.size > 0 && engine.mark.size > 0
        ? "bothMark"
        : pmdoc.html.size > 0 && engine.html.size > 0
          ? "bothHtml"
          : "other";
  return { reading, kinds };
}
