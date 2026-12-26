package seedissueshape

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

var seedActor = model.Actor{Kind: "user", ID: "shape-seed"}

const shapeActor = `{"kind":"user","id":"shape-seed"}`

type seeder struct {
	database      *store.Store
	fileStore     files.Store
	broker        *events.Broker
	now           time.Time
	written       written
	indexTime     time.Duration
	issues        map[string]*seedIssue
	shaped        map[string]bool
	placeholders  map[string]int
	architectures map[string][2]int64
	cites         citing
	bare          bool
	form          versions.Form
}

type written struct {
	Issues      int   `json:"issues"`
	Artifacts   int   `json:"artifacts"`
	Versions    int   `json:"versions"`
	Indexed     int   `json:"indexed_documents"`
	Primaries   int   `json:"other_issues_primary_documents"`
	Objects     int   `json:"served_objects"`
	ObjectBytes int64 `json:"served_object_bytes"`
	// UnmeasuredJSON counts the served JSON file versions the shapes give no gzip size for, whose
	// bytes are text of that size whose gzip size no capture measured.
	UnmeasuredJSON int `json:"served_json_without_gzip_size"`
	Filler         int `json:"filler_issues,omitempty"`
	FillerLinks    int `json:"filler_links,omitempty"`
}

func newSeeder(database *store.Store, fileStore files.Store) *seeder {
	return &seeder{database: database, fileStore: fileStore, broker: events.NewBroker(), now: time.Now().UTC().Truncate(time.Second),
		issues: map[string]*seedIssue{}, placeholders: map[string]int{}, architectures: map[string][2]int64{}, cites: citingItems}
}

type seedIssue struct {
	key, project   string
	number         int
	title          string
	parent         *string
	blockedBy      []string
	createdAt      time.Time
	status         string
	priority       *int
	repo, assignee *string
	closedAt       *time.Time
	labels         int
	createdBy      string
	claim          *seedClaim
	route          *string
	tasks          *[3]int
	links          map[string]int
}

type seedClaim struct {
	actor string
	at    time.Time
}

func (s *seeder) seed(ctx context.Context, shapes []Shape) error {
	form, err := versions.ReadForm(ctx, s.database.Pool)
	if err != nil {
		return err
	}
	s.form = form
	if err := s.writeNamed(ctx, shapes); err != nil {
		return err
	}
	var filler []Shape
	for index, shape := range shapes {
		if shape.filler {
			filler = append(filler, shape)
			continue
		}
		if err := s.inTransaction(ctx, func(tx pgx.Tx) error { return s.writeShape(ctx, tx, shape) }); err != nil {
			return fmt.Errorf("shape %d (%s): %w", index+1, shapeName(shape), err)
		}
	}
	if err := s.writeFiller(ctx, filler); err != nil {
		return err
	}
	if err := s.datedProjects(ctx); err != nil {
		return err
	}
	if err := testdb.ExecSetupMaintenance(ctx, s.database.Pool, `analyze`); err != nil {
		return fmt.Errorf("analyze the seeded database: %w", err)
	}
	return nil
}

func (s *seeder) datedProjects(ctx context.Context) error {
	if _, err := s.database.Pool.Exec(ctx, `
		update projects p set created_at = d.at
		from (select project_key, min(at) as at from (
			select project_key, created_at as at from issues
			union all
			select project_key, created_at from artifacts where project_key is not null
		) c group by project_key) d
		where p.key = d.project_key and d.at < p.created_at`); err != nil {
		return fmt.Errorf("date each project by its earliest issue or document: %w", err)
	}
	return nil
}

func shapeName(shape Shape) string {
	if shape.Key != "" {
		return shape.Key
	}
	if len(shape.Artifacts) > 0 {
		a := shape.Artifacts[0]
		return fmt.Sprintf("%s's %s and %d more artifacts", a.Owner, a.Name, len(shape.Artifacts)-1)
	}
	return "an empty shape"
}

func (s *seeder) inTransaction(ctx context.Context, write func(pgx.Tx) error) error {
	tx, err := s.database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := write(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

func (s *seeder) writeNamed(ctx context.Context, shapes []Shape) error {
	projects := []string{}
	project := func(key string) {
		if key != "" && !slices.Contains(projects, key) {
			projects = append(projects, key)
		}
	}
	defaultRepos := []string{}
	order := []string{}
	shaped := map[string]bool{}
	s.shaped = shaped
	for _, shape := range shapes {
		if shape.Key == "" {
			continue
		}
		project(shape.project())
		project(shape.sourcesProject())
		if f := shape.Facts; f != nil {
			if f.ProjectDefaultRepo && !slices.Contains(defaultRepos, shape.project()) {
				defaultRepos = append(defaultRepos, shape.project())
			}
			if slices.ContainsFunc(f.Ancestors, func(a AncestorFacts) bool { return !a.SameProject }) {
				project(ancestorProject)
			}
		}
		s.issues[shape.Key], order = s.shapedIssue(shape), append(order, shape.Key)
		shaped[shape.Key] = true
	}
	for _, shape := range shapes {
		for _, a := range shape.Artifacts {
			kind, owner := a.owner(ownerIssue, shape.Key)
			switch kind {
			case ownerProject:
				project(owner)
			case ownerIssue:
				ownerProject, _, _ := splitKey(owner)
				project(ownerProject)
				at := s.now
				if a.CreatedAt != nil {
					at = a.CreatedAt.UTC()
				}
				if held, ok := s.issues[owner]; !ok {
					s.issues[owner], order = s.newIssue(owner, at), append(order, owner)
				} else if !shaped[owner] && at.Before(held.createdAt) {
					held.createdAt = at
				}
			}
		}
	}
	named := make([]seedIssue, 0, len(order))
	for _, key := range order {
		named = append(named, *s.issues[key])
	}
	return s.inTransaction(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			insert into projects (key, name, default_assignee, default_repo)
			select k, 'Issue shape ' || k, 'shape-seed', case when k = any($2::text[]) then 'repo-default-' || lower(k) end
			from unnest($1::text[]) k`, projects, defaultRepos); err != nil {
			return fmt.Errorf("create the projects: %w", err)
		}
		if err := s.writeIssues(ctx, tx, named); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			update projects p set next_number = n.next
			from (select project_key, max(number) + 1 as next from issues where project_key = any($1) group by project_key) n
			where p.key = n.project_key`, projects); err != nil {
			return fmt.Errorf("move each project's next number past its named issues: %w", err)
		}
		return s.writeRoster(ctx, tx, shapes, s.issues)
	})
}

func (s *seeder) newIssue(key string, at time.Time) *seedIssue {
	project, number, _ := splitKey(key)
	return &seedIssue{key: key, project: project, number: number, title: "Issue shape " + key, createdAt: at,
		status: "triage", createdBy: shapeActor}
}

func (s *seeder) shapedIssue(shape Shape) *seedIssue {
	issue := s.newIssue(shape.Key, shape.createdAt(s.now))
	f := shape.Facts
	if claim := shape.Claim; claim != nil {
		actor := model.Actor{Kind: claim.Kind, ID: claim.Holder}
		if claim.Kind == "person" {
			actor.Kind = "user"
		}
		encoded, _ := json.Marshal(actor)
		if f != nil && f.Claim != nil && len(f.Claim.Actor) > 0 {
			encoded = f.Claim.Actor
		}
		issue.claim = &seedClaim{actor: string(encoded), at: issue.createdAt}
	}
	if shape.Route != "" {
		route := "session:" + shape.Route
		if f != nil && f.Route != nil && f.Route.Form == "role" {
			route = "role:" + shape.Route
		}
		issue.route = &route
	}
	if f != nil {
		s.factsIssue(issue, f, shape.primaryNewest())
		issue.links = f.ExternalLinks
	}
	return issue
}

func appended(model.Event) {}

func (s Shape) sourcesProject() string {
	if s.SourcesProject != "" {
		return s.SourcesProject
	}
	return s.project()
}

func (s Shape) createdAt(now time.Time) time.Time {
	if s.CreatedAt != nil {
		return s.CreatedAt.UTC()
	}
	return now
}

func (issue seedIssue) payload() (string, error) {
	var claim *model.IssueClaim
	if issue.claim != nil {
		claim = &model.IssueClaim{At: issue.claim.at}
		if actor := decodedActor(issue.claim.actor); actor != nil {
			claim.Actor = *actor
		}
	}
	labels := make([]string, issue.labels)
	for index := range labels {
		labels[index] = "label-" + strconv.Itoa(index+1)
	}
	blockedBy := issue.blockedBy
	if blockedBy == nil {
		blockedBy = []string{}
	}
	payload, err := json.Marshal(model.NewIssueEventPayload(model.Issue{
		Key: issue.key, Project: issue.project, Number: issue.number, Title: issue.title, Status: issue.status,
		Priority: issue.priority, Rank: "U", Labels: labels, Parent: issue.parent, BlockedBy: blockedBy, Claim: claim,
		Assignee: issue.assignee, ExternalLinks: issue.externalLinks(), Route: issue.route, Repo: issue.repo,
		CreatedBy: decodedActor(issue.createdBy), CreatedAt: issue.createdAt, UpdatedAt: issue.createdAt,
		ClosedAt: issue.closedAt, LastSeq: 1,
	}, model.ReferenceChanges{}))
	if err != nil {
		return "", fmt.Errorf("encode the issue.created of %s: %w", issue.key, err)
	}
	return string(payload), nil
}

func (issue seedIssue) externalLinks() []model.ExternalLink {
	links := []model.ExternalLink{}
	for _, kind := range slices.Sorted(maps.Keys(issue.links)) {
		for range issue.links[kind] {
			links = append(links, model.ExternalLink{URL: fmt.Sprintf("https://example.com/%s/%d", issue.key, len(links)+1), Kind: kind})
		}
	}
	return links
}

func (s *seeder) writeIssues(ctx context.Context, tx pgx.Tx, issues []seedIssue) error {
	if len(issues) == 0 {
		return nil
	}
	var keys, projects, titles, statuses, createdBy, claims []string
	var parents, routes, repos, assignees []*string
	var numbers, labels []int
	var priorities, done, total, versions []*int
	var created []time.Time
	var claimed, closed []*time.Time
	payloads := make([]string, 0, len(issues))
	var linked, targets, linkKeys, urls, kinds []string
	for _, issue := range issues {
		keys, projects, titles = append(keys, issue.key), append(projects, issue.project), append(titles, issue.title)
		numbers, created = append(numbers, issue.number), append(created, issue.createdAt)
		parents, routes = append(parents, issue.parent), append(routes, issue.route)
		statuses, priorities, repos = append(statuses, issue.status), append(priorities, issue.priority), append(repos, issue.repo)
		assignees, closed, labels = append(assignees, issue.assignee), append(closed, issue.closedAt), append(labels, issue.labels)
		createdBy = append(createdBy, issue.createdBy)
		for _, target := range issue.blockedBy {
			linked, targets = append(linked, issue.key), append(targets, target)
		}
		for _, link := range issue.externalLinks() {
			linkKeys, urls, kinds = append(linkKeys, issue.key), append(urls, link.URL), append(kinds, link.Kind)
		}
		var claimedAt *time.Time
		claim := ""
		if issue.claim != nil {
			claim, claimedAt = issue.claim.actor, &issue.claim.at
		}
		claims, claimed = append(claims, claim), append(claimed, claimedAt)
		var tasks [3]*int
		if issue.tasks != nil {
			tasks = [3]*int{&issue.tasks[0], &issue.tasks[1], &issue.tasks[2]}
		}
		done, total, versions = append(done, tasks[0]), append(total, tasks[1]), append(versions, tasks[2])
		payload, err := issue.payload()
		if err != nil {
			return err
		}
		payloads = append(payloads, payload)
	}
	if _, err := tx.Exec(ctx, `
		insert into issues (key, project_key, number, title, parent_key, status, priority, repo, assignee, closed_at, labels,
		                    created_by, created_at, updated_at, rank, claimed_by, claimed_at, route,
		                    tasks_done, tasks_total, tasks_version, last_seq, last_event_at, last_event_at_seq)
		select k, p, n, t, parent, status, priority::smallint, repo, assignee, closed,
		       array(select 'label-' || l from generate_series(1, labels) l), by::jsonb, at, at, 'U',
		       nullif(claim, '')::jsonb, claimed, route, done, total, tv, 1, at, 1
		from unnest($1::text[], $2::text[], $3::int[], $4::text[], $5::text[], $6::text[], $7::int[], $8::text[], $9::text[],
		            $10::timestamptz[], $11::int[], $12::text[], $13::timestamptz[], $14::text[], $15::timestamptz[], $16::text[],
		            $17::int[], $18::int[], $19::int[])
		     as i(k, p, n, t, parent, status, priority, repo, assignee, closed, labels, by, at, claim, claimed, route, done, total, tv)`,
		keys, projects, numbers, titles, parents, statuses, priorities, repos, assignees, closed, labels, createdBy, created,
		claims, claimed, routes, done, total, versions); err != nil {
		return fmt.Errorf("create %d issues: %w", len(keys), err)
	}
	var stamps bool
	if err := tx.QueryRow(ctx, `select pg_catalog.to_regclass('public.issue_task_progress_rules') is not null`).Scan(&stamps); err != nil {
		return fmt.Errorf("find the task count stamps: %w", err)
	}
	if stamps {
		if _, err := tx.Exec(ctx, `
			insert into issue_task_progress_rules (issue_key, counted_version, rule)
			select k, tv, $3 from unnest($1::text[], $2::int[]) as i(k, tv) where tv is not null`,
			keys, versions, docs.TaskProgressRule); err != nil {
			return fmt.Errorf("stamp the task counts of %d issues: %w", len(keys), err)
		}
	}
	notify := s.broker.Notify(model.Event{Type: "issue.created", Actor: seedActor})
	if _, err := tx.Exec(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select k, 1, 'issue.created', $4::jsonb, p::jsonb, $5, at
		from unnest($1::text[], $2::text[], $3::timestamptz[]) as e(k, p, at)`,
		keys, payloads, created, shapeActor, notify); err != nil {
		return fmt.Errorf("append the issue.created of %d issues: %w", len(keys), err)
	}
	if len(linked) > 0 {
		if _, err := tx.Exec(ctx, `
			insert into issue_links (issue_key, kind, target_key, created_at)
			select k, 'blocked_by', t, i.created_at from unnest($1::text[], $2::text[]) l(k, t) join issues i on i.key = l.k`,
			linked, targets); err != nil {
			return fmt.Errorf("block the issues the issues block: %w", err)
		}
	}
	if len(linkKeys) > 0 {
		if _, err := tx.Exec(ctx, `
			insert into issue_external_links (issue_key, url, kind) select * from unnest($1::text[], $2::text[], $3::text[])`,
			linkKeys, urls, kinds); err != nil {
			return fmt.Errorf("write %d external links: %w", len(linkKeys), err)
		}
	}
	s.written.Issues += len(keys)
	return nil
}

func allocate(ctx context.Context, tx pgx.Tx, project string, count int) (int, error) {
	var first int
	err := tx.QueryRow(ctx, `update projects set next_number = next_number + $2 where key = $1 returning next_number - $2`,
		project, count).Scan(&first)
	if err != nil {
		return 0, fmt.Errorf("take %d issue numbers of %s: %w", count, project, err)
	}
	return first, nil
}

func (s Shape) hasSources() bool {
	return s.CitingDocuments > 0 || s.Comments.Items > 0 || s.Messages.Items > 0 || s.Asks.Items > 0
}

func (s *seeder) writeShape(ctx context.Context, tx pgx.Tx, shape Shape) error {
	artifacts := shape.Artifacts
	if shape.aggregate() {
		artifacts = shape.aggregateArtifacts()
	}
	if shape.Key == "" {
		return s.writeArtifacts(ctx, tx, artifacts, "", "", s.now, func(written []writtenArtifact, reviewAsks map[string]string) error {
			return s.writeReviewedAsks(ctx, tx, written, reviewAsks)
		})
	}
	at := shape.createdAt(s.now)
	made, err := s.writeOtherIssues(ctx, tx, shape, at)
	if err != nil {
		return err
	}
	if err := s.writeIssueFacts(ctx, tx, shape, at, made); err != nil {
		return err
	}
	planned := shape.plannedAsks()
	if comments := shape.OwnComments - replies(planned); comments > 0 {
		if _, err := tx.Exec(ctx, `
			insert into comments (issue_key, author, body)
			select $1, $2::jsonb, 'Comment ' || n || ' on the shaped issue.' from generate_series(1, $3) n`,
			shape.Key, shapeActor, comments); err != nil {
			return fmt.Errorf("write the issue's own comments: %w", err)
		}
	}
	if err := s.writeArtifacts(ctx, tx, artifacts, ownerIssue, shape.Key, at, func(written []writtenArtifact, reviewAsks map[string]string) error {
		return s.writeAsks(ctx, tx, shape, planned, at, written, reviewAsks)
	}); err != nil {
		return err
	}
	if made.host == "" {
		return nil
	}
	return s.writeSources(ctx, tx, made.host, []Shape{shape})
}

func (s *seeder) writeSources(ctx context.Context, tx pgx.Tx, host string, shapes []Shape) error {
	for _, step := range sourceSteps(host, shapes, s.cites) {
		if _, err := tx.Exec(ctx, step.statement, step.args...); err != nil {
			return fmt.Errorf("%s: %w", step.what, err)
		}
	}
	return s.appendAskOpenings(ctx, tx, host, "open the citing asks",
		`select id::text, question from asks where issue_key = $1 order by id`, host)
}

func (s Shape) childGroups() []*ChildGroup {
	if s.Facts == nil {
		return nil
	}
	groups := make([]*ChildGroup, 0, s.Children)
	for index := range s.Facts.Children {
		for range s.Facts.Children[index].N {
			if len(groups) < s.Children {
				groups = append(groups, &s.Facts.Children[index])
			}
		}
	}
	return groups
}

func (s *seeder) writeOtherIssues(ctx context.Context, tx pgx.Tx, shape Shape, at time.Time) (madeIssues, error) {
	tree := shape.subtree()
	hosts, blockers, needs := 0, 0, 0
	if shape.hasSources() {
		hosts = 1
	}
	if shape.Facts != nil {
		blockers = shape.Facts.BlockedBy
	}
	groups := shape.childGroups()
	for _, g := range groups {
		needs = max(needs, g.Needs)
	}
	needed := max(needs-shape.BlockedIssues-max(tree.Size-1, 0), 0)
	count := hosts + tree.Size + shape.BlockedIssues + blockers + needed
	if count == 0 {
		return madeIssues{}, nil
	}
	project := shape.sourcesProject()
	first, err := allocate(ctx, tx, project, count)
	if err != nil {
		return madeIssues{}, err
	}
	key := func(place int) string { return project + "-" + strconv.Itoa(first+place) }
	issues := make([]seedIssue, 0, count)
	add := func(place int, title string, parent *string, blockedBy []string) {
		issue := *s.newIssue(key(place), at)
		issue.title, issue.parent, issue.blockedBy = title, parent, blockedBy
		issues = append(issues, issue)
	}
	var made madeIssues
	if hosts == 1 {
		made.host = key(0)
		add(0, "Sources citing "+shape.Key, nil, nil)
	}
	target := shape.Key
	for n := range tree.Size {
		place := hosts + n
		var parent string
		switch {
		case n < shape.Children:
			parent = target
		case n < shape.Children+tree.Depth-1:
			parent = key(place - 1)
			if n == shape.Children {
				parent = key(hosts)
			}
		default:
			parent = key(hosts)
		}
		add(place, "Under "+shape.Key, &parent, nil)
	}
	var blocked, subtree, extra []string
	for n := range shape.BlockedIssues {
		place := hosts + tree.Size + n
		add(place, "Blocked by "+shape.Key, nil, []string{target})
		blocked = append(blocked, key(place))
	}
	for n := range blockers {
		place := hosts + tree.Size + shape.BlockedIssues + n
		add(place, "Blocking "+shape.Key, nil, nil)
		made.blockers = append(made.blockers, key(place))
	}
	for n := range needed {
		place := hosts + tree.Size + shape.BlockedIssues + blockers + n
		add(place, "Needed by a child of "+shape.Key, nil, nil)
		extra = append(extra, key(place))
	}
	for n := range tree.Size {
		subtree = append(subtree, key(hosts+n))
	}
	for child, g := range groups {
		issue := &issues[hosts+child]
		issue.status, issue.links = cmp.Or(g.Status, issue.status), g.Links
		if len(g.Claim) > 0 && !isNull(g.Claim) {
			issue.claim = &seedClaim{actor: string(g.Claim), at: at}
		}
		others := slices.DeleteFunc(slices.Clone(subtree), func(k string) bool { return k == issue.key })
		issue.blockedBy = slices.Concat(blocked, others, extra)[:g.Needs]
	}
	if err := s.writeIssues(ctx, tx, issues); err != nil {
		return madeIssues{}, err
	}
	return made, s.writePrimaries(ctx, tx, issues, at)
}

func (s *seeder) writePrimaries(ctx context.Context, tx pgx.Tx, issues []seedIssue, at time.Time) error {
	artifacts := make([]Artifact, 0, len(issues))
	for _, issue := range issues {
		artifacts = append(artifacts, Artifact{Name: "spec", Filename: "spec.md", Kind: "doc", OwnerKind: ownerIssue, Owner: issue.key,
			Primary: true, Versions: 1})
	}
	s.written.Primaries += len(artifacts)
	return s.writeArtifacts(ctx, tx, artifacts, ownerIssue, "", at, nil)
}

func (s *seeder) appendAskOpenings(ctx context.Context, tx pgx.Tx, issueKey, what, statement string, args ...any) error {
	rows, err := tx.Query(ctx, statement, args...)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	opened, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ ID, Question string }])
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	issue := issueKey
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		for _, ask := range opened {
			if err := s.broker.QueueAppend(b, model.Event{
				IssueKey: &issue, Type: "ask.opened", Actor: seedActor,
				Payload: model.NewAskEventPayload(model.Ask{
					ID: ask.ID, IssueKey: &issue, Author: seedActor, Question: ask.Question, State: "open",
				}, model.ReferenceChanges{}, ""),
			}, appended); err != nil {
				return fmt.Errorf("append the opening of ask %s: %w", ask.ID, err)
			}
		}
		return nil
	})
}

const versionBatch = 20000

type fillerVersions struct {
	ids             []string
	numbers         []int
	markdown        []bool
	sizes           []int64
	sources         []string
	createdAt       []time.Time
	authors         []string
	summaries, mime []*string
	named           []bool
}

func (f *fillerVersions) add(id string, version plannedVersion, at time.Time) {
	f.ids, f.numbers = append(f.ids, id), append(f.numbers, version.number)
	f.markdown, f.sizes = append(f.markdown, version.markdown), append(f.sizes, version.size)
	f.sources, f.createdAt = append(f.sources, version.source), append(f.createdAt, at)
	f.authors, f.summaries = append(f.authors, version.authors), append(f.summaries, version.summary)
	f.mime, f.named = append(f.mime, version.storedMime), append(f.named, version.named)
}

func (f *fillerVersions) slice(start, end int) fillerVersions {
	return fillerVersions{
		ids: f.ids[start:end], numbers: f.numbers[start:end], markdown: f.markdown[start:end], sizes: f.sizes[start:end],
		sources: f.sources[start:end], createdAt: f.createdAt[start:end], authors: f.authors[start:end],
		summaries: f.summaries[start:end], mime: f.mime[start:end], named: f.named[start:end],
	}
}

const fillerStatement = `
	insert into artifact_versions (artifact_id, number, markdown, content, mime, size, sha256, authors, summary, named, created_at)
	select v.id, v.number,
	       case when v.md then repeat('x', v.size::int) end,
	       case when not v.md and v.source = 'row' then convert_to(repeat('x', v.size::int), 'UTF8') end,
	       v.mime,
	       case when not v.md then v.size end,
	       case when v.md or v.source = 'none' then null
	            when v.source = 'row' then encode(sha256(convert_to(repeat('x', v.size::int), 'UTF8')), 'hex')
	            else encode(sha256(convert_to('unserved ' || v.id::text || ' ' || v.number, 'UTF8')), 'hex') end,
	       v.authors::jsonb, v.summary, v.named, v.at
	from unnest($1::uuid[], $2::int[], $3::bool[], $4::bigint[], $5::text[], $6::text[], $7::timestamptz[], $8::text[],
	            $9::text[], $10::bool[])
	     as v(id, number, md, size, mime, source, at, authors, summary, named)`

type servedVersion struct {
	id, name string
	at       time.Time
	version  plannedVersion
}

type writtenArtifact struct {
	Artifact
	id, ref, ownerKind, owner string
	createdAt                 time.Time
}

func (s *seeder) writeArtifacts(ctx context.Context, tx pgx.Tx, artifacts []Artifact, ownerKind, owner string, at time.Time,
	asks func(written []writtenArtifact, reviewAsks map[string]string) error) error {
	written, err := s.writeArtifactRows(ctx, tx, artifacts, ownerKind, owner, at)
	if err != nil {
		return err
	}
	reviewAsks := map[string]string{}
	if asks != nil {
		if err := asks(written, reviewAsks); err != nil {
			return err
		}
	}
	if err := s.writeApprovalRequests(ctx, tx, written, reviewAsks); err != nil {
		return err
	}
	if err := s.writeReviews(ctx, tx, written, reviewAsks, false); err != nil {
		return err
	}
	if err := s.writeVersions(ctx, tx, written); err != nil {
		return err
	}
	if err := s.writeReviews(ctx, tx, written, reviewAsks, true); err != nil {
		return err
	}
	return s.indexDocuments(ctx, tx, written)
}

func (s *seeder) writeArtifactRows(ctx context.Context, tx pgx.Tx, artifacts []Artifact, ownerKind, owner string, at time.Time) ([]writtenArtifact, error) {
	if len(artifacts) == 0 {
		return nil, nil
	}
	var ids, slugs, names, kinds, creators []string
	var issueKeys, projectKeys, sessions, roles []*string
	var primaries []bool
	var created []time.Time
	written := make([]writtenArtifact, 0, len(artifacts))
	for _, a := range artifacts {
		kind, holder := a.owner(ownerKind, owner)
		id := uuid.NewString()
		var issueKey, projectKey, session, role *string
		switch kind {
		case ownerIssue:
			project, _, _ := splitKey(holder)
			issueKey, projectKey = &holder, &project
		case ownerProject:
			projectKey = &holder
		case ownerSession:
			session = &holder
		}
		if a.Role != "" {
			role = &a.Role
		}
		createdAt := at
		if a.CreatedAt != nil {
			createdAt = a.CreatedAt.UTC()
		}
		creator := shapeActor
		if a.Facts != nil {
			creator = actorJSON(a.Facts.CreatedBy, shapeActor)
		}
		ids, slugs, names, kinds = append(ids, id), append(slugs, a.Name), append(names, a.Filename), append(kinds, a.Kind)
		issueKeys, projectKeys, sessions, roles = append(issueKeys, issueKey), append(projectKeys, projectKey), append(sessions, session), append(roles, role)
		primaries, created, creators = append(primaries, a.Primary), append(created, createdAt), append(creators, creator)
		written = append(written, writtenArtifact{Artifact: a, id: id, ref: refKey(kind, holder, a.Name), ownerKind: kind, owner: holder,
			createdAt: createdAt})
	}
	if _, err := tx.Exec(ctx, `
		insert into artifacts (id, issue_key, project_key, session_id, slug, name, kind, is_primary, role, created_by, created_at)
		select id, issue_key, project_key, session_id, slug, name, kind, is_primary, role, created_by::jsonb, created_at
		from unnest($1::uuid[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::text[], $8::bool[],
		            $9::text[], $10::timestamptz[], $11::text[])
		     as a(id, issue_key, project_key, session_id, slug, name, kind, is_primary, role, created_at, created_by)`,
		ids, issueKeys, projectKeys, sessions, slugs, names, kinds, primaries, roles, created, creators); err != nil {
		return nil, fmt.Errorf("create %d artifacts: %w", len(ids), err)
	}
	s.written.Artifacts += len(ids)
	return written, nil
}

func (s *seeder) writeVersions(ctx context.Context, tx pgx.Tx, artifacts []writtenArtifact) error {
	var filler fillerVersions
	var served []servedVersion
	for _, a := range artifacts {
		for _, version := range a.plannedVersions() {
			versionAt := a.createdAt.Add(time.Duration(version.number-a.first()) * time.Second)
			if version.served != nil && !version.markdown {
				served = append(served, servedVersion{id: a.id, name: a.Name, at: versionAt, version: version})
				continue
			}
			filler.add(a.id, version, versionAt)
		}
	}
	for start := 0; start < len(filler.ids); start += versionBatch {
		batch := filler.slice(start, min(start+versionBatch, len(filler.ids)))
		if _, err := tx.Exec(ctx, fillerStatement, batch.ids, batch.numbers, batch.markdown, batch.sizes, batch.mime,
			batch.sources, batch.createdAt, batch.authors, batch.summaries, batch.named); err != nil {
			return fmt.Errorf("write %d versions: %w", len(batch.ids), err)
		}
		s.written.Versions += len(batch.ids)
	}
	for _, version := range served {
		if err := s.writeServed(ctx, tx, version); err != nil {
			return err
		}
	}
	return nil
}

func (s *seeder) writeServed(ctx context.Context, tx pgx.Tx, served servedVersion) error {
	version := served.version
	body := servedBytes(served.name, version.number, version.mime, *version.served)
	if version.served.GzipBytes == 0 && jsonMime(version.mime) {
		s.written.UnmeasuredJSON++
	}
	sha := files.SHA256(body)
	var content []byte
	if version.source == sourceRow {
		content = body
	} else {
		if s.fileStore == nil {
			return fmt.Errorf("version %d of %s is served from the file store, and the run names none (%s)",
				version.number, served.name, fileStoreEnv)
		}
		if err := s.fileStore.Put(ctx, sha, version.mime, body); err != nil {
			return fmt.Errorf("store version %d of %s: %w", version.number, served.name, err)
		}
		s.written.Objects++
		s.written.ObjectBytes += int64(len(body))
	}
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors, summary, named, created_at)
		values ($1, $2, $3, $4, $5, $6, $7::jsonb, $8, $9, $10)`,
		served.id, version.number, content, version.storedMime, len(body), sha, version.authors, version.summary, version.named,
		served.at); err != nil {
		return fmt.Errorf("write version %d of %s: %w", version.number, served.name, err)
	}
	s.written.Versions++
	return nil
}
