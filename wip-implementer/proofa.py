import sys
mode,h,m,b=sys.argv[1:5]
def sub(p,pairs):
    v=open(p).read()
    for a,c in pairs:
        assert v.count(a)==1,(p,a,v.count(a)); v=v.replace(a,c)
    open(p,'w').write(v)
H=[("type releaseOneArrival struct {\n\tsender, key string\n\tgone        <-chan struct{}\n}\n","type releaseOneArrival struct {\n\tsender, key, remote string\n\tat                  time.Time\n\tgone                <-chan struct{}\n}\n"),
("releaseOneArrival{sender: sender, key: key, gone: r.Context().Done()}","releaseOneArrival{sender: sender, key: key, remote: r.RemoteAddr, at: time.Now(), gone: r.Context().Done()}"),
("func (l *releaseOneListener) sends() []releaseOneSend {\n",'''func (l *releaseOneListener) logProof(t *testing.T, post string, killed time.Time) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, arrived := range l.arrivals {
		if strings.HasPrefix(arrived.key, post) {
			t.Logf("PROOF arrival %s sender=%s from=%s at=%s after_kill=%s", arrived.key, arrived.sender, arrived.remote, arrived.at.Format(time.RFC3339Nano), arrived.at.Sub(killed))
		}
	}
	for _, send := range l.answered {
		if send.post() == post {
			t.Logf("PROOF publish %s sender=%s msgID=%s at=%s after_kill=%s duplicate=%t", send.key, send.sender, send.msgID, send.at.Format(time.RFC3339Nano), send.at.Sub(killed), send.duplicate)
		}
	}
}

func (l *releaseOneListener) awaitGone(t *testing.T, sender string) {
	t.Helper()
	l.mu.Lock()
	arrivals := slices.Clone(l.arrivals)
	l.mu.Unlock()
	for _, arrived := range arrivals {
		if arrived.sender == sender {
			testwait.Receive(t, "the listener to see that the sender of "+arrived.key+" is gone", arrived.gone)
		}
	}
}

func (l *releaseOneListener) sends() []releaseOneSend {
''')]
if mode=='forced':
    H.append(('''	for _, hold := range holding {
		select {
		case <-hold.release:
		case <-r.Context().Done():
			return false
		}
	}
	return r.Context().Err() == nil
}

func (l *releaseOneListener) answerSend(''','''	for _, hold := range holding {
		<-hold.release
	}
	return true
}

func (l *releaseOneListener) answerSend('''))
sub(h,H)
wait="\troll.listener.awaitGone(t, releaseOneHeadSender)\n" if mode=='fixed' else ""
a='''	killReleaseOneProcess(t, head)
	lapseReleaseOneHolds(t, roll.database)
	hold.Release()
	ageReleaseOneAttempts(t, roll.database, post, retried, carried.pending)
'''
c='''	killReleaseOneProcess(t, head)
	killed := time.Now()
'''+wait+'''	lapseReleaseOneHolds(t, roll.database)
	released := time.Now()
	hold.Release()
	ageReleaseOneAttempts(t, roll.database, post, retried, carried.pending)
'''
a2='''	head = roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1 again")
	requireReleaseOneDeliveredOnce(t, roll, post, s, releaseOneRelayWait, "the killed head's direct post")
'''
c2='''	restarted := time.Now()
	head = roll.startHead(t)
	awaitReleaseOnePublisher(t, head, "release 1 again")
	t.Logf("PROOF killed=%s released=+%s restarted=+%s publisher_again_by=+%s", killed.Format(time.RFC3339Nano), released.Sub(killed), restarted.Sub(killed), time.Since(killed))
	t.Cleanup(func() {
		for _, of := range []string{post, retried, carried.pending} {
			roll.listener.logProof(t, of, killed)
		}
	})
	requireReleaseOneDeliveredOnce(t, roll, post, s, releaseOneRelayWait, "the killed head's direct post")
'''
sub(m,[(a,c),(a2,c2)])
v=open(b).read()
v+='''
[
    dispatch_build_test(
        name = "killed_head_%d_test" % n,
        size = "medium",
        builds = {
            "DISPATCH_PREVIOUS_BUILD": ":dispatch_current_build",
            "DISPATCH_RELEASE_ONE_BASE_BUILD": "//packages/envoy/scripts:dispatch_release_one_base_release",
        },
        case_caps = "//bazel/casecap/fragments:packages/envoy/cmd/dispatch/dispatch_twobuild_same_test.tsv",
        data = _CURRENT_DATA,
        deadline = 120,
        declare = _CURRENT_DECLARE,
        env = dict(
            _CURRENT_ENV,
            DISPATCH_RELEASE_ONE_TEMPLATE_ROWS = ",".join(_RELEASE_ONE_MOVED),
            DISPATCH_TEST_LAZY_TEMPLATES = "1",
        ),
        inner = ":dispatch_twobuild_inner",
        services = ["postgres"],
        tags = [
            "cpu:2",
            "resources:memory:3700",
            "x86_64",
        ],
        test = "TestAKilledHeadsSendsAreFinishedOnceAfterARollback",
        tools = [
            "bun",
            "jq",
            "postgresql",
        ],
    )
    for n in range(20)
]
'''
open(b,'w').write(v)
