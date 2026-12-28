import { statSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { judgeFixtures, loadFixtureSet } from "./relay-too-large-fixtures";
import { judgeRun } from "./relay-too-large-judge";
import { mutationOutcome } from "./relay-too-large-mutation";
import { MUTATIONS } from "./relay-too-large-mutations";

export interface FixtureCheck {
  failures: string[];
  lines: string[];
}

export function checkFixtures(dir: string): FixtureCheck {
  const files = loadFixtureSet(dir);
  const { failures, rejection } = judgeFixtures(files);
  const lines = [`fixtures: ${files.size} files read from ${dir}`];
  if (failures.length > 0) return { failures, lines };
  lines.push("head: every fixture reads as manifest.json expects and passes every criterion");
  for (const reason of rejection) lines.push(`baseline rejected: ${reason}`);
  for (const mutation of MUTATIONS) {
    const outcome = mutationOutcome(files, mutation);
    if (outcome.caught) {
      lines.push(`caught ${mutation.name}: ${outcome.diagnostic}`);
    } else {
      failures.push(outcome.diagnostic);
    }
  }
  return { failures, lines };
}

const USAGE = "usage: relay-too-large-parser.ts --check-fixtures <dir> | --judge <run-dir>\n";

function main(args: string[]): number {
  const [mode, dir] = args;
  const known = mode === "--check-fixtures" || mode === "--judge";
  if (args.length !== 2 || !known || !statSync(dir, { throwIfNoEntry: false })?.isDirectory()) {
    process.stderr.write(USAGE);
    return 2;
  }
  if (mode === "--check-fixtures") {
    const check = checkFixtures(dir);
    for (const line of check.lines) process.stdout.write(`${line}\n`);
    for (const failure of check.failures) process.stdout.write(`FAIL ${failure}\n`);
    if (check.failures.length > 0) {
      process.stdout.write(`FAIL: ${check.failures.length} faults in the fixtures of ${dir}\n`);
      return 1;
    }
    const caught = check.lines.filter((line) => line.startsWith("caught ")).length;
    process.stdout.write(
      `PASS: the head's fixtures pass, the baseline's are rejected, and all ${caught} mutations are caught\n`
    );
    return 0;
  }
  const verdict = judgeRun(dir);
  const path = join(dir, "verdict.json");
  writeFileSync(path, `${JSON.stringify(verdict, null, 2)}\n`);
  for (const failure of verdict.failures) process.stdout.write(`FAIL ${failure}\n`);
  if (!verdict.pass) {
    process.stdout.write(`FAIL: ${verdict.failures.length} criteria fail; see ${path}\n`);
    return 1;
  }
  const passed = "every requested session meets every criterion of c-real-sessions";
  process.stdout.write(`PASS: ${passed} (${path})\n`);
  return 0;
}

if (import.meta.main) process.exitCode = main(process.argv.slice(2));
