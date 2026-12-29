import { expect, test } from "bun:test";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import {
  anchorOf,
  type MarkdownNode,
  markdownFiles,
  markdownTree,
  nodesOf,
} from "./markdown-tree.ts";

const SCRIPT = resolve(import.meta.dir, "semantic-line-breaks.ts");
const REPO_ROOT = resolve(import.meta.dir, "..");
const GUIDES = [
  "AGENTS.md",
  "CONTRIBUTING.md",
  "scripts/e2e/README.md",
  "docs/testing.md",
];
const TESTING = "docs/testing";
const KUBERNETES = "docs/kubernetes";
const DISPATCH_GUIDES = "docs/site/src/content/docs/dispatch/server";
const E2E_DOCS = "scripts/e2e/docs";

function testingGuideFiles() {
  const files = markdownFiles(REPO_ROOT, TESTING);
  if (files.length === 0) throw new Error(`${TESTING} has no Markdown rules`);
  return files;
}

function kubernetesGuideFiles() {
  const files = markdownFiles(REPO_ROOT, KUBERNETES);
  if (files.length === 0) throw new Error(`${KUBERNETES} has no Markdown guides`);
  return files;
}

function e2eDocFiles() {
  const files = markdownFiles(REPO_ROOT, E2E_DOCS);
  if (files.length === 0) throw new Error(`${E2E_DOCS} has no Markdown documents`);
  return files;
}

function dispatchGuideFiles() {
  const files = markdownFiles(REPO_ROOT, DISPATCH_GUIDES);
  if (files.length === 0) throw new Error(`${DISPATCH_GUIDES} has no Markdown guides`);
  return files;
}

function guideFiles() {
  return [
    ...GUIDES,
    ...testingGuideFiles(),
    ...kubernetesGuideFiles(),
    ...e2eDocFiles(),
    ...dispatchGuideFiles(),
  ];
}

const ROLLBACKS = "docs/rollbacks";
const ROLLBACKS_KEPT = new Set([
  `${ROLLBACKS}/20261228153500_task_retros.md`,
  `${ROLLBACKS}/20261228153520_round_and_close_read_nothing.md`,
  `${ROLLBACKS}/20261228153528_close_request_status_rows.md`,
  `${ROLLBACKS}/README.md`,
]);

const UNWALKED = new Set([".git", ".jj", ".lake", ".worktrees", "node_modules"]);

function walkArchitectureFiles(directory = "."): string[] {
  return readdirSync(resolve(REPO_ROOT, directory), { withFileTypes: true })
    .flatMap((entry) => {
      const path = directory === "." ? entry.name : `${directory}/${entry.name}`;
      if (entry.isDirectory()) return UNWALKED.has(entry.name) ? [] : walkArchitectureFiles(path);
      return entry.name === "ARCHITECTURE.md" ? [path] : [];
    })
    .sort();
}

function architectureFiles() {
  const manifest = resolve(import.meta.dir, "architecture-guides.json");
  if (existsSync(manifest)) return JSON.parse(readFileSync(manifest, "utf8")) as string[];
  if (!existsSync(resolve(REPO_ROOT, ".git"))) return walkArchitectureFiles();

  const result = Bun.spawnSync(["git", "ls-files", "-z", "--", ":(glob)**/ARCHITECTURE.md"], {
    cwd: REPO_ROOT,
  });
  if (result.exitCode !== 0) {
    throw new Error(`Cannot list tracked architecture files: ${result.stderr.toString()}`);
  }
  return result.stdout.toString().split("\0").filter(Boolean);
}

function run(args: string[]) {
  const result = Bun.spawnSync(["bun", SCRIPT, ...args], { cwd: REPO_ROOT });
  return {
    exitCode: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
  };
}

test("the Envoy guide and the Dispatch server README keep the layout", () => {
  const { exitCode, stdout, stderr } = run([
    "packages/envoy/AGENTS.md",
    "packages/envoy/cmd/dispatch/README.md",
  ]);
  expect(stdout).toBe("");
  expect(stderr).toBe("");
  expect(exitCode).toBe(0);
});

test("the repository guides keep the layout", () => {
  const { exitCode, stdout, stderr } = run(guideFiles());
  expect(stdout).toBe("");
  expect(stderr).toBe("");
  expect(exitCode).toBe(0);
}, 60_000);

test("the rollback files keep the layout", () => {
  const files = markdownFiles(REPO_ROOT, ROLLBACKS);
  expect(files).not.toEqual([]);
  const { exitCode, stdout, stderr } = run(files);
  expect(stdout).toBe("");
  expect(stderr).toBe("");
  expect(exitCode).toBe(0);
});

test("the architecture files keep the layout", () => {
  const files = architectureFiles();
  expect(files.length).toBeGreaterThan(1);
  expect(files).toContain("ARCHITECTURE.md");
  const { exitCode, stdout, stderr } = run(files);
  expect(stdout).toBe("");
  expect(stderr).toBe("");
  expect(exitCode).toBe(0);
});

test("runbook links to Kubernetes and rollback procedures resolve", () => {
  const sources = [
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
      if (
        source.startsWith(`${ROLLBACKS}/`) &&
        !ROLLBACKS_KEPT.has(source) &&
        file.startsWith(`${KUBERNETES}/`) &&
        !existsSync(resolve(REPO_ROOT, file))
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

test("the repository guides hold no raw HTML block, which the checker skips", () => {
  const found: string[] = [];
  for (const file of guideFiles()) {
    const tree = markdownTree(readFileSync(resolve(REPO_ROOT, file), "utf8"));
    const visit = (node: MarkdownNode, containsBlocks: boolean) => {
      if (node.type === "html" && containsBlocks) {
        found.push(`${file}:${node.position?.start.line}`);
      }
      const blocks = ["root", "listItem", "blockquote", "footnoteDefinition"].includes(node.type);
      for (const child of node.children ?? []) visit(child, blocks);
    };
    visit(tree, false);
  }
  expect(found).toEqual([]);
}, 60_000);
