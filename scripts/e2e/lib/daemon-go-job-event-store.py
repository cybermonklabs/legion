"""Run one Go test invocation with the services of its selected Bazel route."""

import json
import os
import re
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request
from contextlib import ExitStack
from pathlib import Path

HOST = "127.0.0.1"
HTTP = urllib.request.build_opener(urllib.request.ProxyHandler({}))
CLICKHOUSE = "//bazel/clickhouse:server"
CLICKHOUSE_VOLUME = "//bazel/clickhouse:server_volume"
EVENT_NATS = "//bazel/nats:server_event_store"
POSTGRES_BUN = "//bazel/postgres:server_bun"
SEAWEEDFS = "//bazel/seaweedfs:server"
SETUP_ERROR = 125
PROCESS_MEMORY_FIELDS = ("VmHWM", "VmRSS")
CGROUP_HIGH_WATER = ("memory.peak", "memory/memory.max_usage_in_bytes")
CGROUP_CURRENT = ("memory.current", "memory/memory.usage_in_bytes")


def ports(*names):
    with ExitStack() as stack:
        assigned = {}
        for name in names:
            sock = stack.enter_context(socket.socket())
            sock.bind((HOST, 0))
            assigned[name] = sock.getsockname()[1]
        return assigned


def http_ready(port, path):
    try:
        with HTTP.open(f"http://{HOST}:{port}{path}", timeout=1) as response:
            return response.status in (200, 204)
    except (OSError, urllib.error.URLError):
        return False


def tcp_ready(port):
    try:
        with socket.create_connection((HOST, port), timeout=1):
            return True
    except OSError:
        return False


def pgrp_members():
    for proc in Path("/proc").glob("[0-9]*"):
        try:
            name, stat = (proc / "stat").read_text().rsplit(") ", 1)
            state, _, group, *_ = stat.split()
            if state != "Z":
                yield proc, name.split(" (", 1)[1], int(group)
        except (OSError, ValueError, IndexError):
            continue


def number(path):
    try:
        return int(path.read_text())
    except (OSError, ValueError):
        return None


class Measurements:
    def __init__(self, scratch, processes):
        self.scratch = scratch
        self.processes = processes
        self.done = threading.Event()
        self.process_memory = {}
        self.scratch_peak = None
        self.cgroup_memory = {}
        self.thread = threading.Thread(target=self.sample)

    def __enter__(self):
        self.thread.start()
        return self

    def sample_process(self, proc, name, label):
        readings = self.process_memory.setdefault((label, int(proc.name), name), {})
        try:
            status = (proc / "status").read_text(errors="replace")
        except OSError as error:
            readings["reason"] = f"Cannot read process status: {error.strerror}."
            return
        for field in PROCESS_MEMORY_FIELDS:
            if match := re.search(rf"^{field}:[ \t]+(\d+) kB$", status, re.M):
                readings[field] = max(readings.get(field, 0), int(match[1]))
                return
        readings["reason"] = "Neither VmHWM nor VmRSS is readable in the process status."

    def process_readings(self):
        rows = []
        for (label, pid, name), readings in sorted(self.process_memory.items()):
            row = {"group": label, "pid": pid, "process": name}
            if "VmHWM" in readings:
                row.update(peak=readings["VmHWM"], source="VmHWM")
            elif "VmRSS" in readings:
                row.update(peak=readings["VmRSS"], source="sampled VmRSS")
            else:
                row.update(peak="UNKNOWN", reason=readings["reason"])
            rows.append(row)
        return rows or [{"peak": "UNKNOWN", "reason": "No service process was visible during sampling."}]

    def sample_cgroup(self, cgroup):
        for path in (*CGROUP_HIGH_WATER, *CGROUP_CURRENT):
            reading = number(cgroup / path)
            if reading is not None and reading >= 0:
                self.cgroup_memory[path] = max(self.cgroup_memory.get(path, 0), reading)

    def cgroup_readings(self):
        readings = {"scope": "test container"}
        for key, files in (("high_water", CGROUP_HIGH_WATER), ("sampled", CGROUP_CURRENT)):
            for path in files:
                if path in self.cgroup_memory:
                    source = f"sampled {path}" if key == "sampled" else path
                    readings[key] = {"bytes": self.cgroup_memory[path], "source": source}
                    break
            else:
                readings[key] = {"bytes": "UNKNOWN", "reason": f"Cannot read {' or '.join(files)}."}
        return readings

    def sample(self):
        next_disk = 0
        while not self.done.is_set():
            owners = dict(self.processes)
            for proc, name, group in pgrp_members():
                if group not in owners or (owners[group] == "go test" and not name.startswith("redpanda")):
                    continue
                self.sample_process(proc, name, owners[group])
            self.sample_cgroup(Path("/sys/fs/cgroup"))
            if time.monotonic() >= next_disk:
                try:
                    used = subprocess.check_output(["du", "-sxB1", self.scratch], text=True,
                                                   stderr=subprocess.DEVNULL, timeout=5)
                    self.scratch_peak = max(self.scratch_peak or 0, int(used.split()[0]))
                except (OSError, subprocess.SubprocessError, ValueError):
                    pass
                next_disk = time.monotonic() + 15
            self.done.wait(0.5)

    def __exit__(self, *_):
        self.done.set()
        self.thread.join()
        print(json.dumps({
            "process_peaks_kib": self.process_readings(),
            "cgroup_memory": self.cgroup_readings(),
            "sampled_scratch_peak_bytes": self.scratch_peak,
        }), file=sys.stderr)


class Run:
    def __init__(self, inputs, work, logs, cleanup):
        self.inputs = inputs
        self.work = work
        self.logs = logs
        self.cleanup = cleanup
        self.processes = {}
        self.services = {}
        self.signal = None
        self.environment = os.environ.copy()

    def cancel(self, signum, _):
        self.signal = signum

    def check_signal(self):
        if self.signal is not None:
            raise InterruptedError(f"received signal {self.signal}")

    def stop(self, process, grace, stop_signal=signal.SIGTERM):
        def send(signum):
            try:
                os.killpg(process.pid, signum)
            except ProcessLookupError:
                pass

        send(stop_signal)
        deadline = time.monotonic() + grace
        while process.poll() is None or any(group == process.pid for _, _, group in pgrp_members()):
            if time.monotonic() >= deadline:
                send(signal.SIGKILL)
                break
            time.sleep(0.1)
        process.wait(timeout=5)
        self.processes.pop(process.pid, None)

    def reserve(self, *names):
        # These services set SO_REUSEADDR, as the Bazel port holder expects.
        assigned = {}
        for name in names:
            sock = self.cleanup.enter_context(socket.socket())
            sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            sock.bind((HOST, 0))
            assigned[name] = sock.getsockname()[1]
        return assigned

    def files(self, label):
        return {target: Path(path) for target, path in self.inputs[label]["files"].items()}

    def launch(self, label, script, env, args=(), grace=10, cwd=None, stop_signal=signal.SIGTERM):
        log = self.logs / (label.split("/")[-1].replace(":", "-") + ".log")
        elapsed = time.monotonic() - self.inputs[label]["prepare_started"]
        print(f"Starting {label} {elapsed:.3f} seconds after input preparation began. Log: {log}",
              file=sys.stderr, flush=True)
        self.check_signal()
        with log.open("xb") as output:
            start = time.monotonic()
            process = subprocess.Popen(["bash", str(Path(script).absolute()), *args], cwd=cwd,
                                       start_new_session=True, stdout=output, stderr=output,
                                       env={**os.environ, **env, "TEST_TMPDIR": str(self.work),
                                            "TEST_UNDECLARED_OUTPUTS_DIR": ""})
        self.processes[process.pid] = label
        self.services[label] = process
        self.cleanup.callback(self.stop, process, grace, stop_signal)
        return process, start, log

    def ready(self, label, launched, probe, timeout):
        process, start, _ = launched
        while time.monotonic() - start < timeout:
            self.check_signal()
            if (status := process.poll()) is not None:
                raise RuntimeError(f"the process exited with status {status}")
            result = probe()
            if result and process.poll() is None:
                print(f"{label} ready in {time.monotonic() - start:.3f} seconds.", file=sys.stderr, flush=True)
                return result
            time.sleep(0.2)
        raise RuntimeError(f"the readiness check did not pass within {timeout} seconds")

    def clickhouse(self, label):
        env = self.inputs[label]["env"].copy()
        files = self.files(label)
        runfiles = self.work / label.split(":")[-1]
        runfiles.mkdir()
        for key, target in self.inputs[label]["configs"].items():
            (runfiles / key).symlink_to(files[target])
            env[key] = key
        (runfiles / "clickhouse").symlink_to(files["//bazel/clickhouse:clickhouse"])
        env.update(RUNFILES_DIR=str(runfiles), CLICKHOUSE="clickhouse")
        bound = ports("HTTP", "NATIVE", "INTERSERVER", "KEEPER", "RAFT")
        env.update({f"CLICKHOUSE_{name}_PORT": str(port) for name, port in bound.items()})
        launched = self.launch(label, "bazel/clickhouse/run-clickhouse.sh", env, grace=30)
        self.ready(label, launched, lambda: http_ready(bound["HTTP"], "/ping") and tcp_ready(bound["NATIVE"]), 90)
        return {"TELEMETRY_CLICKHOUSE_URL": f"http://{HOST}:{bound['HTTP']}",
                "TELEMETRY_CLICKHOUSE_NATIVE": f"{HOST}:{bound['NATIVE']}"}

    def nats(self):
        files = self.files(EVENT_NATS)
        binary = files["//bazel/tools:nats_server_2_15_4"]
        launched = self.launch(EVENT_NATS, "bazel/nats/nats_server.sh",
                               {"RUNFILES_DIR": str(binary.parent), "NATS_SERVER": binary.name,
                                "NATS_JETSTREAM": self.inputs[EVENT_NATS]["env"]["NATS_JETSTREAM"]},
                               ["-p", "-1", "-m", "-1"])

        def probe():
            log = launched[2].read_text(errors="replace")
            client = re.search(r"Listening for client connections on [^ ]*:(\d+)", log)
            monitor = re.search(r"Starting http monitor on [^ ]*:(\d+)", log)
            if client and monitor and http_ready(int(monitor[1]), "/healthz"):
                return client[1]
            return None

        port = self.ready(EVENT_NATS, launched, probe, 60)
        self.environment.pop("TELEMETRY_READER_RUNFILE", None)
        return {"TELEMETRY_NATS_URL": f"nats://{HOST}:{port}",
                "TELEMETRY_READER_BIN": str(files["//bazel/redpanda:connect"])}

    def postgres_bun(self):
        files = self.files(POSTGRES_BUN)
        root = Path(self.inputs[POSTGRES_BUN]["root"])
        port = str(self.reserve("postgres")["postgres"])
        env = {"RUNFILES_DIR": str(root), "PORT": port,
               "POSTGRES": str(files["//bazel/postgres:bin_postgres"].relative_to(root)),
               "LOCALE_CTYPE": str(files["//bazel/postgres:locale_ctype"].relative_to(root)),
               "SCRAM_ITERATIONS": self.inputs[POSTGRES_BUN]["env"]["SCRAM_ITERATIONS"]}
        # Fast shutdown lets the postmaster stop its backends, which have sessions of their own.
        launched = self.launch(POSTGRES_BUN, "bazel/postgres/pg_server.sh", env,
                               self.inputs[POSTGRES_BUN]["args"], stop_signal=signal.SIGINT)
        checker = files["//bazel/postgres:bin_pg_isready"].relative_to(root)

        def probe():
            try:
                return subprocess.run(["bash", "bazel/postgres/pg_ready.sh", port, str(checker)],
                                      stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, check=False, timeout=2,
                                      env={**os.environ, **env, "TEST_UNDECLARED_OUTPUTS_DIR": ""}).returncode == 0
            except subprocess.TimeoutExpired:
                return False

        self.ready(POSTGRES_BUN, launched, probe, 60)
        url = f"postgres://postgres:ci@{HOST}:{port}/postgres?sslmode=disable"
        return {"DISPATCH_TEST_DATABASE_URL": url, "BROKER_TEST_DATABASE_URL": url, "LEGION_TEST_PG_DSN": url}

    def seaweedfs(self):
        bound = self.reserve("master", "master.grpc", "volume", "volume.grpc", "filer", "filer.grpc", "s3", "s3.grpc")
        args = [f"-{name.removesuffix('.grpc')}.port{'.grpc' if name.endswith('.grpc') else ''}={port}"
                for name, port in bound.items()]
        # Use four volumes (filer, bucket and two spares) because gVisor's statfs capacity overflows SeaweedFS's int32 auto-count.
        args.append("-volume.max=4")
        files = self.files(SEAWEEDFS)
        root = Path(self.inputs[SEAWEEDFS]["root"])
        weed = str(files["//bazel/seaweedfs:weed"].relative_to(root))
        master_get = str(files["//packages/envoy/internal/tests3/cmd/masterget"].relative_to(root))
        collection = self.inputs[SEAWEEDFS]["env"]["FILER_COLLECTION"]
        logs = self.logs / "weed.log"
        logs.touch(exist_ok=False)
        launched = self.launch(SEAWEEDFS, "bazel/seaweedfs/weed_server.sh",
                               {"RUNFILES_DIR": str(root), "LOG": str(logs), "SOCKETS": ".",
                                "WEED": weed, "FILER_COLLECTION": collection}, args, cwd=self.work)
        self.ready(SEAWEEDFS, launched, lambda: http_ready(bound["s3"], "/"), 120)
        return {"RUNFILES_DIR": str(root), "TESTS3_WEED": weed, "TESTS3_MASTER_GET": master_get,
                "TESTS3_FILER_COLLECTION": collection, "TESTS3_LOG": str(logs),
                "TESTS3_ENDPOINT": f"http://{HOST}:{bound['s3']}",
                "TESTS3_FILER": f"{HOST}:{bound['filer']}.{bound['filer.grpc']}",
                "TESTS3_MASTER": f"{HOST}:{bound['master']}.{bound['master.grpc']}"}

    def check_services(self):
        for label, process in self.services.items():
            if (status := process.poll()) is not None:
                raise RuntimeError(f"{label} exited with status {status}")

    def tests(self, command):
        self.check_signal()
        self.check_services()
        process = subprocess.Popen(command, env=self.environment, start_new_session=True)
        self.processes[process.pid] = "go test"
        self.cleanup.callback(self.stop, process, 5)
        while True:
            self.check_signal()
            self.check_services()
            try:
                result = process.wait(timeout=0.2)
                self.check_services()
                return result if result >= 0 else 128 - result
            except subprocess.TimeoutExpired:
                pass


def main(cache, labels, scratch, logs, command):
    logs.mkdir(parents=True, exist_ok=True)
    label = "Go test"
    try:
        with tempfile.TemporaryDirectory(prefix="svc.", dir=scratch) as work, ExitStack() as stack:
            run = Run(json.loads(cache.read_text()), Path(work), logs, stack)
            for signum in (signal.SIGTERM, signal.SIGINT):
                signal.signal(signum, run.cancel)
            stack.enter_context(Measurements(scratch, run.processes))
            starters = {CLICKHOUSE: lambda: run.clickhouse(CLICKHOUSE),
                        CLICKHOUSE_VOLUME: lambda: run.clickhouse(CLICKHOUSE_VOLUME), EVENT_NATS: run.nats,
                        POSTGRES_BUN: run.postgres_bun, SEAWEEDFS: run.seaweedfs}
            if set(labels) - starters.keys():
                raise ValueError(f"no service launcher for {', '.join(sorted(set(labels) - starters.keys()))}")
            for label, start in starters.items():
                if label in labels:
                    run.environment.update(start())
            label = "Go test"
            return run.tests(command)
    except (OSError, ValueError, KeyError, RuntimeError, subprocess.SubprocessError) as error:
        print(f"The Job could not run {label}: {error}. Logs: {logs}", file=sys.stderr)
        return SETUP_ERROR


if __name__ == "__main__":
    cache, labels, scratch, logs, *command = sys.argv[1:]
    sys.exit(main(Path(cache), json.loads(labels), Path(scratch), Path(logs), command))
