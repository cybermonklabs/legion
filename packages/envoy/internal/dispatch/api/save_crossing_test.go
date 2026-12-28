package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A person's save stores two things that the words of a new pull request name, while the pull request's delivery is
// stored. The first of the two is held by a trigger once it has a lock that both need, or before its commit.
func TestASaveAndADeliveryThatNamesWhatItStoresDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const (
		repo      = "acme/gadgets"
		saveHeld  = "the save held after its first lock"
		saveEnds  = "the save held before its commit"
		otherEnds = "the delivery held before its commit"
	)
	for _, save := range []struct {
		name, table string
		request     func(t *testing.T, issue string, links []string) *http.Request
		code        int
	}{
		{"two links", "issue_external_links", func(t *testing.T, issue string, links []string) *http.Request {
			return newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
				"external_links": []model.ExternalLink{{URL: links[0], Kind: "url"}, {URL: links[1], Kind: "url"}},
			}, "alice")
		}, http.StatusOK},
		{"an issue with its link", "issues", func(t *testing.T, _ string, _ []string) *http.Request {
			return newDispatchRequest(t, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": "GDGT", "title": "The imported work", "external": repo + "#9001", "force": true,
			}, "alice")
		}, http.StatusCreated},
	} {
		for _, held := range []string{saveHeld, saveEnds, otherEnds} {
			t.Run(save.name+", "+held, func(t *testing.T) {
				t.Parallel()
				handler, database, _ := newTestServer(t, testServerOptions{})
				ctx := testwait.Context(t)
				issue := createTestIssue(t, handler, "GDGT", "The work")
				links := linksWhoseLocksAreInTheOtherOrder(t, ctx, database, repo)

				trigger := `create trigger zz_hold before insert on ` + save.table
				switch held {
				case saveEnds:
					trigger = `create constraint trigger zz_hold after insert on ` + save.table + ` deferrable initially deferred`
				case otherEnds:
					trigger = `create constraint trigger zz_hold after insert on delivery_pull_requests deferrable initially deferred`
				}
				if _, err := database.Pool.Exec(ctx, `create function hold_crossing() returns trigger language plpgsql as $$ begin
						perform pg_advisory_xact_lock_shared(77, 0);
						return new;
					end $$;
					`+trigger+` for each row execute function hold_crossing()`); err != nil {
					t.Fatal(err)
				}
				holder, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = holder.Rollback(context.Background()) }()
				if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(77, 0)`); err != nil {
					t.Fatal(err)
				}

				request := save.request(t, issue, links)
				saved, delivered := make(chan *httptest.ResponseRecorder, 1), make(chan error, 1)
				saves := func() {
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request)
					saved <- response
				}
				delivers := func() {
					merged := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
					headRepo := repo
					delivered <- delivery.UpsertPullRequest(ctx, database.Pool, delivery.DeliveryPullRequest{
						Repo: repo, Number: 153, Title: "The work", URL: "https://github.com/" + repo + "/pull/153", Author: "octocat", MergedAt: &merged,
						Attribution: &delivery.AttributionInputs{TitleKeys: []string{"GDGT-2"}, CitedIssues: links, HeadRepo: &headRepo},
					})
				}
				if held == otherEnds {
					go delivers()
					testwait.UntilBeforeAnswer(t, "the delivery to be held", "the delivery", delivered, crossingWaits(ctx, database, 1))
					go saves()
					testwait.UntilBeforeAnswer(t, "the save to wait for the delivery", "the save", saved, crossingWaits(ctx, database, 2))
				} else {
					go saves()
					testwait.UntilBeforeAnswer(t, "the save to be held", "the save", saved, crossingWaits(ctx, database, 1))
					go delivers()
					testwait.UntilBeforeAnswer(t, "the delivery to wait for the save", "the delivery", delivered, crossingWaits(ctx, database, 2))
				}
				if err := holder.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				if response := testwait.Receive(t, "the save to answer", saved); response.Code != save.code {
					t.Errorf("the save answers %d, want %d: %s", response.Code, save.code, response.Body.String())
				}
				if err := testwait.Receive(t, "the delivery to end", delivered); err != nil {
					t.Errorf("the delivery: %v", err)
				}
			})
		}
	}
}

// linksWhoseLocksAreInTheOtherOrder answers two addresses in their own order, the lock of the second of which has the
// lower key.
func linksWhoseLocksAreInTheOtherOrder(t *testing.T, ctx context.Context, database *store.Store, repo string) []string {
	t.Helper()
	const first = 9001
	links := make([]string, 0, 64)
	for number := first; number < first+64; number++ {
		links = append(links, fmt.Sprintf("https://github.com/%s/issues/%d", repo, number))
	}
	key := func(url string) string { return store.ValueLockKey("issue_external_links", "lower("+url+")") }
	var second string
	if err := database.Pool.QueryRow(ctx, `select url from unnest($1::text[]) url
		where url > $2 and `+key("url")+` < `+key("$2::text")+` order by url limit 1`, links, links[0]).Scan(&second); err != nil {
		t.Fatalf("find an address whose lock comes before that of %s: %v", links[0], err)
	}
	return []string{links[0], second}
}

// crossingWaits is whether that many backends wait for the lock of the test or for one on a value.
func crossingWaits(ctx context.Context, database *store.Store, want int) func() (int, bool) {
	return func() (int, bool) {
		var waiting int
		err := database.Pool.QueryRow(ctx, `select count(*) from pg_locks where locktype = 'advisory' and not granted
			and classid in (77, $1) and database = (select oid from pg_database where datname = current_database())`, store.ValueLockNamespace).Scan(&waiting)
		return waiting, err == nil && waiting >= want
	}
}
