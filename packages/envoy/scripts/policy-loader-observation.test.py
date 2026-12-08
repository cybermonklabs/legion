#!/usr/bin/env python3
"""The fixture controls of policy-loader-observation.py.

    python3 packages/envoy/scripts/policy-loader-observation.test.py LoaderObservationTests.test_windows -v

test_windows writes one window per row and runs the real command on it. Each row is the complete
two-period window with one change. The window's pages have the shapes of real
projects.timeSeries.list answers: CUMULATIVE DOUBLE counters with a start time, GAUGE points with
doubleValue numbers, "NaN" strings and int64Value strings, fractional RFC 3339 times, the newest
point first, and one series that runs on from the first page into the second behind a
nextPageToken. The pod inventory has the shape of kubectl get pods -o json. Every label, time and
value is invented. A pass here proves the command's arithmetic on these windows, not any
production window.
"""

import json
import math
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

CLI = Path(__file__).with_name("policy-loader-observation.py")
MS = 1000
BASE = 1767225600  # 2026-01-01T00:00:00Z, the start of a 300-second period
P0, P1, P2, P3 = (BASE + 300 * k for k in range(4))
START, END = "2026-01-01T00:03:30Z", "2026-01-01T00:16:30Z"
# One scrape a minute from 00:03:45.250 to 00:15:45.250: two samples before the first period
# (00:05) and one after the last one's end (00:15).
SAMPLES = [(BASE + 225) * MS + 250 + 60 * MS * i for i in range(13)]
BOOT = (BASE - 3600) * MS  # every process started an hour before the window
LOADS = (
    ("initial", "success"), ("initial", "failure"),
    ("scheduled", "success"), ("scheduled", "failure"), ("scheduled", "lost_claim"),
    ("catch_up", "success"), ("catch_up", "failure"),
)
# Each process's boot: its first load and its catch-up load, one List each.
BOOT_COUNTS = {"list": 2, "initial,success": 1, "catch_up,success": 1}
RESOURCE = {"project_id": "example-project", "location": "us-central1", "cluster": "example-cluster", "namespace": "example-ns", "job": "broker"}
EXIT = {"PASS": 0, "FAIL": 1, "INCOMPLETE": 3}


def at(second):
    return (BASE + second) * MS


def stamp(ms):
    seconds, millis = divmod(ms, MS)
    text = time.strftime("%Y-%m-%dT%H:%M:%S", time.gmtime(seconds))
    return f"{text}.{millis:03d}Z" if millis else f"{text}Z"


def pod(serves):
    """One process: the times its scheduled loads served a period (each one List and one scheduled
    success), other counter moves (events), revision and age overrides, series left out (drop),
    scrapes missed (gap) and counters that restarted (reset)."""
    return {"serves": serves, "events": [], "revision": {}, "age": {}, "drop": set(), "gap": set(), "reset": {}}


def complete():
    """broker-a serves 00:05 and 00:15; broker-b served 00:00 and serves 00:10."""
    return {
        "broker-a": pod({at(302): P1, at(902): P3}),
        "broker-b": pod({at(2): P0, at(603): P2}),
    }


def counted(spec, slot, ms):
    count = BOOT_COUNTS.get(slot, 0) + sum(1 for when, moved in spec["events"] if moved == slot and when <= ms)
    if slot in ("list", "scheduled,success"):
        count += sum(1 for when in spec["serves"] if when <= ms)
    return count


def counter_point(spec, slot, ms):
    began, value = BOOT, counted(spec, slot, ms)
    reset = spec["reset"].get(slot)
    if reset is not None and ms >= reset:
        began, value = reset, value - counted(spec, slot, reset)
    return {"interval": {"startTime": stamp(began), "endTime": stamp(ms)}, "value": {"doubleValue": value}}


def gauge_point(ms, value):
    return {"interval": {"startTime": stamp(ms), "endTime": stamp(ms)}, "value": value}


def served(spec, ms):
    starts = [start for when, start in spec["serves"].items() if when <= ms]
    return {"doubleValue": max(starts) if starts else "NaN"}


def age(window, spec, ms):
    """The shared observation's age: since the listing start, 1.5 s before its commit, of the
    fleet's last scheduled load."""
    if ms in spec["age"]:
        value = spec["age"][ms]
    else:
        listed = max(when - 1500 for other in window.values() for when in other["serves"] if when - 1500 <= ms)
        value = (ms - listed) / MS
    return {"doubleValue": "NaN" if math.isnan(value) else value}


def revision(spec, ms):
    value = 42
    for since, changed in sorted(spec["revision"].items()):
        if since <= ms:
            value = changed
    return {"int64Value": str(value)}


def series(metric, kind, name, labels, value_type, points):
    return {
        "metric": {
            "labels": {**labels, "pod": name, "container": "broker", "top_level_controller_name": "broker", "top_level_controller_type": "Deployment"},
            "type": f"prometheus.googleapis.com/{metric}/{kind}",
        },
        "resource": {"type": "prometheus_target", "labels": {**RESOURCE, "instance": f"{name}:metrics"}},
        "metricKind": "CUMULATIVE" if kind == "counter" else "GAUGE",
        "valueType": value_type,
        "points": points,
    }


def responses(window):
    """Each metric's time series, as one projects.timeSeries.list answer holds them."""
    found = {metric: [] for metric in ("broker_policy_store_reads_total", "broker_policy_full_loads_total", "broker_policy_loader_served_period_start_seconds", "broker_policy_revision", "broker_policy_age_seconds")}
    for name, spec in window.items():
        newest = [ms for ms in reversed(SAMPLES) if ms not in spec["gap"]]
        if "list" not in spec["drop"]:
            found["broker_policy_store_reads_total"].append(series("broker_policy_store_reads_total", "counter", name, {"read": "list"}, "DOUBLE", [counter_point(spec, "list", ms) for ms in newest]))
        found["broker_policy_store_reads_total"].append(series("broker_policy_store_reads_total", "counter", name, {"read": "describe"}, "DOUBLE", [counter_point(spec, "describe", ms) for ms in newest]))
        for cause, result in LOADS:
            slot = f"{cause},{result}"
            if slot not in spec["drop"]:
                found["broker_policy_full_loads_total"].append(series("broker_policy_full_loads_total", "counter", name, {"cause": cause, "result": result}, "DOUBLE", [counter_point(spec, slot, ms) for ms in newest]))
        found["broker_policy_loader_served_period_start_seconds"].append(series("broker_policy_loader_served_period_start_seconds", "gauge", name, {}, "DOUBLE", [gauge_point(ms, served(spec, ms)) for ms in newest]))
        found["broker_policy_revision"].append(series("broker_policy_revision", "gauge", name, {}, "INT64", [gauge_point(ms, revision(spec, ms)) for ms in newest]))
        found["broker_policy_age_seconds"].append(series("broker_policy_age_seconds", "gauge", name, {}, "DOUBLE", [gauge_point(ms, age(window, spec, ms)) for ms in newest]))
    return found


def pages(items):
    """Two pages: the middle series' points run on from the first page into the second, behind
    the first page's nextPageToken."""
    middle = len(items) // 2
    split = items[middle]
    half = len(split["points"]) // 2
    return [
        {"timeSeries": items[:middle] + [{**split, "points": split["points"][:half]}], "nextPageToken": "fixture-page-2", "unit": "{not_a_unit}"},
        {"timeSeries": [{**split, "points": split["points"][half:]}] + items[middle + 1:], "unit": "{not_a_unit}"},
    ]


def inventory(names):
    return {"apiVersion": "v1", "kind": "List", "metadata": {"resourceVersion": ""}, "items": [
        {
            "apiVersion": "v1", "kind": "Pod",
            "metadata": {"name": name, "namespace": "example-ns", "uid": f"fixture-{name}", "creationTimestamp": stamp(BOOT), "labels": {"app": "broker"}},
            "status": {
                "phase": "Running", "conditions": [{"type": "Ready", "status": "True"}], "startTime": stamp(BOOT),
                "containerStatuses": [{"name": "broker", "ready": True, "restartCount": 0, "state": {"running": {"startedAt": stamp(BOOT)}}}],
            },
        }
        for name in names
    ]}


def observe(window, names):
    with tempfile.TemporaryDirectory() as scratch:
        root = Path(scratch)
        for metric, items in responses(window).items():
            folder = root / "series" / metric
            folder.mkdir(parents=True)
            for number, page in enumerate(pages(items), 1):
                (folder / f"page-{number}.json").write_text(json.dumps(page, indent=1))
        (root / "pods.json").write_text(json.dumps(inventory(names), indent=1))
        return subprocess.run(
            [sys.executable, str(CLI), "--start", START, "--end", END, "--pods", str(root / "pods.json"), "--series-dir", str(root / "series")],
            capture_output=True, text=True, timeout=60, check=False)


def four_scheduled_successes_in_one_period(window, names):
    for second in (303, 304, 305):
        window["broker-a"]["events"] += [(at(second), "scheduled,success"), (at(second), "list")]


def two_pods_with_the_same_served_start(window, names):
    window["broker-b"]["serves"][at(303)] = P1


def skipped_period(window, names):
    del window["broker-b"]["serves"][at(603)]


def missing_pod(window, names):
    names.append("broker-c")


def counter_reset(window, names):
    window["broker-a"]["reset"]["list"] = at(400)


def missing_series(window, names):
    window["broker-b"]["drop"].add("catch_up,failure")


def scrape_gap_that_can_hide_a_served_value(window, names):
    # broker-a serves both periods, and no sample of it falls between 00:04:45.25 and 00:11:45.25,
    # so its gauge goes from NaN to 00:10 while its counter counts two successes.
    del window["broker-b"]["serves"][at(603)]
    window["broker-a"]["serves"][at(602)] = P2
    window["broker-a"]["gap"].update(ms for ms in SAMPLES if at(300) < ms < at(700))


def changed_revision(window, names):
    window["broker-b"]["revision"][at(750)] = 43


def failed_attempt(window, names):
    a = window["broker-a"]
    del a["serves"][at(302)]
    a["serves"][at(322)] = P1
    a["events"] += [(at(301), "list"), (at(301), "scheduled,failure")]


def non_finite_age(window, names):
    window["broker-a"]["age"][SAMPLES[4]] = math.nan


def finite_age_exactly_600(window, names):
    window["broker-b"]["age"][SAMPLES[4]] = 600.0


def finite_age_above_600(window, names):
    window["broker-b"]["age"][SAMPLES[4]] = 600.25


# Each row: the change to the complete window, the verdict, and the finding that decides it.
ROWS = (
    (None, "PASS", None),
    (four_scheduled_successes_in_one_period, "FAIL", "success-without-served"),
    (two_pods_with_the_same_served_start, "FAIL", "duplicate-period"),
    (skipped_period, "FAIL", "skipped-period"),
    (missing_pod, "INCOMPLETE", "missing-pod"),
    (counter_reset, "INCOMPLETE", "counter-reset"),
    (missing_series, "INCOMPLETE", "missing-series"),
    (scrape_gap_that_can_hide_a_served_value, "INCOMPLETE", "hidden-served-value"),
    (changed_revision, "INCOMPLETE", "revision-changed"),
    (failed_attempt, "INCOMPLETE", "failed-attempt"),
    (non_finite_age, "INCOMPLETE", "age-not-finite"),
    (finite_age_exactly_600, "FAIL", "stale-age"),
    (finite_age_above_600, "FAIL", "stale-age"),
)


class LoaderObservationTests(unittest.TestCase):
    def test_windows(self):
        for change, verdict, finding in ROWS:
            row = change.__name__ if change else "complete_two_period_window"
            with self.subTest(row=row):
                window, names = complete(), ["broker-a", "broker-b"]
                if change:
                    change(window, names)
                result = observe(window, names)
                report = f"exit {result.returncode}\n{result.stdout}{result.stderr}"
                lines = result.stdout.splitlines()
                self.assertEqual(result.stderr, "", report)
                self.assertEqual(result.returncode, EXIT[verdict], report)
                self.assertEqual(lines[-1:], [f"verdict: {verdict}"], report)
                if finding:
                    self.assertTrue(any(line.startswith(f"{verdict} {finding}: ") for line in lines), report)
                else:
                    self.assertFalse([line for line in lines if line.split(" ")[0] in ("FAIL", "INCOMPLETE", "UNJUDGED")], report)
                    self.assertIn("period 2026-01-01T00:05:00Z claimant=example-ns/broker-a lists=1 scheduled_successes=1", lines, report)
                    self.assertIn("period 2026-01-01T00:10:00Z claimant=example-ns/broker-b lists=1 scheduled_successes=1", lines, report)


if __name__ == "__main__":
    unittest.main()
