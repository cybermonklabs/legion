/**
 * bun scripts/check-comment-citations.ts BASE HEAD
 *
 * Fails when a comment line that HEAD adds over BASE cites a Dispatch issue or a pull request of
 * this repository that the change adds. A comment says why, and only where the code cannot show it;
 * the issue and the pull request belong in the commit message and the pull request (AGENTS.md,
 * Conventions).
 *
 * A citation a comment line of the same diff deletes is not one the change adds: an added comment
 * line that a deleted one holds word for word was moved, and each other added citation is matched
 * against the citations the remaining deleted comment lines hold, one for one, so a rewritten line
 * that keeps its citation passes and a citation added twice and deleted once fails once.
 *
 * An issue key is a `dispatch://` link, or a key of a project that names a `legion/<KEY>-<n>`
 * branch on origin: a key's shape alone also matches UTF-8, SHA-256 and the fixture keys of tests.
 *
 * It reads Go and TypeScript or JavaScript files, as HEAD's .gitattributes classes them, through
 * their own languages' scanners, so the test-data and history classes, whose files hold such
 * strings as data, are never read. Shell is outside this check's scope.
 *
 * Exit status: 0 when no added comment line cites one the change adds, 1 when one does, 2 when the
 * check could not read the change or found no Dispatch project.
 */

import { resolve } from "node:path";
import ts from "typescript";

const THIS_REPOSITORY: Record<string, true> = {
  "cybermonklabs/legion": true,
  "sjawhar/legion": true,
};
const LEGION_BRANCH = /^refs\/heads\/legion\/([A-Z][A-Z0-9]+)-[0-9]+$/;
// The placeholder project of this repository's docs and test fixtures.
const PLACEHOLDER = "ACME";
const PULL_REQUEST =
  /(?<![A-Za-z0-9_&#/.-])(?:([A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+))?#[0-9]{3,}(?![A-Za-z0-9_])/g;
const HUNK = /^@@ -([0-9]+)(?:,([0-9]+))? \+([0-9]+)(?:,([0-9]+))? @@/;
const C_ESCAPES: Record<string, number> = {
  a: 7,
  b: 8,
  t: 9,
  n: 10,
  v: 11,
  f: 12,
  r: 13,
  '"': 34,
  "\\": 92,
};
const GO_COMMENTS = resolve(import.meta.dir, "check-comment-citations.go");
const ANNOTATIONS = 10;

class Unreadable extends Error {}

type Comments = Map<number, string>;

function git(args: string[], input?: Uint8Array): Buffer {
  const result = Bun.spawnSync(["git", ...args], {
    stdin: input ?? "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
  if (result.exitCode !== 0) {
    throw new Unreadable(
      `git ${args.join(" ")} exited ${result.exitCode}: ${result.stderr.toString().trim()}`
    );
  }
  return result.stdout;
}

// git diff quotes a path that holds a special byte, with C escapes.
function unquote(name: Buffer): Buffer {
  if (name[0] !== 34) {
    return name;
  }
  const out: number[] = [];
  let i = 1;
  while (i < name.length - 1) {
    if (name[i] !== 92) {
      out.push(name[i] as number);
      i += 1;
      continue;
    }
    const escaped = C_ESCAPES[String.fromCharCode(name[i + 1] as number)];
    if (escaped !== undefined) {
      out.push(escaped);
      i += 2;
    } else {
      out.push(Number.parseInt(name.subarray(i + 1, i + 4).toString("latin1"), 8));
      i += 4;
    }
  }
  return Buffer.from(out);
}

// The lines of each path that the diff adds, by their numbers at HEAD, and the lines of each path
// that it deletes, by their numbers at BASE, under the path each side names.
function changedLines(base: string, head: string, classes: readonly string[]) {
  const patch = git([
    `--attr-source=${head}`,
    "diff",
    "--no-color",
    "--no-ext-diff",
    "--no-textconv",
    "-U0",
    "-M",
    "--src-prefix=a/",
    "--dst-prefix=b/",
    base,
    head,
    "--",
    ...classes.map((name) => `:(attr:quality-class=${name})`),
  ]);
  const added = new Map<string, Set<number>>();
  const deleted = new Map<string, Set<number>>();
  const record = (lines: Map<string, Set<number>>, path: string, first: number, count: number) => {
    const numbers = lines.get(path) ?? new Set<number>();
    for (let number = first; number < first + count; number += 1) numbers.add(number);
    lines.set(path, numbers);
  };
  const sidePath = (row: Buffer, prefix: string) => {
    const header = row.subarray(4);
    // git ends the line with a tab when the path holds a space.
    const name = unquote(header[header.length - 1] === 9 ? header.subarray(0, -1) : header);
    return name.subarray(0, 2).toString("latin1") === prefix
      ? name.subarray(2).toString()
      : undefined;
  };
  let oldPath: string | undefined;
  let newPath: string | undefined;
  let removed = 0;
  let adding = 0;
  let start = 0;
  while (start < patch.length) {
    const newline = patch.indexOf(10, start);
    const end = newline < 0 ? patch.length : newline;
    const row = patch.subarray(start, end);
    start = end + 1;
    const lead = String.fromCharCode(row[0] as number);
    if (removed + adding > 0) {
      if (lead === "-") removed -= 1;
      else if (lead === "+") adding -= 1;
      continue;
    }
    const text = row.toString("latin1");
    if (text.startsWith("diff --git ")) {
      oldPath = undefined;
      newPath = undefined;
    } else if (text.startsWith("--- ")) {
      oldPath = sidePath(row, "a/");
    } else if (text.startsWith("+++ ")) {
      newPath = sidePath(row, "b/");
    } else if (text.startsWith("@@ ")) {
      const match = HUNK.exec(text);
      if (!match) {
        throw new Unreadable(`git diff printed a hunk header this check cannot read: ${text}`);
      }
      removed = Number(match[2] ?? 1);
      adding = Number(match[4] ?? 1);
      if (oldPath !== undefined) record(deleted, oldPath, Number(match[1]), removed);
      if (newPath !== undefined) record(added, newPath, Number(match[3]), adding);
    }
  }
  return { added, deleted };
}

function goComments(texts: Map<string, string>): Map<string, Comments> {
  const result = Bun.spawnSync(["go", "run", GO_COMMENTS], {
    stdin: Buffer.from(JSON.stringify([...texts].map(([path, text]) => ({ path, text })))),
    stdout: "pipe",
    stderr: "pipe",
    // The helper is one file of the standard library's imports, outside every module.
    env: { ...process.env, GOWORK: "off", GOFLAGS: "" },
  });
  if (result.exitCode !== 0) {
    throw new Unreadable(
      `go run ${GO_COMMENTS} exited ${result.exitCode}: ${result.stderr.toString().trim()}`
    );
  }
  const read = JSON.parse(result.stdout.toString()) as Record<string, Record<string, string>>;
  return new Map(
    Object.entries(read).map(([path, lines]) => [
      path,
      new Map(Object.entries(lines).map(([line, text]) => [Number(line), text])),
    ])
  );
}

// The trivia before each token holds the comments before it: the comments on the previous token's
// line, which TypeScript calls trailing, then the rest. The parser, not the scanner alone, tells a
// regular expression from a division and JSX text from code. JSX text is no trivia, and a JSDoc
// node is the text of a comment that the trivia of the token after it holds. Lines are counted at
// LF alone, as git counts them; TypeScript's own count also breaks at CR, U+2028 and U+2029.
function scriptComments(texts: Map<string, string>): Map<string, Comments> {
  const all = new Map<string, Comments>();
  for (const [path, text] of texts) {
    const source = ts.createSourceFile(path, text, ts.ScriptTarget.Latest, true);
    const comments: Comments = new Map();
    const seen = new Set<number>();
    const breaks: number[] = [];
    for (let at = text.indexOf("\n"); at >= 0; at = text.indexOf("\n", at + 1)) breaks.push(at);
    const visit = (node: ts.Node): void => {
      const children = node
        .getChildren(source)
        .filter(
          (child) =>
            child.kind < ts.SyntaxKind.FirstJSDocNode || child.kind > ts.SyntaxKind.LastJSDocNode
        );
      for (const child of children) visit(child);
      if (
        children.length > 0 ||
        node.kind === ts.SyntaxKind.JsxText ||
        node.kind === ts.SyntaxKind.JsxTextAllWhiteSpaces
      ) {
        return;
      }
      const at = node.getFullStart();
      const ranges = [
        ...(ts.getTrailingCommentRanges(text, at) ?? []),
        ...(ts.getLeadingCommentRanges(text, at) ?? []),
      ];
      for (const range of ranges) {
        if (seen.has(range.pos)) continue;
        seen.add(range.pos);
        let low = 0;
        let high = breaks.length;
        while (low < high) {
          const middle = (low + high) >> 1;
          if ((breaks[middle] as number) < range.pos) low = middle + 1;
          else high = middle;
        }
        const first = low + 1;
        for (const [offset, part] of text.slice(range.pos, range.end).split("\n").entries()) {
          comments.set(first + offset, (comments.get(first + offset) ?? "") + part);
        }
      }
    };
    visit(source);
    all.set(path, comments);
  }
  return all;
}

const GROUPS: [readonly string[], (texts: Map<string, string>) => Map<string, Comments>][] = [
  [["go", "go-script"], goComments],
  [["typescript", "javascript"], scriptComments],
];

function issueKeys(): RegExp {
  const projects = new Set<string>();
  for (const line of git(["ls-remote", "origin", "refs/heads/legion/*"]).toString().split("\n")) {
    const match = LEGION_BRANCH.exec(line.split("\t")[1] ?? "");
    if (match?.[1]) projects.add(match[1]);
  }
  projects.delete(PLACEHOLDER);
  if (projects.size === 0) {
    throw new Unreadable(
      "UNKNOWN: no legion/<KEY>-<n> branch on origin names a Dispatch project, so the check cannot tell an issue key"
    );
  }
  return new RegExp(
    `dispatch://(?!${PLACEHOLDER}-)[A-Z][A-Z0-9]+-[0-9]+|(?<![A-Za-z0-9_-])(?:${[...projects].sort().join("|")})-[0-9]+(?![A-Za-z0-9_])`,
    "g"
  );
}

function citations(comment: string, keys: RegExp): string[] {
  const cited = [...comment.matchAll(keys)].map((match) => match[0]);
  for (const match of comment.matchAll(PULL_REQUEST)) {
    if (match[1] === undefined || THIS_REPOSITORY[match[1].toLowerCase()]) cited.push(match[0]);
  }
  return cited;
}

function contents(head: string, paths: string[]): Map<string, string> {
  const output = git(
    ["cat-file", "--batch"],
    Buffer.from(paths.map((path) => `${head}:${path}\n`).join(""))
  );
  const texts = new Map<string, string>();
  let at = 0;
  for (const path of paths) {
    const headerEnd = output.indexOf(10, at);
    const header = output.subarray(at, headerEnd).toString().split(" ");
    if (header.length !== 3 || header[1] !== "blob") {
      throw new Unreadable(`git cat-file found no blob at ${head}:${path}`);
    }
    const size = Number(header[2]);
    texts.set(path, output.subarray(headerEnd + 1, headerEnd + 1 + size).toString());
    at = headerEnd + 1 + size + 1;
  }
  return texts;
}

function workflowData(value: string, property = false): string {
  const data = value.replaceAll("%", "%25").replaceAll("\r", "%0D").replaceAll("\n", "%0A");
  return property ? data.replaceAll(":", "%3A").replaceAll(",", "%2C") : data;
}

function main(argv: string[]): number {
  const [base, head] = argv;
  if (argv.length !== 2 || base === undefined || head === undefined) {
    console.error("usage: bun scripts/check-comment-citations.ts BASE HEAD");
    return 2;
  }
  const classes = GROUPS.flatMap(([group]) => group);
  const emptyTree = git(["hash-object", "-t", "tree", "--stdin"], new Uint8Array())
    .toString()
    .trim();
  const listed = git([
    `--attr-source=${head}`,
    "diff",
    "--name-only",
    emptyTree,
    head,
    "--",
    ...classes.map((name) => `:(attr:quality-class=${name})`),
  ]);
  if (listed.toString().trim() === "") {
    throw new Unreadable(
      `UNKNOWN: no file of ${head} has a quality class this check reads (${classes.join(", ")}), so it would read nothing`
    );
  }
  const keys = issueKeys();
  type Citing = { path: string; number: number; cited: string[]; comment: string };
  const candidates: Citing[] = [];
  const deletedComments: { comment: string; cited: string[] }[] = [];
  let read = 0;
  let commented = 0;
  for (const [group, commentsOf] of GROUPS) {
    const { added, deleted } = changedLines(base, head, group);
    const oldPaths = [...deleted.keys()].sort();
    if (oldPaths.length > 0) {
      const comments = commentsOf(contents(base, oldPaths));
      for (const path of oldPaths) {
        for (const number of [...(deleted.get(path) ?? [])].sort((a, b) => a - b)) {
          const comment = comments.get(path)?.get(number);
          if (comment !== undefined) {
            deletedComments.push({ comment: comment.trim(), cited: citations(comment, keys) });
          }
        }
      }
    }
    const paths = [...added.keys()].sort();
    if (paths.length === 0) continue;
    const comments = commentsOf(contents(head, paths));
    for (const path of paths) {
      const numbers = added.get(path) ?? new Set<number>();
      read += numbers.size;
      for (const number of [...numbers].sort((a, b) => a - b)) {
        const comment = comments.get(path)?.get(number);
        if (comment === undefined) continue;
        commented += 1;
        const cited = citations(comment, keys);
        if (cited.length > 0) candidates.push({ path, number, cited, comment: comment.trim() });
      }
    }
  }
  // A deleted comment line that an added one holds word for word was moved: each such pair cancels
  // first. The citations of the deleted lines left over then cancel added citations one for one.
  const unmatched = new Map<string, number>();
  for (const { comment, cited } of deletedComments) {
    if (cited.length > 0) unmatched.set(comment, (unmatched.get(comment) ?? 0) + 1);
  }
  const rest: Citing[] = [];
  let carried = 0;
  for (const candidate of candidates) {
    const left = unmatched.get(candidate.comment) ?? 0;
    if (left > 0) {
      unmatched.set(candidate.comment, left - 1);
      carried += 1;
    } else {
      rest.push(candidate);
    }
  }
  const held = new Map<string, number>();
  for (const { comment, cited } of deletedComments) {
    const left = unmatched.get(comment) ?? 0;
    if (left === 0) continue;
    unmatched.set(comment, left - 1);
    for (const citation of cited) held.set(citation, (held.get(citation) ?? 0) + 1);
  }
  const findings: Citing[] = [];
  for (const candidate of rest) {
    const added = candidate.cited.filter((citation) => {
      const left = held.get(citation) ?? 0;
      if (left === 0) return true;
      held.set(citation, left - 1);
      return false;
    });
    if (added.length > 0) findings.push({ ...candidate, cited: added });
    else carried += 1;
  }
  for (const [index, { path, number, cited, comment }] of findings.entries()) {
    console.log(`${path}:${number}: cites ${cited.join(", ")}: ${comment}`);
    if (index < ANNOTATIONS) {
      const more =
        index === ANNOTATIONS - 1 && findings.length > ANNOTATIONS
          ? ` ${findings.length} lines in all; this step's log lists each.`
          : "";
      console.log(
        `::error file=${workflowData(path, true)},line=${number}::This added comment cites ${workflowData(cited.join(", "))}. ` +
          "A comment says why, only where the code cannot show it: delete the citation, and name the issue " +
          `or pull request in the commit message or the pull request body.${more}`
      );
    }
  }
  console.log(
    `check-comment-citations: ${findings.length} of ${commented} added comment lines cite a Dispatch issue ` +
      `or a pull request the change adds; ${carried} carry only citations that deleted comment lines held ` +
      `(${read} added lines read, ${base}..${head})`
  );
  return findings.length > 0 ? 1 : 0;
}

try {
  process.exit(main(process.argv.slice(2)));
} catch (error) {
  if (!(error instanceof Unreadable)) throw error;
  console.error(`::error::check-comment-citations: ${error.message}`);
  process.exit(2);
}
