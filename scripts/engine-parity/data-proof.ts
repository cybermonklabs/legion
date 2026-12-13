// Stored tags can become editor marks without surviving the next write. Count the reading and
// writing independently, and keep unknown Dispatch kinds apart from accepted reading classes.
import type { JSONNode } from "./engine.ts";

export const DATA_PROOF_CLASS = "data-proof-literal";
export const DATA_DISPATCH_CLASS = "data-dispatch-literal";

/** How the two readers read the text's tags: main as HTML and the engine as the mark (the class's
 *  case), both as the mark, both as HTML, or another reading. */
export type DataProof = "pmdocHtmlEngineMark" | "bothMark" | "bothHtml" | "other";

export const PROOF_KINDS = ["authored", "flagged", "approved", "comment"] as const;
export type TagKind = (typeof PROOF_KINDS)[number] | "ask" | "dispatch-unknown";
const MARKS: Record<string, TagKind> = {
  proofAuthored: "authored",
  proofFlagged: "flagged",
  proofApproved: "approved",
  proofComment: "comment",
  dispatchAsk: "ask",
};
const PROOF_VALUES: Record<string, TagKind> = {
  authored: "authored",
  flagged: "flagged",
  approved: "approved",
  comment: "comment",
};
const OPENING = /^<span\b[^>]*\bdata-(proof|dispatch)\s*=\s*["']?([A-Za-z-]*)/i;
const WRITTEN = /<span\b[^>]*>/gi;

function tagKind(value: string): TagKind | undefined {
  const [, attribute, name] = OPENING.exec(value.trim()) ?? [];
  if (attribute === undefined || name === undefined) return undefined;
  if (attribute.toLowerCase() === "dispatch") {
    return name.toLowerCase() === "ask" ? "ask" : "dispatch-unknown";
  }
  return PROOF_VALUES[name.toLowerCase()];
}

interface Kinds {
  html: Set<TagKind>;
  mark: Set<TagKind>;
}

/** The kinds `tree` holds as inline HTML opening a tag and as the engine's mark. */
function kindsOf(tree: JSONNode | undefined): Kinds {
  const html = new Set<TagKind>();
  const mark = new Set<TagKind>();
  const walk = (node: JSONNode) => {
    if (node.type === "html" && typeof node.attrs?.value === "string") {
      const kind = tagKind(node.attrs.value);
      if (kind) html.add(kind);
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

export interface DataProofResult {
  reading: DataProof;
  kinds: TagKind[];
  /** Whether the head's writing of the text still spells a tag; undefined where it wrote none. */
  headKeepsTag?: boolean;
}

function familyOf(
  pmdoc: Kinds,
  engine: Kinds,
  family: readonly TagKind[],
  headWriting: string | undefined
): DataProofResult | undefined {
  const only = (set: Set<TagKind>) => new Set([...set].filter((kind) => family.includes(kind)));
  const pmdocHtml = only(pmdoc.html);
  const pmdocMark = only(pmdoc.mark);
  const engineHtml = only(engine.html);
  const engineMark = only(engine.mark);
  const kinds = family.filter((kind) =>
    [pmdocHtml, pmdocMark, engineHtml, engineMark].some((set) => set.has(kind))
  );
  if (kinds.length === 0) return undefined;
  const reading: DataProof =
    pmdocHtml.size > 0 && engineMark.size > 0 && pmdocMark.size === 0
      ? "pmdocHtmlEngineMark"
      : pmdocMark.size > 0 && engineMark.size > 0
        ? "bothMark"
        : pmdocHtml.size > 0 && engineHtml.size > 0
          ? "bothHtml"
          : "other";
  return {
    reading,
    kinds,
    ...(headWriting === undefined
      ? {}
      : {
          headKeepsTag: [...headWriting.matchAll(WRITTEN)].some((match) => {
            const kind = tagKind(match[0]);
            return kind !== undefined && family.includes(kind);
          }),
        }),
  };
}

/** The text's written data-proof tags and its written data-dispatch="ask" tags, each where either
 *  tree holds one (how the readers read them, their kinds and whether the head's writing keeps a
 *  tag), and whether main holds a data-dispatch tag of a kind the schema has no mark for. */
export function tagClasses(
  pmdocTree: JSONNode | undefined,
  engineTree: JSONNode | undefined,
  headWriting?: string
): { dataProof?: DataProofResult; dataDispatch?: DataProofResult; dispatchUnknown?: true } {
  const pmdoc = kindsOf(pmdocTree);
  const engine = kindsOf(engineTree);
  const proof = familyOf(pmdoc, engine, PROOF_KINDS, headWriting);
  const dispatch = familyOf(pmdoc, engine, ["ask"], headWriting);
  return {
    ...(proof ? { dataProof: proof } : {}),
    ...(dispatch ? { dataDispatch: dispatch } : {}),
    ...(pmdoc.html.has("dispatch-unknown") ? { dispatchUnknown: true as const } : {}),
  };
}
