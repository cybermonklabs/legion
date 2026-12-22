import { statSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { judgeFixtures, loadFixtureSet } from "./relay-too-large-fixtures";
import { judgeRun } from "./relay-too-large-judge";
import { mutationOutcome } from "./relay-too-large-mutation";
import { MUTATIONS } from "./relay-too-large-mutations";

// The command line of the live check of a message too large to relay that
// scripts/e2e/relay-too-large-sessions.sh drives against the real sessions it starts (Oh My Pi,
// Claude Code and Codex, as its --sessions requests), and of the check of its reading against
// captures of every output it reads (scripts/e2e/testdata/relay-too-large/).
//
//   bun scripts/e2e/lib/relay-too-large-parser.ts --check-fixtures <dir>
//   bun scripts/e2e/lib/relay-too-large-parser.ts --judge <run-dir>
//
// --check-fixtures reads the fixtures of every row of FIXTURE_ROWS, each of which must be in <dir>
// with its source and, for each of EXPECTED_KEYS, its expected value in <dir>/manifest.json
// (relay-too-large-fixtures.ts). The head's fixtures must read as manifest.json expects and pass
// every criterion of relay-too-large-criteria.ts. The baseline's must read as manifest.json expects
// and fail those criteria for the reasons main's code gives them: no notice, its
// silent-acknowledgement WARN line (one after step 1, then 1 + k), and a 200 for the band probe.
// Then each of MUTATIONS (relay-too-large-mutations.ts), a copy of the fixtures with one fault,
// must fail with its own diagnostic. Exit 0 when all of that holds, 1 when any of it does not.
//
// --judge reads a run directory the driver wrote, its manifest.json and the raw outputs beside it,
// holds every session the run requested to every criterion (judgeRun, relay-too-large-judge.ts),
// writes <run-dir>/verdict.json ({pass, failures, summary}) and exits 0 on a pass, 1 on a fail.
// Exit 2 for a wrong command line.

export interface FixtureCheck {
  failures: string[];
  lines: string[];
}

/** The fixture check of DIR: its failures (none for a pass) and what it found. */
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
