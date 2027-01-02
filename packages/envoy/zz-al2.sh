set -u
go mod download >/dev/null 2>&1
t='^TestARunWhoseTimeRestartsGivesARetryItsOwnBound$'
m=$(go list -m -f '{{.Dir}}' github.com/grafana/ai-sdk)
echo "== where the SDK sends StreamStartStep and the other stream parts ($m)"
grep -rn 'StreamStartStep{\|StreamStart{\|StreamResponseMetadata{' "$m" --include=*.go | grep -v _test.go | cut -c1-220 | sed -n 1,12p
echo "== forced order: the bound's loop reads the clock 100 ms after its timer fires; each part the run hears is printed with the fake time"
python3 - <<'EOF'
p = "agentloop/run.go"
s = open(p).read()
old = "\t\t\tcase <-c.clock.After(wait):\n\t\t\t}\n"
assert s.count(old) == 1
s = s.replace(old, old + "\t\t\ttime.Sleep(100 * time.Millisecond)\n\t\t\tprintln(\"bound loop reads\", c.clock.Now().Format(\"15:04:05\"), \"heard\", time.Duration(c.heard.Load()).String())\n", 1)
old = "\tfor part := range stream.FullStream() {\n\t\tc.heardFrom()\n"
assert s.count(old) == 1
s = s.replace(old, old + "\t\tprintln(\"heard part\", fmt.Sprintf(\"%T\", part), c.clock.Now().Format(\"15:04:05\"))\n", 1)
old = "func (c *caller) heardFrom() {\n"
assert s.count(old) == 1
s = s.replace(old, old + "\tprintln(\"heardFrom at\", c.clock.Now().Format(\"15:04:05\"))\n", 1)
open(p, "w").write(s)
EOF
go test -count=2 -v -run "$t" ./agentloop/ 2>&1 | grep -E 'heard|bound loop|gave up|armed|--- (FAIL|PASS)|^(ok|FAIL)' | cut -c1-250 | sed -n 1,60p
git checkout -- agentloop/run.go
