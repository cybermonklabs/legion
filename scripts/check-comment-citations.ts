/**
 * bun scripts/check-comment-citations.ts BASE HEAD
 *
 * Fails when a comment line that HEAD adds over BASE cites a Dispatch issue or a pull request of
 * this repository. A comment says why, and only where the code cannot show it; the issue and the
 * pull request belong in the commit message and the pull request (AGENTS.md, Conventions).
 *
 * An issue key is a `dispatch://` link, or a key of a project that names a `legion/<KEY>-<n>`
 * branch on origin: a key's shape alone also matches UTF-8, SHA-256 and the fixture keys of tests.
 * A key that the same file also holds in a string literal is the data of the test that builds
 * that string, not a citation; a `dispatch://` link and a pull request number always cite.
 *
 * It reads Go and TypeScript or JavaScript files, as HEAD's .gitattributes classes them, through
 * their own languages' scanners, so the test-data and history classes, whose files hold such
 * strings as data, are never read. Shell is outside this check's scope.
 *
 * Exit status: 0 when no added comment line cites one, 1 when one does, 2 when the check could not
 * read the change or found no Dispatch project.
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
const HUNK = /^@@ -[0-9]+(?:,([0-9]+))? \+([0-9]+)(?:,([0-9]+))? @@/;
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
type Read = { comments: Comments; strings: string[] };
const STRING_KINDS = new Set<ts.SyntaxKind>([
  ts.SyntaxKind.StringLiteral,
  ts.SyntaxKind.NoSubstitutionTemplateLiteral,
  ts.SyntaxKind.TemplateHead,
  ts.SyntaxKind.TemplateMiddle,
  ts.SyntaxKind.TemplateTail,
]);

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

function addedLines(base: string, head: string, classes: readonly string[]) {
  const patch = git([
    `--attr-source=${head}`,
    "diff",
    "--no-color",
    "--no-ext-diff",
    "--no-textconv",
    "-U0",
    "-M",
    "--diff-filter=d",
    "--src-prefix=a/",
    "--dst-prefix=b/",
    base,
    head,
    "--",
    ...classes.map((name) => `:(attr:quality-class=${name})`),
  ]);
  const lines = new Map<string, Set<number>>();
  let path: string | undefined;
  let removed = 0;
  let added = 0;
  let start = 0;
  while (start < patch.length) {
    const newline = patch.indexOf(10, start);
    const end = newline < 0 ? patch.length : newline;
    const row = patch.subarray(start, end);
    start = end + 1;
    const lead = String.fromCharCode(row[0] as number);
    if (removed + added > 0) {
      if (lead === "-") removed -= 1;
      else if (lead === "+") added -= 1;
      continue;
    }
    const text = row.toString("latin1");
    if (text.startsWith("+++ ")) {
      const header = row.subarray(4);
      // git ends the line with a tab when the path holds a space.
      const name = unquote(header[header.length - 1] === 9 ? header.subarray(0, -1) : header);
      path =
        name.subarray(0, 2).toString("latin1") === "b/" ? name.subarray(2).toString() : undefined;
    } else if (text.startsWith("@@ ") && path !== undefined) {
      const match = HUNK.exec(text);
      if (!match) {
        throw new Unreadable(`git diff printed a hunk header this check cannot read: ${text}`);
      }
      removed = Number(match[1] ?? 1);
      added = Number(match[3] ?? 1);
      const first = Number(match[2]);
      const numbers = lines.get(path) ?? new Set<number>();
      for (let number = first; number < first + added; number += 1) numbers.add(number);
      lines.set(path, numbers);
    }
  }
  return lines;
}

function goComments(texts: Map<string, string>): Map<string, Read> {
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
  const reads = JSON.parse(result.stdout.toString()) as Record<
    string,
    { comments: Record<string, string>; strings: string[] }
  >;
  return new Map(
    Object.entries(reads).map(([path, { comments, strings }]) => [
      path,
      {
        comments: new Map(Object.entries(comments).map(([line, text]) => [Number(line), text])),
        strings,
      },
    ])
  );
}

// The trivia before each token holds the comments before it: the comments on the previous token's
// line, which TypeScript calls trailing, then the rest. The parser, not the scanner alone, tells a
// regular expression from a division and JSX text from code. JSX text is no trivia, and a JSDoc
// node is the text of a comment that the trivia of the token after it holds. Lines are counted at
// LF alone, as git counts them; TypeScript's own count also breaks at CR, U+2028 and U+2029.
function scriptComments(texts: Map<string, string>): Map<string, Read> {
  const all = new Map<string, Read>();
  for (const [path, text] of texts) {
    const source = ts.createSourceFile(path, text, ts.ScriptTarget.Latest, true);
    const comments: Comments = new Map();
    const strings: string[] = [];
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
      if (children.length > 0) return;
      if (STRING_KINDS.has(node.kind)) strings.push(node.getText(source));
      if (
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
    all.set(path, { comments, strings });
  }
  return all;
}

const GROUPS: [readonly string[], (texts: Map<string, string>) => Map<string, Read>][] = [
  [["go", "go-script"], goComments],
  [["typescript", "javascript"], scriptComments],
];

function issueKeys(): { cites: RegExp; key: RegExp } {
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
  const key = `(?<![A-Za-z0-9_-])(?:${[...projects].sort().join("|")})-[0-9]+(?![A-Za-z0-9_])`;
  return {
    cites: new RegExp(`dispatch://(?!${PLACEHOLDER}-)[A-Z][A-Z0-9]+-[0-9]+|${key}`, "g"),
    key: new RegExp(key, "g"),
  };
}

function citations(comment: string, cites: RegExp, fixtures: Set<string>): string[] {
  const cited = [...comment.matchAll(cites)]
    .map((match) => match[0])
    .filter((key) => !fixtures.has(key));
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
  const findings: { path: string; number: number; cited: string[]; comment: string }[] = [];
  let read = 0;
  let commented = 0;
  for (const [group, commentsOf] of GROUPS) {
    const added = addedLines(base, head, group);
    const paths = [...added.keys()].sort();
    if (paths.length === 0) continue;
    const reads = commentsOf(contents(head, paths));
    for (const path of paths) {
      const numbers = added.get(path) ?? new Set<number>();
      read += numbers.size;
      const fileRead = reads.get(path);
      const fixtures = new Set(
        (fileRead?.strings ?? []).flatMap((text) => [...text.matchAll(keys.key)].map((m) => m[0]))
      );
      for (const number of [...numbers].sort((a, b) => a - b)) {
        const comment = fileRead?.comments.get(number);
        if (comment === undefined) continue;
        commented += 1;
        const cited = citations(comment, keys.cites, fixtures);
        if (cited.length > 0) findings.push({ path, number, cited, comment: comment.trim() });
      }
    }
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
      `or a pull request (${read} added lines read, ${base}..${head})`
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
