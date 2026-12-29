package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
)

func parityAt(minute int) time.Time {
	return time.Date(2026, 10, 26, 22, 55, 0, 0, time.UTC).Add(time.Duration(minute) * time.Minute)
}

func parityPublished(id, seq int64, typ, payloadID string, published ...string) parityEvent {
	return parityEvent{
		ID: id, IssueKey: "LINUX-1", Issue: "LINUX-1", Seq: seq, Type: typ, PayloadID: payloadID,
		CreatedAt: parityAt(10), PublishedAt: parityAt(12), Published: published, Marked: true,
	}
}

func paritySession(id string) string { return contracts.LegacyAgentSubject(id) }

func parityRows(rows ...parityRow) []parityRow { return rows }

func atCommit(kind, addressee, reason string) parityRow {
	return parityRow{Kind: kind, Addressee: addressee, Reason: reason, AtCommit: true}
}

func parityQuiet() parityStep { return parityStep{SeedMaxEventID: 100, OutboxWait: replayOutboxQuiet} }

func parityPair(base, head parityEvent) parityInput {
	return parityInput{
		Base: parityRun{Step: parityQuiet(), Events: []parityEvent{base}},
		Head: parityRun{Step: parityQuiet(), Events: []parityEvent{head}},
	}
}

func addresseesOf(diffs []parityEventDiff) []string {
	var out []string
	for _, d := range diffs {
		for _, x := range d.Differences {
			out = append(out, x.Addressee.String())
		}
	}
	slices.Sort(out)
	return out
}

func TestRecipientsParityKey(t *testing.T) {
	seed := map[[2]string]string{{idArtifact, "log-spec"}: "doc-spec", {idComment, "log-c1"}: "c1"}
	base := parityRun{
		Step: parityStep{SeedMaxEventID: 100, IDs: []replayIDRow{
			{Kind: idArtifact, LoggedID: "log-new-doc", LocalID: "doc-b"},
			{Kind: idComment, LoggedID: "log-reply", LocalID: "reply-b"},
			{Kind: idIssue, LoggedID: "LINUX-2000", LocalID: "LINUX-1048"},
		}},
		Seed: seed,
		Events: []parityEvent{
			{ID: 101, ArtifactID: "doc-b", Seq: 1, Type: "comment.created", PayloadID: "reply-b"},
			{ID: 102, IssueKey: "LINUX-1", Seq: 7, Type: "issue.updated"},
			{ID: 103, IssueKey: "LINUX-1", Seq: 3, Type: "issue.updated"},
			{ID: 104, ArtifactID: "doc-spec", Seq: 9, Type: "comment.created", PayloadID: "c1"},
			{ID: 105, IssueKey: "LINUX-1048", Seq: 1, Type: "issue.created"},
			{ID: 106, ProjectKey: "LINUX", Seq: 4, Type: "project.updated", PayloadID: "raw-9"},
		},
	}
	head := parityRun{
		Step: parityStep{SeedMaxEventID: 100, IDs: []replayIDRow{
			{Kind: idArtifact, LoggedID: "log-new-doc", LocalID: "doc-h"},
			{Kind: idComment, LoggedID: "log-reply", LocalID: "reply-h"},
			{Kind: idIssue, LoggedID: "LINUX-2000", LocalID: "LINUX-1049"},
		}},
		Seed: seed,
		Events: []parityEvent{
			{ID: 201, ArtifactID: "doc-h", Seq: 1, Type: "comment.created", PayloadID: "reply-h"},
			{ID: 202, IssueKey: "LINUX-1", Seq: 4, Type: "issue.updated"},
			{ID: 203, IssueKey: "LINUX-1", Seq: 8, Type: "issue.updated"},
			{ID: 204, ArtifactID: "doc-spec", Seq: 9, Type: "comment.created", PayloadID: "c1"},
			{ID: 205, IssueKey: "LINUX-1049", Seq: 1, Type: "issue.created"},
			{ID: 206, ProjectKey: "LINUX", Seq: 4, Type: "project.updated", PayloadID: "raw-9"},
		},
	}
	for _, run := range []parityRun{base, head} {
		for i := range run.Events {
			run.Events[i].PublishedAt = parityAt(12)
			run.Events[i].Marked = true
		}
	}
	want := map[int64]string{
		101: "artifact:log-new-doc comment.created log-reply #0",
		102: "issue:LINUX-1 issue.updated - #1",
		103: "issue:LINUX-1 issue.updated - #0",
		104: "artifact:log-spec comment.created log-c1 #0",
		105: "issue:LINUX-2000 issue.created - #0",
		106: "project:LINUX project.updated raw-9 #0",
	}
	got := base.keys()
	for id, key := range want {
		if got[id].String() != key {
			t.Errorf("base event %d keyed %q, want %q", id, got[id], key)
		}
	}
	headKeys := head.keys()
	for _, pair := range [][2]int64{{101, 201}, {102, 203}, {103, 202}, {104, 204}, {105, 205}, {106, 206}} {
		if got[pair[0]] != headKeys[pair[1]] {
			t.Errorf("base event %d keyed %q, head event %d keyed %q: they do not match", pair[0], got[pair[0]], pair[1], headKeys[pair[1]])
		}
	}
	report := compareParity(parityInput{Base: base, Head: head})
	if report.Compared != 6 || len(report.UnmatchedBase) != 0 || len(report.UnmatchedHead) != 0 {
		t.Fatalf("compared %d, unmatched base %v head %v; want 6 compared and none unmatched", report.Compared, report.UnmatchedBase, report.UnmatchedHead)
	}
}

func TestRecipientsParitySets(t *testing.T) {
	base := parityPublished(101, 1, "comment.created", "c1",
		"notifications.agent.ses-legacy",
		"notifications.agent.LINUX.ses-new",
		"notifications.role.legion-linux-lead",
		"notifications.role.LINUX.reviewer",
		"notifications.dispatch.issue.LINUX-1.comment.created",
		"notifications.dispatch.issue.LINUX.LINUX-1.comment.created",
		"intent:6b0c7a8e-0f4e-4d3c-9b2a-7d1e5f3a2c10",
		"notifications.agent.*",
		"notifications.agent.>",
		"notifications.agent.LINUX.ses.dotted",
		"notifications.role.LINUX.*",
		"notifications.role.LINUX.lead.dotted",
	)
	base.Refused = []string{"notifications.agent.ses-refused"}
	want := []string{"role:LINUX.reviewer", "role:" + contracts.RoleProject("legion-linux-lead") + ".legion-linux-lead",
		"session:ses-legacy", "session:ses-new", "session:ses-refused"}
	slices.Sort(want)
	if got := sortedAddressees(baseRecipients(base)); !slices.Equal(got, want) {
		t.Fatalf("base recipients %v, want %v", got, want)
	}

	head := parityPublished(201, 1, "comment.created", "c1")
	head.Rows = parityRows(
		atCommit("session", "ses-legacy", "route"),
		atCommit("session", "ses-new", "author"),
		atCommit("session", "ses-refused", "credit"),
		atCommit("role", "legion-linux-lead", "route"),
		atCommit("role", "LINUX.reviewer", "answer-party"),
		parityRow{Kind: "session", Addressee: "ses-lookup", Reason: "follower"},
	)
	if got := sortedAddressees(headRecipients(head)); !slices.Equal(got, want) {
		t.Fatalf("head recipients %v, want %v", got, want)
	}
	report := compareParity(parityPair(base, head))
	if report.Compared != 1 || len(report.Differing) != 0 {
		t.Fatalf("equal sets: compared %d, differing %+v", report.Compared, report.Differing)
	}
	head.Rows = head.Rows[1:]
	report = compareParity(parityPair(base, head))
	if got := addresseesOf(report.Differing); !slices.Equal(got, []string{"session:ses-legacy"}) {
		t.Fatalf("a head without the route's row: differing addressees %v, want session:ses-legacy", got)
	}
}

func TestRecipientsParityMentionRule(t *testing.T) {
	base := parityPublished(101, 1, "comment.created", "c1", paritySession("ses-a"), paritySession("ses-m"))
	head := parityPublished(201, 1, "comment.created", "c1")
	head.Rows = parityRows(atCommit("session", "ses-a", "author"), atCommit("role", "LINUX.lead", "route"))

	report := compareParity(parityPair(base, head))
	if got := addresseesOf(report.Differing); !slices.Equal(got, []string{"role:LINUX.lead", "session:ses-m"}) {
		t.Fatalf("no taken attempt: differing addressees %v, want role:LINUX.lead and session:ses-m", got)
	}

	head.Taken = []string{"ses-m"}
	report = compareParity(parityPair(base, head))
	if len(report.Differing) != 0 || report.SessionsTakenOut != 1 || report.RolesTakenOut != 1 {
		t.Fatalf("a taken attempt of ses-m: differing %+v, sessions taken out %d, roles taken out %d; want none, 1 and 1",
			report.Differing, report.SessionsTakenOut, report.RolesTakenOut)
	}

	base.Published = append(base.Published, contracts.RoleTopicPrefix+"LINUX.lead")
	head.Rows = parityRows(atCommit("role", "LINUX.lead", "route"))
	report = compareParity(parityPair(base, head))
	if got := addresseesOf(report.Differing); !slices.Equal(got, []string{"session:ses-a"}) || report.RolesTakenOut != 0 {
		t.Fatalf("differing addressees %v and roles taken out %d, want session:ses-a and 0", got, report.RolesTakenOut)
	}
}

func TestRecipientsParityTakeOutFromEitherDatabase(t *testing.T) {
	for _, where := range []string{"base", "head"} {
		base := parityPublished(101, 1, "comment.created", "c1", paritySession("ses-m"))
		head := parityPublished(201, 1, "comment.created", "c1")
		head.Rows = parityRows(atCommit("session", "ses-n", "author"))
		if where == "base" {
			base.Taken = []string{"ses-m", "ses-n"}
		} else {
			head.Taken = []string{"ses-n", "ses-m"}
		}
		report := compareParity(parityPair(base, head))
		if len(report.Differing) != 0 || report.SessionsTakenOut != 2 {
			t.Fatalf("taken attempts in the %s database: differing %+v, sessions taken out %d; want none and 2",
				where, report.Differing, report.SessionsTakenOut)
		}
	}
	// An unpinned role attempt still suppresses the role copy.
	base := parityPublished(101, 1, "comment.created", "c1")
	head := parityPublished(201, 1, "comment.created", "c1")
	head.Rows = parityRows(atCommit("role", "LINUX.lead", "route"))
	base.Taken = []string{""}
	report := compareParity(parityPair(base, head))
	if len(report.Differing) != 0 || report.RolesTakenOut != 1 || report.SessionsTakenOut != 0 {
		t.Fatalf("a taken attempt under no session: differing %+v, roles %d, sessions %d", report.Differing, report.RolesTakenOut, report.SessionsTakenOut)
	}
}

func TestRecipientsParitySetAsideRule(t *testing.T) {
	base := parityPublished(101, 1, "comment.created", "c1", paritySession("ses-a"))
	base.PublishedAt = time.Time{}
	head := parityPublished(201, 1, "comment.created", "c1")
	report := compareParity(parityPair(base, head))
	if report.SetAsideBase != 1 || report.SetAsideHead != 0 || report.Compared != 0 || len(report.Differing) != 0 || !report.failed() {
		t.Fatalf("an unpublished base event alone: set aside %d/%d, compared %d, differing %+v, failed %v; want it set aside and a failure, since no event was compared",
			report.SetAsideBase, report.SetAsideHead, report.Compared, report.Differing, report.failed())
	}
	head.PublishedAt = time.Time{}
	report = compareParity(parityPair(base, head))
	if report.SetAsideBase != 1 || report.SetAsideHead != 1 || len(report.HeadUnpublished) != 0 || !report.failed() {
		t.Fatalf("both unpublished alone: set aside %d/%d, head unpublished %v, failed %v; want both set aside and a failure, since no event was compared",
			report.SetAsideBase, report.SetAsideHead, report.HeadUnpublished, report.failed())
	}
	in := parityPair(base, head)
	compared, comparedHead := parityPublished(102, 2, "comment.created", "c2", paritySession("ses-b")), parityPublished(202, 2, "comment.created", "c2", paritySession("ses-b"))
	comparedHead.Rows = parityRows(atCommit("session", "ses-b", "author"))
	in.Base.Events = append(in.Base.Events, compared)
	in.Head.Events = append(in.Head.Events, comparedHead)
	report = compareParity(in)
	if report.SetAsideBase != 1 || report.Compared != 1 || report.failed() {
		t.Fatalf("both unpublished beside an equal compared event: set aside %d, compared %d, failed %v; want 1, 1 and no failure",
			report.SetAsideBase, report.Compared, report.failed())
	}
}

func TestRecipientsParityOutboxWaitThatDidNotEndQuiet(t *testing.T) {
	base := parityPublished(101, 1, "comment.created", "c1", paritySession("ses-a"))
	head := parityPublished(201, 1, "comment.created", "c1", paritySession("ses-a"))
	head.Rows = parityRows(atCommit("session", "ses-a", "author"))
	if report := compareParity(parityPair(base, head)); report.failed() {
		t.Fatalf("both waits quiet and equal recipients: a failure, %+v", report)
	}
	for _, c := range []struct{ side, ended, printed string }{
		{"base", replayOutboxBound, "outbox wait ended: base bound, head quiet"},
		{"head", replayOutboxStopped, "outbox wait ended: base quiet, head stopped"},
		{"head", replayOutboxUnread, "outbox wait ended: base quiet, head unread"},
		{"base", "", "outbox wait ended: base none, head quiet"},
	} {
		in := parityPair(base, head)
		step := &in.Head.Step
		if c.side == "base" {
			step = &in.Base.Step
		}
		step.OutboxWait = c.ended
		report := compareParity(in)
		var out bytes.Buffer
		report.write(&out)
		if !report.failed() || !report.Failed || report.Compared != 1 || len(report.Differing) != 0 ||
			!strings.Contains(out.String(), c.printed) || !strings.Contains(out.String(), "FAIL") {
			t.Errorf("the %s's wait ended %q: failed %v, compared %d, differing %+v; want a failure, the event compared equal, and %q:\n%s",
				c.side, c.ended, report.failed(), report.Compared, report.Differing, c.printed, out.String())
		}
	}
}

func TestRecipientsParityHeadUnpublishedWhereBasePublished(t *testing.T) {
	base := parityPublished(101, 1, "comment.created", "c1", paritySession("ses-a"))
	head := parityPublished(201, 1, "comment.created", "c1")
	head.Rows = parityRows(atCommit("session", "ses-a", "credit"))
	head.PublishedAt = time.Time{}
	report := compareParity(parityPair(base, head))
	if len(report.HeadUnpublished) != 1 || !strings.Contains(report.HeadUnpublished[0], "issue:LINUX-1 comment.created c1 #0") ||
		!strings.Contains(report.HeadUnpublished[0], "201") || !report.failed() || report.SetAsideHead != 0 {
		t.Fatalf("head unpublished %v, set aside %d, failed %v; want the event named, none set aside and a failure",
			report.HeadUnpublished, report.SetAsideHead, report.failed())
	}
}

func TestRecipientsParityHeadEventWithNoMark(t *testing.T) {
	base := parityPublished(101, 1, "comment.created", "c1", paritySession("ses-a"))
	head := parityPublished(201, 1, "comment.created", "c1")
	head.Rows = parityRows(atCommit("session", "ses-a", "author"))
	head.Marked = false
	in := parityPair(base, head)
	in.Head.Events = append(in.Head.Events, parityEvent{ID: 202, IssueKey: "LINUX-1", Issue: "LINUX-1", Seq: 2, Type: "issue.updated", CreatedAt: parityAt(11)})
	report := compareParity(in)
	if len(report.NoMark) != 2 || len(report.Differing) != 0 || !report.failed() {
		t.Fatalf("no mark %v, differing %+v, failed %v; want both head events named and a failure", report.NoMark, report.Differing, report.failed())
	}
}

func TestRecipientsParityHeadSendsAgainstRows(t *testing.T) {
	head := parityPublished(201, 1, "comment.created", "c1", paritySession("ses-a"))
	head.Rows = parityRows(atCommit("session", "ses-a", "route"), atCommit("session", "ses-k", "credit"))
	in := parityInput{Head: parityRun{Step: parityStep{SeedMaxEventID: 100}, Events: []parityEvent{head}}}
	report := compareParity(in)
	if got := addresseesOf(report.SendsDiffer); !slices.Equal(got, []string{"session:ses-k"}) || !report.failed() {
		t.Fatalf("a credit row not sent: sends differ at %v, failed %v; want session:ses-k", got, report.failed())
	}

	published := parityPublished(202, 2, "comment.created", "c2", paritySession("ses-a"))
	published.Rows = parityRows(atCommit("session", "ses-a", "route"), parityRow{Kind: "session", Addressee: "ses-p", Reason: "published"})
	in.Head.Events = []parityEvent{published}
	report = compareParity(in)
	if len(report.SendsDiffer) != 1 || len(report.SendsDiffer[0].Differences) != 1 || report.SendsDiffer[0].Differences[0].Side != paritySidePublishedRow {
		t.Fatalf("a published row on a marked event: sends differ %+v, want the published row", report.SendsDiffer)
	}

	mentioned := parityPublished(203, 3, "comment.created", "c3", paritySession("ses-a"))
	mentioned.Rows = parityRows(atCommit("session", "ses-a", "route"), atCommit("session", "ses-m", "author"), atCommit("role", "LINUX.lead", "route"))
	mentioned.Taken = []string{"ses-m"}
	unpublished := parityPublished(204, 4, "comment.created", "c4")
	unpublished.PublishedAt = time.Time{}
	unpublished.Rows = parityRows(atCommit("session", "ses-z", "credit"))
	in.Head.Events = []parityEvent{mentioned, unpublished}
	report = compareParity(in)
	if len(report.SendsDiffer) != 0 || report.SessionsTakenOut != 0 {
		t.Fatalf("a taken mention and an unpublished event: sends differ %+v; want none", report.SendsDiffer)
	}
}

func TestRecipientsParityApartRule(t *testing.T) {
	const (
		thread     = "5b0f7a3e-2c41-4d8e-9f16-0a7c3e5d2b81"
		reply      = "c2e4a6f8-1b3d-4e5f-8a7b-9c0d1e2f3a4b"
		ask        = "8d3a1f6c-7e2b-4a9d-b5c0-3f1e6a8d2c47"
		askComment = "e1f2a3b4-c5d6-4e7f-8a9b-0c1d2e3f4a5b"
	)
	session := func(id string) parityAddressee { return parityAddressee{Kind: "session", ID: id} }
	sessions := func(ids ...string) []parityAddressee {
		out := make([]parityAddressee, len(ids))
		for i, id := range ids {
			out[i] = session(id)
		}
		return out
	}
	lead := parityAddressee{Kind: "role", ID: "LINUX.lead"}
	event := func(id int64, on string) parityEvent {
		ev := parityPublished(id, 1, "comment.created", reply)
		ev.Notify, ev.ActorKind, ev.ActorID = true, "user", "alice"
		ev.Document, ev.Payload = "doc-1", recipients.Payload{ID: reply, ReplyTo: thread}
		switch on {
		case "session's reply":
			ev.Notify, ev.ActorKind, ev.ActorID = false, "session", "ses-writer"
		case "ask comment":
			ev.PayloadID, ev.Document, ev.Ask = askComment, "", ask
			ev.Payload = recipients.Payload{ID: askComment, AskID: ask}
		case "answer":
			ev.Type, ev.PayloadID, ev.Document, ev.Ask = "ask.answered", ask, "", ask
			ev.Payload = recipients.Payload{ID: ask}
		}
		return ev
	}
	cases := []struct {
		name     string
		on       string
		base     []string
		rows     []parityRow
		changes  []parityChange
		primary  map[string]string
		document map[string][]string
		moved    bool
	}{
		{name: "a claim at minute 11 names the claimant the base reached",
			base: []string{"ses-c"}, changes: []parityChange{{At: parityAt(11), Kind: parityChangeClaim, Issue: "LINUX-1", Names: sessions("ses-c")}}, moved: true},
		{name: "a claim after the publish excuses nothing",
			base: []string{"ses-c"}, changes: []parityChange{{At: parityAt(13), Kind: parityChangeClaim, Issue: "LINUX-1", Names: sessions("ses-c")}}},
		{name: "a claim on another issue excuses nothing",
			base: []string{"ses-c"}, changes: []parityChange{{At: parityAt(11), Kind: parityChangeClaim, Issue: "LINUX-2", Names: sessions("ses-c")}}},
		{name: "a claim excuses nothing on a session's reply, which tells no claimant", on: "session's reply",
			base: []string{"ses-c"}, changes: []parityChange{{At: parityAt(11), Kind: parityChangeClaim, Issue: "LINUX-1", Names: sessions("ses-c")}}},
		{name: "a leave of the event's thread names the session the head kept",
			rows: []parityRow{atCommit("session", "ses-l", "author")}, changes: []parityChange{{At: parityAt(11), Kind: parityChangeLeave, Issue: "LINUX-1", Thread: thread, Names: sessions("ses-l")}}, moved: true},
		{name: "a leave of another thread of the issue excuses nothing",
			rows: []parityRow{atCommit("session", "ses-l", "author")}, changes: []parityChange{{At: parityAt(11), Kind: parityChangeLeave, Issue: "LINUX-1", Thread: "c9", Names: sessions("ses-l")}}},
		{name: "a follow of the event's ask names the follower the base reached", on: "ask comment",
			base: []string{"ses-f"}, changes: []parityChange{{At: parityAt(11), Kind: parityChangeFollow, Issue: "LINUX-1", Ask: ask, Names: sessions("ses-f")}}, moved: true},
		{name: "a follow of another ask of the issue excuses nothing", on: "ask comment",
			base: []string{"ses-f"}, changes: []parityChange{{At: parityAt(11), Kind: parityChangeFollow, Issue: "LINUX-1", Ask: "ask-2", Names: sessions("ses-f")}}},
		{name: "a session's comment in the ask's thread names the follower the base reached on its answer", on: "answer",
			base: []string{"ses-f"}, changes: []parityChange{{At: parityAt(11), Kind: parityChangeComment, Issue: "LINUX-1", Ask: ask, Names: sessions("ses-f")}}, moved: true},
		{name: "a later comment in the same thread by the addressee",
			base: []string{"ses-t"}, changes: []parityChange{{At: parityAt(11), Kind: parityChangeComment, Issue: "LINUX-1", Thread: thread, Names: sessions("ses-t")}}, moved: true},
		{name: "a later comment in another thread excuses nothing",
			base: []string{"ses-t"}, changes: []parityChange{{At: parityAt(11), Kind: parityChangeComment, Issue: "LINUX-1", Thread: "c9", Names: sessions("ses-t")}}},
		{name: "a mention attempt of the comment that failed after the commit",
			base: []string{"ses-f"}, changes: []parityChange{{At: parityAt(11), Kind: parityChangeMention, Comment: reply, Names: sessions("ses-f")}}, moved: true},
		{name: "a credit change on the event's document names the credit",
			base: []string{"ses-k"}, changes: []parityChange{{At: parityAt(11), Kind: parityChangeCredit, Issue: "LINUX-1", Document: "doc-1", Names: sessions("ses-k")}}, moved: true},
		{name: "a credit change on the issue's primary document names the credit",
			base: []string{"ses-k"}, primary: map[string]string{"LINUX-1": "spec-1"},
			changes: []parityChange{{At: parityAt(11), Kind: parityChangeCredit, Issue: "LINUX-1", Document: "spec-1", Names: sessions("ses-k")}}, moved: true},
		{name: "a credit change on another document of the issue excuses nothing",
			base: []string{"ses-k"}, primary: map[string]string{"LINUX-1": "spec-1"},
			changes: []parityChange{{At: parityAt(11), Kind: parityChangeCredit, Issue: "LINUX-1", Document: "doc-2", Names: sessions("ses-k")}}},
		{name: "a credit change on the issue's primary document excuses nothing on an answer, which reads no credit", on: "answer",
			base: []string{"ses-k"}, primary: map[string]string{"LINUX-1": "spec-1"},
			changes: []parityChange{{At: parityAt(11), Kind: parityChangeCredit, Issue: "LINUX-1", Document: "spec-1", Names: sessions("ses-k")}}},
		{name: "a credit of the primary document where the issue lost its route",
			base: []string{"ses-k"}, primary: map[string]string{"LINUX-1": "spec-1"}, document: map[string][]string{"spec-1": {"ses-k"}},
			changes: []parityChange{{At: parityAt(11), Kind: parityChangeRoute, Issue: "LINUX-1", Names: []parityAddressee{lead}, GainedOrLost: true}}, moved: true},
		{name: "a credit of the primary document where the issue lost its route excuses nothing on an answer", on: "answer",
			base: []string{"ses-k"}, primary: map[string]string{"LINUX-1": "spec-1"}, document: map[string][]string{"spec-1": {"ses-k"}},
			changes: []parityChange{{At: parityAt(11), Kind: parityChangeRoute, Issue: "LINUX-1", Names: []parityAddressee{lead}, GainedOrLost: true}}},
		{name: "a credit of the document where the issue gained its session claim",
			base: []string{"ses-k"}, document: map[string][]string{"doc-1": {"ses-k"}},
			changes: []parityChange{{At: parityAt(11), Kind: parityChangeClaim, Issue: "LINUX-1", Names: sessions("ses-other"), GainedOrLost: true}}, moved: true},
		{name: "a credit row of the head where the issue lost its session claim",
			rows:    []parityRow{atCommit("session", "ses-k", "credit")},
			changes: []parityChange{{At: parityAt(11), Kind: parityChangeClaim, Issue: "LINUX-1", Names: sessions("ses-other"), GainedOrLost: true}}, moved: true},
		{name: "a credit where the route moved from one session to another counts",
			base: []string{"ses-k"}, document: map[string][]string{"doc-1": {"ses-k"}},
			changes: []parityChange{{At: parityAt(11), Kind: parityChangeRoute, Issue: "LINUX-1", Names: sessions("ses-a", "ses-b")}}},
		{name: "a credit where the session claim moved from one session to another counts",
			base: []string{"ses-k"}, document: map[string][]string{"doc-1": {"ses-k"}},
			changes: []parityChange{{At: parityAt(11), Kind: parityChangeClaim, Issue: "LINUX-1", Names: sessions("ses-b", "ses-a")}}},
		{name: "a credit with no route or claim change counts",
			base: []string{"ses-k"}, primary: map[string]string{"LINUX-1": "spec-1"}, document: map[string][]string{"spec-1": {"ses-k"}}},
		{name: "a route change names the route it left, the role the head's row holds",
			rows:    []parityRow{atCommit("role", "LINUX.lead", "route")},
			changes: []parityChange{{At: parityAt(11), Kind: parityChangeRoute, Issue: "LINUX-1", Names: []parityAddressee{lead, session("ses-x")}}}, moved: true},
		{name: "a route change names its new route's session that the base reached",
			base: []string{"ses-x"}, changes: []parityChange{{At: parityAt(11), Kind: parityChangeRoute, Issue: "LINUX-1", Names: sessions("ses-x")}}, moved: true},
		{name: "a route change excuses no route it neither left nor set",
			rows:    []parityRow{atCommit("role", "LINUX.other", "route")},
			changes: []parityChange{{At: parityAt(11), Kind: parityChangeRoute, Issue: "LINUX-1", Names: []parityAddressee{lead, session("ses-x")}}}},
	}
	for _, c := range cases {
		var subjects []string
		for _, s := range c.base {
			subjects = append(subjects, paritySession(s))
		}
		base := event(101, c.on)
		base.Published = subjects
		head := event(201, c.on)
		head.Rows = c.rows
		// Keep head sends equal to its rows to isolate the cross-build comparison.
		for _, row := range c.rows {
			if row.Kind == "role" {
				head.Published = append(head.Published, contracts.RoleTopicPrefix+row.Addressee)
			} else {
				head.Published = append(head.Published, paritySession(row.Addressee))
			}
		}
		in := parityPair(base, head)
		in.Changes, in.PrimaryDocument, in.DocumentCredits = c.changes, c.primary, c.document
		report := compareParity(in)
		switch {
		case c.moved && (len(report.Moved) != 1 || len(report.Differing) != 0 || report.failed()):
			t.Errorf("%s: moved %+v, differing %+v; want it listed apart and no failure", c.name, report.Moved, report.Differing)
		case c.moved && report.Moved[0].Differences[0].Change == "":
			t.Errorf("%s: the moved difference names no change", c.name)
		case !c.moved && (len(report.Moved) != 0 || len(report.Differing) != 1 || !report.failed()):
			t.Errorf("%s: moved %+v, differing %+v; want it counted and a failure", c.name, report.Moved, report.Differing)
		}
	}
}

func TestRecipientsParityChangeOf(t *testing.T) {
	at := parityAt(11)
	route := func(before *string, after string) parityChangeRow {
		return parityChangeRow{At: at, Type: "issue.updated", Issue: "LINUX-1", ActorKind: "user", ActorID: "alice", RouteBefore: before,
			Payload: []byte(`{"key":"LINUX-1","changed":["route"],"route":` + after + `}`)}
	}
	text := func(s string) *string { return &s }
	lead := parityRoleOf("lead")
	session := func(id string) parityAddressee { return parityAddressee{Kind: "session", ID: id} }
	cases := []struct {
		name string
		row  parityChangeRow
		want parityChange
		ok   bool
	}{
		{name: "a session claims an unclaimed issue",
			row:  parityChangeRow{At: at, Type: "issue.claimed", Issue: "LINUX-1", Payload: []byte(`{"claim":{"actor":{"kind":"session","id":"ses-b"}},"previous_claim":null}`)},
			want: parityChange{At: at, Kind: parityChangeClaim, Issue: "LINUX-1", Names: []parityAddressee{session("ses-b")}, GainedOrLost: true}, ok: true},
		{name: "a session takes the claim of another",
			row:  parityChangeRow{At: at, Type: "issue.claimed", Issue: "LINUX-1", Payload: []byte(`{"claim":{"actor":{"kind":"session","id":"ses-b"}},"previous_claim":{"actor":{"kind":"session","id":"ses-a"}}}`)},
			want: parityChange{At: at, Kind: parityChangeClaim, Issue: "LINUX-1", Names: []parityAddressee{session("ses-b"), session("ses-a")}}, ok: true},
		{name: "a session takes a person's claim",
			row:  parityChangeRow{At: at, Type: "issue.claimed", Issue: "LINUX-1", Payload: []byte(`{"claim":{"actor":{"kind":"session","id":"ses-b"}},"previous_claim":{"actor":{"kind":"user","id":"alice"}}}`)},
			want: parityChange{At: at, Kind: parityChangeClaim, Issue: "LINUX-1", Names: []parityAddressee{session("ses-b")}, GainedOrLost: true}, ok: true},
		{name: "a session releases its claim",
			row:  parityChangeRow{At: at, Type: "issue.released", Issue: "LINUX-1", Payload: []byte(`{"claim":null,"previous_claim":{"actor":{"kind":"session","id":"ses-a"}}}`)},
			want: parityChange{At: at, Kind: parityChangeClaim, Issue: "LINUX-1", Names: []parityAddressee{session("ses-a")}, GainedOrLost: true}, ok: true},
		{name: "a person's claim taken by another person",
			row: parityChangeRow{At: at, Type: "issue.claimed", Issue: "LINUX-1", Payload: []byte(`{"claim":{"actor":{"kind":"user","id":"bob"}},"previous_claim":{"actor":{"kind":"user","id":"alice"}}}`)}},
		{name: "the route moves from one session to another",
			row:  route(text("session:ses-a"), `"session:ses-b"`),
			want: parityChange{At: at, Kind: parityChangeRoute, Issue: "LINUX-1", Names: []parityAddressee{session("ses-a"), session("ses-b")}}, ok: true},
		{name: "an issue with no route gains one",
			row:  route(text(""), `"role:lead"`),
			want: parityChange{At: at, Kind: parityChangeRoute, Issue: "LINUX-1", Names: []parityAddressee{lead}, GainedOrLost: true}, ok: true},
		{name: "an issue gains a route that model.ParseRoute refuses",
			row:  route(text(""), `"role:LINUX.lead"`),
			want: parityChange{At: at, Kind: parityChangeRoute, Issue: "LINUX-1", GainedOrLost: true}, ok: true},
		{name: "an issue loses its route",
			row:  route(text("role:lead"), `null`),
			want: parityChange{At: at, Kind: parityChangeRoute, Issue: "LINUX-1", Names: []parityAddressee{parityRoleOf("lead")}, GainedOrLost: true}, ok: true},
		{name: "a route set where no earlier event holds the route before it",
			row:  route(nil, `"session:ses-b"`),
			want: parityChange{At: at, Kind: parityChangeRoute, Issue: "LINUX-1", Names: []parityAddressee{session("ses-b")}}, ok: true},
		{name: "an issue update that left the route alone",
			row: parityChangeRow{At: at, Type: "issue.updated", Issue: "LINUX-1", RouteBefore: text("session:ses-a"), Payload: []byte(`{"changed":["title"],"route":"session:ses-a"}`)}},
		{name: "a session follows an ask",
			row:  parityChangeRow{At: at, Type: "ask.follower_added", Issue: "LINUX-1", ActorKind: "user", ActorID: "alice", Payload: []byte(`{"ask_id":"ask-1","session_id":"ses-f"}`)},
			want: parityChange{At: at, Kind: parityChangeFollow, Issue: "LINUX-1", Ask: "ask-1", Names: []parityAddressee{session("ses-f")}}, ok: true},
		{name: "a session leaves a thread",
			row:  parityChangeRow{At: at, Type: "thread.follower_removed", Issue: "LINUX-1", Payload: []byte(`{"comment_id":"c1","session_id":"ses-l"}`)},
			want: parityChange{At: at, Kind: parityChangeLeave, Issue: "LINUX-1", Thread: "c1", Names: []parityAddressee{session("ses-l")}}, ok: true},
		{name: "a removed subscription",
			row: parityChangeRow{At: at, Type: "subscription.removed", Issue: "LINUX-1", Payload: []byte(`{"session_id":"ses-s","topics":[]}`)}},
		{name: "a session's version of a document",
			row:  parityChangeRow{At: at, Type: "artifact.version", Issue: "LINUX-1", Document: "doc-1", ActorKind: "session", ActorID: "ses-k", Payload: []byte(`{"artifact_id":"doc-1"}`)},
			want: parityChange{At: at, Kind: parityChangeCredit, Issue: "LINUX-1", Document: "doc-1", Names: []parityAddressee{session("ses-k")}}, ok: true},
		{name: "a person's version of a document",
			row: parityChangeRow{At: at, Type: "artifact.version", Issue: "LINUX-1", Document: "doc-1", ActorKind: "user", ActorID: "alice", Payload: []byte(`{"artifact_id":"doc-1"}`)}},
		{name: "a session's reply in a thread",
			row:  parityChangeRow{At: at, Type: "comment.created", Issue: "LINUX-1", ActorKind: "session", ActorID: "ses-t", Payload: []byte(`{"id":"c2","reply_to":"c1"}`)},
			want: parityChange{At: at, Kind: parityChangeComment, Issue: "LINUX-1", Thread: "c1", Names: []parityAddressee{session("ses-t")}}, ok: true},
		{name: "a session's comment in an ask's thread",
			row:  parityChangeRow{At: at, Type: "comment.created", Issue: "LINUX-1", ActorKind: "session", ActorID: "ses-f", Payload: []byte(`{"id":"c3","ask_id":"ask-1"}`)},
			want: parityChange{At: at, Kind: parityChangeComment, Issue: "LINUX-1", Ask: "ask-1", Names: []parityAddressee{session("ses-f")}}, ok: true},
	}
	for _, c := range cases {
		got, ok := parityChangeOf(c.row)
		if ok != c.ok || (ok && !reflect.DeepEqual(got, c.want)) {
			t.Errorf("%s: %#v, %v; want %#v, %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestRecipientsParityStepDirectory(t *testing.T) {
	dir := t.TempDir()
	meta := `{"window_start":"2026-12-20T10:00:00Z","replay":{"replay_seed_max_event_id":100,"inputs":{"rate_factor":0.2},` +
		`"outbox_wait":{"bound_s":900,"wait_s":900.2,"ended":"bound","polls":450,"poll_errors":0,"unpublished_events":3,"pending_rows":{}}}}`
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(meta), 0o600); err != nil {
		t.Fatal(err)
	}
	ids := `{"kind":"comment","logged_id":"log-1","local_id":"loc-1"}` + "\n" + `{"kind":"issue","logged_id":"LINUX-2000","local_id":"LINUX-1048"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, replayIDsFile), []byte(ids), 0o644); err != nil {
		t.Fatal(err)
	}
	step, err := readParityStep(dir)
	if err != nil {
		t.Fatal(err)
	}
	wantIDs := []replayIDRow{{Kind: idComment, LoggedID: "log-1", LocalID: "loc-1"}, {Kind: idIssue, LoggedID: "LINUX-2000", LocalID: "LINUX-1048"}}
	if step.SeedMaxEventID != 100 || !slices.Equal(step.IDs, wantIDs) || !step.WindowStart.Equal(time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)) || step.Dir != dir ||
		step.OutboxWait != replayOutboxBound {
		t.Fatalf("step %+v", step)
	}

	if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(`{"window_start":"2026-12-20T10:00:00Z","replay":{"replay_seed_max_event_id":100}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if step, err := readParityStep(dir); err != nil || step.OutboxWait != "" {
		t.Fatalf("a meta.json with no outbox wait: step %+v, error %v; want no wait and no error", step, err)
	}

	if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(`{"window_start":"2026-12-20T10:00:00Z","replay":{"inputs":{}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readParityStep(dir); err == nil || !strings.Contains(err.Error(), "replay_seed_max_event_id") {
		t.Fatalf("a meta.json without replay_seed_max_event_id: error %v, want one naming it", err)
	}
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "meta.json"), []byte(meta), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readParityStep(other); err == nil || !strings.Contains(err.Error(), replayIDsFile) {
		t.Fatalf("a step directory without %s: error %v, want one naming it", replayIDsFile, err)
	}

	seedEvent := parityPublished(100, 1, "comment.created", "c0", paritySession("ses-seed"))
	base := parityPublished(101, 2, "comment.created", "c1", paritySession("ses-a"))
	head := parityPublished(101, 2, "comment.created", "c1")
	head.Rows = parityRows(atCommit("session", "ses-a", "author"))
	in := parityPair(base, head)
	in.Base.Events = append(in.Base.Events, seedEvent)
	report := compareParity(in)
	if report.Compared != 1 || len(report.UnmatchedBase) != 0 || len(report.Differing) != 0 {
		t.Fatalf("a seed event beside a replayed one: compared %d, unmatched %v, differing %+v; want 1 and none", report.Compared, report.UnmatchedBase, report.Differing)
	}
}

func TestRecipientsParityReport(t *testing.T) {
	ok := parityPublished(101, 1, "comment.created", "c1", paritySession("ses-a"))
	okHead := parityPublished(201, 1, "comment.created", "c1", paritySession("ses-a"))
	okHead.Rows = parityRows(atCommit("session", "ses-a", "credit"))
	clean := compareParity(parityPair(ok, okHead))
	if clean.failed() || clean.ByReason["credit"] != 1 || clean.ByType["comment.created"] != 1 || clean.RowsPerEvent[1] != 1 {
		t.Fatalf("a clean comparison: failed %v, by reason %v, by type %v, rows per event %v", clean.failed(), clean.ByReason, clean.ByType, clean.RowsPerEvent)
	}

	differing := parityPublished(102, 2, "comment.created", "c2", paritySession("ses-b"))
	differingHead := parityPublished(202, 2, "comment.created", "c2", paritySession("ses-b"))
	moved := parityPublished(103, 3, "comment.created", "c3", paritySession("ses-c"))
	movedHead := parityPublished(203, 3, "comment.created", "c3")
	for _, ev := range []*parityEvent{&moved, &movedHead} {
		ev.Notify, ev.ActorKind, ev.ActorID = true, "user", "alice"
	}
	onlyBase := parityPublished(104, 4, "comment.created", "c4")
	in := parityInput{
		Base:    parityRun{Step: parityQuiet(), Events: []parityEvent{ok, differing, moved, onlyBase}},
		Head:    parityRun{Step: parityQuiet(), Events: []parityEvent{okHead, differingHead, movedHead}},
		Changes: []parityChange{{At: parityAt(11), Kind: parityChangeClaim, Issue: "LINUX-1", Names: []parityAddressee{{Kind: "session", ID: "ses-c"}}}},
	}
	report := compareParity(in)
	baseLog, err := readLatencyLog(strings.NewReader(parityRequestLines("POST", "/api/v1/issues/{key}/comments", 100, 300)), time.Time{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	headLog, err := readLatencyLog(strings.NewReader(parityRequestLines("POST", "/api/v1/issues/{key}/comments", 100, 900)+
		parityRequestLines("GET", "/api/v1/issues/{key}", 50, 4000)), time.Time{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	report.Latency = parityLatencies(baseLog, headLog)
	if len(report.Latency) != 1 || report.Latency[0].Family != "POST /api/v1/issues/{key}/comments" || report.Latency[0].Verdict != parityLatencyOver ||
		report.Latency[0].Head.P95 != 900 || report.Latency[0].Base.P99 != 300 {
		t.Fatalf("latency %+v: want the one write family, its head over the 500 ms limit", report.Latency)
	}
	var out bytes.Buffer
	report.write(&out)
	text := out.String()
	for _, want := range []string{
		"compared events: 3",
		"comment.created: 3",
		"by reason: credit 1",
		"outbox wait ended: base quiet, head quiet",
		"writes refused as the product now refuses them, in no family's times: 0 at the head",
		"refused writes that one side alone lists, by the recording's event: 0",
		"differing events: 1",
		"issue:LINUX-1 comment.created c2 #0 (base 102, head 202): session:ses-b base only",
		"moved to commit time: 1",
		"issue:LINUX-1 comment.created c3 #0 (base 103, head 203): session:ses-c base only, change: claim",
		"unmatched base events: 1",
		"issue:LINUX-1 comment.created c4 #0 (base 104)",
		"head events whose sends and rows differ: 1",
		"issue:LINUX-1 comment.created c2 #0 (head 202): session:ses-b sent, no row",
		"head events left unpublished whose base event was published: 0",
		"replayed head events with no mark: 0",
		"head rows per event:",
		"POST /api/v1/issues/{key}/comments",
		"p95 500 ms",
		"OVER",
		"FAIL: 3 compared, 1 differing, 1 unmatched, 1 whose sends and rows differ, 0 left unpublished, 0 with no mark, 0 refused on one side alone; outbox wait ended quiet at the base and quiet at the head",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the report lacks %q:\n%s", want, text)
		}
	}
	if !report.failed() {
		t.Fatal("a report with a differing event, an unmatched one and a send without a row does not fail")
	}
	b, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"compared", "compared_by_type", "compared_by_reason", "sessions_taken_out", "roles_taken_out", "set_aside_base",
		"set_aside_head", "base_outbox_wait", "head_outbox_wait", "differing", "moved", "unmatched_base", "unmatched_head", "sends_differ",
		"head_unpublished", "no_mark", "rows_per_event", "latency", "failed"} {
		if _, ok := fields[k]; !ok {
			t.Errorf("the JSON report lacks %s", k)
		}
	}
	if latency, _ := fields["latency"].([]any); len(latency) != 1 || latency[0].(map[string]any)["verdict"] != "OVER" {
		t.Errorf("the JSON report's latency is %v; want the one write family with verdict OVER", fields["latency"])
	}
}

func TestRecipientsParityReportUnjudgedFamily(t *testing.T) {
	ok := parityPublished(101, 1, "comment.created", "c1", paritySession("ses-a"))
	okHead := parityPublished(201, 1, "comment.created", "c1", paritySession("ses-a"))
	okHead.Rows = parityRows(atCommit("session", "ses-a", "credit"))
	report := compareParity(parityPair(ok, okHead))
	baseLog, err := readLatencyLog(strings.NewReader(parityRequestLines("POST", "/api/v1/issues/{key}/comments", 100, 300)), time.Time{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	headLog, err := readLatencyLog(strings.NewReader(parityRequestLines("POST", "/api/v1/issues/{key}/labels", 100, 300)), time.Time{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	baseLog.routes[routeKey{method: "DELETE", route: "/api/v1/issues/{key}/labels/{label}"}] = &routeLatency{}
	report.Latency = parityLatencies(baseLog, headLog)
	var out bytes.Buffer
	report.write(&out)
	b, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var fields struct {
		Latency []map[string]any `json:"latency"`
	}
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	want := []struct{ family, cells, verdict string }{
		{"DELETE /api/v1/issues/{key}/labels/{label}", "base no request; head no request", "unjudged"},
		{"POST /api/v1/issues/{key}/comments", "base p95 300 p99 300 (100 requests); head no request", "unjudged"},
		{"POST /api/v1/issues/{key}/labels", "base no request; head p95 300 p99 300 (100 requests)", "within"},
	}
	if len(fields.Latency) != len(want) {
		t.Fatalf("the JSON report's latency is %v; want %d write families", fields.Latency, len(want))
	}
	for i, w := range want {
		line := "  " + w.family + ": " + w.cells + "; " + w.verdict + "\n"
		if !strings.Contains(out.String(), line) {
			t.Errorf("the report lacks %q:\n%s", line, out.String())
		}
		if got := fields.Latency[i]; got["family"] != w.family || got["verdict"] != w.verdict {
			t.Errorf("the JSON report's latency row %d is %v; want family %s with verdict %s, as the text prints it", i, got, w.family, w.verdict)
		}
	}
}

func parityRequestLines(method, route string, n int, slowest int64) string {
	var b strings.Builder
	for i := range n {
		ms := int64(10)
		if i >= n-n/10 {
			ms = slowest
		}
		b.WriteString(`time=2026-12-20T10:00:01.000Z level=INFO msg="dispatch: request" method=` + method + ` route=` + route +
			` status=200 elapsed_ms=` + strconv.FormatInt(ms, 10) + ` db_ms=1` + "\n")
	}
	return b.String()
}

func sortedAddressees(set map[parityAddressee]bool) []string {
	var out []string
	for a := range set {
		out = append(out, a.String())
	}
	slices.Sort(out)
	return out
}

func TestRecipientsParityRemeasureVerdict(t *testing.T) {
	runs := func(writeMs ...int64) []latencyLog {
		var out []latencyLog
		for _, ms := range writeMs {
			l, err := readLatencyLog(strings.NewReader(parityRequestLines("POST", "/api/v1/issues/{key}/comments", 100, ms)+
				parityRequestLines("GET", "/api/v1/agents/{session_id}/answers", 100, ms/10)+
				parityRequestLines("GET", "/api/v1/issues/{key}", 100, 9000)), time.Time{}, time.Time{})
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, l)
		}
		return out
	}
	rows := parityRemeasure(parityFigureWrites, runs(300, 400, 500), runs(450, 600, 700))
	if len(rows) != 1 || rows[0].Family != "POST /api/v1/issues/{key}/comments" || !rows[0].Pass ||
		!slices.Equal(rows[0].HeadP95, []int64{450, 600, 700}) || !slices.Equal(rows[0].BaseP99, []int64{300, 400, 500}) {
		t.Fatalf("a head whose lowest run is under the base's highest: %+v; want the one write family, passing", rows)
	}
	if rows := parityRemeasure(parityFigureWrites, runs(300, 400, 500), runs(600, 700, 800)); len(rows) != 1 || rows[0].Pass {
		t.Fatalf("a head whose lowest run is over the base's highest: %+v; want it failing", rows)
	}
	rows = parityRemeasure(parityFigureAnswers, runs(300, 400, 500), runs(600, 700, 800))
	if len(rows) != 1 || rows[0].Family != "GET /api/v1/agents/{session_id}/answers" || rows[0].Pass {
		t.Fatalf("the answers figure: %+v; want the answers poll alone, failing", rows)
	}
	var out bytes.Buffer
	if err := writeRemeasure(&out, parityFigureAnswers, rows); err == nil || !strings.Contains(out.String(), "FAIL") {
		t.Fatalf("a failing figure's report %q and error %v; want FAIL and an error", out.String(), err)
	}
	out.Reset()
	if err := writeRemeasure(&out, parityFigureWrites, nil); err == nil {
		t.Fatalf("a figure with no family in its runs passed: %q", out.String())
	}
}

func TestRecipientsParityIDRecordHoldsEveryCreatedMessage(t *testing.T) {
	p := rpPlan(t, rpOptions(), []string{
		rpEvent(1, "message.created", "ACME-1", rpDaemon, time.Second, map[string]any{"id": "M1", "body": "m"}),
		rpEvent(2, "message.created", "ACME-1", rpSession, 2*time.Second, map[string]any{"id": "M2", "body": "n"}),
	}, nil)
	rr := &replayRun{futures: map[replayRef]*replayFuture{}}
	for _, act := range p.Actions {
		for _, stg := range act.Stages {
			for _, r := range stg {
				for _, pr := range r.Produces {
					rr.futures[pr.Ref] = &replayFuture{done: make(chan struct{})}
				}
			}
		}
	}
	for _, logged := range []string{"M1", "M2"} {
		if rr.futures[replayRef{idMessage, logged}] == nil {
			t.Fatalf("the plan's create of message %s produces nothing the run records: futures %v", logged, slices.Collect(maps.Keys(rr.futures)))
		}
	}
	for i, act := range p.Actions {
		produced := map[replayRef]string{}
		for _, stg := range act.Stages {
			for _, r := range stg {
				for _, pr := range r.Produces {
					produced[pr.Ref] = "local-" + strconv.Itoa(i)
				}
			}
		}
		rr.settle(act, produced)
	}
	ids := rr.idRecord()
	want := []replayIDRow{{Kind: idMessage, LoggedID: "M1", LocalID: "local-0"}, {Kind: idMessage, LoggedID: "M2", LocalID: "local-1"}}
	if !slices.Equal(ids, want) {
		t.Fatalf("the id record holds %+v, want %+v", ids, want)
	}

	base := parityPublished(101, 1, "message.created", "base-m1", paritySession("ses-a"))
	head := parityPublished(201, 1, "message.created", "head-m1", paritySession("ses-a"))
	head.Rows = parityRows(atCommit("session", "ses-a", "route"))
	in := parityPair(base, head)
	in.Base.Step.IDs = []replayIDRow{{Kind: idMessage, LoggedID: "M1", LocalID: "base-m1"}}
	in.Head.Step.IDs = []replayIDRow{{Kind: idMessage, LoggedID: "M1", LocalID: "head-m1"}}
	report := compareParity(in)
	if report.Compared != 1 || len(report.UnmatchedBase)+len(report.UnmatchedHead) != 0 || report.failed() {
		t.Fatalf("a message each run created under its own id: compared %d, unmatched %v %v, failed %v; want it matched by its logged id",
			report.Compared, report.UnmatchedBase, report.UnmatchedHead, report.failed())
	}
}
