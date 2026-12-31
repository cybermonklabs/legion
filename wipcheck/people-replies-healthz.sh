#!/usr/bin/env bash
# people-replies-healthz.sh: /healthz's second read of the durable's binding, without a fault and with each of its three rules broken
cd packages/envoy; f=cmd/listener/healthz.go; cp $f /tmp/hz.go; t=TestHealthzConfirmsTheDurablesServerBinding
run() { go test -tags testhooks -count=1 -v -timeout 100s -run "^$t\$" ./cmd/listener > /tmp/hz.log 2>&1; echo "HEALTHZ $1 exit $?"; grep -E '^ *--- |^(panic|#)|^ +[a-z_]+_test\.go:[0-9]+: |\.go:[0-9]+:[0-9]+:' /tmp/hz.log | grep -v ' log:$' | cut -c1-300 | head -8; cp /tmp/hz.go $f; }
put() { python3 -I - "$1" "$2" <<'X'
import sys
p='cmd/listener/healthz.go'; s=open(p).read(); a,b=sys.argv[1:]
assert s.count(a)==1,s.count(a); open(p,'w').write(s.replace(a,b))
X
}
run none
put '	case !boundHere(report, consumerInfo):' '	case false:'; run an-unbound-second-read-passes
put '		consumerInfo, err = durableInfo(ctx, d.client, d.receiver.consumer)
' ''; run no-second-read
put 'if report = d.receiver.report(); report.State != receiveActive {' 'if d.receiver.report(); report.State != receiveActive {'; run the-role-before-the-second-read
echo HEALTHZ-DONE
