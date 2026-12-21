// Checks the destinations of the live proofs' links.
import { expect, test } from "bun:test";
import { readFileSync, statSync } from "node:fs";
import { dirname, relative, resolve } from "node:path";
import {
  anchorOf,
  type MarkdownNode,
  markdownFiles,
  markdownTree,
  nodesOf,
} from "./markdown-tree.ts";

const REPO_ROOT = resolve(import.meta.dir, "..");
/** The index of the live proofs, whose entries keep the anchors that links and citations land on. */
const E2E_INDEX = "scripts/e2e/README.md";
/** The documents of the live proofs, one per script and helper, which the index entries name. */
const E2E_DOCS = "scripts/e2e/docs";

/** The text GitHub reads a heading as: its words and code spans, its link markup dropped. */
function textOf(node: MarkdownNode): string {
  if (node.type === "text" || node.type === "inlineCode") return node.value ?? "";
  return (node.children ?? []).map(textOf).join("");
}

const anchorCache = new Map<string, Set<string>>();

/** The anchors a Markdown file serves: one per heading, as GitHub names them. */
function anchorsIn(file: string): Set<string> {
  const held = anchorCache.get(file);
  if (held !== undefined) return held;
  // GitHub gives the second heading of one text a `-1`, the third a `-2`, and so on.
  const seen = new Map<string, number>();
  const anchors = new Set(
    nodesOf(markdownTree(readFileSync(resolve(REPO_ROOT, file), "utf8")))
      .filter(({ type }) => type === "heading")
      .map((heading) => {
        const base = anchorOf(textOf(heading));
        const n = seen.get(base) ?? 0;
        seen.set(base, n + 1);
        return n === 0 ? base : `${base}-${n}`;
      })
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

/** The file a link of `file` names, as a path from the repository root, or nothing for a URL. */
function targetOf(file: string, url: string): { target: string; anchor: string } | undefined {
  if (url === "" || /^[a-z][a-z0-9+.-]*:/i.test(url) || url.startsWith("//")) return undefined;
  const hash = url.includes("#") ? url.indexOf("#") : url.length;
  const path = decodeURIComponent(url.slice(0, hash));
  const target = path === "" ? file : relative(REPO_ROOT, resolve(REPO_ROOT, dirname(file), path));
  return { target, anchor: url.slice(hash + 1) };
}

/** What stops a link of `file` from landing on `target`, or nothing when it lands. */
function fault(target: string, anchor: string): string | undefined {
  const kind = kindOf(target);
  if (kind === "absent") return `names ${target}, which no file or directory holds`;
  if (anchor === "") return undefined;
  if (kind === "directory") return `names the directory ${target} with the anchor #${anchor}`;
  if (!target.endsWith(".md")) {
    return `names the anchor #${anchor} in ${target}, which is no document`;
  }
  if (!anchorsIn(target).has(anchor)) {
    return `names #${anchor}, which ${target} holds no heading for`;
  }
  return undefined;
}

test("every link of the live proofs' index lands", () => {
  const faults = linksOf(E2E_INDEX).flatMap(({ url, line }) => {
    const named = targetOf(E2E_INDEX, url);
    if (named === undefined) return [];
    const found = fault(named.target, named.anchor);
    return found === undefined ? [] : [`${E2E_INDEX}:${line} ${found}`];
  });
  expect(faults).toEqual([]);
});

test("every link of the live proofs' documents into scripts/e2e lands", () => {
  // Only the links that name a file under scripts/e2e/, which are the files this check reads:
  // under Bazel it runs on the declared data, where a document's link into another package has
  // no file to land on.
  const files = markdownFiles(REPO_ROOT, E2E_DOCS);
  expect(files.length).toBeGreaterThan(100);
  let read = 0;
  const faults = files.flatMap((file) =>
    linksOf(file).flatMap(({ url, line }) => {
      const named = targetOf(file, url);
      if (named === undefined || !named.target.startsWith("scripts/e2e/")) return [];
      read += 1;
      const found = fault(named.target, named.anchor);
      return found === undefined ? [] : [`${file}:${line} ${found}`];
    })
  );
  expect(read).toBeGreaterThan(100);
  expect(faults).toEqual([]);
});
