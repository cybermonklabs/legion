import { existsSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";
import {
  type Entry,
  fileId,
  type RegisterDirs,
} from "../../packages/contracts/scripts/contracts-register";
import { replayDirectory } from "../../packages/contracts/scripts/contracts-replay";
import { BASE_REF, baseRegister, readBase } from "./base";
import type { Problem } from "./problems";
import { spawn } from "./spawn";

/** The replay rules of contracts:check: recordings are only added against the same base as
 * case tables, and the current pin names a recording directory. */
export function replayProblems(root: string, entries: Entry[], dirs: RegisterDirs): Problem[] {
  const problems: Problem[] = [];
  const ids = new Set<string>();
  for (const entry of entries) {
    if (entry.compatibility !== "replay") continue;
    const id = entry.id ?? fileId(entry);
    ids.add(id);
    if (entry.pin === undefined) continue; // The register reader reports the missing field.
    const pin = entry.pin;
    try {
      const value = readFileSync(join(root, pin), "utf8").trim();
      const directory = replayDirectory(id, value);
      if (
        value === "" ||
        !statSync(join(root, directory), { throwIfNoEntry: false })?.isDirectory()
      ) {
        problems.push({
          kind: "replay",
          entry: id,
          file: pin,
          message: `${id}: pin ${pin} holds ${JSON.stringify(value)}, but its recording directory ${directory} does not exist; record it with ${entry.record}`,
        });
      }
    } catch (error) {
      problems.push({
        kind: "replay",
        entry: id,
        file: pin,
        message: `${id}: pin ${pin} is unreadable: ${error instanceof Error ? error.message : String(error)}`,
      });
    }
  }
  const base = readBase(root);
  if ("kind" in base) return [...problems, base];
  try {
    for (const entry of baseRegister(base, dirs)) {
      if (entry.compatibility === "replay") ids.add(entry.id);
    }
    for (const id of ids) {
      const directory = replayDirectory(id);
      const listed = spawn(
        ["git", "ls-tree", "-r", "-z", base.commit, "--", `${directory}/`],
        root
      );
      if (listed.exitCode !== 0)
        throw new Error(`git ls-tree ${BASE_REF} -- ${directory}/: ${listed.stderr}`);
      for (const row of listed.stdout.split("\0").filter(Boolean)) {
        const tab = row.indexOf("\t");
        const hash = row.slice(0, tab).split(" ")[2];
        const path = row.slice(tab + 1);
        if (!existsSync(join(root, path))) {
          problems.push({
            kind: "replay",
            entry: id,
            file: path,
            message: `${id}: recording ${path} is deleted against ${BASE_REF}: recordings are only added`,
          });
          continue;
        }
        // Hash raw bytes, not decoded text: different invalid UTF-8 bytes are different recordings.
        const current = spawn(["git", "hash-object", "--no-filters", "--", path], root);
        if (current.exitCode !== 0) throw new Error(`git hash-object ${path}: ${current.stderr}`);
        if (current.stdout.trim() !== hash) {
          problems.push({
            kind: "replay",
            entry: id,
            file: path,
            message: `${id}: recording ${path} changed against ${BASE_REF}: recordings are only added`,
          });
        }
      }
    }
  } catch (error) {
    problems.push({
      kind: "base",
      message: `${BASE_REF}: its replay recordings are unreadable: ${error instanceof Error ? error.message : String(error)}`,
    });
  }
  return problems;
}
