import { expect, test } from "bun:test";
import { chmod, mkdir, symlink, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";

import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary } from "@legion/test-fixtures/version-control-tools";

import { firstDifference } from "./same-code";

const SCRIPT = resolve(import.meta.dir, "same-code.ts");

// bun is read once, here, before any HOME of the test's own: a mise shim under such a HOME
// refuses to run.
const BUN = hostTool("bun") ?? process.execPath;

const scratch = temporaryDirectories("same-code");

// A scratch git repository of its own, with the git binary that git on PATH runs (gitPath) and an
// environment that reads none of the developer's or the pod's git configuration; the checker the
// test starts runs that same git, first on its PATH.
interface Repository {
  directory: string;
  gitPath: string;
  env: Record<string, string | undefined>;
}

async function repository(): Promise<Repository> {
  const directory = scratch();
  const gitPath = await gitBinary(directory);
  // The checker runs `git`, so a bin directory of the test's own, first on its PATH, holds the
  // git the test runs and nothing else.
  const bin = join(scratch(), "bin");
  await mkdir(bin);
  await symlink(gitPath, join(bin, "git"));
  const env = {
    ...process.env,
    ...versionControlEnvironment(scratch()),
    PATH: `${bin}:${process.env.PATH ?? ""}`,
    BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
    GIT_AUTHOR_NAME: "t",
    GIT_AUTHOR_EMAIL: "t@example.test",
    GIT_COMMITTER_NAME: "t",
    GIT_COMMITTER_EMAIL: "t@example.test",
  };
  const repo = { directory, gitPath, env };
  git(repo, "init", "-q");
  return repo;
}

function git(repo: Repository, ...args: string[]): string {
  const result = Bun.spawnSync(
    [repo.gitPath, "-c", "core.hooksPath=/dev/null", "-c", "commit.gpgsign=false", ...args],
    {
      cwd: repo.directory,
      env: repo.env,
    }
  );
  if (result.exitCode !== 0) throw new Error(`git ${args[0]}: ${result.stderr.toString()}`);
  return result.stdout.toString().trim();
}

async function commitFile(
  repo: Repository,
  name: string,
  contents: string | Uint8Array
): Promise<string> {
  await writeFile(join(repo.directory, name), contents);
  git(repo, "add", name);
  git(repo, "commit", "-q", "-m", "x");
  return git(repo, "rev-parse", "HEAD");
}

function sameCode(repo: Repository, from: string, to: string) {
  return Bun.spawnSync([BUN, SCRIPT, from, to], { cwd: repo.directory, env: repo.env });
}

const goBefore = `package demo

// Sum adds the numbers, each once.
func Sum(values []int) int {
	total := 0 // the running total
	/* every value
	   counts */
	for _, v := range values {
		total += v
	}
	return total
}
`;

const goCommentsRemoved = `package demo

func Sum(values []int) int {
	total := 0
	for _, v := range values {
		total += v
	}
	return total
}
`;

test("a Go pair that differs only in comments is the same code", () => {
  expect(firstDifference("sum.go", goBefore, goCommentsRemoved)).toBeNull();
});

test("a Go pair with one statement changed names that statement's line on each side", () => {
  const changed = goCommentsRemoved.replace("total += v", "total -= v");
  expect(firstDifference("sum.go", goBefore, changed)).toEqual({
    path: "sum.go",
    fromLine: 9,
    fromText: "total += v",
    toLine: 6,
    toText: "total -= v",
  });
});

test("a Go comment that ends a line still ends its statement", () => {
  const joined = goCommentsRemoved.replace("total := 0\n\tfor", "total := 0; for");
  expect(firstDifference("sum.go", goBefore, joined)).toBeNull();
  const unended = "package demo\nvar a = b /* x\n*/ + c\n";
  expect(firstDifference("a.go", unended, "package demo\nvar a = b + c\n")).not.toBeNull();
});

const tsBefore = `/** The label a person reads. */
export function label(count: number): string {
  // one form for one, another for the rest
  return count === 1 ? "one item" : \`\${count} items\`; /* plural */
}

export const view = (
  <div>
    {/* the heading */}
    <h1>{label(2)}</h1>
  </div>
);
`;

const tsCommentsRemoved = `export function label(count: number): string {
  return count === 1 ? "one item" : \`\${count} items\`;
}

export const view = (
  <div>
    <h1>{label(2)}</h1>
  </div>
);
`;

test("a TSX pair that differs only in comments, a JSX comment among them, is the same code", () => {
  expect(firstDifference("label.tsx", tsBefore, tsCommentsRemoved)).toBeNull();
});

test("a TSX pair with one statement changed names that statement's line on each side", () => {
  const changed = tsCommentsRemoved.replace('"one item"', '"1 item"');
  expect(firstDifference("label.tsx", tsBefore, changed)).toMatchObject({
    fromLine: 4,
    toLine: 2,
    // biome-ignore lint/suspicious/noTemplateCurlyInString: the expected text is TypeScript source that holds a template literal
    toText: 'return count === 1 ? "1 item" : `${count} items`;',
  });
});

test("a comment marker inside a string or a regular expression is code", () => {
  const before = 'const url = "http://example.test/#top"; // where\nconst re = /a\\/\\/b/;\n';
  expect(
    firstDifference(
      "u.ts",
      before,
      'const url = "http://example.test/#top";\nconst re = /a\\/\\/b/;\n'
    )
  ).toBeNull();
  expect(
    firstDifference(
      "u.ts",
      before,
      'const url = "http:"; // example.test/#top\nconst re = /a\\/\\/b/;\n'
    )
  ).not.toBeNull();
});

test("a shell or Starlark pair compares its lines without their # comments", () => {
  // biome-ignore lint/suspicious/noTemplateCurlyInString: the text is shell source, where ${#list} is an array's length
  const before = '# Builds it.\necho "a # b" ${#list} # say it\nx=1\n';
  // biome-ignore lint/suspicious/noTemplateCurlyInString: the text is shell source, where ${#list} is an array's length
  expect(firstDifference("run.sh", before, 'echo "a # b" ${#list}\nx=1\n')).toBeNull();
  // biome-ignore lint/suspicious/noTemplateCurlyInString: the text is shell source, where ${#list} is an array's length
  expect(firstDifference("run.sh", before, 'echo "a # b" ${#list}\nx=2\n')).toMatchObject({
    fromLine: 3,
    toLine: 2,
  });
});

// A comment the toolchain reads is code: removing or changing it changes what builds, what is
// embedded, which C is compiled, what type-checks or which interpreter runs the file. Text inside
// a heredoc or a string that only looks like a # comment is data.
const readByTheToolchain: [string, string, string, string][] = [
  [
    "a Go build constraint removed",
    "c.go",
    "//go:build linux\n\npackage a\n\nfunc F() {}\n",
    "package a\n\nfunc F() {}\n",
  ],
  [
    "a Go embed directive removed",
    "c.go",
    'package a\n\nimport _ "embed"\n\n//go:embed data.txt\nvar data string\n',
    'package a\n\nimport _ "embed"\n\nvar data string\n',
  ],
  [
    "a cgo preamble's C changed",
    "c.go",
    'package a\n\n// int two(void) { return 2; }\nimport "C"\n',
    'package a\n\n// int two(void) { return 3; }\nimport "C"\n',
  ],
  [
    "a TypeScript @ts-expect-error removed",
    "x.ts",
    '// @ts-expect-error the next line is wrong on purpose\nexport const n: number = "s";\n',
    'export const n: number = "s";\n',
  ],
  [
    "a shell script's interpreter line changed",
    "s.sh",
    "#!/usr/bin/env bash\necho hi\n",
    "#!/bin/sh\necho hi\n",
  ],
  [
    "a shell heredoc's data line removed",
    "s.sh",
    "cat <<EOF\n# kept in the output\nEOF\n",
    "cat <<EOF\nEOF\n",
  ],
  [
    "a line of a Starlark triple-quoted string removed",
    "BUILD.bazel",
    'genrule(\n    name = "g",\n    cmd = """\n# a line of the script\necho > $@\n""",\n)\n',
    'genrule(\n    name = "g",\n    cmd = """\necho > $@\n""",\n)\n',
  ],
  [
    "a # line of a YAML block scalar removed",
    "ci.yaml",
    "steps:\n  - run: |\n      # kept in the script\n      echo hi\n",
    "steps:\n  - run: |\n      echo hi\n",
  ],
  [
    "a Go //nolint removed",
    "c.go",
    "package a\n\nfunc F() {} //nolint:unused\n",
    "package a\n\nfunc F() {}\n",
  ],
  [
    "a Gazelle # keep removed",
    "BUILD.bazel",
    'go_library(\n    deps = [\n        "//a",  # keep\n    ],\n)\n',
    'go_library(\n    deps = [\n        "//a",\n    ],\n)\n',
  ],
  ["a Gazelle # gazelle: directive removed", "BUILD.bazel", "# gazelle:exclude testdata\n", ""],
  [
    "a # shellcheck directive removed",
    "s.sh",
    "# shellcheck disable=SC2086\necho $x\n",
    "echo $x\n",
  ],
  ["a Python coding declaration removed", "p.py", "# -*- coding: latin-1 -*-\nx = 1\n", "x = 1\n"],
  [
    "a Gazelle # keep: with its reason removed",
    "BUILD.bazel",
    'go_library(\n    deps = [\n        "//a",  # keep: the generator cannot see it\n    ],\n)\n',
    'go_library(\n    deps = [\n        "//a",\n    ],\n)\n',
  ],
  ["a Python # noqa removed", "p.py", "import os  # noqa: F401\n", "import os\n"],
  ["a Python # type: ignore removed", "p.py", "x: int = 'a'  # type: ignore\n", "x: int = 'a'\n"],
  ["a Python # NOQA removed", "p.py", "import os  # NOQA\n", "import os\n"],
  [
    "a Python # noqa after another comment removed",
    "p.py",
    "import os  # the API  # noqa: F401\n",
    "import os  # the API\n",
  ],
  [
    "a Python # pyright: ignore removed",
    "p.py",
    "x: int = 'a'  # pyright: ignore[reportAssignmentType]\n",
    "x: int = 'a'\n",
  ],
  ["a Python # flake8: noqa removed", "p.py", "# flake8: noqa\nimport os\n", "import os\n"],
  ["a Python # ruff: noqa removed", "p.py", "# ruff: noqa: F401\nimport os\n", "import os\n"],
  ["a Python # pyright: strict removed", "p.py", "# pyright: strict\nx = 1\n", "x = 1\n"],
  [
    "a stub's # type: ignore removed",
    "p.pyi",
    "def f() -> int: ...  # type: ignore\n",
    "def f() -> int: ...\n",
  ],
  [
    "a TSX {/* @ts-expect-error */} removed",
    "x.tsx",
    "export const a = (\n  <div>\n    {/* @ts-expect-error a wrong prop */}\n    <span wrong />\n  </div>\n);\n",
    "export const a = (\n  <div>\n    <span wrong />\n  </div>\n);\n",
  ],
  ["a Markdown hard break's trailing spaces removed", "README.md", "one  \ntwo\n", "one\ntwo\n"],
];

for (const [name, path, before, after] of readByTheToolchain) {
  test(`${name} is a difference`, () => {
    expect(firstDifference(path, before, after)).not.toBeNull();
  });
}

// The control: beside each of those, a comment that no tool reads is still only a comment.
const onlyComments: [string, string, string, string][] = [
  [
    "a Go comment above an import of another package",
    "c.go",
    'package a\n\n// Fmt prints.\nimport "fmt"\n',
    'package a\n\nimport "fmt"\n',
  ],
  [
    'a Go comment that a blank line parts from import "C"',
    "c.go",
    'package a\n\n// Not C.\n\nimport "C"\n',
    'package a\n\nimport "C"\n',
  ],
  [
    "a TypeScript comment that is no directive",
    "x.ts",
    "// says n\nexport const n = 1;\n",
    "export const n = 1;\n",
  ],
  [
    "a shell comment after a heredoc ends",
    "s.sh",
    "cat <<EOF\nx\nEOF\n# done\n",
    "cat <<EOF\nx\nEOF\n",
  ],
  [
    "a Starlark comment after a triple-quoted string closes",
    "BUILD.bazel",
    'x = """\na\n"""\n# done\n',
    'x = """\na\n"""\n',
  ],
  [
    "a YAML comment after a block scalar ends",
    "ci.yaml",
    "a: |\n  x\n# done\nb: 1\n",
    "a: |\n  x\nb: 1\n",
  ],
  [
    "a Go comment that names nolint in its words",
    "c.go",
    "package a\n\n// F is never nolint.\nfunc F() {}\n",
    "package a\n\nfunc F() {}\n",
  ],
  [
    "a Bazel comment that says keep in its words",
    "BUILD.bazel",
    'go_library(\n    deps = [\n        "//a",  # we keep this one\n    ],\n)\n',
    'go_library(\n    deps = [\n        "//a",\n    ],\n)\n',
  ],
  [
    "a Bazel comment that starts with keep",
    "BUILD.bazel",
    'go_library(\n    deps = [\n        "//a",  # keep it beside b\n    ],\n)\n',
    'go_library(\n    deps = [\n        "//a",\n    ],\n)\n',
  ],
  ["a YAML comment that starts with keep", "ci.yaml", "# keep the job short\nx: 1\n", "x: 1\n"],
  [
    "a YAML comment that says shellcheck",
    "ci.yaml",
    "# shellcheck runs in its own job\nx: 1\n",
    "x: 1\n",
  ],
  [
    "a Python comment naming coding past the second line",
    "p.py",
    "x = 1\ny = 2\n# coding: latin-1\n",
    "x = 1\ny = 2\n",
  ],
  [
    "a stub's comment that no tool reads",
    "p.pyi",
    "# Stubs for p.\ndef f() -> int: ...\n",
    "def f() -> int: ...\n",
  ],
  [
    "a Python comment that names noqa in its words",
    "p.py",
    "import os  # see the noqa docs\n",
    "import os\n",
  ],
  [
    "a Python comment that names flake8 and pyright in its words",
    "p.py",
    "x = 1  # flake8 and pyright read this file\n",
    "x = 1\n",
  ],
];

for (const [name, path, before, after] of onlyComments) {
  test(`${name} is only a comment`, () => {
    expect(firstDifference(path, before, after)).toBeNull();
  });
}

test("the command prints same for two commits that differ only in comments, and the first difference otherwise", async () => {
  const repo = await repository();
  const first = await commitFile(repo, "sum.go", goBefore);
  const second = await commitFile(repo, "sum.go", goCommentsRemoved);
  const third = await commitFile(
    repo,
    "sum.go",
    goCommentsRemoved.replace("total += v", "total -= v")
  );

  const same = sameCode(repo, first, second);
  expect([same.exitCode, same.stdout.toString()]).toEqual([0, "same\n"]);

  const differs = sameCode(repo, second, third);
  expect(differs.exitCode).toBe(1);
  expect(differs.stdout.toString()).toBe(
    `sum.go differs:\n  ${second}:6: total += v\n  ${third}:6: total -= v\n`
  );
}, 60_000);

test("the command names a change of a file's mode alone as a difference", async () => {
  const repo = await repository();
  git(repo, "config", "core.fileMode", "true");
  const runnable = await commitFile(repo, "sum.go", goBefore);
  await chmod(join(repo.directory, "sum.go"), 0o755);
  git(repo, "add", "sum.go");
  git(repo, "commit", "-q", "-m", "x");
  const changed = git(repo, "rev-parse", "HEAD");

  const differs = sameCode(repo, runnable, changed);
  expect([differs.exitCode, differs.stdout.toString()]).toEqual([
    1,
    `sum.go changes mode from 100644 to 100755 between ${runnable} and ${changed}\n`,
  ]);
}, 60_000);

test("the command compares a file that is not UTF-8 text byte for byte", async () => {
  const repo = await repository();
  const first = await commitFile(repo, "blob.bin", new Uint8Array([0x61, 0xff, 0x62]));
  const second = await commitFile(repo, "blob.bin", new Uint8Array([0x61, 0xfe, 0x62]));

  const differs = sameCode(repo, first, second);
  expect([differs.exitCode, differs.stdout.toString()]).toEqual([
    1,
    `blob.bin is not UTF-8 text, and its bytes differ between ${first} and ${second}\n`,
  ]);
}, 60_000);
