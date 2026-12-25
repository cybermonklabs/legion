import { createHash } from "node:crypto";
import { readFileSync, realpathSync } from "node:fs";

const ROW =
  /^github:[A-Za-z0-9._-]+\/[A-Za-z0-9._-]+@([A-Za-z0-9._-]+) ([A-Za-z0-9._-]+) [0-9a-f]{64}$/;

function setting(
  env: Readonly<Record<string, string | undefined>>,
  name: string
): string | undefined {
  const value = env[name];
  return value === undefined || value === "" ? undefined : value;
}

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
