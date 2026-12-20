import { existsSync } from "node:fs";
import * as path from "node:path";

/** The variables a row reads a build of its own by (packages/pi-legion/BUILD.bazel
 *  _ROW_PROGRAMS), and so the only names it reads one by: a misspelt name reads as unset, and the
 *  row builds its own again with no failure to show it. //packages/pi-legion:bun_test sets all but
 *  SKILL_SCENARIOS_SERVED_PARSERS; :bun_test_replay sets SKILL_SCENARIOS_SERVED_PARSERS and
 *  SKILL_SCENARIOS_REPOSITORY_PARSERS. */
type PrebuiltVariable =
  | "LEGION_TEST_DISPATCH_SERVER"
  | "LEGION_TEST_LEGION"
  | "SKILL_SCENARIOS_DAEMON_PANE"
  | "SKILL_SCENARIOS_LABEL_FEATURES_PROGRAM"
  | "SKILL_SCENARIOS_REPOSITORY_PARSERS"
  | "SKILL_SCENARIOS_SERVED_PARSERS";

/**
 * The program the environment variable `name` names, which a pi-legion target sets to
 * the runfiles path of a binary Bazel built from this checkout (`$(rlocationpath ...)`, read under
 * TEST_SRCDIR), so a row runs that build rather than linking its own with the host go; an absolute
 * path is taken as it is. Undefined where the variable is unset or empty, as it is outside Bazel,
 * where the caller builds its own. A missing path, or a runfiles path with no TEST_SRCDIR to read
 * it under, throws, naming the variable.
 */
export function prebuiltProgram(name: PrebuiltVariable): string | undefined {
  const given = process.env[name];
  if (given === undefined || given === "") return undefined;
  let program = given;
  if (!path.isAbsolute(given)) {
    const runfiles = process.env.TEST_SRCDIR;
    if (runfiles === undefined || runfiles === "") {
      throw new Error(
        `${name} is the runfiles path ${JSON.stringify(given)}, and TEST_SRCDIR, which it is read under, is unset`
      );
    }
    program = path.join(runfiles, given);
  }
  if (!existsSync(program)) {
    throw new Error(`${name} names ${JSON.stringify(program)}, which does not exist`);
  }
  return program;
}
