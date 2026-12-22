#!/usr/bin/env bash
# Diagnosis only, never merged (INFRA-6469): every test rule under //packages/daemon/... with its
# generated tags, size and timeout, from the pinned Bazel's query. Writes /work/out/tags.
set -uo pipefail
out=/work/out/tags
mkdir -p "$out"
b=$(command -v bazel || command -v bazelisk || true)
if [ -z "$b" ]; then
	curl -fsSL --max-time 120 -o /work/bazelisk https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 || exit 70
	echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  /work/bazelisk" | sha256sum -c - || exit 70
	chmod +x /work/bazelisk
	b=/work/bazelisk
fi
"$b" query --output=streamed_jsonproto 'tests(//packages/daemon/...)' > "$out/tests.jsonl" 2> "$out/query.err"
echo "== QUERY_EXIT=$? rules=$(wc -l < "$out/tests.jsonl")"
python3 - "$out/tests.jsonl" > "$out/tags.tsv" <<'PY'
import json, sys
for line in open(sys.argv[1]):
    r = json.loads(line).get("rule")
    if not r: continue
    a = {x["name"]: x for x in r.get("attribute", [])}
    tags = a.get("tags", {}).get("stringListValue", [])
    size = a.get("size", {}).get("stringValue", "")
    timeout = a.get("timeout", {}).get("stringValue", "")
    print("\t".join([r["name"], r["ruleClass"], size, timeout, ",".join(tags)]))
PY
echo "== rows=$(wc -l < "$out/tags.tsv")"
grep -E 'external|no-sandbox|requires-network|manual|(^|,)local(,|$)' "$out/tags.tsv" | cut -c1-300
exit 0
