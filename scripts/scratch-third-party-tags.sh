#!/usr/bin/env bash
# Compares, for each package outside this repository, the files that Go chooses with every build tag of ours on and with none.
set -euo pipefail
tags=$(grep -rhE '^# *gazelle:build_tags' --include=BUILD.bazel packages/daemon packages/envoy | sed -E 's/^# *gazelle:build_tags *//' | tr ',' '\n' | sort -u | grep -vE '^(odatrace|leanlink)$' | paste -sd,)
echo "tags: $tags"
export GOFLAGS=-mod=readonly GOWORK=off CGO_ENABLED=1
work=$(mktemp -d)
for module in packages/daemon packages/envoy packages/envoy/infra; do
  for platform in linux/amd64 linux/arm64 darwin/arm64; do
    for form in none ours; do
      set_tags=; [[ $form == none ]] || set_tags=$tags
      (cd "$module" && GOOS=${platform%/*} GOARCH=${platform#*/} go list -e -deps -test -tags "$set_tags" -json=ImportPath,Standard,Module,GoFiles,CgoFiles,CFiles,SFiles,HFiles,EmbedFiles,Imports ./...) > "$work/$form.json"
    done
    python3 - "$module" "$platform" "$work" <<'P'
import json, sys
def read(path):
    text, out, at = open(path).read(), {}, 0
    decoder = json.JSONDecoder()
    while at < len(text):
        while at < len(text) and text[at].isspace(): at += 1
        if at == len(text): break
        p, at = decoder.raw_decode(text, at)
        module = p.get("Module") or {}
        if p.get("Standard") or module.get("Main") or not module or " [" in p["ImportPath"]: continue
        out[p["ImportPath"]] = {k: v for k, v in p.items() if k not in ("Module", "ImportPath")}
    return out
module, platform, work = sys.argv[1:]
none, ours = read(work + "/none.json"), read(work + "/ours.json")
both = none.keys() & ours.keys()
differ = sorted(p for p in both if none[p] != ours[p])
print(f"RESULT {module} {platform}: {len(both)} packages in both, {len(differ)} differ {differ[:10]}; only with our tags {len(ours.keys() - none.keys())}")
P
  done
done
# The same for every Go file of the modules, also in packages that no platform above selects.
names=$(tr ',' '|' <<< "$tags")
for module in packages/daemon packages/envoy packages/envoy/infra; do
  (cd "$module" && go list -m -f '{{if not .Main}}{{.Dir}}{{end}}' all) || true
done | sort -u | grep . | while read -r dir; do grep -rlE --include='*.go' "^//(go:build| *\+build).*\b($names)\b" "$dir" || true; done | sort -u | tee "$work/named" | sed 's#^.*/pkg/mod/##' | head -n 60
echo "RESULT files that name one of our tags in a build line: $(wc -l < "$work/named")"
