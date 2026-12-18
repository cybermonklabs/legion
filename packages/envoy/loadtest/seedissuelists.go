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

// issueListProfile is the profile `loadgen seed-issue-lists` seeds: with -issues n above 0,
// issuelistseed.ProductionAt(n), Production's shape at that many issues, which the stack's corpus
// issue-list-scale seeds for the continuation cost run; else the profile -profile names
// (issueListProfiles). An unknown profile, a negative count, and -issues beside a -profile other
// than production are refused.
func issueListProfile(name string, issues int) (issuelistseed.Profile, error) {
	profile, ok := issueListProfiles[name]
	if !ok {
		return issuelistseed.Profile{}, fmt.Errorf("-profile %q is neither %s nor %s", name, issuelistseed.Production, issuelistseed.Tenfold)
	}
	switch {
	case issues < 0:
		return issuelistseed.Profile{}, fmt.Errorf("-issues %d is no count of issues", issues)
	case issues == 0:
		return profile, nil
	case profile != issuelistseed.Production:
		return issuelistseed.Profile{}, fmt.Errorf("-issues %d seeds ProductionAt(%d), Production's shape at that many issues, and takes no -profile %s", issues, issues, name)
	}
	return issuelistseed.ProductionAt(issues), nil
}

// seedIssueLists writes the issue list's corpus at profile on the database db reaches, keeps the
// corpus it answers in corpusOut (writeIssueListCorpus), which the placeholders of the issue list's
// route mix read, and reads its counts back.
func seedIssueLists(ctx context.Context, db issueListDB, profile issuelistseed.Profile, corpusOut string) (issuelistseed.Corpus, issueListCounts, error) {
	corpus, err := issuelistseed.Seed(ctx, db, profile)
	if err != nil {
		return corpus, issueListCounts{}, err
	}
	if err := writeIssueListCorpus(corpusOut, corpus); err != nil {
		return corpus, issueListCounts{}, err
	}
	counts, err := readIssueListCounts(ctx, db, corpus)
	return corpus, counts, err
}

// writeIssueListCorpus writes corpus to path as issue-list-corpus.json holds it.
func writeIssueListCorpus(path string, corpus issuelistseed.Corpus) error {
	b, err := json.MarshalIndent(corpus, "", " ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		return fmt.Errorf("write the issue list's corpus: %w", err)
	}
	return nil
}

// writeRestrictedReader makes issueListRestrictedReader the restricted reader of corpus, in one
// transaction on the database db reaches: a people row of a restricted member, and that person on
// the access list of restrictedReaderProject's project, the row access.AddPrincipal inserts but
// with no project.access_changed event, as cmd/dispatch-seed writes its restricted reader.
// A restricted member sees a project, public or private, only by its owner or its access list
// (store.PersonSeesProjectSQL), so the reader sees that project alone, and the private project
// that writePrivateProject makes afterwards, which is never the reader's, changes nothing for it.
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

// privateProjectStatement picks the Tenfold seed's private project (writePrivateProject): of the
// corpus's projects $4, the largest $1 and the restricted reader's $2 left out, the one of fewest
// issues, then the least key, under one of whose issues an issue of the largest project sits that,
// by that issue or one above it within $5 links (refs.IssueDepthCap), both advances the largest
// priority $3 (its newest relation asserted, the priority live) and, with no priority of its own,
// resolves priority 0 (the nearest issue above it with one). A reader who may not read the project
// reads that issue with neither, on both routes of the mix, so the counts of priority=0 and of
// advances= cut a chain at the private project. It answers no row where no project lies so: in the
// grouped layout an issue of the largest project hangs under an issue of another project only
// where the swap of a group's halves (issuelistseed's swapHalves) moved one of the two, so a
// project at the end of every group's list, past the swaps' reach, never does.
const privateProjectStatement = `
	with recursive above as (
		select c.key, c.priority, h.project_key as project, h.key as at, h.priority as at_priority, 1 as depth
		from issues c join issues h on h.key = c.parent_key
		where c.project_key = $1 and h.project_key <> $1 and h.project_key <> $2 and h.project_key = any($4::text[])
		union all
		select a.key, a.priority, a.project, p.key, p.priority, a.depth + 1
		from above a join issues b on b.key = a.at join issues p on p.key = b.parent_key
		where a.depth < $5
	), stated as (
		select distinct on (t.from_id) t.from_id as key, t.asserted
		from priority_tuples t
		where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority' and t.to_id = $3
		order by t.from_id, t.seq desc
	), advancing as (
		select a.project from above a join stated s on s.key = a.at
		where s.asserted and exists (
			select 1 from priority_nodes n where n.kind = 'priority' and n.id = $3 and n.state = 'live')
	), resolving as (
		select distinct on (a.key) a.project, a.at_priority
		from above a where a.priority is null and a.at_priority is not null
		order by a.key, a.depth
	)
	select p.key from projects p
	where p.key in (select project from advancing) and p.key in (select project from resolving where at_priority = 0)
	order by (select count(*) from issues i where i.project_key = p.key), p.key collate "C"
	limit 1`

// writePrivateProject makes one project of corpus private, in one transaction on the database db
// reaches, for the readers of c-v2-tenfold's mix (v2Reader): the project privateProjectStatement
// picks, its visibility private and v2EveryProjectReader's person alone on its access list, the
// rows access.SetVisibility and access.AddPrincipal write but with no project.access_changed
// event, as cmd/dispatch-seed makes its private projects. person-0 stays its owner, as of every
// project of the corpus, since the stack's writes go through person-0's identity header. It reads
// what each reader sees as Dispatch resolves it (access.VisibleProjectsSQL, which access.Resolve
// runs): each of the people's own tokens (v2OutsideReader, routePeople), an agent credential that
// lists no project, every project but that one; the pinner, person-0, and v2EveryProjectReader's
// person, each in the identity header, every project. It refuses, writing nothing, unless each
// reader sees that, naming what it sees, and where no project lies as privateProjectStatement
// asks. It answers the project.
func writePrivateProject(ctx context.Context, db issueListDB, corpus issuelistseed.Corpus) (issuelistseed.ProjectSize, error) {
	if len(corpus.Priorities) == 0 {
		return issuelistseed.ProjectSize{}, errors.New("the issue list's corpus holds no priority, so no private project can cut its advances= chains")
	}
	largest := corpus.Priorities[0].ID
	var key string
	err := db.QueryRow(ctx, privateProjectStatement, corpus.LargestProject, restrictedReaderProject(corpus).Key, largest,
		corpus.ProjectKeys(), refs.IssueDepthCap).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return issuelistseed.ProjectSize{}, fmt.Errorf("no project of the issue list's corpus but %s and the restricted reader's holds an issue under which an issue of %s both advances %s and resolves priority 0, so no private project would cut a chain", corpus.LargestProject, corpus.LargestProject, largest)
	}
	if err != nil {
		return issuelistseed.ProjectSize{}, fmt.Errorf("pick the issue list's private project: %w", err)
	}
	var project issuelistseed.ProjectSize
	if i := slices.IndexFunc(corpus.Projects, func(p issuelistseed.ProjectSize) bool { return p.Key == key }); i >= 0 {
		project = corpus.Projects[i]
	}
	listed := v2EveryProjectReader.person
	tx, err := db.Begin(ctx)
	if err != nil {
		return project, fmt.Errorf("make %s private: %w", key, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `update projects set visibility = 'private' where key = $1`, key); err != nil {
		return project, fmt.Errorf("make %s private: %w", key, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into project_access (project_key, principal_kind, principal, added_by, added_at)
		values ($1, 'person', $2, jsonb_build_object('kind', 'user', 'id', $3::text), $4)`,
		key, listed, issuelistseed.Login(0), issuelistseed.Epoch.Add(-48*time.Hour)); err != nil {
		return project, fmt.Errorf("list %s on %s: %w", listed, key, err)
	}
	var every []string
	if err := tx.QueryRow(ctx, `select coalesce(array_agg(key order by key collate "C"), '{}') from projects`).Scan(&every); err != nil {
		return project, fmt.Errorf("read the projects: %w", err)
	}
	others := slices.DeleteFunc(slices.Clone(every), func(k string) bool { return k == key })
	type reader struct {
		what, person string
		agent        bool
		want         []string
	}
	readers := make([]reader, 0, routePeople+2)
	for n := range routePeople {
		readers = append(readers, reader{routePerson(n) + "'s own token", routePerson(n), v2OutsideReader.identity == identityToken, others})
	}
	readers = append(readers,
		reader{corpus.PinnedBy + " in the identity header", corpus.PinnedBy, false, every},
		reader{listed + " in the identity header", listed, false, every})
	for _, r := range readers {
		var sees []string
		var restricted, private, held bool
		if err := tx.QueryRow(ctx, access.VisibleProjectsSQL(), r.person, false, r.agent, []string(nil)).
			Scan(&sees, &restricted, &private, &held); err != nil {
			return project, fmt.Errorf("read what %s sees: %w", r.what, err)
		}
		if !slices.Equal(sees, r.want) {
			return project, fmt.Errorf("with %s private, %s sees %s, want %s", key, r.what, strings.Join(sees, ", "), strings.Join(r.want, ", "))
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return project, fmt.Errorf("make %s private: %w", key, err)
	}
	return project, nil
}

// runSeedIssueLists is `loadgen seed-issue-lists`, which `stack.sh seed --corpus issue-lists` runs
// first on the database the seed builds, once the selected Dispatch build's boot has migrated it
// and while that Dispatch serves it: the issue list's corpus (issuelistseed.Seed at the profile
// -profile names, issuelistseed.Production by default, the one body the issue list's tests seed
// too, or with -issues at ProductionAt of that count, as `stack.sh seed --corpus
// issue-list-scale` runs it), over a direct connection to Postgres, kept in
// $LOADTEST_ROOT/issue-list-corpus.json, and then the counts it reads back by SQL; at Tenfold,
// which c-v2-tenfold reads, the restricted reader too (writeRestrictedReader) and then the private
// project (writePrivateProject), whose key the corpus file then keeps as private_project, which
// routes-INFRA-7548-v2-tenfold.counts.sql's check of the private projects reads; it prints both
// projects.
func runSeedIssueLists(args []string) error {
	fs := flag.NewFlagSet("seed-issue-lists", flag.ExitOnError)
	var ef endpointFlags
	ef.register(fs)
	corpusOut := fs.String("corpus-out", "", "where the corpus is written, which the {il_...} placeholders of a route read (default $LOADTEST_ROOT/"+issueListCorpusFileName+")")
	profileName := fs.String("profile", issuelistseed.Production.String(), "the corpus's profile: "+issuelistseed.Production.String()+" (production's shape at its sizes) or "+issuelistseed.Tenfold.String()+" (at ten times the data, 163,710 issues)")
	issues := fs.Int("issues", 0, "the corpus's issues: issuelistseed.ProductionAt of this many, production's 25 projects scaled to it (default 0: issuelistseed.Production, 17,502 issues)")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	profile, err := issueListProfile(*profileName, *issues)
	if err != nil {
		return err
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
		private, err := writePrivateProject(ctx, conn, corpus)
		if err != nil {
			return err
		}
		corpus.PrivateProject = private.Key
		if err := writeIssueListCorpus(*corpusOut, corpus); err != nil {
			return err
		}
		fmt.Printf("seed-issue-lists: the private project %s (%d issues, %d open), on whose list %s stands alone: the people's own tokens see every project but it\n", private.Key, private.Issues, private.Open, v2EveryProjectReader.person)
	}
	fmt.Printf("seed-issue-lists: the corpus in %s\n", *corpusOut)
	return nil
}
