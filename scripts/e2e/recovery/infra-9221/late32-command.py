def raceCommand(m,daemon,listener,tests=lateTests):
 pre=r'''work=$(mktemp -d "$TMPDIR/late.XXXXXXXX")
root=$PWD
cat >"$work/late_listener_test.go" <<'ENDLISTENER'
'''+listener+r'''ENDLISTENER
cat >"$work/late_daemon_test.go" <<'ENDDAEMON'
'''+daemon+r'''ENDDAEMON
file=packages/envoy/cmd/listener/role_takeover_copies_test.go
sed 's/url := testnats.URL(t)/url := lateURL(t, testnats.URL)/' "$file" >"$work/copies_test.go"
cat >"$work/overlay.json" <<EOF
{"Replace":{"$root/$file":"$work/copies_test.go","$root/packages/envoy/cmd/listener/late_listener_test.go":"$work/late_listener_test.go","$root/packages/daemon/internal/daemon/late_daemon_test.go":"$work/late_daemon_test.go"}}
EOF
cp "$work/late_daemon_test.go" "$work/late_listener_test.go" "$work/copies_test.go" "$work/overlay.json" "$report/"
(cd packages/envoy && env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=4200MiB go test -c -overlay "$work/overlay.json" -o "$work/listener" ./cmd/listener) >"$report/positive.log" 2>&1 || { cat "$report/positive.log"; exit 1; }
'''
 return checks(m,tests,pre).replace('env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=4200MiB go test -count=1','env LATE_LISTENER="$work/listener" LATE_LISTENER_DIR="$root/packages/envoy/cmd/listener" GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=4200MiB go test -overlay "$work/overlay.json" -count=1')
