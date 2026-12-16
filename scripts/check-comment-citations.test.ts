import { afterAll, expect, test } from "bun:test";
import {
  accessSync,
  appendFileSync,
  constants,
  copyFileSync,
  mkdirSync,
  mkdtempSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";

const SCRIPT = resolve(import.meta.dir, "check-comment-citations.ts");
const ATTRIBUTES = resolve(import.meta.dir, "..", ".gitattributes");
// The first case compiles the Go helper, which takes far longer than Bun's default 5 s.
const TIMEOUT = 180_000;
const work = mkdtempSync(join(tmpdir(), "comment-citations-"));
const env: Record<string, string> = {
  GIT_CONFIG_GLOBAL: "/dev/null",
  GIT_CONFIG_NOSYSTEM: "1",
  GIT_AUTHOR_NAME: "citation-test",
  GIT_AUTHOR_EMAIL: "citation-test@example.invalid",
  GIT_COMMITTER_NAME: "citation-test",
  GIT_COMMITTER_EMAIL: "citation-test@example.invalid",
};
for (const [name, value] of Object.entries(process.env)) {
  if (!name.startsWith("GIT_") && value !== undefined) env[name] = value;
}
// Bazel's sandbox mounts a CI job's GOCACHE read-only, and go run writes to its cache.
try {
  if (env.GOCACHE) accessSync(env.GOCACHE, constants.W_OK);
} catch {
  env.GOCACHE = join(work, "go-cache");
}

afterAll(() => rmSync(work, { recursive: true, force: true }), TIMEOUT);

function git(cwd: string, ...args: string[]) {
  const result = Bun.spawnSync(["git", ...args], { cwd, env });
  if (result.exitCode !== 0) throw new Error(`git ${args.join(" ")}: ${result.stderr.toString()}`);
}

function repository(name: string) {
  const root = join(work, name);
  mkdirSync(root);
  git(root, "init", "-q", "-b", "main");
  git(root, "commit", "-q", "--allow-empty", "-m", "root");
  return root;
}

const origin = repository("origin");
git(origin, "branch", "legion/WIDGET-1");
git(origin, "branch", "legion/ACME-1");
const bareOrigin = repository("bare-origin");

function fixture(name: string, remote = origin) {
  const root = join(work, name);
  mkdirSync(root);
  git(root, "init", "-q", "-b", "main");
  git(root, "remote", "add", "origin", remote);
  copyFileSync(ATTRIBUTES, join(root, ".gitattributes"));
  writeFileSync(
    join(root, "base.go"),
    "package base\n\n// WIDGET-2 is in the base, not the change.\nfunc Base() {}\n"
  );
  commitAll(root);
  return root;
}

function write(root: string, path: string, lines: string[]) {
  mkdirSync(dirname(join(root, path)), { recursive: true });
  writeFileSync(join(root, path), `${lines.join("\n")}\n`);
}

function commitAll(root: string) {
  git(root, "add", "-A");
  git(root, "commit", "-q", "-m", "change");
}

function check(root: string) {
  const result = Bun.spawnSync(["bun", SCRIPT, "HEAD^", "HEAD"], { cwd: root, env });
  const output = result.stdout.toString() + result.stderr.toString();
  return { status: result.exitCode, output, rows: output.split("\n") };
}

test(
  "a comment line the change adds fails when it cites an issue or a pull request",
  () => {
    const root = fixture("planted");
    appendFileSync(
      join(root, "base.go"),
      [
        "",
        "// Second waits for the lock, as WIDGET-12 asked.",
        "func Second() {",
        "\tx := 1 // cybermonklabs/legion#4321 moved this here.",
        "\t_ = x",
        "\t/* The block's first line,",
        "\t   and its second, after #1234. */",
        "}",
        "",
        "// dispatch://OTHER-7/ask/1 decided the order.",
        "",
      ].join("\n")
    );
    write(root, "widget.ts", [
      // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture's TypeScript source
      'const name = `${"a"}` // the template ends before WIDGET-13',
      "/** Read by the dashboard since sjawhar/legion#999. */",
      "export const widget = name;",
      "const quote = /'/; // a quote in a regular expression opens no string: WIDGET-16",
    ]);
    write(root, "view.tsx", [
      "export const view = <div>{/* WIDGET-17 is a comment in a JSX expression */}</div>;",
    ]);
    commitAll(root);
    const { status, output, rows } = check(root);
    expect(status).toBe(1);
    for (const line of [
      "base.go:6: cites WIDGET-12:",
      "base.go:8: cites cybermonklabs/legion#4321:",
      "base.go:11: cites #1234:",
      "base.go:14: cites dispatch://OTHER-7:",
      "widget.ts:1: cites WIDGET-13:",
      "widget.ts:2: cites sjawhar/legion#999:",
      "widget.ts:4: cites WIDGET-16:",
      "view.tsx:1: cites WIDGET-17:",
      "::error file=base.go,line=6::",
    ]) {
      expect(rows.filter((row) => row.startsWith(line))).toHaveLength(1);
    }
    expect(rows.filter((row) => row.startsWith("base.go:3:"))).toHaveLength(0);
    expect(output).toContain("check-comment-citations: 8 of ");
  },
  TIMEOUT
);

test(
  "a change passes when its comments cite nothing and its keys and numbers are no comment",
  () => {
    const root = fixture("clean");
    appendFileSync(
      join(root, "base.go"),
      [
        "",
        "// Clean holds a reason a reader could undo: golang/go#12345 still drops the deadline.",
        "func Clean() string {",
        '\ta := "WIDGET-20 // #2000"',
        "\tb := `// WIDGET-21",
        "/* #2100 */`",
        "\tc := '/'",
        "\t// UTF-8 and SHA-256 are no issue, nor is the placeholder ACME-3.",
        "\t// ParseLink reads a link such as dispatch://ACME-12/ask/<id>.",
        "\treturn a + b + string(c)",
        "}",
        "",
      ].join("\n")
    );
    write(root, "clean.ts", [
      'const key = "#1234";',
      // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture's TypeScript source
      'const text = `${key} // WIDGET-22 ${"}"} still a string`;',
      "// The template above closes before this comment.",
      "export const regex = /[/*] WIDGET-23/;",
      "export const clean = text;",
    ]);
    write(root, "clean.tsx", [
      "export const shown = <div>// WIDGET-24 is the text the page shows</div>;",
    ]);
    commitAll(root);
    const { status, output } = check(root);
    expect(status).toBe(0);
    expect(output).toMatch(/^check-comment-citations: 0 of [1-9][0-9]* added comment lines/m);
  },
  TIMEOUT
);

test(
  "a path that holds a space is read",
  () => {
    const root = fixture("space");
    write(root, "dir x/space.ts", ["// WIDGET-70 is cited in a path that holds a space."]);
    commitAll(root);
    const { status, rows } = check(root);
    expect(rows.filter((row) => row.startsWith("dir x/space.ts:1: cites WIDGET-70:"))).toHaveLength(
      1
    );
    expect(status).toBe(1);
  },
  TIMEOUT
);

test(
  "a Go //line directive moves no comment off the file's own line",
  () => {
    const root = fixture("line-directive");
    write(root, "generated.go", [
      "package base",
      "",
      "//line generated.y:500",
      "func Generated() {}",
      "",
      "// WIDGET-71 asked for this.",
    ]);
    commitAll(root);
    const { status, rows } = check(root);
    expect(rows.filter((row) => row.startsWith("generated.go:6: cites WIDGET-71:"))).toHaveLength(
      1
    );
    expect(status).toBe(1);
  },
  TIMEOUT
);

test(
  "comments after the last statement are read when a JSDoc comment ends the file",
  () => {
    const root = fixture("jsdoc-end");
    write(root, "end.ts", [
      "export const a = 1;",
      "// WIDGET-72 is cited after the last statement.",
      "/** WIDGET-73 ends the file. */",
    ]);
    commitAll(root);
    const { status, rows } = check(root);
    expect(rows.filter((row) => row.startsWith("end.ts:2: cites WIDGET-72:"))).toHaveLength(1);
    expect(rows.filter((row) => row.startsWith("end.ts:3: cites WIDGET-73:"))).toHaveLength(1);
    expect(status).toBe(1);
  },
  TIMEOUT
);

test(
  "lines are counted as git counts them, at LF alone, past U+2028 and a lone CR",
  () => {
    const root = fixture("line-breaks");
    write(root, "separator.ts", ['export const s = "a\u2028b";', "// WIDGET-74 follows a U+2028."]);
    write(root, "return.ts", ["/* a\rb */", "// WIDGET-75 follows a lone CR."]);
    commitAll(root);
    const { status, rows } = check(root);
    expect(rows.filter((row) => row.startsWith("separator.ts:2: cites WIDGET-74:"))).toHaveLength(
      1
    );
    expect(rows.filter((row) => row.startsWith("return.ts:2: cites WIDGET-75:"))).toHaveLength(1);
    expect(status).toBe(1);
  },
  TIMEOUT
);

test(
  "shell is not read: neither its comments nor the here-documents, quotes and continuations around them",
  () => {
    const root = fixture("shell");
    write(root, "run.sh", [
      "#!/usr/bin/env bash",
      "# WIDGET-30 is a shell comment.",
      "cat <<< END",
      "# WIDGET-31 follows a here-string.",
      "cat <<'EO'F",
      "plain body",
      "EOF",
      "# WIDGET-32 follows a here-document whose word is quoted in part.",
      'echo "$(',
      "# WIDGET-33 is a comment in a command substitution.",
      "printf ok",
      ')"',
      "cat <<123",
      "# WIDGET-34 is here-document text",
      "123",
      'printf "%s\\n" foo\\',
      "#WIDGET-35 continues the word above",
    ]);
    commitAll(root);
    const { status, output } = check(root);
    expect(status).toBe(0);
    expect(output).toContain("check-comment-citations: 0 of 0 added comment lines");
    expect(output).toContain("(0 added lines read,");
  },
  TIMEOUT
);

test(
  "an added line that reads as a diff header is the file's own line",
  () => {
    const root = fixture("lookalike");
    const lines = ["package base", "", "var text = `", "first", "`", "", "func One() {}", ""];
    write(root, "lookalike.go", lines);
    commitAll(root);
    lines.splice(4, 0, "++ b/nowhere.go");
    lines.splice(lines.length - 1, 0, "// WIDGET-26 asked for this.");
    write(root, "lookalike.go", lines);
    commitAll(root);
    const { status, output } = check(root);
    expect(status).toBe(1);
    expect(output).toContain("lookalike.go:9: cites WIDGET-26:");
  },
  TIMEOUT
);

test(
  "a citation the change adds in a path where it is data passes, and fails outside it",
  () => {
    const root = fixture("excepted");
    write(root, "pkg/testdata/fixture.go", [
      "package testdata",
      "",
      "// WIDGET-40 is the fixture issue.",
    ]);
    write(root, "docs/plans/plan.ts", ["// WIDGET-41 ran this."]);
    write(root, "docs/solutions/note.go", ["package solutions", "", "// #3100 merged it."]);
    write(root, "packages/daemon/.changes/unreleased/pr1-Fixed-20260102-030405.yaml", [
      "kind: Fixed",
      "body: Fixed.",
      "custom:",
      "    Issue: WIDGET-42",
    ]);
    commitAll(root);
    expect(check(root).status).toBe(0);
    git(root, "mv", "pkg/testdata/fixture.go", "pkg/fixture.go");
    commitAll(root);
    const moved = check(root);
    expect(moved.status).toBe(1);
    expect(moved.output).toContain("pkg/fixture.go:3: cites WIDGET-40:");
  },
  TIMEOUT
);

test(
  "a renamed file brings its comments with it",
  () => {
    const root = fixture("renamed");
    git(root, "mv", "base.go", "moved.go");
    commitAll(root);
    expect(check(root).status).toBe(0);
  },
  TIMEOUT
);

// The base of the two cases below: Lock and Unlock in one file, each comment citing an issue.
function lockFixture(name: string) {
  const root = fixture(name);
  write(root, "extra.go", [
    "package base",
    "",
    "// Lock waits for the writer, as WIDGET-30 asked.",
    "func Lock() {}",
    "",
    "// Unlock is the writer's other half (WIDGET-31).",
    "func Unlock() {}",
  ]);
  commitAll(root);
  return root;
}

test(
  "a citing comment the change moves, or rewrites keeping its citation, adds no citation",
  () => {
    const root = lockFixture("moved-citation");
    // Lock moves word for word to a new file, so git shows its lines added there and deleted
    // here, not a rename; Unlock's comment is rewritten and keeps its citation.
    write(root, "extra.go", [
      "package base",
      "",
      "// Unlock releases what Lock took (WIDGET-31).",
      "func Unlock() {}",
    ]);
    write(root, "lock.go", [
      "package base",
      "",
      "// Lock waits for the writer, as WIDGET-30 asked.",
      "func Lock() {}",
    ]);
    commitAll(root);
    const { status, output } = check(root);
    expect(output).toContain("check-comment-citations: 0 of 2 ");
    expect(output).toContain("; 2 carry only citations that deleted comment lines held");
    expect(status).toBe(0);
  },
  TIMEOUT
);

test(
  "beside a moved citing comment, a new citation and a moved one written twice each fail once",
  () => {
    const root = lockFixture("moved-citation-and-new");
    write(root, "extra.go", [
      "package base",
      "",
      "// Unlock releases what Lock took (WIDGET-31).",
      "func Unlock() {}",
    ]);
    write(root, "lock.go", [
      "package base",
      "",
      "// Lock waits for the writer, as WIDGET-30 asked.",
      "func Lock() {}",
      "",
      "// TryLock is Lock's other form, as WIDGET-30 asked.",
      "func TryLock() {}",
      "",
      "// Wait is new, for WIDGET-32.",
      "func Wait() {}",
    ]);
    commitAll(root);
    const { status, output, rows } = check(root);
    expect(status).toBe(1);
    expect(rows.filter((row) => row.startsWith("lock.go:6: cites WIDGET-30:"))).toHaveLength(1);
    expect(rows.filter((row) => row.startsWith("lock.go:9: cites WIDGET-32:"))).toHaveLength(1);
    expect(rows.filter((row) => row.startsWith("lock.go:3:"))).toHaveLength(0);
    expect(rows.filter((row) => row.startsWith("extra.go:3:"))).toHaveLength(0);
    expect(output).toContain("check-comment-citations: 2 of 4 ");
  },
  TIMEOUT
);

test(
  "a change with no file of a class the check reads cannot be judged",
  () => {
    const root = fixture("classless");
    writeFileSync(join(root, ".gitattributes"), "* quality-class=text\n");
    appendFileSync(join(root, "base.go"), "// WIDGET-50 cites.\n");
    commitAll(root);
    const { status, output } = check(root);
    expect(status).toBe(2);
    expect(output).toContain("UNKNOWN: no file of HEAD has a quality class");
  },
  TIMEOUT
);

test(
  "an origin that names no Dispatch project cannot tell an issue key",
  () => {
    const root = fixture("projectless", bareOrigin);
    appendFileSync(join(root, "base.go"), "// WIDGET-51 cites.\n");
    commitAll(root);
    const { status, output } = check(root);
    expect(status).toBe(2);
    expect(output).toContain("UNKNOWN: no legion/<KEY>-<n> branch on origin");
  },
  TIMEOUT
);
