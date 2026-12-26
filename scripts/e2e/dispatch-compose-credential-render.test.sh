#!/usr/bin/env bash
set +x
set -Eeuo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
python3 - "$root" <<'PY'
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile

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


def invoke(arguments, *, cwd, env):
    return subprocess.run(arguments, cwd=cwd, env=env, capture_output=True, check=False)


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
        result = invoke([binary, "version", "--short"], cwd=work, env=environment)
        valid = result.returncode == 0 and result.stdout.strip() == version.encode()
        check(valid, f"Compose {version}: pinned version")
        if valid:
            binaries.append((version, binary))

    for row, database_url in rows:
        result = invoke(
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
        for version, binary in binaries:
            for location, cwd in (("base-directory", compose_dir), ("different-directory", work)):
                label = f"Compose {version} {location} {row}"
                result = invoke(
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
        [
            "bash", "-c", 'set +x; set -euo pipefail; source "$1"; dispatch_credential_write_env "$2"',
            "credential-render-wrong-output", str(writer), str(work),
        ],
        cwd=work,
        env=settings | {"database_url": rows[0][1]},
    )
    check(result.returncode != 0, "the writer refuses a directory as its output file")
    check(rows[0][1].encode() not in result.stdout + result.stderr, "that refusal prints no DATABASE_URL")

    result = invoke(
        [
            "bash", "-c", 'set +x; set -euo pipefail; source "$1"; unset database_url; dispatch_credential_write_env "$2"',
            "credential-render-unset", str(writer), str(env_file),
        ],
        cwd=work,
        env={name: value for name, value in settings.items() if name != "database_url"},
    )
    check(result.returncode != 0, "the writer refuses a setting it has not been given")
    check(b"database_url" in result.stderr, "that refusal names the setting")

sys.exit(1 if failures else 0)
PY
