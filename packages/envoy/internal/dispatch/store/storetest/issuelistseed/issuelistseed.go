// Package issuelistseed writes the corpus Dispatch's issue list is measured and tested on
// (dispatch://INFRA-7548, plan task 1): production's projects, issue trees, priorities and
// per-issue fields at production's sizes of 2026-12-03 (Production), scaled to any count of
// issues (ProductionAt) and at ten times the data (Tenfold), a tree of two projects, one of them
// private, for the access rule and the descendants filter (AccessTree), and one project of any
// size in Production's per-issue shape for the streamed listing (Scale). The api package's issue
// list tests and the built-server tests of cmd/dispatch seed it into a database of their own, the
// load test's seed of the stack (`loadgen seed-issue-lists`) calls the same body on its pool, and a
// copy of the package builds in the tree of the base commit, whose tests run against it there.
//
// It writes every row by COPY or by set-based SQL (insert ... select over the rows it copied), in
// the shapes the server's own writers write those rows, and through no Go writer of the server, so
// every value a trigger keeps from these rows is the value the trigger kept, as on a deployment: in
// particular it never writes a kept column that a trigger or a boot fill owns, such as an issue's
// newest event id, and it writes last_seq, last_event_at and last_event_at_seq as the broker's
// append keeps them for the events it writes (events.Broker.QueueAppend), and an issue's task
// progress as the boot's reconciliation leaves it (issueColumns). The fixture freezes the SQL
// and JSON shapes shared with the base server, without importing its domain packages, so the
// same corpus builds against both versions.
//
// What each row holds is decided in Go first (layout.go) from the profile and each issue's key
// alone, nothing drawn at random, so every run writes the same corpus: the same keys, statuses,
// parents, fields and moments, and events in the same order. The rows the routes write beside
// these that no issue list reads are left out: no issue has a document, an ask or a comment, or
// the graph node its create writes (graphstore), no project has its project.created event, no
// architecture import appends its events, and no priority's write appends its ownerless
// `priority.updated` (the store's own write appends none either). Seed vacuums nothing: a caller
// that reads plans over the corpus runs `vacuum (analyze)` once it is written, as listseed's
// callers do.
package issuelistseed

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// DB is what Seed writes through: a store's pool (store.Pool) and a plain pgx pool are both one.
// Seed writes the whole corpus in one transaction, so a seed that fails leaves nothing behind.
type DB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// Profile is a corpus Seed writes: Production, ProductionAt(n), Tenfold, AccessTree or Scale(n).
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
	// AccessTree is a tree 6 levels deep of 900 issues under one root in project PA, a part of it
	// in project PB, which is private: person-0 owns both, person-1 is on PB's access list and
	// person-2, a full member, is not, so PB is hidden from person-2 alone. An issue of PA at depth 3
	// or 5 can hang under one of PB, which hangs under one of PA. Beside the tree, a chain of
	// 32 links in PA, the deepest a write allows; one of the tree's leaves has no
	// event. Its issues carry Production's per-issue fields.
	AccessTree = Profile{name: "access-tree"}
)

// Scale is one project, PS, of n issues in Production's per-issue shape, its trees and priority
// lists Production's scaled to n (scaleLayout). For the streamed listing's tests at 7,558 and
// 75,580 issues. Its issues' ranks keep their numbers' order up to maxRankedNumber (147,763)
// issues, and Seed refuses a larger n.
func Scale(n int) Profile { return Profile{name: "scale", issues: n} }

// ProductionAt is Production's shape at n issues (productionAtLayout): its 25 projects P01 to P25,
// each holding its production size scaled from 17,502 to n, the sizes summing to n, and its open
// issues, trees and priority lists Production's scaled to n as Scale's are. Its largest
// project's ranks keep their numbers' order up to maxRankedNumber (147,763) issues, and Seed
// refuses an n whose P01 would hold more.
func ProductionAt(n int) Profile { return Profile{name: "production-at", issues: n} }

// String names the profile as the corpus does.
func (p Profile) String() string {
	if p.name == "scale" || p.name == "production-at" {
		return fmt.Sprintf("%s(%d)", p.name, p.issues)
	}
	return p.name
}

// Corpus names what Seed wrote, so a test or the load mix reads by key and never by a search. A
// field a profile has no issue for is empty. The load harness writes it as issue-list-corpus.json.
type Corpus struct {
	Profile string `json:"profile"`
	// Projects are the profile's projects in the order it makes them, the largest first, with the
	// issues and open issues each holds.
	Projects []ProjectSize `json:"projects"`
	Issues   int           `json:"issues"`
	Open     int           `json:"open"`
	// Events is how many events the issues have.
	Events int `json:"events"`

	// LargestProject is the profile's largest project; the other four are Production's projects of
	// 2,243 and 108 issues, of 49 issues (the largest of 12 to 49) and of one issue.
	LargestProject  string `json:"largest_project"`
	ProjectOf2243   string `json:"project_of_2243,omitempty"`
	ProjectOf108    string `json:"project_of_108,omitempty"`
	ProjectOf12To49 string `json:"project_of_12_to_49,omitempty"`
	OneIssueProject string `json:"one_issue_project,omitempty"`

	// LargestSubtree is the root of the profile's largest tree, with LargestSubtreeIssues issues
	// below it (the root not counted): Production's subtree of 869, Tenfold's of 8,690. Subtree869
	// and Subtree525 are the roots of the subtrees of 869 and 525 issues (the root not counted),
	// DeepTree the root of a tree whose deepest issue is 6 levels below it, and ParentOf20 an issue
	// with exactly 20 children. ThreeBelowRoot is an issue 3 levels below its root, with children of
	// its own, and Leaf an issue with no child: in Production, Tenfold and Scale both are in the
	// largest tree, in AccessTree in its tree.
	LargestSubtree       string `json:"largest_subtree,omitempty"`
	LargestSubtreeIssues int    `json:"largest_subtree_issues,omitempty"`
	Subtree869           string `json:"subtree_869,omitempty"`
	Subtree525           string `json:"subtree_525,omitempty"`
	DeepTree             string `json:"deep_tree,omitempty"`
	ParentOf20           string `json:"parent_of_20,omitempty"`
	ThreeBelowRoot       string `json:"three_below_root,omitempty"`
	Leaf                 string `json:"leaf"`

	// Priorities are the profile's priorities, the largest list first, with the issues and open
	// issues each list holds; OpenListPriority is the largest of them whose open list holds 100 to
	// 600 issues, which `?advances=<id>&open=true` answers in 100 KB to 1 MB.
	Priorities       []PriorityList `json:"priorities"`
	OpenListPriority string         `json:"open_list_priority,omitempty"`

	// Keys are 100 issue keys spread evenly over the profile's issues, for `key=`.
	Keys []string `json:"keys"`
	// ChangedAfter is the id of the event at 90% of the issues' event log, in id order: a
	// `changed_after` read from it answers the issues changed in the newest tenth of the log.
	ChangedAfter int64 `json:"changed_after"`
	// AfterEveryUpdate is a moment after every issue's updated_at, which `updated_since` finds
	// nothing after.
	AfterEveryUpdate time.Time `json:"after_every_update"`
	// UpdatedWindow and ClosedWindow hold the newest tenth of the issues' updated_at and of the
	// done issues' closed_at (newestTenth), which `updated_from` and `updated_to`, and
	// `closed_from` and `closed_to`, read from them answer.
	UpdatedWindow Window `json:"updated_window"`
	ClosedWindow  Window `json:"closed_window"`
	// PinnedBy pins Pinned open issues (`?pinned=true`).
	PinnedBy string `json:"pinned_by"`
	Pinned   int    `json:"pinned"`

	// AccessTree's own: Root is the root of its 903 issues, HiddenMiddle an issue of the private
	// project whose parent AboveHidden and child VisibleChild are of the public one, ChainTop and
	// ChainEnd the top of the chain and its issue refs.IssueDepthCap links below the top, and
	// Eventless the issue with no event. Owner owns both projects, Member is on the private
	// project's access list and Outsider, a full member, is not.
	//
	// Its priorities through the private project: HiddenMiddle holds one of its own, which
	// VisibleChild and VisibleGrandchild below it, holding none, inherit; PriorityTop, of the public
	// project, holds one, and HiddenLink below it, of the private project, BelowHiddenLink below
	// that and UnderBelowHiddenLink below that, of the public project, all holding none, inherit it.
	// BlockedByHidden and BlockedThrice are roots of the public project with no child, the first
	// blocked by HiddenMiddle alone and the second by HiddenMiddle, AboveHidden and PriorityTop.
	// StatingChild, of the public project under HiddenMiddle, holds a priority of its own, and
	// BelowStatingChild below it, holding none, inherits it. RestatingChild, of the public project
	// under HiddenLink, holds none.
	//
	// Its `advances` relations: AboveHidden and PriorityTop state access-01, which VisibleChild,
	// BelowHiddenLink and the issues below them inherit through the private project, and which
	// RestatingChild states too; HiddenLink states access-03, which BelowHiddenLink and the issues
	// below it inherit from the private project itself; and StatingChild states access-02, which
	// BelowStatingChild inherits from it alone.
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

	// LargestProjectReader is Tenfold's walk reader, a restricted member on LargestProject's
	// access list alone (the constant LargestProjectReader); empty in every other profile.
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
	var l *layout
	switch {
	case profile == Production:
		l = productionLayout()
	case profile == Tenfold:
		l = tenfoldLayout()
	case profile == AccessTree:
		l = accessTreeLayout()
	case profile.name == "scale" && profile.issues > maxRankedNumber:
		return Corpus{}, fmt.Errorf("issuelistseed: %s holds more than %d issues, the most whose ranks keep their numbers' order", profile, maxRankedNumber)
	case profile.name == "scale" && profile.issues > 0:
		l = scaleLayout(profile.issues)
	case profile.name == "production-at" && profile.issues > 0 && productionAtSizes(profile.issues)[0] > maxRankedNumber:
		return Corpus{}, fmt.Errorf("issuelistseed: %s's largest project holds more than %d issues, the most whose ranks keep their numbers' order", profile, maxRankedNumber)
	case profile.name == "production-at" && profile.issues > 0:
		l = productionAtLayout(profile.issues)
	default:
		return Corpus{}, fmt.Errorf("issuelistseed: no profile %s", profile)
	}
	return seed(ctx, db, profile, l)
}

// seed is Seed's body over profile's layout l.
func seed(ctx context.Context, db DB, profile Profile, l *layout) (Corpus, error) {
	l.count()
	tx, err := db.Begin(ctx)
	if err != nil {
		return Corpus{}, fmt.Errorf("issuelistseed: begin the seed of %s: %w", profile, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, step := range []struct {
		what  string
		write func(context.Context, pgx.Tx) error
	}{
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

// copyRows writes rows into table by COPY and fails unless every one landed.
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

// writePeople writes person-0 to person-9 as people who have signed in, as
// store.PgPeopleStore.Record writes one (full members, the column's default), leaving a row
// someone signed in under before as it was.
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

// writeProjects writes the projects, each with person-0 as its default assignee, whom the insert
// trigger (projects_owner_from_default) makes its owner, as a project the route makes, and
// next_number past its issues, so a write to it after the seed numbers on from them.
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

// writeAccess makes AccessTree's private project private and names its member on its access list,
// as access.SetVisibility and access.AddPrincipal store the two writes: the project row's
// visibility, the access list's row, the project's two project.access_changed events under its own
// seq, and the server's record of each (project_access_changes). Its owner is person-0 already,
// whom the project row's trigger made its owner, so the transfer (access.SetOwner) would write
// nothing. The events come before every issue's, as the two writes came before the issues.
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
			insert into events (project_key, seq, type, actor, payload, notify, published_at, created_at)
			select $1, change.seq, 'project.access_changed', $3::jsonb,
			       jsonb_build_object('project', $1::text, 'change', change.name), false, change.at, change.at
			from (values (1, $4::text, $6::timestamptz), (2, $5::text, $6::timestamptz + interval '1 minute')) change (seq, name, at)
			order by change.seq
			returning id, seq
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

// writeLargestProjectReader writes the walk reader, LargestProjectReader, where the profile names
// it (Tenfold: Corpus.LargestProjectReader), on its largest project (listLargestProjectReader).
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
	tx, err := db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("issuelistseed: begin the walk reader's write: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := listLargestProjectReader(ctx, tx, corpus.LargestProject); err != nil {
		return fmt.Errorf("issuelistseed: write the walk reader %s on %s: %w", LargestProjectReader, corpus.LargestProject, err)
	}
	return tx.Commit(ctx)
}

// listLargestProjectReader writes LargestProjectReader as a restricted member who has signed in,
// on the access list of project alone, the rows access.AddPrincipal inserts but with no
// project.access_changed event and no record of it, as loadgen seed-issue-lists writes its
// restricted reader: an event would take a seq of the project's own, and the rows Seed writes
// beside it would move. A restricted member sees a project, public or private, only by its owner
// or its access list, so the reader sees that project alone.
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

// writeArchitecture writes each project's architecture model: one source, one snapshot and its six
// components, the tables an explicit attachment's ids are read against (cmd/dispatch-seed's
// writeArchitecture writes the same three).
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

// issueColumns are the columns writeIssues copies, in its rows' order. The search vector and the
// title lexemes are the insert trigger's (issues_search), as on every write.
//
// tasks_done, tasks_total and tasks_version are 0, 0 and 0, the values Dispatch's boot writes on an
// issue with no primary document, which no issue of the corpus has, and writeTaskProgressRules
// stamps each count as the boot's own write does. The boot's reconciliation
// (docs.Service.RunTaskProgressReconciliation) counts again and writes every issue whose
// tasks_version is distinct from its primary document's latest version number, 0 for an issue
// with none, or whose count no stamp vouches for (docs.TaskProgressDrift), so a deployment's rows
// hold the reconciled values after any boot, and its boot writes almost nothing. Left null, they
// made every boot of a fresh copy of the corpus write every issue again, 17,502 updates of
// Production's, inside the first minute of the window a load step measures. An issue counted with
// no task item answers `tasks: null`, as one not yet counted does (0069_issue_task_progress), so
// no answer of the issue list changes.
var issueColumns = []string{
	"key", "project_key", "number", "title", "status", "labels", "parent_key", "route", "created_by",
	"created_at", "updated_at", "closed_at", "last_seq", "rank", "priority", "assignee", "claimed_by",
	"claimed_at", "repo", "last_event_at", "last_event_at_seq", "tasks_done", "tasks_total",
	"tasks_version",
}

// replanAfter is how many issues writeIssues copies before it has the server plan the issue
// triggers' statements again.
const replanAfter = 1000

// writeIssues copies every issue in the order they were made, so the table's pages hold them in
// that order as a deployment's do, in two COPY statements with `discard plans` between them. Each
// issue's insert runs the table's row triggers (the search vector, the embedding queue, the search
// coverage), whose statements the session plans once and keeps: planned on an empty database, and
// over embeddings, which storetest's template keeps without statistics (embeddingsStatistics),
// they read the whole of a table that grows with every issue, and the copy's time grows with the
// square of the issues: Production's 17,502 took 44 s in the issue pod, and 13 s with the plans
// made again after the first thousand. The first statement copies the first replanAfter issues
// whose every issue above them is among them too, so each parent key's foreign key, checked at the
// end of its statement, finds its parent; the second copies the rest, in the same order. A child
// copied before its parent in one statement lands, for the same reason.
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
	if _, err := tx.Exec(ctx, `discard plans`); err != nil {
		return fmt.Errorf("plan the issue triggers again: %w", err)
	}
	return copyIssues(ctx, tx, after)
}

// copyIssues is copyRows into issues, written out so that the copy names the issues table by
// literal: the guard of an issue's status, labels and parent (api's statusLabelsOrParentWriters)
// reads a CopyFrom into pgx.Identifier{"issues"} as such a write.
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

// taskProgressRule is the rule a stored task count was read by that this build's server trusts
// (docs.TaskProgressRule). The seed's own test (TestTheSeedLeavesNoTaskProgressForTheBootToWrite)
// reads the server's drift predicate, so a change of the server's rule fails it.
const taskProgressRule = "paragraph-task-markers-v1"

// writeTaskProgressRules writes each issue's row of issue_task_progress_rules, the stamp a writer
// of the server records beside a count it wrote: the issue's tasks_version and taskProgressRule.
// The boot's reconciliation counts again every issue whose count no such row vouches for
// (docs.TaskProgressDrift), so without the rows every boot of the seeded corpus writes every issue
// again, inside the window a load step measures. The load harness seeds beside a server built at a
// base whose schema can predate the table (20261209152803); such a server's drift predicate reads
// no stamp, so there the seed writes none.
func (l *layout) writeTaskProgressRules(ctx context.Context, tx pgx.Tx) error {
	var stamps bool
	if err := tx.QueryRow(ctx, `select to_regclass('issue_task_progress_rules') is not null`).Scan(&stamps); err != nil || !stamps {
		return err
	}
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

// writeLinks copies the blocked_by links: an issue that draws them (issue.blockers) is blocked
// by the issues 1, 3, 7 and 12 numbers before it in its project, as many as it draws and its
// project holds, each link made with the issue; an issue AccessTree blocks across its projects
// (layout.blockedBy) is blocked by those issues in their place.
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

// writeComponents copies each explicit attachment and its members, as writeIssueComponents in the
// api package writes them: the attachment's row, mode explicit, and a member row for each id of
// the project's model.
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

// writePriorities writes each priority as prioritystore.Create writes one, its node row and the
// tuples that state its visibility, its state and each attribute in name order, all by person-0,
// with ranks in the order of the profile's priorities; then each tree root's `advances` relation
// as prioritystore.Advance appends it, a minute after the root was made, by the root's writer.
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

// writeEvents writes every issue's events (layout.planEvents) in one statement, in the order of the
// layout's log, so their ids rise with their moments: the plan is copied into a temporary table,
// and one insert reads it with the issues it names, each event under its issue with its seq,
// published (as listseed's are, so a server with NATS publishes no backlog), and with the payload
// the route that appends it writes: a whole-issue event (issue.created, issue.updated,
// issue.closed) holds the issue's row as that event left it (model.IssueEventPayload: its status,
// closed_at, updated_at and last_seq at the event, every other field as written, its blocked_by
// links and its own component attachment) and the fields it changed; an issue.claimed the issue's
// claim (model.IssueClaimEventPayload); a child.added the child's key. Each is by the issue's
// writer, a claim by its claimer, a child.added by the child's writer.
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

// eventsStatement is writeEvents' insert.
const eventsStatement = `
	insert into events (issue_key, seq, type, actor, payload, notify, published_at, created_at)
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
	       false, p.at, p.at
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
	order by p.n`

// writePins writes person-0's pins, as the pin route writes a person's row of an issue.
func (l *layout) writePins(ctx context.Context, tx pgx.Tx) error {
	rows := make([][]any, len(l.pins))
	for k, index := range l.pins {
		rows[k] = []any{Login(0), l.issues[index].key, true}
	}
	return copyRows(ctx, tx, "user_issue_state", []string{"login", "issue_key", "pinned"}, rows)
}

// changedAfterStatement reads the id of the event $2 places into the id order of the events of
// the issues of projects $1.
const changedAfterStatement = `
	select e.id from events e join issues i on i.key = e.issue_key
	where i.project_key = any($1::text[])
	order by e.id offset $2 limit 1`
