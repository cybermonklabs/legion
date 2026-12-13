import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const source = readFileSync(join(import.meta.dir, "compare.ts"), "utf8");
const scratch = mkdtempSync(join(process.env.TMPDIR ?? tmpdir(), "parity-doc-controls-"));
try {
  for (const [field, before, after] of [
    ["rebuild_tree", "docCandidate?.rebuild_tree", "docReference?.rebuild_tree"],
    ["rebuild_markdown", "docCandidate?.rebuild_markdown", "docReference?.rebuild_markdown"],
    ["approval_carry", "docCandidate?.approval_carry", "docReference?.approval_carry"],
  ]) {
    if (source.split(before as string).length !== 2)
      throw new Error(`control: cannot locate ${field} comparison`);
    const path = join(scratch, `${field}.ts`);
    writeFileSync(
      path,
      source
        .replace(before as string, after as string)
        .replaceAll('from "./', `from "${import.meta.dir}/`)
    );
    const run = Bun.spawnSync(
      [
        "bun",
        "test",
        "--timeout",
        "47000",
        "--preload",
        "@legion/test-fixtures/row-deadline",
        join(import.meta.dir, "doc-callers.test.ts"),
      ],
      {
        env: { ...process.env, ENGINE_PARITY_COMPARE: path },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const output = run.stderr.toString() + run.stdout.toString();
    if (
      run.exitCode !== 1 ||
      !output.includes("1 fail") ||
      !output.includes("each controlled caller compares both builds")
    ) {
      throw new Error(`control: ${field} did not fail its regression test\n${output}`);
    }
    console.log(`control: controlled:${field}: regression test failed (exit ${run.exitCode})`);
    console.log(output);
  }
} finally {
  rmSync(scratch, { recursive: true, force: true });
}
