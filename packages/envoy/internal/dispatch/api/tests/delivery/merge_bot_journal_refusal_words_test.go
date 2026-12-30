//go:build testhooks

package delivery_test

import (
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestAJournalEntryOfAPullRequestTheReaderMayNotSeeIsLeftOutWhole(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, database, "alice", "bob")
	apitest.CreateTestProject(t, handler, "PRIV")
	testserver.CreatePlainIssue(t, handler, "OPEN")
	apitest.SeedExec(t, database, "a visible project that holds the repository", `update projects set default_repo='acme/widgets' where key='OPEN'`)
	apitest.SeedExec(t, database, "a private project", `update projects set owner='alice', visibility='private' where key='PRIV'`)
	seedRelationshipHead(t, database, "acme/widgets", 7007, "hidden-head", "PRIV-7007")
	seedReadPullRequest(t, database, "acme/widgets", 8, "visible-head")
	const words = "Required status check is expected."
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	mixed := stagingDayRow(t, database, "acme/widgets", day, []mergebot.Member{{Number: 8, Head: "visible-head"}, {Number: 7007, Head: "hidden-head", Lower: 8}})
	readable := stagingDayRow(t, database, "acme/widgets", day.Add(time.Minute), []mergebot.Member{{Number: 8, Head: "visible-head"}})
	// The second entry lists no hidden pull request, but it names the staging that tested one.
	apitest.SeedExec(t, database, "three refused merges", `insert into merge_bot_merges (repo, staging, action, main_before, intended_at, refused_kind, refused_reason, refused_at, layers)
		select 'acme/widgets', staging::uuid, 'failure_posted', base, at, $4, $5, at, layers::jsonb from (values
		($1, 'mixed-base', $3::timestamptz + interval '1 hour', '[{"number":8,"head":"visible-head","commit":""},{"number":7007,"head":"hidden-head","commit":""}]'),
		($1, 'inherited-base', $3::timestamptz + interval '2 hours', '[{"number":8,"head":"visible-head","commit":""}]'),
		($2, 'readable-base', $3::timestamptz + interval '3 hours', '[{"number":8,"head":"visible-head","commit":""}]')) refused(staging, base, at, layers)`,
		mixed.String(), readable.String(), day, mergebot.RefusedByGitHub, words)
	type entry struct {
		staging, base, kind, words string
		layers                     []int
	}
	all := []entry{
		{mixed.String(), "mixed-base", mergebot.RefusedByGitHub, words, []int{8, 7007}},
		{mixed.String(), "inherited-base", mergebot.RefusedByGitHub, words, []int{8}},
		{readable.String(), "readable-base", mergebot.RefusedByGitHub, words, []int{8}},
	}
	withoutWords := all[2]
	withoutWords.words = ""
	for login, want := range map[string][]entry{"alice": all, "bob": {withoutWords}} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/journal?repo=acme/widgets&day=2026-12-07", nil, login)
		apitest.RequireTaken(t, "read the journal as "+login, response, http.StatusOK)
		var got []entry
		for _, answered := range apitest.DecodeBody[api.MergeBotJournalV2ForTest](t, response).Entries {
			var layers []int
			for _, layer := range answered.Layers {
				layers = append(layers, layer.Number)
			}
			got = append(got, entry{answered.Staging, answered.MainBefore, answered.RefusedKind, answered.RefusedReason, layers})
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s reads the entries %v, want %v", login, got, want)
		}
	}
}
