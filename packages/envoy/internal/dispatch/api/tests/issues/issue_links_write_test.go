//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAPatchWritesOnlyTheLinksThatChange(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	key := testserver.CreateTestIssue(t, handler, "LINKED", "Linked work")
	if _, err := database.Pool.Exec(t.Context(), `create table link_writes (op text not null, url text not null);
		create function note_link_write() returns trigger language plpgsql as $$ begin
			insert into link_writes values (tg_op, case when tg_op = 'DELETE' then old.url else new.url end);
			return null;
		end $$;
		create trigger note_link_write after insert or update or delete on issue_external_links for each row execute function note_link_write()`); err != nil {
		t.Fatal(err)
	}
	link := func(number int) model.ExternalLink {
		return model.ExternalLink{URL: fmt.Sprintf("https://example.com/work/%d", number), Kind: "url"}
	}
	note := model.ExternalLink{URL: link(2).URL, Kind: "note"}
	for _, step := range []struct {
		name          string
		links, answer []model.ExternalLink
		writes        map[string]int64
	}{
		{"the first links", []model.ExternalLink{link(1), link(2), link(3)}, []model.ExternalLink{link(1), link(2), link(3)}, map[string]int64{"INSERT": 3}},
		{"one more, in another order", []model.ExternalLink{link(4), link(3), link(1), link(2)}, []model.ExternalLink{link(1), link(2), link(3), link(4)}, map[string]int64{"INSERT": 1}},
		{"the same again", []model.ExternalLink{link(1), link(2), link(3), link(4)}, []model.ExternalLink{link(1), link(2), link(3), link(4)}, map[string]int64{}},
		{"another kind of one", []model.ExternalLink{link(1), note, link(3), link(4)}, []model.ExternalLink{link(1), note, link(3), link(4)}, map[string]int64{"INSERT": 1, "DELETE": 1}},
		{"one for another", []model.ExternalLink{link(1), note, link(3), link(5)}, []model.ExternalLink{link(1), note, link(3), link(5)}, map[string]int64{"INSERT": 1, "DELETE": 1}},
		{"none", []model.ExternalLink{}, []model.ExternalLink{}, map[string]int64{"DELETE": 4}},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"external_links": step.links}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", step.name, response.Code, response.Body.String())
		}
		if answered := apitest.DecodeBody[model.Issue](t, response).ExternalLinks; !slices.Equal(answered, step.answer) {
			t.Errorf("%s: the answer holds %v, want %v", step.name, answered, step.answer)
		}
		if read := apitest.ReadTestIssue(t, handler, key).ExternalLinks; !slices.Equal(read, step.answer) {
			t.Errorf("%s: a read finds %v, want %v", step.name, read, step.answer)
		}
		writes := map[string]int64{}
		for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
			if rows := apitest.CountRows(t, database, `select count(*) from link_writes where op = $1`, op); rows != 0 {
				writes[op] = rows
			}
		}
		if !maps.Equal(writes, step.writes) {
			t.Errorf("%s: the patch wrote the rows %v, want %v", step.name, writes, step.writes)
		}
		if _, err := database.Pool.Exec(t.Context(), `truncate link_writes`); err != nil {
			t.Fatal(err)
		}
	}
}

// TestASaveOfTwoLinksAndAPullRequestThatCitesBothDoNotDeadlock reads which lock the save holds while it waits, because the
// handler runs a save again that PostgreSQL stopped for a deadlock, and its answer then shows none.
func TestASaveOfTwoLinksAndAPullRequestThatCitesBothDoNotDeadlock(t *testing.T) {
	t.Parallel()
	repo := "acme/cited"
	for _, save := range []struct {
		name, order, linkedAs string
		replaces, deadlocks   bool
	}{
		{name: "by request"},
		{name: "by request, of the second address for the first", replaces: true},
		{name: "by request, under a newer name of the repository", linkedAs: "acme/renamed"},
		{name: "control: in the order of the addresses, as the release before stores them", order: "url", deadlocks: true},
	} {
		t.Run(save.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
			ctx := testwait.Context(t)
			key := testserver.CreateTestIssue(t, handler, "LINKED", "Linked work")
			if _, err := database.Pool.Exec(ctx, `update issues set repo = $1 where key = $2`, repo, key); err != nil {
				t.Fatal(err)
			}
			var second, first string
			if err := database.Pool.QueryRow(ctx, `with linked as (
					select url, `+store.ValueLockKey("issue_external_links", store.GitHubItemNamed("url"))+` as key
					from generate_series(100, 199) number cross join lateral (select 'https://github.com/' || $1 || '/issues/' || number as url) address)
				select later.url, earlier.url from linked earlier join linked later on earlier.url < later.url and earlier.key > later.key
				order by earlier.url, later.url limit 1`, repo).Scan(&second, &first); err != nil {
				t.Fatal(err)
			}
			links := []model.ExternalLink{{URL: second, Kind: "url"}, {URL: first, Kind: "url"}}
			if save.replaces {
				links = links[:1]
				if _, err := database.Pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, key, first); err != nil {
					t.Fatal(err)
				}
			}
			if save.linkedAs != "" {
				if _, err := database.Pool.Exec(ctx, `insert into github_repository_observations
						(source, source_key, repository_id, repository, previous_repository, action, observed_at, last_observed_at)
						values ('github_delivery', 'rename-1', 9001, $1, $2, 'renamed', now(), now())`, save.linkedAs, repo); err != nil {
					t.Fatal(err)
				}
				for index := range links {
					links[index].URL = strings.Replace(links[index].URL, repo, save.linkedAs, 1)
				}
			}
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock($1, `+store.ValueLockKey("issue_external_links", store.GitHubItemNamed("$2::text"))+`)`,
				store.ValueLockNamespace, second); err != nil {
				t.Fatal(err)
			}
			lockOn := func(url string) string {
				return fmt.Sprintf(`locktype = 'advisory' and database = (select oid from pg_database where datname = current_database())
					and classid = %d::oid and objid = (%s)::oid`, store.ValueLockNamespace, store.ValueLockKey("issue_external_links", url))
			}
			awaitWaiting := func(who, mode, url string) {
				t.Helper()
				testwait.Until(t, who+" to wait for the lock of "+url, func() (bool, bool) {
					var waits bool
					if err := database.Pool.QueryRow(ctx, `select exists (select from pg_locks where not granted and mode = $1 and `+lockOn("$2::text")+`)`,
						mode, url).Scan(&waits); err != nil {
						t.Fatal(err)
					}
					return waits, waits
				})
			}
			cited, saved := make(chan error, 1), make(chan error, 1)
			merged := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
			go func() {
				cited <- delivery.UpsertPullRequest(ctx, database.Pool, delivery.DeliveryPullRequest{
					Repo: repo, Number: 7, Title: "Work", URL: "https://github.com/" + repo + "/pull/7", Author: "octocat",
					CreatedAt: &merged, MergedAt: &merged,
					Attribution: &delivery.AttributionInputs{CitedIssues: []string{second, first}, HeadRepo: &repo},
				})
			}()
			awaitWaiting("the pull request", "ShareLock", second)
			go func() {
				if save.order != "" {
					_, err := database.Pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind)
						select $1, url, 'url' from unnest($2::text[]) url order by `+save.order, key, []string{second, first})
					saved <- err
					return
				}
				response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"external_links": links}, "alice")
				if response.Code != http.StatusOK {
					saved <- fmt.Errorf("the save answers %d %s", response.Code, response.Body.String())
					return
				}
				saved <- nil
			}()
			awaitWaiting("the save", "ExclusiveLock", second)
			var holdsFirst bool
			if err := database.Pool.QueryRow(ctx, `select exists (select from pg_locks where granted and `+lockOn("$2::text")+`
				and pid in (select pid from pg_locks where not granted and mode = 'ExclusiveLock' and `+lockOn("$1::text")+`))`,
				second, first).Scan(&holdsFirst); err != nil {
				t.Fatal(err)
			}
			if holdsFirst != save.deadlocks {
				t.Errorf("the save waits for the lock of %s and holds the lock of %s: %t, want %t", second, first, holdsFirst, save.deadlocks)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			citedErr := testwait.Receive(t, "the pull request that cites both links", cited)
			savedErr := testwait.Receive(t, "the save of both links", saved)
			if stopped := citedErr != nil || savedErr != nil; stopped != save.deadlocks {
				t.Fatalf("the pull request ends with %v and the save with %v; want one of them stopped: %t", citedErr, savedErr, save.deadlocks)
			}
			if save.deadlocks {
				return
			}
			if err := database.SettleItemClaimMarks(ctx, ""); err != nil {
				t.Fatal(err)
			}
			var claims []string
			if err := database.Pool.QueryRow(ctx, `select item_claim_issue_keys from pull_request_items where repo = $1 and number = 7`,
				repo).Scan(&claims); err != nil || !slices.Equal(claims, []string{key}) {
				t.Errorf("the pull request is claimed by %v, %v; want %s, which links what it cites", claims, err, key)
			}
		})
	}
}
