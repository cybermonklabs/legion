//go:build testhooks

package delivery_test

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestTheSearchForManyPullRequestsReadsTheLinksOnce: ACME is private and one of its issues links pull
// requests, each in one of the four forms that an address can have. A reader who does not see ACME asks
// about many pull requests at once, with the repository in capitals, and each linked one is hidden from
// them. Where 5,000 links are stored, PostgreSQL reads them through their index alone. Where 100 are, it
// may read every link, but one time for the whole search and not one time for each address. Both hold
// before PostgreSQL has statistics of the links and after, for a plan made for these pull requests, as in
// the first reads of a connection, and for a plan made for any, which a connection may keep from its sixth
// read on. Where 20,000 are, PostgreSQL needs statistics of their addresses: without them it takes the
// addresses for 200 different ones and goes through every link, also for one pull request.
func TestTheSearchForManyPullRequestsReadsTheLinksOnce(t *testing.T) {
	t.Parallel()
	for _, stored := range []struct {
		links int
		asked []int
	}{{links: 100, asked: []int{500}}, {links: 5000, asked: []int{10, 50, 500}}, {links: 20000, asked: []int{1, 50, 500}}} {
		t.Run(fmt.Sprintf("%d links", stored.links), func(t *testing.T) {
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
				`insert into projects (key, name, default_assignee, owner, visibility) values ('ACME', 'Acme', 'alice', 'alice', 'private')
					on conflict (key) do update set owner = excluded.owner, visibility = excluded.visibility`,
				`insert into issues (key, project_key, number, title, status, created_by, rank)
					values ('ACME-1', 'ACME', 1, 'A title', 'todo', '{"kind":"user","id":"alice"}', 'Z1')`,
				fmt.Sprintf(`insert into issue_external_links (issue_key, url, kind)
					select 'ACME-1', 'https://github.com/' || (array['acme/web/pull/', 'acme/web/issues/', 'acme/web.git/pull/', 'acme/web.git/issues/'])[1 + n %% 4]
						|| n || '#issuecomment-' || n, 'url'
					from generate_series(1, %d) n`, stored.links),
			} {
				if _, err := seed.Exec(ctx, statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			if err := seed.Commit(ctx); err != nil {
				t.Fatal(err)
			}

			var searches []explaintest.Statement
			for _, count := range stored.asked {
				asked := make([]int, count)
				for at := range asked {
					asked[at] = at + 1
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
					if want := (core.PullRequestSight{Hidden: number <= stored.links}); sights[number] != want {
						t.Errorf("of %d asked, acme/web#%d is %+v to a reader who does not see ACME, want %+v", count, number, sights[number], want)
					}
				}
				if err := read.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				searches = append(searches, recorded.Holding(t, core.PullRequestIssuesSQLForTest))
			}

			keys := explaintest.NewIndexKeys(database.Pool)
			for _, statistics := range []bool{false, true} {
				if statistics {
					if _, err := database.Pool.Exec(ctx, `analyze issue_external_links`); err != nil {
						t.Fatal(err)
					}
				} else if stored.links == 20000 {
					continue
				}
				for _, search := range searches {
					for _, mode := range explaintest.PlanCacheModes {
						t.Run(fmt.Sprintf("%d asked, statistics %t, %s", len(search.Args[1].([]int)), statistics, mode), func(t *testing.T) {
							plan := explaintest.ExplainBuffered(t, ctx, database.Pool, search, mode, "json")
							reads := 0.0
							for _, node := range explaintest.Nodes(t, plan) {
								if node.Relation == "issue_external_links" {
									reads += node.Loops
								}
							}
							if reads != 1 {
								t.Errorf("the search reads the links %.0f times, want once:\n%s", reads, explaintest.Outline(t, plan))
							}
							if stored.links == 100 {
								return
							}
							keys.RequireIndexKeyed(t, plan, "issue_external_links_item", "the search", explaintest.CondRequired)
							if explaintest.SeqScansRelation(t, plan, "issue_external_links") {
								t.Errorf("the search goes through every link:\n%s", explaintest.Outline(t, plan))
							}
						})
					}
				}
			}
		})
	}
}
