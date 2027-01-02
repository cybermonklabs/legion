//go:build natslive && unix

package slice

import (
	"maps"
	"bytes"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const slackChannel = "notifications.slack.t1.c1.message"

func TestOnlyMailThatNeedsTheListOfPrivateProjectsWaitsForIt(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	outside, quoting, slack, public := rig.name(0), rig.name(1), rig.name(2), rig.name(3)
	for session, topics := range map[string][]string{
		outside: {"notifications.dispatch.issue.BETA.>", "notifications.dispatch.issue.GAMMA.>"},
		quoting: {"notifications.dispatch.issue.ACME.>"},
		slack:   {slackChannel},
		public:  {topic},
	} {
		rig.listWith(session, rightsOf{context: fanouttest.FixtureContext(session), projects: []string{"ACME"}}, topics...)
	}
	var private atomic.Pointer[visible.PrivateList]
	private.Store(&visible.PrivateList{State: visible.ListUnread})
	run := rig.served(rig.take("first"), withPrivateList(func() visible.PrivateList { return *private.Load() }))
	run.readable = func() bool { return private.Load().State == visible.ListWhole }
	run.begin()

	owed := make(map[string][]string)
	waiting := []string{outside, quoting, slack}
	for _, unreadable := range []visible.ListState{visible.ListUnread, visible.ListPartial} {
		private.Store(&visible.PrivateList{State: unreadable})
		first := map[string]uint64{
			outside: rig.issueEvent("BETA"),
			quoting: rig.issueEventOf("ACME", "comment.created",
				`{"id":"c1","author":{"kind":"user","id":"alice"},"body":"a plain reply","reply_block":{"node":"comment/1#b2","block_id":"b2","text":"a quoted secret"}}`),
			slack: rig.event(slackChannel, "slack", "a text"),
		}
		before := map[string]int{outside: len(owed[outside]), quoting: len(owed[quoting]), slack: len(owed[slack])}
		owed[outside] = append(owed[outside], jsonNumber(rig.issueEvent("GAMMA")))
		owed[quoting] = append(owed[quoting], jsonNumber(first[quoting]), jsonNumber(rig.issueEvent("ACME")))
		owed[slack] = append(owed[slack], jsonNumber(first[slack]))

		sent := time.Now()
		last := rig.mail(public, "public "+jsonNumber(uint64(unreadable)))
		owed[public] = append(owed[public], jsonNumber(last))
		if got := testwait.Until(t, "the public mail to be copied, or two seconds to pass", func() ([]string, bool) {
			got := rig.entriesOf(public)
			return got, slices.Equal(got, owed[public]) || time.Since(sent) > 2*time.Second
		}); !slices.Equal(got, owed[public]) {
			t.Fatalf("list state %d: two seconds after public mail its session holds %v, want %v", unreadable, got, owed[public])
		}
		rig.passed(last)
		if a, b, c := len(rig.copies(outside))-before[outside], len(rig.copies(quoting))-before[quoting], len(rig.copies(slack))-before[slack]; a+b+c != 0 {
			t.Fatalf("list state %d: before the list can be read there are %d copies for the session outside the project, %d for the one whose event quotes and %d of Slack, want none",
				unreadable, a, b, c)
		}
		for _, session := range waiting {
			if mark := rig.markOf(session); mark.LogSeq != first[session] || mark.Reason != native.FanoutBehindRightsNotReadable {
				t.Fatalf("list state %d: %s is marked with %+v, want message %d for its rights", unreadable, session, mark, first[session])
			}
		}
		testwait.Until(t, "the waits to count as late", func() (time.Time, bool) {
			values := run.pass.Values()
			return time.Unix(0, values.Late), values.Behind == len(waiting) && values.Late != 0 && values.Late <= sent.UnixNano()
		})

		private.Store(&visible.PrivateList{State: visible.ListWhole, Projects: []string{"BETA"}})
		for _, session := range waiting {
			rig.untilEntries(session, owed[session]...)
			testwait.Until(t, "the mark of "+session+" to end", func() (bool, bool) {
				has := rig.hasMark(session)
				return has, !has
			})
		}
		copied := rig.copies(quoting)
		raw, err := rig.raw.GetMsg(native.MailboxStream, copied[len(copied)-2].seq, nats.Context(rig.ctx))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(raw.Data, []byte("a plain reply")) || bytes.Contains(raw.Data, []byte("a quoted secret")) {
			t.Fatalf("list state %d: the copy of the event that quotes is %s, want its text without the quote", unreadable, raw.Data)
		}
	}
	if got, want := run.Counts().SetAside, map[string]int64{"rights_unreadable": int64(2 * len(waiting))}; !maps.Equal(got, want) {
		t.Errorf("the slice counts %v sessions set aside, want %v", got, want)
	}
}
