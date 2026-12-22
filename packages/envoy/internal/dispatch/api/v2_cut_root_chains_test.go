package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The readers of TestEachReaderResolvesPriorityAndAdvancesByItsCutChain, one of each class the
// stored texts tell apart: cutChainWholeReader, a full member, sees every project;
// cutChainSeenReader, a restricted member on the access lists of SEEN and SIDE alone, may read
// fewer numbered issues than it may not (v2ReaderCutsFromSeen); cutChainHiddenReader, a restricted
// member on every access list but that of HIDE, the project of fewest issues, hides fewer numbered
// issues than it reads (v2ReaderCutsFromHidden).
const (
	cutChainWholeReader  = "cut-chain-whole-reader@example.com"
	cutChainSeenReader   = "cut-chain-seen-reader@example.com"
	cutChainHiddenReader = "cut-chain-hidden-reader@example.com"
)

// The two live priorities the issues of cutChains state `advances` for.
const (
	cutChainA = "cut-chain-a"
	cutChainB = "cut-chain-b"
)

// cutChainPadding is how many issues of WIDE stand outside every chain: with them WIDE numbers
// more issues than SEEN and SIDE together, so cutChainSeenReader hides more than it reads.
const cutChainPadding = 40

// cutChainPageSize is the limit each read pages its answer by, small enough that most answers take
// several pages.
const cutChainPageSize = 7

// cutChainIssue is one issue of cutChains: its key, which names its project, its parent ("" for a
// root), its own priority (nil for none) and the priorities it states `advances` for itself.
type cutChainIssue struct {
	key, parent string
	priority    *int16
	advances    []string
}

// cutChains are the trees of the test, each one shape the cut rule must get right, its issues in
// SEEN and SIDE, which every reader reads, WIDE, which cutChainSeenReader alone may not read, and
// HIDE, which neither restricted reader may read. A cut root is an issue a reader may read whose
// parent it may not.
var cutChains = []struct {
	name   string
	issues []cutChainIssue
}{
	{"a hidden issue at three depths of one chain, each above a cut root", []cutChainIssue{
		{"SEEN-1", "", new(int16(1)), []string{cutChainA}},
		{"HIDE-1", "SEEN-1", nil, nil},
		{"SEEN-2", "HIDE-1", nil, nil},
		{"HIDE-2", "SEEN-2", new(int16(3)), []string{cutChainB}},
		{"SIDE-1", "HIDE-2", nil, nil},
		{"SIDE-2", "SIDE-1", new(int16(2)), []string{cutChainB}},
		{"HIDE-3", "SIDE-2", nil, nil},
		{"SEEN-3", "HIDE-3", nil, nil},
		{"SEEN-4", "SEEN-3", nil, nil},
	}},
	{"two cut roots on one chain, the upper with values of its own that the lower's hidden parent carries", []cutChainIssue{
		{"SIDE-3", "", new(int16(2)), []string{cutChainB}},
		{"HIDE-4", "SIDE-3", nil, nil},
		{"SEEN-5", "HIDE-4", new(int16(1)), []string{cutChainA}},
		{"SEEN-6", "SEEN-5", nil, nil},
		{"HIDE-5", "SEEN-6", nil, nil},
		{"SIDE-4", "HIDE-5", nil, nil},
		{"SIDE-5", "SIDE-4", nil, nil},
	}},
	{"a cut root with a priority of its own under a hidden parent of another level", []cutChainIssue{
		{"SEEN-7", "", new(int16(0)), nil},
		{"HIDE-6", "SEEN-7", new(int16(3)), []string{cutChainB}},
		{"SEEN-8", "HIDE-6", new(int16(2)), nil},
		{"SEEN-9", "SEEN-8", nil, nil},
		{"SIDE-6", "SEEN-8", nil, nil},
	}},
	{"a cut root that states a priority its hidden parent states too", []cutChainIssue{
		{"SIDE-7", "", new(int16(1)), []string{cutChainA}},
		{"HIDE-7", "SIDE-7", nil, []string{cutChainA, cutChainB}},
		{"SIDE-8", "HIDE-7", nil, []string{cutChainA}},
		{"SIDE-9", "SIDE-8", nil, nil},
		{"SEEN-10", "SIDE-9", nil, nil},
	}},
	{"an issue with values of its own below a cut root with none", []cutChainIssue{
		{"SEEN-11", "", new(int16(0)), []string{cutChainB}},
		{"HIDE-8", "SEEN-11", new(int16(1)), []string{cutChainA}},
		{"SEEN-12", "HIDE-8", nil, nil},
		{"SEEN-13", "SEEN-12", new(int16(3)), []string{cutChainA}},
		{"SEEN-14", "SEEN-13", nil, nil},
		{"SIDE-10", "SEEN-14", nil, nil},
	}},
	{"parents across a project one restricted reader may read and the other may not", []cutChainIssue{
		{"SEEN-15", "", new(int16(2)), []string{cutChainA}},
		{"WIDE-1", "SEEN-15", nil, nil},
		{"SIDE-11", "WIDE-1", nil, nil},
		{"SIDE-12", "SIDE-11", new(int16(0)), nil},
		{"SEEN-16", "SIDE-12", nil, nil},
		{"WIDE-2", "SEEN-16", nil, []string{cutChainB}},
		{"SEEN-17", "WIDE-2", nil, nil},
	}},
	{"a cut root of one restricted reader below a cut root of the other", []cutChainIssue{
		{"HIDE-9", "", new(int16(1)), []string{cutChainB}},
		{"WIDE-3", "HIDE-9", nil, nil},
		{"SEEN-18", "WIDE-3", nil, nil},
		{"WIDE-4", "WIDE-3", new(int16(2)), []string{cutChainA}},
		{"SEEN-19", "WIDE-4", nil, nil},
		{"SEEN-20", "SEEN-19", new(int16(3)), nil},
	}},
	{"a cut root under a hidden root that resolves no priority", []cutChainIssue{
		{"HIDE-10", "", nil, []string{cutChainB}},
		{"SEEN-21", "HIDE-10", nil, nil},
		{"SIDE-13", "SEEN-21", nil, []string{cutChainA}},
		{"SEEN-22", "SIDE-13", new(int16(1)), nil},
	}},
}

// cutChainProjects are the projects of the test, in the order it makes them.
var cutChainProjects = []string{"SEEN", "SIDE", "HIDE", "WIDE"}

// cutChainReader is one reader of the test: its login, the class of the stored texts it falls in,
// and which issues it may read.
type cutChainReader struct {
	name, login, class string
	sees               func(storedIssueMeta) bool
}

// cutChainRead is one filter the test reads: a priority read keeps the issues that resolve to one
// of levels, or to none where none is set; an advances read (advances, an id or none) keeps those
// oracleMatchesAdvances keeps, own=true's where own is set.
type cutChainRead struct {
	query    string
	levels   []int16
	none     bool
	advances string
	own      bool
}

// keeps reports whether read keeps the issue key as a reader whom sees describes reads it.
func (read cutChainRead) keeps(issues map[string]storedIssueMeta, stated map[string][]string, key string, sees func(storedIssueMeta) bool) bool {
	if read.advances == "" {
		priority, _ := oracleReadablePriority(issues, key, sees)
		if priority == nil {
			return read.none
		}
		return slices.Contains(read.levels, *priority)
	}
	own, inherited := oracleReadableAdvances(issues, stated, key, sees)
	return oracleMatchesAdvances(read.advances, read.own, own, inherited)
}

// cutChainAnswer is what one issue answers a reader that priority= and advances= read: the
// priority it resolves to and the issue it comes from ("" for its own or none), the priorities it
// advances, own or inherited, and those it originates, its own that no issue above it carries.
type cutChainAnswer struct {
	priority, source, advances, originates string
}

// The conditions a stored row of issue_resolved puts an issue in for a restricted reader who may
// read it, each of which the stored texts keep the issue on by a test of its own: a priority of
// its own, no priority at all, a priority from an issue above it that the reader reaches through
// issues it may read, and one from beyond a cut, which the reader reads as none.
const (
	cutChainOwnPriority     = "a priority of its own"
	cutChainNoPriority      = "no priority at all"
	cutChainReachedPriority = "a priority from an issue above that the reader reaches"
	cutChainCutPriority     = "a priority from an issue above beyond a cut"
)

// cutChainConditions are the four conditions, in the order the test names them.
var cutChainConditions = []string{cutChainOwnPriority, cutChainNoPriority, cutChainReachedPriority, cutChainCutPriority}

// cutChainCondition is the condition stored, an issue's stored row, puts it in for a reader who
// resolves its priority to resolved (cutChainLevel's spelling).
func cutChainCondition(stored cutChainAnswer, resolved string) string {
	switch {
	case stored.source == "" && stored.priority != "none":
		return cutChainOwnPriority
	case stored.source == "":
		return cutChainNoPriority
	case resolved != "none":
		return cutChainReachedPriority
	}
	return cutChainCutPriority
}

// Each reader's priority= and advances= answers, on GET /api/v2/issues and on GET
// /api/v2/projects/SEEN/issues, are what its cut chain resolves (oracleReadablePriority,
// oracleReadableAdvances): its view of a parent chain ends at the first issue it may not read, so
// a priority or an advances entry carried from at or above that issue reads as none, while what an
// issue it may read below that one states stays. The readers are one of each class the stored
// texts tell apart (cutChainWholeReader and the two below it), and each tree of cutChains is a
// shape a descent from a cut root must get right. Before it reads, the test holds the stored rows
// of priority_members and issue_resolved to what the whole chain resolves, so the triggers wrote
// them as production's writes do, and holds each tree to changing what some restricted reader
// reads against those rows, so no tree stops deciding anything.
//
// Each read, each level, none, the four levels, every level with none, advances= of each priority
// and of none, and own=true beside each priority, pages through its whole answer: with the fills
// of priority_members and issue_resolved recorded not done, when the server sends the walking
// texts, and recorded done, when it sends the stored texts, each priority= read once on each side
// of the stored rows (prioritySideDrops); each page is held to the texts of its phase and side.
// For each restricted reader the fixture holds issues it may read in each condition its stored
// row of issue_resolved can put it in (cutChainConditions), and the stored texts answer each such
// issue on the read of its stored level and on priority=none as the oracle does.
// A stored text whose descent from a cut root steps into a child with a priority of its own
// answers SEEN-14 to priority=none for a restricted reader, where it resolves SEEN-13's level.
func TestEachReaderResolvesPriorityAndAdvancesByItsCutChain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	writeCutChains(t, database)

	var everyProjectButHide []string
	if err := database.Pool.QueryRow(ctx, `select array_agg(key order by key) from projects where key <> 'HIDE'`).Scan(&everyProjectButHide); err != nil {
		t.Fatalf("read every project but HIDE: %v", err)
	}
	readers := []cutChainReader{
		{"the reader who sees every project", cutChainWholeReader, v2ReaderSeesEveryProject, func(storedIssueMeta) bool { return true }},
		{"the reader of SEEN and SIDE", cutChainSeenReader, v2ReaderCutsFromSeen, func(m storedIssueMeta) bool { return m.Project == "SEEN" || m.Project == "SIDE" }},
		{"the reader of every project but HIDE", cutChainHiddenReader, v2ReaderCutsFromHidden, func(m storedIssueMeta) bool { return m.Project != "HIDE" }},
	}
	restrictedSees := map[string][]string{cutChainSeenReader: {"SEEN", "SIDE"}, cutChainHiddenReader: everyProjectButHide}
	for _, reader := range readers {
		viewer, err := access.Resolve(ctx, database.Pool, model.Actor{Kind: "user", ID: reader.login, Credential: personCredential, Proven: true})
		if err != nil {
			t.Fatalf("resolve %s: %v", reader.login, err)
		}
		var holds bool
		if err := database.Pool.QueryRow(ctx, `select `+strings.ReplaceAll(reader.class, "$19", "$1"), access.VisibilityArgument(viewer)).Scan(&holds); err != nil || !holds {
			t.Fatalf("%s, who sees %v, reads as the class the test reads it by: %t (%v), want true", reader.name, viewer.Sees, holds, err)
		}
		if want, restricted := restrictedSees[reader.login]; restricted && !slices.Equal(slices.Sorted(slices.Values(viewer.Sees)), want) {
			t.Fatalf("%s sees %v, want %v", reader.name, viewer.Sees, want)
		}
	}

	issues := loadStoredIssues(t, database)
	stated := loadIssueAdvances(t, database)
	stored := loadCutChainStored(t, database)
	everything := func(storedIssueMeta) bool { return true }
	for _, key := range slices.Sorted(maps.Keys(issues)) {
		if want := cutChainOracle(issues, stated, key, everything); stored[key] != want {
			t.Errorf("the stored rows of %s answer %+v, the whole chain %+v", key, stored[key], want)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	for _, chain := range cutChains {
		decides := false
		for _, reader := range readers[1:] {
			for _, issue := range chain.issues {
				if reader.sees(issues[issue.key]) && cutChainOracle(issues, stated, issue.key, reader.sees) != stored[issue.key] {
					decides = true
				}
			}
		}
		if !decides {
			t.Errorf("each restricted reader reads every issue of %q as the stored rows answer it, so the tree decides nothing", chain.name)
		}
	}
	resolvedBy := func(reader cutChainReader, key string) string {
		priority, _ := oracleReadablePriority(issues, key, reader.sees)
		return cutChainLevel(priority)
	}
	for _, reader := range readers[1:] {
		held := map[string]int{}
		for key, m := range issues {
			if reader.sees(m) {
				held[cutChainCondition(stored[key], resolvedBy(reader, key))]++
			}
		}
		for _, condition := range cutChainConditions {
			if held[condition] == 0 {
				t.Errorf("%s may read no issue whose stored row holds %s, so no read tests the stored texts' answer to it", reader.name, condition)
			}
		}
	}

	reads := []cutChainRead{}
	for level := range int16(4) {
		reads = append(reads, cutChainRead{query: "priority=" + strconv.Itoa(int(level)), levels: []int16{level}})
	}
	reads = append(reads,
		cutChainRead{query: "priority=none", none: true},
		cutChainRead{query: "priority=0&priority=1&priority=2&priority=3", levels: []int16{0, 1, 2, 3}},
		cutChainRead{query: "priority=0&priority=1&priority=2&priority=3&priority=none", levels: []int16{0, 1, 2, 3}, none: true},
		cutChainRead{query: "advances=none", advances: "none"},
	)
	for _, id := range []string{cutChainA, cutChainB} {
		reads = append(reads,
			cutChainRead{query: "advances=" + id, advances: id},
			cutChainRead{query: "advances=" + id + "&own=true", advances: id, own: true},
		)
	}
	routes := []struct {
		path string
		keep func(storedIssueMeta) bool
	}{
		{"/api/v2/issues", func(storedIssueMeta) bool { return true }},
		{"/api/v2/projects/SEEN/issues", func(m storedIssueMeta) bool { return m.Project == "SEEN" }},
	}
	names := v2TextNames()
	for _, phase := range []struct {
		name   string
		filled bool
	}{{"with the fills recorded not done", false}, {"with the fills recorded done", true}} {
		t.Run(phase.name, func(t *testing.T) {
			recordV2ChainFills(t, database, phase.filled)
			trace := &speedTrace{}
			handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database, tracer: trace, identity: headerIdentity(database)})
			answered := map[string][]string{}
			for _, reader := range readers {
				for _, route := range routes {
					for _, read := range reads {
						target := route.path + "?" + read.query
						want := []string{}
						for _, key := range slices.Sorted(maps.Keys(issues)) {
							if m := issues[key]; reader.sees(m) && route.keep(m) && read.keeps(issues, stated, key, reader.sees) {
								want = append(want, key)
							}
						}
						if len(want) == 0 {
							t.Fatalf("%s as %s answers no issue by the oracle, so it proves nothing", target, reader.name)
						}
						sides := []prioritySide{prioritySideOfStatistics}
						if phase.filled && read.advances == "" {
							sides = []prioritySide{prioritySideKeep, prioritySideDrop}
						}
						for _, side := range sides {
							served.prioritySide = side
							got := readCutChainKeys(t, handler, trace, names, reader.login, target, phase.filled, side == prioritySideDrop)
							answered[reader.login+" "+target] = got
							if !slices.Equal(got, want) {
								t.Errorf("%s as %s on side %d answered %d issues, want %d: missing %v, extra %v", target, reader.name, side, len(got), len(want),
									cutChainLess(want, got), cutChainLess(got, want))
							}
						}
						served.prioritySide = prioritySideOfStatistics
					}
				}
			}
			if !phase.filled {
				return
			}
			for _, reader := range readers[1:] {
				for _, key := range slices.Sorted(maps.Keys(issues)) {
					if !reader.sees(issues[key]) {
						continue
					}
					resolved := resolvedBy(reader, key)
					condition := cutChainCondition(stored[key], resolved)
					asked := []string{"none"}
					if stored[key].priority != "none" {
						asked = append(asked, stored[key].priority)
					}
					for _, level := range asked {
						target := "/api/v2/issues?priority=" + level
						if got, want := slices.Contains(answered[reader.login+" "+target], key), resolved == level; got != want {
							t.Errorf("%s as %s answered %s, whose stored row holds %s (%s from %q), %t, want %t",
								target, reader.name, key, condition, stored[key].priority, stored[key].source, got, want)
						}
					}
				}
			}
		})
	}
}

// A stored read of priority= tests each issue against the smaller side of issue_resolved's rows,
// as the planner's statistics of the table give it (prioritySideDrops). On cutChains with WIDE's
// padding at level 2 and issue_resolved analyzed, the four levels keep most rows and read
// priority_drop, none and level 0 keep few and read priority_keys, and every level with none reads
// priority_drop by the request alone. Each read's side is held to the side the counts of the
// table's rows decide, and the test stops where a read keeps between four and six tenths of them,
// a share too near half for its side to matter.
func TestAStoredPriorityReadTestsTheSmallerSideOfTheStoredRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	writeCutChains(t, database)
	seedExec(t, database, "WIDE's padding at level 2", `update issues set priority = 2 where project_key = 'WIDE' and number > 4`)
	recordV2ChainFills(t, database, true)
	seedExec(t, database, "the planner's statistics of issue_resolved", `analyze issue_resolved`)

	reads := []cutChainRead{
		{query: "priority=0&priority=1&priority=2&priority=3", levels: []int16{0, 1, 2, 3}},
		{query: "priority=none", none: true},
		{query: "priority=0", levels: []int16{0}},
		{query: "priority=0&priority=1&priority=2&priority=3&priority=none", levels: []int16{0, 1, 2, 3}, none: true},
	}
	decided := map[bool]bool{}
	wants := make([]bool, len(reads))
	for index, read := range reads {
		var kept, rows int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) filter (where priority = any($1) or ($2 and priority is null)), count(*) from issue_resolved`,
			read.levels, read.none).Scan(&kept, &rows); err != nil {
			t.Fatalf("count the rows %s keeps: %v", read.query, err)
		}
		share := float64(kept) / float64(rows)
		if read.none && len(read.levels) == priorityLevels {
			wants[index] = true
			continue
		}
		if share > 0.4 && share < 0.6 {
			t.Fatalf("%s keeps %d of %d rows, too near half for its side to be decided", read.query, kept, rows)
		}
		wants[index] = share > 0.5
		decided[wants[index]] = true
	}
	if !decided[true] || !decided[false] {
		t.Fatalf("the statistics decide the sides %v alone, so a server that reads one side always passes", decided)
	}
	trace := &speedTrace{}
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, tracer: trace, identity: headerIdentity(database)})
	names := v2TextNames()
	for index, read := range reads {
		readCutChainKeys(t, handler, trace, names, cutChainWholeReader, "/api/v2/issues?"+read.query, true, wants[index])
	}
}

// writeCutChains writes the test's rows on database as the server's writers store them: the
// projects, each numbered past its issues, the three readers and the two restricted ones' access
// lists, the issues of cutChains and WIDE's padding, and the two priorities with each `advances`
// relation an issue states. The triggers of issues and priority_tuples write priority_members and
// issue_resolved from them at each commit.
func writeCutChains(t *testing.T, database *store.Store) {
	t.Helper()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var written []cutChainIssue
	for _, chain := range cutChains {
		written = append(written, chain.issues...)
	}
	for n := range cutChainPadding {
		written = append(written, cutChainIssue{key: fmt.Sprintf("WIDE-%d", 5+n)})
	}
	keys, projects, parents, ranks := make([]string, len(written)), make([]string, len(written)), make([]*string, len(written)), make([]string, len(written))
	numbers, priorities := make([]int, len(written)), make([]*int16, len(written))
	numbered := map[string]int{}
	for index, issue := range written {
		project, number, ok := strings.Cut(issue.key, "-")
		n, err := strconv.Atoi(number)
		if !ok || err != nil {
			t.Fatalf("%s is no key of a project and a number", issue.key)
		}
		keys[index], projects[index], numbers[index], priorities[index], ranks[index] = issue.key, project, n, issue.priority, seededRank(index)
		if issue.parent != "" {
			parents[index] = &issue.parent
		}
		numbered[project] = max(numbered[project], n)
	}
	var projectRows [][]any
	for _, key := range cutChainProjects {
		projectRows = append(projectRows, seededProject(key, numbered[key], at))
	}
	copySeededRows(t, database, "projects", seededProjectColumns, projectRows)
	seedExec(t, database, "the three readers", `insert into people (email, member_kind) values ($1, 'full'), ($2, 'restricted'), ($3, 'restricted')`,
		cutChainWholeReader, cutChainSeenReader, cutChainHiddenReader)
	seedExec(t, database, "the restricted readers' access lists", `
		insert into project_access (project_key, principal_kind, principal, added_by)
		select p.key, 'person', r.login, jsonb_build_object('kind', 'user', 'id', 'alice')
		from projects p
		join (values ($1::text), ($2::text)) r (login)
		  on (r.login = $1 and p.key in ('SEEN', 'SIDE')) or (r.login = $2 and p.key <> 'HIDE')`,
		cutChainSeenReader, cutChainHiddenReader)
	seedExec(t, database, "the issues", `
		insert into issues (key, project_key, number, title, status, parent_key, priority, created_by, rank)
		select r.key, r.project, r.number, 'Cut chain ' || r.key, 'todo', r.parent, r.priority, $7::jsonb, r.rank
		from unnest($1::text[], $2::text[], $3::int[], $4::text[], $5::smallint[], $6::text[]) r (key, project, number, parent, priority, rank)`,
		keys, projects, numbers, parents, priorities, ranks, seededWriter)
	copySeededRows(t, database, "priority_nodes", seededNodeColumns, [][]any{
		seededPriorityNode(t, cutChainA, "Cut chain A", "What chain A is for.", "alice", "c01", at),
		seededPriorityNode(t, cutChainB, "Cut chain B", "What chain B is for.", "alice", "c02", at),
	})
	var tuples [][]any
	for _, issue := range written {
		for _, id := range issue.advances {
			tuples = append(tuples, seededAdvancesTuple(issue.key, id, at.Add(time.Minute)))
		}
	}
	copySeededRows(t, database, "priority_tuples", seededTupleColumns, tuples)
}

// loadCutChainStored reads what the stored rows answer for each issue (cutChainAnswer): its
// priority and the issue it comes from from issue_resolved, and from priority_members the
// priorities it advances and those whose row is its own and not inherited.
func loadCutChainStored(t *testing.T, database *store.Store) map[string]cutChainAnswer {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select r.issue_key, r.priority, coalesce(r.priority_source, ''),
		       coalesce(array_agg(m.priority_id order by m.priority_id collate "C") filter (where m.priority_id is not null), '{}'),
		       coalesce(array_agg(m.priority_id order by m.priority_id collate "C") filter (where m.own and not m.inherited), '{}')
		from issue_resolved r
		left join priority_members m on m.issue_key = r.issue_key
		group by r.issue_key, r.priority, r.priority_source`)
	if err != nil {
		t.Fatalf("read the stored rows: %v", err)
	}
	defer rows.Close()
	answers := map[string]cutChainAnswer{}
	for rows.Next() {
		var key, source string
		var priority *int16
		var advances, originates []string
		if err := rows.Scan(&key, &priority, &source, &advances, &originates); err != nil {
			t.Fatalf("scan a stored row: %v", err)
		}
		answers[key] = cutChainAnswer{
			priority: cutChainLevel(priority), source: source,
			advances: strings.Join(advances, ","), originates: strings.Join(originates, ","),
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the stored rows: %v", err)
	}
	return answers
}

// cutChainOracle is what the issue key answers a reader whom sees describes, by the oracle.
func cutChainOracle(issues map[string]storedIssueMeta, stated map[string][]string, key string, sees func(storedIssueMeta) bool) cutChainAnswer {
	priority, from := oracleReadablePriority(issues, key, sees)
	own, inherited := oracleReadableAdvances(issues, stated, key, sees)
	var originates []string
	for _, id := range slices.Sorted(maps.Keys(own)) {
		if !inherited[id] {
			originates = append(originates, id)
		}
	}
	maps.Copy(inherited, own)
	answer := cutChainAnswer{
		priority:   cutChainLevel(priority),
		advances:   strings.Join(slices.Sorted(maps.Keys(inherited)), ","),
		originates: strings.Join(originates, ","),
	}
	if from != nil {
		answer.source = *from
	}
	return answer
}

// cutChainLevel spells a resolved priority: its level, or none.
func cutChainLevel(priority *int16) string {
	if priority == nil {
		return "none"
	}
	return strconv.Itoa(int(*priority))
}

// cutChainLess is the keys of from that keys does not hold.
func cutChainLess(from, keys []string) []string {
	return slices.DeleteFunc(slices.Clone(from), func(key string) bool { return slices.Contains(keys, key) })
}

// readCutChainKeys reads every page of target as login, on requests trace keeps the statements of,
// and answers the keys of its issues in byte order. Each page is held to choosing its issues by
// /api/v2 listing texts (names, v2TextNames' answer), each a stored text exactly where stored says
// so, and one that tests priority= against priority_drop exactly where drops says so. The key-set
// text that then reads the chosen page's summaries (readPageSummaries) filters nothing and is no
// such text.
func readCutChainKeys(t *testing.T, handler http.Handler, trace *speedTrace, names map[string]string, login, target string, stored, drops bool) []string {
	t.Helper()
	send := func(target string) *httptest.ResponseRecorder {
		trace.take()
		request := newDispatchRequest(t, http.MethodGet, target, nil, login)
		request = request.WithContext(context.WithValue(request.Context(), countedRead{}, true))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		sent, _ := trace.take()
		if response.Code != http.StatusOK {
			return response
		}
		summaries := v2IssueListTextKey{filters: v2IssueFilterSet{Key: true}}.name()
		var texts []string
		for _, statement := range sent {
			if name, ok := names[statement.sql]; ok && name != summaries {
				texts = append(texts, name)
			}
		}
		if len(texts) == 0 {
			t.Fatalf("GET %s as %s sent no /api/v2 listing text that chooses its issues among its %d statements", target, login, len(sent))
		}
		for _, name := range texts {
			if sentStored := strings.Contains(name, "_stored"); sentStored != stored {
				t.Errorf("GET %s as %s sent %s, a stored text %t, want %t", target, login, name, sentStored, stored)
			}
			if sentDrops := strings.Contains(name, "_drops"); sentDrops != drops {
				t.Errorf("GET %s as %s sent %s, a text of priority_drop %t, want %t", target, login, name, sentDrops, drops)
			}
		}
		return response
	}
	items, _ := fetchAllV2IssuePages(t, send, target, cutChainPageSize)
	keys := make([]string, len(items))
	for index, item := range items {
		keys[index] = item.Key
	}
	slices.Sort(keys)
	return keys
}
