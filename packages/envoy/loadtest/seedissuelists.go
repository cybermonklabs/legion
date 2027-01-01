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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/issuelistseed"
)

type issueListDB interface {
	issuelistseed.DB
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type issueListCounts struct {
	Projects                []issuelistseed.ProjectSize
	Issues, Open            int
	Events                  int
	LargestSubtree, Deepest int
	Priorities              []issuelistseed.PriorityList
	Advancing               int
}

const (
	issueListProjectsStatement = `
		select p.key, count(i.key), count(i.key) filter (where i.closed_at is null)
		from projects p left join issues i on i.project_key = p.key
		where p.key = any($1::text[]) group by p.key`
	issueListEventsStatement = `
		select count(*) from events e join issues i on i.key = e.issue_key where i.project_key = any($1::text[])`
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

var issueListProfiles = map[string]issuelistseed.Profile{
	issuelistseed.Production.String(): issuelistseed.Production,
	issuelistseed.Tenfold.String():    issuelistseed.Tenfold,
	issuelistseed.Tenth.String():      issuelistseed.Tenth,
}

func issueListProfile(name string, issues int) (issuelistseed.Profile, error) {
	profile, ok := issueListProfiles[name]
	if !ok {
		return issuelistseed.Profile{}, fmt.Errorf("-profile %q is none of %s, %s and %s", name, issuelistseed.Production, issuelistseed.Tenfold, issuelistseed.Tenth)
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
	if err := tx.QueryRow(ctx, access.VisibleProjectsSQL, issueListRestrictedReader, false, false, []string(nil), false, nil).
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
		if err := tx.QueryRow(ctx, access.VisibleProjectsSQL, r.person, false, r.agent, []string(nil), false, nil).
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

const seedIssueListsHelp = `With -issues n, each of production's 25 projects P01 to P25 holds its issues, open issues, trees and
priority lists scaled from 17,502 to n, and the projects' sizes sum to n: at n = 178,440, P01 holds
77,057. From 163,710 issues on, the two large subtrees are those of -profile tenfold, 8,690 and 5,250
issues below their roots, and the open asks and read marks of -profile tenfold are written too. An n
whose P01 would hold more than 147,763 issues, the most whose ranks keep their numbers' order, is
refused, so n goes up to about 342,000. -issues takes no -profile but production.

"stack.sh seed --corpus issue-list-scale" runs it with -issues, and asks -plan-only before it drops a
seed.`

func runSeedIssueLists(args []string) error {
	fs := newCommandFlagSet("seed-issue-lists", flag.ExitOnError)
	var ef endpointFlags
	ef.register(fs)
	corpusOut := fs.String("corpus-out", "", "where the corpus is written, which the {il_...} placeholders of a route read (default $LOADTEST_ROOT/"+issueListCorpusFileName+")")
	profileName := fs.String("profile", issuelistseed.Production.String(), "the corpus's profile: "+issuelistseed.Production.String()+" (production's shape at its sizes), "+issuelistseed.Tenfold.String()+" (at ten times the data, 163,710 issues) or "+issuelistseed.Tenth.String()+" (at a tenth of its size, 1,750 issues, to try the harness; the login must own the tables)")
	issues := fs.Int("issues", 0, "the corpus's issues: issuelistseed.ProductionAt of this many, production's 25 projects scaled to it (default 0: issuelistseed.Production, 17,502 issues)")
	planOnly := fs.Bool("plan-only", false, "refuse a corpus that cannot be written, and write nothing: no database is read")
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
	if *planOnly {
		return profile.Check()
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
