"""c-lag's Job: where it runs, what cold.sh reports, and what samples.py records while a case runs.

LEGION_TEST_PG_DSN=<a server the test may create databases on> python3 -B tests/clag-test.py
"""

from contextlib import contextmanager
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import re
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from urllib.parse import urlsplit
import uuid

from external_runner_fixture import pin_fixture


TOOLS = Path(__file__).resolve().parent.parent
LAG = Path("inputs/step2-m9/write-lag/clag")
SAMPLES = TOOLS / LAG / "samples.py"

RUNNER = """#!/usr/bin/env python3
import json, os, pathlib, sys
out = pathlib.Path(sys.argv[sys.argv.index("--out") + 1])
pod = json.loads(os.environ["FIXTURE_POD"])
out.with_suffix(".job.json").write_text(json.dumps({"metadata": {}, "spec": {"template": {"metadata": {}, "spec": pod}}}))
"""

POD = {
    "nodeSelector": {"cloud.google.com/compute-class": "build-nosandbox"},
    "tolerations": [],
    "volumes": [{"name": "work", "emptyDir": {"sizeLimit": "80Gi"}}, {"name": "shm", "emptyDir": {"medium": "Memory"}}],
    "containers": [{
        "name": "test",
        "env": [{"name": "RT_CLASS", "value": "build-nosandbox"}],
        "securityContext": {"allowPrivilegeEscalation": False},
        "volumeMounts": [{"name": "work", "mountPath": "/work"}],
        "resources": {kind: {"cpu": "8", "ephemeral-storage": "80Gi"} for kind in ("requests", "limits")},
        "command": ['"PROOF_POD_NAME=$$PROOF_POD_NAME"'],
    }],
}


class Render(unittest.TestCase):
    def test_the_job_has_a_timing_machine_and_a_disk_to_itself(self):
        with tempfile.TemporaryDirectory() as directory:
            work = Path(directory)
            frozen = work / "frozen"
            for part in ("render", "runtime", LAG):
                shutil.copytree(TOOLS / part, frozen / part)
            (work / "external").mkdir()
            runner = work / "external/legion-remote-test.sh"
            runner.write_text(RUNNER)
            runner.chmod(0o755)
            pin_fixture(TOOLS, frozen, runner)
            (work / "controls").write_text("")
            env = {**os.environ, "FROZEN_REMOTE_TEST_DIR": str(runner.parent), "FIXTURE_POD": json.dumps(POD),
                   "HEAD": "a" * 40, "BASE": "b" * 40, "SEED_TREE": "c" * 40,
                   "CLAG_CONTROLS": str(work / "controls"), "OUT": str(work / "clag.json")}
            render = ["bash", str(frozen / "render/clag.sh")]
            result = subprocess.run(render, env=env, text=True, capture_output=True)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            pod = json.loads((work / "clag.json").read_text())["spec"]["template"]["spec"]
            self.assertEqual(pod["nodeSelector"], {"cloud.google.com/compute-class": "build-timing-n4d"})
            self.assertEqual(pod["affinity"]["podAntiAffinity"]["requiredDuringSchedulingIgnoredDuringExecution"], [
                {"labelSelector": {"matchLabels": {"infra-7290-freeze": "timed"}}, "topologyKey": "kubernetes.io/hostname"},
                {"labelSelector": {}, "topologyKey": "kubernetes.io/hostname"}])
            test = pod["containers"][0]
            self.assertIn({"name": "RT_CLASS", "value": "build-timing-n4d"}, test["env"])
            self.assertEqual(pod["tolerations"], POD["tolerations"])
            disk, shm = pod["volumes"]
            self.assertEqual(shm, POD["volumes"][1])
            self.assertEqual(disk, {"name": "work", "ephemeral": {"volumeClaimTemplate": {"spec": {
                "accessModes": ["ReadWriteOnce"], "storageClassName": "build-scratch", "resources": {"requests": {"storage": "200Gi"}}}}}})
            self.assertEqual({kind: test["resources"][kind]["ephemeral-storage"] for kind in test["resources"]}, {"requests": "20Gi", "limits": "20Gi"})
            for kept in ("securityContext", "volumeMounts"):
                self.assertEqual(test[kept], POD["containers"][0][kept])

            script = work / "clag.clag.sh"
            subprocess.run(["bash", "-n", str(script)], check=True)
            unpacked = work / "samples.py"
            install = next(line for line in script.read_text().splitlines() if "samples.py" in line and "base64 -d" in line)
            packed = next(line for line in script.read_text().splitlines() if line.startswith("CLAG_SAMPLES="))
            subprocess.run(["bash", "-euc", f"W={work}\n{packed}\n{install}"], check=True)
            self.assertEqual(unpacked.read_bytes(), SAMPLES.read_bytes())

            (work / "clag.json").unlink()
            result = subprocess.run(render, env={**env, "SEED_TREE": "main"}, text=True, capture_output=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertFalse((work / "clag.json").exists())


class Cold(unittest.TestCase):
    """cold.sh over stubs that move a clock of their own, so two minutes pass at once."""

    STUBS = {
        "date": 'cat "$T/clock"',
        "sleep": 'echo $(($(cat "$T/clock") + 5000)) > "$T/clock"',
        "curl": '[ "$(cat "$T/clock")" -ge "$READY_AT" ] && printf 200 || printf 000',
        "psql": 'case "$*" in *pg_database*) echo 1 ;; *checkpoint*) echo $(($(cat "$T/clock") + 11)) > "$T/clock" ;; *) echo 2 1 ;; esac',
        "pg_ctl": 'case "$*" in *" stop"*) ms=22 ;; *) ms=44 ;; esac; echo $(($(cat "$T/clock") + ms)) > "$T/clock"',
        "python3": 'cat > /dev/null; case $2 in */base/1) ms=3; [ -e "$T/dropped" ] && echo 0 || echo 72970 ;; *) ms=33; touch "$T/dropped" ;; esac\n'
                   'echo $(($(cat "$T/clock") + ms)) > "$T/clock"',
    }

    def cold(self, ready_at):
        body = (TOOLS / LAG / "clag-body.sh").read_text()
        script = re.search(r"<< 'COLD'\n(.*?)^COLD$", body, re.M | re.S)[1]
        with tempfile.TemporaryDirectory() as directory:
            work = Path(directory)
            for name, stub in self.STUBS.items():
                (work / name).write_text("#!/bin/bash\n" + stub + "\n")
                (work / name).chmod(0o755)
            (work / "pg/base/1").mkdir(parents=True)
            (work / "clock").write_text("0\n")
            env = {"PATH": f"{work}:{os.environ['PATH']}", "T": str(work), "READY_AT": str(ready_at), "PGBIN": str(work),
                   "PG_START_OPTS": "-", "COLD_PGDATA": str(work / "pg"), "COLD_PGLOG": str(work / "log"),
                   "DATABASE_URL": "-", "DISPATCH_E2E_PORT_A": "1", "DISPATCH_E2E_PORT_B": "2"}
            return subprocess.run(["bash", "-c", script], env=env, text=True, capture_output=True)

    def test_it_waits_for_servers_that_need_ninety_seconds_and_times_each_step(self):
        result = self.cold(90_000)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(result.stdout), {
            "database_files": 0, "resident_pages_before": 72970, "resident_pages_after": 0,
            "checkpoint_ms": 11, "stop_ms": 22, "count_before_ms": 3, "drop_ms": 33, "count_after_ms": 3,
            "start_ms": 44, "listening_again_ms": 90_000})

    def test_it_gives_up_after_two_minutes_and_still_says_what_each_step_took(self):
        result = self.cold(125_000)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(result.stdout, "")
        self.assertIn('"stop_ms":22', result.stderr)


def psql(dsn, *statements):
    commands = [word for statement in statements for word in ("-c", statement)]
    return subprocess.run(["psql", "-XqtA", "-v", "ON_ERROR_STOP=1", *commands, dsn], text=True, capture_output=True, check=True).stdout


@contextmanager
def session(dsn, sql):
    """A session of another client, which has answered sql and stays open."""
    with subprocess.Popen(["psql", "-XqtA", "-v", "ON_ERROR_STOP=1", dsn], text=True,
                          env={**os.environ, "PGAPPNAME": "clag-test"}, stdin=subprocess.PIPE, stdout=subprocess.PIPE) as client:
        client.stdin.write((sql if "'answered'" in sql else sql + "; select 'answered'") + ";\n")
        client.stdin.flush()
        while client.stdout.readline().strip() != "answered":
            assert client.poll() is None, sql
        yield client


def utc():
    return datetime.now(timezone.utc)


def stamp(moment):
    return moment.isoformat(timespec="milliseconds").replace("+00:00", "Z")


def ms(later, earlier):
    return round((later - earlier).total_seconds() * 1000)


class Samples(unittest.TestCase):
    def setUp(self):
        server = os.environ["LEGION_TEST_PG_DSN"]
        name = uuid.uuid4().hex[:12]
        self.case, own = "clag_case_" + name, "clag_samples_" + name
        for database in (self.case, own):
            psql(server, f"create database {database}")
            self.addCleanup(psql, server, f"drop database {database} with (force)")
        self.case_dsn, self.own_dsn = (urlsplit(server)._replace(path="/" + database).geturl() for database in (self.case, own))
        psql(self.case_dsn, "create table issue_backlink_count_claims (issue_key text)", "create table issue_backlink_counts (issue_key text)",
             "insert into issue_backlink_count_claims values ('SHAPEA-1')")
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.out = Path(directory.name)
        self.env = {**os.environ, "CLAG_SAMPLES_DSN": self.own_dsn}

    def rows(self, name):
        return [json.loads(line) for line in (self.out / name).read_text().splitlines()]

    def summary(self):
        return subprocess.run([sys.executable, "-B", str(SAMPLES), "summary", str(self.out)], text=True, capture_output=True, check=True).stdout.splitlines()

    @contextmanager
    def recording(self):
        with (self.out / "samples.log").open("w") as log:
            sampler = subprocess.Popen([sys.executable, "-B", str(SAMPLES), "record", str(self.out), self.case], env=self.env, stdout=log, stderr=log)
        self.addCleanup(sampler.kill)
        deadline = time.monotonic() + 30
        while not (self.out / "ready").exists():
            self.assertIsNone(sampler.poll(), (self.out / "samples.log").read_text())
            self.assertLess(time.monotonic(), deadline, "no first sample")
            time.sleep(0.02)
        yield
        sampler.send_signal(signal.SIGTERM)
        self.assertEqual(sampler.wait(timeout=10), 0, (self.out / "samples.log").read_text())

    def test_a_held_statement_is_the_slowest_of_its_own_run_alone(self):
        with self.recording():
            self.assertEqual(psql(self.own_dsn, f"select count(*) from pg_stat_activity where datname = '{self.case}'").strip(), "0",
                             "a session in the case's database warms the pages that a cold run must read")
            ended = psql(self.own_dsn, "select pg_terminate_backend(pid) from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()")
            self.assertEqual(ended.split(), ["t"] * 4)
            deadline = time.monotonic() + 30
            while psql(self.own_dsn, "select count(*) from pg_stat_activity where application_name like 'clag-samples-%' and datname = current_database()").strip() != "4":
                self.assertLess(time.monotonic(), deadline, "the samplers did not reconnect")
                time.sleep(0.05)
            time.sleep(0.4)
            quiet = utc()
            time.sleep(0.5)
            held = utc()
            with session(self.own_dsn, "begin; lock small in access exclusive mode"):
                time.sleep(1.2)
            time.sleep(0.5)
            drawn = utc()

        # The held run's count ends before the hold begins, so only its drawing reaches the held statement.
        log, records = [], []
        for run, (claimed, committed, ended) in enumerate(((quiet, held, held), (held, held, drawn)), 1):
            log.append(f'time={stamp(committed)} level=INFO msg="dispatch: backlink count stored" process=p definition=d issue=SHAPEA-1 '
                       f"generation={run} oldest_mark_at={stamp(claimed)} claimed_at={stamp(claimed)} committed_at={stamp(committed)}")
            records.append(json.dumps({"check": "c-lag:warm", "count_ms": ms(committed, claimed), "drawing_total_ms": ms(ended, claimed),
                                       "generation": run, "issue": "SHAPEA-1", "page": "new", "run": run, "wait_for_worker_ms": 0}, separators=(",", ":")))
        for check, first in (("c-lag:recovery:times", "listening_again_ms"), ("c-lag:held-subscribe", "first_frame_at_ms")):
            records.append(json.dumps({"check": check, first: round(held.timestamp() * 1000), "drawn_at_ms": round(drawn.timestamp() * 1000)}, separators=(",", ":")))
        (self.out / "dispatch-a.log").write_text("\n".join(log) + "\n")
        (self.out / "pw.log").write_text("Running 1 test\n" + "\n".join(records) + "\n")
        lines = self.summary()
        print(*lines, sep="\n")
        self.assertEqual(len(lines), 4, lines)
        slowest = [float(re.search(r"slowest_small_ms=(\S+)", line)[1]) for line in lines]
        self.assertLess(slowest[0], 1000)
        self.assertGreater(slowest[1], 1000)
        self.assertRegex(lines[1], r"\bstatement=(read|write)\b")
        self.assertIn(f"count_ms={ms(held, quiet)} ", lines[0])
        self.assertTrue(lines[0].endswith(" stalled_ms=0 limit_ms=1000 miss=no"), lines[0])
        # The read and the write both stand still through the hold, which counts once.
        for line in lines[1:]:
            stalled, less = map(int, re.search(r" stalled_ms=(\d+) limit_ms=1000 miss=yes without_stalls_ms=(\d+) within_limit_without_stalls=yes$", line).groups())
            self.assertGreater(stalled, 1000)
            self.assertAlmostEqual(stalled + less, ms(drawn, held), delta=2)

        (self.out / "pw.log").write_text("Running 1 test\n")
        (line,) = self.summary()
        self.assertGreater(float(re.search(r"slowest_small_ms=(\S+)", line)[1]), 1000)

        small = self.rows("small.jsonl")
        for statement in ("select1", "read", "write"):
            own = [row for row in small if row["statement"] == statement]
            self.assertTrue(any("lost" in row for row in own), statement)
            self.assertEqual(len({row["pid"] for row in own if "pid" in row}), 2, "each statement reconnects once")
        self.assertTrue(all(re.fullmatch(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z", row["at"]) for row in small))
        self.assertGreater(len(self.rows("pressure.jsonl")), 10)
        load = json.loads((self.out / "load.json").read_text())
        self.assertGreater(load["cpu_ms"], 0)
        print("RAW", max((row for row in small if "lost" not in row), key=lambda row: row["ms"]))
        print("RAW", next(row for row in small if "lost" in row))
        print("RAW", self.rows("pressure.jsonl")[0])
        print("LOAD", json.dumps(load))

    def test_a_statement_still_held_when_the_case_ends_is_the_slowest(self):
        with self.recording():
            holder = session(self.own_dsn, "begin; lock small in access exclusive mode")
            holder.__enter__()
            self.addCleanup(holder.__exit__, None, None, None)
            time.sleep(1.2)
        (line,) = self.summary()
        self.assertGreater(float(re.search(r"slowest_small_ms=(\S+)", line)[1]), 1000)

    def test_the_count_is_marked_with_its_parallel_worker_and_a_page_read_is_not(self):
        with self.recording():
            with session(self.case_dsn, "begin") as blocked, \
                    session(self.case_dsn, "begin; update issue_backlink_count_claims set issue_key = issue_key returning 'answered'") as count, \
                    session(self.case_dsn, "begin; select count(*) from issue_backlink_counts") as page:
                time.sleep(0.15)
                blocked.stdin.write("update issue_backlink_count_claims set issue_key = 'waits';\n")
                blocked.stdin.flush()
                count.stdin.write("set local debug_parallel_query = on; select pg_sleep(0.6);\n")
                count.stdin.flush()
                page.stdin.write("select pg_sleep(0.6), count(*) from issue_backlink_counts;\n")
                page.stdin.flush()
                time.sleep(1)
        seen = [backend for row in self.rows("activity.jsonl") for backend in row.get("backends", [])]
        sleeping = [backend for backend in seen if "pg_sleep" in backend["query"]]
        leaders = {backend["pid"] for backend in sleeping if backend["count"] and backend["leader_pid"] is None}
        self.assertEqual(len(leaders), 1)
        (leader,) = leaders
        self.assertTrue(any(backend["count"] for backend in sleeping if backend["leader_pid"] == leader), "the count's parallel worker is not marked")
        self.assertTrue(any(backend["count"] for backend in seen if backend["pid"] == leader and backend["state"] == "idle in transaction"))
        self.assertTrue(any("count(*) from issue_backlink_counts" in backend["query"] for backend in sleeping))
        self.assertFalse(any(backend["count"] for backend in seen if "count(*) from issue_backlink_counts" in backend["query"]))
        waiting = next(backend for backend in seen if backend["wait_event_type"] == "Lock")
        self.assertEqual(waiting["blocking_pids"], [leader])
        print("RAW", json.dumps(next(backend for backend in sleeping if backend["leader_pid"] == leader)))
        print("RAW", json.dumps(waiting))

    def test_a_database_server_that_is_not_there_is_an_error(self):
        self.env["CLAG_SAMPLES_DSN"] = "postgresql://127.0.0.1:1/none"
        result = subprocess.run([sys.executable, "-B", str(SAMPLES), "record", str(self.out), self.case], env=self.env, text=True, capture_output=True, timeout=20)
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse((self.out / "ready").exists())


if __name__ == "__main__":
    unittest.main(verbosity=2)
