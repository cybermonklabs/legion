# shellcheck shell=bash
# shellcheck disable=SC2154

requests_image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})
readonly requests_image

# What the run of the fake's records asked of the quota at its most: its last render of each object, each
# Deployment at the most replicas it was scaled to, run-job's own pod and its end-run Job's, one pod of each kind of Job that
# comes and goes, and one more server: a roll's surge, or the migrate Job that runs before a roll.
requests_applied() {
  run_cluster run-job --name lt-20261222t010101-ab12 --namespace "$ns" --image "$requests_image" --active-deadline-seconds 14400 -- status --namespace "$ns"
  ((RC == 0)) || fail "run-job printed no Job (exit $RC): $(cat "$tmp/out")"
  PATH=$real_path python3 - "$tmp/out" "$fake/kubectl.log" "$fake/applied.yaml" "$fake/created.yaml" "$fake/jobs.yaml" "$fake/scratch-sql.yaml" <<'PY'
import json, re, sys, yaml

UNITS = {"m": 0.001, "Ki": 1024, "Mi": 1024**2, "Gi": 1024**3}

def quantity(v):
    n, unit = re.fullmatch(r"([0-9.]+)([A-Za-z]*)", str(v)).groups()
    return float(n) * (UNITS[unit] if unit else 1)

def pod(spec):
    first = [c for c in spec.get("initContainers", []) if c.get("restartPolicy") != "Always"]
    beside = [c for c in spec.get("initContainers", []) if c.get("restartPolicy") == "Always"]
    out = {"requests.cpu": 0, "requests.memory": 0, "requests.ephemeral-storage": 0}
    for c in spec["containers"] + beside:
        asks = c["resources"]["requests"]
        for line in out:
            out[line] += quantity(asks[line.removeprefix("requests.")])
    for c in first:
        asks = c["resources"]["requests"]
        assert all(quantity(asks[line.removeprefix("requests.")]) <= v for line, v in out.items()), "a container that ends before the others asks for more than they do"
    out["requests.cpu"], out["requests.memory"] = max(out["requests.cpu"], 0.5), max(out["requests.memory"], 512 * 1024**2)
    return out

jobs = [i for i in json.load(open(sys.argv[1]))["items"] if i["kind"] == "Job"]
scales = {}
for name, n in re.findall(r"scale deployment (\S+) --replicas (\d+)", open(sys.argv[2]).read()):
    scales[name] = max(scales.get(name, 0), int(n))
docs = {}
for path in sys.argv[3:]:
    for d in yaml.safe_load_all(open(path)):
        if d:
            docs[d["kind"], d["metadata"]["name"]] = d
total = dict.fromkeys(["requests.cpu", "requests.memory", "requests.ephemeral-storage", "requests.storage", "persistentvolumeclaims", "pods", "services"], 0)
passing = {}

def comes_and_goes(kind, asks):
    held = passing.setdefault(kind, asks)
    passing[kind] = {line: max(held[line], v) for line, v in asks.items()}

def standing(asks, n):
    for line, v in asks.items():
        total[line] += v * n
    total["pods"] += n

standing(pod(jobs[0]["spec"]["template"]["spec"]), 2)
for (kind, name), d in docs.items():
    spec = d.get("spec", {})
    if kind == "Service":
        total["services"] += 1
    elif kind == "Job":
        asks = pod(spec["template"]["spec"])
        if name == "runner":
            standing(asks, 1)
        else:
            comes_and_goes("server" if name.startswith("migrate-dispatch") else re.sub(r"-[0-9a-f]{8}$", "", name), asks)
    elif kind in ("Deployment", "StatefulSet"):
        n, asks = scales.get(name, spec["replicas"]), pod(spec["template"]["spec"])
        standing(asks, n)
        if n and spec.get("strategy", {}).get("rollingUpdate", {}).get("maxSurge") == 1:
            comes_and_goes("server", asks)
        for claim in spec.get("volumeClaimTemplates", []):
            total["requests.storage"] += quantity(claim["spec"]["resources"]["requests"]["storage"]) * n
            total["persistentvolumeclaims"] += n
for asks in passing.values():
    standing(asks, 1)
total["requests.cpu"] = round(total["requests.cpu"], 3)
print(json.dumps(total))
PY
}

requests_equal() {
  local what=$1 printed=$2 applied
  applied=$(requests_applied) || fail "adding up what the $what applied failed"
  jq -ne --argjson p "$printed" --argjson a "$applied" '$p == $a and all($p[]; . > 0)' >/dev/null ||
    fail "the $what asks for $printed by --print-requests, and its manifests for $applied"
}

part_requests_shape() {

local printed flags
shape_setup
reset_fake
split_pods
export LOADTEST_CLUSTER_ROOT=$tmp/root-requests-shape
flags=(--layout split --api-replicas 2 --api-cpu 8 --api-memory 16Gi --worker-cpu 4 --worker-memory 8Gi --github-fake sample --github-fake-image "$requests_image" --merge-window-no-record "the test's day has no record"
  --runner-cpu 16 --runner-memory 32Gi --listener-cpu 7 --listener-memory 13Gi "${sql_proxy_args[@]}" --sql-proxy-cpu 6 --headroom 1.2 --headroom-duration 1m)
bash "$cluster" shape --print-requests --namespace "$ns" --warmup 30m --duration 2m --rate-multiple 10 "${flags[@]}" >"$tmp/requests.json" 2>"$tmp/out" ||
  fail "shape --print-requests failed: $(cat "$tmp/out")"
printed=$(cat "$tmp/requests.json")
run_cluster shape --print-requests --namespace "$ns" --warmup 30m --duration 2m --rate-multiple 10 --fleet "$commit_ok=1"
{ ((RC != 0)) && grep -qF -- '--print-requests takes no --fleet' "$tmp/out"; } || fail "shape --print-requests left the servers of --fleet out and said nothing: $(cat "$tmp/out")"
no_create && [ ! -s "$fake/kubectl.log" ] || fail "shape --print-requests called kubectl: $(cat "$fake/kubectl.log")"
FAKE_MIGRATE=carries run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --neighbour-profile "$nprofile" "${flags[@]}" \
  --webhook-no-record "the test's day holds no delivery"
((RC == 0)) || fail "shape on two fleets of servers exited $RC: $(cat "$tmp/out")"
requests_equal "shape run" "$printed"
pass "shape --print-requests gives, with no call to the cluster, what the shape run of the same flags asks of each line of a ResourceQuota at its most, by the manifests that the run applied: CPU, memory, ephemeral storage, volumes, claims, pods and Services; it refuses --fleet, whose servers it would leave out"
}

part_requests_derive() {

local up_args=("${no_server_args[@]}")
local printed prep=${cloudsql_prefix}prep1-a1b2c3
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-requests-derive FAKE_FAST_SLEEP='70 30 10'
scratch_env "$(scratch_full hyper1)"
bash "$cluster" derive --print-requests --namespace "$ns" --runner-cpu 9 >"$tmp/requests.json" 2>"$tmp/out" || fail "derive --print-requests failed: $(cat "$tmp/out")"
printed=$(cat "$tmp/requests.json")
run_cluster derive "${up_args[@]}" --dispatch-commit "$commit_ok" --prepared "$prep" --public-projects "$public_projects" --instance-part hyper1 --delete-after "$(delete_after 30)" "${tool_args[@]}" \
  --shapes n4-48 --prod-address "$cloudsql_prod_addr" --runner-cpu 9
((RC == 0)) || fail "derive exited $RC: $(cat "$tmp/out")"
requests_equal "derive" "$printed"
unset FAKE_FAST_SLEEP
pass "derive --print-requests gives what the derive of the same flags asks of each line of a ResourceQuota, which starts no server"
}
