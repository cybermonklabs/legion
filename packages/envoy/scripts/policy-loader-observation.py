#!/usr/bin/env python3
"""Judge one production window of the broker's shared policy loader from saved evidence alone.

    python3 packages/envoy/scripts/policy-loader-observation.py --start "$START" --end "$END" \
        --pods "$POD_INVENTORY" --series-dir "$RAW_MONITORING_RESPONSES"

The evidence is the raw Cloud Monitoring pages of the five policy metrics, saved one directory a
metric, and the Kubernetes inventory of the broker pods. The command reads those files and nothing
else: no database, no log, no metrics port and no API. packages/envoy/scripts/README.md
("policy-loader-observation.py") gives the layout, the rules and the verdicts.

Exit status: 0 PASS, 1 FAIL, 2 usage or an input this command cannot read, 3 INCOMPLETE.
"""

import argparse
import calendar
import datetime
import json
import math
import os
import re
import sys
import time

# The scheduled period's length in seconds (policyRefresh, packages/envoy/cmd/cipherd/main.go).
PERIOD = 300
# Approvals and releases refuse at this validation age in seconds (requests' PolicyAgeLimit).
AGE_LIMIT = 600
NS = 1_000_000_000

READS = "broker_policy_store_reads_total"
LOADS = "broker_policy_full_loads_total"
SERVED = "broker_policy_loader_served_period_start_seconds"
REVISION = "broker_policy_revision"
AGE = "broker_policy_age_seconds"
# Each metric's directory under --series-dir, and the metric kind its raw series must have.
KINDS = {READS: "CUMULATIVE", LOADS: "CUMULATIVE", SERVED: "GAUGE", REVISION: "GAUGE", AGE: "GAUGE"}

LIST = "list"
SUCCESS = "scheduled,success"
# The seven cause and result series broker_policy_full_loads_total declares at zero.
LOAD_SLOTS = (
    "initial,success", "initial,failure",
    SUCCESS, "scheduled,failure", "scheduled,lost_claim",
    "catch_up,success", "catch_up,failure",
)
# Every series a pod must have: the raw List counter, the seven load series and the three gauges.
SLOTS = (LIST, *LOAD_SLOTS, SERVED, REVISION, AGE)
COUNTERS = (LIST, *LOAD_SLOTS)
# The load series that no unchanged window moves, and the finding a move of each is.
STILL = {
    "initial,success": "initial-load", "initial,failure": "initial-load",
    "scheduled,failure": "failed-attempt", "scheduled,lost_claim": "failed-attempt",
    "catch_up,success": "catch-up-load", "catch_up,failure": "catch-up-load",
}
IGNORED = "ignored"

TIME = re.compile(r"(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?(?:Z|\+00:00)")
PAGE = re.compile(r"page-(\d+)\.json")
DECIMAL = re.compile(r"-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?")
INTEGER = re.compile(r"-?\d+")


class InputError(Exception):
    """An argument or an input file this command cannot read: exit 2."""


class Findings:
    """What the window shows, in three kinds. A duplicate decides FAIL whatever else is found. An
    incomplete finding decides INCOMPLETE. An inconsistent one decides FAIL only where nothing is
    incomplete, since missing evidence can explain it."""

    def __init__(self):
        self.duplicate, self.incomplete, self.inconsistent = [], [], []


class Series:
    """One raw time series, its points gathered from every page that carries a part of it."""

    def __init__(self, metric, labels, resource):
        self.metric, self.labels, self.resource = metric, labels, resource
        self.points = {}
        self.conflict = None

    def add(self, end, start, value):
        old = self.points.get(end)
        if old is None:
            self.points[end] = (start, value)
        elif old[0] != start or not same(old[1], value):
            self.conflict = end


def same(a, b):
    return a == b or (isinstance(a, float) and isinstance(b, float) and math.isnan(a) and math.isnan(b))


def parse_time(text, what):
    match = TIME.fullmatch(text) if isinstance(text, str) else None
    if match is None:
        raise InputError(f"{what} is {text!r}, not an RFC 3339 UTC time such as 2026-01-01T00:05:00Z")
    fields = [int(group) for group in match.groups()[:6]]
    try:
        datetime.datetime(*fields)
    except ValueError as err:
        raise InputError(f"{what} is {text!r}, not an RFC 3339 UTC time: {err}") from None
    return calendar.timegm(fields) * NS + int((match.group(7) or "").ljust(9, "0"))


def format_time(ns):
    seconds, fraction = divmod(ns, NS)
    text = time.strftime("%Y-%m-%dT%H:%M:%S", time.gmtime(seconds))
    if fraction:
        text += "." + f"{fraction:09d}".rstrip("0")
    return text + "Z"


def period_text(start):
    if start is None:
        return "NaN"
    try:
        return format_time(start * NS)
    except (OverflowError, ValueError, OSError):
        return f"{start} Unix seconds"


def whole_number(value):
    if isinstance(value, bool):
        return None
    if isinstance(value, int):
        return value
    if isinstance(value, float) and math.isfinite(value) and value.is_integer():
        return int(value)
    return None


def is_nan(value):
    return isinstance(value, float) and math.isnan(value)


def fresh(age):
    """Whether one finite age sample is below the bound at which approvals and releases refuse."""
    return age < AGE_LIMIT


def point_value(value, where):
    """A point's TypedValue: a doubleValue as a JSON number or as the strings "NaN", "Infinity",
    "-Infinity" or a decimal, or an int64Value as a decimal string or a JSON number."""
    if isinstance(value, dict) and len(value) == 1:
        (field, raw), = value.items()
        if field == "doubleValue" and not isinstance(raw, bool):
            if isinstance(raw, (int, float)):
                return raw
            special = {"NaN": math.nan, "Infinity": math.inf, "-Infinity": -math.inf}
            if isinstance(raw, str) and raw in special:
                return special[raw]
            if isinstance(raw, str) and DECIMAL.fullmatch(raw):
                return float(raw)
        if field == "int64Value" and not isinstance(raw, bool):
            if isinstance(raw, int):
                return raw
            if isinstance(raw, str) and INTEGER.fullmatch(raw):
                return int(raw)
    raise InputError(f"{where}: the value {json.dumps(value)} is neither a doubleValue nor an int64Value this command reads")


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError(f"duplicate JSON member {key!r}")
        result[key] = value
    return result


def load_json(path, what):
    try:
        with open(path, encoding="utf-8") as handle:
            return json.load(handle, object_pairs_hook=unique_object)
    except OSError as err:
        raise InputError(f"{what} {path}: {err.strerror}") from None
    except (ValueError, UnicodeDecodeError) as err:
        raise InputError(f"{what} {path} is not unambiguous JSON: {err}") from None


def string_map(value, where):
    if not isinstance(value, dict) or not all(isinstance(k, str) and isinstance(v, str) for k, v in value.items()):
        raise InputError(f"{where} is not an object of string labels")
    return dict(sorted(value.items()))


def read_pages(directory, findings):
    """Every series of every saved page, by its whole identity, the metric type each directory
    holds, and how many pages each directory holds."""
    try:
        entries = sorted(os.listdir(directory))
    except OSError as err:
        raise InputError(f"--series-dir {directory}: {err.strerror}") from None
    stray = [entry for entry in entries if entry not in KINDS]
    if stray:
        raise InputError(f"--series-dir {directory} holds {', '.join(stray)}; it holds only the directories {', '.join(KINDS)}")
    series, types, counts = {}, {}, {}
    for metric in KINDS:
        folder = os.path.join(directory, metric)
        if metric not in entries:
            findings.incomplete.append(("missing-response", f"{metric}: --series-dir has no {metric}/ directory, so no page of its response was saved"))
            continue
        if not os.path.isdir(folder):
            raise InputError(f"{folder} is not a directory of pages")
        pages = {}
        for name in sorted(os.listdir(folder)):
            path = os.path.join(folder, name)
            match = PAGE.fullmatch(name)
            if match is None or not os.path.isfile(path):
                raise InputError(f"{path} is not a page file: a metric's directory holds page-1.json, page-2.json and so on, in the order the requests were made")
            number = int(match.group(1))
            if number in pages:
                raise InputError(f"{path} and {pages[number]} are both page {number}")
            pages[number] = path
        numbers = sorted(pages)
        counts[metric] = len(numbers)
        if not numbers:
            findings.incomplete.append(("missing-response", f"{metric}/ holds no page"))
            continue
        if numbers != list(range(1, len(numbers) + 1)):
            findings.incomplete.append(("page-chain", f"{metric}: its pages are numbered {', '.join(map(str, numbers))}, not 1 to {len(numbers)}, so a page is missing"))
        for index, number in enumerate(numbers):
            path = pages[number]
            page = load_json(path, "page")
            if not isinstance(page, dict):
                raise InputError(f"{path} is not a projects.timeSeries.list response object")
            if "error" in page:
                error = page["error"] if isinstance(page["error"], dict) else {}
                findings.incomplete.append(("api-error", f"{path}: Monitoring answered {error.get('code')} {error.get('status')}: {error.get('message')}"))
                continue
            if page.get("executionErrors"):
                findings.incomplete.append(("api-error", f"{path} carries executionErrors, so its series can be partial"))
            token = page.get("nextPageToken", "")
            if not isinstance(token, str):
                raise InputError(f"{path}: nextPageToken is not a string")
            if index == len(numbers) - 1:
                if token:
                    findings.incomplete.append(("page-chain", f"{metric}: its last saved page, {path}, has a nextPageToken, so the page after it was not saved"))
            elif not token:
                raise InputError(f"{path} has no nextPageToken, so it is its response's last page, yet {pages[numbers[index + 1]]} follows it")
            items = page.get("timeSeries", [])
            if not isinstance(items, list):
                raise InputError(f"{path}: timeSeries is not a list")
            for position, item in enumerate(items):
                read_series(item, metric, f"{path} timeSeries[{position}]", series, types)
    return series, types, counts


def read_series(item, metric, where, series, types):
    if not isinstance(item, dict) or not isinstance(item.get("metric"), dict) or not isinstance(item.get("resource"), dict):
        raise InputError(f"{where} is not a time series with a metric and a resource")
    kind_type = item["metric"].get("type")
    prefix = f"prometheus.googleapis.com/{metric}/"
    suffix = kind_type[len(prefix):] if isinstance(kind_type, str) and kind_type.startswith(prefix) else ""
    if not suffix or "/" in suffix:
        raise InputError(f"{where}: the metric type {kind_type!r} is not {prefix}<suffix>, so this page is not of {metric}")
    if types.setdefault(metric, kind_type) != kind_type:
        raise InputError(f"{where}: the metric type {kind_type} beside {types[metric]}; one directory holds the pages of one metric type")
    if item.get("metricKind") != KINDS[metric]:
        raise InputError(f"{where}: {kind_type} is {item.get('metricKind')}; this command reads it only as {KINDS[metric]}")
    if item.get("valueType") not in ("DOUBLE", "INT64"):
        raise InputError(f"{where}: {kind_type} has the value type {item.get('valueType')}, not DOUBLE or INT64")
    labels = string_map(item["metric"].get("labels", {}), f"{where} metric.labels")
    resource = string_map(item["resource"].get("labels", {}), f"{where} resource.labels")
    identity = json.dumps([kind_type, labels, item["resource"].get("type"), resource, item["metricKind"], item["valueType"]])
    found = series.setdefault(identity, Series(metric, labels, resource))
    points = item.get("points", [])
    if not isinstance(points, list):
        raise InputError(f"{where}: points is not a list")
    for position, point in enumerate(points):
        at = f"{where} points[{position}]"
        interval = point.get("interval") if isinstance(point, dict) else None
        if not isinstance(interval, dict):
            raise InputError(f"{at} has no interval")
        end = parse_time(interval.get("endTime"), f"{at} interval.endTime")
        start = None
        if "startTime" in interval:
            start = parse_time(interval["startTime"], f"{at} interval.startTime")
        elif KINDS[metric] == "CUMULATIVE":
            raise InputError(f"{at}: a CUMULATIVE point has no interval.startTime")
        if start is not None and start > end:
            raise InputError(f"{at}: interval.startTime is after interval.endTime")
        found.add(end, start, point_value(point.get("value"), at))


def read_inventory(path, start, findings):
    """The inventory's pods as (namespace, name), each one a pod the window must account for."""
    document = load_json(path, "--pods")
    kind = document.get("kind") if isinstance(document, dict) else None
    if kind in ("List", "PodList"):
        items = document.get("items")
    elif kind == "Pod":
        items = [document]
    else:
        raise InputError(f"--pods {path} is neither a list of pods nor a Pod, as kubectl get pods -o json writes them")
    if not isinstance(items, list):
        raise InputError(f"--pods {path}: items is not a list")
    metadata = document.get("metadata", {})
    if isinstance(metadata, dict) and metadata.get("continue"):
        findings.incomplete.append(("inventory-page", f"--pods {path} has metadata.continue, so its inventory is partial"))
    pods = []
    for position, item in enumerate(items):
        where = f"--pods {path} items[{position}]"
        metadata = item.get("metadata") if isinstance(item, dict) and item.get("kind", "Pod") == "Pod" else None
        if not isinstance(metadata, dict):
            raise InputError(f"{where} is not a Pod with metadata")
        name, namespace = metadata.get("name"), metadata.get("namespace")
        if not (isinstance(name, str) and name and isinstance(namespace, str) and namespace):
            raise InputError(f"{where} has no metadata.name and metadata.namespace")
        if (namespace, name) in pods:
            raise InputError(f"{where} lists {namespace}/{name} a second time")
        pods.append((namespace, name))
        pod = f"{namespace}/{name}"
        status = item.get("status") if isinstance(item.get("status"), dict) else {}
        if metadata.get("deletionTimestamp"):
            findings.incomplete.append(("pod-not-serving", f"pod {pod} was terminating when the inventory was read"))
        if status.get("phase") != "Running":
            findings.incomplete.append(("pod-not-serving", f"pod {pod} is in phase {status.get('phase')}, not Running"))
        conditions = status.get("conditions") if isinstance(status.get("conditions"), list) else []
        if not any(isinstance(c, dict) and c.get("type") == "Ready" and c.get("status") == "True" for c in conditions):
            findings.incomplete.append(("pod-not-serving", f"pod {pod} is not Ready"))
        containers = status.get("containerStatuses") if isinstance(status.get("containerStatuses"), list) else []
        if not containers:
            findings.incomplete.append(("restart", f"pod {pod} has no container status, so when its process started is unknown"))
        for container in containers:
            state = container.get("state") if isinstance(container, dict) else None
            running = state.get("running") if isinstance(state, dict) else None
            started = running.get("startedAt") if isinstance(running, dict) else None
            label = container.get("name") if isinstance(container, dict) else None
            if started is None:
                findings.incomplete.append(("restart", f"container {label} of pod {pod} is not running"))
            elif parse_time(started, f"{where} container {label} startedAt") > start:
                findings.incomplete.append(("restart", f"container {label} of pod {pod} started at {started}, inside the window"))
    if not pods:
        findings.incomplete.append(("missing-pod", f"--pods {path} lists no pod"))
    return sorted(pods)


def slot_of(item):
    """Which of a pod's series a raw series is: a slot, IGNORED for the other reads, or None for a
    series this command does not know."""
    if item.metric == READS:
        read = item.labels.get("read")
        return LIST if read == "list" else IGNORED if read in ("describe", "value") else None
    if item.metric == LOADS:
        pair = f"{item.labels.get('cause')},{item.labels.get('result')}"
        return pair if pair in LOAD_SLOTS else None
    return item.metric


def slot_name(slot):
    if slot == LIST:
        return f'{READS}{{read="list"}}'
    if slot in LOAD_SLOTS:
        cause, result = slot.split(",")
        return f'{LOADS}{{cause="{cause}",result="{result}"}}'
    return slot


def pod_name(pod):
    return f"{pod[0]}/{pod[1]}"


def counter_points(what, raw, window_start, findings):
    """A counter's points as whole counts, or None where it cannot give a delta: a value that is no
    count, a count that began inside the window, or a reset."""
    points = []
    for at, began, value in raw:
        count = whole_number(value)
        if count is None or count < 0:
            findings.incomplete.append(("unreadable-counter", f"{what} reads {value!r} at {format_time(at)}, which is not a whole count"))
            return None
        points.append((at, began, count))
    if points[0][1] > window_start:
        findings.incomplete.append(("counter-reset", f"{what} began counting at {format_time(points[0][1])}, inside the window: its process or its collector restarted"))
        return None
    for (t0, s0, v0), (t1, s1, v1) in zip(points, points[1:]):
        if s1 != s0 or v1 < v0:
            findings.incomplete.append(("counter-reset", f"{what} reset between {format_time(t0)} and {format_time(t1)}: {v0} counted from {format_time(s0)}, then {v1} counted from {format_time(s1)}"))
            return None
    return points


def served_points(what, raw, findings):
    """The served gauge's points as period starts in seconds, None for NaN, and whether they are
    whole: every value readable, and no value that moves back."""
    points, whole = [], True
    for at, began, value in raw:
        start = None if is_nan(value) else whole_number(value)
        if not is_nan(value) and (start is None or start % PERIOD):
            findings.incomplete.append(("served-unreadable", f"{what} reads {value!r} at {format_time(at)}, which is neither NaN nor the start of a {PERIOD}-second period"))
            whole = False
            continue
        points.append((at, began, start))
    for (t0, _, x), (t1, _, y) in zip(points, points[1:]):
        if x is not None and (y is None or y < x):
            findings.incomplete.append(("served-moved-back", f"{what} went from {period_text(x)} at {format_time(t0)} to {period_text(y)} at {format_time(t1)}: a process restarted, or the gauge moved back"))
            return points, False
    return points, whole


def check_ages(what, raw, findings):
    unknown = [(at, value) for at, _, value in raw if isinstance(value, float) and not math.isfinite(value)]
    if unknown:
        at, value = unknown[0]
        findings.incomplete.append(("age-not-finite", f"{what} reads {value} at {format_time(at)}, and {len(unknown)} sample(s) in all: no matching full validation was known there"))
    stale = [(at, value) for at, _, value in raw if (isinstance(value, int) or math.isfinite(value)) and not fresh(value)]
    if stale:
        at, value = stale[0]
        findings.inconsistent.append(("stale-age", f"{what} reads {value} at {format_time(at)}, and {len(stale)} sample(s) in all at or above {AGE_LIMIT} seconds"))


def before(points, limit):
    """The last point before limit, or None."""
    last = None
    for point in points:
        if point[0] >= limit:
            break
        last = point
    return last


def delta(points, low, high):
    return before(points, high)[2] - before(points, low)[2]


def hidden_periods(span):
    """The period starts a pod's own served gauge could have taken between two of its samples with
    no sample showing it. The gauge only rises, and a process takes a period's start only within
    that period, so a gap from x to y can hide a start z where x < z < y and z's period overlaps
    the gap."""
    hidden = set()
    for (t0, _, x), (t1, _, y) in zip(span, span[1:]):
        if y is None or (x is not None and y <= x):
            continue
        z = t0 // (PERIOD * NS) * PERIOD
        while z < y and z * NS < t1:
            if (z + PERIOD) * NS > t0 and (x is None or z > x):
                hidden.add(z)
            z += PERIOD
    return hidden


def judge(start, end, pods, series, findings):
    """Every finding of the window, and the lines that report each period."""
    first = -(-start // (PERIOD * NS)) * PERIOD
    periods = []
    while (first + len(periods) * PERIOD + PERIOD) * NS <= end:
        periods.append(first + len(periods) * PERIOD)
    if len(periods) < 2:
        findings.incomplete.append(("short-window", f"the window holds {len(periods)} whole {PERIOD}-second period(s) aligned to the Unix epoch; a judgement needs two, with a sample before the first and after the last"))
    low = periods[0] * NS if periods else None
    high = (periods[-1] + PERIOD) * NS if periods else None

    expected = set(pods)
    evidence, strangers, unattributed, unknown = {}, {}, set(), set()
    for item in series.values():
        raw = [(at, began, value) for at, (began, value) in sorted(item.points.items()) if start <= at <= end]
        slot = slot_of(item)
        if not raw or slot == IGNORED:
            continue
        pod = (item.resource.get("namespace"), item.labels.get("pod"))
        if None in pod:
            unattributed.add(item.metric)
        elif slot is None:
            unknown.add((item.metric, json.dumps(item.labels)))
        elif pod not in expected:
            strangers.setdefault(pod, set()).add(slot_name(slot))
        else:
            evidence.setdefault((pod, slot), []).append((item, raw))
    for metric in sorted(unattributed):
        findings.incomplete.append(("unattributed-series", f"a series of {metric} has no pod label or no namespace, so no pod owns it"))
    for metric, labels in sorted(unknown):
        findings.incomplete.append(("unexpected-series", f"a series of {metric} has the labels {labels}, which name no series this command reads"))
    for pod, names in sorted(strangers.items()):
        findings.incomplete.append(("unexpected-pod", f"pod {pod_name(pod)} is not in the inventory, yet {', '.join(sorted(names))} has samples in the window: the fleet changed, or the inventory or the Monitoring filter is not this fleet's"))

    points_of, whole = {}, {}
    for pod in pods:
        if not any((pod, slot) in evidence for slot in SLOTS):
            findings.incomplete.append(("missing-pod", f"pod {pod_name(pod)} is in the inventory and no page holds a sample of it in the window; it still counts, and its evidence is missing"))
            continue
        for slot in SLOTS:
            what = f"pod {pod_name(pod)}: {slot_name(slot)}"
            found = evidence.get((pod, slot), [])
            if not found:
                findings.incomplete.append(("missing-series", f"{what} has no sample in the window, which is missing evidence and not zero"))
                continue
            if len(found) > 1:
                findings.incomplete.append(("ambiguous-series", f"{what} comes as {len(found)} raw series with other labels; this command adds no series together"))
                continue
            item, raw = found[0]
            if item.conflict is not None:
                findings.incomplete.append(("conflicting-points", f"{what} has two different points at {format_time(item.conflict)}"))
                continue
            ok = True
            if slot in COUNTERS:
                points = counter_points(what, raw, start, findings)
            elif slot == SERVED:
                points, ok = served_points(what, raw, findings)
            else:
                if slot == AGE:
                    check_ages(what, raw, findings)
                points = raw
            if not points:
                continue
            points_of[(pod, slot)] = points
            if periods and points[0][0] >= low:
                findings.incomplete.append(("no-baseline", f"{what} has no sample before the first period's start, {period_text(periods[0])}"))
                ok = False
            if periods and points[-1][0] < high:
                findings.incomplete.append(("no-end-sample", f"{what} has no sample at or after the last period's end, {period_text(periods[-1] + PERIOD)}"))
                ok = False
            whole[(pod, slot)] = ok

    for pod in pods:
        for slot, code in STILL.items():
            points = points_of.get((pod, slot))
            if points and points[-1][2] > points[0][2]:
                findings.incomplete.append((code, f"pod {pod_name(pod)}: {slot_name(slot)} rose by {points[-1][2] - points[0][2]} between {format_time(points[0][0])} and {format_time(points[-1][0])}, so this is no unchanged window"))

    revisions = {}
    for pod in pods:
        for at, _, value in points_of.get((pod, REVISION), []):
            revision = whole_number(value)
            if revision is None:
                findings.incomplete.append(("revision-unreadable", f"pod {pod_name(pod)}: {REVISION} reads {value!r} at {format_time(at)}"))
                break
            revisions.setdefault(revision, set()).add(pod_name(pod))
    if len(revisions) > 1:
        values = "; ".join(f"{revision} on {', '.join(sorted(names))}" for revision, names in sorted(revisions.items()))
        findings.incomplete.append(("revision-changed", f"{REVISION} takes {len(revisions)} values in the window: {values}"))

    claimants = {}
    for pod in pods:
        for _, _, served in points_of.get((pod, SERVED), []):
            if served is not None:
                claimants.setdefault(served, set()).add(pod)
    for served, owners in sorted(claimants.items()):
        if len(owners) > 1:
            findings.duplicate.append(("duplicate-period", f"period {period_text(served)}: the own served gauges of {', '.join(sorted(map(pod_name, owners)))} each report it; one process serves a period"))

    lines = []
    if not periods:
        return lines
    counted, possibly_hidden, total = 0, set(), 0
    for pod in pods:
        if not all(whole.get((pod, slot)) for slot in (LIST, SUCCESS, SERVED)):
            continue
        counted += 1
        name = pod_name(pod)
        successes = delta(points_of[(pod, SUCCESS)], low, high)
        listed = delta(points_of[(pod, LIST)], low, high)
        total += successes
        served = points_of[(pod, SERVED)]
        first_at, last_at = before(served, low)[0], before(served, high)[0]
        span = [point for point in served if first_at <= point[0] <= last_at]
        baseline = span[0][2]
        visible = sorted({s for _, _, s in span[1:] if s is not None and (baseline is None or s > baseline)})
        hidden = hidden_periods(span)
        extra = successes - len(visible)
        shown = ", ".join(map(period_text, visible)) or "none"
        if extra < 0:
            findings.inconsistent.append(("served-without-success", f"pod {name}: its own served gauge took {len(visible)} new period(s) ({shown}) between the first period's start and the last one's end, and its {slot_name(SUCCESS)} rose by {successes}"))
        elif extra > len(hidden):
            findings.inconsistent.append(("success-without-served", f"pod {name}: its {slot_name(SUCCESS)} rose by {successes}, its own served gauge took {len(visible)} new period(s) ({shown}), and no gap between its samples can hide the other {extra}"))
        elif extra > 0:
            possibly_hidden |= hidden
            findings.incomplete.append(("hidden-served-value", f"pod {name}: its {slot_name(SUCCESS)} rose by {successes}, its own served gauge shows {len(visible)} new period(s) ({shown}), and a gap between its samples can hide {', '.join(map(period_text, sorted(hidden)))}"))
        if listed != successes:
            findings.inconsistent.append(("list-mismatch", f"pod {name}: its {slot_name(LIST)} rose by {listed} and its {slot_name(SUCCESS)} by {successes}; a healthy unchanged window lists once for each scheduled success"))
    complete = counted == len(pods)
    if complete and total != len(periods):
        findings.inconsistent.append(("success-total", f"the pods' {slot_name(SUCCESS)} rose by {total} in all over {len(periods)} period(s); each period has one"))
    for period in periods:
        if complete and not claimants.get(period) and period not in possibly_hidden:
            findings.inconsistent.append(("skipped-period", f"period {period_text(period)}: no pod's own served gauge reports it, and no gap between samples can hide it"))

    unclear = []
    for period in periods:
        totals = []
        for slot in (LIST, SUCCESS):
            if all(whole.get((pod, slot)) for pod in pods):
                totals.append(sum(delta(points_of[(pod, slot)], period * NS, (period + PERIOD) * NS) for pod in pods))
            else:
                totals.append(None)
        owners = ",".join(sorted(map(pod_name, claimants.get(period, ())))) or "none"
        lists, successes = ("unknown" if value is None else value for value in totals)
        lines.append(f"period {period_text(period)} claimant={owners} lists={lists} scheduled_successes={successes}")
        if None not in totals and totals != [1, 1]:
            unclear.append(f"{period_text(period)} ({totals[0]} List(s), {totals[1]} scheduled success(es))")
    counts = {"served-without-success", "success-without-served", "list-mismatch", "success-total", "skipped-period"}
    if unclear and not any(code in counts for code, _ in findings.inconsistent):
        findings.incomplete.append(("period-attribution", f"each period's counts run from each pod's last sample before its start to its last sample before its end, and {'; '.join(unclear)} is not one List and one scheduled success, though the window's totals agree: a gap or late work moved counts across a boundary"))
    return lines


def main(argv):
    parser = argparse.ArgumentParser(
        prog="policy-loader-observation.py",
        description="Judge one window of the broker's shared policy loader from saved raw Cloud Monitoring pages and a saved pod inventory. Exit 0 PASS, 1 FAIL, 2 usage or unreadable input, 3 INCOMPLETE.")
    parser.add_argument("--start", required=True, help="the window's start, RFC 3339 UTC, the interval.startTime of every saved request")
    parser.add_argument("--end", required=True, help="the window's end, RFC 3339 UTC, the interval.endTime of every saved request")
    parser.add_argument("--pods", required=True, help="the broker pods, as kubectl get pods -o json wrote them after the window's end")
    parser.add_argument("--series-dir", required=True, help="one directory a metric, each holding page-1.json, page-2.json and so on")
    args = parser.parse_args(argv)
    findings = Findings()
    try:
        start = parse_time(args.start, "--start")
        end = parse_time(args.end, "--end")
        if end <= start:
            raise InputError(f"--end {args.end} is not after --start {args.start}")
        pods = read_inventory(args.pods, start, findings)
        series, types, counts = read_pages(args.series_dir, findings)
    except (InputError, OSError) as err:
        print(f"policy-loader-observation: {err}", file=sys.stderr)
        return 2
    lines = judge(start, end, pods, series, findings)

    print(f"window {format_time(start)} to {format_time(end)}")
    print(f"pods {', '.join(map(pod_name, pods)) or 'none'}")
    for metric in KINDS:
        if metric in counts:
            print(f"metric {metric}: {types.get(metric, 'no series')}, {counts[metric]} page(s)")
    for line in lines:
        print(line)
    decided = "FAIL" if not findings.incomplete else "UNJUDGED"
    for label, found in (("FAIL", findings.duplicate), ("INCOMPLETE", findings.incomplete), (decided, findings.inconsistent)):
        for code, message in found:
            print(f"{label} {code}: {message}")
    if findings.duplicate or (findings.inconsistent and not findings.incomplete):
        verdict, status = "FAIL", 1
    elif findings.incomplete:
        verdict, status = "INCOMPLETE", 3
    else:
        verdict, status = "PASS", 0
    print(f"verdict: {verdict}")
    return status


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
