/**
 * bun scripts/check-doc-citations.ts
 *
 * Fails when a citation of a section of a governed document names a section that document does
 * not hold, so a change that renames or deletes a section repoints every citation of it.
 *
 * The governed documents are packages/dispatch/README.md and every README.md under
 * packages/envoy/. Their sections are each Markdown heading outside a code fence and the bold text
 * that opens a line (`**Rotating the hold signing key.** ...`, `- **Request bodies.**`), compared
 * with links and backticks taken out, runs of white space made one space and a last "." dropped.
 * A heading's anchor is the one GitHub gives it, with GitHub's -1, -2 ... on a repeat.
 *
 * A citation is a path ending in README.md that names a governed document, followed by `#` and an
 * anchor, or by a quoted section: backticks or quotes, an optional ")", "," and "(", then the
 * section in double quotes, read over the path's line and the next two with their comment marks
 * and Go's `\"` escapes taken off, as in `(cmd/dispatch/README.md, "Tests")`. A path starting
 * ./ or ../ names a file from the citing file's directory; any other names the file it names from
 * the citing file's directory or else from the nearest directory above that holds it. A link to
 * this repository on GitHub at main names its path from the root; one at another ref, or to
 * another repository, cites nothing. A path a quote ends is a string literal, not a citation. In a
 * governed document, a link to `#anchor` outside a code fence cites that document.
 *
 * It reads each file git tracks or would track, but for the history paths, any .changes/ and
 * CHANGELOG.md, the migration files, whose checksums keep them from changing, and JSON files,
 * which hold paths as data. It also fails on a heading of packages/dispatch/README.md that names a
 * section moved out of it.
 *
 * Exit status: 0 when every citation names a section its document holds, 1 when one does not, 2
 * when git cannot list the files or no citation with a section was found: a check that read none
 * proves nothing.
 */

import { readFileSync, statSync } from "node:fs";
import { join, posix } from "node:path";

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

const HEADING = /^ {0,3}#{1,6}[ \t]+(.+?)(?:[ \t]+#+)?[ \t]*$/;
const FENCE = /^[ \t]*(`{3,}|~{3,})/;
const BOLD_LABEL = /^[ \t]*(?:>[ \t]*)*(?:(?:[-*+]|[0-9]{1,9}[.)])[ \t]+)?\*\*(?!\s)(.+?)\*\*/;
const LINK = /\[([^\]]*)\]\([^)]*\)/g;
// A path ending in README.md that no path character comes before, or one after the base of a
// GitHub link (its repository and its ref).
const TOKEN =
  /(?:https?:\/\/github\.com\/([\w.-]+\/[\w.-]+)\/(?:blob|tree)\/([^/\s]+)\/|(?<![\w./:-]))((?:[\w.-]+\/)*README\.md)(?![\w-])/g;
const ANCHOR = /^#([\p{L}\p{M}\p{N}_-]+)/u;
const SELF_LINK = /\]\(#([\p{L}\p{M}\p{N}_-]+)\)/gu;
const COMMENT_MARK = /^[ \t]*(?:\/\/|#|\/\*|\*)?/;
// Backticks and quotes (taken whole, never given back), an optional `)`, `,` and `(`, each perhaps
// after one space, and the section in straight or curly double quotes.
const QUOTED_SECTION = /^(?=([`'"]*))\1 ?\)? ?,? ?\(? ?["“]([^"”]*)["”]/;

class Unreadable extends Error {}

interface Sections {
  readonly names: ReadonlySet<string>;
  readonly anchors: ReadonlySet<string>;
  readonly headings: readonly { readonly line: number; readonly text: string }[];
  /** The numbers of the lines inside a code fence, its fence lines among them. */
  readonly fenced: ReadonlySet<number>;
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

function linesOf(text: string): string[] {
  const lines = text.split(/\r?\n/);
  if (lines.at(-1) === "") lines.pop();
  return lines;
}

function normalized(section: string): string {
  return section
    .replace(LINK, "$1")
    .replaceAll("`", "")
    .replace(/\s+/g, " ")
    .trim()
    .replace(/\.$/, "");
}

/** GitHub's anchor of a heading, given the anchors of the headings above it, which it records. */
function anchorOf(heading: string, occurrences: Map<string, number>): string {
  const base = heading
    .replace(LINK, "$1")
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
  const fenced = new Set<number>();
  const occurrences = new Map<string, number>();
  let fence: string | null = null;
  for (const [index, line] of linesOf(markdown).entries()) {
    const marker = FENCE.exec(line)?.[1];
    if (
      marker !== undefined &&
      (fence === null || (marker[0] === fence[0] && marker.length >= fence.length))
    ) {
      fence = fence === null ? marker : null;
      fenced.add(index + 1);
      continue;
    }
    if (fence !== null) {
      fenced.add(index + 1);
      continue;
    }
    const heading = HEADING.exec(line)?.[1];
    if (heading !== undefined) {
      headings.push({ line: index + 1, text: heading });
      names.add(normalized(heading));
      anchors.add(anchorOf(heading, occurrences));
      continue;
    }
    const label = BOLD_LABEL.exec(line)?.[1];
    if (label !== undefined) names.add(normalized(label));
  }
  return { names, anchors, headings, fenced };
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
  const lines = linesOf(text);
  const own = docs.get(file);
  const citations: Citation[] = [];
  for (const [index, line] of lines.entries()) {
    const at = { file, line: index + 1 };
    if (own !== undefined && !own.fenced.has(index + 1)) {
      for (const link of line.matchAll(SELF_LINK)) {
        citations.push({ ...at, doc: file, sections: own, cited: link[1], anchor: true });
      }
    }
    if (!line.includes("README.md")) continue;
    for (const token of line.matchAll(TOKEN)) {
      const [whole, repository, ref, path] = token;
      const after = line.slice(token.index + whole.length);
      if (after.startsWith('"') || after.startsWith("'")) continue;
      const doc =
        repository === undefined
          ? resolveCited(path, file, files)
          : THIS_REPOSITORY[repository.toLowerCase()] && ref === "main"
            ? path
            : null;
      const sections = doc === null ? undefined : docs.get(doc);
      if (doc === null || sections === undefined) continue;
      const anchor = ANCHOR.exec(after);
      if (anchor !== null) {
        citations.push({ ...at, doc, sections, cited: anchor[1], anchor: true });
        continue;
      }
      const next = lines
        .slice(index + 1, index + 3)
        .map((later) => later.replace(COMMENT_MARK, ""));
      const joined = [after, ...next].join(" ").replaceAll('\\"', '"').replace(/\s+/g, " ");
      const quoted = QUOTED_SECTION.exec(joined);
      if (quoted !== null) {
        citations.push({ ...at, doc, sections, cited: quoted[2].trim(), anchor: false });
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
  const listed = git(root, ["ls-files", "-z", "--cached", "--others", "--exclude-standard"])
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
  const grepped = git(root, ["grep", "-l", "-z", "-I", "-F", "--untracked", "README.md"], [0, 1])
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
