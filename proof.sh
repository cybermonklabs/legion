#!/usr/bin/env bash
# The child-todo row on three trees: this one, its parent, and that commit's main side. It records
# whether the row's path reaches a position read, and prints the daemon's own log where the row fails.
set -u
ROOT=$PWD; mkdir -p "${TMPDIR:=/tmp}"; W=$(mktemp -d -p "$TMPDIR")
P=$(git log -1 --format=%P)
git fetch -q --depth 2 https://github.com/cybermonklabs/legion.git "$P" || exit 2
unpack() { mkdir "$W/$1" && git archive "$2" | tar -x -C "$W/$1" || exit 2; }
read -r LEFT MAIN <<<"$(git log -1 --format=%P "$P")"
unpack base "$P"; [ -n "$MAIN" ] && unpack main "$MAIN"
R='^TestANativeChildTodoOlderThanItsHoldingStopDoesNotResume$'
for w in h1 base main; do
  T=$W/$w; [ $w = h1 ] && T=$ROOT; [ -d "$T/packages/daemon" ] || continue
  python3 - "$T" "$W/$w.json" "$W" "$w" <<'Y' || exit 2
import json, os, sys
t, out, d, name = sys.argv[1:]
r = {}
def edit(path, pairs):
    p = os.path.join(t, path); s = open(p).read()
    for a, b in pairs:
        if s.count(a) != 1: sys.exit(f"{name}: {path}: {s.count(a)} of {a!r}")
        s = s.replace(a, b)
    f = f"{d}/{name}-{len(r)}.go"; open(f, "w").write(s); r[p] = f
edit("packages/daemon/internal/intake/consume.go", [
    ("func (c *Consumers) DispatchTarget(ctx context.Context) (int64, error) {\n", "func (c *Consumers) DispatchTarget(ctx context.Context) (int64, error) {\n\tprintln(\"REACHED DispatchTarget\")\n"),
    ("func (c *Consumers) DispatchPosition(ctx context.Context) (DispatchConsumerPosition, error) {\n", "func (c *Consumers) DispatchPosition(ctx context.Context) (DispatchConsumerPosition, error) {\n\tprintln(\"REACHED DispatchPosition\")\n")])
edit("packages/daemon/internal/daemon/native_child_todo_hold_order_test.go", [
    ('w, _, _ := writeBoard(t, "todo", 7, log, nil)\n', 'w, _, logs := writeBoard(t, "todo", 7, log, nil)\n\tt.Cleanup(func() {\n\t\tif t.Failed() {\n\t\t\tt.Logf("DAEMON LOG\\n%s", logs.String())\n\t\t}\n\t})\n')])
json.dump({"Replace": r}, open(out, "w"))
Y
  echo "== $w $( [ $w = h1 ] && git log -1 --format=%h || { [ $w = base ] && echo "$P" || echo "$MAIN"; } )"
  (cd "$T/packages/daemon" && go test -overlay "$W/$w.json" -vet=off -count=10 -timeout 400s -v -run "$R" ./internal/daemon) > "$W/out" 2>&1
  echo "listing row: $(grep -acE '^ +--- PASS: .*listing_hands' "$W/out") passed, $(grep -acE '^ +--- FAIL: .*listing_hands' "$W/out") failed; other row: $(grep -acE '^ +--- PASS: .*worker_takes' "$W/out") passed, $(grep -acE '^ +--- FAIL: .*worker_takes' "$W/out") failed; position reads reached: $(grep -ac REACHED "$W/out")"
  grep -aE '_test.go:[0-9]+: CAPTURE' "$W/out" | sort | uniq -c | cut -c1-260
  awk '/DAEMON LOG/{n++} n==1' "$W/out" | grep -aE '"msg"' | cut -c1-700 | head -30
  grep -aE '^(ok|FAIL|panic|#)|cannot|undefined' "$W/out" | head -5
done
