flags=(--config=ci --remote_download_outputs=toplevel --noshow_progress --jobs=8 --local_resources=cpu=4 --local_resources=memory=7992)
d=//packages/envoy/cmd/dispatch
targets=("$d:checkout_builds" "$d:dispatch_next_release_builds" "$d:dispatch_planted_migration_builds")
tests=("$d:dispatch_checkout_builds_test" "$d:dispatch_merge_bot_runtime_test" "$d:dispatch_twobuild_previous_test" "$d:dispatch_twobuild_same_test")
one() { # <name> <bazel arguments>...
  local label=$1 start code=0
  shift
  start=$(date +%s)
  bz 7200 "$@" --execution_log_json_file="$out/$label-exec.json" > "$out/$label.log" 2>&1 || code=$?
  say "$label: exit $code in $(($(date +%s) - start)) s: $(grep -E 'processes:|Executed [0-9]+ out' "$out/$label.log" | tr '\n' ' ')"
  python3 "$here/spawns.py" "$out/$label-exec.json" | tail -30
  return "$code"
}
marked() { # <marker>: how many of the variants' binaries hold it
  local dir base
  for dir in checkout_builds dispatch_next_release_builds dispatch_planted_migration_builds; do
    base=$(bz 600 cquery --config=ci "$d:$dir" --output=files 2> /dev/null | tail -1)
    find -L "$execroot/$base" -type f -size +1M | while IFS= read -r file; do
      printf '%s %s %s bytes\n' "$(grep -c -a -- "$1" "$file")" "${file##*/bin/packages/envoy/cmd/dispatch/}" "$(stat -L -c %s "$file")"
    done
  done
}
execroot=$(bz 300 info --config=ci execution_root 2> /dev/null)
store_go=$root/packages/envoy/internal/dispatch/store/store.go
one tests test "${flags[@]}" "${tests[@]}"
grep -E '^//' "$out/tests.log" | cut -c1-200
# The control: every variant links the package unchanged, so each test that reads a change must fail.
python3 - "$root/bazel/go/variant.bzl" <<'E'
import sys
path = sys.argv[1]
text = open(path).read()
old = "    executable = ctx.actions.declare_file(variant_path("
assert text.count(old) == 1
open(path, "w").write(text.replace(old, "    linked = packages\n" + old))
E
one tests_of_unchanged_variants test "${flags[@]}" --keep_going "${tests[@]}"
grep -E '^//|--- FAIL' "$out/tests_of_unchanged_variants.log" | cut -c1-240 | sort -u | head -60
git -C "$root" checkout -q -- bazel/go/variant.bzl
bz 900 build "${flags[@]}" --nobuild --check_visibility=false //probes/seeded/variants:own_package > "$out/own_package.log" 2>&1 && say "THE PROGRAM'S OWN PACKAGE WAS ACCEPTED, and must not"
grep -m1 'link_variant changes only' "$out/own_package.log" | cut -c1-300
