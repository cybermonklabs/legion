import { expect, test } from "bun:test";
import { readRepositoryArchitecture } from "../../../skills/owner-proxy/scripts/lib/judge-architecture.ts";

const repo = "example/repo";
const checkout = "/fixture/repo";
const revision = "a".repeat(40);
const cutoff = "2026-05-15T12:00:00.000Z";

function git(files: Record<string, string>) {
  return async (args: string[]) => {
    const command = args.join(" ");
    if (command === "remote get-url origin") return `https://github.com/${repo}.git\n`;
    if (command === `rev-list -1 --before=${cutoff} HEAD`) return `${revision}\n`;
    if (command === `ls-tree -r -z --name-only ${revision}`)
      return [...Object.keys(files), "README.md"].join("\0") + "\0";
    if (command.startsWith(`show ${revision}:`)) {
      const path = command.slice(`show ${revision}:`.length);
      if (Object.hasOwn(files, path)) return files[path];
    }
    throw new Error(`Unexpected repository read ${command}`);
  };
}

test("fallback architecture reads the root and all component files at the selected commit", async () => {
  const root = "# Architecture\n\nKeep the production queue.\n";
  const component = "# Processor\n\nUse the rollback drill.\n";
  expect(await readRepositoryArchitecture({ repo, checkout, cutoff }, git({
    "ARCHITECTURE.md": root,
    "packages/processor/ARCHITECTURE.md": component,
  }))).toEqual([
    { source: `https://github.com/example/repo/blob/${revision}/ARCHITECTURE.md`, text: root },
    { source: `https://github.com/example/repo/blob/${revision}/packages/processor/ARCHITECTURE.md`, text: component },
  ]);
  expect(await readRepositoryArchitecture({ repo, checkout, cutoff }, git({}))).toEqual([]);
});

test("a failed architecture enumeration stays a failed read", async () => {
  await expect(readRepositoryArchitecture({ repo, checkout, cutoff }, async (args) => {
    if (args[0] === "ls-tree") throw new Error("Tree unreachable");
    return git({})(args);
  })).rejects.toThrow("Tree unreachable");
});
