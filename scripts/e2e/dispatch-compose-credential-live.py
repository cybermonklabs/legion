#!/usr/bin/env python3

import collections
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.parse
import urllib.request


DOCKER_RUNNER = Path(__file__).absolute().parent / "lib/docker-call.py"


def bounded_argv(seconds, arguments, control="-"):
    return [sys.executable, str(DOCKER_RUNNER), str(seconds), str(control), "", *arguments]


class ProofFailure(Exception):
    pass


def require(condition, message):
    if not condition:
        raise ProofFailure(message)


def check_unset_directory_runtime(proof):
    unset = proof.unset
    proof.until(
        "the unset-directory Dispatch's first log record",
        lambda: proof.logs[unset.container].event("logged"),
        containers=[unset.container, proof.admitted.container, proof.broker, proof.nats, proof.issuer],
    )
    proof.check_runtime(unset)


def prove_admitted(proof, before):
    admitted = proof.admitted
    containers = [admitted.container, proof.unset.container, proof.broker, proof.nats, proof.issuer]
    health = proof.wait_dispatch(admitted, True, containers)
    proof.check_runtime(admitted)
    after = proof.until(
        "a new authenticated Dispatch connection",
        lambda: proof.new_dispatch_connections(before),
        containers=containers,
    )
    require(health.get("missing_streams") == [], "admitted Dispatch reports missing notification streams")
    require(after, "the hub lists no new authenticated Dispatch connection")
    proof.record("admitted", {"health": proof.health_summary(health), "new_dispatch_connections": after})
    proof.check_running(admitted.container)
    # Dispatch opens its connections one after the other, so the first look can miss some.
    after += proof.new_dispatch_connections(before)
    log = proof.stop_dispatch(admitted)
    require("authorization violation" not in log.lower(), "the admitted Dispatch logged a NATS authorization violation")
    return {connection["cid"] for connection in after}


def prove_unset_directory(proof, admitted):
    unset = proof.unset
    containers = [unset.container, proof.broker, proof.nats, proof.issuer]
    proof.wait_dispatch(unset, False, containers)
    refusal = proof.until(
        "the first broker no_credential refusal and Dispatch authorization error",
        lambda: proof.refusal(unset.container),
        containers=containers,
    )
    health = proof.wait_dispatch(unset, False, containers)

    def admitted_gone():
        listed = proof.dispatch_connections().keys()
        require(not listed - admitted, "the credential-less start has an authenticated Dispatch connection")
        return not listed & admitted

    proof.until("the hub to drop the connections that appeared while the admitted start came up", admitted_gone, containers=containers)
    require(health.get("nats") is False, "unset-directory Dispatch reports a NATS connection")
    proof.record("unset-directory", {"health": proof.health_summary(health), "refusal": refusal})
    proof.check_running(unset.container)


def main():
    if len(sys.argv) != 1:
        print("usage: dispatch-compose-credential-live.py", file=sys.stderr)
        return 2
    proof = None
    failure = None
    try:
        require(os.environ.get("TEST_TOTAL_SHARDS", "1") == "1", "the live proof requires exactly one shard")
        if os.environ.get("TEST_SHARD_STATUS_FILE"):
            Path(os.environ["TEST_SHARD_STATUS_FILE"]).touch()
        proof = CredentialProof()
        proof.prepare()
        before = proof.dispatch_connections()
        proof.start_dispatch(proof.admitted)
        check_unset_directory_runtime(proof)
        admitted = prove_admitted(proof, before)
        prove_unset_directory(proof, admitted)
    except Exception as error:
        failure = error
    finally:
        if proof is not None:
            try:
                proof.cleanup()
            except Exception as error:
                if failure is None:
                    failure = error
    if proof is not None and proof.cleanup_errors and failure is None:
        failure = ProofFailure("run-owned resources could not all be removed")
    if failure is not None:
        detail = str(failure) if isinstance(failure, ProofFailure) else type(failure).__name__
        if proof is not None:
            detail = proof.sanitize(detail)
            proof.record("result", {"passed": False, "failure": detail, "cleanup_errors": proof.cleanup_errors})
        print("FAIL dispatch-compose-credential-live: " + detail, file=sys.stderr)
        if proof is not None:
            for container, logs in proof.logs.items():
                print("Logs for " + proof.roles[container] + ":", file=sys.stderr)
                for line in logs.snapshot().splitlines()[-12:]:
                    print(proof.sanitize(line)[:1024], file=sys.stderr)
        return 1
    proof.record("result", {"passed": True, "elapsed_seconds": round(time.monotonic() - proof.started, 3)})
    print("PASS admitted: HTTP, token-file setting, authenticated dispatch/ connection, literal-dollar DSN and limits")
    print("PASS unset-directory: HTTP, absent token-file setting, disconnected NATS and no_credential refusal")
    print("dispatch-compose-credential-live: sanitized evidence in " + str(proof.evidence))
    return 0


class ContainerLogs:
    def __init__(self, proof, container):
        self.proof = proof
        self.lock = threading.Lock()
        self.lines = collections.deque(maxlen=384)
        self.events = {}
        self.no_credential = 0
        self.process = subprocess.Popen(
            bounded_argv(proof.remaining(), ["docker", "logs", "--follow", container]),
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            env=proof.environment,
            text=True,
            encoding="utf-8",
            errors="replace",
        )
        self.thread = threading.Thread(target=self.read, daemon=True)
        self.thread.start()

    def read(self):
        for line in iter(lambda: self.process.stdout.readline(16384), ""):
            line = self.proof.sanitize(line.rstrip())
            with self.lock:
                self.lines.append(line)
                for key, pattern in (
                    ("issuer_url", r"issuer listening url=(http://\S+)"),
                    ("nats_address", r"Listening for client connections on (\S+:\d+)"),
                    ("monitor_address", r"Starting http monitor on (\S+:\d+)"),
                ):
                    match = re.search(pattern, line)
                    if match:
                        self.events.setdefault(key, match.group(1))
                if "Server is ready" in line:
                    self.events["nats_ready"] = True
                if "natsd: provisioned ENVOY_NOTIFICATIONS" in line:
                    self.events["stream_ready"] = True
                if "authorization violation" in line.lower():
                    self.events["authorization_violation"] = True
                try:
                    record = json.loads(line)
                except (ValueError, TypeError):
                    continue
                if not isinstance(record, dict):
                    continue
                self.events["logged"] = True
                message = record.get("message")
                if message == "broker listening":
                    self.events.setdefault("broker_address", record.get("addr"))
                elif message == "dispatch: listening":
                    self.events.setdefault("dispatch_address", record.get("addr"))
                elif message == "broker: the NATS auth service is answering":
                    self.events["callout_ready"] = True
                elif isinstance(message, str) and message.startswith("natscallout: refused NATS connections"):
                    count = record.get("no_credential", 0)
                    if isinstance(count, int) and count > 0:
                        self.no_credential += count

    def event(self, key):
        with self.lock:
            return self.events.get(key)

    def ended(self):
        return self.process.poll() is not None

    def refusal(self):
        with self.lock:
            count = self.no_credential
        if count:
            return {"message": "natscallout: refused NATS connections", "no_credential": count}
        return None

    def snapshot(self):
        with self.lock:
            return "\n".join(self.lines) + "\n"

    def close(self):
        if self.process.poll() is None:
            self.process.terminate()
        try:
            self.process.wait(timeout=0.6)
        except subprocess.TimeoutExpired:
            self.process.kill()
            # A slow machine can need longer to end a killed process; the cleanup's own time is the bound.
            self.process.wait(timeout=max(0, self.proof.final_deadline - time.monotonic()))
        self.thread.join(timeout=0.2)
        self.process.stdout.close()


class DispatchStart:
    def __init__(self, proof, name, token_present):
        self.name = name
        self.token_present = token_present
        self.project = proof.project + "-" + name
        self.container = self.project + "-dispatch-1"
        self.volume = self.project + "_dispatch-data"
        self.database = "dcc_" + name.replace("-", "_") + "_" + proof.run_id
        self.environment_file = proof.work / (name + ".env")
        self.image_file = proof.work / (name + "-image.yml")
        self.dsn = None
        self.host = None
        self.port = None
        self.url = None
        self.rendered = None


class CredentialProof:
    def __init__(self):
        process_fields = Path("/proc/self/stat").read_text().rpartition(") ")[2].split()
        process_age = time.clock_gettime(time.CLOCK_BOOTTIME) - int(process_fields[19]) / os.sysconf("SC_CLK_TCK")
        self.started = time.monotonic() - process_age
        timeout = min(60.0, float(os.environ.get("TEST_TIMEOUT", "60")))
        require(timeout > 13, "Bazel timeout leaves no bounded startup and teardown budget")
        self.deadline = self.started + timeout - 13.0
        self.final_deadline = self.started + min(55.0, timeout - 3.0)
        self.cleaning = False
        self.stopping = threading.Event()
        self.cleanup_errors = []
        self.containers = []
        self.container_ids = {}
        self.volumes = []
        self.logs = {}
        self.roles = {}
        self.summaries = {}
        self.stage_attempted = False
        self.stage = None
        self.broker = None
        self.nats = None
        self.issuer = None
        self.agent_token = secrets.token_hex(24)
        self.secrets = [self.agent_token]
        self.run_id = secrets.token_hex(8)
        self.owner_label = "dev.legion.dispatch-credential-proof"
        self.owner_marker = secrets.token_hex(24)
        self.secrets.append(self.owner_marker)
        self.project = "dcc-" + self.run_id
        self.stage_parent = "/tmp/" + self.project
        self.stage_path = "/stage/" + self.project
        self.token_directory = self.stage_parent + "/nats-token"
        self.listener_token_file = self.stage_parent + "/listener-identity/token"
        self.nats_volume = self.project + "-nats-store"
        self.environment = {
            key: value for key, value in os.environ.items()
            if not key.startswith((
                "AGENT_SECRETS_", "AWS_", "AZURE_", "BROKER_", "COMPOSE_", "DATABASE_",
                "DISPATCH_", "ENVOY_", "GOOGLE_", "NATS_", "PG",
            ))
        }
        self.environment["DCC_LITERAL"] = "interpolation-would-change-the-marker"
        self.http = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        temporary_root = os.environ.get("TEST_TMPDIR")
        require(temporary_root, "TEST_TMPDIR must name Bazel's private temporary directory")
        self.temporary = tempfile.TemporaryDirectory(prefix=self.project + "-", dir=temporary_root)
        self.work = Path(self.temporary.name)
        os.chmod(self.work, 0o700)
        outputs = Path(os.environ.get("TEST_UNDECLARED_OUTPUTS_DIR", temporary_root))
        self.evidence = outputs / "dispatch-compose-credential-live"
        self.evidence.mkdir(parents=True, exist_ok=True)
        self.limits_file = self.work / "limits.yml"
        self.unset = DispatchStart(self, "unset-directory", False)
        self.admitted = DispatchStart(self, "admitted", True)
        self.starts = (self.unset, self.admitted)
        self.previous_signals = {}
        for number in (signal.SIGINT, signal.SIGTERM):
            self.previous_signals[number] = signal.signal(number, self.interrupted)

    def interrupted(self, number, frame):
        raise ProofFailure("received termination signal")

    def remaining(self):
        require(self.cleaning or not self.stopping.is_set(), "stopped beside a failed chain")
        end = self.final_deadline if self.cleaning else self.deadline
        left = end - time.monotonic()
        if left <= 0:
            raise ProofFailure("the bounded live-proof budget expired")
        return left

    def side_by_side(self, chains):
        failures = []

        def run(name, chain):
            try:
                chain()
            except BaseException as error:
                failures.append((name, error))
                self.stopping.set()

        threads = [threading.Thread(target=run, args=chain, daemon=True) for chain in chains]
        try:
            for thread in threads:
                thread.start()
            for thread in threads:
                thread.join()
        finally:
            running = [thread for thread in threads if thread.is_alive()]
            if running:
                self.stopping.set()
                for thread in running:
                    thread.join()
            self.stopping.clear()
        if failures:
            name, error = failures[0]
            detail = str(error) if isinstance(error, ProofFailure) else type(error).__name__
            raise ProofFailure("the " + name + " chain failed: " + detail)

    def sanitize(self, text):
        for value in tuple(self.secrets):
            if value:
                text = text.replace(value, "<secret-redacted>")
        text = re.sub(r"postgres(?:ql)?://[^\s\"']+", "<database-url-redacted>", text)
        text = re.sub(r"\b[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]{16,}\b", "<token-redacted>", text)
        return re.sub(r"\bS[A-Z2-7]{57}\b", "<seed-redacted>", text)

    def record(self, name, value):
        if name not in self.summaries:
            print("dispatch-compose-credential-live: " + name + " at " + str(round(time.monotonic() - self.started, 3)) + " s", flush=True)
        self.summaries[name] = value
        content = json.dumps(value, indent=2, sort_keys=True) + "\n"
        (self.evidence / (name + ".json")).write_text(self.sanitize(content), encoding="utf-8")

    def run_docker(self, what, arguments, environment, bound):
        with tempfile.TemporaryDirectory(prefix="docker-call-", dir=self.work) as control:
            command = bounded_argv(bound, arguments, control)
            with subprocess.Popen(
                command, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                env=environment, text=True, encoding="utf-8", errors="replace",
            ) as process:
                try:
                    stdout, stderr = process.communicate()
                except BaseException:
                    if process.poll() is None:
                        process.terminate()
                    process.communicate()
                    raise
            identity = Path(control).name
            result = Path(control) / "result"
            record = result.read_text(encoding="ascii") if result.is_file() else ""
            if process.returncode == 137 and record.startswith(f"v1 {identity} deadline "):
                raise subprocess.TimeoutExpired(arguments, bound)
            require(
                record == f"v1 {identity} exit complete {process.returncode} yes\n",
                what + " did not complete with both output streams",
            )
            return subprocess.CompletedProcess(arguments, process.returncode, stdout, stderr)

    def run(self, what, arguments, *, environment=None, check=True, private=False, cap=None):
        bound = self.remaining()
        if cap is not None:
            bound = min(bound, cap)
        try:
            environment = self.environment if environment is None else environment
            is_docker = arguments[0] == "docker" or arguments[0] == getattr(self, "compose_binary", None)
            arguments = [str(argument) for argument in arguments]
            if is_docker:
                result = self.run_docker(what, arguments, environment, bound)
            else:
                result = subprocess.run(
                    arguments, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                    env=environment, timeout=bound, text=True, encoding="utf-8", errors="replace",
                )
        except subprocess.TimeoutExpired:
            raise ProofFailure(what + " exceeded the remaining budget") from None
        except OSError:
            raise ProofFailure(what + " could not execute its declared program") from None
        if check and result.returncode != 0:
            if not private:
                (self.evidence / "command-failure.log").write_text(
                    self.sanitize(result.stdout + result.stderr), encoding="utf-8",
                )
            raise ProofFailure(what + " exited with status " + str(result.returncode))
        return result

    def docker(self, what, *arguments, **kwargs):
        return self.run(what, ["docker", *arguments], **kwargs)

    def runfile(self, value):
        require(value, "Bazel omitted a required runfile setting")
        path = Path(value)
        if not path.is_absolute():
            root = os.environ.get("TEST_SRCDIR")
            require(root, "TEST_SRCDIR must locate the declared runfiles")
            path = Path(root) / path
        require(path.exists(), "a declared runfile is absent")
        return path

    def until(self, what, predicate, *, containers=()):
        while True:
            require(time.monotonic() < self.deadline, "timed out waiting for " + what)
            self.remaining()
            if any(self.logs[container].ended() for container in containers):
                self.check_running(*containers)
            result = predicate()
            if result:
                if containers:
                    self.check_running(*containers)
                return result
            threading.Event().wait(min(0.075, self.remaining()))

    def check_running(self, *containers):
        result = self.docker(
            "checking fixture process state", "inspect", "--format",
            "{{.State.Running}} {{.RestartCount}} {{.State.ExitCode}}", *containers,
        )
        states = result.stdout.splitlines()
        require(len(states) == len(containers), "Docker returned no state for a fixture process")
        for container, state in zip(containers, states):
            fields = state.split()
            require(
                len(fields) == 3 and fields[0] == "true" and fields[1] == "0",
                self.roles.get(container, "Dispatch") + " stopped or restarted instead of serving",
            )

    def register_container(self, role, name=None):
        name = name or self.project + "-" + role
        if name not in self.containers:
            self.containers.append(name)
        self.roles[name] = role
        return name

    def create(self, role, image, *arguments, command=()):
        name = self.register_container(role)
        result = self.docker(
            "creating " + role, "create", "--name", name, "--pull", "never",
            "--label", self.owner_label + "=" + self.owner_marker,
            "--cpus", "2", "--memory", "512m", *arguments, image, *command,
        )
        identity = result.stdout.strip()
        require(re.fullmatch(r"[0-9a-f]{64}", identity), "Docker returned no immutable container identity")
        self.container_ids[name] = identity
        return name

    def inspect_resources(self, kind, names):
        arguments = ["volume", "inspect"] if kind == "volume" else ["inspect", "--type", "container"]
        result = self.docker(
            "checking " + kind + " ownership", *arguments, *names,
            check=False, private=True, cap=2 if self.cleaning else None,
        )
        resources = json.loads(result.stdout)
        require(isinstance(resources, list), "Docker returned no resource ownership records")
        if result.returncode != 0:
            errors = [line.lower() for line in result.stderr.splitlines() if line.strip()]
            require(
                errors and all("no such " + kind in line for line in errors),
                "Docker resource ownership could not be read",
            )
        return resources

    def owned_resources(self, kind, resources):
        owned = []
        for resource in resources:
            configuration = resource if kind == "volume" else resource.get("Config", {})
            if (configuration.get("Labels") or {}).get(self.owner_label) != self.owner_marker:
                continue
            name = resource.get("Name", "").lstrip("/")
            if kind == "container":
                identity = resource.get("Id", "")
                require(re.fullmatch(r"[0-9a-f]{64}", identity), "Docker returned no immutable container identity")
                if name not in self.containers or self.container_ids.get(name, identity) != identity:
                    continue
                self.container_ids[name] = identity
            elif name not in self.volumes:
                continue
            owned.append(resource)
        return owned

    def create_volume(self, name):
        if name not in self.volumes:
            self.volumes.append(name)
        self.docker(
            "creating a run-owned volume", "volume", "create",
            "--label", self.owner_label + "=" + self.owner_marker, name,
        )
        owned = self.owned_resources("volume", self.inspect_resources("volume", [name]))
        require(len(owned) == 1, "the requested volume belongs to another run")

    def start(self, container):
        result = self.docker("starting " + self.roles[container], "start", container, check=False)
        self.logs[container] = ContainerLogs(self, container)
        require(result.returncode == 0, self.roles[container] + " failed to start")

    def helper(self, role, binary, arguments, *, environment=None, mounts=(), shell=None):
        entrypoint = "/tmp/" + binary
        create_arguments = ["--user", "0:0", "--network", "host", *mounts]
        if environment is not None:
            env_file = self.write_private(role + ".env", "".join(key + "=" + value + "\n" for key, value in environment.items()))
            create_arguments.extend(["--env-file", str(env_file)])
        if shell is None:
            create_arguments.extend(["--entrypoint", entrypoint])
            command = arguments
        else:
            create_arguments.extend(["--entrypoint", "/bin/sh"])
            command = ["-c", shell, role, *arguments]
        container = self.create(role, self.dispatch_image, *create_arguments, command=command)
        self.docker("copying " + binary, "cp", (self.binary_directory / binary).resolve(), container + ":" + entrypoint)
        return container

    def write_private(self, name, content):
        path = self.work / name
        descriptor = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
        with os.fdopen(descriptor, "w", encoding="utf-8") as opened:
            opened.write(content)
        return path

    def address(self, value):
        parsed = urllib.parse.urlsplit(value if "://" in value else "http://" + value)
        try:
            host, port = parsed.hostname, parsed.port
            valid = host is not None and socket.inet_aton(host)[0] == 127
        except (OSError, ValueError, TypeError):
            valid = False
            port = None
        require(valid and port is not None and self.port_low <= port <= self.port_high, "a fixture reported no allowed loopback TCP address")
        return parsed

    def choose_address(self):
        for attempt in range(32):
            host = "127." + ".".join(str(secrets.randbelow(254) + 1) for _ in range(3))
            port = self.port_low + secrets.randbelow(self.port_high - self.port_low + 1)
            try:
                with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as listener:
                    listener.bind((host, port))
            except OSError:
                continue
            return host, port
        raise ProofFailure("no per-run loopback address was available")

    def prepare(self):
        self.record("driver-start", {"elapsed_seconds": round(time.monotonic() - self.started, 3)})
        self.dispatch_image = os.environ.get("LEGION_TEST_DISPATCH_IMAGE", "")
        require(self.dispatch_image, "Bazel must supply the declared Dispatch image tag")
        require(shutil.which("docker") and shutil.which("bash"), "the keyed platform must supply Docker and Bash")
        self.compose_binary = self.runfile(os.environ.get("DOCKER_COMPOSE_2_40_3", ""))
        self.binary_directory = self.runfile(os.environ.get("LEGION_CALLOUT_BIN", ""))
        root = Path(os.environ["TEST_SRCDIR"]) / "_main"
        self.compose_file = root / "packages/envoy/deploy/compose/dispatch.compose.yml"
        self.writer = root / "scripts/e2e/lib/dispatch-compose-credential.sh"
        require(self.compose_file.is_file() and self.writer.is_file(), "the production Compose file or shared writer is absent from runfiles")
        version = self.docker("checking the isolated Docker daemon", "version", "--format", "{{.Server.Version}}")
        require(version.stdout.strip(), "the isolated Docker daemon returned no server version")
        self.run("checking pinned Compose", [self.compose_binary, "version", "--short"])
        self.port_low, self.port_high = map(int, Path("/proc/sys/net/ipv4/ip_local_port_range").read_text().split())
        require(0 < self.port_low <= self.port_high < 65536, "the host local-port range is unusable")
        self.database_server = self.address(os.environ.get("LEGION_TEST_PG_DSN", ""))
        self.database_address = self.database_server.netloc.rpartition("@")[2]
        for start in self.starts:
            start.host, start.port = self.choose_address()
            start.url = "http://" + start.host + ":" + str(start.port)
            start.image_file.write_text(json.dumps({
                "services": {"dispatch": {
                    "image": self.dispatch_image, "labels": {self.owner_label: self.owner_marker},
                }},
                "volumes": {"dispatch-data": {"external": True, "name": start.volume}},
            }), encoding="utf-8")
        self.listen_host = self.admitted.host
        self.nats_host, self.nats_port = self.choose_address()
        self.nats_url = "nats://" + self.nats_host + ":" + str(self.nats_port)
        self.side_by_side((("Dispatch inputs", self.prepare_dispatch_inputs), ("NATS store", self.provision_nats_store)))
        self.start_callout_hub()
        self.start_broker()
        self.record("readiness", {
            "postgres": self.database_address, "issuer": self.issuer_url, "nats": self.nats_url,
            "broker": self.broker_url, "auth_service_answering": True,
            "dispatch_addresses": {start.name: start.host + ":" + str(start.port) for start in self.starts},
        })

    def prepare_dispatch_inputs(self):
        for start in self.starts:
            self.create_volume(start.volume)
        self.create_databases()
        self.start_issuer()
        self.stage_tokens()
        self.start_dispatch(self.unset)
        self.record("dispatch-inputs", {"unset_directory_started": True})

    def create_databases(self):
        server = self.database_server
        login = server._replace(netloc=server.username + "@" + self.database_address)
        broker_database = "dcc_broker_" + self.run_id
        psql = ["psql", "-Xq", "-v", "ON_ERROR_STOP=1", "-d", login.geturl()]
        environment = self.environment | {"PGPASSWORD": urllib.parse.unquote(server.password)}
        template = self.run(
            "finding the prepared Dispatch template",
            [*psql, "-At", "-c",
             "SELECT datname FROM pg_database WHERE NOT datallowconn AND starts_with(datname, 'dispatch_shared_v1_')"],
            environment=environment,
        ).stdout.strip()
        require(
            re.fullmatch(r"dispatch_shared_v1_[0-9a-f]{16}_[0-9a-f]{12}", template),
            "PostgreSQL has no unique prepared Dispatch template",
        )
        self.run(
            "creating run-owned databases",
            [*psql, "-c", 'CREATE DATABASE "' + broker_database + '"',
             *[argument for start in self.starts for argument in (
                 "-c", 'CREATE DATABASE "' + start.database + '" TEMPLATE "' + template + '" STRATEGY FILE_COPY',
             )]],
            environment=environment,
        )
        self.broker_dsn = server._replace(path="/" + broker_database).geturl()
        self.dollar_marker = "credential-proof$DCC_LITERAL"
        query = server.query + "&" + urllib.parse.urlencode({"application_name": self.dollar_marker}, safe="$")
        for start in self.starts:
            start.dsn = server._replace(path="/" + start.database, query=query).geturl()

    def start_issuer(self):
        account = "system:serviceaccount:example-ns:example-dispatch"
        self.issuer = self.helper(
            "issuer", "dev-oidc-issuer",
            ["--token", "envoy-nats=" + account + "=/tmp/issuer-tokens/nats/token",
             "--token", "legion-envoy-listener=" + account + "=/tmp/issuer-tokens/listener/token"],
            shell='mkdir -p /tmp/issuer-tokens/nats /tmp/issuer-tokens/listener && exec /tmp/dev-oidc-issuer "$@"',
        )
        self.start(self.issuer)
        self.issuer_url = self.until(
            "the issuer's post-token readiness record", lambda: self.logs[self.issuer].event("issuer_url"),
            containers=[self.issuer],
        )
        self.address(self.issuer_url)
        self.until(
            "issuer discovery", lambda: self.get_json(self.issuer_url + "/.well-known/openid-configuration"),
            containers=[self.issuer],
        )

    def nats_helper(self, role, host, port, *extra):
        mount = ["--mount", "type=volume,source=" + self.nats_volume + ",target=/tmp/nats-store"]
        arguments = ["-a", host, "-p", port, "-m", "-1", "-store_dir", "/tmp/nats-store", *extra]
        return self.helper(role, "natsd", arguments, mounts=mount)

    def provision_nats_store(self):
        self.create_volume(self.nats_volume)
        bootstrap = self.nats_helper("nats-bootstrap", self.listen_host, "-1", "-envoy-stream")
        self.start(bootstrap)
        self.until(
            "the bootstrap notification stream",
            lambda: self.logs[bootstrap].event("stream_ready") and self.logs[bootstrap].event("nats_ready"),
            containers=[bootstrap],
        )
        address = self.logs[bootstrap].event("nats_address")
        require(address, "bootstrap NATS reported no client address")
        self.address(address)
        fixture = self.helper("fixturebuckets", "fixturebuckets", ["-url", "nats://" + address, "-replicas", "1"])
        self.start(fixture)
        status = self.docker("waiting for bucket provisioning", "wait", fixture).stdout.strip()
        require(status == "0", "fixturebuckets did not provision the real hub")
        self.docker("stopping bootstrap NATS", "stop", "--time", "1", bootstrap)
        self.record("nats-store", {"buckets_provisioned": True})

    def start_callout_hub(self):
        self.nats = self.nats_helper("nats", self.nats_host, str(self.nats_port), "-callout-keys", "/tmp/nats-keys")
        self.start(self.nats)
        self.until(
            "the callout hub's readiness records",
            lambda: self.logs[self.nats].event("nats_ready")
            and self.logs[self.nats].event("nats_address")
            and self.logs[self.nats].event("monitor_address"),
            containers=[self.nats],
        )
        nats_address = self.logs[self.nats].event("nats_address")
        monitor_address = self.logs[self.nats].event("monitor_address")
        require(nats_address == self.nats_host + ":" + str(self.nats_port), "the callout hub did not listen on the address the proof chose")
        self.address(nats_address)
        self.address(monitor_address)
        self.monitor_url = "http://" + monitor_address

    def start_broker(self):
        environment = {
            "BROKER_DATABASE_URL": self.broker_dsn,
            "BROKER_LISTEN_ADDR": self.listen_host + ":0",
            "BROKER_PUBLIC_URL": "http://" + self.listen_host + ":0",
            "BROKER_METRICS_LISTEN_ADDR": self.listen_host + ":0",
            "BROKER_SIGNIN": "off",
            "BROKER_SECRETS_STORE": "memory",
            "BROKER_SECRETS_PREFIX": "example/agent-secrets/",
            "BROKER_MEMORY_SECRETS_FILE": "/tmp/memory-secrets.json",
            "BROKER_DRAIN_SECONDS": "0",
            "BROKER_K8S_OIDC_ISSUER": self.issuer_url,
            "BROKER_K8S_OIDC_AUDIENCE": "legion-broker-pod",
            "BROKER_NATS_K8S_AUDIENCE": "envoy-nats",
            "BROKER_NATS_URLS": self.nats_url,
            "BROKER_NATS_SEED_FILE": "/tmp/nats-keys/service.seed",
            "BROKER_NATS_ISSUER_SEED_FILE": "/tmp/nats-keys/issuer.seed",
            "BROKER_NATS_XKEY_SEED_FILE": "/tmp/nats-keys/xkey.seed",
            "BROKER_NATS_SERVICES": "dispatch/credential-proof/*=system:serviceaccount:example-ns:example-dispatch",
            "BROKER_NATS_LEGION_PROJECTS": "EXAMPLE",
            "BROKER_NATS_LISTENER_MACHINE_IDS": "credential-proof",
        }
        self.broker = self.helper("broker", "broker", [], environment=environment)
        memory = self.write_private("memory-secrets.json", '{"secrets":[]}\n')
        self.docker("copying the empty memory secret store", "cp", memory, self.broker + ":/tmp/memory-secrets.json")
        keys = self.work / "nats-keys"
        self.docker("copying generated callout seeds out", "cp", self.nats + ":/tmp/nats-keys", keys)
        os.chmod(keys, 0o700)
        for name in ("service.seed", "issuer.seed", "xkey.seed"):
            local = keys / name
            os.chmod(local, 0o600)
            self.secrets.append(local.read_text().strip())
        self.docker("copying generated callout seeds to the broker", "cp", keys, self.broker + ":/tmp/nats-keys")
        self.start(self.broker)
        address = self.until(
            "the broker's bound address", lambda: self.logs[self.broker].event("broker_address"),
            containers=[self.broker, self.nats, self.issuer],
        )
        self.address(address)
        self.broker_url = "http://" + address
        self.until(
            "the broker's flushed NATS auth subscription", lambda: self.logs[self.broker].event("callout_ready"),
            containers=[self.broker, self.nats, self.issuer],
        )

    def stage_tokens(self):
        self.stage = self.create(
            "stage", self.dispatch_image, "--user", "0:0", "--entrypoint", "/bin/sh",
            "--mount", "type=bind,source=/tmp,target=/stage", command=["-c", "exec sleep 60"],
        )
        self.start(self.stage)
        self.stage_attempted = True
        self.docker(
            "acquiring the daemon staging parent", "exec", self.stage, "/bin/sh", "-c",
            'umask 077; mkdir -m 0700 "$1" && printf "%s\\n" "$2" >"$1/.credential-proof-owner"',
            "stage", self.stage_path, self.owner_marker,
        )
        self.docker(
            "creating run-owned daemon staging children", "exec", self.stage, "/bin/sh", "-c",
            'mkdir -m 0755 "$1/nats-token" "$1/listener-identity"', "stage", self.stage_path,
        )
        for issuer_path, directory in (("nats", "nats-token"), ("listener", "listener-identity")):
            local = self.work / (issuer_path + "-token")
            self.docker("copying an issuer token out", "cp", self.issuer + ":/tmp/issuer-tokens/" + issuer_path + "/token", local)
            os.chmod(local, 0o600)
            token = local.read_text().strip()
            require(token, "the real issuer wrote an empty token")
            self.secrets.append(token)
            self.docker("staging an issuer token on the daemon host", "cp", local, self.stage + ":" + self.stage_path + "/" + directory + "/token")
        self.docker(
            "setting daemon-side token permissions", "exec", self.stage, "chmod", "0644",
            self.stage_path + "/nats-token/token", self.stage_path + "/listener-identity/token",
        )
        modes = self.docker(
            "checking daemon-side staging modes", "exec", self.stage, "stat", "-c", "%a",
            self.stage_path, self.stage_path + "/nats-token", self.stage_path + "/nats-token/token",
            self.stage_path + "/listener-identity", self.stage_path + "/listener-identity/token",
        ).stdout.splitlines()
        require(modes == ["700", "755", "644", "755", "644"], "daemon-side token staging has incorrect mode bits")
        self.record("staging-modes", {"parent": modes[0], "nats_directory": modes[1], "nats_token": modes[2], "listener_directory": modes[3], "listener_token": modes[4]})

    def compose(self, start, what, *arguments, **kwargs):
        return self.run(
            what, [self.compose_binary, "--project-name", start.project, "--project-directory", self.work,
                   "--env-file", start.environment_file, "-f", self.compose_file, "-f", self.limits_file,
                   "-f", start.image_file, *arguments],
            **kwargs,
        )

    def start_dispatch(self, start):
        directory = self.token_directory if start.token_present else ""
        environment = dict(self.environment)
        environment.update({
            "image_tag": self.project, "database_url": start.dsn, "agent_token": self.agent_token,
            "listen_host": start.host, "port": str(start.port), "NATS_URLS": self.nats_url,
            "ENVOY_URL": "http://127.0.0.1:9020", "ENVOY_TOKEN": "",
            "listener_token_file": self.listener_token_file, "nats_token_dir": directory,
        })
        self.run(
            "writing shared Compose inputs",
            ["bash", "--noprofile", "--norc", "-c",
             'source "$1" && dispatch_credential_write_env "$2" && dispatch_credential_write_limits "$3"',
             "credential-writer", self.writer, start.environment_file, self.limits_file],
            environment=environment, private=True,
        )
        rendered = json.loads(self.compose(start, "resolving the production Compose service", "config", "--format", "json", private=True).stdout)["services"]["dispatch"]
        expected_source = directory or "/dev/null"
        self.check_resolved_bind(rendered, expected_source)
        start.rendered = rendered
        container = self.register_container(start.name, start.container)
        require(not self.inspect_resources("container", [container]), "the Compose container name already exists")
        result = self.compose(
            start, "starting production Compose Dispatch", "up", "-d", "--no-build", "--pull", "never",
            "--no-deps", "--scale", "dispatch=1", "dispatch", check=False,
        )
        owned = self.owned_resources("container", self.inspect_resources("container", [container]))
        require(len(owned) == 1, "Compose did not acquire a run-owned Dispatch container")
        self.logs[container] = ContainerLogs(self, container)
        require(result.returncode == 0, "Compose Dispatch failed to start (" + start.name + ")")

    def check_resolved_bind(self, service, source):
        bindings = [volume for volume in service.get("volumes", []) if volume.get("target") == "/run/dispatch-nats"]
        require(len(bindings) == 1, "resolved Compose has no unique production NATS bind")
        binding = bindings[0]
        require(
            binding.get("type") == "bind" and binding.get("source") == source
            and binding.get("read_only") is True and not binding.get("bind", {}).get("create_host_path", False),
            "resolved Compose changed the production directory-token bind",
        )
        require(service.get("network_mode") == "host", "resolved Dispatch does not use the daemon host network")
        require("user" not in service, "the proof changed Dispatch's production image user")
        require(service.get("image") == self.dispatch_image, "resolved Dispatch does not use the declared loaded image")

    def get_json(self, url):
        self.address(url)
        try:
            with self.http.open(url, timeout=min(0.6, self.remaining())) as response:
                data = response.read(1_048_577)
                require(len(data) <= 1_048_576, "a fixture HTTP response exceeded the evidence bound")
                if response.status != 200:
                    return None
                return json.loads(data)
        except (OSError, urllib.error.URLError, ValueError):
            return None

    @staticmethod
    def health_summary(health):
        return {key: health.get(key) for key in ("ok", "db", "nats", "missing_streams")}

    def wait_dispatch(self, start, connected, containers):
        def ready():
            address = self.logs[start.container].event("dispatch_address")
            if not address:
                return None
            require(address == start.host + ":" + str(start.port), "Dispatch listened on another run's address")
            health = self.get_json(start.url + "/healthz")
            if isinstance(health, dict):
                self.record("health-" + start.name, self.health_summary(health))
                if health.get("ok") is True and health.get("db") is True and health.get("nats") is connected:
                    if not connected or health.get("missing_streams") == []:
                        return health
            return None
        return self.until("Dispatch HTTP and NATS health (" + start.name + ")", ready, containers=containers)

    def check_runtime(self, start):
        inspected = json.loads(self.docker("inspecting runtime Dispatch privately", "inspect", start.container, private=True).stdout)[0]
        host = inspected["HostConfig"]
        require(host.get("NanoCpus") == 2_000_000_000 and host.get("Memory") == 2_147_483_648, "Dispatch's runtime CPU or memory cap differs from the shared proof limits")
        require(host.get("NetworkMode") == "host", "Dispatch did not join the daemon host network")
        require(inspected["Config"].get("User") == "envoy", "Dispatch no longer runs as the production non-root Envoy user")
        entrypoint = [part.replace("$$", "$") for part in start.rendered["entrypoint"]]
        require(inspected["Config"].get("Entrypoint") == entrypoint, "Dispatch bypassed the production entrypoint")
        source = self.token_directory if start.token_present else "/dev/null"
        mounts = [mount for mount in inspected.get("Mounts", []) if mount.get("Destination") == "/run/dispatch-nats"]
        require(len(mounts) == 1 and mounts[0].get("Type") == "bind" and mounts[0].get("Source") == source and mounts[0].get("RW") is False, "Docker did not install the resolved read-only NATS bind")
        listener_mounts = [mount for mount in inspected.get("Mounts", []) if mount.get("Destination") == "/run/envoy-listener/token"]
        require(len(listener_mounts) == 1 and listener_mounts[0].get("Source") == self.listener_token_file and listener_mounts[0].get("RW") is False, "Docker did not install the separate listener-identity file bind")
        self.docker("running a command in Dispatch's container", "exec", start.container, "/bin/true")
        raw = self.docker("reading PID 1's private environment", "exec", start.container, "/bin/cat", "/proc/1/environ", private=True).stdout
        environment = dict(entry.split("=", 1) for entry in raw.split("\0") if "=" in entry)
        require(environment.get("DATABASE_URL") == start.dsn, "the real Compose env-file reader changed the effective Dispatch DSN")
        marker = urllib.parse.parse_qs(urllib.parse.urlsplit(environment["DATABASE_URL"]).query).get("application_name")
        require(marker == [self.dollar_marker], "the literal-dollar application-name marker changed")
        require(environment.get("DISPATCH_SERVER_URL") == start.url, "PID 1 names another Dispatch server URL")
        require(environment.get("ENVOY_ACCOUNT_TOKEN_FILE") == "/run/envoy-listener/token", "PID 1 has no separate listener-identity file")
        if start.token_present:
            require(environment.get("NATS_SERVICE_TOKEN_FILE") == "/run/dispatch-nats/token", "admitted PID 1 has no production NATS token-file setting")
        else:
            require("NATS_SERVICE_TOKEN_FILE" not in environment, "unset-directory PID 1 retains a token-file setting")
        require(not environment.get("DISPATCH_NATS_DISABLED"), "Dispatch's NATS client was disabled")
        self.record("runtime-" + start.name, {
            "nano_cpus": host["NanoCpus"], "memory_bytes": host["Memory"],
            "network": host["NetworkMode"], "user": "envoy", "production_entrypoint": True,
            "read_only_production_bind": True, "literal_dollar_dsn_preserved": True,
            "pid_1_token_file_setting": "/run/dispatch-nats/token" if start.token_present else None,
        })

    def dispatch_connections(self):
        response = self.get_json(self.monitor_url + "/connz?auth=true&limit=1024")
        require(isinstance(response, dict), "the real hub's connection monitor did not answer")
        connections = response.get("connections", [])
        require(isinstance(connections, list), "the real hub returned no connection list")
        result = {
            connection["cid"]: {
                "cid": connection["cid"], "authorized_user": connection["authorized_user"],
                "name": connection.get("name", ""),
            }
            for connection in connections
            if isinstance(connection, dict) and isinstance(connection.get("authorized_user"), str)
            and connection["authorized_user"].startswith("dispatch/") and "cid" in connection
        }
        self.record("connz-summary", {"total_connections": len(connections), "dispatch_connections": list(result.values())})
        return result

    def new_dispatch_connections(self, before):
        after = self.dispatch_connections()
        return [connection for cid, connection in after.items() if cid not in before]

    def refusal(self, container):
        refusal = self.logs[self.broker].refusal()
        if refusal and self.logs[container].event("authorization_violation"):
            return refusal
        return None

    def stop_dispatch(self, start):
        container = start.container
        identity = self.container_ids[container]
        self.docker("stopping owned Compose Dispatch", "stop", "--time", "1", identity)
        output = self.docker("reading the stopped Dispatch's whole log", "logs", identity)
        log = self.sanitize(output.stdout + output.stderr)
        (self.evidence / ("dispatch-" + start.name + ".log")).write_text(log, encoding="utf-8")
        self.docker("removing owned Compose Dispatch", "rm", "--volumes", identity)
        del self.container_ids[container]
        self.record("stopped-" + start.name, {"removed": True})
        return log

    def cleanup_command(self, what, arguments, *, cap=2, missing_ok=False):
        try:
            result = self.run(what, arguments, check=False, private=True, cap=cap)
            errors = [line for line in result.stderr.splitlines() if line.strip()]
            missing = missing_ok and errors and all(
                "no such container" in line.lower() or "no such volume" in line.lower() for line in errors
            )
            if result.returncode != 0 and not missing:
                self.cleanup_errors.append(what + " exited with status " + str(result.returncode))
        except Exception:
            self.cleanup_errors.append(what + " could not finish within teardown")

    def cleanup(self):
        self.cleaning = True
        for number in self.previous_signals:
            signal.signal(number, signal.SIG_IGN)
        try:
            try:
                for container, logs in self.logs.items():
                    (self.evidence / ("logs-" + self.roles[container] + ".log")).write_text(
                        self.sanitize(logs.snapshot()), encoding="utf-8",
                    )
                if self.broker in self.logs:
                    self.record("refusal-summary", {"no_credential": self.logs[self.broker].no_credential})
                self.record("summary", self.summaries.copy())
            except Exception:
                self.cleanup_errors.append("saving sanitized evidence failed")
            existing = []
            identities = dict(self.container_ids)
            if self.containers:
                try:
                    existing = self.owned_resources("container", self.inspect_resources("container", self.containers))
                    self.record("resources", [{
                        "role": self.roles.get(container["Name"].lstrip("/"), "Dispatch"),
                        "running": container["State"]["Running"],
                        "exit_code": container["State"]["ExitCode"],
                        "restart_count": container["RestartCount"],
                        "nano_cpus": container["HostConfig"]["NanoCpus"],
                        "memory_bytes": container["HostConfig"]["Memory"],
                    } for container in existing])
                except Exception:
                    self.cleanup_errors.append("reading registered resource summaries failed")
            identities.update(self.container_ids)
            remaining = [identity for name, identity in identities.items() if name != self.stage]
            if remaining:
                # Allow the batch to use spare time before the four bounded volume and staging calls.
                removal_cap = max(2, self.final_deadline - time.monotonic() - 8)
                self.cleanup_command(
                    "removing Compose Dispatch and fixture containers",
                    ["docker", "rm", "--force", "--volumes", *remaining],
                    cap=removal_cap, missing_ok=True,
                )
            if self.volumes:
                try:
                    volumes = self.owned_resources("volume", self.inspect_resources("volume", self.volumes))
                    if volumes:
                        self.cleanup_command(
                            "removing run-owned volumes",
                            ["docker", "volume", "rm", "--force", *[volume["Name"] for volume in volumes]],
                            missing_ok=True,
                        )
                except Exception:
                    self.cleanup_errors.append("reading volume ownership failed")
            identity = identities.get(self.stage)
            if identity is not None:
                stage = next((container for container in existing if container["Id"] == identity), None)
                if self.stage_attempted:
                    if stage is None or stage.get("State", {}).get("Running") is not True:
                        self.cleanup_command("restarting the staging helper for removal", ["docker", "start", identity])
                    self.cleanup_command(
                        "removing daemon-side token staging",
                        ["docker", "exec", identity, "/bin/sh", "-c",
                         'if [ -e "$1" ] || [ -L "$1" ]; then '
                         '[ ! -L "$1" ] && [ "$(cat "$1/.credential-proof-owner")" = "$2" ] '
                         '&& rm -rf -- "$1"; fi',
                         "stage", self.stage_path, self.owner_marker],
                    )
                self.cleanup_command(
                    "removing the staging helper", ["docker", "rm", "--force", "--volumes", identity],
                    missing_ok=True,
                )
        finally:
            for logs in self.logs.values():
                try:
                    logs.close()
                except Exception:
                    self.cleanup_errors.append("closing a bounded log reader failed")
            self.temporary.cleanup()
            for number, handler in self.previous_signals.items():
                signal.signal(number, handler)


if __name__ == "__main__":
    sys.exit(main())
