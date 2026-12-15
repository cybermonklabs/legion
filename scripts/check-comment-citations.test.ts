import { afterAll, expect, test } from "bun:test";
import {
  appendFileSync,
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

afterAll(() => rmSync(work, { recursive: true, force: true }));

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

// An origin whose legion/ branches name the projects WIDGET and ACME, and one that names none.
const origin = repository("origin");
git(origin, "branch", "legion/WIDGET-1");
git(origin, "branch", "legion/ACME-1");
const bareOrigin = repository("bare-origin");

/** A repository whose first commit holds this repository's .gitattributes and base.go, whose one
 *  comment cites WIDGET-2. */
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

function write(root: string, path: string, text: string) {
  mkdirSync(dirname(join(root, path)), { recursive: true });
  writeFileSync(join(root, path), text);
}

function commitAll(root: string) {
  git(root, "add", "-A");
  git(root, "commit", "-q", "-m", "change");
}

function check(root: string) {
  const result = Bun.spawnSync(["bun", SCRIPT, "HEAD^", "HEAD"], { cwd: root, env });
  return { status: result.exitCode, output: result.stdout.toString() + result.stderr.toString() };
}

test("a comment line the change adds fails when it cites an issue or a pull request", () => {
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
  write(
    root,
    "widget.ts",
    [
      // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture's TypeScript source
      'const name = `${"a"}` // the template ends before WIDGET-13',
      "/** Read by the dashboard since sjawhar/legion#999. */",
      "export const widget = name;",
      "",
    ].join("\n")
  );
  write(root, "run.sh", "#!/usr/bin/env bash\n# WIDGET-15 needs this flag.\necho hi # see #5678\n");
  commitAll(root);
  const { status, output } = check(root);
  expect(status).toBe(1);
  const rows = output.split("\n");
  for (const line of [
    "base.go:6: cites WIDGET-12:",
    "base.go:8: cites cybermonklabs/legion#4321:",
    "base.go:11: cites #1234:",
    "base.go:14: cites dispatch://OTHER-7:",
    "widget.ts:1: cites WIDGET-13:",
    "widget.ts:2: cites sjawhar/legion#999:",
    "run.sh:2: cites WIDGET-15:",
    "run.sh:3: cites #5678:",
    "::error file=base.go,line=6::",
  ]) {
    expect(rows.filter((row) => row.startsWith(line))).toHaveLength(1);
  }
  expect(rows.filter((row) => row.startsWith("base.go:3:"))).toHaveLength(0);
  expect(output).toContain("check-comment-citations: 8 of ");
});

test("a change passes when its comments cite nothing and its keys and numbers are no comment", () => {
  const root = fixture("clean");
  appendFileSync(
    join(root, "base.go"),
    [
      "",
      "// Clean holds a reason a reader could undo: golang/go#12345 still drops the deadline.",
      "func Clean() string {",
      '\ta := "WIDGET-20 // #2000"',
      "\tb := `// WIDGET-21`",
      "\tc := '/'",
      "\t// UTF-8 and SHA-256 are no issue, nor is the placeholder ACME-3.",
      "\treturn a + b + string(c)",
      "}",
      "",
    ].join("\n")
  );
  write(
    root,
    "clean.ts",
    [
      'const key = "#1234";',
      // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture's TypeScript source
      'const text = `${key} // WIDGET-22 ${"}"} still a string`;',
      "// The template above closes before this comment.",
      "export const clean = text;",
      "",
    ].join("\n")
  );
  write(
    root,
    "clean.sh",
    [
      "#!/usr/bin/env bash",
      `echo "# WIDGET-23" '# #3000'`,
      "count=$#",
      'args=("$@")',
      // biome-ignore lint/suspicious/noTemplateCurlyInString: the fixture's shell source
      'echo "${#args[@]}" "$count" x#WIDGET-24',
      "cat <<'TEXT'",
      "# WIDGET-25 is the here-document's text",
      "TEXT",
      "# A comment that names no issue.",
      "",
    ].join("\n")
  );
  commitAll(root);
  const { status, output } = check(root);
  expect(status).toBe(0);
  expect(output).toMatch(/^check-comment-citations: 0 of [1-9][0-9]* added comment lines/m);
});

test("an added line that reads as a diff header is the file's own line", () => {
  const root = fixture("lookalike");
  const lines = [
    "#!/usr/bin/env bash",
    "cat <<'TEXT'",
    "first",
    "TEXT",
    "echo one",
    "echo two",
    "",
  ];
  write(root, "lookalike.sh", lines.join("\n"));
  commitAll(root);
  lines.splice(3, 0, "++ b/nowhere.sh");
  lines.splice(lines.length - 1, 0, "# WIDGET-26 asked for this.");
  write(root, "lookalike.sh", lines.join("\n"));
  commitAll(root);
  const { status, output } = check(root);
  expect(status).toBe(1);
  expect(output).toContain("lookalike.sh:8: cites WIDGET-26:");
});

test("a citation the change adds in a path where it is data passes, and fails outside it", () => {
  const root = fixture("excepted");
  write(
    root,
    "pkg/testdata/fixture.go",
    "package testdata\n\n// WIDGET-30 is the fixture issue.\n"
  );
  write(root, "docs/plans/plan.sh", "#!/usr/bin/env bash\n# WIDGET-31 ran this.\n");
  write(root, "docs/solutions/note.go", "package solutions\n\n// #3100 merged it.\n");
  write(
    root,
    "packages/daemon/.changes/unreleased/pr1-Fixed-20260102-030405.yaml",
    "kind: Fixed\nbody: Fixed.\ncustom:\n    Issue: WIDGET-32\n"
  );
  commitAll(root);
  expect(check(root).status).toBe(0);
  git(root, "mv", "pkg/testdata/fixture.go", "pkg/fixture.go");
  commitAll(root);
  const moved = check(root);
  expect(moved.status).toBe(1);
  expect(moved.output).toContain("pkg/fixture.go:3: cites WIDGET-30:");
});

test("a renamed file brings its comments with it", () => {
  const root = fixture("renamed");
  git(root, "mv", "base.go", "moved.go");
  commitAll(root);
  expect(check(root).status).toBe(0);
});

test("a change with no file of a class the check reads cannot be judged", () => {
  const root = fixture("classless");
  writeFileSync(join(root, ".gitattributes"), "* quality-class=text\n");
  appendFileSync(join(root, "base.go"), "// WIDGET-40 cites.\n");
  commitAll(root);
  const { status, output } = check(root);
  expect(status).toBe(2);
  expect(output).toContain("UNKNOWN: no file of HEAD has a quality class");
});

test("an origin that names no Dispatch project cannot tell an issue key", () => {
  const root = fixture("projectless", bareOrigin);
  appendFileSync(join(root, "base.go"), "// WIDGET-41 cites.\n");
  commitAll(root);
  const { status, output } = check(root);
  expect(status).toBe(2);
  expect(output).toContain("UNKNOWN: no legion/<KEY>-<n> branch on origin");
});
