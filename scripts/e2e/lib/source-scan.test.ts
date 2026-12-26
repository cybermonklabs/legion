/** The source scan names, for every `.` or `source` command an e2e script runs, the file the
 *  shell reads there, or refuses the command by name. Each row plants scripts in a tree of its own,
 *  laid out as the checkout is, and reads what the scan read and refused.
 *
 *  A plant's text starts on its file's second line, under its `#!` line, so a refusal of the
 *  plant's first line is at `:2`. A plant marked `run` is executable, which the scan reads as a
 *  script that runs; any other is a library, whose caller is whichever script sources it. The scan
 *  is given only the plants marked `run` or `scanned`, so a library is read only where a source
 *  reaches it: given every plant, a row would count a library as read that no source reached.
 */

import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import { mkdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, join, relative } from "node:path";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { rowWaits } from "./row-waits";
import { controlPlantMark, fetchShfmtIn, type ScanAssumptions, scanSources } from "./source-scan";

rowWaits(55_000);
const trees = temporaryDirectories("source-scan");
// The parser is fetched into this file's own directory, which its afterAll removes: bun test runs
// no `exit` handler, so a directory of the scan's own would outlive the run. Under Bazel the shfmt
// tool names the parser in LEGION_TEST_SHFMT, and nothing is fetched.
const shfmtHome = temporaryDirectory("source-scan-shfmt");
beforeAll(() => fetchShfmtIn(shfmtHome));
afterAll(() => fetchShfmtIn(undefined));

interface Plant {
  readonly path: string;
  readonly text: string;
  readonly run?: boolean;
  readonly scanned?: boolean;
}

interface Scanned {
  /** Every file the scan read, under the tree. */
  readonly read: string[];
  /** Every refusal, as the scan writes it. */
  readonly refused: string[];
  /** Where each refusal is: `<path>:<line>`, or the path alone. */
  readonly refusedAt: string[];
}

/** Plants `plants` in a fresh tree and scans the ones marked `run` or `scanned`. */
function scan(plants: readonly Plant[], assumptions: ScanAssumptions = {}): Scanned {
  const tree = trees();
  mkdirSync(join(tree, "scripts", "e2e", "lib"), { recursive: true });
  for (const { path, text, run } of plants) {
    const file = join(tree, path);
    mkdirSync(dirname(file), { recursive: true });
    writeFileSync(file, `#!/usr/bin/env bash\n${text}\n${controlPlantMark}\n`, {
      mode: run === true ? 0o755 : 0o644,
    });
  }
  const scripts = plants
    .filter(({ run, scanned }) => run === true || scanned === true)
    .map(({ path }) => join(tree, path));
  const { read, refused } = scanSources(tree, scripts, assumptions);
  return {
    read: read.map((path) => relative(tree, path)).sort(),
    refused,
    refusedAt: refused.map((line) => /^[^:]+(?::\d+)?/.exec(line)?.[0] ?? line),
  };
}

/** A script that runs, at scripts/e2e/entry.sh, holding `lines`. */
const entry = (...lines: string[]): Plant => ({
  path: "scripts/e2e/entry.sh",
  text: lines.join("\n"),
  run: true,
});
/** A library at `path` that sources nothing. */
const library = (path: string): Plant => ({ path, text: ": a library" });
/** The checkout, as a script in scripts/e2e binds it. */
const bindRoot = 'root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)';
/** The script's own directory, bound to `dir`. */
const bindDir = 'dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)';

test("each script records its own sourced files, including a source reached from a shared function", () => {
  const tree = trees();
  const files = [
    ["scripts/e2e/a.sh", `${bindRoot}\n. "$root/scripts/e2e/lib/shared.sh"\nload`, 0o755],
    ["scripts/e2e/b.sh", `${bindRoot}\n. "$root/scripts/e2e/lib/shared.sh"\nload`, 0o755],
    ["scripts/e2e/c.sh", ":", 0o755],
    ["scripts/e2e/lib/shared.sh", 'load() { . "$root/scripts/e2e/lib/nested.sh"; }', 0o644],
    ["scripts/e2e/lib/nested.sh", ":", 0o644],
  ] as const;
  for (const [path, text, mode] of files) {
    const file = join(tree, path);
    mkdirSync(dirname(file), { recursive: true });
    writeFileSync(file, `#!/usr/bin/env bash\n${text}\n`, { mode });
  }
  const result = scanSources(
    tree,
    ["a.sh", "b.sh", "c.sh"].map((name) => join(tree, "scripts", "e2e", name))
  );
  expect(result.refused).toEqual([]);
  expect(
    result.readByScript.map(({ script, read }) => ({
      script: relative(tree, script),
      read: read.map((path) => relative(tree, path)).sort(),
    }))
  ).toEqual([
    {
      script: "scripts/e2e/a.sh",
      read: ["scripts/e2e/a.sh", "scripts/e2e/lib/nested.sh", "scripts/e2e/lib/shared.sh"],
    },
    {
      script: "scripts/e2e/b.sh",
      read: ["scripts/e2e/b.sh", "scripts/e2e/lib/nested.sh", "scripts/e2e/lib/shared.sh"],
    },
    { script: "scripts/e2e/c.sh", read: ["scripts/e2e/c.sh"] },
  ]);
});

test("source provenance does not reuse another library root's memo", () => {
  const tree = trees();
  const lib = join(tree, "scripts", "e2e", "lib");
  mkdirSync(lib, { recursive: true });
  const shared = join(lib, "shared.sh");
  const nested = join(lib, "nested.sh");
  const roots = ["a.sh", "b.sh"].map((name) => join(lib, name));
  writeFileSync(shared, `load() { . ${JSON.stringify(nested)}; }\n`);
  writeFileSync(nested, ":\n");
  for (const root of roots) writeFileSync(root, `. ${JSON.stringify(shared)}\nload\n`);
  const result = scanSources(tree, roots);
  expect(result.refused).toEqual([]);
  expect(result.readByScript.map(({ read }) => read.includes(nested))).toEqual([true, true]);
});

describe("evaluator source closure", () => {
  for (const command of [
    `bash -c '. "$1/demo.sh"' bash "$dir"`,
    `sh -ec -- '. "$1/demo.sh"' sh "$dir"`,
    `command -p bash -c '. "$1/demo.sh"' bash "$dir"`,
    `env -i bash -c '. "$1/demo.sh"' bash "$dir"`,
    `run() { "$@"; }; run bash -c '. "$1/demo.sh"' bash "$dir"`,
    `bash -c 'load() { . "$1/demo.sh"; }; load "$1"' bash "$dir"`,
    `mapfile -t -C 'load "$dir/demo.sh"' lines`,
    `readarray -c 1 -C 'load "$dir/demo.sh"' lines`,
  ]) {
    test(command, () => {
      const found = scan([
        entry(bindDir, 'load() { . "$1"; }', command),
        library("scripts/e2e/demo.sh"),
      ]);
      expect(found.refused).toEqual([]);
      expect(found.read).toEqual(["scripts/e2e/demo.sh", "scripts/e2e/entry.sh"]);
    });
  }

  test("a child shell keeps its zero and arguments and cannot change its parent's bindings", () => {
    const found = scan([
      entry(
        bindDir,
        `bash -c '. "$0"; . "$1"; dir=/elsewhere; cd /' "$dir/zero.sh" "$dir/one.sh"`,
        '. "$dir/parent.sh"'
      ),
      library("scripts/e2e/zero.sh"),
      library("scripts/e2e/one.sh"),
      library("scripts/e2e/parent.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toEqual([
      "scripts/e2e/entry.sh",
      "scripts/e2e/one.sh",
      "scripts/e2e/parent.sh",
      "scripts/e2e/zero.sh",
    ]);
  });

  test("callback arguments append the index and line after the callback's own operands", () => {
    const found = scan([entry(bindDir, 'load() { . "$2"; }', `mapfile -C 'load ignored' lines`)]);
    expect(found.refused).toHaveLength(1);
    expect(found.refused[0]).toContain('scripts/e2e/entry.sh:3: . "$2":');
    expect(found.read).toEqual(["scripts/e2e/entry.sh"]);
  });

  test("a callback's parent-shell writes remain possible without replacing the caller's arguments", () => {
    const found = scan([
      entry(
        bindDir,
        'set -- "$dir/parent.sh"',
        `mapfile -C 'dir="$(dirname "$1")/lib"; :' lines`,
        '. "$1"',
        '. "$dir/demo.sh"'
      ),
      library("scripts/e2e/parent.sh"),
      library("scripts/e2e/demo.sh"),
      library("scripts/e2e/lib/demo.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toContain("scripts/e2e/parent.sh");
    expect(found.read).toContain("scripts/e2e/demo.sh");
    expect(found.read).toContain("scripts/e2e/lib/demo.sh");
  });

  for (const command of ['bash -c "$program"', 'mapfile -C "$callback" lines', "bash -c 'if'"]) {
    test(`an unread evaluator program is refused: ${command}`, () => {
      const found = scan([entry(command)]);
      expect(found.refused).toHaveLength(1);
      expect(found.refusedAt).toEqual(["scripts/e2e/entry.sh:2"]);
      expect(found.read).toEqual(["scripts/e2e/entry.sh"]);
    });
  }

  test("callback option clusters and attached callback text reach the callback's source", () => {
    const found = scan([
      entry(bindDir, 'load() { . "$dir/demo.sh"; }', "readarray -tc1 -Cload lines"),
      library("scripts/e2e/demo.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toContain("scripts/e2e/demo.sh");
  });

  for (const command of [
    '"${prefix}al" "$program"',
    'command "${prefix}al" "$program"',
    'builtin "${prefix}al" "$program"',
  ]) {
    test(`a computed evaluator cannot omit a possible source: ${command}`, () => {
      const found = scan([entry(command)]);
      expect(found.refusedAt).toEqual(["scripts/e2e/entry.sh:2"]);
      expect(found.read).toEqual(["scripts/e2e/entry.sh"]);
    });
  }

  test("an unresolved source in child-shell command text names its invoking site", () => {
    const found = scan([entry(`bash -c '. "$1"' bash "$unknown"`)]);
    expect(found.refusedAt).toEqual(["scripts/e2e/entry.sh:2"]);
    expect(found.refused[0]).toContain('. "$1":');
  });

  test("a child shell cannot reuse a parent's unexported source binding", () => {
    const found = scan([
      entry(bindDir, `bash -c '. "$dir/demo.sh"'`),
      library("scripts/e2e/demo.sh"),
    ]);
    expect(found.refusedAt).toEqual(["scripts/e2e/entry.sh:3"]);
    expect(found.read).toEqual(["scripts/e2e/entry.sh"]);
  });

  test("an unknown callback keeps a named refusal and cannot leave a following source trusted", () => {
    const found = scan([
      entry(bindDir, 'mapfile -C "$callback" lines', '. "$dir/demo.sh"'),
      library("scripts/e2e/demo.sh"),
    ]);
    expect(found.refusedAt).toEqual(["scripts/e2e/entry.sh:3", "scripts/e2e/entry.sh:4"]);
    expect(found.read).toEqual(["scripts/e2e/entry.sh"]);
  });

  test("an evaluator never substitutes this host's files for a source outside the scanned tree", () => {
    const found = scan([entry("bash -c '. /etc/os-release'")]);
    expect(found.read).toEqual(["scripts/e2e/entry.sh"]);
    expect(found.refused).toEqual([
      "scripts/e2e/entry.sh:2: . /etc/os-release: an evaluator source outside the scanned tree is not a declared input",
    ]);
  });

  test("a child shell closes its deferred trap sources without binding the parent", () => {
    const found = scan([
      entry(
        bindDir,
        `bash -c 'trap '\\''load "$0"'\\'' EXIT; load() { . "$1"; }; dir=/elsewhere' "$dir/child.sh"`,
        '. "$dir/parent.sh"'
      ),
      library("scripts/e2e/child.sh"),
      library("scripts/e2e/parent.sh"),
    ]);
    expect(found.read).toContain("scripts/e2e/parent.sh");
    expect(found.read).toContain("scripts/e2e/child.sh");
  });
});

describe("joined source state converges", () => {
  test("a later possible call revisits a source under its widened caller state", () => {
    const found = scan([
      entry(
        bindDir,
        'load() { . "$dir/demo.sh"; }',
        'change() { dir="$dir/lib"; "$next"; }',
        '"$fn"'
      ),
      library("scripts/e2e/demo.sh"),
      library("scripts/e2e/lib/demo.sh"),
    ]);
    expect(found.read).toContain("scripts/e2e/demo.sh");
    expect(found.read).toContain("scripts/e2e/lib/demo.sh");
    expect(found.refused.some((refusal) => refusal.includes('. "$dir/demo.sh":'))).toBe(true);
  });

  test("a shared trap is read in each script's own source group", () => {
    const tree = trees();
    const shared = join(tree, "shared.sh");
    writeFileSync(shared, `trap '. "$target"' EXIT\n`);
    const roots = ["a", "b"].map((name) => {
      const target = join(tree, `${name}-library.sh`);
      writeFileSync(target, ":\n");
      const script = join(tree, `${name}.sh`);
      writeFileSync(script, `target=${JSON.stringify(target)}\n. ${JSON.stringify(shared)}\n`, {
        mode: 0o755,
      });
      return script;
    });
    const found = scanSources(tree, roots);
    expect(found.refused).toEqual([]);
    expect(
      found.readByScript.map(({ read }) => read.map((path) => relative(tree, path)).sort())
    ).toEqual([
      ["a-library.sh", "a.sh", "shared.sh"],
      ["b-library.sh", "b.sh", "shared.sh"],
    ]);
  });
});

describe("a source in any command position is read or named", () => {
  // A source is a command wherever one starts: after `;`, `&&` or `||`, in a branch, a loop, a
  // block or a function, and not only at the start of a line.
  const positions = [
    '. "$root/scripts/e2e/lib/a.sh"; . "$root/scripts/e2e/lib/b.sh"',
    'true && . "$root/scripts/e2e/lib/b.sh"',
    'false || . "$root/scripts/e2e/lib/b.sh"',
    'if true; then . "$root/scripts/e2e/lib/b.sh"; fi',
    'for _ in 1; do . "$root/scripts/e2e/lib/b.sh"; done',
    '{ . "$root/scripts/e2e/lib/b.sh"; }',
    'load() { . "$root/scripts/e2e/lib/b.sh"; }; load',
  ];

  test("a source later in a command list is read", () => {
    for (const position of positions) {
      const found = scan([
        entry(bindRoot, position),
        library("scripts/e2e/lib/a.sh"),
        library("scripts/e2e/lib/b.sh"),
      ]);
      expect({ position, read: found.read.includes("scripts/e2e/lib/b.sh") }).toEqual({
        position,
        read: true,
      });
      expect({ position, refused: found.refused }).toEqual({ position, refused: [] });
    }
  });

  test("a source later in a command list that names no file it can know is refused at its line", () => {
    for (const position of positions) {
      const unknown = position.replaceAll("$root/scripts/e2e/lib/b.sh", "$elsewhere/b.sh");
      const found = scan([entry(bindRoot, unknown), library("scripts/e2e/lib/a.sh")]);
      expect({ unknown, refusedAt: found.refusedAt }).toEqual({
        unknown,
        refusedAt: ["scripts/e2e/entry.sh:3"],
      });
    }
  });
});

describe("quoted text and heredoc content are not commands", () => {
  // A jq program or a Python heredoc holds lines that start with `.` or `source` and are no
  // commands. The line reader refused them, so the next script to embed one failed the guard.
  test("a jq program and a heredoc are read as text, and the source after them is read", () => {
    const found = scan([
      entry(
        bindRoot,
        "jq -n '",
        "  . as $runs",
        "  | . + {seen: true}",
        "'",
        "python3 - <<'PY'",
        'source = "not a library"',
        "PY",
        '. "$root/scripts/e2e/lib/a.sh"'
      ),
      library("scripts/e2e/lib/a.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toEqual(["scripts/e2e/entry.sh", "scripts/e2e/lib/a.sh"]);
  });
});

describe("a variable holds at a source what the shell gives it there", () => {
  // A library sources a path on a variable its caller bound, and binds the same variable again
  // below the source. Bash reads the file in the caller's directory.
  test("a library reads the binding its caller gave, not an assignment below the source", () => {
    const found = scan([
      entry(bindDir, '. "$dir/lib/user.sh"'),
      { path: "scripts/e2e/lib/user.sh", text: `. "$dir/demo.sh"\n${bindDir}` },
      library("scripts/e2e/demo.sh"),
      library("scripts/e2e/lib/demo.sh"),
    ]);
    expect(found.read).toContain("scripts/e2e/demo.sh");
    expect(found.read).not.toContain("scripts/e2e/lib/demo.sh");
  });

  test("a variable bound only below the source is refused", () => {
    const found = scan([entry('. "$dir/demo.sh"', bindDir), library("scripts/e2e/demo.sh")]);
    expect(found.refusedAt).toEqual(["scripts/e2e/entry.sh:2"]);
  });

  test("a variable bound in one branch is refused, and one bound alike in both is read", () => {
    const one = scan([
      entry(`if [ -n "\${X:-}" ]; then ${bindDir}; fi`, '. "$dir/demo.sh"'),
      library("scripts/e2e/demo.sh"),
    ]);
    expect(one.refusedAt).toEqual(["scripts/e2e/entry.sh:3"]);
    const both = scan([
      entry(`if [ -n "\${X:-}" ]; then ${bindDir}; else ${bindDir}; fi`, '. "$dir/demo.sh"'),
      library("scripts/e2e/demo.sh"),
    ]);
    expect(both.refused).toEqual([]);
    expect(both.read).toContain("scripts/e2e/demo.sh");
  });

  test("equal namerefs declared in separate branches retain their shared array's source path", () => {
    const found = scan([
      entry(
        bindDir,
        'dirs=("$dir/lib")',
        'if [ -n "${X:-}" ]; then declare -n selected=dirs; else declare -n selected=dirs; fi',
        '. "${selected[0]}/demo.sh"'
      ),
      library("scripts/e2e/lib/demo.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toEqual(["scripts/e2e/entry.sh", "scripts/e2e/lib/demo.sh"]);
  });

  test("a variable bound in a function is bound once the function runs, and not before", () => {
    const uncalled = scan([
      entry(`set_dir() { ${bindDir}; }`, '. "$dir/demo.sh"'),
      library("scripts/e2e/demo.sh"),
    ]);
    expect(uncalled.refusedAt).toEqual(["scripts/e2e/entry.sh:3"]);
    const called = scan([
      entry(`set_dir() { ${bindDir}; }`, "set_dir", '. "$dir/demo.sh"'),
      library("scripts/e2e/demo.sh"),
    ]);
    expect(called.refused).toEqual([]);
    expect(called.read).toContain("scripts/e2e/demo.sh");
  });

  // A function runs only where something calls it, so a source in one nothing calls is never run:
  // bash reads no file there, and the scan neither reads nor refuses one.
  test("a source in a function is read with the binding at its call, and not run where nothing calls it", () => {
    const called = scan([
      entry('load() { . "$dir/demo.sh"; }', bindDir, "load"),
      library("scripts/e2e/demo.sh"),
    ]);
    expect(called.refused).toEqual([]);
    expect(called.read).toContain("scripts/e2e/demo.sh");
    const uncalled = scan([
      entry('load() { . "$dir/demo.sh"; }', bindDir),
      library("scripts/e2e/demo.sh"),
    ]);
    expect(uncalled.refused).toEqual([]);
    expect(uncalled.read).toEqual(["scripts/e2e/entry.sh"]);
  });

  test("the last binding before the source is the one read", () => {
    const last = scan([
      entry("dir=/no/such/directory", bindDir, '. "$dir/demo.sh"'),
      library("scripts/e2e/demo.sh"),
    ]);
    expect(last.refused).toEqual([]);
    expect(last.read).toContain("scripts/e2e/demo.sh");
    const reversed = scan([
      entry(bindDir, "dir=/no/such/directory", '. "$dir/demo.sh"'),
      library("scripts/e2e/demo.sh"),
    ]);
    expect(reversed.refusedAt).toEqual(["scripts/e2e/entry.sh:4"]);
  });

  test("a binding in a subshell or a loop does not reach the source after it", () => {
    for (const binding of [`( ${bindDir} )`, `for _ in 1; do ${bindDir}; done`]) {
      const found = scan([entry(binding, '. "$dir/demo.sh"'), library("scripts/e2e/demo.sh")]);
      expect({ binding, refusedAt: found.refusedAt }).toEqual({
        binding,
        refusedAt: ["scripts/e2e/entry.sh:3"],
      });
    }
  });

  // A script that binds a variable to a value the environment may give, `${NAME:-default}`, is not
  // read as its default: the scan would read this tree's libraries for a run that reads another's.
  test("a value the environment may give is not known, and a default given where it is empty is", () => {
    const environment = scan([
      entry(
        `dir=\${ELSEWHERE_DIR:-$(cd "$(dirname "\${BASH_SOURCE[0]}")" && pwd -P)}`,
        '. "$dir/demo.sh"'
      ),
      library("scripts/e2e/demo.sh"),
    ]);
    expect(environment.refused).toEqual([
      'scripts/e2e/entry.sh:3: . "$dir/demo.sh": $ELSEWHERE_DIR comes from the environment where it is set, so ${ELSEWHERE_DIR:-…} is not known here',
    ]);
    const empty = scan([
      entry(
        "given=",
        `dir=\${given:-$(cd "$(dirname "\${BASH_SOURCE[0]}")" && pwd -P)}`,
        '. "$dir/demo.sh"'
      ),
      library("scripts/e2e/demo.sh"),
    ]);
    expect(empty.refused).toEqual([]);
    expect(empty.read).toContain("scripts/e2e/demo.sh");
  });

  // A variable the scan is told is unset is empty until the walk binds it, so a default it is given
  // with `:-` reads the default arm, which is what a run reads where the caller sets nothing.
  test("a variable the scan is told is unset reads the default arm of its default value", () => {
    const plants = [
      entry(
        'root=${ROOT_FROM_ENVIRONMENT:-$(cd "$(dirname "$0")/../.." && pwd)}',
        '. "$root/scripts/e2e/lib/demo.sh"'
      ),
      library("scripts/e2e/lib/demo.sh"),
    ];
    const told = scan(plants, { unset: ["ROOT_FROM_ENVIRONMENT"] });
    expect(told.refused).toEqual([]);
    expect(told.read).toContain("scripts/e2e/lib/demo.sh");
    expect(scan(plants).refusedAt).toEqual(["scripts/e2e/entry.sh:3"]);
  });

  // `read`, `for`, `printf -v` and `getopts` give a variable a value no text of the script holds.
  // The same word in text a command prints gives nothing.
  test("a value given by read, for, printf -v or getopts is not known, and the word read in text gives none", () => {
    for (const second of [
      "read -r dir </dev/null",
      "if ! read -r dir </dev/null; then exit 1; fi",
      "for dir in /a /b; do :; done",
      'printf -v dir "%s" /elsewhere',
      "getopts a: dir",
    ]) {
      const found = scan([
        entry(bindDir, second, '. "$dir/demo.sh"'),
        library("scripts/e2e/demo.sh"),
      ]);
      expect({ second, refusedAt: found.refusedAt }).toEqual({
        second,
        refusedAt: ["scripts/e2e/entry.sh:4"],
      });
    }
    const text = scan([
      entry(bindDir, 'echo "could not read the file dir names"', '. "$dir/demo.sh"'),
      library("scripts/e2e/demo.sh"),
    ]);
    expect(text.refused).toEqual([]);
    expect(text.read).toContain("scripts/e2e/demo.sh");
  });

  // An `eval` runs text the scan does not parse, which may source a library or bind any variable,
  // so the eval itself is refused by name and nothing is known after it.
  test("an eval is refused by name, and no binding is known after it", () => {
    const found = scan([
      entry(bindDir, 'eval "dir=/elsewhere"', '. "$dir/demo.sh"'),
      library("scripts/e2e/demo.sh"),
    ]);
    expect(found.refused).toEqual([
      'scripts/e2e/entry.sh:3: eval "dir=/elsewhere": eval runs text this scan does not parse, which may source a library',
      'scripts/e2e/entry.sh:4: . "$dir/demo.sh": $dir is not known here: eval ran before here (scripts/e2e/entry.sh:3)',
    ]);
  });

  // A script sees its aliases only once it turns expand_aliases on, and then a word may stand for
  // `.` or `source`: the turning on is refused by name.
  test("a script that turns on aliases is refused by name", () => {
    const found = scan([
      entry(bindDir, "shopt -s expand_aliases", "alias load=source", 'load "$dir/demo.sh"'),
      library("scripts/e2e/demo.sh"),
    ]);
    expect(found.refused).toEqual([
      "scripts/e2e/entry.sh:3: shopt -s expand_aliases: an alias may name a source, and this scan does not follow aliases",
    ]);
  });
});

describe("$0 and the checkout are proved at each source", () => {
  // `$0` is the script that runs. In a library another script sources, it is that script, not
  // the library, so a library's `$(dirname "$0")` names its caller's directory.
  test("$0 in a sourced library is its caller", () => {
    const found = scan([
      entry(bindRoot, '. "$root/scripts/e2e/lib/user.sh"'),
      { path: "scripts/e2e/lib/user.sh", text: '. "$(dirname "$0")/demo.sh"' },
      library("scripts/e2e/demo.sh"),
      library("scripts/e2e/lib/demo.sh"),
    ]);
    expect(found.read).toContain("scripts/e2e/demo.sh");
    expect(found.read).not.toContain("scripts/e2e/lib/demo.sh");
  });

  test("$0 in a script that runs is the script itself", () => {
    const found = scan([
      entry('. "$(dirname "$0")/lib/demo.sh"'),
      library("scripts/e2e/lib/demo.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toContain("scripts/e2e/lib/demo.sh");
  });

  test("$0 in a library no script of the tree sources is refused", () => {
    const found = scan([
      { path: "scripts/e2e/lib/alone.sh", text: '. "$(dirname "$0")/demo.sh"', scanned: true },
      library("scripts/e2e/lib/demo.sh"),
    ]);
    expect(found.refusedAt).toEqual(["scripts/e2e/lib/alone.sh:2"]);
  });

  test("$root is read through the binding its caller gave, and refused where nothing bound it", () => {
    const user = { path: "scripts/e2e/lib/user.sh", text: '. "$root/scripts/e2e/lib/demo.sh"' };
    const bound = scan([
      entry(bindRoot, '. "$root/scripts/e2e/lib/user.sh"'),
      user,
      library("scripts/e2e/lib/demo.sh"),
    ]);
    expect(bound.refused).toEqual([]);
    expect(bound.read).toContain("scripts/e2e/lib/demo.sh");
    const unbound = scan([
      entry('. "$(dirname "${BASH_SOURCE[0]}")/lib/user.sh"'),
      user,
      library("scripts/e2e/lib/demo.sh"),
    ]);
    expect(unbound.refusedAt).toEqual(["scripts/e2e/lib/user.sh:2"]);
    const elsewhere = scan([
      entry("root=/no/such/tree", '. "$(dirname "${BASH_SOURCE[0]}")/lib/user.sh"'),
      user,
      library("scripts/e2e/lib/demo.sh"),
    ]);
    expect(elsewhere.refusedAt).toEqual(["scripts/e2e/lib/user.sh:2"]);
  });
});

describe("a path relative to the working directory is proved or refused", () => {
  test("a path built on the script's own path is refused after the script changes directory", () => {
    const found = scan([
      entry("cd /", '. "$(dirname "${BASH_SOURCE[0]}")/lib/demo.sh"'),
      library("scripts/e2e/lib/demo.sh"),
    ]);
    expect(found.refusedAt).toEqual(["scripts/e2e/entry.sh:3"]);
  });

  test("a directory bound before the change, and a change in a subshell, still read", () => {
    for (const lines of [
      [bindRoot, "cd /", '. "$root/scripts/e2e/lib/demo.sh"'],
      ["( cd / )", '. "$(dirname "${BASH_SOURCE[0]}")/lib/demo.sh"'],
    ]) {
      const found = scan([entry(...lines), library("scripts/e2e/lib/demo.sh")]);
      expect({ lines, refused: found.refused }).toEqual({ lines, refused: [] });
      expect(found.read).toContain("scripts/e2e/lib/demo.sh");
    }
  });

  test("a relative path, which the shell reads from the working directory, is refused", () => {
    const found = scan([
      entry(". ./lib/demo.sh", ". lib/demo.sh"),
      library("scripts/e2e/lib/demo.sh"),
    ]);
    expect(found.refusedAt).toEqual(["scripts/e2e/entry.sh:2", "scripts/e2e/entry.sh:3"]);
  });
});

describe("the word the shell reads is the word read", () => {
  test("a quoted part with more of the word after it names the whole word", () => {
    const found = scan([
      entry(
        bindRoot,
        '. "$root/scripts/e2e/lib/demo.sh"x',
        `. "$root/scripts/e2e/lib/demo.sh"'.bak'`
      ),
      library("scripts/e2e/lib/demo.sh"),
    ]);
    expect(found.refusedAt).toEqual(["scripts/e2e/entry.sh:3", "scripts/e2e/entry.sh:4"]);
    expect(found.read).toEqual(["scripts/e2e/entry.sh"]);
  });

  test("a path that reaches a directory is refused", () => {
    const found = scan([
      entry(bindRoot, '. "$root/scripts/e2e/lib"'),
      library("scripts/e2e/lib/demo.sh"),
    ]);
    expect(found.refusedAt).toEqual(["scripts/e2e/entry.sh:3"]);
    expect(found.read).toEqual(["scripts/e2e/entry.sh"]);
  });

  test("a script the parser cannot read is refused by name", () => {
    const found = scan([entry('. "$root/scripts/e2e/lib/demo.sh')]);
    expect(found.refusedAt).toEqual(["scripts/e2e/entry.sh"]);
  });
});

describe("a refusal says why", () => {
  // One scan per case: after a source it refuses, the scan knows no binding, so a later case in
  // the same script would be refused for that reason rather than its own.
  test("each refusal names the command and the reason", () => {
    const cases: [string, string][] = [
      ['. "$elsewhere/a.sh"', '. "$elsewhere/a.sh": $elsewhere holds nothing known here'],
      [
        '. "$root/scripts/e2e/lib/no-such.sh"',
        '. "$root/scripts/e2e/lib/no-such.sh": names no regular file',
      ],
      [". ./lib/demo.sh", ". ./lib/demo.sh: a relative path reads the working directory"],
      [
        'cd /; . "$(dirname "${BASH_SOURCE[0]}")/lib/demo.sh"',
        '. "$(dirname "${BASH_SOURCE[0]}")/lib/demo.sh": its path is relative to a working directory the script changed',
      ],
    ];
    for (const [source, refusal] of cases) {
      const found = scan([entry(bindRoot, source), library("scripts/e2e/lib/demo.sh")]);
      expect(found.refused).toEqual([`scripts/e2e/entry.sh:3: ${refusal}`]);
    }
    // After a refused source nothing is known, and the refusal of what follows says so.
    const after = scan([
      entry(bindRoot, '. "$elsewhere/a.sh"', '. "$root/scripts/e2e/lib/demo.sh"'),
    ]);
    expect(after.refused).toEqual([
      'scripts/e2e/entry.sh:3: . "$elsewhere/a.sh": $elsewhere holds nothing known here',
      'scripts/e2e/entry.sh:4: . "$root/scripts/e2e/lib/demo.sh": $root is not known here: a source before here could not be read (scripts/e2e/entry.sh:3)',
    ]);
  });
});

// Each shape below hides a source from a reader that takes `.` or `source` only at a line's start,
// though bash runs it as a source. Each row holds one: read where the scan can know the file,
// refused by name where it cannot.
describe("every shape that hides a source from a line reader is read or refused", () => {
  /** The one refusal a plant must give, by where it is, or that it is read without one. */
  const refusedAtLine = (lines: string[], at: number) => {
    const found = scan([entry(...lines), library("scripts/e2e/lib/demo.sh")]);
    return { lines, refusedAt: found.refusedAt, at: `scripts/e2e/entry.sh:${at}` };
  };

  test("a source in a substitution of a declaration, a loop's words, a redirection or a test is refused", () => {
    const hidden = '. "$elsewhere/demo.sh"';
    for (const lines of [
      [`export v=$(${hidden}; echo)`],
      [`f() { local v=$(${hidden}; echo); }`, "f"],
      [`for v in $(${hidden}; echo); do :; done`],
      [`while read -r v; do :; done < <(${hidden}; echo)`],
      [`[[ -n $(${hidden}) ]]`],
      [`case $(${hidden}) in *) : ;; esac`],
      [`cat <<EOF\n$(${hidden})\nEOF`],
    ]) {
      const found = scan([entry(...lines), library("scripts/e2e/lib/demo.sh")]);
      expect({ lines, refusedAt: found.refusedAt }).toEqual({
        lines,
        refusedAt: [`scripts/e2e/entry.sh:${lines[0]?.startsWith("cat") ? 3 : 2}`],
      });
    }
  });

  test('a source behind a command named by a known value, a "$@" wrapper or command -p is read', () => {
    const lib = '"$root/scripts/e2e/lib/demo.sh"';
    for (const lines of [
      [bindRoot, "src=source", `"$src" ${lib}`],
      [bindRoot, 'quietly() { "$@"; }', `quietly . ${lib}`],
      [bindRoot, 'run_after() { shift; "$@"; }', `run_after ignored source ${lib}`],
      [bindRoot, `command -p . ${lib}`],
      [bindRoot, `builtin source ${lib}`],
    ]) {
      const found = scan([entry(...lines), library("scripts/e2e/lib/demo.sh")]);
      expect({
        lines,
        refused: found.refused,
        read: found.read.includes("scripts/e2e/lib/demo.sh"),
      }).toEqual({
        lines,
        refused: [],
        read: true,
      });
    }
  });

  test("a command named by a value the scan does not know is refused where it may be a source of a file", () => {
    const found = scan([
      entry('"$unknown_command" "$unknown_file"'),
      library("scripts/e2e/lib/demo.sh"),
    ]);
    expect(found.refused).toEqual([
      'scripts/e2e/entry.sh:2: "$unknown_command" "$unknown_file": its name may be `source`: $unknown_command holds nothing known here',
    ]);
    // An option after it is one `source` refuses as invalid, and a path in its own name, as in
    // "$work/bin/tool", is one `.` and `source` never are.
    const notSource = scan([
      entry(
        '"$unknown_command" --version',
        '"$work/bin/tool" "$unknown_file"',
        "tool=$(command -v tool)",
        '"$tool" "$unknown_file"'
      ),
    ]);
    expect(notSource.refused).toEqual([]);
  });

  test("a function defined in both arms of an if has both bodies walked at its call", () => {
    const found = scan([
      entry(
        bindRoot,
        `if [ -n "\${X:-}" ]; then load() { . "$root/scripts/e2e/lib/a.sh"; }; else load() { . "$root/scripts/e2e/lib/b.sh"; }; fi`,
        "load"
      ),
      library("scripts/e2e/lib/a.sh"),
      library("scripts/e2e/lib/b.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toEqual([
      "scripts/e2e/entry.sh",
      "scripts/e2e/lib/a.sh",
      "scripts/e2e/lib/b.sh",
    ]);
  });

  test("a loop body that rebinds through a function or a sourced file refuses the source it changes", () => {
    for (const rebind of ["set_dir() { dir=/elsewhere; }", ""]) {
      const lines = [
        bindRoot,
        rebind || ": no function",
        'dir="$root/scripts/e2e/lib"',
        `for _ in 1 2; do . "$dir/demo.sh"; ${rebind ? "set_dir" : '. "$root/scripts/e2e/lib/rebind.sh"'}; done`,
      ];
      const found = scan([
        entry(...lines),
        library("scripts/e2e/lib/demo.sh"),
        { path: "scripts/e2e/lib/rebind.sh", text: "dir=/elsewhere" },
      ]);
      expect({ rebind, refusedAt: found.refusedAt }).toEqual({
        rebind,
        refusedAt: ["scripts/e2e/entry.sh:5"],
      });
      expect(found.read).toContain("scripts/e2e/lib/demo.sh");
    }
  });

  test("shopt -s lastpipe is refused by name", () => {
    expect(
      refusedAtLine([bindRoot, "shopt -s lastpipe", "echo /elsewhere | read -r dir"], 3)
    ).toEqual(expect.objectContaining({ refusedAt: ["scripts/e2e/entry.sh:3"] }));
  });

  test("a function a substitution in a declaration calls is called, with the bindings there", () => {
    const found = scan([
      entry(
        bindRoot,
        'load() { . "$root/scripts/e2e/lib/demo.sh"; }',
        "g() { local out=$(load); }",
        "g"
      ),
      library("scripts/e2e/lib/demo.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toContain("scripts/e2e/lib/demo.sh");
  });

  test("a short-circuit join keeps both caller and taken source paths", () => {
    for (const op of ["&&", "||"]) {
      const found = scan([
        entry(
          bindDir,
          'path="$dir/caller.sh"',
          `test -n "$choice" ${op} path="$dir/taken.sh"`,
          '. "$path"'
        ),
        library("scripts/e2e/caller.sh"),
        library("scripts/e2e/taken.sh"),
      ]);
      expect({ op, refused: found.refused, read: found.read }).toEqual({
        op,
        refused: [],
        read: ["scripts/e2e/caller.sh", "scripts/e2e/entry.sh", "scripts/e2e/taken.sh"],
      });
    }
  });

  test("a case join keeps the untaken path and isolates each arm's bindings", () => {
    const found = scan([
      entry(
        bindDir,
        'path="$dir/caller.sh"',
        'case "$choice" in a) path="$dir/first.sh" ;; b) path="$dir/second.sh" ;; esac',
        '. "$path"'
      ),
      library("scripts/e2e/caller.sh"),
      library("scripts/e2e/first.sh"),
      library("scripts/e2e/second.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toEqual([
      "scripts/e2e/caller.sh",
      "scripts/e2e/entry.sh",
      "scripts/e2e/first.sh",
      "scripts/e2e/second.sh",
    ]);
  });

  test("repeated function syntax uses each call's local binding and restores the caller", () => {
    const found = scan([
      entry(
        bindDir,
        'path="$dir/caller.sh"',
        'load() { local path="$1"; : "$(. "$path")"; }',
        'load "$dir/first.sh"',
        'load "$dir/second.sh"',
        '. "$path"'
      ),
      library("scripts/e2e/caller.sh"),
      library("scripts/e2e/first.sh"),
      library("scripts/e2e/second.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toEqual([
      "scripts/e2e/caller.sh",
      "scripts/e2e/entry.sh",
      "scripts/e2e/first.sh",
      "scripts/e2e/second.sh",
    ]);
  });

  test("builtin and command in front of eval, cd, read and printf -v are read through", () => {
    for (const [second, at] of [
      [`builtin eval '. "$dir/demo.sh"'`, 4],
      [`command eval '. "$dir/demo.sh"'`, 4],
      ["command cd /", 5],
      ["command read -r dir </dev/null", 5],
      ["builtin printf -v dir %s /elsewhere", 5],
    ] as const) {
      const lines = [bindRoot, 'dir="$root/scripts/e2e/lib"', second, '. "$dir/demo.sh"'];
      if (second === "command cd /") lines[3] = '. "$(dirname "${BASH_SOURCE[0]}")/lib/demo.sh"';
      const found = scan([entry(...lines), library("scripts/e2e/lib/demo.sh")]);
      expect({ second, refusedAt: found.refusedAt.slice(0, 1) }).toEqual({
        second,
        refusedAt: [`scripts/e2e/entry.sh:${at}`],
      });
    }
  });

  // A trap runs when its signal comes, which is after it is set and at the latest at the script's
  // end, so its text is walked with what holds both where it was set and at the end.
  test("a trap's text is walked with what holds where it was set and at the end", () => {
    const found = scan([
      entry(bindRoot, `trap '. "$root/scripts/e2e/lib/demo.sh"' EXIT`),
      library("scripts/e2e/lib/demo.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toContain("scripts/e2e/lib/demo.sh");
    const rebound = scan([
      entry(
        bindRoot,
        'dir="$root/scripts/e2e/lib"',
        `trap '. "$dir/demo.sh"' EXIT`,
        'dir="$root/scripts/e2e"'
      ),
      library("scripts/e2e/demo.sh"),
      library("scripts/e2e/lib/demo.sh"),
    ]);
    expect(rebound.refused).toEqual([]);
    expect(rebound.read).toEqual([
      "scripts/e2e/demo.sh",
      "scripts/e2e/entry.sh",
      "scripts/e2e/lib/demo.sh",
    ]);
    const unknownText = scan([entry('trap "$cleanup_text" EXIT')]);
    expect(unknownText.refused).toEqual([
      'scripts/e2e/entry.sh:2: trap "$cleanup_text" EXIT: a trap\'s text this scan does not know may source a library; $cleanup_text holds nothing known here',
    ]);
  });

  // A double-quoted trap text is expanded where the trap is set. An expansion that is one shell
  // word, as `printf %q` and `mktemp` print, cannot end a command in it, so the text is read with
  // that word in its place; any other expansion may, so the trap is refused.
  test("a trap's text holding a printf %q or mktemp word is read, and one holding any other expansion is refused", () => {
    const opaque = scan([
      entry(
        bindRoot,
        'q=$(printf %q "$tmp")',
        "t=$(mktemp)",
        'trap "rm -f $q $t; . \\"$root/scripts/e2e/lib/demo.sh\\"" EXIT'
      ),
      library("scripts/e2e/lib/demo.sh"),
    ]);
    expect(opaque.refused).toEqual([]);
    expect(opaque.read).toContain("scripts/e2e/lib/demo.sh");
    const other = scan([entry('trap "rm -f $unknown_path" EXIT')]);
    expect(other.refusedAt).toEqual(["scripts/e2e/entry.sh:2"]);
  });

  // A `case` branch runs only where its patterns match the word, so a variable the case tests
  // holds there a value they match. A loop that unsets every caller variable of some prefixes
  // leaves the script's own variables as they were; one that unsets any variable may empty them.
  test("a case branch narrows the variable it tests, so an unset it guards leaves other variables", () => {
    const sweep = (guarded: boolean) => [
      bindRoot,
      "for variable in $(compgen -e); do",
      guarded
        ? '  case $variable in DISPATCH_* | ENVOY_*) unset "$variable" ;; esac'
        : '  unset "$variable"',
      "done",
      '. "$root/scripts/e2e/lib/demo.sh"',
    ];
    const guarded = scan([entry(...sweep(true)), library("scripts/e2e/lib/demo.sh")]);
    expect(guarded.refused).toEqual([]);
    expect(guarded.read).toContain("scripts/e2e/lib/demo.sh");
    const open = scan([entry(...sweep(false)), library("scripts/e2e/lib/demo.sh")]);
    expect(open.refused).toEqual([
      'scripts/e2e/entry.sh:6: . "$root/scripts/e2e/lib/demo.sh": names no regular file',
    ]);
  });

  test("an arithmetic word is one argument, and `mise which` names a program", () => {
    const found = scan([
      entry(
        bindRoot,
        'wait_for() { shift 2; "$@"; }',
        'wait_for $((1 + 1)) label . "$root/scripts/e2e/lib/demo.sh"',
        "gh_bin=$(mise which gh)",
        '"$gh_bin" api graphql'
      ),
      library("scripts/e2e/lib/demo.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toContain("scripts/e2e/lib/demo.sh");
  });

  // `$$` and `$?` are always a number, and `$!` a number or nothing: a command one names is
  // neither `source` nor a function the script holds.
  test("a command named by $$, $? or $! is neither source nor a function", () => {
    for (const special of ["$$", "$?", "$!"]) {
      const found = scan([
        entry(bindRoot, 'load() { . "$root/scripts/e2e/lib/demo.sh"; }', `"${special}" file`),
      ]);
      expect(found.refused).toEqual([]);
      expect(found.read).toEqual(["scripts/e2e/entry.sh"]);
    }
  });

  // A variable of the environment the scan is told names a program is that program as a command,
  // and never `source`; without that, a command it names may be `source` of a file.
  test("a command named by a program the environment names is that program", () => {
    const lines = ["kind_bin=${LEGION_E2E_KIND:-kind}", '"$kind_bin" create cluster'];
    expect(scan([entry(...lines)], { programs: ["LEGION_E2E_KIND"] }).refused).toEqual([]);
    expect(scan([entry(...lines)]).refusedAt).toEqual(["scripts/e2e/entry.sh:3"]);
  });

  test("a nameref, and a binding target only its call names, bind the variable they name", () => {
    for (const [lines, at] of [
      [
        [
          bindRoot,
          'dir="$root/scripts/e2e/lib"',
          "declare -n ref=dir",
          "ref=/elsewhere",
          '. "$dir/demo.sh"',
        ],
        6,
      ],
      [
        [
          bindRoot,
          'dir="$root/scripts/e2e/lib"',
          'set_var() { printf -v "$1" %s /elsewhere; }',
          "set_var dir",
          '. "$dir/demo.sh"',
        ],
        6,
      ],
      [
        [
          bindRoot,
          'dir="$root/scripts/e2e/lib"',
          'set_var() { declare -g "$1=$2"; }',
          "set_var dir /elsewhere",
          '. "$dir/demo.sh"',
        ],
        6,
      ],
      [
        [
          bindRoot,
          'dir="$root/scripts/e2e/lib"',
          'printf -v "$unknown_name" %s /elsewhere',
          '. "$dir/demo.sh"',
        ],
        5,
      ],
      [
        [
          bindRoot,
          'dir="$root/scripts/e2e/lib"',
          'set_var() { read -r "$1" </dev/null; }',
          "set_var dir",
          '. "$dir/demo.sh"',
        ],
        6,
      ],
    ] as const) {
      const found = scan([entry(...lines), library("scripts/e2e/lib/demo.sh")]);
      expect({ lines, refusedAt: found.refusedAt }).toEqual({
        lines,
        refusedAt: [`scripts/e2e/entry.sh:${at}`],
      });
    }
  });

  // The walk reads each of these as bash runs it, past what a command's own words say.
  test("a command named by a known value runs the function it names, and the binding that leaves is read", () => {
    const found = scan([
      entry(bindDir, "set_dir() { dir=/elsewhere; }", "fn=set_dir", '"$fn"', '. "$dir/demo.sh"'),
      library("scripts/e2e/demo.sh"),
    ]);
    expect(found.refused).toEqual([
      'scripts/e2e/entry.sh:6: . "$dir/demo.sh": names no regular file',
    ]);
  });

  test("a path read out of an array's first word is read", () => {
    const found = scan([
      entry(
        `dirs=("$(cd "$(dirname "\${BASH_SOURCE[0]}")" && pwd -P)" /elsewhere)`,
        '. "${dirs[0]}/demo.sh"'
      ),
      library("scripts/e2e/demo.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toContain("scripts/e2e/demo.sh");
  });

  // Where the branches before a source leave a variable any of a few known values, the scan reads
  // the file each names, and refuses one that names no file.
  test("a source on a variable two branches bound differently reads both files", () => {
    const found = scan([
      entry(
        bindRoot,
        `if [ -n "\${X:-}" ]; then dir="$root/scripts/e2e"; else dir="$root/scripts/e2e/lib"; fi`,
        '. "$dir/demo.sh"'
      ),
      library("scripts/e2e/demo.sh"),
      library("scripts/e2e/lib/demo.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toEqual([
      "scripts/e2e/demo.sh",
      "scripts/e2e/entry.sh",
      "scripts/e2e/lib/demo.sh",
    ]);
  });

  // A library that a function sources joins the script's group where the script may run that
  // function only through a name it does not know, as `"$fn"` read at run time is: each function
  // the shell holds there is walked at the script's end, so load's source is read.
  test("a library a function sources is read where an unknown command may run the function", () => {
    const found = scan([
      entry(bindDir, 'load() { . "$dir/demo.sh"; }', "read -r fn", '"$fn"'),
      library("scripts/e2e/demo.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect([...found.read].sort()).toEqual(["scripts/e2e/demo.sh", "scripts/e2e/entry.sh"]);
  });
});

describe("known limits, each shown as the scan reads it today", () => {
  // A command whose name the scan does not know, where it may not be `source`, may be any
  // function the script holds. Each is walked at the script's end, so what its body sources is
  // read, but what it binds is not applied where the command runs. Bash here runs set_dir where
  // $unknown_command holds "set_dir", and then reads /elsewhere/demo.sh; the scan reads
  // scripts/e2e/demo.sh.
  test("what a function a command of unknown name may run binds is not applied where it runs", () => {
    const found = scan([
      entry(bindDir, "set_dir() { dir=/elsewhere; }", '"$unknown_command"', '. "$dir/demo.sh"'),
      library("scripts/e2e/demo.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toContain("scripts/e2e/demo.sh");
  });

  test("an unresolved source in a function reached through an unknown command is refused", () => {
    const found = scan([entry(bindDir, 'load() { . "$2"; }', "read -r fn x", '"$fn" -q "$x"')]);
    expect(found.refusedAt).toContain("scripts/e2e/entry.sh:3");
    expect(found.read).toEqual(["scripts/e2e/entry.sh"]);
  });

  // A trap's text is walked with what holds both where it was set and at the script's end. A
  // binding the script changes and changes back in between is read as it was at both: bash here
  // reads /elsewhere/demo.sh where the signal comes while dir is /elsewhere; the scan reads only
  // scripts/e2e/lib/demo.sh.
  test("a trap's text does not see a binding changed and changed back between its setting and the end", () => {
    const found = scan([
      entry(
        bindRoot,
        'dir="$root/scripts/e2e/lib"',
        `trap '. "$dir/demo.sh"' EXIT`,
        "dir=/elsewhere",
        'dir="$root/scripts/e2e/lib"'
      ),
      library("scripts/e2e/lib/demo.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toEqual(["scripts/e2e/entry.sh", "scripts/e2e/lib/demo.sh"]);
  });

  test("a branch that exits merges as one that goes on, so a binding bash keeps is refused", () => {
    const found = scan([
      entry(bindDir, 'if [ -n "${X:-}" ]; then dir=/elsewhere; exit 1; fi', '. "$dir/demo.sh"'),
      library("scripts/e2e/demo.sh"),
    ]);
    expect(found.refusedAt).toEqual(["scripts/e2e/entry.sh:4"]);
  });

  test("a path read out of an array at an index other than 0 is refused", () => {
    const found = scan([
      entry(
        `dirs=(/elsewhere "$(cd "$(dirname "\${BASH_SOURCE[0]}")" && pwd -P)")`,
        '. "${dirs[1]}/demo.sh"'
      ),
      library("scripts/e2e/demo.sh"),
    ]);
    expect(found.refusedAt).toEqual(["scripts/e2e/entry.sh:3"]);
  });

  test("an associative array's key holding a : and no quotes makes the whole script refused", () => {
    const found = scan([entry("declare -A seen", "seen[label:$key]=1", ". /dev/null")]);
    expect(found.refusedAt).toEqual(["scripts/e2e/entry.sh"]);
  });
});

describe("the parser", () => {
  // The scan reads shell through shfmt's syntax tree: the one LEGION_TEST_SHFMT names (the shfmt
  // tool of bazel/tools/defs.bzl, under Bazel), else the one it fetches. Where it has none it must
  // fail naming why, not pass over every script as one it read. Each row runs the scan in a process
  // of its own over a manifest whose shfmt row pins other bytes than its release serves, through
  // the CI_TOOLS_GITHUB_BASE seam, so any fetch it makes fails: the fetch refuses them, as it
  // refuses any it cannot verify.
  const row = process.arch === "arm64" ? "shfmt-aarch64" : "shfmt";
  function scanWith(declared: (dir: string) => string | undefined, code: string) {
    const dir = trees();
    const asset = join(dir, "release", "mvdan", "sh", "releases", "download", "v3.14.1", "shfmt");
    mkdirSync(dirname(asset), { recursive: true });
    writeFileSync(asset, "#!/bin/sh\necho 'bytes the row does not pin'\n", { mode: 0o755 });
    const url = "https://github.com/mvdan/sh/releases/download/v3.14.1/shfmt";
    const manifest = join(dir, "ci-tools.yaml");
    writeFileSync(
      manifest,
      `registry: ghcr.io/cybermonklabs/legion/ci
tools:
  - name: ${row}
    version: 3.14.1
    digest: ${"0".repeat(64)}
    digest_of: the stand-in
    primary_source: github-release
    primary: ${url}
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ""
    max_time: 5
    mirror_from: ${url}
    mirror_member: ""
`
    );
    const scan = JSON.stringify(join(import.meta.dir, "source-scan.ts"));
    const run = spawnSync(
      process.execPath,
      ["-e", `import { parseShellText, scanSources } from ${scan}; ${code}`],
      {
        env: {
          ...process.env,
          LEGION_TEST_SHFMT: declared(dir),
          CI_TOOLS_MANIFEST: manifest,
          CI_TOOLS_AR_GHCR: undefined,
          CI_TOOLS_GITHUB_BASE: `file://${join(dir, "release")}`,
        },
        encoding: "utf8",
      }
    );
    return { dir, run };
  }

  test("a fetch that cannot get shfmt fails the scan, naming the fetch", () => {
    const { run } = scanWith(() => undefined, 'scanSources("/", []); console.log("scanned");');
    expect(run.status).not.toBe(0);
    expect(run.stdout).not.toContain("scanned");
    expect(run.stderr).toContain("fetch-ci-tool.sh shfmt ");
    expect(run.stderr).toContain("the bytes from github-release are not the pinned ones");
    expect(run.stderr).toContain(
      `shfmt 3.14.1, the ${row} row of .github/ci-tools.yaml, could not be fetched`
    );
  });

  test("control: the shfmt LEGION_TEST_SHFMT names is the parser the scan runs, and nothing is fetched", () => {
    const { dir, run } = scanWith((dir) => {
      const standIn = join(dir, "bin", "shfmt");
      mkdirSync(dirname(standIn), { recursive: true });
      writeFileSync(
        standIn,
        `#!/bin/sh\nprintf '%s\\n' "$*" >>"$0.calls"\ncat >/dev/null\necho '{"Type":"File","StandIn":true}'\n`,
        { mode: 0o755 }
      );
      return standIn;
    }, 'scanSources("/", []); console.log(JSON.stringify(parseShellText("declared", "echo hi")));');
    expect(run.stderr).not.toContain("fetch-ci-tool.sh");
    expect(run.status).toBe(0);
    expect(JSON.parse(run.stdout)).toEqual({
      tree: { Type: "File", StandIn: true },
      text: "echo hi",
    });
    expect(readFileSync(join(dir, "bin", "shfmt.calls"), "utf8")).toBe("--to-json -ln bash\n");
  });

  test("a LEGION_TEST_SHFMT that names no executable file fails the scan, naming the variable", () => {
    const { dir, run } = scanWith(
      (dir) => join(dir, "no-shfmt-here"),
      'scanSources("/", []); console.log("scanned");'
    );
    expect(run.status).not.toBe(0);
    expect(run.stdout).not.toContain("scanned");
    expect(run.stderr).toContain(
      `LEGION_TEST_SHFMT names ${join(dir, "no-shfmt-here")}, which is no executable file`
    );
    expect(run.stderr).not.toContain("fetch-ci-tool.sh");
  });
});

// A link to a library is read as that library; the file check takes a link to a regular file.
test("control: a sourced path that is a link to a library is read", () => {
  const tree = trees();
  mkdirSync(join(tree, "scripts", "e2e", "lib"), { recursive: true });
  writeFileSync(join(tree, "scripts/e2e/lib/demo.sh"), "#!/usr/bin/env bash\n: a library\n");
  symlinkSync("demo.sh", join(tree, "scripts/e2e/lib/link.sh"));
  const script = join(tree, "scripts/e2e/entry.sh");
  writeFileSync(script, `#!/usr/bin/env bash\n${bindRoot}\n. "$root/scripts/e2e/lib/link.sh"\n`, {
    mode: 0o755,
  });
  const { read, refused } = scanSources(tree, [script]);
  expect(refused).toEqual([]);
  expect(read.map((path) => relative(tree, path))).toContain("scripts/e2e/lib/link.sh");
});

function expectRefusal(found: Scanned, at: number, command: string, reason: RegExp): void {
  const prefix = `scripts/e2e/entry.sh:${at}: ${command}: `;
  const refused = found.refused.filter((refusal) => refusal.startsWith(prefix));
  expect(refused).toHaveLength(1);
  expect(refused[0]?.slice(prefix.length)).toMatch(reason);
}

describe("shared-join effect closure", () => {
  for (const [name, values] of [
    ["numeric first", 'if [ -n "$branch" ]; then command=$$; else command="$possible_source"; fi'],
    [
      "possible source first",
      'if [ -n "$branch" ]; then command="$possible_source"; else command=$$; fi',
    ],
  ] as const) {
    test(`a branch join cannot inherit numeric source safety: ${name}`, () => {
      const found = scan([entry(values, '"$command" "$target"')]);
      expectRefusal(found, 3, '"$command" "$target"', /source/);
      expect(found.read).toEqual(["scripts/e2e/entry.sh"]);
    });
  }

  for (const [name, values] of [
    ["numeric first", '"$$" "$possible_source"'],
    ["possible source first", '"$possible_source" "$$"'],
  ] as const) {
    test(`a loop item join cannot inherit numeric source safety: ${name}`, () => {
      const command = '"$command" "$target"';
      const found = scan([entry(`for command in ${values}; do ${command}; done`)]);
      expectRefusal(found, 2, command, /source/);
    });
  }

  for (const values of [
    'if [ -n "$branch" ]; then target="$dir/known.sh"; else target="$unread"; fi',
    'if [ -n "$branch" ]; then target="$unread"; else target="$dir/known.sh"; fi',
  ]) {
    test(`a source keeps its concrete path beside an unknown path: ${values}`, () => {
      const found = scan([entry(bindDir, values, '. "$target"'), library("scripts/e2e/known.sh")]);
      expect(found.read).toEqual(["scripts/e2e/entry.sh", "scripts/e2e/known.sh"]);
      expectRefusal(found, 4, '. "$target"', /known|bound|read/);
    });
  }

  for (const [name, commands] of [
    ["numeric and shaped evaluator", '"$$" "${prefix}file"'],
    ["shaped evaluator and numeric", '"${prefix}file" "$$"'],
    ["numeric, shaped evaluator and possible source", '"$$" "${prefix}file" "$possible_source"'],
    ["possible source, numeric and shaped evaluator", '"$possible_source" "$$" "${prefix}file"'],
  ] as const) {
    test(`an item join keeps evaluator reachability: ${name}`, () => {
      const command = '"$command" -C "$callback" lines';
      const found = scan([entry(`for command in ${commands}; do ${command}; done`)]);
      expectRefusal(found, 2, command, /evaluator|command text/);
    });
  }

  test("a numeric-only join neither refuses a command nor opens unrelated functions", () => {
    const found = scan([
      entry(
        bindDir,
        'load() { . "$dir/unreachable.sh"; }',
        'if [ -n "$branch" ]; then command=$$; else command=$?; fi',
        '"$command" "$target"',
        'for command in "$$" "$?" "$!"; do "$command" -C "$callback" lines; done'
      ),
      library("scripts/e2e/unreachable.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toEqual(["scripts/e2e/entry.sh"]);
  });

  for (const command of [
    '"$command" "$target"',
    'commands=("${command:-fallback}"); "${commands[0]}" "$target"',
    'commands=("$command"); copied=("${commands[@]}"); "${copied[@]}" "$target"',
    'command="${command}"; "$command" "$target"',
  ]) {
    test(`nested joins preserve source uncertainty through a transform: ${command}`, () => {
      const invocation = command.includes("; ")
        ? command.slice(command.lastIndexOf("; ") + 2)
        : command;
      const found = scan([
        entry(
          'if [ -n "$outer" ]; then command=$$; else',
          '  if [ -n "$inner" ]; then command="$possible_source"; else command=$?; fi',
          "fi",
          command
        ),
      ]);
      expectRefusal(found, 5, invocation, /source/);
    });
  }

  for (const [name, binding, source] of [
    [
      "array first word",
      'if [ -n "$branch" ]; then paths=("$(dirname "${BASH_SOURCE[0]}")/known.sh"); else paths=("$unread"); fi',
      '. "${paths[0]}"',
    ],
    [
      "dirname mapping",
      'if [ -n "$branch" ]; then path="$dir/known.sh/tail"; else path="$unread"; fi',
      '. "$(dirname "$path")"',
    ],
    [
      "suffix removal mapping",
      'if [ -n "$branch" ]; then path="$dir/known.sh/tail"; else path="$unread"; fi',
      '. "${path%/*}"',
    ],
    [
      "concatenation",
      'if [ -n "$branch" ]; then folder="$dir/lib"; else folder="$unread"; fi',
      '. "${folder}/known.sh"',
    ],
    [
      "default mapping",
      'if [ -n "$branch" ]; then path=; else path="$unread"; fi',
      '. "${path:-$dir/known.sh}"',
    ],
  ] as const) {
    test(`a transformed source retains the concrete alternative: ${name}`, () => {
      const found = scan([
        entry(bindDir, binding, source),
        library("scripts/e2e/known.sh"),
        library("scripts/e2e/lib/known.sh"),
      ]);
      const known = name === "concatenation" ? "scripts/e2e/lib/known.sh" : "scripts/e2e/known.sh";
      expect(found.read).toEqual(["scripts/e2e/entry.sh", known]);
      expectRefusal(found, 4, source, /known|bound|read|transform/);
    });
  }

  test("a copied and appended array splice keeps concrete and unknown source alternatives", () => {
    const found = scan([
      entry(
        bindDir,
        'if [ -n "$branch" ]; then paths=("$dir/known.sh"); else paths=("$unread"); fi',
        'copied=(--); copied+=("${paths[@]}")',
        '. "${copied[@]}"'
      ),
      library("scripts/e2e/known.sh"),
    ]);
    expect(found.read).toEqual(["scripts/e2e/entry.sh", "scripts/e2e/known.sh"]);
    expectRefusal(found, 5, '. "${copied[@]}"', /known|bound|read/);
  });

  for (const join of [
    'if [ -n "$branch" ]; then command=set_dir; else command="$unknown"; fi',
    'if [ -n "$branch" ]; then command="$unknown"; else command=set_dir; fi',
    'for command in set_dir "$unknown"; do selected="$command"; done; command="$selected"',
  ]) {
    test(`a concrete function alternative keeps its immediate bindings: ${join}`, () => {
      const found = scan([
        entry(
          bindDir,
          'set_dir() { dir="$dir/lib"; }',
          join,
          '"$command" -invalid',
          '. "$dir/bound.sh"'
        ),
        library("scripts/e2e/bound.sh"),
        library("scripts/e2e/lib/bound.sh"),
      ]);
      if (!found.read.includes("scripts/e2e/lib/bound.sh")) {
        expectRefusal(found, 5, '"$command" -invalid', /effect|binding|function|command/);
        expectRefusal(found, 6, '. "$dir/bound.sh"', /known|bound|read/);
      }
    });
  }

  test("a concrete function alternative is retained before its definition becomes visible", () => {
    const found = scan([
      entry(
        bindDir,
        'if [ -n "$branch" ]; then command=set_dir; else command="$unknown"; fi',
        'set_dir() { dir="$dir/lib"; }',
        '"$command" -invalid',
        '. "$dir/bound.sh"'
      ),
      library("scripts/e2e/bound.sh"),
      library("scripts/e2e/lib/bound.sh"),
    ]);
    if (!found.read.includes("scripts/e2e/lib/bound.sh")) {
      expectRefusal(found, 5, '"$command" -invalid', /effect|binding|function|command/);
      expectRefusal(found, 6, '. "$dir/bound.sh"', /known|bound|read/);
    }
  });

  test("a later-defined concrete function is retained inside deferred dispatch", () => {
    const found = scan([
      entry(
        bindDir,
        'dispatch() { "$2" -invalid; . "$dir/bound.sh"; }',
        'if [ -n "$branch" ]; then selected=set_dir; else selected="$unknown"; fi',
        '"$fn" -route "$selected"',
        'set_dir() { dir="$dir/lib"; }',
        '"$fn" -route "$selected"'
      ),
      library("scripts/e2e/bound.sh"),
      library("scripts/e2e/lib/bound.sh"),
    ]);
    if (!found.read.includes("scripts/e2e/lib/bound.sh")) {
      expectRefusal(found, 3, '"$2" -invalid', /effect|binding|function|command/);
      expectRefusal(found, 3, '. "$dir/bound.sh"', /known|bound|read/);
    }
  });

  for (const [name, setup, invocation, helper] of [
    [
      "callback option",
      'if [ -n "$branch" ]; then flag=$$; else flag=-C; fi',
      `mapfile "$flag" 'load "$dir/callback.sh"' lines`,
      "scripts/e2e/callback.sh",
    ],
    [
      "child-shell option",
      'if [ -n "$branch" ]; then flag=$$; else flag=-c; fi',
      `bash "$flag" '. "$1"' bash "$dir/child.sh"`,
      "scripts/e2e/child.sh",
    ],
    [
      "forwarded child-shell name",
      'if [ -n "$branch" ]; then shell=$$; else shell=bash; fi',
      `forward "$shell" -c '. "$1"' bash "$dir/child.sh"`,
      "scripts/e2e/child.sh",
    ],
    [
      "runner command position",
      'if [ -n "$branch" ]; then shell=$$; else shell=bash; fi',
      `env "$shell" -c '. "$1"' bash "$dir/child.sh"`,
      "scripts/e2e/child.sh",
    ],
  ] as const) {
    test(`a join keeps an evaluator at its effect-sensitive position: ${name}`, () => {
      const found = scan([
        entry(bindDir, 'load() { . "$1"; }; forward() { "$@"; }', setup, invocation),
        library("scripts/e2e/callback.sh"),
        library("scripts/e2e/child.sh"),
      ]);
      if (!found.read.includes(helper)) {
        const command = name === "forwarded child-shell name" ? '"$@"' : invocation;
        expectRefusal(
          found,
          name === "forwarded child-shell name" ? 3 : 5,
          command,
          /evaluator|command text|shell|effect/
        );
      }
    });
  }

  for (const [name, setup, invocation] of [
    [
      "printf target option",
      'if [ -n "$branch" ]; then flag=$$; else flag=-v; fi',
      'printf "$flag" dir %s ignored',
    ],
    [
      "wait target option",
      'if [ -n "$branch" ]; then flag=$$; else flag=-p; fi',
      'wait "$flag" dir',
    ],
  ] as const) {
    test(`a joined binding option cannot leave a later source trusted: ${name}`, () => {
      const found = scan([
        entry(bindDir, setup, invocation, '. "$dir/bound.sh"'),
        library("scripts/e2e/bound.sh"),
      ]);
      expectRefusal(found, 5, '. "$dir/bound.sh"', /known|bound|read|given a value/);
    });
  }

  test("a concrete callback remains reachable beside unread callback text", () => {
    const found = scan([
      entry(
        bindDir,
        'load() { . "$1"; }',
        `if [ -n "$branch" ]; then callback='load "$dir/callback.sh"'; else callback="$unread"; fi`,
        'mapfile -C "$callback" lines',
        '. "$dir/after.sh"'
      ),
      library("scripts/e2e/callback.sh"),
      library("scripts/e2e/after.sh"),
    ]);
    expect(found.read).toContain("scripts/e2e/callback.sh");
    expectRefusal(found, 5, 'mapfile -C "$callback" lines', /command text/);
    expectRefusal(found, 6, '. "$dir/after.sh"', /known|bound|read/);
  });

  test("a joined child command reads its concrete source without changing its parent", () => {
    const found = scan([
      entry(
        bindDir,
        `bash -c 'if [ -n "$branch" ]; then command=$$; else command=source; fi; "$command" "$1"; dir=/elsewhere' bash "$dir/child.sh"`,
        '. "$dir/parent.sh"'
      ),
      library("scripts/e2e/child.sh"),
      library("scripts/e2e/parent.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toEqual([
      "scripts/e2e/child.sh",
      "scripts/e2e/entry.sh",
      "scripts/e2e/parent.sh",
    ]);
  });

  test("child traps and deferred calls do not acquire parent-only definitions", () => {
    const found = scan([
      entry(
        bindDir,
        `bash -c 'load() { . "$1"; }; trap '\\''load "$0"'\\'' EXIT; "$fn" -invalid' "$dir/child.sh"`,
        'parent_only() { . "$dir/unreachable.sh"; }',
        '. "$dir/parent.sh"'
      ),
      library("scripts/e2e/child.sh"),
      library("scripts/e2e/parent.sh"),
      library("scripts/e2e/unreachable.sh"),
    ]);
    expect(found.read).toContain("scripts/e2e/child.sh");
    expect(found.read).toContain("scripts/e2e/parent.sh");
    expect(found.read).not.toContain("scripts/e2e/unreachable.sh");
  });

  test("a joined trap action retains a known program and names its unread alternative", () => {
    const found = scan([
      entry(
        bindDir,
        `if [ -n "$branch" ]; then action='. "$dir/trapped.sh"'; else action="$unread"; fi`,
        'trap "$action" EXIT'
      ),
      library("scripts/e2e/trapped.sh"),
    ]);
    expect(found.read).toEqual(["scripts/e2e/entry.sh", "scripts/e2e/trapped.sh"]);
    expectRefusal(found, 4, 'trap "$action" EXIT', /trap.*text|text.*trap/);
  });

  test("joined source bindings remain in each root's shared-trap source group", () => {
    const tree = trees();
    const shared = join(tree, "shared.sh");
    writeFileSync(shared, `trap '. "$target"' EXIT\n`);
    const roots = ["a", "b"].map((name) => {
      const target = join(tree, `${name}-helper.sh`);
      writeFileSync(target, ":\n");
      const root = join(tree, `${name}.sh`);
      writeFileSync(
        root,
        `if [ -n "$branch" ]; then target=${JSON.stringify(target)}; else target="$unread"; fi\n. ${JSON.stringify(shared)}\n`,
        { mode: 0o755 }
      );
      return root;
    });
    const found = scanSources(tree, roots);
    expect(
      found.readByScript.map(({ script, read }) => ({
        script: relative(tree, script),
        read: read.map((path) => relative(tree, path)).sort(),
      }))
    ).toEqual([
      { script: "a.sh", read: ["a-helper.sh", "a.sh", "shared.sh"] },
      { script: "b.sh", read: ["b-helper.sh", "b.sh", "shared.sh"] },
    ]);
    expect(
      found.refused.filter((refusal) => refusal.startsWith('shared.sh:1: . "$target": '))
    ).toHaveLength(1);
  });

  test("deferred calls keep whole tuples instead of combining command and operand coordinates", () => {
    const found = scan([
      entry(
        bindDir,
        'dispatch() { "$2" "$3"; }',
        '"$fn" -same source "$dir/known.sh"',
        '"$fn" -same printf "$dir/decoy.sh"'
      ),
      library("scripts/e2e/known.sh"),
      library("scripts/e2e/decoy.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toEqual(["scripts/e2e/entry.sh", "scripts/e2e/known.sh"]);
  });

  test("eight distinct deferred tuples survive an exact duplicate", () => {
    const names = ["a", "b", "c", "d", "e", "f", "g", "h"];
    const found = scan([
      entry(
        bindDir,
        'load() { . "$2"; }',
        ...[...names, "a"].map((name) => `"$fn" -route "$dir/${name}.sh"`)
      ),
      ...names.map((name) => library(`scripts/e2e/${name}.sh`)),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toEqual([
      "scripts/e2e/a.sh",
      "scripts/e2e/b.sh",
      "scripts/e2e/c.sh",
      "scripts/e2e/d.sh",
      "scripts/e2e/e.sh",
      "scripts/e2e/entry.sh",
      "scripts/e2e/f.sh",
      "scripts/e2e/g.sh",
      "scripts/e2e/h.sh",
    ]);
  });

  test("a ninth distinct deferred tuple preserves the eight-list overflow refusal", () => {
    const names = ["a", "b", "c", "d", "e", "f", "g", "h", "i"];
    const found = scan([
      entry(
        bindDir,
        'load() { . "$2"; }',
        ...names.map((name) => `"$fn" -route "$dir/${name}.sh"`)
      ),
      ...names.map((name) => library(`scripts/e2e/${name}.sh`)),
    ]);
    expectRefusal(found, 3, '. "$2"', /more than 8 argument lists/);
  });

  test("new deferred arguments and caller state revisit an already-read function", () => {
    const found = scan([
      entry(
        bindDir,
        'base="$dir"',
        'load() { . "$dir/$2.sh"; }',
        'change() { dir="$base/lib"; "$next" -later b; }',
        '"$fn" -early a'
      ),
      library("scripts/e2e/a.sh"),
      library("scripts/e2e/b.sh"),
      library("scripts/e2e/lib/a.sh"),
      library("scripts/e2e/lib/b.sh"),
    ]);
    expect(found.read).toContain("scripts/e2e/a.sh");
    expect(found.read).toContain("scripts/e2e/b.sh");
    expect(found.read).toContain("scripts/e2e/lib/a.sh");
    expect(found.read).toContain("scripts/e2e/lib/b.sh");
  });

  test("an accepting splitter override cannot hide the wrapper's actual source operand", () => {
    const wrapperPath = "packages/envoy/scripts/lib/pg-url.sh";
    const wrapper = readFileSync(join(import.meta.dir, "../../..", wrapperPath), "utf8");
    const found = scan([
      entry(
        bindRoot,
        `. "$root/${wrapperPath}"`,
        'pg_url_split_into() { pg_url_split_url="$root/scripts/e2e/helper.sh"; pg_url_split_given=false; }',
        "pg_url_run -accepted-by-caller source"
      ),
      { path: wrapperPath, text: wrapper },
      library("scripts/e2e/helper.sh"),
    ]);
    if (!found.read.includes("scripts/e2e/helper.sh")) {
      const command = '"$1" "$pg_url_split_url" "${@:2}"';
      const refused = found.refused.filter(
        (refusal) => refusal.startsWith(`${wrapperPath}:`) && refusal.includes(`: ${command}: `)
      );
      expect(refused).toHaveLength(1);
      expect(refused[0]).toMatch(/source|effect|binding|command/);
    }
  });

  test("a program assumption cannot protect another branch's possible source", () => {
    const command = '"$command" "$target"';
    const found = scan(
      [
        entry(
          'if [ -n "$branch" ]; then command="$PROGRAM"; else command="$possible_source"; fi',
          command
        ),
      ],
      { programs: ["PROGRAM"] }
    );
    expectRefusal(found, 3, command, /source/);
  });

  test("a command lookup alternative keeps the function's immediate binding", () => {
    const found = scan([
      entry(
        bindDir,
        'set_dir() { dir="$dir/lib"; }',
        'if [ -n "$branch" ]; then command=$$; else command=$(command -v set_dir); fi',
        '"$command" -invalid',
        '. "$dir/bound.sh"'
      ),
      library("scripts/e2e/bound.sh"),
      library("scripts/e2e/lib/bound.sh"),
    ]);
    if (!found.read.includes("scripts/e2e/lib/bound.sh")) {
      expectRefusal(found, 5, '"$command" -invalid', /effect|binding|function|command/);
      expectRefusal(found, 6, '. "$dir/bound.sh"', /known|bound|read/);
    }
  });

  test("a joined dynamic write target invalidates the matching source binding", () => {
    const found = scan([
      entry(
        bindDir,
        'if [ -n "$branch" ]; then target=$$; else target="$possible_name"; fi',
        'printf -v "$target" %s ignored',
        '. "$dir/bound.sh"'
      ),
      library("scripts/e2e/bound.sh"),
    ]);
    expectRefusal(found, 5, '. "$dir/bound.sh"', /known|bound|read|given a value/);
  });

  test("case narrowing keeps a joined source command only in its matching arm", () => {
    const found = scan([
      entry(
        bindDir,
        'if [ -n "$branch" ]; then command=$$; else command=source; fi',
        'case "$command" in source) "$command" "$dir/known.sh" ;; printf) . "$dir/decoy.sh" ;; esac'
      ),
      library("scripts/e2e/known.sh"),
      library("scripts/e2e/decoy.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toEqual(["scripts/e2e/entry.sh", "scripts/e2e/known.sh"]);
  });

  test("numeric declarations, path outputs and opaque trap words keep their independent safety", () => {
    const found = scan([
      entry(
        bindDir,
        'if [ -n "$branch" ]; then command=$((1)); else command=$(type -P external_tool); fi',
        '"$command" "$target"',
        'quoted=$(printf %q "$unread")',
        `trap 'printf %s '"$quoted" EXIT`,
        '. "$dir/known.sh"'
      ),
      library("scripts/e2e/known.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toEqual(["scripts/e2e/entry.sh", "scripts/e2e/known.sh"]);
  });

  for (const binding of [
    'if [ -n "$branch" ]; then command=source; else command="$unknown"; fi',
    'if [ -n "$branch" ]; then command="$unknown"; else command=source; fi',
  ]) {
    test(`literal source beside an unknown command retains its exact read: ${binding}`, () => {
      const found = scan([
        entry(bindDir, binding, '"$command" "$dir/known.sh"'),
        library("scripts/e2e/known.sh"),
      ]);
      expect(found.read).toEqual(["scripts/e2e/entry.sh", "scripts/e2e/known.sh"]);
      expectRefusal(found, 4, '"$command" "$dir/known.sh"', /source/);
    });
  }
});

describe("shared-join ordinary operands", () => {
  for (const command of [
    `printf '%s\\n' "\${path##*/}"`,
    `printf '%s\\n' "\${path:1}"`,
    `printf '%s\\n' "\${path//old/new}"`,
    `printf '%s\\n' "\${values[1]}"`,
    `printf '%s\\n' "\${@:2}"`,
  ]) {
    test(`a normal printf operand cannot invalidate a later source: ${command}`, () => {
      const found = scan([
        entry(bindDir, "path=/old/value", command, '. "$dir/known.sh"'),
        library("scripts/e2e/known.sh"),
      ]);
      expect(found.refused).toEqual([]);
      expect(found.read).toEqual(["scripts/e2e/entry.sh", "scripts/e2e/known.sh"]);
    });
  }

  test("ordinary operands do not multiply complete command alternatives", () => {
    const found = scan([
      entry(
        bindDir,
        'if [ -n "$branch" ]; then a=one; b=two; c=three; d=four; else a=five; b=six; c=seven; d=eight; fi',
        'external_tool "$a" "$b" "$c" "$d"',
        '. "$dir/known.sh"'
      ),
      library("scripts/e2e/known.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toEqual(["scripts/e2e/entry.sh", "scripts/e2e/known.sh"]);
  });
});

describe("shared-join consumer boundaries", () => {
  test("a joined nameref write cannot preserve a binding it may replace", () => {
    const found = scan([
      entry(
        bindDir,
        'if [ -n "$branch" ]; then declare -n selected=dir; else declare -n selected=other; fi',
        'selected="$unread"',
        '. "$dir/known.sh"'
      ),
      library("scripts/e2e/known.sh"),
    ]);
    expectRefusal(found, 5, '. "$dir/known.sh"', /known|bound|nameref/);
  });

  test("a positional join cannot discard a concrete command's binding effect", () => {
    const found = scan([
      entry(
        bindDir,
        'set_dir() { dir="$dir/lib"; }',
        'if [ -n "$branch" ]; then set -- set_dir; else set -- "$unknown"; fi',
        '"$1" -invalid',
        '. "$dir/bound.sh"'
      ),
      library("scripts/e2e/bound.sh"),
      library("scripts/e2e/lib/bound.sh"),
    ]);
    if (!found.read.includes("scripts/e2e/lib/bound.sh")) {
      expectRefusal(found, 5, '"$1" -invalid', /effect|binding|function|command/);
      expectRefusal(found, 6, '. "$dir/bound.sh"', /known|bound|read/);
    }
  });

  test("a concrete path survives case narrowing", () => {
    const found = scan([
      entry(
        'target="$(dirname "${BASH_SOURCE[0]}")/known.sh"',
        'case "$target" in *.sh) . "$target" ;; esac'
      ),
      library("scripts/e2e/known.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toEqual(["scripts/e2e/entry.sh", "scripts/e2e/known.sh"]);
  });

  test("ordinary joined function arguments remain concrete at their consumers", () => {
    const found = scan([
      entry(
        bindDir,
        'load() { . "$dir/$1.sh"; }',
        'if [ -n "$branch" ]; then a=one; b=two; c=three; d=four; else a=five; b=six; c=seven; d=eight; fi',
        'load "$a" "$b" "$c" "$d"'
      ),
      library("scripts/e2e/one.sh"),
      library("scripts/e2e/five.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toEqual([
      "scripts/e2e/entry.sh",
      "scripts/e2e/five.sh",
      "scripts/e2e/one.sh",
    ]);
  });

  test("a joined callback option after another option reaches its callback", () => {
    const found = scan([
      entry(
        bindDir,
        'load() { . "$1"; }',
        'if [ -n "$branch" ]; then flag=$$; else flag=-C; fi',
        `mapfile -t "$flag" 'load "$dir/callback.sh"' lines`
      ),
      library("scripts/e2e/callback.sh"),
    ]);
    if (!found.read.includes("scripts/e2e/callback.sh"))
      expectRefusal(
        found,
        5,
        `mapfile -t "$flag" 'load "$dir/callback.sh"' lines`,
        /evaluator|command text|options|effect/
      );
  });

  test("a joined command prefix option retains its source arm", () => {
    const found = scan([
      entry(
        bindDir,
        'if [ -n "$branch" ]; then flag=-p; else flag=-v; fi',
        'command "$flag" source "$dir/known.sh"'
      ),
      library("scripts/e2e/known.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toEqual(["scripts/e2e/entry.sh", "scripts/e2e/known.sh"]);
  });

  test("an unknown trap does not erase a following direct source binding", () => {
    const found = scan([
      entry(bindDir, 'trap "$unread" EXIT', '. "$dir/known.sh"'),
      library("scripts/e2e/known.sh"),
    ]);
    expectRefusal(found, 3, 'trap "$unread" EXIT', /trap.*text|text.*trap/);
    expect(found.refused).toHaveLength(1);
    expect(found.read).toEqual(["scripts/e2e/entry.sh", "scripts/e2e/known.sh"]);
  });
});

describe("shared-join mapped safety", () => {
  test("dirname cannot lend its numeric input's command-name safety to its output", () => {
    const found = scan([
      entry("command=$$", 'mapped=$(dirname "$command")', '"$mapped" "$target"'),
    ]);
    expectRefusal(found, 4, '"$mapped" "$target"', /source/);
  });
});

describe("shared-join widening boundaries", () => {
  test("more joined commands than the bound cannot hide a function's binding", () => {
    const names = ["set_dir", "b", "c", "d", "e", "f", "g", "h", "i"];
    const arms = names.map((name, at) => `${at}) command=${name} ;;`).join(" ");
    const found = scan([
      entry(
        bindDir,
        'set_dir() { dir="$dir/lib"; }',
        `command=none; case "$branch" in ${arms} esac`,
        '"$command" -invalid',
        '. "$dir/bound.sh"'
      ),
      library("scripts/e2e/bound.sh"),
    ]);
    expectRefusal(found, 5, '"$command" -invalid', /effect|binding|function|command/);
    expectRefusal(found, 6, '. "$dir/bound.sh"', /known|bound|read/);
  });

  test("a pid list a loop grows is no option of wait", () => {
    const found = scan([
      entry(
        bindDir,
        "pids=()",
        'for item in one two; do external_tool "$item" & pids+=("$!"); done',
        'wait "${pids[@]}"',
        '. "$dir/known.sh"'
      ),
      library("scripts/e2e/known.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toEqual(["scripts/e2e/entry.sh", "scripts/e2e/known.sh"]);
  });

  test("a program's path under a directory a loop changes runs no function", () => {
    const found = scan([
      entry(
        bindDir,
        "helper() { :; }",
        'work=start; for item in one two; do work="$work$item"; done',
        '"$work/bin/tool" --version',
        '. "$dir/known.sh"'
      ),
      library("scripts/e2e/known.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toEqual(["scripts/e2e/entry.sh", "scripts/e2e/known.sh"]);
  });

  test("a default is not read for a value that is never empty", () => {
    const found = scan([
      entry(bindDir, "number=$$", '"${number:-source}" "$dir/decoy.sh"'),
      library("scripts/e2e/decoy.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toEqual(["scripts/e2e/entry.sh"]);
  });

  test("a default is read for a program's path that may be empty", () => {
    const found = scan([
      entry(bindDir, "tool=$(type -P missing)", '"${tool:-source}" "$dir/known.sh"'),
      library("scripts/e2e/known.sh"),
    ]);
    expect(found.refused).toEqual([]);
    expect(found.read).toEqual(["scripts/e2e/entry.sh", "scripts/e2e/known.sh"]);
  });

  test("a loop over a joined array keeps the function one of its lists names", () => {
    const found = scan([
      entry(
        bindDir,
        'set_dir() { dir="$dir/lib"; }',
        'if [ -n "$branch" ]; then commands=(set_dir); else commands=("$unknown"); fi',
        'for command in "${commands[@]}"; do "$command" -invalid; . "$dir/bound.sh"; break; done'
      ),
      library("scripts/e2e/bound.sh"),
      library("scripts/e2e/lib/bound.sh"),
    ]);
    expect(found.read).toContain("scripts/e2e/lib/bound.sh");
  });
});

describe("shared-join convergence control", () => {
  test("an array each possible call appends to settles, and its first word is still read", () => {
    const found = scan([
      entry(
        bindDir,
        "args=()",
        'grow() { args+=("$dir/known.sh"); . "${args[0]}"; "$next"; }',
        '"$fn"'
      ),
      library("scripts/e2e/known.sh"),
    ]);
    expect(found.read).toEqual(["scripts/e2e/entry.sh", "scripts/e2e/known.sh"]);
  });
});
