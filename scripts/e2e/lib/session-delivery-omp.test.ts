import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, realpathSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

const script = join(import.meta.dir, "..", "envoy-session-delivery.sh");
const work = temporaryDirectory("session-delivery-omp");
const binary = join(work, "fakeomp");

// Run the script's own selection block, not a copy of its implementation. A function and a file
// share the override's name; the block must select the file before the script invokes it.
function select(value: string, path = work, prelude = "") {
  writeFileSync(binary, '#!/usr/bin/env bash\nprintf "binary %s\\n" "$1"\n', { mode: 0o755 });
  const source = readFileSync(script, "utf8");
  const begin = source.indexOf("\nomp", source.indexOf("socat_help=")) + 1;
  const last = source.indexOf("\nreadonly omp=", begin);
  const end =
    last < 0
      ? source.indexOf("\nmodel=${SESSION_DELIVERY_MODEL", begin)
      : source.indexOf("\n", last + 1);
  if (begin <= 0 || end < 0) throw new Error("the script's OMP selection block is missing");
  expect(source).toContain('"$omp" --version');
  expect(source).toContain('setsid "$omp"');
  const version = source.includes('command "$omp" --version')
    ? 'command "$omp" --version'
    : '"$omp" --version';
  return Bun.spawnSync(
    [
      "bash",
      "-c",
      `set -u\nfakeomp() { printf 'function %s\\n' "$1"; }\nrefuse() { printf 'refused: %s\\n' "$1" >&2; exit 42; }\n. ${JSON.stringify(join(import.meta.dir, "host-tools.sh"))}\n${prelude}\n${source.slice(begin, end)}\nprintf 'resolved=%s\\n' "$omp"\n${version}`,
    ],
    {
      cwd: work,
      env: {
        ...process.env,
        PATH: `${path}:${process.env.PATH ?? "/usr/bin:/bin"}`,
        SESSION_DELIVERY_OMP: value,
      },
    }
  );
}

test("an existing readonly binding cannot send a later call to a function", () => {
  const ran = select("fakeomp", work, "readonly omp=fakeomp");
  expect(ran.exitCode).not.toBe(0);
  expect(ran.stdout.toString()).not.toContain("function");
});

test("a slash-free override runs the executable, not a same-named function", () => {
  const ran = select("fakeomp");
  expect(ran.exitCode).toBe(0);
  expect(ran.stdout.toString()).toBe(`resolved=${binary}\nbinary --version\n`);
});

test("a relative executable override resolves to an absolute path", () => {
  const ran = select("./fakeomp");
  expect(ran.exitCode).toBe(0);
  expect(ran.stdout.toString()).toBe(`resolved=${binary}\nbinary --version\n`);
});

test("an absolute executable override is kept as an absolute path", () => {
  const ran = select(binary);
  expect(ran.exitCode).toBe(0);
  expect(ran.stdout.toString()).toBe(`resolved=${binary}\nbinary --version\n`);
});

test("an absolute-path function cannot replace the executable either", () => {
  const echo = realpathSync("/bin/echo");
  const ran = select(echo, work, `function ${echo} { printf 'absolute-function\\n'; }`);
  expect(ran.exitCode).toBe(0);
  expect(ran.stdout.toString()).toContain(`resolved=${echo}\n`);
  expect(ran.stdout.toString()).not.toContain("absolute-function");
});

test("a mise shim resolves to the program before the child changes HOME", () => {
  const shims = join(work, "shims");
  const mise = join(work, "mise");
  mkdirSync(shims, { recursive: true });
  writeFileSync(
    mise,
    `#!/bin/sh\n[ "$1" = which ] || exit 1\nprintf '%s\\n' ${JSON.stringify(binary)}\n`,
    { mode: 0o755 }
  );
  symlinkSync(mise, join(shims, "fakeomp"));
  const ran = select("fakeomp", shims);
  expect(ran.exitCode).toBe(0);
  expect(ran.stdout.toString()).toBe(`resolved=${binary}\nbinary --version\n`);
});

test("an absolute path to a mise shim resolves the requested tool", () => {
  const shims = join(work, "absolute-shims");
  const mise = join(work, "absolute-mise", "mise");
  mkdirSync(shims, { recursive: true });
  mkdirSync(join(work, "absolute-mise"), { recursive: true });
  writeFileSync(
    mise,
    `#!/bin/sh\n[ "$1" = which ] && [ "$2" = fakeomp ] || exit 1\nprintf '%s\\n' ${JSON.stringify(binary)}\n`,
    { mode: 0o755 }
  );
  const shim = join(shims, "fakeomp");
  symlinkSync(mise, shim);
  const ran = select(shim, shims);
  expect(ran.exitCode).toBe(0);
  expect(ran.stdout.toString()).toBe(`resolved=${binary}\nbinary --version\n`);
});

test("an override that names no executable is refused, naming the value given", () => {
  const ran = select("no-such-session-delivery-omp");
  expect(ran.exitCode).toBe(42);
  expect(ran.stderr.toString()).toContain("no Oh My Pi");
  expect(ran.stderr.toString()).toContain("SESSION_DELIVERY_OMP=no-such-session-delivery-omp");
});
