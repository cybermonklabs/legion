// Checks the guides' layout, on demand (bun test scripts/semantic-line-breaks.guides.test.ts) and in CI: ci.yaml's tooling-checks job runs it in the step "Check guide layout and rollback carry", behind the guide_layout filter, which names the guides below, every Markdown file of scripts/e2e/docs, docs/testing, docs/rollbacks and docs/rollbacks/sections and the checker it spawns.
import { expect, test } from "bun:test";
import { copyFileSync, mkdtempSync, readdirSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmFromMarkdown } from "mdast-util-gfm";
import { gfm } from "micromark-extension-gfm";
import { STUBBED, splitGuide } from "./kubernetes-rollback-layout.ts";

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
/** The directory of the E2E documents, one per script, with the helper documents nested under lib/. */
const E2E_DOCS = "scripts/e2e/docs";

/**
 * Every Markdown file of `directory`, read recursively from the directory as it stands, as a path
 * from the repository root, in sorted order.
 */
function markdownFiles(directory: string): string[] {
  return readdirSync(resolve(REPO_ROOT, directory), { withFileTypes: true })
    .flatMap((entry) => {
      const path = `${directory}/${entry.name}`;
      if (entry.isDirectory()) return markdownFiles(path);
      return entry.isFile() && entry.name.endsWith(".md") ? [path] : [];
    })
    .sort();
}

/** Every testing rule lives in its own Markdown file beside the testing index. */
function testingGuideFiles() {
  const files = markdownFiles(TESTING);
  if (files.length === 0) throw new Error(`${TESTING} has no Markdown rules`);
  return files;
}

/** Every script and helper document lives in its own Markdown file under the E2E index. */
function e2eDocFiles() {
  const files = markdownFiles(E2E_DOCS);
  if (files.length === 0) throw new Error(`${E2E_DOCS} has no Markdown documents`);
  return files;
}

function guideFiles() {
  return [...GUIDES, ...testingGuideFiles(), ...e2eDocFiles()];
}

/** The rollback directory holds migration entries and a directory for section-only pages. */
const ROLLBACKS = "docs/rollbacks";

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
  const files = markdownFiles(ROLLBACKS);
  expect(files).not.toEqual([]);
  const { exitCode, stdout, stderr } = run(files);
  expect(stdout).toBe("");
  expect(stderr).toBe("");
  expect(exitCode).toBe(0);
});

test("the Kubernetes doc holds no rollback section's text: the split moves nothing", () => {
  const guide = readFileSync(resolve(REPO_ROOT, "docs/kubernetes.md"), "utf8");
  const layout = splitGuide(guide);
  expect(
    [...layout.files.keys()],
    "run `bun scripts/kubernetes-guide-entries.ts` to move an inline section"
  ).toEqual([]);
  expect(layout.guide).toBe(guide);
});

test("the Kubernetes doc refuses migration entries outside the rollback files", () => {
  const guide = readFileSync(resolve(REPO_ROOT, "docs/kubernetes.md"), "utf8");
  const waysBack = "A rollback of a store that #9999's release migrated runs its way back first.";
  const entry = "20990101000009_ninth is named here in passing.";
  const planted = guide
    .replace(/^A later release whose rollback runs a way back .*$/m, `$&\n\n${waysBack}`)
    .replace(/^The `20261111225552` is the identifier of .*$/m, `$&\n${entry}`);
  expect(planted).not.toBe(guide);
  expect(() => splitGuide(planted)).toThrow(waysBack);
  expect(() => splitGuide(planted)).toThrow(entry);
});

test("historical guide anchors retain their checked-in procedure destinations", () => {
  const guide = readFileSync(resolve(REPO_ROOT, "docs/kubernetes.md"), "utf8");
  const pointers = Array.from(
    guide.matchAll(
      /^#### (.+)\n\nThis section is a file of its own: \[`[^`]+`\]\((rollbacks\/[^#]+)#([^)]+)\)\.$/gm
    )
  );
  expect(pointers).toHaveLength(STUBBED.size);
  const links = new Map<string, { file: string; fragment: string }>();
  for (const pointer of pointers) {
    const heading = pointer[1];
    const file = pointer[2];
    const fragment = pointer[3];
    if (heading === undefined || file === undefined || fragment === undefined) {
      throw new Error("A historical guide anchor must include a heading, file, and fragment");
    }
    links.set(heading, { file, fragment });
  }
  for (const heading of STUBBED) {
    const link = links.get(heading);
    if (link === undefined) throw new Error(`The guide no longer links to ${heading}`);
    expect(readFileSync(resolve(REPO_ROOT, "docs", link.file), "utf8").split("\n")).toContain(
      `# ${heading}`
    );
    expect(link.fragment).toBe(
      heading
        .toLowerCase()
        .replaceAll(" ", "-")
        .replaceAll(/[^\p{L}\p{N}_-]/gu, "")
    );
  }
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
