// Checks that each link of the Kubernetes guides and the rollback pages to one of those pages lands
// on a file and a heading that exist.
// To run it by hand: bun test --timeout=60000 scripts/semantic-line-breaks.guides.test.ts
import { expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import {
  anchorOf,
  type MarkdownNode,
  markdownFiles,
  markdownTree,
  nodesOf,
} from "./markdown-tree.ts";

const REPO_ROOT = resolve(import.meta.dir, "..");
const KUBERNETES = "docs/kubernetes";

function kubernetesGuideFiles() {
  const files = markdownFiles(REPO_ROOT, KUBERNETES);
  if (files.length === 0) throw new Error(`${KUBERNETES} has no Markdown guides`);
  return files;
}

/** The rollback directory holds supplemental instructions and section-only procedure pages. */
const ROLLBACKS = "docs/rollbacks";

test("runbook links to Kubernetes and rollback procedures resolve", () => {
  const sources = [
    "docs/kubernetes.md",
    ...kubernetesGuideFiles(),
    ...markdownFiles(REPO_ROOT, ROLLBACKS),
  ];
  const cache = new Map<string, MarkdownNode[]>();
  function read(file: string): MarkdownNode[] {
    const cached = cache.get(file);
    if (cached) return cached;
    const nodes = nodesOf(markdownTree(readFileSync(resolve(REPO_ROOT, file), "utf8")));
    cache.set(file, nodes);
    return nodes;
  }
  const broken: string[] = [];
  let checked = 0;
  for (const source of sources) {
    for (const { type, url, position } of read(source)) {
      if (type !== "link" || !url || /^(?:[a-z][a-z0-9+.-]*:|\/)/i.test(url)) continue;
      const [path, anchor] = url.split("#", 2);
      if (!path?.endsWith(".md")) continue;
      const file = join(dirname(source), path);
      if (
        file !== `${KUBERNETES}.md` &&
        !file.startsWith(`${KUBERNETES}/`) &&
        !file.startsWith(`${ROLLBACKS}/`)
      ) {
        continue;
      }
      checked++;
      const location = `${source}:${position?.start.line} → ${url}`;
      if (!existsSync(resolve(REPO_ROOT, file))) {
        broken.push(location);
        continue;
      }
      if (!anchor) continue;
      const counts = new Map<string, number>();
      const found = read(file).some((node) => {
        if (node.type === "html") return node.value?.includes(`id="${anchor}"`);
        if (node.type !== "heading") return false;
        const slug = anchorOf(
          nodesOf(node)
            .map(({ value }) => value ?? "")
            .join("")
        );
        const index = counts.get(slug) ?? 0;
        counts.set(slug, index + 1);
        return anchor === (index === 0 ? slug : `${slug}-${index}`);
      });
      if (!found) broken.push(location);
    }
  }
  expect(checked).toBeGreaterThan(0);
  expect(broken).toEqual([]);
}, 60_000);
