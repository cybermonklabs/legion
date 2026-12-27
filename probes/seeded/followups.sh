# The two refusals of link_variant and of a nested migration: their tests, the servers' tests, and each refusal disabled.
flags=(--config=ci --remote_download_outputs=toplevel --noshow_progress --jobs=8 --local_resources=cpu=4 --local_resources=memory=7992)
v=//bazel/varianttest d=//packages/envoy/cmd/dispatch
refusals=("$v:accepted_test" "$v:linkopts_refused_test" "$v:static_refused_test" "$v:own_package_refused_test" "$v:nested_migration_refused_test")
run() { # <name> <target>...
  local label=$1 start code=0
  shift
  start=$(date +%s)
  bz 7200 test "${flags[@]}" --keep_going --test_output=errors "$@" > "$out/$label.log" 2>&1 || code=$?
  say "$label: exit $code in $(($(date +%s) - start)) s: $(grep -E 'processes:|Executed [0-9]+ out' "$out/$label.log" | tr '\n' ' ')"
  grep -E '^//|^ERROR' "$out/$label.log" | tr -s ' ' | cut -c1-260 | while IFS= read -r line; do say "$label $line"; done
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
run as_it_is "${refusals[@]}"
plant bazel/go/variant.bzl '_UNNAMED_LINK_ATTRS = {"gc_linkopts": [], "static": "auto"}' '_UNNAMED_LINK_ATTRS = {}'
run without_the_link_refusal "${refusals[@]}"
git -C "$root" checkout -q -- bazel/go/variant.bzl
plant packages/envoy/cmd/dispatch/server_variants.bzl '    if nested:' '    if False and nested:'
run without_the_nested_refusal "${refusals[@]}"
git -C "$root" checkout -q -- packages/envoy/cmd/dispatch/server_variants.bzl
bz 900 query 'kind(".*_test rule", //:all) intersect filter("gazelle|buildifier|gofmt|build_files", //:all)' > "$out/checks.txt" 2> /dev/null
say "the repository's checks: $(tr '\n' ' ' < "$out/checks.txt")"
[[ -s $out/checks.txt ]] && run checks $(< "$out/checks.txt")
run servers "$d:dispatch_checkout_builds_test" "$d:dispatch_merge_bot_runtime_test" "$d:dispatch_twobuild_previous_test" "$d:dispatch_twobuild_same_test"
