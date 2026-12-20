import { expect, test } from "bun:test";
import { chmodSync, copyFileSync, mkdirSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const tempDir = temporaryDirectories("omp-session-import-bin");

test("the npm bin symlink finds the packaged import command", async () => {
  const root = tempDir();
  const packageDir = join(root, "package");
  mkdirSync(join(packageDir, "bin"), { recursive: true });
  mkdirSync(join(packageDir, "dist"));
  mkdirSync(join(root, "bin"));
  const wrapper = join(packageDir, "bin", "omp-session-import");
  copyFileSync(join(import.meta.dir, "../bin/omp-session-import"), wrapper);
  chmodSync(wrapper, 0o755);
  writeFileSync(
    join(packageDir, "dist", "omp-session-import.js"),
    'process.stdout.write("import entry reached\\n");\n'
  );
  const executable = join(root, "bin", "omp-session-import");
  symlinkSync("../package/bin/omp-session-import", executable);
  const child = Bun.spawn([executable], {
    env: { ...process.env, PATH: `${dirname(process.execPath)}:${process.env.PATH ?? ""}` },
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr, exit] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  expect(exit).toBe(0);
  expect(stderr).toBe("");
  expect(stdout).toBe("import entry reached\n");
});
