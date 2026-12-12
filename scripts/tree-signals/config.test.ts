import { expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

async function run(configPath?: string) {
  const env = { ...process.env };
  if (configPath === undefined) delete env.TREE_SIGNALS_CONFIG;
  else env.TREE_SIGNALS_CONFIG = configPath;
  const dir = mkdtempSync(join(tmpdir(), "tree-signals-cli-"));
  try {
    const proc = Bun.spawn([process.execPath, "scripts/tree-signals/cli.ts", "--all", "--db", join(dir, "store.db")], { env, stdout: "pipe", stderr: "pipe" });
    const [stdout, stderr, code] = await Promise.all([new Response(proc.stdout).text(), new Response(proc.stderr).text(), proc.exited]);
    return { stdout, stderr, code };
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

test("an unset configuration is refused with the variable name", async () => {
  const result = await run();
  expect(result.code).not.toBe(0);
  expect(result.stderr).toContain("TREE_SIGNALS_CONFIG");
});

test("an unreadable configuration is refused with the variable name", async () => {
  const result = await run(join(tmpdir(), "tree-signals-file-that-does-not-exist", "config.json"));
  expect(result.code).not.toBe(0);
  expect(result.stderr).toContain("TREE_SIGNALS_CONFIG");
});

test("the CLI uses the supplied configuration", async () => {
  const dir = mkdtempSync(join(tmpdir(), "tree-signals-config-"));
  try {
    const file = join(dir, "config.json");
    writeFileSync(file, JSON.stringify({ roots: ["TEST-1"], repos: ["example/repo"], defaultBranches: { "example/repo": "main" }, pointsPerHour: 300, checkPoints: 150, dispatchWeb: "https://dispatch.example/issues" }));
    const result = await run(file);
    expect(result.stderr).not.toContain("TREE_SIGNALS_CONFIG");
    expect(result.stdout).toContain("TEST-1");
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
