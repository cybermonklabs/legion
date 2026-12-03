package seedissueshape

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// seedActor is who the seed writes every row as, and shapeActor its JSON.
var seedActor = model.Actor{Kind: "user", ID: "shape-seed"}

const shapeActor = `{"kind":"user","id":"shape-seed"}`

// seeder writes shapes into a migrated database. fileStore is where a served object-backed
// version's bytes go, nil where the run names no file store (readShapes then refuses a file
// whose shapes serve one). now is the time a shape that names none is created at.
type seeder struct {
	database  *store.Store
	fileStore files.Store
	broker    *events.Broker
	now       time.Time
	written   written
}

// written is what the seed wrote, which the report counts.
type written struct {
	Issues      int   `json:"issues"`
	Artifacts   int   `json:"artifacts"`
	Versions    int   `json:"versions"`
	Objects     int   `json:"served_objects"`
	ObjectBytes int64 `json:"served_object_bytes"`
	// UnmeasuredJSON counts the served JSON file versions the shapes give no gzip size for, whose
	// bytes are text of that size whose gzip size no capture measured.
	UnmeasuredJSON int `json:"served_json_without_gzip_size"`
}

func newSeeder(database *store.Store, fileStore files.Store) *seeder {
	return &seeder{database: database, fileStore: fileStore, broker: events.NewBroker(), now: time.Now().UTC().Truncate(time.Second)}
}

// seedIssue is one issue row the seed writes, with what its issue.created event records.
type seedIssue struct {
	key, project string
	number       int
	title        string
	parent       *string
	blocks       *string
	createdAt    time.Time
	claim        *model.IssueClaim
	route        *string
}

// seed writes every shape: first, in one transaction, each project and each issue the file
// names (each shape's own and each artifact's owner), then each shape in a transaction of its
// own, its other issues numbered after every issue the file names in their project.
func (s *seeder) seed(ctx context.Context, shapes []Shape) error {
	if err := s.writeNamed(ctx, shapes); err != nil {
		return err
	}
	for index, shape := range shapes {
		if err := s.inTransaction(ctx, func(tx pgx.Tx) error { return s.writeShape(ctx, tx, shape) }); err != nil {
			return fmt.Errorf("shape %d (%s): %w", index+1, shapeName(shape), err)
		}
	}
	if _, err := s.database.Pool.Exec(ctx, `analyze`); err != nil {
		return fmt.Errorf("analyze the seeded database: %w", err)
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
	defer tx.Rollback(ctx)
	if err := write(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// writeNamed writes each project and each issue the shapes name: a shape's issue with its
// claim and its route, at its created_at, and each issue an artifact names as its owner that no
// shape is of, bare, at its earliest artifact's created_at. Each project's next issue number is
// then moved past every issue of it, so the shapes' other issues, and an issue a person creates on
// the stack later, take keys no named issue holds.
func (s *seeder) writeNamed(ctx context.Context, shapes []Shape) error {
	projects := []string{}
	project := func(key string) {
		if key != "" && !slices.Contains(projects, key) {
			projects = append(projects, key)
		}
	}
	issues := map[string]*seedIssue{}
	order := []string{}
	shaped := map[string]bool{}
	for _, shape := range shapes {
		if shape.Key == "" {
			continue
		}
		project(shape.project())
		project(shape.sourcesProject())
		issue := s.namedIssue(shape.Key, shape.createdAt(s.now))
		if claim := shape.Claim; claim != nil {
			actor := model.Actor{Kind: claim.Kind, ID: claim.Holder}
			if claim.Kind == "person" {
				actor.Kind = "user"
			}
			issue.claim = &model.IssueClaim{Actor: actor, At: issue.createdAt}
		}
		if shape.Route != "" {
			route := "session:" + shape.Route
			issue.route = &route
		}
		issues[shape.Key], order = issue, append(order, shape.Key)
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
				if held, ok := issues[owner]; !ok {
					issues[owner], order = s.namedIssue(owner, at), append(order, owner)
				} else if !shaped[owner] && at.Before(held.createdAt) {
					held.createdAt = at
				}
			}
		}
	}
	named := make([]seedIssue, 0, len(order))
	for _, key := range order {
		named = append(named, *issues[key])
	}
	return s.inTransaction(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			insert into projects (key, name, default_assignee)
			select k, 'Issue shape ' || k, 'shape-seed' from unnest($1::text[]) k`, projects); err != nil {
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
		return nil
	})
}

func (s *seeder) namedIssue(key string, at time.Time) *seedIssue {
	project, number, _ := splitKey(key)
	return &seedIssue{key: key, project: project, number: number, title: "Issue shape " + key, createdAt: at}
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

// writeIssues writes issues and each one's issue.created event at its created_at: a read at a cut
// finds an issue only through an issue.created, issue.updated or issue.closed event at or before
// the cut (asof/shadows_issues.go). The event is the first of its issue (seq 1), and its payload
// is the issue as the row holds it (model.IssueEventPayload), the blocked_by it states among it.
func (s *seeder) writeIssues(ctx context.Context, tx pgx.Tx, issues []seedIssue) error {
	if len(issues) == 0 {
		return nil
	}
	var keys, projects, titles, claims []string
	var parents, routes []*string
	var numbers []int
	var created []time.Time
	var claimed []*time.Time
	payloads := make([]string, 0, len(issues))
	var linked, targets []string
	for _, issue := range issues {
		keys, projects, titles = append(keys, issue.key), append(projects, issue.project), append(titles, issue.title)
		numbers, created = append(numbers, issue.number), append(created, issue.createdAt)
		parents, routes = append(parents, issue.parent), append(routes, issue.route)
		blockedBy := []string{}
		if issue.blocks != nil {
			blockedBy = []string{*issue.blocks}
			linked, targets = append(linked, issue.key), append(targets, *issue.blocks)
		}
		var claimedAt *time.Time
		claim := ""
		if issue.claim != nil {
			encoded, err := json.Marshal(issue.claim.Actor)
			if err != nil {
				return err
			}
			claim, claimedAt = string(encoded), &issue.claim.At
		}
		claims, claimed = append(claims, claim), append(claimed, claimedAt)
		actor := seedActor
		payload, err := json.Marshal(model.NewIssueEventPayload(model.Issue{
			Key: issue.key, Project: issue.project, Number: issue.number, Title: issue.title, Status: "triage",
			Rank: "U", Labels: []string{}, Parent: issue.parent, BlockedBy: blockedBy, Claim: issue.claim,
			ExternalLinks: []model.ExternalLink{}, Route: issue.route, CreatedBy: &actor,
			CreatedAt: issue.createdAt, UpdatedAt: issue.createdAt, LastSeq: 1,
		}, model.ReferenceChanges{}))
		if err != nil {
			return fmt.Errorf("encode the issue.created of %s: %w", issue.key, err)
		}
		payloads = append(payloads, string(payload))
	}
	if _, err := tx.Exec(ctx, `
		insert into issues (key, project_key, number, title, parent_key, created_by, created_at, updated_at, rank,
		                    claimed_by, claimed_at, route, last_seq, last_event_at, last_event_at_seq)
		select k, p, n, t, parent, $6::jsonb, at, at, 'U', nullif(claim, '')::jsonb, claimed, route, 1, at, 1
		from unnest($1::text[], $2::text[], $3::int[], $4::text[], $5::text[], $7::timestamptz[], $8::text[],
		            $9::timestamptz[], $10::text[]) as i(k, p, n, t, parent, at, claim, claimed, route)`,
		keys, projects, numbers, titles, parents, shapeActor, created, claims, claimed, routes); err != nil {
		return fmt.Errorf("create %d issues: %w", len(keys), err)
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
// its subtree, the issues it blocks), its own comments and asks, its artifacts and its sources;
// for a shape of artifacts alone, its artifacts.
func (s *seeder) writeShape(ctx context.Context, tx pgx.Tx, shape Shape) error {
	artifacts := shape.Artifacts
	if shape.aggregate() {
		artifacts = shape.aggregateArtifacts()
	}
	if shape.Key == "" {
		return s.writeArtifacts(ctx, tx, artifacts, "", "", s.now)
	}
	at := shape.createdAt(s.now)
	host, err := s.writeOtherIssues(ctx, tx, shape, at)
	if err != nil {
		return err
	}
	if shape.OwnComments > 0 {
		if _, err := tx.Exec(ctx, `
			insert into comments (issue_key, author, body)
			select $1, $2::jsonb, 'Comment ' || n || ' on the shaped issue.' from generate_series(1, $3) n`,
			shape.Key, shapeActor, shape.OwnComments); err != nil {
			return fmt.Errorf("write the issue's own comments: %w", err)
		}
	}
	if err := s.writeAsks(ctx, tx, shape, at); err != nil {
		return err
	}
	if err := s.writeArtifacts(ctx, tx, artifacts, ownerIssue, shape.Key, at); err != nil {
		return err
	}
	if host == "" {
		return nil
	}
	for _, step := range sourceSteps(shape, host) {
		if _, err := tx.Exec(ctx, step.statement, step.args...); err != nil {
			return fmt.Errorf("%s: %w", step.what, err)
		}
	}
	// The citing asks get their opening events: a read that lists an ask without its opening
	// fails (applyOpenedEventIDs in api/asks.go), so without them every read of the host's asks
	// would.
	return s.appendAskOpenings(ctx, tx, host, "open the citing asks",
		`select id::text, question from asks where issue_key = $1 order by id`, host)
}

// writeOtherIssues writes the shape's issues in its sources project, numbered in this order: the
// host its sources hang under, where it has any; its subtree, its children first, then a chain
// under the first child down to the subtree's depth, then the rest of the subtree as children of
// the first child; and the issues it blocks. It answers the host's key, "" for none.
func (s *seeder) writeOtherIssues(ctx context.Context, tx pgx.Tx, shape Shape, at time.Time) (string, error) {
	tree := shape.subtree()
	hosts := 0
	if shape.hasSources() {
		hosts = 1
	}
	count := hosts + tree.Size + shape.BlockedIssues
	if count == 0 {
		return "", nil
	}
	project := shape.sourcesProject()
	first, err := allocate(ctx, tx, project, count)
	if err != nil {
		return "", err
	}
	key := func(place int) string { return project + "-" + strconv.Itoa(first+place) }
	issues := make([]seedIssue, 0, count)
	add := func(place int, title string, parent, blocks *string) {
		issues = append(issues, seedIssue{key: key(place), project: project, number: first + place, title: title,
			parent: parent, blocks: blocks, createdAt: at})
	}
	host := ""
	if hosts == 1 {
		host = key(0)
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
	for n := range shape.BlockedIssues {
		add(hosts+tree.Size+n, "Blocked by "+shape.Key, nil, &target)
	}
	return host, s.writeIssues(ctx, tx, issues)
}

// writeAsks writes the issue's own asks in each state as the ask writers store them. Each is
// opened as api's openAsk opens one (graphstore.AskFacts: its node, in the issue's project, and
// its author; the row marked with the node; its ask.opened event, which the node's facts are
// caused by), and an answered or a resolved one is then moved by the one writer of an answer
// state, asks.Settle's plan, as the answer and the resolve routes move it (answerTransition,
// docs.WriteAskResolution): its facts on the node, its row, and the ask.answered or
// ask.resolved event they are caused by.
func (s *seeder) writeAsks(ctx context.Context, tx pgx.Tx, shape Shape, at time.Time) error {
	total := shape.OpenAsks + shape.AnsweredAsks + shape.ResolvedAsks
	if total == 0 {
		return nil
	}
	issue := shape.Key
	opened := make([]model.Ask, 0, total)
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		for n := 1; n <= total; n++ {
			ask := model.Ask{
				ID: uuid.NewString(), IssueKey: &issue, Author: seedActor, State: asks.StateOpen,
				Question: fmt.Sprintf("Question %d of the shaped issue?", n), CreatedAt: at.Add(time.Duration(n) * time.Second),
				Options: []model.AskOption{}, Urgency: "med", Kind: "question",
			}
			nodes, facts, marked := graphstore.AskFacts(ask.ID, shape.project(), nil, seedActor, ask.CreatedAt,
				graphstore.NoEvent, graphstore.AskPlaces{})
			node := graphstore.PlanUncaused(nodes, facts)
			graphstore.QueueNodes(b, node)
			nodeKind, nodeAddress := graphstore.AskRowNode(ask.ID, marked)
			b.Queue("open ask "+ask.ID, `
				insert into asks (id, issue_key, author, question, created_at, node_kind, node_address)
				values ($1, $2, $3::jsonb, $4, $5, $6, $7)`,
				ask.ID, issue, shapeActor, ask.Question, ask.CreatedAt, nodeKind, nodeAddress)
			if err := s.broker.QueueAppend(b, model.Event{
				IssueKey: &issue, Type: "ask.opened", Actor: seedActor,
				Payload: model.NewAskEventPayload(ask, model.ReferenceChanges{}),
			}, appended); err != nil {
				return err
			}
			graphstore.QueueCaused(b, node, graphstore.LatestEvent)
			opened = append(opened, ask)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("open the issue's %d asks: %w", total, err)
	}
	settles := opened[shape.OpenAsks:]
	if len(settles) == 0 {
		return nil
	}
	type planned struct {
		settled asks.Settled
		held    *graphstore.Uncaused
		event   model.Event
	}
	plans := make([]planned, 0, len(settles))
	for n, ask := range settles {
		decided := ask.CreatedAt.Add(time.Minute)
		var change asks.Change
		var payload any
		eventType := "ask.answered"
		if n < shape.AnsweredAsks {
			text := fmt.Sprintf("An answer to question %d.", n+1)
			answer := model.AskAnswer{User: seedActor.ID, Selected: []string{}, Text: &text, At: decided}
			change = asks.Answered(answer)
			ask.State, ask.Answer = asks.StateAnswered, &answer
			payload = model.AskAnsweredEventPayload{AskEventPayload: model.NewAskEventPayload(ask, model.ReferenceChanges{})}
		} else {
			resolution := model.AskResolution{Kind: "resolved", Reason: "Resolved by the seed.", Actor: seedActor, At: decided}
			change = asks.Resolved(resolution)
			ask.State, ask.Resolution = asks.StateResolved, &resolution
			eventType = "ask.resolved"
			payload = model.NewAskEventPayload(ask, model.ReferenceChanges{})
		}
		held := &graphstore.Uncaused{}
		change.Who, change.At, change.Held, change.From = seedActor, decided, held, asks.StateOpen
		settled, err := asks.PlanSettle(ctx, tx, ask.ID, change)
		if err != nil {
			return fmt.Errorf("plan the %s of ask %s: %w", eventType, ask.ID, err)
		}
		plans = append(plans, planned{settled: settled, held: held,
			event: model.Event{IssueKey: &issue, Type: eventType, Actor: seedActor, Payload: payload}})
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		for _, plan := range plans {
			if err := plan.settled.Queue(b); err != nil {
				return err
			}
			if err := s.broker.QueueAppend(b, plan.event, appended); err != nil {
				return err
			}
			graphstore.QueueCaused(b, *plan.held, graphstore.LatestEvent)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("answer and resolve the issue's asks: %w", err)
	}
	return nil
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
				}, model.ReferenceChanges{}),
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
	ids            []string
	numbers        []int
	markdown       []bool
	sizes          []int64
	mimes, sources []string
	createdAt      []time.Time
}

func (f *fillerVersions) add(id string, version plannedVersion, at time.Time) {
	f.ids, f.numbers = append(f.ids, id), append(f.numbers, version.number)
	f.markdown, f.sizes = append(f.markdown, version.markdown), append(f.sizes, version.size)
	f.mimes, f.sources = append(f.mimes, version.mime), append(f.sources, version.source)
	f.createdAt = append(f.createdAt, at)
}

// slice is the versions from start to end.
func (f *fillerVersions) slice(start, end int) fillerVersions {
	return fillerVersions{
		ids: f.ids[start:end], numbers: f.numbers[start:end], markdown: f.markdown[start:end], sizes: f.sizes[start:end],
		mimes: f.mimes[start:end], sources: f.sources[start:end], createdAt: f.createdAt[start:end],
	}
}

// fillerStatement writes filler versions, each of its size: markdown of one repeated letter; a
// file's bytes in the row where its source is row, hashed; a row of the size and a hash of no
// bytes at all where its source is object; and neither bytes nor a hash where it is none.
const fillerStatement = `
	insert into artifact_versions (artifact_id, number, markdown, content, mime, size, sha256, authors, summary, named, created_at)
	select v.id, v.number,
	       case when v.md then repeat('x', v.size::int) end,
	       case when not v.md and v.source = 'row' then convert_to(repeat('x', v.size::int), 'UTF8') end,
	       case when v.md then 'text/markdown' else v.mime end,
	       case when not v.md then v.size end,
	       case when v.md or v.source = 'none' then null
	            when v.source = 'row' then encode(sha256(convert_to(repeat('x', v.size::int), 'UTF8')), 'hex')
	            else encode(sha256(convert_to('unserved ' || v.id::text || ' ' || v.number, 'UTF8')), 'hex') end,
	       jsonb_build_array($8::jsonb), 'Version ' || v.number, v.number = 1, v.at
	from unnest($1::uuid[], $2::int[], $3::bool[], $4::bigint[], $5::text[], $6::text[], $7::timestamptz[])
	     as v(id, number, md, size, mime, source, at)`

// servedVersion is one version whose bytes the seed writes in full.
type servedVersion struct {
	id, name     string
	number       int
	at           time.Time
	mime, source string
	read         VersionRead
}

// writeArtifacts writes artifacts, each of an issue shape's issue unless it names another owner
// (ownerKind and owner, "" for a shape of artifacts alone), and each one's versions
// (Artifact.plannedVersions): every version one second after the one before it, its newest last,
// the first at the artifact's created_at (at where it names none). A version no read serves is
// filler of its size, written in SQL (fillerStatement): markdown text that compresses well, so its
// stored size is far below production's, which no read of R1 reads; a row of the size and a hash
// with no object for a file version whose bytes are in the file store; the bytes in the row where
// production keeps them there. A served Markdown version is filler of its exact size too, whose
// text the run's writes give the block structure production's has (loadgen issue-reads-writes).
// A served file version gets bytes of its exact size (servedBytes), hashed into its row, and an
// object in the file store where production's is one.
func (s *seeder) writeArtifacts(ctx context.Context, tx pgx.Tx, artifacts []Artifact, ownerKind, owner string, at time.Time) error {
	if len(artifacts) == 0 {
		return nil
	}
	var ids, slugs, names, kinds []string
	var issueKeys, projectKeys, sessions, roles []*string
	var primaries []bool
	var created []time.Time
	var filler fillerVersions
	var served []servedVersion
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
		ids, slugs, names, kinds = append(ids, id), append(slugs, a.Name), append(names, a.Filename), append(kinds, a.Kind)
		issueKeys, projectKeys, sessions, roles = append(issueKeys, issueKey), append(projectKeys, projectKey), append(sessions, session), append(roles, role)
		primaries, created = append(primaries, a.Primary), append(created, createdAt)
		for _, version := range a.plannedVersions() {
			versionAt := createdAt.Add(time.Duration(version.number-a.first()) * time.Second)
			if version.served != nil && !version.markdown {
				served = append(served, servedVersion{id: id, name: a.Name, number: version.number, at: versionAt,
					mime: version.mime, source: version.source, read: *version.served})
				continue
			}
			filler.add(id, version, versionAt)
		}
	}
	if _, err := tx.Exec(ctx, `
		insert into artifacts (id, issue_key, project_key, session_id, slug, name, kind, is_primary, role, created_by, created_at)
		select id, issue_key, project_key, session_id, slug, name, kind, is_primary, role, $11::jsonb, created_at
		from unnest($1::uuid[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::text[], $8::bool[],
		            $9::text[], $10::timestamptz[]) as a(id, issue_key, project_key, session_id, slug, name, kind, is_primary, role, created_at)`,
		ids, issueKeys, projectKeys, sessions, slugs, names, kinds, primaries, roles, created, shapeActor); err != nil {
		return fmt.Errorf("create %d artifacts: %w", len(ids), err)
	}
	s.written.Artifacts += len(ids)
	// Each artifact's versions are planned newest first: the issue search's trigger then rewrites
	// an issue's search for its primary document's newest version alone, as every older one finds a
	// newer beside it once the statement's rows are in (artifact_versions_issues_search).
	for start := 0; start < len(filler.ids); start += versionBatch {
		batch := filler.slice(start, min(start+versionBatch, len(filler.ids)))
		if _, err := tx.Exec(ctx, fillerStatement, batch.ids, batch.numbers, batch.markdown, batch.sizes, batch.mimes,
			batch.sources, batch.createdAt, shapeActor); err != nil {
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
// their size and hash.
func (s *seeder) writeServed(ctx context.Context, tx pgx.Tx, version servedVersion) error {
	body := servedBytes(version.name, version.number, version.mime, version.read)
	if version.read.GzipBytes == 0 && jsonMime(version.mime) {
		s.written.UnmeasuredJSON++
	}
	sha := files.SHA256(body)
	var content []byte
	if version.source == sourceRow {
		content = body
	} else {
		if s.fileStore == nil {
			return fmt.Errorf("version %d of %s is served from the file store, and the run names none (%s)",
				version.number, version.name, fileStoreEnv)
		}
		if err := s.fileStore.Put(ctx, sha, version.mime, body); err != nil {
			return fmt.Errorf("store version %d of %s: %w", version.number, version.name, err)
		}
		s.written.Objects++
		s.written.ObjectBytes += int64(len(body))
	}
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors, summary, named, created_at)
		values ($1, $2::int, $3, $4, $5, $6, jsonb_build_array($7::jsonb), 'Version ' || $2::int, $2::int = 1, $8)`,
		version.id, version.number, content, version.mime, len(body), sha, shapeActor, version.at); err != nil {
		return fmt.Errorf("write version %d of %s: %w", version.number, version.name, err)
	}
	s.written.Versions++
	return nil
}
