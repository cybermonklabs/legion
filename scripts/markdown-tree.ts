// The Markdown reading the guide checks share: the tree as GitHub reads it, the files of a guide
// directory, and the anchor a heading serves.
import { readdirSync } from "node:fs";
import { resolve } from "node:path";
import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmFromMarkdown } from "mdast-util-gfm";
import { gfm } from "micromark-extension-gfm";

/** A node of the mdast tree fromMarkdown reads, by the fields the checks read. */
export interface MarkdownNode {
  type: string;
  children?: MarkdownNode[];
  depth?: number;
  url?: string;
  value?: string;
  position?: {
    start: { line: number; offset?: number };
    end: { line: number; offset?: number };
  };
}

/** The tree of `text` as GitHub reads it: CommonMark with the GFM extensions. */
export function markdownTree(text: string): MarkdownNode {
  return fromMarkdown(text, {
    extensions: [gfm()],
    mdastExtensions: [gfmFromMarkdown()],
  }) as MarkdownNode;
}

/** `node` and every node under it, each before its children. */
export function nodesOf(node: MarkdownNode): MarkdownNode[] {
  return [node, ...(node.children ?? []).flatMap(nodesOf)];
}

/**
 * Every Markdown file of `directory` under `root`, read recursively from the directory as it
 * stands, as a path from `root`, in sorted order.
 */
export function markdownFiles(root: string, directory: string): string[] {
  return readdirSync(resolve(root, directory), { withFileTypes: true })
    .flatMap((entry) => {
      const path = `${directory}/${entry.name}`;
      if (entry.isDirectory()) return markdownFiles(root, path);
      return entry.isFile() && entry.name.endsWith(".md") ? [path] : [];
    })
    .sort();
}

/**
 * The anchor GitHub gives a heading: lower case, each space a hyphen, and every character but a
 * letter, a digit, a hyphen and an underscore dropped.
 */
export function anchorOf(heading: string): string {
  return heading
    .toLowerCase()
    .replaceAll(" ", "-")
    .replaceAll(/[^\p{L}\p{N}_-]/gu, "");
}
