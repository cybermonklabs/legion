// Historical guide links still reach the checked-in procedure they name.
import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmFromMarkdown } from "mdast-util-gfm";
import { gfm } from "micromark-extension-gfm";

const REPO_ROOT = resolve(import.meta.dir, "..");

/** The guide whose rollback sections and migration entries are files of their own under docs/rollbacks. */
const KUBERNETES_DOC = "docs/kubernetes.md";

/** A node of the mdast tree fromMarkdown reads, by the fields the checks below read. */
interface MarkdownNode {
  type: string;
  children?: MarkdownNode[];
  depth?: number;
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

interface MarkdownDoc {
  text: string;
  lines: string[];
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
    kubernetesDoc = { text, lines: text.split("\n"), tree: markdownTree(text) };
  }
  return kubernetesDoc;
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

/**
 * The one line under the heading of a section that is a file of its own: its page, in
 * docs/rollbacks or in its sections directory, as the link's text and as the link, and the anchor
 * of the link.
 */
const SECTION_POINTER =
  /^This section is a file of its own: \[`docs\/(rollbacks\/(?:sections\/)?[^`/]+\.md)`\]\(\1#([^)]+)\)\.$/;

/** A heading of a guide, `line` its line from 1, and the pointer to its page under it, if any. */
interface GuideSection {
  heading: string;
  line: number;
  pointer?: { file: string; anchor: string; line: number };
}

/**
 * Each heading of depth 4 at the top level of `doc`, by its text as written, and its section: the
 * lines after it up to the next heading of depth 4 or less at that level. A section whose one line,
 * aside from its blank lines and the `<a id>` lines that end it, is a SECTION_POINTER has that
 * pointer.
 */
function sectionsOf({ text, lines, tree }: MarkdownDoc): GuideSection[] {
  const headings = (tree.children ?? []).filter(
    ({ type, depth = 0 }) => type === "heading" && depth <= 4
  );
  return headings.flatMap(({ depth, children = [], position }, i): GuideSection[] => {
    if (depth !== 4 || position === undefined) return [];
    const heading = text.slice(
      children[0]?.position?.start.offset ?? 0,
      children.at(-1)?.position?.end.offset ?? 0
    );
    // The tree counts lines from 1 and `lines` from 0, so lines[position.end.line] is the line
    // after the heading.
    let end = (headings[i + 1]?.position?.start.line ?? lines.length + 1) - 1;
    while (end > position.end.line && /^\s*$|^<a id="[^"]*"><\/a>$/.test(lines[end - 1] ?? "")) {
      end--;
    }
    const body = lines
      .slice(position.end.line, end)
      .map((line, n) => ({ line: position.end.line + 1 + n, text: line }))
      .filter(({ text }) => text.trim() !== "");
    const only = body.length === 1 ? body[0] : undefined;
    const [, file, anchor] = SECTION_POINTER.exec(only?.text ?? "") ?? [];
    const pointer =
      only === undefined || file === undefined || anchor === undefined
        ? undefined
        : { file, anchor, line: only.line };
    return [{ heading, line: position.start.line, pointer }];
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
  // Refused: a historical heading the guide lost, or one it gained, one whose pointer does not
  // stand after one blank line under it, and a pointer under one whose page holds no such heading
  // or whose anchor is not the heading's.
  const pointers = sectionsOf(readKubernetesDoc()).flatMap(({ heading, line, pointer }) =>
    pointer?.line === line + 2 ? [{ heading, ...pointer }] : []
  );
  expect(pointers.map(({ heading }) => heading).sort()).toEqual([...HISTORICAL_HEADINGS].sort());
  for (const { heading, file, anchor } of pointers) {
    expect(
      readFileSync(resolve(REPO_ROOT, "docs", file), "utf8").split("\n"),
      `docs/${file} holds the section the guide's "${heading}" points to`
    ).toContain(`# ${heading}`);
    expect(anchor).toBe(anchorOf(heading));
  }
  // The first case to read the Kubernetes doc parses it, which can outlast Bun's default deadline.
}, 60_000);
