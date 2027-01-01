#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
work=$(mktemp -d)
changed='internal/login/people internal/login/people/rights internal/cipher/sessionlist internal/cipher/sessionpath internal/cipher/closer internal/cipher/ends internal/cipher/natscallout cmd/cipherd'
pattern=$(printf 'github.com/sjawhar/envoy/%s\n' $changed)
for module in packages/envoy packages/envoy/infra; do
  go -C "$module" list -tags testhooks -test -f '{{.ImportPath}} {{join .Imports " "}} {{join .TestImports " "}} {{join .XTestImports " "}}' ./... || exit "$?"
done >"$work/inventory"
awk -v want="$pattern" '
BEGIN { n=split(want,w,"\n"); for(i=1;i<=n;i++) hit[w[i]]=1 }
{ p=$1; sub(/\.test$/,"",p); sub(/_test$/,"",p); sub(/\[.*/,"",p); all[p]=1; for(i=2;i<=NF;i++) edges[p,$i]=1 }
END { changed=1; while(changed) { changed=0; for(p in all) if(!hit[p]) for(q in hit) if(edges[p,q]) { hit[p]=1; changed=1; break } } for(p in hit) if(p ~ /^github.com\/sjawhar\/envoy\//) { sub(/^github.com\/sjawhar\/envoy\//,"",p); print "//packages/envoy/" p ":all" } }
' "$work/inventory" | sort -u >"$work/labels"
echo 'F3_REACHED_PACKAGES_BEGIN'
cat "$work/labels"
echo 'F3_REACHED_PACKAGES_END'
if ! command -v bazel >/dev/null; then
  . .github/scripts/ci-tools.sh
  tools=$(mktemp -d)
  ci_tools_fetch bazel "$tools/bazel" || exit "$?"
  chmod +x "$tools/bazel"
  export PATH="$tools:$PATH"
fi
labels=$(paste -sd' ' "$work/labels")
echo 'F3_TARGETS_BEGIN'
bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m query --keep_going --output=label_kind "kind('.*(test|library|binary)', set($labels))" | sort -u
rc=${PIPESTATUS[0]}
printf 'F3_TARGET_QUERY_EXIT %d\n' "$rc"
echo 'F3_TARGETS_END'
bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m shutdown
exit "$rc"
