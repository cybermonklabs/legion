//go:build testhooks

package delivery_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/mergebotstore"
)

func TestMergeBotJournalKeepsTheFirstTimeOfARepeatedRefusalAndFailure(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice")
	bot := mergebotstore.New(db.Pool)
	staging := landingStaging(t, db)
	id := intendMerge(t, bot, staging, 5)
	before := apitest.DatabaseClock(t, db)
	refuse := func() {
		t.Helper()
		if err := bot.RefuseMerge(t.Context(), id, mergebot.RefusedByGitHub, "Pull Request is not mergeable"); err != nil {
			t.Fatalf("refuse the merge of #5: %v", err)
		}
	}
	fail := func() {
		t.Helper()
		if err := bot.PostedFailure(t.Context(), id, []mergebot.MergeLayer{{Number: 5, Head: "head-5"}}); err != nil {
			t.Fatalf("record #5's failure posted: %v", err)
		}
	}
	refuse()
	fail()
	first := journalEntry(t, handler, staging, 5, before, apitest.DatabaseClock(t, db))
	refused, failed := entryTime(t, first, "refused_at", before, apitest.DatabaseClock(t, db)), entryTime(t, first, "failure_posted_at", before, apitest.DatabaseClock(t, db))
	apitest.AwaitDatabasePast(t, db, failed)
	refuse()
	fail()
	again := journalEntry(t, handler, staging, 5, before, apitest.DatabaseClock(t, db))
	for key, want := range map[string]time.Time{"refused_at": refused, "failure_posted_at": failed} {
		if got := entryTime(t, again, key, before, apitest.DatabaseClock(t, db)); !got.Equal(want) {
			t.Errorf("after the repeated write the entry answers %s %s, want the first, %s", key, got, want)
		}
	}
}

func TestMergeBotJournalRefusesToRecordARefusalWithNoKind(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice")
	bot := mergebotstore.New(db.Pool)
	staging := landingStaging(t, db)
	id := intendMerge(t, bot, staging, 5)
	if err := bot.RefuseMerge(t.Context(), id, "", "Pull Request is not mergeable"); err == nil {
		t.Error("a refusal of kind \"\" was recorded")
	}
	entry := journalEntry(t, handler, staging, 5, apitest.DatabaseClock(t, db), apitest.DatabaseClock(t, db))
	if entry["refused_reason"] != "" || entry["refused_at"] != nil {
		t.Fatalf("the entry answers refused_reason %#v and refused_at %#v, want no refusal", entry["refused_reason"], entry["refused_at"])
	}
}

func TestMergeBotJournalTakesTheKindOfARefusalAnEarlierReleaseRecorded(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice")
	bot := mergebotstore.New(db.Pool)
	staging := landingStaging(t, db)
	id := intendMerge(t, bot, staging, 5)
	const reason = "Pull Request is not mergeable"
	apitest.SeedExec(t, db, "the earlier release's refusal", `update merge_bot_merges set refused_reason=$2 where id=$1`, id, reason)
	if err := bot.RefuseMerge(t.Context(), id, mergebot.RefusedByGitHub, reason); err != nil {
		t.Fatalf("record the earlier release's refusal again: %v", err)
	}
	for _, other := range []struct{ kind, reason string }{
		{mergebot.RefusedStackMergeFailed, reason},
		{mergebot.RefusedByGitHub, "Head branch was modified. Review and try the merge again."},
	} {
		if err := bot.RefuseMerge(t.Context(), id, other.kind, other.reason); err == nil {
			t.Errorf("a refusal of kind %s with the words %q on a row refused as %s was recorded", other.kind, other.reason, mergebot.RefusedByGitHub)
		}
	}
	entry := journalEntry(t, handler, staging, 5, apitest.DatabaseClock(t, db), apitest.DatabaseClock(t, db))
	if entry["refused_kind"] != mergebot.RefusedByGitHub || entry["refused_reason"] != reason {
		t.Fatalf("the entry answers refused_kind %#v and refused_reason %#v, want %q and %q", entry["refused_kind"], entry["refused_reason"], mergebot.RefusedByGitHub, reason)
	}
	if got, held := entry["refused_at"]; !held || got != nil {
		t.Fatalf("the entry answers refused_at %#v (present %t), want null: the earlier release recorded no time", got, held)
	}
}
