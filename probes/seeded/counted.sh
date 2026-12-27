flags=(--config=ci --check_visibility=false --remote_download_outputs=toplevel --noshow_progress --jobs=8 --local_resources=cpu=4 --local_resources=memory=7992)
a=//packages/envoy/internal/dispatch/api
python3 "$here/anon.py" "$out/anon.jsonl" & sampler=$!
trap 'kill $sampler 2> /dev/null' EXIT
one() { # <name> <bazel arguments>...
  local label=$1 start code=0 end
  shift
  start=$(date +%s)
  bz 7200 "$@" --execution_log_json_file="$out/$label-exec.json" > "$out/$label.log" 2>&1 || code=$?
  end=$(date +%s)
  say "$label: exit $code in $((end - start)) s: $(grep -E 'processes:|Executed [0-9]+ out' "$out/$label.log" | tr '\n' ' '); peak $(python3 "$here/anon.py" peak "$out/anon.jsonl" "$start" "$end") MB; $(grep -hE '^(seedcache|go_module_seed):' "$out/$label.log" | tr '\n' ' ')"
  [[ $code == 0 ]] || grep -vE '^(INFO|Loading|Analyzing)' "$out/$label.log" | cut -c1-600 | tail -n 60
  python3 "$here/spawns.py" "$out/$label-exec.json"
  return "$code"
}
one parts build "${flags[@]}" @go_module_proxy//:proxy //bazel/tools:go //bazel/go/internal/seedcache //bazel/go/internal/actionrunner "//packages/envoy/scripts:lastseqfault_seed" //bazel/tools:jq
one counted_seed build "${flags[@]}" "$a:counted_walk_seed"
one counted_binary build "${flags[@]}" "$a:api_counted_walk_binary"
execroot=$(bz 300 info --config=ci execution_root 2> /dev/null)
path() { printf '%s/%s' "$execroot" "$(bz 600 cquery --config=ci "$1" --output=files 2> /dev/null | head -1)"; }
say "seed: $(du -smL "$(path "$a:counted_walk_seed")" | cut -f1) MB; binary: $(stat -L -c %s "$(path "$a:api_counted_walk_binary")") bytes"
one counted_test test "${flags[@]}" --test_output=all "$a:api_norace_counted_test"
grep -E '^//|statements|^ +--- |^--- ' "$out/counted_test.log" | cut -c1-260 | head -40
terms=$root/packages/envoy/internal/dispatch/api/spec_terms.go
sed -i 's/^\t\theld := slices.Clone(definers\[key\])$/&\n\t\tfor _, other := range keys {\n\t\t\tif other == key+"x" {\n\t\t\t\theld = nil\n\t\t\t}\n\t\t}/' "$terms"
git -C "$root" diff --stat | cat
one counted_test_with_a_planted_scan test "${flags[@]}" --test_output=all "$a:api_norace_counted_test" && say "THE PLANTED SCAN PASSED, and must not"
grep -E '^//|the work grew|^ +--- FAIL' "$out/counted_test_with_a_planted_scan.log" | cut -c1-260 | head
git -C "$root" checkout -q -- "$terms"
if [[ -d /work/second ]]; then
  root=/work/second one counted_test_of_the_base test "${flags[@]}" --test_output=all "$a:api_norace_counted_test"
  grep -E '^//|statements|^ +--- |^--- ' "$out/counted_test_of_the_base.log" | cut -c1-260 | head -40
fi

# What go and seedcache believe of a seed, with the package internal/bus and the seed without cgo.
seedcache=$(path //bazel/go/internal/seedcache) seed=$(path //packages/envoy/scripts:lastseqfault_seed) proxy=$(path @go_module_proxy//:proxy)
go=$(readlink -f "$execroot/$(bz 600 cquery --config=ci //bazel/tools:go --output=files 2> /dev/null | grep '/bin/go$' | head -1)")
trial() { # <name> <seed or empty> <go argument>...: builds internal/bus's test with a cache of its own
  local label=$1 from=$2 t=$work/trial code=0
  shift 2
  rm -rf "$t/cache"
  mkdir -p "$t/home" "$t/tmp" "$t/cache"
  (cd "$root/packages/envoy" && env -i PATH=/usr/bin:/bin HOME="$t/home" TMPDIR="$t/tmp" GOROOT="${go%/bin/go}" GOMODCACHE="$t/mod" GOCACHE="$t/cache" GOPATH="$t/path" \
    GOPROXY="file://$proxy" GOSUMDB=off GOENV=off GOTOOLCHAIN=local GOFLAGS=-modcacherw CGO_ENABLED=0 \
    ${from:+"$seedcache" exec "$from"} "$go" test -trimpath -buildvcs=false -c -o "$out/$label.bin" "$@" ./internal/bus) > "$out/trial-$label.log" 2>&1 || code=$?
  say "trial $label: exit $code, $(sha256sum "$out/$label.bin" 2> /dev/null | cut -c1-16), $(grep -c -a 'nats: overlaid-- closed' "$out/$label.bin") overlaid, $(grep -c -a 'nats: planted--- closed' "$out/$label.bin") planted; $(tail -2 "$out/trial-$label.log" | tr '\n' ' ' | cut -c1-400)"
}
trial unseeded ""
trial seeded "$seed"
nats=$(ls -d "$work"/trial/mod/github.com/nats-io/nats.go@*)
cp "$nats/nats.go" "$work/nats.go"
sed -i 's/nats: connection closed/nats: overlaid-- closed/g' "$nats/nats.go"
trial edited_module_unseeded ""
trial edited_module_seeded "$seed"
cp "$work/nats.go" "$nats/nats.go"
bus=$root/packages/envoy/internal/bus
text=$(grep -rhoE --include='*.go' --exclude='*_test.go' 'errors\.New\("[a-z][a-zA-Z ]{24,}"\)' "$bus" | head -1 | cut -d'"' -f2)
file=$(grep -rlF --include='*.go' --exclude='*_test.go' "errors.New(\"$text\")" "$bus" | head -1)
sed -i "s/errors.New(\"$text\")/errors.New(\"nats: overlaid-- closed, was $text\")/" "$file"
trial edited_bus_unseeded ""
trial edited_bus_seeded "$seed"
git -C "$root" checkout -q -- "$bus"
cp -RL "$seed" "$work/planted" && chmod -R u+w "$work/planted"
entry=$(grep -rla 'nats: connection closed' "$work/planted" | head -5)
say "entries that hold the text: $(wc -w <<< "$entry")"
for file in $entry; do sed -i 's/nats: connection closed/nats: planted--- closed/g' "$file"; done
trial planted_entry "$work/planted"
for file in $entry; do printf x >> "$file"; done
trial planted_with_another_size "$work/planted"
mkdir -p "$work/empty"
trial empty_seed "$work/empty"
kill $sampler 2> /dev/null
rm -f "$out"/*.bin
