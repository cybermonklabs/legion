#!/usr/bin/env python3
import copy
import importlib.util
import json
import re
from pathlib import Path
import subprocess
import sys
import tempfile

HEAD = "c868f4e02a7504849347211669b8cc5434f95c91"
HEAD_TREE = "957bce817b417962e3c5df6bae7a6f6d2e226d19"
BASE = "fa18db0911a5b7fe10cacd4da171d102683ea60b"
BASE_TREE = "0b3ed02045f9f6056b117b244aaa3ddbbd820d91"
root = Path(sys.argv[1])
here = Path(__file__).resolve().parent


def load_module(name, path):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def git_blob(rev, rel):
    return subprocess.check_output(["git", "-C", str(root), "show", f"{rev}:{rel}"])


assert subprocess.check_output(["git", "-C", str(root), "rev-parse", f"{HEAD}^{{tree}}"], text=True).strip() == HEAD_TREE
assert subprocess.check_output(["git", "-C", str(root), "rev-parse", f"{BASE}^{{tree}}"], text=True).strip() == BASE_TREE
assert subprocess.check_output(["git", "-C", str(root), "merge-base", HEAD, BASE], text=True).strip() == BASE
print("head and base tree and ancestry binding: verified")
store_counts = git_blob(HEAD, "packages/envoy/internal/dispatch/store/search_word_counts_test.go").decode()
operator_source = (here / "operator/testdata/operator_lines_measurement_test.go").read_text()
release_source = (here / "cb-hidden-rows/testdata/infra7302_release_before_measure_test.go").read_text()
for store_name, operator_name, release_name in (
    ("wordCountsOwedQuery", "operatorCountsOwedQuery", "rbCountsOwedQuery"),
    ("wordCountsKeptQuery", "operatorCountsKeptQuery", "rbCountsKeptQuery"),
):
    query = lambda text, name: re.search(r"const " + name + r" = `([\s\S]*?)`", text).group(1)
    assert query(store_counts, store_name) == query(operator_source, operator_name) == query(release_source, release_name)
print("operator/release count serializers: exact candidate stored-versus-covered-row queries retained")

patch = here / "cb-hidden-rows/k-counts-in-head-code.patch"
k_paths = [
    "packages/envoy/internal/dispatch/store/migrations/20261219040000_search_word_counts.up.sql",
    "packages/envoy/internal/dispatch/store/search_items.go",
]
with tempfile.TemporaryDirectory(prefix="a61-k-patch-check.") as work:
    work = Path(work)
    originals = {}
    for rel in k_paths:
        target = work / rel
        target.parent.mkdir(parents=True, exist_ok=True)
        originals[rel] = git_blob(HEAD, rel)
        target.write_bytes(originals[rel])
    subprocess.run(["git", "init", "-q"], cwd=work, check=True)
    subprocess.run(["git", "apply", str(patch)], cwd=work, check=True)
    subprocess.run(["git", "apply", "--reverse", str(patch)], cwd=work, check=True)
    for rel, original in originals.items():
        assert (work / rel).read_bytes() == original
print("k-counts-in-head-code.patch at the head: applies and reverses cleanly")

op = load_module("operator_verdict", here / "two-build/operator-verdict.py")
base_projects = lambda listed_map, relists_map, words_map, items_map: [
    {"project_key": key, "listed": listed_map[key], "cursor_kind": "", "cursor_id": "",
     "relists": relists_map[key], "relisted_word": words_map[key], "items": items_map[key]}
    for key in op.PROJECTS
]
t0 = "2026-12-26T00:00:00Z"
op_fixture = [
    {"phase": "initial-populated-listed", "search_items_fill_done": True, "listed": op.PROJECTS, "row_count": 4, "relists": 0,
     "owed": {}, "kept": {}, "differences": [], "words": [], "items": [], "lines": [],
     "projects": base_projects({"MEASUREA": True, "MEASUREB": True, "MEASUREC": True}, {"MEASUREA": 0, "MEASUREB": 0, "MEASUREC": 0}, {"MEASUREA": None, "MEASUREB": None, "MEASUREC": None}, {"MEASUREA": 0, "MEASUREB": 0, "MEASUREC": 0})},
    {"phase": "initial-walk-finished", "search_items_fill_done": True, "listed": [], "row_count": 4, "relists": 0,
     "owed": op.FULL_COUNTS, "kept": op.FULL_COUNTS, "differences": [], "words": [], "items": [],
     "lines": [
         {"time": t0, "level": "INFO", "message": "began", "attrs": {"listed": 3, "batch": 1}},
         {"time": t0, "level": "INFO", "message": "finished", "attrs": {"rows": 4, "batches": 2, "relisted": []}},
     ],
     "projects": base_projects({"MEASUREA": False, "MEASUREB": False, "MEASUREC": False}, {"MEASUREA": 0, "MEASUREB": 0, "MEASUREC": 0}, {"MEASUREA": None, "MEASUREB": None, "MEASUREC": None}, {"MEASUREA": 2, "MEASUREB": 1, "MEASUREC": 1})},
    {"phase": "initial-empty-look", "search_items_fill_done": True, "listed": [], "row_count": 4, "relists": 0,
     "owed": op.FULL_COUNTS, "kept": op.FULL_COUNTS, "differences": [], "words": [], "items": [],
     "lines": [{"time": t0, "level": "INFO", "message": "empty", "attrs": {"relists": 0}}],
     "projects": base_projects({"MEASUREA": False, "MEASUREB": False, "MEASUREC": False}, {"MEASUREA": 0, "MEASUREB": 0, "MEASUREC": 0}, {"MEASUREA": None, "MEASUREB": None, "MEASUREC": None}, {"MEASUREA": 2, "MEASUREB": 1, "MEASUREC": 1})},
    {"phase": "stable-empty-look", "search_items_fill_done": True, "listed": [], "row_count": 4, "relists": 0,
     "owed": op.FULL_COUNTS, "kept": op.FULL_COUNTS, "differences": [], "words": [], "items": [], "lines": [],
     "projects": base_projects({"MEASUREA": False, "MEASUREB": False, "MEASUREC": False}, {"MEASUREA": 0, "MEASUREB": 0, "MEASUREC": 0}, {"MEASUREA": None, "MEASUREB": None, "MEASUREC": None}, {"MEASUREA": 2, "MEASUREB": 1, "MEASUREC": 1})},
    {"phase": "one-trigger-relist-and-one-manual-recount-pending", "search_items_fill_done": True, "listed": ["MEASUREA", "MEASUREC"], "row_count": 3, "relists": 1,
     "owed": op.PENDING_COUNTS, "kept": op.PENDING_COUNTS, "differences": [], "words": [], "items": [], "lines": [],
     "projects": base_projects({"MEASUREA": True, "MEASUREB": False, "MEASUREC": True}, {"MEASUREA": 1, "MEASUREB": 0, "MEASUREC": 0}, {"MEASUREA": "alpha", "MEASUREB": None, "MEASUREC": None}, {"MEASUREA": 0, "MEASUREB": 1, "MEASUREC": 0})},
    {"phase": "walk-finished", "search_items_fill_done": True, "listed": [], "row_count": 3, "relists": 1,
     "owed": op.AFTER_COUNTS, "kept": op.AFTER_COUNTS, "differences": [], "words": [], "items": [],
     "lines": [
         {"time": t0, "level": "INFO", "message": "began", "attrs": {"listed": 2, "batch": 1}},
         {"time": t0, "level": "WARN", "message": "relisted", "attrs": {"project": "MEASUREA", "relists": 1, "relisted_word": "alpha"}},
         {"time": t0, "level": "INFO", "message": "finished", "attrs": {"rows": 2, "batches": 2, "relisted": ['MEASUREA relists=1 relisted_word="alpha"']}},
     ],
     "projects": base_projects({"MEASUREA": False, "MEASUREB": False, "MEASUREC": False}, {"MEASUREA": 1, "MEASUREB": 0, "MEASUREC": 0}, {"MEASUREA": "alpha", "MEASUREB": None, "MEASUREC": None}, {"MEASUREA": 1, "MEASUREB": 1, "MEASUREC": 1})},
    {"phase": "empty-after-walk", "search_items_fill_done": True, "listed": [], "row_count": 3, "relists": 1,
     "owed": op.AFTER_COUNTS, "kept": op.AFTER_COUNTS, "differences": [], "words": [], "items": [],
     "lines": [{"time": t0, "level": "INFO", "message": "empty", "attrs": {"relists": 1}}],
     "projects": base_projects({"MEASUREA": False, "MEASUREB": False, "MEASUREC": False}, {"MEASUREA": 1, "MEASUREB": 0, "MEASUREC": 0}, {"MEASUREA": "alpha", "MEASUREB": None, "MEASUREC": None}, {"MEASUREA": 1, "MEASUREB": 1, "MEASUREC": 1})},
    {"phase": "stable-empty-after-walk", "search_items_fill_done": True, "listed": [], "row_count": 3, "relists": 1,
     "owed": op.AFTER_COUNTS, "kept": op.AFTER_COUNTS, "differences": [], "words": [], "items": [], "lines": [],
     "projects": base_projects({"MEASUREA": False, "MEASUREB": False, "MEASUREC": False}, {"MEASUREA": 1, "MEASUREB": 0, "MEASUREC": 0}, {"MEASUREA": "alpha", "MEASUREB": None, "MEASUREC": None}, {"MEASUREA": 1, "MEASUREB": 1, "MEASUREC": 1})},
]
assert op.judge(op_fixture) == []
for phase_index in (1, 5):
    op_fixture[phase_index]["lines"].append(
        {"time": t0, "level": "INFO", "message": "lease pass", "attrs": {"lease": "search-word-counts-fill"}}
    )
assert op.judge(op_fixture) == []
assert op.judge(op_fixture[1:]) != []
print("operator-verdict reader: complete 8-phase fixture accepted, missing initial listed phase refused")

rb = load_module("release_before_verdict", here / "two-build/release-before-verdict.py")
before_counts = {"RBHIDDEN (items)": 8, "RBHIDDEN ledger": 1, "RBHIDDEN beacon": 1}
after_counts = {"RBHIDDEN (items)": 8, "RBHIDDEN regist": 1, "RBHIDDEN beacon": 2}
edits = ["e1", "e2", "e3", "e4"]
queued_rows = [json.dumps({"kind": kind, "item_id": f"id-{kind}"}) for kind in ("issue", "comment", "ask", "message")]
edited_rows = [{"kind": kind, "id": f"id-{kind}", "table_search": "'a':1", "search_items_search": "'a':1", "same": True} for kind in ("issue", "comment", "ask", "message")]
answers = [{"request": req, "as": "bob", "status": 200, "named": [], "hidden_named": []} for req in rb.REQUESTS]
rb_positive = [
    {"phase": "lane-migrated", "base_build": BASE, "queue_rows": 0, "owed": {}, "kept": {}, "differences": [], "processes": []},
    {"phase": "head-fixture-written", "base_build": BASE, "queue_rows": 0, "owed": before_counts, "kept": before_counts, "differences": [], "processes": [{"commit": HEAD}], "head_healthz_commit": HEAD, "hidden_from_reader": ["comment c", "message m"], "search_items_fill_done": True, "word_projects": []},
    {"phase": "edits-queued", "base_build": BASE, "queue_rows": 4, "owed": before_counts, "kept": before_counts, "differences": [], "processes": [], "edits": edits, "queued": queued_rows, "search_items_fill_done": True, "word_projects": []},
    {"phase": "base-batch-taken", "base_build": BASE, "queue_rows": 0, "owed": after_counts, "kept": after_counts, "differences": [], "processes": [{"commit": BASE}], "base_healthz_commit": BASE, "edited_rows": edited_rows, "search_items_fill_done": True, "word_projects": []},
    {"phase": "base-answers", "base_build": BASE, "queue_rows": 0, "owed": after_counts, "kept": after_counts, "differences": [], "processes": [{"commit": BASE}], "answers": answers, "search_items_fill_done": True, "word_projects": []},
    {"phase": "base-stopped", "base_build": BASE, "queue_rows": 0, "owed": after_counts, "kept": after_counts, "differences": [], "processes": [], "search_items_fill_done": True, "word_projects": []},
    {"phase": "head-reads", "base_build": BASE, "queue_rows": 0, "owed": after_counts, "kept": after_counts, "differences": [], "processes": [{"commit": HEAD}], "head_healthz_commit": HEAD, "edited_rows": edited_rows, "answers": answers, "search_items_fill_done": True, "word_projects": []},
]
assert rb.judge(rb_positive, "positive", HEAD, BASE) == []
stale_positive = [dict(row) for row in rb_positive]
stale_positive[3] = dict(stale_positive[3], owed=before_counts, kept=before_counts)
assert rb.judge(stale_positive, "positive", HEAD, BASE) != []
print("release-before-verdict reader: positive count-changing fixture accepted, unchanged-counts fixture refused")
rb_k = copy.deepcopy(rb_positive)
for row in rb_k[3:]:
    row["kept"] = before_counts
    row["differences"] = rb.differences(row["owed"], row["kept"])
assert rb.judge(rb_k, "k", HEAD, BASE) == []
assert rb.judge(rb_k, "positive", HEAD, BASE) != []
print("release-before-verdict reader: real-count-difference k fixture accepted only in k mode")
bad_op = copy.deepcopy(op_fixture)
bad_op[5]["lines"][1]["attrs"]["relists"] = 0
assert op.judge(bad_op) != []
bad_op = copy.deepcopy(op_fixture)
bad_op[2]["lines"] = [None]
assert op.judge(bad_op) != []
print("operator-verdict reader: wrong relist attribute and malformed log entry refused")
with tempfile.TemporaryDirectory(prefix="a61-reader-cli-check.") as work:
    work = Path(work)
    for filename, reader, fixture, options in (
        ("operator", here / "two-build/operator-verdict.py", op_fixture, []),
        ("release-before", here / "two-build/release-before-verdict.py", rb_positive,
         ["--mode", "positive", "--head", HEAD, "--base", BASE]),
    ):
        path = work / (filename + ".jsonl")
        path.write_text("".join(json.dumps(row) + "\n" for row in fixture))
        argv = [sys.executable, str(reader), *options, "--raw-exit"]
        good = subprocess.run([*argv, "0", str(path)], capture_output=True, text=True)
        assert good.returncode == 0, good.stdout + good.stderr
        wrong = subprocess.run([*argv, "137", str(path)], capture_output=True, text=True)
        assert wrong.returncode == 1 and json.loads(wrong.stdout)["holds"] is False
        print(filename + " CLI: fixture exit 0 accepted, raw runtime exit 137 refused")
print("measurement source-only checks complete; no native behavior was run")
