// Checks the guides through Bazel or locally: bun test --timeout=60000 scripts/semantic-line-breaks.guides.test.ts
import { expect, test } from "bun:test";
import { copyFileSync, existsSync, mkdtempSync, readdirSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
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
  "docs/kubernetes.md",
  "docs/testing.md",
];
const TESTING = "docs/testing";
const KUBERNETES = "docs/kubernetes";
const DISPATCH_GUIDES = "docs/site/src/content/docs/dispatch/server";
/** The directory of the E2E documents, one per script, with the helper documents nested under lib/. */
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

/** Every Dispatch server page is checked, including pages added after this test was written. */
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

/** The rollback directory holds supplemental instructions and section-only procedure pages. */
const ROLLBACKS = "docs/rollbacks";

/**
 * The root ARCHITECTURE.md and each package's, read from the tree as it stands, so a package that
 * gains one is checked with no edit here.
 */
function architectureFiles() {
  const packages = readdirSync(resolve(REPO_ROOT, "packages"), { withFileTypes: true })
    .filter((entry) => entry.isDirectory())
    .map((entry) => `packages/${entry.name}/ARCHITECTURE.md`)
    .filter((file) => existsSync(resolve(REPO_ROOT, file)))
    .sort();
  return ["ARCHITECTURE.md", ...packages];
}

/** Runs the script as a contributor does: `bun scripts/semantic-line-breaks.ts [--write] <files>`. */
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
  // One run of the checker over every guide can outlast Bun's 5 s default on a loaded runner, and
  // Bun then kills the child, whose exitCode reads null.
}, 60_000);

test("the rollback files keep the layout", () => {
  // The files are read from the directory, so a new one is checked with no edit here; a directory
  // with no Markdown file, which would check nothing, fails rather than passing empty.
  const files = markdownFiles(REPO_ROOT, ROLLBACKS);
  expect(files).not.toEqual([]);
  const { exitCode, stdout, stderr } = run(files);
  expect(stdout).toBe("");
  expect(stderr).toBe("");
  expect(exitCode).toBe(0);
});

test("the architecture files keep the layout", () => {
  // The root file and at least one package's: a tree with no package file would check only the root.
  const files = architectureFiles();
  expect(files.length).toBeGreaterThan(1);
  const { exitCode, stdout, stderr } = run(files);
  expect(stdout).toBe("");
  expect(stderr).toBe("");
  expect(exitCode).toBe(0);
});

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

test("the repository guides hold no raw HTML block, which the checker skips", () => {
  // A line that starts with a block-level tag such as `<dir>` or `<p>` opens an HTML block even in
  // the middle of a paragraph, as GitHub reads it: every line up to the next blank line is then raw
  // HTML, which R1 never reads and GitHub does not render as the paragraph's text.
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
  // Parsing the guides can outlast Bun's default deadline, which is for a parse that hangs, not a measure of its speed.
}, 60_000);

test("--write changes none of the repository guides, which the checker accepts", () => {
  // A guide the checker accepts is one `--write` leaves as it is. Each runs on a copy, so a failure
  // leaves the repository as it was.
  const files = [
    "packages/envoy/AGENTS.md",
    "packages/envoy/cmd/dispatch/README.md",
    ...guideFiles(),
  ];
  const directory = mkdtempSync(join(tmpdir(), "semantic-line-breaks-guides-"));
  try {
    const copies = files.map((file, n) => {
      const copy = join(directory, `${n}.md`);
      copyFileSync(resolve(REPO_ROOT, file), copy);
      return { file, copy };
    });
    const { exitCode, stdout, stderr } = run(["--write", ...copies.map(({ copy }) => copy)]);
    expect(stdout).toBe("");
    expect(stderr).toBe("");
    expect(exitCode).toBe(0);
    const changed = copies.filter(
      ({ file, copy }) =>
        readFileSync(copy, "utf8") !== readFileSync(resolve(REPO_ROOT, file), "utf8")
    );
    expect(changed.map(({ file }) => file)).toEqual([]);
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
}, 60_000);
