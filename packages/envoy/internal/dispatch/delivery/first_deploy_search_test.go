package delivery

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// shipColumnsByLoweredName finds a repository's first deploy by lower(repo), which a policy keeps out of the index.
const shipColumnsByLoweredName = `ship.ship_deploy, ship.ship_run, ship.ship_at,
	merged_at >= (
		select min(earliest.deployed_at) from deploys earliest
		where lower(earliest.repo) = (select lower(shipping.repo) from deploys shipping where shipping.id = ship.ship_deploy)
	) as ship_lead_timed`

func TestARequestFindsEachFirstDeployWithoutReadingEveryDeploy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	firstDeploy := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	const pulls = 100
	for _, seed := range []struct {
		what, statement string
		args            []any
	}{
		{"projects", `insert into projects (key, name, default_assignee, default_repo)
			values ('OPEN', 'Open', 'alice', 'acme/widgets'), ('VAULT', 'Vault', 'alice', 'acme/vault')`, nil},
		// The first deploy of acme/widgets is the one whose row spells the repository in capitals.
		{"deploys", `insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by)
			select repo, program, rpad(md5(repo || program || n), 40, '0'), $1::timestamptz + n * interval '1 minute', 'route', '', '{"kind":"system","id":"test"}'
			from (values ('Acme/Widgets', 'web', 0, 0), ('acme/widgets', 'web', 600, 1200), ('acme/widgets', 'worker', 700, 720), ('acme/vault', 'web', 5, 10))
				as made(repo, program, first, last)
			cross join lateral generate_series(first, last) as n`, []any{firstDeploy}},
		{"pull requests", `insert into delivery_pull_requests (repo, number, title, url, author, merged_at, deploy_id)
			select made.repo, n, 'feat: a change', 'https://github.com/' || made.repo || '/pull/' || n, 'octocat', $1::timestamptz + (n - 2) * interval '1 minute',
				(select min(id) from deploys where deploys.repo = made.repo)
			from (values ('acme/widgets', $2::int), ('acme/vault', 10)) as made(repo, last)
			cross join lateral generate_series(1, last) as n`, []any{firstDeploy, pulls}},
	} {
		if _, err := database.Pool.Exec(ctx, seed.statement, seed.args...); err != nil {
			t.Fatalf("seed the %s: %v", seed.what, err)
		}
	}
	// A pull request whose claims are not settled is hidden from everyone who does not see every project.
	if err := settleItemMarks(ctx, database.Pool); err != nil {
		t.Fatal(err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze deploys, delivery_pull_requests, projects`); err != nil {
		t.Fatal(err)
	}
	requests := storetest.Request(t, database).Pool
	reader := func(viewer store.Viewer) context.Context {
		viewer.Person = "reader@example.com"
		return store.WithViewer(ctx, viewer)
	}
	outsider := reader(store.Viewer{Open: true, Sees: []string{"OPEN"}})
	readers := []struct {
		who             string
		as              context.Context
		public, private int
	}{
		{"an outsider", outsider, pulls + 10, pulls},
		{"a member of the private project", reader(store.Viewer{Open: true, Sees: []string{"OPEN", "VAULT"}}), pulls + 10, pulls + 10},
		{"a reader of every project", reader(store.Viewer{Open: true, EveryProject: true, Sees: []string{"OPEN", "VAULT"}}), pulls + 10, pulls + 10},
	}
	byLoweredName := strings.Replace(pullRequestsInWindowQuery, pullRequestShipColumns, shipColumnsByLoweredName, 1)
	if byLoweredName == pullRequestsInWindowQuery {
		t.Fatal("the window's read no longer holds pullRequestShipColumns, so the control is the statement itself")
	}
	args := []any{firstDeploy.Add(-time.Hour), firstDeploy.Add(24 * time.Hour), maxPullRequestsPerWindow}
	list := func(as context.Context, pool *store.Pool, query string) []DeliveryPullRequest {
		t.Helper()
		rows, err := pool.Query(as, query, args...)
		read, err := scanPullRequests(rows, err)
		if err != nil {
			t.Fatalf("read the window's pull requests: %v", err)
		}
		return read
	}
	check := func(when string, want func(reader int) int) {
		t.Helper()
		all := list(ctx, database.Pool, byLoweredName)
		for index, reader := range readers {
			got := list(reader.as, requests, pullRequestsInWindowQuery)
			if len(got) != want(index) {
				t.Errorf("%s, %s reads %d pull requests, want %d", when, reader.who, len(got), want(index))
			}
			if control := list(reader.as, requests, byLoweredName); !reflect.DeepEqual(got, control) {
				t.Errorf("%s, %s does not read what the search by lower(repo) answers", when, reader.who)
			}
			if len(got) == len(all) && !reflect.DeepEqual(got, all) {
				t.Errorf("%s, %s does not read what the tables' owner reads", when, reader.who)
			}
			for _, pull := range got {
				if pull.Repo != "acme/widgets" {
					continue
				}
				if timed := !pull.MergedAt.Before(firstDeploy); pull.Deploy == nil || pull.Deploy.LeadTimed != timed {
					t.Errorf("%s, %s reads #%d, merged at %s, with the deploy %+v, want lead-timed %t", when, reader.who, pull.Number, pull.MergedAt, pull.Deploy, timed)
				}
			}
		}
	}
	check("with every project public", func(reader int) int { return readers[reader].public })
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private', owner = 'alice' where key = 'VAULT'`); err != nil {
		t.Fatalf("make a project private: %v", err)
	}
	check("with one project private", func(reader int) int { return readers[reader].private })

	// The admission of each pull request costs most of the statement's buffers in both texts, so this counts rows of deploys.
	deploysRead := func(query string) float64 {
		t.Helper()
		var plan []byte
		if err := requests.QueryRow(outsider, `explain (analyze, format json) `+query, args...).Scan(&plan); err != nil {
			t.Fatal(err)
		}
		nodes := explaintest.Nodes(t, explaintest.OnePlan(t, plan))
		if nodes[0].Rows != pulls {
			t.Fatalf("the explained read answers %.0f pull requests, want %d", nodes[0].Rows, pulls)
		}
		read := 0.0
		for _, node := range nodes {
			if node.Relation == "deploys" {
				read += node.Loops * (node.Rows + node.RowsRemovedByFilter)
			}
		}
		return read
	}
	const most = 3 * pulls
	searched, everyDeploy := deploysRead(pullRequestsInWindowQuery), deploysRead(byLoweredName)
	t.Logf("rows of deploys read for %d pull requests: %.0f by the walk, %.0f by lower(repo)", pulls, searched, everyDeploy)
	if searched > most {
		t.Errorf("an outsider's read of %d pull requests reads %.0f rows of deploys, want at most %d", pulls, searched, most)
	}
	if everyDeploy <= most {
		t.Errorf("the search by lower(repo) reads %.0f rows of deploys, within the bound of %d, so it shows nothing", everyDeploy, most)
	}
}
