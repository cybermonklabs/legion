import { createHash } from "node:crypto";
import { readFileSync, realpathSync } from "node:fs";

/** The shape of `LEGION_TEST_OMP_ROW`'s file, which `rig.sh` holds a row to (`pinned_omp_sha256`):
 *  `github:<owner>/<repo>@<version> <version> <digest>`, each part of [A-Za-z0-9._-] with no `..`
 *  in the pin, the version written twice and the archive's digest as 64 lowercase hex. */
const ROW =
  /^github:[A-Za-z0-9._-]+\/[A-Za-z0-9._-]+@([A-Za-z0-9._-]+) ([A-Za-z0-9._-]+) [0-9a-f]{64}$/;

/** `name`'s value in `env`, where an empty value reads as unset, as `test/prebuilt.ts` reads one. */
function setting(
  env: Readonly<Record<string, string | undefined>>,
  name: string
): string | undefined {
  const value = env[name];
  return value === undefined || value === "" ? undefined : value;
}

/**
 * Prints, through `print`, the one line that binds a pane test to the Oh My Pi it starts, and
 * answers it: `omp executable: caller=<caller> sha256=<digest> row=<row> path=<path>`. `path` is
 * the file `LEGION_TEST_OMP` names with every link followed, last so that a space in it parses,
 * and `sha256` that file's digest. `row` is `LEGION_TEST_OMP_ROW`'s file, trimmed, which the omp
 * tool sets beside the binary (`bazel/tools/defs.bzl`), or `none` where that variable is unset, as
 * in a run outside Bazel. A pane test calls it before its pane starts, so it cannot pass without
 * the line: it throws where `LEGION_TEST_OMP` is unset or its file cannot be read, and where the
 * row's file cannot be read or is not the row's shape.
 */
export function printOmpExecutable(
  env: Readonly<Record<string, string | undefined>>,
  caller: string,
  print: (line: string) => void = (line) => process.stdout.write(`${line}\n`)
): string {
  const given = setting(env, "LEGION_TEST_OMP");
  if (given === undefined) throw new Error("LEGION_TEST_OMP is unset, so no executable is named");
  let resolved: string;
  let bytes: Buffer;
  try {
    resolved = realpathSync(given);
    bytes = readFileSync(resolved);
  } catch (error) {
    throw new Error(
      `LEGION_TEST_OMP names ${JSON.stringify(given)}, which cannot be read: ${error}`
    );
  }
  const rowFile = setting(env, "LEGION_TEST_OMP_ROW");
  let row = "none";
  if (rowFile !== undefined) {
    try {
      row = readFileSync(rowFile, "utf8").trim();
    } catch (error) {
      throw new Error(
        `LEGION_TEST_OMP_ROW names ${JSON.stringify(rowFile)}, which cannot be read: ${error}`
      );
    }
    const shape = ROW.exec(row);
    if (shape === null || shape[1] !== shape[2] || row.includes("..")) {
      throw new Error(
        `LEGION_TEST_OMP_ROW's file holds ${JSON.stringify(row)}, not github:<owner>/<repo>@<version> <version> <64 hex>`
      );
    }
  }
  const sha256 = createHash("sha256").update(bytes).digest("hex");
  const line = `omp executable: caller=${caller} sha256=${sha256} row=${row} path=${resolved}`;
  print(line);
  return line;
}
