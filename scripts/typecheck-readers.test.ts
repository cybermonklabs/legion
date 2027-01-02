import { expect, test } from "bun:test";
import { chmodSync, mkdirSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";

import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { compiledFiles, type Run, readers, references, typeChecks } from "./typecheck-readers";

const scratch = temporaryDirectories("typecheck-readers");

function tree(files: Record<string, string>): string {
  const root = scratch();
  for (const [path, text] of Object.entries(files)) {
    mkdirSync(dirname(join(root, path)), { recursive: true });
    writeFileSync(join(root, path), text);
  }
  return root;
}

function manifest(scripts: Record<string, string>, name?: string): string {
  return JSON.stringify(name === undefined ? { scripts } : { name, scripts });
}

const TYPECHECK = manifest({ typecheck: "tsgo --noEmit" });

test("reads each tsgo call through the script, its bun_args and the bun calls it makes", () => {
  const root = tree({
    "packages/one/BUILD.bazel": `bun_script_test(
    name = "typecheck",
    bun_args = ["-p", "tsconfig.app.json"],
)
`,
    "packages/one/package.json": manifest({
      typecheck: "echo ready;bun inner",
      inner: "tsgo --noEmit",
    }),
    "packages/two/BUILD.bazel": `bun_script_test(
    name = "check",
    command = ["bun", "x", "--no-install", "tsgo", "--noEmit", "-p", "packages/two/tsconfig.lib.json"],
    directory = "",
)

bun_script_test(
    name = "smoke_" + group,
    command = ["bash", "packages/two/smoke.sh", ",".join(rows)],
)
`,
    "packages/two/package.json": TYPECHECK,
    "packages/four/BUILD.bazel": `bun_script_test(
    name = "typecheck",
    bun_args = ["-p", "compiler.jsonc"],
)
`,
    "packages/four/package.json": manifest({
      typecheck: 'bun --bun run "inner"',
      inner: "tsgo --noEmit",
    }),
    "bazel/fixture.bzl": `def bun_script_test(
        name,
        command = None):
    """Runs a command; a check is \`bun x --no-install tsgo\`."""
    pass

def fixture(name):
    bun_script_test(
        name = name,
        command = ["bun", "packages/one/check.ts"],
    )
`,
    "packages/five/BUILD.bazel": `bun_script_test(
    name = 'typecheck',
    command = ['bun', 'x', '--no-install', 'tsgo', '--noEmit'],
)
`,
    "packages/three/BUILD.bazel": `bun_script_test(
    name = "typecheck",
)
`,
    "packages/three/package.json": manifest({
      typecheck: "bun run bundle&&tsgo --noEmit",
      bundle: "bun build src/index.ts",
      build: "tsgo -b",
    }),
  });
  expect(typeChecks(root)).toEqual([
    {
      label: "//packages/five:typecheck",
      runs: [{ cwd: "packages/five", args: ["--noEmit"] }],
    },
    {
      label: "//packages/four:typecheck",
      runs: [{ cwd: "packages/four", args: ["--noEmit", "-p", "compiler.jsonc"] }],
    },
    {
      label: "//packages/one:typecheck",
      runs: [{ cwd: "packages/one", args: ["--noEmit", "-p", "tsconfig.app.json"] }],
    },
    {
      label: "//packages/three:typecheck",
      runs: [{ cwd: "packages/three", args: ["--noEmit"] }],
    },
    {
      label: "//packages/two:check",
      runs: [{ cwd: "", args: ["--noEmit", "-p", "packages/two/tsconfig.lib.json"] }],
    },
  ]);
});

test("reads the names, the aliases, the arguments and the scripts that a BUILD file can hide a check behind", () => {
  const cases: Array<[string, Record<string, string>, Run[]]> = [
    [
      "a list of the file that a command adds to",
      {
        "packages/one/BUILD.bazel":
          '_CHECK = ["bun", "run", "typecheck"]\n\nbun_script_test(\n    name = "check",\n    command = _CHECK + ["--pretty"],\n)\n',
      },
      [{ cwd: "packages/one", args: ["--noEmit", "--pretty"] }],
    ],
    [
      "two lists and a list literal",
      {
        "packages/one/BUILD.bazel":
          '_BUN = ["bun"]\n_SCRIPT = ["typecheck"]\n\nbun_script_test(\n    name = "check",\n    command = _BUN + ["run"] + _SCRIPT,\n)\n',
      },
      [{ cwd: "packages/one", args: ["--noEmit"] }],
    ],
    [
      "two list literals",
      {
        "packages/one/BUILD.bazel":
          'bun_script_test(\n    name = "check",\n    command = ["bun", "run"] + ["typecheck"],\n)\n',
      },
      [{ cwd: "packages/one", args: ["--noEmit"] }],
    ],
    [
      "the keywords of a dictionary",
      {
        "packages/one/BUILD.bazel":
          '_LIB = {"name": "check", "script": "typecheck"}\n\nbun_script_test(**_LIB)\n',
      },
      [{ cwd: "packages/one", args: ["--noEmit"] }],
    ],
    [
      "an alias that a load gives the macro",
      {
        "packages/one/BUILD.bazel":
          'load("//bazel/bun:defs.bzl", script_test = "bun_script_test")\n\nscript_test(\n    name = "typecheck",\n)\n',
      },
      [{ cwd: "packages/one", args: ["--noEmit"] }],
    ],
    [
      "a positional name",
      { "packages/one/BUILD.bazel": 'bun_script_test("typecheck")\n' },
      [{ cwd: "packages/one", args: ["--noEmit"] }],
    ],
    [
      "an argument of the same name in a nested call",
      {
        "packages/one/BUILD.bazel":
          'bun_script_test(\n    name = "check",\n    data = helper(\n        script = "other",\n    ),\n    script = "typecheck:lib",\n)\n',
        "packages/one/package.json": manifest({ other: "echo", "typecheck:lib": "tsgo -p lib" }),
        "packages/one/lib/tsconfig.json": "{}",
      },
      [{ cwd: "packages/one", args: ["-p", "lib"] }],
    ],
    [
      "a prelint script that bun run lint runs",
      {
        "packages/one/BUILD.bazel": 'bun_script_test(\n    name = "lint",\n)\n',
        "packages/one/package.json": manifest({ lint: "biome check", prelint: "tsgo --noEmit" }),
      },
      [{ cwd: "packages/one", args: ["--noEmit"] }],
    ],
    [
      "a postlint script that bun run lint runs",
      {
        "packages/one/BUILD.bazel": 'bun_script_test(\n    name = "lint",\n)\n',
        "packages/one/package.json": manifest({
          lint: "biome check",
          postlint: "bun run types",
          types: "tsgo -p tsconfig.json",
        }),
      },
      [{ cwd: "packages/one", args: ["-p", "tsconfig.json"] }],
    ],
    [
      "a before script that moves to a package and runs its script",
      {
        "packages/one/BUILD.bazel":
          '_BEFORE = """\ncd packages/two\nbun run typecheck\n"""\n\nbun_script_test(\n    name = "e2e",\n    before = _BEFORE,\n    command = ["bash", "e2e.sh"],\n)\n',
        "packages/two/package.json": TYPECHECK,
      },
      [{ cwd: "packages/two", args: ["--noEmit"] }],
    ],
    [
      "a before script that filters to a workspace by its name",
      {
        "package.json": JSON.stringify({ workspaces: ["packages/two"] }),
        "packages/one/BUILD.bazel":
          'bun_script_test(\n    name = "e2e",\n    before = "bun run --filter @fixture/two typecheck",\n    command = ["bash", "e2e.sh"],\n)\n',
        "packages/two/package.json": manifest({ typecheck: "tsgo --noEmit" }, "@fixture/two"),
      },
      [{ cwd: "packages/two", args: ["--noEmit"] }],
    ],
    [
      "the arguments of a filtered call, which bun also gives to its pre and post scripts",
      {
        "package.json": JSON.stringify({ workspaces: ["packages/two"] }),
        "packages/one/BUILD.bazel":
          'bun_script_test(\n    name = "e2e",\n    before = "bun run --filter @fixture/two lint --pretty",\n    command = ["bash", "e2e.sh"],\n)\n',
        "packages/two/package.json": manifest(
          { prelint: "tsgo --noEmit", lint: "biome check" },
          "@fixture/two"
        ),
      },
      [{ cwd: "packages/two", args: ["--noEmit", "--pretty"] }],
    ],
    [
      "a script that moves to a directory",
      {
        "packages/one/BUILD.bazel": 'bun_script_test(\n    name = "typecheck",\n)\n',
        "packages/one/package.json": manifest({ typecheck: "cd sub && tsgo --noEmit" }),
        "packages/one/sub/tsconfig.json": "{}",
      },
      [{ cwd: "packages/one/sub", args: ["--noEmit"] }],
    ],
  ];
  for (const [name, files, runs] of cases) {
    const root = tree({ "packages/one/package.json": TYPECHECK, ...files });
    const found = typeChecks(root);
    expect(found.length, name).toBe(1);
    expect(found[0].runs, name).toEqual(runs);
  }
});

test("refuses a check whose tsgo call it cannot read", () => {
  for (const [typecheck, refusal] of [
    ["npm run inner", "cannot read how typecheck runs its commands"],
    ["bun --cwd sub run inner", "cannot read how typecheck runs its commands"],
    ["bun run --cwd=../reader inner", "cannot read how typecheck runs its commands"],
    ["bun run --cwd=../reader lint", "cannot read how typecheck runs its commands"],
    ["bun run --filter @fixture/missing inner", "cannot read how typecheck runs its commands"],
    ["cd sub && tsgo --noEmit", "cannot read how typecheck runs its commands"],
    ["cd $HOME && tsgo --noEmit", "cannot read how typecheck runs its commands"],
    ["cd .. | tsgo --noEmit", "cannot read how typecheck runs its commands"],
    ["sh -c 'tsgo --noEmit'", "cannot read how typecheck runs its commands"],
    ["sh -c 'cd ../reader && bun run lint'", "cannot read how typecheck runs its commands"],
    ["echo `bun run inner`", "cannot read how typecheck runs its commands"],
    ["echo inner", "cannot read how typecheck runs its commands"],
    ["npm run lint", "cannot read how typecheck runs its commands"],
    ["tsgo -p tsconfig.cfg", "a change to which does not select the list's test"],
    ["tsgo -b", "runs tsgo in build mode"],
  ]) {
    const root = tree({
      "packages/one/BUILD.bazel": 'bun_script_test(\n    name = "typecheck",\n)\n',
      "packages/one/package.json": manifest({
        typecheck,
        inner: "tsgo --noEmit",
        lint: "biome check",
        prelint: "tsgo --noEmit",
      }),
    });
    expect(() => typeChecks(root), typecheck).toThrow(refusal);
  }
});

test("follows a script to the nearest package.json, and refuses what it cannot follow into a tsgo script", () => {
  const nearest = tree({
    "package.json": TYPECHECK,
    "packages/one/BUILD.bazel":
      'bun_script_test(\n    name = "check",\n    command = ["bun", "run", "typecheck"],\n)\n',
  });
  expect(typeChecks(nearest)).toEqual([
    { label: "//packages/one:check", runs: [{ cwd: "", args: ["--noEmit"] }] },
  ]);
  for (const [files, refusal] of [
    [
      {
        "packages/one/BUILD.bazel":
          'bun_script_test(\n    name = "check",\n    command = ["bun", "run", "go"],\n)\n',
        "packages/one/package.json": manifest({ go: "(cd ../two && bun run typecheck)" }),
        "packages/two/package.json": TYPECHECK,
      },
      "cannot read how check runs its commands",
    ],
    [
      {
        "packages/one/BUILD.bazel":
          'bun_script_test(\n    name = "check",\n    command = ["bash", "check.sh"],\n    before = "(cd packages/two && bun run typecheck)",\n)\n',
        "packages/two/package.json": TYPECHECK,
      },
      "cannot read how check runs its commands",
    ],
    [
      {
        "packages/one/BUILD.bazel": 'bun_script_test(\n    name = "typecheck",\n)\n',
        "packages/one/package.json": manifest({ typecheck: "(cd ../two && tsgo --noEmit )" }),
        "packages/two/package.json": "{}",
      },
      "runs tsgo beside a subshell or a group",
    ],
    [
      {
        "package.json": manifest({ check: "echo root" }),
        "packages/one/BUILD.bazel":
          'bun_script_test(\n    name = "e2e",\n    command = ["bash", "e2e.sh"],\n    before = "(cd packages/two && bun run check )",\n)\n',
        "packages/two/package.json": manifest({ check: "tsgo --noEmit" }),
      },
      "cannot read how e2e runs its commands",
    ],
    [
      {
        "packages/one/BUILD.bazel": 'bun_script_test(\n    name = "typecheck",\n)\n',
        "packages/one/package.json": manifest({
          typecheck: "if true; then (cd ../two && tsgo --noEmit; ); fi",
        }),
        "packages/two/package.json": "{}",
      },
      "runs tsgo beside a subshell or a group",
    ],
    [
      {
        "packages/one/BUILD.bazel": 'bun_script_test(\n    name = "typecheck",\n)\n',
        "packages/one/package.json": manifest({ typecheck: "out=$(cd ../two && tsgo --noEmit; )" }),
        "packages/two/package.json": "{}",
      },
      "runs tsgo beside a subshell or a group",
    ],
    [
      {
        "packages/one/BUILD.bazel": 'bun_script_test(\n    name = "typecheck",\n)\n',
        "packages/one/package.json": manifest({
          typecheck: "if true; then cd ../two; fi; tsgo --noEmit",
        }),
        "packages/two/package.json": "{}",
      },
      "cannot read how typecheck runs its commands",
    ],
    [
      {
        "package.json": JSON.stringify({ workspaces: ["packages/two"] }),
        "packages/one/BUILD.bazel":
          'bun_script_test(\n    name = "e2e",\n    before = "bun --filter @fixture/two run typecheck",\n    command = ["bash", "e2e.sh"],\n)\n',
        "packages/two/package.json": manifest({ typecheck: "tsgo --noEmit" }, "@fixture/two"),
      },
      "cannot read how e2e runs its commands",
    ],
    [
      {
        "package.json": JSON.stringify({ workspaces: ["packages/a", "packages/b"] }),
        "packages/a/package.json": manifest({ typecheck: "tsgo --noEmit" }, "@fixture/a"),
        "packages/b/package.json": manifest({ typecheck: "tsgo --noEmit" }, "@fixture/b"),
        "packages/one/BUILD.bazel":
          'bun_script_test(\n    name = "check",\n    command = ["bun", "--filter", "@fixture/a", "--filter", "@fixture/b", "run", "typecheck"],\n    directory = "",\n)\n',
      },
      "cannot read how check runs its commands",
    ],
  ] as const) {
    expect(() => typeChecks(tree({ "BUILD.bazel": "", ...files })), refusal).toThrow(refusal);
  }
});

test("refuses tsgo that a BUILD file or a macro runs where it cannot read the call", () => {
  for (const [files, refusal] of [
    [{ "bazel/macros.bzl": 'TSGO = ["bun", "x", "tsgo"]\n' }, "runs tsgo in a macro"],
    [{ "bazel/macros.bzl": "TSGO = ['bun', 'x', 'tsgo']\n" }, "runs tsgo in a macro"],
    [{ "bazel/macros.bzl": 'def check():\n    fail("run tsgo")\n' }, "runs tsgo in a macro"],
    [
      {
        "packages/one/BUILD.bazel":
          "TSGO = ['bun', 'x', 'tsgo']\nbun_script_test(\n    name = 'a',\n)\n",
      },
      "runs tsgo outside a bun_script_test",
    ],
    [
      {
        "packages/one/BUILD.bazel":
          'TSGO = ["bun", "x", "tsgo"]\nbun_script_test(\n    name = "a",\n)\n',
      },
      "runs tsgo outside a bun_script_test",
    ],
    [
      {
        "packages/one/BUILD.bazel":
          'bun_script_test(\n    name = "typecheck",\n    bun_args = ARGS,\n)\n',
        "packages/one/package.json": TYPECHECK,
      },
      "cannot read a bun_script_test that may run tsgo",
    ],
    [
      {
        "packages/one/BUILD.bazel":
          'load("//pkg:lib.bzl", "CHECK")\n\nbun_script_test(\n    name = "check",\n    command = CHECK + ["--pretty"],\n)\n',
        "packages/one/package.json": TYPECHECK,
      },
      "cannot read a bun_script_test that may run tsgo",
    ],
    [
      {
        "packages/one/BUILD.bazel":
          'load("//pkg:lib.bzl", "SCRIPT")\n\nbun_script_test(\n    name = "check",\n    command = ["bun", "run", SCRIPT],\n)\n',
        "packages/one/package.json": TYPECHECK,
      },
      "cannot read a bun_script_test that may run tsgo",
    ],
    [
      {
        "packages/one/BUILD.bazel":
          '_CHECK = ["bun", "run", "typecheck"]\n_CHECK = ["bun", "run", "other"]\n\nbun_script_test(\n    name = "check",\n    command = _CHECK,\n)\n',
        "packages/one/package.json": TYPECHECK,
      },
      "cannot read a bun_script_test that may run tsgo",
    ],
    [
      {
        "packages/one/BUILD.bazel":
          '_CHECK = ["bun", "run", "other"]\n_CHECK.clear()\n_CHECK.extend(["bun", "run", "typecheck"])\n\nbun_script_test(\n    name = "check",\n    command = _CHECK,\n)\n',
        "packages/one/package.json": manifest({ typecheck: "tsgo --noEmit", other: "echo other" }),
      },
      "cannot read a bun_script_test that may run tsgo",
    ],
    [
      {
        "packages/one/BUILD.bazel":
          '_CHECK = ["bun", "run", "other"]\n_ALIAS = _CHECK\n_ALIAS.clear()\n_ALIAS.extend(["bun", "run", "typecheck"])\n\nbun_script_test(\n    name = "check",\n    command = _CHECK,\n)\n',
        "packages/one/package.json": manifest({ typecheck: "tsgo --noEmit", other: "echo other" }),
      },
      "cannot read a bun_script_test that may run tsgo",
    ],
    [
      {
        "packages/one/BUILD.bazel":
          '_CHECK = {"command": ["bun", "run", "other"]}\n_CHECK["command"].clear()\n_CHECK["command"].extend(["bun", "run", "typecheck"])\n\nbun_script_test(\n    name = "check",\n    **_CHECK\n)\n',
        "packages/one/package.json": manifest({ typecheck: "tsgo --noEmit", other: "echo other" }),
      },
      "cannot read the directory of a bun_script_test",
    ],
    [
      {
        "packages/one/BUILD.bazel":
          'load("//pkg:lib.bzl", "SCRIPT")\n\nbun_script_test(\n    name = "check",\n    script = SCRIPT,\n)\n',
        "package.json": manifest({ other: "tsgo --noEmit" }),
      },
      "cannot read a bun_script_test that may run tsgo",
    ],
    [
      {
        "packages/one/BUILD.bazel":
          'load("//pkg:lib.bzl", "LIB")\n\nbun_script_test(\n    name = "check",\n    **LIB\n)\n',
      },
      "cannot read the directory of a bun_script_test",
    ],
    [
      {
        "packages/one/BUILD.bazel":
          'bun_script_test(\n    name = "check",\n    directory = DIRECTORY,\n)\n',
      },
      "cannot read the directory of a bun_script_test",
    ],
    [
      {
        "packages/one/BUILD.bazel":
          'bun_script_test(\n    name = "typecheck_" + NAME,\n    command = ["bun", "x", "tsgo", "--noEmit"],\n)\n',
      },
      "cannot read the name of a check that runs tsgo",
    ],
    [
      {
        "packages/one/BUILD.bazel":
          '[\n    bun_script_test(\n        name = name,\n        command = ["bun", "x", "tsgo", "--noEmit"],\n    )\n    for name in NAMES\n]\n',
      },
      "cannot read the name of a check that runs tsgo",
    ],
    [
      {
        "packages/one/BUILD.bazel":
          'load("//pkg:lib.bzl", "BEFORE")\n\nbun_script_test(\n    name = "e2e",\n    before = BEFORE,\n    command = ["bash", "e2e.sh"],\n)\n',
      },
      "cannot read the before script of a bun_script_test",
    ],
    [
      {
        "packages/one/BUILD.bazel":
          'bun_script_test(\n    name = "e2e",\n    before = "cd packages/one && " + STEP,\n    command = ["bash", "e2e.sh"],\n)\n',
      },
      "cannot read the before script of a bun_script_test",
    ],
    [
      {
        "packages/one/BUILD.bazel":
          '_test = bun_script_test\n\n_test(\n    name = "typecheck",\n)\n',
      },
      "uses bun_script_test other than by calling it",
    ],
    [
      {
        "bazel/macros.bzl": "def check(name):\n    bun_script_test(\n        name = name,\n    )\n",
      },
      "calls bun_script_test in a macro",
    ],
    [
      {
        "bazel/macros.bzl":
          'def check(name, before):\n    bun_script_test(\n        name = name,\n        before = before,\n        command = ["bun", "packages/one/check.ts"],\n    )\n',
      },
      "calls bun_script_test in a macro",
    ],
    [
      {
        "bazel/macros.bzl":
          'load("//bazel/bun:defs.bzl", script_test = "bun_script_test")\n\ndef check(name):\n    script_test(\n        name = name,\n    )\n',
      },
      "calls bun_script_test in a macro",
    ],
  ] as const) {
    const root = tree({ "BUILD.bazel": "", ...files });
    expect(() => typeChecks(root), refusal).toThrow(refusal);
  }
});

test("lists for each package the checks of other packages that compile its files", async () => {
  const root = tree({
    "BUILD.bazel": "",
    "packages/lib/BUILD.bazel": "",
    "packages/lib/nested/BUILD.bazel": "",
    "packages/reader/BUILD.bazel": `bun_script_test(
    name = "typecheck",
    command = ["bun", "x", "--no-install", "tsgo", "--noEmit", "--noResolve"],
)
`,
    "packages/other/BUILD.bazel": `bun_script_test(
    name = "typecheck",
    command = ["bun", "x", "--no-install", "tsgo", "--noEmit"],
)
`,
  });
  const listed: Run[] = [];
  const files: Record<string, string[]> = {
    "packages/reader": [
      "packages/reader/src/index.ts",
      "packages/lib/src/index.ts",
      "packages/lib/nested/deep/member.ts",
      "node_modules/@types/bun/index.d.ts",
      "../outside/index.d.ts",
    ],
    "packages/other": ["packages/other/index.ts", "tools/helper.ts"],
    "packages/referenced": ["packages/lib/nested/referenced.ts"],
  };
  const found = await readers(
    root,
    async (_, run) => {
      listed.push(run);
      return files[run.cwd];
    },
    async (_, run) =>
      run.cwd === "packages/other"
        ? [{ cwd: "packages/referenced", args: ["-p", "tsconfig.json"] }]
        : []
  );
  expect(found).toEqual({
    "": ["//packages/other:typecheck"],
    "packages/lib": ["//packages/reader:typecheck"],
    "packages/lib/nested": ["//packages/other:typecheck", "//packages/reader:typecheck"],
  });
  expect(listed).toContainEqual({ cwd: "packages/reader", args: ["--noEmit", "--noResolve"] });
  expect(listed).toContainEqual({ cwd: "packages/referenced", args: ["-p", "tsconfig.json"] });
});

test("lists each config once, whether a check or a reference reaches it", async () => {
  const root = tree({
    "BUILD.bazel": "",
    "packages/lib/BUILD.bazel": "",
    "packages/app/BUILD.bazel": `bun_script_test(
    name = "typecheck_web",
    command = ["bun", "x", "--no-install", "tsgo", "-p", "web/tsconfig.web.json", "--noEmit"],
)

bun_script_test(
    name = "typecheck_test",
    command = ["bun", "x", "--no-install", "tsgo", "-p", "web/tsconfig.test.json", "--noEmit"],
)
`,
    "packages/app/web/tsconfig.web.json": "{}",
    "packages/app/web/tsconfig.test.json": "{}",
  });
  const files: Record<string, string[]> = {
    "packages/app/web/tsconfig.web.json": ["packages/app/web/main.ts", "packages/lib/index.ts"],
    "packages/app/web/tsconfig.test.json": ["packages/app/web/main.test.ts"],
  };
  const config = (run: Run) => join(run.cwd, run.args[run.args.indexOf("-p") + 1]);
  const listed: string[] = [];
  const found = await readers(
    root,
    async (_, run) => {
      listed.push(config(run));
      return files[config(run)] ?? [];
    },
    async (_, run) =>
      config(run).endsWith("tsconfig.test.json")
        ? [{ cwd: "packages/app/web", args: ["-p", "tsconfig.web.json"] }]
        : []
  );
  expect(found).toEqual({
    "packages/lib": ["//packages/app:typecheck_test", "//packages/app:typecheck_web"],
  });
  expect(listed.sort()).toEqual([
    "packages/app/web/tsconfig.test.json",
    "packages/app/web/tsconfig.web.json",
  ]);
});

test("keeps a reference run apart when its other arguments differ from the run that listed the config", async () => {
  const root = tree({
    "BUILD.bazel": "",
    "packages/app/BUILD.bazel": `bun_script_test(
    name = "typecheck",
    command = ["bun", "x", "--no-install", "tsgo", "-p", "web/tsconfig.web.json", "--noEmit", "--noResolve"],
)
`,
    "packages/app/web/tsconfig.web.json": "{}",
  });
  const listed: Run[] = [];
  await readers(
    root,
    async (_, run) => {
      listed.push(run);
      return [];
    },
    async (_, run) =>
      run.cwd === "packages/app"
        ? [{ cwd: "packages/app/web", args: ["-p", "tsconfig.web.json"] }]
        : []
  );
  expect(listed).toEqual([
    { cwd: "packages/app", args: ["-p", "web/tsconfig.web.json", "--noEmit", "--noResolve"] },
    { cwd: "packages/app/web", args: ["-p", "tsconfig.web.json"] },
  ]);
});

test("reads a config's own references without running tsgo, and none that it extends", async () => {
  const root = tree({
    "packages/app/tsconfig.base.json": JSON.stringify({ references: [{ path: "../inherited" }] }),
    "packages/app/tsconfig.json": `{
  // JSONC, as tsgo reads it
  "extends": "./tsconfig.base.json",
  "references": [
    { "path": "web/tsconfig.web.json" },
    { "path": "../lib" },
  ],
}
`,
    "packages/app/web/tsconfig.web.json": "{}",
    "packages/lib/tsconfig.json": "{}",
    "packages/plain/tsconfig.json": `{ "compilerOptions": { "strict": true } }`,
    "packages/empty/tsconfig.json": "\n",
    "packages/comment/tsconfig.json": "// only a comment",
    "packages/block/tsconfig.json": "/* c */",
    "packages/odd/tsconfig.json": `{ "references": "../lib" }`,
  });
  expect(await references(root, { cwd: "packages/app", args: ["--noEmit"] })).toEqual([
    { cwd: "packages/app/web", args: ["-p", "tsconfig.web.json"] },
    { cwd: "packages/lib", args: ["-p", "tsconfig.json"] },
  ]);
  expect(await references(root, { cwd: "packages/plain", args: ["--noEmit"] })).toEqual([]);
  for (const cwd of ["packages/empty", "packages/comment", "packages/block"])
    expect(await references(root, { cwd, args: ["--noEmit"] })).toEqual([]);
  await expect(references(root, { cwd: "packages/odd", args: [] })).rejects.toThrow(
    'packages/odd/tsconfig.json: its references are not a list of { "path": ... }'
  );
  await expect(
    references(tree({ "tsconfig.json": `{ "references": [{ "path": "missing" }] }` }), {
      cwd: "",
      args: [],
    })
  ).rejects.toThrow("tsconfig.json references missing, which is no config");
});

test("runs tsgo in the call's directory with the call's arguments", async () => {
  const root = tree({
    "node_modules/.bin/tsgo": '#!/bin/sh\nprintf "%s\\n" "$(pwd)" "$@"\n',
    "packages/reader/src/index.ts": "",
  });
  chmodSync(join(root, "node_modules/.bin/tsgo"), 0o755);
  const files = await compiledFiles(root, {
    cwd: "packages/reader",
    args: ["--noEmit", "--noResolve"],
  });
  expect(files).toEqual([
    "packages/reader",
    "packages/reader/--noEmit",
    "packages/reader/--noResolve",
    "packages/reader/--listFilesOnly",
  ]);
});
