import { spawnSync } from "node:child_process";
import { parseArgs } from "node:util";

export const RELEASE_BOT = "release-bot[bot]";

export function changedPaths(base: string, head: string): string[] {
  const diff = spawnSync(
    "git",
    ["diff", "--name-only", "--no-renames", "-z", `${base}...${head}`],
    {
      encoding: "utf8",
    }
  );
  if (diff.status !== 0) throw new Error(`git diff failed: ${diff.stderr.trim()}`);
  return diff.stdout.split("\0").filter((path) => path !== "");
}

export function refusedPaths(paths: string[], author: string): string[] {
  if (author === RELEASE_BOT) return [];
  return paths.filter((path) => path.startsWith("releases/"));
}

if (import.meta.main) {
  const { values } = parseArgs({
    options: {
      base: { type: "string" },
      head: { type: "string" },
      author: { type: "string" },
    },
  });
  if (values.base === undefined || values.head === undefined || values.author === undefined) {
    console.error(
      "usage: bun src/check-release.ts --base <commit> --head <commit> --author <login>"
    );
    process.exit(2);
  }
  const refused = refusedPaths(changedPaths(values.base, values.head), values.author);
  for (const path of refused) console.error(`${path}: only ${RELEASE_BOT} may change releases/`);
  process.exit(refused.length === 0 ? 0 : 1);
}
