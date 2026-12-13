import { gfmFootnoteToMarkdown } from "mdast-util-gfm-footnote";
import type { Handle, State } from "mdast-util-to-markdown";

const spacesOrTabs = /^[ \t]+$/;
const lineEnding = /(\r?\n|\r)/;
const definitionMarkers = new WeakMap<State, string[]>();
// The extension always supplies this handler; its return type makes every handler optional.
const gfmFootnoteDefinition = gfmFootnoteToMarkdown().handlers?.footnoteDefinition as Handle;

function mapLines(value: string, map: (line: string, index: number) => string): string {
  const parts = value.split(lineEnding);
  for (let index = 0; index < parts.length; index += 2) parts[index] = map(parts[index], index / 2);
  return parts.join("");
}

function markerFor(node: unknown): string {
  const held = new Set<number>();
  for (const character of JSON.stringify(node)) {
    const point = character.codePointAt(0) as number;
    if (point >= 0xe000) held.add(point);
  }
  let point = 0xe000;
  while (held.has(point)) point++;
  return String.fromCodePoint(point);
}

/** GFM indents nonempty lines, but definition readers keep a blank line's columns as code
 *  text. A quote between the definition and code makes its indentation necessary. */
export function codeInDefinitionHandlers(code: Handle): {
  code: Handle;
  footnoteDefinition: Handle;
} {
  return {
    code(node, parent, state, info) {
      const written = code(node, parent, state, info);
      const marker = definitionMarkers.get(state)?.at(-1);
      if (marker === undefined) return written;
      return mapLines(written, (line) => (spacesOrTabs.test(line) ? marker + line : line));
    },
    footnoteDefinition(node, parent, state, info) {
      const marker = markerFor(node);
      let markers = definitionMarkers.get(state);
      if (markers === undefined) {
        markers = [];
        definitionMarkers.set(state, markers);
      }
      markers.push(marker);
      let written: string;
      try {
        written = gfmFootnoteDefinition(node, parent, state, info);
      } finally {
        markers.pop();
      }
      return mapLines(written, (line, index) => {
        if (index === 0 || !line.includes(marker)) return line;
        const unmarked = line.replace(marker, "");
        return spacesOrTabs.test(unmarked) ? unmarked.slice(4) : unmarked;
      });
    },
  };
}
