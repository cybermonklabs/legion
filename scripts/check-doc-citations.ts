/**
 * bun scripts/check-doc-citations.ts
 *
 * Fails when a citation of a section of a governed document names a section that document does
 * not hold, so a change that renames or deletes a section repoints every citation of it.
 *
 * The governed documents are packages/dispatch/README.md and every README.md under
 * packages/envoy/. Their sections are each heading and each bold text that opens a paragraph or a
 * list item (`**Rotating the hold signing key.** ...`, `- **Request bodies.**`), read as GitHub
 * renders them and compared with backticks taken out, runs of white space made one space and a
 * last "." dropped. A heading's anchor is the one GitHub gives it, with its -1, -2 ... on a repeat.
 *
 * A citation is a path ending in README.md that names a governed document, followed by `#` and an
 * anchor, by quoted sections, or by both: backticks or quotes, or a possessive 's, an optional
 * ")", "," and "(", then a section in double quotes, and each further one after "," or "and", read
 * over the path's line and the next two with their comment marks and Go's `\"` escapes taken off,
 * as in `(cmd/dispatch/README.md, "Tests")`. A path starting ./ or ../ names a file from the citing
 * file's directory; any other names the file it names from the citing file's directory or else
 * from the nearest directory above that holds it. A link to this repository on GitHub at main
 * names its path from the root; one at another ref, or to another repository, cites nothing. A
 * path a quote ends is a string literal, not a citation. A governed document's own links and link
 * definitions to `#anchor` cite that document.
 *
 * It reads each file git tracks, but for the history paths, any .changes/ and CHANGELOG.md, the
 * migration files, whose checksums keep them from changing, and JSON files, which hold paths as
 * data. It also fails on a heading of packages/dispatch/README.md that names a section moved out
 * of it.
 *
 * Exit status: 0 when every citation names a section its document holds, 1 when one does not, 2
 * when git cannot list the files or no citation with a section was found: a check that read none
 * proves nothing.
 */

import { readFileSync, statSync } from "node:fs";
import { join, posix } from "node:path";
import { fromMarkdown } from "mdast-util-from-markdown";
import { frontmatterFromMarkdown } from "mdast-util-frontmatter";
import { gfmFromMarkdown } from "mdast-util-gfm";
import { frontmatter } from "micromark-extension-frontmatter";
import { gfm } from "micromark-extension-gfm";

const DISPATCH_WEB_README = "packages/dispatch/README.md";
const MOVED_SECTIONS: Readonly<Record<string, readonly string[]>> = {
  [DISPATCH_WEB_README]: [
    "End-to-end tests",
    "What a spec costs the browser lane",
    "Acceptance drivers",
    "The stubbed layer",
    "Projects",
  ],
};
const THIS_REPOSITORY: Readonly<Record<string, true>> = {
  "cybermonklabs/legion": true,
  "sjawhar/legion": true,
};
const UNREAD =
  /^(?:docs\/(?:plans|solutions|superpowers|research)\/|\.github\/ci-notes\/)|(?:^|\/)(?:\.changes\/|CHANGELOG\.md$)|\/migrations\/[^/]+\.sql$|\.json$/;

// A path ending in README.md that no path character comes before, or one after the base of a
// GitHub link (its repository and its ref).
const TOKEN =
  /(?:https?:\/\/github\.com\/([\w.-]+\/[\w.-]+)\/(?:blob|tree)\/([^/\s]+)\/|(?<![\w./:-]))((?:[\w.-]+\/)*README\.md)(?![\w-])/g;
// In prose, the fragment up to what ends a link or a code span, less a sentence's last mark; no
// anchor GitHub gives holds any of these characters. In a Markdown link's destination the whole
// fragment: up to white space or ")", or, in one written in "<" and ">", up to the ">".
const ANCHOR = /^#([^\s()[\]<>{}`"'|*,;\\$]+)/;
const DESTINATION_ANCHOR = /^#([^\s)]+)/;
const ANGLE_ANCHOR = /^#([^\s>]+)/;
// What comes before a path that is a Markdown link's destination: an inline link's "](", or a
// link reference definition's label, each perhaps with a space or an opening "<".
const INLINE_DESTINATION = /\]\([ \t]*<?$/;
const DEFINITION_DESTINATION = /^ {0,3}\[[^\]]+\]:[ \t]*<?$/;
// The rest of an inline link after its destination's fragment: the ">" of an angle destination,
// the title, then the ")".
const LINK_CLOSE = /^>?(?:[ \t]+(?:"[^"]*"|'[^']*'|\([^)]*\)))?[ \t]*\)/;
const POSSESSIVE = /^`?['’]s(?!\w)/;
const COMMENT_MARK = /^[ \t]*(?:\/\/|#|\/\*|\*)?/;
// Backticks and quotes (taken whole, never given back), an optional `)`, `,` and `(`, each perhaps
// after one space, and the section in straight or curly double quotes; then each further section
// after a "," or an "and".
const QUOTED_SECTION = /^(?=([`'"]*))\1 ?\)? ?,? ?\(? ?["“](?<section>[^"”]*)["”]/;
const FURTHER_SECTION = /^ ?(?:,|,? and|,? or) ?["“](?<section>[^"”]*)["”]/;

class Unreadable extends Error {}

/** A node of the tree fromMarkdown reads, by the fields this check reads. */
interface MarkdownNode {
  readonly type: string;
  readonly value?: string;
  readonly url?: string;
  readonly children?: readonly MarkdownNode[];
  readonly position?: { readonly start: { readonly line: number } };
}

interface Sections {
  readonly names: ReadonlySet<string>;
  readonly anchors: ReadonlySet<string>;
  readonly headings: readonly { readonly line: number; readonly text: string }[];
  readonly links: readonly { readonly line: number; readonly fragment: string }[];
}

interface Citation {
  readonly file: string;
  readonly line: number;
  readonly doc: string;
  readonly sections: Sections;
  readonly cited: string;
  readonly anchor: boolean;
}

interface Finding {
  readonly path: string;
  readonly line: number;
  readonly text: string;
}

function git(root: string, args: readonly string[], allowed: readonly number[] = [0]): string {
  const result = Bun.spawnSync(["git", ...args], { cwd: root, stdout: "pipe", stderr: "pipe" });
  if (!allowed.includes(result.exitCode ?? -1)) {
    throw new Unreadable(
      `git ${args.join(" ")} exited ${result.exitCode}: ${result.stderr.toString().trim()}`
    );
  }
  return result.stdout.toString();
}

function normalized(section: string): string {
  return section.replaceAll("`", "").replace(/\s+/g, " ").trim().replace(/\.$/, "");
}

/** The text GitHub renders for a node: inline code's and plain text's, never an HTML tag's. */
function textOf(node: MarkdownNode): string {
  if (node.type === "html") return "";
  return node.value ?? (node.children ?? []).map(textOf).join("");
}

/** The anchor a link's fragment names: a link percent-encodes an anchor's non-ASCII letters. */
function decoded(fragment: string): string {
  try {
    return decodeURIComponent(fragment);
  } catch {
    return fragment;
  }
}

/** GitHub's anchor of a heading, given the anchors of the headings above it, which it records. */
function anchorOf(heading: string, occurrences: Map<string, number>): string {
  const base = heading
    .toLowerCase()
    .replace(/[^\p{L}\p{M}\p{N}_ -]/gu, "")
    .replaceAll(" ", "-");
  let anchor = base;
  while (occurrences.has(anchor)) {
    const count = (occurrences.get(base) ?? 0) + 1;
    occurrences.set(base, count);
    anchor = `${base}-${count}`;
  }
  occurrences.set(anchor, 0);
  return anchor;
}

function sectionsOf(markdown: string): Sections {
  const names = new Set<string>();
  const anchors = new Set<string>();
  const headings: { line: number; text: string }[] = [];
  const links: { line: number; fragment: string }[] = [];
  const occurrences = new Map<string, number>();
  const visit = (node: MarkdownNode): void => {
    const line = node.position?.start.line ?? 0;
    const first = node.children?.[0];
    if (node.type === "heading") {
      const text = textOf(node);
      headings.push({ line, text });
      names.add(normalized(text));
      anchors.add(anchorOf(text, occurrences));
    } else if (node.type === "paragraph" && first?.type === "strong") {
      names.add(normalized(textOf(first)));
    } else if ((node.type === "link" || node.type === "definition") && node.url?.startsWith("#")) {
      links.push({ line, fragment: decoded(node.url.slice(1)) });
    }
    for (const child of node.children ?? []) visit(child);
  };
  visit(
    fromMarkdown(markdown, {
      extensions: [gfm(), frontmatter(["yaml"])],
      mdastExtensions: [gfmFromMarkdown(), frontmatterFromMarkdown(["yaml"])],
    }) as MarkdownNode
  );
  return { names, anchors, headings, links };
}

function resolveCited(token: string, citingFile: string, files: ReadonlySet<string>) {
  if (token.startsWith("./") || token.startsWith("../")) {
    const path = posix.normalize(posix.join(posix.dirname(citingFile), token));
    return files.has(path) ? path : null;
  }
  for (let dir = posix.dirname(citingFile); ; dir = posix.dirname(dir)) {
    const path = posix.normalize(posix.join(dir, token));
    if (files.has(path)) return path;
    if (dir === ".") return null;
  }
}

function citationsIn(
  file: string,
  text: string,
  files: ReadonlySet<string>,
  docs: ReadonlyMap<string, Sections>
): Citation[] {
  const citations: Citation[] = [];
  const own = docs.get(file);
  if (own !== undefined) {
    for (const { line, fragment } of own.links) {
      citations.push({ file, line, doc: file, sections: own, cited: fragment, anchor: true });
    }
  }
  const lines = text.split(/\r?\n/);
  for (const [index, line] of lines.entries()) {
    if (!line.includes("README.md")) continue;
    for (const token of line.matchAll(TOKEN)) {
      const [whole, repository, ref, path] = token;
      let after = line.slice(token.index + whole.length);
      const possessive = POSSESSIVE.exec(after);
      if (possessive !== null) after = after.slice(possessive[0].length);
      else if (after.startsWith('"') || after.startsWith("'")) continue;
      const doc =
        repository === undefined
          ? resolveCited(path, file, files)
          : THIS_REPOSITORY[repository.toLowerCase()] && ref === "main"
            ? path
            : null;
      const sections = doc === null ? undefined : docs.get(doc);
      if (doc === null || sections === undefined) continue;
      const at = { file, line: index + 1, doc, sections };
      const before = line.slice(0, token.index);
      const inline = INLINE_DESTINATION.test(before);
      const destination = inline || DEFINITION_DESTINATION.test(before);
      let form = ANCHOR;
      if (destination) form = before.endsWith("<") ? ANGLE_ANCHOR : DESTINATION_ANCHOR;
      const fragment = form.exec(after);
      if (fragment !== null) {
        const anchor = destination ? fragment[1] : fragment[1].replace(/[.:!?]+$/, "");
        if (anchor !== "") citations.push({ ...at, cited: decoded(anchor), anchor: true });
        after = after.slice(fragment[0].length);
      }
      if (destination) {
        // A quote before the link closes is its title, not a section; a definition has no close.
        const close = inline ? LINK_CLOSE.exec(after) : null;
        if (close === null) continue;
        after = after.slice(close[0].length);
      }
      const next = lines
        .slice(index + 1, index + 3)
        .map((later) => later.replace(COMMENT_MARK, ""));
      let rest = [after, ...next].join(" ").replaceAll('\\"', '"').replace(/\s+/g, " ");
      let quoted = QUOTED_SECTION.exec(rest);
      while (quoted !== null) {
        citations.push({ ...at, cited: (quoted.groups?.section ?? "").trim(), anchor: false });
        rest = rest.slice(quoted[0].length);
        quoted = FURTHER_SECTION.exec(rest);
      }
    }
  }
  return citations;
}

function isFile(path: string): boolean {
  try {
    return statSync(path).isFile();
  } catch {
    return false;
  }
}

function main(): number {
  const root = git(process.cwd(), ["rev-parse", "--show-toplevel"]).trim();
  const listed = git(root, ["ls-files", "-z"])
    .split("\0")
    .filter((path) => path !== "" && isFile(join(root, path)));
  const files = new Set(listed);
  const docs = new Map(
    listed
      .filter(
        (path) =>
          path === DISPATCH_WEB_README ||
          (path.startsWith("packages/envoy/") && posix.basename(path) === "README.md")
      )
      .map((doc) => [doc, sectionsOf(readFileSync(join(root, doc), "utf8"))] as const)
  );
  const grepped = git(root, ["grep", "-l", "-z", "-I", "-F", "README.md"], [0, 1])
    .split("\0")
    .filter((path) => path !== "");
  const candidates = [...new Set([...grepped, ...docs.keys()])]
    .filter((path) => files.has(path) && !UNREAD.test(path))
    .sort();

  const findings: Finding[] = [];
  for (const [doc, sections] of docs) {
    const moved = MOVED_SECTIONS[doc] ?? [];
    for (const heading of sections.headings) {
      if (moved.includes(normalized(heading.text))) {
        findings.push({
          path: doc,
          line: heading.line,
          text: `heading "${heading.text}" names a section that moved out`,
        });
      }
    }
  }
  const citations = candidates.flatMap((file) =>
    citationsIn(file, readFileSync(join(root, file), "utf8"), files, docs)
  );
  for (const { file, line, doc, sections, cited, anchor } of citations) {
    if (anchor ? sections.anchors.has(cited) : sections.names.has(normalized(cited))) continue;
    findings.push({
      path: file,
      line,
      text: `cites ${anchor ? `#${cited}` : `"${cited}"`} of ${doc}, which holds no such section`,
    });
  }
  findings.sort((a, b) => (a.path === b.path ? a.line - b.line : a.path < b.path ? -1 : 1));
  for (const { path, line, text } of findings) console.log(`${path}:${line}: ${text}`);

  if (citations.length === 0) {
    console.log(
      "doc-citations: UNKNOWN: no citation with a section of any governed document was found"
    );
    return 2;
  }
  const cited = new Set(citations.map((citation) => citation.doc)).size;
  console.log(
    `doc-citations: ${citations.length} citations with a section of ${cited} documents, ${findings.length} stale`
  );
  return findings.length > 0 ? 1 : 0;
}

try {
  process.exit(main());
} catch (error) {
  if (!(error instanceof Unreadable)) throw error;
  console.error(`doc-citations: UNKNOWN: ${error.message}`);
  process.exit(2);
}
