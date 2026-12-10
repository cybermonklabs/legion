import { expect } from "bun:test";
import { mkdirSync, readdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

// lib/stale-plugin-control-patch.sh's control_patch_paths, the rule both
// stale-plugin-background.sh's --control-patch and stale-plugin-background-controls.sh's inputs
// check hold a control patch to: a diff git apply reads, of files under packages/daemon/ alone,
// renaming and copying none. The rows drive the real function over each committed control patch
// and over patches that break the rule one way each, through the real git.

const { test } = hostGate({ programs: ["bash", "git"] });
const lib = join(import.meta.dir, "stale-plugin-control-patch.sh");
const scratch = temporaryDirectories("stale-plugin-control-patch-test");

/** Runs control_patch_paths PATCH in the directory CWD, as a caller sources it. */
function paths(patch: string, cwd: string = import.meta.dir) {
  const run = Bun.spawnSync(
    ["bash", "-c", 'set -euo pipefail; . "$1"; control_patch_paths "$2"', "bash", lib, patch],
    { cwd }
  );
  return { code: run.exitCode, out: run.stdout.toString(), err: run.stderr.toString() };
}

/** Writes TEXT as a patch named NAME in a new scratch directory, and returns its path. */
function patch(name: string, text: string): string {
  const path = join(scratch(), name);
  writeFileSync(path, text);
  return path;
}

/** A hunk that adds one line to the new file PATH, in `git diff`'s form. */
function added(path: string): string {
  return [
    `diff --git a/${path} b/${path}`,
    "new file mode 100644",
    "index 0000000..8b13789",
    "--- /dev/null",
    `+++ b/${path}`,
    "@@ -0,0 +1 @@",
    "+package daemon",
    "",
  ].join("\n");
}

/** A rename or copy (KIND) of FROM to TO with no change of content, in `git diff`'s form. */
function moved(kind: "rename" | "copy", from: string, to: string): string {
  return [
    `diff --git a/${from} b/${to}`,
    "similarity index 100%",
    `${kind} from ${from}`,
    `${kind} to ${to}`,
    "",
  ].join("\n");
}

/** The committed control patches, each an arm's one change. */
const committed = readdirSync(import.meta.dir).filter((name) =>
  /^stale-plugin-control-[a-z-]+\.patch$/.test(name)
);

test("accepts each committed control patch and prints the daemon files it changes", () => {
  expect(committed.length).toBeGreaterThan(0);
  for (const name of committed) {
    const run = paths(join(import.meta.dir, name));
    expect({ name, code: run.code, err: run.err }).toEqual({ name, code: 0, err: "" });
    const printed = run.out.split("\n").slice(0, -1);
    expect(printed.length).toBeGreaterThan(0);
    for (const path of printed) expect(path).toStartWith("packages/daemon/");
  }
});

test("prints every path of a patch of two daemon files, in the patch's order", () => {
  const two = patch(
    "two.patch",
    added("packages/daemon/internal/api/b.go") + added("packages/daemon/internal/supervise/a.go")
  );
  expect(paths(two)).toEqual({
    code: 0,
    out: "packages/daemon/internal/api/b.go\npackages/daemon/internal/supervise/a.go\n",
    err: "",
  });
});

test("refuses a patch that changes a path outside packages/daemon/, naming it", () => {
  const outside = patch(
    "outside.patch",
    added("packages/daemon/internal/api/b.go") + added("packages/pi-legion/src/a.ts")
  );
  const run = paths(outside);
  expect(run.code).toBe(1);
  expect(run.out).toStartWith("changes packages/pi-legion/src/a.ts, outside packages/daemon/:");
  expect(run.out).not.toContain("internal/api/b.go");
});

test("refuses a path git quotes, which opens with a quote", () => {
  const quoted = patch(
    "quoted.patch",
    [
      'diff --git "a/packages/daemon/a\\tb.go" "b/packages/daemon/a\\tb.go"',
      "new file mode 100644",
      "index 0000000..e69de29",
      "",
    ].join("\n")
  );
  const run = paths(quoted);
  expect(run.code).toBe(1);
  expect(run.out).toStartWith('changes "packages/daemon/a\\tb.go", outside packages/daemon/:');
});

test("refuses a rename or a copy into packages/daemon/, which --numstat names by its new name alone", () => {
  for (const kind of ["rename", "copy"] as const) {
    const into = patch(`${kind}.patch`, moved(kind, "scripts/x.go", "packages/daemon/x.go"));
    const run = paths(into);
    expect({ kind, code: run.code }).toEqual({ kind, code: 1 });
    expect(run.out).toStartWith(
      `renames or copies a file (${kind} scripts/x.go => packages/daemon/x.go):`
    );
  }
  const inside = patch(
    "inside.patch",
    moved("rename", "packages/daemon/a.go", "packages/daemon/b.go")
  );
  expect(paths(inside).out).toStartWith(
    "renames or copies a file (rename packages/daemon/{a.go => b.go}):"
  );
});

test("refuses an empty file, prose, a directory and a path that names no file", () => {
  for (const text of ["", "the m-sweep arm's change, described\n"]) {
    const run = paths(patch("not.patch", text));
    expect(run.code).toBe(1);
    expect(run.out).toStartWith("holds no patch git apply reads: error: No valid patches in input");
  }
  const directory = scratch();
  for (const path of [directory, join(directory, "absent.patch")]) {
    expect(paths(path)).toEqual({ code: 1, out: "names no file\n", err: "" });
  }
});

test("reads the same paths from a subdirectory of a repository that holds none of them", () => {
  // git apply, run in a subdirectory of a repository, leaves every path outside that directory out
  // of --numstat and --summary and answers 0, so a function that ran git where its caller stands
  // would read this patch as one that changes no file, and miss the rename.
  const repository = scratch();
  const inner = join(repository, "scripts", "e2e");
  mkdirSync(inner, { recursive: true });
  expect(Bun.spawnSync(["git", "init", "-q", repository]).exitCode).toBe(0);
  const daemon = patch("daemon.patch", added("packages/daemon/internal/api/b.go"));
  expect(paths(daemon, inner)).toEqual({
    code: 0,
    out: "packages/daemon/internal/api/b.go\n",
    err: "",
  });
  const into = patch("rename.patch", moved("rename", "scripts/x.go", "packages/daemon/x.go"));
  expect(paths(into, inner).out).toStartWith("renames or copies a file (rename ");
});
