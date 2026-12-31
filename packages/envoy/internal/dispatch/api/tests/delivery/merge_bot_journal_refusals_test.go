//go:build testhooks

package delivery_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/mergebotstore"
)

func TestMergeBotJournalDescribesEachRefusalKind(t *testing.T) {
	t.Parallel()
	const name = "GET /api/v2/merge-bot/journal"
	var description string
	for _, route := range api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}})) {
		if route.Method+" "+route.Pattern == name {
			description = route.Description
		}
	}
	if description == "" {
		t.Fatalf("no route %s, so this check reads nothing", name)
	}
	for _, refusal := range mergebot.Refusals {
		if strings.TrimSpace(refusal.Meaning) == "" {
			t.Errorf("mergebot.Refusals gives %s no meaning", refusal.Kind)
		}
		if named := refusal.Kind + " (" + refusal.Meaning + ")"; !strings.Contains(description, named) {
			t.Errorf("%s's description does not name %q: %s", name, named, description)
		}
	}
}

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
