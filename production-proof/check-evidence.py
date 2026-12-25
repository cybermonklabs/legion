#!/usr/bin/env python3

import pathlib
import re
import sys


def refuse(message):
    raise SystemExit("production proof evidence: " + message)


if len(sys.argv) != 3:
    refuse("usage: check-evidence.py <proof.log> <postgres-version.log>")

proof = pathlib.Path(sys.argv[1]).read_text()
postgres = pathlib.Path(sys.argv[2]).read_text()
parent = "TestTheRunnerExhaustsItsRetryBudgetUnderAHolderThenAFreshRunCompletes"
leaf = parent + "/transactional_first_lock"
migration = "20261207130000_things_vacuum.up.sql"
version = "20261207130000"
lines = [line.strip() for line in proof.splitlines()]
started = [line.removeprefix("=== RUN   ") for line in lines if line.startswith("=== RUN   ")]
if started != [parent, leaf]:
    refuse("the harness did not run exactly the named transactional row: " + repr(started))
if any("--- SKIP:" in line or "--- FAIL:" in line for line in lines):
    refuse("the selected harness row skipped or failed")


def one(pattern, label):
    matches = [line for line in lines if re.fullmatch(pattern, line)]
    if len(matches) != 1:
        refuse(f"expected one {label} line, found {len(matches)}")
    return matches[0]


parent_pass = one(re.escape("--- PASS: " + parent) + r" \([0-9.]+s\)", "parent PASS")
leaf_pass = one(re.escape("--- PASS: " + leaf) + r" \([0-9.]+s\)", "transactional row PASS")
if lines.count("PASS") != 1:
    refuse("the test binary did not report PASS exactly once")
settings = re.escape("under production's settings (lock_timeout 5s, concurrent index bound 5m0s, retry budget 3m0s)")
failed = one(r"run retry proof things: child retry proof things \(application [^)]+\) " + settings + r" exited [1-9][0-9]*; elapsed wall time .+", "failed ordinary child")
attempts = [
    line for line in lines
    if re.fullmatch(
        r"run retry proof things: attempt [1-9][0-9]* of migration "
        + re.escape(migration)
        + r" timed out in its first-lock phase \(the runner's log names lock_timeout 2000ms\); spent .+, remaining .+ of retry budget 3m0s; runner reason: .+",
        line,
    )
]
if len(attempts) < 3:
    refuse(f"expected at least 3 first-lock attempts under the 3m0s budget, found {len(attempts)}")
fresh = one(r"run retry proof things: child retry proof things restart \(application [^)]+\) " + settings + r" exited 0; elapsed wall time .+", "fresh ordinary child")
terminal = one(r"retry proof things: migration " + re.escape(migration) + r" blocked by the access exclusive holder on things: [0-9]+ attempts, each timed out, in its first-lock phase under lock_timeout 2s .+; the child exited [1-9][0-9]*; terminal reason: pgmigrate: a migration gave up waiting for a lock on its last attempt; (?:the next pause would take|the pause after it took) the run's timed-out attempts and pauses past its retry budget, so the runner fails; timed-out attempts, diagnoses and pauses spent .+ of 3m0s \(remaining .+\); elapsed wall time .+", "terminal production-budget refusal")
rollback = one(re.escape("retry proof things: the failed child left no row of version " + version + " and no change of the schema; once the holders were released, a fresh child on the same database completed"), "rollback and same-database restart")
audit = one(re.escape("retry proof things: the fresh child ran the migration's SQL on the same database and committed version " + version + " (read by the commit audit)"), "fresh-child commit audit")
if "PostgreSQL 18." not in postgres:
    refuse("the server version log names no PostgreSQL 18 server")

print("production proof evidence: PostgreSQL server: " + postgres.strip())
print(f"production proof evidence: first-lock attempts under the 3m0s budget: {len(attempts)}")
for line in (failed, attempts[-1], terminal, rollback, fresh, audit, parent_pass, leaf_pass, "PASS"):
    print("production proof evidence: " + line)
