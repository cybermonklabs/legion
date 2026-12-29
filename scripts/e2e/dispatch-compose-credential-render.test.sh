#!/usr/bin/env bash
set +x
set -Eeuo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
python3 - "$root" <<'PY'
import ctypes.util
import json
import os
from pathlib import Path
import signal
import subprocess
import shutil
import sys
import tempfile


import atexit as _atexit
import collections as _collections
import re as _re
import time as _time

PROF_DIR = Path(os.environ.get("TEST_TMPDIR") or tempfile.gettempdir()) / "prof-traces"
PROF_DIR.mkdir(parents=True, exist_ok=True)
_PROF_START = _time.monotonic()


def prof_env():
    env_file = PROF_DIR / "bash-env.sh"
    if not env_file.exists():
        env_file.write_text(
            'exec {__prof_fd}>>"' + str(PROF_DIR) + '/trace-$$.log"\n'
            "set -T\n"
            "trap 'printf \"+ %s %s %s %s %s\\n\" \"$EPOCHREALTIME\" \"$BASHPID\" \"${BASH_SOURCE[0]##*/}\" "
            "\"${FUNCNAME[0]:-main}\" \"${BASH_COMMAND:0:120}\" >&$__prof_fd' DEBUG\n"
        )
    return str(env_file)


def _prof_summary():
    line = _re.compile(r"^\+ (\d+\.\d+) (\d+) (\S*) (\S+) ?(.*)$")
    by_word, count_word, by_func = _collections.Counter(), _collections.Counter(), _collections.Counter()
    span_by_script, count_by_script = _collections.Counter(), _collections.Counter()
    for trace in sorted(PROF_DIR.glob("trace-*.log")):
        streams = _collections.defaultdict(list)
        for raw in trace.read_text(errors="replace").splitlines():
            m = line.match(raw)
            if m:
                streams[m.group(2)].append((float(m.group(1)), m.group(3), m.group(4), m.group(5)))
        if not streams:
            continue
        first = next(iter(streams))
        rows = streams[first]
        script = rows[0][1] or "?"
        span_by_script[script] += rows[-1][0] - rows[0][0]
        count_by_script[script] += 1
        if script != "dispatch-compose-credential.sh":
            continue
        for pid, rows in streams.items():
            for (t, _, func, cmd), (t2, _, _, _) in zip(rows, rows[1:]):
                word = _re.sub(r"=.*", "=", cmd.split(" ", 1)[0] if cmd else "?")
                if word in ("python3", "wait", "rm", "env"):
                    word = " ".join(cmd.split(" ", 2)[:2])
                if pid != first:
                    word = "(sub) " + word
                by_word[word] += t2 - t
                count_word[word] += 1
                by_func[func] += t2 - t
    print(f"PROF whole test {_time.monotonic() - _PROF_START:.3f} s", flush=True)
    for script, secs in span_by_script.most_common():
        print(f"PROF script {secs:8.3f} s {count_by_script[script]:5d} x {script}", flush=True)
    for word, secs in by_word.most_common(40):
        print(f"PROF cmd {secs:8.3f} s {count_word[word]:5d} x {word}", flush=True)
    for func, secs in by_func.most_common(20):
        print(f"PROF func {secs:8.3f} s {func}", flush=True)


_atexit.register(_prof_summary)
root = Path(sys.argv[1])
writer = root / "scripts/e2e/lib/dispatch-compose-credential.sh"
compose_file = root / "packages/envoy/deploy/compose/dispatch.compose.yml"
compose_dir = compose_file.parent
failures = 0

MEMORY_UNITS = {"": 1, "b": 1, "k": 1024, "kb": 1024, "m": 1024**2, "mb": 1024**2, "g": 1024**3, "gb": 1024**3}


def check(holds, name):
    global failures
    print(f"{'PASS' if holds else 'FAIL'} {name}", flush=True)
    failures += not holds


def invoke(what, arguments, *, cwd, env, input=None):
    process = subprocess.Popen(
        arguments, cwd=cwd, env=env, start_new_session=True,
        stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
    )
    try:
        stdout, stderr = process.communicate(input, timeout=10)
        status = process.returncode
    except subprocess.TimeoutExpired:
        os.killpg(process.pid, signal.SIGKILL)
        stdout, stderr = process.communicate()
        status = 124
        check(False, f"{what}: timed out after 10 s")
    return subprocess.CompletedProcess(arguments, status, stdout, stderr)


_prof_invoke = invoke


def invoke(what, arguments, **kw):
    began = _time.monotonic()
    answer = _prof_invoke(what, arguments, **kw)
    print(f"PROF invoke {_time.monotonic() - began:8.3f} s {what}", flush=True)
    return answer


def limits_of(service):
    deploy = service.get("deploy") or {}
    declared = (deploy.get("resources") or {}).get("limits") or {}
    cpus = service.get("cpus", declared.get("cpus"))
    memory = service.get("mem_limit", declared.get("memory"))
    return as_cpus(cpus), as_bytes(memory)


def as_cpus(value):
    try:
        return float(value)
    except (TypeError, ValueError):
        return None


def as_bytes(value):
    if isinstance(value, bool) or value is None:
        return None
    if isinstance(value, (int, float)):
        return int(value)
    text = str(value).strip().lower()
    digits = text.rstrip("abgkm")
    unit = text[len(digits):]
    try:
        return int(float(digits) * MEMORY_UNITS[unit])
    except (KeyError, ValueError):
        return None


MANUAL_CLIENT = r'''#!/usr/bin/env bash
set -u
directory=${0%/*}
name=${0##*/}
if [[ $name = docker && $* = "version --format {{.Server.Version}}" ]]; then
  printf '29.1.0\n'
  exit 0
fi
phase=$name
for argument in "$@"; do
  case $argument in
    version | build | config | up | down | logs) phase=$argument && break ;;
  esac
done
case $name:${1-}:${2-} in docker:compose:* | docker:image:rm) ;; docker:*) exit 90 ;; esac
[ -z "${DCC_TRACE-}" ] || printf '%s\n' "$phase" >>"$DCC_TRACE"
case $name:$phase in
  docker:version) [ "$*" = "compose version" ] && exit 0 ;;
  docker:logs | docker:down) exit 0 ;;
  docker:build)
    IFS= read -r -n 1 ready <"$DCC_STACK_READY"
    [ "$ready" = 1 ] && exit 0
    ;;
  docker:config)
    shift
    binary=$(<"$directory/compose-path")
    [ -n "${DCC_CONFIG-}" ] || exec "$binary" "$@"
    "$binary" "$@" >"$DCC_CONFIG" || exit
    cat "$DCC_CONFIG"
    exit
    ;;
  docker:up) exit 73 ;;
  docker:docker) [ "$1" = image ] && exit 0 ;;
  git:git)
    [ "${*:3}" = "rev-parse HEAD" ] && printf '%040d\n' 0 && exit 0
    ;;
  psql:psql)
    while [ "$#" -gt 1 ] && [ "$1" != -c ]; do shift; done
    case ${2-} in
      "create database "*) printf '%s' "${2#create database }" >"$DCC_DATABASE" && exit 0 ;;
      "drop database if exists "*) exit 0 ;;
    esac
    ;;
  curl:curl)
    [ "$*" = "-sf --max-time 10 http://127.0.0.1:18222/connz?auth=true&limit=1024" ] &&
      printf '%s\n' '{"connections":[]}' && exit 0
    ;;
esac
exit 90
'''

MANUAL_STACK = r'''#!/usr/bin/env bash
set -euo pipefail
mkdir -p "$DCC_STACK/logs"
printf '%s\n' synthetic-nats-token >"$DCC_STACK/dispatch-nats-token"
printf '%s\n' synthetic-listener-token >"$DCC_STACK/dispatch-listener-token"
printf '%s\n' 'dev-stack: ready.' \
  '  export NATS_URLS=nats://127.0.0.1:14222' \
  '  export ENVOY_URL=http://127.0.0.1:19020' \
  '  export ENVOY_TOKEN=synthetic-envoy-token' \
  "  export DEV_STACK_DIR=$DCC_STACK" \
  '  export DEV_STACK_CALLOUT=true' \
  '  export DEV_STACK_NATS_MONITOR_URL=http://127.0.0.1:18222' \
  '  Press Ctrl-C to stop every process and drop both databases.'
printf 1 >"$DCC_STACK_READY"
exec sleep 30
'''

READ_DSNS = '''
import importlib.util
import json
import sys
spec = importlib.util.spec_from_file_location("loopback_dsn", sys.argv[1])
guard = importlib.util.module_from_spec(spec)
spec.loader.exec_module(guard)
answers = []
for dsn in json.load(sys.stdin):
    try:
        answers.append(guard.host_and_keywords(dsn, "this test captures a proof URI")[1])
    except guard.Refusal:
        answers.append(None)
json.dump(answers, sys.stdout)
'''


def manual_uri_cases(work, environment, binaries):
    tree = work / "manual-tree"
    for relative in (
        "scripts/e2e/dispatch-compose-credential.sh",
        "scripts/e2e/lib/dispatch-compose-credential.sh",
        "scripts/e2e/lib/docker-call.py",
        "scripts/e2e/lib/docker-call.sh",
        "scripts/e2e/lib/docker-path/docker",
        "scripts/e2e/lib/docker-path/docker-compose",
        "scripts/e2e/lib/loopback-dsn.sh",
        "scripts/e2e/lib/loopback-dsn.py",
        "packages/envoy/scripts/lib/pg-url.sh",
        "packages/envoy/scripts/lib/rig-banner.sh",
        "packages/envoy/deploy/scripts/compose-refusal.sh",
        "packages/envoy/deploy/compose/dispatch.compose.yml",
    ):
        target = tree / relative
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy(root / relative, target)
    (tree / "packages/envoy/scripts/dev-stack.sh").write_text(MANUAL_STACK)
    clients = work / "manual-clients"
    clients.mkdir()
    client = clients / "client"
    client.write_text(MANUAL_CLIENT)
    client.chmod(0o755)
    for name in ("docker", "git", "psql", "go", "curl"):
        (clients / name).symlink_to(client)
    environment = environment | {
        "PATH": str(clients) + os.pathsep + environment["PATH"],
        "TMPDIR": str(work),
        "PYTHONDONTWRITEBYTECODE": "1",
    }
    pgbin = os.environ.get("PGBIN")
    if pgbin:
        libraries = list((Path(pgbin).resolve().parent / "root/usr/lib").glob("*/libpq.so.5"))
        if len(libraries) != 1 or not libraries[0].is_file():
            check(False, "manual entry: PGBIN supplies exactly one declared libpq")
            return
        library = libraries[0].resolve()
        adapter = work / "libpq-adapter"
        adapter.mkdir()
        (adapter / "sitecustomize.py").write_text(
            "import ctypes.util, os\n"
            "_find_library = ctypes.util.find_library\n"
            "def _declared_library(name):\n"
            "    return os.environ['DCC_LIBPQ'] if name == 'pq' else _find_library(name)\n"
            "ctypes.util.find_library = _declared_library\n"
        )
        environment |= {
            "DCC_LIBPQ": str(library),
            "PYTHONPATH": os.pathsep.join(
                path for path in (str(adapter), os.environ.get("PYTHONPATH", "")) if path
            ),
            "LD_LIBRARY_PATH": str(library.parent),
        }
    elif os.environ.get("TEST_SRCDIR") or ctypes.util.find_library("pq") is None:
        check(False, "manual entry: the real libpq parser is required")
        return
    cases = (
        ("plain", "postgres://synthetic:plain@127.0.0.1:15432/base?connect_timeout=3"),
        ("literal-plus", "postgres://synthetic@127.0.0.1:15432/base?password=p+word&options=-c+work_mem%3D4MB"),
        ("encoded-spaces", "postgres://synthetic@127.0.0.1:15432/base?password=p%20word&options=-c%20work_mem%3D4MB&fallback_application_name=old%20name"),
        ("userinfo-spaces", "postgres://u%20ser:p%20word@127.0.0.1:15432/base?connect_timeout=3"),
        ("encoded-bytes", "postgres://synthetic@127.0.0.1:15432/base?password=p%FFword&options=-c%20custom.fixture%3D%FF"),
        ("raw-hash-user", "postgres://u#ser:plain@127.0.0.1:15432/base?connect_timeout=3"),
        ("raw-hash-password", "postgres://synthetic:p#word@127.0.0.1:15432/base?connect_timeout=3"),
        ("raw-question-userinfo", "postgres://u?ser:p?word@127.0.0.1:15432/base?connect_timeout=3"),
        ("query-overrides", "postgres://synthetic:plain@127.0.0.1:15432/base?user=other&password=other&dbname=other&application_name=old"),
        ("encoded-override-keys", "postgres://synthetic:plain@127.0.0.1:15432/base?%64bname=first&dbname=last&%61pplication_name=first&application_name=last"),
    )
    captured = []
    names = {name for name, _ in cases}
    planned = {"2.12.2": {"encoded-spaces", "encoded-bytes"}, "2.40.3": names}
    for version, binary in binaries:
        (clients / "compose-path").write_text(binary)
        for name, original in cases:
            if name not in planned[version]:
                continue
            label = f"Compose {version} manual {name}"
            case = work / f"manual-{version}-{name}"
            case.mkdir()
            config = case / "config.json"
            created = case / "database"
            trace = case / "client-trace"
            evidence = case / "evidence"
            ready = case / "stack-ready"
            os.mkfifo(ready)
            result = invoke(
                label,
                ["bash", str(tree / "scripts/e2e/dispatch-compose-credential.sh")],
                cwd=work,
                env=environment | {
                    "LEGION_TEST_PG_DSN": original,
                    "DISPATCH_COMPOSE_CREDENTIAL_EVIDENCE_DIR": str(evidence),
                    "DCC_CONFIG": str(config),
                    "DCC_DATABASE": str(created),
                    "DCC_STACK": str(case / "stack"),
                    "DCC_STACK_READY": str(ready),
                    "DCC_TRACE": str(trace),
                    "BASH_ENV": prof_env(),
                },
            )
            phases = trace.read_text().splitlines() if trace.is_file() else []
            try:
                service = json.loads(config.read_bytes())["services"]["dispatch"]
                emitted = service["environment"]["DATABASE_URL"].replace("$$", "$")
            except (AttributeError, KeyError, OSError, TypeError, ValueError):
                emitted = None
            reached = result.returncode == 2 and "up" in phases and created.is_file() and emitted is not None
            reasons = [
                reason for reason in (
                    "libpq", "unbound variable", "No such file or directory",
                    "not on PATH", "cannot run", "Traceback", "refused a Postgres URL",
                ) if reason.encode() in result.stdout + result.stderr
            ]
            stack_log = evidence / "dev-stack.log"
            stack = stack_log.read_text(errors="replace").splitlines()[-3:] if stack_log.is_file() else []
            detail = "" if reached else (
                f" (exit {result.returncode}, clients {','.join(phases) or 'none'}, "
                f"config {'unreadable' if emitted is None else 'read'}, "
                f"diagnostics {','.join(reasons) or 'withheld'}, stand-in stack log ends {stack})"
            )
            check(reached, f"{label}: whole entry reaches Compose up without a daemon{detail}")
            if not reached:
                continue
            for start in ("set", "unset"):
                passed = f"PASS render-{start} (".encode()
                check(
                    any(line.startswith(passed) for line in result.stdout.splitlines()),
                    f"{label}: the entry's own render with the token directory {start} holds",
                )
            check(limits_of(service) == (2.0, 2147483648), f"{label}: the entry's Dispatch gets 2 CPUs and 2147483648 bytes")
            captured.append((label, original, emitted, created.read_text()))
    check(bool(captured), "manual entry: at least one URI was captured from actual Compose")
    if not captured:
        return
    result = invoke(
        "manual entry: the libpq reader",
        [sys.executable, "-B", "-c", READ_DSNS, str(tree / "scripts/e2e/lib/loopback-dsn.py")],
        cwd=work,
        env=environment,
        input=json.dumps([dsn for _, original, emitted, _ in captured for dsn in (original, emitted)]).encode(),
    )
    check(result.returncode == 0, "manual entry: libpq reads original and emitted URI fixtures")
    if result.returncode:
        return
    answers = json.loads(result.stdout)
    for index, (label, original, emitted, database) in enumerate(captured):
        before, after = answers[index * 2:index * 2 + 2]
        check(emitted.startswith(("postgres://", "postgresql://")), f"{label}: DATABASE_URL stays a URI")
        check("$NAME-${NAME}-$$" in emitted, f"{label}: URI carries literal dollar marker bytes")
        check(before is not None and after is not None, f"{label}: both URIs pass libpq validation")
        if before is None or after is None:
            continue
        for keyword in ("host", "port", "user", "password"):
            check(before.get(keyword) == after.get(keyword), f"{label}: libpq {keyword} is unchanged")
        unrelated = lambda read: {key: value for key, value in read.items() if key not in ("dbname", "application_name")}
        check(unrelated(before) == unrelated(after), f"{label}: every unrelated libpq option is unchanged")
        check(after.get("dbname") == database, f"{label}: libpq selects the created database")
        marker = "dcc-" + database.removeprefix("dcc_") + "-$NAME-${NAME}-$$"
        check(after.get("application_name") == marker, f"{label}: libpq reads the exact dollar marker")
    trace = work / "manual-remote-trace"
    result = invoke(
        "manual entry: a remote host",
        ["bash", str(tree / "scripts/e2e/dispatch-compose-credential.sh")],
        cwd=work,
        env=environment | {
            "LEGION_TEST_PG_DSN": "postgres://synthetic:private-canary@remote.invalid/base",
            "DCC_TRACE": str(trace),
            "BASH_ENV": prof_env(),
        },
    )
    check(
        result.returncode == 2 and b"LEGION_TEST_PG_DSN or DATABASE_URL: must name 127.0.0.1" in result.stderr,
        "manual entry: a remote host is refused",
    )
    check(not trace.exists(), "manual entry: that refusal comes before any client")
    check(b"private-canary" not in result.stdout + result.stderr, "manual entry: the refusal prints no password")


_prof_manual = manual_uri_cases


def manual_uri_cases(*args):
    began = _time.monotonic()
    print(f"PROF before manual {began - _PROF_START:8.3f} s", flush=True)
    _prof_manual(*args)
    print(f"PROF manual {_time.monotonic() - began:8.3f} s", flush=True)


with tempfile.TemporaryDirectory(
    prefix="dispatch-credential-render-", dir=os.environ.get("TEST_TMPDIR") or os.environ.get("TMPDIR")
) as directory:
    work = Path(directory).resolve()
    env_file = work / "compose.env"
    limits_file = work / "limits.compose.yml"
    environment = {
        "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
        "HOME": str(work),
        "DOCKER_CONFIG": str(work / "docker-config"),
        "DOCKER_HOST": "unix:///dev/null",
        "NAME": "POISON_NAME_FROM_ENVIRONMENT",
        "OTHER": "POISON_OTHER_FROM_ENVIRONMENT",
    }
    settings = environment | {
        "image_tag": "credential-render-test",
        "agent_token": "synthetic-agent-token",
        "listen_host": "127.54.32.10",
        "port": "18766",
        "NATS_URLS": "nats://127.0.0.1:14222",
        "ENVOY_URL": "http://127.0.0.1:19020",
        "ENVOY_TOKEN": "synthetic-listener-token",
        "listener_token_file": "credential-render-listener-token",
        "nats_token_dir": "credential-render-nats-token",
    }
    rows = (
        ("dollar-name", "postgres://dispatch@127.0.0.1:15432/dispatch?application_name=$NAME"),
        ("braced-name", "postgres://dispatch@127.0.0.1:15432/dispatch?application_name=${NAME}"),
        ("consecutive-dollars", "postgres://dispatch@127.0.0.1:15432/dispatch?application_name=$$NAME$$${OTHER}$$$$"),
        ("trailing-dollar", "postgres://dispatch@127.0.0.1:15432/dispatch?application_name=credential$"),
    )
    binaries = []
    for version, variable in (
        ("2.12.2", "DOCKER_COMPOSE_2_12_2"),
        ("2.40.3", "DOCKER_COMPOSE_2_40_3"),
    ):
        binary = os.environ.get(variable, "")
        if not binary or not Path(binary).is_absolute() or not os.access(binary, os.X_OK):
            check(False, f"Compose {version}: {variable} must name its pinned executable")
            continue
        result = invoke(f"Compose {version}: version", [binary, "version", "--short"], cwd=work, env=environment)
        valid = result.returncode == 0 and result.stdout.strip() == version.encode()
        check(valid, f"Compose {version}: pinned version")
        if valid:
            binaries.append((version, binary))

    for index, (row, database_url) in enumerate(rows):
        result = invoke(
            f"{row}: shared proof writers",
            [
                "bash", "-c",
                'set +x; set -euo pipefail; source "$1"; '
                'dispatch_credential_write_env "$2"; dispatch_credential_write_limits "$3"',
                "credential-render-writer", str(writer), str(env_file), str(limits_file),
            ],
            cwd=work,
            env=settings | {"database_url": database_url},
        )
        if result.returncode:
            check(False, f"{row}: shared proof writers (exit {result.returncode})")
            continue
        locations = [("base-directory", compose_dir)]
        if index == 0:
            locations.append(("different-directory", work))
        for version, binary in binaries:
            for location, cwd in locations:
                label = f"Compose {version} {location} {row}"
                result = invoke(
                    label,
                    [
                        binary, "--project-name", "credential-render-test", "--env-file", str(env_file),
                        "-f", str(compose_file), "-f", str(limits_file), "config", "--format", "json",
                    ],
                    cwd=cwd,
                    env=environment,
                )
                if result.returncode:
                    check(False, f"{label}: config (exit {result.returncode}, diagnostics withheld)")
                    continue
                try:
                    service = json.loads(result.stdout)["services"]["dispatch"]
                    effective = service["environment"]["DATABASE_URL"].replace("$$", "$")
                    binds = {volume["target"]: volume for volume in service["volumes"]}
                except (AttributeError, KeyError, TypeError, ValueError):
                    check(False, f"{label}: resolved service shape (values withheld)")
                    continue
                check(effective.encode() == database_url.encode(), f"{label}: DATABASE_URL bytes")
                cpus, memory = limits_of(service)
                check(cpus == 2.0, f"{label}: 2 CPUs")
                check(memory == 2147483648, f"{label}: 2147483648 memory bytes")
                check(
                    binds["/run/dispatch-nats"]["source"] == str(compose_dir / settings["nats_token_dir"])
                    and binds["/run/envoy-listener/token"]["source"] == str(compose_dir / settings["listener_token_file"]),
                    f"{label}: relative inputs resolve from the base compose directory",
                )
                check(
                    service["environment"]["DISPATCH_LISTEN_HOST"] == settings["listen_host"]
                    and service["environment"]["DISPATCH_SERVER_URL"]
                    == f"http://{settings['listen_host']}:{settings['port']}",
                    f"{label}: the listen host and the server URL it is reached at",
                )

    result = invoke(
        "the writer given a directory",
        [
            "bash", "-c", 'set +x; set -euo pipefail; source "$1"; dispatch_credential_write_env "$2"',
            "credential-render-wrong-output", str(writer), str(work),
        ],
        cwd=work,
        env=settings | {"database_url": rows[0][1]},
    )
    check(result.returncode != 0 and b"Is a directory" in result.stderr, "the writer refuses a directory as its output file")
    check(rows[0][1].encode() not in result.stdout + result.stderr, "that refusal prints no DATABASE_URL")

    result = invoke(
        "the writer given no database URL",
        [
            "bash", "-c", 'set +x; set -euo pipefail; source "$1"; unset database_url; dispatch_credential_write_env "$2"',
            "credential-render-unset", str(writer), str(env_file),
        ],
        cwd=work,
        env={name: value for name, value in settings.items() if name != "database_url"},
    )
    check(result.returncode != 0, "the writer refuses a setting it has not been given")
    check(b"database_url" in result.stderr, "that refusal names the setting")

    manual_uri_cases(work, environment, binaries)

sys.exit(1 if failures else 0)
PY
