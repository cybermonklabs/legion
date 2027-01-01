package pace

import (
	"encoding/base64"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const (
	madeSessions = 256
	madeMessages = 2400
	madeEvery    = 24 * time.Millisecond
	madeIssues   = 32
	madeRepos    = 16

	madeChange = madeMessages / 2
	joiners    = madeIssues - 1
	leavers    = madeIssues - 2
	movers     = madeIssues - 3
)

func madeMinute(t *testing.T, path string) string {
	t.Helper()
	sessions := make([]string, madeSessions)
	for i := range sessions {
		sessions[i] = fmt.Sprintf("made-%03d", i)
	}
	issueOf := func(session, k int) int {
		switch issue := session % madeIssues; {
		case issue == joiners && k < madeChange, issue == leavers && k >= madeChange:
			return -1
		case issue == movers && k >= madeChange:
			return 0
		default:
			return issue
		}
	}
	entry := func(session, k int, at time.Duration) fanouttest.ReplayRecord {
		list := &fanouttest.ReplayList{Time: stagedFrom.Add(at), Session: sessions[session], Kind: fanouttest.OwnEndKind}
		if issue := issueOf(session, k); issue >= 0 {
			list.Kind = fanouttest.ListKind
			list.Topics = []string{"notifications.agent." + sessions[session], issueSubject(issue)}
			if session%4 == 0 {
				list.Topics = append(list.Topics, fmt.Sprintf("notifications.github.made.repo-%d.>", session%madeRepos))
			}
		}
		return fanouttest.ReplayRecord{List: list}
	}

	var records []fanouttest.ReplayRecord
	for i := range sessions {
		if issueOf(i, 0) >= 0 {
			records = append(records, entry(i, 0, -time.Hour))
		}
	}
	owed := make([]int, native.FanoutSlices)
	for k := range madeMessages {
		at := time.Duration(k) * madeEvery
		if k == madeChange {
			for i := range sessions {
				if issueOf(i, 0) != issueOf(i, k) {
					records = append(records, entry(i, k, at-madeEvery/2))
				}
			}
		}
		round := k / 8
		one := (round*8 + k%8*37) % madeSessions
		m := &fanouttest.ReplayMessage{Seq: uint64(k + 1), Time: stagedFrom.Add(at), HeaderNames: []string{"Nats-Msg-Id"}, Source: "agent", DataBytes: 700 + k%900, To: []int32{}}
		direct := func(subject string) {
			m.Subject = "notifications.agent." + subject
			if one%madeIssues != joiners || k >= madeChange {
				m.To = append(m.To, int32(one))
			}
		}
		switch k % 8 {
		case 0:
			issue := round % madeIssues
			m.Subject, m.Source = issueSubject(issue), "dispatch"
			for i := range sessions {
				if issueOf(i, k) == issue {
					m.To = append(m.To, int32(i))
				}
			}
		case 1:
			repo := round % madeRepos
			m.Subject, m.Source = fmt.Sprintf("notifications.github.made.repo-%d.pr.%d.checks", repo, round), "github"
			for i := range sessions {
				if i%4 == 0 && i%madeRepos == repo && issueOf(i, k) >= 0 {
					m.To = append(m.To, int32(i))
				}
			}
		case 2:
			if k >= madeChange && k < madeChange+8 {
				m.DataBytes = fanouttest.MostBodyBytes + 10_000
			}
			direct(sessions[one])
		case 3:
			direct("subagent~" + base64.RawURLEncoding.EncodeToString([]byte(sessions[one])) + "~helper")
		case 4:
			m.RoleForward = "role"
			direct(sessions[one])
		case 5:
			m.Source, m.DeadLetter = "envoy", true
			direct(sessions[one])
		case 6:
			m.DataBytes = 40_000
			direct(sessions[one])
		case 7:
			m.Subject, m.Source = "notifications.agent."+sessions[one], ""
		}
		for _, session := range m.To {
			owed[topology.FanoutSliceOf(sessions[session])]++
		}
		records = append(records, fanouttest.ReplayRecord{Message: m})
	}
	for slice, copies := range owed {
		if copies == 0 {
			t.Fatalf("the made day owes slice %d no copy", slice)
		}
	}
	writeStagedDay(t, path, sessions, records...)
	return path
}

func issueSubject(issue int) string {
	return fmt.Sprintf("notifications.dispatch.issue.MADE.MADE-%d", issue+1)
}
