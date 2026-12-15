import * as path from "node:path";

/**
 * The program the environment variable `name` names, which //packages/pi-legion:bun_test sets to
 * the runfiles path of a binary Bazel built from this checkout (`$(rlocationpath ...)`, read under
 * TEST_SRCDIR), so a row runs that build rather than linking its own with the host go; an absolute
 * path is taken as it is. Undefined where the variable is unset or empty, as it is outside Bazel,
 * where the caller builds its own. A runfiles path with no TEST_SRCDIR to read it under throws,
 * naming the variable.
 */
export function prebuiltProgram(name: string): string | undefined {
  const given = process.env[name];
  if (given === undefined || given === "") return undefined;
  if (path.isAbsolute(given)) return given;
  const runfiles = process.env.TEST_SRCDIR;
  if (runfiles === undefined || runfiles === "") {
    throw new Error(
      `${name} is the runfiles path ${JSON.stringify(given)}, and TEST_SRCDIR, which it is read under, is unset`
    );
  }
  return path.join(runfiles, given);
}
