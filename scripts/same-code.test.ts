import { afterEach, expect, test } from "bun:test";
import { chmod, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";

import { firstDifference } from "./same-code";

const SCRIPT = resolve(import.meta.dir, "same-code.ts");

const scratchDirectories: string[] = [];

afterEach(async () => {
  await Promise.all(
    scratchDirectories.splice(0).map((directory) => rm(directory, { recursive: true, force: true }))
  );
});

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
  const before = '# Builds it.\necho "a # b" ${#list} # say it\nx=1\n';
  expect(firstDifference("run.sh", before, 'echo "a # b" ${#list}\nx=1\n')).toBeNull();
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
    "a Python comment naming coding past the second line",
    "p.py",
    "x = 1\ny = 2\n# coding: latin-1\n",
    "x = 1\ny = 2\n",
  ],
];

for (const [name, path, before, after] of onlyComments) {
  test(`${name} is only a comment`, () => {
    expect(firstDifference(path, before, after)).toBeNull();
  });
}

function git(directory: string, ...args: string[]): string {
  const result = Bun.spawnSync(
    ["git", "-c", "core.hooksPath=/dev/null", "-c", "commit.gpgsign=false", ...args],
    {
      cwd: directory,
      env: {
        ...process.env,
        GIT_AUTHOR_NAME: "t",
        GIT_AUTHOR_EMAIL: "t@example.test",
        GIT_COMMITTER_NAME: "t",
        GIT_COMMITTER_EMAIL: "t@example.test",
      },
    }
  );
  if (result.exitCode !== 0) throw new Error(`git ${args[0]}: ${result.stderr.toString()}`);
  return result.stdout.toString().trim();
}

async function commit(directory: string, text: string): Promise<string> {
  await writeFile(join(directory, "sum.go"), text);
  git(directory, "add", "sum.go");
  git(directory, "commit", "-q", "-m", "x");
  return git(directory, "rev-parse", "HEAD");
}

test("the command prints same for two commits that differ only in comments, and the first difference otherwise", async () => {
  const directory = await mkdtemp(join(tmpdir(), "same-code-"));
  scratchDirectories.push(directory);
  git(directory, "init", "-q");
  const first = await commit(directory, goBefore);
  const second = await commit(directory, goCommentsRemoved);
  const third = await commit(directory, goCommentsRemoved.replace("total += v", "total -= v"));

  const same = Bun.spawnSync(["bun", SCRIPT, first, second], { cwd: directory });
  expect([same.exitCode, same.stdout.toString()]).toEqual([0, "same\n"]);

  const differs = Bun.spawnSync(["bun", SCRIPT, second, third], { cwd: directory });
  expect(differs.exitCode).toBe(1);
  expect(differs.stdout.toString()).toBe(
    `sum.go differs:\n  ${second}:6: total += v\n  ${third}:6: total -= v\n`
  );
}, 60_000);

test("the command names a change of a file's mode alone as a difference", async () => {
  const directory = await mkdtemp(join(tmpdir(), "same-code-"));
  scratchDirectories.push(directory);
  git(directory, "init", "-q");
  git(directory, "config", "core.fileMode", "true");
  const runnable = await commit(directory, goBefore);
  await chmod(join(directory, "sum.go"), 0o755);
  git(directory, "add", "sum.go");
  git(directory, "commit", "-q", "-m", "x");
  const changed = git(directory, "rev-parse", "HEAD");

  const differs = Bun.spawnSync(["bun", SCRIPT, runnable, changed], { cwd: directory });
  expect([differs.exitCode, differs.stdout.toString()]).toEqual([
    1,
    `sum.go changes mode from 100644 to 100755 between ${runnable} and ${changed}\n`,
  ]);
}, 60_000);

test("the command compares a file that is not UTF-8 text byte for byte", async () => {
  const directory = await mkdtemp(join(tmpdir(), "same-code-"));
  scratchDirectories.push(directory);
  git(directory, "init", "-q");
  const write = async (bytes: number[]) => {
    await writeFile(join(directory, "blob.bin"), new Uint8Array(bytes));
    git(directory, "add", "blob.bin");
    git(directory, "commit", "-q", "-m", "x");
    return git(directory, "rev-parse", "HEAD");
  };
  const first = await write([0x61, 0xff, 0x62]);
  const second = await write([0x61, 0xfe, 0x62]);

  const differs = Bun.spawnSync(["bun", SCRIPT, first, second], { cwd: directory });
  expect([differs.exitCode, differs.stdout.toString()]).toEqual([
    1,
    `blob.bin is not UTF-8 text, and its bytes differ between ${first} and ${second}\n`,
  ]);
}, 60_000);
