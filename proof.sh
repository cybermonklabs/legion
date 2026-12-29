#!/usr/bin/env bash
# lines.sh: every test of internal/daemon and internal/workflow whose file touches a listing or a
# reconcile, and every test of the other packages below, on this tree and on the base. Each run of a test is a process of its own with NATS servers
# of its own. A test that is red on either tree runs three more times on both, and the comparison is by
# failing line and message, not by name alone.
set -u
ROOT=$PWD; mkdir -p "${TMPDIR:=/tmp}"; W=$(mktemp -d -p "$TMPDIR"); P=5b688b7b7cd5f1661ff6c033378614d739cb65ef; PAR=${PAR:-12}; PER=3; read -r SH OF <<<"${SHARD:-0 1}"
trap 'kill $(jobs -p) 2>/dev/null' EXIT
git fetch -q --depth 1 https://github.com/cybermonklabs/legion.git "$P" || exit 2
mkdir "$W/base" && git archive "$P" | tar -x -C "$W/base" || exit 2
PKGS='api projection store'
# The daemon's tests that lines.sh leaves out although their file touches NATS or starts the daemon.
R='workflowNATS|workflowConfig|workflowJetStream|testnats|jetstream|nats\.|bootEnviron|NatsURL|\brun\(ctx|intake\.Open|consumers|Consumers'
K='reconcile|[lL]isting|ListIssues|board\.lists|newBusRig|newLiveProof|OpenConsumers|openWorkflow|bootClaimConsumers|writeBoard|repositoryRig|DispatchPosition|DispatchTarget|catchUp|holdRelease|pollHold|startDaemon|bootsOn|booted'
go -C packages/daemon build -o "$W/nats-server" github.com/nats-io/nats-server/v2 || { echo "== no nats-server"; exit 2; }
for i in $(seq 0 $((PAR*PER-1))); do "$W/nats-server" -a 127.0.0.1 -p $((24000+i)) -m $((26000+i)) -js -sd "$W/js/$i" > "$W/nats-$i.log" 2>&1 & done
for i in $(seq 0 $((PAR*PER-1))); do for t in $(seq 60); do curl -sf -o /dev/null "http://127.0.0.1:$((26000+i))/healthz" && break; sleep 0.5; [ "$t" = 60 ] && { echo "== nats-server $i did not start"; exit 2; }; done; done
unset LEGION_TEST_NATS_URL LEGION_TEST_NATS_MONITOR_URL
tree() { [ "$1" = h1 ] && echo "$ROOT" || echo "$W/base"; }
for w in h1 base; do for p in $PKGS; do
  d=$W/$w-$p; mkdir -p "$d"; t=$(tree $w)/packages/daemon/internal/$p
  (cd "$(tree $w)/packages/daemon" && go test -vet=off -c -o "$d/bin" "./internal/$p") || { echo "== $w $p does not build"; exit 2; }
  (cd "$t" && if [ $p = daemon ]; then grep -LE "$K" *_test.go | xargs grep -lE "$R"; else grep -lE "intake_failures|IntakeFailure|IntakeMessage|IntakeGiveUp" *_test.go; fi | xargs grep -hoE '^func Test[A-Za-z0-9_]+' | sed 's/^func //' | { cat; [ $p = daemon ] && echo TestRunRefusesToBootWithoutTheNotificationStream; } | sort -u) > "$d/names"
  (cd "$t" && "$d/bin" -test.list '.*') | grep '^Test' | sort -u | comm -12 - "$d/names" | awk -v s="$SH" -v n="$OF" "NR%n==s" > "$d/run"
  echo "== $w $p: $(wc -l < "$d/run") tests"
done; done
cat > "$W/one.sh" <<O
n=\$1 w=\$2 p=\$3 i=\$4; t=$ROOT; [ \$w = base ] && t=$W/base; o=$W/\$w-\$p/\$n.\$i u= m=
for k in \$(seq 0 $((PER-1))); do s=\$((SLOT*$PER+k)); u=\$u,nats://127.0.0.1:\$((24000+s)); m=\$m,http://127.0.0.1:\$((26000+s)); done
export LEGION_TEST_NATS_URLS=\${u#,} LEGION_TEST_NATS_MONITOR_URLS=\${m#,}
cd "\$t/packages/daemon/internal/\$p" && $W/\$w-\$p/bin -test.v -test.timeout 400s -test.run "^\$n\\\$" > "\$o" 2>&1; echo \$? > "\$o.exit"; python3 $W/say.py "\$w" "\$p" "\$n" "\$i" "\$o"
O
cat > "$W/say.py" <<'Y'
import json, re, sys
w, p, n, i, o = sys.argv[1:]
text = open(o, errors="replace").read().replace("\x16", ""); red = open(o + ".exit").read().strip()
r = {"w": w, "p": p, "n": n, "i": int(i), "x": int(red), "t": "read notification stream target" in text or "read Dispatch consumer position" in text}
if red != "0":
    skip = re.compile(r": the daemon (answered /healthz|.s log)|testnats: waiting|sqlcheck")
    def norm(s):
        for a, b in ((r"\d{4}-\d\d-\d\dT[\d:.]+Z?", "TIME"), (r"\bT[A-F0-9]{8,9}D\b", "PROJECT"), (r"\b[0-9a-f]{8}-[0-9a-f-]{27}\b", "UUID"),
                     (r"\b\d+(\.\d+)?(ns|µs|ms|s|m)\b", "DUR"), (r"127\.0\.0\.1:\d+", "ADDR"), (r"0x[0-9a-f]+", "PTR"), (r"/work/\S*", "PATH"), (r"\d{6,}", "NUM")):
            s = re.sub(a, b, s)
        return s[:260]
    r["f"] = sorted(set(re.findall(r"--- FAIL: (\S+)", text)))[:12]
    r["l"] = list(dict.fromkeys(norm(m.group(1)) for m in re.finditer(r"^\s+(\S+_test\.go:\d+: .*)$", text, re.M) if not skip.search(m.group(1))))[:14]
    r["c"] = [norm(l) for l in text.splitlines() if l.startswith("panic:")][:1]
sys.stdout.write("RUN " + json.dumps(r) + "\n")
Y
go_() { xargs -P "$1" -L1 --process-slot-var=SLOT bash "$W/one.sh"; }
date -u +"== %T first runs"
for w in h1 base; do for p in $PKGS; do sed "s|\$| $w $p 1|" "$W/$w-$p/run"; done; done | sort | go_ "$PAR"
for p in $PKGS; do for w in h1 base; do grep -L '^0$' "$W/$w-$p"/*.1.exit 2>/dev/null; done | sed 's|.*/||; s|\.1\.exit$||' | sort -u > "$W/red-$p"; echo "== $p: $(wc -l < "$W/red-$p") tests red on one tree or both"; done
date -u +"== %T repeats"
for i in 2 3 4; do for p in $PKGS; do for w in h1 base; do comm -12 "$W/red-$p" "$W/$w-$p/run" | sed "s|\$| $w $p $i|"; done; done; done | go_ "$PAR"
date -u +"== %T end"
