import { existsSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";

const SCANNED = /\.(?:tsx?|m?js)$/;

export function witnessClosure(
  src: string,
  harnessFileList: readonly string[],
  overlayFileList: readonly string[],
  readHarness: (file: string) => Buffer | undefined,
  run: string,
  entryPatterns: readonly string[]
): { closure: string[]; failures: string[] } {
  const harnessFiles = new Set(harnessFileList);
  const entries = entryPatterns.map((pattern) => new RegExp(`^(?:${pattern})$`));
  const pending = overlayFileList.filter(
    (path) => entries.some((entry) => entry.test(path)) || path.includes("/testdata/")
  );
  const closure = new Set<string>();
  const failures: string[] = [];
  const transpilers = {
    ts: new Bun.Transpiler({ loader: "ts" }),
    tsx: new Bun.Transpiler({ loader: "tsx" }),
  };
  const resolvePath = (directory: string, specifier: string) =>
    relative(src, resolve(src, directory, specifier));
  const isSourceFile = (path: string) => {
    const sourcePath = join(src, path);
    return existsSync(sourcePath) && statSync(sourcePath).isFile();
  };
  const namesDirectory = (specifier: string, path: string) => {
    const sourcePath = join(src, path);
    return (
      specifier.endsWith("/") ||
      (existsSync(sourcePath) && statSync(sourcePath).isDirectory()) ||
      harnessFileList.some((listed) => listed.startsWith(`${path}/`))
    );
  };
  function follow(file: string, specifier: string, target: string) {
    const paths = [
      target,
      `${target}.ts`,
      `${target}.tsx`,
      `${target}.js`,
      `${target}.mjs`,
      `${target}/index.ts`,
    ];
    const path = paths.find(isSourceFile) ?? paths.find((candidate) => harnessFiles.has(candidate));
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
    const actual = isSourceFile(file) ? readFileSync(join(src, file)) : undefined;
    if (expected === undefined) {
      failures.push(`${file}: the harness commit lacks this file`);
    } else if (actual === undefined || !actual.equals(expected)) {
      failures.push(`${file}: differs from the harness commit and is not in the overlay list`);
    }
    const bytes = actual ?? expected;
    if (bytes === undefined || !SCANNED.test(file)) continue;
    const code = bytes.toString();
    const scanner = file.endsWith(".tsx") ? transpilers.tsx : transpilers.ts;
    for (const { path } of scanner.scanImports(code)) {
      if (path.startsWith(".")) follow(file, path, resolvePath(dirname(file), path));
    }
    for (const match of code.matchAll(
      /new\s+URL\(\s*(["'])([^"']+)\1\s*,\s*import\.meta\.url\s*\)/g
    )) {
      const specifier = match[2];
      if (!specifier.startsWith(".")) continue;
      const path = resolvePath(dirname(file), specifier);
      const testdata = /(?:^|\/)testdata(?:\/|$)/.test(path);
      if (testdata && namesDirectory(specifier, path)) {
        failures.push(
          `${file}: names the testdata directory ${specifier}, whose files the check cannot compare`
        );
      } else if (testdata || SCANNED.test(path) || /\.(?:sh|py)$/.test(path)) {
        follow(file, specifier, path);
      }
    }
    for (const match of code.matchAll(/readFileSync\(\s*(["'])(\.[^"']+)\1/g)) {
      if (match[2].includes("/testdata/")) follow(file, match[2], resolvePath(run, match[2]));
    }
  }
  return { closure: [...closure].sort(), failures: failures.sort() };
}

if (import.meta.main) {
  const [src, harnessList, overlayList, out, run, ...entryPatterns] = process.argv.slice(2);
  const harness = process.env.DISPATCH_E2E_WITNESS_HARNESS_COMMIT;
  if (
    !src ||
    !harnessList ||
    !overlayList ||
    !out ||
    !run ||
    !harness ||
    entryPatterns.length === 0
  ) {
    console.error(
      "usage: DISPATCH_E2E_WITNESS_HARNESS_COMMIT=<commit> bun witness-closure.ts <src> <harness-files> <overlay-files> <out> <run-dir> <entry-pattern>..."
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
  const { closure, failures } = witnessClosure(
    src,
    harnessFiles,
    overlayFiles,
    readHarness,
    run,
    entryPatterns
  );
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
