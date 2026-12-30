#!/usr/bin/env python3
"""Shows that the tests of what a run decides before Lake has loaded the project can fail, and those of what a step made while its
C compiler changed.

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
BEFORE, WHILE, BROKEN = "a_project_that_changed_before_the_run::by_", "a_project_that_changes_while_lake_loads_it::by_", "a_run_that_was_broken_off::"
LATE = "a_c_compiler_that_changes_while_a_build_runs::by_"
TESTS = {
    "guessed-project": [
        ("lean", "cost", BEFORE + "an_option_of_a_library"),
        ("lean", "cost", WHILE + "the_lakefile_before_it_decides"),
        ("lean", "cost", WHILE + "the_lakefile_after_it_decided"),
        ("lean", "cost", BROKEN + "by_an_error_in_the_load"),
    ],
    "guessed-names": [
        ("lean", "cost", BEFORE + "a_new_module"),
        ("lean", "cost", WHILE + "a_new_module_before_it_decides"),
        ("lean", "cost", WHILE + "a_new_module_after_it_decided"),
        ("lean", "cost", BROKEN + "while_it_kept_the_project"),
        ("lean", "cost", BROKEN + "while_it_kept_the_headers"),
    ],
    "guessed-long": [("lean", "cost", "a_run_starts_over_as_soon_as_lake_has_another_project")],
    "guessed-sources": [
        ("lean", "cost", BEFORE + "an_import_that_the_run_misreads"),
        ("lean", "cost", WHILE + "a_source_before_it_decides"),
        ("lean", "cost", WHILE + "an_import_before_it_decides"),
        ("lean", "cost", BROKEN + "between_a_compile_and_its_record"),
        ("lean", "cost", BROKEN + "by_an_error_in_a_module"),
    ],
    "guessed-looks": [
        ("lean", "cost", WHILE + "a_source_after_it_decided"),
        ("lean", "cost", WHILE + "an_import_after_it_decided"),
    ],
    "guessed-toolchain-before": [("lean", "cost", BEFORE + "the_toolchain")],
    "guessed-toolchain-unseen": [("lean", "cost", WHILE + "the_toolchain_that_comes_back_later")],
    "guessed-tools": [
        ("lean", "cost", WHILE + "a_header"),
        ("lean", "cost", WHILE + "headers_that_come"),
        ("lean", "cost", WHILE + "headers_that_come_where_a_variable_says"),
        ("lean", "cost", WHILE + "headers_that_were_there_twice"),
        ("lean", "cost", WHILE + "a_link_to_headers"),
        ("lean", "cost", WHILE + "a_link_that_led_into_the_project"),
        ("lean", "cost", WHILE + "a_link_behind_a_header"),
        ("lean", "cost", WHILE + "an_earlier_c_compiler"),
        ("lean", "cost", WHILE + "an_assembler_that_comes"),
        ("lean", "cost", WHILE + "a_library_that_comes"),
    ],
    "guessed-asked": [("lean", "cost", WHILE + "other_tools_while_it_asks_what_they_are")],
    "guessed-toolchain": [
        ("lean", "cost", WHILE + "the_toolchain_before_it_decides"),
        ("lean", "cost", WHILE + "the_toolchain_after_it_decided"),
    ],
    "late-tools": [
        ("lean", "cost", LATE + "a_header"),
        ("lean", "cost", LATE + "a_header_that_comes"),
        ("lean", "cost", LATE + "a_link_to_headers"),
        ("lean", "cost", LATE + "headers_that_come"),
        ("lean", "cost", LATE + "an_earlier_c_compiler"),
        ("lean", "cost", LATE + "an_assembler_that_comes"),
    ],
    "guessed-has": [("lean", "cost", WHILE + "a_source_that_lake_does_not_name")],
    "early": [
        ("engine", "changes", "a_unit_that_read_from_one_that_ended_later_is_decided_again"),
        ("engine", "not_kept", "a_unit_that_reads_what_an_older_record_of_another_one_brings_back"),
        ("engine", "plugin", "a_unit_that_was_kept_before_another_one_made_what_it_reads"),
    ],
}

# The tests that pass with the fault too, since another check holds.
#
# Where a file of the toolchain was written before the run, Lake says another stamp for it, and the gate finds another one at the
# file. Each of the two is enough, and `guessed-toolchain-before` takes away both.
#
# Where one is written later, the comparison at the gate saves no result by itself: before a record is written the plug-in looks at
# the stamps of these files once more (`Lake::vouch`), and keeps none of what compiled where one of them changed. So the comparison
# is a second line of defence. With both taken away (`guessed-toolchain-unseen`) the result is wrong.
HELD = {
    "guessed-project": [("lean", "cost", BEFORE + "the_toolchain")],
    "guessed-toolchain": [("lean", "cost", BEFORE + "the_toolchain"), ("lean", "cost", WHILE + "the_toolchain_that_comes_back_later")],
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
        lines = done.stdout.splitlines()
        said = next((" | ".join(lines[at : at + 4]) for at, line in enumerate(lines) if "panicked at" in line), "")
        return done.returncode == 0, said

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
            for place in sorted({place.split("panicked at ")[-1][:300] for place in found}):
                print(f"      {place}", flush=True)
    for fault, tests in HELD.items():
        for crate, file, name in tests:
            passed = sum(run(crate, file, name, fault)[0] for _ in range(options.rounds))
            wrong += passed != options.rounds
            print(f"{'ok ' if passed == options.rounds else 'NOT'} {fault}: {name}: another check holds, with it passes {passed} of {options.rounds}")
    sys.exit(1 if wrong else 0)


if __name__ == "__main__":
    main()
