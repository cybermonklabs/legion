# The spike's two system captures that need source inputs beyond the worker image. This is not
# the later external-test runtime: it captures the Prometheus alert and rule shapes and the
# approved baseline image's file list and two /metrics endpoints. No default Prometheus pin or
# baseline image tag lives here. `spike.sh stage -descriptor FILE [-ci-tools FILE]` stages the
# descriptor and any canonical pin source; the outer archive's generation and SHA-256 identify
# all those bytes. Invoke only in the external Job: python3 systems.py <descriptor> <source root>.
#
# Descriptor schema (all env is public fixture data, never credentials). "prometheus" takes one
# of two identity sources:
#   the canonical promtool row, once that row exists:
#     {"source_commit":"<full sha>","ci_tools_file":"inputs/ci-tools.yaml",
#      "ci_tools_sha256":"<sha256 of that exact source file>"}
#   or, for this spike alone, the archive identity its architect accepted as a staged input:
#     {"spike_archive":{"version":"<x.y.z>","url":"<the release's linux-amd64 tar.gz>",
#      "sha256":"<64 hex>","decision":"<where the acceptance is recorded>"}}
#   Only this helper reads a spike_archive identity; no harness code does. Each capture records
#   its identity in prometheus/identity.json, so a later canonical row can be compared with it
#   and the shapes captured again if the two differ.
# {"schema":1,
#  "prometheus":{...one of the two above...},
#  "baseline":{"source_commit":"<approved full baseline sha>","image":"<image>@sha256:<digest>",
#              "programs":[{"name":"listener","argv":["${IMAGE_ROOT}/usr/local/bin/envoy-listener"],"env":{},
#                           "ready_url":"http://127.0.0.1:<port>/readyz",
#                           "metrics_url":"http://127.0.0.1:<metrics port>/metrics"},
#                          {"name":"dispatch","argv":["${IMAGE_ROOT}/usr/local/bin/envoy-dispatch"],
#                           "env":{},"ready_url":"http://127.0.0.1:<port>/healthz",
#                           "metrics_url":"http://127.0.0.1:<port>/metrics"}]}}
# The substitutions in argv/env: ${IMAGE_ROOT}, ${RUN_DIR}, ${LISTENER_NATS_URLS},
# ${DISPATCH_NATS_URLS}, ${PG_DSN}, ${PG_BIN}, ${PG_SOCKET}. Runtime-only credentials are
# ${LISTENER_API_TOKEN} and ${DISPATCH_AGENT_TOKEN}: put those placeholders in env, never token
# values in the descriptor or Job. They are generated inside the Job and withheld from metadata.
# Both baseline programs start without arguments and Dispatch migrates its own fresh database.
# Every command, non-secret environment value, output, binary hash and process exit is retained.
# Missing source inputs or a missing promtool row remain explicit failures in systems/result.json;
# independent NATS captures still run.
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import signal
import subprocess
import sys
import tarfile
import time
import urllib.error
import urllib.request
from datetime import datetime, timezone

CAP = Path("/work/capture")
WORK = Path("/work/systems")
MANIFEST = CAP / "manifest-systems.jsonl"
BASELINE = "9c715778818bddbafebc9b15e6ab5b11b8e246d4"
RUNTIME_SECRETS = []


def now():
    return datetime.now(timezone.utc).isoformat()


def sha(data):
    return hashlib.sha256(data).hexdigest()


def record(path, command, start, code, env=None):
    path = Path(path)
    data = path.read_bytes() if path.is_file() else b""
    row = {"path": str(path.relative_to(CAP)), "container": "driver", "command": command,
           "started_at": start, "ended_at": now(), "exit": code, "bytes": len(data), "sha256": sha(data)}
    if env:
        row["fixture_env"] = {k: "<runtime-only>" if any(secret in v for secret in RUNTIME_SECRETS) else v for k, v in env.items()}
    with MANIFEST.open("a") as f:
        f.write(json.dumps(row) + "\n")


def command(argv, rel, env=None, timeout=180):
    target = CAP / rel
    target.parent.mkdir(parents=True, exist_ok=True)
    started, code = now(), None
    try:
        with target.open("wb") as out, Path(str(target) + ".stderr").open("wb") as err:
            p = subprocess.run(argv, stdout=out, stderr=err, env=dict(os.environ, **(env or {})), timeout=timeout, check=False)
            code = p.returncode
    finally:
        record(target, argv, started, code, env)
    if code:
        raise RuntimeError("command failed; see " + rel)
    return target


def fetch(url, rel):
    target = CAP / rel
    target.parent.mkdir(parents=True, exist_ok=True)
    start = now()
    with urllib.request.urlopen(url, timeout=30) as response:
        target.write_bytes(response.read())
    record(target, ["HTTP GET", url], start, 0)
    return target


def wait_http(url, process, rel, expected_json=None, timeout=90):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if process.poll() is not None:
            raise RuntimeError("process exited before HTTP readiness")
        started = now()
        try:
            response = urllib.request.urlopen(url, timeout=2)
        except urllib.error.HTTPError as exc:
            response = exc
        except (urllib.error.URLError, TimeoutError):
            time.sleep(0.2)
            continue
        with response as r:
            target = CAP / rel
            target.parent.mkdir(parents=True, exist_ok=True)
            body = r.read()
            target.write_bytes(body)
            Path(str(target) + ".status").write_text(str(r.status) + "\n")
            record(target, ["HTTP GET", url], started, 0)
            matches = True
            if expected_json:
                try:
                    answer = json.loads(body)
                    matches = isinstance(answer, dict) and all(answer.get(k) == v for k, v in expected_json.items())
                except ValueError:
                    matches = False
            if r.status == 200 and matches:
                return
        time.sleep(0.2)
    raise RuntimeError("HTTP readiness deadline passed")


def start(argv, rel, env=None):
    target = CAP / rel
    target.parent.mkdir(parents=True, exist_ok=True)
    out = target.open("wb")
    err = Path(str(target) + ".stderr").open("wb")
    try:
        process = subprocess.Popen(argv, stdout=out, stderr=err, env=dict(os.environ, **(env or {})), start_new_session=True)
    except BaseException:
        out.close()
        err.close()
        raise
    return process, target, argv, now(), out, err, env


def stop(child):
    process, target, argv, started, out, err, env = child
    if process.poll() is None:
        os.killpg(process.pid, signal.SIGTERM)
    try:
        code = process.wait(timeout=20)
    except subprocess.TimeoutExpired:
        os.killpg(process.pid, signal.SIGKILL)
        code = process.wait()
    out.close()
    err.close()
    record(target, argv, started, code, env)
    exit_path = Path(str(target) + ".exit.json")
    exit_path.write_text(json.dumps({"pid": process.pid, "exit": code, "eof": True, "started_at": started, "ended_at": now()}) + "\n")


# prometheus_identity answers the release archive's version, URL and SHA-256 from the descriptor's
# one identity source, and writes where it came from to prometheus/identity.json.
def prometheus_identity(entry, source):
    (CAP / "prometheus").mkdir(parents=True, exist_ok=True)
    if ("spike_archive" in entry) == ("ci_tools_file" in entry):
        raise ValueError("the prometheus descriptor needs exactly one of ci_tools_file and spike_archive")
    if "spike_archive" in entry:
        archive = entry["spike_archive"]
        version, url, digest, decision = archive["version"], archive["url"], archive["sha256"], archive["decision"]
        if not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", version):
            raise ValueError("spike_archive.version is no release version")
        if url != "https://github.com/prometheus/prometheus/releases/download/v" + version + "/prometheus-" + version + ".linux-amd64.tar.gz":
            raise ValueError("spike_archive.url is not that version's linux-amd64 release archive")
        if not re.fullmatch("[0-9a-f]{64}", digest) or not decision.strip():
            raise ValueError("spike_archive needs a 64-hex sha256 and the decision that accepted it")
        identity = {"identity_source": "spike_archive", "version": version, "url": url, "sha256": digest,
                    "decision": decision, "canonical_promtool_row": None,
                    "note": "spike-only staged identity; compare with the canonical promtool row once it exists and capture again if it differs"}
    else:
        if not re.fullmatch("[0-9a-f]{40}", entry["source_commit"]):
            raise ValueError("Prometheus source_commit must be a full commit")
        pin = (source / entry["ci_tools_file"]).resolve()
        if not pin.is_relative_to(source.resolve()) or sha(pin.read_bytes()) != entry["ci_tools_sha256"]:
            raise ValueError("canonical ci-tools source hash differs or path leaves staged source")
        (CAP / "prometheus/ci-tools-source.yaml").write_bytes(pin.read_bytes())
        # The canonical row is the only lookup of this source: no fallback pin.
        row_file = command(["yq", "-o=json", '.tools[] | select(.name == "promtool")', str(pin)], "prometheus/pin-row.json")
        if not row_file.read_text().strip():
            raise ValueError("canonical ci-tools source has no promtool row; no fallback pin is permitted")
        row = json.loads(row_file.read_text())
        if not re.fullmatch("[0-9a-f]{64}", row["digest"]):
            raise ValueError("promtool row has no whole archive digest")
        identity = {"identity_source": "canonical_promtool_row", "version": row.get("version"), "url": row["primary"],
                    "sha256": row["digest"], "source_commit": entry["source_commit"], "ci_tools_sha256": entry["ci_tools_sha256"]}
    (CAP / "prometheus/identity.json").write_text(json.dumps(identity, indent=2) + "\n")
    return identity


def prometheus(desc, source):
    identity = prometheus_identity(desc["prometheus"], source)
    root = WORK / "prometheus"
    root.mkdir(parents=True, exist_ok=True)
    archive = root / "release.tgz"
    started = now()
    hasher = hashlib.sha256()
    size = 0
    with urllib.request.urlopen(identity["url"], timeout=60) as response, archive.open("wb") as out:
        while True:
            chunk = response.read(1024 * 1024)
            if not chunk:
                break
            out.write(chunk)
            hasher.update(chunk)
            size += len(chunk)
    # The bytes are checked before anything of the archive is unpacked or run.
    got = hasher.hexdigest()
    identity["downloaded_sha256"] = got
    identity["downloaded_bytes"] = size
    identity_path = CAP / "prometheus/identity.json"
    identity_path.write_text(json.dumps(identity, indent=2) + "\n")
    record(identity_path, ["HTTP GET", identity["url"]], started, 0)
    if got != identity["sha256"]:
        raise ValueError("the Prometheus release archive's SHA-256 differs from its staged identity")
    with tarfile.open(archive) as tar:
        tar.extractall(root, filter="data")
    archive.unlink()
    executables = list(root.glob("*/prometheus"))
    if len(executables) != 1:
        raise ValueError("the release did not contain exactly one prometheus executable")
    rules = root / "rules.yml"
    rules.write_text('groups:\n- name: spike\n  interval: 1s\n  rules:\n  - alert: SpikeInactive\n    expr: vector(0) > 1\n  - alert: SpikePending\n    expr: vector(1)\n    for: 1h\n  - alert: SpikeFiring\n    expr: vector(1)\n    for: 0s\n')
    config = root / "prometheus.yml"
    config.write_text('global:\n  scrape_interval: 1s\n  evaluation_interval: 1s\nrule_files: ["' + str(rules) + '"]\nscrape_configs:\n- job_name: self\n  static_configs:\n  - targets: ["127.0.0.1:19090"]\n')
    command([str(executables[0]), "--version"], "prometheus/version.txt")
    child = start([str(executables[0]), "--config.file=" + str(config), "--storage.tsdb.path=" + str(root / "data"),
                   "--web.listen-address=127.0.0.1:19090"], "prometheus/server.log")
    try:
        wait_http("http://127.0.0.1:19090/-/ready", child[0], "prometheus/ready.txt")
        deadline = time.monotonic() + 30
        while True:
            alerts = fetch("http://127.0.0.1:19090/api/v1/alerts", "prometheus/alerts.json")
            rules_json = fetch("http://127.0.0.1:19090/api/v1/rules", "prometheus/rules.json")
            targets_json = fetch("http://127.0.0.1:19090/api/v1/targets", "prometheus/targets.json")
            # /api/v1/alerts lists active alerts alone (pending and firing); /api/v1/rules gives
            # every rule's state, the inactive one among them; /api/v1/targets holds the active
            # scrape target once discovered and scraped. All three answers are kept unchanged.
            states = {a["labels"]["alertname"]: a["state"] for a in json.loads(alerts.read_text())["data"]["alerts"]}
            rule_states = {r.get("name"): r.get("state") for g in json.loads(rules_json.read_text())["data"]["groups"] for r in g["rules"]}
            active_targets = json.loads(targets_json.read_text()).get("data", {}).get("activeTargets") or []
            target_up = any(
                isinstance(t, dict)
                and t.get("health") == "up"
                and isinstance(t.get("lastScrape"), str)
                and bool(t["lastScrape"].strip())
                and not t["lastScrape"].startswith("0001-01-01")
                for t in active_targets
            )
            if (states.get("SpikePending") == "pending" and states.get("SpikeFiring") == "firing" and "SpikeInactive" not in states
                    and rule_states == {"SpikeInactive": "inactive", "SpikePending": "pending", "SpikeFiring": "firing"}
                    and target_up):
                break
            if time.monotonic() >= deadline:
                raise RuntimeError("Prometheus pending/firing alerts, inactive/pending/firing rules and up scrape target not observed")
            time.sleep(1)
    finally:
        stop(child)


def baseline(desc, source):
    entry = desc["baseline"]
    if entry["source_commit"] != BASELINE:
        raise ValueError("baseline descriptor is not the approved full baseline commit")
    if not re.fullmatch(r"[^\s]+@sha256:[0-9a-f]{64}", entry["image"]):
        raise ValueError("baseline image must be pinned by digest")
    programs = entry["programs"]
    if sorted(p["name"] for p in programs) != ["dispatch", "listener"]:
        raise ValueError("baseline programs must name listener and dispatch exactly once")
    root = WORK / "baseline"
    root.mkdir(parents=True, exist_ok=True)
    image_tar = root / "image.tar"
    # The caller built pinned crane in the main driver, not an init container.
    command(["/work/bin/crane", "export", entry["image"], str(image_tar)], "baseline/image-export.txt", timeout=300)
    config_file = command(["/work/bin/crane", "config", entry["image"]], "baseline/image-config.json")
    image_labels = json.loads(config_file.read_text()).get("config", {}).get("Labels") or {}
    command(["tar", "-tf", str(image_tar)], "baseline/image-files.txt")
    image_root = root / "image"
    with tarfile.open(image_tar) as tar:
        tar.extractall(image_root, filter="tar")
    pg_bins = sorted(Path("/usr/lib/postgresql").glob("*/bin/pg_ctl"))
    if not pg_bins:
        raise RuntimeError("no Postgres in the worker image")
    pg_bin, pg_dir = pg_bins[-1].parent, root / "postgres"
    pg_dir.mkdir()
    def local_nats_urls(user, secret):
        auth = user + ":" + secret + "@"
        return ",".join("nats://" + auth + "127.0.0.1:" + str(p) for p in (14220, 14221, 14222))
    values = {"IMAGE_ROOT": str(image_root), "RUN_DIR": str(root),
              "LISTENER_NATS_URLS": local_nats_urls("capture-baseline-listener", "test"),
              "DISPATCH_NATS_URLS": local_nats_urls("capture-baseline-dispatch", "test"),
              "PG_BIN": str(pg_bin), "PG_SOCKET": str(pg_dir),
              "PG_DSN": "postgres://postgres@localhost:55433/postgres?host=" + str(pg_dir) + "&sslmode=disable"}
    values["LISTENER_API_TOKEN"] = secrets.token_urlsafe(32)
    values["DISPATCH_AGENT_TOKEN"] = secrets.token_urlsafe(32)
    RUNTIME_SECRETS.extend((values["LISTENER_API_TOKEN"], values["DISPATCH_AGENT_TOKEN"]))
    expand = lambda s: re.sub(r"\$\{([A-Z_]+)\}", lambda m: values[m[1]], s)
    children = []
    try:
        command([str(pg_bin / "initdb"), "-D", str(pg_dir / "data"), "-U", "postgres", "--auth=trust", "--no-sync"], "baseline/postgres-init.txt")
        command([str(pg_bin / "pg_ctl"), "-D", str(pg_dir / "data"), "-l", str(root / "postgres.log"),
                 "-o", "-k " + str(pg_dir) + " -c listen_addresses= -p 55433", "-w", "start"], "baseline/postgres-start.txt")
        command([str(pg_bin / "psql"), "-h", str(pg_dir), "-p", "55433", "-U", "postgres", "-v", "ON_ERROR_STOP=1", "-c", "CREATE EXTENSION vector"], "baseline/vector.txt")
        binary_hashes = {}
        health_commits = {}
        for program in programs:
            argv = [expand(a) for a in program["argv"]]
            if len(argv) != 1:
                raise ValueError("the approved baseline listener and Dispatch both start with no arguments")
            executable = Path(argv[0]).resolve()
            if not executable.is_relative_to(image_root.resolve()):
                raise ValueError("baseline program executable is not from the exported image")
            binary_hashes[program["name"]] = sha(executable.read_bytes())
            name = program["name"]
            home, tmp = root / ("home-" + name), root / ("tmp-" + name)
            home.mkdir()
            tmp.mkdir()
            env = {k: expand(v) for k, v in program.get("env", {}).items()}
            env.update(HOME=str(home), TMPDIR=str(tmp))
            if name == "dispatch":
                env["DISPATCH_WEB_DIST"] = str(image_root / "srv/dispatch-web")
            child = start(argv, "baseline/" + name + ".log", env)
            children.append(child)
            required = {"status": "serving"} if name == "listener" else {"ok": True, "nats": True}
            wait_http(program["ready_url"], child[0], "baseline/" + name + "-ready.json", required)
            health_url = program.get("health_url", program["ready_url"].rsplit("/", 1)[0] + "/healthz")
            health_required = {"status": "healthy"} if name == "listener" else {"ok": True, "nats": True}
            wait_http(health_url, child[0], "baseline/" + name + "-health.json", health_required)
            health_commits[name] = json.loads((CAP / ("baseline/" + name + "-health.json")).read_text()).get("commit")
            metrics = fetch(program["metrics_url"], "baseline/" + name + ".prom")
            if not metrics.read_bytes().strip():
                raise RuntimeError("baseline metrics endpoint answered an empty body")
        (CAP / "baseline/binaries.json").write_text(json.dumps(binary_hashes) + "\n")
        command([str(pg_bin / "psql"), "-h", str(pg_dir), "-p", "55433", "-U", "postgres", "-v", "ON_ERROR_STOP=1",
                 "-c", "SELECT extname, extversion FROM pg_extension ORDER BY extname"], "baseline/extensions-after-migration.txt")
        revision = {"source_commit": BASELINE, "image_label": image_labels.get("org.opencontainers.image.revision"),
                    "health_commits": health_commits}
        (CAP / "baseline/revision.json").write_text(json.dumps(revision) + "\n")
        def matches_revision(value):
            return isinstance(value, str) and re.fullmatch("[0-9a-f]{8,40}", value) and BASELINE.startswith(value)
        if not matches_revision(health_commits.get("dispatch")):
            raise ValueError("baseline Dispatch health commit differs or is missing; see baseline/revision.json")
        if revision["image_label"] is not None and not matches_revision(revision["image_label"]):
            raise ValueError("baseline image revision label differs; see baseline/revision.json")
    finally:
        for child in reversed(children):
            stop(child)
        command([str(pg_bin / "pg_ctl"), "-D", str(pg_dir / "data"), "-w", "stop"], "baseline/postgres-stop.txt")


def main():
    WORK.mkdir(parents=True, exist_ok=True)
    source, path = Path(sys.argv[2]), Path(sys.argv[1])
    results = {}
    try:
        data = path.read_bytes()
        desc = json.loads(data)
        if desc["schema"] != 1:
            raise ValueError("unknown descriptor schema")
        (CAP / "systems").mkdir(parents=True, exist_ok=True)
        (CAP / "systems/descriptor.json").write_bytes(data)
        (CAP / "systems/descriptor.sha256").write_text(sha(data) + "\n")
    except (OSError, ValueError, KeyError) as exc:
        desc = {}
        results["descriptor"] = {"ok": False, "error": str(exc)}
    for name, capture in (("prometheus", prometheus), ("baseline", baseline)):
        try:
            if name not in desc:
                raise ValueError("missing staged " + name + " capture descriptor")
            capture(desc, source)
            results[name] = {"ok": True}
        except Exception as exc:
            results[name] = {"ok": False, "error_type": type(exc).__name__, "error": str(exc)}
    (CAP / "systems").mkdir(parents=True, exist_ok=True)
    (CAP / "systems/result.json").write_text(json.dumps(results, indent=2) + "\n")
    print(json.dumps(results))
    return 0 if all(result["ok"] for result in results.values()) else 1


if __name__ == "__main__":
    sys.exit(main())
