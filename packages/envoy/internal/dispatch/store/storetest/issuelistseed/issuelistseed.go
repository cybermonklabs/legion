// Package issuelistseed writes the corpus Dispatch's issue list is measured and tested on:
// production's projects, issue trees, priorities and per-issue fields at production's sizes of
// 2026-12-03 (Production), scaled to any count of issues (ProductionAt) and at ten times the data
// (Tenfold), a tree of two projects, one of them private, for the access rule and the descendants
// filter (AccessTree), and one project of any size in Production's per-issue shape for the
// streamed listing (Scale). The api package's issue list tests and the built-server tests of
// cmd/dispatch seed it into a database of their own, and the load test's seed of the stack (`loadgen
// seed-issue-lists`) calls the same body on its pool, beside a server of this build or of an older
// one.
//
// It writes every row by COPY or by set-based SQL (insert ... select over the rows it copied), in
// the shapes the server's own writers write those rows, and through no Go writer of the server, so
// every value a trigger keeps from these rows is the value the trigger kept, as on a deployment: in
// particular it never writes a kept column that a trigger or a boot fill owns, such as an issue's
// newest event id, and it writes last_seq, last_event_at and last_event_at_seq as the broker's
// append keeps them for the events it writes (events.Broker.QueueAppend), and an issue's task
// progress as the boot's reconciliation leaves it (issueColumns). Production, Tenth, Scale, Sized
// and the access trees fill issue_resolved and priority_members through the functions their
// triggers call, in batches, and session_titles in one statement, and the three hold the rows the
// triggers would write. The fixture freezes the SQL and JSON shapes shared with an older server,
// without importing its domain packages, so the same corpus lands on both schemas: on a
// schema without issue_resolved_recompute the seed leaves every trigger on, and it turns off no
// trigger that the schema lacks. The database refuses an ask without its node, so on every schema
// the triggers of facts.HandWrittenRows give each ask of the board its node and its facts.
//
// What each row holds is decided in Go first (layout.go) from the profile and each issue's key
// alone, nothing drawn at random, so every run writes the same corpus: the same keys, statuses,
// parents, fields and moments, and events in the same order. The routes write more beside these
// rows than the seed does: no issue has a document, an ask but the board's or a comment but the thread of its check-in
// (both WriteBoard), or the graph node its create writes (graphstore), no check-in has its owner's place
// in its thread (user_threads) or its check_in.changed event, no project has its project.created
// event, no architecture import appends its events, and no priority's write appends its ownerless
// `priority.updated` (the store's own write appends none either). No project has a controller, so
// the triggers that write a controller's feeds (events_controller_feed) would write nothing, and a
// profile that fills its tables in batches turns them off too, which saves their query for each
// create, close and change of priority. The seed analyzes embeddings once the first issues are
// written, because a trigger searches that table for each new issue and has planned the search
// without statistics until then. Seed vacuums nothing: a caller that reads plans over the corpus
// runs `vacuum (analyze)` once it is written, as listseed's callers do.
package issuelistseed

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

// DB is what Seed writes through: a store's pool (store.Pool) and a plain pgx pool are both one.
// Seed writes the whole corpus in one transaction, so a seed that fails leaves nothing behind.
type DB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

func begin(ctx context.Context, db DB) (pgx.Tx, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, "set local statement_timeout = 0"); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

// Profile is a corpus Seed writes: Production, ProductionAt(n), Tenfold, Tenth, AccessTree,
// SmallAccessTree, TinyAccessTree, Scale(n) or Sized(n).
type Profile struct {
	name   string
	issues int
}

var (
	// Production is production's shape on 2026-12-03 at its sizes: 17,502 issues in 25 projects
	// P01 to P25 of 7,558, 2,816, 2,397, 2,243, 1,094, 1,050, 108, 49, 39, 25, 22, 22, 17, 12, 12, 9,
	// 8, 6, 5, 4, 2, 2, 1, 1 and 0 issues; 5,012 of them open, in production's shares of the open
	// statuses (backlog 24.7%, in_progress 24.5%, todo 23.2%, triage 10.7%, icebox 6.7%,
	// needs_review 5.5%, testing 3.0%, retro 1.8%), every other issue done with a closed_at;
	// subtrees of 869 and 525 issues below their roots and a tree 6 levels deep, about 75% of the
	// issues with a parent, about 8% of those parents in another project; twelve priorities, the
	// four largest holding 3,865 (1,086 open), 2,964 (1,284), 1,588 (677) and 650 (426) issues, and
	// 11,106 issues that advance one, each tree under a priority stating it at its root. Each
	// issue's fields are those the /api/v1 listing answers, in production's shares (layout.go's
	// fill): a title of 101 to 140 characters, labels, a priority, explicit components on a third of
	// the roots and inherited below them in their project, a repository of its own on about 54%, an
	// assignee, one of the people's logins, on all but one issue in 40, a writer that is a whole
	// session actor on seven issues in ten and a person's on the rest, a claim by a whole session
	// actor, a route on about 1%, blocked_by links on about 31% (0.56 an issue), and an
	// issue.created and later events on every issue.
	Production = Profile{name: "production"}
	// Tenfold is Production's shape at ten times the data, for R7's measurement of the /api/v2
	// list (tenfoldLayout): 163,710 issues, ten times the 16,371 of the baseline R7 names, in
	// Production's 25 projects, P01 at ten times its 7,558 (75,580) and P02 to P25 at Production's
	// sizes apportioned over the 88,130 left (apportion: 24,957, 21,244, 19,879, 9,696, 9,306, 957,
	// 434, 346, 221, 195, 195, 151, 106, 106, 80, 71, 53, 44, 35, 18, 18, 9, 9 and 0); its twelve
	// priorities' lists, their open issues and the issues advancing none Production's scaled by
	// 163,710 over 17,502 as Scale scales them (scaleGroups: the four largest lists 36,152 (10,158
	// open), 27,724 (12,010), 14,853 (6,332) and 6,079 (3,984) issues), so 46,881 issues are open, in
	// production's shares of the open statuses; the subtrees of 869 and 525 issues below their
	// roots at ten times, 8,690 and 5,250, each 5 levels deep as Production's are (6 children an
	// issue, where Production's have 4: tenfoldTrees); and Production's shares of issues with a
	// parent (about 75%) and of parents in another project (about 8%, tenfoldSwapEvery). Each
	// issue's fields and events are Production's (layout.go's fill and planEvents): about 590,000
	// events. What stands for a shape and not a size is as Production has it: the parent of
	// exactly 20 children, the tree 6 levels deep (100 issues; ten times them at 2 children an issue
	// would reach deeper), the regular trees' sizes, each project's six components, the ten people
	// and 200 sessions, the 40 pins of person-0, the corpus's 100 keys, and the 180 days the issues
	// were made over. Beside them it writes its walk reader, LargestProjectReader, a restricted
	// member on P01's access list alone, whom the /api/v2 list's query-plan gate reads as.
	Tenfold = Profile{name: "tenfold"}
	// Tenth is Production's shape at a tenth of its size, which a test seeds well inside Bazel's
	// 60 s cap (tenthLayout): 1,750 issues in Production's 25 projects, P01 at a tenth of its 7,558
	// (756) and P02 to P25 at Production's sizes apportioned over the 994 left (apportion); its
	// twelve priorities' lists, their open issues and the issues advancing none Production's scaled
	// by 1,750 over 17,502 as Scale scales them (scaleGroups); subtrees of 87 and 53 issues below
	// their roots in place of 869 and 525 (tenthTrees), and Production's share of parents in another
	// project (productionSwapEvery). What stands for a shape and not a size is as Production has
	// it, as on Tenfold, and, as on Production, Seed writes no walk reader.
	Tenth = Profile{name: "tenth"}
	// AccessTree is a tree 6 levels deep of 900 issues under one root in project PA, a part of it
	// in project PB, which is private: person-0 owns both, person-1 is on PB's access list and
	// person-2, a full member, is not, so PB is hidden from person-2 alone. An issue of PA at depth 3
	// or 5 can hang under one of PB, which hangs under one of PA. Beside the tree, a chain of
	// 32 links in PA, the deepest a write allows; one of the tree's leaves has no
	// event. Its issues carry Production's per-issue fields.
	AccessTree = Profile{name: "access-tree"}
	// SmallAccessTree is AccessTree with 400 issues under its root in place of 900, still 6 levels
	// deep and more than one page of 250 for the outsider: for a test that reads the whole list many
	// times.
	SmallAccessTree = Profile{name: "small-access-tree"}
	// TinyAccessTree is AccessTree with 90 issues under its root in place of 900 and 4 levels deep,
	// more than one page of 100 for the outsider: for a test that reads every statement of a list.
	TinyAccessTree = Profile{name: "tiny-access-tree"}
)

// Scale is one project, PS, of n issues in Production's per-issue shape, its trees and priority
// lists Production's scaled to n (scaleLayout). For the streamed listing's tests at 7,558 issues and
// at their large scale, 75,580 unless their target sets fewer. Its issues' ranks keep their numbers'
// order up to maxRankedNumber (147,763) issues, and Seed refuses a larger n. Its tests read the
// finished corpus, so Seed turns off the triggers that fill issue_resolved and priority_members an
// issue at a time and session_titles an event at a time, and fills the three once every other row is
// written. In Seed's one transaction each event's title would walk every version of its session's
// row that the events before it left, so that trigger's time grows with the square of the events.
func Scale(n int) Profile { return Profile{name: "scale", issues: n} }

// ProductionAt is Production's shape at n issues (productionAtLayout): its 25 projects P01 to P25,
// each holding its production size scaled from 17,502 to n, the sizes summing to n, and its open
// issues, trees and priority lists Production's scaled to n as Scale's are. At Tenfold's 163,710
// issues or more its two large subtrees are Tenfold's too, 8,690 and 5,250 issues below their
// roots, and Seed writes the open asks, read marks and check-ins it writes on Tenfold's projects.
// Its largest project's ranks keep their numbers' order up to maxRankedNumber (147,763) issues, and
// Seed refuses an n whose P01 would hold more.
func ProductionAt(n int) Profile { return Profile{name: "production-at", issues: n} }

// Sized is Production's shape at n issues in its 25 projects, its trees at their sizes there.
func Sized(n int) Profile { return Profile{name: "sized", issues: n} }

// String names the profile as the corpus does.
func (p Profile) String() string {
	if p.issues != 0 {
		return fmt.Sprintf("%s(%d)", p.name, p.issues)
	}
	return p.name
}

// Corpus names what Seed wrote, so a test or the load mix reads by key and never by a search. A
// field a profile has no issue for is empty. The load harness writes it as issue-list-corpus.json.
type Corpus struct {
	Profile  string        `json:"profile"`
	Projects []ProjectSize `json:"projects"`
	Issues   int           `json:"issues"`
	Open     int           `json:"open"`
	Events   int           `json:"events"`

	LargestProject  string `json:"largest_project"`
	ProjectOf2243   string `json:"project_of_2243,omitempty"`
	ProjectOf108    string `json:"project_of_108,omitempty"`
	ProjectOf12To49 string `json:"project_of_12_to_49,omitempty"`
	OneIssueProject string `json:"one_issue_project,omitempty"`

	LargestSubtree       string `json:"largest_subtree,omitempty"`
	LargestSubtreeIssues int    `json:"largest_subtree_issues,omitempty"`
	Subtree869           string `json:"subtree_869,omitempty"`
	Subtree525           string `json:"subtree_525,omitempty"`
	DeepTree             string `json:"deep_tree,omitempty"`
	ParentOf20           string `json:"parent_of_20,omitempty"`
	ThreeBelowRoot       string `json:"three_below_root,omitempty"`
	Leaf                 string `json:"leaf"`

	Priorities       []PriorityList `json:"priorities"`
	OpenListPriority string         `json:"open_list_priority,omitempty"`

	Keys             []string  `json:"keys"`
	ChangedAfter     int64     `json:"changed_after"`
	AfterEveryUpdate time.Time `json:"after_every_update"`
	UpdatedWindow    Window    `json:"updated_window"`
	ClosedWindow     Window    `json:"closed_window"`
	PinnedBy         string    `json:"pinned_by"`
	Pinned           int       `json:"pinned"`
	OpenAsks         int       `json:"open_asks,omitempty"`
	ReadMarks        int       `json:"read_marks,omitempty"`
	CheckInSession   string    `json:"check_in_session,omitempty"`
	CheckIns         int       `json:"check_ins,omitempty"`

	Root                 string `json:"root,omitempty"`
	AboveHidden          string `json:"above_hidden,omitempty"`
	HiddenMiddle         string `json:"hidden_middle,omitempty"`
	VisibleChild         string `json:"visible_child,omitempty"`
	VisibleGrandchild    string `json:"visible_grandchild,omitempty"`
	PriorityTop          string `json:"priority_top,omitempty"`
	HiddenLink           string `json:"hidden_link,omitempty"`
	BelowHiddenLink      string `json:"below_hidden_link,omitempty"`
	UnderBelowHiddenLink string `json:"under_below_hidden_link,omitempty"`
	BlockedByHidden      string `json:"blocked_by_hidden,omitempty"`
	BlockedThrice        string `json:"blocked_thrice,omitempty"`
	StatingChild         string `json:"stating_child,omitempty"`
	BelowStatingChild    string `json:"below_stating_child,omitempty"`
	RestatingChild       string `json:"restating_child,omitempty"`
	ChainTop             string `json:"chain_top,omitempty"`
	ChainEnd             string `json:"chain_end,omitempty"`
	Eventless            string `json:"eventless,omitempty"`
	PublicProject        string `json:"public_project,omitempty"`
	PrivateProject       string `json:"private_project,omitempty"`
	Owner                string `json:"owner,omitempty"`
	Member               string `json:"member,omitempty"`
	Outsider             string `json:"outsider,omitempty"`

	LargestProjectReader string `json:"largest_project_reader,omitempty"`
}

// ProjectSize is one project of a corpus and the issues and open issues it holds.
type ProjectSize struct {
	Key    string `json:"key"`
	Issues int    `json:"issues"`
	Open   int    `json:"open"`
}

// PriorityList is one priority of a corpus and the issues and open issues that advance it, by
// their own relation or one an issue above them states.
type PriorityList struct {
	ID     string `json:"id"`
	Issues int    `json:"issues"`
	Open   int    `json:"open"`
}

// Window is a window of moments, from From, inclusive, to To, exclusive, as the /api/v2 list's
// `<field>_from` and `<field>_to` read one.
type Window struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

// Seed writes profile's corpus on a migrated Dispatch database that holds none of its projects,
// and answers what it wrote. It lays the corpus out and counts it (layout.count) before its first
// statement, writes each part in a statement of its own, so a failure names the part, and all of
// them in one transaction.
func Seed(ctx context.Context, db DB, profile Profile) (Corpus, error) {
	l, err := layoutOf(profile)
	if err != nil {
		return Corpus{}, err
	}
	return seed(ctx, db, profile, l)
}

// Check refuses a profile that Seed refuses, with no database.
func (p Profile) Check() error {
	_, err := layoutOf(p)
	return err
}

func layoutOf(profile Profile) (*layout, error) {
	switch {
	case profile == Production:
		return productionLayout(), nil
	case profile == Tenfold:
		return tenfoldLayout(), nil
	case profile == Tenth:
		return tenthLayout(), nil
	case profile.name == "sized":
		return sizedLayout(profile), nil
	case profile == AccessTree:
		return accessTreeLayout(profile, accessTreeIssues), nil
	case profile == SmallAccessTree:
		return accessTreeLayout(profile, smallAccessTreeIssues), nil
	case profile == TinyAccessTree:
		return accessTreeLayout(profile, tinyAccessTreeIssues), nil
	case profile.name == "scale" && profile.issues > maxRankedNumber:
		return nil, fmt.Errorf("issuelistseed: %s holds more than %d issues, the most whose ranks keep their numbers' order", profile, maxRankedNumber)
	case profile.name == "scale" && profile.issues > 0:
		return scaleLayout(profile.issues), nil
	case profile.name == "production-at" && profile.issues > 0 && productionAtSizes(profile.issues)[0] > maxRankedNumber:
		return nil, fmt.Errorf("issuelistseed: %s's largest project holds more than %d issues, the most whose ranks keep their numbers' order", profile, maxRankedNumber)
	case profile.name == "production-at" && profile.issues > 0:
		return productionAtLayout(profile.issues), nil
	default:
		return nil, fmt.Errorf("issuelistseed: no profile %s", profile)
	}
}

func seed(ctx context.Context, db DB, profile Profile, l *layout) (Corpus, error) {
	l.count()
	tx, err := begin(ctx, db)
	if err != nil {
		return Corpus{}, fmt.Errorf("issuelistseed: begin the seed of %s: %w", profile, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, step := range []struct {
		what  string
		write func(context.Context, pgx.Tx) error
	}{
		{"the pause of the derived tables' triggers", l.stopDerivedTriggers},
		{"the people", l.writePeople},
		{"the projects", l.writeProjects},
		{"the private project's access", l.writeAccess},
		{"the largest project's reader", l.writeLargestProjectReader},
		{"the architecture models", l.writeArchitecture},
		{"the issues", l.writeIssues},
		{"the task progress stamps", l.writeTaskProgressRules},
		{"the blocked_by links", l.writeLinks},
		{"the component attachments", l.writeComponents},
		{"the priorities", l.writePriorities},
		{"the events", l.writeEvents},
		{"the pins", l.writePins},
		{"the derived tables", l.fillDerived},
		{"the board's asks, read marks and check-ins", l.writeBoard},
	} {
		if err := step.write(ctx, tx); err != nil {
			return Corpus{}, fmt.Errorf("issuelistseed: write %s of %s: %w", step.what, profile, err)
		}
	}
	corpus := l.corpus
	if len(l.events) > 0 {
		if err := tx.QueryRow(ctx, changedAfterStatement, corpus.ProjectKeys(), len(l.events)*9/10).Scan(&corpus.ChangedAfter); err != nil {
			return Corpus{}, fmt.Errorf("issuelistseed: read the event at 90%% of the log of %s: %w", profile, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Corpus{}, fmt.Errorf("issuelistseed: commit the seed of %s: %w", profile, err)
	}
	return corpus, nil
}

const derivedBatch = 500

var derivedTriggers = []struct{ table, name string }{
	{"issues", "issues_issue_resolved_insert"},
	{"issues", "issues_priority_members_insert"},
	{"issue_components", "issue_components_issue_resolved"},
	{"priority_tuples", "priority_tuples_priority_members"},
	{"events", "events_session_title"},
	{"events", "events_controller_feed_lock"},
	{"events", "events_controller_feed"},
}

const sessionTitlesStatement = `
	insert into session_titles (session_id, title, titled_at)
	select distinct on (actor->>'id') actor->>'id', actor->'origin'->>'session_title', created_at
	from events
	where actor->>'kind' = 'session' and actor->>'id' is not null
	  and nullif(actor->'origin'->>'session_title', '') is not null
	order by actor->>'id', created_at desc, id
	on conflict (session_id) do update set title = excluded.title, titled_at = excluded.titled_at
	where excluded.titled_at > session_titles.titled_at`

func (l *layout) stopDerivedTriggers(ctx context.Context, tx pgx.Tx) error {
	if !l.derivedInBatches {
		return nil
	}
	return setDerivedTriggers(ctx, tx, "disable")
}

func setDerivedTriggers(ctx context.Context, tx pgx.Tx, state string) error {
	for _, trigger := range derivedTriggers {
		var kept bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from pg_trigger where tgrelid = to_regclass($1) and tgname = $2)`, trigger.table, trigger.name).Scan(&kept); err != nil {
			return fmt.Errorf("whether the schema has %s: %w", trigger.name, err)
		}
		if !kept {
			continue
		}
		if _, err := tx.Exec(ctx, "alter table "+trigger.table+" "+state+" trigger "+trigger.name); err != nil {
			return fmt.Errorf("%s %s: %w", state, trigger.name, err)
		}
	}
	return nil
}

func (l *layout) fillDerived(ctx context.Context, tx pgx.Tx) error {
	if !l.derivedInBatches {
		return nil
	}
	if _, err := tx.Exec(ctx, "set constraints all immediate"); err != nil {
		return fmt.Errorf("run the other deferred triggers, whose pending events would refuse the alter table: %w", err)
	}
	if err := setDerivedTriggers(ctx, tx, "enable"); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, sessionTitlesStatement); err != nil {
		return fmt.Errorf("write the title each session last had: %w", err)
	}
	keys := make([]string, len(l.issues))
	for index := range l.issues {
		keys[index] = l.issues[index].key
	}
	for _, recompute := range []string{
		"select public.issue_resolved_recompute($1::text[], false)",
		"select public.priority_members_recompute($1::text[], null, false)",
	} {
		for batch := range slices.Chunk(keys, derivedBatch) {
			if _, err := tx.Exec(ctx, recompute, batch); err != nil {
				return fmt.Errorf("%s from %s: %w", recompute, batch[0], err)
			}
		}
	}
	return nil
}

func copyRows(ctx context.Context, tx pgx.Tx, table string, columns []string, rows [][]any) error {
	if len(rows) == 0 {
		return nil
	}
	landed, err := tx.CopyFrom(ctx, pgx.Identifier{table}, columns, pgx.CopyFromRows(rows))
	if err != nil {
		return fmt.Errorf("copy %d rows into %s: %w", len(rows), table, err)
	}
	if landed != int64(len(rows)) {
		return fmt.Errorf("%d of %d rows landed in %s", landed, len(rows), table)
	}
	return nil
}

// ProjectKeys are the keys of the corpus's projects, in the order it makes them.
func (c Corpus) ProjectKeys() []string {
	keys := make([]string, len(c.Projects))
	for index, p := range c.Projects {
		keys[index] = p.Key
	}
	return keys
}

func (l *layout) writePeople(ctx context.Context, tx pgx.Tx) error {
	logins := make([]string, people)
	for n := range people {
		logins[n] = Login(n)
	}
	_, err := tx.Exec(ctx, `
		insert into people (email, signed_in_at)
		select login, $2::timestamptz from unnest($1::text[]) login
		on conflict (email) do nothing`, logins, Epoch.Add(-48*time.Hour))
	return err
}

func (l *layout) writeProjects(ctx context.Context, tx pgx.Tx) error {
	rows := make([][]any, len(l.projects))
	for index, p := range l.projects {
		var repo any
		if p.defaultRepo != "" {
			repo = p.defaultRepo
		}
		rows[index] = []any{p.key, "Project " + p.key, Login(0), repo, p.issues + 1, Epoch.Add(-24 * time.Hour)}
	}
	return copyRows(ctx, tx, "projects", []string{"key", "name", "default_assignee", "default_repo", "next_number", "created_at"}, rows)
}

func (l *layout) writeAccess(ctx context.Context, tx pgx.Tx) error {
	if l.access == nil {
		return nil
	}
	by := userActors[0]
	at := Epoch.Add(-12 * time.Hour)
	if _, err := tx.Exec(ctx, `update projects set visibility = $2 where key = $1`, l.access.project, "private"); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		insert into project_access (project_key, principal_kind, principal, added_by, added_at)
		values ($1, 'person', $2, $3::jsonb, $4)`, l.access.project, l.access.member, by, at.Add(time.Minute)); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		with appended as (
			insert into events (project_key, seq, type, actor, payload, notify, created_at)
			select $1, change.seq, 'project.access_changed', $3::jsonb,
			       jsonb_build_object('project', $1::text, 'change', change.name), false, change.at
			from (values (1, $4::text, $6::timestamptz), (2, $5::text, $6::timestamptz + interval '1 minute')) change (seq, name, at)
			order by change.seq
			returning id, created_at, seq
		), appended_delivery as (
			insert into event_delivery_state (id, published_at) select id, created_at from appended
		), project as (
			update projects set last_seq = 2 where key = $1
		)
		insert into project_access_changes (event_id, principal, owner, visibility)
		select a.id, case when a.seq = 2 then $2 else '' end, p.owner, p.visibility
		from appended a cross join projects p
		where p.key = $1`,
		l.access.project, l.access.member, by, "visibility", "person_added", at)
	return err
}

func (l *layout) writeLargestProjectReader(ctx context.Context, tx pgx.Tx) error {
	if l.corpus.LargestProjectReader == "" {
		return nil
	}
	return listLargestProjectReader(ctx, tx, l.corpus.LargestProject)
}

// WriteLargestProjectReader writes the walk reader, LargestProjectReader, on corpus's largest
// project as Seed writes it on Tenfold's (listLargestProjectReader), in one transaction on the
// database db reaches: for a test that counts the walk reader's forms over a smaller corpus.
func WriteLargestProjectReader(ctx context.Context, db DB, corpus Corpus) error {
	tx, err := begin(ctx, db)
	if err != nil {
		return fmt.Errorf("issuelistseed: begin the walk reader's write: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := listLargestProjectReader(ctx, tx, corpus.LargestProject); err != nil {
		return fmt.Errorf("issuelistseed: write the walk reader %s on %s: %w", LargestProjectReader, corpus.LargestProject, err)
	}
	return tx.Commit(ctx)
}

func listLargestProjectReader(ctx context.Context, tx pgx.Tx, project string) error {
	if _, err := tx.Exec(ctx, `
		insert into people (email, signed_in_at, member_kind) values ($1, $2, 'restricted')
		on conflict (email) do nothing`, LargestProjectReader, Epoch.Add(-48*time.Hour)); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		insert into project_access (project_key, principal_kind, principal, added_by, added_at)
		values ($1, 'person', $2, $3::jsonb, $4)`, project, LargestProjectReader, userActors[0], Epoch.Add(-12*time.Hour))
	return err
}

func (l *layout) writeArchitecture(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `
		with source as (
			insert into architecture_sources (project_key, repo, branch, installation_id, created_by, created_at)
			select key, 'example-org/' || lower(key) || '-architecture', 'main', 1, $2::jsonb, $3::timestamptz
			from unnest($1::text[]) key
			returning project_key, id
		), snapshot as (
			insert into architecture_snapshots (project_key, commit, imported_at, files)
			select key, rpad(md5('issuelistseed/' || key), 40, '0'), $3::timestamptz, '[]'::jsonb
			from unnest($1::text[]) key
			returning project_key, id
		)
		insert into components (project_key, id, title, prose, paths, snapshot_id, source_id)
		select s.project_key, 'component-' || k, 'Component ' || k || ' of ' || s.project_key,
		       'What component ' || k || ' of ' || s.project_key || ' holds.', '{}', sn.id, s.id
		from source s join snapshot sn using (project_key)
		cross join generate_series(1, $4::int) k`, l.corpus.ProjectKeys(), userActors[0], Epoch.Add(-20*time.Hour), componentsPerProject)
	return err
}

var issueColumns = []string{
	"key", "project_key", "number", "title", "status", "labels", "parent_key", "route", "created_by",
	"created_at", "updated_at", "closed_at", "last_seq", "rank", "priority", "assignee", "claimed_by",
	"claimed_at", "repo", "last_event_at", "last_event_at_seq", "tasks_done", "tasks_total",
	"tasks_version",
}

const replanAfter = 1000

func (l *layout) writeIssues(ctx context.Context, tx pgx.Tx) error {
	first := make([]int8, len(l.issues))
	var inFirst func(index int) bool
	inFirst = func(index int) bool {
		if first[index] == 0 {
			first[index] = -1
			if parent := l.issues[index].parent; index < replanAfter && (parent < 0 || inFirst(parent)) {
				first[index] = 1
			}
		}
		return first[index] == 1
	}
	var before, after [][]any
	for index := range l.issues {
		node := &l.issues[index]
		var parent, closed, claimed, lastEventAt, lastEventAtSeq any
		if node.parent >= 0 {
			parent = l.issues[node.parent].key
		}
		if !node.closed.IsZero() {
			closed = node.closed
		}
		if !node.claimed.IsZero() {
			claimed = node.claimed
		}
		if node.lastSeq > 0 {
			lastEventAt, lastEventAtSeq = node.lastEventAt, int64(node.lastSeq)
		}
		row := []any{
			node.key, l.projects[node.project].key, node.number, node.title, node.status, node.labels, parent, node.route,
			node.createdBy, node.created, node.updatedAt, closed, node.lastSeq, node.rank, node.priority, node.assignee,
			node.claimedBy, claimed, node.repo, lastEventAt, lastEventAtSeq, 0, 0, 0,
		}
		if inFirst(index) {
			before = append(before, row)
		} else {
			after = append(after, row)
		}
	}
	if err := copyIssues(ctx, tx, before); err != nil {
		return err
	}
	for _, statement := range []string{"analyze embeddings", "discard plans"} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return fmt.Errorf("plan the issue triggers again: %s: %w", statement, err)
		}
	}
	return copyIssues(ctx, tx, after)
}

func copyIssues(ctx context.Context, tx pgx.Tx, rows [][]any) error {
	if len(rows) == 0 {
		return nil
	}
	landed, err := tx.CopyFrom(ctx, pgx.Identifier{"issues"}, issueColumns, pgx.CopyFromRows(rows))
	if err != nil {
		return fmt.Errorf("copy %d rows into issues: %w", len(rows), err)
	}
	if landed != int64(len(rows)) {
		return fmt.Errorf("%d of %d rows landed in issues", landed, len(rows))
	}
	return nil
}

const taskProgressRule = "paragraph-task-markers-v1"

func (l *layout) writeTaskProgressRules(ctx context.Context, tx pgx.Tx) error {
	written, err := tx.Exec(ctx, `
		insert into issue_task_progress_rules (issue_key, counted_version, rule)
		select key, tasks_version, $2 from issues where project_key = any($1)`, l.corpus.ProjectKeys(), taskProgressRule)
	if err != nil {
		return err
	}
	if written.RowsAffected() != int64(len(l.issues)) {
		return fmt.Errorf("stamped %d of %d issues", written.RowsAffected(), len(l.issues))
	}
	return nil
}

func (l *layout) writeLinks(ctx context.Context, tx pgx.Tx) error {
	var rows [][]any
	for index := range l.issues {
		node := &l.issues[index]
		if blockers, crossing := l.blockedBy[index]; crossing {
			for _, blocker := range blockers {
				rows = append(rows, []any{node.key, "blocked_by", l.issues[blocker].key, node.created})
			}
			continue
		}
		for _, before := range node.blockers() {
			rows = append(rows, []any{node.key, "blocked_by", l.projects[node.project].key + "-" + strconv.Itoa(before), node.created})
		}
	}
	return copyRows(ctx, tx, "issue_links", []string{"issue_key", "kind", "target_key", "created_at"}, rows)
}

func (l *layout) writeComponents(ctx context.Context, tx pgx.Tx) error {
	var owners, members [][]any
	for index := range l.issues {
		node := &l.issues[index]
		if len(node.components) == 0 {
			continue
		}
		owners = append(owners, []any{node.key, "explicit", nil, node.created, node.created})
		for _, id := range node.components {
			members = append(members, []any{node.key, l.projects[node.project].key, id})
		}
	}
	if err := copyRows(ctx, tx, "issue_components", []string{"issue_key", "mode", "reason", "created_at", "updated_at"}, owners); err != nil {
		return err
	}
	return copyRows(ctx, tx, "issue_component_members", []string{"issue_key", "project_key", "component_id"}, members)
}

func (l *layout) writePriorities(ctx context.Context, tx pgx.Tx) error {
	if len(l.priorities) == 0 {
		return nil
	}
	by := userActors[0]
	at := Epoch.Add(-6 * time.Hour)
	var nodes, tuples [][]any
	for index, p := range l.priorities {
		attributes := map[string]string{
			"description": "What " + p.title + " is for.",
			"owner":       Login(0),
			"rank":        fmt.Sprintf("s%02d", index+1),
			"title":       p.title,
		}
		nodes = append(nodes, []any{
			"priority", p.id, "priority", "project",
			"live", attributes, at, by, int64(0),
		})
		value := func(kind, value string) []any {
			return []any{"priority", p.id, kind, "value", value, at, by, int64(0), true}
		}
		tuples = append(tuples,
			value("visibility", "project"),
			value("state", "live"),
			value("description", attributes["description"]),
			value("owner", attributes["owner"]),
			value("rank", attributes["rank"]),
			value("title", attributes["title"]))
	}
	for _, p := range l.priorities {
		for _, root := range p.roots {
			node := &l.issues[root]
			tuples = append(tuples, []any{
				"issue", node.key, "advances", "priority", p.id,
				node.created.Add(time.Minute), node.createdBy, int64(0), true,
			})
		}
	}
	if err := copyRows(ctx, tx, "priority_nodes", []string{
		"kind", "id", "supertag", "visibility", "state", "attributes", "made_at", "made_by", "source_event",
	}, nodes); err != nil {
		return err
	}
	return copyRows(ctx, tx, "priority_tuples", []string{
		"from_kind", "from_id", "kind", "to_kind", "to_id", "at", "who", "source_event", "asserted",
	}, tuples)
}

func (l *layout) writeEvents(ctx context.Context, tx pgx.Tx) error {
	if len(l.events) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		create temporary table issuelistseed_events (
			n bigint, issue_key text, seq int, type text, at timestamptz, status text,
			closed_at timestamptz, changed text[], child_key text
		) on commit drop`); err != nil {
		return err
	}
	rows := make([][]any, len(l.events))
	for n, e := range l.events {
		var status, closed, changed, child any
		if e.status != "" {
			status = e.status
		}
		if !e.closed.IsZero() {
			closed = e.closed
		}
		if e.changed != nil {
			changed = e.changed
		}
		if e.child >= 0 {
			child = l.issues[e.child].key
		}
		rows[n] = []any{int64(n), l.issues[e.issue].key, e.seq, e.kind, e.at, status, closed, changed, child}
	}
	if err := copyRows(ctx, tx, "issuelistseed_events", []string{
		"n", "issue_key", "seq", "type", "at", "status", "closed_at", "changed", "child_key",
	}, rows); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, eventsStatement)
	return err
}

const eventsStatement = `
	with written as (
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select p.issue_key, p.seq, p.type,
		       case p.type when 'issue.claimed' then i.claimed_by when 'child.added' then c.created_by else i.created_by end,
		       case p.type
		           when 'child.added' then jsonb_build_object('child_key', p.child_key)
		           when 'issue.claimed' then jsonb_build_object(
		               'key', i.key, 'status', i.status, 'repo', i.repo, 'resolved_repo', coalesce(i.repo, pr.default_repo),
		               'claim', jsonb_build_object('actor', i.claimed_by, 'at', i.claimed_at), 'reason', 'claimed')
		           else jsonb_build_object(
		               'key', i.key, 'project', i.project_key, 'number', i.number, 'title', i.title, 'status', p.status,
		               'priority', i.priority, 'rank', i.rank, 'labels', to_jsonb(i.labels), 'parent', i.parent_key,
		               'blocked_by', coalesce(links.keys, '[]'::jsonb), 'route', i.route, 'repo', i.repo,
		               'assignee', i.assignee, 'claim', null, 'external_links', '[]'::jsonb,
		               'components', case when ic.issue_key is null
		                   then '{"mode":"inherit","ids":[],"unknown":[],"reason":null,"inherited_from":null}'::jsonb
		                   else jsonb_build_object('mode', ic.mode, 'ids', coalesce(members.ids, '[]'::jsonb),
		                       'unknown', '[]'::jsonb, 'reason', ic.reason, 'inherited_from', null) end,
		               'due_date', null, 'created_by', i.created_by, 'created_at', i.created_at, 'updated_at', p.at,
		               'closed_at', p.closed_at, 'primary_artifact_id', '', 'last_seq', p.seq)
		               || case when p.changed is null then '{}'::jsonb else jsonb_build_object('changed', to_jsonb(p.changed)) end
		       end,
		       false, p.at
		from issuelistseed_events p
		join issues i on i.key = p.issue_key
		join projects pr on pr.key = i.project_key
		left join issues c on c.key = p.child_key
		left join issue_components ic on ic.issue_key = i.key
		left join lateral (
			select jsonb_agg(l.target_key order by l.target_key) as keys
			from issue_links l where l.issue_key = i.key and l.kind = 'blocked_by'
		) links on true
		left join lateral (
			select jsonb_agg(m.component_id order by m.component_id) as ids
			from issue_component_members m where m.issue_key = i.key
		) members on true
		order by p.n
		returning id, created_at
	)
	insert into event_delivery_state (id, published_at) select id, created_at from written`

func (l *layout) writePins(ctx context.Context, tx pgx.Tx) error {
	rows := make([][]any, len(l.pins))
	for k, index := range l.pins {
		rows[k] = []any{Login(0), l.issues[index].key, true}
	}
	return copyRows(ctx, tx, "user_issue_state", []string{"login", "issue_key", "pinned"}, rows)
}

// BoardReaders are the logins writeBoard gives read marks, each the same ones: person-0 to
// person-9, the restricted reader person-10 and the walk reader person-11. A token of any of
// person-0 to person-6 therefore counts the same unread issues.
const BoardReaders = 12

// CheckInSession is the session that holds the most check-ins WriteBoard writes
// (Corpus.CheckInSession). No issue of the corpus is claimed by it or routed to it, and the
// listener knows no session of that id.
const CheckInSession = "loadtest-check-ins"

const busiestCheckInEvery = 250

func (l *layout) writeBoard(ctx context.Context, tx pgx.Tx) error {
	if !l.board {
		return nil
	}
	return writeBoard(ctx, tx, &l.corpus)
}

// WriteBoard writes over corpus's projects the open asks, read marks and check-ins Seed writes on
// Tenfold's.
//
// It writes an open ask on each issue whose number is 7 in 85, about ten times the 194 open asks
// production held on 2026-12-24 (GET /api/v1/projects), and for each of BoardReaders a read mark on
// each issue whose number is 3 in 20, at its last_seq where the number is 3 in 40 and one below it
// otherwise. An issue with no event (AccessTree's Eventless, at last_seq 0) gets no mark, so it
// stands for the issue at 0 that unread=true answers to no reader.
//
// An issue whose number is 11 in 50 has a check-in, each in a thread of its own, half of them
// paused and some on closed issues. CheckInSession holds those at 11 in 250, on Tenfold 303 issues
// of P01 and 666 of all projects, more than a page of 250 on either list, and 40 other sessions hold
// the rest, about 65 each. CheckInSession also has a removed check-in on each issue whose number is
// 61 in 125, half of which have another session's check-in, so a reading that keeps the removed ones
// counts too many. These shares stand for no measure of production. An active check-in on an open
// issue comes due, and nothing of the load records a reminder, which only a session's plugin does,
// so no check-in adds an event to the load.
//
// It writes in one transaction and answers corpus with their counts, CheckIns those of
// CheckInSession that are not removed.
func WriteBoard(ctx context.Context, db DB, corpus Corpus) (Corpus, error) {
	tx, err := begin(ctx, db)
	if err != nil {
		return corpus, fmt.Errorf("issuelistseed: begin the board's write: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := writeBoard(ctx, tx, &corpus); err != nil {
		return corpus, fmt.Errorf("issuelistseed: write the board's asks, read marks and check-ins: %w", err)
	}
	return corpus, tx.Commit(ctx)
}

func writeBoard(ctx context.Context, tx pgx.Tx, corpus *Corpus) error {
	keys := corpus.ProjectKeys()
	takeBack, err := facts.LendHandWrittenRows(ctx, tx)
	if err != nil {
		return err
	}
	asked, err := tx.Exec(ctx, `
		insert into asks (issue_key, author, question, state)
		select i.key, '{"kind":"session","id":"loadtest-asker"}'::jsonb, 'Which way does ' || i.key || ' go?', 'open'
		from issues i
		where i.project_key = any($1::text[]) and i.number % 85 = 7
		order by i.key`, keys)
	if err != nil {
		return err
	}
	logins := make([]string, BoardReaders)
	for n := range logins {
		logins[n] = Login(n)
	}
	marked, err := tx.Exec(ctx, `
		insert into user_issue_state (login, issue_key, last_read_seq)
		select r.login, i.key, case when i.number % 40 = 3 then i.last_seq else i.last_seq - 1 end
		from issues i cross join unnest($2::text[]) r (login)
		where i.project_key = any($1::text[]) and i.number % 20 = 3 and i.last_seq > 0
		on conflict (login, issue_key) do update set last_read_seq = excluded.last_read_seq`, keys, logins)
	if err != nil {
		return err
	}
	var held int
	if err := tx.QueryRow(ctx, `
		with planned as materialized (
			select gen_random_uuid() as thread, i.key,
			       $2::text || case when i.number % $3::int = 11 then '' else '-' || i.number / 50 % 50 end as session,
			       case when i.number % 100 = 11 then 'active' else 'paused' end as state
			from issues i where i.project_key = any($1::text[]) and i.number % 50 = 11
			union all
			select gen_random_uuid(), i.key, $2::text, 'removed'
			from issues i where i.project_key = any($1::text[]) and i.number % 125 = 61
		), threads as (
			insert into comments (id, issue_key, author, body)
			select p.thread, p.key, jsonb_build_object('kind', 'session', 'id', p.session), 'Where ' || p.key || ' stands.'
			from planned p order by p.key, p.state
		), written as (
			insert into check_ins (issue_key, thread_id, owner_login, session_id, prompt, interval_hours, state, anchor_at, created_at, updated_at)
			select p.key, p.thread, $4, p.session, 'Report here.', 2, p.state, now(), now(), now()
			from planned p order by p.key, p.state
			returning session_id, state
		)
		select count(*) from written where session_id = $2::text and state <> 'removed'`,
		keys, CheckInSession, busiestCheckInEvery, Login(0)).Scan(&held); err != nil {
		return err
	}
	if err := takeBack(ctx); err != nil {
		return err
	}
	corpus.OpenAsks, corpus.ReadMarks = int(asked.RowsAffected()), int(marked.RowsAffected())
	corpus.CheckInSession, corpus.CheckIns = CheckInSession, held
	return nil
}

const changedAfterStatement = `
	select e.id from events e join issues i on i.key = e.issue_key
	where i.project_key = any($1::text[])
	order by e.id offset $2 limit 1`
