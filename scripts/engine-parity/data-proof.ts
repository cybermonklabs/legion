// Stored tags can become editor marks without surviving the next write. Count the reading and
// writing independently, and keep unknown Dispatch kinds apart from accepted reading classes.
import type { JSONNode } from "./engine.ts";

export const DATA_PROOF_CLASS = "data-proof-literal";
export const DATA_DISPATCH_CLASS = "data-dispatch-literal";

/** How the two readers read the text's tags: main as HTML and the engine as the mark (the class's
 *  case), both as the mark, both as HTML, or another reading. */
export type DataProof = "pmdocHtmlEngineMark" | "bothMark" | "bothHtml" | "other";

export const PROOF_KINDS = ["authored", "flagged", "approved", "comment", "suggestion"] as const;
export type TagKind = (typeof PROOF_KINDS)[number] | "ask" | "dispatch-unknown";
const MARKS: Record<string, TagKind> = {
  proofAuthored: "authored",
  proofFlagged: "flagged",
  proofApproved: "approved",
  proofComment: "comment",
  proofSuggestion: "suggestion",
  dispatchAsk: "ask",
};
const PROOF_VALUES: Record<string, TagKind> = {
  authored: "authored",
  flagged: "flagged",
  approved: "approved",
  comment: "comment",
  suggestion: "suggestion",
};
const OPENING = /^<span\b[^>]*\bdata-(proof|dispatch)\s*=\s*["']?([A-Za-z-]*)/i;
const WRITTEN = /<span\b[^>]*>/gi;
const CLOSING = /^<\/span\s*>$/i;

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
  /** Kinds an HTML opening of which has a `</span>` after it among its siblings. */
  closed: Set<TagKind>;
  /** Kinds an HTML opening of which has none: a span whose end the reader never meets, such as an
   *  opening tag alone on its line before another block. */
  unclosed: Set<TagKind>;
}

/** The kinds `tree` holds as inline HTML opening a tag, as the engine's mark, and, for the HTML,
 *  whether a closing tag follows the opening among its siblings. */
function kindsOf(tree: JSONNode | undefined): Kinds {
  const kinds: Kinds = { html: new Set(), mark: new Set(), closed: new Set(), unclosed: new Set() };
  const walk = (node: JSONNode) => {
    for (const each of node.marks ?? []) {
      const kind = MARKS[each.type];
      if (kind) kinds.mark.add(kind);
    }
    const children = node.content ?? [];
    children.forEach((child, index) => {
      if (child.type === "html" && typeof child.attrs?.value === "string") {
        const kind = tagKind(child.attrs.value);
        if (kind) {
          kinds.html.add(kind);
          const closes = children
            .slice(index + 1)
            .some(
              (later) => later.type === "html" && CLOSING.test(String(later.attrs?.value).trim())
            );
          (closes ? kinds.closed : kinds.unclosed).add(kind);
        }
      }
      walk(child);
    });
  };
  if (tree) walk(tree);
  return kinds;
}

export interface DataProofResult {
  reading: DataProof;
  kinds: TagKind[];
  /** Whether main's tree holds an opening of the family with no closing tag after it, and one
   *  with a closing tag; absent where main holds no HTML opening of the family. */
  unclosed?: boolean;
  closed?: boolean;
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
  const unclosed = [...pmdoc.unclosed].some((kind) => family.includes(kind));
  const closed = [...pmdoc.closed].some((kind) => family.includes(kind));
  return {
    reading,
    kinds,
    ...(pmdocHtml.size > 0 ? { unclosed, closed } : {}),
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
