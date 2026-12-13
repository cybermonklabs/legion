// html-paragraph.ts - a case of "a paragraph read as HTML or as text" (plan v92,
// dispatch://LINUX-3461/comment/7ebe2be3-3437-4e26-8601-96f23f8b6eec): a paragraph whose one
// inline is one inline-HTML tag alone on its line, such as a replacement by `<br>`, which main
// refuses as block HTML and the engine stores as a paragraph. It is recognized on the parsers'
// trees: a paragraph holding one `html` node whose value is one tag, or one text node of the same
// characters, and pmdoc's refusal of the whole-document read as block HTML.
import type { JSONNode } from "./engine.ts";

export const HTML_TAG_ALONE_CLASS = "html-tag-alone-paragraph";

/** How the two parsers read a text in the class: pmdoc refuses it as block HTML where the engine
 *  reads the tag as HTML, both read it as HTML, one reads it as HTML and the other as text, or
 *  another reading. */
export type TagAlone = "refuses" | "both" | "engine" | "pmdoc" | "other";
export type ReplacementConsequence =
  | "refusal-to-stored-paragraph"
  | "stored-paragraph-to-refusal"
  | "both-refuse"
  | "both-store"
  | "other"
  | "uncompared";

const ONE_TAG = /^<\/?[A-Za-z][A-Za-z0-9-]*(?:\s[^<>]*)?\/?>$/;

function* paragraphs(node: JSONNode): Generator<JSONNode> {
  if (node.type === "paragraph") {
    yield node;
    return;
  }
  for (const child of node.content ?? []) yield* paragraphs(child);
}

/** The tags `tree`'s paragraphs hold alone, as an `html` node and as text. */
function tagsAlone(tree: JSONNode | undefined): { html: Set<string>; text: Set<string> } {
  const html = new Set<string>();
  const text = new Set<string>();
  for (const paragraph of tree ? paragraphs(tree) : []) {
    const [only, ...rest] = paragraph.content ?? [];
    if (!only || rest.length > 0) continue;
    if (only.type === "html" && typeof only.attrs?.value === "string") {
      if (ONE_TAG.test(only.attrs.value.trim())) html.add(only.attrs.value.trim());
    } else if (
      only.type === "text" &&
      !only.marks?.length &&
      ONE_TAG.test((only.text ?? "").trim())
    ) {
      text.add((only.text ?? "").trim());
    }
  }
  return { html, text };
}

/** Where either tree holds a paragraph of one tag alone as HTML, how the parsers read it;
 *  undefined otherwise. `pmdocRefuses` is pmdoc's refusal of the whole-document read as block
 *  HTML, whose tree, where it refuses, is its display read. */
export function tagAlone(
  pmdocRefuses: boolean,
  pmdocTree: JSONNode | undefined,
  engineTree: JSONNode | undefined
): TagAlone | undefined {
  const pmdoc = tagsAlone(pmdocTree);
  const engine = tagsAlone(engineTree);
  if (pmdoc.html.size === 0 && engine.html.size === 0) return undefined;
  const any = (values: Set<string>, among: Set<string>) => [...values].some((v) => among.has(v));
  if (pmdocRefuses && engine.html.size > 0) return "refuses";
  if (any(engine.html, pmdoc.html)) return "both";
  if (any(engine.html, pmdoc.text)) return "engine";
  if (any(pmdoc.html, engine.text)) return "pmdoc";
  return "other";
}

export function holdsStandaloneBR(pmdocTree?: JSONNode, engineTree?: JSONNode): boolean {
  return tagsAlone(pmdocTree).html.has("<br>") || tagsAlone(engineTree).html.has("<br>");
}
