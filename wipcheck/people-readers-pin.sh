#!/usr/bin/env bash
# people-readers-pin.sh PARALLEL [PACKAGE[=RUN]]...: the tests of the packages, named from the root, on the server that go.mod
# names. Each top-level test that fails is run again there, and then at the same tree on the server of main.
set -uo pipefail
p=$1; shift
M=github.com/nats-io/nats-server/v2 FORK=github.com/sjawhar/nats-server/v2 OLD=v2.0.0-20261221025907-9e6ca93e0c1f
mods=(packages/envoy packages/envoy/infra packages/daemon); D=$(mktemp -d); tags=${PIN_TAGS:-testhooks,natslive}
server() { (cd packages/envoy && go list -m -f '{{.Replace.Path}} {{.Replace.Version}}' "$M"); }
# The tests of a real server process take its binary, and realhub's three more, from outside: Bazel gives them there.
fixtures() {
  [ -n "${PIN_BINARIES:-}" ] || return 0
  mkdir -p "$D/$1"; (cd packages/envoy && go build -ldflags "-X $M/server.gitCommit=$1" -o "$D/$1/nats-server" "$M" && go build -o "$D/$1/calloutd" ./internal/testnats/cmd/calloutd && go build -o "$D/$1/natsimage" ./internal/testnats/cmd/natsimage && go build -o "$D/$1/envoy-intake-receiver" ./cmd/intake-receiver && cd infra && go build -o "$D/$1/envoy-infra" ./cmd/envoy-infra) || exit 92
  export TESTNATS_SERVER_2_15_4=$D/$1/nats-server LEGION_TEST_NATS_IMAGE_HELPER=$D/$1/natsimage; B=$D/$1; "$TESTNATS_SERVER_2_15_4" --version
}
one() { local out=$1 pkg=$2 run=$3 s=$SECONDS x=(); [ -n "${PIN_BINARIES:-}" ] && [[ "$pkg" == */realhub ]] && x=(-args -nats-server="$B/nats-server" -envoy-infra="$B/envoy-infra" -calloutd="$B/calloutd" -envoy-intake-receiver="$B/envoy-intake-receiver"); go test -json -tags "$tags" -count=1 -timeout "${PIN_TIMEOUT:-50m}" ${run:+-run "$run"} "./$pkg" "${x[@]}" >> "$D/$out.json" 2>> "$D/$out.err"; echo "$out $pkg exit $? $((SECONDS - s))s"; }
echo "server: $(server), tags $tags"; fixtures d9b21ea
i=0
for a in "$@"; do
  pkg=${a%%=*}; run=; [[ "$a" == *=* ]] && run=${a#*=}
  one new "$pkg" "$run" & i=$((i + 1)); [ $((i % p)) = 0 ] && wait -n
done; wait
cat > "$D/sum.py" <<'P'
import json, sys, collections, os, re
d, mode = sys.argv[1], sys.argv[2]
def read(name):
    res, out, pk, build = {}, collections.defaultdict(list), {}, []
    if not os.path.exists(f"{d}/{name}.json"): return res, out, pk, build
    for l in open(f"{d}/{name}.json", errors="replace"):
        try: e = json.loads(l)
        except ValueError: continue
        a, t, p = e.get("Action"), e.get("Test"), (e.get("Package") or e.get("ImportPath") or "").replace("github.com/sjawhar/", "")
        if a == "build-output": build.append(e["Output"])
        elif a == "output": out[p, t].append(e["Output"])
        elif a == "run": res[p, t] = "no end"
        elif a in ("pass", "fail", "skip"):
            if t: res[p, t] = a
            else: pk[p] = a
    return res, out, pk, build
new = read("new")
bad = {k for k, v in new[0].items() if v in ("fail", "no end")}
if mode == "list":
    by = collections.defaultdict(set)
    for p, t in bad: by[p].add(t.split("/")[0])
    for p, ts in sorted(by.items()): print(p, "^(" + "|".join(sorted(ts)) + ")$")
    sys.exit()
again, old = read("again"), read("old")
for p, v in sorted(new[2].items()):
    n = collections.Counter(x for (q, t), x in new[0].items() if q == p)
    print("PACKAGE", p, v, dict(n))
    if v == "fail" and not any(q == p for q, t in bad): print("  no test of it failed:", "".join(new[1][p, None][-25:])[-3000:])
if new[3]: print("BUILD", "".join(new[3])[:6000])
leaf = [k for k in bad if not any(q == k[0] and t.startswith(k[1] + "/") for q, t in bad)]
for k in sorted(leaf):
    top = (k[0], k[1].split("/")[0])
    def seen(r):
        v = r[0].get(k)
        return v if v else "top test " + r[0].get(top, "not run")
    print("RED", k[0], k[1], "| first", new[0][k], "| again", seen(again), "| server of main", seen(old))
    text = [l.rstrip() for l in new[1][k] if not re.match(r"\s*(=== |--- )", l) and " INFO " not in l and '"level":"INFO"' not in l]
    for l in text[:14]: print("     ", l[:420])
P
python3 -I "$D/sum.py" "$D" list > "$D/bad"; echo "to run again: $(wc -l < "$D/bad") packages"
while read -r pkg run; do dir=packages/${pkg}; [ -d "$dir" ] || dir=packages/${pkg#legion/}; one again "$dir" "$run"; done < "$D/bad"
if [ -s "$D/bad" ]; then
  for m in "${mods[@]}"; do (cd "$m" && go mod edit -replace="$M=$FORK@$OLD" && printf '%s\n' \
    "$FORK $OLD h1:CyymJmY1dH/TWuw6DlttwQeULgcvUHcWr+FR1n/ZfxU=" "$FORK $OLD/go.mod h1:DU/ml/nZzCnPqlHYBjgB/Zqj1SrrQN5MFS5YbYGzcKE=" >> go.sum) || exit 91; done
  echo "server: $(server)"; fixtures 9e6ca93
  while read -r pkg run; do dir=packages/${pkg}; [ -d "$dir" ] || dir=packages/${pkg#legion/}; one old "$dir" "$run"; done < "$D/bad"
fi
python3 -I "$D/sum.py" "$D" table | tee "$D/table"
head -c 3000 "$D/new.err"
grep -h '"Action":"output"' "$D/new.json" 2>/dev/null | grep -E 'forms a cycle|deliver subject' | cut -c1-600 | sort -u | head -40
echo FULL-BEGIN; (cat "$D/table"; python3 -I - "$D" <<'P'
import json, sys
d = sys.argv[1]; fails = set()
rows = [json.loads(l) for l in open(d + "/new.json", errors="replace") if l.startswith("{")]
for e in rows:
    if e.get("Action") == "fail" and e.get("Test"): fails.add((e["Package"], e["Test"]))
for e in rows:
    if e.get("Action") == "output" and (e.get("Package"), e.get("Test")) in fails: sys.stdout.write(e["Output"])
P
) | gzip -9c | base64 -w 180; echo FULL-END
grep -q '^\(RED\|BUILD\)' "$D/table" && exit 1
exit 0
