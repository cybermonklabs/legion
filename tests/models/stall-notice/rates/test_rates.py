"""Controls for the fixed-window measurements, including historical base and reopen events."""
import copy
from contextlib import redirect_stdout
import csv
import io
import json
from pathlib import Path
import runpy
import subprocess
import sys
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch

import measure


class RateControls(unittest.TestCase):
    def test_changed_number_is_refused(self):
        with self.assertRaisesRegex(ValueError, "main_pushes.*expected 603.*got 604"):
            measure.compare({"main_pushes": 603}, {"main_pushes": 604})

    def test_empty_population_is_unknown(self):
        with self.assertRaisesRegex(ValueError, "UNKNOWN"):
            measure.distribution([])

    def test_non_main_merge_is_not_a_main_push(self):
        merged = [{"number": 1, "mergedAt": "2026-11-22T11:29:26Z"},
                  {"number": 2, "mergedAt": "2026-11-22T12:29:26Z"}]
        history = [{"number": 1, "baseRefName": "main", "events": []},
                   {"number": 2, "baseRefName": "main", "events": [
                       {"__typename": "BaseRefChangedEvent", "createdAt": "2026-11-23T10:29:26Z",
                        "previousRefName": "stack", "currentRefName": "main"}]}]
        self.assertEqual([measure.START + 3600], measure.main_push_times(merged, history))

    def test_closed_before_window_needs_no_old_base_reconstruction(self):
        pr = {"number": 3, "createdAt": "2026-11-20T10:29:26Z", "baseRefName": None,
              "events": [{"__typename": "ClosedEvent", "createdAt": "2026-11-21T10:29:26Z"}]}
        self.assertEqual([], measure.main_intervals(pr))

    def test_base_change_and_reopen_change_concurrency(self):
        # One PR leaves main while open, returns while closed, then reopens. The current
        # base and final closedAt alone would falsely count the whole interval on main.
        pr = {"number": 1, "createdAt": "2026-11-22T10:29:26Z", "baseRefName": "main",
              "events": [
                  {"__typename": "BaseRefChangedEvent", "createdAt": "2026-11-22T11:29:26Z",
                   "previousRefName": "main", "currentRefName": "other"},
                  {"__typename": "ClosedEvent", "createdAt": "2026-11-22T12:29:26Z"},
                  {"__typename": "BaseRefChangedEvent", "createdAt": "2026-11-22T13:29:26Z",
                   "previousRefName": "other", "currentRefName": "main"},
                  {"__typename": "ReopenedEvent", "createdAt": "2026-11-22T14:29:26Z"},
                  {"__typename": "MergedEvent", "createdAt": "2026-11-22T15:29:26Z"}]}
        spans = measure.main_intervals(pr)
        self.assertEqual([(measure.START, measure.START + 3600),
                          (measure.START + 14400, measure.START + 18000)], spans)
        broken = copy.deepcopy(pr)
        broken["events"] = []
        self.assertNotEqual(measure.main_intervals(broken), spans)

    def test_half_open_window_excludes_end(self):
        self.assertFalse(measure.in_window(measure.END_TEXT))
        self.assertTrue(measure.in_window(measure.START_TEXT))


class HeadPushControls(unittest.TestCase):
    def run_capture(self, population, records=None, suites=None):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        directory = Path(scratch.name)
        with patch.object(sys, 'argv', ['headpush.py', str(directory)]):
            script = runpy.run_path(str(Path(measure.__file__).with_name('headpush.py')))
        main = script['main']
        script = main.__globals__
        script['SUITES'].update(suites or {})
        response = SimpleNamespace(returncode=0, stdout=json.dumps(population), stderr='')
        with patch.object(subprocess, 'run', return_value=response), \
                patch.dict(script, {'read_pr': lambda number: records[number], 'fetch_suites': lambda _: None,
                                    'chain': lambda *_: ({}, set(), None)}), redirect_stdout(io.StringIO()):
            code = main()
        rows = list(csv.DictReader((directory / 'per_pr.tsv').read_text().splitlines(), delimiter='\t'))
        return code, rows

    def cohort(self):
        return [{'number': 1, 'headRefName': 'legion/example', 'mergedAt': '2026-11-22T12:29:26Z'}]

    def record(self):
        return {'number': 1, 'headRefName': 'legion/example', 'headRefOid': 'during',
                'createdAt': '2026-11-22T11:29:26Z', 'mergedAt': '2026-11-22T12:29:26Z',
                'commits': [('before', 1), ('during', 1), ('after', 1)], 'forces': []}

    def suites(self):
        return {sha: [{'branch': 'legion/example', 'created': when}] for sha, when in (
            ('before', '2026-11-22T10:29:26Z'), ('during', '2026-11-22T11:59:26Z'),
            ('after', '2026-11-22T13:29:26Z'))}

    def test_after_merge_pushes_remain_visible_outside_the_bounded_push_count(self):
        code, rows = self.run_capture(self.cohort(), {1: self.record()}, self.suites())
        self.assertEqual(code, 0)
        self.assertEqual([(r['pushes'], r['pushes_while_open'], r['pushes_after_merge']) for r in rows],
                         [('2', '1', '1')])

    def test_head_push_cohort_excludes_the_fixed_windows_end(self):
        population = self.cohort() + [{'number': 2, 'headRefName': 'legion/end', 'mergedAt': measure.END_TEXT}]
        code, rows = self.run_capture(population, {1: self.record()}, self.suites())
        self.assertEqual(code, 0)
        self.assertEqual([r['number'] for r in rows], ['1'])

    def test_empty_head_push_population_fails(self):
        with self.assertRaisesRegex(SystemExit, 'UNKNOWN.*empty'):
            self.run_capture([])

    def test_unread_head_push_population_exits_unsuccessfully(self):
        code, rows = self.run_capture(self.cohort(), {1: RuntimeError('unreadable history')})
        self.assertEqual(code, 1)
        self.assertEqual([r['status'] for r in rows], ['UNKNOWN'])


if __name__ == "__main__":
    unittest.main()
