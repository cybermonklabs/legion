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
)

// seedActor is who the seed writes every row as, and shapeActor its JSON.
var seedActor = model.Actor{Kind: "user", ID: "shape-seed"}

const shapeActor = `{"kind":"user","id":"shape-seed"}`

// seeder writes shapes into a migrated database. fileStore is where a served object-backed
// version's bytes go, nil where the run names no file store (readShapes then refuses a file
// whose shapes serve one). now is the time a shape that names none is created at. issues is each
// issue of a shape as writeNamed wrote it, which the shape's own transaction states again in its
// issue.created once it hangs the issue under its ancestors and blocks it (writeIssueFacts);
// shaped records which issue keys have their own shape, unlike bare artifact owners;
// placeholders the last number of each kind of placeholder the facts take (placeholder);
// architectures each project's architecture source and snapshot (architecture); cites what each
// item that cites a shape's issue holds (citingItems); bare, the control of the copy of R7,
// writes the filler's links as bare refs rows (writeBareFiller); and form is the database's
// version form (versions.ReadForm), through which the block index reads a document's versions.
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

// written is what the seed wrote, which the report counts. Primaries counts the primary documents
// of a shape's other issues (writePrimaries), which Artifacts, Versions and Indexed count too;
// Filler and FillerLinks the filler's issues of the copy of R7 and their links.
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

// seedIssue is one issue row the seed writes, with what its issue.created event records: its
// key, title, parent, the issues it is blocked by, creation, and the columns an issue's facts set
// (factsIssue), each as an issue with no facts holds it where it has none: status triage, no
// priority, repository, assignee or close, no label, created by the seed, no task count; its claim
// and its route; and its external links by kind.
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

// seedClaim is an issue's claim: its actor's jsonb, written as it is, and when it was taken.
type seedClaim struct {
	actor string
	at    time.Time
}

// seed writes every shape: first, in one transaction, each project and each issue the file
// names (each shape's own and each artifact's owner), then each shape in a transaction of its
// own, its other issues numbered after every issue the file names in their project, and last the
// filler of the copy of R7, whose sources share hosts (writeFiller).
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
	if _, err := s.database.Pool.Exec(ctx, `analyze`); err != nil {
		return fmt.Errorf("analyze the seeded database: %w", err)
	}
	return nil
}

// datedProjects moves each project's created_at back to its earliest issue or project document. The
// seed writes a project at its own run, and each issue and document at production's created_at, so
// without it a read at a cut before the run finds no project: a read of a project's list at a cut
// answers 404 PROJECT_NOT_FOUND where the project was created after the cut (asof's
// projectsShadow). In production a project is created before its content. The census holds no
// project's created_at.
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

// shapeName names a shape in a failure: its key, else its first artifact.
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

// writeNamed writes each project and each issue the shapes name: a shape's issue with its
// claim, its route and the row its facts give (shapedIssue), at its created_at, and each issue an
// artifact names as its owner that no shape is of, bare, at its earliest artifact's created_at.
// A project any of whose shapes says its project has a default repository holds one
// (repo-default-<key>), and project ANC is written where a shape's ancestors are in another
// project. Each project's next issue number is then moved past every issue of it, so the shapes'
// other issues, and an issue a person creates on the stack later, take keys no named issue holds.
// Where a shape has facts, the route roster is written too (writeRoster).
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

// newIssue is issue key, created at at, as an issue no facts describe is written.
func (s *seeder) newIssue(key string, at time.Time) *seedIssue {
	project, number, _ := splitKey(key)
	return &seedIssue{key: key, project: project, number: number, title: "Issue shape " + key, createdAt: at,
		status: "triage", createdBy: shapeActor}
}

// shapedIssue is the shape's issue: its claim, by its holder, its actor the facts' where they
// give one; its route, session:route-<n>, or role:route-<n> where the facts say its form is a
// role; and the row and the external links its facts give.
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

// appended takes the event an append wrote, which the seed reads nothing of.
func appended(model.Event) {}

// sourcesProject is the project the shape's other issues take.
func (s Shape) sourcesProject() string {
	if s.SourcesProject != "" {
		return s.SourcesProject
	}
	return s.project()
}

// createdAt is when the shape's issue was created.
func (s Shape) createdAt(now time.Time) time.Time {
	if s.CreatedAt != nil {
		return s.CreatedAt.UTC()
	}
	return now
}

// payload is the issue.created payload of issue: the issue as its row holds it
// (model.IssueEventPayload), the blocked_by and the external links it states among it.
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

// externalLinks is the issue's external links, kind by kind in the order of their names, each at
// https://example.com/<key>/<n>, a URL no other issue's link holds.
func (issue seedIssue) externalLinks() []model.ExternalLink {
	links := []model.ExternalLink{}
	for _, kind := range slices.Sorted(maps.Keys(issue.links)) {
		for range issue.links[kind] {
			links = append(links, model.ExternalLink{URL: fmt.Sprintf("https://example.com/%s/%d", issue.key, len(links)+1), Kind: kind})
		}
	}
	return links
}

// writeIssues writes issues and each one's issue.created event at its created_at: a read at a cut
// finds an issue only through an issue.created, issue.updated or issue.closed event at or before
// the cut (asof/shadows_issues.go). The event is the first of its issue (seq 1), and its payload
// is the issue as the row holds it (seedIssue.payload). Each issue's blocked_by links and external
// links are written beside it.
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
	// A build that stamps task counts recounts at its boot every count without its stamp
	// (docs.TaskProgressDrift), from the seeded primary document, which holds none of the task items
	// production's holds; so each seeded count is stamped as production's own is, where the
	// database has the stamps.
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

// allocate takes count issue numbers of project, after every number it holds, and answers the
// first.
func allocate(ctx context.Context, tx pgx.Tx, project string, count int) (int, error) {
	var first int
	err := tx.QueryRow(ctx, `update projects set next_number = next_number + $2 where key = $1 returning next_number - $2`,
		project, count).Scan(&first)
	if err != nil {
		return 0, fmt.Errorf("take %d issue numbers of %s: %w", count, project, err)
	}
	return first, nil
}

// hasSources says the shape names a source that cites its issue, which hangs under a host issue.
func (s Shape) hasSources() bool {
	return s.CitingDocuments > 0 || s.Comments.Items > 0 || s.Messages.Items > 0 || s.Asks.Items > 0
}

// writeShape writes one shape: for an issue, its other issues (the host its sources hang under,
// its subtree, the issues it blocks and those its facts block it by), its facts, its own comments
// and asks, its artifacts and its sources; for a shape of artifacts alone, its artifacts.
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
	// The issue's own comments count its asks' replies (census.sql's own.comments), which the
	// asks write: the rest are comments of their own.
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

// writeSources writes the sources citing each of shapes' issues under host (sourceSteps), then the
// citing asks' opening events: a read that lists an ask without its opening fails
// (applyOpenedEventIDs in api/asks.go), so without them every read of the host's asks would.
func (s *seeder) writeSources(ctx context.Context, tx pgx.Tx, host string, shapes []Shape) error {
	for _, step := range sourceSteps(host, shapes, s.cites) {
		if _, err := tx.Exec(ctx, step.statement, step.args...); err != nil {
			return fmt.Errorf("%s: %w", step.what, err)
		}
	}
	return s.appendAskOpenings(ctx, tx, host, "open the citing asks",
		`select id::text, question from asks where issue_key = $1 order by id`, host)
}

// childGroups is the group of the facts each of the shape's children takes, nil for a child no
// group describes: the groups in their order, the first group's n children first.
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

// writeOtherIssues writes the shape's issues in its sources project, numbered in this order: the
// host its sources hang under, where it has any; its subtree, its children first, then a chain
// under the first child down to the subtree's depth, then the rest of the subtree as children of
// the first child; the issues it blocks; the issues its facts say it is blocked by (blocked_by);
// and the issues its children need beyond the subtree and the blocked issues. A child its facts
// describe (childGroups) takes its group's status, external links and claim, and is blocked by as
// many issues as its group needs: the blocked issues, then the subtree's others, then the issues
// made for it. Each of them holds its primary document (writePrimaries). It answers the host's
// key, "" for none, and the issue's blockers.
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

// writePrimaries gives each of issues its primary document, an empty spec.md of one version, as
// an issue's create writes it (api/issue_create.go): today's issue page draws nothing of an issue
// without one, so a page of a shape's host or child would draw nothing either.
func (s *seeder) writePrimaries(ctx context.Context, tx pgx.Tx, issues []seedIssue, at time.Time) error {
	artifacts := make([]Artifact, 0, len(issues))
	for _, issue := range issues {
		artifacts = append(artifacts, Artifact{Name: "spec", Filename: "spec.md", Kind: "doc", OwnerKind: ownerIssue, Owner: issue.key,
			Primary: true, Versions: 1})
	}
	s.written.Primaries += len(artifacts)
	return s.writeArtifacts(ctx, tx, artifacts, ownerIssue, "", at, nil)
}

// appendAskOpenings runs statement, which answers (id::text, question) of asks under issueKey,
// and appends each ask's opening event through the broker, the one writer of the event log
// (events.Broker.Append), which takes the issue's next sequence under its row lock. A failure
// names what.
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

// versionBatch is how many filler versions one statement writes.
const versionBatch = 20000

// fillerVersions are the columns of the filler versions one statement writes.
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

// slice is the versions from start to end.
func (f *fillerVersions) slice(start, end int) fillerVersions {
	return fillerVersions{
		ids: f.ids[start:end], numbers: f.numbers[start:end], markdown: f.markdown[start:end], sizes: f.sizes[start:end],
		sources: f.sources[start:end], createdAt: f.createdAt[start:end], authors: f.authors[start:end],
		summaries: f.summaries[start:end], mime: f.mime[start:end], named: f.named[start:end],
	}
}

// fillerStatement writes filler versions, each of its size: markdown of one repeated letter; a
// file's bytes in the row where its source is row, hashed; a row of the size and a hash of no
// bytes at all where its source is object; and neither bytes nor a hash where it is none. Its
// authors, summary, name and mime column are its own (dealing.rowFacts).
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

// servedVersion is one version whose bytes the seed writes in full.
type servedVersion struct {
	id, name string
	at       time.Time
	version  plannedVersion
}

// writtenArtifact is an artifact whose row the seed wrote: the artifact, its id and address, its
// owner and when it was created.
type writtenArtifact struct {
	Artifact
	id, ref, ownerKind, owner string
	createdAt                 time.Time
}

// writeArtifacts writes artifacts, each of an issue shape's issue unless it names another owner
// (ownerKind and owner, "" for a shape of artifacts alone): their rows (writeArtifactRows); then
// the asks callback (writeAsks for a keyed shape, writeReviewedAsks for a keyless one) records the
// approval each document's latest review names in reviewAsks, and projects' documents get requests
// (writeApprovalRequests); then each one's versions (writeVersions) between its reviews, those
// whose latest review the insert trigger must find no Markdown for first, the rest after
// (writeReviews); then the block index of each document whose newest version the seed wrote
// (indexDocuments).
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

// writeArtifactRows writes the row of each of artifacts, created at its created_at (at where it
// names none), by its facts' creator where they name one and by the seed where not, and answers
// them as written.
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

// writeVersions writes each written artifact's versions (Artifact.plannedVersions): every version
// one second after the one before it, its newest last, the first at the artifact's created_at. A
// version no read serves is filler of its size, written in SQL (fillerStatement): markdown text
// that compresses well, so its stored size is far below production's, which no read of R1 reads;
// a row of the size and a hash with no object for a file version whose bytes are in the file
// store; the bytes in the row where production keeps them there. A served Markdown version is
// filler of its exact size too, whose text the run's writes give the block structure production's
// has (loadgen issue-reads-writes). A served file version gets bytes of its exact size
// (servedBytes), hashed into its row, and an object in the file store where production's is one.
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
	// Each artifact's versions are planned newest first: the issue search's trigger then rewrites
	// an issue's search for its primary document's newest version alone, as every older one finds a
	// newer beside it once the statement's rows are in (artifact_versions_issues_search).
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

// writeServed writes one served file version: bytes of its exact size (servedBytes), in the file
// store under their hash where production's are an object, else in the row, and its row holding
// their size and hash, its authors, summary, name and mime column.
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
