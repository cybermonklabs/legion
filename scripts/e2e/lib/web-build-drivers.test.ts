import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions, shellQuote } from "./script-functions";

// Exercise the commands read from the drivers against a pre-change package script. The Vite
// stand-in has Vite's real Node shebang; Playwright must retain that shebang's Node runtime.
const temporary = temporaryDirectories("web-build-drivers");
const driver = (name: string) => join(import.meta.dir, "..", name);
function fixture() {
  const root = temporary();
  const pkg = join(root, "tree/packages/dispatch");
  mkdirSync(join(pkg, "node_modules/.bin"), { recursive: true });
  mkdirSync(join(root, "logs"));
  writeFileSync(
    join(pkg, "package.json"),
    JSON.stringify({
      scripts: {
        "build:contracts": "bun contracts.cjs",
        "build:web": "vite build --config web/vite.config.ts",
        e2e: "bun run build:contracts && bun run build:web && playwright test --config e2e/playwright.config.ts",
      },
    })
  );
  writeFileSync(join(pkg, "contracts.cjs"), "console.log('contracts-built');\n");
  for (const name of ["vite", "playwright"]) {
    writeFileSync(
      join(pkg, "node_modules/.bin", name),
      `#!/usr/bin/env node\nconsole.log(JSON.stringify({tool:${JSON.stringify(name)},bun:!!process.versions.bun,args:process.argv.slice(2)}));\nif (${JSON.stringify(name)} === "vite") process.exit(Number(process.env.WEB_BUILD_EXIT ?? 0));\n`,
      { mode: 0o755 }
    );
  }
  return { root, pkg };
}
function run(root: string, text: string, extra = "") {
  const result = Bun.spawnSync(
    [
      "bash",
      "-c",
      `set -euo pipefail\nwork=${shellQuote(root)}\nout=$work\nevidence=$work\nmode=base\nsha=fixture\npattern=fixture\n${extra}\n${text}`,
    ],
    { cwd: join(root, "tree/packages/dispatch"), env: process.env }
  );
  return { status: result.exitCode, out: result.stdout.toString(), err: result.stderr.toString() };
}
function expectRuntimes(out: string) {
  expect(out).toContain("contracts-built");
  const calls = out
    .split("\n")
    .filter((line) => line.startsWith('{"tool":'))
    .map((line) => JSON.parse(line) as { tool: string; bun: boolean; args: string[] });
  expect(calls.map(({ tool, bun }) => ({ tool, bun }))).toEqual([
    { tool: "vite", bun: true },
    { tool: "playwright", bun: false },
  ]);
  expect(calls[1]?.args).toContain("--config");
  expect(calls[1]?.args).toContain("e2e/playwright.config.ts");
}

test("doc-links builds an older package script on Bun but runs Playwright on Node", () => {
  const { root } = fixture();
  const source = readFileSync(driver("dispatch-doc-links.sh"), "utf8");
  const command = source.match(
    /^ {2}\(\n {4}cd "\$work\/tree\/packages\/dispatch"[\s\S]*?^ {2}\)/m
  )?.[0];
  expect(command).toBeDefined();
  const result = run(root, command ?? "exit 99");
  expect(result.status).toBe(0);
  expectRuntimes(result.out);
});

test("whole-text builds an older package script on Bun but runs Playwright on Node", () => {
  const { root } = fixture();
  const source = readFileSync(driver("whole-text-input-production.sh"), "utf8");
  const command = source.split("stage=browser-rows\n")[1]?.split("# Playwright fails")[0];
  expect(command).toBeDefined();
  const result = run(root, command ?? "exit 99");
  expect(result.status).toBe(0);
  expectRuntimes(result.out);
});

test.each(["dispatch-doc-links.sh", "whole-text-input-production.sh"])(
  "%s preserves a dashboard build failure and never starts Playwright",
  (name) => {
    const { root } = fixture();
    const source = readFileSync(driver(name), "utf8");
    const command =
      name === "dispatch-doc-links.sh"
        ? source.match(/^ {2}\(\n {4}cd "\$work\/tree\/packages\/dispatch"[\s\S]*?^ {2}\)/m)?.[0]
        : source.split("stage=browser-rows\n")[1]?.split("# Playwright fails")[0];
    expect(command).toBeDefined();
    const result = run(
      root,
      `${command ?? "exit 99"}\nexit "\${status:-0}"`,
      "export WEB_BUILD_EXIT=42"
    );
    expect(result.status).toBe(42);
    expect(result.out).toContain('"tool":"vite"');
    expect(result.out).not.toContain('"tool":"playwright"');
  }, 200_000
);

// The stand-in manager records the scope request and executes its command, so this checks the
// real web() call path, not a second copy of its intended command. Real 1G/3G OOM controls and
// byte-identical 4G/8G builds are recorded in INFRA-9315's PR review evidence.
function liveStop(manager: boolean, containerLimit: string, exit = 0) {
  const { root } = fixture();
  const bin = join(root, "bin");
  mkdirSync(bin);
  for (const [name, content] of Object.entries({
    systemctl: `#!/bin/bash\nexit ${manager ? 0 : 1}\n`,
    "systemd-run":
      '#!/bin/bash\nprintf "scope: %s\\n" "$*"\nwhile [ "$1" != -- ]; do shift; done\nshift\nexec "$@"\n',
    bun: `#!/bin/bash\nprintf 'build: %s runtime-dir=%s\\n' "$*" "\${XDG_RUNTIME_DIR-unset}"\nexit ${exit}\n`,
  })) {
    writeFileSync(join(bin, name), content, { mode: 0o755 });
  }
  const source = readFileSync(driver("dispatch-live-stop.sh"), "utf8");
  const functions = scriptFunctions(driver("dispatch-live-stop.sh"));
  const bound = source.match(/^browser_build\(\) \{[\s\S]*?^\}/m)?.[0] ?? "";
  const result = run(
    root,
    `${functions("build_environment")}\n${bound}\nbrowser_container_limit() { printf '%s\\n' ${shellQuote(containerLimit)}; }\n${functions("web")}\nweb tree stamp`,
    `PATH=${shellQuote(bin)}:$PATH\nsystemd_runtime_dir=/run/user/$(id -u)\nunset XDG_RUNTIME_DIR\nfail() { printf '%s\\n' "$*" >&2; return 1; }`
  );
  return { ...result, buildLog: readFileSync(join(root, "logs/web-tree.log"), "utf8") };
}

test("live-stop puts its Bun browser build in a 4 GiB no-swap scope", () => {
  const result = liveStop(true, "max");
  expect(result.status).toBe(0);
  expect(result.buildLog).toContain("--user --scope --quiet -p MemoryMax=4G -p MemorySwapMax=0 --");
  expect(result.buildLog).toContain("build: --bun run build:web runtime-dir=unset");
});

test("live-stop uses an at-most-8 GiB container when no user manager exists", () => {
  const result = liveStop(false, "8589934592");
  expect(result.status).toBe(0);
  expect(result.buildLog).toContain("container memory limit: 8589934592 bytes");
  expect(result.buildLog).not.toContain("scope:");
  expect(result.buildLog).toContain("build: --bun run build:web");
});

test.each(["max", "", "17179869184"])(
  "live-stop refuses an unbounded or oversized fallback (%s)",
  (limit) => {
    const result = liveStop(false, limit);
    expect(result.status).toBe(1);
    expect(result.buildLog).not.toContain("build: --bun run build:web");
    expect(result.buildLog).toContain(
      "a systemd user manager or a container limited to at most 8 GiB"
    );
  }, 200_000
);

test("live-stop reports a failed bounded build instead of retrying without its bound", () => {
  const result = liveStop(true, "max", 42);
  expect(result.status).toBe(1);
  expect(result.buildLog.match(/build: --bun run build:web/g)).toHaveLength(1);
  expect(result.err).toContain("tree SPA did not build");
});
