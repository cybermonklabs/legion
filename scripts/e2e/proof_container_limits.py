#!/usr/bin/env python3
"""Observe the Docker containers created by the Legion end-to-end scripts."""

import argparse
import hashlib
import json
import os
import re
import shutil
import stat
import subprocess
import sys
import tempfile
from pathlib import Path
from time import monotonic

ROOT = Path(__file__).resolve().parents[2]
SOURCE = ROOT / "scripts/e2e"
SKEW = "TestTheDaemonReadsNoVersionThatStoresNoMarkdownAsEmptyAgainstScratchDispatch"
FIRST_MESSAGE = "TestFirstMessageInIssuePod"
READ_COMMANDS = {
    ("/opt/legion/bin/legion", "version"): "legion-version",
    ("cat", "/opt/legion/claude-code/package.json"): "claude-package",
    ("cat", "/opt/legion/claude-code/package-lock.json"): "claude-lock",
    ("cat", "/opt/legion/claude-envoy/dist/build-commit"): "claude-plugin",
    ("/opt/omp/bin/omp", "--version"): "omp-version",
    ("cat", "/opt/legion/pi-envoy/dist/build-commit"): "pi-plugin",
}
SHA = r"[0-9a-f]{40}"
DIGEST = r"sha256:[0-9a-f]{64}"
ID = r"[0-9a-f]{64}"


class Failure(Exception):
    pass


def require(ok, message):
    if not ok:
        raise Failure(message)


def check_limits(role, actual):
    expected = {"NanoCpus": 1_000_000_000, "Memory": 536_870_912}
    if role == "skew":
        expected.update(NanoCpus=2_000_000_000, Memory=2_147_483_648, ShmSize=1_073_741_824,
                        Mounts=[{"Type": "tmpfs", "Target": "/var/lib/postgresql"}])
    for field, want in expected.items():
        require(actual.get(field) == want, f"{role}: wrong {field}")


def check_image(commit, revision, image_id):
    require(commit == revision, "image source revision does not match the checkout")
    require(re.fullmatch(DIGEST, image_id), "image inspection has no immutable image ID")

def check_legion_version(version, commit):
    lines = version.splitlines()
    require(lines and lines[0] == f"legion (devel) commit {commit}",
            "the Legion version does not match the worker build")


def check_daemon_binary(binary, commit):
    require(binary.with_name("daemon.commit").read_text().strip() == commit,
            "the daemon test binary's build record does not name the pinned revision")
    pattern = rf"^([0-9a-f]{{64}})  {re.escape(binary.name)}$"
    hashes = re.findall(pattern, binary.with_name("SHA256SUMS").read_text(), re.MULTILINE)
    with binary.open("rb") as file:
        actual = hashlib.file_digest(file, "sha256").hexdigest()
    require(hashes == [actual], "the daemon test binary does not match its build hash")


def check_cleanup_status(log, script):
    prefix = f"{script}: cleanup status="
    require([line for line in log.splitlines() if line.startswith(prefix)] == [prefix + "0"],
            f"{script}: cleanup did not complete")



def check_reads(observed):
    require(sorted(observed) == sorted(READ_COMMANDS.values()), "did not observe all six distinct image reads")


def check_removed(work, containers):
    require(not containers.strip(), "a run-owned container remains")
    require(not os.path.lexists(work), "the run-owned work directory remains")


def report(**fields):
    print(json.dumps(fields), flush=True)


def check_test(output, name):
    events = re.findall(rf"^(=== RUN   {name}$|--- (?:PASS|FAIL|SKIP): {name} \()", output, re.MULTILINE)
    require(events == [f"=== RUN   {name}", f"--- PASS: {name} ("], f"{name}: no ordered passing terminal result")


def command(args, env=None, *, capture_stderr=False, timeout=None):
    return subprocess.run(args, cwd=ROOT, env=env, text=True, stdout=subprocess.PIPE, timeout=timeout,
                          stderr=subprocess.STDOUT if capture_stderr else subprocess.DEVNULL, check=False)


def output(args, description, env=None, *, timeout=None):
    try:
        result = command(args, env, timeout=timeout)
    except subprocess.TimeoutExpired as error:
        raise Failure(f"{description}: timed out") from error
    require(result.returncode == 0, f"{description}: exit {result.returncode}")
    return result.stdout.rstrip("\n")


def docker_read(docker, *args, env=None):
    return output([docker, *args], "Docker " + args[0], env, timeout=60)


def option(args, flag):
    return args[args.index(flag) + 1] if flag in args else ""


def check_credential_args(args, directory, filename):
    path = Path(option(args, "--env-file"))
    require(path.name == filename and path.parent.resolve().parent == directory / "tmp",
            "Docker did not receive the run-owned environment file")
    mode = path.lstat().st_mode
    require(stat.S_ISREG(mode) and stat.S_IMODE(mode) == 0o600,
            "Docker did not receive a mode 0600 environment file")
    pattern = (r"POSTGRES_PASSWORD=([0-9a-f]{32})\n" if filename == "postgres.env"
               else r"LEGION_TEST_PG_DSN=postgres://postgres:([0-9a-f]{32})@127\.0\.0\.1:5432/postgres\?sslmode=disable\n")
    match = re.fullmatch(pattern, path.read_text())
    require(match, "the environment file does not hold the expected generated credential")
    password = match[1]
    require(all(password not in arg and not re.match(r"^(?:--env=)?(?:POSTGRES_PASSWORD|LEGION_TEST_PG_DSN)=", arg)
                for arg in args), "a database credential was passed in a Docker argument")
    (directory / f"mode-600-{filename}").touch()
    return password


def check_sanitized(output, password=None):
    credential = r"postgres(?:ql)?://[^/@:\s]+:(?!\[redacted\]@)[^/@\s]+@|POSTGRES_PASSWORD=[0-9a-f]{32}"
    require(not re.search(credential, output) and (password is None or password not in output),
            "recorded output contains a database credential")


def observe_docker(args):
    docker = os.environ["LIMITS_DOCKER"]
    name = option(args, "--name")
    area = Path(os.environ["LIMITS_ARM"])
    require(os.environ.get("DOCKER_HOST") == os.environ["LIMITS_DOCKER_HOST"],
            "the Docker endpoint changed during the run")
    cleanup = re.fullmatch(r"first-message-pod-pg-[0-9]+-cleanup", name)
    reader = re.fullmatch(r"host-records-read-[0-9]+", name)
    driver = re.fullmatch(r"first-message-pod-[0-9]+-driver", name)
    pg = re.fullmatch(r"first-message-pod-pg-[0-9]+", name)
    password_path = area / "password"
    if args[:1] == ["run"] and pg:
        password = check_credential_args(args, area, "postgres.env")
        with open(password_path, "x", opener=lambda path, flags: os.open(path, flags, 0o600)) as file:
            file.write(password)
    elif args[:1] == ["run"] and driver:
        require(check_credential_args(args, area, "driver.env") == password_path.read_text(),
                "the driver did not receive the PostgreSQL credential")
    if password_path.exists():
        password = password_path.read_text()
        require(all(password not in arg for arg in args), "a database credential was passed in a Docker argument")
    if args[:1] != ["run"] or not (cleanup or reader or driver):
        os.execv(docker, [docker, *args])
    if driver:
        home = next((arg.removeprefix("HOME=") for arg in args if arg.startswith("HOME=")), "")
        work = Path(home).resolve()
        require(home and work.parent == area / "tmp", "the driver does not mount the run-owned work directory")
        image = os.environ["LIMITS_IMAGE"]
        fixture = work / "ownership-control"
        require(os.getuid() != 65534 and os.getgid() != 65534 and not fixture.exists(),
                "the ownership control needs a new file of a different owner")
        output([docker, "run", "--rm", "--name", name + "-ownership", "--network", "none",
                "--cpus", "1", "--memory", "512m", "--user", "0:0", "-v", f"{work}:/proof",
                "--entrypoint", "/bin/sh", image, "-ec", "touch /proof/ownership-control; chown 65534:65534 /proof/ownership-control"],
               "plant wrong-owner scratch file")
        require((fixture.stat().st_uid, fixture.stat().st_gid) == (65534, 65534),
                "the fixture file did not get the wrong owner")
        if os.environ.get("LIMITS_FAIL_DRIVER") == "1":
            (area / "injected").touch()
            return 27
        os.execv(docker, [docker, *args])

    require("--rm" in args and "-d" not in args, "expected a foreground self-removing Docker command")
    kind = "cleanup" if cleanup else "image-read"
    read = None
    if reader:
        entry = args.index("--entrypoint")
        read = READ_COMMANDS.get((args[entry + 1], *args[entry + 3:]))
        require(read is not None, "unknown worker-image read")
    double = reader and os.environ.get("LIMITS_DOUBLE_MEMORY") == "1"
    if double:
        require(option(args, "--memory") == "512m", "the image-read control did not start from 512 MiB")
        args[args.index("--memory") + 1] = "1024m"
    work = None
    if cleanup:
        source, sep, target = option(args, "-v").partition(":")
        work = Path(source).resolve()
        require(sep and source == target and work.parent == area / "tmp", "cleanup does not mount the run-owned work directory")
    container = docker_read(docker, "create", *args[1:])
    require(re.fullmatch(ID, container), "Docker create returned no immutable container ID")
    finished = False
    try:
        inspected = docker_read(docker, "inspect", "--type", "container", "--format",
                                '{"NanoCpus":{{.HostConfig.NanoCpus}},"Memory":{{.HostConfig.Memory}},"AutoRemove":{{.HostConfig.AutoRemove}},"Image":{{json .Image}}}',
                                container)
        limits = json.loads(inspected)
        if double:
            require(limits.get("Memory") == 1_073_741_824, "Docker did not record the doubled limit")
            try:
                check_limits(kind, limits)
            except Failure as error:
                require(str(error) == "image-read: wrong Memory", "the doubled limit was not the reason for refusal")
                (area / "doubled-refused").write_text(f"{container}\n")
                raise
            raise Failure("the verifier accepted the doubled memory limit")
        check_limits(kind, limits)
        require(limits["AutoRemove"] is True, "Docker did not enable auto-removal")
        if reader:
            require(limits["Image"] == os.environ["LIMITS_IMAGE_ID"], "image read used another image ID")
        status = subprocess.run([docker, "start", "--attach", container], check=False).returncode
        finished = status == 0
        ownership_restored = False
        if status == 0 and cleanup and (work / "ownership-control").exists():
            owner = (work / "ownership-control").stat()
            require((owner.st_uid, owner.st_gid) == (os.getuid(), os.getgid()), "cleanup did not restore file ownership")
            ownership_restored = True
        row = {"kind": kind, "name": name, "id": container, "read": read, "status": status, "limits": limits,
               "ownership_restored": ownership_restored}
        with (area / "containers.jsonl").open("a") as log:
            log.write(json.dumps(row) + "\n")
        return status
    finally:
        if not finished and docker_read(docker, "ps", "-aq", "--filter", "id=" + container):
            result = command([docker, "rm", "--force", "--volumes", container])
            require(result.returncode == 0, "could not remove the observed failed container")


def standalone_command(name, args, env, expected=0, *, diagnostic=None):
    started = monotonic()
    print(f"running {name}", file=sys.stderr, flush=True)
    result = command(args, env, capture_stderr=True)
    report(step=name, elapsed_seconds=round(monotonic() - started, 3), exit=result.returncode)
    require(result.returncode == expected, f"{name}: exit {result.returncode}, expected {expected}")
    if diagnostic:
        matched = next((line for line in result.stdout.splitlines() if re.fullmatch(diagnostic, line)), None)
        require(matched, f"{name}: expected diagnostic was absent")
        report(control=name, assertion=matched)
    return result.stdout


def records(arm):
    return [json.loads(line) for line in (arm / "containers.jsonl").read_text().splitlines()]

def public_observation(row):
    return {key: row[key] for key in ("kind", "id", "read", "status", "limits", "ownership_restored")}

def check_short_cleanup(docker, rows, env):
    for row in rows:
        require(not docker_read(docker, "ps", "--all", "--quiet", "--no-trunc", "--filter", "id=" + row["id"], env=env),
                "a short proof container remains")


def skew_arm(args, env, arm, positive):
    out = arm / "results"
    evidence = out / "postgres"
    run = ["/usr/bin/bash", str(SOURCE / "daemon-dispatch-skew.sh"), "--daemon-ref", args.daemon_ref,
           "--dispatch-ref", args.dispatch_ref, "--run", f"^{SKEW}$" if positive else "^$", "--out", str(out)]
    form = "go-test"
    if args.skew_test_binary:
        form = "test-binary"
        run += ["--test-binary", args.skew_test_binary, "--prebuilt-envoy", args.skew_dispatch_dir]
    log = standalone_command("local skew (named test)" if positive else "local skew (empty selection)",
                             run, env, expected=0 if positive else 1,
                             diagnostic=None if positive else "SUMMARY UNKNOWN: no test reported a result")
    check_sanitized(log)
    check_cleanup_status(log, "daemon-dispatch-skew")
    for line in (f"daemon   {args.daemon_ref} = {args.daemon_ref}",
                 f"dispatch {args.dispatch_ref} = {args.dispatch_ref}"):
        require(line in log.splitlines(), "local skew did not record both pinned revisions")
    limits = dict(line.split("=", 1) for line in (evidence / "postgres-limits.txt").read_text().splitlines() if "=" in line)
    check_limits("skew", {"NanoCpus": int(limits["NanoCpus"]), "Memory": int(limits["Memory"]),
                         "ShmSize": int(limits["ShmSize"]), "Mounts": json.loads(limits["Mounts"])})
    require(limits.get("data_mount_resolution") == "ok" and limits.get("shm_mount_resolution") == "ok",
            "skew did not resolve the running server's data and shared memory mounts")
    require(limits.get("max_connections") == "1039", "skew did not read 1039 active max_connections")
    require(re.fullmatch(DIGEST, limits.get("image_id", "")), "skew PostgreSQL image ID missing")
    require(re.fullmatch(r"select count\(\*\) from pg_database returned [1-9][0-9]*", limits.get("real_query", "")),
            "skew PostgreSQL did not answer its real query")
    env_file = (evidence / "env-file.txt").read_text().splitlines()
    require("env_file_mode=600" in env_file and "env_file_form=one line POSTGRES_PASSWORD=<32 hexadecimal digits>" in env_file,
            "skew did not observe a mode 0600 password environment file")
    require(not list((arm / "tmp").iterdir()), "skew left a work directory or credential file")
    rows = [json.loads(line) for line in (out / f"{form}.json").read_text().splitlines()]
    package = "github.com/sjawhar/legion/daemon/internal/daemon"
    selected = [row["Action"] for row in rows if row.get("Package") == package and row.get("Test") == SKEW
                and row["Action"] in {"run", "pass", "fail", "skip"}]
    if positive:
        require(selected == ["run", "pass"] and "SKEW PASS" in log.splitlines(), "skew had no passing terminal test result")
        wal = re.findall(r"^wal_bytes_during_go_test=([0-9]+)$", log, re.MULTILINE)
        require(len(wal) == 1 and int(wal[0]) >= 10 * 1024 * 1024, "named skew test did not write to PostgreSQL")
    else:
        require("SKEW FAIL" in log.splitlines(), "skew deliberate failure did not return its verdict")
        output(["/usr/bin/bash", "-c", 'source "$1"; failure_arm_rejected 1 "$2" "$3" "$4"', "skew-control",
                SOURCE / "daemon-dispatch-skew-live-go.sh", out, package, form],
               "verify the empty selection was not a Go failure", env)
    name = limits["container"]
    require(re.fullmatch(r"daemon-dispatch-skew-[0-9a-f]{8}-[0-9a-f]{8}", name), "unexpected skew container name")
    require(not docker_read(env["LIMITS_DOCKER"], "ps", "-aq", "--filter", f"name=^/{name}$", env=env),
            "skew PostgreSQL container was not removed")
    report(test=SKEW if positive else None, postgres_removed=True, credential_file_removed=True,
           wal_bytes=int(wal[0]) if positive else None)
    fields = ("image_pin", "image_id", "NanoCpus", "Memory", "ShmSize", "Mounts", "cpu.max", "memory.max",
              "data_mount", "shm_mount", "max_connections", "real_query")
    return {key: limits[key] for key in fields}


def run_controls(env):
    log = standalone_command("observer falsifiers", [sys.executable, str(SOURCE / "proof_container_limits_test.py")], env)
    for line in re.findall(r"\bcontrol [^\n]+", log):
        report(assertion=line)
    cases = (
        ("host-records-pod-kind.test.sh", "omitted-read", "omitted read: the read count names it"),
        ("host-records-pod-kind.test.sh", "wrong-image", "wrong image: by its OCI revision"),
        ("first-message-pod-kind.test.sh", "credentials-kept-work", "work directory that cannot be removed: named"),
    )
    for script, case, assertion in cases:
        standalone_command(f"{script} {case}", ["/usr/bin/bash", str(ROOT / "scripts" / script), case], env,
                           diagnostic=rf"  PASS: {re.escape(assertion)}")
    test2json = Path(output(["go", "tool", "-n", "test2json"], "locate the installed Go test converter", env))
    require(test2json.is_absolute() and os.access(test2json, os.X_OK), "the pinned test2json is not available")
    skew_env = dict(env, TEST_SRCDIR=str(test2json.parent), SKEW_TEST_TEST2JSON=test2json.name)
    log = standalone_command("daemon-dispatch-skew.test.sh", ["/usr/bin/bash", str(ROOT / "scripts/daemon-dispatch-skew.test.sh")], skew_env)
    totals = re.findall(r"^Results: ([1-9][0-9]*) passed, 0 failed$", log, re.MULTILINE)
    require(len(totals) == 1, "the skew stand-in did not account for a nonempty passing selection")
    return int(totals[0])

def check_password_argument(binary, directory, env):
    dummy = "12" * 16
    path = directory / "postgres.env"
    with os.fdopen(os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), "w") as file:
        file.write(f"POSTGRES_PASSWORD={dummy}\n")
    pin = "example.invalid/postgres@" + "sha256:" + "1" * 64
    fake = dict(env, DOCKER_HOST="unix:///no-docker-socket", TESTCONTAINERS_RYUK_DISABLED="true")
    result = subprocess.run([binary, "start", "--image", pin, "--pin", pin, "--name", "proof-dummy-1234",
                             "--prefix", "proof-dummy", "--env-file", path, "--evidence", directory / "evidence",
                             "--private", directory / "private", "--", "postgres", "-c", f"application_name={dummy}"],
                            env=fake, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, check=False)
    diagnostic = "a server argument holds the database password"
    require(result.returncode == 2 and diagnostic in result.stdout and dummy not in result.stdout,
            "skew accepted or printed the dummy password from a command argument")
    path.unlink()
    report(control="skew password on command line", assertion=diagnostic)

def run(args):
    require(re.fullmatch(SHA, args.commit) and all(re.fullmatch(SHA, r) for r in (args.daemon_ref, args.dispatch_ref)),
            "supply full commit identities for the proof, daemon and Dispatch")
    require(output(["git", "rev-parse", "HEAD"], "checkout revision") == args.commit and
            not output(["git", "status", "--porcelain"], "checkout status"),
            "the working tree must match the exact proof commit")
    docker = shutil.which("docker")
    host = args.docker_host
    require(docker and re.fullmatch(r"unix:///[^@\s]+", host or ""),
            "select the isolated Linux Docker service with --docker-host")
    socket = Path(host.removeprefix("unix://"))
    require(socket.exists() and stat.S_ISSOCK(socket.stat().st_mode), "the isolated Docker socket is missing")
    if args.phase != "skew":
        require(args.image and re.fullmatch(r"[^\s@]+@" + DIGEST, args.image),
                "worker image must be pinned by manifest digest")
    with tempfile.TemporaryDirectory(prefix="proof-container-limits.", dir=os.environ.get("TMPDIR")) as directory:
        tmp = Path(directory).resolve()
        docker_config = tmp / "docker-config"
        docker_config.mkdir()
        env = dict(os.environ, DOCKER_HOST=host, DOCKER_CONFIG=str(docker_config), LIMITS_DOCKER_HOST=host,
                   LIMITS_DOCKER=docker, PYTHONDONTWRITEBYTECODE="1", TMPDIR=str(tmp))
        if args.image:
            env.update(LIMITS_IMAGE=args.image, LEGION_E2E_IMAGE=args.image)
        for key in ("DOCKER_CONTEXT", "LEGION_E2E_LOCAL_IMAGE", "HOST_RECORDS_VALIDATE_ONLY", "GOFLAGS",
                    "LEGION_E2E_RACE", "DAEMON_DISPATCH_SKEW_PG_PREFIX", "SKEW_ARM_EVIDENCE",
                    "BASH_ENV", "SHELLOPTS",
                    "SKEW_ARM_PRIVATE", "SKEW_POSTGRES", "SKEW_PG_TAG"):
            env.pop(key, None)
        shim = tmp / "bin"
        shim.mkdir()
        shim.joinpath("docker").write_text(f'#!/bin/sh\nexec "{sys.executable}" "{Path(__file__).resolve()}" --observe-docker "$@"\n')
        shim.joinpath("docker").chmod(0o700)
        proof_path = f"{shim}:{env['PATH']}"

        def arm(name, **more):
            path = tmp / name
            path.mkdir()
            (path / "tmp").mkdir()
            return path, dict(env, PATH=proof_path, LIMITS_ARM=str(path), TMPDIR=str(path / "tmp"),
                              RUNNER_TEMP=str(path / "tmp"), **more)

        engine = docker_read(docker, "version", "--format", "{{.Server.Os}} {{.Server.Arch}} {{.Server.Version}}", env=env)
        require(engine.startswith("linux amd64 "), "the Docker service is not Linux amd64")
        report(commit=args.commit, daemon=args.daemon_ref, dispatch=args.dispatch_ref, phase=args.phase, engine=engine)
        if args.phase in ("all", "skew"):
            report(commit=args.commit, surface="daemon-dispatch-skew.test.sh",
                   kind="Docker stand-in", assertions=run_controls(env))
            skew_binary = args.skew_helper
            if skew_binary is None:
                skew_binary = tmp / "skew-postgres"
                output(["go", "build", "-o", skew_binary, "./packages/envoy/internal/skewpostgres/cmd/skew-postgres"],
                       "build the candidate skew helper", env)
            build = output(["go", "version", "-m", skew_binary], "read skew helper build identity", env)
            require(f"\tbuild\tvcs.revision={args.commit}" in build.splitlines() and
                    "\tbuild\tvcs.modified=false" in build.splitlines(), "the skew helper was not built from the proof commit")
            if args.skew_test_binary:
                check_daemon_binary(args.skew_test_binary, args.daemon_ref)
                dispatch_binary = args.skew_dispatch_dir / "dispatch"
                build = output(["go", "version", "-m", dispatch_binary], "read Dispatch build identity", env)
                require(f"\tbuild\tvcs.revision={args.dispatch_ref}" in build.splitlines() and
                        "\tbuild\tvcs.modified=false" in build.splitlines(),
                        "the supplied Dispatch binary was not built from the pinned revision")
                report(skew_binary_hashes=output(["sha256sum", skew_binary, args.skew_test_binary, dispatch_binary],
                                                 "hash skew inputs", env).splitlines())
            dummy = tmp / "dummy-password"
            dummy.mkdir()
            (dummy / "evidence").mkdir()
            check_password_argument(skew_binary, dummy, env)
            env["SKEW_POSTGRES"] = str(skew_binary)
            for positive in (True, False):
                path, case_env = arm("skew-named" if positive else "skew-empty")
                report(commit=args.commit, surface="daemon-dispatch-skew.sh", test=SKEW if positive else None,
                       observation=skew_arm(args, case_env, path, positive))
            if args.phase == "skew":
                return
        output([docker, "pull", args.image], "pull source-bound worker image", env)
        image_record = output([docker, "image", "inspect", "--format", '{{.Id}} {{index .Config.Labels "org.opencontainers.image.revision"}}', args.image],
                              "inspect source-bound worker image", env).split()
        require(len(image_record) == 2, "Docker did not report both image ID and source revision")
        image_id, revision = image_record
        check_image(args.commit, revision, image_id)
        env["LIMITS_IMAGE_ID"] = image_id
        report(commit=args.commit, image=args.image, image_id=image_id)
        if args.phase in ("all", "preflight"):
            preflight(args, arm, docker, image_id)
        if args.phase in ("all", "first-message"):
            for failure in (False, True):
                path, case_env = arm("kind-failure" if failure else "kind-success", LIMITS_FAIL_DRIVER=str(int(failure)))
                first_message(args, docker, path, case_env, failure)
        report(completed=args.phase, commit=args.commit, image=args.image, image_id=image_id)


def first_message(args, docker, path, env, failure):
    evidence = path / "evidence"
    env = dict(env, FIRST_MESSAGE_POD_EVIDENCE_DIR=str(evidence))
    password_path = path / "password"
    try:
        log = standalone_command("first-message-pod-kind.sh (injected failure)" if failure else "first-message-pod-kind.sh",
                                 ["/usr/bin/bash", str(SOURCE / "first-message-pod-kind.sh")], env,
                                 expected=27 if failure else 0)
        password = password_path.read_text()
        require(re.fullmatch(r"[0-9a-f]{32}", password), "first-message credential observation was missing")
        check_sanitized(log, password)
        check_cleanup_status(log, "first-message-pod-kind")
        for file in evidence.rglob("*"):
            if file.is_file() and not file.is_symlink():
                check_sanitized(file.read_text(errors="replace"), password)
    finally:
        password_path.unlink(missing_ok=True)
    require(all((path / f"mode-600-{name}").is_file() for name in ("postgres.env", "driver.env")),
            "first-message did not observe both private environment files")
    observed = records(path)
    require(len(observed) == 1 and observed[0]["kind"] == "cleanup" and observed[0]["status"] == 0,
            "first-message cleanup did not complete through the bounded container")
    require(observed[0]["ownership_restored"], "cleanup did not restore file ownership")
    check_short_cleanup(docker, observed, env)
    check_removed(next(iter((path / "tmp").iterdir()), path / "no-leftover"), "")
    require((path / "injected").exists() == failure, "controlled failure did not occur as requested")
    pg = observed[0]["name"].removesuffix("-cleanup")
    number = pg.removeprefix("first-message-pod-pg-")
    cluster = f"first-message-pod-{number}"
    require(number.isdecimal(), "cleanup does not identify the run's other containers")
    for name in (pg, f"{cluster}-driver", f"{cluster}-driver-ownership", f"{cluster}-control-plane", f"{cluster}-dev-probe"):
        require(not docker_read(docker, "ps", "-aq", "--filter", f"name=^/{name}$", env=env),
                "a first-message run-owned container remains")
    if not failure:
        check_test((evidence / "proof.log").read_text(), FIRST_MESSAGE)
    report(commit=args.commit, surface="first-message-pod-kind.sh", failure_control=failure,
           test=None if failure else FIRST_MESSAGE, ownership_restored=True, scratch_removed=True,
           credential_files_removed=True, observation=public_observation(observed[0]))


def preflight(args, arm, docker, image_id):
    path, env = arm("preflight", HOST_RECORDS_PREFLIGHT_ONLY="1")
    script = str(SOURCE / "host-records-pod-kind.sh")
    standalone_command("host-records-pod-kind.sh preflight only", ["/usr/bin/bash", script,
                       "--case", "conformance", "--evidence-dir", str(path / "evidence")], env)
    observed = records(path)
    check_reads(row["read"] for row in observed)
    require(len({row["id"] for row in observed}) == 6 and all(row["status"] == 0 for row in observed),
            "the six reads did not each finish successfully in their own container")
    check_short_cleanup(docker, observed, env)
    require(not list((path / "tmp").iterdir()), "preflight created a work directory or ran the full pod case")
    images = path / "evidence/images"
    receipt = (images / "preflight.txt").read_text().splitlines()
    require(f"image_id={image_id}" in receipt and f"commit={args.commit}" in receipt and "hosts=claude,pi" in receipt,
            "preflight did not confirm both host pins from the proof image")
    legion = (images / "version.txt").read_text().strip()
    check_legion_version(legion, args.commit)
    manifest = json.loads((images / "claude-code-package.json").read_text())
    lock = json.loads((images / "claude-code-package-lock.json").read_text())
    claude_package = "@anthropic-ai/claude-code"
    values = {
        "legion": legion,
        "claude_package": manifest["dependencies"][claude_package],
        "claude_lock": lock["packages"]["node_modules/" + claude_package]["version"],
        "claude_plugin": (images / "claude-envoy-dist-build-commit").read_text().strip(),
        "omp": (images / "omp-version.txt").read_text().strip(),
        "pi_plugin": (images / "pi-envoy-dist-build-commit").read_text().strip(),
    }
    report(commit=args.commit, surface="host-records-pod-kind.sh preflight only",
           values=values, observations=[public_observation(row) for row in observed])
    path, env = arm("double-memory", HOST_RECORDS_PREFLIGHT_ONLY="1", LIMITS_DOUBLE_MEMORY="1")
    standalone_command("double-memory preflight control", ["/usr/bin/bash", script,
                       "--case", "conformance", "--evidence-dir", str(path / "evidence")], env,
                       expected=1, diagnostic="proof-container-limits: image-read: wrong Memory")
    refused = (path / "doubled-refused").read_text().strip()
    require(re.fullmatch(ID, refused), "the doubled limit control did not record a refused container")
    check_short_cleanup(docker, [{"id": refused}], env)
    report(commit=args.commit, control="doubled image-read memory", memory_bytes=1_073_741_824,
           container=refused, started=False, removed=True)


def main():
    try:
        if sys.argv[1:2] == ["--observe-docker"]:
            return observe_docker(sys.argv[2:])
        parser = argparse.ArgumentParser(description="Run the four container-limit proof surfaces on one exact checkout")
        parser.add_argument("--controls-only", action="store_true", help="run only stand-ins; this does not prove the live surfaces")
        parser.add_argument("--phase", choices=("all", "skew", "preflight", "first-message"), default="all")
        for field in ("commit", "daemon-ref", "dispatch-ref", "image"):
            parser.add_argument("--" + field)
        parser.add_argument("--docker-host", default=os.environ.get("LEGION_TEST_DOCKER_HOST"))
        for field in ("skew-helper", "skew-test-binary", "skew-dispatch-dir"):
            parser.add_argument("--" + field, type=lambda value: Path(value).resolve())
        args = parser.parse_args()
        if args.controls_only:
            report(verdict="CONTROLS ONLY", skew_assertions=run_controls(os.environ))
            return 0
        require(all(vars(args)[field] for field in ("commit", "daemon_ref", "dispatch_ref")),
                "the live proof needs all three source revisions")
        require(bool(args.skew_test_binary) == bool(args.skew_dispatch_dir),
                "supply --skew-test-binary and --skew-dispatch-dir together")
        run(args)
        return 0
    except Failure as error:
        print(f"proof-container-limits: {error}", file=sys.stderr)
    except (OSError, ValueError, KeyError, TypeError, IndexError) as error:
        print(f"proof-container-limits: incomplete evidence ({type(error).__name__})", file=sys.stderr)
    return 1


if __name__ == "__main__":
    sys.exit(main())
