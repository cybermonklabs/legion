package outbox

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
)

func TestARolesRowIsTheBatchsAloneOnlyWhereNothingElseReachedTheRole(t *testing.T) {
	t.Parallel()
	const role, ownerTopic = "reviewer", "notifications.dispatch.issue.TT.T-1.comment.created"
	dest := destination{subject: subjectnamestest.RoleTopic(role), role: role, reason: model.RecipientReasonRoute}
	oldForm := contracts.RoleTopicPrefix + role
	for _, row := range []struct {
		name                    string
		recorded, single, batch []string
		batched                 bool
	}{
		{name: "the batch's own acknowledgement", batch: []string{dest.subject}, batched: true},
		{name: "the batch's own acknowledgement of the old form", batch: []string{oldForm}, batched: true},
		{name: "a single acknowledgement beside another batched destination", single: []string{dest.subject}, batch: []string{ownerTopic}},
		{name: "a single acknowledgement of the old form beside the batched subject", single: []string{oldForm}, batch: []string{dest.subject}},
		{name: "the old form recorded by an earlier batch beside the batched subject", recorded: []string{oldForm}, batch: []string{dest.subject}},
		{name: "not reached", batch: []string{ownerTopic}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			event := &batchEvent{
				pendingEvent:   pendingEvent{destinations: row.recorded},
				destinationsOf: []destination{dest},
				sends:          []*chainSend{{dest: dest, tryOpened: true}},
				outcome:        outcome{reached: append(slices.Clone(row.single), row.batch...), whileHeld: row.batch},
			}
			want := []eventRecipient{{
				Kind: model.RecipientKindRole, Addressee: role, Reason: model.RecipientReasonRoute, Place: 1, WhileHeld: row.batched,
			}}
			if got := (Deps{}).roleTries(event); !slices.Equal(got, want) {
				t.Errorf("recipient rows %+v, want %+v", got, want)
			}
		})
	}
}

// Every event of a batch waits for these rows before the batch is recorded.
func TestTheRowsOfAnEventWithManyRecipientsDoNotHoldUpItsBatch(t *testing.T) {
	t.Parallel()
	const roles, limit = 3000, 10 * time.Second
	event := &batchEvent{}
	for i := range roles {
		role := fmt.Sprintf("role-%04d", i)
		dest := destination{subject: subjectnamestest.RoleTopic(role), role: role, reason: model.RecipientReasonAnswerParty}
		event.destinationsOf = append(event.destinationsOf, dest)
		event.sends = append(event.sends, &chainSend{dest: dest, tryOpened: true})
		event.outcome.reached = append(event.outcome.reached, dest.subject)
	}
	event.outcome.whileHeld = slices.Clone(event.outcome.reached)
	started := time.Now()
	rows := (Deps{}).roleTries(event)
	if took := time.Since(started); took > limit {
		t.Errorf("the rows of %d roles took %s, want at most %s", roles, took, limit)
	}
	if len(rows) != roles || slices.ContainsFunc(rows, func(row eventRecipient) bool { return !row.WhileHeld }) {
		t.Errorf("%d rows, want %d, each reached by the batch alone", len(rows), roles)
	}
}
