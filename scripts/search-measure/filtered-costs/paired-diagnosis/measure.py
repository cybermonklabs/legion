#!/usr/bin/env python3
"""Build, freeze and measure one synthetic paired diagnosis without choosing settings."""

import argparse
import datetime
import difflib
import importlib
import json
import math
import os
import pathlib
import re
import subprocess
import sys
import time
import types
import threading

sys.dont_write_bytecode = True
import queries as Q

REAL_RUN = subprocess.run
INPUT_SQL = """set timezone = 'UTC';
select json_build_object(
 'queries', (select json_agg(json_build_object('qset', qset, 'n', n, 'bits', bits::text, 'vec', vec::text) order by qset, n)
               from fixture_queries where (qset = 'random' and n in (1, 2, 3)) or (qset = 'center' and n = 1)),
 'filters', (select json_agg(json_build_object('kind', kind, 'filter', filter, 'share', share,
                 'status', status_filter, 'author', author_filter, 'since', updated_since::text) order by kind, filter, share)
               from fixture_filters where (kind in ('document', 'comment') and filter = 'author' and share = '1%')
                  or (kind = 'document' and filter = 'correlated' and share = 'correlated')));
"""


def canonical(value):
    return (json.dumps(value, sort_keys=True, indent=2, ensure_ascii=False) + "\n").encode()


def save_json(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(canonical(value))


class Recorder:
    def __init__(self, out):
        self.out = out
        self.number = 0
        self.lock = threading.Lock()
        (out / "commands").mkdir(parents=True, exist_ok=True)

    def run(self, args, *, label, input=None, env=None, text=False, **kwargs):
        with self.lock:
            self.number += 1
            folder = self.out / "commands" / f"{self.number:04d}-{label}"
            folder.mkdir()
        data = input.encode() if isinstance(input, str) else input
        if data is not None:
            (folder / "stdin.sql").write_bytes(data)
        save_json(folder / "command.json", {"argv": args, "label": label,
                   "started_utc": datetime.datetime.now(datetime.timezone.utc).isoformat(),
                   "input_sha256": Q.sha256(data) if data is not None else None,
                   "command_sha256": Q.sha256(canonical(args)),
                   "PGAPPNAME": (env or os.environ).get("PGAPPNAME")})
        start = time.monotonic()
        try:
            with (folder / "stdout.txt").open("wb") as stdout, (folder / "stderr.txt").open("wb") as stderr:
                result = REAL_RUN(args, input=data, stdout=stdout, stderr=stderr, env=env, **kwargs)
            result.stdout = (folder / "stdout.txt").read_bytes()
            result.stderr = (folder / "stderr.txt").read_bytes()
            record = {"directory": str(folder.relative_to(self.out)), "label": label,
                      "returncode": result.returncode, "elapsed_seconds": time.monotonic() - start,
                      "stdout_sha256": Q.sha256(result.stdout), "stderr_sha256": Q.sha256(result.stderr)}
        except BaseException as error:
            save_json(folder / "exit.json", {"returncode": None, "error": str(error),
                                             "elapsed_seconds": time.monotonic() - start})
            raise
        save_json(folder / "exit.json", record)
        with self.lock:
            with (self.out / "commands.jsonl").open("ab") as stream:
                stream.write(json.dumps(record, sort_keys=True).encode() + b"\n")
        if text:
            result.stdout = result.stdout.decode()
            result.stderr = result.stderr.decode()
        return result, record

    def sql(self, db, sql, label):
        args = [os.environ["PGBIN"] + "/psql", "-X", "-q", "-At", "-v", "ON_ERROR_STOP=1",
                "-h", os.environ["PGHOST"], "-p", os.environ["PGPORT"], "-d", db]
        return self.run(args, label=label, input=sql, text=True,
                        env=dict(os.environ, PGAPPNAME="paired-diagnosis"))


def successful(result, label):
    if result.returncode:
        raise RuntimeError(f"{label} failed with exit {result.returncode}; full output is in commands/")


def builder(recorder):
    driver = importlib.import_module("driver")

    def recorded_run(args, **kwargs):
        kwargs.pop("capture_output", None)
        result, _ = recorder.run(args, label="builder", **kwargs)
        # The preserved builder contains a serial graph fallback; this attempt must never retry.
        successful(result, "fixture builder subprocess")
        return result

    driver.subprocess = types.SimpleNamespace(run=recorded_run)
    return driver


def export_inputs(recorder, db, label):
    result, _ = recorder.sql(db, INPUT_SQL, label)
    successful(result, label)
    value = json.loads(result.stdout)
    expected_queries = {("random", 1), ("random", 2), ("random", 3), ("center", 1)}
    expected_filters = {("document", "author", "1%"), ("comment", "author", "1%"),
                        ("document", "correlated", "correlated")}
    if {(q["qset"], q["n"]) for q in value["queries"]} != expected_queries:
        raise ValueError("fixture query identities differ from the fixed contract")
    if {(f["kind"], f["filter"], f["share"]) for f in value["filters"]} != expected_filters:
        raise ValueError("fixture filter identities differ from the fixed contract")
    if any(re.fullmatch("[01]{1024}", q["bits"]) is None for q in value["queries"]):
        raise ValueError("fixture query does not have 1024 bits")
    return value


def write_freeze(directory, inputs):
    directory.mkdir(parents=True, exist_ok=False)
    (directory / "inputs.json").write_bytes(canonical(inputs))
    for query in inputs["queries"]:
        name = f"{query['qset']}-{query['n']}"
        (directory / (name + ".bits")).write_bytes(query["bits"].encode())
        (directory / (name + ".halfvec")).write_bytes(query["vec"].encode())
    for f in inputs["filters"]:
        (directory / f"{f['kind']}-{f['filter']}-{f['share'].replace('%', 'pct')}.filter.json").write_bytes(canonical(f))
    statements, schedule = Q.render(inputs)
    save_json(directory / "matrix.json", statements)
    save_json(directory / "plain-order.json", list(Q.plain_order(schedule)))
    for statement in statements:
        (directory / (statement["id"] + ".sql")).write_text(statement["sql"])
        (directory / (statement["id"] + ".settings.sql")).write_text(statement["settings"] + "\n")
    for case, arms in Q.groups():
        if arms[0][0] != "original":
            continue
        name = case[0]
        original = next(s["sql"] for s in statements if s["case"] == name and s["form"] == "original")
        keyed = next(s["sql"] for s in statements if s["case"] == name and s["form"] == "keyed" and s["ef_search"] == 1000)
        diff = difflib.unified_diff(original.splitlines(keepends=True), keyed.splitlines(keepends=True),
                                    fromfile=name + "-original.sql", tofile=name + "-keyed.sql")
        (directory / (name + ".diff")).write_text("".join(diff))
    hashes = {p.name: {"sha256": Q.sha256(p.read_bytes()), "bytes": p.stat().st_size}
              for p in sorted(directory.iterdir())}
    (directory / "SHA256SUMS").write_text("".join(
        f"{identity['sha256']}  {name}\n" for name, identity in hashes.items()))
    save_json(directory / "manifest.json", hashes)


def verify_freeze(directory):
    manifest = json.loads((directory / "manifest.json").read_bytes())
    actual_names = {p.name for p in directory.iterdir()}
    if actual_names != set(manifest) | {"manifest.json", "SHA256SUMS"}:
        raise ValueError("frozen directory file inventory differs")
    for name, identity in manifest.items():
        data = (directory / name).read_bytes()
        if len(data) != identity["bytes"] or Q.sha256(data) != identity["sha256"]:
            raise ValueError(f"frozen file differs: {name}")
    checksum_text = "".join(f"{identity['sha256']}  {name}\n" for name, identity in manifest.items())
    if (directory / "SHA256SUMS").read_text() != checksum_text:
        raise ValueError("frozen checksum listing differs from its manifest")
    inputs = json.loads((directory / "inputs.json").read_bytes())
    statements, schedule = Q.render(inputs)
    if canonical(statements) != (directory / "matrix.json").read_bytes():
        raise ValueError("SQL generator differs from the frozen matrix")
    if canonical(list(Q.plain_order(schedule))) != (directory / "plain-order.json").read_bytes():
        raise ValueError("plain run order differs from the frozen schedule")
    for statement in statements:
        if (directory / (statement["id"] + ".sql")).read_bytes() != statement["sql"].encode():
            raise ValueError("frozen statement differs from the generated statement")
        if (directory / (statement["id"] + ".settings.sql")).read_bytes() != (statement["settings"] + "\n").encode():
            raise ValueError("frozen settings differ from the generated settings")
    return inputs, statements, schedule


def counter_sql(graph, phase):
    return ("select pg_stat_force_next_flush();\nselect pg_stat_clear_snapshot();\n"
            f"select '@@IDX|{phase}|' || idx_tup_read from pg_stat_user_indexes where indexrelname = '{graph}';\n")


def script(statement, explain):
    sql = Q.EXPLAIN + statement["sql"] if explain else statement["sql"]
    return (statement["settings"] + "\n" + counter_sql(statement["graph"], "before")
            + "\\echo @@RESULT_BEGIN\n\\set ON_ERROR_STOP off\n"
            + ("" if explain else "\\timing on\n") + sql
            + "\\set diagnosis_error :ERROR\n\\set diagnosis_state :SQLSTATE\n"
            + ("" if explain else "\\timing off\n")
            + "\\echo @@RESULT_END\n\\echo @@SQLSTATE :diagnosis_state :diagnosis_error\n"
            + "\\set ON_ERROR_STOP on\n" + counter_sql(statement["graph"], "after"))


def nodes(node, path="0"):
    row = {"path": path, "Node Type": node.get("Node Type"),
           "inclusive_timing": True,
           "timing_unit": "milliseconds per loop; startup/total include descendant work",
           "buffer_unit": "reported node counters; nested nodes can overlap"}
    for key, value in node.items():
        if key != "Plans" and (key in ("Parent Relationship", "Subplan Name", "Relation Name", "Index Name",
                                       "Join Type", "Actual Startup Time", "Actual Total Time", "Actual Rows", "Actual Loops")
                               or "Block" in key or key.startswith("I/O") or key.startswith("Rows Removed")):
            row[key] = value
    yield row
    for n, child in enumerate(node.get("Plans", [])):
        yield from nodes(child, f"{path}.{n}")


def observe(recorder, db, statement, phase, run):
    label = f"{statement['id']}-{phase}-{run}"
    result, command = recorder.sql(db, script(statement, phase == "explain"), label)
    observation = {"statement": statement["id"], "phase": phase, "run": run,
                   "command": command, "success": False}
    try:
        successful(result, label)
        state = re.search(r"^@@SQLSTATE (\S+) (\S+)$", result.stdout, re.M)
        if not state:
            raise ValueError("statement SQLSTATE marker is missing")
        observation["sqlstate"], observation["sql_error"] = state.groups()
        counters = {name: int(value) for name, value in re.findall(r"^@@IDX\|(before|after)\|(\d+)$", result.stdout, re.M)}
        if set(counters) != {"before", "after"}:
            raise ValueError("graph idx_tup_read counter is missing")
        observation.update(idx_tup_read_before=counters["before"], idx_tup_read_after=counters["after"],
                           idx_tup_read=counters["after"] - counters["before"])
        if observation["idx_tup_read"] < 0:
            raise ValueError("graph idx_tup_read decreased")
        if observation["sqlstate"] != "00000" or observation["sql_error"] != "false":
            raise ValueError("statement failed; original SQLSTATE and stderr are retained")
        output = result.stdout.split("@@RESULT_BEGIN\n", 1)[1].split("@@RESULT_END", 1)[0].strip()
        if phase == "explain":
            plan = json.loads(output)
            observation["plan"] = plan
            observation["nodes"] = list(nodes(plan[0]["Plan"]))
            observation["graph_planned"] = any(n.get("Index Name") == statement["graph"] for n in observation["nodes"])
            observation["limit_nodes"] = [n for n in observation["nodes"] if n["Node Type"] == "Limit"]
            observation["kept"] = plan[0]["Plan"]["Plans"][0]["Actual Rows"]
            if not observation["graph_planned"]:
                raise ValueError("statement did not plan its slice's HNSW graph")
        else:
            match = re.search(r"^Time: ([\d.]+) ms", output, re.M)
            row = re.search(r"^(\d+)\|([^\n]*)$", output, re.M)
            if not match or not row:
                raise ValueError("plain statement timing or kept/min-distance row is missing")
            observation.update(ms=float(match.group(1)), kept=int(row.group(1)), min_distance=row.group(2))
        observation["success"] = True
    except (ValueError, RuntimeError, KeyError, IndexError) as error:
        observation["error"] = str(error)
    save_json(recorder.out / "observations" / (label + ".json"), observation)
    with (recorder.out / "observations.jsonl").open("ab") as stream:
        stream.write(json.dumps(observation, sort_keys=True).encode() + b"\n")
    return observation


def summarize(out, statements, observations):
    summary = []
    for statement in statements:
        rows = [o for o in observations if o["statement"] == statement["id"] and o["phase"] == "plain"]
        good = [o for o in rows if o["success"]]
        values = sorted(o["ms"] for o in good)
        complete = len(good) == Q.RUNS
        summary.append({"statement": statement["id"], "successful_plain_runs": len(good), "required_plain_runs": Q.RUNS,
                        "p50_ms_10_runs": values[math.ceil(Q.RUNS * 0.5) - 1] if complete else None,
                        "p95_ms_10_runs": values[math.ceil(Q.RUNS * 0.95) - 1] if complete else None,
                        "ms_each_run": [o.get("ms") for o in rows],
                        "kept_each_run": [o.get("kept") for o in rows],
                        "idx_tup_read_each_run": [o.get("idx_tup_read") for o in rows]})
    save_json(out / "summary.json", summary)
    lines = ["# Paired synthetic diagnosis", "", "These are 10 plain runs per statement, not production percentiles.",
             "No recall, R1, cap, f, R, T or setting is selected.",
             "idx_tup_read means index tuples read, not internal HNSW exploration or owner probes.",
             "Plan node startup/total times are inclusive, in milliseconds per loop; do not sum nested times or buffers.",
             "The rebuilt graph is shared by both forms; its counters need not match the lost graph.", "",
             "|Statement|Plain successes / 10|p50 ms, 10 runs|p95 ms, 10 runs|", "|---|---:|---:|---:|"]
    lines += [f"|{r['statement']}|{r['successful_plain_runs']}|{r['p50_ms_10_runs']}|{r['p95_ms_10_runs']}|" for r in summary]
    lines += ["", "Complete node startup/total/rows/loops/buffers and whole JSON trees: observations/*.json.",
              "Each raw SQL command, settings, stdout, stderr and native exit: commands/*/.",
              "Per-run kept counts and idx_tup_read: summary.json and observations.jsonl.", ""]
    (out / "report.md").write_text("\n".join(lines))


def pin_10x(recorder, driver):
    db = "paired_pin_10x"
    result, _ = recorder.sql("postgres", f"create database {db};\n", "pin-create")
    successful(result, "pin database creation")
    params = dict(driver.COMMON, scale="10x", **driver.SCALES["10x"])
    params["with_vectors"] = "false"
    for key in ("documents", "documents_other", "comments", "comments_other"):
        params[key] = round(params[key] * 1000 / (1000 - params["deleted_permille"]))
    args = [os.environ["PGBIN"] + "/psql", "-X", "-q", "-At", "-h", os.environ["PGHOST"],
            "-p", os.environ["PGPORT"], "-d", db, "-f", str(Q.SOURCE / "fixture.sql")]
    for key, value in params.items():
        args += ["-v", f"{key}={value}"]
    result, _ = recorder.run(args, label="pin-schema", text=True)
    successful(result, "10x schema-only query generation")
    result, _ = recorder.sql(db, "select fixture_finish();\n", "pin-filters")
    successful(result, "10x schema-only filter generation")
    return export_inputs(recorder, db, "pin-export")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("build", "smoke", "full", "check-freeze"))
    parser.add_argument("--out", type=pathlib.Path, required=True)
    parser.add_argument("--freeze", type=pathlib.Path, required=True)
    args = parser.parse_args()
    args.out.mkdir(parents=True, exist_ok=True)
    recorder = Recorder(args.out)
    status = 1
    try:
        if args.mode == "check-freeze":
            verify_freeze(args.freeze)
            status = 0
            return
        driver = builder(recorder)
        if args.mode == "build":
            driver.build(os.environ["DIAG_SCALE"])
            status = 0
            return
        db = driver.db_of("smoke" if args.mode == "smoke" else "10x")
        if args.mode == "smoke":
            pinned = pin_10x(recorder, driver)
            actual = export_inputs(recorder, db, "smoke-export")
            save_json(args.out / "smoke-inputs.json", actual)
            if canonical(actual) != canonical(pinned):
                raise ValueError("small fixture and 10x schema-only inputs differ")
            write_freeze(args.freeze, pinned)
        expected, statements, schedule = verify_freeze(args.freeze)
        actual = export_inputs(recorder, db, "pre-diagnostic-export")
        save_json(args.out / "actual-inputs.json", actual)
        if canonical(actual) != canonical(expected):
            raise ValueError("rebuilt fixture query/filter bytes differ from the prelaunch freeze")
        result, _ = recorder.sql(db, "select name, setting, unit, source from pg_settings order by name;\n"
                                "select version(); select extname, extversion from pg_extension order by extname;\n"
                                "select c.oid, c.relname, pg_relation_size(c.oid), pg_get_indexdef(c.oid) from pg_class c "
                                "where c.relname in ('meaning_vectors_p_infra_document_block_hnsw', "
                                "'meaning_vectors_p_infra_comment_block_hnsw') order by c.relname;\n", "settings-and-graphs")
        successful(result, "settings and graph inventory")
        driver.prewarm(db, "smoke" if args.mode == "smoke" else "10x")
        observations = []
        for statement in statements:
            observations.append(observe(recorder, db, statement, "explain", 0))
        by_id = {s["id"]: s for s in statements}
        for identity, run in Q.plain_order(schedule):
            observations.append(observe(recorder, db, by_id[identity], "plain", run))
        summarize(args.out, statements, observations)
        status = 0 if all(o["success"] for o in observations) else 1
        if args.mode == "smoke" and status == 0:
            save_json(args.out / "smoke-pass.json", {"passed": True, "statement_count": len(statements),
                      "freeze_manifest_sha256": Q.sha256((args.freeze / "manifest.json").read_bytes()),
                      "matrix_sha256": Q.sha256((args.freeze / "matrix.json").read_bytes()),
                      "checks": "all statement forms executed under whole EXPLAIN ANALYZE and planned their slice graph"})
    except (Exception, SystemExit) as error:
        save_json(args.out / "failure.json", {"type": type(error).__name__, "error": str(error)})
        print(f"paired diagnosis failed: {error}", file=sys.stderr)
    finally:
        save_json(args.out / f"{args.mode}-exit.json", {"returncode": status})
    sys.exit(status)


if __name__ == "__main__":
    main()
