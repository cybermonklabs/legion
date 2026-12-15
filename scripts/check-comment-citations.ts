/**
 * bun scripts/check-comment-citations.ts BASE HEAD
 *
 * Fails when a comment line that HEAD adds over BASE cites a Dispatch issue or a pull request of
 * this repository. A comment says why, and only where the code cannot show it; the issue and the
 * pull request belong in the commit message and the pull request (AGENTS.md, Conventions).
 *
 * An issue key is a `dispatch://` link, or a key of a project that names a `legion/<KEY>-<n>`
 * branch on origin: a key's shape alone also matches UTF-8, SHA-256 and the fixture keys of tests.
 *
 * It reads the files of the quality classes that GROUPS names, as HEAD's .gitattributes classes
 * them, so the test-data and history classes, whose files hold such strings as data, are never
 * read.
 *
 * Exit status: 0 when no added comment line cites one, 1 when one does, 2 when the check could not
 * read the change or found no Dispatch project.
 */

const THIS_REPOSITORY: Record<string, true> = {
  "cybermonklabs/legion": true,
  "sjawhar/legion": true,
};
const LEGION_BRANCH = /^refs\/heads\/legion\/([A-Z][A-Z0-9]+)-[0-9]+$/;
// AGENTS.md's neutral example key, which no deployment's project uses.
const PLACEHOLDER = "ACME";
const PULL_REQUEST =
  /(?<![A-Za-z0-9_&#/.-])(?:([A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+))?#[0-9]{3,}(?![A-Za-z0-9_])/g;
const HUNK = /^@@ -[0-9]+(?:,([0-9]+))? \+([0-9]+)(?:,([0-9]+))? @@/;
const HEREDOC = /<<(-?)[ \t]*(?:'([^'\n]*)'|"([^"\n]*)"|\\?([A-Za-z_][A-Za-z_0-9]*))/y;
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

/** A path as `git diff` prints it: in double quotes, with C escapes, when it holds a byte that
 *  needs one. */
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

/** Each path of the classes that HEAD adds lines to, with the numbers of those lines. */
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
      const name = unquote(row.subarray(4));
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

/** The comment text on each line: `//` and `/* *\/` outside strings. */
function cLikeComments(text: string, templates: boolean): Comments {
  const comments: Comments = new Map();
  const interpolations: number[] = [];
  let quote: string | undefined;
  let depth = 0;
  let line = 1;
  let i = 0;
  while (i < text.length) {
    const ch = text[i];
    if (ch === "\n") {
      line += 1;
      if (quote === "'" || quote === '"') quote = undefined;
      i += 1;
    } else if (quote !== undefined) {
      if (ch === "\\" && (quote !== "`" || templates)) {
        if (text[i + 1] === "\n") line += 1;
        i += 2;
        continue;
      }
      if (ch === quote) {
        quote = undefined;
      } else if (quote === "`" && templates && text.startsWith("${", i)) {
        interpolations.push(depth);
        quote = undefined;
        i += 1;
      }
      i += 1;
    } else if (text.startsWith("//", i)) {
      const newline = text.indexOf("\n", i);
      const end = newline < 0 ? text.length : newline;
      comments.set(line, (comments.get(line) ?? "") + text.slice(i, end));
      i = end;
    } else if (text.startsWith("/*", i)) {
      const close = text.indexOf("*/", i + 2);
      const end = close < 0 ? text.length : close + 2;
      for (const [offset, part] of text.slice(i, end).split("\n").entries()) {
        comments.set(line + offset, (comments.get(line + offset) ?? "") + part);
      }
      for (let at = i; at < end; at += 1) if (text[at] === "\n") line += 1;
      i = end;
    } else {
      if (ch === "'" || ch === '"' || ch === "`") {
        quote = ch;
      } else if (ch === "{") {
        depth += 1;
      } else if (ch === "}") {
        if (interpolations.length > 0 && interpolations[interpolations.length - 1] === depth) {
          interpolations.pop();
          quote = "`";
        } else {
          depth -= 1;
        }
      }
      i += 1;
    }
  }
  return comments;
}

/** The comment text on each line: a shell word that starts with `#`, outside quotes and
 *  here-documents. */
function hashComments(text: string): Comments {
  const comments: Comments = new Map();
  let quote: "'" | '"' | "$'" | undefined;
  let bodies: [string, boolean][] = [];
  for (const [index, content] of text.split("\n").entries()) {
    const body = bodies[0];
    if (body !== undefined) {
      if ((body[1] ? content.replace(/^\t+/, "") : content) === body[0]) bodies.shift();
      continue;
    }
    const opened: [string, boolean][] = [];
    let i = 0;
    while (i < content.length) {
      const ch = content[i];
      if (quote === "'") {
        if (ch === "'") quote = undefined;
      } else if (quote !== undefined) {
        if (ch === "\\") i += 1;
        else if (ch === quote[quote.length - 1]) quote = undefined;
      } else if (ch === "\\") {
        i += 1;
      } else if (ch === "#" && (i === 0 || " \t;&|()<>".includes(content[i - 1] as string))) {
        comments.set(index + 1, content.slice(i));
        break;
      } else if (ch === "'") {
        quote = i > 0 && content[i - 1] === "$" ? "$'" : "'";
      } else if (ch === '"') {
        quote = '"';
      } else if (content.startsWith("<<", i) && !content.startsWith("<<<", i)) {
        HEREDOC.lastIndex = i;
        const match = HEREDOC.exec(content);
        if (match) {
          opened.push([match[2] ?? match[3] ?? match[4] ?? "", match[1] === "-"]);
          i = HEREDOC.lastIndex;
          continue;
        }
      }
      i += 1;
    }
    bodies = opened;
  }
  return comments;
}

// Each group: the quality classes it reads, and how it finds their comments. TypeScript's and
// JavaScript's template literals interpolate `${...}`, and a Go raw string does not.
const GROUPS: [readonly string[], (text: string) => Comments][] = [
  [["go", "go-script"], (text) => cLikeComments(text, false)],
  [["typescript", "javascript"], (text) => cLikeComments(text, true)],
  [["shell"], hashComments],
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
    `dispatch://[A-Z][A-Z0-9]+-[0-9]+|(?<![A-Za-z0-9_-])(?:${[...projects].sort().join("|")})-[0-9]+(?![A-Za-z0-9_])`,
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
  const findings: { path: string; number: number; cited: string[]; comment: string }[] = [];
  let read = 0;
  let commented = 0;
  for (const [group, commentsOf] of GROUPS) {
    const added = addedLines(base, head, group);
    const paths = [...added.keys()].sort();
    const texts = contents(head, paths);
    for (const path of paths) {
      const comments = commentsOf(texts.get(path) ?? "");
      const numbers = added.get(path) ?? new Set<number>();
      read += numbers.size;
      for (const number of [...numbers].sort((a, b) => a - b)) {
        const comment = comments.get(number);
        if (comment === undefined) continue;
        commented += 1;
        const cited = citations(comment, keys);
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
