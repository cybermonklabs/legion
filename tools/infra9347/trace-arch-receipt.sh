#!/usr/bin/env bash
set -euo pipefail
export LC_ALL=C
label=//packages/envoy/modelreplay/deliverypromise:outcome_traces
machine=$(uname -m)
case "$machine" in
  x86_64) pin=bazel; arch=amd64 ;;
  aarch64) pin='bazel-aarch64'; arch=arm64 ;;
  *) printf 'Unsupported architecture: %s\n' "$machine" >&2; exit 1 ;;
esac
printf 'platform=%s commit=%s\n' "$machine" "$(git rev-parse HEAD)"
work=$(mktemp -d "${TMPDIR:-/tmp}/trace-arch.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
read -r version digest url < <(awk -v pin="$pin" '
  $1 == "-" && $2 == "name:" { selected = ($3 == pin) }
  selected && $1 == "version:" { version = $2 }
  selected && $1 == "digest:" { digest = $2 }
  selected && $1 == "primary:" { print version, digest, $2; exit }
' .github/ci-tools.yaml)
[[ $version == "$(<.bazelversion)" && $digest =~ ^[a-f0-9]{64}$ && $url == https://github.com/bazelbuild/bazel/releases/download/* ]]
curl --fail --silent --show-error --location --max-time 60 --retry 2 -o "$work/bazel" "$url"
printf '%s  %s\n' "$digest" "$work/bazel" | sha256sum -c -
chmod 0755 "$work/bazel"
bazel=("$work/bazel" --output_base="$work/output")
cleanup() {
  "${bazel[@]}" shutdown
  rm -rf -- "$work"
}
trap cleanup EXIT
"${bazel[@]}" aquery --config=ci --output=text "$label" >"$work/aquery.txt"
"${bazel[@]}" build --config=ci --noremote_accept_cached --execution_log_json_file="$work/exec.json" "$label"
bindir=$("${bazel[@]}" info --config=ci bazel-bin)
python3 - "$work/aquery.txt" "$work/exec.json" "$arch" "$bindir" <<'PY'
import hashlib
import json
from pathlib import Path
import re
import sys
import tarfile

aquery, log, arch, bindir = sys.argv[1:]
pattern = r'external/[^,\s\]]*quint_evaluator_linux_(amd64|arm64)[^,\s\]]*/quint_evaluator'
inputs = {m.group(0): m.group(1) for m in re.finditer(pattern, Path(aquery).read_text())}
assert list(inputs.values()) == [arch], inputs
print('Genrule evaluator input:', next(iter(inputs)))
expected = {x + '.tar' for x in ['deliveredTrace', 'retentionTrace', 'storeLossTrace', 'contextRetiredTrace', 'repositoryWithheldTrace', 'restartTrace', 'forcedRestartTrace']}
text = Path(log).read_text().lstrip()
decode = json.JSONDecoder().raw_decode
spawns = []
while text:
    spawn, end = decode(text)
    text = text[end:].lstrip()
    outputs = {Path(o).name for o in spawn.get('listedOutputs', []) if o.endswith('.tar')}
    if spawn.get('mnemonic') == 'Genrule' and outputs == expected:
        assert not spawn.get('cacheHit') and not spawn.get('remoteCacheHit'), spawn
        spawns.append(spawn)
assert len(spawns) == 1, f'expected one executed trace genrule, found {len(spawns)}'
print('Genrule executed with runner:', spawns[0].get('runner', 'UNKNOWN'))
out = Path(bindir) / 'packages/envoy/modelreplay/deliverypromise/outcome-traces'
paths = {p.name: p for p in out.glob('*.tar')}
assert set(paths) == expected, (list(paths), sorted(expected))
for name, path in sorted(paths.items()):
    with tarfile.open(path) as tar:
        assert tar.getnames() == ['options.txt', 'trace_0.itf.json']
        trace = tar.extractfile('trace_0.itf.json').read()
        assert trace
        print(f'{name} trace-bytes={len(trace)} sha256={hashlib.sha256(trace).hexdigest()}')
PY
