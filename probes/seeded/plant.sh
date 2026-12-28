# What go and seedcache believe of a seed: an edited module, a planted entry, an entry of another size.
flags=(--config=ci --check_visibility=false --remote_download_outputs=toplevel --noshow_progress --jobs=8 --local_resources=cpu=4 --local_resources=memory=7992)
bz 5400 build "${flags[@]}" @go_module_proxy//:proxy //bazel/tools:go //bazel/go/internal/seedcache //packages/envoy/scripts:lastseqfault_seed > "$out/parts.log" 2>&1 || fail "no parts: $(tail -5 "$out/parts.log")"
execroot=$(bz 300 info --config=ci execution_root 2> /dev/null)
path() { printf '%s/%s' "$execroot" "$(bz 600 cquery --config=ci "$1" --output=files 2> /dev/null | head -1)"; }
seedcache=$(path //bazel/go/internal/seedcache) seed=$(path //packages/envoy/scripts:lastseqfault_seed) proxy=$(path @go_module_proxy//:proxy)
go=$(readlink -f "$execroot/$(bz 600 cquery --config=ci //bazel/tools:go --output=files 2> /dev/null | grep '/bin/go$' | head -1)")
[[ -x $seedcache && -d $seed && -x $go ]] || fail "no seedcache, seed or go: $seedcache $seed $go"
trial() { # <name> <seed or empty> <go argument>...: builds internal/bus's test with a cache of its own
  local label=$1 from=$2 t=$work/trial code=0
  shift 2
  rm -rf "$t/cache"
  mkdir -p "$t/home" "$t/tmp" "$t/cache"
  (cd "$root/packages/envoy" && env -i PATH=/usr/bin:/bin HOME="$t/home" TMPDIR="$t/tmp" GOROOT="${go%/bin/go}" GOMODCACHE="$t/mod" GOCACHE="$t/cache" GOPATH="$t/path" \
    GOPROXY="file://$proxy" GOSUMDB=off GOENV=off GOTOOLCHAIN=local GOFLAGS=-modcacherw CGO_ENABLED=0 \
    ${from:+"$seedcache" exec "$from"} "$go" test -trimpath -buildvcs=false -c -o "$out/$label.bin" "$@" ./internal/bus) > "$out/trial-$label.log" 2>&1 || code=$?
  say "trial $label: exit $code, $(sha256sum "$out/$label.bin" 2> /dev/null | cut -c1-16), $(grep -c -a 'nats: overlaid-- closed' "$out/$label.bin") edited, $(grep -c -a 'nats: planted--- closed' "$out/$label.bin") planted; $(tail -2 "$out/trial-$label.log" | tr '\n' ' ' | cut -c1-300)"
}
trial unseeded ""
trial seeded "$seed"
nats=$(ls -d "$work"/trial/mod/github.com/nats-io/nats.go@*)
cp "$nats/nats.go" "$work/nats.go"
sed -i 's/nats: connection closed/nats: overlaid-- closed/g' "$nats/nats.go"
trial edited_module_unseeded ""
trial edited_module_seeded "$seed"
cp -f "$work/nats.go" "$nats/nats.go" && cmp "$work/nats.go" "$nats/nats.go" || fail "the module is not restored"
trial restored_seeded "$seed"
cp -RL "$seed" "$work/planted" && chmod -R u+w "$work/planted"
entry=$(grep -rla 'nats: connection closed' "$work/planted" | head -5)
say "entries that hold the text: $(wc -w <<< "$entry")"
for file in $entry; do sed -i 's/nats: connection closed/nats: planted--- closed/g' "$file"; done
trial planted_entry "$work/planted"
for file in $entry; do printf x >> "$file"; done
trial planted_with_another_size "$work/planted"
rm -f "$out"/*.bin
