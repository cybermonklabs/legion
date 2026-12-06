// Checks the guides' layout, on demand (bun test scripts/semantic-line-breaks.guides.test.ts) and in CI: ci.yaml's tooling-checks job runs it in the step "Check the guides' semantic line breaks", behind the guide_layout filter, which names the guides below, every ARCHITECTURE.md, every Markdown file of docs/testing and docs/rollbacks and the checker it spawns.
import { expect, test } from "bun:test";
import { copyFileSync, existsSync, mkdtempSync, readdirSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmFromMarkdown } from "mdast-util-gfm";
import { gfm } from "micromark-extension-gfm";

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

/** Every Markdown file of `directory`, as a path from the repository root, in sorted order. */
function markdownFiles(directory: string) {
  return readdirSync(resolve(REPO_ROOT, directory), { withFileTypes: true })
    .filter((entry) => entry.isFile() && entry.name.endsWith(".md"))
    .map((entry) => `${directory}/${entry.name}`)
    .sort();
}

/** Every testing rule lives in its own Markdown file beside the testing index. */
function testingGuideFiles() {
  const files = markdownFiles(TESTING);
  if (files.length === 0) throw new Error(`${TESTING} has no Markdown rules`);
  return files;
}

function guideFiles() {
  return [...GUIDES, ...testingGuideFiles()];
}

/**
 * The directory of the rollback files, which carry on the Kubernetes doc's list of migrations, each
 * with its release's rollback section, beside their README.
 */
const ROLLBACKS = "docs/rollbacks";

/** Every Markdown file of ROLLBACKS, the README among them, read from the directory as it stands. */
function rollbackFiles() {
  return markdownFiles(ROLLBACKS);
}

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
});

test("the rollback files keep the layout", () => {
  // The files are read from the directory, so a new one is checked with no edit here; a directory
  // with no Markdown file, which would check nothing, fails rather than passing empty.
  const files = rollbackFiles();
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

interface MarkdownNode {
  type: string;
  children?: MarkdownNode[];
  position?: { start: { line: number } };
}

test("the repository guides hold no raw HTML block, which the checker skips", () => {
  // A line that starts with a block-level tag such as `<dir>` or `<p>` opens an HTML block even in
  // the middle of a paragraph, as GitHub reads it: every line up to the next blank line is then raw
  // HTML, which R1 never reads and GitHub does not render as the paragraph's text.
  const found: string[] = [];
  for (const file of guideFiles()) {
    const tree = fromMarkdown(readFileSync(resolve(REPO_ROOT, file), "utf8"), {
      extensions: [gfm()],
      mdastExtensions: [gfmFromMarkdown()],
    }) as MarkdownNode;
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
  // Parsing the three guides took 5.6 s on an issue pod on 2026-11-16, past bun's default 5 s,
  // and grows with them; the deadline is for a parse that hangs, not a measure of its speed.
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
