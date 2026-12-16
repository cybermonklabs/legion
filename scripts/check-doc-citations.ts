/**
 * bun scripts/check-doc-citations.ts
 *
 * Fails when a citation of a section of a governed document names a section that document does
 * not hold, or a document no file holds, so a change that renames or deletes a section or a whole
 * document repoints every citation of it.
 *
 * The governed documents are packages/dispatch/README.md and every README.md under
 * packages/envoy/. Their sections are each heading and each bold text that opens a paragraph or a
 * list item (`**Rotating the hold signing key.** ...`, `- **Request bodies.**`), read as GitHub
 * renders them and compared with backticks taken out, runs of white space made one space and a
 * last "." dropped. A heading's anchor is the one GitHub gives it, as github-slugger makes it. A
 * citation of a section the document holds more than once, or of the anchor of a heading it
 * repeats, is refused too: deleting one of them would move the citation to another without a word.
 *
 * A citation is a path ending in README.md that names a governed document, followed by `#` and an
 * anchor, by quoted sections, or by both: backticks or quotes, or a possessive 's, an optional
 * ")", "," and "(", then a section in double quotes, and each further one after "," or "and", read
 * over the path's line and the next two with their comment marks (`//`, `#`, `/*`, `*`, SQL's
 * `--`) and Go's `\"` escapes taken off, as in `(cmd/dispatch/README.md, "Tests")`. A path starting
 * ./ or ../ names a file from the citing file's directory; any other names the file it names from
 * the citing file's directory or else from the nearest directory above that holds it, and where
 * none holds it, the farthest of those paths that is a governed document's. A link to this
 * repository on GitHub at main names its path from the root; one at another ref, or to another
 * repository, cites nothing. A path a quote ends is a string literal, not a citation. A governed
 * document's own links and link definitions to `#anchor` cite that document. In test data, which
 * holds copies of documents whose links never named a file, a path no file holds cites nothing.
 *
 * It reads each file git tracks, but for the history paths, any .changes/ and CHANGELOG.md, the
 * migration files, whose checksums keep them from changing, and JSON files, which hold paths as
 * data.
 *
 * Exit status: 0 when every citation names a section its document holds, 1 when one does not, 2
 * when git cannot list the files or no citation with a section was found: a check that read none
 * proves nothing.
 */

import { readFileSync, statSync } from "node:fs";
import { join, posix } from "node:path";
import GithubSlugger, { slug } from "github-slugger";
import { fromMarkdown } from "mdast-util-from-markdown";
import { frontmatterFromMarkdown } from "mdast-util-frontmatter";
import { gfmFromMarkdown } from "mdast-util-gfm";
import { frontmatter } from "micromark-extension-frontmatter";
import { gfm } from "micromark-extension-gfm";

const THIS_REPOSITORY: Readonly<Record<string, true>> = {
  "cybermonklabs/legion": true,
  "sjawhar/legion": true,
};
const UNREAD =
  /^(?:docs\/(?:plans|solutions|superpowers|research)\/|\.github\/ci-notes\/)|(?:^|\/)(?:\.changes\/|CHANGELOG\.md$)|\/migrations\/[^/]+\.sql$|\.json$/;
const TEST_DATA = /(?:^|\/)testdata\//;

// A path ending in README.md that no path character comes before, or one after the base of a
// GitHub link (its repository and its ref).
const TOKEN =
  /(?:https?:\/\/github\.com\/([\w.-]+\/[\w.-]+)\/(?:blob|tree)\/([^/\s]+)\/|(?<![\w./:-]))((?:[\w.-]+\/)*README\.md)(?![\w-])/g;
// In prose, the fragment up to what ends a link or a code span, less a sentence's last mark; no
// anchor GitHub gives holds any of these characters. In a Markdown link's destination the whole
// fragment: up to white space or ")", or, in one written in "<" and ">", up to the ">".
const ANCHOR = /^#([^\s()[\]<>{}`"'|*,;\\$]+)/;
const DESTINATION_ANCHOR = /^#([^\s)]+)/;
const ANGLE_ANCHOR = /^#([^<>]+)/;
// What comes before a path that is a Markdown link's destination: an inline link's "](", or a
// link reference definition's label, each perhaps with a space or an opening "<".
const INLINE_DESTINATION = /\]\([ \t]*<?$/;
const DEFINITION_DESTINATION = /^ {0,3}\[[^\]]+\]:[ \t]*<?$/;
// The rest of an inline link after its destination's fragment: the ">" of an angle destination,
// the title, then the ")".
const LINK_CLOSE = /^>?(?:[ \t]+(?:"[^"]*"|'[^']*'|\([^)]*\)))?[ \t]*\)/;
const POSSESSIVE = /^`?['’]s(?!\w)/;
const COMMENT_MARK = /^[ \t]*(?:\/\/|#|\/\*|\*|--)?/;
// Backticks and quotes (taken whole, never given back), an optional `)`, `,` and `(`, each perhaps
// after one space, and the section in straight or curly double quotes; then each further section
// after a "," or an "and".
const QUOTED_SECTION = /^(?=([`'"]*))\1 ?\)? ?,? ?\(? ?["“](?<section>[^"”]*)["”]/;
const FURTHER_SECTION = /^ ?(?:,|,? and) ?["“](?<section>[^"”]*)["”]/;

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
  /** How many sections carry each name. */
  readonly names: ReadonlyMap<string, number>;
  /** For each heading's anchor, how many headings share that anchor before its -1, -2 ... */
  readonly anchors: ReadonlyMap<string, number>;
  readonly links: readonly { readonly line: number; readonly fragment: string }[];
}

interface Citation {
  readonly file: string;
  readonly line: number;
  readonly doc: string;
  /** The document's sections, or undefined where no file holds the document. */
  readonly sections: Sections | undefined;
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

function isGoverned(path: string): boolean {
  return (
    path === "packages/dispatch/README.md" ||
    (path.startsWith("packages/envoy/") && posix.basename(path) === "README.md")
  );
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

function tally(counts: Map<string, number>, key: string): void {
  counts.set(key, (counts.get(key) ?? 0) + 1);
}

function sectionsOf(markdown: string): Sections {
  const names = new Map<string, number>();
  const headings: { anchor: string; base: string }[] = [];
  const links: { line: number; fragment: string }[] = [];
  const slugger = new GithubSlugger();
  const visit = (node: MarkdownNode): void => {
    const first = node.children?.[0];
    if (node.type === "heading") {
      const text = textOf(node);
      tally(names, normalized(text));
      headings.push({ anchor: slugger.slug(text), base: slug(text) });
    } else if (node.type === "paragraph" && first?.type === "strong") {
      tally(names, normalized(textOf(first)));
    } else if ((node.type === "link" || node.type === "definition") && node.url?.startsWith("#")) {
      links.push({ line: node.position?.start.line ?? 0, fragment: decoded(node.url.slice(1)) });
    }
    for (const child of node.children ?? []) visit(child);
  };
  visit(
    fromMarkdown(markdown, {
      extensions: [gfm(), frontmatter(["yaml"])],
      mdastExtensions: [gfmFromMarkdown(), frontmatterFromMarkdown(["yaml"])],
    }) as MarkdownNode
  );
  const bases = new Map<string, number>();
  for (const { base } of headings) tally(bases, base);
  const anchors = new Map(headings.map(({ anchor, base }) => [anchor, bases.get(base) ?? 0]));
  return { names, anchors, links };
}

/** The tracked file a path names, else the farthest path it may name that is a governed one. */
function resolveCited(token: string, citingFile: string, files: ReadonlySet<string>) {
  const candidates: string[] = [];
  if (token.startsWith("./") || token.startsWith("../")) {
    candidates.push(posix.normalize(posix.join(posix.dirname(citingFile), token)));
  } else {
    for (let dir = posix.dirname(citingFile); ; dir = posix.dirname(dir)) {
      candidates.push(posix.normalize(posix.join(dir, token)));
      if (dir === ".") break;
    }
  }
  const found = candidates.find((path) => files.has(path));
  return found ?? candidates.filter(isGoverned).at(-1) ?? null;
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
      if (doc === null || !isGoverned(doc)) continue;
      const sections = docs.get(doc);
      if (sections === undefined && TEST_DATA.test(file)) continue;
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

/** What is wrong with a citation, or undefined where it names one section its document holds. */
function fault({ sections, cited, anchor }: Citation): string | undefined {
  if (sections === undefined) return "which names no file";
  const held = anchor ? sections.anchors.get(cited) : sections.names.get(normalized(cited));
  if (held === undefined) return "which holds no such section";
  return held > 1 ? "which holds more than one such section" : undefined;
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
      .filter(isGoverned)
      .map((doc) => [doc, sectionsOf(readFileSync(join(root, doc), "utf8"))] as const)
  );
  const grepped = git(root, ["grep", "-l", "-z", "-I", "-F", "README.md"], [0, 1])
    .split("\0")
    .filter((path) => path !== "");
  const candidates = [...new Set([...grepped, ...docs.keys()])]
    .filter((path) => files.has(path) && !UNREAD.test(path))
    .sort();

  const citations = candidates.flatMap((file) =>
    citationsIn(file, readFileSync(join(root, file), "utf8"), files, docs)
  );
  const findings: Finding[] = [];
  for (const citation of citations) {
    const wrong = fault(citation);
    if (wrong === undefined) continue;
    const { file, line, doc, cited, anchor } = citation;
    findings.push({
      path: file,
      line,
      text: `cites ${anchor ? `#${cited}` : `"${cited}"`} of ${doc}, ${wrong}`,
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
