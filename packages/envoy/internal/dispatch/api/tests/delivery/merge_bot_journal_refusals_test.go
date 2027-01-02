//go:build testhooks

package delivery_test

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
)

func TestMergeBotJournalAnswersARefusalsKindAndWhenItWasRecorded(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice")
	bot := mergebotstore.New(db.Pool)
	staging := landingStaging(t, db)
	today, earlier := intendMerge(t, bot, staging, 5), intendMerge(t, bot, staging, 6)
	writtenDaysAgo(t, db, earlier)
	before := apitest.DatabaseClock(t, db)
	intendMerge(t, bot, staging, 7)
	refusals := map[int]struct {
		id           int64
		kind, reason string
	}{
		5: {today, mergebot.RefusedByGitHub, "Pull Request is not mergeable"},
		6: {earlier, mergebot.RefusedMergedOutside, "merged outside the landing: #6's merge squash-6 is not one commit on main-1"},
	}
	for number, refusal := range refusals {
		if err := bot.RefuseMerge(t.Context(), refusal.id, refusal.kind, refusal.reason); err != nil {
			t.Fatalf("refuse the merge of #%d: %v", number, err)
		}
	}
	after := apitest.DatabaseClock(t, db)
	for number, refusal := range refusals {
		entry := journalEntry(t, handler, staging, number, before, after)
		if entry["refused_kind"] != refusal.kind || entry["refused_reason"] != refusal.reason {
			t.Fatalf("the entry of #%d answers refused_kind %#v and refused_reason %#v, want %q and %q", number, entry["refused_kind"], entry["refused_reason"], refusal.kind, refusal.reason)
		}
		entryTime(t, entry, "refused_at", before, after)
	}
	open := journalEntry(t, handler, staging, 7, before, after)
	for key, want := range map[string]any{"refused_kind": "", "refused_reason": "", "refused_at": nil, "failure_posted_at": nil} {
		if got, held := open[key]; !held || got != want {
			t.Errorf("the entry of #7, which no refusal stopped, answers %s %#v (present %t), want %#v", key, got, held, want)
		}
	}
}

// TestMergeBotJournalMarksTheRowWhoseCallTheStopKeptBack plans the failure of #5 with the reason
// the bot gives only where an operator's stop kept a row's merge call back, the failure of #6 with
// another reason, and no failure for #7. The journal answers stop_refused_call true on #5 and
// leaves the member out on #6 and #7.
//
// Fails where the journal does not answer the mark, or answers it on a row whose failure the stop
// did not cause.
func TestMergeBotJournalMarksTheRowWhoseCallTheStopKeptBack(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice")
	bot := mergebotstore.New(db.Pool)
	staging := landingStaging(t, db)
	before := apitest.DatabaseClock(t, db)
	for number, reason := range map[int]string{
		5: "an operator stopped the merge bot's landings in the repository",
		6: "readiness changed before the merge",
	} {
		id := intendMerge(t, bot, staging, number)
		if _, err := bot.PlanFailure(t.Context(), id, []mergebot.MergeLayer{{Number: number, Head: fmt.Sprintf("head-%d", number)}}, reason); err != nil {
			t.Fatalf("plan the failure of #%d: %v", number, err)
		}
	}
	intendMerge(t, bot, staging, 7)
	after := apitest.DatabaseClock(t, db)
	if entry := journalEntry(t, handler, staging, 5, before, after); entry["stop_refused_call"] != true {
		t.Errorf("the entry of #5, whose call the stop kept back, answers stop_refused_call %#v, want true: %v", entry["stop_refused_call"], entry)
	}
	for _, number := range []int{6, 7} {
		if entry := journalEntry(t, handler, staging, number, before, after); entry["stop_refused_call"] != nil {
			t.Errorf("the entry of #%d, whose call no stop kept back, answers stop_refused_call %#v, want the member left out: %v", number, entry["stop_refused_call"], entry)
		}
	}
}
