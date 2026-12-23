import { readFileSync } from "node:fs";
import { join, posix } from "node:path";

import { isParsed, parsedImports, type WrittenImport, writtenImports } from "./imports";

const dispatch = "packages/dispatch/";
const harness = `${dispatch}e2e`;
const relative = /^\.\.?(?:\/|$)/;

function resolvesIntoHarness(directory: string, specifier: string): boolean {
  const target = posix.join(directory, specifier);
  return target === harness || target.startsWith(`${harness}/`);
}

function readsText(path: string): boolean {
  return !path.endsWith(".md") && !path.endsWith(".mdx");
}

export function checkDispatchHarnessImports(path: string, bytes: Buffer): WrittenImport[] {
  if (path.startsWith(dispatch) || (!isParsed(path) && !readsText(path))) return [];
  const textRead = readsText(path) && !bytes.subarray(0, 8000).includes(0);
  if (!isParsed(path) && !textRead) return [];
  const text = bytes.toString("utf8");
  const parsed = parsedImports(path, text);
  const directory = posix.dirname(path);
  const hits = parsed.filter(
    ({ specifier }) => relative.test(specifier) && resolvesIntoHarness(directory, specifier)
  );
  if (!textRead) return hits;

  const read = new Set(parsed.map(({ specifier }) => specifier));
  for (const found of writtenImports(text)) {
    if (read.has(found.specifier) || !relative.test(found.specifier)) continue;
    // An embedded command can run from the repository root or an intermediate directory.
    for (let cwd = directory; ; cwd = posix.dirname(cwd)) {
      if (resolvesIntoHarness(cwd, found.specifier)) {
        hits.push(found);
        break;
      }
      if (cwd === ".") break;
    }
  }
  return hits;
}

export async function scanDispatchHarnessImports(root: string): Promise<string[]> {
  const child = Bun.spawn(["git", "ls-files", "-z", "-s"], {
    cwd: root,
    env: {
      PATH: process.env.PATH ?? "",
      GIT_CONFIG_GLOBAL: "/dev/null",
      GIT_CONFIG_NOSYSTEM: "1",
    },
    stdout: "pipe",
    stderr: "pipe",
  });
  const [entries, stderr, status] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  if (status !== 0) throw new Error(`git ls-files exited ${status}: ${stderr.trim()}`);

  const hits: string[] = [];
  let filesRead = 0;
  for (const entry of entries.split("\0")) {
    if (!(entry.startsWith("100644 ") || entry.startsWith("100755 "))) continue;
    const path = entry.slice(entry.indexOf("\t") + 1);
    if (path.startsWith(dispatch) || (!readsText(path) && !isParsed(path))) continue;
    filesRead++;
    for (const { line, form, specifier } of checkDispatchHarnessImports(
      path,
      readFileSync(join(root, path))
    )) {
      hits.push(`${path}:${line}: relative import into ${harness}: ${form} "${specifier}"`);
    }
  }
  if (filesRead === 0) {
    throw new Error("git ls-files found no files to scan for Dispatch harness imports");
  }
  return hits;
}
