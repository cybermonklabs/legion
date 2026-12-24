# INFRA-9586 round 2: negative controls and evidence scripts

Head ef808e8fe6e2467005d4c43de286b5ce073a5fe6. Each control is the committed file with one rule removed, run with go test -overlay against the case named in r9-controls.py / r10-controls.py.

## b5b-stop-releases-prefix (r9-controls)

```diff
--- internal/dispatch/outbox/batch.go	2026-12-24 12:39:49.455666445 +0000
+++ batch.go	2026-12-24 14:09:47.624131025 +0000
@@ -882,15 +882,8 @@
 			continue
 		}
 		if ctx.Err() != nil {
-			for _, run := range runs {
-				<-run.done
-			}
 			for len(inflight) > 0 {
-				if index, err, ok := firstAnswered(inflight); ok {
-					received(index, err)
-				} else {
-					settle(0, ctx.Err())
-				}
+				settle(0, ctx.Err())
 			}
 			break
 		}
```

## batch-refusals-without-pin (r9-controls)

```diff
--- internal/bus/window_batch.go	2026-12-24 13:19:56.289535540 +0000
+++ window_batch.go	2026-12-24 14:13:05.255038063 +0000
@@ -103,9 +103,6 @@
 func (w *window) BatchRefusals(items []BatchItem) []error {
 	refusals := make([]error, len(items))
 	refusal := w.expired()
-	if refusal == nil {
-		refusal = w.pinToSend()
-	}
 	if refusal != nil {
 		for i := range refusals {
 			refusals[i] = refusal
```

## core-first-send-not-refused (r9-controls)

```diff
--- internal/bus/nats.go	2026-12-24 13:19:32.520546721 +0000
+++ nats.go	2026-12-24 14:12:21.692058554 +0000
@@ -1214,7 +1214,7 @@
 	reconnects := reconnectsOf(conn)
 	*subscription = next
 	subscription.sentOn, subscription.sentReconnects = conn, reconnects
-	subscription.refused = next.transport == coreSubscription
+	subscription.refused = false
 	subscription.binding = make(chan struct{})
 	c.subscriptionsMu.Unlock()
 	if replaced != nil {
```

## fwd-request-on-inbox (r9-controls)

```diff
--- internal/bus/async.go	2026-12-24 12:37:34.987729469 +0000
+++ fwd_async.go	2026-12-24 13:25:29.710378901 +0000
@@ -394,7 +394,7 @@
 		return nil, err
 	}
 	ended := w.lifeEnded()
-	msg.Reply = w.conn.NewInbox()
+	msg.Reply = nats.NewInbox()
 	replies := make(chan *nats.Msg, requestReplies)
 	inboxSub, err := w.conn.ChanSubscribe(msg.Reply, replies)
 	if err != nil {
```

## m24-no-inbox-prefix (r9-controls)

```diff
--- cmd/dispatch/outbox_connection.go	2026-12-24 13:05:11.820951582 +0000
+++ m24_outbox_connection.go	2026-12-24 13:25:29.705378903 +0000
@@ -31,7 +31,7 @@
 
 func dialOutbox(urls []string, lookup func(string) (string, bool), machineID string, extra ...bus.ConnectOption) (*outboxConnection, error) {
 	inbox := natsgrant.DispatchOutboxInbox(machineID)
-	options := append(serverClient(bus.WithEnvironment(lookup), bus.WithName("dispatch-outbox"), bus.WithInboxPrefix(inbox)), extra...)
+	options := append(serverClient(bus.WithEnvironment(lookup), bus.WithName("dispatch-outbox")), extra...)
 	client, err := bus.Connect(urls, options...)
 	if err != nil {
 		return nil, err
```

## m27-healthz-ignores-refusal (r9-controls)

```diff
--- cmd/dispatch/startup_healthz.go	2026-12-24 12:55:15.791231781 +0000
+++ startup_healthz.go	2026-12-24 12:57:24.070171476 +0000
@@ -215,7 +215,7 @@
 			serviceTokensOK = &discovered
 		}
 		<-filesProbed
-		ok := databaseOK && outboxRefused == nil
+		ok := databaseOK
 		status := http.StatusOK
 		if !ok {
 			status = http.StatusServiceUnavailable
```

## m28-readiness-follows-connection (r9-controls)

```diff
--- cmd/dispatch/outbox_connection.go	2026-12-24 13:05:11.820951582 +0000
+++ outbox_connection.go	2026-12-24 13:07:45.615879258 +0000
@@ -63,7 +63,7 @@
 }
 
 func (c *outboxConnection) refusal() error {
-	if c == nil || !c.refused.Load() {
+	if c == nil || c.CoreSubOK() {
 		return nil
 	}
 	return fmt.Errorf("%w: %s", errOutboxInboxRefused, c.probe)
```

## m8-no-version-gate (r9-controls)

```diff
--- internal/bus/window_batch.go	2026-12-24 13:19:56.289535540 +0000
+++ window_batch.go	2026-12-24 14:00:05.777404716 +0000
@@ -387,7 +387,6 @@
 	c.batchVersionMu.Unlock()
 	major, minor, patch, prerelease, ok := natsversion.Parse(version)
 	if !ok || major < 2 || (major == 2 && (minor < 14 || (minor == 14 && patch == 0 && prerelease))) {
-		return ErrServerTakesNoBatch
 	}
 	w.batchGateMu.Lock()
 	defer w.batchGateMu.Unlock()
```

## m9-no-gate (r9-controls)

```diff
--- internal/bus/window_batch.go	2026-12-24 13:19:56.289535540 +0000
+++ window_batch.go	2026-12-24 14:02:58.648323400 +0000
@@ -358,6 +358,7 @@
 }
 
 func (w *window) batchGate(ctx context.Context, wait time.Duration) error {
+	return nil
 	c := w.client
 	c.batchVersionMu.Lock()
 	if c.batchVersionLife != w.lifeEnded() || c.batchVersion == "" {
```

## revert-one-chunk (r9-controls)

```diff
--- internal/dispatch/outbox/message_ids.go	2026-12-24 12:37:56.617719331 +0000
+++ message_ids.onechunk.go	2026-12-24 12:41:59.381605550 +0000
@@ -369,8 +369,6 @@
 				return err
 			}
 		}
-		if len(ids) < revertChunk {
-			return nil
-		}
+		return nil
 	}
 }
```

## rlock-no-idle-bound (r9-controls)

```diff
--- internal/dispatch/outbox/message_ids.go	2026-12-24 12:37:56.617719331 +0000
+++ message_ids.nobound.go	2026-12-24 12:41:59.374605553 +0000
@@ -251,9 +251,6 @@
 // holds the lock loses its session within that bound, and the revert after a take
 // (revertAfterTake), which waits for the lock, goes on.
 func RecordMessageIDCutoff(ctx context.Context, tx pgx.Tx) error {
-	if _, err := tx.Exec(ctx, agreementIdleBound); err != nil {
-		return fmt.Errorf("bound the agreement's idle time: %w", err)
-	}
 	if err := lockMessageIDState(ctx, tx); err != nil {
 		return err
 	}
```

## start-serves-before-first-read (r9-controls)

```diff
--- cmd/dispatch/outbox_connection.go	2026-12-24 13:05:11.820951582 +0000
+++ outbox_connection.go	2026-12-24 13:07:45.616879258 +0000
@@ -37,7 +37,6 @@
 		return nil, err
 	}
 	c := &outboxConnection{Client: client, probe: inbox + ".ready", changed: make(chan struct{})}
-	c.refused.Store(true)
 	if _, err := client.SubscribeCore(c.probe, func(*nats.Msg) {}); err != nil {
 		client.Close()
 		return nil, fmt.Errorf("subscribe %s: %w", c.probe, err)
```

## batch-refusals-without-pin (r10-controls)

```diff
--- internal/bus/window_batch.go	2026-12-24 13:19:56.289535540 +0000
+++ window_batch.go	2026-12-24 14:57:22.779765374 +0000
@@ -103,9 +103,6 @@
 func (w *window) BatchRefusals(items []BatchItem) []error {
 	refusals := make([]error, len(items))
 	refusal := w.expired()
-	if refusal == nil {
-		refusal = w.pinToSend()
-	}
 	if refusal != nil {
 		for i := range refusals {
 			refusals[i] = refusal
```

## core-first-send-not-refused (r10-controls)

```diff
--- internal/bus/nats.go	2026-12-24 14:43:11.188169964 +0000
+++ nats.go	2026-12-24 14:56:50.779780627 +0000
@@ -1214,7 +1214,7 @@
 	reconnects := reconnectsOf(conn)
 	*subscription = next
 	subscription.sentOn, subscription.sentReconnects = conn, reconnects
-	subscription.refused = next.transport == coreSubscription
+	subscription.refused = false
 	subscription.binding = make(chan struct{})
 	c.subscriptionsMu.Unlock()
 	if replaced != nil {
```

## r9-controls.py

```
#!/usr/bin/env python3
"""Round 2's negative controls at the committed head: each mutant is the head's file with one rule
removed (its diff is saved beside it), run against the case it must fail, one go command at a time."""
import json
import os
import pathlib
import subprocess
import sys

head, out = sys.argv[1], pathlib.Path(sys.argv[2])
root = pathlib.Path("/legion/scratch/tmp/infra9586-r3/packages/envoy")
lock = "/legion/scratch/tmp/infra9586/go.lock"
out.mkdir(parents=True, exist_ok=True)
at = subprocess.run(["git", "-C", str(root), "rev-parse", "HEAD"], capture_output=True, text=True).stdout.strip()
jjat = subprocess.run(["jj", "-R", str(root.parent.parent), "log", "-r", "@-", "--no-graph", "-T", "commit_id"], capture_output=True, text=True).stdout.strip()
if jjat != head:
    sys.exit(f"@- is {jjat}, want {head}")


def mutate(name, rel, old, new):
    src = (root / rel).read_text()
    if src.count(old) != 1:
        sys.exit(f"{name}: the text to replace occurs {src.count(old)} times in {rel}")
    d = out / name
    d.mkdir(exist_ok=True)
    target = d / pathlib.Path(rel).name
    target.write_text(src.replace(old, new))
    subprocess.run(f"diff -u {root / rel} {target} > {d / 'mutation.diff'}", shell=True)
    overlay = d / "overlay.json"
    overlay.write_text(json.dumps({"Replace": {str(root / rel): str(target)}}))
    return overlay


def reuse(name, path):
    spec = json.loads(pathlib.Path(path).read_text())
    d = out / name
    d.mkdir(exist_ok=True)
    for k, v in spec["Replace"].items():
        subprocess.run(f"diff -u {k} {v} > {d / 'mutation.diff'}", shell=True)
    overlay = d / "overlay.json"
    overlay.write_text(json.dumps(spec))
    return overlay


def run(name, overlay, pkg, tests, *extra, env=None):
    pattern = "^(" + "|".join(tests) + ")$"
    report = out / f"{name}.json"
    cmd = ["flock", lock, "go", "test", f"-overlay={overlay}", "-count=1", "-json", "-run", pattern, *extra, pkg]
    e = dict(os.environ, DISPATCH_TEST_DATABASE_URL=os.environ["LEGION_TEST_PG_DSN"], **(env or {}))
    with open(report, "w") as f:
        code = subprocess.run(cmd, cwd=root, stdout=f, stderr=subprocess.STDOUT, env=e).returncode
    results, lines = {}, []
    for line in report.read_text().splitlines():
        try:
            ev = json.loads(line)
        except ValueError:
            continue
        t = ev.get("Test")
        if t and "/" not in t and ev.get("Action") in ("pass", "fail", "skip"):
            results[t] = ev["Action"]
        o = ev.get("Output", "")
        if "_test.go:" in o and ("want" in o or "FAIL" in o):
            lines.append(o.strip())
    print(f"{name}: exit={code} {results}")
    for l in lines[:3]:
        print(f"    {l[:400]}")
    sys.stdout.flush()


outbox, bus, dispatch = "./internal/dispatch/outbox/", "./internal/bus/", "./cmd/dispatch/"
m8 = mutate("m8-no-version-gate", "internal/bus/window_batch.go", "\t\treturn ErrServerTakesNoBatch\n\t}\n\tw.batchGateMu.Lock()", "\t}\n\tw.batchGateMu.Lock()")
run("m8-no-version-gate", m8, outbox, ["TestAnOldServerGetsNoFastBatch", "TestAnOldServerWhoseStreamReportsNoAllowBatchedGetsNoFastBatch"], "-parallel", "1")
m9 = mutate("m9-no-gate", "internal/bus/window_batch.go", "func (w *window) batchGate(ctx context.Context, wait time.Duration) error {\n", "func (w *window) batchGate(ctx context.Context, wait time.Duration) error {\n\treturn nil\n")
run("m9-no-gate", m9, outbox, ["TestAnOldServerGetsNoFastBatch", "TestAnOldServerWhoseStreamReportsNoAllowBatchedGetsNoFastBatch"], "-parallel", "1")
run("m24-no-inbox-prefix", reuse("m24-no-inbox-prefix", "/legion/scratch/tmp/forge-overlays.Dq3odR/m24.json"), dispatch, ["TestASessionsForgedCommitAnswerCountsNoOutboxEventPublished"])
run("fwd-request-on-inbox", reuse("fwd-request-on-inbox", "/legion/scratch/tmp/forge-overlays.Dq3odR/fwd.json"), dispatch, ["TestASessionsForgedCommitAnswerCountsNoOutboxEventPublished"])
run("m27-healthz-ignores-refusal", reuse("m27-healthz-ignores-refusal", "/legion/scratch/tmp/tmp.nVgnQ1yh9M/overlay.json"), dispatch, ["TestAStartingDispatchWhoseInboxIsRefusedNeverAnswersReady", "TestTheOutboxSendsNothingWhileItsInboxIsRefused"])
run("m28-readiness-follows-connection", reuse("m28-readiness-follows-connection", "/legion/scratch/tmp/mutant28-v90c5jvx/overlay.json"), dispatch, ["TestALostOutboxConnectionLeavesDispatchReady"])
run("start-serves-before-first-read", reuse("start-serves-before-first-read", "/legion/scratch/tmp/startgate-iu3qcmme/overlay.json"), dispatch, ["TestAStartingDispatchWhoseInboxIsRefusedNeverAnswersReady"])
b5b = mutate("b5b-stop-releases-prefix", "internal/dispatch/outbox/batch.go",
             "\t\t\tfor _, run := range runs {\n\t\t\t\t<-run.done\n\t\t\t}\n\t\t\tfor len(inflight) > 0 {\n\t\t\t\tif index, err, ok := firstAnswered(inflight); ok {\n\t\t\t\t\treceived(index, err)\n\t\t\t\t} else {\n\t\t\t\t\tsettle(0, ctx.Err())\n\t\t\t\t}\n\t\t\t}\n",
             "\t\t\tfor len(inflight) > 0 {\n\t\t\t\tsettle(0, ctx.Err())\n\t\t\t}\n")
run("b5b-stop-releases-prefix", b5b, outbox, ["TestAStoppedPassRecordsEveryAnswerItsLaneBatchGives"])
run("rlock-no-idle-bound", reuse("rlock-no-idle-bound", "/legion/scratch/tmp/infra9586-outbox-ctl.aTK3/nobound.json"), outbox, ["TestAnAgreementLeftOpenFreesTheStateRowWithinTheOutboxsIdleBound"])
run("revert-one-chunk", reuse("revert-one-chunk", "/legion/scratch/tmp/infra9586-outbox-ctl.aTK3/onechunk.json"), outbox, ["TestTheRevertRewritesEveryRowTheOutboxCanSendAndNoOther"])
first = mutate("core-first-send-not-refused", "internal/bus/nats.go", "\tsubscription.refused = next.transport == coreSubscription\n", "\tsubscription.refused = false\n")
run("core-first-send-not-refused", first, bus, ["TestTheCoreSubscriptionReadsRefusedUntilTheServerConfirmsIt"], "-race", env={"CGO_ENABLED": "1"})
nopin = mutate("batch-refusals-without-pin", "internal/bus/window_batch.go", "\tif refusal == nil {\n\t\trefusal = w.pinToSend()\n\t}\n", "")
run("batch-refusals-without-pin", nopin, bus, ["TestAFastBatchChecksItsSizesAgainstTheConnectionItPins"], "-race", env={"CGO_ENABLED": "1"})
print("DONE")
```

## r10-controls.py

```
#!/usr/bin/env python3
"""Round 2's negative controls at the committed head: each mutant is the head's file with one rule
removed (its diff is saved beside it), run against the case it must fail, one go command at a time."""
import json
import os
import pathlib
import subprocess
import sys

head, out = sys.argv[1], pathlib.Path(sys.argv[2])
root = pathlib.Path("/legion/scratch/tmp/infra9586-r3/packages/envoy")
lock = "/legion/scratch/tmp/infra9586/go.lock"
out.mkdir(parents=True, exist_ok=True)
at = subprocess.run(["git", "-C", str(root), "rev-parse", "HEAD"], capture_output=True, text=True).stdout.strip()
jjat = subprocess.run(["jj", "-R", str(root.parent.parent), "log", "-r", "@-", "--no-graph", "-T", "commit_id"], capture_output=True, text=True).stdout.strip()
if jjat != head:
    sys.exit(f"@- is {jjat}, want {head}")


def mutate(name, rel, old, new):
    src = (root / rel).read_text()
    if src.count(old) != 1:
        sys.exit(f"{name}: the text to replace occurs {src.count(old)} times in {rel}")
    d = out / name
    d.mkdir(exist_ok=True)
    target = d / pathlib.Path(rel).name
    target.write_text(src.replace(old, new))
    subprocess.run(f"diff -u {root / rel} {target} > {d / 'mutation.diff'}", shell=True)
    overlay = d / "overlay.json"
    overlay.write_text(json.dumps({"Replace": {str(root / rel): str(target)}}))
    return overlay


def reuse(name, path):
    spec = json.loads(pathlib.Path(path).read_text())
    d = out / name
    d.mkdir(exist_ok=True)
    for k, v in spec["Replace"].items():
        subprocess.run(f"diff -u {k} {v} > {d / 'mutation.diff'}", shell=True)
    overlay = d / "overlay.json"
    overlay.write_text(json.dumps(spec))
    return overlay


def run(name, overlay, pkg, tests, *extra, env=None):
    pattern = "^(" + "|".join(tests) + ")$"
    report = out / f"{name}.json"
    cmd = ["flock", lock, "go", "test", f"-overlay={overlay}", "-count=1", "-json", "-run", pattern, *extra, pkg]
    e = dict(os.environ, DISPATCH_TEST_DATABASE_URL=os.environ["LEGION_TEST_PG_DSN"], **(env or {}))
    with open(report, "w") as f:
        code = subprocess.run(cmd, cwd=root, stdout=f, stderr=subprocess.STDOUT, env=e).returncode
    results, lines = {}, []
    for line in report.read_text().splitlines():
        try:
            ev = json.loads(line)
        except ValueError:
            continue
        t = ev.get("Test")
        if t and "/" not in t and ev.get("Action") in ("pass", "fail", "skip"):
            results[t] = ev["Action"]
        o = ev.get("Output", "")
        if "_test.go:" in o and ("want" in o or "FAIL" in o):
            lines.append(o.strip())
    print(f"{name}: exit={code} {results}")
    for l in lines[:3]:
        print(f"    {l[:400]}")
    sys.stdout.flush()


outbox, bus, dispatch = "./internal/dispatch/outbox/", "./internal/bus/", "./cmd/dispatch/"
first = mutate("core-first-send-not-refused", "internal/bus/nats.go", "\tsubscription.refused = next.transport == coreSubscription\n", "\tsubscription.refused = false\n")
run("core-first-send-not-refused", first, bus, ["TestTheCoreSubscriptionReadsRefusedUntilTheServerConfirmsIt"], "-race", env={"CGO_ENABLED": "1"})
nopin = mutate("batch-refusals-without-pin", "internal/bus/window_batch.go", "\tif refusal == nil {\n\t\trefusal = w.pinToSend()\n\t}\n", "")
run("batch-refusals-without-pin", nopin, bus, ["TestAFastBatchChecksItsSizesAgainstTheConnectionItPins"], "-race", env={"CGO_ENABLED": "1"})
print("DONE")
```

## r9-evidence.sh

```
#!/usr/bin/env bash
# Round 2 (second return) evidence: every test of each test file this change adds or edits in the packages it
# reaches, at the committed head, one go command at a time.
set -uo pipefail
head=${1:?head sha}
main=${2:?main sha}
E=${3:?evidence directory}
W=${4:?workspace}
mkdir -p "$E"
at=$(jj -R "$W" log -r @- --no-graph -T commit_id)
[ "$at" = "$head" ] || { echo "@- is $at, want $head"; exit 2; }
jj -R "$W" diff --summary --no-pager >"$E/tree-vs-head.txt"
[ -s "$E/tree-vs-head.txt" ] && { echo "working copy differs from head:"; cat "$E/tree-vs-head.txt"; exit 2; }
base=$(git -C "$W" merge-base "$head" "$main")
echo "merge-base $base" >"$E/base.txt"
cd "$W/packages/envoy"
export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
legacy=/legion/scratch/tmp/wstream.i4d3/nats-server-v2.10.29-linux-amd64/nats-server
summary() {
  jq -r 'select(.Test != null and (.Test|contains("/")|not) and (.Action=="pass" or .Action=="fail" or .Action=="skip")) | .Action' "$E/$1.json" | sort | uniq -c | tr '\n' ' '
  echo
  jq -r 'select(.Action=="fail" and .Test!=null) | .Test' "$E/$1.json" | head -n 12 | sed 's/^/    FAIL /'
}
row() { # label package pattern [go test args...]
  local label=$1 pkg=$2 pat=$3
  shift 3
  echo "go test $* -count=1 -json -run '$pat' $pkg" >"$E/$label.command"
  flock /legion/scratch/tmp/infra9586/go.lock go test "$@" -count=1 -json -run "$pat" "$pkg" >"$E/$label.json" 2>"$E/$label.stderr"
  echo "exit=$?" >"$E/$label.exit"
  local import=${pkg#./}
  bash scripts/database-skips.sh --report "$E/$label.json" -run="$pat" --package "github.com/sjawhar/envoy/${import%/}" >"$E/$label.skips" 2>&1
  printf '%s %s %s | ' "$label" "$(cat "$E/$label.exit")" "$(tail -n 1 "$E/$label.skips" | sed 's/^.*\(database_skips=[0-9]*\).*$/\1/')"
  summary "$label"
}
changed() { # package dir relative to packages/envoy: test files this change adds or edits there
  git -C "$W" diff --name-only --diff-filter=AM "$base" "$head" -- "packages/envoy/$1/*_test.go" | sed 's#^packages/envoy/##' | while read -r f; do
    case "$(head -n 3 "$f")" in *'//go:build'*) ;; *) echo "$f" ;; esac
  done
}
names() { for f in "$@"; do grep -ho '^func Test[A-Za-z0-9_]*' "$f" | sed 's/func //'; done | sort -u | paste -sd'|'; }
alone='TestABatchCutOffInFlightKeepsItsOrder|TestOnlyOneOutboxPublishesAtATime|TestAHolderWhoseRecordFindsTheHoldAnothersStopsItsRenewal|TestTheLostLineIsWrittenBeforeTheReleaseAndDatesTheStop|TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond'
outbox=$(names $(changed internal/dispatch/outbox) internal/dispatch/outbox/owner_lane_test.go | tr '|' '\n' | grep -v -x -E "$alone" | paste -sd'|')
echo "outbox tests: $(echo "$outbox" | tr '|' '\n' | wc -l)" >"$E/outbox-count.txt"
row c-burst-window200 ./internal/dispatch/outbox/ '^(TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond)$' -parallel 1 -timeout 900s
O1=$(mktemp -d /legion/scratch/tmp/infra9586-w1.XXXXXX)
sed 's/box.deps.LaneWindow = 200$/box.deps.LaneWindow = 1/' internal/dispatch/outbox/lane_window_test.go >"$O1/lane_window_test.go"
diff internal/dispatch/outbox/lane_window_test.go "$O1/lane_window_test.go" >"$E/window1-overlay.diff"
printf '{"Replace":{"%s":"%s"}}' "$PWD/internal/dispatch/outbox/lane_window_test.go" "$O1/lane_window_test.go" >"$O1/window1.json"
row c-burst-window1-control ./internal/dispatch/outbox/ '^(TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond)$' -overlay="$O1/window1.json" -parallel 1 -timeout 900s
jq -r 'select(.Action=="output" and (.Output|test("T\\([0-9]+\\)="))) | .Output' "$E/c-burst-window200.json" "$E/c-burst-window1-control.json" | tr -d '\n'
echo
row c-order-outbox ./internal/dispatch/outbox/ "^($outbox)\$" -parallel 2 -timeout 2400s
row c-order-outbox-alone ./internal/dispatch/outbox/ "^(${alone%|TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond})\$" -parallel 1 -timeout 1800s
TESTNATS_SERVER_2_10_29=$legacy row c-order-outbox-210 ./internal/dispatch/outbox/ '^(TestAnOldServerGetsNoFastBatchOnThe210Image)$' -tags natslive -timeout 600s
row natsgrant ./natsgrant/ "^($(names $(changed natsgrant)))\$" -timeout 600s
dispatch=$(names $(changed cmd/dispatch | grep -v -x 'cmd/dispatch/outbox_connection_live_test.go'))
row c-order-dispatch ./cmd/dispatch/ "^($dispatch|TestShutdownWaitsForTheOutboxToReleaseThePublisherHold|TestAnAcknowledgedSendIsObservedInTheSendHistogram|TestHealthzReportsAnUnstampedCommitAsNull|TestConfigCheckIgnoresVariablesOutsideTheTable|TestTheStoreCensusHoldsThisChildsKindsToAServerSeededDatabase)\$" -parallel 2 -timeout 2400s
row c-order-dispatch-forged ./cmd/dispatch/ "^($(names cmd/dispatch/outbox_connection_live_test.go))\$" -parallel 1 -timeout 1200s
CGO_ENABLED=1 row bus-branch-files ./internal/bus/ "^($(names $(changed internal/bus)))\$" -race -parallel 2 -timeout 1800s
lane=$( { awk '/^func Test/{name=$2; sub(/\(.*/,"",name)} /CoreSubOK|ResendRefusedCore|checkRoleLane|roleLaneInactive|SubscribeCore|checkSelfHealth|runSelfHealthMonitor/{if(name!="")print name}' cmd/listener/main_test.go; names cmd/listener/self_health_role_lane_order_test.go cmd/listener/self_health_role_lane_test.go | tr '|' '\n'; } | sort -u | paste -sd'|')
row listener-role-lane ./cmd/listener/ "^($lane)\$" -parallel 2 -timeout 1200s
TESTNATS_SERVER_2_10_29=$legacy row c-stream-210 ./internal/bus/legacycap/ '^(TestTheListenerServesTheStreamOnA210ServerAsAtTheBase|TestOwningStreamHandlesTheLegacyConsumerCap)$' -tags natslive -timeout 600s
row duty ./internal/dispatch/duty/ "^($(names $(changed internal/dispatch/duty)))\$" -timeout 600s
row events ./internal/dispatch/events/ "^($(names $(changed internal/dispatch/events)))\$" -timeout 600s
delivery=$( { names $(changed internal/dispatch/delivery) | tr '|' '\n'; grep -l -E 'dayLongHoldRows|heldTake|leftAtRead|holdReads|startHolderAndStandby' internal/dispatch/delivery/*_test.go | xargs grep -h -B0 '^func Test' | sed 's/func //; s/(.*//'; } | sort -u | paste -sd'|')
row delivery ./internal/dispatch/delivery/ "^($delivery)\$" -parallel 2 -timeout 1800s
row processes ./internal/dispatch/processes/ "^($(names $(changed internal/dispatch/processes)))\$" -timeout 600s
row fakes-api ./internal/dispatch/api/ "^($(names $(changed internal/dispatch/api)))\$" -parallel 2 -timeout 1200s
row fakes-deliveryaudit ./internal/dispatch/deliveryaudit/ "^($(names $(changed internal/dispatch/deliveryaudit)))\$" -timeout 600s
row fakes-graphcensus ./internal/dispatch/graphcensus/ "^($(names $(changed internal/dispatch/graphcensus)))\$" -timeout 600s
guard='TestMigrationSetTakesNumbersThenTimestamps|TestTheAddedAndMergedMigrationsAgreeInBothOrders|TestTheApplyOrderSeedWritesRowsIntoEveryTable|TestEveryMigrationFileIsEmbedded|TestTheEmbeddedMigrationsPassEveryCheckLoadMakes|TestEveryDownFileRestoresTheSchemaBeforeItsUp|TestEveryConnectionOfTheOutboxPoolEndsATransactionLeftIdle|TestTheMessageIDMigrationKeepsLegacyEventsValuelessWithoutRewritingThem|TestTheMessageIDSchemaRefusesUnknownFormsAndNewFormsWithoutAValue|TestTheMessageIDCutoffStartsUnsetAndAdmitsOnlyOneCompleteState'
DISPATCH_MIGRATION_BASE=$main row store-guardrails ./internal/dispatch/store/ "^($guard)\$" -parallel 1 -timeout 1800s
tb=/legion/scratch/tmp/infra9586-dispatch-base-${main:0:8}
if [ ! -f "$tb/COMMIT" ]; then
  git -C "$W" archive -o "/legion/scratch/tmp/infra9586-base-src-${main:0:8}.tar" "$main"
  flock /legion/scratch/tmp/infra9586/go.lock env -u GOWORK bash scripts/build-dispatch-build.sh --commit "$main" --archive "/legion/scratch/tmp/infra9586-base-src-${main:0:8}.tar" --out "$tb" --receipt "$E/base.receipt" >"$E/base-build.log" 2>&1
  echo "base-build exit=$? $(cat "$tb/COMMIT" 2>/dev/null)"
fi
env -u GOWORK -u ENVOY_TEST_BINARIES -u DISPATCH_CURRENT_COMMIT DISPATCH_TEST_LAZY_TEMPLATES=1 DISPATCH_PREVIOUS_BUILD="$tb" bash -c "$(declare -f row summary); E=$E; row c-order-twobuild ./cmd/dispatch/ '^(TestATwoBuildRollSendsEachTopicSendUnderOneID)\$' -tags twobuild -parallel 1 -timeout 30m"
echo "generations: head $(grep -n 'const streamConfigGeneration' internal/bus/stream.go) main $(git -C "$W" show "$main":packages/envoy/internal/bus/stream.go | grep -n 'const streamConfigGeneration')"
echo DONE
```

## r10-rows.sh

```
#!/usr/bin/env bash
# Round 2 (second return) rerun of the rows the bus fix reaches: every test of each test file this change adds or edits in the packages it
# reaches, at the committed head, one go command at a time.
set -uo pipefail
head=${1:?head sha}
main=${2:?main sha}
E=${3:?evidence directory}
W=${4:?workspace}
mkdir -p "$E"
at=$(jj -R "$W" log -r @- --no-graph -T commit_id)
[ "$at" = "$head" ] || { echo "@- is $at, want $head"; exit 2; }
jj -R "$W" diff --summary --no-pager >"$E/tree-vs-head.txt"
[ -s "$E/tree-vs-head.txt" ] && { echo "working copy differs from head:"; cat "$E/tree-vs-head.txt"; exit 2; }
base=$(git -C "$W" merge-base "$head" "$main")
echo "merge-base $base" >"$E/base.txt"
cd "$W/packages/envoy"
export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
legacy=/legion/scratch/tmp/wstream.i4d3/nats-server-v2.10.29-linux-amd64/nats-server
summary() {
  jq -r 'select(.Test != null and (.Test|contains("/")|not) and (.Action=="pass" or .Action=="fail" or .Action=="skip")) | .Action' "$E/$1.json" | sort | uniq -c | tr '\n' ' '
  echo
  jq -r 'select(.Action=="fail" and .Test!=null) | .Test' "$E/$1.json" | head -n 12 | sed 's/^/    FAIL /'
}
row() { # label package pattern [go test args...]
  local label=$1 pkg=$2 pat=$3
  shift 3
  echo "go test $* -count=1 -json -run '$pat' $pkg" >"$E/$label.command"
  flock /legion/scratch/tmp/infra9586/go.lock go test "$@" -count=1 -json -run "$pat" "$pkg" >"$E/$label.json" 2>"$E/$label.stderr"
  echo "exit=$?" >"$E/$label.exit"
  local import=${pkg#./}
  bash scripts/database-skips.sh --report "$E/$label.json" -run="$pat" --package "github.com/sjawhar/envoy/${import%/}" >"$E/$label.skips" 2>&1
  printf '%s %s %s | ' "$label" "$(cat "$E/$label.exit")" "$(tail -n 1 "$E/$label.skips" | sed 's/^.*\(database_skips=[0-9]*\).*$/\1/')"
  summary "$label"
}
changed() { # package dir relative to packages/envoy: test files this change adds or edits there
  git -C "$W" diff --name-only --diff-filter=AM "$base" "$head" -- "packages/envoy/$1/*_test.go" | sed 's#^packages/envoy/##' | while read -r f; do
    case "$(head -n 3 "$f")" in *'//go:build'*) ;; *) echo "$f" ;; esac
  done
}
names() { for f in "$@"; do grep -ho '^func Test[A-Za-z0-9_]*' "$f" | sed 's/func //'; done | sort -u | paste -sd'|'; }
alone='TestABatchCutOffInFlightKeepsItsOrder|TestOnlyOneOutboxPublishesAtATime|TestAHolderWhoseRecordFindsTheHoldAnothersStopsItsRenewal|TestTheLostLineIsWrittenBeforeTheReleaseAndDatesTheStop|TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond'
outbox=$(names $(changed internal/dispatch/outbox) internal/dispatch/outbox/owner_lane_test.go | tr '|' '\n' | grep -v -x -E "$alone" | paste -sd'|')
echo "outbox tests: $(echo "$outbox" | tr '|' '\n' | wc -l)" >"$E/outbox-count.txt"
row c-burst-window200 ./internal/dispatch/outbox/ '^(TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond)$' -parallel 1 -timeout 900s
O1=$(mktemp -d /legion/scratch/tmp/infra9586-w1.XXXXXX)
sed 's/box.deps.LaneWindow = 200$/box.deps.LaneWindow = 1/' internal/dispatch/outbox/lane_window_test.go >"$O1/lane_window_test.go"
diff internal/dispatch/outbox/lane_window_test.go "$O1/lane_window_test.go" >"$E/window1-overlay.diff"
printf '{"Replace":{"%s":"%s"}}' "$PWD/internal/dispatch/outbox/lane_window_test.go" "$O1/lane_window_test.go" >"$O1/window1.json"
row c-burst-window1-control ./internal/dispatch/outbox/ '^(TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond)$' -overlay="$O1/window1.json" -parallel 1 -timeout 900s
jq -r 'select(.Action=="output" and (.Output|test("T\\([0-9]+\\)="))) | .Output' "$E/c-burst-window200.json" "$E/c-burst-window1-control.json" | tr -d '\n'
echo
row c-order-outbox ./internal/dispatch/outbox/ "^($outbox)\$" -parallel 2 -timeout 2400s
row c-order-outbox-alone ./internal/dispatch/outbox/ "^(${alone%|TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond})\$" -parallel 1 -timeout 1800s
TESTNATS_SERVER_2_10_29=$legacy row c-order-outbox-210 ./internal/dispatch/outbox/ '^(TestAnOldServerGetsNoFastBatchOnThe210Image)$' -tags natslive -timeout 600s
row natsgrant ./natsgrant/ "^($(names $(changed natsgrant)))\$" -timeout 600s
dispatch=$(names $(changed cmd/dispatch | grep -v -x 'cmd/dispatch/outbox_connection_live_test.go'))
row c-order-dispatch ./cmd/dispatch/ "^($dispatch|TestShutdownWaitsForTheOutboxToReleaseThePublisherHold|TestAnAcknowledgedSendIsObservedInTheSendHistogram|TestHealthzReportsAnUnstampedCommitAsNull|TestConfigCheckIgnoresVariablesOutsideTheTable|TestTheStoreCensusHoldsThisChildsKindsToAServerSeededDatabase)\$" -parallel 2 -timeout 2400s
row c-order-dispatch-forged ./cmd/dispatch/ "^($(names cmd/dispatch/outbox_connection_live_test.go))\$" -parallel 1 -timeout 1200s
CGO_ENABLED=1 row bus-branch-files ./internal/bus/ "^($(names $(changed internal/bus)))\$" -race -parallel 2 -timeout 1800s
lane=$( { awk '/^func Test/{name=$2; sub(/\(.*/,"",name)} /CoreSubOK|ResendRefusedCore|checkRoleLane|roleLaneInactive|SubscribeCore|checkSelfHealth|runSelfHealthMonitor/{if(name!="")print name}' cmd/listener/main_test.go; names cmd/listener/self_health_role_lane_order_test.go cmd/listener/self_health_role_lane_test.go | tr '|' '\n'; } | sort -u | paste -sd'|')
row listener-role-lane ./cmd/listener/ "^($lane)\$" -parallel 2 -timeout 1200s
TESTNATS_SERVER_2_10_29=$legacy row c-stream-210 ./internal/bus/legacycap/ '^(TestTheListenerServesTheStreamOnA210ServerAsAtTheBase|TestOwningStreamHandlesTheLegacyConsumerCap)$' -tags natslive -timeout 600s
tb=/legion/scratch/tmp/infra9586-dispatch-base-${main:0:8}
if [ ! -f "$tb/COMMIT" ]; then
  git -C "$W" archive -o "/legion/scratch/tmp/infra9586-base-src-${main:0:8}.tar" "$main"
  flock /legion/scratch/tmp/infra9586/go.lock env -u GOWORK bash scripts/build-dispatch-build.sh --commit "$main" --archive "/legion/scratch/tmp/infra9586-base-src-${main:0:8}.tar" --out "$tb" --receipt "$E/base.receipt" >"$E/base-build.log" 2>&1
  echo "base-build exit=$? $(cat "$tb/COMMIT" 2>/dev/null)"
fi
env -u GOWORK -u ENVOY_TEST_BINARIES -u DISPATCH_CURRENT_COMMIT DISPATCH_TEST_LAZY_TEMPLATES=1 DISPATCH_PREVIOUS_BUILD="$tb" bash -c "$(declare -f row summary); E=$E; row c-order-twobuild ./cmd/dispatch/ '^(TestATwoBuildRollSendsEachTopicSendUnderOneID)\$' -tags twobuild -parallel 1 -timeout 30m"
echo "generations: head $(grep -n 'const streamConfigGeneration' internal/bus/stream.go) main $(git -C "$W" show "$main":packages/envoy/internal/bus/stream.go | grep -n 'const streamConfigGeneration')"
echo DONE
```

## r6-evidence.sh

```
#!/usr/bin/env bash
# Round 1 return, final head: the rows the state-row lock change reaches (the outbox and
# cmd/dispatch), at the committed head, one go command at a time.
set -uo pipefail
head=${1:?head sha}
main=${2:?main sha}
E=${3:?evidence directory}
W=${4:?workspace}
tb=${5:?previous build directory}
mkdir -p "$E"
at=$(jj -R "$W" log -r @- --no-graph -T commit_id)
[ "$at" = "$head" ] || { echo "@- is $at, want $head"; exit 2; }
jj -R "$W" diff --summary --no-pager >"$E/tree-vs-head.txt"
[ -s "$E/tree-vs-head.txt" ] && { echo "working copy differs from head:"; cat "$E/tree-vs-head.txt"; exit 2; }
base=$(git -C "$W" merge-base "$head" "$main")
echo "merge-base $base" >"$E/base.txt"
cd "$W/packages/envoy"
export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
legacy=/legion/scratch/tmp/wstream.i4d3/nats-server-v2.10.29-linux-amd64/nats-server
summary() {
  jq -r 'select(.Test != null and (.Test|contains("/")|not) and (.Action=="pass" or .Action=="fail" or .Action=="skip")) | .Action' "$E/$1.json" | sort | uniq -c | tr '\n' ' '
  echo
  jq -r 'select(.Action=="fail" and .Test!=null) | .Test' "$E/$1.json" | head -n 12 | sed 's/^/    FAIL /'
}
row() { # label package pattern [go test args...]
  local label=$1 pkg=$2 pat=$3
  shift 3
  echo "go test $* -count=1 -json -run '$pat' $pkg" >"$E/$label.command"
  flock /legion/scratch/tmp/infra9586/go.lock go test "$@" -count=1 -json -run "$pat" "$pkg" >"$E/$label.json" 2>"$E/$label.stderr"
  echo "exit=$?" >"$E/$label.exit"
  local import=${pkg#./}
  bash scripts/database-skips.sh --report "$E/$label.json" -run="$pat" --package "github.com/sjawhar/envoy/${import%/}" >"$E/$label.skips" 2>&1
  printf '%s %s %s | ' "$label" "$(cat "$E/$label.exit")" "$(tail -n 1 "$E/$label.skips" | sed 's/^.*\(database_skips=[0-9]*\).*$/\1/')"
  summary "$label"
}
changed() {
  git -C "$W" diff --name-only --diff-filter=AM "$base" "$head" -- "packages/envoy/$1/*_test.go" | sed 's#^packages/envoy/##' | while read -r f; do
    case "$(head -n 3 "$f")" in *'//go:build'*) ;; *) echo "$f" ;; esac
  done
}
names() { for f in "$@"; do grep -ho '^func Test[A-Za-z0-9_]*' "$f" | sed 's/func //'; done | grep -v -x TestMain | sort -u | paste -sd'|'; }
alone='TestABatchCutOffInFlightKeepsItsOrder|TestOnlyOneOutboxPublishesAtATime|TestAHolderWhoseRecordFindsTheHoldAnothersStopsItsRenewal|TestTheLostLineIsWrittenBeforeTheReleaseAndDatesTheStop|TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond|TestTheMessageIDStateLockWaitsPastTheRolesDefault'
outbox=$(names $(changed internal/dispatch/outbox) internal/dispatch/outbox/owner_lane_test.go | tr '|' '\n' | grep -v -x -E "$alone" | paste -sd'|')
echo "outbox tests: $(echo "$outbox" | tr '|' '\n' | wc -l)" >"$E/outbox-count.txt"
row c-burst-window200 ./internal/dispatch/outbox/ '^(TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond)$' -parallel 1 -timeout 900s
O1=$(mktemp -d /legion/scratch/tmp/infra9586-w1.XXXXXX)
sed 's/box.deps.LaneWindow = 200$/box.deps.LaneWindow = 1/' internal/dispatch/outbox/lane_window_test.go >"$O1/lane_window_test.go"
diff internal/dispatch/outbox/lane_window_test.go "$O1/lane_window_test.go" >"$E/window1-overlay.diff"
printf '{"Replace":{"%s":"%s"}}' "$PWD/internal/dispatch/outbox/lane_window_test.go" "$O1/lane_window_test.go" >"$O1/window1.json"
row c-burst-window1-control ./internal/dispatch/outbox/ '^(TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond)$' -overlay="$O1/window1.json" -parallel 1 -timeout 900s
jq -r 'select(.Action=="output" and (.Output|test("T\\(1\\)=.*T\\(200\\)="))) | .Output' "$E/c-burst-window200.json" "$E/c-burst-window1-control.json" | tr -d '\n'
echo
row c-order-outbox ./internal/dispatch/outbox/ "^($outbox)\$" -parallel 2 -timeout 2400s
row c-order-outbox-alone ./internal/dispatch/outbox/ "^(${alone%|TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond|TestTheMessageIDStateLockWaitsPastTheRolesDefault})\$" -parallel 1 -timeout 1800s
row outbox-lock-wait ./internal/dispatch/outbox/ '^(TestTheMessageIDStateLockWaitsPastTheRolesDefault)$' -parallel 1 -timeout 600s
TESTNATS_SERVER_2_10_29=$legacy row c-order-outbox-210 ./internal/dispatch/outbox/ '^(TestAnOldServerGetsNoFastBatchOnThe210Image)$' -tags natslive -timeout 600s
row c-order-dispatch ./cmd/dispatch/ "^($(names cmd/dispatch/outbox_connection_test.go cmd/dispatch/startup_message_bus_test.go)|TestShutdownWaitsForTheOutboxToReleaseThePublisherHold|TestSettingsReachTheirReaders|TestAnAcknowledgedSendIsObservedInTheSendHistogram|TestHealthzReportsAnUnstampedCommitAsNull|TestConfigCheckNamesEachInvalidSettingWithoutItsValue|TestConfigCheckIgnoresVariablesOutsideTheTable|TestTheStoreCensusHoldsThisChildsKindsToAServerSeededDatabase)\$" -parallel 2 -timeout 1200s
env -u GOWORK -u ENVOY_TEST_BINARIES -u DISPATCH_CURRENT_COMMIT DISPATCH_TEST_LAZY_TEMPLATES=1 DISPATCH_PREVIOUS_BUILD="$tb" bash -c "$(declare -f row summary); E=$E; row c-order-twobuild ./cmd/dispatch/ '^(TestATwoBuildRollSendsEachTopicSendUnderOneID)\$' -tags twobuild -parallel 1 -timeout 30m"
echo DONE
```

## Results of the controls

```
m8-no-version-gate: exit=1 {'TestAnOldServerGetsNoFastBatch': 'fail', 'TestAnOldServerWhoseStreamReportsNoAllowBatchedGetsNoFastBatch': 'pass'}
    lane_window_test.go:713: a batch to the old server = {Sent:40 Stored:8 Err:bus: the fast batch stopped: nats: fast batch gap detected: expected last sequence 9; current sequence 10}, want a stop with nothing sent
m9-no-gate: exit=1 {'TestAnOldServerGetsNoFastBatch': 'fail', 'TestAnOldServerWhoseStreamReportsNoAllowBatchedGetsNoFastBatch': 'fail'}
    lane_window_test.go:713: a batch to the old server = {Sent:40 Stored:8 Err:bus: the fast batch stopped: nats: fast batch gap detected: expected last sequence 9; current sequence 10}, want a stop with nothing sent
    lane_window_test.go:733: a batch to the old server = {Sent:1 Stored:0 Err:bus: the fast batch stopped: bus: the stream does not allow fast batches}, want a stop with nothing sent
m24-no-inbox-prefix: exit=1 {'TestASessionsForgedCommitAnswerCountsNoOutboxEventPublished': 'fail'}
fwd-request-on-inbox: exit=1 {'TestASessionsForgedCommitAnswerCountsNoOutboxEventPublished': 'fail'}
    outbox_connection_live_test.go:348: the role forward to notifications.agent.forged-answer-holder is answered on "_INBOX.S1W8Rui8XNBEnOTY3X4EEg", want under the outbox's inbox _INBOX_envoy.dispatch.outbox-forged-answer.outbox.
m27-healthz-ignores-refusal: exit=1 {'TestAStartingDispatchWhoseInboxIsRefusedNeverAnswersReady': 'fail', 'TestTheOutboxSendsNothingWhileItsInboxIsRefused': 'fail'}
    outbox_connection_test.go:373: before the connection's watch starts: /healthz with the outbox's inbox refused = 200 map[commit:<nil> db:true files:<nil> fleet_commit:<nil> github:<nil> idempotency_keys:true missing_streams:<nil> nats:<nil> ok:true outbox_inbox_refused:the NATS server refuses the outbox connection's subscription under its inbox prefix, which Dispatch's grant does not hold: _INB
    outbox_connection_test.go:221: /healthz with the outbox's inbox refused = 200 map[commit:<nil> db:true files:<nil> fleet_commit:<nil> github:<nil> idempotency_keys:true missing_streams:<nil> nats:<nil> ok:true outbox_inbox_refused:the NATS server refuses the outbox connection's subscription under its inbox prefix, which Dispatch's grant does not hold: _INBOX_envoy.dispatch.outbox-fail-closed.o
    outbox_connection_test.go:195: /healthz with the outbox's inbox refused = 200 map[commit:<nil> db:true files:<nil> fleet_commit:<nil> github:<nil> idempotency_keys:true missing_streams:<nil> nats:<nil> ok:true outbox_inbox_refused:the NATS server refuses the outbox connection's subscription under its inbox prefix, which Dispatch's grant does not hold: _INBOX_envoy.dispatch.another-machine.outb
m28-readiness-follows-connection: exit=1 {'TestALostOutboxConnectionLeavesDispatchReady': 'fail'}
    outbox_connection_test.go:347: /healthz with nats.go's connection closed and the server out of reach = 503 map[commit:<nil> db:true files:<nil> fleet_commit:<nil> github:<nil> idempotency_keys:true missing_streams:<nil> nats:<nil> ok:false outbox_inbox_refused:the NATS server refuses the outbox connection's subscription under its inbox prefix, which Dispatch's grant does not hold: _INBOX_envoy
start-serves-before-first-read: exit=1 {'TestAStartingDispatchWhoseInboxIsRefusedNeverAnswersReady': 'fail'}
    outbox_connection_test.go:373: before the connection's watch starts: /readyz with the outbox's inbox refused = 200 {Ready:true Missing:[]}, want 503 missing outbox_inbox
b5b-stop-releases-prefix: exit=1 {'TestAStoppedPassRecordsEveryAnswerItsLaneBatchGives': 'fail'}
    lane_batch_state_test.go:146: send 0 settled in state 4, want 1: the stream stored the first two of the batch
    lane_batch_state_test.go:146: send 1 settled in state 0, want 1: the stream stored the first two of the batch
    lane_batch_state_test.go:146: send 2 settled in state 0, want 4: the stream stored the first two of the batch
rlock-no-idle-bound: exit=1 {'TestAnAgreementLeftOpenFreesTheStateRowWithinTheOutboxsIdleBound': 'fail'}
    message_ids_test.go:1616: the revert after a take answered lock the message ID state: timeout: context deadline exceeded while an agreement sat idle on the state row, want it committed once the outbox's idle bound ended the agreement
revert-one-chunk: exit=1 {'TestTheRevertRewritesEveryRowTheOutboxCanSendAndNoOther': 'fail'}
    message_ids_test.go:1650: event 1002 has form 2, want 1
core-first-send-not-refused: exit=1 {'TestTheCoreSubscriptionReadsRefusedUntilTheServerConfirmsIt': 'fail'}
    core_permission_test.go:508: CoreSubRefused read false after the first send and before the server answered it, want true until the server confirms it
batch-refusals-without-pin: exit=1 {'TestAFastBatchChecksItsSizesAgainstTheConnectionItPins': 'fail'}
    window_batch_internal_test.go:154: refusals whose pin met a reconnect to max_payload 16384 = [<nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil>], pinned false, want the 20000-byte item too large on the pinned connection
DONE
core-first-send-not-refused: exit=1 {'TestTheCoreSubscriptionReadsRefusedUntilTheServerConfirmsIt': 'fail'}
    core_permission_test.go:511: CoreSubRefused read false after the first send and before the server answered it, want true until the server confirms it
batch-refusals-without-pin: exit=1 {'TestAFastBatchChecksItsSizesAgainstTheConnectionItPins': 'fail'}
    window_batch_internal_test.go:154: refusals whose pin met a reconnect to max_payload 16384 = [<nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil> <nil>], pinned false, want the 20000-byte item too large on the pinned connection
DONE
```


Document token: sha256:523f51f34835fc4e66d03bd365a8770684887cdeb5fdc6a3506abcefd780d529
