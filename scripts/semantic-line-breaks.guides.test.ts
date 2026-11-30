// Checks the guides' layout, on demand (bun test scripts/semantic-line-breaks.guides.test.ts) and in CI: ci.yaml's tooling-checks job runs it in the step "Check the guides' semantic line breaks", behind the guide_layout filter, which names the guides below and the checker it spawns.
import { expect, test } from "bun:test";
import { copyFileSync, existsSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmFromMarkdown } from "mdast-util-gfm";
import { gfm } from "micromark-extension-gfm";
import { STUBBED, splitGuide } from "./kubernetes-guide-entries.ts";

const SCRIPT = resolve(import.meta.dir, "semantic-line-breaks.ts");
const REPO_ROOT = resolve(import.meta.dir, "..");
/** The root guide, the contributing guide, the e2e README, and the Kubernetes doc with each of its
 * pages, the files of docs/kubernetes/ (scripts/kubernetes-guide-entries.ts). */
const GUIDES = [
  "AGENTS.md",
  "CONTRIBUTING.md",
  "scripts/e2e/README.md",
  "docs/kubernetes.md",
  ...[...new Bun.Glob("docs/kubernetes/*/*.md").scanSync({ cwd: REPO_ROOT })].sort(),
];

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

test("the root guide, the contributing guide, the e2e README and the Kubernetes doc keep the layout", () => {
  const { exitCode, stdout, stderr } = run(GUIDES);
  expect(stdout).toBe("");
  expect(stderr).toBe("");
  expect(exitCode).toBe(0);
});

// What each release adds for a rollback is a file of its own (scripts/kubernetes-guide-entries.ts),
// so a rollback section written into the Kubernetes doc, which two pull requests would add at the
// same place, fails here, naming the command that moves it, and the mode that carries a merge of
// main that kept the doc's old sections.
test("the Kubernetes doc holds no rollback section's text: the split moves nothing", () => {
  const guide = readFileSync(resolve(REPO_ROOT, "docs/kubernetes.md"), "utf8");
  const layout = splitGuide(guide, STUBBED);
  expect(
    [...layout.files.keys()],
    "run `bun scripts/kubernetes-guide-entries.ts`, which moves each; where a merge of main left the " +
      "doc's old sections in it, as a merge that did not stop can, and the command refuses a file it " +
      "would write over, run `bun scripts/kubernetes-guide-entries.ts --carry` at the merge commit, or " +
      "while the merge is open"
  ).toEqual([]);
  expect(layout.guide).toBe(guide);
});

// The check above splits the doc as the command does, refusing a line of a ways-back line's or a
// list entry's form outside the ledger and the list, so main can hold none: the carry takes such a
// line where it stands on the merge base, which no author can edit, and a guide that held one again
// would stand there for every branch after it. Here two are planted in the shipped doc, and the one
// refusal names both and the ways out.
test("the Kubernetes doc's check refuses each line of the ledger's or the list's form outside them", () => {
  const guide = readFileSync(resolve(REPO_ROOT, "docs/kubernetes.md"), "utf8");
  const waysBack =
    "A rollback of a store that #9999's release migrated runs the way back in the header of `20990101000009_ninth.up.sql` first.";
  const entry = "20990101000009_ninth is named here in passing.";
  const pointer =
    "A later release whose rollback runs a way back before the two blocks says so in its migration's file in [`docs/kubernetes/migrations/`](kubernetes/migrations/).";
  const planted = guide
    .replace(pointer, `${pointer}\n\n${waysBack}`)
    .replace(/^The `20261111225552` is the identifier of .*$/m, `$&\n${entry}`);
  expect(planted.length).toBe(guide.length + waysBack.length + entry.length + 3);
  let message = "";
  try {
    splitGuide(planted, STUBBED);
  } catch (error) {
    message = error instanceof Error ? error.message : String(error);
  }
  expect(message).toContain(waysBack);
  expect(message).toContain(entry);
  expect(message).toContain("or, if it is not a ways-back line, reword its opening");
});

// Each section the split moved keeps its heading in the Kubernetes doc over the one line that names
// its file, so every link to the doc's anchor and every citation of the doc and the section still
// reaches it, and that file is there.
test("every heading the split keeps stands in the Kubernetes doc over the file it names", () => {
  const guide = readFileSync(resolve(REPO_ROOT, "docs/kubernetes.md"), "utf8");
  for (const heading of STUBBED) {
    const layout = splitGuide(`#### ${heading}\n\nBody.\n`, STUBBED);
    const [file] = layout.files.keys();
    expect(guide).toContain(layout.guide);
    expect(existsSync(resolve(REPO_ROOT, file)), file).toBe(true);
  }
});

interface MarkdownNode {
  type: string;
  children?: MarkdownNode[];
  position?: { start: { line: number } };
}

test("the root guide, the contributing guide, the e2e README and the Kubernetes doc hold no raw HTML block, which the checker skips", () => {
  // A line that starts with a block-level tag such as `<dir>` or `<p>` opens an HTML block even in
  // the middle of a paragraph, as GitHub reads it: every line up to the next blank line is then raw
  // HTML, which R1 never reads and GitHub does not render as the paragraph's text.
  const found: string[] = [];
  for (const file of GUIDES) {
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

test("--write changes none of the guides, the Kubernetes doc's files among them, which the checker accepts", () => {
  // A guide the checker accepts is one `--write` leaves as it is. Each runs on a copy, so a failure
  // leaves the repository as it was.
  const files = ["packages/envoy/AGENTS.md", "packages/envoy/cmd/dispatch/README.md", ...GUIDES];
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
