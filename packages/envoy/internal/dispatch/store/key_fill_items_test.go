//go:build testhooks

package store

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func storedByAnEarlierRelease(t *testing.T, database *Store, statement string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `set local session_replication_role = replica; `+statement)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTheFillSettlesThePullRequestsStoredBeforeTheirItems(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	fillClock(t, database)
	storePullRequest(t, database, "acme/free", 11, "HIDE-1", false)
	const unsettled = ` set item_claim_issue_keys = null, item_claims_unread = null, item_own_claimed = null, item_words_unread = null, target_project_keys = null`
	storedByAnEarlierRelease(t, database, `delete from pull_request_item_heads; delete from pull_request_items;
		update pull_request_heads`+unsettled+`; update delivery_pull_requests`+unsettled)
	read := func() (settled string) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(concat_ws(' ', i.repo || '#' || i.number, i.item_claim_issue_keys, i.target_project_keys,
				'head', (select item_claim_issue_keys from pull_request_heads h where h.repo = i.repo and h.number = i.number),
				'delivery', (select item_claim_issue_keys from delivery_pull_requests d where d.repo = i.repo and d.number = i.number)), '; ' order by i.number), 'none')
			from pull_request_items i`).Scan(&settled); err != nil {
			t.Fatal(err)
		}
		return settled
	}
	facts := func() (stored string) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select jsonb_agg(to_jsonb(h) - `+pullRequestTargetMetadata+`)::text from pull_request_heads h`).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		return stored
	}
	before := facts()
	fill := itemClaimFill()
	guarded := fill
	guarded.settles = false
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, []keyFill{guarded}); !errors.Is(err, ErrKeyFillStrayed) {
		t.Fatalf("a step that may write keys alone settles a pull request with %v, want it refused", err)
	}
	if settled := read(); settled != "none" {
		t.Fatalf("the refused step left the items %q, want none", settled)
	}
	changeRow(t, database, `update key_fill_control set paused = false, stopped_because = null; delete from key_fills`)
	const want = "acme/free#11 {HIDE-1} {HIDE} head {HIDE-1} delivery {HIDE-1}"
	for _, pass := range []struct {
		name string
		rows int64
	}{{"the first pass", 1}, {"a second pass", 0}} {
		if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, []keyFill{fill}); err != nil {
			t.Fatalf("%s: %v", pass.name, err)
		}
		if settled := read(); settled != want {
			t.Errorf("after %s the items are %q, want %q", pass.name, settled, want)
		}
		if after := facts(); after != before {
			t.Errorf("%s changes what the head states from %s to %s", pass.name, before, after)
		}
		if record := readKeyFill(t, database, fill.progress); !record.done || record.filled != pass.rows {
			t.Errorf("%s records %+v, want done with %d rows", pass.name, record, pass.rows)
		}
		changeRow(t, database, `delete from key_fills`)
	}
}

// TestTheFillEndsOnANameThatEndsInGitTwice: the item of acme/free.git.git#14 is acme/free.git#14, and the fill settles that
// one. If it took off a second ending, the row would stay owed in every walk, and the fill would never end.
func TestTheFillEndsOnANameThatEndsInGitTwice(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	fillClock(t, database)
	storePullRequest(t, database, "acme/free.git.git", 14, "", true)
	storedByAnEarlierRelease(t, database, `delete from pull_request_item_heads; delete from pull_request_items;
		update pull_request_heads set item_claim_issue_keys = null, item_claims_unread = null, item_own_claimed = null, item_words_unread = null, target_project_keys = null`)
	if err := database.fillKeys(testwait.Context(t), discardLog, RowSecurityClasses, []keyFill{itemClaimFill()}); err != nil {
		t.Fatal(err)
	}
	var items string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(i.repo || '#' || i.number || ' ' || (h.item_claims_unread is not null), '; '), 'none')
		from pull_request_items i left join pull_request_heads h on h.number = i.number`).Scan(&items); err != nil {
		t.Fatal(err)
	}
	if want := "acme/free.git#14 true"; items != want {
		t.Errorf("the fill left the items %q, want %q", items, want)
	}
}

// TestALiveUpdateStampsARowOnceItsFillHasStarted: a row that an earlier release stored has no keys. An update leaves it so
// until the fill of its table starts, and stamps it from then on: the update can move the row behind the fill's cursor.
func TestALiveUpdateStampsARowOnceItsFillHasStarted(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	storePullRequest(t, database, "acme/default", 902, "VISA-1", false)
	seedLending(t, database, "acme/default", 902, 903)
	storedByAnEarlierRelease(t, database, `delete from key_fills where table_name = 'merge_window_stack_lending';
		update merge_window_stack_lending`+unfillRepositoryKeys)
	for _, started := range []bool{false, true} {
		if started {
			changeRow(t, database, `insert into key_fills (table_name, started_at) values ('merge_window_stack_lending', now())`)
		}
		changeRow(t, database, `update merge_window_stack_lending set stack_trunk = $1`, fmt.Sprint("started ", started))
		var stamped bool
		if err := database.Pool.QueryRow(t.Context(), `select target_project_keys is not null and source_rule_required is not null and words_unread is not null from merge_window_stack_lending`).Scan(&stamped); err != nil {
			t.Fatal(err)
		}
		if stamped != started {
			t.Errorf("with the fill started=%t an update stamps the row=%t, want both alike", started, stamped)
		}
	}
}

// The release before stamps a suggestion without the graph node that it names, and can end the walk over the suggestions.
func TestANodesFirstKeysReachASuggestionThatWasFilledBefore(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	fillClock(t, database)
	seedContentProjects(t, database)
	plant(t, database, "graph_nodes", map[string]any{"kind": "lens_kind", "id": "fill-kind", "project_key": "SEEDB", "visibility": "project", "state": "current"})
	changeRow(t, database, `insert into write_suggestions (source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id)
		values ('issue', 'KEYCASE-1', 'user', 'carol', 'related', 1, 'lens_kind', 'fill-kind')`)
	storedByAnEarlierRelease(t, database, `update write_suggestions set target_project_keys = '{}';
		insert into key_fills (table_name, started_at, done_at) values ('write_suggestions', now(), now()) on conflict (table_name) do update set started_at = now(), done_at = now()`)
	if err := database.FillKeys(t.Context(), discardLog); err != nil {
		t.Fatal(err)
	}
	var targets []string
	if err := database.Pool.QueryRow(t.Context(), `select target_project_keys from write_suggestions`).Scan(&targets); err != nil {
		t.Fatal(err)
	}
	if len(targets) != 1 || targets[0] != "SEEDB" {
		t.Errorf("the suggestion targets %v, want the project of its node", targets)
	}
	requireRowSecurityExpectedKeys(t, database, []string{"graph_nodes", "write_suggestions"})
}
