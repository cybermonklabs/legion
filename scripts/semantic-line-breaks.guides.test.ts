// Checks the guides' layout, on demand (bun test scripts/semantic-line-breaks.guides.test.ts) and in CI through Bazel.
import { expect, test } from "bun:test";
import { copyFileSync, existsSync, mkdtempSync, readdirSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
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
const KUBERNETES = "docs/kubernetes";
const DISPATCH_GUIDES = "docs/site/src/content/docs/dispatch/server";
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

/** Every Kubernetes section lives in its own Markdown file beside the compatibility index. */
function kubernetesGuideFiles() {
  const files = markdownFiles(KUBERNETES);
  if (files.length === 0) throw new Error(`${KUBERNETES} has no Markdown guides`);
  return files;
}

/** Every script and helper document lives in its own Markdown file under the E2E index. */
function e2eDocFiles() {
  const files = markdownFiles(E2E_DOCS);
  if (files.length === 0) throw new Error(`${E2E_DOCS} has no Markdown documents`);
  return files;
}

/** Every Dispatch server page is checked, including pages added after this test was written. */
function dispatchGuideFiles() {
  const files = markdownFiles(DISPATCH_GUIDES);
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
  const files = markdownFiles(ROLLBACKS);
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

/** The guide that retains historical anchors linking to rollback procedures. */
const KUBERNETES_DOC = "docs/kubernetes.md";

/** A node of the mdast tree fromMarkdown reads, by the fields the checks below read. */
interface MarkdownNode {
  type: string;
  children?: MarkdownNode[];
  depth?: number;
  url?: string;
  position?: {
    start: { line: number; offset?: number };
    end: { line: number; offset?: number };
  };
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

interface MarkdownDoc {
  text: string;
  tree: MarkdownNode;
}

let kubernetesDoc: MarkdownDoc | undefined;

/**
 * The Kubernetes doc as it stands, read and parsed once for every case below that reads it, since
 * one parse of it takes seconds.
 */
function readKubernetesDoc(): MarkdownDoc {
  if (kubernetesDoc === undefined) {
    const text = readFileSync(resolve(REPO_ROOT, KUBERNETES_DOC), "utf8");
    kubernetesDoc = { text, tree: markdownTree(text) };
  }
  return kubernetesDoc;
}

/**
 * The file, from the repository root, and the anchor that `url`, a link of the Kubernetes guide,
 * names: its path read from the guide's directory, and the guide itself for an anchor alone.
 */
function linkTarget(url: string): { file: string; anchor: string } {
  const hash = url.includes("#") ? url.indexOf("#") : url.length;
  const path = url.slice(0, hash);
  return {
    file: path === "" ? KUBERNETES_DOC : join(dirname(KUBERNETES_DOC), path),
    anchor: url.slice(hash + 1),
  };
}

/**
 * The anchor GitHub gives a heading: lower case, each space a hyphen, and every character but a
 * letter, a digit, a hyphen and an underscore dropped.
 */
function anchorOf(heading: string): string {
  return heading
    .toLowerCase()
    .replaceAll(" ", "-")
    .replaceAll(/[^\p{L}\p{N}_-]/gu, "");
}

/** A guide heading and the rollback procedure links in its section. */
interface GuideSection {
  heading: string;
  links: { file: string; anchor: string }[];
}

/**
 * Read historical headings and rollback destinations from Markdown, independent of the link's
 * surrounding prose. Each section ends before the next heading of depth 4 or less, and each link
 * is read from the Kubernetes guide's directory.
 */
function sectionsOf({ text, tree }: MarkdownDoc): GuideSection[] {
  const children = tree.children ?? [];
  return children.flatMap((node, i): GuideSection[] => {
    if (node.type !== "heading" || node.depth !== 4) return [];
    const heading = text.slice(
      node.children?.[0]?.position?.start.offset ?? 0,
      node.children?.at(-1)?.position?.end.offset ?? 0
    );
    if (!HISTORICAL_HEADINGS.includes(heading)) return [];
    const next = children.findIndex(
      (other, n) => n > i && other.type === "heading" && (other.depth ?? 0) <= 4
    );
    const links = children
      .slice(i + 1, next < 0 ? undefined : next)
      .flatMap(nodesOf)
      .filter(({ type, url }) => type === "link" && url !== undefined)
      .map(({ url }) => linkTarget(url ?? ""))
      .filter(({ file }) => file.startsWith(`${ROLLBACKS}/`));
    return [{ heading, links }];
  });
}

/**
 * The sections that moved out of the guide and keep their heading in it, so a link to the heading's
 * anchor still lands there; under each, a pointer names the page that holds the section.
 */
const HISTORICAL_HEADINGS = [
  "Rolling back the upgrade",
  "Rolling back below the release that guards an issue pod's memory",
  "Rolling back below the release that guards the controller's pod's memory",
  "Rolling back below the release that adds the project release",
  "Rolling back below the release that ends an issue pod's grown agent",
  "Rolling back below the release that sets each session's GitHub REST budget",
  "Rolling back this release",
  "Rolling back the release whose check report names its check",
  "Rolling back the release whose look report gives its look id",
  "Rolling back the release whose cap counts issues",
  "Rolling back the release that keeps a slot to the merge",
  "Rolling back the release that keeps the commit a reviewer last read",
  "Rolling back the release that tells the merger of a merge-queue removal",
  "Rolling back the release that asks the merger to merge the base forward",
  "Rolling back the release that removes the project merge holds",
  "Rolling back the release whose controller acts on agents and whose daemon tells a held role of a merge hold",
  "Rolling back the release that reads a claim again after the store refuses its write",
  "Rolling back the release that merges a conflicting head forward in its phase",
  "Rolling back the release that gives up on intake messages",
  "Rolling back the release that tells the controller of a start that waits for its pod",
  "Rolling back the release that reads the slots",
  "Rolling back the release that continues the roles of a pod the cluster ended",
  "Rolling back the release that writes an acceptance before it records it",
  "Rolling back the release that publishes each issue's role sessions to Dispatch",
  "Rolling back the release that takes the role of a result from its session",
  "Rolling out and rolling back the release that publishes the daemon's state events",
  "Rolling back the release that releases a left session's claim",
  "Rolling back the broker release that holds a pod's grants to the daemon that enrolled it",
  "Rolling back the release that records each step",
  "Rolling back the release that rates each plan",
  "Rolling back the release that binds an admission slot to a review approval",
  "Rolling back the release that runs a task's steps in any order",
  "Rolling back the release that counts each step's models",
  "Rolling back the release that holds every worker while a merge forward is owed",
  "Rolling back the release that names the checks a merge forward waits on",
  "Rolling back the release whose owner's plan picks the steps",
  "Rolling back the release that gives each owner the deployment's plan guidance",
  "Rolling back the release that records each task's needs",
  "Rolling back the release whose experiment sets how each issue is done",
  "Rolling back the release that names the variant on each step record",
  "Rolling back the release that lets the owning architect's status stand",
  "Rolling back the release that tells a holder of an approved new version",
  "Rolling back the release whose update round ends at its bound",
  "Rolling back the release that names what nothing starts",
  "Rolling back the release that names undelivered hook prompts on the issue",
  "Rolling back the release that frees the slot past review",
  "Rolling back the release that fences each value of the copy of Dispatch's issues",
  "Rolling back the release that runs a closed issue's retro after its close",
  "Rolling back the release that holds a parent's start while a child of it is open",
  "Rolling back the release whose design gate follows Dispatch's approval verdict",
  "Rolling back below the release that trims an issue pod's volume",
  "Rolling back idle release",
  "Rolling back the release that keeps no saved workspace",
  "Rolling back the project pause",
  "Rolling back below the release whose owner does a step",
  "Rolling back the release that tells an architect its base merged",
  "Rolling back the release that wakes a role on a followed topic",
  "Rolling back the release that adds the request kind, the merge read kind and the never-merged column",
  "Rolling back the release that closes an issue when its checks pass",
  "Rolling back the release whose deployment defines roles",
  "Rolling out and rolling back the release whose status writes name their reading",
  "Rolling back the release that reads every head of a held pod",
];

test("historical guide anchors retain their checked-in procedure destinations", () => {
  const sections = sectionsOf(readKubernetesDoc());
  expect(sections.map(({ heading }) => heading).sort()).toEqual([...HISTORICAL_HEADINGS].sort());
  for (const heading of HISTORICAL_HEADINGS) {
    const section = sections.find((section) => section.heading === heading);
    expect(section, `the historical anchor for "${heading}" still exists`).toBeDefined();
    const anchor = anchorOf(heading);
    const destination = section?.links.find((link) => link.anchor === anchor);
    expect(
      destination,
      `the historical anchor for "${heading}" links to its procedure`
    ).toBeDefined();
    const text = readFileSync(resolve(REPO_ROOT, destination?.file ?? ""), "utf8");
    const anchors = nodesOf(markdownTree(text))
      .filter(({ type }) => type === "heading")
      .map(({ children }) =>
        anchorOf(
          text.slice(
            children?.[0]?.position?.start.offset ?? 0,
            children?.at(-1)?.position?.end.offset ?? 0
          )
        )
      );
    expect(anchors, `${destination?.file} holds the destination anchor`).toContain(anchor);
  }
  // The first case to read the Kubernetes doc parses it, which can outlast Bun's default deadline.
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
