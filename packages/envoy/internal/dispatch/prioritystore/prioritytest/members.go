// Package prioritytest computes priority membership from the base tables for API and migration tests.
package prioritytest

import (
	"cmp"
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
)

// Issue holds the stored issue facts used by the independent priority checks.
type Issue struct {
	Key, Project, Status string
	Parent               *string
	Number               int
	ClosedAt             *time.Time
	ClaimedBy            *string
	lastSeq              int
	lastEventAt          *time.Time
	lastEventAtSeq       *int
}

// RawRows holds the inputs to the two priority checks, without reading priority_members.
type RawRows struct {
	Issues         map[string]Issue
	PriorityStates map[string]string
	OpenAsks       map[string]int
	advanceTuples  []advanceTuple
	latestEvents   map[string]time.Time
}

// advanceTuple is one assertion or retraction from the relation log, before choosing its newest.
type advanceTuple struct {
	issue, priority string
	seq             int64
	asserted        bool
}

// ReadRawRows reads the stored inputs. It leaves the choice of current relations and the
// parent walk to Go. Only events that could supply a missing or stale newest-event pair are read.
func ReadRawRows(t testing.TB, q prioritystore.Queryer) RawRows {
	t.Helper()
	ctx := t.Context()
	raw := RawRows{
		Issues:         make(map[string]Issue),
		PriorityStates: make(map[string]string),
		OpenAsks:       make(map[string]int),
		latestEvents:   make(map[string]time.Time),
	}
	eachRow(t, ctx, q, "issues", `
		select key, project_key, status, parent_key, number, closed_at, claimed_by,
		       last_seq, last_event_at, last_event_at_seq from issues
	`, func(row pgx.CollectableRow) error {
		var issue Issue
		if err := row.Scan(&issue.Key, &issue.Project, &issue.Status, &issue.Parent, &issue.Number,
			&issue.ClosedAt, &issue.ClaimedBy, &issue.lastSeq, &issue.lastEventAt, &issue.lastEventAtSeq); err != nil {
			return err
		}
		raw.Issues[issue.Key] = issue
		return nil
	})
	eachRow(t, ctx, q, "priority nodes", `select id, state from priority_nodes where kind = 'priority'`, func(row pgx.CollectableRow) error {
		var id, state string
		if err := row.Scan(&id, &state); err != nil {
			return err
		}
		raw.PriorityStates[id] = state
		return nil
	})
	eachRow(t, ctx, q, "advances tuples", `
		select from_id, to_id, seq, asserted from priority_tuples
		where from_kind = 'issue' and kind = 'advances' and to_kind = 'priority'
	`, func(row pgx.CollectableRow) error {
		var tuple advanceTuple
		if err := row.Scan(&tuple.issue, &tuple.priority, &tuple.seq, &tuple.asserted); err != nil {
			return err
		}
		raw.advanceTuples = append(raw.advanceTuples, tuple)
		return nil
	})
	eachRow(t, ctx, q, "open asks", `select issue_key from asks where state = 'open'`, func(row pgx.CollectableRow) error {
		var key *string
		if err := row.Scan(&key); err != nil {
			return err
		}
		if key != nil {
			raw.OpenAsks[*key]++
		}
		return nil
	})
	eachRow(t, ctx, q, "events for stale or missing newest-event pairs", `
		select e.issue_key, e.created_at
		from issues i join events e on e.issue_key = i.key and e.seq = i.last_seq
		where i.last_seq <> 0 and i.last_event_at_seq is distinct from i.last_seq
	`, func(row pgx.CollectableRow) error {
		var key string
		var at time.Time
		if err := row.Scan(&key, &at); err != nil {
			return err
		}
		raw.latestEvents[key] = at
		return nil
	})
	return raw
}

// eachRow passes every query row to scan and names the source of a read failure.
func eachRow(t testing.TB, ctx context.Context, q prioritystore.Queryer, name, query string, scan func(pgx.CollectableRow) error) {
	t.Helper()
	rows, err := q.Query(ctx, query)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			t.Fatalf("scan %s: %v", name, err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
}

// Member is one expected or stored row of priority_members.
type Member struct {
	IssueKey, PriorityID, ProjectKey, Status string
	ChainProjects                            []string
	Own, Carried, Claimed                    bool
	ClosedAt, NewestEventAt                  *time.Time
}

// ExpectedMembers chooses the newest tuple of each pair, then walks up from each issue.
// The nearest assertion supplies the chain's projects. Higher assertions still mark the
// row as carried. Gone priorities also have rows.
func ExpectedMembers(raw RawRows) []Member {
	type pair struct{ issue, priority string }
	newest := make(map[pair]advanceTuple)
	for _, tuple := range raw.advanceTuples {
		key := pair{tuple.issue, tuple.priority}
		if prior, found := newest[key]; !found || prior.seq < tuple.seq {
			newest[key] = tuple
		}
	}
	stated := make(map[string][]string)
	for key, tuple := range newest {
		if tuple.asserted {
			stated[key.issue] = append(stated[key.issue], key.priority)
		}
	}

	var result []Member
	for key, issue := range raw.Issues {
		first := len(result)
		// An issue can state and carry the same relation. Collect both flags in one row.
		var positions map[string]int
		// The projection contract reaches at most 32 links above an issue.
		var projects [33]string
		for ancestor, depth := issue, 0; depth < len(projects); depth++ {
			projects[depth] = ancestor.Project
			var chain []string
			for _, id := range stated[ancestor.Key] {
				if i, found := positions[id]; found {
					result[i].Carried = true
					continue
				}
				if positions == nil {
					positions = make(map[string]int)
				}
				if chain == nil {
					chain = slices.Clone(projects[:depth+1])
					slices.Sort(chain)
					chain = slices.Compact(chain)
				}
				positions[id] = len(result)
				result = append(result, Member{IssueKey: key, PriorityID: id,
					Own: depth == 0, Carried: depth > 0, ProjectKey: issue.Project, ChainProjects: chain, Status: issue.Status,
					ClosedAt: issue.ClosedAt, Claimed: issue.ClaimedBy != nil})
			}
			if ancestor.Parent == nil {
				break
			}
			var found bool
			ancestor, found = raw.Issues[*ancestor.Parent]
			if !found {
				break
			}
		}
		if first < len(result) {
			at := raw.newestEventOf(issue)
			for i := first; i < len(result); i++ {
				result[i].NewestEventAt = at
			}
		}
	}
	return result
}

// newestEventOf takes a matching cached value, the event named by last_seq, or no event.
func (raw RawRows) newestEventOf(issue Issue) *time.Time {
	if issue.lastSeq == 0 {
		return nil
	}
	if issue.lastEventAtSeq != nil && *issue.lastEventAtSeq == issue.lastSeq {
		return issue.lastEventAt
	}
	if at, found := raw.latestEvents[issue.Key]; found {
		return &at
	}
	return nil
}

// CheckMembers compares every stored row to the expected rows without interrupting the caller's
// other checks when the relation does not exist or a row differs.
func CheckMembers(t testing.TB, q prioritystore.Queryer, expected []Member) {
	t.Helper()
	rows, err := q.Query(t.Context(), `
		select issue_key, priority_id, own, carried, project_key, chain_projects, status, closed_at, claimed, newest_event_at
		from priority_members
	`)
	var stored []Member
	if err == nil {
		stored, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Member, error) {
			var m Member
			err := row.Scan(&m.IssueKey, &m.PriorityID, &m.Own, &m.Carried, &m.ProjectKey, &m.ChainProjects,
				&m.Status, &m.ClosedAt, &m.Claimed, &m.NewestEventAt)
			return m, err
		})
	}
	if err != nil {
		t.Errorf("read priority_members: %v", err)
		return
	}
	sortRows := func(rows []Member) {
		slices.SortFunc(rows, func(a, b Member) int {
			if byIssue := cmp.Compare(a.IssueKey, b.IssueKey); byIssue != 0 {
				return byIssue
			}
			return cmp.Compare(a.PriorityID, b.PriorityID)
		})
	}
	sortRows(stored)
	expected = slices.Clone(expected)
	sortRows(expected)
	for i := range min(len(stored), len(expected)) {
		a, b := stored[i], expected[i]
		if !sameTime(a.ClosedAt, b.ClosedAt) || !sameTime(a.NewestEventAt, b.NewestEventAt) {
			t.Errorf("priority_members row (%s, %s) times = closed %v newest %v, want (%s, %s) closed %v newest %v",
				a.IssueKey, a.PriorityID, a.ClosedAt, a.NewestEventAt, b.IssueKey, b.PriorityID, b.ClosedAt, b.NewestEventAt)
			return
		}
		if a.IssueKey != b.IssueKey || a.PriorityID != b.PriorityID || a.Own != b.Own || a.Carried != b.Carried ||
			a.ProjectKey != b.ProjectKey || !slices.Equal(a.ChainProjects, b.ChainProjects) || a.Status != b.Status || a.Claimed != b.Claimed {
			t.Errorf("priority_members row = %+v, want %+v", a, b)
			return
		}
	}
	if len(stored) != len(expected) {
		t.Errorf("priority_members holds %d rows, want %d", len(stored), len(expected))
	}
}

// sameTime compares nullable database timestamps by instant rather than time zone.
func sameTime(a, b *time.Time) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
}
