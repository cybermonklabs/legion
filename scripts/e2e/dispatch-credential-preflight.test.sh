#!/usr/bin/env bash
set -euo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
exec python3 - "$root" "$@" <<'PY'
import ctypes
import ctypes.util
import os
from pathlib import Path
import signal
import shutil
import subprocess
import sys
import tempfile
import time

started = time.monotonic()
root = Path(sys.argv[1])
negative_controls = sys.argv[2:] == ["--negative-controls"]
if sys.argv[2:] and not negative_controls:
    raise SystemExit("usage: dispatch-credential-preflight.test.sh [--negative-controls]")

sources = (
    "packages/envoy/scripts/dev-stack.sh",
    "packages/envoy/scripts/lib/approve-stack.sh",
    "packages/envoy/scripts/lib/callout-stack.sh",
    "packages/envoy/scripts/lib/exec-env.sh",
    "packages/envoy/scripts/lib/native-stack.sh",
    "packages/envoy/scripts/lib/pg-url.sh",
    "packages/envoy/scripts/lib/project-access-stack.sh",
    "packages/envoy/scripts/lib/rig-banner.sh",
    "packages/envoy/deploy/scripts/compose-refusal.sh",
    "packages/envoy/deploy/compose/dispatch.compose.yml",
    "scripts/e2e/nats-callout-sessions.sh",
    "scripts/e2e/dispatch-compose-credential.sh",
    "scripts/e2e/lib/dispatch-compose-credential.sh",
    "scripts/e2e/lib/docker-call.py",
    "scripts/e2e/lib/docker-call.sh",
    "scripts/e2e/lib/docker-path/docker",
    "scripts/e2e/lib/docker-path/docker-compose",
    "scripts/e2e/lib/codex-host.sh",
    "scripts/e2e/lib/process-tree.sh",
    "scripts/e2e/lib/host-tools.sh",
    "scripts/e2e/lib/loopback-dsn.py",
    "scripts/e2e/lib/loopback-dsn.sh",
    ".agents/plugins/marketplace.json",
)
entries = {
    "dev-stack": "packages/envoy/scripts/dev-stack.sh",
    "callout-sessions": "scripts/e2e/nats-callout-sessions.sh",
    "compose-credential": "scripts/e2e/dispatch-compose-credential.sh",
}
controlled = {"dev-stack": "psql", "callout-sessions": "bun", "compose-credential": "docker"}
option_entries = ("dev-stack", "callout-sessions")
marker = "preflight_PRIVATE_marker_761"
safe = f"postgres://tester:{marker}@127.0.0.1:5999/postgres?sslmode=disable"
unsafe = f"postgres://tester:{marker}@remote.invalid:5999/postgres?sslmode=disable"
bash = shutil.which("bash")
python = shutil.which("python3")
if not bash or not python or not shutil.which("jq"):
    raise SystemExit("preflight fixture requires bash, python3 and jq")

pgbin = os.environ.get("PGBIN")
if pgbin:
    libraries = list((Path(pgbin).resolve().parent / "root/usr/lib").glob("*/libpq.so.5"))
    if len(libraries) != 1:
        raise SystemExit("declared PGBIN tree must hold exactly one libpq.so.5")
    library = str(libraries[0].resolve())
    print("libpq: declared PostgreSQL client tree", flush=True)
else:
    if os.environ.get("TEST_SRCDIR"):
        raise SystemExit("sealed preflight test requires declared PGBIN")
    library = ctypes.util.find_library("pq")
    if not library:
        raise SystemExit("local preflight test requires libpq")
    print("libpq: local loader (PGBIN unset; not a sealed run)", flush=True)
ctypes.CDLL(library)

refusals = (
    ("query-host", f"{safe}&host={marker}.invalid", "must name 127.0.0.1"),
    ("empty-service", f"{safe}&service=", "must carry no service"),
    ("empty-sslpassword", f"{safe}&sslpassword=", "sslpassword"),
    ("encoded-sslpassword", f"{safe}&%73slpassword={marker}", "sslpassword"),
    ("remote-host", unsafe, "must name 127.0.0.1"),
    ("hostaddr", f"{safe}&hostaddr=192.0.2.9", "must carry no hostaddr"),
    ("service", f"{safe}&service={marker}", "must carry no service"),
    ("host-list", f"{safe}&host=127.0.0.1,{marker}.invalid", "must name one host"),
)
keyword_string = f"host=127.0.0.1 port=5999 user=tester password={marker} dbname=postgres"
option_origins = ("option", "option-equals")
environment_origins = ("LEGION_TEST_PG_DSN", "DATABASE_URL")
inputs = {"option": "--database-url", "option-equals": "--database-url"} | {name: name for name in environment_origins}
precedence = (
    ("option-overrides-unsafe-environment", ["--database-url", safe], unsafe, None),
    ("last-option-wins", ["--database-url", unsafe, "--database-url=" + safe], safe, None),
    ("empty-last-option-falls-back-to-safe-environment", ["--database-url", unsafe, "--database-url="], safe, None),
    ("empty-last-option-falls-back-to-unsafe-environment", ["--database-url", safe, "--database-url="], unsafe, "LEGION_TEST_PG_DSN"),
    ("safe-environment-does-not-hide-unsafe-option", ["--database-url", unsafe], safe, "option"),
)


def scrubbed(text):
    return text.decode("utf-8", "replace").replace(marker, "<credential>")


with tempfile.TemporaryDirectory(
    prefix="dispatch-credential-preflight.",
    dir=os.environ.get("TEST_TMPDIR") or os.environ.get("TMPDIR"),
) as temporary:
    scratch = Path(temporary).resolve()
    checkout = scratch / "checkout"
    for name in sources:
        target = checkout / name
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy(root / name, target)
    package = checkout / "packages/pi-envoy/node_modules/@nats-io/transport-node/package.json"
    package.parent.mkdir(parents=True)
    package.write_text("{}\n")
    (checkout / "packages/claude-envoy").mkdir(parents=True, exist_ok=True)
    bins = scratch / "bin"
    bins.mkdir()
    adapter = scratch / "python"
    adapter.mkdir()
    (adapter / "sitecustomize.py").write_text('''import ctypes
import ctypes.util
import os

find_library = ctypes.util.find_library
load_library = ctypes.CDLL

def declared_library(name):
    if name == "pq":
        return os.environ["PREFLIGHT_LIBPQ"]
    return find_library(name)

def observed_library(name, *args, **kwargs):
    result = load_library(name, *args, **kwargs)
    if name == os.environ.get("PREFLIGHT_LIBPQ"):
        ambient = any(key in os.environ for key in ("PGHOSTADDR", "PGSERVICE", "PGSERVICEFILE"))
        with open(os.environ["PREFLIGHT_LIBPQ_LOG"], "a") as output:
            output.write("ambient\\n" if ambient else "cleared\\n")
    return result

ctypes.util.find_library = declared_library
ctypes.CDLL = observed_library
''')
    recorder = f"#!{bash}\n" + '''set +x
name=${0##*/}
if [[ $name = docker && $* = "version --format {{.Server.Version}}" ]]; then
  if [[ -v PREFLIGHT_DOCKER_VERSION ]]; then
    printf 'docker version\\n' >>"$PREFLIGHT_OPERATIONS"
    printf '%s\\n' "$PREFLIGHT_DOCKER_VERSION"
    exit 0
  fi
  printf '29.1.0\\n'
  exit 0
fi
if [[ $name = docker && $* = "compose version" ]]; then
  printf 'Docker Compose version v0.0.0-preflight\\n'
  if [[ -v PREFLIGHT_DOCKER_VERSION ]]; then
    printf 'docker compose version\\n' >>"$PREFLIGHT_OPERATIONS"
    exit 79
  fi
  exit 0
fi
printf '%s\\n' "$name" >>"$PREFLIGHT_OPERATIONS"
if [[ $name = docker && ${LEGION_CALL_OWNER:-} = "$PPID" ]]; then
  printf 'bounded-docker\\n' >>"$PREFLIGHT_OPERATIONS"
fi
if [[ -v PGHOSTADDR || -v PGSERVICE || -v PGSERVICEFILE ]]; then
  printf 'ambient-pg\\n' >>"$PREFLIGHT_OPERATIONS"
fi
if [[ $* == *"$PREFLIGHT_MARKER"* ]]; then
  printf 'argv-marker\\n' >>"$PREFLIGHT_OPERATIONS"
fi
exit 79
'''
    for tool in ("psql", "go", "bun", "curl", "docker"):
        path = bins / tool
        path.write_text(recorder)
        path.chmod(0o755)
    os.symlink(python, bins / "python3")
    compose_checkout = scratch / "compose-checkout"
    shutil.copytree(checkout, compose_checkout)
    (compose_checkout / entries["dev-stack"]).write_text(recorder)
    passed = 0
    failed = 0
    sequence = 0

    def run(entry, dsn, *, origin="LEGION_TEST_PG_DSN", tree=None, args=None, fallback=None, docker_version=None):
        global sequence
        sequence += 1
        if tree is None:
            tree = compose_checkout if entry == "compose-credential" else checkout
        case = scratch / f"case-{sequence}"
        case.mkdir()
        (case / "home").mkdir()
        (case / "tmp").mkdir()
        operations = case / "operations"
        library_log = scratch / f"libpq-{sequence}"
        env = {
            "PATH": str(bins) + os.pathsep + os.environ["PATH"],
            "HOME": str(case / "home"),
            "TMPDIR": str(case / "tmp"),
            "PYTHONPATH": str(adapter),
            "PYTHONDONTWRITEBYTECODE": "1",
            "PREFLIGHT_OPERATIONS": str(operations),
            "PREFLIGHT_MARKER": marker,
            "PREFLIGHT_LIBPQ": library,
            "PREFLIGHT_LIBPQ_LOG": str(library_log),
            "NATS_CALLOUT_SESSIONS_EVIDENCE_DIR": str(case / "evidence"),
            "DISPATCH_COMPOSE_CREDENTIAL_EVIDENCE_DIR": str(case / "evidence"),
            "PGHOSTADDR": "192.0.2.1",
            "PGSERVICE": marker,
            "PGSERVICEFILE": str(case / "absent-service-file"),
            "LC_ALL": "C.UTF-8",
        }
        if pgbin:
            env["LD_LIBRARY_PATH"] = str(Path(library).parent)
        if docker_version is not None:
            env["PREFLIGHT_DOCKER_VERSION"] = docker_version
        if args is None:
            args = []
            if origin == "option":
                env["LEGION_TEST_PG_DSN"] = fallback or safe
                args = ["--database-url", dsn]
            elif origin == "option-equals":
                env["LEGION_TEST_PG_DSN"] = fallback or safe
                args = ["--database-url=" + dsn]
            elif origin == "LEGION_TEST_PG_DSN":
                env["LEGION_TEST_PG_DSN"] = dsn
                env["DATABASE_URL"] = fallback or safe
            else:
                env["DATABASE_URL"] = dsn
        else:
            env["LEGION_TEST_PG_DSN"] = fallback or safe
        before = set(case.rglob("*"))
        child = subprocess.Popen(
            [bash, "-x", str(tree / entries[entry]), *args],
            env=env, cwd=tree, stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, start_new_session=True,
        )
        timed_out = False
        try:
            out, err = child.communicate(timeout=20)
        except subprocess.TimeoutExpired:
            timed_out = True
            os.killpg(os.getpgid(child.pid), signal.SIGKILL)
            out, err = child.communicate()
        created = sorted(str(path.relative_to(case)) for path in set(case.rglob("*")) - before)
        observed = operations.read_text().splitlines() if operations.exists() else []
        loads = library_log.read_text().splitlines() if library_log.exists() else []
        trace = [line for line in scrubbed(err).splitlines() if line][-2:]
        return {
            "status": child.returncode, "timed_out": timed_out, "output": out + err,
            "observed": observed, "created": created, "loads": loads, "trace": trace,
        }

    def common(observation, errors):
        if observation["timed_out"]:
            errors.append("the entry did not end in 20 s, so its process tree was killed; last trace: " +
                          " | ".join(observation["trace"])[:300])
        if marker.encode() in observation["output"]:
            errors.append("credential in output")
        if not observation["loads"] or any(load != "cleared" for load in observation["loads"]):
            errors.append("libpq not read with PGHOSTADDR, PGSERVICE and PGSERVICEFILE cleared")
        return errors

    def refusal_errors(observation, reason, origin="LEGION_TEST_PG_DSN"):
        errors = []
        if observation["status"] != 2:
            errors.append(f"exit={observation['status']}, want=2")
        if observation["observed"]:
            errors.append("forbidden=" + ",".join(observation["observed"]))
        if observation["created"]:
            errors.append("created=" + ",".join(observation["created"]))
        refused = [line for line in scrubbed(observation["output"]).splitlines() if reason in line]
        if not refused:
            errors.append("no refusal says " + reason)
        elif not any(inputs[origin] in line for line in refused):
            errors.append("the refusal names no " + inputs[origin])
        if b"ADMIN_URL" in observation["output"]:
            errors.append("the refusal names ADMIN_URL, which no caller sets")
        if b"Traceback" in observation["output"]:
            errors.append("Python traceback")
        return common(observation, errors)

    def control_errors(entry, observation):
        errors = []
        if controlled[entry] not in observation["observed"]:
            errors.append(f"reached {observation['observed']!r}, not {controlled[entry]}; last trace: " +
                          " | ".join(observation["trace"])[:300])
        if entry == "compose-credential" and "bounded-docker" not in observation["observed"]:
            errors.append("the Docker build did not run under the bounded supervisor")
        if "ambient-pg" in observation["observed"]:
            errors.append("PGHOSTADDR, PGSERVICE or PGSERVICEFILE reached the client")
        if "argv-marker" in observation["observed"]:
            errors.append("credential in the client's arguments")
        return common(observation, errors)

    def report(label, errors):
        global passed, failed
        if errors:
            failed += 1
            print("FAIL " + label + ": " + "; ".join(errors), flush=True)
        else:
            passed += 1
            print("PASS " + label, flush=True)

    def remove_guard(text):
        lines = text.splitlines(keepends=True)
        start = next((at for at, line in enumerate(lines) if "require_loopback_" in line), None)
        if start is None:
            return text, 0
        end = start
        while lines[end].rstrip("\n").endswith(("||", "\\")):
            end += 1
        return "".join(lines[:start] + lines[end + 1:]), 1

    if not negative_controls:
        for entry in entries:
            origins = environment_origins
            if entry in option_entries:
                origins = option_origins + environment_origins
            for at, origin in enumerate(origins):
                if origin == "LEGION_TEST_PG_DSN":
                    continue
                name, dsn, reason = refusals[at]
                report(f"{entry} {origin} {name}", refusal_errors(run(entry, dsn, origin=origin), reason, origin))
            for name, dsn, reason in refusals:
                report(f"{entry} LEGION_TEST_PG_DSN {name}", refusal_errors(run(entry, dsn), reason))
            if entry == "dev-stack":
                report(f"{entry} LEGION_TEST_PG_DSN keyword-string",
                       refusal_errors(run(entry, keyword_string), "postgres://<user>@<host>:<port>/<database>"))
            for origin in origins:
                report(f"{entry} {origin} loopback control", control_errors(entry, run(entry, safe, origin=origin)))
            if entry not in option_entries:
                continue
            for label, args, fallback, refused_origin in precedence:
                observation = run(entry, safe, args=args, fallback=fallback)
                if refused_origin is None:
                    report(f"{entry} {label}", control_errors(entry, observation))
                else:
                    report(f"{entry} {label}", refusal_errors(observation, "must name 127.0.0.1", refused_origin))
        whitespace = run("compose-credential", safe, docker_version=" \t ")
        errors = []
        if whitespace["status"] != 2 or b"the Docker daemon did not report its server version" not in whitespace["output"]:
            errors.append(f"exit={whitespace['status']}, expected the server-version refusal")
        if whitespace["observed"] != ["docker version"]:
            errors.append(f"calls={whitespace['observed']!r}, expected only docker version")
        if whitespace["created"] != ["operations"]:
            errors.append(f"created={whitespace['created']!r}, expected only the call log")
        report("compose-credential refuses a whitespace-only Docker server version", common(whitespace, errors))
    else:
        for entry, relative in entries.items():
            for mutation in ("guard-removed", "opt-in-removed"):
                tree = scratch / f"{entry}-{mutation}"
                shutil.copytree(compose_checkout if entry == "compose-credential" else checkout, tree)
                path = tree / relative
                text = path.read_text()
                if mutation == "opt-in-removed":
                    changed = text.replace(" --reject-sslpassword", "")
                    count = text.count(" --reject-sslpassword")
                else:
                    changed, count = remove_guard(text)
                if count != 1:
                    report(f"negative control {entry} {mutation}",
                           [f"the mutation changed {count} guards, not one"])
                    continue
                path.write_text(changed)
                dsn, reason = (unsafe, "must name 127.0.0.1") if mutation == "guard-removed" else (f"{safe}&sslpassword=", "sslpassword")
                observation = run(entry, dsn, tree=tree)
                errors = refusal_errors(observation, reason)
                if errors and controlled[entry] in observation["observed"]:
                    report(f"negative control {entry} {mutation}", [])
                    print(f"  the refusal row detected the forbidden {controlled[entry]}: " + "; ".join(errors), flush=True)
                else:
                    report(f"negative control {entry} {mutation}",
                           [f"the refusal row did not detect the forbidden {controlled[entry]}: " + "; ".join(errors or ["it passed"])])
    print(f"dispatch-credential-preflight: {passed} passed, {failed} failed; wall {time.monotonic() - started:.3f}s", flush=True)
    raise SystemExit(1 if failed else 0)
PY
