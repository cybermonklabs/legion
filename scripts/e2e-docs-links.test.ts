// Checks that every link of the live proofs' index and documents lands, on demand
// (bun test scripts/e2e-docs-links.test.ts) and in CI through Bazel.
import { expect, test } from "bun:test";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { dirname, relative, resolve } from "node:path";
import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmFromMarkdown } from "mdast-util-gfm";
import { gfm } from "micromark-extension-gfm";

const REPO_ROOT = resolve(import.meta.dir, "..");
/** The index whose entries keep the anchors that links and citations land on. */
const INDEX = "scripts/e2e/README.md";
/** The documents, one per script and helper, which the index entries name. */
const E2E_DOCS = "scripts/e2e/docs";

interface MarkdownNode {
  type: string;
  children?: MarkdownNode[];
  depth?: number;
  url?: string;
  value?: string;
  position?: { start: { line: number; offset?: number } };
}

/** The tree of `text` as GitHub reads it: CommonMark with the GFM extensions. */
function markdownTree(text: string): MarkdownNode {
  return fromMarkdown(text, {
    extensions: [gfm()],
    mdastExtensions: [gfmFromMarkdown()],
  }) as MarkdownNode;
}

/** `node` and every node under it, each before its children. */
function nodesOf(node: MarkdownNode): MarkdownNode[] {
  return [node, ...(node.children ?? []).flatMap(nodesOf)];
}

/** The text GitHub reads a heading as: its words and code spans, its link markup dropped. */
function textOf(node: MarkdownNode): string {
  if (node.type === "text" || node.type === "inlineCode") return node.value ?? "";
  return (node.children ?? []).map(textOf).join("");
}

/**
 * The anchor GitHub gives a heading: lower case, each space a hyphen, and every character but a
 * letter, a digit, a hyphen and an underscore dropped. A heading GitHub has seen before takes a
 * `-1`, `-2` and so on.
 */
function anchorsOf(text: string, seen: Map<string, number>): string {
  const base = text
    .toLowerCase()
    .replaceAll(" ", "-")
    .replaceAll(/[^\p{L}\p{N}_-]/gu, "");
  const n = seen.get(base) ?? 0;
  seen.set(base, n + 1);
  return n === 0 ? base : `${base}-${n}`;
}

/** Every Markdown file of `directory`, as a path from the repository root, in sorted order. */
function markdownFiles(directory: string): string[] {
  return readdirSync(resolve(REPO_ROOT, directory), { withFileTypes: true })
    .flatMap((entry) => {
      const path = `${directory}/${entry.name}`;
      if (entry.isDirectory()) return markdownFiles(path);
      return entry.isFile() && entry.name.endsWith(".md") ? [path] : [];
    })
    .sort();
}

const anchorCache = new Map<string, Set<string>>();

/** The anchors a Markdown file serves: one per heading, as GitHub names them. */
function anchorsIn(file: string): Set<string> {
  const held = anchorCache.get(file);
  if (held !== undefined) return held;
  const seen = new Map<string, number>();
  const anchors = new Set(
    nodesOf(markdownTree(readFileSync(resolve(REPO_ROOT, file), "utf8")))
      .filter(({ type }) => type === "heading")
      .map((heading) => anchorsOf(textOf(heading), seen))
  );
  anchorCache.set(file, anchors);
  return anchors;
}

function kindOf(path: string): "file" | "directory" | "absent" {
  try {
    return statSync(resolve(REPO_ROOT, path)).isDirectory() ? "directory" : "file";
  } catch {
    return "absent";
  }
}

/** Every link and link definition of `file`, with the line it stands on. */
function linksOf(file: string): { url: string; line: number }[] {
  return nodesOf(markdownTree(readFileSync(resolve(REPO_ROOT, file), "utf8")))
    .filter(({ type, url }) => (type === "link" || type === "definition") && url !== undefined)
    .map((node) => ({ url: node.url ?? "", line: node.position?.start.line ?? 0 }));
}

/** What stops `url`, a link of `file`, from landing, or nothing when it lands. */
function fault(file: string, url: string): string | undefined {
  if (url === "" || /^[a-z][a-z0-9+.-]*:/i.test(url) || url.startsWith("//")) return undefined;
  const hash = url.includes("#") ? url.indexOf("#") : url.length;
  const path = decodeURIComponent(url.slice(0, hash));
  const anchor = url.slice(hash + 1);
  const target = path === "" ? file : relative(REPO_ROOT, resolve(REPO_ROOT, dirname(file), path));
  if (target.startsWith("..")) return `leaves the repository (${target})`;
  const kind = kindOf(target);
  if (kind === "absent") return `names ${target}, which no file or directory holds`;
  if (anchor === "") return undefined;
  if (kind === "directory") return `names the directory ${target} with the anchor #${anchor}`;
  if (!target.endsWith(".md"))
    return `names the anchor #${anchor} in ${target}, which is no document`;
  if (!anchorsIn(target).has(anchor))
    return `names #${anchor}, which ${target} holds no heading for`;
  return undefined;
}

test("every link of the live proofs' index lands", () => {
  // Each entry of the index names the document that holds it, so that a link or a citation of an
  // entry's anchor still lands after the document moved. The index gains no entry for a document
  // added since it froze, so the documents it names are the ones it held then.
  const entries = linksOf(INDEX).filter(({ url }) => url.startsWith("docs/"));
  expect(entries.length).toBeGreaterThan(100);
  const faults = linksOf(INDEX).flatMap(({ url, line }) => {
    const found = fault(INDEX, url);
    return found === undefined ? [] : [`${INDEX}:${line} ${found}`];
  });
  expect(faults).toEqual([]);
});

test("every link of the live proofs' documents lands", () => {
  const files = markdownFiles(E2E_DOCS);
  // A directory with no document would check nothing, so it fails rather than passing empty.
  expect(files.length).toBeGreaterThan(100);
  const faults = files.flatMap((file) =>
    linksOf(file).flatMap(({ url, line }) => {
      const found = fault(file, url);
      return found === undefined ? [] : [`${file}:${line} ${found}`];
    })
  );
  expect(faults).toEqual([]);
  // Parsing every document can outlast Bun's default deadline on a loaded runner.
}, 60_000);

test("every document the repository cites by an index anchor keeps that anchor", () => {
  // A citation elsewhere in the tree names an entry of the index by its anchor; the entry stays
  // where that citation lands.
  const cited = [
    ...readFileSync(resolve(REPO_ROOT, `${E2E_DOCS}/overview.md`), "utf8").matchAll(
      /README\.md#([\p{L}\p{N}_-]+)/gu
    ),
  ].map(([, anchor]) => anchor);
  expect(cited).not.toEqual([]);
  const anchors = anchorsIn(INDEX);
  expect(cited.filter((anchor) => !anchors.has(anchor))).toEqual([]);
});
