import io
import json
import sys
import tarfile
import zipfile
from xml.etree import ElementTree


def case_steps(archive, prefix, shard, title):
    folder = f"{prefix}/e2e_full_shard_{shard}/test.outputs/blob-report"
    blob = archive.extractfile(f"{folder}/report-full-shard-{shard}.zip")
    with zipfile.ZipFile(io.BytesIO(blob.read())) as zipped:
        [member] = [name for name in zipped.namelist() if name.endswith(".jsonl")]
        events = [json.loads(line) for line in zipped.read(member).splitlines()]
    [case_id] = [
        case["testId"]
        for event in events
        if event["method"] == "onProject"
        for project in [event["params"]["project"]]
        if project["name"] == "chromium"
        for suite in project["suites"]
        for case in suite["entries"]
        if case.get("title", "").startswith(title)
    ]
    selected = [
        event for event in events
        if event.get("params", {}).get("testId") == case_id
        or event.get("params", {}).get("test", {}).get("testId") == case_id
    ]
    [begin] = [event["params"]["result"] for event in selected if event["method"] == "onTestBegin"]
    [end] = [event["params"]["result"] for event in selected if event["method"] == "onTestEnd"]
    steps = [event["params"]["step"] for event in selected if event["method"] == "onStepBegin"]
    completed = {
        event["params"]["step"]["id"]: event["params"]["step"]
        for event in selected
        if event["method"] == "onStepEnd"
    }
    assert steps, f"UNKNOWN: no recorded steps for {prefix} shard {shard} {title}"
    return begin, end, steps, completed


def print_thread(archive, prefix):
    begin, end, steps, completed = case_steps(archive, prefix, 2060, "a thread item's link opens the thread")
    print(prefix, "retry", begin["retry"], "status", end["status"], "case_ms", end["duration"])
    first = min(step["startTime"] for step in steps)
    labels = ("Before Hooks", "Create context", "toHaveURL", "does not open the thread", "After Hooks")
    record_steps = [step for step in steps if "does not open the thread" in step["title"]]
    if end["status"] == "passed":
        assert len({step["title"] for step in record_steps}) == len(record_steps) == 2
    for step in steps:
        label = next((match for match in labels if match in step["title"]), None)
        if label is not None:
            done = completed[step["id"]]
            print(label, "start_ms", step["startTime"] - first, "duration_ms", done["duration"], "error", bool(done.get("error")))


def print_cold_requests(archive):
    begin, end, steps, completed = case_steps(archive, "out", 2059, "pressing Dashboard from Spec")
    marker = "sent more than 40 requests under /api/: "
    [assertion] = [step for step in steps if marker in step["title"]]
    routes = json.loads(assertion["title"].split(marker, 1)[1])
    assert routes, "UNKNOWN: cold visit reported no API observations"
    print("cold visit", "retry", begin["retry"], "status", end["status"], "calls", sum(route["count"] for route in routes), "route_groups", len(routes), "assertion_error", bool(completed[assertion["id"]].get("error")))
    for route in routes:
        if route["route"] in {"/api/v1/issues/:id", "/api/v1/issues/:id/coverage"}:
            print(route["route"], route["count"])


def names(archive, path):
    cases = ElementTree.parse(archive.extractfile(path)).findall(".//testcase")
    assert cases, f"UNKNOWN: no case identities in {path}"
    identities = {(case.attrib["classname"], case.attrib["name"]) for case in cases}
    assert len(identities) == len(cases), f"duplicate case identity in {path}"
    return identities


if __name__ == "__main__":
    first_path, current_path, historical_path = sys.argv[1:]
    with tarfile.open(first_path) as first, tarfile.open(current_path) as current, tarfile.open(historical_path) as history:
        print_thread(first, "out/old-fixture")
        print_thread(first, "out/browser-control")
        print_thread(current, "out")
        print_cold_requests(current)
        for shard in (2059, 2060):
            target = f"e2e_full_shard_{shard}/test.xml"
            clean = names(current, f"out/{target}")
            control = names(first, f"out/browser-control/{target}")
            assert clean == control, (shard, clean ^ control)
            print("matching control and exact testcase identities", shard, len(clean))
        target = "e2e_multiprocess_dashboard_16/test.xml"
        old, new = names(history, f"out/after16/{target}"), names(current, f"out/{target}")
        print("multiprocess shard", len(old), len(new), "overlap", len(old & new))
        for _, title in sorted(old - new):
            print("unmatched historical row", title)
