#!/usr/bin/env python3
"""Shows that the tests of what a run decides before Lake has loaded the project can fail.

    gate.py --work DIR [--rounds N] [--jobs N]

It plants the faults of `faults.py` in a copy of the sources in DIR. Each of these tests has to pass there without a fault, and
to fail in each round with the fault that takes away the comparison for which it is there, and by what it asserts.
"""

import argparse
import os
import pathlib
import subprocess
import sys

import faults

# The crate and the file of each test, its name, and the fault with which it has to fail
TESTS = {
    "guessed-project": [
        ("lean", "cost", "a_run_that_began_without_a_new_module_starts_over"),
        ("lean", "cost", "a_run_that_began_with_other_options_starts_over"),
    ],
    "guessed-sources": [("lean", "cost", "a_run_that_began_with_other_imports_starts_over")],
    "guessed-looks": [("lean", "cost", "a_source_that_is_written_while_the_project_is_loaded_is_seen")],
    "guessed-tools": [("lean", "cost", "a_header_that_is_written_while_the_project_is_loaded_is_seen")],
    "guessed-toolchain": [("lean", "cost", "a_toolchain_that_is_written_while_the_project_is_loaded_is_seen")],
    "guessed-has": [("lean", "cost", "a_source_that_comes_back_while_the_project_is_loaded_is_seen")],
    "early": [
        ("engine", "changes", "a_unit_that_read_from_one_that_ended_later_is_decided_again"),
        ("engine", "not_kept", "a_unit_that_reads_what_an_older_record_of_another_one_brings_back"),
        ("engine", "plugin", "a_unit_that_was_kept_before_another_one_made_what_it_reads"),
    ],
}


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--work", required=True)
    parser.add_argument("--rounds", type=int, default=5)
    parser.add_argument("--jobs", default="2")
    options = parser.parse_args()
    if TESTS.keys() != faults.OF_GATE:
        sys.exit(f"these faults have no test, or no place: {sorted(TESTS.keys() ^ faults.OF_GATE)}")
    copy, target = faults.copied(pathlib.Path(options.work).resolve())

    def run(crate, file, name, fault):
        env = {**os.environ, "CARGO_TARGET_DIR": str(target), "LEANPLUG_FAULT": fault}
        words = ["cargo", "test", f"-j{options.jobs}", "--test", file, name, "--", "--exact"]
        done = subprocess.run(words, cwd=copy / crate, env=env, capture_output=True, text=True)
        if "\nrunning 1 test\n" not in done.stdout:
            sys.exit(f"{name} did not run:\n{done.stdout}{done.stderr}")
        return done.returncode == 0, next((line for line in done.stdout.splitlines() if "panicked at" in line), "")

    wrong = 0
    for fault, tests in TESTS.items():
        for crate, file, name in tests:
            good, _ = run(crate, file, name, "")
            rounds = [run(crate, file, name, fault) for _ in range(options.rounds)]
            # A test that ends in another way than by what it asserts found nothing.
            found = [place for passes, place in rounds if not passes and f"tests/{file}.rs" in place]
            is_right = good and len(found) == options.rounds
            wrong += not is_right
            print(f"{'ok ' if is_right else 'NOT'} {fault}: {name}: without it {'passes' if good else 'FAILS'}, with it fails {len(found)} of {options.rounds}")
            for place in sorted({place.split("panicked at ")[-1] for place in found}):
                print(f"      {place}")
    sys.exit(1 if wrong else 0)


if __name__ == "__main__":
    main()
