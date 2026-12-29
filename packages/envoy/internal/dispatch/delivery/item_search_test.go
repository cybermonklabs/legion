package delivery

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestANewIssueAndANewLinkSearchTheItemsByAnIndex stores issues and links on one connection while the planner reads all items,
// as it can on a table of few, and again beside many. A function that keeps its first plan then still reads all of them.
func TestANewIssueAndANewLinkSearchTheItemsByAnIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const before, items = 8, 5000
	for _, kept := range []bool{false, true} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		exec := func(statement string, args ...any) {
			t.Helper()
			if _, err := tx.Exec(ctx, statement, args...); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		exec(`insert into projects (key, name, default_assignee) values ('FIND', 'Find', 'alice')`)
		if kept {
			exec(`alter function issues_item_claims() set plan_cache_mode = force_generic_plan`)
			exec(`alter function issue_external_links_item_claims() set plan_cache_mode = force_generic_plan`)
		}
		saves := func(number int) {
			t.Helper()
			exec(`insert into issues (key, project_key, number, title, created_by, rank) values ('FIND-' || $1::integer, 'FIND', $1, 'Issue', '{"kind":"user","id":"alice"}', $1::text)`, number)
			exec(`insert into issue_external_links (issue_key, url, kind) values ('FIND-' || $1::integer, 'https://github.com/acme/cited/issues/' || $1::integer, 'url')`, number)
		}
		exec(`set local enable_bitmapscan = off`)
		for number := range before {
			saves(number + 1)
		}
		exec(`set local enable_bitmapscan = on`)
		exec(`insert into pull_request_items (repo, number, unfound_issue_keys, cited_addresses)
			select 'acme/found', n, array['FIND-' || n], array['https://github.com/acme/cited/issues/' || n] from generate_series(1, $1::integer) n`, items)
		if searched := itemsReadInOrder(t, tx, func() { saves(before + 1) }); (searched == 0) != !kept {
			t.Errorf("a new issue and a new link read %d items one after another, with functions that keep their first plan: %t", searched, kept)
		}
		var marks int
		if err := tx.QueryRow(ctx, `select count(*) from pull_request_item_claim_marks where repo = 'acme/found' and number = $1`, before+1).Scan(&marks); err != nil {
			t.Fatal(err)
		}
		if marks != 2 {
			t.Errorf("the issue and the link left %d marks for the pull request that names both, want 2", marks)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func itemsReadInOrder(t *testing.T, tx pgx.Tx, act func()) int {
	t.Helper()
	read := func() (rows int) {
		t.Helper()
		if err := tx.QueryRow(t.Context(), `select seq_tup_read from pg_stat_xact_all_tables where relid = 'public.pull_request_items'::regclass`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	from := read()
	act()
	return read() - from
}

// TestWordsTooLongForAnIndexEntryAreStoredAndFound stores a pull request that names a key and cites an address of random digits,
// just below and above the 2,700 bytes that an index entry holds. A link that is made later still finds it, and it is judged as
// one that names an issue nobody made.
func TestWordsTooLongForAnIndexEntryAreStoredAndFound(t *testing.T) {
	t.Parallel()
	for _, length := range []int{2600, 2800} {
		t.Run(strconv.Itoa(length), func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			random, digits := rand.New(rand.NewPCG(1, 2)), make([]byte, length)
			for index := range digits {
				digits[index] = '1' + byte(random.IntN(9))
			}
			const named, short = 703, 704
			for number, unknown := range map[int]string{named: "GDGT-" + string(digits), short: "GDGT-77"} {
				address := "https://github.com/acme/" + unknown + "/issues/5"
				head := unattributedHead(gadgetsRepo, number)
				head.Title = unknown + ": the work"
				if err := UpsertPullRequestHead(rig.ctx, rig.pool, nil, head); err != nil {
					t.Fatalf("store the head of #%d: %v", number, err)
				}
				if err := UpsertPullRequest(rig.ctx, rig.pool, DeliveryPullRequest{
					Repo: gadgetsRepo, Number: number, Title: head.Title, URL: fmt.Sprintf("https://github.com/acme/gadgets/pull/%d", number), Author: "octocat",
					CreatedAt: &firstSourceMerged, MergedAt: &firstSourceMerged,
					Attribution: ownHead(gadgetsRepo, AttributionInputs{TitleKeys: []string{unknown}, CitedIssues: []string{address}}),
				}); err != nil {
					t.Fatalf("store the delivery of #%d: %v", number, err)
				}
				var keys, addresses []string
				if err := rig.pool.QueryRow(rig.ctx, `select unfound_issue_keys, cited_addresses from pull_request_items where repo = $1 and number = $2`,
					gadgetsRepo, number).Scan(&keys, &addresses); err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(keys, []string{unknown}) || !slices.Equal(addresses, []string{strings.ToLower(address)}) {
					t.Errorf("#%d holds %d unknown keys and %d addresses, want the one that it names and the one that it cites", number, len(keys), len(addresses))
				}
			}
			for _, reader := range []context.Context{rig.outsider, rig.both, rig.everyone} {
				admits := func(number int) (admitted bool, projects []string) {
					t.Helper()
					if err := rig.requests.QueryRow(reader, `select admitted, target_project_keys from public.pull_request_item_admission($1::text, $2::integer)`,
						gadgetsRepo, number).Scan(&admitted, &projects); err != nil {
						t.Fatalf("decide on #%d: %v", number, err)
					}
					return admitted, projects
				}
				long, longProjects := admits(named)
				if known, projects := admits(short); long != known || !slices.Equal(longProjects, projects) {
					t.Errorf("the long key is admitted %t for %v, want %t for %v as a short one that no issue has", long, longProjects, known, projects)
				}
			}
			if _, err := rig.pool.Exec(rig.ctx, `insert into pull_request_items (repo, number, cited_addresses) values ($1, 705, array[repeat('a', 20000)])`, gadgetsRepo); err != nil {
				t.Fatalf("store an item that cites an address of one letter: %v", err)
			}
			if _, err := rig.pool.Exec(rig.ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, repeat('A', 20000), 'url')`, hiddenIssue); err != nil {
				t.Fatalf("link that address: %v", err)
			}
			var marked int
			if err := rig.pool.QueryRow(rig.ctx, `select count(*) from pull_request_item_claim_marks where number = 705`).Scan(&marked); err != nil || marked != 1 {
				t.Errorf("the link marked the item that cites its address %d times, %v; want once", marked, err)
			}
		})
	}
}
