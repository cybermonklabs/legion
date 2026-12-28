# What a seed costs to fetch from a bazel-remote, what its large files are, and what go believes of a planted seed.
flags=(--config=ci --check_visibility=false --remote_download_outputs=toplevel --noshow_progress --jobs=8 --local_resources=cpu=4 --local_resources=memory=7992)
s=//packages/envoy/scripts a=//packages/envoy/internal/dispatch/api
seeds=("$s:forced_order_seed" "$s:lastseqfault_seed" "$a:counted_walk_seed")
curl -fsSL -o "$work/bin/bazel-remote" https://github.com/buchgr/bazel-remote/releases/download/v2.6.4/bazel-remote-2.6.4-linux-amd64 &&
  echo "6a6b64666c2238ec6b49b7b29f5e41e4149de09417a0028897c9bffe40376876  $work/bin/bazel-remote" | sha256sum -c --quiet && chmod +x "$work/bin/bazel-remote" || fail "no bazel-remote"
mkdir -p "$work/own"
"$work/bin/bazel-remote" --dir="$work/own" --max_size=40 --storage_mode=zstd --grpc_address=127.0.0.1:19092 --http_address=127.0.0.1:19080 > "$out/own-remote.log" 2>&1 & daemon=$!
trap 'kill $daemon 2> /dev/null' EXIT
cpu() { awk '/^usage_usec/ {print int($2 / 1000000)}' /sys/fs/cgroup/cpu.stat; }
one() { # <name> <bazel arguments>...
  local label=$1 start used code=0
  shift
  start=$(date +%s%N) used=$(cpu)
  bz 7200 "$@" --execution_log_json_file="$out/$label-exec.json" > "$out/$label.log" 2>&1 || code=$?
  say "$label: exit $code in $((($(date +%s%N) - start) / 100000000)) tenths of a second, $(($(cpu) - used)) CPU s: $(grep -E 'processes:' "$out/$label.log" | tr '\n' ' ')"
  [[ $code == 0 ]] || grep -vE '^(INFO|Loading|Analyzing)' "$out/$label.log" | cut -c1-600 | tail -n 40
  python3 "$here/spawns.py" "$out/$label-exec.json" | tail -8
  return "$code"
}
own=(--remote_cache=grpc://127.0.0.1:19092 --remote_upload_local_results=true)
one seeds build "${flags[@]}" "${seeds[@]}" || fail "no seeds"
execroot=$(bz 300 info --config=ci execution_root 2> /dev/null)
path() { printf '%s/%s' "$execroot" "$(bz 600 cquery --config=ci "$1" --output=files 2> /dev/null | head -1)"; }
declare -A at
for seed in "${seeds[@]}"; do
  at[$seed]=$(path "$seed")
  say "$seed: $(find -L "${at[$seed]}" -type f | wc -l) files, $(du -smL "${at[$seed]}" | cut -f1) MB"
  python3 - "${at[$seed]}" <<'E'
import os, sys
files = sorted(((os.path.getsize(os.path.join(b, n)), os.path.join(b, n)) for b, _, ns in os.walk(sys.argv[1]) for n in ns), reverse=True)
for size, path in files[:6]:
    data = open(path, "rb").read(4096)
    print("  %5d MB %r" % (size >> 20, data[:8]), end=" ")
    whole = open(path, "rb").read()
    print([name for name in (b"modernc.org", b"k8s.io/api/core", b"openai-go", b"module_seed", b"aws-sdk-go-v2/service/ec2", b"wazero") if name in whole])
print("  over 4 MB: %d files, %d MB" % (len([1 for size, _ in files if size > 4 << 20]), sum(size for size, _ in files if size > 4 << 20) >> 20))
E
done
# One seed at a time: put it into the empty daemon, drop it here, fetch it.
stored=0
for seed in "${seeds[@]}"; do
  label=${seed##*:}
  chmod -R u+w "${at[$seed]}" && rm -rf "${at[$seed]}"
  one "put_$label" build "${flags[@]}" "${own[@]}" "$seed"
  sleep 5
  now=$(du -sm "$work/own" | cut -f1)
  say "$label: $((now - stored)) MB in the daemon's zstd storage"
  stored=$now
  chmod -R u+w "${at[$seed]}" && rm -rf "${at[$seed]}"
  sync
  one "fetch_$label" build "${flags[@]}" "${own[@]}" "$seed"
done

seedcache=$(path //bazel/go/internal/seedcache) seed=${at[$s:lastseqfault_seed]} proxy=$(path @go_module_proxy//:proxy)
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
kill $daemon 2> /dev/null
