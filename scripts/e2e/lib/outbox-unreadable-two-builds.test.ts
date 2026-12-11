import { expect, setDefaultTimeout } from "bun:test";
import { chmodSync, mkdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

setDefaultTimeout(120_000);

const { test } = hostGate({ programs: ["bash", "python3", "go"] });
const scratch = temporaryDirectories("outbox-overlay");
const lib = join(import.meta.dir, "outbox-unreadable-two-builds.sh");

const layouts = [
  {
    name: "daemon module",
    daemon: "packages/daemon",
    moduleDir: "packages/daemon",
    prefix: "github.com/sjawhar/legion/daemon",
    module: "github.com/sjawhar/legion/daemon",
  },
  {
    name: "root module",
    daemon: "packages/daemon",
    moduleDir: "",
    prefix: "github.com/sjawhar/legion/packages/daemon",
    module: "github.com/sjawhar/legion",
  },
  {
    name: "moved daemon module",
    daemon: "legion",
    moduleDir: "legion",
    prefix: "github.com/sjawhar/legion/daemon",
    module: "github.com/sjawhar/legion/daemon",
  },
  {
    name: "moved root module",
    daemon: "legion",
    moduleDir: "",
    prefix: "github.com/sjawhar/legion/legion",
    module: "github.com/sjawhar/legion",
  },
] as const;

function put(path: string, content: string) {
  mkdirSync(dirname(path), { recursive: true });
  writeFileSync(path, content);
}

function fixture(tree: string, layout: (typeof layouts)[number]) {
  put(join(tree, layout.moduleDir, "go.mod"), `module ${layout.module}\n\ngo 1.24\n`);
  put(join(tree, layout.daemon, "internal/record/outbox.go"), "package record\n");
}

function invoke(command: string, ...args: string[]) {
  const result = Bun.spawnSync([
    "bash",
    "-c",
    `set -euo pipefail; . "$1"; shift; ${command}`,
    "bash",
    lib,
    ...args,
  ]);
  return { code: result.exitCode, out: result.stdout.toString(), err: result.stderr.toString() };
}

for (const head of layouts) {
  for (const base of layouts) {
    test(`lays files from ${head.name} to ${base.name}`, () => {
      const root = scratch();
      const headTree = join(root, "head");
      const baseTree = join(root, "base");
      fixture(headTree, head);
      fixture(baseTree, base);
      for (const file of [
        "internal/daemon/outbox_unreadable_live_test.go",
        "internal/daemon/probe_other_test.go",
      ]) {
        const escaped = head.prefix.replace("github", "\\x67ithub");
        const original = `// ${file}\npackage daemon\n\nimport (\n  "${head.prefix}/internal/claim"\n  alias \`${head.prefix}/internal/other\`\n  "example.com/elsewhere"\n  "${head.prefix}-tools/client"\n)\nimport "${head.prefix}/internal/single"\nimport "${escaped}/internal/escaped"\nconst untouched = "${head.prefix}/internal/claim"\nconst importé = "${head.prefix}/internal/claim"\nconst backtick = '\`'\nconst untouchedRaw = \`import "${head.prefix}/internal/claim"\`\n`;
        put(join(headTree, head.daemon, file), original);
        const result = invoke('lay_over_base "$1" "$2" "$3"', headTree, baseTree, file);
        expect(result).toEqual({ code: 0, out: "", err: "" });
        const expected = original
          .replace(`"${head.prefix}/internal/claim"`, `"${base.prefix}/internal/claim"`)
          .replace(`\`${head.prefix}/internal/other\``, `\`${base.prefix}/internal/other\``)
          .replace(`"${head.prefix}/internal/single"`, `"${base.prefix}/internal/single"`)
          .replace(
            `"${escaped}/internal/escaped"`,
            head.prefix === base.prefix
              ? `"${escaped}/internal/escaped"`
              : `"${base.prefix}/internal/escaped"`
          );
        expect(readFileSync(join(baseTree, base.daemon, file), "utf8")).toBe(expected);
        expect(readFileSync(join(headTree, head.daemon, file), "utf8")).toBe(original);
      }
    });
  }
}

for (const baseLayout of layouts) {
  test(`the laid driver compiles under ${baseLayout.name}`, () => {
    const root = scratch();
    const head = join(root, "head");
    const base = join(root, "base");
    const file = "internal/daemon/overlay_test.go";
    fixture(head, layouts[0]);
    fixture(base, baseLayout);
    put(
      join(head, layouts[0].daemon, file),
      `package daemon\nimport _ "${layouts[0].prefix}/internal/claim"\n`
    );
    put(join(base, baseLayout.daemon, "internal/claim/claim.go"), "package claim\n");
    expect(invoke('lay_over_base "$1" "$2" "$3"', head, base, file).code).toBe(0);
    const compiled = Bun.spawnSync(["go", "test", "./internal/daemon"], {
      cwd: join(base, baseLayout.daemon),
      env: { ...process.env, GOWORK: "off" },
    });
    expect({ code: compiled.exitCode, err: compiled.stderr.toString() }).toEqual({
      code: 0,
      err: "",
    });
  });
}

test("keeps the copied bytes when both prefixes match", () => {
  const root = scratch();
  const head = join(root, "head");
  const base = join(root, "base");
  const file = "internal/daemon/probe_other_test.go";
  fixture(head, layouts[0]);
  fixture(base, layouts[0]);
  const original = `package daemon\r\nimport "${layouts[0].prefix}/internal/claim"\r\n`;
  put(join(head, layouts[0].daemon, file), original);
  expect(invoke('lay_over_base "$1" "$2" "$3"', head, base, file).code).toBe(0);
  expect(readFileSync(join(base, layouts[0].daemon, file), "utf8")).toBe(original);
});

test("finds exactly one daemon directory and names the count otherwise", () => {
  const root = scratch();
  const empty = invoke('daemon_dir "$1"', root);
  expect(empty.code).not.toBe(0);
  expect(empty.err).toContain("found 0");
  fixture(root, layouts[0]);
  const one = invoke('daemon_dir "$1"', root);
  expect(one).toEqual({ code: 0, out: `${join(root, "packages/daemon")}\n`, err: "" });
  put(join(root, "legion/internal/record/outbox.go"), "package record\n");
  const two = invoke('daemon_dir "$1"', root);
  expect(two.code).not.toBe(0);
  expect(two.err).toContain("found 2");
});

test("finds the daemon through a tree symlink", () => {
  const root = scratch();
  const tree = join(root, "tree");
  const link = join(root, "link");
  fixture(tree, layouts[0]);
  symlinkSync(tree, link);
  expect(invoke('daemon_dir "$1"', link)).toEqual({
    code: 0,
    out: `${join(link, layouts[0].daemon)}\n`,
    err: "",
  });
});

test("refuses a partial directory search even when it finds one daemon", () => {
  const root = scratch();
  fixture(root, layouts[0]);
  const bin = join(root, "bin");
  const find = join(bin, "find");
  put(find, '#!/bin/sh\nprintf "%s\\\\0" "$ONE_DAEMON"\nexit 1\n');
  chmodSync(find, 0o755);
  const run = Bun.spawnSync(
    ["bash", "-c", 'set -euo pipefail; . "$1"; daemon_dir "$2"', "bash", lib, root],
    {
      env: {
        ...process.env,
        PATH: `${bin}:${process.env.PATH}`,
        ONE_DAEMON: join(root, layouts[0].daemon, "internal/record/outbox.go"),
      },
    }
  );
  expect(run.exitCode).not.toBe(0);
  expect(run.stderr.toString()).toContain(`could not search ${root} for the daemon directory`);
});

test("finds the closest module and refuses a missing module", () => {
  const root = scratch();
  fixture(root, layouts[0]);
  put(join(root, "go.mod"), "module example.com/outer\n");
  expect(invoke('import_prefix "$1"', root)).toEqual({
    code: 0,
    out: `${layouts[0].prefix}\n`,
    err: "",
  });
  const noModule = join(root, "without-module");
  put(join(noModule, "legion/internal/record/outbox.go"), "package record\n");
  const missing = invoke('import_prefix "$1"', noModule);
  expect(missing.code).not.toBe(0);
  expect(missing.err).toContain("no go.mod at or above");
});

test("reads a quoted module path", () => {
  const root = scratch();
  put(join(root, "go.mod"), 'module "example.com/outer"\n');
  put(join(root, "legion/internal/record/outbox.go"), "package record\n");
  expect(invoke('import_prefix "$1"', root)).toEqual({
    code: 0,
    out: "example.com/outer/legion\n",
    err: "",
  });
});

test("reads escaped module paths", () => {
  const root = scratch();
  put(join(root, "go.mod"), 'module "example.com/\\x64aemon"\n');
  put(join(root, "legion/internal/record/outbox.go"), "package record\n");
  expect(invoke('import_prefix "$1"', root)).toEqual({
    code: 0,
    out: "example.com/daemon/legion\n",
    err: "",
  });
});
