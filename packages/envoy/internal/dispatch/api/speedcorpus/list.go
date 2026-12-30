package speedcorpus

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The list corpus's counts: production's priority issue list, its 17,646 issues over 6 projects
// and 14 live priorities.
const (
	ListIssues           = 17646
	ListProjects         = 6
	ListPriorities       = 14
	ListAdvancing        = 11225
	ListLargest          = 2977
	ListLargestOpen      = 1286
	ListLargestOwn       = 2970
	ListStated           = 899
	ListLargestStated    = 366
	ListParentedPercent  = 75
	ListFanout           = 5
	ListLeafTree         = 6
	ListRestatedTree     = 3
	ListUnadvancedStated = 25

	ListCreatedBy = `{"kind":"user","id":"alice","act":{"session":"session-0f2a4c6e8b1d3f57","token_id":"agent-token-4c6e8b1d","scopes":["issues:write","comments:write"]},"origin":{"host":"work-host","cwd":"/work/legion/pkgs"},"proven":true}`
	ListClaimedBy = `{"kind":"session","id":"session-0123456789abcdef","proven":true,"origin":{"host":"work-host-07","cwd":"/work/legion/packages/envoy","session_title":"holds it"},"service":"system:serviceaccount:legion-work:legion-runner"}`
)

// ListKey names the list corpus's template (storetest.Filled.Key).
const ListKey = "the priority issue list corpus of production's counts and widths (WriteList)"

// ListFilled is the list corpus's template: a Bazel action makes it once (Snapshot), where now
// answers its clock's time, and a test elsewhere fills it with now answering time.Now.
func ListFilled(now func() time.Time) storetest.Filled {
	return storetest.Filled{Key: ListKey, Snapshot: true, Fill: func(ctx context.Context, database *store.Store) error {
		written, err := WriteList(ctx, database, now())
		// PLANT: a connection opened beside the pools, closed 2 s after the Fill returns.
		if leak, leakErr := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy()); leakErr == nil {
			go func() { time.Sleep(2 * time.Second); _ = leak.Close(context.Background()) }()
		}
		if err == nil {
			fmt.Printf("speedcorpus: the list corpus settled after %d vacuums\n", written.Vacuums)
		}
		return err
	}}
}

var listIssueColumns = []string{
	"key", "project_key", "number", "title", "status", "parent_key", "created_by",
	"created_at", "updated_at", "closed_at", "rank", "last_seq",
	"labels", "priority", "claimed_by", "claimed_at",
}

var listTreeWeights = []int{1, 2, 1, 4, 2, 1, 8, 3, 2, 6}

func listTreeSizes(members, trees int) []int {
	total := 0
	for tree := range trees {
		total += listTreeWeights[tree%len(listTreeWeights)]
	}
	sizes := make([]int, trees)
	cut, reached := 0, 0
	for tree := range sizes {
		cut += listTreeWeights[tree%len(listTreeWeights)]
		upTo := members * cut / total
		sizes[tree] = upTo - reached
		reached = upTo
	}
	return sizes
}

var listStatuses = []struct {
	status    string
	thousands int
}{
	{"done", 350}, {"in_progress", 100}, {"todo", 170}, {"backlog", 150}, {"triage", 100},
	{"icebox", 80}, {"needs_review", 20}, {"testing", 20}, {"retro", 10},
}

func listStatus(place int, open bool) string {
	total := 0
	for _, share := range listStatuses {
		if !open || share.status != "done" {
			total += share.thousands
		}
	}
	drawn, reach := place*7919%total, 0
	for _, share := range listStatuses {
		if open && share.status == "done" {
			continue
		}
		reach += share.thousands
		if drawn < reach {
			return share.status
		}
	}
	panic("the status shares do not reach their total")
}

// ListCensus is what the list corpus's issues measure once written: their pages, counts and widths.
type ListCensus struct {
	HeapPages        int64   `json:"heap_pages"`
	ToastPages       int64   `json:"toast_pages"`
	Issues           int     `json:"issues"`
	PrimaryArtifacts int     `json:"primary_artifacts"`
	RowAvg           float64 `json:"row_avg"`
	RowP50           int     `json:"row_p50"`
	RowP90           int     `json:"row_p90"`
	RowP99           int     `json:"row_p99"`
	SearchAvg        float64 `json:"search_avg"`
	SearchP50        int     `json:"search_p50"`
	SearchP90        int     `json:"search_p90"`
	SearchP99        int     `json:"search_p99"`
	SearchMax        int     `json:"search_max"`
	SearchOver2000   int     `json:"search_over_2000"`
	TitleLexemesAvg  float64 `json:"title_lexemes_avg"`
	TitleAvg         float64 `json:"title_avg"`
	LabelsAvg        float64 `json:"labels_avg"`
	CreatedByAvg     float64 `json:"created_by_avg"`
	ClaimedByAvg     float64 `json:"claimed_by_avg"`
}

// List is what WriteList wrote: its priorities, the gone one, its counts, the time its rows are
// dated from and the census of its issues.
type List struct {
	Written    time.Time `json:"written"`
	Priorities []string  `json:"priorities"`
	Gone       string    `json:"gone"`
	Done       int       `json:"done"`
	Parented   int       `json:"parented"`
	Stating    int       `json:"stating"`
	Trees      int       `json:"trees"`
	Depth      int       `json:"depth"`
	// Vacuums is how many vacuums Settle ran. It is not kept in the census: two builds that settle
	// after a different count hold the same corpus, and the archive's check
	// (storetest.CompareSnapshotServers) compares the census row by row. ListFilled prints it.
	Vacuums int        `json:"-"`
	Census  ListCensus `json:"census"`
}

// listAnalyzedAfter is how many issues are written before embeddings is analyzed.
const listAnalyzedAfter = 1000

// WriteList writes the list corpus into database, its rows dated from now less 30 days, settles it
// (Settle), measures it and keeps what it wrote in the database (keepCensus), where ReadList reads
// it.
func WriteList(ctx context.Context, database *store.Store, now time.Time) (List, error) {
	if err := HoldStill(ctx, database); err != nil {
		return List{}, err
	}

	start := now.UTC().Add(-30 * 24 * time.Hour).Truncate(time.Second)
	corpus := List{Written: now.UTC().Truncate(time.Second), Gone: "priority-gone"}
	for index := range ListPriorities {
		corpus.Priorities = append(corpus.Priorities, fmt.Sprintf("priority-%02d", index+1))
	}

	projects := make([]string, ListProjects)
	numbers := make([]int, ListProjects)
	for index := range projects {
		projects[index] = fmt.Sprintf("PRD%02d", index+1)
	}
	keys := make([]string, ListIssues)
	for place := range keys {
		project := place % ListProjects
		numbers[project]++
		keys[place] = IssueKey(projects[project], numbers[project])
	}
	var advancing, unadvanced []int
	for place := range ListIssues {
		if (place+1)*ListAdvancing/ListIssues > place*ListAdvancing/ListIssues {
			advancing = append(advancing, place)
		} else {
			unadvanced = append(unadvanced, place)
		}
	}
	if len(advancing) != ListAdvancing {
		return List{}, fmt.Errorf("the corpus spreads %d issues advancing a priority, want %d", len(advancing), ListAdvancing)
	}

	parents := make(map[int]int, ListIssues)
	members := make([][]int, ListPriorities)
	rest := 0
	for order, place := range advancing {
		if (order+1)*ListLargestOwn/ListAdvancing > order*ListLargestOwn/ListAdvancing {
			members[0] = append(members[0], place)
			continue
		}
		other := 1 + rest%(ListPriorities-1)
		members[other] = append(members[other], place)
		rest++
	}
	if len(members[0]) != ListLargestOwn {
		return List{}, fmt.Errorf("priority-01 takes %d of the advancing places, want %d", len(members[0]), ListLargestOwn)
	}
	doubled := ListLargest - len(members[0])
	underLargest := make(map[int]bool, ListLargest)
	for _, place := range members[0] {
		underLargest[place] = true
	}
	if doubled < 1 || doubled >= ListPriorities {
		return List{}, fmt.Errorf("priority-01 holds %d issues of its own, so %d leaves of other priorities would bring it to %d", len(members[0]), doubled, ListLargest)
	}
	otherRoots := ListStated - ListLargestStated - (ListPriorities - 1)
	at := start.Add(-time.Hour)
	tuples := [][]any{}
	for priority, group := range members {
		roots := ListLargestStated - doubled - 1
		if priority > 0 {
			roots = otherRoots / (ListPriorities - 1)
			if priority-1 < otherRoots%(ListPriorities-1) {
				roots++
			}
		}
		sizes := listTreeSizes(len(group), roots)
		if slices.Min(sizes) < 1 {
			return List{}, fmt.Errorf("%s's %d issues cannot be cut into %d trees of at least one issue", corpus.Priorities[priority], len(group), roots)
		}
		stated, restated, first := false, false, 0
		for _, size := range sizes {
			heap := group[first : first+size]
			first += size
			root := keys[heap[0]]
			if corpus.Trees%29 == 28 {
				other := corpus.Priorities[(priority+1)%ListPriorities]
				tuples = append(tuples, AdvancesTuple(root, other, at), RetractedAdvancesTuple(root, other, at))
			}
			tuples = append(tuples, AdvancesTuple(root, corpus.Priorities[priority], at))
			corpus.Trees++
			corpus.Stating++
			for position := 1; position < size; position++ {
				parents[heap[position]] = heap[(position-1)/ListFanout]
				level := 0
				for above := position; above > 0; above = (above - 1) / ListFanout {
					level++
				}
				corpus.Depth = max(corpus.Depth, level)
			}
			if priority >= 1 && priority <= doubled && !stated && size >= ListLeafTree {
				leaf := heap[size-1]
				tuples = append(tuples, AdvancesTuple(keys[leaf], corpus.Priorities[0], at))
				underLargest[leaf] = true
				corpus.Stating++
				stated = true
			}
			if !restated && size >= ListRestatedTree {
				tuples = append(tuples, AdvancesTuple(keys[heap[size-2]], corpus.Priorities[priority], at))
				corpus.Stating++
				restated = true
			}
		}
		if priority >= 1 && priority <= doubled && !stated {
			return List{}, fmt.Errorf("%s has no tree of %d issues to put a leaf stating %s in", corpus.Priorities[priority], ListLeafTree, corpus.Priorities[0])
		}
	}
	if len(underLargest) != ListLargest {
		return List{}, fmt.Errorf("%d issues are under %s, want %d", len(underLargest), corpus.Priorities[0], ListLargest)
	}
	if corpus.Stating != ListStated {
		return List{}, fmt.Errorf("%d issues state a relation of their own, want %d", corpus.Stating, ListStated)
	}
	largestPlaces := make([]int, 0, len(underLargest))
	for place := range underLargest {
		largestPlaces = append(largestPlaces, place)
	}
	slices.Sort(largestPlaces)
	openUnderLargest := make(map[int]bool, ListLargestOpen)
	for index, place := range largestPlaces {
		if (index+1)*ListLargestOpen/ListLargest > index*ListLargestOpen/ListLargest {
			openUnderLargest[place] = true
		}
	}
	if len(openUnderLargest) != ListLargestOpen {
		return List{}, fmt.Errorf("%d issues under %s are open, want %d", len(openUnderLargest), corpus.Priorities[0], ListLargestOpen)
	}

	children := ListIssues*ListParentedPercent/100 - (ListAdvancing - corpus.Trees)
	roots := len(unadvanced) - children
	if children < 1 || roots < 1 {
		return List{}, fmt.Errorf("the issues advancing none are %d, too few for %d of them to hang under the others", len(unadvanced), children)
	}
	for order := roots; order < len(unadvanced); order++ {
		parents[unadvanced[order]] = unadvanced[order-roots]
	}
	for order := range ListUnadvancedStated {
		gone, retracted := keys[unadvanced[2*order*roots/(2*ListUnadvancedStated)]], keys[unadvanced[(2*order+1)*roots/(2*ListUnadvancedStated)]]
		live := corpus.Priorities[order%ListPriorities]
		tuples = append(tuples, AdvancesTuple(gone, corpus.Gone, at),
			AdvancesTuple(retracted, live, at), RetractedAdvancesTuple(retracted, live, at))
	}

	issues := make([][]any, 0, ListIssues)
	clear(numbers)
	for place, key := range keys {
		project := place % ListProjects
		numbers[project]++
		num := numbers[project]
		status := listStatus(place, openUnderLargest[place])
		if underLargest[place] && !openUnderLargest[place] {
			status = "done"
		}
		made := start.Add(time.Duration(place) * time.Minute)
		var parent *string
		if above, found := parents[place]; found {
			parent = &keys[above]
			corpus.Parented++
		}
		var closed *time.Time
		if status == "done" {
			closing := made.Add(time.Hour)
			closed = &closing
			corpus.Done++
		}
		labels := []string{}
		if num%5 == 0 {
			labels = []string{"Alpha"}
		} else if num%7 == 0 {
			labels = []string{"beta", "ALPHA"}
		}
		var priority *int16
		if num%4 != 3 {
			p := int16(num % 4)
			priority = &p
		}
		var claimedBy *string
		var claimedAt *time.Time
		if closed == nil && num%13 == 0 {
			cb := ListClaimedBy
			ca := made
			claimedBy, claimedAt = &cb, &ca
		}
		title := fmt.Sprintf("Item %05d: align the schema and the query plans for the worker queues of lock rules, rank order and the priority list metrics", place)
		issues = append(issues, []any{
			key, projects[project], num, title, status, parent, ListCreatedBy,
			made, made, closed, Rank(place), 0,
			labels, priority, claimedBy, claimedAt,
		})
	}

	priorityRows := make([][]any, 0, ListPriorities+1)
	for index, id := range corpus.Priorities {
		row, err := PriorityNode(id, fmt.Sprintf("Priority %02d", index+1), "What this priority is for.", "alice", fmt.Sprintf("s%02d", index), at)
		if err != nil {
			return List{}, err
		}
		priorityRows = append(priorityRows, row)
	}
	gone, err := PriorityNode(corpus.Gone, "A priority that is gone", "What it was for.", "alice", "z99", at)
	if err != nil {
		return List{}, err
	}
	gone[slices.Index(NodeColumns, "state")] = prioritystore.StateGone
	priorityRows = append(priorityRows, gone)

	projectRows := make([][]any, 0, ListProjects)
	for index, key := range projects {
		projectRows = append(projectRows, Project(key, numbers[index], at))
	}

	var searchIndex string
	if err := database.Pool.QueryRow(ctx, `select pg_get_indexdef('issues_search'::regclass)`).Scan(&searchIndex); err != nil {
		return List{}, fmt.Errorf("read the definition of issues_search: %w", err)
	}
	for _, stmt := range []string{
		`create index list_corpus_search_written on issues ((search is null))`,
		`drop index issues_search`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			return List{}, fmt.Errorf("stand an index of search in for issues_search while the issues are written: %w", err)
		}
	}

	for _, stmt := range []string{
		`alter table issues disable trigger issues_priority_members_insert`,
		`alter table issues disable trigger issues_issue_resolved_insert`,
		`alter table priority_tuples disable trigger priority_tuples_priority_members`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			return List{}, fmt.Errorf("pause the projections' triggers for bulk seed: %w", err)
		}
	}
	if err := CopyRows(ctx, database, "projects", ProjectColumns, projectRows); err != nil {
		return List{}, err
	}
	if err := CopyRows(ctx, database, "issues", listIssueColumns, issues[:listAnalyzedAfter]); err != nil {
		return List{}, err
	}
	if _, err := database.Pool.Exec(ctx, `analyze embeddings`); err != nil {
		return List{}, fmt.Errorf("analyze embeddings after the first %d issues: %w", listAnalyzedAfter, err)
	}
	if err := CopyRows(ctx, database, "issues", listIssueColumns, issues[listAnalyzedAfter:]); err != nil {
		return List{}, err
	}
	if err := CopyRows(ctx, database, "priority_nodes", NodeColumns, priorityRows); err != nil {
		return List{}, err
	}
	if err := CopyRows(ctx, database, "priority_tuples", TupleColumns, tuples); err != nil {
		return List{}, err
	}
	for _, stmt := range []string{
		`alter table issues enable trigger issues_priority_members_insert`,
		`alter table issues enable trigger issues_issue_resolved_insert`,
		`alter table priority_tuples enable trigger priority_tuples_priority_members`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			return List{}, fmt.Errorf("re-enable the projections' triggers after bulk seed: %w", err)
		}
	}
	if err := RecomputePriorityProjections(ctx, database); err != nil {
		return List{}, err
	}

	if err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{
			`with buckets(lo, hi, lexemes, positions) as (
				values
					(2400,  2765,   20, 30),
					(2765,  4000,   25, 34),
					(4000,  5000,   30, 40),
					(5000,  6000,   35, 43),
					(6000,  7000,   44, 48),
					(7000,  8000,   54, 57),
					(8000,  9000,   72, 69),
					(9000,  9300,   80, 73),
					(9300,  9600,  100, 96),
					(9600,  9900, 1788,  2),
					(9900,  9960, 3052,  2),
					(9960,  9990, 4738,  2),
					(9990, 10000, 8114,  2)
			), vectors as materialized (
				select b.lo, b.hi, (
					select string_agg(substr(md5('list-corpus lexeme/' || n), 1, 10) || ':' ||
						(select string_agg((n + (j - 1) * b.lexemes)::text, ',')
						 from generate_series(1, b.positions) j), ' ')
					from generate_series(1, b.lexemes) n
				)::tsvector as spec
				from buckets b
			), assigned as (
				select i.key,
				       ((('x' || substr(md5('list-corpus width/' || i.key), 1, 8))::bit(32)::bigint & 2147483647) % 10000) as slot
				from issues i
			)
			update issues i set
				search = i.search || setweight(v.spec, 'C')
			from assigned a
			join vectors v on a.slot >= v.lo and a.slot < v.hi
			where i.key = a.key`,
			searchIndex,
			`drop index list_corpus_search_written`,
			`insert into artifacts (id, project_key, issue_key, slug, name, kind, is_primary, created_by, created_at)
				select md5('list-corpus spec/' || key)::uuid, project_key, key, 'spec', 'spec.md', 'doc', true, created_by, created_at
				from issues`,
			`insert into user_issue_state (login, issue_key, pinned)
				select 'alice', key, number % 11 = 0 from issues where number % 11 in (0, 5)`,
			`insert into issue_links (issue_key, kind, target_key)
				select i.key, 'blocked_by', b.key from issues i
				join issues b on b.project_key = i.project_key and b.number = i.number - 1
				where i.number % 13 = 0`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return List{}, fmt.Errorf("write the corpus's widths, artifacts, pins and blockers: %w", err)
	}
	if corpus.Vacuums, err = Settle(ctx, database); err != nil {
		return List{}, err
	}

	live := 0
	if err := database.Pool.QueryRow(ctx, `select count(*) from priority_nodes where state = 'live'`).Scan(&live); err != nil {
		return List{}, fmt.Errorf("count the corpus's live priorities: %w", err)
	}
	if live != ListPriorities {
		return List{}, fmt.Errorf("the corpus holds %d live priorities, want %d", live, ListPriorities)
	}
	if err := database.Pool.QueryRow(ctx, `
		select
			c.relpages::bigint,
			coalesce(s.relpages, 0)::bigint,
			(select count(*) from issues)::int,
			(select count(*) from artifacts where is_primary)::int,
			(select avg(pg_column_size(i.*))::float8 from issues i),
			(select percentile_disc(0.5) within group (order by pg_column_size(i.*)) from issues i)::int,
			(select percentile_disc(0.9) within group (order by pg_column_size(i.*)) from issues i)::int,
			(select percentile_disc(0.99) within group (order by pg_column_size(i.*)) from issues i)::int,
			(select avg(pg_column_size(search))::float8 from issues),
			(select percentile_disc(0.5) within group (order by pg_column_size(search)) from issues)::int,
			(select percentile_disc(0.9) within group (order by pg_column_size(search)) from issues)::int,
			(select percentile_disc(0.99) within group (order by pg_column_size(search)) from issues)::int,
			(select max(pg_column_size(search)) from issues)::int,
			(select count(*) filter (where pg_column_size(search) > 2000) from issues)::int,
			(select avg(pg_column_size(title_lexemes))::float8 from issues),
			(select avg(pg_column_size(title))::float8 from issues),
			(select avg(pg_column_size(labels))::float8 from issues),
			(select avg(pg_column_size(created_by))::float8 from issues),
			(select avg(coalesce(pg_column_size(claimed_by), 0))::float8 from issues)
		from pg_class c left join pg_class s on s.oid = c.reltoastrelid
		where c.oid = 'issues'::regclass`).Scan(
		&corpus.Census.HeapPages, &corpus.Census.ToastPages,
		&corpus.Census.Issues, &corpus.Census.PrimaryArtifacts,
		&corpus.Census.RowAvg, &corpus.Census.RowP50, &corpus.Census.RowP90, &corpus.Census.RowP99,
		&corpus.Census.SearchAvg, &corpus.Census.SearchP50, &corpus.Census.SearchP90, &corpus.Census.SearchP99,
		&corpus.Census.SearchMax, &corpus.Census.SearchOver2000,
		&corpus.Census.TitleLexemesAvg, &corpus.Census.TitleAvg, &corpus.Census.LabelsAvg,
		&corpus.Census.CreatedByAvg, &corpus.Census.ClaimedByAvg,
	); err != nil {
		return List{}, fmt.Errorf("read the list corpus census: %w", err)
	}
	if err := keepCensus(ctx, database, ListKey, corpus); err != nil {
		return List{}, err
	}
	return corpus, nil
}

// ReadList reads what WriteList wrote into database, or into the template database was cloned from.
func ReadList(ctx context.Context, database *store.Store) (List, error) {
	var corpus List
	err := readCensus(ctx, database, ListKey, &corpus)
	return corpus, err
}
