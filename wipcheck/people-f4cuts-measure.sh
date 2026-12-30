#!/usr/bin/env bash
# people-f4cuts-measure.sh: how long a token issued after the loss of PP still names PP, by a test that is in no tree
set -uo pipefail
export GOMAXPROCS=8
cd packages/envoy || exit
python3 - <<'P'
p='cmd/cipherd/dispatch_loss_live_test.go'
s=open(p).read()
for a,b in (('	source   *followerSource\n','	source   *followerSource\n	members  *projectaccesstest.Server\n'),
            ('return &signedStand{cutStand: s, source: source,','return &signedStand{members: members, cutStand: s, source: source,')):
    assert s.count(a)==1,a
    s=s.replace(a,b)
open(p,'w').write(s)
P
cat >cmd/cipherd/zz_measure_live_test.go <<'G'
//go:build unix

package main

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMeasureTheTokensAfterALoss(t *testing.T) {
	s := newSignedStand(t)
	s.startCopies(t, true, true)
	s.awaitList(t, 10)
	machine := s.machineOf(t, losesP)
	s.awaitCuts(t, "list_reconciled")
	both := s.onMachine(t, machine, "the session", "ses_measured", "PP QQ")
	ctx := testwait.Context(t)
	if _, err := machine.token(ctx, "ses_measured", "PP QQ"); err != nil {
		t.Fatal(err)
	}
	lost := time.Now()
	s.members.SetRow("PP", projectaccesstest.Row{Visibility: "private", Owner: keepsP, Listed: []string{keepsP}})
	s.requireCut(t, both, 11, accesswire.List{Projects: []accesswire.Project{
		{Key: "PP", State: accesswire.Private, Named: []string{keepsP}}, {Key: "QQ", State: accesswire.Public},
	}}, "project_lost")
	last, first := "", true
	for time.Since(lost) < 40*time.Second {
		token, err := machine.token(ctx, "ses_measured", "PP QQ")
		said := ""
		if err != nil {
			said = "no token: " + err.Error()
		} else {
			before := s.decided(t, refusedFor("access_lost"))
			conn, err := machine.session("ses_measured").signInAt(s.hubs[0].URL(), token)
			after := s.decided(t, refusedFor("access_lost"))
			if err == nil {
				conn.Close()
				said = "a token that lets it in"
			} else {
				said = "a token that names " + join(s.listOfToken(t, token).Projects) + ", refused at the hub (" + err.Error() + "), access_lost " + yes(after[0]+after[1] > before[0]+before[1])
			}
		}
		if said != last {
			t.Logf("MEASURED %s after the loss, asking for PP QQ: %s", time.Since(lost).Round(100*time.Millisecond), said)
			last = said
		}
		if first {
			first = false
			token, err := machine.token(ctx, "ses_measured", "QQ")
			if err != nil {
				t.Fatal(err)
			}
			conn := testwait.UntilPolling(t, pathAskEvery, "QQ alone", func() (*nats.Conn, bool) {
				conn, err := machine.session("ses_measured").signInAt(s.hubs[0].URL(), token)
				return conn, err == nil
			})
			t.Logf("MEASURED %s after the loss, asking for QQ alone: in", time.Since(lost).Round(100*time.Millisecond))
			conn.Close()
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func join(keys []string) string {
	text := ""
	for _, key := range keys {
		text += key + " "
	}
	return text
}

func yes(is bool) string {
	if is {
		return "yes"
	}
	return "no"
}
G
go test -tags testhooks -count=1 -timeout 5m -v -run '^TestMeasureTheTokensAfterALoss$' ./cmd/cipherd 2>&1 | grep -E 'MEASURED|^--- |^ok|^FAIL|panic|_test.go:[0-9]+: (timed|the )|cannot|undefined' | cut -c1-500
printf 'MEASURE_EXIT %d\n' "${PIPESTATUS[0]}"
