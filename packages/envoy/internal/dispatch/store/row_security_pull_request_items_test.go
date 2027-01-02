//go:build testhooks

package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestARowAboutAPullRequestTakesItsKeysFromTheItemAlone(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	roots := []string{"delivery_pull_requests", "pull_request_former_heads", "pull_request_heads"}
	var fromItems []string
	for name, table := range RowSecurityClasses {
		if !table.installed() {
			continue
		}
		for _, edge := range table.edges() {
			if slices.Contains(roots, edge.Table) {
				t.Errorf("%s takes keys from %s, so a write of its pull request stamps it more than once: %s", name, edge.Table, edge.On)
			}
			if edge.Table == "pull_request_items" && !slices.Contains(fromItems, name) {
				fromItems = append(fromItems, name)
			}
		}
	}
	slices.Sort(fromItems)
	if want := []string{"events", "merge_window_stack_lending"}; !slices.Equal(fromItems, want) {
		t.Errorf("%v take keys from the item of a pull request, want %v", fromItems, want)
	}
	var found []string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(tgrelid::regclass::text order by 1), '{}') from pg_trigger
		where tgname = 'zz_row_security_propagate' and tgrelid::regclass::text = any($1)`, append(roots, "pull_request_items")).Scan(&found); err != nil {
		t.Fatal(err)
	}
	if want := []string{"pull_request_items"}; !slices.Equal(found, want) {
		t.Errorf("%v pass keys on, want %v", found, want)
	}
}

func TestEveryRowThatFindsAnItemByItsNumberTakesTheLockOnIt(t *testing.T) {
	finds := func(edge RowSecurityParent) bool { return edge.Table == "pull_request_items" && edge.Late }
	found := 0
	for name, table := range RowSecurityClasses {
		if !table.installed() || !slices.ContainsFunc(table.edges(), finds) {
			continue
		}
		found++
		if !table.SourceRule {
			t.Errorf("%s finds an item by its number and takes no source rule, so its stamp takes no lock on the number", name)
			continue
		}
		steps, err := RowSecurityClasses.stampValueSteps(name)
		if err != nil || !strings.Contains(steps, "hashtext('pull_request_items') & -") {
			t.Errorf("the stamp of %s locks no number: %v\n%s", name, err, steps)
		}
		table.PullRequests = ""
		if _, err := (RowSecurityList{name: table}).stampValueSteps(name); err == nil {
			t.Errorf("%s is accepted without the numbers that it holds", name)
		}
	}
	if found == 0 {
		t.Fatal("no table finds an item by its number")
	}
}

// TestARowWithoutItsItemLocksTheNameOfThatItem holds the stamp of a lending to the key that the insert of the item takes.
func TestARowWithoutItsItemLocksTheNameOfThatItem(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	insertsItem := fmt.Sprintf("select pg_try_advisory_xact_lock(%d, %s)", ValueLockNamespace, ValueLockKey("pull_request_items", "$1::text || '#' || $2::int"))
	for _, spelled := range []struct{ repository, item, other string }{
		{"Acme/Widgets", "acme/widgets", "acme/widgets.git"},
		{"Acme/Widgets.git", "acme/widgets", "acme/widgets.git"},
		{"Acme/Widgets.git.git", "acme/widgets.git", "acme/widgets"},
	} {
		inRolledBack(t, database, func(tx pgx.Tx) {
			ownerExec(t, tx, `insert into merge_window_stack_lending (repo, lower_pr, lower_issue, lender_pr, lender_issue, stack_number, stack_trunk, pass_at)
				values ($1, 71, 'NONE-1', 72, 'NONE-2', 1, 'main', now())`, spelled.repository)
			for _, number := range []int{71, 72, 73} {
				for item, named := range map[string]bool{spelled.item: true, spelled.other: false} {
					var free bool
					if err := database.Pool.QueryRow(t.Context(), insertsItem, item, number).Scan(&free); err != nil {
						t.Fatal(err)
					}
					if waits := named && number != 73; free == waits {
						t.Errorf("beside an open lending in %s, the insert of the item %s#%d waits: %t, want %t", spelled.repository, item, number, !free, waits)
					}
				}
			}
		})
	}
}
