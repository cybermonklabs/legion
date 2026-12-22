import { expect } from "bun:test";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";

export async function withRoleRun(
  name: "own-work-independent" | "own-pod" | "controller-list",
  fixture: unknown,
  run: (tools: {
    put: (path: string, contents: unknown) => Promise<void>;
    invoke: () => { exitCode: number | null; stdout: string; stderr: string };
  }) => Promise<void>
): Promise<void> {
  const root = await mkdtemp(join(tmpdir(), "staging-role-evidence-"));
  try {
    const runDir = join(root, "run");
    await mkdir(runDir, { mode: 0o700 });
    const fixturePath = join(root, "authorized-fixture.json");
    await writeFile(fixturePath, JSON.stringify(fixture), { mode: 0o600 });
    await run({
      put: async (path, contents) => {
        const file = join(runDir, path);
        await mkdir(dirname(file), { recursive: true, mode: 0o700 });
        await writeFile(file, typeof contents === "string" ? contents : JSON.stringify(contents), {
          mode: 0o600,
        });
      },
      invoke: () => {
        const result = Bun.spawnSync(
          [
            process.execPath,
            join(import.meta.dir, "staging-role-evidence.ts"),
            "--run-dir",
            runDir,
            "--case",
            name,
            "--fixture",
            fixturePath,
          ],
          { cwd: root, env: { PATH: "", HOME: root }, stdout: "pipe", stderr: "pipe" }
        );
        return {
          exitCode: result.exitCode,
          stdout: result.stdout.toString(),
          stderr: result.stderr.toString(),
        };
      },
    });
  } finally {
    await rm(root, { recursive: true, force: true });
  }
}

export function expectReceipt(
  result: { exitCode: number | null; stdout: string; stderr: string },
  receipt: object
): void {
  expect({ exitCode: result.exitCode, stderr: result.stderr }).toEqual({ exitCode: 0, stderr: "" });
  expect(JSON.parse(result.stdout)).toMatchObject(receipt);
}

export function expectRefusal(
  result: { exitCode: number | null; stdout: string; stderr: string },
  reason: string
): void {
  expect(result.exitCode).not.toBe(0);
  expect(result.stdout).toBe("");
  expect(result.stderr).toContain(reason);
}

export function jsonLines(rows: readonly unknown[]): string {
  return `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`;
}
