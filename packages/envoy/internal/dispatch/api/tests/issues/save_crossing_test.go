//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
		holds       []string
		request     func(t *testing.T, issue string, links []string) *http.Request
		code        int
	}{
		{"two links", "issue_external_links", []string{saveEnds, otherEnds}, func(t *testing.T, issue string, links []string) *http.Request {
			return apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
				"external_links": []model.ExternalLink{{URL: links[0], Kind: "url"}, {URL: links[1], Kind: "url"}},
			}, "alice")
		}, http.StatusOK},
		{"an issue with its link", "issues", []string{saveHeld, saveEnds, otherEnds}, func(t *testing.T, _ string, _ []string) *http.Request {
			return apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": "GDGT", "title": "The imported work", "external": repo + "#9001", "force": true,
			}, "alice")
		}, http.StatusCreated},
	} {
		for _, held := range save.holds {
			t.Run(save.name+", "+held, func(t *testing.T) {
				t.Parallel()
				handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
				ctx := testwait.Context(t)
				issue := testserver.CreateTestIssue(t, handler, "GDGT", "The work")
				links := linksGivenAgainstTheirOrder(t, ctx, database, repo)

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
					delivered <- storeDeliveryOfAnEarlierServer(ctx, database, repo, 153, []string{"GDGT-2"}, links)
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

// storeDeliveryOfAnEarlierServer writes a delivery row as a server of the release before this one does, which can run beside it.
func storeDeliveryOfAnEarlierServer(ctx context.Context, database *store.Store, repo string, number int, keys, cited []string) error {
	return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into delivery_pull_requests (repo, number, title, url, author, merged_at, attribution_title_keys,
				attribution_cited_issues, attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys,
				attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo)
			values ($1, $2, 'The work', 'https://github.com/' || $1 || '/pull/' || $2::integer, 'octocat', now(), $3, $4, '{}', '{}', '{}', '{}', '{}', $1)`,
			repo, number, keys, cited); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `select settle_pull_request_item_claim_marks($1, $2)`, repo, number)
		return err
	})
}

func linksGivenAgainstTheirOrder(t *testing.T, ctx context.Context, database *store.Store, repo string) []string {
	t.Helper()
	const first = 9001
	links := make([]string, 0, 64)
	for number := first; number < first+64; number++ {
		links = append(links, fmt.Sprintf("https://github.com/%s/issues/%d", repo, number))
	}
	key := func(url string) string { return store.ValueLockKey("issue_external_links", store.GitHubItemNamed(url)) }
	var second string
	if err := database.Pool.QueryRow(ctx, `select url from unnest($1::text[]) url
		where url > $2 and `+key("url")+` < `+key("$2::text")+` order by url limit 1`, links, links[0]).Scan(&second); err != nil {
		t.Fatalf("find an address after %s whose lock has a lower key: %v", links[0], err)
	}
	return []string{links[0], second}
}

func crossingWaits(ctx context.Context, database *store.Store, want int) func() (int, bool) {
	return func() (int, bool) {
		var waiting int
		err := database.Pool.QueryRow(ctx, `select count(*) from pg_locks where locktype = 'advisory' and not granted
			and classid in (77, $1) and database = (select oid from pg_database where datname = current_database())`, store.ValueLockNamespace).Scan(&waiting)
		return waiting, err == nil && waiting >= want
	}
}
