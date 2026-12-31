//go:build testhooks

package delivery_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestTheSearchForManyPullRequestsAsksTheIndexOfTheLinksForEach: ACME is private and one of its issues
// links each of 5,000 pull requests, in one of the four forms that an address can have. A reader who does
// not see ACME asks about 10 of them and about 50, with the repository in capitals. Each is hidden from
// them, and PostgreSQL reads no link but through the index, also before it has statistics of the links. That
// holds for a plan made for these pull requests, as in the first reads of a connection, and for a plan made
// for any, which a connection may keep from its sixth read on.
func TestTheSearchForManyPullRequestsAsksTheIndexOfTheLinksForEach(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	seed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = seed.Rollback(ctx) }()
	for _, statement := range []string{
		`set local session_replication_role = replica`,
		`alter table issue_external_links set (autovacuum_enabled = off)`,
		`insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice') on conflict do nothing`,
		`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('ACME-1', 'ACME', 1, 'A title', 'todo', '{"kind":"user","id":"alice"}', 'Z1')`,
		`insert into issue_external_links (issue_key, url, kind)
			select 'ACME-1', 'https://github.com/' || (array['acme/web/pull/', 'acme/web/issues/', 'acme/web.git/pull/', 'acme/web.git/issues/'])[1 + n % 4]
				|| n || '#issuecomment-' || n, 'url'
			from generate_series(1, 5000) n`,
	} {
		if _, err := seed.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	var searches []explaintest.Statement
	for _, count := range []int{10, 50} {
		asked := make([]int, count)
		for at := range asked {
			asked[at] = 7 * (at + 1)
		}
		read, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = read.Rollback(ctx) }()
		recorded := &explaintest.RecordedTx{Tx: read}
		sights, err := core.PullRequestSights(ctx, recorded, model.Viewer{Person: "outside@d.example", Open: true, AnyPrivate: true}, "Acme/Web", asked)
		if err != nil {
			t.Fatal(err)
		}
		for _, number := range asked {
			if want := (core.PullRequestSight{Hidden: true}); sights[number] != want {
				t.Errorf("of %d asked, acme/web#%d is %+v to a reader who does not see its issue, want %+v", count, number, sights[number], want)
			}
		}
		if err := read.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		searches = append(searches, recorded.Holding(t, core.PullRequestIssuesSQLForTest))
	}

	for _, statistics := range []bool{false, true} {
		if statistics {
			if _, err := database.Pool.Exec(ctx, `analyze issue_external_links`); err != nil {
				t.Fatal(err)
			}
		}
		for _, search := range searches {
			for _, mode := range explaintest.PlanCacheModes {
				t.Run(fmt.Sprintf("%d asked, statistics %t, %s", len(search.Args[1].([]int)), statistics, mode), func(t *testing.T) {
					plan := explaintest.ExplainBuffered(t, ctx, database.Pool, search, mode, "json")
					byAddress := slices.ContainsFunc(explaintest.Nodes(t, plan), func(node explaintest.Node) bool {
						return node.Index == "issue_external_links_item" && node.IndexCond != ""
					})
					if !byAddress || explaintest.SeqScansRelation(t, plan, "issue_external_links") {
						t.Errorf("the search reads links other than by their address in issue_external_links_item:\n%s", explaintest.Outline(t, plan))
					}
				})
			}
		}
	}
}
