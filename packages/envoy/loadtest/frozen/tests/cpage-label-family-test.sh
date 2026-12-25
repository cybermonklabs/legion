#!/usr/bin/env bash
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(cd "${1:-$(dirname "$here")}" && pwd)
T=$(mktemp -d)
python3 -B - "$tools/inputs/step2-m9/page/analyze_v29.py" "$T" << 'PY'
import json
from pathlib import Path
import re
import subprocess
import sys
import unittest

ANALYZER, WORK = map(Path, sys.argv[1:])
REQUEST = "Request changes on an open approval request with a reason that cites an issue"
PARENT = "Set or clear the parent"
EDIT = "Edit a comment that adds or removes a citation"
STATUS = "Status move that unlinks children"


class LabelFamilies(unittest.TestCase):
    def setUp(self):
        self.root = WORK / self._testMethodName
        self.root.mkdir()
        self.logs = []

    def log(self, label, *, page="new", act=REQUEST, judges="all", remaining=20,
            first_side="head", save=30, save_spreads=(30, 30), click=50,
            click_spreads=(50, 50), turns=20, extra_request=False, job=None):
        if job is None:
            job = self.root / f"job-{len(self.logs) + 1}.log"
        if job not in self.logs:
            self.logs.append(job)
        with job.open("a", encoding="utf-8") as out:
            print("CPF-POOL-IDLE " + ("15s" if judges == "first-save" else "production"), file=out)
            print("CPF-JUDGES " + judges, file=out)
            for side, name, nturns, save_ms, elapsed_ms in (
                ("main", "warm", 2, 30, 50),
                ("head", "warm", 2, save, click),
                ("main", "spread-1", 20, save_spreads[0], click_spreads[0]),
                ("main", "spread-2", 20, save_spreads[1], click_spreads[1]),
                ("head", "paired", turns, save, click),
                ("main", "paired", turns, 30, 50),
            ):
                pid = 1000
                for n in range(1, nturns + 1):
                    run = n + (0 if name == "warm" else 2 if name == "spread-1" else 22 if name == "spread-2" else 42)
                    is_first = name == "warm" and n == 1
                    if name == "paired":
                        is_first = side == first_side and n <= turns - remaining
                    if judges == "first-save" and name == "paired":
                        is_first = n % 2 == 0
                    requests = ["PATCH /api/v1/issues/SHAPEA-1"]
                    if extra_request and side == "head" and name == "paired":
                        requests.append("GET /api/v1/issues/SHAPEA-1/events")
                    record = {
                        "check": "c-page:awaited-save", "server": side, "page": page,
                        "width": "iphone" if label.startswith("i_") else "chromium",
                        "set": name, "run": run, "turn": 2 * n + (side == "main"),
                        "act": act, "save_ms": save_ms, "elapsed_ms": elapsed_ms,
                        "notices": 0, "requests": requests, "page_issue": "SHAPEA-1",
                        "request_window": {"found": True, "late_requests": []},
                    }
                    if act == STATUS and side == "head" and name == "paired":
                        record["marks"] = {
                            "total_ms": 3, "self_ms": 3, "calls": 9,
                            "by_function": {"issue_backlink_mark_refs()": [1, 3, 3]},
                        }
                    print(f"CPF-PAIRJSON {label} | {side} | {json.dumps(record)}", file=out)
                    if is_first and name == "paired":
                        pid = 2000 + run
                    print(f"CPF-SAVEPID {label} side={side} run={run} set={name} "
                          f"turn={record['turn']} save={save_ms} pid={pid} logged=1 db_calls=1 "
                          f"first={'yes' if is_first else 'no'}", file=out)
            for side in ("head", "main"):
                print(f"CPF-PAIR {side}:{label} status=0 seconds=1 [1 passed]", file=out)
        return job

    def analyze(self):
        result = subprocess.run([sys.executable, "-B", str(ANALYZER), *map(str, self.logs)],
                                capture_output=True, text=True, check=False)
        self.assertEqual(result.returncode, 0, result.stderr)
        try:
            verdicts = json.loads(result.stderr)
        except ValueError:
            self.fail(f"Analyzer stderr is not verdict JSON: {result.stderr}")
        return verdicts, result.stdout

    def count(self, report, label, kind, want):
        section = re.search(rf"^ACT {re.escape(label)} \| .*?(?=^ACT |^#|\Z)", report, re.M | re.S)
        self.assertIsNotNone(section, f"No report for {label}")
        self.assertRegex(section.group(0),
                         rf"{kind} readings for this act and width in the logs read: {want}(?:\D|$)")

    def test_one_original_and_control2_each_count_one_job(self):
        job = self.log("c_n_request", remaining=14)
        self.log("c_ctl2", remaining=14, job=job)
        verdicts, report = self.analyze()
        for label in ("c_n_request", "c_ctl2"):
            self.assertEqual(verdicts[f"{label}|save"], "new-job", label)
            self.count(report, label, "new-Job", 1)

    def test_two_originals_and_control2_are_not_three_original_jobs(self):
        for prefix in ("c", "i"):
            with self.subTest(width=prefix):
                job = self.log(f"{prefix}_n_request", remaining=14)
                self.log(f"{prefix}_ctl2", remaining=14, job=job)
                self.log(f"{prefix}_n_request_retry", remaining=14)
        verdicts, report = self.analyze()
        for prefix in ("c", "i"):
            for label, count in ((f"{prefix}_n_request", 2),
                                 (f"{prefix}_n_request_retry", 2), (f"{prefix}_ctl2", 1)):
                self.assertEqual(verdicts[f"{label}|save"], "new-job", label)
                self.count(report, label, "new-Job", count)

    def test_one_original_and_two_control2_jobs_stay_separate(self):
        self.log("c_n_request", remaining=14)
        self.log("c_ctl2", remaining=14)
        self.log("c_ctl2_retry", remaining=14)
        verdicts, report = self.analyze()
        for label, count in (("c_n_request", 1), ("c_ctl2", 2), ("c_ctl2_retry", 2)):
            self.assertEqual(verdicts[f"{label}|save"], "new-job", label)
            self.count(report, label, "new-Job", count)

    def test_three_original_jobs_escalate_without_escalating_control2(self):
        for label in ("c_n_request", "c_n_request_retry", "c_n_request_third"):
            self.log(label, remaining=14)
        self.log("c_ctl2", remaining=14)
        verdicts, report = self.analyze()
        for label in ("c_n_request", "c_n_request_retry", "c_n_request_third"):
            self.assertEqual(verdicts[f"{label}|save"], "architect", label)
            self.count(report, label, "new-Job", 3)
        self.assertEqual(verdicts["c_ctl2|save"], "new-job")
        self.count(report, "c_ctl2", "new-Job", 1)

    def test_three_control2_jobs_keep_their_own_escalation(self):
        self.log("c_n_request", remaining=14)
        for label in ("c_ctl2", "c_ctl2_retry", "c_ctl2_third"):
            self.log(label, remaining=14)
        verdicts, report = self.analyze()
        self.assertEqual(verdicts["c_n_request|save"], "new-job")
        self.count(report, "c_n_request", "new-Job", 1)
        for label in ("c_ctl2", "c_ctl2_retry", "c_ctl2_third"):
            self.assertEqual(verdicts[f"{label}|save"], "architect", label)
            self.count(report, label, "new-Job", 3)

    def test_fifteen_shared_turns_and_control2_delay_keep_their_verdicts(self):
        self.log("c_n_request", remaining=15)
        self.log("c_n_request_main_first", remaining=15, first_side="main")
        self.log("c_ctl2", save=50)
        verdicts, _ = self.analyze()
        self.assertEqual(verdicts["c_n_request|save"], "pass")
        self.assertEqual(verdicts["c_n_request_main_first|save"], "pass")
        self.assertEqual(verdicts["c_ctl2|save"], "fail")
        self.assertEqual(verdicts["c_ctl2|r43"], "pass")

    def test_two_noisy_original_saves_do_not_pool_with_control2(self):
        for label in ("c_n_request", "c_n_request_retry", "c_ctl2"):
            self.log(label, save_spreads=(30, 60))
        verdicts, report = self.analyze()
        for label, count in (("c_n_request", 2), ("c_n_request_retry", 2), ("c_ctl2", 1)):
            self.assertEqual(verdicts[f"{label}|save"], "noisy", label)
            self.assertNotIn(f"{label}|save_pooled", verdicts)
            self.count(report, label, "noisy", count)
        self.assertNotIn("pooled (v29) save:", report)

    def test_noisy_save_pools_use_three_jobs_of_the_same_family(self):
        for n, spreads in enumerate(((30, 60), (60, 30), (30, 60)), 1):
            self.log(f"c_n_request_{n}", save_spreads=spreads)
            self.log(f"c_ctl2_r{n}", save=50, save_spreads=spreads)
        self.log("c_n_request_4", save=100, save_spreads=(30, 60))
        self.log("c_ctl2_r4", save_spreads=(30, 60))
        verdicts, report = self.analyze()
        for n in range(1, 4):
            self.assertEqual(verdicts[f"c_n_request_{n}|save_pooled"], "pass")
            self.assertEqual(verdicts[f"c_ctl2_r{n}|save_pooled"], "fail")
        for label in ("c_n_request_4", "c_ctl2_r4"):
            self.assertEqual(verdicts[f"{label}|save"], "noisy")
            self.assertNotIn(f"{label}|save_pooled", verdicts)
        self.assertEqual(report.count("pooled (v29) save:"), 2)

    def test_persistently_noisy_save_pools_still_escalate(self):
        for n in range(1, 4):
            self.log(f"c_n_request_{n}", save_spreads=(30, 60))
            self.log(f"c_ctl2_r{n}", save=50, save_spreads=(30, 60))
        verdicts, _ = self.analyze()
        for n in range(1, 4):
            self.assertEqual(verdicts[f"c_n_request_{n}|save_pooled"], "architect")
            self.assertEqual(verdicts[f"c_ctl2_r{n}|save_pooled"], "architect")

    def test_distinct_controls_cannot_complete_an_original_click_pool(self):
        for label in ("c_t_parent", "c_t_parent_retry", "c_ctl4", "c_ctl5"):
            self.log(label, page="today", act=PARENT, click_spreads=(50, 80))
        verdicts, report = self.analyze()
        for label in ("c_t_parent", "c_t_parent_retry", "c_ctl4", "c_ctl5"):
            self.assertEqual(verdicts[f"{label}|click"], "noisy", label)
            self.assertNotIn(f"{label}|click_pooled", verdicts)
        self.assertNotIn("pooled (v29) click:", report)

    def test_noisy_click_pools_retain_original_and_control_verdicts(self):
        for n, spreads in enumerate(((50, 80), (80, 50), (80, 110)), 1):
            self.log(f"c_t_parent_{n}", page="today", act=PARENT, click_spreads=spreads)
            self.log(f"c_ctl4_r{n}", page="today", act=PARENT, click=100, click_spreads=spreads)
        self.log("c_ctl5", page="today", act=PARENT, click_spreads=(50, 80), extra_request=True)
        verdicts, report = self.analyze()
        for n in range(1, 4):
            self.assertEqual(verdicts[f"c_t_parent_{n}|click_pooled"], "pass")
            self.assertEqual(verdicts[f"c_ctl4_r{n}|click_pooled"], "fail")
        self.assertEqual(verdicts["c_ctl5|requests"], "fail")
        self.assertEqual(verdicts["c_ctl5|click"], "noisy")
        self.assertNotIn("c_ctl5|click_pooled", verdicts)
        self.assertEqual(report.count("pooled (v29) click:"), 2)

    def test_request_only_jobs_do_not_complete_timed_pools(self):
        for label in ("c_t_edit", "c_t_edit_retry"):
            self.log(label, page="today", act=EDIT, remaining=14, click_spreads=(50, 80))
        self.log("c_t_edit_tr1", page="today", act=EDIT, judges="requests", remaining=14,
                 turns=100, click_spreads=(50, 80))
        verdicts, report = self.analyze()
        for label in ("c_t_edit", "c_t_edit_retry"):
            self.assertEqual(verdicts[f"{label}|save"], "new-job")
            self.count(report, label, "new-Job", 2)
            self.assertNotIn(f"{label}|click_pooled", verdicts)
        self.assertEqual({k: v for k, v in verdicts.items() if k.startswith("c_t_edit_tr1|")}, {
            "c_t_edit_tr1|playwright_head": "pass", "c_t_edit_tr1|playwright_main": "pass",
            "c_t_edit_tr1|requests": "pass",
        })
        self.assertNotIn("pooled (v29) click:", report)

    def test_first_save_jobs_do_not_complete_click_pools(self):
        for label in ("c_t_status_v25", "c_t_status_retry"):
            self.log(label, page="today", act=STATUS, turns=100, remaining=100,
                     click_spreads=(50, 80))
        self.log("c_t_status_first", page="today", act=STATUS, judges="first-save", turns=100,
                 click_spreads=(50, 80))
        verdicts, report = self.analyze()
        for label in ("c_t_status_v25", "c_t_status_retry"):
            self.assertEqual(verdicts[f"{label}|click"], "noisy")
            self.assertEqual(verdicts[f"{label}|marks_v25_p90"], "pass")
            self.assertNotIn(f"{label}|click_pooled", verdicts)
        self.assertEqual({k: v for k, v in verdicts.items() if k.startswith("c_t_status_first|")}, {
            "c_t_status_first|marks_v25_first": "pass",
        })
        self.assertNotIn("pooled (v29) click:", report)


unittest.main(argv=[sys.argv[0]], verbosity=2)
PY
rc=$?
if [ "$rc" = 0 ]; then
  echo "PASS cpage-label-family-test"
  rm -rf "$T"
else
  echo "work dir $T"
fi
exit "$rc"
