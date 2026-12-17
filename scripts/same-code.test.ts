import { afterEach, expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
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
