/**
 * The block pointers a Dispatch document's text holds, read as the rig's seeder reads a captured
 * document's pointers before it seeds a case's world: `rebuild.ts stage` follows each one, so the
 * bundle holds every document the seeder looks a pointer up in.
 */
import { readFileSync } from "node:fs";
import type { BlockSchema } from "@legion/contracts";
import {
  type DispatchBlockReference,
  parseCanonicalBlockReference,
} from "@legion/contracts/dispatch-block-ref";

const schema: BlockSchema = JSON.parse(
  readFileSync(
    new URL("../../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
    "utf8"
  )
);
/** Each typed block's attributes of kind `block[]`, by the block's name. */
const pointerAttributes = new Map(
  schema.types.map(({ name, attributes }) => [
    name,
    new Set(
      Object.entries(attributes).flatMap(([attribute, { kind }]) =>
        kind === "block[]" ? [attribute] : []
      )
    ),
  ])
);

/**
 * Each block reference that a typed block's `block[]` attribute in `markdown` holds, in the order
 * the text holds them. It reads the typed-block opening lines Dispatch's Markdown renderer writes
 * (`:::<type>{…}`), in a list item or a block quote too, and skips the front matter and fenced
 * code; a fence opened in a block quote ends with that quote. The attributes it reads are those
 * the manifest `packages/envoy/internal/dispatch/pmdoc/schema/blocks.json` declares of kind
 * `block[]` for the block's type; it splits each value on whitespace and keeps each word that
 * `parseCanonicalBlockReference` reads as one block reference.
 */
export function blockPointers(markdown: string): DispatchBlockReference[] {
  const pointers: DispatchBlockReference[] = [];
  let fence: { marker: string; quotes: number } | undefined;
  const frontmatter = /^---[ \t]*\r?\n(?:[^\n]*\n)*?---[ \t]*(?:\r?\n|$)/.exec(markdown);
  for (const line of markdown.slice(frontmatter?.[0].length ?? 0).split(/\r?\n/)) {
    const prefix = /^[ \t]*(?:>[ \t]*)*/.exec(line)?.[0] ?? "";
    const quotes = prefix.match(/>/g)?.length ?? 0;
    const unquoted = line.slice(prefix.length);
    if (fence !== undefined && quotes < fence.quotes) fence = undefined;
    if (fence !== undefined) {
      const close = /^(`{3,}|~{3,})[ \t]*$/.exec(unquoted)?.[1];
      if (quotes === fence.quotes && close?.startsWith(fence.marker)) fence = undefined;
      continue;
    }
    const content = unquoted.replace(/^(?:[-+*]|\d+[.)])[ \t]+/, "");
    const [, marker, info] = /^(`{3,}|~{3,})(.*)$/.exec(content) ?? [];
    if (marker !== undefined && !(marker.startsWith("`") && info?.includes("`"))) {
      fence = { marker, quotes };
      continue;
    }
    const [, type = "", attributes = ""] = /^:{3,}([\w-]+)\{(.*)\}[ \t]*$/.exec(content) ?? [];
    const declared = pointerAttributes.get(type);
    if (declared === undefined || declared.size === 0) continue;
    for (const [, name = "", value = ""] of attributes.matchAll(
      /(?:^|[ \t]+)([\w-]+)="([^"]*)"/g
    )) {
      if (!declared.has(name)) continue;
      for (const word of value.split(/\s+/)) {
        const reference = parseCanonicalBlockReference(word);
        if (reference !== undefined) pointers.push(reference);
      }
    }
  }
  return pointers;
}
