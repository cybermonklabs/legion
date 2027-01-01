#!/usr/bin/env bash
# people-replies-three.sh: the listener tests whose login did not cover the reply prefix, then the healthz one with its second read broken
cd packages/envoy
run() { n=$1; shift; go test -tags testhooks -count=1 -v -timeout 280s "$@" ./cmd/listener > /tmp/th.log 2>&1; echo "THREE $n exit $?"; grep -E '^ *--- |^(panic|#)|^ +[a-z_]+_test\.go:[0-9]+: |\.go:[0-9]+:[0-9]+:' /tmp/th.log | grep -v ' log:$' | cut -c1-320 | head -40; }
run tree -run '^(TestHealthzConfirmsTheDurablesServerBinding|TestAListenersConnectionIsBackAtOnceAfterItsLoginEnds|TestRaiseHolderEpochsLosesItsConnectionOnceItsSeedIsRefusedTwice|TestAListenerWhoseSeedIsRefusedTwiceStillTakesBrokerTokens|TestRoleLane.*)$'
python3 -I - <<'X'
p='cmd/listener/receive.go'; s=open(p).read()
a='''		}
	}
	return errDurableUnbound
}
'''
assert s.count(a)==1; open(p,'w').write(s.replace(a,a.replace('return errDurableUnbound','return nil')))
X
run unbound-at-the-second-read-passes -run '^TestHealthzConfirmsTheDurablesServerBinding$'
echo THREE-DONE
