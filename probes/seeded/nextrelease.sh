# The two next-release tests: they pass; with the edits not linked they fail; with the baselines kept they fail.
flags=(--config=ci --remote_download_outputs=toplevel --noshow_progress --jobs=8 --local_resources=cpu=4 --local_resources=memory=7992)
target=//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test
run() { # <name>
  local label=$1 start code=0
  start=$(date +%s)
  bz 7200 test "${flags[@]}" --keep_going --test_output=all "$target" > "$out/$label.log" 2>&1 || code=$?
  say "$label: exit $code in $(($(date +%s) - start)) s: $(grep -E 'processes:|Executed [0-9]+ out' "$out/$label.log" | tr '\n' ' ')"
  grep -hE '^--- (FAIL|PASS|SKIP)|^//|the declared next release' "$out/$label.log" | cut -c1-260 | sort | uniq -c
}
plant() { # <file> <text> <replacement>
  python3 - "$root/$1" "$2" "$3" <<'E'
import sys
path, old, new = sys.argv[1:]
text = open(path).read()
assert text.count(old) == 1, text.count(old)
open(path, "w").write(text.replace(old, new))
E
}
run as_it_is
plant packages/envoy/cmd/dispatch/server_variants.bzl '    rm -- "$out/$name"' '    :'
run with_the_baselines_kept
git -C "$root" checkout -q -- packages/envoy/cmd/dispatch/server_variants.bzl
plant bazel/go/variant.bzl '    executable = ctx.actions.declare_file(variant_path(' $'    linked = packages\n    executable = ctx.actions.declare_file(variant_path('
run with_unchanged_servers
git -C "$root" checkout -q -- bazel/go/variant.bzl
