rm -f zz-loop.sh
git status --short | head -5; echo "tree $(git rev-parse HEAD^{tree}) parent $(git rev-parse HEAD^)"
cd packages/envoy
run() { n=$1; par=$2; shift 2; echo "== $n"; go test -count=1 -json -tags testhooks -timeout 40m -parallel $par "$@" > /tmp/$n.json 2>/tmp/$n.err; echo "exit $?"; python3 - /tmp/$n.json <<'P'
import json, sys
top, sub, fails, out, pk = {}, {"pass": 0, "fail": 0, "skip": 0}, [], {}, []
for line in open(sys.argv[1], errors="replace"):
    try: e = json.loads(line)
    except ValueError: print("TEXT", line[:300].rstrip()); continue
    t, a = e.get("Test"), e.get("Action")
    if a == "output": out.setdefault(t, []).append(e["Output"])
    elif a == "build-output": print("BUILD", e["Output"][:300].rstrip())
    elif a in sub:
        if t is None: pk.append((e["Package"].split("internal/dispatch/")[-1], a, e.get("Elapsed")))
        elif "/" in t: sub[a] += 1
        else: top.setdefault(a, []).append(t)
        if a == "fail" and t: fails.append(t)
print("packages", pk); print("tests", {k: len(v) for k, v in top.items()}, "subtests", sub)
for t in top.get("skip", []): print("SKIP", t, next((o.strip()[:160] for o in out.get(t, []) if "_test.go:" in o), ""))
for t in fails:
    print("FAIL", t)
    for o in [o for o in out.get(t, []) if "_test.go:" in o or ".go:" in o][:5]: print("    ", o.strip()[:420])
named = ["TestWorkflowNoticesListCarriedAndNewCommentsOnce", "TestAPageOfLiveEventsIsReadUnderTheRowRules", "TestBroadcastReadsLegacyUnpositionedRecipientsByCreatedAtAndID", "TestCanonicalPlacementReadsParentAndKnownAbsentProject", "TestWriterPlacementDistinguishesCredentialRecipientAndUnknownProject"]
for a, ts in top.items():
    for t in ts:
        if t in named: print("NAMED", t, a)
P
tail -3 /tmp/$n.err | cut -c1-300; }
run repair-store 5 ./internal/dispatch/store
