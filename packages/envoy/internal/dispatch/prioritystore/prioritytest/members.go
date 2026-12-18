// Package prioritytest computes in Go, from the base tables alone, what each row of
// priority_members holds: the membership of every issue in every priority it advances, the
// values the row copies from its member issue (store migrations 20261206010100 and
// 20261206095642), and the projects of the issue's chain to that priority (20261218171509); and,
// from those rows, what the priorities read counts (ExpectedWork, work.go) and the issues its
// tests write on (PickWriteTargets), with an event appended in SQL that leaves the issue's
// newest-event pair behind (AppendLeavingThePairBehind). The
// tests of the projection and of the priorities read hold the table and the read's counts to it,
// so their expected rows share no SQL with the triggers that write the table or with the census
// that compares it to the walk (graphcensus.CensusPriorityMembers), and a test of one binary and a
// test of two builds hold the read to one count.
package prioritytest

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Issue is one row of issues as the checks read it: what the climb follows (Parent) and what a
// row of priority_members copies from its member issue. ClaimedBy is the claim's actor as its
// JSON text, nil for an issue no one holds.
type Issue struct {
	Key, Project, Status string
	Parent               *string
	Number               int
	ClosedAt             *time.Time
	ClaimedBy            *string
	LastSeq              int64
	LastEventAt          *time.Time
	LastEventAtSeq       *int64
	Rank                 string
	CreatedAt            time.Time
}

// RawRows are the base tables the checks read, before any of them is walked: every issue by key,
// every priority's state by id, the open asks on each issue, and every `advances` tuple of the
// relation's log, of which ExpectedMembers takes the newest of each pair.
type RawRows struct {
	Issues         map[string]Issue
	PriorityStates map[string]string
	OpenAsks       map[string]int
	advances       []advanceTuple
}

// advanceTuple is one assertion or retraction of the `advances` log.
type advanceTuple struct {
	issue, priority string
	seq             int64
	asserted        bool
}

// ReadRawRows reads the base tables through q, each table named with its schema. It reads no row
// of priority_members, and it leaves the choice of each pair's newest tuple and the climb of the
// parent chain to ExpectedMembers.
func ReadRawRows(t testing.TB, q store.Queryer) RawRows {
	t.Helper()
	raw := RawRows{
		Issues:         make(map[string]Issue),
		PriorityStates: make(map[string]string),
		OpenAsks:       make(map[string]int),
	}
	var issue Issue
	eachRow(t, q, "issues", `
		select key, project_key, status, parent_key, number, closed_at, claimed_by::text,
		       last_seq::bigint, last_event_at, last_event_at_seq, rank, created_at
		from public.issues`,
		[]any{&issue.Key, &issue.Project, &issue.Status, &issue.Parent, &issue.Number, &issue.ClosedAt, &issue.ClaimedBy,
			&issue.LastSeq, &issue.LastEventAt, &issue.LastEventAtSeq, &issue.Rank, &issue.CreatedAt}, func() {
			raw.Issues[issue.Key] = issue
		})
	var id, state string
	eachRow(t, q, "priority nodes", `select id, state from public.priority_nodes where kind = '`+prioritystore.KindPriority+`'`,
		[]any{&id, &state}, func() {
			raw.PriorityStates[id] = state
		})
	var tuple advanceTuple
	eachRow(t, q, "advances tuples", `
		select from_id, to_id, seq, asserted from public.priority_tuples
		where from_kind = '`+prioritystore.KindIssue+`' and kind = '`+prioritystore.RelationAdvances+`'
		  and to_kind = '`+prioritystore.KindPriority+`'`,
		[]any{&tuple.issue, &tuple.priority, &tuple.seq, &tuple.asserted}, func() {
			raw.advances = append(raw.advances, tuple)
		})
	var askIssue *string
	eachRow(t, q, "open asks", `select issue_key from public.asks where state = 'open'`, []any{&askIssue}, func() {
		if askIssue != nil {
			raw.OpenAsks[*askIssue]++
		}
	})
	return raw
}

// eachRow scans each row query answers into scans and then calls keep, and stops t naming the
// table name on a failed read.
func eachRow(t testing.TB, q store.Queryer, name, query string, scans []any, keep func()) {
	t.Helper()
	rows, err := q.Query(t.Context(), query)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	if _, err := pgx.ForEachRow(rows, scans, func() error {
		keep()
		return nil
	}); err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
}

// Member is one row of priority_members, as ExpectedMembers computes it or as the table stores
// it: the pair, whether the member issue states the priority itself (Own) and whether an issue
// 1 to refs.IssueDepthCap links above it does (Inherited), the nine values of the member issue
// the row copies (Claimed is whether claimed_by is not null), and ChainProjects.
type Member struct {
	PriorityID, IssueKey string
	Own, Inherited       bool
	ProjectKey, Status   string
	ClosedAt             *time.Time
	Claimed              bool
	LastSeq              int64
	LastEventAt          *time.Time
	LastEventAtSeq       *int64
	Rank                 string
	CreatedAt            time.Time
	// ChainProjects are the projects of the issues from the nearest issue at or above the member
	// issue that states the priority down to the member issue, each once, in byte order: the
	// member issue's own project alone where it states the priority itself.
	ChainProjects []string
}

// String is the row as a failure prints it, a time in UTC.
func (m Member) String() string {
	return fmt.Sprintf("priority=%s issue=%s own=%t inherited=%t project=%s status=%s closed_at=%s claimed=%t last_seq=%d last_event_at=%s last_event_at_seq=%s rank=%s created_at=%s chain_projects=%s",
		m.PriorityID, m.IssueKey, m.Own, m.Inherited, m.ProjectKey, m.Status, timeText(m.ClosedAt), m.Claimed, m.LastSeq,
		timeText(m.LastEventAt), pointerText(m.LastEventAtSeq), m.Rank, timeText(&m.CreatedAt), chainText(m.ChainProjects))
}

// ExpectedMembers is every row priority_members holds over raw: it takes the newest tuple of each
// (issue, priority) pair of the `advances` log, and climbs from each issue up its parent chain,
// at most refs.IssueDepthCap links, as far as a parent the issues hold. Each priority an issue of
// the climb states, its newest tuple asserted, gives the member issue one row: Own where the
// member issue states it, Inherited where an issue above it does, both where a cycle brings the
// climb back to it, and the chain of the nearest issue that states it. A priority that has gone
// keeps its rows, as the table keeps them.
func ExpectedMembers(raw RawRows) []Member {
	type pair struct{ issue, priority string }
	newest := make(map[pair]advanceTuple)
	for _, tuple := range raw.advances {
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

	var members []Member
	for key, issue := range raw.Issues {
		positions := map[string]int{}
		projects := make([]string, 0, refs.IssueDepthCap+1)
		ancestor := issue
		for depth := 0; depth <= refs.IssueDepthCap; depth++ {
			projects = append(projects, ancestor.Project)
			for _, id := range stated[ancestor.Key] {
				if at, found := positions[id]; found {
					members[at].Inherited = true
					continue
				}
				chain := slices.Clone(projects)
				slices.Sort(chain)
				positions[id] = len(members)
				members = append(members, Member{
					PriorityID: id, IssueKey: key, Own: depth == 0, Inherited: depth > 0,
					ProjectKey: issue.Project, Status: issue.Status, ClosedAt: issue.ClosedAt, Claimed: issue.ClaimedBy != nil,
					LastSeq: issue.LastSeq, LastEventAt: issue.LastEventAt, LastEventAtSeq: issue.LastEventAtSeq,
					Rank: issue.Rank, CreatedAt: issue.CreatedAt,
					ChainProjects: slices.Compact(chain),
				})
			}
			if ancestor.Parent == nil {
				break
			}
			parent, found := raw.Issues[*ancestor.Parent]
			if !found {
				break
			}
			ancestor = parent
		}
	}
	sortMembers(members)
	return members
}

// sortMembers orders rows by (priority_id, issue_key), as the census orders them.
func sortMembers(members []Member) {
	slices.SortFunc(members, func(a, b Member) int {
		return cmp.Or(cmp.Compare(a.PriorityID, b.PriorityID), cmp.Compare(a.IssueKey, b.IssueKey))
	})
}

// CheckStoredMembers holds priority_members, read through q, to ExpectedMembers over the base
// tables q reads (CheckMembers).
func CheckStoredMembers(t testing.TB, q store.Queryer) {
	t.Helper()
	CheckMembers(t, q, ExpectedMembers(ReadRawRows(t, q)))
}

// reportedMembers is how many differing rows CheckMembers names before it counts the rest.
const reportedMembers = 10

// CheckMembers holds every row of public.priority_members, read through q, to expected: each
// expected row stored with the same values, and no stored row beside them. A value the table
// holds null, as a row written before the fills of its values and its chain does, is a
// difference. It fails t with Errorf, naming each row stored and not expected, expected and not
// stored, or stored with other values, up to reportedMembers of them, so the caller's other checks
// still run.
func CheckMembers(t testing.TB, q store.Queryer, expected []Member) {
	t.Helper()
	rows, err := q.Query(t.Context(), `
		select priority_id, issue_key, own, inherited, project_key, status, closed_at, claimed,
		       last_seq::bigint, last_event_at, last_event_at_seq, rank, created_at, chain_projects
		from public.priority_members`)
	if err != nil {
		t.Errorf("read priority_members: %v", err)
		return
	}
	stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedMember, error) {
		var m storedMember
		err := row.Scan(&m.priorityID, &m.issueKey, &m.own, &m.inherited, &m.projectKey, &m.status, &m.closedAt, &m.claimed,
			&m.lastSeq, &m.lastEventAt, &m.lastEventAtSeq, &m.rank, &m.createdAt, &m.chainProjects)
		return m, err
	})
	if err != nil {
		t.Errorf("read priority_members: %v", err)
		return
	}
	type pair struct{ priority, issue string }
	storedRows := make(map[pair]string, len(stored))
	for _, m := range stored {
		storedRows[pair{m.priorityID, m.issueKey}] = m.String()
	}
	var faults []string
	for _, want := range expected {
		key := pair{want.PriorityID, want.IssueKey}
		got, found := storedRows[key]
		delete(storedRows, key)
		switch {
		case !found:
			faults = append(faults, "priority_members lacks the row ("+want.String()+")")
		case got != want.String():
			faults = append(faults, "priority_members stores ("+got+"), want ("+want.String()+")")
		}
	}
	extra := make([]string, 0, len(storedRows))
	for _, got := range storedRows {
		extra = append(extra, "priority_members stores ("+got+"), which no issue's climb gives")
	}
	slices.Sort(extra)
	faults = append(faults, extra...)
	if len(faults) == 0 {
		return
	}
	shown := faults[:min(len(faults), reportedMembers)]
	t.Errorf("priority_members holds %d rows, the base tables give %d, and %d rows differ:\n%s",
		len(stored), len(expected), len(faults), strings.Join(shown, "\n"))
}

// storedMember is one row of priority_members as the table stores it, each value the table may
// hold null a pointer, and the chain nil where it is null.
type storedMember struct {
	priorityID, issueKey string
	own, inherited       bool
	projectKey, status   *string
	closedAt             *time.Time
	claimed              *bool
	lastSeq              *int64
	lastEventAt          *time.Time
	lastEventAtSeq       *int64
	rank                 *string
	createdAt            *time.Time
	chainProjects        []string
}

// String is the row in Member.String's form, null for each value the table holds null.
func (m storedMember) String() string {
	return fmt.Sprintf("priority=%s issue=%s own=%t inherited=%t project=%s status=%s closed_at=%s claimed=%s last_seq=%s last_event_at=%s last_event_at_seq=%s rank=%s created_at=%s chain_projects=%s",
		m.priorityID, m.issueKey, m.own, m.inherited, pointerText(m.projectKey), pointerText(m.status), timeText(m.closedAt),
		pointerText(m.claimed), pointerText(m.lastSeq), timeText(m.lastEventAt), pointerText(m.lastEventAtSeq),
		pointerText(m.rank), timeText(m.createdAt), chainText(m.chainProjects))
}

// pointerText is what p points to, and null for nil.
func pointerText[T any](p *T) string {
	if p == nil {
		return "null"
	}
	return fmt.Sprint(*p)
}

// timeText is at in UTC, so one instant read in two time zones prints one text, and null for nil.
func timeText(at *time.Time) string {
	if at == nil {
		return "null"
	}
	return at.UTC().Format(time.RFC3339Nano)
}

// chainText is a chain as {A,B}, and null for a chain the table holds null.
func chainText(chain []string) string {
	if chain == nil {
		return "null"
	}
	return "{" + strings.Join(chain, ",") + "}"
}
