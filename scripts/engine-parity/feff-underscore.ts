// feff-underscore.ts - the class of a U+FEFF right before an underscore run, as in
//
//   \ufeff_under_ Quokka words
//
// which main's reader keeps as text with its underscores and the editor's engine reads as
// emphasis over `under`. A text is a candidate where its Markdown holds U+FEFF, `_`, a run without
// `_` or a line end, and `_`; each reader's tree then says which reading it took: a text node
// under the emphasis mark holding that run, or a text node holding the run with its underscores.
import type { JSONNode } from "./engine.ts";

export const FEFF_UNDERSCORE_CLASS = "feff-before-underscore";

/** How the two readers read the runs: main as text and the engine as emphasis (the class's case),
 *  both as emphasis, both as text, or another reading. */
export type FeffUnderscore = "pmdocTextEngineEmphasis" | "bothEmphasis" | "bothText" | "other";

const RUN = /\uFEFF_([^_\r\n]+)_/g;

type Reading = "emphasis" | "text" | "neither";

function readingOf(tree: JSONNode | undefined, runs: Set<string>): Reading {
  let emphasis = false;
  let text = false;
  const walk = (node: JSONNode) => {
    if (node.type === "text" && node.text !== undefined) {
      if (node.marks?.some((mark) => mark.type === "emphasis") && runs.has(node.text)) {
        emphasis = true;
      }
      for (const run of runs) if (node.text.includes(`_${run}_`)) text = true;
    }
    for (const child of node.content ?? []) walk(child);
  };
  if (tree) walk(tree);
  return emphasis ? "emphasis" : text ? "text" : "neither";
}

/** The reading of a text in the class, or undefined where its Markdown holds no such run. */
export function feffUnderscore(
  markdown: string,
  pmdocTree: JSONNode | undefined,
  engineTree: JSONNode | undefined
): FeffUnderscore | undefined {
  const runs = new Set([...markdown.matchAll(RUN)].map((match) => match[1] as string));
  if (runs.size === 0) return undefined;
  const pmdoc = readingOf(pmdocTree, runs);
  const engine = readingOf(engineTree, runs);
  if (pmdoc === "text" && engine === "emphasis") return "pmdocTextEngineEmphasis";
  if (pmdoc === "emphasis" && engine === "emphasis") return "bothEmphasis";
  if (pmdoc === "text" && engine === "text") return "bothText";
  return "other";
}
