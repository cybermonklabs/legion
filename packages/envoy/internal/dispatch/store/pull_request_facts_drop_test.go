package store

import (
	"math"
	"strings"
	"testing"
)

func TestTheOldPlacesOfAPullRequestGoOnlyWhereTheRowHasWhatTheyHold(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, apart, stops, want string }{
		{name: "each place agrees", want: `'Acme/Widgets' bbbb 02 7 1; seen closed at bbbb; names 'MOVE-1' bbbb 02`},
		{
			name:  "the row lacks the three facts",
			apart: `update pull_request_heads set verified_head_repository = null, closed_seen_head_sha = null, named_issue_key = null`,
			want:  `'Acme/Widgets' bbbb 02 - -; seen closed at bbbb; names 'MOVE-1' bbbb 02`,
		},
		{
			name:  "the claims name another issue",
			apart: `update merge_bot_pull_request_claims set body_issue_key = 'MOVE-2'`,
			stops: "20270102070002_drop_merge_bot_pull_request_claims.up.sql",
		},
		{
			name:  "the claims say a fork",
			apart: `update merge_bot_pull_request_claims set head_in_repo = false`,
			stops: "20270102070002_drop_merge_bot_pull_request_claims.up.sql",
		},
		{
			name:  "the window says a fork, and later",
			apart: `update pull_request_window_facts set cross_repository = true, event_at = event_at + interval '1 day'`,
			stops: "20270102070004_drop_window_repository_and_sight.up.sql",
		},
		{
			name:  "the window saw it closed at another commit",
			apart: `update pull_request_window_facts set closed_head = 'aaaa'`,
			stops: "20270102070004_drop_window_repository_and_sight.up.sql",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := openMigratedTestStore(t, migrationBefore(t, pullFactsDropVersion))
			pull := pullOfTwoBuilds{T: t, db: db, number: 1}
			pull.store(factsPresent, 2)
			pull.olderPass(factsPresent, 2, false, false)
			pull.olderClaims("MOVE-1", factsPresent, 2, false)
			pull.want("the writes of the older build", `'Acme/Widgets' bbbb 02 7 1; seen closed at bbbb; names 'MOVE-1' bbbb 02`)
			if test.apart != "" {
				if err := runScript(ctx, db, `set session_replication_role = replica; `+test.apart+`; reset session_replication_role`); err != nil {
					t.Fatal(err)
				}
			}
			attempts := <-applyMigrationsAsync(t, ctx, db, pullFactsDropVersion, math.MaxInt)
			last := attempts[len(attempts)-1]
			if test.stops != "" {
				if last.name != test.stops || last.err == nil || !strings.Contains(strings.ToLower(last.err.Error()), strings.ToLower(factsRepo)+"#1") {
					t.Fatalf("the migrations ended at %s with %v; want a stop at %s that names %s#1", last.name, last.err, test.stops, factsRepo)
				}
				return
			}
			if last.err != nil {
				t.Fatalf("%s: %v", last.name, last.err)
			}
			var got string
			if err := db.Pool.QueryRow(ctx, factsOfTheRow, factsRepo, 1).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != test.want {
				t.Errorf("after the deletion the row holds\n%s\nwant\n%s", got, test.want)
			}
		})
	}
}

// PostgreSQL finds a name that is gone in the body of a function only when the function runs.
func TestNoFunctionNamesADroppedPlace(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	dropped := `\m(` + strings.Join([]string{
		"ci_merged_head_runs",
		"merge_bot_pull_request_claims",
		"cross_repository", "verified_cross_repository", "verified_pull_repository_id", "verified_pull_request_id", "verified_repository_received_at", "closed_head",
	}, "|") + `)\M`
	named := func() string {
		t.Helper()
		var names string
		if err := database.Pool.QueryRow(t.Context(), `
			select coalesce(string_agg(name, ', ' order by name), '') from (
				select 'the function ' || oid::regprocedure from pg_proc where pronamespace = 'public'::regnamespace and prosrc ~ $1
				union all select 'the view ' || viewname from pg_views where schemaname = 'public' and definition ~ $1
				union all select 'the trigger ' || tgname || ' on ' || tgrelid::regclass from pg_trigger where not tgisinternal and pg_get_triggerdef(oid) ~ $1
			) as holders(name)`, dropped).Scan(&names); err != nil {
			t.Fatal(err)
		}
		return names
	}
	if names := named(); names != "" {
		t.Errorf("these name a place that is gone: %s", names)
	}
	execFixture(t, t.Context(), database, "make a function that names one", `create function public.names_a_dropped_place() returns bigint
		language plpgsql as 'begin return (select count(*) from merge_bot_pull_request_claims); end'`)
	if names := named(); names != "the function names_a_dropped_place()" {
		t.Errorf("with a function that names the claims, the read answers %q", names)
	}
}
