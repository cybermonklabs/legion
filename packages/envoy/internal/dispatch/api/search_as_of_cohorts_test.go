package api

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestCutCrowdCohortsPreserveCumulativeMutationAndVisibilityCounts(t *testing.T) {
	t.Parallel()
	filled := storetest.Filled{Key: "search crowd cohort SQL fixture", Fill: func(_ context.Context, database *store.Store) error {
		handler, _, _, stop := newStoppableTestServer(t, testServerOptions{store: database})
		defer stop()
		issue := createInteractionIssue(t, handler, "HOME", "Cohort fixture", "Cohort fixture.")
		stop()
		if _, err := database.Pool.Exec(t.Context(), `insert into messages (id, issue_key, author, body)
			select ('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid,
			       $1, '{"kind":"user","id":"alice"}'::jsonb, 'cohort body'
			from (values (1), (2), (3), (5), (17), (20), (161), (224)) chosen(n)`, issue.Key); err != nil {
			return err
		}
		if _, err := database.Pool.Exec(t.Context(), `insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
			select 'message', m.id::text, m.issue_key, 'HOME', 0, v, now(), m.body, 'row', to_tsvector('english', m.body)
			from messages m cross join lateral generate_series(1, 1 + (right(m.id::text, 12)::bigint % 3)::int) v`); err != nil {
			return err
		}
		_, err := database.Pool.Exec(t.Context(), `insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
			select 'comment', '10000000-0000-4000-8000-000000000001', $1, 'HOME', 0, v, now(), 'comment body', 'row', to_tsvector('english', 'comment body')
			from generate_series(1, 2) v`, issue.Key)
		return err
	}}
	for _, original := range []struct {
		membership string
		visible    bool
	}{
		{"twentieth", false}, {"twentieth", true},
		{"half_only", false}, {"half_only", true},
		{"neither", false}, {"neither", true},
	} {
		for _, changed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/visible_%t/crowd_changed_%t", original.membership, original.visible, changed), func(t *testing.T) {
				database := storetest.OpenFilled(t, filled)
				var crowd string
				if err := database.Pool.QueryRow(t.Context(), `select id::text from messages
					where (hashtext('visibility:' || id::text) % 10 = 0) = $2
					  and right(id::text, 12)::bigint % 3 = 2
					  and case $1 when 'twentieth' then hashtext(id::text) % 20 = 0
					when 'half_only' then hashtext(id::text) % 2 = 0 and hashtext(id::text) % 20 <> 0
					else hashtext(id::text) % 2 <> 0 end
					order by id limit 1`, original.membership, original.visible).Scan(&crowd); err != nil {
					t.Fatal(err)
				}
				cohort := newCutCrowdCohort(t, database, crowd, changed)
				if cohort.versions != 3 {
					t.Fatalf("crowd %s has %d historical versions, want 3 among owners with one, two and three", crowd, cohort.versions)
				}
				for _, every := range []int{0, 20, 2} {
					if every > 0 {
						cohort.changeEvery(t, database, every)
					}
					for _, few := range []bool{false, true} {
						cutReadsFewItems(t, database, few)
						cohort.keepVisible(t, database, few)
						cohort.holds(t, database, every)
						var rows, owners int
						if err := database.Pool.QueryRow(t.Context(), `select count(*), count(distinct (kind, id))
							from search_text_versions`).Scan(&rows, &owners); err != nil {
							t.Fatal(err)
						}
						if rows != 23 || owners != 9 {
							t.Fatalf("cohort has %d versions of %d owners, want 23 versions of 9 owners", rows, owners)
						}
					}
					cutReadsFewItems(t, database, false)
				}
			})
		}
	}
	t.Run("missing_equal_version_exchange", func(t *testing.T) {
		database := storetest.OpenFilled(t, filled)
		var crowd string
		if err := database.Pool.QueryRow(t.Context(), `select min(id::text) from messages`).Scan(&crowd); err != nil {
			t.Fatal(err)
		}
		for _, changed := range []bool{false, true} {
			if _, err := cutCrowdExchange(t.Context(), database, crowd, changed, 4); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("mutation exchange (changed=%t) without a four-version owner returned %v, want no candidate", changed, err)
			}
		}
		cutReadsFewItems(t, database, true)
		if _, err := cutCrowdVisibilityExchange(t.Context(), database, crowd, 4); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("visibility exchange without a four-version owner returned %v, want no candidate", err)
		}
	})
}

type cutCohortCounts struct {
	owners, versions int
}

type cutCrowdCohort struct {
	message, exchange string
	changed           bool
	versions          int
	twentieth, half   bool
	want              map[int]cutCohortCounts
	total             cutCohortCounts
}

func newCutCrowdCohort(t *testing.T, database *store.Store, message string, changed bool) *cutCrowdCohort {
	t.Helper()
	cohort := readCutCrowdCohort(t, database, message, changed)
	cohort.holds(t, database, 0)
	return cohort
}

func readCutCrowdCohort(t *testing.T, database *store.Store, message string, changed bool) *cutCrowdCohort {
	t.Helper()
	cohort := &cutCrowdCohort{message: message, changed: changed, want: map[int]cutCohortCounts{0: {}}}
	if err := database.Pool.QueryRow(t.Context(), `select count(*), hashtext($1) % 20 = 0, hashtext($1) % 2 = 0
		from public.search_text_versions where kind = 'message' and id = $1`, message).
		Scan(&cohort.versions, &cohort.twentieth, &cohort.half); err != nil {
		t.Fatalf("read crowd %s's version count and hash cohorts: %v", message, err)
	}
	if cohort.versions == 0 {
		t.Fatalf("crowd %s has no historical message versions", message)
	}
	for _, every := range []int{20, 2} {
		var count cutCohortCounts
		if err := database.Pool.QueryRow(t.Context(), `select count(distinct (kind, id)), count(*)
			from public.search_text_versions where hashtext(id) % $1 = 0`, every).
			Scan(&count.owners, &count.versions); err != nil {
			t.Fatalf("count the original one-in-%d mutation cohort: %v", every, err)
		}
		cohort.want[every] = count
	}
	if err := database.Pool.QueryRow(t.Context(), `select count(distinct (kind, id)), count(*)
		from public.search_text_versions`).Scan(&cohort.total.owners, &cohort.total.versions); err != nil {
		t.Fatal(err)
	}
	if changed && !cohort.twentieth || !changed && cohort.half {
		var err error
		cohort.exchange, err = cutCrowdExchange(t.Context(), database, message, changed, cohort.versions)
		if err != nil {
			t.Fatalf("crowd %s needs an ordinary message with %d historical rows to preserve both cumulative cohorts (changed=%t): %v",
				message, cohort.versions, changed, err)
		}
	}
	t.Logf("crowd %s: changed=%t, original twentieth=%t half=%t, %d historical rows, exchange=%q; original mutation counts twentieth=%+v half=%+v",
		message, changed, cohort.twentieth, cohort.half, cohort.versions, cohort.exchange, cohort.want[20], cohort.want[2])
	return cohort
}

func cutCrowdExchange(ctx context.Context, database *store.Store, crowd string, changed bool, versions int) (string, error) {
	var exchange string
	err := database.Pool.QueryRow(ctx, `select v.id
		from public.search_text_versions v
		join public.messages m on m.id::text = v.id
		join public.issues i on i.key = m.issue_key
		where v.kind = 'message' and v.id <> $1
		  and i.project_key = (select ci.project_key from public.messages cm join public.issues ci on ci.key = cm.issue_key where cm.id::text = $1)
		  and case when $2::boolean then hashtext(v.id) % 20 = 0 else hashtext(v.id) % 2 <> 0 end
		group by v.id having count(*) = $3 order by v.id limit 1`, crowd, changed, versions).Scan(&exchange)
	return exchange, err
}

func (c *cutCrowdCohort) changeEvery(t *testing.T, database *store.Store, every int) {
	t.Helper()
	include, exclude := "", ""
	original := c.twentieth
	if every == 2 {
		original = c.half
	}
	if original != c.changed {
		include, exclude = c.message, c.exchange
		if !c.changed {
			include, exclude = exclude, include
		}
	}
	if _, err := database.Pool.Exec(t.Context(), `update public.search_text_versions set body = body || ' (then)'
		where body not like '% (then)' and
		  ((hashtext(id) % $1 = 0 and not (kind = 'message' and id = $3))
		   or (kind = 'message' and id = $2))`, every, include, exclude); err != nil {
		t.Fatalf("mutate the one-in-%d cohort of crowd %s: %v", every, c.message, err)
	}
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, "vacuum analyze public.search_text_versions"); err != nil {
		t.Fatal(err)
	}
}

func (c *cutCrowdCohort) holds(t *testing.T, database *store.Store, every int) {
	t.Helper()
	want, known := c.want[every]
	if !known {
		t.Fatalf("no mutation counts for one in %d", every)
	}
	original := every == 20 && c.twentieth || every == 2 && c.half
	var got cutCohortCounts
	var total cutCohortCounts
	var mismatched int
	if err := database.Pool.QueryRow(t.Context(), `with expected as (
		select kind, id, body like '% (then)' as changed,
		       case when $1 = 0 then false
		            when kind = 'message' and id = $2 then $4::boolean
		            when kind = 'message' and id = $3 and $5::boolean <> $4::boolean then not $4::boolean
		            else hashtext(id) % nullif($1, 0) = 0 end as wanted
		from public.search_text_versions)
		select count(distinct (kind, id)) filter (where changed), count(*) filter (where changed),
		       count(*) filter (where changed is distinct from wanted),
		       count(distinct (kind, id)), count(*)
		from expected`, every, c.message, c.exchange, c.changed, original).
		Scan(&got.owners, &got.versions, &mismatched, &total.owners, &total.versions); err != nil {
		t.Fatalf("verify crowd %s's cumulative one-in-%d cohort: %v", c.message, every, err)
	}
	if got != want || mismatched != 0 || total != c.total {
		t.Fatalf("crowd %s changed=%t one-in-%d: mutation counts %+v, want original %+v; %d version rows have wrong owner membership; corpus %+v, want %+v",
			c.message, c.changed, every, got, want, mismatched, total, c.total)
	}
	var versions, matching int
	var visible bool
	if err := database.Pool.QueryRow(t.Context(), `select count(*), count(*) filter (where v.body = m.body), `+
		refs.VisibleKind("message", "$1", "$2")+`
		from public.search_text_versions v join public.messages m on m.id::text = v.id
		where v.kind = 'message' and v.id = $1`, c.message, refs.VisibilityArg(model.BrowserActor("alice"))).
		Scan(&versions, &matching, &visible); err != nil {
		t.Fatalf("verify crowd %s's body and visibility: %v", c.message, err)
	}
	wantMatching := c.versions
	if every > 0 && c.changed {
		wantMatching = 0
	}
	if versions != c.versions || matching != wantMatching || !visible {
		t.Fatalf("crowd %s changed=%t one-in-%d: %d versions (%d equal to present body), visible=%t; want %d versions (%d equal), visible=true",
			c.message, c.changed, every, versions, matching, visible, c.versions, wantMatching)
	}
	if every != 0 {
		t.Logf("crowd %s changed=%t one-in-%d: exactly %d changed owners and %d changed versions; %d/%d crowd versions equal present body; visible=%t",
			c.message, c.changed, every, got.owners, got.versions, matching, versions, visible)
	}
}

func (c *cutCrowdCohort) keepVisible(t *testing.T, database *store.Store, few bool) {
	t.Helper()
	var beforeOwners, beforeVersions, afterOwners, afterVersions int
	count := func(owners, versions *int) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select count(*) filter (where visible),
			coalesce(sum(versions) filter (where visible), 0)::bigint from (
			select `+refs.VisibleKind("message", "m.id::text", "$1")+` as visible,
			       (select count(*) from public.search_text_versions v where v.kind = 'message' and v.id = m.id::text) as versions
			from public.messages m) visibility`, refs.VisibilityArg(model.BrowserActor("alice"))).Scan(owners, versions); err != nil {
			t.Fatalf("count visible message owners and versions: %v", err)
		}
	}
	count(&beforeOwners, &beforeVersions)
	var visible bool
	if err := database.Pool.QueryRow(t.Context(), "select "+refs.VisibleKind("message", "$1", "$2"),
		c.message, refs.VisibilityArg(model.BrowserActor("alice"))).Scan(&visible); err != nil {
		t.Fatal(err)
	}
	exchange := ""
	if !visible {
		if !few {
			t.Fatalf("crowd %s is hidden before few-reader visibility is applied", c.message)
		}
		var err error
		exchange, err = cutCrowdVisibilityExchange(t.Context(), database, c.message, c.versions)
		if err != nil {
			t.Fatalf("crowd %s needs a visible ordinary message with %d versions for the visibility exchange: %v", c.message, c.versions, err)
		}
		tag, err := database.Pool.Exec(t.Context(), `update public.graph_nodes
			set visibility = case when id = $1 then 'project' else 'author' end
			where kind = 'message' and source_event = -7 and id in ($1, $2)`, c.message, exchange)
		if err != nil || tag.RowsAffected() != 2 {
			t.Fatalf("exchange crowd %s and %s's visibility: %d rows, want 2: %v", c.message, exchange, tag.RowsAffected(), err)
		}
		if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, "vacuum analyze public.graph_nodes"); err != nil {
			t.Fatal(err)
		}
	}
	count(&afterOwners, &afterVersions)
	if beforeOwners != afterOwners || beforeVersions != afterVersions {
		t.Fatalf("crowd %s's visibility exchange changed visible message totals from %d owners/%d versions to %d owners/%d versions",
			c.message, beforeOwners, beforeVersions, afterOwners, afterVersions)
	}
	var mismatched int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from public.graph_nodes g
		where g.source_event = -7 and g.visibility <> case
		  when g.kind = 'message' and g.id = $1 then 'project'
		  when g.kind = 'message' and g.id = $2 then 'author'
		  when hashtext('visibility:' || g.id) % 10 = 0 then 'project' else 'author' end`,
		c.message, exchange).Scan(&mismatched); err != nil {
		t.Fatal(err)
	}
	if mismatched != 0 {
		t.Fatalf("crowd %s's visibility exchange left %d owners outside the original hash selection and explicit pair", c.message, mismatched)
	}
	t.Logf("crowd %s few=%t: visibility exchange=%q; exactly %d visible message owners and %d visible message versions preserved",
		c.message, few, exchange, afterOwners, afterVersions)
}

func cutCrowdVisibilityExchange(ctx context.Context, database *store.Store, crowd string, versions int) (string, error) {
	var exchange string
	err := database.Pool.QueryRow(ctx, `select g.id
		from public.graph_nodes g
		join public.messages m on m.id::text = g.id
		join public.issues i on i.key = m.issue_key
		where g.kind = 'message' and g.source_event = -7 and g.visibility = 'project' and g.id <> $1
		  and i.project_key = (select ci.project_key from public.messages cm join public.issues ci on ci.key = cm.issue_key where cm.id::text = $1)
		  and (select count(*) from public.search_text_versions v where v.kind = 'message' and v.id = g.id) = $2
		order by g.id limit 1`, crowd, versions).Scan(&exchange)
	return exchange, err
}

func (c *cutCrowdCohort) windowsHold(t *testing.T, database *store.Store, main explaintest.Statement, arm cutWalkArm, label string) {
	t.Helper()
	owner := refs.ItemMessage.WindowOwnerKey(c.message)
	for at, side := range [...]cutWalkSide{arm.head, arm.main} {
		if c.changed {
			for _, row := range side.rows {
				if cutWalkOwner(row) == owner {
					t.Errorf("%s: %s message walk kept a changed crowd window %s", label, cutSides[at], row)
				}
			}
			if _, found := side.representatives[owner]; found {
				t.Errorf("%s: %s message arm kept changed crowd %s", label, cutSides[at], owner)
			}
		} else {
			distance, run, found := cutWalkCrossing(side, arm.limit)
			if !found || run.owners[owner] != arm.limit || side.eligible[distance] != searchWindowCandidates+3 {
				t.Errorf("%s: %s crowd %s does not cross the limit with all %d eligible windows: found=%t kept=%d eligible=%d",
					label, cutSides[at], owner, searchWindowCandidates+3, found, run.owners[owner], side.eligible[distance])
			}
		}
	}
	unlimited := arm.unlimited
	if unlimited == nil {
		unlimited = arm.main.rows
		if len(unlimited) == arm.limit {
			unlimited = cutWalkWindows(t, database, cutWalkUnlimited(t, main, "message"), "message")
		}
	}
	kept := 0
	for _, row := range unlimited {
		if cutWalkOwner(row) == owner {
			kept++
		}
	}
	want := searchWindowCandidates + 3
	if c.changed {
		want = 0
	}
	if kept != want {
		t.Errorf("%s: main's unlimited message walk keeps %d windows of crowd %s, want %d", label, kept, owner, want)
	}
}
