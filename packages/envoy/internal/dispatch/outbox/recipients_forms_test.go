package outbox

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The record of an event that an older build wrote with no rows adds a session's row where the
// session's copy was recorded on any of its subjects, and no row for a copy that names another
// session.
func TestTheLookupPathAddsTheRowOfACopyRecordedOnAnySubjectOfItsSession(t *testing.T) {
	t.Parallel()
	const session, other = "ses_reached", "ses_other"
	form := func(subject string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatalf("build a per-session form: %v", err)
		}
		return subject
	}
	for _, row := range []struct {
		name, recorded string
		reached        bool
	}{
		{"its agent subject", contracts.LegacyAgentSubject(session), true},
		{"its agent subject under a project", contracts.AgentSubject("TT", session), true},
		{"Dispatch's form", dispatchForm(t, "TT", session), true},
		{"Dispatch's form with no project", dispatchForm(t, contracts.NoProject, session), true},
		{"the merge-state copy", form(native.MergeStateSubject("acme", "widgets", "7", session)), true},
		{"the broker's wake", form(native.BrokerWakeSubject(session)), true},
		{"the listener's notice", form(native.NoticeSubject("TT", session)), true},
		{"another session's agent subject", contracts.LegacyAgentSubject(other), false},
		{"Dispatch's form of another session", dispatchForm(t, "TT", other), false},
		{"a malformed subject under Dispatch's prefix", dispatchForm(t, "TT", session) + ".more", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var want []eventRecipient
			if row.reached {
				want = []eventRecipient{{Kind: model.RecipientKindSession, Addressee: session, Reason: model.RecipientReasonFollower, Place: 1}}
			}
			selected := []destination{{subject: contracts.LegacyAgentSubject(session), reason: model.RecipientReasonFollower}}
			event := &batchEvent{pendingEvent: pendingEvent{destinations: []string{row.recorded}}, destinationsOf: selected}
			if got := (Deps{}).lookupPathRecipients(event); !slices.Equal(got, want) {
				t.Errorf("a copy that an earlier batch recorded on %s: rows %+v, want %+v", row.recorded, got, want)
			}
		})
	}
}

// A session id as long as Envoy's bound gets its row, and one a byte longer gets none.
func TestTheLookupPathWritesTheRowOfASessionAtEnvoysBound(t *testing.T) {
	t.Parallel()
	atBound := strings.Repeat("s", native.NativeSessionIDMaxBytes)
	event := &batchEvent{}
	for _, session := range []string{atBound, atBound + "s"} {
		subject := contracts.LegacyAgentSubject(session)
		event.destinationsOf = append(event.destinationsOf, destination{subject: subject, reason: model.RecipientReasonFollower})
		event.outcome.reached = append(event.outcome.reached, subject)
	}
	want := []eventRecipient{{Kind: model.RecipientKindSession, Addressee: atBound, Reason: model.RecipientReasonFollower, Place: 1}}
	if got := (Deps{}).lookupPathRecipients(event); !slices.Equal(got, want) {
		t.Errorf("the rows of a session at the bound and of one past it: %+v, want %+v", got, want)
	}
}

func TestLegacyRecipientEvidenceFollowsItsOwnDestination(t *testing.T) {
	t.Parallel()
	const session = "ses_reached"
	dest := destination{subject: contracts.LegacyAgentSubject(session), reason: model.RecipientReasonFollower}
	for _, row := range []struct {
		name             string
		recorded, single []string
		batch            []string
		marked, batched  bool
		want             bool
	}{
		{name: "new batch acknowledgement", batch: []string{dest.subject}, batched: true, want: true},
		{name: "single acknowledgement beside another batched destination", single: []string{dest.subject}, batch: []string{"notifications.dispatch.issue.TT.T-1.comment.created"}, want: true},
		{name: "single acknowledgement of another form beside a batched subject", single: []string{contracts.AgentSubject("TT", session)}, batch: []string{dest.subject}, want: true},
		{name: "persisted project form beside another batched destination", recorded: []string{contracts.AgentSubject("TT", session)}, batch: []string{"notifications.dispatch.issue.TT.T-1.comment.created"}, want: true},
		{name: "not reached", batch: []string{"notifications.dispatch.issue.TT.T-1.comment.created"}},
		{name: "marked snapshot", batch: []string{dest.subject}, marked: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			event := &batchEvent{
				pendingEvent:   pendingEvent{marked: row.marked, destinations: row.recorded},
				destinationsOf: []destination{dest},
				outcome:        outcome{reached: append(slices.Clone(row.single), row.batch...), whileHeld: row.batch},
			}
			var want []eventRecipient
			if row.want {
				want = []eventRecipient{{
					Kind: model.RecipientKindSession, Addressee: session, Reason: model.RecipientReasonFollower, Place: 1, WhileHeld: row.batched,
				}}
			}
			if got := (Deps{}).lookupPathRecipients(event); !slices.Equal(got, want) {
				t.Errorf("recipient rows %+v, want %+v", got, want)
			}
		})
	}
}

// Every event of a batch waits for these rows before the batch is recorded. They take well under a
// second where the subjects that the event reached outside its batch are listed once, and more than a
// minute where they are looked for again for each recipient.
func TestTheRowsOfAnEventWithManyRecipientsDoNotHoldUpItsBatch(t *testing.T) {
	t.Parallel()
	const sessions, limit = 3000, 10 * time.Second
	event := &batchEvent{}
	for i := range sessions {
		subject := contracts.LegacyAgentSubject(fmt.Sprintf("ses_%04d", i))
		event.destinationsOf = append(event.destinationsOf, destination{subject: subject, reason: model.RecipientReasonCredit})
		event.outcome.reached = append(event.outcome.reached, subject)
	}
	event.outcome.whileHeld = slices.Clone(event.outcome.reached)
	started := time.Now()
	rows := (Deps{}).lookupPathRecipients(event)
	if took := time.Since(started); took > limit {
		t.Errorf("the rows of %d sessions took %s, want at most %s", sessions, took, limit)
	}
	if len(rows) != sessions || slices.ContainsFunc(rows, func(row eventRecipient) bool { return !row.WhileHeld }) {
		t.Errorf("%d rows, want %d, each reached by the batch alone", len(rows), sessions)
	}
}
