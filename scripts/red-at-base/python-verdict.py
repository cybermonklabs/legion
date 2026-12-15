#!/usr/bin/env python3
"""Run one enumerated unittest and report its verdict to a separate file."""
import os
from pathlib import Path
import sys
import unittest

selector, required_name, answer_name, worktree, *copied = sys.argv[1:]
required = Path(required_name).resolve()
answer = Path(answer_name)
sys.path[0] = os.getcwd()


def cases(suite):
    for item in suite:
        if isinstance(item, unittest.TestSuite):
            yield from cases(item)
        else:
            yield item


def report(verdict, why):
    answer.write_text(f"{verdict}\t{why}\n", encoding="utf-8")


loader = unittest.TestLoader()
suite = loader.loadTestsFromName(selector)
selected = list(cases(suite))
if loader.errors or len(selected) != 1 or selected[0].id() != selector:
    report("NO-TEST", f"{selector} did not enumerate exactly one selected test")
    sys.exit(0)
module = sys.modules.get(selected[0].__class__.__module__)
source = getattr(module, "__file__", None)
copied_files = {(Path(worktree) / name).resolve() for name in copied}
if not source or Path(source).resolve() not in copied_files:
    report("NO-TEST", f"{selector} did not enumerate from a copied test file")
    sys.exit(0)

result = unittest.TextTestRunner(stream=sys.stderr, verbosity=2).run(suite)
# The guard's error: a FileNotFoundError whose message ends with the required file's path, as
# "<what the guard checks> production implementation missing: <path>".
last = result.errors[0][1].rstrip().splitlines()[-1] if len(result.errors) == 1 else ''
if (result.testsRun == 0 and len(result.errors) == 1 and not result.failures
        and not result.skipped and not required.is_file()
        and last.startswith('FileNotFoundError: ')
        and last.endswith(f' production implementation missing: {required}')):
    report("BUILD-FAILED", last)
elif result.testsRun == 1 and result.failures and not result.errors:
    report("RED", f"{selector} failed its assertion")
elif result.testsRun == 1 and result.wasSuccessful() and not result.skipped:
    report("GREEN", f"{selector} passed")
else:
    report("NO-TEST", f"{selector} did not run to a passing or failing assertion")
