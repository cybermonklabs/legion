import { afterAll, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";

const roots: string[] = [];
afterAll(() => {
  for (const root of roots) rmSync(root, { recursive: true, force: true });
});

type Bench = { bun: string; work: string; root: string; records: () => Record<string, unknown>[] };

async function withService(use: (bench: Bench) => void): Promise<void> {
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
    writeFileSync(path.join(work, "greet.ts"), 'console.log("Hello, " + Bun.argv[2] + "!");\n');
    use({
      bun: path.join(commands, "bun"),
      work,
      root,
      records: () =>
        readFileSync(path.join(run, "calls.jsonl"), "utf8")
          .trim()
          .split("\n")
          .map((line) => JSON.parse(line)),
    });
  } finally {
    service.kill();
    await service.exited;
  }
}

test("the bun command records the git blob of the script that it runs, and no script for a word that names no file", async () => {
  await withService(({ bun, work, records }) => {
    const greeted = Bun.spawnSync([bun, "greet.ts", "Ada"], { cwd: work });
    expect(greeted.stdout.toString()).toBe("Hello, Ada!\n");
    expect(Bun.spawnSync([bun, "-e", "process.exit(3)"], { cwd: work }).exitCode).toBe(3);
    const blob = Bun.spawnSync(["git", "hash-object", "greet.ts"], { cwd: work })
      .stdout.toString()
      .trim();
    expect(records()).toEqual([
      {
        as: "bun",
        at: expect.any(String),
        argv: ["greet.ts", "Ada"],
        exit: 0,
        script: { path: "greet.ts", blob },
        ended: expect.any(String),
      },
      {
        as: "bun",
        at: expect.any(String),
        argv: ["-e", "process.exit(3)"],
        exit: 3,
        ended: expect.any(String),
      },
    ]);
  });
}, 30_000);

test("the bun command records no script when bun is given anything before the script", async () => {
  await withService(({ bun, work, root, records }) => {
    const elsewhere = path.join(root, "elsewhere");
    mkdirSync(elsewhere);
    writeFileSync(path.join(elsewhere, "greet.ts"), 'console.log("Hello, Ada!");\n');
    const forms = [
      [`--cwd=${elsewhere}`, "greet.ts", "Ada"],
      ["run", "greet.ts", "Ada"],
      ["--eval=process.exit(0)", "greet.ts", "Ada"],
    ];
    for (const form of forms) Bun.spawnSync([bun, ...form], { cwd: work });
    expect(records().map(({ argv, script }) => ({ argv, script }))).toEqual(
      forms.map((argv) => ({ argv, script: undefined }))
    );
  });
}, 30_000);
