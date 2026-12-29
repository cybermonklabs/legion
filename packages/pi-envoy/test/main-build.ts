import { copyFileSync, mkdirSync, readdirSync, symlinkSync } from "node:fs";
import { join } from "node:path";

const PACKAGE = join(import.meta.dir, "..");
const COPIES = join(import.meta.dir, "main-build");

/**
 * Lays out under root a build of this package whose files in `test/main-build/` are those copies,
 * each other source file a link to this checkout's, and answers the extension entry to import.
 * The copies are the base branch's files that the session switch's role half changes, so a test can
 * run the same events against that build and this one. Bun resolves a link to the file it names, so
 * both builds share every module but the copies.
 */
export function materializeMainBuild(root: string): string {
  const build = join(root, "packages", "pi-envoy");
  for (const directory of ["extensions", "src"]) {
    mkdirSync(join(build, directory), { recursive: true });
    const copied = new Set(readdirSync(join(COPIES, directory)));
    for (const name of copied) {
      copyFileSync(join(COPIES, directory, name), join(build, directory, name));
    }
    for (const name of readdirSync(join(PACKAGE, directory))) {
      if (copied.has(name) || name.endsWith(".test.ts")) continue;
      symlinkSync(join(PACKAGE, directory, name), join(build, directory, name));
    }
  }
  for (const name of ["package.json", "node_modules", "bin"]) {
    symlinkSync(join(PACKAGE, name), join(build, name));
  }
  symlinkSync(join(PACKAGE, "..", "..", "skills"), join(root, "skills"));
  return join(build, "extensions", "envoy.ts");
}
