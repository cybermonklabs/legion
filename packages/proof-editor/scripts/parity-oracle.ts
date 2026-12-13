import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";

export const packages = [
  {
    name: "micromark",
    sources: [{ file: "lib/initialize/document.js", marker: "lazyScanFrom" }],
  },
  {
    name: "micromark-core-commonmark",
    sources: [
      { file: "lib/label-end.js", marker: "_labelEndSeen" },
      { file: "lib/list.js", marker: "markdownLineEnding" },
    ],
  },
  {
    name: "micromark-extension-gfm-footnote",
    sources: [{ file: "lib/syntax.js", marker: "_gfmFootnoteCallStop" }],
  },
  {
    name: "mdast-util-from-markdown",
    sources: [
      { file: "lib/index.js", marker: "function prepareList(events, start, length, insertions)" },
    ],
  },
] as const;

export type Tree = Record<string, string>;

/**
 * Where each package the fuzz needs stands, resolved from `from` through the package that depends
 * on it, so the walk holds in this workspace's isolated layout and in the oracle's hoisted one.
 */
export function locate(from: string): Tree {
  const at: Tree = {};
  const resolve = (name: string, source: string): string => {
    at[name] = dirname(Bun.resolveSync(name, source));
    return at[name];
  };
  const remarkParse = resolve("remark-parse", from);
  const fromMarkdown = resolve("mdast-util-from-markdown", remarkParse);
  resolve("micromark", fromMarkdown);
  resolve("micromark-core-commonmark", from);
  const remarkGfm = resolve("remark-gfm", from);
  const gfm = resolve("micromark-extension-gfm", remarkGfm);
  resolve("micromark-extension-gfm-footnote", gfm);
  resolve("mdast-util-gfm", remarkGfm);
  return at;
}

export function patchState(at: Tree, patched: boolean): void {
  for (const { name, sources } of packages) {
    for (const { file, marker } of sources) {
      const present = readFileSync(join(at[name], file), "utf8").includes(marker);
      if (present !== patched) {
        const where = patched ? "this workspace" : "the oracle";
        throw new Error(
          `${name}/${file} in ${where} ${present ? "carries" : "is missing"} optimization marker ${marker}`
        );
      }
    }
  }
}
