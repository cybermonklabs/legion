package api

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheStoredInheritedProjectsHoldAsTheClimbAfterEveryWrite holds the held reads that judge an
// inherited priority by priority_members.inherited_via to the answers of the climb up the issues,
// after each write that can change either: an issue in a chain moving to a project the viewer does
// not see, the stating issue at a chain's top moving so, an issue below a stating issue moving, a
// parent change, a priority stated on a middle issue, the same cleared, a project made private and a
// project made public. After each, inside the writing transaction once its deferred triggers have
// fired (`set constraints all immediate`, which is what its commit does first) and again after the
// commit on another connection, it compares, for the viewer of a person in no project (every public
// project, inheritedViaViewer):
//
//   - holdInheritedAdvances over every issue's list of every priority as inherited, held by the
//     climb (advancesHoldClimb) and by the stored projects (advancesHoldStored);
//   - each priority's members that viewer reaches (priorityMemberSeen, the page's and the held
//     `advances` filter's test) against those the climb gives: an issue of a project it sees that
//     states the priority, or whose climb reaches it.
//
// A project going private or public writes no row of priority_members: inherited_via holds project
// keys alone, and the read judges them against the viewer it is given. It fails on the first
// difference, naming the write, where it was read and the issue, and it fails where no write left
// the held answer short of what a viewer of every project reads, so a test whose viewer saw
// everything could not pass.
//
// Negative control: 20261216054450 without its constraint trigger issues_priority_members_project,
// and the three moves fail, inside the transaction and after the commit, naming the issues below
// the moved one.
func TestTheStoredInheritedProjectsHoldAsTheClimbAfterEveryWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	pool := database.Pool
	exec := func(q queryer, label, statement string, arguments ...any) {
		t.Helper()
		rows, err := q.Query(ctx, statement, arguments...)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
	}
	exec(pool, "seed projects", `insert into projects (key, name, default_assignee) values
		('IVA', 'A', 'alice@d.example'), ('IVB', 'B', 'alice@d.example'), ('IVC', 'C', 'alice@d.example'),
		('IVD', 'D', 'alice@d.example'), ('IVH', 'H', 'alice@d.example')`)
	exec(pool, "make IVH private", `update projects set visibility = 'private' where key = 'IVH'`)
	issue := func(key, project string, number int, parent string) {
		t.Helper()
		var parentKey any
		if parent != "" {
			parentKey = parent
		}
		exec(pool, "seed "+key, `insert into issues (key, project_key, number, title, created_by, rank, parent_key)
			values ($1, $2, $3, $1, '{"kind":"user","id":"alice"}', $4, $5)`, key, project, number, fmt.Sprintf("%08d", number), parentKey)
	}
	states := func(q queryer, key, priority string, asserted bool) {
		t.Helper()
		exec(q, fmt.Sprintf("%s states %s: %t", key, priority, asserted), `
			insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('issue', $1, 'advances', 'priority', $2, now(), '{"kind":"user","id":"alice"}', 0, $3)`, key, priority, asserted)
	}
	// IVA-1 states P, above IVB-1, IVA-2, IVA-3 (which states P too), IVA-4 and IVA-6; IVC-1 is under
	// IVA-2. IVD-1 states Q, with IVD-2 under it.
	issue("IVA-1", "IVA", 1, "")
	issue("IVB-1", "IVB", 1, "IVA-1")
	issue("IVA-2", "IVA", 2, "IVB-1")
	issue("IVA-3", "IVA", 3, "IVA-2")
	issue("IVA-4", "IVA", 4, "IVA-3")
	issue("IVA-6", "IVA", 6, "IVA-4")
	issue("IVC-1", "IVC", 1, "IVA-2")
	issue("IVD-1", "IVD", 1, "")
	issue("IVD-2", "IVD", 2, "IVD-1")
	states(pool, "IVA-1", "iv-p", true)
	states(pool, "IVA-3", "iv-p", true)
	states(pool, "IVD-1", "iv-q", true)
	priorities := []string{"iv-p", "iv-q"}

	cutting := 0
	compare := func(q queryer, label string) {
		t.Helper()
		viewer := inheritedViaViewer(t, ctx, q)
		keys := inheritedViaIssues(t, ctx, q)
		held := map[advancesHold]map[string][]string{}
		for _, hold := range []advancesHold{advancesHoldClimb, advancesHoldStored} {
			lists := make([]*[]model.IssueAdvance, len(keys))
			for index := range keys {
				entries := make([]model.IssueAdvance, 0, len(priorities))
				for _, priority := range priorities {
					entries = append(entries, model.IssueAdvance{ID: priority, Inherited: true})
				}
				lists[index] = &entries
			}
			if err := holdInheritedAdvances(ctx, q, viewer, keys, lists, hold); err != nil {
				t.Fatalf("%s: hold %d: %v", label, hold, err)
			}
			kept := map[string][]string{}
			for index, key := range keys {
				for _, entry := range *lists[index] {
					kept[key] = append(kept[key], entry.ID)
				}
			}
			held[hold] = kept
		}
		for _, key := range keys {
			if climb, stored := held[advancesHoldClimb][key], held[advancesHoldStored][key]; !slices.Equal(climb, stored) {
				t.Fatalf("%s: the inherited priorities %s keeps are %v by the stored projects and %v by the climb", label, key, stored, climb)
			}
		}
		everyProject := inheritedViaViewer(t, ctx, q)
		everyProject.All = true
		climbed := inheritedViaClimb(t, ctx, q, viewer, keys)
		whole := inheritedViaClimb(t, ctx, q, everyProject, keys)
		if !maps.EqualFunc(climbed, whole, slices.Equal[[]string]) {
			cutting++
		}
		for _, priority := range priorities {
			stored := inheritedViaMembers(t, ctx, q, priority, viewer)
			want := map[string]bool{}
			rows, err := q.Query(ctx, `select i.key, i.project_key, exists (
					select from priority_tuples t where t.from_kind = 'issue' and t.from_id = i.key and t.kind = 'advances'
					  and t.to_kind = 'priority' and t.to_id = $2
					  and t.seq = (select max(n.seq) from priority_tuples n where n.from_kind = 'issue' and n.from_id = i.key
					               and n.kind = 'advances' and n.to_kind = 'priority' and n.to_id = $2)
					  and t.asserted)
				from issues i where i.key = any($1::text[])`, keys, priority)
			if err != nil {
				t.Fatalf("%s: read who states %s: %v", label, priority, err)
			}
			for rows.Next() {
				var key, project string
				var own bool
				if err := rows.Scan(&key, &project, &own); err != nil {
					t.Fatalf("%s: %v", label, err)
				}
				if slices.Contains(viewer.Sees, project) && (own || slices.Contains(climbed[key], priority)) {
					want[key] = true
				}
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("%s: %v", label, err)
			}
			if !maps.Equal(stored, want) {
				t.Fatalf("%s: the members of %s the viewer reaches are %v by the stored projects and %v by the climb", label, priority, slices.Sorted(maps.Keys(stored)), slices.Sorted(maps.Keys(want)))
			}
		}
	}
	compare(pool, "as seeded")

	for _, write := range []struct {
		name  string
		write func(q queryer)
	}{
		{"an issue in the chain moves to a hidden project", func(q queryer) {
			exec(q, "move IVB-1", `update issues set project_key = 'IVH', number = 101 where key = 'IVB-1'`)
		}},
		{"the stating issue at the chain's top moves to a hidden project", func(q queryer) {
			exec(q, "move IVA-1", `update issues set project_key = 'IVH', number = 102 where key = 'IVA-1'`)
		}},
		{"an issue below a stating issue moves to a hidden project", func(q queryer) {
			exec(q, "move IVA-4", `update issues set project_key = 'IVH', number = 103 where key = 'IVA-4'`)
		}},
		{"an issue moves under another parent", func(q queryer) {
			exec(q, "reparent IVC-1", `update issues set parent_key = 'IVD-2' where key = 'IVC-1'`)
		}},
		{"a middle issue states a priority", func(q queryer) { states(q, "IVA-2", "iv-p", true) }},
		{"a middle issue clears its priority", func(q queryer) { states(q, "IVA-3", "iv-p", false) }},
		{"a project is made public", func(q queryer) {
			exec(q, "make IVH public", `update projects set visibility = 'public' where key = 'IVH'`)
		}},
		{"a project is made private", func(q queryer) {
			exec(q, "make IVA private", `update projects set visibility = 'private' where key = 'IVA'`)
		}},
	} {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		write.write(tx)
		if _, err := tx.Exec(ctx, `set constraints all immediate`); err != nil {
			t.Fatalf("%s: fire the deferred triggers: %v", write.name, err)
		}
		compare(tx, write.name+", inside its transaction")
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("%s: commit: %v", write.name, err)
		}
		compare(pool, write.name+", after its commit")
	}
	if cutting == 0 {
		t.Fatal("no step held the viewer to less than a viewer of every project reaches, so no comparison could tell a stale projects column from a fresh one")
	}
}

// inheritedViaViewer is the viewer of a person in no project as q reads projects now: every public
// project.
func inheritedViaViewer(t *testing.T, ctx context.Context, q queryer) model.Viewer {
	t.Helper()
	var sees []string
	if err := q.QueryRow(ctx, `select coalesce(array_agg(key order by key), '{}') from projects where visibility = 'public'`).Scan(&sees); err != nil {
		t.Fatalf("read the public projects: %v", err)
	}
	return model.Viewer{Sees: sees}
}

// inheritedViaIssues is every issue of the test's projects, by key.
func inheritedViaIssues(t *testing.T, ctx context.Context, q queryer) []string {
	t.Helper()
	var keys []string
	if err := q.QueryRow(ctx, `select array_agg(key order by key) from issues where project_key like 'IV_'`).Scan(&keys); err != nil {
		t.Fatalf("read the issues: %v", err)
	}
	return keys
}

// inheritedViaClimb is, for each of keys, the priorities its climb reaches through issues viewer
// sees (advancesSeenClimbStatement), sorted.
func inheritedViaClimb(t *testing.T, ctx context.Context, q queryer, viewer model.Viewer, keys []string) map[string][]string {
	t.Helper()
	rows, err := q.Query(ctx, advancesSeenClimbStatement, keys, access.VisibilityArgument(viewer))
	if err != nil {
		t.Fatalf("climb: %v", err)
	}
	defer rows.Close()
	climbed := map[string][]string{}
	for rows.Next() {
		var key string
		var ids []string
		if err := rows.Scan(&key, &ids); err != nil {
			t.Fatalf("climb: %v", err)
		}
		slices.Sort(ids)
		climbed[key] = ids
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("climb: %v", err)
	}
	return climbed
}

// inheritedViaMembers is the members of priority that viewer reaches by the stored projects
// (priorityMemberSeen), as a page of the priority and the held `advances` filter test them.
func inheritedViaMembers(t *testing.T, ctx context.Context, q queryer, priority string, viewer model.Viewer) map[string]bool {
	t.Helper()
	rows, err := q.Query(ctx, `select m.issue_key from priority_members m where m.priority_id = $1 and `+priorityMemberSeen("$2"), priority, access.VisibilityArgument(viewer))
	if err != nil {
		t.Fatalf("read the members of %s: %v", priority, err)
	}
	defer rows.Close()
	members := map[string]bool{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatalf("read the members of %s: %v", priority, err)
		}
		members[key] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the members of %s: %v", priority, err)
	}
	return members
}
