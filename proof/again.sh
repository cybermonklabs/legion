#!/usr/bin/env bash
# Whether two builds with nothing in common write the same facts files, as a shared cache needs.
set -uo pipefail
cd "$(git rev-parse --show-toplevel)"; work=$(mktemp -d "${RUNNER_TEMP:-/work}/again.XXXXXX")
curl -sSfL --retry 5 -o "$work/bazel" https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 && echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $work/bazel" | sha256sum -c --quiet && chmod +x "$work/bazel" || { echo "RESULT no bazelisk"; exit 1; }
export PATH=$work:$PATH BAZELISK_HOME=$work/bazelisk
mkdir -p "$work/a-sandboxes" "$work/another/place/for/sandboxes"
one() { # name sandbox-base
  local start=$SECONDS
  bazel --output_user_root="$work/root-$1" build --config=ci --disk_cache= --sandbox_base="$2" --repository_cache="$work/downloads" --output_groups=nogo_fix //packages/envoy/internal/dispatch/api:api_test_vet >"$work/$1.log" 2>&1
  echo "RESULT build $1 exit=$? seconds=$((SECONDS - start)) $(grep -E 'INFO: [0-9]+ process' "$work/$1.log")"
}
one a "$work/a-sandboxes"; bazel --output_user_root="$work/root-a" shutdown
one b "$work/another/place/for/sandboxes"
python3 - "$work" <<'P'
import glob, hashlib, os, re, struct, sys
def read(name):
    found = {}
    for root in glob.glob("%s/root-%s/*/execroot/_main/bazel-out" % (sys.argv[1], name)):
        for top, dirs, files in os.walk(root):
            for f in files:
                if f.endswith(".facts"): found[os.path.join(top, f).split("/bazel-out/", 1)[1]] = open(os.path.join(top, f), "rb").read()
    return found
a, b = read("a"), read("b"); differ = [k for k in a if a[k] != b.get(k)]
print("RESULT facts files", len(a), len(b), "different", len(differ), differ[:5])
absolute = [k for k, v in a.items() if re.search(rb"/(work|root-a|execroot|a-sandboxes)/", v)]
print("RESULT facts files that hold an absolute path", len(absolute), absolute[:5])
def facts(v): return v[8:8 + struct.unpack(">Q", v[:8])[0]] if v else b""
print("RESULT of the different ones, in the facts part", sum(facts(a[k]) != facts(b.get(k, b"")) for k in differ))
P
bazel --output_user_root="$work/root-b" build --config=ci --disk_cache= --sandbox_base="$work/another/place/for/sandboxes" --repository_cache="$work/downloads" --jobs=4 --local_resources=cpu=4 --profile="$work/counted.gz" //packages/envoy/internal/dispatch/pmdoc:pmdoc_counted_binary //packages/envoy/internal/dispatch/specform:specform_counted_binary //packages/envoy/internal/dispatch/delivery/distinct:distinct_counted_binary >"$work/counted.log" 2>&1
echo "RESULT the three counted binaries exit=$?"; tail -3 "$work/counted.log"
python3 - "$work/counted.gz" <<'P'
import gzip, json, sys
events = json.load(gzip.open(sys.argv[1]))["traceEvents"]; runs = [e for e in events if e["name"] == "subprocess.run"]
for e in events:
    if e.get("cat") == "action processing" and e.get("args", {}).get("mnemonic", "").startswith("GoCoverage"):
        print("COUNTED", e["args"].get("target"), "%.1f s" % sum(r["dur"] / 1e6 for r in runs if r["tid"] == e["tid"] and e["ts"] <= r["ts"] <= e["ts"] + e["dur"]))
P
