package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

// issueListDB is what the issue list's seed and its read-back go through: loadgen
// seed-issue-lists' own connection, or a store's pool in its test.
type issueListDB interface {
	issuelistseed.DB
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// issueListCounts are the issue list's corpus as the database holds it once seeded, read back by
// SQL (readIssueListCounts) rather than taken from the corpus the seed answered.
type issueListCounts struct {
	// Projects are the corpus's projects in its order, each with its issues and open issues, and
	// Issues and Open their sums.
	Projects     []issuelistseed.ProjectSize
	Issues, Open int
	// Events are the events of the corpus's issues.
	Events int
	// LargestSubtree is how many issues stand below the root of the corpus's largest subtree, the
	// root not counted, and Deepest how many links below its root the deepest issue stands.
	LargestSubtree, Deepest int
	// Priorities are the live priorities' lists, the largest first: the corpus's issues that
	// advance each by a relation of their own or of an issue above them, and the open ones among
	// them; Advancing is how many issues advance any.
	Priorities []issuelistseed.PriorityList
	Advancing  int
}

// The statements readIssueListCounts reads the corpus back with. $1 is the corpus's projects, and
// $2 the most links a walk follows: one past the deepest a write allows (refs.IssueDepthCap), so
// a deeper tree would show.
const (
	issueListProjectsStatement = `
		select p.key, count(i.key), count(i.key) filter (where i.closed_at is null)
		from projects p left join issues i on i.project_key = p.key
		where p.key = any($1::text[]) group by p.key`
	issueListEventsStatement = `
		select count(*) from events e join issues i on i.key = e.issue_key where i.project_key = any($1::text[])`
	// issueListBelowStatement counts the issues below the issue $1 names.
	issueListBelowStatement = `
		with recursive below as (
			select c.key, 1 as depth from issues c where c.parent_key = $1
			union all
			select c.key, b.depth + 1 from issues c join below b on c.parent_key = b.key where b.depth < $2
		)
		select count(*) from below`
	issueListDeepestStatement = `
		with recursive walk as (
			select key, 0 as depth from issues where parent_key is null and project_key = any($1::text[])
			union all
			select c.key, w.depth + 1 from walk w join issues c on c.parent_key = w.key where w.depth < $2
		)
		select coalesce(max(depth), 0) from walk`
	// issueListAdvancingStatement reads each live priority's list as the listing's advances filter
	// reads it (the newest tuple of each issue and priority, asserted, to a live priority, carried
	// down the parent links), and, as the row of the empty id, the issues that advance any.
	issueListAdvancingStatement = `
		with recursive stated as (
			select distinct on (t.from_id, t.to_id) t.from_id as key, t.to_id as priority, t.asserted
			from priority_tuples t
			where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority'
			order by t.from_id, t.to_id, t.seq desc
		), live as (
			select s.key, s.priority from stated s
			join priority_nodes n on n.kind = 'priority' and n.id = s.priority and n.state = 'live'
			where s.asserted
		), spread as (
			select key, priority, 0 as depth from live
			union all
			select c.key, s.priority, s.depth + 1 from spread s join issues c on c.parent_key = s.key where s.depth < $2
		), corpus as (
			select s.key, s.priority, i.closed_at is null as open
			from spread s join issues i on i.key = s.key where i.project_key = any($1::text[])
		)
		select priority, count(distinct key), count(distinct key) filter (where open) from corpus group by priority
		union all
		select '', count(distinct key), 0 from corpus`
)

// readIssueListCounts reads corpus's counts back from the database db reaches.
func readIssueListCounts(ctx context.Context, db issueListDB, corpus issuelistseed.Corpus) (issueListCounts, error) {
	projects := corpus.ProjectKeys()
	walk := refs.IssueDepthCap + 1
	var c issueListCounts
	rows, err := db.Query(ctx, issueListProjectsStatement, projects)
	if err != nil {
		return c, fmt.Errorf("count the issue list's issues by project: %w", err)
	}
	counted, err := pgx.CollectRows(rows, pgx.RowToStructByPos[issuelistseed.ProjectSize])
	if err != nil {
		return c, fmt.Errorf("count the issue list's issues by project: %w", err)
	}
	byKey := make(map[string]issuelistseed.ProjectSize, len(counted))
	for _, p := range counted {
		byKey[p.Key] = p
	}
	for _, key := range projects {
		p := byKey[key]
		p.Key = key
		c.Projects = append(c.Projects, p)
		c.Issues += p.Issues
		c.Open += p.Open
	}
	if err := db.QueryRow(ctx, issueListEventsStatement, projects).Scan(&c.Events); err != nil {
		return c, fmt.Errorf("count the issue list's events: %w", err)
	}
	if err := db.QueryRow(ctx, issueListBelowStatement, corpus.LargestSubtree, walk).Scan(&c.LargestSubtree); err != nil {
		return c, fmt.Errorf("count the issues below %s: %w", corpus.LargestSubtree, err)
	}
	if err := db.QueryRow(ctx, issueListDeepestStatement, projects, walk).Scan(&c.Deepest); err != nil {
		return c, fmt.Errorf("read the issue list's deepest issue: %w", err)
	}
	if rows, err = db.Query(ctx, issueListAdvancingStatement, projects, walk); err != nil {
		return c, fmt.Errorf("read the priorities' lists: %w", err)
	}
	lists, err := pgx.CollectRows(rows, pgx.RowToStructByPos[issuelistseed.PriorityList])
	if err != nil {
		return c, fmt.Errorf("read the priorities' lists: %w", err)
	}
	for _, list := range lists {
		if list.ID == "" {
			c.Advancing = list.Issues
			continue
		}
		c.Priorities = append(c.Priorities, list)
	}
	slices.SortFunc(c.Priorities, func(a, b issuelistseed.PriorityList) int {
		return cmp.Or(b.Issues-a.Issues, strings.Compare(a.ID, b.ID))
	})
	return c, nil
}

// lines are the counts as loadgen seed-issue-lists prints them, beside the corpus's named root.
func (c issueListCounts) lines(corpus issuelistseed.Corpus) []string {
	projects := make([]string, len(c.Projects))
	for i, p := range c.Projects {
		projects[i] = fmt.Sprintf("%s %d (%d open)", p.Key, p.Issues, p.Open)
	}
	priorities := make([]string, len(c.Priorities))
	for i, p := range c.Priorities {
		priorities[i] = fmt.Sprintf("%s %d (%d open)", p.ID, p.Issues, p.Open)
	}
	return []string{
		fmt.Sprintf("%d issues (%d open) and %d events in %d projects: %s", c.Issues, c.Open, c.Events, len(c.Projects), strings.Join(projects, ", ")),
		fmt.Sprintf("%d issues below %s; the deepest issue %d levels below its root", c.LargestSubtree, corpus.LargestSubtree, c.Deepest),
		fmt.Sprintf("%d issues advance a priority: %s", c.Advancing, strings.Join(priorities, ", ")),
	}
}

// issueListProfiles are the corpora loadgen seed-issue-lists seeds, by the word -profile names:
// production's shape at its sizes, and at ten times the data for the /api/v2 list's measurement
// (R7), which the issue list's Job's v2-explain mode seeds.
var issueListProfiles = map[string]issuelistseed.Profile{
	issuelistseed.Production.String(): issuelistseed.Production,
	issuelistseed.Tenfold.String():    issuelistseed.Tenfold,
}

// seedIssueLists writes the issue list's corpus at profile on the database db reaches, keeps the
// corpus it answers in corpusOut, which the placeholders of the issue list's route mix read, and
// reads its counts back.
func seedIssueLists(ctx context.Context, db issueListDB, profile issuelistseed.Profile, corpusOut string) (issuelistseed.Corpus, issueListCounts, error) {
	corpus, err := issuelistseed.Seed(ctx, db, profile)
	if err != nil {
		return corpus, issueListCounts{}, err
	}
	b, err := json.MarshalIndent(corpus, "", " ")
	if err != nil {
		return corpus, issueListCounts{}, err
	}
	if err := os.WriteFile(corpusOut, append(b, '\n'), 0o644); err != nil {
		return corpus, issueListCounts{}, fmt.Errorf("write the issue list's corpus: %w", err)
	}
	counts, err := readIssueListCounts(ctx, db, corpus)
	return corpus, counts, err
}

// writeRestrictedReader makes issueListRestrictedReader the restricted reader of corpus, in one
// transaction on the database db reaches: a people row of a restricted member, and that person on
// the access list of restrictedReaderProject's project, the row access.AddPrincipal inserts but
// with no project.access_changed event, as cmd/dispatch-seed writes its restricted reader.
// Every project of the corpus is public, and a restricted member sees a public project only by its
// owner or its access list (store.PersonSeesProjectSQL), so the reader sees that project alone.
// It reads what the reader sees as Dispatch resolves a request in its identity header, a person
// with no agent and no list of projects (access.VisibleProjectsSQL, which access.Resolve runs), and
// refuses, writing nothing, unless that is the one project, naming what the reader sees. It
// answers the project.
func writeRestrictedReader(ctx context.Context, db issueListDB, corpus issuelistseed.Corpus) (issuelistseed.ProjectSize, error) {
	project := restrictedReaderProject(corpus)
	if project.Key == "" {
		return project, errors.New("no project of the issue list's corpus holds an issue, so the restricted reader has none to see")
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return project, fmt.Errorf("write the restricted reader %s: %w", issueListRestrictedReader, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	at := issuelistseed.Epoch.Add(-48 * time.Hour)
	if _, err := tx.Exec(ctx, `
		insert into people (email, signed_in_at, member_kind) values ($1, $2, 'restricted')
		on conflict (email) do nothing`, issueListRestrictedReader, at); err != nil {
		return project, fmt.Errorf("write the restricted reader %s: %w", issueListRestrictedReader, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into project_access (project_key, principal_kind, principal, added_by, added_at)
		values ($1, 'person', $2, jsonb_build_object('kind', 'user', 'id', $3::text), $4)`,
		project.Key, issueListRestrictedReader, issuelistseed.Login(0), at); err != nil {
		return project, fmt.Errorf("list the restricted reader %s on %s: %w", issueListRestrictedReader, project.Key, err)
	}
	var sees []string
	var restricted, private, listed bool
	if err := tx.QueryRow(ctx, access.VisibleProjectsSQL(), issueListRestrictedReader, false, false, []string(nil)).
		Scan(&sees, &restricted, &private, &listed); err != nil {
		return project, fmt.Errorf("read what the restricted reader %s sees: %w", issueListRestrictedReader, err)
	}
	if !slices.Equal(sees, []string{project.Key}) {
		return project, fmt.Errorf("the restricted reader %s sees %s, want %s alone", issueListRestrictedReader, strings.Join(sees, ", "), project.Key)
	}
	if err := tx.Commit(ctx); err != nil {
		return project, fmt.Errorf("write the restricted reader %s: %w", issueListRestrictedReader, err)
	}
	return project, nil
}

// runSeedIssueLists is `loadgen seed-issue-lists`, which `stack.sh seed --corpus issue-lists` runs
// first on the database the seed builds, once the selected Dispatch build's boot has migrated it
// and while that Dispatch serves it: the issue list's corpus (issuelistseed.Seed at the profile
// -profile names, issuelistseed.Production by default, the one body the issue list's tests seed
// too), over a direct connection to Postgres, kept in $LOADTEST_ROOT/issue-list-corpus.json, and
// then the counts it reads back by SQL; at Tenfold, which c-v2-tenfold reads, the restricted reader
// too (writeRestrictedReader), whose project it prints.
func runSeedIssueLists(args []string) error {
	fs := flag.NewFlagSet("seed-issue-lists", flag.ExitOnError)
	var ef endpointFlags
	ef.register(fs)
	corpusOut := fs.String("corpus-out", "", "where the corpus is written, which the {il_...} placeholders of a route read (default $LOADTEST_ROOT/"+issueListCorpusFileName+")")
	profileName := fs.String("profile", issuelistseed.Production.String(), "the corpus's profile: "+issuelistseed.Production.String()+" (production's shape at its sizes) or "+issuelistseed.Tenfold.String()+" (at ten times the data, 163,710 issues)")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	profile, ok := issueListProfiles[*profileName]
	if !ok {
		return fmt.Errorf("-profile %q is neither %s nor %s", *profileName, issuelistseed.Production, issuelistseed.Tenfold)
	}
	if *corpusOut == "" {
		*corpusOut = filepath.Join(loadtestRoot(), issueListCorpusFileName)
	}
	ep, err := ef.resolve()
	if err != nil {
		return err
	}
	if ep.pg == "" {
		return errors.New("no Postgres URL: the stack's stack.json names none, and -pg was not given")
	}
	ctx := context.Background()
	if err := checkStack(ctx, ep); err != nil {
		return err
	}
	conn, err := pgx.Connect(ctx, ep.pg)
	if err != nil {
		return fmt.Errorf("connect to Postgres for the issue list's corpus: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	corpus, counts, err := seedIssueLists(ctx, conn, profile, *corpusOut)
	if err != nil {
		return err
	}
	for _, line := range counts.lines(corpus) {
		fmt.Printf("seed-issue-lists: %s\n", line)
	}
	if profile == issuelistseed.Tenfold {
		project, err := writeRestrictedReader(ctx, conn, corpus)
		if err != nil {
			return err
		}
		fmt.Printf("seed-issue-lists: the restricted reader %s sees %s alone (%d issues, %d open)\n", issueListRestrictedReader, project.Key, project.Issues, project.Open)
	}
	fmt.Printf("seed-issue-lists: the corpus in %s\n", *corpusOut)
	return nil
}
