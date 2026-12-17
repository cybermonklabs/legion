import * as path from "node:path";

/**
 * The program a run hands the suite in `variable`, one of BUILD.bazel's SKILL_SCENARIOS_PREBUILT_
 * names or its _PARSERS names: Bazel passes an rlocationpath, read under TEST_SRCDIR, and a run
 * outside Bazel may give an absolute path. Undefined where the run names none, and the caller
 * builds its own.
 */
export function prebuiltProgram(variable: string): string | undefined {
  const value = process.env[variable];
  if (value === undefined || value === "") return undefined;
  const { TEST_SRCDIR } = process.env;
  return path.isAbsolute(value) || TEST_SRCDIR === undefined
    ? value
    : path.join(TEST_SRCDIR, value);
}
