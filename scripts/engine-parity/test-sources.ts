import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { parseArgs } from "node:util";

export function testSources(root: string, sources: string, base?: string): string[] {
  const paths = readFileSync(sources, "utf8")
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line !== "" && !line.startsWith("#"));
  if (base) {
    const changed = execFileSync(
      "git",
      ["-C", root, "diff", "--no-renames", "--name-only", "--diff-filter=MD", base, "HEAD", "--"],
      { encoding: "utf8" }
    );
    for (const path of changed.trimEnd().split("\n")) {
      if (
        /(?:_test\.go|\.(?:test|spec|e2e)\.[cm]?[jt]sx?)$/.test(path) ||
        /(?:^|\/)(?:__tests__|tests|e2e|testdata|fixtures)\/.*\.(?:[cm]?[jt]sx?|json)$/.test(path)
      )
        paths.push(path);
    }
  }
  return [...new Set(paths)].sort();
}

if (import.meta.main) {
  const { values } = parseArgs({
    options: { root: { type: "string" }, sources: { type: "string" }, base: { type: "string" } },
  });
  if (!values.root || !values.sources || !values.base) {
    console.error(
      "usage: bun test-sources.ts --root <repository> --sources <patterns> --base <revision>"
    );
    process.exit(2);
  }
  console.log(testSources(values.root, values.sources, values.base).join("\n"));
}
