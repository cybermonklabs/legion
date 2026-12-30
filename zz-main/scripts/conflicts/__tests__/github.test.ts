import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

const updated = [
  { number: 30, headRefName: "legion/C" },
  { number: 10, headRefName: "legion/A" },
];
const open = [
  { number: 20, headRefName: "legion/B" },
  { number: 30, headRefName: "legion/C" },
  { number: 5, headRefName: "other" },
];
const cases = [
  {
    name: "takes each pull request once in number order",
    updated,
    open,
    expected: [open[2], updated[1], open[0], updated[0]],
  },
  {
    name: "returns no pull requests when both queries are empty",
    updated: [],
    open: [],
    expected: [],
  },
];

test.each(cases)("$name", async (row) => {
  const tools = await mkdtemp(join(tmpdir(), "conflicts-collector-"));
  try {
    await writeFile(
      join(tools, "gh"),
      `#!/bin/sh
[ "$1 $2 $3 $4 $5" = 'pr list --repo fixture/repo --state' ] || exit 2
case "$6" in
  all) [ "$7 $8" = '--search updated:>=2026-10-20T00:00:00Z' ] || exit 2
       printf '%s\\n' "$CONFLICTS_TEST_UPDATED" ;;
  open) [ "$7" = '--limit' ] || exit 2
        printf '%s\\n' "$CONFLICTS_TEST_OPEN" ;;
  *) exit 2 ;;
esac
`,
      { mode: 0o755 }
    );
    const module = new URL("../github.ts", import.meta.url).href;
    const proc = Bun.spawn(
      [
        process.execPath,
        "-e",
        `import { listPullRequests } from ${JSON.stringify(module)};
console.log(JSON.stringify(await listPullRequests("fixture/repo", "2026-10-20T00:00:00Z")));`,
      ],
      {
        env: {
          ...process.env,
          PATH: `${tools}:${process.env.PATH ?? ""}`,
          CONFLICTS_TEST_UPDATED: JSON.stringify(row.updated),
          CONFLICTS_TEST_OPEN: JSON.stringify(row.open),
        },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const [status, stdout, stderr] = await Promise.all([
      proc.exited,
      new Response(proc.stdout).text(),
      new Response(proc.stderr).text(),
    ]);
    if (status !== 0) throw new Error(`collector exited ${status}: ${stderr.trim()}`);
    expect(JSON.parse(stdout)).toEqual(row.expected);
  } finally {
    await rm(tools, { recursive: true, force: true });
  }
});
