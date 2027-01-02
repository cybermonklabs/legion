import { afterAll, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";

const roots: string[] = [];
afterAll(() => {
  for (const root of roots) rmSync(root, { recursive: true, force: true });
});

test("the bun command records the git blob of the script that it runs, and no script for a word that names no file", async () => {
  const root = mkdtempSync(path.join(tmpdir(), "command-client-"));
  roots.push(root);
  const run = path.join(root, "run");
  const commands = path.join(root, "commands");
  const work = path.join(root, "work");
  for (const dir of [run, commands, work]) mkdirSync(dir);
  const service = Bun.spawn(
    [process.execPath, path.join(import.meta.dir, "gh-service.ts"), run, commands],
    { stdout: "pipe", stderr: "pipe" }
  );
  try {
    const reader = service.stdout.getReader();
    let seen = "";
    while (!seen.includes("listening on ")) {
      const { value, done } = await reader.read();
      if (done) throw new Error(`gh-service.ts exited before it listened: ${seen}`);
      seen += new TextDecoder().decode(value);
    }
    const bun = path.join(commands, "bun");
    writeFileSync(path.join(work, "greet.ts"), 'console.log("Hello, " + Bun.argv[2] + "!");\n');
    const greeted = Bun.spawnSync([bun, "greet.ts", "Ada"], { cwd: work });
    expect(greeted.stdout.toString()).toBe("Hello, Ada!\n");
    expect(Bun.spawnSync([bun, "-e", "process.exit(3)"], { cwd: work }).exitCode).toBe(3);
    const blob = Bun.spawnSync(["git", "hash-object", "greet.ts"], { cwd: work })
      .stdout.toString()
      .trim();
    const records = readFileSync(path.join(run, "calls.jsonl"), "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(records).toEqual([
      {
        as: "bun",
        at: expect.any(String),
        argv: ["greet.ts", "Ada"],
        exit: 0,
        script: { path: "greet.ts", blob },
      },
      { as: "bun", at: expect.any(String), argv: ["-e", "process.exit(3)"], exit: 3 },
    ]);
  } finally {
    service.kill();
    await service.exited;
  }
}, 30_000);
