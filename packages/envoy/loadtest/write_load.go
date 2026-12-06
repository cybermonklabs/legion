package main

// loadgen write-load prepares and sends a synthetic Dispatch write workload. -prepare-only writes
// deterministic owned fixtures into a restored seeded database and freezes every HTTP body, actor,
// arrival offset and transaction probe in a plan file. A load sends exactly that plan's requests
// at their offsets, runs its visibility and issue-move probes on connections of its own beside
// them, and records client and probe evidence. Server time per route comes from Dispatch's access
// lines, never from the client times here.
//
// Fixture identity. HTTP creates draw comment, ask, message and document ids from
// gen_random_uuid() (api/comment_create.go, asks.go, messages.go), so those edit fixtures are
// written with uuids derived from the seed, through the writers cmd/dispatch-seed uses for the
// same rows. Fixture issues are HTTP creates: their keys come from the project's next_number,
// which repeats on a restored snapshot.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/pgdsn"
)

const (
	writeLoadPlanFormat = "meaning-write-load-plan/1"
	// writeLoadFixtures is how many owned fixtures each edit class spreads its edits over.
	writeLoadFixtures = 16
	// The probe projects. Each move alternates the move issue between them; its number,
	// writeLoadMoveNumber, is free in both because nothing else creates issues there.
	writeLoadProbeProjectA = "WLPA"
	writeLoadProbeProjectB = "WLPB"
	writeLoadHostNumber    = 1
	writeLoadMoveNumber    = 2
	// writeLoadFixtureMarker offsets fixture markers from request sequences.
	writeLoadFixtureMarker = 900_000_000

	writeLoadProbeVisibility = "visibility"
	writeLoadProbeIssueMove  = "issue_move"
)

// writeLoadDefaultRate is m1's aggregate rate, 177,700 requests a day.
const writeLoadDefaultRate = 177700.0 / 86400.0

type writeLoadClass struct {
	name, method, route string
}

// writeLoadClasses are the ten equal-weight classes. Each route is an existing /api/v2 route.
var writeLoadClasses = []writeLoadClass{
	{"issue.create", http.MethodPost, "/api/v2/issues"},
	{"issue.edit", http.MethodPatch, "/api/v2/issues/{key}"},
	{"document.create", http.MethodPost, "/api/v2/issues/{key}/artifacts"},
	{"document.edit", http.MethodPost, "/api/v2/artifacts/{id}/edits"},
	{"comment.create", http.MethodPost, "/api/v2/issues/{key}/comments"},
	{"comment.edit", http.MethodPatch, "/api/v2/comments/{id}"},
	{"ask.create", http.MethodPost, "/api/v2/issues/{key}/asks"},
	{"ask.edit", http.MethodPatch, "/api/v2/asks/{id}"},
	{"message.create", http.MethodPost, "/api/v2/issues/{key}/messages"},
	{"message.edit", http.MethodPatch, "/api/v2/messages/{id}"},
}

func writeLoadClassIndex(name string) int {
	return slices.IndexFunc(writeLoadClasses, func(c writeLoadClass) bool { return c.name == name })
}

// writeLoadPlan is the frozen workload. It holds no credential and no time of preparation.
type writeLoadPlan struct {
	Format          string                 `json:"format"`
	RNGSeed         uint64                 `json:"rng_seed"`
	Rate            float64                `json:"rate"`
	Warmup          string                 `json:"warmup"`
	Duration        string                 `json:"duration"`
	ProbeInterval   string                 `json:"probe_interval"`
	Classes         []string               `json:"classes"`
	Actors          []string               `json:"actors"`
	Targets         writeLoadTargetCounts  `json:"targets"`
	Fixtures        []writeLoadFixture     `json:"fixtures"`
	EmbeddingOwners []writeLoadOwner       `json:"embedding_owners"`
	ProbeFixtures   writeLoadProbeFixtures `json:"probe_fixtures"`
	Requests        []writeLoadPlanRequest `json:"requests"`
	Probes          []writeLoadPlanProbe   `json:"probes"`
}

type writeLoadTargetCounts struct {
	Projects   []string `json:"projects"`
	OpenIssues int      `json:"open_issues"`
	Actors     int      `json:"actors"`
}

type writeLoadFixture struct {
	Class     string `json:"class"`
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	Actor     string `json:"actor"`
	HostIssue string `json:"host_issue"`
	Project   string `json:"project"`
}

type writeLoadOwner struct {
	Class string `json:"class"`
	Kind  string `json:"kind"`
	ID    string `json:"id"`
}

type writeLoadProbeFixtures struct {
	Projects          []string `json:"projects"`
	HostIssue         string   `json:"host_issue"`
	MoveIssue         string   `json:"move_issue"`
	MoveIssueNumber   int      `json:"move_issue_number"`
	VisibilityComment string   `json:"visibility_comment"`
	VisibilityAuthor  string   `json:"visibility_author"`
}

type writeLoadPlanRequest struct {
	Sequence int             `json:"sequence"`
	Class    string          `json:"class"`
	OffsetNS int64           `json:"offset_ns"`
	Method   string          `json:"method"`
	Route    string          `json:"route"`
	Path     string          `json:"path"`
	Actor    string          `json:"actor"`
	Body     json.RawMessage `json:"body"`
}

type writeLoadPlanProbe struct {
	Sequence  int    `json:"sequence"`
	Operation string `json:"operation"`
	OffsetNS  int64  `json:"offset_ns"`
	Fixture   string `json:"fixture"`
}

type writeLoadSettings struct {
	seed                            uint64
	rate                            float64
	warmup, duration, probeInterval time.Duration
}

func (s writeLoadSettings) span() time.Duration { return s.warmup + s.duration }

// writeLoadSlot is one fixture slot: one owner, one host issue it created, and the ids of the
// document, comment, ask and message it owns there.
type writeLoadSlot struct {
	actor, project, issue                    string
	document, version, comment, ask, message string
}

// writeLoadID is a version-5 uuid of the seed and a fixture's name: the same on every
// preparation of one seed, distinct across seeds.
func writeLoadID(seed uint64, kind string, slot int) string {
	return uuid.NewSHA1(uuid.NameSpaceURL, fmt.Appendf(nil, "dispatch-write-load:%d:%s:%d", seed, kind, slot)).String()
}

func writeLoadDocumentName(slot int) (name, slug string) {
	return fmt.Sprintf("write-load-fixture-%d.md", slot), fmt.Sprintf("write-load-fixture-%d-md", slot)
}

func writeLoadSlots(seed uint64, actors, projects, issues []string) []writeLoadSlot {
	slots := make([]writeLoadSlot, len(issues))
	for i := range issues {
		slots[i] = writeLoadSlot{
			actor: actors[i%len(actors)], project: projects[i%len(projects)], issue: issues[i],
			document: writeLoadID(seed, "document", i), version: writeLoadID(seed, "document-version", i),
			comment: writeLoadID(seed, "comment", i), ask: writeLoadID(seed, "ask", i), message: writeLoadID(seed, "message", i),
		}
	}
	return slots
}

// writeLoadFixtureTexts are the deterministic texts of slot's fixtures, drawn from their own
// stream, so they never shift the request stream.
type writeLoadFixtureTexts struct {
	issueTitle, issueSpec, document, comment, question, message string
}

func writeLoadTexts(seed uint64, slot int) writeLoadFixtureTexts {
	r := rand.New(rand.NewPCG(seed, 3+uint64(slot)))
	tag := markerTag(int64(seed&0x7fffffffffffffff), writeLoadFixtureMarker+int64(slot))
	return writeLoadFixtureTexts{
		issueTitle: "Write load fixture " + tag + " " + sentence(r, 6),
		issueSpec:  tag + " " + sentence(r, 100) + "\n",
		document:   "# Write load fixture " + strconv.Itoa(slot) + "\n\n" + tag + " " + sentence(r, 60) + "\n\n" + sentence(r, 60) + "\n",
		comment:    tag + " " + sentence(r, 80),
		question:   tag + " " + sentence(r, 30) + "?",
		message:    tag + " " + sentence(r, 80),
	}
}

func writeLoadBody(fields map[string]any) json.RawMessage {
	body, err := json.Marshal(fields)
	if err != nil {
		panic(fmt.Sprintf("write-load: encode a body of strings and maps: %v", err))
	}
	return body
}

// buildWriteLoadRequests freezes the HTTP arrivals: an open-loop Poisson schedule of rate from
// offset 0 to warmup+duration, each arrival's class drawn uniformly from the ten, then its
// target, actor and text from the same stream. Edits pick an owned fixture and its owner.
func buildWriteLoadRequests(s writeLoadSettings, actors, projects, openIssues []string, fixtures []writeLoadFixture) []writeLoadPlanRequest {
	owned := map[string][]writeLoadFixture{}
	for _, fixture := range fixtures {
		owned[fixture.Class] = append(owned[fixture.Class], fixture)
	}
	origin := time.Unix(0, 0).UTC()
	windowStart := origin.Add(s.warmup)
	windowEnd := windowStart.Add(s.duration)
	var requests []writeLoadPlanRequest
	nonce := int64(s.seed & 0x7fffffffffffffff)
	openLoopPlan(s.seed, 1, ratePlan(s.rate, origin, windowStart, nil), windowStart, windowEnd, func(r *rand.Rand, next time.Time, _ bool) bool {
		sequence := len(requests) + 1
		class := writeLoadClasses[r.IntN(len(writeLoadClasses))]
		tag := markerTag(nonce, int64(sequence))
		request := writeLoadPlanRequest{Sequence: sequence, Class: class.name, OffsetNS: next.Sub(origin).Nanoseconds(), Method: class.method, Route: class.route}
		fields := map[string]any{}
		path := class.route
		if strings.HasSuffix(class.name, ".edit") {
			fixture := owned[class.name][r.IntN(len(owned[class.name]))]
			request.Actor = fixture.Actor
			path = strings.Replace(strings.Replace(path, "{key}", fixture.ID, 1), "{id}", fixture.ID, 1)
		} else {
			request.Actor = actors[r.IntN(len(actors))]
			if class.name != "issue.create" {
				path = strings.Replace(path, "{key}", openIssues[r.IntN(len(openIssues))], 1)
			}
		}
		switch class.name {
		case "issue.create":
			fields["project"] = projects[r.IntN(len(projects))]
			fields["title"] = "Write load " + tag + " " + sentence(r, 6)
			fields["spec"] = tag + " " + sentence(r, 100) + "\n"
			fields["force"] = true
		case "issue.edit":
			fields["title"] = "Write load edit " + tag + " " + sentence(r, 6)
		case "document.create":
			fields["name"] = "write-load-" + tag + ".md"
			fields["content"] = "# " + sentence(r, 4) + "\n\n" + tag + " " + sentence(r, 60) + "\n\n" + sentence(r, 60) + "\n"
		case "document.edit":
			fields["ops"] = []map[string]string{{"op": "insert", "after": "end", "markdown": tag + " " + sentence(r, 60)}}
			fields["summary"] = "Write load " + tag
		case "comment.create", "comment.edit", "message.create", "message.edit":
			fields["body"] = tag + " " + sentence(r, 80)
		case "ask.create", "ask.edit":
			fields["question"] = tag + " " + sentence(r, 30) + "?"
		}
		fields["actor"] = sessionActor(request.Actor)
		request.Path = path
		request.Body = writeLoadBody(fields)
		requests = append(requests, request)
		return true
	})
	return requests
}

// buildWriteLoadProbes freezes the probe schedule: a visibility transition at each multiple of
// the interval and an issue move half an interval later, both before warmup+duration.
func buildWriteLoadProbes(s writeLoadSettings, fixtures writeLoadProbeFixtures) []writeLoadPlanProbe {
	var probes []writeLoadPlanProbe
	for at := time.Duration(0); at < s.span(); at += s.probeInterval {
		probes = append(probes, writeLoadPlanProbe{Operation: writeLoadProbeVisibility, OffsetNS: at.Nanoseconds(), Fixture: fixtures.VisibilityComment})
		if move := at + s.probeInterval/2; move < s.span() {
			probes = append(probes, writeLoadPlanProbe{Operation: writeLoadProbeIssueMove, OffsetNS: move.Nanoseconds(), Fixture: fixtures.MoveIssue})
		}
	}
	for i := range probes {
		probes[i].Sequence = i + 1
	}
	return probes
}

func buildWriteLoadPlan(s writeLoadSettings, actors, projects, openIssues []string, slots []writeLoadSlot, probe writeLoadProbeFixtures) writeLoadPlan {
	plan := writeLoadPlan{
		Format: writeLoadPlanFormat, RNGSeed: s.seed, Rate: s.rate,
		Warmup: s.warmup.String(), Duration: s.duration.String(), ProbeInterval: s.probeInterval.String(),
		Actors:        actors,
		Targets:       writeLoadTargetCounts{Projects: projects, OpenIssues: len(openIssues), Actors: len(actors)},
		ProbeFixtures: probe,
	}
	for _, class := range writeLoadClasses {
		plan.Classes = append(plan.Classes, class.name)
	}
	for _, slot := range slots {
		for _, f := range []struct{ class, kind, id string }{
			{"issue.edit", "issue", slot.issue}, {"document.edit", "document", slot.document},
			{"comment.edit", "comment", slot.comment}, {"ask.edit", "ask", slot.ask}, {"message.edit", "message", slot.message},
		} {
			plan.Fixtures = append(plan.Fixtures, writeLoadFixture{Class: f.class, Kind: f.kind, ID: f.id, Actor: slot.actor, HostIssue: slot.issue, Project: slot.project})
			plan.EmbeddingOwners = append(plan.EmbeddingOwners, writeLoadOwner{Class: f.class, Kind: f.kind, ID: f.id})
		}
	}
	plan.EmbeddingOwners = append(plan.EmbeddingOwners,
		writeLoadOwner{Class: "probe." + writeLoadProbeVisibility, Kind: "comment", ID: probe.VisibilityComment},
		writeLoadOwner{Class: "probe." + writeLoadProbeIssueMove, Kind: "issue", ID: probe.MoveIssue})
	plan.Requests = buildWriteLoadRequests(s, actors, projects, openIssues, plan.Fixtures)
	plan.Probes = buildWriteLoadProbes(s, probe)
	return plan
}

func encodeWriteLoadPlan(plan writeLoadPlan) ([]byte, error) {
	encoded, err := json.Marshal(plan)
	if err != nil {
		return nil, err
	}
	return append(encoded, '\n'), nil
}

// writeLoadUserAgentKey carries a request's User-Agent through api.call, so access lines join to
// classes.
type writeLoadUserAgentKey struct{}

type writeLoadUserAgentTransport struct{ base http.RoundTripper }

func (t writeLoadUserAgentTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if agent, ok := req.Context().Value(writeLoadUserAgentKey{}).(string); ok {
		req = req.Clone(req.Context())
		req.Header.Set("User-Agent", agent)
	}
	return t.base.RoundTrip(req)
}

func (t writeLoadUserAgentTransport) CloseIdleConnections() {
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

func newWriteLoadAPI(base, token string) *api {
	a := newAPI(base, token, 64)
	a.client.Transport = writeLoadUserAgentTransport{base: a.client.Transport}
	return a
}

// writeLoadObjectID is the created object's id: an issue's key, an upload's artifact id, or
// the id of a comment, ask or message. It is recorded, never used as a target.
func writeLoadObjectID(class string, body []byte) string {
	var answer struct {
		Key      string `json:"key"`
		ID       string `json:"id"`
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return ""
	}
	switch class {
	case "issue.create":
		return answer.Key
	case "document.create":
		return answer.Artifact.ID
	}
	return answer.ID
}

type writeLoadTargets struct {
	projects, openIssues, actors []string
	person                       string
}

func readWriteLoadTargets(ctx context.Context, conn *pgx.Conn) (writeLoadTargets, error) {
	var targets writeLoadTargets
	for _, query := range []struct {
		name, sql string
		to        *[]string
	}{
		{"projects", `select key from public.projects where key ~ '^SEED[0-9]+$' order by key collate "C"`, &targets.projects},
		{"open issues", `select key from public.issues where project_key ~ '^SEED[0-9]+$' and status <> 'done' and closed_at is null
		  order by project_key collate "C", number`, &targets.openIssues},
		{"actors", `select distinct session_id collate "C" from public.issue_sessions where session_id ~ '^seed-session-[0-9]{5}$' order by 1`, &targets.actors},
	} {
		rows, err := conn.Query(ctx, query.sql)
		if err != nil {
			return targets, fmt.Errorf("read %s: %w", query.name, err)
		}
		if *query.to, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return targets, fmt.Errorf("read %s: %w", query.name, err)
		}
		if len(*query.to) == 0 {
			return targets, fmt.Errorf("the database holds no seeded %s", query.name)
		}
	}
	if err := conn.QueryRow(ctx, `select p.default_assignee from public.projects p join public.people u on u.email = p.default_assignee
	  where p.key = $1`, targets.projects[0]).Scan(&targets.person); err != nil {
		return targets, fmt.Errorf("read %s's default assignee: %w", targets.projects[0], err)
	}
	return targets, nil
}

// writeLoadRender renders the version and encodes its durable Yjs state from the same tree.
// Version rows and block indexes alone are not a live document: docs.SeedText also stores this
// initial update (docs/tree.go:encodeDocumentTreeHolding).
func writeLoadRender(markdown string, clientID uint64) (string, []model.ArtifactBlock, []byte, error) {
	block := 0
	tree, err := pmdoc.ParseWithBlockIDs(markdown, func() string {
		block++
		return fmt.Sprintf("b%d", block)
	})
	if err != nil {
		return "", nil, nil, err
	}
	rendered, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		return "", nil, nil, err
	}
	blocks := make([]model.ArtifactBlock, len(offsets))
	for i, offset := range offsets {
		blocks[i] = model.ArtifactBlock{ID: offset.ID, Type: offset.Type, From: offset.From, To: offset.To}
	}
	document := crdt.New(crdt.WithClientID(crdt.ClientID(clientID)))
	fragment := document.GetXmlFragment(proofFragment)
	if err := document.TransactE(func(transaction *crdt.Transaction) error {
		return pmdoc.UpdateHolding(transaction, fragment, tree, nil)
	}); err != nil {
		return "", nil, nil, err
	}
	return rendered, blocks, crdt.EncodeStateAsUpdateV1(document, nil), nil
}

// writeLoadComment writes one comment as cmd/dispatch-seed writeComments does: its node and
// authored_by first, then the row, its block index and its windows.
func writeLoadComment(ctx context.Context, tx pgx.Tx, id, issue, project, body string, author model.Actor, at time.Time, origins text.Origins) error {
	node, tuples := graphstore.CommentFacts(nil, id, author, at, graphstore.NoEvent, "", "", project, nil)
	nodes := []graphstore.Node{node}
	authors, facts, _ := graphstore.AuthorFacts(graphstore.KindComment, id, author, at, graphstore.NoEvent)
	for i := range authors {
		authors[i].Restates = true
	}
	if err := graphstore.Write(ctx, tx, append(nodes, authors...), append(tuples, facts...)); err != nil {
		return fmt.Errorf("comment %s nodes: %w", id, err)
	}
	encoded, err := json.Marshal(author)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into public.comments (id, issue_key, author, body, created_at, node_kind, node_address)
	  values ($1::uuid, $2, $3::jsonb, $4, $5, $6, $1)`, id, issue, string(encoded), body, at, graphstore.KindComment); err != nil {
		return fmt.Errorf("comment %s: %w", id, err)
	}
	if _, err := refs.IndexItem(ctx, tx, refs.ItemComment, id, body, origins, at, text.ExtractAt(body, origins), nil); err != nil {
		return fmt.Errorf("index comment %s: %w", id, err)
	}
	if _, err := refs.WriteItemWindows(ctx, tx, refs.ItemComment, id); err != nil {
		return fmt.Errorf("windows of comment %s: %w", id, err)
	}
	return nil
}

// writeLoadEditFixtures writes slot's document, comment, ask and message, owned by its session
// on the issue it created, as cmd/dispatch-seed writes those rows (writeDocument, writeComments,
// writeMessages, writeAsks), plus the ask.opened event every ask read resolves.
func writeLoadEditFixtures(ctx context.Context, tx pgx.Tx, persistence *docs.PgVersioned, seed uint64, index int, slot writeLoadSlot, origins text.Origins) error {
	texts := writeLoadTexts(seed, index)
	actor := model.Actor{Kind: "session", ID: slot.actor}
	author, err := json.Marshal(actor)
	if err != nil {
		return err
	}
	var at time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&at); err != nil {
		return err
	}
	if err := store.LockOwners(ctx, tx, store.IssueOwner(slot.issue)); err != nil {
		return fmt.Errorf("lock %s: %w", slot.issue, err)
	}
	name, slug := writeLoadDocumentName(index)
	nodes := []graphstore.Node{
		graphstore.ArtifactNode(graphstore.ArtifactRefKey(slot.issue, slot.project, "", slug), slot.project, "", actor, at),
		graphstore.AskNode(slot.ask, slot.project, nil, actor, at),
		graphstore.MessageNode(slot.message, slot.project, nil, actor, at),
	}
	if err := graphstore.Write(ctx, tx, nodes, nil); err != nil {
		return fmt.Errorf("fixture nodes: %w", err)
	}

	rendered, blocks, update, err := writeLoadRender(texts.document, uint64(index+1))
	if err != nil {
		return fmt.Errorf("render document %s: %w", slot.document, err)
	}
	if _, err := tx.Exec(ctx, `insert into public.artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by, created_at, last_seq)
	  values ($1, $2, $3, $4, $5, 'doc', false, $6::jsonb, $7, 0)`, slot.document, slot.issue, slot.project, slug, name, string(author), at); err != nil {
		return fmt.Errorf("document %s: %w", slot.document, err)
	}
	if _, err := persistence.AppendUpdateTx(ctx, tx, slot.document, update, true); err != nil {
		return fmt.Errorf("document %s live state: %w", slot.document, err)
	}
	if _, err := tx.Exec(ctx, `insert into public.artifact_versions (id, artifact_id, number, markdown, authors, named, created_at)
	  values ($1, $2, 1, $3, '[]', false, $4)`, slot.version, slot.document, rendered, at); err != nil {
		return fmt.Errorf("document %s version: %w", slot.document, err)
	}
	located := text.ExtractAt(rendered, origins)
	_, _, blockWrite, err := refs.IndexBlocks(ctx, tx, slot.document, 1, at, rendered, blocks, located, nil, origins)
	if err != nil {
		return fmt.Errorf("index document %s: %w", slot.document, err)
	}
	if err := graphstore.Caused(ctx, tx, blockWrite, graphstore.NoEvent); err != nil {
		return fmt.Errorf("document %s block facts: %w", slot.document, err)
	}
	if err := refs.WriteDocumentWindows(ctx, tx, slot.document, rendered, blocks); err != nil {
		return fmt.Errorf("windows of document %s: %w", slot.document, err)
	}
	replacement, err := refs.PlanReplace(ctx, tx, "artifact", slot.document, text.Refs(located), &at)
	if err != nil {
		return fmt.Errorf("references of document %s: %w", slot.document, err)
	}
	excerpts := refs.MentionExcerpts(rendered, blocks, located, origins)
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		replacement.SettlingForms().Queue(b)
		refs.QueueRecordExcerpts(b, slot.document, 1, excerpts)
		return nil
	}); err != nil {
		return fmt.Errorf("references of document %s: %w", slot.document, err)
	}

	if err := writeLoadComment(ctx, tx, slot.comment, slot.issue, slot.project, texts.comment, actor, at, origins); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `insert into public.messages (id, issue_key, author, body, created_at) values ($1, $2, $3::jsonb, $4, $5)`,
		slot.message, slot.issue, string(author), texts.message, at); err != nil {
		return fmt.Errorf("message %s: %w", slot.message, err)
	}
	if _, err := refs.IndexItem(ctx, tx, refs.ItemMessage, slot.message, texts.message, origins, at, text.ExtractAt(texts.message, origins), nil); err != nil {
		return fmt.Errorf("index message %s: %w", slot.message, err)
	}
	if _, err := refs.WriteItemWindows(ctx, tx, refs.ItemMessage, slot.message); err != nil {
		return fmt.Errorf("windows of message %s: %w", slot.message, err)
	}

	if _, err := tx.Exec(ctx, `insert into public.asks (id, issue_key, author, question, options, multiple, urgency, state, created_at, kind)
	  values ($1, $2, $3::jsonb, $4, '[]'::jsonb, false, 'med', 'open', $5, 'question')`, slot.ask, slot.issue, string(author), texts.question, at); err != nil {
		return fmt.Errorf("ask %s: %w", slot.ask, err)
	}
	ask := model.Ask{ID: slot.ask, IssueKey: &slot.issue, Author: actor, Kind: "question", Question: texts.question,
		Options: []model.AskOption{}, Urgency: "med", State: "open", CreatedAt: at}
	partIndex, err := refs.ReadItemIndex(ctx, tx, refs.ItemAsk, slot.ask)
	if err != nil {
		return fmt.Errorf("index ask %s: %w", slot.ask, err)
	}
	reader := refs.NewReader(ctx, tx, actor, "ask", slot.ask, origins)
	parts, err := refs.PlanAskParts(partIndex, reader, ask, at)
	if err != nil {
		return fmt.Errorf("index ask %s: %w", slot.ask, err)
	}
	held, _ := partIndex.HeldRefs()
	questionRefs := refs.PlanReplaceFrom(held, "ask", slot.ask, text.Refs(reader.Mentions(ask.Question)), &at).SettlingForms()
	opened := model.Event{IssueKey: &slot.issue, Type: "ask.opened", Actor: actor, Payload: model.NewAskEventPayload(ask, model.ReferenceChanges{})}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		parts.Queue(b)
		questionRefs.Queue(b)
		return events.NewBroker().QueueAppend(b, opened, func(model.Event) {})
	}); err != nil {
		return fmt.Errorf("index and open ask %s: %w", slot.ask, err)
	}
	if _, err := refs.WriteItemWindows(ctx, tx, refs.ItemAsk, slot.ask); err != nil {
		return fmt.Errorf("windows of ask %s: %w", slot.ask, err)
	}
	return nil
}

// writeLoadProbeFixturesWrite writes the probes' own fixtures, apart from every HTTP target, as
// the isolation harness writes its fixture (api/search_meaning_isolation_r2_test.go,
// meaningIsolationFill): two projects, a host issue, the move issue, and on the host a comment of
// a proven person, whose node a visibility probe may reserve for its author.
func writeLoadProbeFixturesWrite(ctx context.Context, tx pgx.Tx, seed uint64, person string, origins text.Origins) (writeLoadProbeFixtures, error) {
	fixtures := writeLoadProbeFixtures{
		Projects:          []string{writeLoadProbeProjectA, writeLoadProbeProjectB},
		HostIssue:         fmt.Sprintf("%s-%d", writeLoadProbeProjectA, writeLoadHostNumber),
		MoveIssue:         fmt.Sprintf("%s-%d", writeLoadProbeProjectA, writeLoadMoveNumber),
		MoveIssueNumber:   writeLoadMoveNumber,
		VisibilityComment: writeLoadID(seed, "probe-visibility-comment", 0),
		VisibilityAuthor:  person,
	}
	author := model.Actor{Kind: "user", ID: person, Proven: true}
	if !graphstore.ProvesAuthor(author) {
		return fixtures, fmt.Errorf("the probe's author %s proves no author, so its comment cannot be reserved for it", person)
	}
	encoded, err := json.Marshal(author)
	if err != nil {
		return fixtures, err
	}
	var at time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&at); err != nil {
		return fixtures, err
	}
	if _, err := tx.Exec(ctx, `insert into public.projects (key, name, default_assignee, next_number)
	  values ($1, 'Write load probe A', $3, $4), ($2, 'Write load probe B', $3, $4)`,
		writeLoadProbeProjectA, writeLoadProbeProjectB, person, writeLoadMoveNumber+1); err != nil {
		return fixtures, fmt.Errorf("probe projects: %w", err)
	}
	if err := graphstore.Write(ctx, tx, []graphstore.Node{
		graphstore.IssueNode(fixtures.HostIssue, writeLoadProbeProjectA, author, at),
		graphstore.IssueNode(fixtures.MoveIssue, writeLoadProbeProjectA, author, at),
	}, nil); err != nil {
		return fixtures, fmt.Errorf("probe issue nodes: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into public.issues (key, project_key, number, title, created_by, rank, created_at, updated_at)
	  values ($1, $3, $4, 'Write load probe host', $6::jsonb, 'U', $7, $7), ($2, $3, $5, 'Write load probe move issue', $6::jsonb, 'U', $7, $7)`,
		fixtures.HostIssue, fixtures.MoveIssue, writeLoadProbeProjectA, writeLoadHostNumber, writeLoadMoveNumber, string(encoded), at); err != nil {
		return fixtures, fmt.Errorf("probe issues: %w", err)
	}
	if err := store.LockOwners(ctx, tx, store.IssueOwner(fixtures.HostIssue)); err != nil {
		return fixtures, err
	}
	body := markerTag(int64(seed&0x7fffffffffffffff), writeLoadFixtureMarker-1) + " " + sentence(rand.New(rand.NewPCG(seed, 2)), 80)
	return fixtures, writeLoadComment(ctx, tx, fixtures.VisibilityComment, fixtures.HostIssue, writeLoadProbeProjectA, body, author, at, origins)
}

type writeLoadConfig struct {
	writeLoadSettings
	base, tokenFile, pgFile, planFile, out string
	prepareOnly                            bool
	token, dsn                             string
}

func runWriteLoad(args []string) error {
	flags := flag.NewFlagSet("write-load", flag.ContinueOnError)
	var cfg writeLoadConfig
	flags.StringVar(&cfg.base, "url", "", "Dispatch server URL (required)")
	flags.StringVar(&cfg.tokenFile, "token-file", "", "file holding the shared agent bearer (required)")
	flags.StringVar(&cfg.pgFile, "pg-file", "", "file holding the database DSN, for fixtures and probes (required)")
	flags.DurationVar(&cfg.warmup, "warmup", 30*time.Second, "time before the measured window")
	flags.DurationVar(&cfg.duration, "duration", 10*time.Minute, "measured window")
	flags.Float64Var(&cfg.rate, "rate", writeLoadDefaultRate, "aggregate HTTP requests per second (m1: 177700/86400; m10: ten times that)")
	flags.DurationVar(&cfg.probeInterval, "probe-interval", 10*time.Second, "time between visibility probes and between issue moves (m1 10s, m10 1s)")
	flags.Uint64Var(&cfg.seed, "rng-seed", 1, "seed of fixtures, bodies and schedules")
	flags.StringVar(&cfg.planFile, "plan-file", "", "frozen plan: written by -prepare-only, read by a load (required)")
	flags.BoolVar(&cfg.prepareOnly, "prepare-only", false, "write fixtures and the plan, and send no workload")
	flags.StringVar(&cfg.out, "out", "", "output directory (required)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || cfg.base == "" || cfg.tokenFile == "" || cfg.pgFile == "" || cfg.planFile == "" || cfg.out == "" {
		return fmt.Errorf("-url, -token-file, -pg-file, -plan-file and -out are required; no positional arguments are accepted")
	}
	parsed, err := url.Parse(cfg.base)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("-url must be an absolute HTTP(S) URL without credentials, query or fragment")
	}
	if cfg.warmup < 0 || cfg.duration <= 0 || cfg.probeInterval <= 0 || cfg.warmup > time.Duration(1<<63-1)-cfg.duration || !finite(cfg.rate) || cfg.rate <= 0 {
		return fmt.Errorf("-warmup must be non-negative; -duration and -probe-interval positive, with warmup+duration representable; -rate finite and positive")
	}
	if err := readCredentials(credentialFile{"-token", "-token-file", cfg.tokenFile, &cfg.token}, credentialFile{"-pg", "-pg-file", cfg.pgFile, &cfg.dsn}); err != nil {
		return err
	}
	if err := pgdsn.Refusal("-pg-file", cfg.dsn); err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.out, 0o700); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if cfg.prepareOnly {
		return prepareWriteLoad(ctx, cfg)
	}
	return loadWriteLoad(ctx, cfg)
}

func writeLoadJSONFile(path string, v any) error {
	encoded, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(encoded, '\n'), 0o600)
}

func prepareWriteLoad(ctx context.Context, cfg writeLoadConfig) error {
	conn, err := pgx.Connect(ctx, cfg.dsn)
	if err != nil {
		return pgdsn.ConnectError("-pg-file", cfg.dsn, err)
	}
	defer conn.Close(context.Background())
	var present int
	if err := conn.QueryRow(ctx, `select count(*) from public.projects where key in ($1, $2)`, writeLoadProbeProjectA, writeLoadProbeProjectB).Scan(&present); err != nil {
		return err
	}
	if present != 0 {
		return fmt.Errorf("the database already holds the probe projects %s and %s: preparation needs the clean restored snapshot", writeLoadProbeProjectA, writeLoadProbeProjectB)
	}
	targets, err := readWriteLoadTargets(ctx, conn)
	if err != nil {
		return err
	}
	origins := text.ServerOrigins(strings.TrimRight(cfg.base, "/"), nil, nil)
	a := newWriteLoadAPI(cfg.base, cfg.token)
	defer a.client.CloseIdleConnections()

	type prepared struct {
		Step      string  `json:"step"`
		UserAgent string  `json:"user_agent"`
		Status    int     `json:"status"`
		ClientMS  float64 `json:"client_ms"`
		Object    string  `json:"object"`
	}
	var steps []prepared
	issues := make([]string, writeLoadFixtures)
	for i := range writeLoadFixtures {
		texts := writeLoadTexts(cfg.seed, i)
		actor, project := targets.actors[i%len(targets.actors)], targets.projects[i%len(targets.projects)]
		agent := fmt.Sprintf("meaning-write-prepare/issue/%d", i)
		body := writeLoadBody(map[string]any{"actor": sessionActor(actor), "project": project, "title": texts.issueTitle, "spec": texts.issueSpec, "force": true})
		result := a.callRaw(context.WithValue(ctx, writeLoadUserAgentKey{}, agent), http.MethodPost, "/api/v2/issues", who{}, "application/json", body)
		key := writeLoadObjectID("issue.create", result.body)
		steps = append(steps, prepared{"issue.create", agent, result.status, msBetween(result.start, result.end), key})
		if result.err != nil || result.status != http.StatusCreated || key == "" {
			return fmt.Errorf("create fixture issue %d in %s: status %d, %v: %s", i, project, result.status, result.err, trunc(result.body))
		}
		issues[i] = key
	}
	slots := writeLoadSlots(cfg.seed, targets.actors, targets.projects, issues)
	database, err := store.Open(ctx, cfg.dsn)
	if err != nil {
		return err
	}
	defer database.Pool.Close()
	persistence := docs.NewPgVersioned(database)
	for i, slot := range slots {
		if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error { return writeLoadEditFixtures(ctx, tx, persistence, cfg.seed, i, slot, origins) }); err != nil {
			return fmt.Errorf("fixtures of %s: %w", slot.issue, err)
		}
	}
	var probe writeLoadProbeFixtures
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		var err error
		probe, err = writeLoadProbeFixturesWrite(ctx, tx, cfg.seed, targets.person, origins)
		return err
	}); err != nil {
		return fmt.Errorf("probe fixtures: %w", err)
	}
	plan := buildWriteLoadPlan(cfg.writeLoadSettings, targets.actors, targets.projects, targets.openIssues, slots, probe)
	encoded, err := encodeWriteLoadPlan(plan)
	if err != nil {
		return err
	}
	temporary := cfg.planFile + ".tmp"
	if err := os.WriteFile(temporary, encoded, 0o600); err != nil {
		return err
	}
	if err := os.Rename(temporary, cfg.planFile); err != nil {
		return err
	}
	sum := sha256Hex(encoded)
	fmt.Printf("write-load plan %s: sha256 %s, %d requests, %d probes, %d fixtures\n", cfg.planFile, sum, len(plan.Requests), len(plan.Probes), len(plan.Fixtures))
	return writeLoadJSONFile(filepath.Join(cfg.out, "prepare.json"), map[string]any{
		"plan_file": cfg.planFile, "plan_sha256": sum, "requests": len(plan.Requests), "probes": len(plan.Probes),
		"fixtures": plan.Fixtures, "probe_fixtures": plan.ProbeFixtures, "steps": steps,
	})
}

type writeLoadQuantiles struct {
	Count int     `json:"count"`
	P50   float64 `json:"p50"`
	P95   float64 `json:"p95"`
	P99   float64 `json:"p99"`
	Max   float64 `json:"max"`
}

func writeLoadQuantilesOf(values []float64) writeLoadQuantiles {
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	q := writeLoadQuantiles{Count: len(sorted), P50: pct(sorted, 50), P95: pct(sorted, 95), P99: pct(sorted, 99)}
	if len(sorted) > 0 {
		q.Max = sorted[len(sorted)-1]
	}
	return q
}

// writeLoadCounts distinguishes completed client calls (including transport failures) from
// received HTTP answers, and records failures separately from their status counts.
type writeLoadCounts struct {
	Offered           int64              `json:"offered"`
	Started           int64              `json:"started"`
	Completed         int64              `json:"completed"`
	Answered          int64              `json:"answered"`
	Errors            int64              `json:"errors"`
	Successful        int64              `json:"successful"`
	TransportErrors   int64              `json:"transport_errors"`
	NotStarted        int64              `json:"not_started"`
	Statuses          map[string]int64   `json:"statuses"`
	SchedulingDelayMS writeLoadQuantiles `json:"scheduling_delay_ms"`
	delays            []float64
}

// record counts one finished client call. A call that did not end in a 2xx with its whole body
// read is an error (callResult.ok), whatever status it carried; a transport failure counts beside
// the status the server had answered, if any.
func (c *writeLoadCounts) record(result callResult, delayMS float64) {
	c.delays = append(c.delays, delayMS)
	c.Completed++
	if result.status != 0 {
		c.Answered++
		c.Statuses[strconv.Itoa(result.status)]++
	}
	if result.ok() {
		c.Successful++
	} else {
		c.Errors++
	}
	if result.err != nil {
		c.TransportErrors++
	}
}

// writeLoadClassStats is one class, which is one route: every request of the run (all) and those
// planned inside the measured window (window), and the requests still unanswered when the
// window ended.
type writeLoadClassStats struct {
	Method                string          `json:"method"`
	Route                 string          `json:"route"`
	All                   writeLoadCounts `json:"all"`
	Window                writeLoadCounts `json:"window"`
	UnfinishedAtWindowEnd int64           `json:"unfinished_at_window_end"`
}

// writeLoadProbeOutcome summarises one probe operation. A failed probe is not retried.
type writeLoadProbeOutcome struct {
	Planned         int64              `json:"planned"`
	Started         int64              `json:"started"`
	Succeeded       int64              `json:"succeeded"`
	Failed          int64              `json:"failed"`
	FailedSQLStates map[string]int64   `json:"failed_sqlstates"`
	LatencyMS       writeLoadQuantiles `json:"latency_ms"`
	latencies       []float64
}

func (o *writeLoadProbeOutcome) add(record writeLoadProbeRecord, err error) {
	o.Started++
	o.latencies = append(o.latencies, record.LatencyMS)
	if err == nil {
		o.Succeeded++
		return
	}
	o.Failed++
	o.FailedSQLStates[cmp.Or(record.SQLState, "none")]++
}

// writeLoadRecord is one line of requests.jsonl.
type writeLoadRecord struct {
	Sequence    int       `json:"sequence"`
	Class       string    `json:"class"`
	Method      string    `json:"method"`
	Route       string    `json:"route"`
	Path        string    `json:"path"`
	UserAgent   string    `json:"user_agent"`
	ScheduledAt time.Time `json:"scheduled_at"`
	StartedAt   time.Time `json:"started_at"`
	EndedAt     time.Time `json:"ended_at"`
	ClientMS    float64   `json:"client_ms"`
	Status      int       `json:"status"`
	Error       string    `json:"error"`
	InWindow    bool      `json:"in_window"`
	ObjectID    string    `json:"object_id"`
}

// writeLoadStatement is one statement a probe sent, as its connection's tracer saw it. MS is the
// statement's own time, or the whole batch's for the batch's closing entry; a statement sent
// inside a batch has no time of its own, and its MS is null.
type writeLoadStatement struct {
	SQL   string   `json:"sql"`
	MS    *float64 `json:"ms"`
	Rows  int64    `json:"rows"`
	Error string   `json:"error,omitempty"`
}

// writeLoadProbeRecord is one line of probes.jsonl.
type writeLoadProbeRecord struct {
	Sequence    int                  `json:"sequence"`
	Operation   string               `json:"operation"`
	Fixture     string               `json:"fixture"`
	From        string               `json:"from"`
	To          string               `json:"to"`
	ScheduledAt time.Time            `json:"scheduled_at"`
	StartedAt   time.Time            `json:"started_at"`
	EndedAt     time.Time            `json:"ended_at"`
	LatencyMS   float64              `json:"latency_ms"`
	SQLState    string               `json:"sqlstate"`
	Error       string               `json:"error"`
	InWindow    bool                 `json:"in_window"`
	Statements  []writeLoadStatement `json:"statements"`
}

// writeLoadTraced is what a statement's start leaves for its end: when it started and its text.
type writeLoadTraced struct{}

type writeLoadTraceStart struct {
	at  time.Time
	sql string
}

// writeLoadTracer records every statement of one probe connection, as pgx's tracer hooks see
// them. Each connection serves one probe goroutine, so the slice needs no lock.
type writeLoadTracer struct {
	statements []writeLoadStatement
	batchStart time.Time
}

func writeLoadSQL(sql string) string {
	return strings.Join(strings.Fields(sql), " ")
}

func (t *writeLoadTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, writeLoadTraced{}, writeLoadTraceStart{at: time.Now(), sql: data.SQL})
}

func (t *writeLoadTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	started, _ := ctx.Value(writeLoadTraced{}).(writeLoadTraceStart)
	t.add(writeLoadSQL(started.sql), time.Since(started.at), data.CommandTag.RowsAffected(), data.Err)
}

func (t *writeLoadTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	t.batchStart = time.Now()
	return ctx
}

func (t *writeLoadTracer) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	t.statements = append(t.statements, writeLoadStatement{SQL: writeLoadSQL(data.SQL), Rows: data.CommandTag.RowsAffected(), Error: writeLoadErrorText(data.Err)})
}

func (t *writeLoadTracer) TraceBatchEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	t.add("batch", time.Since(t.batchStart), 0, data.Err)
}

func (t *writeLoadTracer) add(sql string, elapsed time.Duration, rows int64, err error) {
	ms := durationMs(elapsed)
	t.statements = append(t.statements, writeLoadStatement{SQL: sql, MS: &ms, Rows: rows, Error: writeLoadErrorText(err)})
}

func writeLoadErrorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func writeLoadProbeConn(ctx context.Context, dsn string) (*pgx.Conn, *writeLoadTracer, uint32, error) {
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, nil, 0, pgdsn.ConnectError("-pg-file", dsn, err)
	}
	tracer := &writeLoadTracer{}
	config.Tracer = tracer
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, nil, 0, pgdsn.ConnectError("-pg-file", dsn, err)
	}
	return conn, tracer, conn.PgConn().PID(), nil
}

// writeLoadVisibility flips the comment's node between project and author visibility through
// the store's own reader and writer, as meaningIsolationRevoke reserves one.
func writeLoadVisibility(ctx context.Context, tx pgx.Tx, id string) (from, to string, err error) {
	node, found, err := graphstore.ReadNode(ctx, tx, graphstore.KindComment, id)
	if err != nil {
		return "", "", err
	}
	if !found {
		return "", "", fmt.Errorf("graph_nodes holds no node for comment %s", id)
	}
	from, to = node.Visibility, graphstore.VisibilityProject
	if from == graphstore.VisibilityProject {
		if !graphstore.ProvesAuthor(node.MadeBy) {
			return from, "", fmt.Errorf("comment %s's author proves no author", id)
		}
		to = graphstore.VisibilityAuthor
	}
	node.Visibility = to
	return from, to, graphstore.Write(ctx, tx, []graphstore.Node{node}, nil)
}

// writeLoadMove moves the issue's project_key to the other probe project, with its node's and
// its window's project, written directly as meaningIsolationMove writes a move. Each statement
// must move exactly one row, so a move missing any of the three rolls back as a failure.
func writeLoadMove(ctx context.Context, tx pgx.Tx, key string) (from, to string, err error) {
	if err := tx.QueryRow(ctx, `select project_key from public.issues where key = $1`, key).Scan(&from); err != nil {
		return "", "", err
	}
	to = writeLoadProbeProjectB
	if from == writeLoadProbeProjectB {
		to = writeLoadProbeProjectA
	}
	for _, step := range []struct{ what, sql string }{
		{"issue", `update public.issues set project_key = $2 where key = $1`},
		{"issue node", `update public.graph_nodes set project_key = $2 where kind = 'issue' and id = $1`},
		{"issue window", `update public.embeddings set project_key = $2 where kind = 'issue' and id = $1`},
	} {
		tag, err := tx.Exec(ctx, step.sql, key, to)
		if err != nil {
			return from, to, fmt.Errorf("move the %s: %w", step.what, err)
		}
		if tag.RowsAffected() != 1 {
			return from, to, fmt.Errorf("moved %d rows of the %s, want 1", tag.RowsAffected(), step.what)
		}
	}
	return from, to, nil
}

// writeLoadProbeOperations are the probe operations a plan may name, in summary order.
var writeLoadProbeOperations = []string{writeLoadProbeVisibility, writeLoadProbeIssueMove}

// writeLoadProbeState is one probe operation's connection, its statement tracer and its outcome,
// which the summary also holds by operation.
type writeLoadProbeState struct {
	conn    *pgx.Conn
	tracer  *writeLoadTracer
	outcome *writeLoadProbeOutcome
}

func loadWriteLoad(ctx context.Context, cfg writeLoadConfig) error {
	encoded, err := os.ReadFile(cfg.planFile)
	if err != nil {
		return fmt.Errorf("-plan-file: %w", err)
	}
	planSHA := sha256Hex(encoded)
	var plan writeLoadPlan
	if err := json.Unmarshal(encoded, &plan); err != nil {
		return fmt.Errorf("-plan-file %s: %w", cfg.planFile, err)
	}
	if plan.Format != writeLoadPlanFormat {
		return fmt.Errorf("-plan-file %s is format %q, want %q", cfg.planFile, plan.Format, writeLoadPlanFormat)
	}
	if plan.RNGSeed != cfg.seed || plan.Rate != cfg.rate || plan.Warmup != cfg.warmup.String() || plan.Duration != cfg.duration.String() || plan.ProbeInterval != cfg.probeInterval.String() {
		return fmt.Errorf("the flags (seed %d, rate %v, warmup %s, duration %s, probe interval %s) differ from the plan's (seed %d, rate %v, warmup %s, duration %s, probe interval %s)",
			cfg.seed, cfg.rate, cfg.warmup, cfg.duration, cfg.probeInterval, plan.RNGSeed, plan.Rate, plan.Warmup, plan.Duration, plan.ProbeInterval)
	}
	for _, request := range plan.Requests {
		if writeLoadClassIndex(request.Class) < 0 {
			return fmt.Errorf("-plan-file request %d names unknown class %q", request.Sequence, request.Class)
		}
	}
	for _, probe := range plan.Probes {
		if !slices.Contains(writeLoadProbeOperations, probe.Operation) {
			return fmt.Errorf("-plan-file probe %d names unknown operation %q", probe.Sequence, probe.Operation)
		}
	}
	probes := map[string]*writeLoadProbeState{}
	outcomes := map[string]*writeLoadProbeOutcome{}
	pids := map[string]uint32{}
	for _, operation := range writeLoadProbeOperations {
		conn, tracer, pid, err := writeLoadProbeConn(ctx, cfg.dsn)
		if err != nil {
			return err
		}
		defer conn.Close(context.Background())
		outcomes[operation] = &writeLoadProbeOutcome{FailedSQLStates: map[string]int64{}}
		probes[operation] = &writeLoadProbeState{conn: conn, tracer: tracer, outcome: outcomes[operation]}
		pids[operation] = pid
	}
	for _, probe := range plan.Probes {
		outcomes[probe.Operation].Planned++
	}
	var found int
	if err := probes[writeLoadProbeVisibility].conn.QueryRow(ctx, `select (select count(*) from public.graph_nodes where kind = 'comment' and id = $1)
	  + (select count(*) from public.issues where key = $2)`, plan.ProbeFixtures.VisibilityComment, plan.ProbeFixtures.MoveIssue).Scan(&found); err != nil {
		return err
	}
	if found != 2 {
		return fmt.Errorf("the database lacks the plan's probe fixtures (comment %s, issue %s): run -prepare-only on this snapshot first",
			plan.ProbeFixtures.VisibilityComment, plan.ProbeFixtures.MoveIssue)
	}
	requestsFile, err := os.OpenFile(filepath.Join(cfg.out, "requests.jsonl"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer requestsFile.Close()
	probesFile, err := os.OpenFile(filepath.Join(cfg.out, "probes.jsonl"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer probesFile.Close()

	stats := make([]writeLoadClassStats, len(writeLoadClasses))
	for i, class := range writeLoadClasses {
		stats[i] = writeLoadClassStats{Method: class.method, Route: class.route,
			All: writeLoadCounts{Statuses: map[string]int64{}}, Window: writeLoadCounts{Statuses: map[string]int64{}}}
	}
	warmup, duration := cfg.warmup.Nanoseconds(), cfg.duration.Nanoseconds()
	measured := func(offset int64) bool { return offset >= warmup && offset < warmup+duration }
	fmt.Printf("write-load plan sha256 %s: offered %d HTTP requests at %.9g/s over %s warmup + %s, ten equal classes; %d probes every %s\n",
		planSHA, len(plan.Requests), plan.Rate, plan.Warmup, plan.Duration, len(plan.Probes), plan.ProbeInterval)

	a := newWriteLoadAPI(cfg.base, cfg.token)
	defer a.client.CloseIdleConnections()
	start := time.Now()
	windowStart := start.Add(cfg.warmup)
	windowEnd := windowStart.Add(cfg.duration)
	var mu sync.Mutex
	var outputErr error
	requestsOut, probesOut := json.NewEncoder(requestsFile), json.NewEncoder(probesFile)
	var requests, probing sync.WaitGroup
	for operation, state := range probes {
		probing.Go(func() {
			for _, probe := range plan.Probes {
				if probe.Operation != operation {
					continue
				}
				scheduled := start.Add(time.Duration(probe.OffsetNS))
				if !sleepUntil(ctx, scheduled) {
					return
				}
				state.tracer.statements = nil
				record := writeLoadProbeRecord{Sequence: probe.Sequence, Operation: operation, Fixture: probe.Fixture,
					ScheduledAt: scheduled.UTC(), StartedAt: time.Now().UTC(), InWindow: measured(probe.OffsetNS)}
				err := pgx.BeginFunc(ctx, state.conn, func(tx pgx.Tx) error {
					var err error
					if operation == writeLoadProbeVisibility {
						record.From, record.To, err = writeLoadVisibility(ctx, tx, probe.Fixture)
					} else {
						record.From, record.To, err = writeLoadMove(ctx, tx, probe.Fixture)
					}
					return err
				})
				record.EndedAt = time.Now().UTC()
				record.LatencyMS = durationMs(record.EndedAt.Sub(record.StartedAt))
				record.Statements = state.tracer.statements
				if record.Statements == nil {
					record.Statements = []writeLoadStatement{}
				}
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) {
					record.SQLState = pgErr.Code
				}
				record.Error = writeLoadErrorText(err)
				mu.Lock()
				state.outcome.add(record, err)
				if err := probesOut.Encode(record); err != nil && outputErr == nil {
					outputErr = err
				}
				mu.Unlock()
				if ctx.Err() != nil {
					return
				}
			}
		})
	}
	sent := 0
	for i := range plan.Requests {
		request := plan.Requests[i]
		scheduled := start.Add(time.Duration(request.OffsetNS))
		if !sleepUntil(ctx, scheduled) {
			break
		}
		sent++
		classIndex := writeLoadClassIndex(request.Class)
		inMeasured := measured(request.OffsetNS)
		requests.Go(func() {
			agent := fmt.Sprintf("meaning-write-load/%s/%d", request.Class, request.Sequence)
			result := a.callRaw(context.WithValue(ctx, writeLoadUserAgentKey{}, agent), request.Method, request.Path, who{}, "application/json", request.Body)
			record := writeLoadRecord{Sequence: request.Sequence, Class: request.Class, Method: request.Method, Route: request.Route, Path: request.Path,
				UserAgent: agent, ScheduledAt: scheduled.UTC(), StartedAt: time.Unix(0, result.start).UTC(), EndedAt: time.Unix(0, result.end).UTC(),
				ClientMS: msBetween(result.start, result.end), Status: result.status, InWindow: inMeasured}
			switch {
			case result.err != nil:
				record.Error = result.err.Error()
			case result.status/100 != 2:
				record.Error = trunc(result.body)
			case strings.HasSuffix(request.Class, ".create"):
				record.ObjectID = writeLoadObjectID(request.Class, result.body)
			}
			delay := durationMs(record.StartedAt.Sub(scheduled))
			mu.Lock()
			defer mu.Unlock()
			if !record.EndedAt.Before(windowEnd) {
				stats[classIndex].UnfinishedAtWindowEnd++
			}
			stats[classIndex].All.record(result, delay)
			if inMeasured {
				stats[classIndex].Window.record(result, delay)
			}
			if err := requestsOut.Encode(record); err != nil && outputErr == nil {
				outputErr = err
			}
		})
	}
	sleepUntil(ctx, windowEnd)
	requests.Wait()
	probing.Wait()
	// Offered, started and not started are the frozen plan and the prefix of it the dispatcher
	// reached, counted once every request has finished.
	for i, request := range plan.Requests {
		counts := &stats[writeLoadClassIndex(request.Class)]
		inMeasured := measured(request.OffsetNS)
		counts.All.Offered++
		if inMeasured {
			counts.Window.Offered++
		}
		if i < sent {
			counts.All.Started++
			if inMeasured {
				counts.Window.Started++
			}
			continue
		}
		counts.All.NotStarted++
		if inMeasured {
			counts.Window.NotStarted++
		}
	}
	classes := map[string]writeLoadClassStats{}
	routes := map[string]writeLoadClassStats{}
	var allDelays []float64
	var without []string
	for i := range stats {
		stats[i].All.SchedulingDelayMS = writeLoadQuantilesOf(stats[i].All.delays)
		stats[i].Window.SchedulingDelayMS = writeLoadQuantilesOf(stats[i].Window.delays)
		allDelays = append(allDelays, stats[i].All.delays...)
		classes[writeLoadClasses[i].name] = stats[i]
		routes[writeLoadClasses[i].method+" "+writeLoadClasses[i].route] = stats[i]
		if stats[i].All.Successful == 0 {
			without = append(without, writeLoadClasses[i].name)
		}
	}
	var probesFailed []string
	for _, operation := range writeLoadProbeOperations {
		outcome := outcomes[operation]
		outcome.LatencyMS = writeLoadQuantilesOf(outcome.latencies)
		if outcome.Succeeded == 0 {
			probesFailed = append(probesFailed, operation)
		}
	}
	summary := map[string]any{
		"plan_file": cfg.planFile, "plan_sha256": planSHA,
		"flags": map[string]any{"url": cfg.base, "token_file": cfg.tokenFile, "pg_file": cfg.pgFile, "plan_file": cfg.planFile,
			"warmup": cfg.warmup.String(), "duration": cfg.duration.String(), "rate": cfg.rate, "probe_interval": cfg.probeInterval.String(),
			"rng_seed": cfg.seed, "out": cfg.out},
		"window":     map[string]time.Time{"start": windowStart.UTC(), "end": windowEnd.UTC()},
		"load_start": start.UTC(),
		"targets": map[string]any{"projects": len(plan.Targets.Projects), "open_issues": plan.Targets.OpenIssues, "actors": plan.Targets.Actors,
			"fixtures": len(plan.Fixtures), "probe_projects": plan.ProbeFixtures.Projects},
		"offered":                len(plan.Requests),
		"classes":                classes,
		"routes":                 routes,
		"scheduling_delay_ms":    writeLoadQuantilesOf(allDelays),
		"probes":                 outcomes,
		"probe_backend_pids":     pids,
		"classes_without_2xx":    without,
		"probes_without_success": probesFailed,
		"interrupted":            ctx.Err() != nil,
	}
	if err := writeLoadJSONFile(filepath.Join(cfg.out, "write-load.json"), summary); err != nil {
		return err
	}
	if err := requestsFile.Close(); err != nil && outputErr == nil {
		outputErr = err
	}
	if err := probesFile.Close(); err != nil && outputErr == nil {
		outputErr = err
	}
	if outputErr != nil {
		return fmt.Errorf("write requests.jsonl or probes.jsonl: %w", outputErr)
	}
	if ctx.Err() != nil {
		return fmt.Errorf("interrupted before the plan's end; the evidence written so far is in %s", cfg.out)
	}
	if len(without) != 0 || len(probesFailed) != 0 {
		return fmt.Errorf("no 2xx answer for classes %v; no successful probe of %v", without, probesFailed)
	}
	return nil
}
