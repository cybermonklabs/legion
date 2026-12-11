// The witness driver's overlay-closure step, run before install. The overlay and harness lists
// come from its source reconstruction; the walk reads no second tree listing.
import { existsSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";

/** Walk the overlay's witness entry points and testdata, comparing every reached file with the
 * harness bytes. The reader returns undefined when the harness cannot supply a listed file.
 * A missing source file still exposes its harness dependencies, so one run reports them too. */
export function witnessClosure(
  src: string,
  harnessFileList: readonly string[],
  overlayFileList: readonly string[],
  readHarness: (file: string) => Buffer | undefined
): { closure: string[]; failures: string[] } {
  const harnessFiles = new Set(harnessFileList);
  const pending = overlayFileList.filter(
    (path) =>
      /^packages\/dispatch\/e2e\/concurrent-witness.*\.e2e\.ts$/.test(path) ||
      /^packages\/dispatch\/e2e\/__tests__\/witness-.*\.test\.ts$/.test(path) ||
      path.includes("/testdata/")
  );
  const closure = new Set<string>();
  const failures: string[] = [];
  const transpilers = {
    ts: new Bun.Transpiler({ loader: "ts" }),
    tsx: new Bun.Transpiler({ loader: "tsx" }),
  };
  function follow(file: string, specifier: string) {
    const target = relative(src, resolve(src, dirname(file), specifier));
    const paths = [
      target,
      `${target}.ts`,
      `${target}.tsx`,
      `${target}.js`,
      `${target}.mjs`,
      `${target}/index.ts`,
    ];
    const path =
      paths.find((candidate) => {
        const sourcePath = join(src, candidate);
        return existsSync(sourcePath) && statSync(sourcePath).isFile();
      }) ?? paths.find((candidate) => harnessFiles.has(candidate));
    if (path === undefined) {
      failures.push(`${file}: cannot resolve relative import ${specifier}`);
    } else {
      pending.push(path);
    }
  }
  for (let file = pending.pop(); file !== undefined; file = pending.pop()) {
    if (closure.has(file)) continue;
    closure.add(file);
    const expected = harnessFiles.has(file) ? readHarness(file) : undefined;
    const sourcePath = join(src, file);
    const actual =
      existsSync(sourcePath) && statSync(sourcePath).isFile()
        ? readFileSync(sourcePath)
        : undefined;
    if (expected === undefined) {
      failures.push(`${file}: the harness commit lacks this file`);
    } else if (actual === undefined || !actual.equals(expected)) {
      failures.push(`${file}: differs from the harness commit and is not in the overlay list`);
    }
    const bytes = actual ?? expected;
    if (bytes === undefined || !/\.(?:tsx?|m?js)$/.test(file)) continue;
    const code = bytes.toString();
    const scanner = file.endsWith(".tsx") ? transpilers.tsx : transpilers.ts;
    for (const { path } of scanner.scanImports(code)) {
      if (path.startsWith(".")) follow(file, path);
    }
    // A literal relative URL is a dependency when it names a code file the harness runs or a
    // testdata file it reads; a directory, other data and a template literal's path are not.
    for (const match of code.matchAll(
      /new\s+URL\(\s*(["'])([^"']+)\1\s*,\s*import\.meta\.url\s*\)/g
    )) {
      const specifier = match[2];
      if (!specifier.startsWith(".")) continue;
      const path = relative(src, resolve(src, dirname(file), specifier));
      if (path.includes("/testdata/") || /\.(?:tsx?|m?js|sh|py)$/.test(path)) {
        follow(file, specifier);
      }
    }
    for (const match of code.matchAll(/readFileSync\(\s*(["'])(\.[^"']+)\1/g)) {
      if (match[2].includes("/testdata/")) follow(file, match[2]);
    }
  }
  return { closure: [...closure].sort(), failures: failures.sort() };
}

if (import.meta.main) {
  const [src, harnessList, overlayList, out] = process.argv.slice(2);
  const harness = process.env.DISPATCH_E2E_WITNESS_HARNESS_COMMIT;
  if (!src || !harnessList || !overlayList || !out || !harness) {
    console.error(
      "usage: DISPATCH_E2E_WITNESS_HARNESS_COMMIT=<commit> bun witness-closure.ts <src> <harness-files> <overlay-files> <out>"
    );
    process.exit(2);
  }
  const root = resolve(import.meta.dir, "../../..");
  const readHarness = (file: string) => {
    const shown = Bun.spawnSync(["git", "-C", root, "show", `${harness}:${file}`], {
      stdout: "pipe",
      stderr: "pipe",
    });
    return shown.exitCode === 0 ? shown.stdout : undefined;
  };
  const harnessFiles = readFileSync(harnessList, "utf8").split("\n").filter(Boolean);
  const overlayFiles = readFileSync(overlayList, "utf8").split("\n").filter(Boolean);
  const { closure, failures } = witnessClosure(src, harnessFiles, overlayFiles, readHarness);
  writeFileSync(join(out, "harness-closure.txt"), `${closure.join("\n")}\n`);
  console.log(`overlay-closure: ${closure.length} files`);
  if (failures.length > 0) {
    for (const failure of failures) console.error(failure);
    process.exit(1);
  }
  console.log(
    "overlay-closure: every file of the witness specs' import closure is the harness commit's"
  );
}
