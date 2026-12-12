// canonical.ts - the one form both sides' ProseMirror JSON is compared in, and the shape of the
// first place two trees differ.
//
// pmdoc's JSON leaves out some attributes at their defaults (its display encoding leaves out
// every one it may), orders marks its own way and can hold two adjacent text nodes under the same
// marks; ProseMirror's JSON names every attribute, orders marks by schema rank and joins such
// text. None of that is a difference of the document, so canonicalTree fills every attribute the
// schema declares from its default, keeps an attribute the schema does not declare as it stands,
// sorts each mark set, joins adjacent text under equal marks and drops empty attribute, mark and
// content lists.
import type { Schema } from "prosemirror-model";
import type { JSONMark, JSONNode } from "./engine.ts";

export const BLOCK_ID = "blockId";

/** `node` without each block id that `source` does not hold: an id a reader minted, which no two
 *  readers mint alike, where an id the Markdown names is written in it (a typed block's
 *  `{#id}`). Both dumps apply it, each to the text the tree was read from. */
export function dropMintedIds(node: JSONNode, source: string): JSONNode {
  const out: JSONNode = { ...node };
  const id = node.attrs?.[BLOCK_ID];
  if (node.attrs && BLOCK_ID in node.attrs && (typeof id !== "string" || !source.includes(id))) {
    const { [BLOCK_ID]: _minted, ...rest } = node.attrs;
    out.attrs = rest;
  }
  if (node.content) out.content = node.content.map((child) => dropMintedIds(child, source));
  return out;
}

/** JSON text of `value` with every object's keys sorted, so equal values give equal text. */
export function stableJSON(value: unknown): string {
  return JSON.stringify(value, (_key, held) => {
    if (held === null || typeof held !== "object" || Array.isArray(held)) return held;
    return Object.fromEntries(Object.entries(held).sort(([a], [b]) => (a < b ? -1 : 1)));
  });
}

export interface CanonicalOptions {
  /** Drop every block id: a read-back held to a tree that came in with ids of its own. */
  dropIds?: boolean;
  /** Drop strong's and emphasis's `marker`: every reader holds a parsed mark with `*`, and a
   *  writer may hold a `_` mark that cannot open or close where it stands with `*`. */
  dropMarker?: boolean;
}

function withDefaults(
  given: Record<string, unknown> | undefined,
  declared: Record<string, { hasDefault: boolean; default: unknown }> | undefined,
  options: CanonicalOptions,
  marker: boolean
): Record<string, unknown> | undefined {
  const attrs: Record<string, unknown> = {};
  for (const [name, spec] of Object.entries(declared ?? {})) {
    if (given && name in given) attrs[name] = given[name] ?? null;
    else if (spec.hasDefault) attrs[name] = spec.default ?? null;
  }
  for (const [name, value] of Object.entries(given ?? {})) {
    if (!(name in attrs)) attrs[name] = value ?? null;
  }
  if (options.dropIds) delete attrs[BLOCK_ID];
  if (marker) delete attrs.marker;
  return Object.keys(attrs).length > 0 ? attrs : undefined;
}

function canonicalMarks(
  marks: JSONMark[] | undefined,
  schema: Schema,
  options: CanonicalOptions
): JSONMark[] | undefined {
  if (!marks || marks.length === 0) return undefined;
  return marks
    .map((mark) => {
      const attrs = withDefaults(
        mark.attrs,
        schema.marks[mark.type]?.attrs,
        options,
        options.dropMarker === true && (mark.type === "strong" || mark.type === "emphasis")
      );
      return attrs ? { type: mark.type, attrs } : { type: mark.type };
    })
    .sort((a, b) => {
      const left = stableJSON(a);
      const right = stableJSON(b);
      return left < right ? -1 : left > right ? 1 : 0;
    });
}

export function canonicalTree(
  node: JSONNode,
  schema: Schema,
  options: CanonicalOptions = {}
): JSONNode {
  const out: JSONNode = { type: node.type };
  const attrs = withDefaults(node.attrs, schema.nodes[node.type]?.attrs, options, false);
  if (attrs) out.attrs = attrs;
  if (node.type === "text") out.text = node.text ?? "";
  const marks = canonicalMarks(node.marks, schema, options);
  if (marks) out.marks = marks;
  const content: JSONNode[] = [];
  for (const child of node.content ?? []) {
    const canonical = canonicalTree(child, schema, options);
    const last = content.at(-1);
    if (
      last?.type === "text" &&
      canonical.type === "text" &&
      stableJSON(last.marks ?? []) === stableJSON(canonical.marks ?? [])
    ) {
      last.text = (last.text ?? "") + (canonical.text ?? "");
      continue;
    }
    if (canonical.type === "text" && canonical.text === "") continue;
    content.push(canonical);
  }
  if (content.length > 0) out.content = content;
  return out;
}

function markNames(marks: JSONMark[] | undefined): string[] {
  return (marks ?? []).map((mark) => mark.type);
}

/** Where `left` and `right`, two canonical trees, first differ, as a shape with no text of
 *  either tree in it (a class of difference), or undefined where they are equal. `left` is the
 *  reference side, named first. */
export function treeDifference(left: JSONNode, right: JSONNode): string | undefined {
  if (left.type !== right.type) return `node ${left.type}≠${right.type}`;
  const at = left.type;
  if (stableJSON(left.marks ?? []) !== stableJSON(right.marks ?? [])) {
    const leftNames = markNames(left.marks);
    const rightNames = markNames(right.marks);
    const only = (from: string[], other: string[]) => from.filter((name) => !other.includes(name));
    const lost = only(leftNames, rightNames);
    const gained = only(rightNames, leftNames);
    if (lost.length === 0 && gained.length === 0) {
      const changed = (left.marks ?? []).find(
        (mark, index) => stableJSON(mark) !== stableJSON(right.marks?.[index])
      );
      return `mark attrs ${changed?.type ?? "?"}`;
    }
    return `marks ${lost.map((name) => `-${name}`).join("")}${gained.map((name) => `+${name}`).join("")}`;
  }
  if (stableJSON(left.attrs ?? {}) !== stableJSON(right.attrs ?? {})) {
    const names = new Set([...Object.keys(left.attrs ?? {}), ...Object.keys(right.attrs ?? {})]);
    const changed = [...names]
      .filter((name) => stableJSON(left.attrs?.[name]) !== stableJSON(right.attrs?.[name]))
      .sort();
    return `attrs ${at}.${changed.join(",")}`;
  }
  if (left.type === "text" && left.text !== right.text) return "text";
  const leftContent = left.content ?? [];
  const rightContent = right.content ?? [];
  const shared = Math.min(leftContent.length, rightContent.length);
  for (let index = 0; index < shared; index++) {
    const inner = treeDifference(leftContent[index] as JSONNode, rightContent[index] as JSONNode);
    if (inner !== undefined) return inner;
  }
  if (leftContent.length !== rightContent.length) {
    const longer = leftContent.length > rightContent.length ? leftContent : rightContent;
    const extra = longer[shared]?.type ?? "?";
    const side = leftContent.length > rightContent.length ? "-" : "+";
    return `content of ${at} ${side}${extra}`;
  }
  return undefined;
}
