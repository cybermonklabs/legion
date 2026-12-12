// Prints the exact immutable comparison commits the checker reads, once each. CI fetches these
// after selecting the landing base, without downloading the rest of the repository's history.
import { resolve } from "node:path";
import { parseArgs } from "node:util";
import { formatProblems } from "./problems";
import { readSameOutput } from "./sameoutput";
import { scanFiles } from "./scan";

export function comparisonSources(root: string): string[] {
  const { metadata, problems } = readSameOutput(root, scanFiles(root));
  if (problems.length > 0) throw new Error(formatProblems(problems));
  return [...new Set(metadata.map((document) => document.merge_base))].sort();
}

if (import.meta.main) {
  const { values } = parseArgs({
    args: process.argv.slice(2),
    options: { root: { type: "string" } },
    strict: true,
  });
  const root = resolve(values.root ?? resolve(import.meta.dir, "../.."));
  const commits = comparisonSources(root);
  if (commits.length > 0) console.log(commits.join("\n"));
}
