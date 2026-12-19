package prioritytest

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Work is what the priorities read counts over the base tables, whatever the wire version or the
// form it is read in: the work under each live priority by its id, the work in flight under no
// priority, and the priority work parked in `backlog` or `icebox`.
type Work struct {
	Priorities map[string]model.PriorityWork
	Unplaced   model.WorkUnderNoPriority
	Parked     model.PriorityWorkParked
}

// ExpectedWork counts the live membership and the two faults from raw and members, the rows
// ExpectedMembers computes from raw, as the read counts them at now: each open member issue by its
// status, whether it is claimed and its open asks, and each closed one that closed in the seven
// days before now. An issue in the parked fault states a live priority that no issue above it
// states (Own and not Inherited); it can count under several priorities but counts only once
// overall.
func ExpectedWork(raw RawRows, members []Member, now time.Time) Work {
	want := Work{
		Priorities: make(map[string]model.PriorityWork),
		Unplaced:   model.WorkUnderNoPriority{ByProject: make(map[string]int)},
		Parked:     model.PriorityWorkParked{ByPriority: make(map[string]int)},
	}
	for id, state := range raw.PriorityStates {
		if state != prioritystore.StateLive {
			continue
		}
		// Every status at 0, as the read answers a priority nothing advances.
		byStatus := make(map[string]int, len(model.IssueStatuses))
		for _, status := range model.IssueStatuses {
			byStatus[status] = 0
		}
		want.Priorities[id] = model.PriorityWork{ByStatus: byStatus}
	}
	placed, parked := make(map[string]bool), make(map[string]bool)
	weekAgo := now.Add(-7 * 24 * time.Hour)
	for _, m := range members {
		work, live := want.Priorities[m.PriorityID]
		if !live {
			continue
		}
		placed[m.IssueKey] = true
		if m.ClosedAt != nil {
			if !m.ClosedAt.Before(weekAgo) {
				work.ClosedLast7Days++
			}
		} else {
			work.ByStatus[m.Status]++
			if m.Claimed {
				work.Claimed++
			}
			work.OpenAsks += raw.OpenAsks[m.IssueKey]
			if m.Own && !m.Inherited && slices.Contains(model.IssueStatusesParked, m.Status) {
				want.Parked.ByPriority[m.PriorityID]++
				if !parked[m.IssueKey] {
					want.Parked.Count++
					parked[m.IssueKey] = true
				}
			}
		}
		want.Priorities[m.PriorityID] = work
	}
	for key, issue := range raw.Issues {
		if !placed[key] && issue.ClosedAt == nil && slices.Contains(model.IssueStatusesInFlight, issue.Status) {
			want.Unplaced.Count++
			want.Unplaced.ByProject[issue.Project]++
		}
	}
	return want
}

// Execer runs one statement and answers its command tag, as a pool, a connection or a
// transaction does: what HoldClosesFromTheWeekEdge writes on.
type Execer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

// HoldClosesFromTheWeekEdge moves each close of the issues q holds within 12 hours of the seven-day
// edge to 12 hours past it, and answers how many it moved, so no close leaves the seven days before
// now (Work's ClosedLast7Days) between two reads of one fixture; a run of a test takes less than
// those 12 hours, and Dispatch has no clock setting a test could hold instead. what names the
// database, for the message.
func HoldClosesFromTheWeekEdge(t testing.TB, q Execer, what string) int64 {
	t.Helper()
	moved, err := q.Exec(context.Background(), `
		update issues set closed_at = now() - interval '7 days 12 hours'
		where closed_at between now() - interval '7 days 12 hours' and now() - interval '6 days 12 hours'`)
	if err != nil {
		t.Fatalf("hold the closes of %s away from the seven-day edge: %v", what, err)
	}
	return moved.RowsAffected()
}

// RouteForm is one of the four forms of the priorities read as a client requests it: Name is how a
// test names it, Target the request, API and Form the labels of the series that times it
// (accesslog.PrioritiesRequestDurationMetric), V2 whether it is GET /api/v2/priorities, whose
// envelope counts the live priorities (CheckReadCounts), and Summary whether it answers no
// priority's row.
type RouteForm struct {
	Name, Target, API, Form string
	V2, Summary             bool
}

// RouteForms are the four forms, each version's full read before its summary, v1's before v2's:
// the reads the tests of the priorities read send, whether in one binary or under two builds.
var RouteForms = []RouteForm{
	{Name: "v1-full", Target: "/api/v1/priorities", API: "v1", Form: "full"},
	{Name: "v1-summary", Target: "/api/v1/priorities?summary=true", API: "v1", Form: "summary", Summary: true},
	{Name: "v2-full", Target: "/api/v2/priorities?limit=200&include=fault_issues", API: "v2", Form: "full", V2: true},
	{Name: "v2-summary", Target: "/api/v2/priorities?limit=0", API: "v2", Form: "summary", V2: true, Summary: true},
}

// CheckReadCounts holds every count body, the answer of one read of the priorities, gives to
// want: the two faults' counts in every form, the number of live priorities in the v2 envelope
// (v2), and, in a full form (not summary), the faults' subdivisions and each priority's work. A v2
// page holds at most 200 rows, the most GET /api/v2/priorities?limit=200 answers.
func CheckReadCounts(body []byte, v2, summary bool, want Work) error {
	var got struct {
		Priorities          []displaymodel.PriorityRow `json:"priorities"`
		Items               []displaymodel.PriorityRow `json:"items"`
		Total               int                        `json:"total"`
		WorkUnderNoPriority model.WorkUnderNoPriority  `json:"work_under_no_priority"`
		PriorityWorkParked  model.PriorityWorkParked   `json:"priority_work_parked"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		return fmt.Errorf("decode the response: %w", err)
	}
	if got.WorkUnderNoPriority.Count != want.Unplaced.Count || got.PriorityWorkParked.Count != want.Parked.Count {
		return fmt.Errorf("unplaced=%d parked=%d, want unplaced=%d parked=%d", got.WorkUnderNoPriority.Count, got.PriorityWorkParked.Count, want.Unplaced.Count, want.Parked.Count)
	}
	if v2 && got.Total != len(want.Priorities) {
		return fmt.Errorf("total=%d, want %d live priorities", got.Total, len(want.Priorities))
	}
	if summary {
		return nil
	}
	if !maps.Equal(got.WorkUnderNoPriority.ByProject, want.Unplaced.ByProject) || !maps.Equal(got.PriorityWorkParked.ByPriority, want.Parked.ByPriority) {
		return fmt.Errorf("unplaced by project=%v and parked by priority=%v, want %v and %v",
			got.WorkUnderNoPriority.ByProject, got.PriorityWorkParked.ByPriority, want.Unplaced.ByProject, want.Parked.ByPriority)
	}
	items, count := got.Priorities, len(want.Priorities)
	if v2 {
		items, count = got.Items, min(count, 200)
	}
	if len(items) != count {
		return fmt.Errorf("returned %d rows, want %d", len(items), count)
	}
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		work, found := want.Priorities[item.ID]
		if !found || seen[item.ID] {
			return fmt.Errorf("unexpected or repeated priority %q", item.ID)
		}
		seen[item.ID] = true
		a := item.Work
		if !maps.Equal(a.ByStatus, work.ByStatus) || a.Claimed != work.Claimed || a.OpenAsks != work.OpenAsks || a.ClosedLast7Days != work.ClosedLast7Days {
			return fmt.Errorf("%s: by_status=%v claimed=%d open_asks=%d closed_last_7_days=%d, want %v %d %d %d",
				item.ID, a.ByStatus, a.Claimed, a.OpenAsks, a.ClosedLast7Days, work.ByStatus, work.Claimed, work.OpenAsks, work.ClosedLast7Days)
		}
	}
	return nil
}

// WriteTargets are the issues, projects and priority the tests of the priorities read write on,
// each picked by its role in the fixture's graph rather than by a name of its rows, so one table of
// writes runs on the small fixture, the corpus and a copy alike. Paired writes share a target, so
// the second reverses the first. Every issue is open and of a public project.
type WriteTargets struct {
	// Unplaced is an issue in flight that advances no live priority and has no child: a parent
	// set moves it under Member, and a parent cleared moves it back.
	Unplaced string
	// Member is an open, unclaimed member issue in progress, of the fewest descendants: the
	// status, close, reopen, claim, release, ask and comment writes are made on it.
	Member string
	// Moving is a member subtree of Priority, and NewParent the issue it moves under, which
	// carries a live priority Moving does not, so the move changes membership without a cycle or
	// a chain past refs.IssueDepthCap.
	Moving, NewParent string
	// Subtree is the largest subtree that advances no live priority: an advance states Priority
	// on it and a retract takes it back.
	Subtree string
	// Project is Member's project, which the creates write in.
	Project string
	// ProjectMove is a member issue other than Member, and OtherProject a public project where
	// its number is free: the move to another project, made in SQL since no route makes one.
	ProjectMove, OtherProject string
	// Priority is the live priority of the most members.
	Priority string
	// ChainRoot is the root of the longest chain that does not state every live priority, and
	// ChainDepth its links; ChainAdvances are its own live priorities and one more, which a
	// relation stated at the root spreads down the whole chain.
	ChainRoot     string
	ChainDepth    int
	ChainAdvances []string
}

// PickWriteTargets finds the write targets in raw and members, the rows ExpectedMembers computes
// from raw, among the public projects q reads (public.projects). It stops t naming each role the
// fixture holds no issue for.
func PickWriteTargets(t testing.TB, q store.Queryer, raw RawRows, members []Member) WriteTargets {
	t.Helper()
	rows, err := q.Query(t.Context(), `select key from public.projects where visibility = 'public' order by key collate "C"`)
	if err != nil {
		t.Fatalf("read the fixture's public projects: %v", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the fixture's public projects: %v", err)
	}
	public := make(map[string]bool, len(projects))
	for _, key := range projects {
		public[key] = true
	}
	keys := slices.Sorted(maps.Keys(raw.Issues))
	liveByIssue := make(map[string]map[string]bool)
	membersByPriority := make(map[string]int)
	for _, member := range members {
		if raw.PriorityStates[member.PriorityID] != prioritystore.StateLive {
			continue
		}
		if liveByIssue[member.IssueKey] == nil {
			liveByIssue[member.IssueKey] = make(map[string]bool)
		}
		liveByIssue[member.IssueKey][member.PriorityID] = true
		membersByPriority[member.PriorityID]++
	}
	var liveIDs []string
	for id, state := range raw.PriorityStates {
		if state == prioritystore.StateLive {
			liveIDs = append(liveIDs, id)
		}
	}
	slices.Sort(liveIDs)
	var target WriteTargets
	for _, id := range liveIDs {
		if membersByPriority[id] > membersByPriority[target.Priority] {
			target.Priority = id
		}
	}
	// Walk from each issue to its root once to count descendants and measure each subtree.
	depth, height, descendants := map[string]int{}, map[string]int{}, map[string]int{}
	numbers := make(map[string]map[int]bool)
	for _, key := range keys {
		issue := raw.Issues[key]
		if numbers[issue.Project] == nil {
			numbers[issue.Project] = make(map[int]bool)
		}
		numbers[issue.Project][issue.Number] = true
		for above, n := issue, 0; ; n++ {
			if n > refs.IssueDepthCap {
				t.Fatalf("%s has a chain longer than %d links", key, refs.IssueDepthCap)
			}
			if n > 0 {
				descendants[above.Key]++
				height[above.Key] = max(height[above.Key], n)
			}
			if above.Parent == nil {
				depth[key] = n
				if public[above.Project] && above.ClosedAt == nil && len(liveByIssue[above.Key]) < len(liveIDs) && n > target.ChainDepth {
					target.ChainRoot, target.ChainDepth = above.Key, n
				}
				break
			}
			var found bool
			above, found = raw.Issues[*above.Parent]
			if !found {
				t.Fatalf("%s has a parent missing from the fixture", key)
			}
		}
	}
	// Membership on the root is all own; keep those relations and name one more live priority.
	for _, id := range liveIDs {
		if _, held := liveByIssue[target.ChainRoot][id]; held {
			target.ChainAdvances = append(target.ChainAdvances, id)
		}
	}
	for _, id := range liveIDs {
		if _, held := liveByIssue[target.ChainRoot][id]; !held {
			target.ChainAdvances = append(target.ChainAdvances, id)
			break
		}
	}
	// Root or child, the same public member can exercise changes to its copied facts.
	for _, key := range keys {
		i := raw.Issues[key]
		if public[i.Project] && len(liveByIssue[key]) > 0 && i.Status == "in_progress" && i.ClosedAt == nil && i.ClaimedBy == nil && depth[key] < refs.IssueDepthCap &&
			(target.Member == "" || descendants[key] < descendants[target.Member]) {
			target.Member, target.Project = key, i.Project
		}
	}
	for _, key := range keys {
		i := raw.Issues[key]
		if !public[i.Project] || i.ClosedAt != nil {
			continue
		}
		if len(liveByIssue[key]) == 0 && key != target.ChainRoot {
			if target.Unplaced == "" && descendants[key] == 0 && slices.Contains(model.IssueStatusesInFlight, i.Status) {
				target.Unplaced = key
			}
			if descendants[key] > descendants[target.Subtree] {
				target.Subtree = key
			}
		}
		if target.ProjectMove == "" && key != target.Member && len(liveByIssue[key]) > 0 {
			for _, other := range projects {
				if other != i.Project && other != target.Project && !numbers[other][i.Number] {
					target.ProjectMove, target.OtherProject = key, other
					break
				}
			}
		}
	}
	// The parent set first adds a leaf under Member. Include that link in each affected height.
	for above, n := raw.Issues[target.Member], 1; above.Key != ""; n++ {
		height[above.Key] = max(height[above.Key], n)
		if above.Parent == nil {
			break
		}
		above = raw.Issues[*above.Parent]
	}
	// Prefer the largest eligible subtree of the largest live priority. A target below it
	// is a cycle, and a target that carries no different priority would not test a move.
	for _, key := range keys {
		issue := raw.Issues[key]
		if !public[issue.Project] || issue.ClosedAt != nil || key == target.ChainRoot || descendants[key] <= descendants[target.Moving] {
			continue
		}
		if _, member := liveByIssue[key][target.Priority]; !member {
			continue
		}
		for _, below := range keys {
			if below == key || !public[raw.Issues[below].Project] || depth[below]+1+height[key] > refs.IssueDepthCap {
				continue
			}
			var different bool
			for id := range liveByIssue[below] {
				if _, held := liveByIssue[key][id]; !held {
					different = true
					break
				}
			}
			if !different {
				continue
			}
			cycle := false
			for p := raw.Issues[below].Parent; p != nil; p = raw.Issues[*p].Parent {
				if *p == key {
					cycle = true
					break
				}
			}
			if !cycle {
				target.Moving, target.NewParent = key, below
				break
			}
		}
	}
	for _, role := range []struct{ name, key string }{
		{"unplaced in-flight leaf", target.Unplaced}, {"open unclaimed member in progress", target.Member},
		{"movable member subtree", target.Moving}, {"unplaced subtree", target.Subtree},
		{"member with a free number in another project", target.ProjectMove}, {"populated live priority", target.Priority},
		{"chain root with an unstated live priority", target.ChainRoot},
	} {
		if role.key == "" {
			t.Fatalf("fixture has no %s", role.name)
		}
	}
	return target
}

// AppendLeavingThePairBehind appends an event to issue through q in SQL, as a process of the
// release before store migration 20261125143901 appends one during a roll or after a rollback, and
// answers how many rows of priority_members of issue it leaves with their newest-event pair behind
// their last_seq. The event is a comment by the issue's creator with the next seq, and the
// statement advances issues.last_seq alone: the issue's newest-event pair (last_event_at,
// last_event_at_seq), and the pair issues_priority_members_pair (20261206010101) copies onto its
// rows of priority_members, still name the event before, while each row's last_seq names the new
// one. The event takes the clock's time at the append, later than every event written before it,
// so it is the newest under each priority the issue advances, and a read dates those priorities
// only by probing it. It stops t where no row of issue is left with its pair behind, since a read
// would then probe nothing; what names the database, for the messages. Its insert is the one of this
// package that api's TestOnlyTheBrokerInsertsEvents counts (fixtureEventInserts).
func AppendLeavingThePairBehind(t testing.TB, q store.Queryer, issue, what string) int {
	t.Helper()
	ctx := t.Context()
	var seq int
	if err := q.QueryRow(ctx, `
		with appended as (
			insert into events (issue_key, seq, type, actor, payload, notify, published_at, created_at)
			select i.key, i.last_seq + 1, 'comment.created', i.created_by, '{}'::jsonb, false, clock_timestamp(), clock_timestamp()
			from issues i
			where i.key = $1
			returning issue_key, seq
		)
		update issues i set last_seq = appended.seq
		from appended
		where i.key = appended.issue_key
		returning i.last_seq`, issue).Scan(&seq); err != nil {
		t.Fatalf("append an event to %s in %s that leaves its newest-event pair behind: %v", issue, what, err)
	}
	var behind int
	if err := q.QueryRow(ctx, `select count(*) from priority_members
		where issue_key = $1 and last_seq > 0 and last_event_at_seq is distinct from last_seq`, issue).Scan(&behind); err != nil {
		t.Fatalf("count the rows of %s in %s whose newest-event pair is behind their last_seq: %v", issue, what, err)
	}
	if behind == 0 {
		t.Fatalf("no row of priority_members of %s in %s holds its newest-event pair behind its last_seq after the append of seq %d, so a read probes no event", issue, what, seq)
	}
	return behind
}
